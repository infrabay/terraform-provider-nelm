package planconv

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/werf/nelm/v2/pkg/resource"
)

// TestNormalize_SecretRedactedDespiteSensitiveFalse is the regression test for
// the werf.io/sensitive:"false" leak: a core/v1 Secret carrying that opt-out
// annotation must STILL be redacted. Unlike nelm's ephemeral CLI diff, this
// provider persists the normalized resources map into durable
// terraform.tfstate and prints it in `terraform plan` output, so honoring an
// in-chart opt-out would write trivially-decodable base64 credentials to
// durable state.
//
// The object is hand-built (not a captured-live golden) on purpose: this
// exercises redaction policy, not server-side-defaulting normalization.
func TestNormalize_SecretRedactedDespiteSensitiveFalse(t *testing.T) {
	const secretVal = "c3VwZXItc2VjcmV0LXBhc3N3b3Jk" // base64("super-secret-password"), fake; gitleaks:allow

	obj := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata": map[string]interface{}{
			"name":        "db",
			"annotations": map[string]interface{}{"werf.io/sensitive": "false"},
		},
		"data": map[string]interface{}{"password": secretVal},
	}}

	got, err := NormalizeUnstructured(obj, nil)
	if err != nil {
		t.Fatalf("NormalizeUnstructured: %v", err)
	}

	if strings.Contains(got, secretVal) {
		t.Fatalf("Secret data leaked in cleartext despite the redaction override: %s", got)
	}
	if strings.Contains(got, "super-secret") {
		t.Fatalf("decoded Secret data leaked: %s", got)
	}
	if !strings.Contains(got, "hidden") || !strings.Contains(got, "sensitive bytes") {
		t.Fatalf("expected a deterministic hidden-bytes placeholder, got: %s", got)
	}
}

// TestNormalize_SecretCustomSensitivePathsUnioned checks that a Secret's
// unconditional data/stringData redaction is UNIONED with (not replaced by) an
// explicit werf.io/sensitive-paths annotation: both the Secret data and the
// custom non-data path must be redacted. Regression guard for a Secret
// short-circuit that bypassed GetSensitiveInfo's custom paths entirely.
func TestNormalize_SecretCustomSensitivePathsUnioned(t *testing.T) {
	const dataVal = "cGFzc3dvcmQ="              // base64("password")
	const tokenVal = "super-secret-token-value" // redacted via custom path

	obj := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata": map[string]interface{}{
			"name": "db",
			"annotations": map[string]interface{}{
				"werf.io/sensitive-paths": "metadata.annotations.token",
				"token":                   tokenVal,
			},
		},
		"data": map[string]interface{}{"password": dataVal},
	}}

	got, err := NormalizeUnstructured(obj, nil)
	if err != nil {
		t.Fatalf("NormalizeUnstructured: %v", err)
	}

	if strings.Contains(got, dataVal) {
		t.Fatalf("Secret data leaked despite the union redaction: %s", got)
	}
	if strings.Contains(got, tokenVal) {
		t.Fatalf("custom werf.io/sensitive-paths field leaked (union dropped the custom path): %s", got)
	}
}

// TestNormalize_MalformedSensitiveAnnotationsDoNotPanic guards the recover in
// NormalizeUnstructured: a LIVE object (which bypasses nelm's chart-time
// validation) carrying a malformed werf.io/sensitive or werf.io/sensitive-paths
// annotation must yield an error, not panic and crash the provider plugin.
func TestNormalize_MalformedSensitiveAnnotationsDoNotPanic(t *testing.T) {
	cases := map[string]map[string]interface{}{
		"non-bool werf.io/sensitive": {"werf.io/sensitive": "definitely"},
		"malformed sensitive-paths":  {"werf.io/sensitive-paths": "[[[not-a-jsonpath"},
	}

	for name, annos := range cases {
		annos := annos
		t.Run(name, func(t *testing.T) {
			obj := &unstructured.Unstructured{Object: map[string]interface{}{
				"apiVersion": "v1",
				"kind":       "ConfigMap",
				"metadata":   map[string]interface{}{"name": "x", "annotations": annos},
				"data":       map[string]interface{}{"k": "v"},
			}}

			// Must not panic.
			_, err := NormalizeUnstructured(obj, nil)
			if err == nil {
				t.Fatalf("expected an error for a malformed sensitivity annotation, got nil")
			}
			if !strings.Contains(err.Error(), "recovered from a panic") {
				t.Fatalf("expected a recovered-panic error, got: %v", err)
			}
		})
	}
}

