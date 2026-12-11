//go:build unix

package nelmclient

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/werf/logboek"
	"github.com/werf/nelm/v2/pkg/action"
	"golang.org/x/sys/unix"
)

// ociChartRegistry starts a fake OCI registry serving one Helm chart,
// charts/<name>:<version>, as `helm push` stores it: a manifest with the
// chart's config blob and its archive as the one layer.
func ociChartRegistry(t *testing.T, name, version string) *httptest.Server {
	t.Helper()

	digest := func(b []byte) string { return fmt.Sprintf("sha256:%x", sha256.Sum256(b)) }

	archive := chartArchive(t, name, version, "oci")
	config := fmt.Appendf(nil, `{"apiVersion":"v2","name":%q,"version":%q}`, name, version)

	manifest, err := json.Marshal(map[string]any{
		"schemaVersion": 2,
		"mediaType":     "application/vnd.oci.image.manifest.v1+json",
		"config": map[string]any{
			"mediaType": "application/vnd.cncf.helm.config.v1+json",
			"digest":    digest(config),
			"size":      len(config),
		},
		"layers": []any{map[string]any{
			"mediaType": "application/vnd.cncf.helm.chart.content.v1.tar+gzip",
			"digest":    digest(archive),
			"size":      len(archive),
		}},
	})
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}

	repo := "/v2/charts/" + name
	blobs := map[string][]byte{digest(config): config, digest(archive): archive}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serve := func(contentType string, body []byte) {
			w.Header().Set("Content-Type", contentType)
			w.Header().Set("Docker-Content-Digest", digest(body))
			w.Header().Set("Content-Length", fmt.Sprint(len(body)))

			if r.Method != http.MethodHead {
				_, _ = w.Write(body)
			}
		}

		switch p := r.URL.Path; {
		case p == "/v2/":
			w.WriteHeader(http.StatusOK)
		case p == repo+"/tags/list":
			serve("application/json", fmt.Appendf(nil, `{"name":"charts/%s","tags":[%q]}`, name, version))
		case p == repo+"/manifests/"+version || p == repo+"/manifests/"+digest(manifest):
			serve("application/vnd.oci.image.manifest.v1+json", manifest)
		case strings.HasPrefix(p, repo+"/blobs/") && blobs[strings.TrimPrefix(p, repo+"/blobs/")] != nil:
			serve("application/octet-stream", blobs[strings.TrimPrefix(p, repo+"/blobs/")])
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	return srv
}

// processOutput runs fn with the process's stdout and stderr (file
// descriptors 1 and 2, which logboek's default logger holds) redirected to
// pipes, and returns what reached each. fn must not start subtests or log
// through t: the testing package writes those to stdout too.
func processOutput(t *testing.T, fn func()) (string, string) {
	t.Helper()

	redirect := func(fd int) (restore func() string) {
		saved, err := unix.Dup(fd)
		if err != nil {
			t.Fatalf("dup fd %d: %v", fd, err)
		}

		r, w, err := os.Pipe()
		if err != nil {
			t.Fatalf("pipe: %v", err)
		}

		if err := unix.Dup2(int(w.Fd()), fd); err != nil {
			t.Fatalf("redirect fd %d: %v", fd, err)
		}

		read := make(chan string, 1)

		go func() {
			b, _ := io.ReadAll(r)
			read <- string(b)
		}()

		return func() string {
			_ = unix.Dup2(saved, fd)
			_ = unix.Close(saved)
			_ = w.Close()

			out := <-read
			_ = r.Close()

			return out
		}
	}

	restoreStdout := redirect(1)
	restoreStderr := redirect(2)

	func() {
		defer func() {
			if r := recover(); r != nil {
				restoreStderr()
				restoreStdout()
				panic(r)
			}
		}()

		fn()
	}()

	stderr := restoreStderr()
	stdout := restoreStdout()

	return stdout, stderr
}

