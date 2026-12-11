# Changelog

All notable changes to this project are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

Built on Nelm v2.4.0 (was v1.30.4 in 0.2.1), with Helm 4.2 inside and
Kubernetes client libraries v0.35.3 (were v0.29.3). The provider pins every
Nelm v2 option whose default differs from how Nelm v1 behaved; what it
cannot pin is listed below and in
[Known limitations](https://github.com/infrabay/terraform-provider-nelm/blob/main/docs/guides/known-limitations.md).
Before moving production releases, compare the `nelm_template` (or
`nelm chart render`) output of every chart and environment under this
version and 0.2.1, and review the first plan of each release.

### Added

- A plan with `wait = false` warns when the chart renders an object Nelm
  deletes when the deploy fails and not when it succeeds (a hook with
  `helm.sh/hook-delete-policy: hook-failed`, or `werf.io/delete-policy:
  failed`): if such a deploy fails, Nelm can panic and crash the provider,
  leaving the release `pending-install` or `pending-upgrade`
  ([werf/nelm#848](https://github.com/werf/nelm/pull/848): Nelm v2.4.0 and
  earlier have it; the fix is expected in Nelm 2.5.0).

### Changed

- **Breaking:** readiness tracking recognizes a custom resource's
  `status.conditions` types capitalized and in upper case too (`Ready`,
  `READY`), not only in lower case (`ready`); other mixes of case, such as
  `rEady`, are still not recognized. A resource with a `Ready`
  condition (or, without one, another type Nelm's generic tracker knows,
  such as `Succeeded`, `Complete`, `Available`, `Running` or `Healthy`) is
  now awaited until the condition is `True`, with `wait = true` and
  wherever a later deploy step depends on it; before, only the lowercase
  types (`ready`, `available`, ...) were recognized, so a resource with the
  usual `Ready` condition counted as ready at once unless its
  `status.phase`, `state`, `status` or `health` field said otherwise. A
  condition that stays `False` or `Unknown` keeps the resource pending. A
  resource with no condition or status field the tracker knows still
  counts as ready at once, also when its controller has not set one yet,
  and the built-in rules for particular kinds (`ExternalSecret`,
  `Certificate`, Argo CD, Flux, ...) are unchanged. Nelm v2 has no option
  to turn this off: annotate such a resource
  `werf.io/track-termination-mode: NonBlocking`. Nelm tracks a
  `NonBlocking` resource anyway when another object of the release names
  it in a `werf.io/deploy-dependency-*` annotation with `state=ready`:
  change that annotation to `state=present` (the default) or remove it.
- **Breaking:** a `werf.io/deploy-dependency-*` or
  `werf.io/delete-dependency-*` annotation that names a `kind`, `version`
  and `name` matching no object of the release now waits for that object
  in the cluster; before, it was ignored. Add `external=false` to it to
  keep ignoring it. The old `<name>.external-dependency.werf.io/*` and
  `<name>.dependency.werf.io` annotations are ignored (the former with a
  warning); `werf-io/...` and `helm-sh/...` spellings of `werf.io/` and
  `helm.sh/` keys are ordinary annotations now, except for redaction (see
  below).
- **Breaking:** charts render with Helm 4.2 (was Helm 3):
  `.Capabilities.HelmVersion` reports Helm 4, and template functions,
  value merging and chart loading follow Helm 4. Nelm v2 also removes
  explicit `null` values from rendered manifests: set a real value where a
  missing field means something else to Kubernetes or a CRD. `values.schema.json` files
  without `$schema` are checked as JSON Schema 2020-12 (add
  `"$schema": "http://json-schema.org/draft-07/schema#"` to keep draft-07),
  and errors it reports may be new. A chart's `export-values` and
  `import-values` now also apply to `values` and `set`/`set_sensitive`: a
  subchart key set directly loses to an exported parent value from the same
  or a later source.
- **Breaking:** a chart or dependency with TypeScript sources
  (`ts/src/index.ts` or `ts/src/index.js`) now has them rendered too, and
  their objects installed: before, the provider pinned Nelm's `typescript`
  feature gate off and ignored `ts/`. Rendering needs Node.js 26 or newer on
  the `PATH` of the machine running Terraform; without a built
  `ts/dist/bundle.js` Nelm first installs the chart's TypeScript
  dependencies with the package manager of its lock file and builds the
  bundle. Charts built for Deno no longer render. Nelm v2 has no option to
  turn this off.
- **Breaking (`nelm_template`):** objects come in Nelm v2's order:
  CustomResourceDefinitions first, then every other object, hooks among
  them, sorted by kind, API group, version, namespace and name (was: the
  `crds/` objects, then hooks, then the rest).
- **Breaking (`nelm_template`, offline):** a `kube_version` with a suffix
  (`1.30.0-rc.1`, `1.30.4-gke.100`) is checked against the chart's
  `kubeVersion` constraint without the suffix: `>=1.25.0` now accepts it,
  where Nelm v1 refused it as a semver prerelease, and a constraint with a
  prerelease bound (`>=1.30.0-rc.0 <1.30.0`) can now refuse it.
  `{{ .Capabilities.KubeVersion }}` prints such a version without its
  suffix or build metadata; `.Capabilities.KubeVersion.Version` is
  unchanged. The provider cannot keep Nelm v1's behavior.
- **Breaking (`nelm_template`, offline):** `.Capabilities.APIVersions`
  follows client-go 0.35.3 (was 0.29.3): `networking.k8s.io/v1alpha1` and
  `resource.k8s.io/v1alpha2` are gone; `resource.k8s.io/v1`, `v1beta1`,
  `v1beta2` and `v1alpha3`, `coordination.k8s.io/v1alpha2` and
  `storagemigration.k8s.io/v1beta1` are new. A chart that picks an API
  version by `.Capabilities.APIVersions.Has` may render differently; add
  the versions it needs with `api_versions`.
- **Breaking:** `HELM_CACHE_HOME`, `HELM_CONFIG_HOME`, `HELM_DATA_HOME`,
  `HELM_REPOSITORY_CACHE` and `HELM_REPOSITORY_CONFIG` are no longer read:
  Helm's repositories file and caches are found through `XDG_CONFIG_HOME`
  and `XDG_CACHE_HOME` only (on macOS by default under
  `~/Library/Preferences/helm` and `~/Library/Caches/helm`). A
  `chart = "<repo>/<chart>"` reference without `repository` whose
  `helm repo add` configuration was found through one of these variables
  no longer resolves, and a chart directory
  whose locked dependencies Nelm downloads no longer finds those
  repositories. Set `repository` explicitly, or move the files to the XDG
  layout (`$XDG_CONFIG_HOME/helm/repositories.yaml`,
  `$XDG_CACHE_HOME/helm/repository/`).
- **Breaking:** an apply or destroy can take up to twice its `timeouts`
  plus 10 seconds (was: once). When a deploy or an uninstall fails, its
  timeout expires or it is interrupted after Nelm has started changing the
  release's objects, Nelm runs its failure handling (marking the revision
  `failed`, failure hooks and deletions and, with `auto_rollback = true`,
  the rollback) with a fresh budget equal to the operation's timeout, and
  waits for it at most that long plus 10 seconds; before, the expired
  timeout cut it short. A timeout that expires earlier, while the chart is
  fetched or the deploy planned, still ends the operation at once. The
  chart download and dependency build count against the same timeout as
  the deploy. Size CI job limits for twice the expected rollout.
- `auto_rollback = true` now also rolls back when `timeouts.create` or
  `timeouts.update` expires during the deploy, and when the apply is
  interrupted, with the budget above. A failure Nelm detects early also
  gets a full budget for the rollback. A failed first install is still not
  uninstalled.
- An OCI chart is pulled by its manifest digest, resolved once from the
  tag.
- Every revision Nelm writes carries a `werf.io/release-version: v1`
  annotation, on its storage Secret or ConfigMap and in the stored
  release, and Nelm v2 adds it to earlier
  revisions when it next updates them (`helm history` and `helm rollback`
  read the release as before). A revision an interrupted deploy left
  `pending-*` is marked `failed` by the next deploy of the release, once
  the provider's pending-release check lets that deploy run.
- Reading a release's history (the pending-release lock check and the
  adoption guards) now needs `get` on its storage Secrets or ConfigMaps
  besides `list`: Nelm v2 lists them without their contents and then reads
  the last one.