// TestNormalize_RedactionKeepsNelmV1Answers pins the redaction to nelm v1's
// default answers, which nelm v2 changed: nelm v2's GetSensitiveInfo answers
// werf.io/sensitive: "true" and the default Secret with data.*/stringData.*
// (nelm v1 did so only under its NELM_FEAT_PREVIEW_V2 and
// NELM_FEAT_FIELD_SENSITIVE feature gates, and answered HideAll). Passed
// straight through, that exposes an annotated CR's spec in cleartext and
// redacts Secret data twice (a placeholder of a placeholder).
func TestNormalize_RedactionKeepsNelmV1Answers(t *testing.T) {
	const (
		secretData = "c3VwZXItc2VjcmV0" // base64("super-secret"), 16 bytes
		crPassword = "grafana-db-pass-XYZ"
		token      = "custom-path-token"
	)

	objs := map[string]*unstructured.Unstructured{
		"plain Secret": {Object: map[string]interface{}{
			"apiVersion": "v1",
			"kind":       "Secret",
			"metadata":   map[string]interface{}{"name": "db"},
			"data":       map[string]interface{}{"password": secretData},
		}},
		"Secret with sensitive-paths": {Object: map[string]interface{}{
			"apiVersion": "v1",
			"kind":       "Secret",
			"metadata": map[string]interface{}{
				"name": "db",
				"annotations": map[string]interface{}{
					"werf.io/sensitive-paths": "metadata.annotations.token",
					"token":                   token,
				},
			},
			"data": map[string]interface{}{"password": secretData},
		}},
		"werf.io/sensitive CR": {Object: map[string]interface{}{
			"apiVersion": "grafana.integreatly.org/v1beta1",
			"kind":       "GrafanaDatasource",
			"metadata": map[string]interface{}{
				"name":        "pg",
				"annotations": map[string]interface{}{"werf.io/sensitive": "true"},
			},
			"spec": map[string]interface{}{
				"datasource": map[string]interface{}{
					"secureJsonData": map[string]interface{}{"password": crPassword},
				},
			},
		}},
		"ConfigMap with sensitive-paths": {Object: map[string]interface{}{
			"apiVersion": "v1",
			"kind":       "ConfigMap",
			"metadata": map[string]interface{}{
				"name":        "cfg",
				"annotations": map[string]interface{}{"werf.io/sensitive-paths": "data.token"},
			},
			"data": map[string]interface{}{"token": token, "plain": "visible"},
		}},
	}

	normalizeAll := func(t *testing.T) map[string]string {
		t.Helper()

		out := make(map[string]string, len(objs))

		for name, obj := range objs {
			got, err := NormalizeUnstructured(obj, nil)
			if err != nil {
				t.Fatalf("NormalizeUnstructured(%s): %v", name, err)
			}

			out[name] = got
		}

		return out
	}

	// Precondition: nelm's own answers are the field-level ones this test
	// guards against, or it proves nothing.
	crInfo := resource.GetSensitiveInfo(schema.GroupKind{Group: "grafana.integreatly.org", Kind: "GrafanaDatasource"},
		map[string]string{"werf.io/sensitive": "true"})
	if !slices.Equal(crInfo.SensitivePaths, []string{"data.*", "stringData.*"}) {
		t.Fatalf("precondition: nelm answers werf.io/sensitive=true with %q, want data.*/stringData.*; has nelm changed its answers again?", crInfo.SensitivePaths)
	}

	got := normalizeAll(t)

	for name, out := range got {
		for _, secret := range []string{secretData, crPassword, token} {
			if strings.Contains(out, secret) {
				t.Errorf("%s: %q leaked: %s", name, secret, out)
			}
		}
	}

	if !strings.Contains(got["plain Secret"], "hidden 16 sensitive bytes") {
		t.Errorf("plain Secret: want a single-redaction placeholder of the 16-byte value, got: %s", got["plain Secret"])
	}

	if strings.Contains(got["werf.io/sensitive CR"], "secureJsonData") {
		t.Errorf("werf.io/sensitive CR: want the whole-object HideAll skeleton, got: %s", got["werf.io/sensitive CR"])
	}

	if !strings.Contains(got["ConfigMap with sensitive-paths"], "visible") {
		t.Errorf("ConfigMap with sensitive-paths: want the fields outside werf.io/sensitive-paths visible, got: %s", got["ConfigMap with sensitive-paths"])
	}
}

