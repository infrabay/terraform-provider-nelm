package provider

import (
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/infrabay/terraform-provider-nelm/internal/nelmclient"
)

const failedDeleteNoWaitSummary = "nelm_release: a failed deploy with wait = false can crash the provider"

// failedDeleteCases are annotation sets with whether failedDeleteCandidate
// should report them.
var failedDeleteCases = []struct {
	name        string
	annotations map[string]string
	want        bool
}{
	{"no annotations", nil, false},
	{"hook, hook-failed", map[string]string{
		"helm.sh/hook": "post-install", "helm.sh/hook-delete-policy": "hook-failed",
	}, true},
	{"hook, hook-failed in a list", map[string]string{
		"helm.sh/hook": "pre-upgrade", "helm.sh/hook-delete-policy": "before-hook-creation, hook-failed",
	}, true},
	{"hook, hook-succeeded only", map[string]string{
		"helm.sh/hook": "post-install", "helm.sh/hook-delete-policy": "hook-succeeded",
	}, false},
	{"hook without a delete policy (before-hook-creation by default)", map[string]string{
		"helm.sh/hook": "post-install",
	}, false},
	// werf.io/delete-policy replaces helm.sh/hook-delete-policy on a hook.
	{"hook, werf.io/delete-policy overrides hook-failed", map[string]string{
		"helm.sh/hook": "post-install", "helm.sh/hook-delete-policy": "hook-failed", "werf.io/delete-policy": "succeeded",
	}, false},
	{"hook, werf.io/delete-policy failed", map[string]string{
		"helm.sh/hook": "post-install", "werf.io/delete-policy": "failed",
	}, true},
	// helm.sh/hook-delete-policy means nothing on a regular object.
	{"regular object, hook-failed", map[string]string{
		"helm.sh/hook-delete-policy": "hook-failed",
	}, false},
	{"regular object, werf.io/delete-policy with failed", map[string]string{
		"werf.io/delete-policy": "before-creation,failed",
	}, true},
	{"regular object, werf.io/delete-policy without failed", map[string]string{
		"werf.io/delete-policy": "before-creation",
	}, false},
	// An empty werf.io/delete-policy still replaces the hook's policy.
	{"hook, empty werf.io/delete-policy overrides hook-failed", map[string]string{
		"helm.sh/hook": "post-install", "helm.sh/hook-delete-policy": "hook-failed", "werf.io/delete-policy": "",
	}, false},
	{"hook, hook-failed with spaces", map[string]string{
		"helm.sh/hook": "post-install", "helm.sh/hook-delete-policy": " hook-failed ",
	}, true},
	// Deleted on success too: the delete keeps the readiness check that
	// the failure cleanup looks up, so werf/nelm#848 cannot hit it.
	{"hook, hook-succeeded and hook-failed", map[string]string{
		"helm.sh/hook": "post-install", "helm.sh/hook-delete-policy": "hook-succeeded,hook-failed",
	}, false},
	{"regular object, werf.io/delete-policy succeeded and failed", map[string]string{
		"werf.io/delete-policy": "failed, succeeded",
	}, false},
	// Hooks a deploy never runs cannot fail one.
	{"test hook, hook-failed", map[string]string{
		"helm.sh/hook": "test", "helm.sh/hook-delete-policy": "hook-failed",
	}, false},
	{"delete hooks, hook-failed", map[string]string{
		"helm.sh/hook": "pre-delete,post-delete", "helm.sh/hook-delete-policy": "hook-failed",
	}, false},
	{"test and post-install hook, hook-failed", map[string]string{
		"helm.sh/hook": "test, post-install", "helm.sh/hook-delete-policy": "hook-failed",
	}, true},
	{"post-rollback hook, hook-failed (auto_rollback)", map[string]string{
		"helm.sh/hook": "post-rollback", "helm.sh/hook-delete-policy": "hook-failed",
	}, true},
	// werf.io/deploy-on takes precedence over helm.sh/hook.
	{"test hook deployed on post-install, hook-failed", map[string]string{
		"helm.sh/hook": "test", "werf.io/deploy-on": "post-install", "helm.sh/hook-delete-policy": "hook-failed",
	}, true},
	// Nelm tracks neither: the failure cleanup never looks the check up.
	{"hook-failed, NonBlocking", map[string]string{
		"helm.sh/hook": "post-install", "helm.sh/hook-delete-policy": "hook-failed",
		"werf.io/track-termination-mode": "NonBlocking",
	}, false},
	{"hook-failed, resource-policy keep", map[string]string{
		"helm.sh/hook": "post-install", "helm.sh/hook-delete-policy": "hook-failed",
		"helm.sh/resource-policy": "keep",
	}, false},
}