- Unchanged on purpose, by pinning Nelm v2 options to Nelm v1's behavior:
  deleted objects are deleted with `Foreground` propagation (Nelm v2's
  default is `Background`; an object with an invalid
  `werf.io/delete-propagation` annotation now gets `Background`, which the
  provider cannot pin); a non-string annotation or label value is
  dropped with a warning, not an error; rendered objects are not validated
  against Nelm's built-in Kubernetes and CRD schemas (the API server still
  validates them); a `patches.yaml` in a chart is an ordinary file, not
  resource patches; and a chart with a `.werf-data` directory is refused,
  see below. Without `kube_version`, an offline `nelm_template` render
  still assumes Kubernetes 1.20.0 (`helm_template`'s default; Nelm v2's is
  1.36.0), and `kube_version` is still normalized to a full version
  (`v1.30` reaches templates as `v1.30.0`). Sensitive objects keep the
  provider's own redaction (a `Secret`'s `data` and `stringData`, a
  `werf.io/sensitive: "true"` object as a whole), and `werf-io/sensitive`
  and `werf-io/sensitive-paths` (any character in place of the dot, as
  Nelm v1 matched them) still redact like the `werf.io/` keys, which Nelm
  v2 alone would not. Helm's own log messages are still discarded: Nelm v2
  would print them to the provider's output, which Terraform logs, without
  the provider's `set_sensitive` scrubbing.