// chartWithOCIDependency writes a chart directory locking the dependency
// app 1.0.0 from the ociChartRegistry at host, and returns its path. nelm
// caches built dependencies by the chart's lock file, so each call with a
// different generated gets a lock file of its own, which no build has
// cached yet (host, a test server's random port, keeps them apart between
// runs).
func chartWithOCIDependency(t *testing.T, host string, generated int) string {
	t.Helper()

	dependencies := "dependencies:\n- name: app\n  version: 1.0.0\n  repository: oci://" + host + "/charts\n"

	chart := filepath.Join(t.TempDir(), "parent")
	writeChartFiles(t, chart, map[string]string{
		"Chart.yaml": "apiVersion: v2\nname: parent\nversion: 0.1.0\n" + dependencies,
		// nelm builds no dependency of a chart without a lock file.
		"Chart.lock": dependencies + fmt.Sprintf("digest: sha256:0\ngenerated: \"2026-01-01T00:00:%02dZ\"\n", generated),
	})

	return chart
}

// TestActions_NelmOutputStaysOffTheProcessOutput is the regression test for
// nelm output escaping the provider's capture: nelm logs the digest it
// resolves an OCI chart's tag to ("Resolved chart ... to digest ..."),
// through its logger with the context it gets, and Plan, Install and
// chartRender once fetched the chart before that context carried
// captureCtx's logger, so the line went to logboek's default logger, the
// process's stdout, on every operation with an OCI chart. Helm's dependency
// build passes nelm no context at all, so an OCI dependency's line reaches
// the default logger whatever the provider does: Init mutes it.
//
// The first part unmutes the default logger, so that any output nelm sends
// there shows: a chart with an OCI dependency must print its line (the
// check can see a leak), and Plan, Install and an offline Template of an
// OCI chart must print nothing, their fetch logging into their capture.
// The second part, muted as Init leaves it, fetches the chart with the OCI
// dependency and must print nothing.
func TestActions_NelmOutputStaysOffTheProcessOutput(t *testing.T) {
	ctx := context.Background()

	if err := Init(ctx); err != nil {
		t.Fatalf("Init: %v", err)
	}

	c := NewClient(fakeKubeConfig(t))

	srv := ociChartRegistry(t, "app", "1.0.0")
	host := strings.TrimPrefix(srv.URL, "http://")

	// The nelm actions after the fetch fail at once, with what was captured
	// folded into their errors.
	stopped := errors.New("stopped after the chart fetch")

	origPlan, origInstall := releasePlanInstallAction, releaseInstallAction
	t.Cleanup(func() { releasePlanInstallAction, releaseInstallAction = origPlan, origInstall })

	releasePlanInstallAction = func(context.Context, string, string, action.ReleasePlanInstallOptions) (*action.PlanArtifact, error) {
		return nil, stopped
	}
	releaseInstallAction = func(context.Context, string, string, action.ReleaseInstallOptions) (*action.ReleaseInstallResultV1, error) {
		return nil, stopped
	}

	// fetchWithDependency fetches a new chart with the OCI dependency.
	fetchWithDependency := func(generated int) error {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()

		_, err := fetchChart(ctx, t.TempDir(), chartWithOCIDependency(t, host, generated), "", chartRepoOptions("", time.Minute), "", true)

		return err
	}

	spec := ReleaseSpec{Name: "app", Namespace: "default", Chart: "oci://" + host + "/charts/app", Version: "1.0.0"}

	ops := []struct {
		name string
		run  func() error
		// wantErr: the replaced nelm action's error; wantCaptured: the
		// error carries the captured resolution line (Plan captures
		// warnings only).
		wantErr, wantCaptured bool
	}{
		{name: "Plan", run: func() error { _, err := c.Plan(ctx, spec, time.Minute); return err }, wantErr: true},
		{name: "Install", run: func() error { return c.Install(ctx, spec, time.Minute) }, wantErr: true, wantCaptured: true},
		{name: "offline Template", run: func() error {
			_, err := NewClient(Config{}).Template(ctx, spec, TemplateOptions{}, time.Minute)
			return err
		}},
	}

	// Back to the state Init left for the second part, and for later tests.
	streams := logboek.DefaultLogger().Streams()
	initMuted := streams.IsMuted()

	restore := func() {
		if initMuted {
			streams.Mute()
		} else {
			streams.Unmute()
		}
	}
	t.Cleanup(restore)

	streams.Unmute()

	var precondErr error

	stdout, _ := processOutput(t, func() { precondErr = fetchWithDependency(1) })

	if precondErr != nil {
		t.Fatalf("precondition: fetch of a chart with an OCI dependency: %v", precondErr)
	}

	if !strings.Contains(stdout, "Resolved chart") {
		t.Fatalf("precondition: the unmuted default logger printed %q, want the OCI dependency's resolved digest", stdout)
	}

	for _, op := range ops {
		var err error

		stdout, stderr := processOutput(t, func() { err = op.run() })

		if stdout != "" || stderr != "" {
			t.Errorf("%s of an OCI chart: nelm wrote to the process output:\nstdout: %q\nstderr: %q", op.name, stdout, stderr)
		}

		if got := errors.Is(err, stopped); got != op.wantErr || !op.wantErr && err != nil {
			t.Errorf("%s of an OCI chart: err = %v, want the replaced action's error %v", op.name, err, op.wantErr)
		}

		if got := err != nil && strings.Contains(err.Error(), "Resolved chart"); got != op.wantCaptured {
			t.Errorf("%s of an OCI chart: err = %v, want the captured resolution line in it %v", op.name, err, op.wantCaptured)
		}
	}

	restore()

	var err error

	stdout, stderr := processOutput(t, func() { err = fetchWithDependency(2) })

	if err != nil {
		t.Errorf("fetch of a chart with an OCI dependency: %v", err)
	}

	if stdout != "" || stderr != "" {
		t.Errorf("fetch of a chart with an OCI dependency after Init: nelm wrote to the process output:\nstdout: %q\nstderr: %q", stdout, stderr)
	}
}

