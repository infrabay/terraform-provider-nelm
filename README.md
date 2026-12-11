# terraform-provider-nelm

[![test](https://github.com/infrabay/terraform-provider-nelm/actions/workflows/test.yml/badge.svg)](https://github.com/infrabay/terraform-provider-nelm/actions/workflows/test.yml)
[![License: MPL 2.0](https://img.shields.io/badge/License-MPL_2.0-brightgreen.svg)](./LICENSE)

A Terraform provider for [Nelm](https://github.com/werf/nelm), a Helm 4
alternative that manages Helm charts and deploys them to Kubernetes (and the
deployment engine of [werf](https://github.com/werf/werf)), with a focus on
Helm chart and release compatibility. The provider calls Nelm's Go library
directly (no `helm` or `werf` CLI shell-out) to install, diff, and uninstall
chart-based releases on a Kubernetes cluster, and to render charts.

This is a community project. It is not affiliated with or endorsed by
werf/Flant, HashiCorp or the Helm project; Terraform and Helm are trademarks
of their respective owners.

Its headline feature: **`terraform plan` shows a real, per-resource,
per-field diff** — both configuration changes and out-of-band cluster drift —
computed from Nelm's own plan engine, not just "this release will change".

## Features

- **`nelm_release`** — manage a chart release like `helm_release`, but with a
  field-level plan diff surfaced through a computed `resources` map.
- **`nelm_template`** — render a chart without installing it, like
  `helm_template`: offline by default (no cluster needed), or against the
  cluster's capabilities and `lookup` with `validate = true`.
  Namespace-scoped objects come back with `metadata.namespace` set (the
  release namespace where the template wrote none). Its outputs are not
  sensitive: rendered `Secret`s and `set_sensitive` values are in cleartext
  in the state.
- **Drift detection** — out-of-band changes to fields the chart sets
  (`kubectl edit`/`scale`, `helm upgrade`/`rollback`, a controller mutating a
  chart-set field) show up on the next plan, and the next apply reverts them
  (`diff_mode = "none"` turns this off). Fields added out of band that the
  chart does not render are not drift; note that ones added with
  `kubectl edit` are removed on the next update unless
  `no_remove_manual_changes = true` (see the resource docs).
- **`terraform import`** — adopt releases created by plain `helm install`
  (Helm 3 **or** Helm 4) or by Nelm, with zero storage conversion. Moving
  off `hashicorp/helm`? Follow
  [Migrating from `helm_release`](docs/guides/migrating-from-helm_release.md).
- **Chart sources** — local directories and `.tgz`, plus `oci://` and
  `repo/name` remote charts.
- **Secret redaction** — Secret data (and `werf.io/sensitive`-annotated fields)
  are redacted to deterministic placeholders before entering state, and so
  are `set_sensitive` values wherever a chart renders them.
- **Flexible connection** — a kubeconfig (`kube_config_paths` / `kube_context`,
  or the `helm` provider's `KUBE_CONFIG_PATH(S)` / `KUBE_CTX` variables) or an
  inline `host` / `token` / `cluster_ca_certificate` (mirrors the
  `kubernetes`/`helm` providers), plus a `registries` block for private OCI
  charts. A configuration that names no cluster never falls back to
  `~/.kube/config`'s current-context: every `nelm_release` then fails, and
  only offline `nelm_template` renders work.

## Installation

Releases are published to the
[Terraform Registry](https://registry.terraform.io/providers/infrabay/nelm/latest)
as `infrabay/nelm`. Declare the provider and run `terraform init`:

```hcl
terraform {
  required_providers {
    nelm = {
      source  = "infrabay/nelm"
      version = "~> 0.2"
    }
  }
}

provider "nelm" {
  kube_context = "my-cluster"
}

resource "nelm_release" "example" {
  name      = "example"
  namespace = "example-ns"
  chart     = "${path.module}/charts/example"
  values    = [file("${path.module}/values.yaml")]
}
```

Pin the provider version and commit `.terraform.lock.hcl`: the provider is
pre-1.0, so read the release notes before moving to a new minor version.

## Requirements

- [Terraform](https://developer.hashicorp.com/terraform/downloads) 1.0 or
  later (CI tests the release pinned in
  [`test.yml`](.github/workflows/test.yml), kept current by Renovate).
  Migrating from `helm_release` needs 1.7 or later (`removed` and `import`
  blocks), or 1.8 or later for a `moved` block.
- Or [OpenTofu](https://opentofu.org/docs/intro/install/): CI runs the same
  acceptance tests, the `helm_release` migrations included, with the OpenTofu
  release pinned in [`test.yml`](.github/workflows/test.yml). Older OpenTofu
  releases are not tested.
- [Go](https://go.dev/dl/) (matching the `go` directive in `go.mod`) — only
  to build the provider from source.

## Documentation

- [Provider configuration](docs/index.md), including a GKE + Google Artifact
  Registry example
- [`nelm_release`](docs/resources/release.md)
- [`nelm_template`](docs/data-sources/template.md)
- [Migrating from `helm_release`](docs/guides/migrating-from-helm_release.md),
  with a section on moving from `helm_template` to `nelm_template`
- [Known limitations](docs/guides/known-limitations.md)

The Terraform Registry will render the same pages.

## Development

```sh
make install     # build the binary and install it for dev_overrides
make test        # gofmt, go vet, golangci-lint (if installed), go build, go test -race
make testacc     # acceptance tests against a LOCAL cluster (NELM_TEST_KUBE_CONTEXT)
make testacc-tofu  # the same acceptance tests driven by OpenTofu (tofu on PATH)
```

A locally built provider is run through Terraform's `dev_overrides`, which
skips `terraform init`; [`DEVELOPMENT.md`](DEVELOPMENT.md) covers that setup,
the acceptance tests' local-cluster guard, CI and the release process, and
[`CONTRIBUTING.md`](CONTRIBUTING.md) covers pull requests.

## Known limitations

[Known limitations](docs/guides/known-limitations.md) lists the known
limitations and the differences from `helm_release` that matter in
production, with their workarounds. Read it, and the migration guide, before
moving releases off `helm_release`.

## License

[Mozilla Public License 2.0](./LICENSE), except two files of code
copied from Nelm and Helm, which keep their Apache License 2.0: see
[`THIRD_PARTY_NOTICES`](./THIRD_PARTY_NOTICES).
