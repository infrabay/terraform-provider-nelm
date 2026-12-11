package nelmclient

import (
	"context"
	"errors"
	"maps"
	"strings"
	"testing"

	"github.com/werf/nelm/v2/pkg/action"
	"github.com/werf/nelm/v2/pkg/common"
	"github.com/werf/nelm/v2/pkg/kube/fake"
	"github.com/werf/nelm/v2/pkg/plan"
	"github.com/werf/nelm/v2/pkg/resource"
	"github.com/werf/nelm/v2/pkg/resource/spec"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/infrabay/terraform-provider-nelm/internal/planconv"
)

const planReleaseName, planReleaseNamespace = "vpa", "kube-system"

// forbiddenPatch is the API server's answer to a (dry-run) server-side apply
// by an identity that may read, but not patch, the resource: issue #8's GKE
// roles/editor without any in-cluster RBAC binding, which carries only
// container.clusterRoles.get/list and container.clusterRoleBindings.get/list.
func forbiddenPatch(action clienttesting.PatchAction) error {
	gr := action.GetResource().GroupResource()

	return apierrors.NewForbidden(gr, action.GetName(), errors.New(
		`User "ci@example.iam.gserviceaccount.com" cannot patch resource "`+gr.Resource+
			`" in API group "`+gr.Group+`" at the cluster scope`))
}

// buildNelmPlan plans desired over live against nelm's fake (offline)
// cluster the way action.ReleasePlanInstall does (plan.BuildResourceInfos,
// plan.BuildPlan, plan.CalculatePlannedChanges) and returns the plan
// artifact it would return, holding what Plan reads (planResult), and the
// installable resource infos. Every patch of a resource named in forbidden
// (plural resource names, e.g. "clusterroles"), which while planning is the
// dry-run server-side apply of an existing object, fails with
// forbiddenPatch, as it does on the real API server.
func buildNelmPlan(t *testing.T, live, desired []*unstructured.Unstructured, forbidden ...string) (*action.PlanArtifact, []*plan.InstallableResourceInfo) {
	t.Helper()

	ctx := context.Background()

	cf, err := fake.NewClientFactory(ctx)
	if err != nil {
		t.Fatalf("fake client factory: %v", err)
	}

	installable := func(src *unstructured.Unstructured) *resource.InstallableResource {
		obj := src.DeepCopy()

		annotations := obj.GetAnnotations()
		if annotations == nil {
			annotations = map[string]string{}
		}

		annotations["meta.helm.sh/release-name"] = planReleaseName
		annotations["meta.helm.sh/release-namespace"] = planReleaseNamespace
		obj.SetAnnotations(annotations)
		obj.SetLabels(map[string]string{"app.kubernetes.io/managed-by": "Helm"})

		res, err := resource.NewInstallableResource(ctx,
			spec.NewResourceSpec(obj, planReleaseNamespace, spec.ResourceSpecOptions{StoreAs: common.StoreAsRegular}),
			nil, planReleaseNamespace, resource.InstallableResourceOptions{},
		)
		if err != nil {
			t.Fatalf("installable resource %s: %v", obj.GetName(), err)
		}

		return res
	}

	dyn, ok := cf.Dynamic().(*dynamicfake.FakeDynamicClient)
	if !ok {
		t.Fatalf("nelm's fake dynamic client is a %T, want *dynamicfake.FakeDynamicClient", cf.Dynamic())
	}

	// The release's objects as a previous install left them. The fake serves
	// every kind as namespaced, so they live in the release namespace.
	for _, src := range live {
		obj := installable(src).Unstruct.DeepCopy()
		obj.SetNamespace(planReleaseNamespace)

		gvk := obj.GroupVersionKind()

		mapping, err := cf.Mapper().RESTMapping(gvk.GroupKind(), gvk.Version)
		if err != nil {
			t.Fatalf("rest mapping for %s: %v", gvk, err)
		}

		if err := dyn.Tracker().Create(mapping.Resource, obj, planReleaseNamespace); err != nil {
			t.Fatalf("seed live %s: %v", obj.GetName(), err)
		}
	}

	for _, res := range forbidden {
		dyn.PrependReactor("patch", res, func(action clienttesting.Action) (bool, runtime.Object, error) {
			return true, nil, forbiddenPatch(action.(clienttesting.PatchAction))
		})
	}

	var resources []*resource.InstallableResource
	for _, obj := range desired {
		resources = append(resources, installable(obj))
	}

	deployType := common.DeployTypeUpgrade
	if len(live) == 0 {
		deployType = common.DeployTypeInitial
	}

	infos, delInfos, err := plan.BuildResourceInfos(ctx, deployType, planReleaseName, planReleaseNamespace,
		resources, nil, false, cf, plan.BuildResourceInfosOptions{NetworkParallelism: 1})
	if err != nil {
		t.Fatalf("build resource infos: %v", err)
	}

	installPlan, err := plan.BuildPlan(ctx, infos, delInfos, nil, planReleaseNamespace, plan.BuildPlanOptions{NoFinalTracking: true})
	if err != nil {
		t.Fatalf("build plan: %v", err)
	}

	changes, err := plan.CalculatePlannedChanges(infos, delInfos)
	if err != nil {
		t.Fatalf("calculate planned changes: %v", err)
	}

	return &action.PlanArtifact{
		APIVersion: action.PlanArtifactSchemeVersion,
		Data: &action.PlanArtifactData{
			Options:                  runtimeOptions(ReleaseSpec{StorageDriver: "secret"}),
			Plan:                     installPlan,
			Changes:                  changes,
			InstallableResourceInfos: infos,
		},
		DeployType: deployType,
	}, infos
}