// TestNormalize_LegacySensitiveSpellingsStillRedact pins nelm v1's recognition
// of the sensitivity annotations. nelm v1's key patterns left the dot
// unescaped, so werf-io/sensitive and werf-io/sensitive-paths redacted like
// the werf.io spellings; nelm v2 ignores them. Without the provider's fold an
// object redacted before the upgrade is printed in plan output and stored in
// state after it.
func TestNormalize_LegacySensitiveSpellingsStillRedact(t *testing.T) {
	const (
		crPassword = "grafana-db-pass-XYZ"
		token      = "legacy-path-token"
		other      = "second-path-value"
	)

	// Precondition: nelm v2 itself ignores the dashed spellings, or this test
	// proves nothing.
	if info := resource.GetSensitiveInfo(schema.GroupKind{Kind: "ConfigMap"},
		map[string]string{"werf-io/sensitive": "true", "werf-io/sensitive-paths": "data.token"}); info.IsSensitive {
		t.Fatalf("precondition: nelm now recognises werf-io/sensitive itself (%+v); the fold may be redundant", info)
	}

	cr := func(annos map[string]interface{}) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]interface{}{
			"apiVersion": "grafana.integreatly.org/v1beta1",
			"kind":       "GrafanaDatasource",
			"metadata":   map[string]interface{}{"name": "pg", "annotations": annos},
			"spec": map[string]interface{}{
				"datasource": map[string]interface{}{
					"secureJsonData": map[string]interface{}{"password": crPassword},
				},
			},
		}}
	}

	configMap := func(annos map[string]interface{}) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]interface{}{
			"apiVersion": "v1",
			"kind":       "ConfigMap",
			"metadata":   map[string]interface{}{"name": "cfg", "annotations": annos},
			"data":       map[string]interface{}{"token": token, "other": other, "plain": "visible"},
		}}
	}

	normalize := func(t *testing.T, obj *unstructured.Unstructured) string {
		t.Helper()

		got, err := NormalizeUnstructured(obj, nil)
		if err != nil {
			t.Fatalf("NormalizeUnstructured: %v", err)
		}

		return got
	}

	t.Run("whole object", func(t *testing.T) {
		for _, key := range []string{"werf-io/sensitive", "werfXio/sensitive"} {
			got := normalize(t, cr(map[string]interface{}{key: "true"}))
			if strings.Contains(got, crPassword) || strings.Contains(got, "secureJsonData") {
				t.Errorf("%s: want the whole-object HideAll skeleton, got: %s", key, got)
			}
		}
	})

	t.Run("whole object, opt-out on the other spelling fails closed", func(t *testing.T) {
		got := normalize(t, cr(map[string]interface{}{"werf.io/sensitive": "false", "werf-io/sensitive": "true"}))
		if strings.Contains(got, crPassword) {
			t.Errorf("one spelling's opt-out unredacted the object: %s", got)
		}
	})

	t.Run("whole object, false stays visible", func(t *testing.T) {
		got := normalize(t, cr(map[string]interface{}{"werf-io/sensitive": "false"}))
		if !strings.Contains(got, crPassword) {
			t.Errorf("werf-io/sensitive: \"false\" redacted the object: %s", got)
		}
	})

	t.Run("sensitive paths", func(t *testing.T) {
		got := normalize(t, configMap(map[string]interface{}{"werf-io/sensitive-paths": "data.token"}))
		if strings.Contains(got, token) {
			t.Errorf("werf-io/sensitive-paths field leaked: %s", got)
		}
		if !strings.Contains(got, "visible") || !strings.Contains(got, other) {
			t.Errorf("want the fields outside werf-io/sensitive-paths visible, got: %s", got)
		}
	})

	t.Run("sensitive paths on both spellings are unioned", func(t *testing.T) {
		got := normalize(t, configMap(map[string]interface{}{
			"werf.io/sensitive-paths": "data.token",
			"werf-io/sensitive-paths": "data.other",
		}))
		if strings.Contains(got, token) || strings.Contains(got, other) {
			t.Errorf("a path from one of the two spellings leaked: %s", got)
		}
		if !strings.Contains(got, "visible") {
			t.Errorf("want data.plain visible, got: %s", got)
		}
	})

	t.Run("malformed legacy value errors like nelm v1", func(t *testing.T) {
		if _, err := NormalizeUnstructured(cr(map[string]interface{}{"werf-io/sensitive": "definitely"}), nil); err == nil {
			t.Errorf("want an error for a non-boolean werf-io/sensitive value, got nil")
		}
	})
}

// TestLegacySensitiveAnnotations_Fold checks the key fold itself: canonical
// keys pass through untouched, other spellings are replaced, and escaped
// commas in a path survive the union.
func TestLegacySensitiveAnnotations_Fold(t *testing.T) {
	canonical := map[string]string{"werf.io/sensitive": "true", "werf.io/sensitive-paths": `data.a\,b`, "x": "y"}
	if got := legacySensitiveAnnotations(canonical); !reflect.DeepEqual(got, canonical) {
		t.Errorf("canonical keys: got %v, want them unchanged", got)
	}

	got := legacySensitiveAnnotations(map[string]string{
		"werf-io/sensitive":       "false",
		"werf.io/sensitive-paths": `data.a\,b, data.c`,
		"werf_io/sensitive-paths": "data.c,data.d",
		"x":                       "y",
	})
	want := map[string]string{
		"werf.io/sensitive":       "false",
		"werf.io/sensitive-paths": `data.a\,b,data.c,data.d`,
		"x":                       "y",
	}

	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}

	if paths := resource.ParseSensitivePaths(got["werf.io/sensitive-paths"]); !slices.Equal(paths, []string{"data.a,b", "data.c", "data.d"}) {
		t.Errorf("paths after the fold = %q", paths)
	}
}
