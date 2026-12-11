package nelmclient

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	helmreleasecommon "github.com/werf/nelm/v2/pkg/helm/pkg/release/common"
	helmrelease "github.com/werf/nelm/v2/pkg/helm/pkg/release/v1"
	"github.com/werf/nelm/v2/pkg/release"
)

// testRelease builds a stored release record the way Helm/nelm write one.
func testRelease(name string, revision int, status helmreleasecommon.Status, lastDeployed time.Time) *helmrelease.Release {
	return &helmrelease.Release{
		Name:      name,
		Namespace: "apps",
		Version:   revision,
		Info: &helmrelease.Info{
			Status:       status,
			LastDeployed: lastDeployed,
		},
	}
}

// testRevision is a revision as nelm v2 lists it from a storage object's
// labels (release.Revision).
func testRevision(revision int, status helmreleasecommon.Status) release.Revision {
	return release.Revision{Name: "app", Namespace: "apps", Status: status.String(), Version: revision}
}

// TestSummarizeHistory pins History's classification to nelm's own: Deployed
// is exactly nelm's "upgrade, not install" condition (a deployed or
// superseded revision since the last uninstall, release.DeployedRevisions),
// and Revision/Status describe the LAST record, where Helm's pending-* lock
// lives. LastDeployed comes from the last record's body, which
// summarizeHistory does not read (TestClientHistory_FakeAPIServer covers it).
func TestSummarizeHistory(t *testing.T) {
	tests := []struct {
		name         string
		revisions    []release.Revision
		want         ReleaseHistory
		wantExists   bool
		wantPending  bool
		wantDeployed bool
	}{
		{
			name: "no records",
			want: ReleaseHistory{},
		},
		{
			name:       "failed first install only (recovery must stay possible)",
			revisions:  []release.Revision{testRevision(1, helmreleasecommon.StatusFailed)},
			want:       ReleaseHistory{Revision: 1, Status: "failed"},
			wantExists: true,
		},
		{
			name:         "deployed",
			revisions:    []release.Revision{testRevision(1, helmreleasecommon.StatusDeployed)},
			want:         ReleaseHistory{Revision: 1, Status: "deployed", Deployed: true},
			wantExists:   true,
			wantDeployed: true,
		},
		{
			// A failed upgrade over a deployed release: the last record is
			// failed, but the superseded revision's objects are live and nelm
			// would upgrade, so it is Deployed.
			name: "failed upgrade over a deployed revision",
			revisions: []release.Revision{
				testRevision(1, helmreleasecommon.StatusSuperseded),
				testRevision(2, helmreleasecommon.StatusFailed),
			},
			want:         ReleaseHistory{Revision: 2, Status: "failed", Deployed: true},
			wantExists:   true,
			wantDeployed: true,
		},
		{
			// helm uninstall --keep-history: nothing is deployed any more.
			name: "uninstalled with kept history",
			revisions: []release.Revision{
				testRevision(1, helmreleasecommon.StatusSuperseded),
				testRevision(2, helmreleasecommon.StatusUninstalled),
			},
			want:       ReleaseHistory{Revision: 2, Status: "uninstalled"},
			wantExists: true,
		},
		{
			// A new install after a kept-history uninstall is deployed again.
			name: "reinstalled after an uninstall with kept history",
			revisions: []release.Revision{
				testRevision(1, helmreleasecommon.StatusSuperseded),
				testRevision(2, helmreleasecommon.StatusUninstalled),
				testRevision(3, helmreleasecommon.StatusDeployed),
			},
			want:         ReleaseHistory{Revision: 3, Status: "deployed", Deployed: true},
			wantExists:   true,
			wantDeployed: true,
		},
		{
			name: "pending-rollback on top of a deployed release",
			revisions: []release.Revision{
				testRevision(1, helmreleasecommon.StatusDeployed),
				testRevision(2, helmreleasecommon.StatusPendingRollback),
			},
			want:         ReleaseHistory{Revision: 2, Status: "pending-rollback", Deployed: true},
			wantExists:   true,
			wantPending:  true,
			wantDeployed: true,
		},
		{
			name:        "pending-install of a first install",
			revisions:   []release.Revision{testRevision(1, helmreleasecommon.StatusPendingInstall)},
			want:        ReleaseHistory{Revision: 1, Status: "pending-install"},
			wantExists:  true,
			wantPending: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := summarizeHistory(tt.revisions)

			if *got != tt.want {
				t.Errorf("summarizeHistory = %+v, want %+v", *got, tt.want)
			}
			if got.Exists() != tt.wantExists {
				t.Errorf("Exists() = %v, want %v", got.Exists(), tt.wantExists)
			}
			if got.IsPending() != tt.wantPending {
				t.Errorf("IsPending() = %v, want %v", got.IsPending(), tt.wantPending)
			}
			if got.Deployed != tt.wantDeployed {
				t.Errorf("Deployed = %v, want %v", got.Deployed, tt.wantDeployed)
			}
		})
	}
}