// vpaObjects is the RBAC part of issue #8's vertical-pod-autoscaler chart: a
// ServiceAccount and the ClusterRole/ClusterRoleBinding that grant it.
func vpaObjects() []*unstructured.Unstructured {
	return []*unstructured.Unstructured{
		{Object: map[string]any{
			"apiVersion": "v1",
			"kind":       "ServiceAccount",
			"metadata":   map[string]any{"name": "vpa-admission-controller", "namespace": planReleaseNamespace},
		}},
		{Object: map[string]any{
			"apiVersion": "rbac.authorization.k8s.io/v1",
			"kind":       "ClusterRole",
			"metadata":   map[string]any{"name": "vpa-admission-controller"},
			"rules": []any{map[string]any{
				"apiGroups": []any{"autoscaling.k8s.io"},
				"resources": []any{"verticalpodautoscalers"},
				"verbs":     []any{"get", "list", "watch"},
			}},
		}},
		{Object: map[string]any{
			"apiVersion": "rbac.authorization.k8s.io/v1",
			"kind":       "ClusterRoleBinding",
			"metadata":   map[string]any{"name": "vpa-admission-controller"},
			"roleRef": map[string]any{
				"apiGroup": "rbac.authorization.k8s.io",
				"kind":     "ClusterRole",
				"name":     "vpa-admission-controller",
			},
			"subjects": []any{map[string]any{
				"kind":      "ServiceAccount",
				"name":      "vpa-admission-controller",
				"namespace": planReleaseNamespace,
			}},
		}},
	}
}

// rbacScoper answers like a real RESTMapper for the kinds of vpaObjects.
type rbacScoper struct{}

func (rbacScoper) IsNamespaced(gvk schema.GroupVersionKind) (bool, error) {
	switch gvk.Kind {
	case "ClusterRole", "ClusterRoleBinding":
		return false, nil
	default:
		return true, nil
	}
}

// TestPlanResult_DryApplyErrorIssue8 is the regression test for issue #8:
// when nelm's dry-run server-side apply of an existing object fails (here an
// RBAC forbidden on clusterroles/clusterrolebindings), nelm plans the object
// as a "blind apply" carrying the error in ResourceChange.Reason. With nelm
// v1 Plan read the changes back from a plan artifact file, which nelm before
// v1.31.2 could not decode (werf/nelm#746); nelm v2 returns the artifact in
// memory, and Plan must surface exactly its deploy type and changes.
func TestPlanResult_DryApplyErrorIssue8(t *testing.T) {
	artifact, infos := buildNelmPlan(t, vpaObjects(), vpaObjects(), "clusterroles", "clusterrolebindings")

	// wantReasons: what nelm puts in each failed object's change
	// (planned_changes.go buildInstChanges), by IDHuman.
	wantReasons := map[string]string{}

	for _, info := range infos {
		if info.DryApplyErr == nil {
			continue
		}

		if !apierrors.IsForbidden(info.DryApplyErr) {
			t.Errorf("precondition: %s dry-apply error is not a Kubernetes forbidden StatusError: %v", info.IDHuman(), info.DryApplyErr)
		}

		wantReasons[info.IDHuman()] = "error: " + info.DryApplyErr.Error()
	}

	if len(wantReasons) != 2 {
		t.Fatalf("precondition: %d objects' dry-run apply failed, want 2 (the ClusterRole and the ClusterRoleBinding)", len(wantReasons))
	}

	res, err := planResult(artifact)
	if err != nil {
		t.Fatalf("planResult: %v", err)
	}

	if res.DeployType != DeployTypeUpgrade {
		t.Errorf("DeployType = %q, want %q", res.DeployType, DeployTypeUpgrade)
	}

	// The ServiceAccount is unchanged (no change); the two RBAC objects are
	// blind applies whose Reason carries the forbidden error.
	gotReasons := map[string]string{}

	for _, change := range res.Changes {
		if change.Type != "blind apply" {
			t.Errorf("%s: change type %q, want \"blind apply\"", change.ResourceMeta.IDHuman(), change.Type)
		}

		gotReasons[change.ResourceMeta.IDHuman()] = change.Reason
	}

	if !maps.Equal(gotReasons, wantReasons) {
		t.Errorf("blind-apply reasons = %q, want %q", gotReasons, wantReasons)
	}

	for id, reason := range gotReasons {
		if !strings.Contains(reason, `is forbidden: User "ci@example.iam.gserviceaccount.com" cannot patch resource`) {
			t.Errorf("%s: reason %q does not carry the API server's forbidden message", id, reason)
		}
	}
}