- Every Nelm action now gets `~/.docker` as its Docker configuration
  directory, as Nelm v1 used it: Nelm v2 would otherwise read `config.json`
  in Terraform's working directory first, and fail the action when that
  file is not a Docker configuration. A configured `registries` block
  still takes precedence.
- Nelm v1.32.0's changes, which were unreleased here and are all in Nelm
  v2: a change the API server refuses to make in place on a StatefulSet
  (for example `volumeClaimTemplates` or `podManagementPolicy`), a
  PersistentVolumeClaim or PersistentVolume, a Service's `clusterIP`,
  `ipFamilies` or `loadBalancerClass`, a RoleBinding's or
  ClusterRoleBinding's `roleRef`, a StorageClass, a PriorityClass or a Pod
  fails the plan of an update with `immutable fields change in resource
  ...` (the apply, with `diff_mode = "none"`), as a Deployment `selector`
  change already did; before, it was planned as a blind apply and failed
  at apply. With `werf.io/delete-policy: before-creation-if-immutable` such
  an object is deleted and created again instead (a PersistentVolumeClaim
  with its data). Such a change is skipped only by
  `werf.io/resource-policy: skip-recreate`: `skip-update` and
  `skip-create`, which used to skip it silently, no longer do. Readiness
  tracking no longer reports a just-updated Deployment ready before its
  rollout has finished, and no longer keeps its informers and their caches
  alive after an apply, so memory no longer grows with every release
  applied in one run.
- A chart published by werf v3 or Nelm v2 (any file in a `.werf-data`
  directory of the chart or of a dependency Nelm loads with it, vendored
  under `charts/` or a `file://` one) is refused, by `nelm_release` and
  `nelm_template` alike, with an error naming the chart or dependency.
  Nelm v2 would install it with the values, `set` values, secret values
  and patches recorded at publish time, which the configuration does not
  show.
- Nelm's feature gates are all pinned off (Nelm v2 has two:
  `periodic-stack-traces` and `adopt-deckhouse-controller-fields`), so
  `NELM_FEAT_*` variables still change nothing. The gates Nelm v1 had are
  gone: their behavior is either always on in Nelm v2 or pinned off by the
  options above.

### Fixed

