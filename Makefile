SHELL = /usr/bin/env bash -o pipefail
.SHELLFLAGS = -ec
COMMIT = $(shell git log --pretty=format:'%h' -n 1)
VERSION = $(shell git describe --tags --match 'v*')
USER = $(shell id -u)
GROUP = $(shell id -g)
PROJECT = "capi2argo-cluster-operator"
GOBUILD_OPTS = -ldflags="-s -w -X main.Version=${VERSION} -X main.CommitHash=${COMMIT}"
GO_IMAGE_CI = "golangci/golangci-lint:v2.15.0"
IMAGE_TAG_BASE ?= "ghcr.io/dntosas/${PROJECT}"

# ENVTEST_K8S_VERSION refers to the version of kubebuilder assets to be downloaded by envtest binary.
ENVTEST_K8S_VERSION = 1.37.0

# Get the currently used golang install path (in GOPATH/bin, unless GOBIN is set)
ifeq (,$(shell go env GOBIN))
GOBIN=$(shell go env GOPATH)/bin
else
GOBIN=$(shell go env GOBIN)
endif

##@ General

.PHONY: help
help: ## Display this help.
	@awk 'BEGIN {FS = ":.*##"; printf "\nUsage:\n  make \033[36m<target>\033[0m\n"} /^[a-zA-Z_0-9-]+:.*?##/ { printf "  \033[36m%-15s\033[0m %s\n", $$1, $$2 } /^##@/ { printf "\n\033[1m%s\033[0m\n", substr($$0, 5) } ' $(MAKEFILE_LIST)

##@ Development

.PHONY: fmt
fmt: ## Run go fmt against code.
	go fmt ./...

.PHONY: vet
vet: ## Run go vet against code.
	go vet ./...

.PHONY: lint
lint: ## Run golangci-lint against code.
	golangci-lint run --timeout 5m --modules-download-mode=vendor --build-tags integration

.PHONY: test
test: envtest ## Run go tests against code.
	KUBEBUILDER_ASSETS="$(shell $(ENVTEST) use $(ENVTEST_K8S_VERSION) --bin-dir $(LOCALBIN) -p path)" go test -v -mod=vendor `go list ./...` -coverprofile cover.out

.PHONY: ci
ci: fmt vet lint test ## Run go fmt/vet/lint/tests against the code.

.PHONY: modsync
modsync: ## Run go mod tidy && vendor.
	go mod tidy && go mod vendor

##@ Helm chart
# Run by .github/workflows/helm-ci.yml. Needs helm; helm-unittest also needs
# its plugin: helm plugin install https://github.com/helm-unittest/helm-unittest

CHART_DIR := charts/capi2argo-cluster-operator
HELM_DOCS_VERSION := 1.11.0
KUBECONFORM_VERSION := 0.8.0
# Schemas for the custom resources the chart creates (ServiceMonitor).
CRD_SCHEMAS := https://raw.githubusercontent.com/datreeio/CRDs-catalog/main/{{.Group}}/{{.ResourceKind}}_{{.ResourceAPIVersion}}.json
KUBECONFORM := go run github.com/yannh/kubeconform/cmd/kubeconform@v$(KUBECONFORM_VERSION) -strict -summary -schema-location default -schema-location '$(CRD_SCHEMAS)'

HELM_DOCS := go run -ldflags "-X main.version=$(HELM_DOCS_VERSION)" github.com/norwoodj/helm-docs/cmd/helm-docs@v$(HELM_DOCS_VERSION) --chart-search-root $(CHART_DIR)

.PHONY: helm-docs
helm-docs: ## Regenerate the chart README from values.yaml comments (same invocation as scripts/release.py).
	$(HELM_DOCS)

.PHONY: helm-docs-check
helm-docs-check: ## Fail when the chart README does not match values.yaml (fix it with `make helm-docs`).
	$(HELM_DOCS) --dry-run | diff -u $(CHART_DIR)/README.md -

.PHONY: helm-lint
helm-lint: ## Lint the chart with the default values and with every optional object enabled.
	helm lint --strict $(CHART_DIR)
	helm lint --strict $(CHART_DIR) --values $(CHART_DIR)/ci/full-values.yaml

.PHONY: helm-unittest
helm-unittest: ## Run the chart unit tests in charts/*/tests.
	helm unittest --strict $(CHART_DIR)

