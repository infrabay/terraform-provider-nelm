---
page_title: "Provider: Nelm"
description: |-
  The Nelm provider manages Helm chart releases on Kubernetes through the Nelm Go library, with a per-object plan diff that shows configuration changes and out-of-band drift, and renders charts like helm_template.
---

# Nelm Provider

The `nelm` provider manages Helm-chart-based releases on a Kubernetes cluster
through the [Nelm](https://github.com/werf/nelm) Go library — not the `helm`
CLI, and not the werf CLI. It calls Nelm's `action` package directly
in-process (`action.ReleasePlanInstall` and `action.ChartRender` for diffs,
`action.ReleaseInstall` for apply, `action.ReleaseUninstall` for destroy,
`action.ReleaseGet` for refresh, `action.ChartRender` again for the
`nelm_template` data source), so every plan and apply speaks Nelm's own
rendering, ordering, and resource-tracking logic rather than shelling out.

This is a community project. It is not affiliated with or endorsed by
werf/Flant, HashiCorp or the Helm project; Terraform and Helm are trademarks
of their respective owners.

Nelm is a Helm 4 alternative that keeps Helm chart and release
compatibility: release storage uses the same Secret/ConfigMap format Helm
writes (`sh.helm.release.v1.<name>.v<rev>` by default), so this provider can
adopt releases that were created with plain `helm install` — see the
resource docs' Import section. Releases
managed by `hashicorp/helm`'s `helm_release` are handed over without a
reinstall by following
[Migrating from `helm_release`](https://github.com/infrabay/terraform-provider-nelm/blob/main/docs/guides/migrating-from-helm_release.md);
**never** just rename `helm_release` to `nelm_release`, which uninstalls the
release. The resource docs' "Migrating from `helm_release`" section covers
how field ownership is handed over, and the one default that differs
(`no_remove_manual_changes`: fields added with `kubectl edit` are removed on
the next update).

Unlike `helm_release`, every plan renders the chart and shows each object's
changes and out-of-band drift, and an apply reverts that drift: an
out-of-band hotfix (`helm upgrade --reuse-values`, `helm rollback`,
`kubectl set image`) lasts only until the next apply of the root module.
`Secret` data and `set_sensitive` values are redacted from that diff, but a
secret passed through `values` or `set` is shown wherever the chart renders
it outside a `Secret` — see
[Sensitive values in non-`Secret` resources](https://github.com/infrabay/terraform-provider-nelm/blob/main/docs/resources/release.md#sensitive-values-in-non-secret-resources).
Charts whose templates generate random or time-based values are handled, but
a few template patterns can never converge or abort the apply; check
[Non-deterministic charts](https://github.com/infrabay/terraform-provider-nelm/blob/main/docs/resources/release.md#non-deterministic-charts)
before migrating, and set `diff_mode = "none"` on such a release for
`helm_release`-style plans.
[Known limitations](https://github.com/infrabay/terraform-provider-nelm/blob/main/docs/guides/known-limitations.md)
lists the other differences from `helm_release` and the provider's known
limitations, with workarounds; read it before migrating production
releases.

The provider has one resource, `nelm_release`, and one data source,
[`nelm_template`](https://github.com/infrabay/terraform-provider-nelm/blob/main/docs/data-sources/template.md),
which renders a chart without installing it, like the `helm` provider's
`helm_template`: offline by default, so it needs no cluster, or against the
provider's cluster with `validate = true`. Its outputs hold rendered
`Secret`s and `set_sensitive` values in cleartext. There is no
`nelm_release` data source and no chart-repository data source. The `nelm`
and `helm` providers can be used side by side, and migrating `helm_release`s
does not require removing the `helm` provider.

## Example Usage

```hcl
terraform {
  required_providers {
    nelm = {
      source = "infrabay/nelm"
    }
  }
}

provider "nelm" {
  kube_context = "my-cluster-context"
}

resource "nelm_release" "example" {
  name      = "example"
  namespace = "example-ns"
  # ${path.module} makes the reference independent of the directory the
  # terraform CLI is invoked from (a bare relative path would resolve
  # against the CLI's working directory, not this module's).
  chart = "${path.module}/charts/example"

  values = [
    file("${path.module}/values.yaml")
  ]
}
```

### GKE + a private OCI chart (Google Artifact Registry)

This mirrors a `hashicorp/helm` provider setup: connect to the cluster with an
inline `host` / `token` / `cluster_ca_certificate` from the `google` provider
(no kubeconfig context needed), and authenticate to a private OCI registry with
a `registries` block.

```hcl
data "google_client_config" "default" {}

data "google_container_cluster" "main" {
  name     = "my-cluster"
  location = "us-central1"
}

provider "nelm" {
  host                   = "https://${data.google_container_cluster.main.private_cluster_config[0].public_endpoint}"
  token                  = data.google_client_config.default.access_token
  cluster_ca_certificate = base64decode(data.google_container_cluster.main.master_auth[0].cluster_ca_certificate)

  registries = [
    {
      url      = "oci://us-central1-docker.pkg.dev"
      username = "oauth2accesstoken"
      password = data.google_client_config.default.access_token
    },
  ]
}

resource "nelm_release" "app" {
  name      = "app"
  namespace = "app-ns"
  chart     = "oci://us-central1-docker.pkg.dev/my-project/charts/app"
  version   = "0.2.0"

  # helm_release's OCI form is accepted too and resolves to the same chart:
  #   repository = "oci://us-central1-docker.pkg.dev/my-project/charts"
  #   chart      = "app"
}
```

Why the `registries` block is needed for OCI: Nelm's underlying Helm v4 OCI
client does not reliably use an external Docker credential helper (e.g.
`docker-credential-gcloud`) for some registries such as Artifact Registry — it
obtains a valid token yet the pull still returns `401`. Supplying a static
username/password here (written to a private, per-operation Docker
`config.json`) is what the `helm` provider's `registries` block does too, and it
authenticates reliably.

The access token is short-lived (about an hour, often less from a CI
runner's metadata server) and is **not refreshed** during a run: it is
captured when `google_client_config` is read, at the start of the run, and a
saved plan applied later uses the token captured when the plan was made. An
apply that outlives the token (a long readiness wait, many releases), or a
saved plan applied after it expired, fails mid-apply with `401
Unauthorized`, for the cluster connection and for `registries` alike. A
plan and apply in one short run, as most CI workflows do, is fine. For long
applies or saved plans, connect with a kubeconfig whose user runs an exec
plugin instead, which fetches a fresh token whenever one is needed:

```hcl
provider "nelm" {
  kube_config_base64 = base64encode(yamlencode({
    apiVersion      = "v1"
    kind            = "Config"
    current-context = "gke"
    clusters = [{
      name = "gke"
      cluster = {
        server                     = "https://${data.google_container_cluster.main.private_cluster_config[0].public_endpoint}"
        certificate-authority-data = data.google_container_cluster.main.master_auth[0].cluster_ca_certificate
      }
    }]
    users = [{
      name = "gke"
      user = {
        exec = {
          apiVersion         = "client.authentication.k8s.io/v1beta1"
          command            = "gke-gcloud-auth-plugin"
          provideClusterInfo = true
        }
      }
    }]
    contexts = [{ name = "gke", context = { cluster = "gke", user = "gke" } }]
  }))
}
```

`gke-gcloud-auth-plugin` must be on the `PATH` of the machine running
Terraform. `registries` has no exec equivalent: a registry password from a
data source is captured the same way, so a long apply can also fail pulling
a chart once the token has expired. A longer-lived registry credential
avoids that (for Artifact Registry, a service-account key with
`username = "_json_key"`), at the cost of a key to manage.

For the `helm` provider's settings and their `nelm` equivalents, see the
provider-block mapping in the
[migration guide](https://github.com/infrabay/terraform-provider-nelm/blob/main/docs/guides/migrating-from-helm_release.md#provider-configuration).

## Schema

### Optional

- `kube_config_paths` (List of String) Paths to kubeconfig files; contents
  are merged if more than one is given. A leading `~` is expanded and every
  file must exist. When unset, `KUBE_CONFIG_PATHS` or else `KUBE_CONFIG_PATH`
  is used (see [Choosing the cluster](#choosing-the-cluster)); `$KUBECONFIG`
  is not read.
- `kube_config_base64` (String, Sensitive) Base64-encoded kubeconfig
  content. Takes precedence over `kube_config_paths`.
- `kube_context` (String) Kubeconfig context to use; `KUBE_CTX` when unset,
  otherwise the kubeconfig's current-context. Set on its own (no
  `kube_config_paths` / `KUBE_CONFIG_PATH(S)`), the context is looked up in
  `~/.kube/config`. `KUBE_CTX` on its own does not do that: it only selects
  the context in a kubeconfig named some other way.
- `kube_qps` (Number) Queries-per-second limit for the Kubernetes client.
  Must be at least 1 if set. Nelm defaults to 30 if unset.
- `kube_burst` (Number) Burst limit for the Kubernetes client. Must be at
  least 1 if set. Nelm defaults to 100 if unset.
- `kube_request_timeout` (String) Timeout for individual Kubernetes API
  requests, as a Go duration string (e.g. `"30s"`). Unset means no timeout.
- `host` (String) Kubernetes API server URL (e.g. `"https://10.0.0.1"`).
  Mirrors the `kubernetes`/`helm` providers' `host`. When set, `host` + `token`
  + `cluster_ca_certificate` form a **standalone** connection (a complete
  kubeconfig is synthesized internally) that fully replaces
  `kube_config_paths`/`kube_config_base64`/`kube_context` — the ambient
  `~/.kube/config` is never read, so it can't collide with the current context.
  A missing scheme defaults to `https://`.
- `token` (String, Sensitive) Bearer token for the Kubernetes API (e.g.
  `data.google_client_config.default.access_token`).
- `cluster_ca_certificate` (String) PEM-encoded root certificate bundle for
  the API server (the decoded value, as with the other providers'
  `base64decode(...)`).
- `insecure` (Boolean) Skip TLS verification of the API server certificate.
  Testing only.
- `tls_server_name` (String) Server name for API TLS validation when it
  differs from the host.
- `registries` (List of Object, assigned with `=` — HCL block syntax is
  rejected) Static OCI registry credentials for pulling
  `oci://` charts (mirrors the `helm` provider's `registries`). Each element
  takes `url` (only the host is used; one entry per host), `username`, and
  `password` (Sensitive).
  Required for private registries whose credentials come from a Docker
  credential helper that Nelm's OCI client cannot use (see the GKE example
  above).

Kubernetes authentication can come either from a kubeconfig
(`kube_config_paths` / `kube_config_base64` / `kube_context` — client
certificates and exec-based auth plugins such as cloud-provider token helpers
all work as long as the kubeconfig is valid) or from the inline
`host`/`token`/`cluster_ca_certificate` fields above. Setting `host` selects
the inline path: a complete kubeconfig is built from those fields and used on
its own, so the two mechanisms never mix and the ambient `~/.kube/config` (and
whatever its current context is) is ignored entirely.

## Choosing the cluster

The provider only ever talks to a cluster the configuration names. It
resolves the connection in this order:

1. `host` set (non-empty): the inline connection above. Every kubeconfig
   attribute and environment variable below is ignored.
2. `kube_config_base64` set: that kubeconfig, with `kube_context` (or
   `KUBE_CTX`) selecting the context.
3. Kubeconfig files from `kube_config_paths`, or — only when that attribute
   is not set — from the `KUBE_CONFIG_PATHS` environment variable (a list
   separated like `PATH`), or else `KUBE_CONFIG_PATH`. The context is
   `kube_context`, or `KUBE_CTX` when that attribute is not set, or else the
   files' current-context. A leading `~` is expanded, and every file must
   exist: a typo'd path is a `Configure` error, not a silently skipped file.
4. Only the `kube_context` attribute set: that context in `~/.kube/config`
   (which must exist). This is the `provider "nelm" { kube_context = "..." }`
   shape from the example above. The `KUBE_CTX` variable alone is **not**
   enough (as with the `helm` provider): an exported variable can be
   ambient, so it only picks the context in a kubeconfig from 2 or 3.
5. **Nothing set: no cluster.** The provider never falls back to
   `~/.kube/config`'s current-context. Such a configuration is not an error
   by itself: `nelm_template` renders offline without a cluster. Every
   `nelm_release` fails with "No Kubernetes connection configured" (reported
   once for each `nelm_release` instance, at refresh for one in state and at
   validation or plan for a new one), and so does a `nelm_template` with
   `validate = true`.

The environment variables are the ones the `hashicorp/helm` and
`hashicorp/kubernetes` providers read, so a pipeline that exported them for
`helm_release` keeps targeting the same cluster; an attribute set in the
configuration always wins over its variable. `$KUBECONFIG` is deliberately
**not** read (the `helm` provider does not read
it either): tooling and CI auth actions set it ambiently, and it must not turn
an empty provider block into a working connection. Set
`kube_config_paths = ["~/.kube/staging.yaml"]` or export
`KUBE_CONFIG_PATH` instead. An in-cluster service account is not picked up
implicitly either; inside a pod, pass `host`, `token` and
`cluster_ca_certificate` (e.g. from the mounted service-account files).

> **Behavior change.** Earlier builds treated an empty provider
> configuration as `~/.kube/config`'s current-context and ignored
> `KUBE_CONFIG_PATH(S)` / `KUBE_CTX`. That made a forgotten
> `providers = { nelm = nelm.<alias> }` mapping on a module call — which
> makes Terraform instantiate an implicit, empty default `nelm` provider —
> silently plan and apply against whatever cluster the operator's `kubectl`
> pointed at (possibly production), and a refresh there drops every release
> it does not find from state. Every `nelm_release` of such a configuration
> now fails with "No Kubernetes connection configured"; name the cluster
> explicitly as above. Up to v0.1.2 the provider's `Configure` itself
> failed, which also ruled out offline `nelm_template` renders.

### Provider configuration known only at apply

The provider configuration may depend on values that are only known after
apply, e.g. `host` from a `google_container_cluster` resource created in the
same run, or a cluster data source that is read during apply because it has a
`depends_on` (resource- or module-level) on something with pending changes.
In that case:

- a **new** `nelm_release` plans with a warning ("Provider configuration not
  known at plan time") and an Unknown diff (`resources`, `status`,
  `revision`, `metadata`); Terraform configures the provider with the real
  values at apply, and the release is installed there;
- a release **already in state** cannot be refreshed or planned without its
  cluster, so the plan fails with an error explaining this. Apply the
  cluster change first (`terraform apply -target=...`), or — HashiCorp's own
  recommendation — keep the cluster and the releases on it in separate root
  modules.

A `nelm_template` data source read during that plan renders offline as
usual; with `validate = true`, or for an `oci://` chart while the
provider's `registries` attribute is not known yet, the read fails. See
the data source's
[Provider configuration known only at apply](https://github.com/infrabay/terraform-provider-nelm/blob/main/docs/data-sources/template.md#provider-configuration-known-only-at-apply).

The provider never contacts any cluster while its configuration is unknown.
Data sources whose inputs are known and that have no such `depends_on` (e.g.
`google_client_config`, or `google_container_cluster` looked up by a known
name) are read during plan and are not affected.

## Cluster permissions

The credentials the provider uses need the access `helm upgrade` needs for
the release: every kind the chart renders, and the release-storage Secrets
(or ConfigMaps) in the release namespace. **`terraform plan` needs the same
write access**: Nelm's plan runs a dry-run server-side apply of every
existing object, which the API server authorizes like a real `patch`, and
it can fix up objects' `managedFields` with a real patch (see
[`managedFields` and `terraform plan`](https://github.com/infrabay/terraform-provider-nelm/blob/main/docs/resources/release.md#managedfields-and-terraform-plan)).
With read-only plan credentials, plans fail or lose the API server's
validation. Nelm also keeps a lock ConfigMap named `werf-synchronization` in
every release namespace, whatever the storage driver, so applies and
destroys need `get`, `create`, `update` and `patch` on ConfigMaps there.
Before every install (each create and update of a release), Nelm runs a
dry-run server-side apply of that ConfigMap to tell whether the namespace
exists. If that is refused (`Forbidden` or `NotFound`), Nelm
server-side-applies the release's `Namespace` object instead, which needs
`patch` on Namespaces (and `create` for a missing one). With neither
`patch` on that ConfigMap nor `patch` on the Namespace, every create and
update fails. See
[Namespace lifecycle](https://github.com/infrabay/terraform-provider-nelm/blob/main/docs/resources/release.md#namespace-lifecycle)
and
[Known limitations](https://github.com/infrabay/terraform-provider-nelm/blob/main/docs/guides/known-limitations.md#provider-configuration-and-cluster-access).

`nelm_template` needs no cluster access unless `validate = true`; then it
only reads: discovery, the server version, and whatever objects the
chart's `lookup` calls read. It never reads the release's storage Secrets.

## Nelm feature gates

Nelm's feature-gate environment variables (`NELM_FEAT_*`) are **ignored**
by this provider: it pins every gate off when it starts, so a plan does not
depend on the environment Terraform happens to run in. Nelm v2 has two
gates left (`NELM_FEAT_PERIODIC_STACK_TRACES` and
`NELM_FEAT_ADOPT_DECKHOUSE_CONTROLLER_FIELDS`); the Nelm v1 gates such as
`NELM_FEAT_PREVIEW_V2` are gone. The provider also pins the Nelm v2 options
whose defaults differ from Nelm v1's behavior: `werf.io/sensitive`
redaction keeps its v1 meaning, an offline `nelm_template` render assumes
Kubernetes 1.20.0, deleted objects use `Foreground` propagation, a
non-string annotation or label value is dropped with a warning, rendered
objects are not validated against Nelm's built-in schemas (none are
fetched from the internet), and `patches.yaml` is not read. What
it cannot pin is listed in the
[CHANGELOG](https://github.com/infrabay/terraform-provider-nelm/blob/main/CHANGELOG.md)
and the
[known limitations](https://github.com/infrabay/terraform-provider-nelm/blob/main/docs/guides/known-limitations.md).

## Developing the provider

To build the provider from source and run it through Terraform's
`dev_overrides` (no `terraform init`), see
[`DEVELOPMENT.md`](https://github.com/infrabay/terraform-provider-nelm/blob/main/DEVELOPMENT.md).
