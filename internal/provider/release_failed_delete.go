package provider

import (
	"fmt"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/werf/kubedog/pkg/trackers/rollout/multitrack"
	"github.com/werf/nelm/pkg/common"
	"github.com/werf/nelm/pkg/resource"
	"github.com/werf/nelm/pkg/resource/spec"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// deployEvents are the events a deploy runs objects on: install and
// upgrade, and rollback for auto_rollback. A test or delete hook never takes
// part in one.
var deployEvents = []common.On{common.InstallOnInstall, common.InstallOnUpgrade, common.InstallOnRollback}

// failedDeleteCandidate reports whether werf/nelm#848 can crash a failed
// deploy on obj, as rendered for releaseNS. It asks Nelm's own resource
// model (resource.NewInstallableResource, which never contacts the cluster
// without Remote), so Nelm's rules decide: werf.io/deploy-on over
// helm.sh/hook, werf.io/delete-policy over helm.sh/hook-delete-policy,
// helm.sh/resource-policy. A candidate is an object a deploy applies and
// tracks, which Nelm deletes when the deploy fails and not when it succeeds.
// With wait = false (NoFinalTracking) Nelm drops a readiness check that no
// later step of the deploy depends on, and then cannot find it when it plans
// the failure cleanup. A delete on success is such a later step, so an
// object with both policies keeps its check. Whether another step keeps it
// (a pre-install hook is followed by the chart's resources) needs Nelm's
// plan graph, so the object stays a candidate. An object Nelm refuses fails
// the deploy before anything is applied, so it is no candidate.
func failedDeleteCandidate(obj *unstructured.Unstructured, releaseNS string) bool {
	res, err := resource.NewInstallableResource(spec.NewResourceSpec(obj, releaseNS, spec.ResourceSpecOptions{}), nil, releaseNS, nil, resource.InstallableResourceOptions{})
	if err != nil {
		return false
	}

	if !res.DeleteOnFailed || res.DeleteOnSucceeded ||
		res.TrackTerminationMode == multitrack.NonBlocking ||
		slices.Contains(res.ResourcePolicies, common.ResourcePolicySkipDelete) {
		return false
	}

	for _, on := range deployEvents {
		if len(res.DeployConditions[on]) > 0 {
			return true
		}
	}

	return false
}

// failedDeleteNoWaitWarning warns about werf/nelm#848 for a deploy with
// wait = false: if the deploy fails, Nelm (v1.32.0, and v2 before the fix)
// can panic while it builds the failure plan, in its own goroutine, which the
// provider cannot recover. scrub removes set_sensitive values from the object
// names, which come from the chart. It returns nil when the chart renders no
// candidate object.
func failedDeleteNoWaitWarning(objs []*unstructured.Unstructured, releaseNS string, scrub func(string) string) diag.Diagnostics {
	var names []string

	for _, obj := range objs {
		if obj == nil || !failedDeleteCandidate(obj, releaseNS) {
			continue
		}

		names = append(names, fmt.Sprintf("%s/%s", obj.GetKind(), obj.GetName()))
	}

	if len(names) == 0 {
		return nil
	}

	slices.Sort(names)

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
