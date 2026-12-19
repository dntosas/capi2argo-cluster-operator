package controllers

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
