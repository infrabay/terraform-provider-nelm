package provider

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/werf/kubedog/pkg/dyntracker/statestore"
	"github.com/werf/logboek"
	"github.com/werf/nelm/v2/pkg/common"
	"github.com/werf/nelm/v2/pkg/resource"
	"github.com/werf/nelm/v2/pkg/resource/spec"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// deployEvents are the events a deploy runs objects on: install and
// upgrade, and rollback for auto_rollback. A test or delete hook never takes
// part in one.
var deployEvents = []common.On{common.InstallOnInstall, common.InstallOnUpgrade, common.InstallOnRollback}

// failedDeleteCandidate reports whether werf/nelm#848 can crash a failed
// deploy on res, an object rendered for releaseNS; otherResSpecs are the
// chart's other rendered objects. It asks Nelm's own resource model
// (resource.NewInstallableResource, which never contacts the cluster), so
// Nelm's rules decide: werf.io/deploy-on over helm.sh/hook,
// werf.io/delete-policy over helm.sh/hook-delete-policy,
// helm.sh/resource-policy. A candidate is an object a deploy applies and
// tracks, which Nelm deletes when the deploy fails and not when it succeeds
// (Nelm v2.4.0's mustDeleteOnFailedDeploy and mustTrackReadiness in
// pkg/plan/resource_info.go: never a CustomResourceDefinition or a
// NonBlocking object). With wait = false (NoFinalTracking) Nelm drops a
// readiness check that no later step of the deploy depends on
// (squashFinalTrackingOperations), and then cannot find it when it plans the
// failure cleanup (addFailureResourceOperations, a lo.Must that panics). A
// delete on success is such a later step, so an object with both policies
// keeps its check. Whether another step keeps it (a pre-install hook is
// followed by the chart's resources) needs Nelm's plan graph, so the object
// stays a candidate.
//
// otherResSpecs matter: Nelm's BuildResources passes each object the
// release's other objects, and a werf.io/deploy-dependency-* or
// werf.io/delete-dependency-* annotation with external=auto (the default
// when name, kind and version are all set) is internal if one of them
// matches and external otherwise, where it must name a version. Checked
// against the same objects, an object Nelm refuses here is one it refuses
// in the deploy too, which then fails before anything is applied, so it is
// no candidate. The objects are the provider's render, not the deploy's own,
// so a render that differs from the deploy's (a template reading the
// cluster) can still decide differently.
func failedDeleteCandidate(ctx context.Context, res *spec.ResourceSpec, otherResSpecs []*spec.ResourceSpec, releaseNS string) bool {
	instRes, err := resource.NewInstallableResource(ctx, res, otherResSpecs, releaseNS, resource.InstallableResourceOptions{})
	if err != nil {
		return false
	}

	if !instRes.DeleteOnFailed || instRes.DeleteOnSucceeded ||
		instRes.TrackTerminationMode == statestore.NonBlocking ||
		spec.IsCRD(res.Unstruct.GroupVersionKind().GroupKind()) ||
		slices.Contains(instRes.ResourcePolicies, common.ResourcePolicySkipDelete) {
		return false
	}

	for _, on := range deployEvents {
		if len(instRes.DeployConditions[on]) > 0 {
			return true
		}
	}

	return false
}

// failedDeleteCandidates returns the sorted "Kind/name" of every object in
// objs, rendered for releaseNS, that failedDeleteCandidate reports, each
// checked against all the others as Nelm checks them.
func failedDeleteCandidates(objs []*unstructured.Unstructured, releaseNS string) []string {
	// NewInstallableResource logs a deprecation warning through the
	// context's logger; this one drops it.
	ctx := logboek.NewContext(context.Background(), logboek.NewLogger(io.Discard, io.Discard))

	var (
		kept  []*unstructured.Unstructured
		specs []*spec.ResourceSpec
	)

	for _, obj := range objs {
		if obj == nil {
			continue
		}

		kept = append(kept, obj)
		specs = append(specs, spec.NewResourceSpec(obj, releaseNS, spec.ResourceSpecOptions{}))
	}

	var names []string

	for i, res := range specs {
		if failedDeleteCandidate(ctx, res, slices.Concat(specs[:i], specs[i+1:]), releaseNS) {
			names = append(names, fmt.Sprintf("%s/%s", kept[i].GetKind(), kept[i].GetName()))
		}
	}

	slices.Sort(names)

	return names
}

// failedDeleteNoWaitWarning warns about werf/nelm#848 for a deploy with
// wait = false: if the deploy fails, Nelm (v2.4.0 and earlier; the fix is
// expected in v2.5.0) can panic while it builds the failure plan, in the
// goroutine ReleaseInstall runs the deploy in, which the provider cannot
// recover. scrub removes set_sensitive values from the object names, which
// come from the chart. It returns nil when the chart renders no candidate
// object.
func failedDeleteNoWaitWarning(objs []*unstructured.Unstructured, releaseNS string, scrub func(string) string) diag.Diagnostics {
	names := failedDeleteCandidates(objs, releaseNS)

	if len(names) == 0 {
		return nil
	}

	var diags diag.Diagnostics

	diags.AddWarning(
		"nelm_release: a failed deploy with wait = false can crash the provider",
		"With wait = false, Nelm may stop tracking an object it deletes when the deploy fails. If this "+
			"deploy then fails or runs out of time, Nelm can panic while it plans that cleanup "+
			"(werf/nelm#848): the provider process crashes and the release stays pending-install or "+
			"pending-upgrade. The chart renders such objects (a helm.sh/hook-delete-policy with "+
			"hook-failed, or a werf.io/delete-policy with failed, and no succeeded policy): "+
			scrub(strings.Join(names, ", "))+".\n\n"+
			"Set wait = true, or remove the failed delete policy from these objects, until the provider "+
			"is built on a Nelm with the fix.",
	)

	return diags
}