// TestChartRender_DependencyBuildStaysOffTheProcessOutput: nelm's chart
// render builds a chart directory's locked dependencies with a Helm
// dependency Manager whose Out is os.Stdout (RenderChart in nelm's
// pkg/chart/chart_render.go), which neither captureCtx nor the muted default
// logger covers: "Saving 1 charts", "Downloading app from repo ...". nelm
// builds only when its dependency cache has no entry for the chart's lock
// file, so fetchChart builds first, into that cache, with the output
// discarded (refuseWerfData), and nelm's render finds the build there.
//
// The control renders without the provider's build (buildDependencies
// false, without Template's stub chart type) and must print the build's
// lines, so the check can see a leak; the render as Render runs it, with
// nelm's own render and nothing stubbed, must print nothing. Muted, as
// Init leaves the default logger.
func TestChartRender_DependencyBuildStaysOffTheProcessOutput(t *testing.T) {
	ctx := context.Background()

	if err := Init(ctx); err != nil {
		t.Fatalf("Init: %v", err)
	}

	host := strings.TrimPrefix(ociChartRegistry(t, "app", "1.0.0").URL, "http://")

	// Offline: Render's configure adds the cluster connection only.
	c := NewClient(Config{})

	// render returns the kinds of the rendered objects: the dependency's
	// ConfigMap shows nelm rendered it.
	render := func(generated int, buildDependencies bool) (stdout, stderr string, kinds []string, err error) {
		spec := ReleaseSpec{Name: "app", Namespace: "default", Chart: chartWithOCIDependency(t, host, generated)}

		var result *action.ChartRenderResultV2

		stdout, stderr = processOutput(t, func() {
			result, err = c.chartRender(ctx, "nelm-test-", spec, time.Minute, buildDependencies, nil, func(*action.ChartRenderOptions) {})
		})

		if result != nil {
			for _, res := range result.Resources {
				kinds = append(kinds, res.Unstruct.GetKind())
			}
		}

		return stdout, stderr, kinds, err
	}

	stdout, _, _, err := render(3, false)
	if err != nil {
		t.Fatalf("precondition: render without the provider's dependency build: %v", err)
	}

	if !strings.Contains(stdout, "Saving 1 charts") {
		t.Fatalf("precondition: nelm's own dependency build printed %q, want Helm's \"Saving 1 charts\"", stdout)
	}

	stdout, stderr, kinds, err := render(4, true)
	if err != nil {
		t.Fatalf("render of a chart with an OCI dependency: %v", err)
	}

	if !slices.Equal(kinds, []string{"ConfigMap"}) {
		t.Errorf("render of a chart with an OCI dependency: rendered %v, want the dependency's ConfigMap", kinds)
	}

	if stdout != "" || stderr != "" {
		t.Errorf("render of a chart with an OCI dependency: nelm wrote to the process output:\nstdout: %q\nstderr: %q", stdout, stderr)
	}
}
