package nelmclient

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/werf/nelm/v2/pkg/action"
	"github.com/werf/nelm/v2/pkg/common"
	"github.com/werf/nelm/v2/pkg/resource"
	"github.com/werf/nelm/v2/pkg/resource/spec"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// pinsChart writes a chart whose patches.yaml render patch labels every
// object patched=yes, and whose ConfigMap carries a non-string annotation
// value (count: 3) next to a string one.
func pinsChart(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()

	files := map[string]string{
		"Chart.yaml":   "apiVersion: v2\nname: pins\nversion: 1.0.0\n",
		"patches.yaml": "renderPatches:\n  - patch: '.metadata.labels.patched = \"yes\"'\n",
		"templates/configmap.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: pins\n" +
			"  annotations:\n    keep: \"kept\"\n    count: 3\ndata:\n  k: v\n",
	}

	for name, content := range files {
		path := filepath.Join(dir, name)

		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", name, err)
		}

		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}

	return dir
}

// TestRender_PinsNelmV1Behavior renders a chart through the render options
// every Render and Template shares (renderOptions) and checks what the pins
// do, not only that they are set: a chart's patches.yaml is an ordinary file
// (DefaultPatchesDisable), and a non-string annotation value is dropped
// rather than failing the render (DropInvalidAnnotationsAndLabels), as with
// nelm v1. Each pin is also turned off once, to prove the chart exercises
// it.
func TestRender_PinsNelmV1Behavior(t *testing.T) {
	ctx := context.Background()

	if err := Init(ctx); err != nil {
		t.Fatalf("Init: %v", err)
	}

	isolateHome(t)

	c := NewClient(Config{})
	spec := ReleaseSpec{Name: "pins", Namespace: "default", Chart: pinsChart(t)}

	render := func(t *testing.T, override func(o *action.ChartRenderOptions)) (*unstructured.Unstructured, error) {
		t.Helper()

		result, err := c.chartRender(ctx, "nelm-pins-", spec, time.Minute, false, nil, func(o *action.ChartRenderOptions) {
			o.LocalKubeVersion = normalizeKubeVersion("")
			if override != nil {
				override(o)
			}
		})
		if err != nil {
			return nil, err
		}

		for _, res := range result.Resources {
			if res != nil && res.Unstruct != nil && res.Unstruct.GetKind() == "ConfigMap" {
				return res.Unstruct, nil
			}
		}

		t.Fatalf("no ConfigMap among %d rendered objects", len(result.Resources))

		return nil, nil
	}

	t.Run("pinned", func(t *testing.T) {
		cm, err := render(t, nil)
		if err != nil {
			t.Fatalf("render with the provider's options: %v", err)
		}

		if got, ok := cm.GetLabels()["patched"]; ok {
			t.Errorf("label patched = %q: the chart's patches.yaml was applied", got)
		}

		annotations := cm.GetAnnotations()
		if _, ok := annotations["count"]; ok {
			t.Errorf("annotations = %v: the non-string count annotation was kept", annotations)
		}

		if annotations["keep"] != "kept" {
			t.Errorf("annotations = %v: the string keep annotation was dropped too", annotations)
		}
	})

	t.Run("patches.yaml applies without DefaultPatchesDisable", func(t *testing.T) {
		cm, err := render(t, func(o *action.ChartRenderOptions) { o.DefaultPatchesDisable = false })
		if err != nil {
			t.Fatalf("render: %v", err)
		}

		if got := cm.GetLabels()["patched"]; got != "yes" {
			t.Errorf("label patched = %q, want yes: the chart's patches.yaml no longer patches, so the pinned case proves nothing", got)
		}
	})

	t.Run("non-string annotation fails without DropInvalidAnnotationsAndLabels", func(t *testing.T) {
		if _, err := render(t, func(o *action.ChartRenderOptions) { o.DropInvalidAnnotationsAndLabels = false }); err == nil {
			t.Error("render succeeded: nelm accepts the non-string annotation, so the pinned case proves nothing")
		}
	})
}

// TestPlan_NoResourceValidation checks that the validation options Plan and
// Install give nelm skip its built-in schema validation, which nelm v1 did
// not have: a ConfigMap whose data value is a number (the API server's
// concern, not the provider's) passes resource.ValidateLocal, the check
// ReleasePlanInstall and ReleaseInstall run before planning. With
// NoResourceValidation off the same object fails, which proves the object
// exercises the validation.
func TestPlan_NoResourceValidation(t *testing.T) {
	ctx := context.Background()

	if err := Init(ctx); err != nil {
		t.Fatalf("Init: %v", err)
	}

	obj := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "v1",
		"kind":       "ConfigMap",
		"metadata":   map[string]interface{}{"name": "invalid"},
		"data":       map[string]interface{}{"replicas": int64(3)},
	}}

	res, err := resource.NewInstallableResource(ctx,
		spec.NewResourceSpec(obj, "default", spec.ResourceSpecOptions{StoreAs: common.StoreAsRegular}),
		nil, "default", resource.InstallableResourceOptions{},
	)
	if err != nil {
		t.Fatalf("installable resource: %v", err)
	}

	c := NewClient(Config{})
	releaseSpec := ReleaseSpec{Name: "app", Namespace: "default"}
	repo := chartRepoOptions("", time.Minute)

	for name, opts := range map[string]common.ResourceValidationOptions{
		"plan":    c.planInstallOptions(releaseSpec, "/chart", repo, common.ValuesOptions{}, "", t.TempDir(), time.Minute).ResourceValidationOptions,
		"install": c.installOptions(releaseSpec, "/chart", repo, common.ValuesOptions{}, "", t.TempDir(), time.Minute).ResourceValidationOptions,
	} {
		if err := resource.ValidateLocal(ctx, "default", []*resource.InstallableResource{res}, opts); err != nil {
			t.Errorf("%s: ValidateLocal with the provider's options: %v", name, err)
		}

		opts.NoResourceValidation = false

		err := resource.ValidateLocal(ctx, "default", []*resource.InstallableResource{res}, opts)
		t.Logf("%s: ValidateLocal with validation on: %v", name, err)

		if err == nil || !strings.Contains(err.Error(), "validate resource schemas") {
			t.Errorf("%s: ValidateLocal with validation on = %v, want a schema error: the object no longer exercises the validation", name, err)
		}
	}
}