// encodeStoredRelease encodes rel the way Helm's Secret storage driver does
// (JSON, gzip, base64) — the value of a release Secret's "release" key.
func encodeStoredRelease(t *testing.T, rel *helmrelease.Release) string {
	t.Helper()

	raw, err := json.Marshal(rel)
	if err != nil {
		t.Fatalf("marshal release: %v", err)
	}

	var buf bytes.Buffer

	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(raw); err != nil {
		t.Fatalf("gzip release: %v", err)
	}

	if err := zw.Close(); err != nil {
		t.Fatalf("gzip release: %v", err)
	}

	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

// fakeAPIClient starts an httptest fake API server answering /version and
// handing every other request to handle, and returns a Client for it. The
// kubeconfig is passed inline (kube_config_base64), so no kubeconfig file and
// no real cluster is ever consulted.
func fakeAPIClient(t *testing.T, handle http.HandlerFunc) *Client {
	t.Helper()

	t.Setenv("KUBECACHEDIR", t.TempDir())

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.URL.Path == "/version" {
			_, _ = w.Write([]byte(`{"major":"1","minor":"29","gitVersion":"v1.29.3"}`))
			return
		}

		handle(w, r)
	}))
	t.Cleanup(srv.Close)

	kubeconfig := fmt.Sprintf(`apiVersion: v1
kind: Config
clusters:
- name: fake
  cluster:
    server: %s
contexts:
- name: fake
  context:
    cluster: fake
    user: fake
current-context: fake
users:
- name: fake
  user: {}
`, srv.URL)

	return NewClient(Config{
		KubeConfigBase64: base64.StdEncoding.EncodeToString([]byte(kubeconfig)),
		RequestTimeout:   10 * time.Second,
	})
}

// TestClientHistory_FakeAPIServer drives Client.History end to end — kube
// client construction, nelm's Secret release storage, its listing of the
// release's revisions from the Secrets' metadata, BuildHistory,
// summarizeHistory and the read of the last record's body for its
// last_deployed time — against an httptest fake API server serving two
// stored revisions of a release, the last of them a pending-upgrade. The
// revisions are stored as Helm 3 and nelm v1 store them, so the history of
// a release last written by nelm v1 is read as before.
func TestClientHistory_FakeAPIServer(t *testing.T) {
	started := time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)

	secretMeta := func(rel *helmrelease.Release) map[string]any {
		return map[string]any{
			"name":      fmt.Sprintf("sh.helm.release.v1.%s.v%d", rel.Name, rel.Version),
			"namespace": rel.Namespace,
			"labels": map[string]string{
				"name":    rel.Name,
				"owner":   "helm",
				"status":  string(rel.Info.Status),
				"version": fmt.Sprint(rel.Version),
			},
		}
	}

	secret := func(rel *helmrelease.Release) map[string]any {
		return map[string]any{
			"kind":       "Secret",
			"apiVersion": "v1",
			"metadata":   secretMeta(rel),
			"type":       "helm.sh/release.v1",
			// []byte fields are base64 in the API's JSON.
			"data": map[string]any{
				"release": base64.StdEncoding.EncodeToString([]byte(encodeStoredRelease(t, rel))),
			},
		}
	}

	rels := []*helmrelease.Release{
		testRelease("app", 1, helmreleasecommon.StatusDeployed, started.Add(-time.Hour)),
		testRelease("app", 2, helmreleasecommon.StatusPendingUpgrade, started),
	}

	var (
		mu       sync.Mutex
		selector string
		gets     []string
	)

	c := fakeAPIClient(t, func(w http.ResponseWriter, r *http.Request) {
		const list = "/api/v1/namespaces/apps/secrets"

		switch {
		case r.URL.Path == list && strings.Contains(r.Header.Get("Accept"), "as=PartialObjectMetadataList"):
			mu.Lock()
			selector = r.URL.Query().Get("labelSelector")
			mu.Unlock()

			items := make([]any, 0, len(rels))
			for _, rel := range rels {
				items = append(items, map[string]any{
					"kind":       "PartialObjectMetadata",
					"apiVersion": "meta.k8s.io/v1",
					"metadata":   secretMeta(rel),
				})
			}

			w.Header().Set("Content-Type", "application/json;as=PartialObjectMetadataList;g=meta.k8s.io;v=v1")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"kind":       "PartialObjectMetadataList",
				"apiVersion": "meta.k8s.io/v1",
				"metadata":   map[string]any{},
				"items":      items,
			})
		case strings.HasPrefix(r.URL.Path, list+"/"):
			name := strings.TrimPrefix(r.URL.Path, list+"/")

			mu.Lock()
			gets = append(gets, name)
			mu.Unlock()

			for _, rel := range rels {
				if secretMeta(rel)["name"] == name {
					_ = json.NewEncoder(w).Encode(secret(rel))
					return
				}
			}

			http.NotFound(w, r)
		default:
			t.Errorf("unexpected API request %s %s (Accept: %s)", r.Method, r.URL.String(), r.Header.Get("Accept"))
			http.NotFound(w, r)
		}
	})

	got, err := c.History(context.Background(), "app", "apps", "secret", 10*time.Second)
	if err != nil {
		t.Fatalf("History: %v", err)
	}

	want := ReleaseHistory{Revision: 2, Status: "pending-upgrade", LastDeployed: started, Deployed: true}
	if *got != want {
		t.Fatalf("History = %+v, want %+v", *got, want)
	}

	mu.Lock()
	defer mu.Unlock()

	for _, term := range []string{"name=app", "owner=helm"} {
		if !strings.Contains(selector, term) {
			t.Errorf("release storage query labelSelector = %q, want it to contain %q", selector, term)
		}
	}

	if want := []string{"sh.helm.release.v1.app.v2"}; strings.Join(gets, ",") != strings.Join(want, ",") {
		t.Errorf("History read the bodies of %q, want only the last record's %q", gets, want)
	}
}