func TestFailedDeleteCandidate(t *testing.T) {
	for _, tt := range failedDeleteCases {
		obj := hookFailedJob()
		obj.SetAnnotations(tt.annotations)

		if got := isFailedDeleteCandidate(obj); got != tt.want {
			t.Errorf("%s: failedDeleteCandidate = %v, want %v", tt.name, got, tt.want)
		}
	}

	// Nelm never tracks a CustomResourceDefinition's readiness, so its
	// failure cleanup never looks a check up for one.
	crd := hookFailedJob()
	crd.SetAPIVersion("apiextensions.k8s.io/v1")
	crd.SetKind("CustomResourceDefinition")
	crd.SetName("widgets.example.com")

	if isFailedDeleteCandidate(crd) {
		t.Errorf("hook-failed CustomResourceDefinition: failedDeleteCandidate = true, want false")
	}
}

// isFailedDeleteCandidate reports whether failedDeleteCandidates names obj
// when the chart renders obj and others into the release namespace
// "default".
func isFailedDeleteCandidate(obj *unstructured.Unstructured, others ...*unstructured.Unstructured) bool {
	names := failedDeleteCandidates(append([]*unstructured.Unstructured{obj}, others...), "default")

	return slices.Contains(names, obj.GetKind()+"/"+obj.GetName())
}

// TestFailedDeleteCandidate_ResolvesDependenciesAgainstTheChart: Nelm
// resolves a dependency with external=auto against the release's other
// objects. One the chart renders is internal and needs no version; without
// a match it is external, a version is required, and Nelm refuses the
// object. Checked alone, the object with an internal dependency would look
// refused and would not be reported, while the deploy accepts it and
// werf/nelm#848 can crash it.
func TestFailedDeleteCandidate_ResolvesDependenciesAgainstTheChart(t *testing.T) {
	web := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata":   map[string]any{"name": "web"},
	}}

	for _, tt := range []struct {
		name, key, value string
	}{
		{"deploy dependency", "werf.io/deploy-dependency-web", "state=ready,kind=Deployment,name=web,external=auto"},
		{"delete dependency", "werf.io/delete-dependency-web", "state=absent,kind=Deployment,name=web,external=auto"},
	} {
		job := hookFailedJob()
		annotations := job.GetAnnotations()
		annotations[tt.key] = tt.value
		job.SetAnnotations(annotations)

		if !isFailedDeleteCandidate(job, web) {
			t.Errorf("%s on an object the chart renders: failedDeleteCandidate = false, want true", tt.name)
		}

		if isFailedDeleteCandidate(job) {
			t.Errorf("%s without a version on an object the chart does not render: failedDeleteCandidate = true, want false (Nelm refuses it)", tt.name)
		}
	}
}

// TestFailedDeleteCandidate_LeavesObjectAlone: the render ModifyPlan checks
// is the one it plans "resources" from, so the check must not modify it.
// Nelm's NewResourceSpec clears a namespace equal to the release's on a copy
// of the object; this fails if a Nelm bump makes it work in place.
func TestFailedDeleteCandidate_LeavesObjectAlone(t *testing.T) {
	obj := hookFailedJob()
	obj.SetNamespace("default")
	want := obj.DeepCopy()

	failedDeleteCandidates([]*unstructured.Unstructured{obj}, "default")

	if !equality.Semantic.DeepEqual(obj, want) {
		t.Errorf("failedDeleteCandidate modified the object: %v, want %v", obj.Object, want.Object)
	}
}

