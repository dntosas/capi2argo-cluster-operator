# Capi2Argo Cluster Operator

[![CI](https://github.com/dntosas/capi2argo-cluster-operator/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/dntosas/capi2argo-cluster-operator/actions/workflows/ci.yml) | [![Go Report](https://goreportcard.com/badge/github.com/dntosas/capi2argo-cluster-operator)](https://goreportcard.com/badge/github.com/dntosas/capi2argo-cluster-operator) | [![Go Release](https://github.com/dntosas/capi2argo-cluster-operator/actions/workflows/go-release.yml/badge.svg)](https://github.com/dntosas/capi2argo-cluster-operator/actions/workflows/go-release.yml) | [![Helm Chart Release](https://github.com/dntosas/capi2argo-cluster-operator/actions/workflows/helm-release.yml/badge.svg)](https://github.com/dntosas/capi2argo-cluster-operator/actions/workflows/helm-release.yml) | [![codecov](https://codecov.io/gh/dntosas/capi2argo-cluster-operator/branch/main/graph/badge.svg?token=5GDS0GGTY3)](https://codecov.io/gh/dntosas/capi2argo-cluster-operator)

**Capi-2-Argo Cluster Operator (CACO)** converts [ClusterAPI](https://cluster-api.sigs.k8s.io/) cluster credentials into [ArgoCD](https://argo-cd.readthedocs.io/en/stable/) cluster definitions and keeps them synchronized. It bridges the automation gap for teams that use ClusterAPI to provision Kubernetes clusters and ArgoCD to manage workloads on them.

## The Problem

[ClusterAPI](https://cluster-api.sigs.k8s.io/) provides declarative APIs for provisioning, upgrading, and operating multiple Kubernetes clusters. [ArgoCD](https://argo-cd.readthedocs.io/en/stable/) is a GitOps continuous delivery tool that deploys applications to target Kubernetes clusters.

A typical pipeline looks like this:

![flow-without-capi2argo](docs/flow-without-operator.png)

1. Git holds Kubernetes cluster definitions as CRDs
2. ArgoCD watches these resources from Git
3. ArgoCD deploys definitions on a Management Cluster
4. ClusterAPI reconciles the definitions
5. ClusterAPI provisions clusters on the cloud provider
6. ClusterAPI stores provisioned cluster credentials as Kubernetes Secrets
7. :x: **ArgoCD has no way to discover and authenticate to the new clusters**

## The Solution

CACO watches for CAPI-managed kubeconfig secrets, converts them into ArgoCD-compatible cluster secrets, and keeps them in sync. This closes the loop:

1. CACO detects CAPI cluster secrets
2. CACO converts them to ArgoCD cluster definitions
3. CACO creates/updates them in the ArgoCD namespace
4. ArgoCD discovers the new clusters
5. :heavy_check_mark: **ArgoCD deploys workloads to CAPI-provisioned clusters**

![flow-with-capi2argo](docs/flow-with-operator.png)

### Secret Transformation

CACO transforms a CAPI kubeconfig secret:

```yaml
kind: Secret
apiVersion: v1
type: cluster.x-k8s.io/secret
metadata:
  labels:
    cluster.x-k8s.io/cluster-name: my-cluster
  name: my-cluster-kubeconfig
data:
  value: << base64-encoded kubeconfig >>
```

Into an ArgoCD cluster secret:

```yaml
kind: Secret
apiVersion: v1
type: Opaque
metadata:
  labels:
    argocd.argoproj.io/secret-type: cluster
    capi-to-argocd/owned: "true"
  name: cluster-my-cluster
  namespace: argocd
stringData:
  name: my-cluster
  server: https://my-cluster.example.com:6443
  config: |
    {
      "tlsClientConfig": {
        "caData": "<base64-ca>",
        "certData": "<base64-cert>",
        "keyData": "<base64-key>"
      }
    }
```

## Installation

### Helm (Recommended)

```console
helm repo add capi2argo https://dntosas.github.io/capi2argo-cluster-operator/
helm repo update
helm upgrade -i capi2argo capi2argo/capi2argo-cluster-operator
```

See the [chart values](./charts/capi2argo-cluster-operator/README.md) for all available configuration options.

### Verifying Releases

Releases after `v1.5.0` are signed keylessly with [Sigstore cosign](https://docs.sigstore.dev) from the tagged release workflow and carry [GitHub build provenance attestations](https://docs.github.com/en/actions/security-for-github-actions/using-artifact-attestations). No long-lived signing key exists. To verify an image:

```console
cosign verify ghcr.io/dntosas/capi2argo-cluster-operator:vX.Y.Z \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-identity-regexp '^https://github.com/dntosas/capi2argo-cluster-operator/\.github/workflows/go-release\.yml@refs/tags/v'
```

or, with the GitHub CLI: `gh attestation verify oci://ghcr.io/dntosas/capi2argo-cluster-operator:vX.Y.Z --owner dntosas`.

Each release also ships an SPDX SBOM per archive and a signed `checksums.txt`.

## Configuration

CACO is configured through environment variables (set via Helm values):

| Environment Variable | Helm Value | Default | Description |
|---|---|---|---|
| `ARGOCD_NAMESPACE` | `argoCDNamespace` | `argocd` | Namespace where ArgoCD cluster secrets are created |
| `ALLOWED_NAMESPACES` | `allowedNamespaces` | `""` (all) | Comma-separated list of namespaces to watch. Entries can be patterns such as `team-*`. Empty means all namespaces |
| `ENABLE_GARBAGE_COLLECTION` | `garbageCollectionEnabled` | `false` | Delete ArgoCD secrets when the corresponding CAPI secret is deleted |
| `ENABLE_NAMESPACED_NAMES` | `namespacedNamesEnabled` | `false` | Prepend cluster namespace to ArgoCD secret names to avoid collisions |
| `ENABLE_AUTO_LABEL_COPY` | *(via `extraEnvVars`)* | `false` | Automatically copy all non-system labels from CAPI Cluster to ArgoCD secret |
| `ENABLE_AUTO_ANNOTATION_COPY` | `autoAnnotationCopyEnabled` | `false` | Automatically copy all non-system annotations from CAPI Cluster to ArgoCD secret |
| `ENABLE_CAPI_CLUSTER_NAME` | `capiClusterNameEnabled` | `false` | Name the ArgoCD cluster after the CAPI Cluster instead of the cluster name found in its kubeconfig |
| `ARGOCD_KUBECONFIG` | `argoCDKubeconfig.existingSecret` | `""` (local cluster) | Path to a kubeconfig for the cluster where ArgoCD runs, when it is not the cluster the operator runs in. See [External ArgoCD](#external-argocd) |
| `ARGOCD_EXEC_PROVIDER_CONFIG` | `execProviderConfig` | `""` (disabled) | JSON ArgoCD `execProviderConfig` used for clusters labelled `auth-mode.capi-to-argocd: exec` |

### CLI Flags

| Flag | Default | Description |
|---|---|---|
| `--sync-duration` | `45s` | How often to re-sync cluster secrets |
| `--metrics-bind-address` | `:8080` | Address for the Prometheus metrics endpoint |
| `--health-probe-bind-address` | `:8081` | Address for health/readiness probes |
| `--leader-elect` | `false` | Enable leader election for HA deployments |
| `--debug` | `false` | Enable debug logging |
| `--dry-run` | `false` | Run without making changes |

With the Helm chart, set `leaderElection: true` to pass `--leader-elect` and create the Role it needs in the release namespace. Enable it whenever `replicaCount` is greater than 1.

## Features

### Namespace Filtering

By default CACO watches all namespaces for CAPI secrets. To limit it to specific namespaces, set a comma-separated list:

```yaml
# values.yaml
allowedNamespaces: "team-a,team-b,production"
```

Or via environment variable:

```bash
ALLOWED_NAMESPACES=team-a,team-b,production
```

Entries can also be patterns, where `*` stands for any run of characters and `?` for a single one:

```yaml
# values.yaml
allowedNamespaces: "cluster-*,argocd"
```

This watches `argocd` and every namespace whose name starts with `cluster-`. An entry without those characters matches that one namespace only. Patterns follow the syntax of Go's [`path.Match`](https://pkg.go.dev/path#Match), so character classes such as `team-[ab]` work as well. A malformed pattern stops the operator at startup.

Secrets in namespaces not in the list are ignored entirely (they don't even trigger reconciliation).

### Garbage Collection

When enabled, CACO deletes the corresponding ArgoCD secret when a CAPI kubeconfig secret is deleted:

```yaml
# values.yaml
garbageCollectionEnabled: true
```

### Ignoring Clusters

To exclude a specific cluster from being synced to ArgoCD, add the ignore label to the `Cluster` resource:

```yaml
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata:
  name: my-cluster
  labels:
    ignore-cluster.capi-to-argocd: ""
```

### Take-Along Labels

CACO can copy labels from a `Cluster` resource to the generated ArgoCD secret. This is useful for ArgoCD [ApplicationSet generators](https://argo-cd.readthedocs.io/en/stable/operator-manual/applicationset/) that select clusters by label.

Add a label with the format `take-along-label.capi-to-argocd.<label-key>: ""`:

```yaml
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata:
  name: my-cluster
  namespace: default
  labels:
    env: production
    team: platform
    take-along-label.capi-to-argocd.env: ""
    take-along-label.capi-to-argocd.team: ""
```

The resulting ArgoCD secret will include:

```yaml
metadata:
  labels:
    env: production
    team: platform
    taken-from-cluster-label.capi-to-argocd.env: ""
    taken-from-cluster-label.capi-to-argocd.team: ""
```

### Auto Label Copy

As an alternative to take-along labels, enable automatic copying of **all** non-system labels:

```bash
ENABLE_AUTO_LABEL_COPY=true
```

This copies every label from the Cluster resource to the ArgoCD secret, except:
- `kubernetes.io/*` (system labels)
- `cluster.x-k8s.io/*` (CAPI internal labels)
- `capi-to-argocd/*` (controller internal labels)

A label that is removed from the Cluster is also removed from the ArgoCD secret. For this, the copied keys are listed in the `capi-to-argocd/auto-copied-labels` annotation of the secret.

### Take-Along Annotations

CACO can copy annotations from a `Cluster` resource to the generated ArgoCD secret. This is particularly useful for values that contain characters forbidden in Kubernetes labels (e.g., `/` in branch names like `feat/test`).

Add an annotation with the format `take-along-annotation.capi-to-argocd.<annotation-key>: ""`:

```yaml
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata:
  name: my-cluster
  namespace: default
  annotations:
    my-branch-name: "feat/test"
    my.domain.com/revision: "abc123"
    take-along-annotation.capi-to-argocd.my-branch-name: ""
    take-along-annotation.capi-to-argocd.my.domain.com/revision: ""
```

The resulting ArgoCD secret will include:

```yaml
metadata:
  annotations:
    my-branch-name: "feat/test"
    my.domain.com/revision: "abc123"
    taken-from-cluster-annotation.capi-to-argocd.my-branch-name: ""
    taken-from-cluster-annotation.capi-to-argocd.my.domain.com/revision: ""
```

### Auto Annotation Copy

As an alternative to take-along annotations, enable automatic copying of **all** non-system annotations:

```bash
ENABLE_AUTO_ANNOTATION_COPY=true
```

Or via Helm:

```yaml
# values.yaml
autoAnnotationCopyEnabled: true
```

This copies every annotation from the Cluster resource to the ArgoCD secret, except:
- `kubernetes.io/*` (system annotations)
- `cluster.x-k8s.io/*` (CAPI internal annotations)
- `capi-to-argocd/*` (controller internal annotations)
- `kubectl.kubernetes.io/*` (kubectl bookkeeping annotations)

An annotation that is removed from the Cluster is also removed from the ArgoCD secret. For this, the copied keys are listed in the `capi-to-argocd/auto-copied-annotations` annotation of the secret.

### Exec Provider Authentication

By default the ArgoCD secret carries the credentials found in the CAPI kubeconfig, usually the cluster admin client certificate. A cluster can opt out of that, so ArgoCD authenticates with an identity of its own, for example a projected ServiceAccount token that the workload cluster trusts through OIDC.

Configure the exec provider once:

```yaml
# values.yaml
execProviderConfig:
  command: /bin/sh
  args:
    - -c
    - |
      printf '{"apiVersion":"client.authentication.k8s.io/v1","kind":"ExecCredential","status":{"token":"%s"}}' \
        "$(cat /var/run/secrets/argocd/token)"
  apiVersion: client.authentication.k8s.io/v1
```

`execProviderConfig` takes the fields of ArgoCD's own `execProviderConfig`: `command`, `args`, `env`, `apiVersion` and `installHint`, plus `provideClusterInfo` and `config` on ArgoCD 3.5 or later. `command` and `apiVersion` are required, and `apiVersion` must be `client.authentication.k8s.io/v1` or `client.authentication.k8s.io/v1beta1`.

Then label each `Cluster` that should use it:

```yaml
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata:
  name: my-cluster
  labels:
    auth-mode.capi-to-argocd: exec
```

The resulting ArgoCD secret keeps the CA from the kubeconfig and replaces the credentials:

```json
{
  "tlsClientConfig": { "caData": "<base64-ca>" },
  "execProviderConfig": {
    "command": "/bin/sh",
    "args": ["-c", "..."],
    "apiVersion": "client.authentication.k8s.io/v1"
  }
}
```

The command runs inside the ArgoCD application controller and server pods, so it must exist in the ArgoCD image. Removing the label switches the cluster back to the kubeconfig credentials on the next sync. An invalid `execProviderConfig` stops the operator at startup.

A cluster that carries the label never gets the kubeconfig credentials. If `execProviderConfig` is empty, or the label value is anything other than `exec`, syncing that cluster fails with an error: an existing ArgoCD secret is left as it is and no new one is created.

Two things to keep in mind when deciding what the command returns:

- The same command runs for every cluster labelled `exec`. With a setup like the example above, ArgoCD presents the same token to each of their API servers. If the workload clusters trust the same issuer and audience, a token received by one cluster is valid on the others until it expires. Keep token lifetimes short and use a separate audience per cluster where you can. On ArgoCD 3.5 or later, `provideClusterInfo: true` passes the server URL of the cluster to the command, so it can pick a token for that cluster.
- The server URL and CA in the ArgoCD secret come from the `<cluster>-kubeconfig` secret. Anyone who can create a `Cluster` and its kubeconfig secret in a namespace the operator watches, and set the label, chooses where ArgoCD sends that token. Use `ALLOWED_NAMESPACES` to limit the operator to namespaces where that is acceptable.

### External ArgoCD

ArgoCD registers a cluster from a labelled Secret in its own namespace. When ArgoCD runs in a different cluster than the operator, point the operator at that cluster with a kubeconfig. CAPI Secrets and Clusters are still read from the cluster the operator runs in; only the ArgoCD cluster secrets (get, create, update, list and delete) go through the kubeconfig. The secret content, take-along labels and annotations, ownership label and garbage collection work as before.

Create a Secret in the release namespace with the kubeconfig and reference it:

```yaml
# values.yaml
argoCDKubeconfig:
  existingSecret: argocd-cluster-kubeconfig
  key: kubeconfig
```

The identity in that kubeconfig only needs a namespaced Role in the ArgoCD namespace of the ArgoCD cluster:

```yaml
rules:
  - apiGroups: [""]
    resources: ["secrets"]
    verbs: ["get", "list", "create", "update", "delete"]
```

Things to know:

- Use a ServiceAccount token on the ArgoCD cluster. The operator image is `gcr.io/distroless/static`, so it has no shell and none of `aws`, `gke-gcloud-auth-plugin` or `kubelogin`: the kubeconfigs that EKS, GKE and AKS hand out use those as `exec` plugins and do not work as they are. This was not tried with an `exec` entry.
- The kubeconfig is parsed at startup, and an empty file or one without `current-context` stops the operator with an error. References to other files inside it, such as `certificate-authority` or `tokenFile`, are not resolved against the kubeconfig's directory, so use absolute paths or inline data.
- Token rotation: a token inline in the kubeconfig is read once, so replacing it needs a restart of the pod. With `tokenFile` pointing to a second key of the same Secret (for example `/etc/capi2argo/argocd/token`), client-go picks up a replaced token about a minute later without a restart. This was checked with a test against a local TLS server, not in a pod.
- Each reconcile makes a live call to the ArgoCD cluster with a 30 second timeout, and the client is limited to 20 requests per second with a burst of 30.
- Calls to the ArgoCD cluster are not cached. If it cannot be reached, the reconcile fails and is retried. A failed read is never taken as "the ArgoCD secret does not exist", so an outage does not delete or recreate anything. The operator starts even when the ArgoCD cluster is down.
- Both the operator pod and ArgoCD need network access: the operator to the API server of the ArgoCD cluster, and ArgoCD to the API server of each workload cluster.
- The ArgoCD secret carries the credentials from the CAPI kubeconfig, so with an external ArgoCD those credentials leave the management cluster. [Exec Provider Authentication](#exec-provider-authentication) avoids that.
- Garbage collection finds ArgoCD secrets by the CAPI secret name and namespace they were made from. `namespacedNamesEnabled` only separates clusters whose namespaces differ. When several management clusters write to one ArgoCD, the combination of namespace and cluster name must be unique across all of them: two management clusters that both have `default/prod` produce the same secret name and the same source labels, overwrite each other on every sync, and either one deleting its cluster removes the shared secret.

### Namespaced Names

When managing clusters across multiple namespaces, name collisions can occur (e.g., two namespaces both have a cluster named `prod`). Enable namespaced names to prepend the namespace:

```yaml
# values.yaml
namespacedNamesEnabled: true
```

This changes the ArgoCD secret name from `cluster-prod` to `cluster-<namespace>-prod`.

### CAPI Cluster Name

By default the ArgoCD cluster is named after the cluster entry in the CAPI kubeconfig. Some providers do not use the CAPI Cluster name there: GKE kubeconfigs, for example, call the cluster `gke_<project>_<location>_<cluster>`. Enable this option to name the ArgoCD cluster after the CAPI Cluster instead:

```yaml
# values.yaml
capiClusterNameEnabled: true
```

For a Cluster called `my-cluster`, the `name` in the ArgoCD secret then is `my-cluster`, or `<namespace>-my-cluster` with namespaced names enabled.

Enabling it on a running installation renames the existing ArgoCD clusters on the next sync. Applications and ApplicationSets that refer to a cluster by name have to be updated.

### Cluster API Versions

CACO reads `Cluster` objects through whichever API version the management cluster prefers: `v1beta2` on Cluster API v1.11 and later, `v1beta1` on older releases. It only uses the name, labels and annotations of a Cluster, so there is nothing to configure.

The version is chosen when CACO starts. After upgrading Cluster API from a release older than v1.11, restart CACO so that it moves to `v1beta2`; until then it keeps reading `v1beta1`, which works but is deprecated.

### Rancher Support

CACO supports Rancher-managed clusters that use `Opaque` secret types instead of the standard CAPI type. Opaque secrets are accepted if they carry the `cluster.x-k8s.io/cluster-name` label.

### Prometheus Metrics

CACO exposes custom metrics on the `/metrics` endpoint:

| Metric | Type | Description |
|---|---|---|
| `caco_argocd_secrets_created_total` | Counter | Total ArgoCD cluster secrets created |
| `caco_argocd_secrets_updated_total` | Counter | Total ArgoCD cluster secrets updated |
| `caco_argocd_secrets_deleted_total` | Counter | Total ArgoCD cluster secrets deleted |

Enable the ServiceMonitor in the Helm chart:

```yaml
metrics:
  enabled: true
  serviceMonitor:
    enabled: true
```

## Use Cases

1. **DRY Production Pipelines** - Everything as testable, version-controlled code
2. **Automated Credential Management** - No manual steps, UI clicks, or cron scripts
3. **End-to-End Infrastructure Testing** - Bundle cluster provisioning and workload deployment
4. **Dynamic Environments** - Automatically register new clusters with ArgoCD as they are provisioned

## Development

### Prerequisites

- Go 1.27+
- A running Kubernetes cluster (or [kind](https://kind.sigs.k8s.io/) for local development)
- [envtest](https://book.kubebuilder.io/reference/envtest.html) binaries (installed automatically via `make envtest`)

### Common Commands

```console
make fmt          # Format code
make vet          # Run go vet
make lint         # Run golangci-lint
make test         # Run tests (unit + integration via envtest)
make ci           # Run fmt + vet + lint + test
make build        # Build the binary (linux/amd64)
make build-darwin # Build the binary (darwin/arm64)
make run          # Run the controller locally against current kubeconfig
make modsync      # Run go mod tidy + vendor
```

### Local Development with Helm

```console
make docker-build-dev   # Build dev Docker image
make helm-deploy-dev    # Deploy to current cluster via Helm
```

### Helm Chart Checks

The chart has unit tests in [`charts/capi2argo-cluster-operator/tests`](./charts/capi2argo-cluster-operator/tests), written for [helm-unittest](https://github.com/helm-unittest/helm-unittest). They need Helm and the plugin:

```console
helm plugin install https://github.com/helm-unittest/helm-unittest
```

```console
make helm-lint        # Lint the chart
make helm-unittest    # Run the chart unit tests
make helm-validate    # Validate the rendered manifests against the Kubernetes schemas
make helm-docs-check  # Check that the chart README matches values.yaml
make helm-ci          # Run all of the above
make helm-docs        # Regenerate the chart README after changing values.yaml
```

## Releasing

CACO follows [Semantic Versioning](https://semver.org). The application and the Helm chart are released in lockstep: tag `vX.Y.Z` ships chart `X.Y.Z`, whose `appVersion` and default `image.tag` point at the same release.

Releases are cut automatically. A pull request merged into `main` with a `release:patch`, `release:minor` or `release:major` label bumps the chart and image version on `main`, tags it, publishes the binaries and the image, and then publishes the chart. Maintainers can also run the `Cut Release` workflow by hand and choose the bump.

Breaking changes are marked with a `!` in the commit subject and listed under "Breaking changes" in the release notes.

## Contributing

Contributions are welcome! Feel free to open issues or pull requests.