// TestPlanResult_DryApplyErrorPlansBlindApplyWarnings follows issue #8's
// plan on to the planned "resources" map, as ModifyPlan builds it from
// Plan's result: the objects whose dry run was refused are unchanged, so the
// plan has no changes, and each is a blind-apply warning (ModifyPlan's
// "nelm_release: blind apply for <key>") carrying the forbidden error.
func TestPlanResult_DryApplyErrorPlansBlindApplyWarnings(t *testing.T) {
	artifact, _ := buildNelmPlan(t, vpaObjects(), vpaObjects(), "clusterroles", "clusterrolebindings")

	res, err := planResult(artifact)
	if err != nil {
		t.Fatalf("planResult: %v", err)
	}

	// The prior state: what the previous apply rendered and Read stored.
	rendered, err := planconv.BuildRenderedResources(vpaObjects(), planReleaseNamespace, rbacScoper{}, nil)
	if err != nil {
		t.Fatalf("BuildRenderedResources: %v", err)
	}

	planned, warnings, err := planconv.BuildPlannedResources(rendered, res.Changes, planReleaseNamespace, rbacScoper{}, rendered, nil)
	if err != nil {
		t.Fatalf("BuildPlannedResources: %v", err)
	}

	if !maps.Equal(planned, rendered) {
		t.Errorf("planned resources = %v, want the prior value (no changes)", planned)
	}

	gotWarnings := map[string]string{}
	for _, w := range warnings {
		gotWarnings[w.Resource] = w.Reason
	}

	for _, key := range []string{
		"rbac.authorization.k8s.io/v1/ClusterRole//vpa-admission-controller",
		"rbac.authorization.k8s.io/v1/ClusterRoleBinding//vpa-admission-controller",
	} {
		if reason, ok := gotWarnings[key]; !ok || !strings.Contains(reason, "is forbidden") {
			t.Errorf("warning for %s = %q (present: %v), want a blind-apply warning carrying the forbidden error", key, reason, ok)
		}
	}

	if len(warnings) != 2 {
		t.Errorf("warnings = %v, want exactly the two blind applies", warnings)
	}
}

// TestPlanResult_RejectsAnIncompletePlan: a plan nelm returned without its
// data or deploy type is an error, never an empty plan.
func TestPlanResult_RejectsAnIncompletePlan(t *testing.T) {
	for name, artifact := range map[string]*action.PlanArtifact{
		"nil":            nil,
		"no data":        {DeployType: common.DeployTypeUpgrade},
		"no deploy type": {Data: &action.PlanArtifactData{}},
	} {
		if _, err := planResult(artifact); err == nil {
			t.Errorf("%s: planResult returned no error", name)
		}
	}

	res, err := planResult(&action.PlanArtifact{Data: &action.PlanArtifactData{}, DeployType: common.DeployTypeInitial})
	if err != nil {
		t.Fatalf("planResult of a plan without changes: %v", err)
	}

	if res.DeployType != DeployTypeInitial || len(res.Changes) != 0 {
		t.Errorf("planResult of a plan without changes = %+v, want deploy type %q and no changes", res, DeployTypeInitial)
	}
}
