# Changelog

All notable changes to this project are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added

- A plan with `wait = false` warns when the chart renders an object Nelm
  deletes when the deploy fails and not when it succeeds (a hook with
  `helm.sh/hook-delete-policy: hook-failed`, or `werf.io/delete-policy:
  failed`): if such a deploy fails, Nelm can panic and crash the provider,
  leaving the release `pending-install` or `pending-upgrade`
  ([werf/nelm#848](https://github.com/werf/nelm/pull/848), not fixed in
  Nelm 1.x). The known limitations also list three other Nelm 1.x bugs
  fixed only in Nelm 2.x: `auto_rollback` after a rejected apply
  (werf/nelm#845), objects left behind after a failed or pending revision
  (werf/nelm#792), and a deploy failing when the history holds more than
  one `deployed` revision (werf/nelm#841).

### Changed

- Built on Nelm v1.32.0 (was v1.30.4), Nelm's current stable channel.
  A change the API server refuses to make in place on a StatefulSet (for
  example `volumeClaimTemplates` or `podManagementPolicy`), a
  PersistentVolumeClaim or PersistentVolume, a Service's `clusterIP`,
  `ipFamilies` or `loadBalancerClass`, a RoleBinding's or
  ClusterRoleBinding's `roleRef`, a StorageClass, a PriorityClass or a Pod
  now fails the plan of an update with `immutable fields change in
  resource ...` (the apply, with `diff_mode = "none"`), as a Deployment
  `selector` change already did; before, it was planned as a blind apply
  and failed at apply. With
  `werf.io/delete-policy: before-creation-if-immutable` such an object is
  deleted and created again instead (a PersistentVolumeClaim with its
  data). Such a change is skipped only by
  `werf.io/resource-policy: skip-recreate` now: `skip-update` and
  `skip-create`, which used to skip it silently, no longer do. Readiness
  tracking could report a just-updated Deployment ready before its rollout
  had finished; it now waits for the rollout, and it no longer keeps its
  informers and their caches alive after an apply, so memory no longer
  grows with every release applied in one run. A chart published by werf
  v3 or Nelm v2 (with a `.werf-data/metadata.yaml`, also in a dependency
  under `charts/`) is refused, by `nelm_release` and `nelm_template` alike,
  instead of being deployed without its publish-time values. Nelm v1.31 and
  v1.32 add no feature gates, and how they take over field managers is
  unchanged.

### Fixed

- A `moved` block from `helm_release` to `nelm_release` failed under
  OpenTofu with `Unable to Move Resource State`: the provider accepted the
  move only from `registry.terraform.io/hashicorp/helm`, while OpenTofu sends
  the same provider as `registry.opentofu.org/hashicorp/helm`. CI now runs
  the acceptance tests with OpenTofu as well as Terraform.

### Security

- Built with OpenTelemetry for Go v1.47.0 (was v1.46.0, reached through
  Nelm's Helm registry client and containerd) for GO-2026-6974, and with
  `github.com/gorilla/websocket` at commit `e064f32e3674` (was v1.5.3,
  reached through Nelm's Kubernetes client) for GO-2026-6278. No tagged
  websocket release has that fix (v1.5.3 is the latest); Kubernetes pins
  the same commit since client-go v0.33.
- Built with `golang.org/x/net` v0.64.0 (was v0.60.0, reached through
  the Terraform plugin libraries' provider address parsing) for
  GO-2026-7051, and with `github.com/docker/docker` at commit
  `250d0dd1b699` on its 25.0 branch (was v25.0.13, reached through Nelm
  and its Helm registry client) for GO-2026-7067, a Docker daemon issue the
  provider does not run code for but which govulncheck reports for the
  whole module. No tagged 25.0 release has that fix (v25.0.18 is the
  latest). The other `golang.org/x` modules move up with x/net;
  `golang.org/x/crypto` v0.60.0 no longer contains `openpgp`, which Nelm's
  Helm provenance code now gets from the deprecated
  `golang.org/x/crypto/openpgp` module.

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
