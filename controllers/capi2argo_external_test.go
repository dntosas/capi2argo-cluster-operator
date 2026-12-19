package controllers

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

// externalArgo is a second API server standing in for the cluster where
// ArgoCD runs, next to the one in TestMain that holds the CAPI objects.
type externalArgo struct {
	server *envtest.Environment
	client client.Client
	cfg    *rest.Config
}

func newExternalArgo(t *testing.T, namespace string) *externalArgo {
	t.Helper()

	server := &envtest.Environment{}

	cfg, err := server.Start()
	require.NoError(t, err)

	t.Cleanup(func() { _ = server.Stop() })

	c, err := client.New(cfg, client.Options{Scheme: scheme.Scheme})
	require.NoError(t, err)

	require.NoError(t, c.Create(context.Background(), &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}}))

	return &externalArgo{server: server, client: c, cfg: cfg}
}

func (a *externalArgo) secret(namespace string) (*corev1.Secret, error) {
	var s corev1.Secret

	key := types.NamespacedName{Name: "cluster-" + reconcileEnvClusterName, Namespace: namespace}

	return &s, a.client.Get(context.Background(), key, &s)
}

// reconcileExternal runs one reconciliation that writes the ArgoCD secret
// through argoClient.
func (e *reconcileEnv) reconcileExternal(argoClient client.Client, cfg Config) error {
	cfg.ArgoNamespace = e.argoNamespace

	r := &Capi2Argo{
		Client:     e.client,
		ArgoClient: argoClient,
		Log:        testLog,
		Scheme:     scheme.Scheme,
		Config:     cfg,
	}

	_, err := r.Reconcile(context.Background(), MockReconcileReq(reconcileEnvClusterName+"-kubeconfig", e.capiNamespace))

	return err
}

func TestReconcileWritesArgoSecretToExternalCluster(t *testing.T) {
	t.Parallel()

	env := newReconcileEnv(t, "external-write", map[string]string{
		"environment": "production",
		"take-along-label.capi-to-argocd.environment": "",
	})
	argo := newExternalArgo(t, env.argoNamespace)

	require.NoError(t, env.reconcileExternal(argo.client, Config{}))

	remote, err := argo.secret(env.argoNamespace)
	require.NoError(t, err)
	assert.Equal(t, "cluster", remote.Labels["argocd.argoproj.io/secret-type"])
	assert.Equal(t, "production", remote.Labels["environment"])

	// The CAPI side is left alone: nothing is written next to the CAPI secret.
	assert.False(t, env.argoSecretExists(t))

	// Take-along labels follow the Cluster on the remote secret.
	env.setClusterLabels(t, map[string]string{
		"environment": "staging",
		"take-along-label.capi-to-argocd.environment": "",
	})

	require.NoError(t, env.reconcileExternal(argo.client, Config{}))

	remote, err = argo.secret(env.argoNamespace)
	require.NoError(t, err)
	assert.Equal(t, "staging", remote.Labels["environment"])
}

func TestReconcileGarbageCollectsOnExternalCluster(t *testing.T) {
	t.Parallel()

	env := newReconcileEnv(t, "external-gc", nil)
	argo := newExternalArgo(t, env.argoNamespace)
	cfg := Config{EnableGarbageCollection: true}

	require.NoError(t, env.reconcileExternal(argo.client, cfg))

	_, err := argo.secret(env.argoNamespace)
	require.NoError(t, err)

	env.deleteCapiSecret(t)

	require.NoError(t, env.reconcileExternal(argo.client, cfg))

	_, err = argo.secret(env.argoNamespace)
	assert.True(t, apierrors.IsNotFound(err), "the remote secret should be gone, got %v", err)
}

func TestReconcileKeepsExternalArgoSecretWhenArgoClusterIsUnreachable(t *testing.T) {
	t.Parallel()

	env := newReconcileEnv(t, "external-outage", nil)
	argo := newExternalArgo(t, env.argoNamespace)
	cfg := Config{EnableGarbageCollection: true}

	require.NoError(t, env.reconcileExternal(argo.client, cfg))

	// The same cluster as seen from a client that cannot reach its API server.
	// Port 1 refuses connections at once, so the test does not wait on timeouts.
	downCfg := rest.CopyConfig(argo.cfg)
	downCfg.Host = "https://127.0.0.1:1"
	downCfg.Timeout = 2 * time.Second

	down, err := client.New(downCfg, client.Options{Scheme: scheme.Scheme})
	require.NoError(t, err)

	// A changed secret and a deleted secret both fail the reconcile, which
	// controller-runtime retries. Neither is read as "no ArgoCD secret".
	env.setClusterLabels(t, map[string]string{"changed": "true"})
	require.Error(t, env.reconcileExternal(down, cfg))

	env.deleteCapiSecret(t)
	require.Error(t, env.reconcileExternal(down, cfg))

	_, err = argo.secret(env.argoNamespace)
	assert.NoError(t, err, "the ArgoCD secret must survive the outage")

	// Once the cluster is reachable again, garbage collection goes through.
	require.NoError(t, env.reconcileExternal(argo.client, cfg))

	_, err = argo.secret(env.argoNamespace)
	assert.True(t, apierrors.IsNotFound(err), "got %v", err)
}

func TestLoadConfigFromEnvArgoKubeconfig(t *testing.T) {
	t.Setenv("ARGOCD_KUBECONFIG", "")

	cfg, err := LoadConfigFromEnv()
	require.NoError(t, err)
	assert.Empty(t, cfg.ArgoKubeconfig)

	t.Setenv("ARGOCD_KUBECONFIG", " /etc/argocd/kubeconfig ")

	cfg, err = LoadConfigFromEnv()
	require.NoError(t, err)
	assert.Equal(t, "/etc/argocd/kubeconfig", cfg.ArgoKubeconfig)
}
