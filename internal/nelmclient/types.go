// Package nelmclient is the SINGLE point of contact with the Nelm
// (github.com/werf/nelm/v2) Go library. Nothing outside this package may import
// github.com/werf/nelm/v2/pkg/action (CONTRACTS.md seam 1).
package nelmclient

import (
	"github.com/werf/nelm/v2/pkg/plan"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// ReleaseSpec is the provider-agnostic description of a desired nelm_release
// resource state, translated from internal/provider's releaseModel and
// consumed by Client.Plan / Client.Install.
type ReleaseSpec struct {
	Name      string
	Namespace string
	Chart     string

	// Repository is the classic (index.yaml) chart repository URL passed as
	// ChartRepoURL. An oci:// repository never reaches nelm as such:
	// NormalizeChartRef folds it into Chart (helm_release's OCI form).
	Repository string
	Version    string

	// ValuesYAML holds one raw YAML document per "values" list entry, in
	// config order. Each entry is written to a temp file and passed as a
	// ValuesOptions.ValuesFiles entry (later files override earlier ones).
	ValuesYAML []string

	// Set/SetString/SetLiteral/SetJSON are "name=value" strings destined for
	// ValuesOptions.ValuesSet / ValuesSetString / ValuesSetLiteral /
	// ValuesSetJSON respectively. "set" entries are translated by type and
	// appended before "set_sensitive" entries so the latter win on key
	// conflicts (strvals later-wins semantics).
	Set        []string
	SetString  []string
	SetLiteral []string
	SetJSON    []string

	StorageDriver string
	HistoryLimit  int

	ForceAdoption         bool
	NoRemoveManualChanges bool
	NoInstallCRDs         bool
	AutoRollback          bool

	// RenderAsFirstInstall makes Render ignore the release's stored history
	// and render the chart exactly as a first install would (deploy type
	// "Initial", revision 1), whatever is live. Only Render reads it: Plan
	// and Install always run against the real history.
	RenderAsFirstInstall bool

	// NoFinalTracking is the resource's `wait = false` (Install only; Plan
	// never tracks). Named after nelm's TrackingOptions field rather than
	// "Wait" so the zero value keeps nelm's default of waiting: a spec built
	// without it can never silently skip readiness tracking.
	NoFinalTracking bool
}

// PlanResult is the result of Client.Plan: the deploy type and resource
// changes of the plan artifact action.ReleasePlanInstall returns in memory
// (planResult; no artifact file is written). *plan.ResourceChange passes
// through opaquely from Nelm (CONTRACTS.md seam 1) — internal/planconv
// consumes it directly, never re-deriving its own change-classification
// logic.
type PlanResult struct {
	Changes    []*plan.ResourceChange
	DeployType string
}

// ReleaseInfo is the provider-agnostic view of a deployed release, derived
// from action.ReleaseGet(OutputNoPrint:true, PrintValues:true). DeployedAt is
// intentionally NOT included: nelm v1's ReleaseGet always reported it as
// zero (v1.26.2 through v1.32.0), so the provider reads when a release was
// last written from its history instead (ReleaseHistory.LastDeployed).
// nelm v2.4.0's ReleaseGet reports it, but one source is kept.
type ReleaseInfo struct {
	Name      string
	Namespace string
	Revision  int
	Status    string

	ChartName    string
	ChartVersion string
	AppVersion   string

	// Values holds the coalesced values used to render the release
	// (canonicalized to JSON by internal/provider for metadata.values_json).
	Values map[string]any

	// Resources are the resource identities recorded in the stored release
	// (used by Read to know what to live-GET).
	Resources []ResourceRef

	// Manifests are the stored release's resource manifests (hooks
	// excluded): the objects its last install rendered and applied. Like
	// Render's output they carry cleartext Secret data — normalize them
	// through internal/planconv before anything reaches state or a
	// diagnostic.
	Manifests []*unstructured.Unstructured
}

// ResourceRef identifies a single Kubernetes resource by group/version/kind
// and namespace/name. It is the shared identity type between nelmclient
// (LiveObjects) and internal/planconv (Key/KeyScoper).
type ResourceRef struct {
	Group     string
	Version   string
	Kind      string
	Namespace string
	Name      string
}
