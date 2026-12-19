package controllers

import (
	"fmt"
	"os"
	"time"

	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

// Limits for the client that talks to the ArgoCD cluster. A rest.Config built
// from a kubeconfig has no timeout and client-go's default QPS and burst of
// 5 and 10, while the client of the local cluster gets 20 and 30 from
// controller-runtime. Every reconcile makes a live call here instead of
// reading an informer cache, so the lower defaults would silently stretch the
// resync interval on large fleets.
const (
	argoClientTimeout = 30 * time.Second
	argoClientQPS     = 20
	argoClientBurst   = 30
)

// LoadArgoRestConfig builds the client configuration for the cluster where
// ArgoCD runs from the kubeconfig at path.
//
// The file is parsed directly. clientcmd.BuildConfigFromFlags would fall back
// to the in-cluster configuration when the file is empty or has no current
// context, and the operator would then write the ArgoCD secrets to its own
// cluster without any error.
func LoadArgoRestConfig(path string) (*rest.Config, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // The path is the operator's own ARGOCD_KUBECONFIG setting.
	if err != nil {
		return nil, fmt.Errorf("read ArgoCD kubeconfig: %w", err)
	}

	cfg, err := clientcmd.RESTConfigFromKubeConfig(raw)
	if err != nil {
		return nil, fmt.Errorf("load ArgoCD kubeconfig %s: %w", path, err)
	}

	cfg.Timeout = argoClientTimeout
	cfg.QPS = argoClientQPS
	cfg.Burst = argoClientBurst

	return cfg, nil
}