// TestFailedDeleteNoWaitWarning_ScrubsSensitive: an object name built from a
// set_sensitive value does not reach the warning.
func TestFailedDeleteNoWaitWarning_ScrubsSensitive(t *testing.T) {
	job := hookFailedJob()
	job.SetName("notify-s3cr3t")

	scrub := func(s string) string { return strings.ReplaceAll(s, "s3cr3t", "(sensitive value)") }

	diags := failedDeleteNoWaitWarning([]*unstructured.Unstructured{job}, "default", scrub)
	if len(diags) != 1 {
		t.Fatalf("diags = %v, want one warning", diags)
	}

	if d := diags[0].Detail(); strings.Contains(d, "s3cr3t") || !strings.Contains(d, "Job/notify-(sensitive value)") {
		t.Errorf("detail %q: want the name with the sensitive value scrubbed", d)
	}
}

// hookFailedJob is a post-install hook Job Nelm deletes when the deploy
// fails: the object werf/nelm#848 panics on with final tracking disabled.
func hookFailedJob() *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "batch/v1",
		"kind":       "Job",
		"metadata": map[string]any{
			"name": "my-release-notify",
			"annotations": map[string]any{
				"helm.sh/hook":               "post-install,post-upgrade",
				"helm.sh/hook-delete-policy": "before-hook-creation,hook-failed",
			},
		},
	}}
}

// TestModifyPlan_FailedDeleteNoWaitWarns: a deploy with wait = false whose
// chart renders a hook-failed hook warns about werf/nelm#848 and names the
// object; with wait = true it does not.
func TestModifyPlan_FailedDeleteNoWaitWarns(t *testing.T) {
	render := append(renderedObjects(), hookFailedJob())

	for _, wait := range []bool{false, true} {
		client := &fakeReleaseClient{
			renderObjs: render,
			planResult: &nelmclient.PlanResult{DeployType: nelmclient.DeployTypeInitial, Changes: installCreateChanges()},
		}

		model := plannedCreateModel()
		model.Wait = types.BoolValue(wait)

		resp := runModifyPlan(t, client, model, nil)
		if resp.Diagnostics.HasError() {
			t.Fatalf("wait = %v: unexpected errors: %v", wait, resp.Diagnostics)
		}

		warned := findDiag(resp.Diagnostics, diag.SeverityWarning, failedDeleteNoWaitSummary)

		if wait {
			if warned != nil {
				t.Errorf("wait = true: unexpected warning %q", warned.Summary())
			}

			continue
		}

		if warned == nil {
			t.Fatalf("wait = false: no %q warning in %v", failedDeleteNoWaitSummary, diagSummaries(resp.Diagnostics, diag.SeverityWarning))
		}

		if !strings.Contains(warned.Detail(), "Job/my-release-notify") || strings.Contains(warned.Detail(), "ConfigMap/") {
			t.Errorf("warning detail %q must name the hook Job and only it", warned.Detail())
		}
	}
}

// TestModifyPlan_FailedDeleteNoWaitWarnsOnRetry: an update plan that
// deploys (here the retry of a failed release) warns.
func TestModifyPlan_FailedDeleteNoWaitWarnsOnRetry(t *testing.T) {
	render := append(renderedObjects(), hookFailedJob())

	installed := map[string]attr.Value{}
	for key, value := range renderedMap(t, render) {
		installed[key] = types.StringValue(value)
	}

	prior := appliedModel(1, "failed")
	prior.Wait = types.BoolValue(false)
	prior.Resources = types.MapValueMust(types.StringType, installed)

	client := &fakeReleaseClient{
		renderObjs: render,
		planResult: &nelmclient.PlanResult{DeployType: nelmclient.DeployTypeUpgrade},
	}

	resp := runModifyPlan(t, client, prior, &prior)
	if resp.Diagnostics.HasError() {
		t.Fatalf("unexpected errors: %v", resp.Diagnostics)
	}

	if findDiag(resp.Diagnostics, diag.SeverityWarning, failedDeleteNoWaitSummary) == nil {
		t.Errorf("no %q warning in %v", failedDeleteNoWaitSummary, diagSummaries(resp.Diagnostics, diag.SeverityWarning))
	}
}

