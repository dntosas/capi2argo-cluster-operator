package controllers

import (
	"encoding/base64"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const argoKubeconfigWithContext = `apiVersion: v1
kind: Config
clusters:
- name: argocd
  cluster:
    server: https://argocd.example.test:6443
users:
- name: caco
  user:
    token: secret
contexts:
- name: argocd
  context:
    cluster: argocd
    user: caco
current-context: argocd
`

func writeKubeconfig(t *testing.T, content string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "kubeconfig")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))

	return path
}

func TestLoadArgoRestConfig(t *testing.T) {
	t.Parallel()

	cfg, err := LoadArgoRestConfig(writeKubeconfig(t, argoKubeconfigWithContext))
	require.NoError(t, err)

	assert.Equal(t, "https://argocd.example.test:6443", cfg.Host)
	assert.Equal(t, argoClientTimeout, cfg.Timeout)
	assert.InDelta(t, float32(argoClientQPS), cfg.QPS, 0)
	assert.Equal(t, argoClientBurst, cfg.Burst)
}

// An empty kubeconfig, or one without a current context, must fail instead of
// falling back to the in-cluster configuration of the operator's own pod.
func TestLoadArgoRestConfigRejectsKubeconfigsThatWouldFallBackToInCluster(t *testing.T) {
	t.Setenv("KUBERNETES_SERVICE_HOST", "10.0.0.1")
	t.Setenv("KUBERNETES_SERVICE_PORT", "443")

	noCurrentContext := `apiVersion: v1
kind: Config
clusters:
- name: argocd
  cluster:
    server: https://argocd.example.test:6443
users:
- name: caco
  user:
    token: secret
contexts:
- name: argocd
  context:
    cluster: argocd
    user: caco
`

	tests := []struct {
		testName string
		content  string
	}{
		{"empty file", ""},
		{"no current-context", noCurrentContext},
	}

	for _, tt := range tests {
		t.Run(tt.testName, func(t *testing.T) {
			cfg, err := LoadArgoRestConfig(writeKubeconfig(t, tt.content))

			require.Error(t, err)
			assert.Nil(t, cfg)
		})
	}
}

func TestLoadArgoRestConfigMissingFile(t *testing.T) {
	t.Parallel()

	_, err := LoadArgoRestConfig(filepath.Join(t.TempDir(), "absent"))
	require.Error(t, err)
}

func TestNewArgoClientReadsFromTheClusterOfTheKubeconfig(t *testing.T) {
	t.Parallel()

	var token atomic.Value

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		switch r.URL.Path {
		case "/api":
			_, _ = w.Write([]byte(`{"kind":"APIVersions","versions":["v1"]}`))
		case "/apis":
			_, _ = w.Write([]byte(`{"kind":"APIGroupList","apiVersion":"v1","groups":[]}`))
		case "/api/v1":
			_, _ = w.Write([]byte(`{"kind":"APIResourceList","apiVersion":"v1","groupVersion":"v1",` +
				`"resources":[{"name":"secrets","namespaced":true,"kind":"Secret","verbs":["get"]}]}`))
		case "/api/v1/namespaces/argocd/secrets/cluster-a":
			token.Store(r.Header.Get("Authorization"))

			_, _ = w.Write([]byte(`{"kind":"Secret","apiVersion":"v1","metadata":{"name":"cluster-a","namespace":"argocd"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)

	// client-go sends the token of a kubeconfig only over TLS.
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	kubeconfig := strings.Replace(argoKubeconfigWithContext, "server: https://argocd.example.test:6443",
		"server: "+server.URL+"\n    certificate-authority-data: "+base64.StdEncoding.EncodeToString(ca), 1)

	c, err := NewArgoClient(logr.Discard(), writeKubeconfig(t, kubeconfig), clientgoscheme.Scheme)
	require.NoError(t, err)

	var secret corev1.Secret

	require.NoError(t, c.Get(t.Context(), client.ObjectKey{Namespace: "argocd", Name: "cluster-a"}, &secret))
	assert.Equal(t, "cluster-a", secret.Name)
	assert.Equal(t, "Bearer secret", token.Load())
}

func TestNewArgoClientWithoutKubeconfig(t *testing.T) {
	t.Parallel()

	c, err := NewArgoClient(logr.Discard(), "", clientgoscheme.Scheme)
	require.NoError(t, err)
	assert.Nil(t, c)
}

func TestNewArgoClientErrors(t *testing.T) {
	t.Parallel()

	badCA := strings.Replace(argoKubeconfigWithContext, "    server:",
		"    certificate-authority-data: bm90IGEgY2VydGlmaWNhdGU=\n    server:", 1)

	tests := []struct {
		testName string
		path     string
		want     string
	}{
		{"missing file", filepath.Join(t.TempDir(), "absent"), "read ArgoCD kubeconfig"},
		{"CA that is not a certificate", writeKubeconfig(t, badCA), "create ArgoCD cluster client"},
	}

	for _, tt := range tests {
		t.Run(tt.testName, func(t *testing.T) {
			t.Parallel()

			c, err := NewArgoClient(logr.Discard(), tt.path, clientgoscheme.Scheme)
			require.ErrorContains(t, err, tt.want)
			assert.Nil(t, c)
		})
	}
}