// TestClientHistory_ForbiddenIsDetectable: a History read the credentials may
// not make (here: listing ConfigMaps, the other storage backend) must still
// classify as Forbidden through nelm's and Helm's error wrapping — Create
// downgrades exactly that case of its other-backend check to a warning.
func TestClientHistory_ForbiddenIsDetectable(t *testing.T) {
	c := fakeAPIClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/namespaces/apps/configmaps" {
			t.Errorf("unexpected API request %s %s", r.Method, r.URL.String())
			http.NotFound(w, r)

			return
		}

		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","code":403,` +
			`"message":"configmaps is forbidden: User \"deployer\" cannot list resource \"configmaps\" in API group \"\" in the namespace \"apps\""}`))
	})

	_, err := c.History(context.Background(), "app", "apps", "configmap", 10*time.Second)
	if err == nil {
		t.Fatal("History: expected an error from a forbidden list")
	}

	if !IsForbidden(err) {
		t.Fatalf("IsForbidden(%v) = false, want true", err)
	}

	if IsForbidden(errors.New("configmaps is forbidden")) {
		t.Error("IsForbidden matched a plain error by its text")
	}
}

// TestClientHistory_LastRecordGoneBetweenListAndGet: when the last record
// History listed answers 404 to the read of its body, History lists again
// once. A release uninstalled meanwhile lists no record then and is absent,
// rather than failing the guard that called it. A release that still lists
// records, whose last one is gone again, is an error, as in nelm's
// GetRelease: reporting it absent would let Create adopt over its deployed
// revision.
func TestClientHistory_LastRecordGoneBetweenListAndGet(t *testing.T) {
	started := time.Date(2026, 9, 30, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		name string
		// listings: the revisions each listing returns, in order (the last
		// one repeats); every read of a body answers 404.
		listings [][]*helmrelease.Release
		wantErr  bool
	}{
		{
			name:     "uninstalled",
			listings: [][]*helmrelease.Release{{testRelease("app", 1, helmreleasecommon.StatusDeployed, started)}, {}},
		},
		{
			name: "an older deployed revision remains",
			listings: [][]*helmrelease.Release{{
				testRelease("app", 1, helmreleasecommon.StatusDeployed, started),
				testRelease("app", 2, helmreleasecommon.StatusFailed, started),
			}},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var (
				mu    sync.Mutex
				lists int
			)

			c := fakeAPIClient(t, func(w http.ResponseWriter, r *http.Request) {
				const list = "/api/v1/namespaces/apps/secrets"

				switch {
				case r.URL.Path == list && strings.Contains(r.Header.Get("Accept"), "as=PartialObjectMetadataList"):
					mu.Lock()
					listed := tt.listings[min(lists, len(tt.listings)-1)]
					lists++
					mu.Unlock()

					items := []any{}
					for _, rel := range listed {
						items = append(items, map[string]any{
							"kind":       "PartialObjectMetadata",
							"apiVersion": "meta.k8s.io/v1",
							"metadata": map[string]any{
								"name":      fmt.Sprintf("sh.helm.release.v1.%s.v%d", rel.Name, rel.Version),
								"namespace": rel.Namespace,
								"labels": map[string]string{
									"name": rel.Name, "owner": "helm", "status": string(rel.Info.Status), "version": fmt.Sprint(rel.Version),
								},
							},
						})
					}

					w.Header().Set("Content-Type", "application/json;as=PartialObjectMetadataList;g=meta.k8s.io;v=v1")
					_ = json.NewEncoder(w).Encode(map[string]any{
						"kind":       "PartialObjectMetadataList",
						"apiVersion": "meta.k8s.io/v1",
						"metadata":   map[string]any{},
						"items":      items,
					})
				case strings.HasPrefix(r.URL.Path, list+"/"):
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`))
				default:
					t.Errorf("unexpected API request %s %s (Accept: %s)", r.Method, r.URL.String(), r.Header.Get("Accept"))
					http.NotFound(w, r)
				}
			})

			got, err := c.History(context.Background(), "app", "apps", "secret", 10*time.Second)

			switch {
			case tt.wantErr:
				if !errors.Is(err, release.ErrReleaseNotFound) {
					t.Errorf("History = %+v, %v; want the not-found error of the last record", got, err)
				}
			case err != nil:
				t.Errorf("History: %v", err)
			case got.Exists() || *got != (ReleaseHistory{}):
				t.Errorf("History = %+v, want an absent release", *got)
			}

			mu.Lock()
			defer mu.Unlock()

			if lists != 2 {
				t.Errorf("History listed the records %d times, want 2 (once more after the 404)", lists)
			}
		})
	}
}

// TestClientHistory_MalformedRecordFailsTheRead: nelm v2.4.0 lists a
// release's revisions (BuildHistory, release storage Revisions) without
// skipping a storage object it cannot read: one whose version label is not
// a number fails the listing, with an error naming the object, which
// History returns and its callers turn into an error diagnostic. Nothing is
// logged for it, so the muted default logger drops nothing; nelm's
// "Skipped storage object" errors come from its other reads (GetRelease,
// the latest-revision and summary listings), which History does not make.
// nelm's own install lists the history the same way and fails alike.
func TestClientHistory_MalformedRecordFailsTheRead(t *testing.T) {
	meta := func(version string) map[string]any {
		return map[string]any{
			"name":      "sh.helm.release.v1.app.v" + version,
			"namespace": "apps",
			"labels":    map[string]string{"name": "app", "owner": "helm", "status": "deployed", "version": version},
		}
	}

	c := fakeAPIClient(t, func(w http.ResponseWriter, r *http.Request) {
		const list = "/api/v1/namespaces/apps/secrets"

		if r.URL.Path != list || !strings.Contains(r.Header.Get("Accept"), "as=PartialObjectMetadataList") {
			t.Errorf("unexpected API request %s %s (Accept: %s)", r.Method, r.URL.String(), r.Header.Get("Accept"))
			http.NotFound(w, r)

			return
		}

		w.Header().Set("Content-Type", "application/json;as=PartialObjectMetadataList;g=meta.k8s.io;v=v1")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"kind":       "PartialObjectMetadataList",
			"apiVersion": "meta.k8s.io/v1",
			"metadata":   map[string]any{},
			"items": []any{
				map[string]any{"kind": "PartialObjectMetadata", "apiVersion": "meta.k8s.io/v1", "metadata": meta("1")},
				map[string]any{"kind": "PartialObjectMetadata", "apiVersion": "meta.k8s.io/v1", "metadata": meta("x")},
			},
		})
	})

	got, err := c.History(context.Background(), "app", "apps", "secret", 10*time.Second)
	if err == nil || !strings.Contains(err.Error(), `"sh.helm.release.v1.app.vx"`) || !strings.Contains(err.Error(), `unparseable version label "x"`) {
		t.Errorf("History = %+v, %v; want an error naming the malformed storage object", got, err)
	}
}