// TestModifyPlan_FailedDeleteNoWaitQuietWithoutDeploy: an update plan that
// changes nothing runs no deploy, so it cannot fail and does not warn.
func TestModifyPlan_FailedDeleteNoWaitQuietWithoutDeploy(t *testing.T) {
	render := append(renderedObjects(), hookFailedJob())

	installed := map[string]attr.Value{}
	for key, value := range renderedMap(t, render) {
		installed[key] = types.StringValue(value)
	}

	prior := appliedModel(1, "deployed")
	prior.Wait = types.BoolValue(false)
	prior.Resources = types.MapValueMust(types.StringType, installed)

	client := &fakeReleaseClient{
		renderObjs: render,
		planResult: &nelmclient.PlanResult{DeployType: nelmclient.DeployTypeUpgrade},
	}

	resp := runModifyPlan(t, client, prior, &prior)
	if resp.Diagnostics.HasError() {
		t.Fatalf("unexpected errors: %v", resp.Diagnostics)
	}

	if d := findDiag(resp.Diagnostics, diag.SeverityWarning, failedDeleteNoWaitSummary); d != nil {
		t.Errorf("no-op plan warned: %q", d.Detail())
	}
}

// TestModifyPlan_FailedDeleteNoWaitWarnsWhenDegraded: plans that compute
// "resources" at apply still deploy, so they warn too: a create over a live
// release (adopt_existing, or a release a failed install left behind) and a
// chart whose renders disagree on the set of objects.
func TestModifyPlan_FailedDeleteNoWaitWarnsWhenDegraded(t *testing.T) {
	t.Run("live release", func(t *testing.T) {
		client := &fakeReleaseClient{
			renderObjs: append(renderedObjects(), hookFailedJob()),
			planResult: &nelmclient.PlanResult{DeployType: nelmclient.DeployTypeUpgrade},
		}

		model := plannedCreateModel()
		model.Wait = types.BoolValue(false)
		model.AdoptExisting = types.BoolValue(true)

		resp := runModifyPlan(t, client, model, nil)
		if resp.Diagnostics.HasError() {
			t.Fatalf("unexpected errors: %v", resp.Diagnostics)
		}

		if findDiag(resp.Diagnostics, diag.SeverityWarning, failedDeleteNoWaitSummary) == nil {
			t.Errorf("no %q warning in %v", failedDeleteNoWaitSummary, diagSummaries(resp.Diagnostics, diag.SeverityWarning))
		}
	})

	t.Run("unstable render", func(t *testing.T) {
		renders := 0
		client := &fakeReleaseClient{
			renderFn: func() []*unstructured.Unstructured {
				renders++
				objs := append(renderedObjects(), hookFailedJob())

				if renders%2 == 0 {
					return objs[1:]
				}

				return objs
			},
			planResult: &nelmclient.PlanResult{DeployType: nelmclient.DeployTypeInitial, Changes: installCreateChanges()},
		}

		model := plannedCreateModel()
		model.Wait = types.BoolValue(false)

		resp := runModifyPlan(t, client, model, nil)
		if resp.Diagnostics.HasError() {
			t.Fatalf("unexpected errors: %v", resp.Diagnostics)
		}

		warnings := diagSummaries(resp.Diagnostics, diag.SeverityWarning)
		if findDiag(resp.Diagnostics, diag.SeverityWarning, "nelm_release: the chart renders a different set of objects every time") == nil {
			t.Fatalf("the plan did not degrade on the unstable render: %v", warnings)
		}

		if findDiag(resp.Diagnostics, diag.SeverityWarning, failedDeleteNoWaitSummary) == nil {
			t.Errorf("no %q warning in %v", failedDeleteNoWaitSummary, warnings)
		}
	})
}

// findDiag returns the first diagnostic of severity sev whose summary is
// summary, or nil.
func findDiag(diags diag.Diagnostics, sev diag.Severity, summary string) diag.Diagnostic {
	for _, d := range diags {
		if d.Severity() == sev && d.Summary() == summary {
			return d
		}
	}

	return nil
}