.PHONY: helm-validate
helm-validate: ## Render the chart and validate the manifests against the Kubernetes schemas.
	helm template capi2argo $(CHART_DIR) --namespace capi2argo | $(KUBECONFORM) -
	helm template capi2argo $(CHART_DIR) --namespace capi2argo --values $(CHART_DIR)/ci/full-values.yaml | $(KUBECONFORM) -

.PHONY: helm-ci
helm-ci: helm-lint helm-unittest helm-validate helm-docs-check ## Run every chart check.

##@ Build

.PHONY: build
build: ## Build capi-to-argocd-operator binary.
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -a -mod=vendor ${GOBUILD_OPTS} -o ${PROJECT} main.go

.PHONY: build-darwin
build-darwin: ## Build capi-to-argocd-operator binary.
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -a -mod=vendor ${GOBUILD_OPTS} -o ${PROJECT} main.go

.PHONY: run
run: ## Run the controller from your host against your current kconfig context.
	go run -mod=vendor ./main.go

.PHONY: docker-build-dev
docker-build-dev: build ## Build docker image with the manager.
	docker build --build-arg BIN_DIR=. -t ${IMAGE_TAG_BASE}:dev --no-cache .

.PHONY: docker-push-dev
docker-push-dev: ## Push docker image with the manager.
	docker push ${IMAGE_TAG_BASE}:dev

.PHONY: helm-deploy-dev
helm-deploy-dev: ## Deploy helm chart with the manager.
	helm upgrade -i capi2argo charts/capi2argo-cluster-operator --set image.tag=dev

checksums:
	sha256sum bin/${PROJECT} > bin/${PROJECT}.sha256

##@ Release
# Normally driven by .github/workflows/release.yml from a `release:*` PR label.
# These targets are the manual fallback and run the same scripts/release.py.

RELEASE := python3 scripts/release.py

.PHONY: latest-tag
latest-tag: ## Print the latest vX.Y.Z tag.
	@$(RELEASE) latest-tag

.PHONY: next-version
next-version: ## Print the next tag for BUMP=patch|minor|major.
	@if [ -z "$(BUMP)" ]; then echo "usage: make next-version BUMP=patch|minor|major" >&2; exit 1; fi
	@$(RELEASE) next-version $(BUMP)

.PHONY: release-patch release-minor release-major
release-patch: ## Bump chart+image to the next patch, commit on main, tag and push (then dispatch helm-release.yml).
	$(RELEASE) release patch
release-minor: ## Same for the next minor.
	$(RELEASE) release minor
release-major: ## Same for the next major.
	$(RELEASE) release major

##@ Deployment

ifndef ignore-not-found
  ignore-not-found = false
endif

## Location to install dependencies to
LOCALBIN ?= $(shell pwd)/bin
$(LOCALBIN):
	mkdir -p $(LOCALBIN)

## Tool Binaries
KUSTOMIZE ?= $(LOCALBIN)/kustomize
CONTROLLER_GEN ?= $(LOCALBIN)/controller-gen
ENVTEST ?= $(LOCALBIN)/setup-envtest

## Tool Versions
KUSTOMIZE_VERSION ?= v4.5.7
CONTROLLER_TOOLS_VERSION ?= v0.16.5

.PHONY: controller-gen
controller-gen: $(CONTROLLER_GEN) ## Download controller-gen locally if necessary.
$(CONTROLLER_GEN): $(LOCALBIN)
	GOBIN=$(LOCALBIN) go install sigs.k8s.io/controller-tools/cmd/controller-gen@$(CONTROLLER_TOOLS_VERSION)

.PHONY: envtest
envtest: $(ENVTEST) ## Download envtest-setup locally if necessary.
$(ENVTEST): $(LOCALBIN)
	GOBIN=$(LOCALBIN) go install sigs.k8s.io/controller-runtime/tools/setup-envtest@latest

# go-get-tool will 'go get' any package $2 and install it to $1.
PROJECT_DIR := $(shell dirname $(abspath $(lastword $(MAKEFILE_LIST))))
define go-get-tool
@[ -f $(1) ] || { \
set -e ;\
TMP_DIR=$$(mktemp -d) ;\
cd $$TMP_DIR ;\
go mod init tmp ;\
echo "Downloading $(2)" ;\
GOBIN=$(PROJECT_DIR)/bin go get $(2) ;\
rm -rf $$TMP_DIR ;\
}
endef