- Three Nelm v1 bugs, fixed in Nelm v2.4.0:
  - `auto_rollback` did not roll back after a rejected apply (an admission
    webhook or policy, a ResourceQuota, an API timeout): the rollback
    failed too, and the release stayed `failed` on the new revision
    ([werf/nelm#845](https://github.com/werf/nelm/pull/845)).
  - An object dropped from the chart stayed behind, through later applies
    and a destroy, when the last revision was `failed` or `pending-*`
    ([werf/nelm#792](https://github.com/werf/nelm/pull/792)).
  - A deploy failed at the very end, with `update release ... release: not
    found`, when `release_history_limit` pruned an older `deployed`
    revision, and `auto_rollback` could then roll back a good deploy
    ([werf/nelm#841](https://github.com/werf/nelm/pull/841)).
- A `moved` block from `helm_release` to `nelm_release` failed under
  OpenTofu with `Unable to Move Resource State`: the provider accepted the
  move only from `registry.terraform.io/hashicorp/helm`, while OpenTofu sends
  the same provider as `registry.opentofu.org/hashicorp/helm`. CI now runs
  the acceptance tests with OpenTofu as well as Terraform.

### Security

- Built with Go 1.27.5 and with dependency versions above those Nelm v2.4.0
  requires: OpenTelemetry for Go v1.47.0 (Nelm requires v1.42.0),
  `golang.org/x/net` v0.64.0 and the other `golang.org/x` modules that move
  up with it (`golang.org/x/crypto` v0.60.0), gRPC v1.83.2,
  `oras.land/oras-go/v2` v2.6.2 and `github.com/klauspost/compress`
  v1.20.2, so govulncheck finds no reachable vulnerability. That includes
  GO-2026-6974 in OpenTelemetry and GO-2026-7051 in x/net (reached through
  the Terraform plugin libraries' provider address parsing), both also
  fixed in the unreleased Nelm v1.32.0 build. `github.com/gorilla/websocket`
  (GO-2026-6278; the unreleased Nelm v1.32.0 build used commit
  `e064f32e3674`, as Kubernetes does since client-go v0.33),
  `github.com/docker/docker` (GO-2026-7067; that build used commit
  `250d0dd1b699` on its 25.0 branch) and `golang.org/x/crypto/openpgp`
  (GO-2026-5932) are no longer imported.

## [0.2.1] - 2026-11-17

### Changed

- Built on Nelm v1.30.4 (was v1.29.0), Nelm's current stable channel.
  Planning an update of a large release is faster: Nelm reads and dry-runs
  the release's objects in parallel again (up to 30 at a time, Nelm's
  default) instead of one at a time. Readiness tracking no longer fails
  when the provider may not list or watch a namespace's events: Nelm warns
  and goes on without them. A failed release deletion no longer panics.
  Nelm v1.30 adds no feature gates, and how it classifies changes and takes
  over field managers is unchanged.

### Fixed

- The first apply after moving a release from `helm_release` no longer fails
  with `find apply managed fields entry in dry-run result` when one of its
  objects sets nothing but its name and namespace (for example the
  `ServiceAccount` of the `cadvisor` chart before 2.4.3). nelm rebuilds
  Helm's field ownership from a dry-run apply of the previous manifest, and
  such a manifest owns no field, so nelm found no entry and failed the
  install. The field-manager hand-over now drops the `terraform-provider-helm_*`
  and `helm` Update entries of such an object instead of renaming them, so
  nelm takes it over directly. A release installed by the Helm 3 CLI still
  needs that object's `managedFields` cleared once; see Known limitations.

### Security

- Built with Go 1.27.4 (was 1.27.3) for GO-2026-6859 in the standard
  library, and with `github.com/klauspost/compress` v1.20.2 (was v1.20.1,
  reached through Nelm's Helm registry client and containerd) for
  GO-2026-6865.

## [0.2.0] - 2026-10-31

### Added

- `nelm_template` data source: renders a chart with Nelm's
  `action.ChartRender` (what `nelm chart render` runs) without installing
  it, the counterpart of `hashicorp/helm`'s `helm_template`. It takes
  `nelm_release`'s chart and values inputs (`name`, `namespace`, `chart`,
  `repository`, `version`, `values`, `set`, `set_sensitive`) plus
  `kube_version`, `api_versions`, `include_crds`, `skip_tests`, `show_only`
  and `validate`, and exports `manifest`, `manifests` and `crds` (the
  objects of the charts' `crds/` directories) in the format
  `nelm chart render` prints. The render is offline by default and never
  contacts a cluster; `validate = true` renders against the provider's
  cluster for its capabilities and `lookup` only. Like `helm_template`,
  every render is a first install (`.Release.IsUpgrade` false,
  `.Release.Revision` 1), `validate = true` included, and `validate` does
  not check the objects against the cluster's OpenAPI schemas. Unlike
  `helm_template`, every namespace-scoped object carries a
  `metadata.namespace`, the release namespace where the template wrote
  none (Nelm itself drops a namespace equal to the release namespace), with
  a warning for custom resource kinds whose scope cannot be told offline.
  The outputs are not sensitive, as with `helm_template`: rendered
  `Secret`s and `set_sensitive` values are in cleartext in the state. There
  is no `notes` or `is_upgrade` attribute. Like `helm_template` without
  `dependency_update`, a local chart is rendered only with the dependencies
  vendored in its `charts/` directory: the data source never builds or
  downloads a dependency from its lock files, and fails with `Missing chart
  dependencies` for one `charts/` lacks. See the
  [data source docs](https://github.com/infrabay/terraform-provider-nelm/blob/main/docs/data-sources/template.md)
  and
  [Migrating from `helm_template`](https://github.com/infrabay/terraform-provider-nelm/blob/main/docs/guides/migrating-from-helm_release.md#migrating-from-helm_template).

### Changed

- A provider configuration that names no cluster is no longer an error by
  itself, so an offline `nelm_template` works with `provider "nelm" {}`.
  Every `nelm_release` of such a configuration still fails, with the same
  `No Kubernetes connection configured` error (now reported for each
  `nelm_release` instance — at refresh for one in state, at validation or
  plan for a new one — instead of once by the provider), and so does a
  `nelm_template` with `validate = true`. The provider still never falls
  back to `~/.kube/config`'s current-context.
- Built on Nelm v1.29.0 (was v1.27.2), Nelm's current stable channel. Its
  new feature gates (`adopt-deckhouse-controller-fields`,
  `case-insensitive-condition-tracking`) stay off, like every Nelm gate
  but remote charts: their `NELM_FEAT_*` variables have no effect. See
  [Nelm feature gates](https://github.com/infrabay/terraform-provider-nelm/blob/main/docs/index.md#nelm-feature-gates).

### Fixed

- `timeouts.read` now bounds the chart renders of a `nelm_release` plan, as
  documented: a render that runs past it (a slow template, a dependency
  build, a cluster that does not answer) fails the plan with a timeout
  error instead of holding it until the render finishes, which it then does
  in the background.
- The error of a `nelm_release` plan or apply that fails on a chart's
  rendered output no longer quotes that output, which can hold `Secret`
  data that `resources` keeps redacted: for a template that renders an
  object without a `kind`, it quoted the whole object
  (`Object 'Kind' is missing in '...'`), and for rendered YAML that does
  not parse, up to three lines on either side of the bad line. The error
  still names the template and what is wrong.

### Security

- Built with Go 1.27.3, which distrusts compromised intermediate
  certificates in `crypto/x509` (GO-2026-6809, CVE-2026-111943).

## [0.1.2] - 2026-10-15

### Fixed

- A refresh of a `nelm_release` no longer fails with
  `Failed to read live resources`, nor an apply of an existing release with
  `nelm_release: helm_release field-manager hand-over failed`, when the API
  server fails a single read of one of the release's objects transiently,
  for example GKE's
  `an error on the server ("Internal Server Error: ...: the server is currently unable to handle the request")`
  when its IAM authorizer is briefly unavailable. A read that the API server
  answers with an internal error (a `500`, or any other 5xx without a
  Kubernetes `Status` body), `503`, its own timeout (`504`) or
  `429` is now retried up to three more times, 0.5, 1 and 2 seconds apart,
  on top of the client's own retries of a response that carries
  `Retry-After`, within `timeouts.read` on refresh and the apply's
  `create`/`update` timeout for the hand-over. A read cut off by
  `kube_request_timeout` or by those timeouts is not retried
  ([#17](https://github.com/infrabay/terraform-provider-nelm/issues/17)).

## [0.1.1] - 2026-10-09

### Fixed

- `terraform plan` of an existing `nelm_release` no longer fails with
  `read plan artifact: decode artifact data json: json: cannot unmarshal object into Go struct field PlanArtifactData.installableResourceInfos.<n>.dryApplyErr of type error`
  when Nelm's dry-run server-side apply of one of the release's objects
  returns an error, for example an RBAC `forbidden` for a plan identity that
  may read but not patch `clusterroles`. The plan artifact is now read
  regardless, and each object that Nelm plans as a blind apply (a non-hook
  resource whose dry run was refused) is reported with a
  `nelm_release: blind apply for <key>` warning that carries the error.
  Dry-run errors that Nelm itself treats as fatal, such as an immutable-field
  change that would need a recreate, still fail the plan with Nelm's error. See
  [Known limitations](https://github.com/infrabay/terraform-provider-nelm/blob/main/docs/guides/known-limitations.md#provider-configuration-and-cluster-access)
  ([#8](https://github.com/infrabay/terraform-provider-nelm/issues/8)).

### Security

- Built with Go 1.27.2, which fixes vulnerabilities in `crypto/tls`,
  `net/http`, `net/textproto`, `os`, `html/template` and the `go` command
  (GO-2026-6603, GO-2026-6605, GO-2026-6607, GO-2026-6608, GO-2026-6610,
  GO-2026-6611, GO-2026-6612, GO-2026-6613, GO-2026-6617).
- `golang.org/x/net` v0.60.0, with the HTTP/2 fixes for the same issues in
  `x/net/http2`, which the Kubernetes client and gRPC use (GO-2026-6603,
  GO-2026-6610, GO-2026-6611, GO-2026-6612, GO-2026-6617).

## [0.1.0] - 2026-10-02

### Added

- Initial release.

[Unreleased]: https://github.com/infrabay/terraform-provider-nelm/compare/v0.2.1...HEAD
[0.2.1]: https://github.com/infrabay/terraform-provider-nelm/compare/v0.2.0...v0.2.1
[0.2.0]: https://github.com/infrabay/terraform-provider-nelm/compare/v0.1.2...v0.2.0
[0.1.2]: https://github.com/infrabay/terraform-provider-nelm/compare/v0.1.1...v0.1.2
[0.1.1]: https://github.com/infrabay/terraform-provider-nelm/compare/v0.1.0...v0.1.1
[0.1.0]: https://github.com/infrabay/terraform-provider-nelm/releases/tag/v0.1.0
