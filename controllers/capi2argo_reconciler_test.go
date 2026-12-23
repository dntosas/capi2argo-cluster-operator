package controllers

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

var (
	testRestCfg   *rest.Config
	k8sClient     client.Client
	testEnv       *envtest.Environment
	testCtx       context.Context
	testCancel    context.CancelFunc
	testC2A       *Capi2Argo
	testLog       = ctrl.Log.WithName("test")
	testNamespace = "test"
	testConfig    = Config{
		ArgoNamespace: "argocd",
		// Keep the controller started in TestMain out of the namespaces that
		// other tests reconcile with their own configuration.
		AllowedNamespaces:       []string{testNamespace},
		EnableGarbageCollection: false,
		EnableNamespacedNames:   false,
		EnableAutoLabelCopy:     false,
		EnableCapiClusterName:   false,
	}
)

func TestMain(m *testing.M) {
	logf.SetLogger(zap.New(zap.WriteTo(os.Stdout), zap.UseDevMode(true)))

	testEnv = &envtest.Environment{
		// Serve Cluster the way Cluster API does since v1.11.
		CRDs: []*apiextensionsv1.CustomResourceDefinition{MockClusterCRD("v1beta2", "v1beta1")},
	}

	var err error

	testRestCfg, err = testEnv.Start()
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to start test environment: %v\n", err)
		os.Exit(1)
	}

	k8sManager, err := ctrl.NewManager(testRestCfg, ctrl.Options{
		Scheme: scheme.Scheme,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to create manager: %v\n", err)
		os.Exit(1)
	}

	testC2A = &Capi2Argo{
		Client: k8sManager.GetClient(),
		Log:    testLog,
		Scheme: k8sManager.GetScheme(),
		Config: testConfig,
	}

	if err = testC2A.SetupWithManager(k8sManager); err != nil {
		fmt.Fprintf(os.Stderr, "failed to setup controller: %v\n", err)
		os.Exit(1)
	}

	testCtx, testCancel = context.WithCancel(context.TODO())

	go func() {
		if err := k8sManager.Start(testCtx); err != nil {
			fmt.Fprintf(os.Stderr, "failed to start manager: %v\n", err)
		}
	}()

	k8sClient = k8sManager.GetClient()

	exitCode := m.Run()

	testCancel()
	time.Sleep(2 * time.Second)

	_ = testEnv.Stop()

	os.Exit(exitCode)
}

func TestReconcile(t *testing.T) {
	t.Parallel()

	err := MockReconcileEnv()
	require.NoError(t, err, "failed to set up reconcile test environment")

	tests := []struct {
		testName    string
		testMock    reconcile.Request
		expectedErr error
	}{
		{"process valid secret", MockReconcileReq("valid-kubeconfig", testNamespace), nil},
		{"process existing valid secret", MockReconcileReq("cluster-test", testConfig.ArgoNamespace), nil},
		{"process secret with wrong Data[key]", MockReconcileReq("err-key-kubeconfig", testNamespace), ErrWrongSecretKey},
		{"process secret with wrong Type", MockReconcileReq("err-type-kubeconfig", testNamespace), ErrWrongSecretType},
		{"process Rancher secret (Opaque type)", MockReconcileReq("rancher-valid-kubeconfig", testNamespace), nil},
	}
	for _, tt := range tests {
		t.Run(tt.testName, func(t *testing.T) {
			t.Parallel()

			r, err := testC2A.Reconcile(context.Background(), tt.testMock)
			if tt.expectedErr != nil {
				assert.Error(t, err)
				assert.ErrorIs(t, err, tt.expectedErr)
			} else {
				assert.NotNil(t, r)
				assert.NoError(t, err)
			}
		})
	}
}

// reconcileEnvClusterName is the CAPI cluster created by newReconcileEnv.
const reconcileEnvClusterName = "workload"

// authModeExecProviderJSON is authModeExecProvider as ArgoCD reads it from the secret.
const authModeExecProviderJSON = `{"command":"/bin/sh","args":["-c","cat /var/run/token"],"apiVersion":"client.authentication.k8s.io/v1"}`

func authModeExecProvider() *ArgoExecProviderConfig {
	return &ArgoExecProviderConfig{
		Command:    "/bin/sh",
		Args:       []string{"-c", "cat /var/run/token"},
		APIVersion: "client.authentication.k8s.io/v1",
	}
}

// argoSecretConfig is the decoded "config" key of an ArgoCD cluster secret.
type argoSecretConfig struct {
	TLSClientConfig    map[string]string `json:"tlsClientConfig"`
	BearerToken        *string           `json:"bearerToken"`
	ExecProviderConfig json.RawMessage   `json:"execProviderConfig"`
}

// reconcileEnv is a CAPI cluster whose kubeconfig holds a client certificate,
// living in namespaces of its own.
type reconcileEnv struct {
	client         client.Client
	capiNamespace  string
	argoNamespace  string
	clusterVersion string
}

// newReconcileEnv creates the environment on the API server started in TestMain.
func newReconcileEnv(t *testing.T, name string, clusterLabels map[string]string) *reconcileEnv {
	t.Helper()

	return newReconcileEnvOn(t, testRestCfg, "v1beta2", name, clusterLabels)
}

// newReconcileEnvOn creates the environment on the API server behind restCfg
// and writes the Cluster through clusterVersion.
func newReconcileEnvOn(t *testing.T, restCfg *rest.Config, clusterVersion string, name string, clusterLabels map[string]string) *reconcileEnv {
	t.Helper()

	// The manager client reads from a cache that lags behind writes. These
	// tests read back what Reconcile just wrote, so they use a direct client.
	c, err := client.New(restCfg, client.Options{Scheme: scheme.Scheme})
	require.NoError(t, err)

	env := &reconcileEnv{client: c, capiNamespace: name, argoNamespace: name + "-argocd", clusterVersion: clusterVersion}
	ctx := context.Background()

	for _, ns := range []string{env.capiNamespace, env.argoNamespace} {
		require.NoError(t, c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}))
	}

	require.NoError(t, c.Create(ctx, MockCluster(clusterVersion, reconcileEnvClusterName, env.capiNamespace, clusterLabels)))
	require.NoError(t, c.Create(ctx, MockCapiCertSecret(reconcileEnvClusterName, env.capiNamespace)))

	return env
}

// reconcileWith runs one reconciliation with cfg, writing to the ArgoCD
// namespace of this environment.
func (e *reconcileEnv) reconcileWith(cfg Config) error {
	cfg.ArgoNamespace = e.argoNamespace

	r := &Capi2Argo{
		Client: e.client,
		Log:    testLog,
		Scheme: scheme.Scheme,
		Config: cfg,
	}

	_, err := r.Reconcile(context.Background(), MockReconcileReq(reconcileEnvClusterName+"-kubeconfig", e.capiNamespace))

	return err
}

// reconcile runs one reconciliation with the given exec provider config.
func (e *reconcileEnv) reconcile(execCfg *ArgoExecProviderConfig) error {
	return e.reconcileWith(Config{ExecProviderConfig: execCfg})
}

// argoClusterName returns the cluster name ArgoCD reads from the secret secretName.
func (e *reconcileEnv) argoClusterName(t *testing.T, secretName string) string {
	t.Helper()

	var secret corev1.Secret

	key := types.NamespacedName{Name: secretName, Namespace: e.argoNamespace}
	require.NoError(t, e.client.Get(context.Background(), key, &secret))

	return string(secret.Data["name"])
}

func (e *reconcileEnv) setClusterLabels(t *testing.T, labels map[string]string) {
	t.Helper()

	ctx := context.Background()

	cluster := MockCluster(e.clusterVersion, reconcileEnvClusterName, e.capiNamespace, nil)

	require.NoError(t, e.client.Get(ctx, client.ObjectKeyFromObject(cluster), cluster))

	cluster.SetLabels(labels)

	require.NoError(t, e.client.Update(ctx, cluster))
}

func (e *reconcileEnv) argoSecretConfig(t *testing.T) argoSecretConfig {
	t.Helper()

	var secret corev1.Secret

	key := types.NamespacedName{Name: "cluster-" + reconcileEnvClusterName, Namespace: e.argoNamespace}
	require.NoError(t, e.client.Get(context.Background(), key, &secret))

	var cfg argoSecretConfig

	require.NoError(t, json.Unmarshal(secret.Data["config"], &cfg))

	return cfg
}

// argoSecretLabels returns the labels of the ArgoCD secret of the cluster.
func (e *reconcileEnv) argoSecretLabels(t *testing.T) map[string]string {
	t.Helper()

	var secret corev1.Secret

	key := types.NamespacedName{Name: "cluster-" + reconcileEnvClusterName, Namespace: e.argoNamespace}
	require.NoError(t, e.client.Get(context.Background(), key, &secret))

	return secret.Labels
}

// warningRecorder collects the warnings an API server sends along with its responses.
type warningRecorder struct {
	mu       sync.Mutex
	warnings []string
}

func (w *warningRecorder) HandleWarningHeader(_ int, _ string, text string) {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.warnings = append(w.warnings, text)
}

func (w *warningRecorder) recorded() []string {
	w.mu.Lock()
	defer w.mu.Unlock()

	return slices.Clone(w.warnings)
}

func assertExecAuth(t *testing.T, got argoSecretConfig) {
	t.Helper()

	assert.Equal(t, []string{"caData"}, slices.Sorted(maps.Keys(got.TLSClientConfig)))
	assert.Nil(t, got.BearerToken)
	assert.JSONEq(t, authModeExecProviderJSON, string(got.ExecProviderConfig))
}

func assertKubeconfigAuth(t *testing.T, got argoSecretConfig) {
	t.Helper()

	assert.Equal(t, []string{"caData", "certData", "keyData"}, slices.Sorted(maps.Keys(got.TLSClientConfig)))
	// client-key-data of tests/capi-kubeconfig.yaml.
	assert.Equal(t, "dGVzdGVyCg==", got.TLSClientConfig["keyData"])
	assert.Empty(t, string(got.ExecProviderConfig))
}

func TestReconcileSwitchesAuthModeWithClusterLabel(t *testing.T) {
	t.Parallel()

	execLabel := map[string]string{"auth-mode.capi-to-argocd": "exec"}
	env := newReconcileEnv(t, "authmode-switch", execLabel)

	require.NoError(t, env.reconcile(authModeExecProvider()))
	assertExecAuth(t, env.argoSecretConfig(t))

	env.setClusterLabels(t, nil)
	require.NoError(t, env.reconcile(authModeExecProvider()))
	assertKubeconfigAuth(t, env.argoSecretConfig(t))

	env.setClusterLabels(t, execLabel)
	require.NoError(t, env.reconcile(authModeExecProvider()))
	assertExecAuth(t, env.argoSecretConfig(t))
}

func TestReconcileKeepsSecretWhenExecAuthCannotBeApplied(t *testing.T) {
	t.Parallel()

	execLabel := map[string]string{"auth-mode.capi-to-argocd": "exec"}

	tests := []struct {
		testName    string
		namespace   string
		labels      map[string]string
		execCfg     *ArgoExecProviderConfig
		expectedErr error
	}{
		{"exec provider not configured", "authmode-unconfigured", execLabel, nil, ErrExecProviderNotConfigured},
		{"unknown auth mode", "authmode-unknown", map[string]string{"auth-mode.capi-to-argocd": "Exec"}, authModeExecProvider(), ErrUnknownAuthMode},
		{"empty auth mode", "authmode-empty", map[string]string{"auth-mode.capi-to-argocd": ""}, authModeExecProvider(), ErrUnknownAuthMode},
	}

	for _, tt := range tests {
		t.Run(tt.testName, func(t *testing.T) {
			t.Parallel()

			env := newReconcileEnv(t, tt.namespace, execLabel)

			require.NoError(t, env.reconcile(authModeExecProvider()))
			assertExecAuth(t, env.argoSecretConfig(t))

			env.setClusterLabels(t, tt.labels)

			require.ErrorIs(t, env.reconcile(tt.execCfg), tt.expectedErr)
			assertExecAuth(t, env.argoSecretConfig(t))
		})
	}
}

func TestReconcileCreatesNoSecretWhenExecAuthCannotBeApplied(t *testing.T) {
	t.Parallel()

	env := newReconcileEnv(t, "authmode-nosecret", map[string]string{"auth-mode.capi-to-argocd": "exec"})

	require.ErrorIs(t, env.reconcile(nil), ErrExecProviderNotConfigured)

	var secret corev1.Secret

	key := types.NamespacedName{Name: "cluster-" + reconcileEnvClusterName, Namespace: env.argoNamespace}
	err := env.client.Get(context.Background(), key, &secret)

	assert.True(t, apierrors.IsNotFound(err), "expected no ArgoCD secret, got err=%v", err)
}

func TestReconcileReadsClusterThroughServedVersion(t *testing.T) {
	t.Parallel()

	tests := []struct {
		testName       string
		crd            *apiextensionsv1.CustomResourceDefinition
		clusterVersion string
	}{
		{"only v1beta1 is served, as before Cluster API v1.11", MockClusterCRD("v1beta1"), "v1beta1"},
		{"v1beta1 is deprecated in favour of v1beta2, as since Cluster API v1.11", MockClusterCRD("v1beta2", "v1beta1"), "v1beta2"},
		{"only v1beta2 is served, as once v1beta1 is removed", MockClusterCRD("v1beta2"), "v1beta2"},
	}

	for _, tt := range tests {
		t.Run(tt.testName, func(t *testing.T) {
			t.Parallel()

			apiServer := &envtest.Environment{CRDs: []*apiextensionsv1.CustomResourceDefinition{tt.crd}}

			restCfg, err := apiServer.Start()
			require.NoError(t, err)

			t.Cleanup(func() { _ = apiServer.Stop() })

			warnings := &warningRecorder{}
			restCfg.WarningHandler = warnings

			env := newReconcileEnvOn(t, restCfg, tt.clusterVersion, "served-version", map[string]string{
				"environment": "production",
				"take-along-label.capi-to-argocd.environment": "",
			})

			require.NoError(t, env.reconcile(nil))

			// The label only reaches the ArgoCD secret when the Cluster was read.
			assert.Equal(t, "production", env.argoSecretLabels(t)["environment"])
			assert.Empty(t, warnings.recorded())
		})
	}
}

// The kubeconfig used by newReconcileEnv calls its cluster "kube-cluster-test",
// while the CAPI cluster it belongs to is called "workload".
func TestReconcileArgoClusterName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		testName       string
		namespace      string
		config         Config
		expectedSecret string
		expectedName   string
	}{
		{"kubeconfig cluster name by default", "clustername-default", Config{}, "cluster-workload", "kube-cluster-test"},
		{"CAPI cluster name when enabled", "clustername-capi", Config{EnableCapiClusterName: true}, "cluster-workload", "workload"},
		{
			"CAPI cluster name with namespace prefix",
			"clustername-namespaced",
			Config{EnableCapiClusterName: true, EnableNamespacedNames: true},
			"cluster-clustername-namespaced-workload",
			"clustername-namespaced-workload",
		},
	}

	for _, tt := range tests {
		t.Run(tt.testName, func(t *testing.T) {
			t.Parallel()

			env := newReconcileEnv(t, tt.namespace, nil)

			require.NoError(t, env.reconcileWith(tt.config))
			assert.Equal(t, tt.expectedName, env.argoClusterName(t, tt.expectedSecret))
		})
	}
}

func TestReconcileRenamesArgoClusterWhenCapiClusterNameIsEnabled(t *testing.T) {
	t.Parallel()

	env := newReconcileEnv(t, "clustername-toggle", nil)

	require.NoError(t, env.reconcileWith(Config{}))
	assert.Equal(t, "kube-cluster-test", env.argoClusterName(t, "cluster-workload"))

	require.NoError(t, env.reconcileWith(Config{EnableCapiClusterName: true}))
	assert.Equal(t, "workload", env.argoClusterName(t, "cluster-workload"))
}

// argoSecretExists reports whether the ArgoCD secret of the cluster is present.
func (e *reconcileEnv) argoSecretExists(t *testing.T) bool {
	t.Helper()

	var secret corev1.Secret

	key := types.NamespacedName{Name: "cluster-" + reconcileEnvClusterName, Namespace: e.argoNamespace}

	err := e.client.Get(context.Background(), key, &secret)
	if apierrors.IsNotFound(err) {
		return false
	}

	require.NoError(t, err)

	return true
}

func (e *reconcileEnv) deleteCapiSecret(t *testing.T) {
	t.Helper()

	require.NoError(t, e.client.Delete(context.Background(), MockCapiCertSecret(reconcileEnvClusterName, e.capiNamespace)))
}

func TestReconcileGarbageCollectsArgoSecretOfDeletedCapiSecret(t *testing.T) {
	t.Parallel()

	env := newReconcileEnv(t, "gc-enabled", nil)
	cfg := Config{EnableGarbageCollection: true}

	require.NoError(t, env.reconcileWith(cfg))
	require.True(t, env.argoSecretExists(t))

	env.deleteCapiSecret(t)

	require.NoError(t, env.reconcileWith(cfg))
	assert.False(t, env.argoSecretExists(t))

	// Nothing is left to delete; reconciling again is not an error.
	require.NoError(t, env.reconcileWith(cfg))
}

func TestReconcileKeepsArgoSecretOfDeletedCapiSecretWithoutGarbageCollection(t *testing.T) {
	t.Parallel()

	env := newReconcileEnv(t, "gc-disabled", nil)

	require.NoError(t, env.reconcileWith(Config{}))
	require.True(t, env.argoSecretExists(t))

	env.deleteCapiSecret(t)

	require.NoError(t, env.reconcileWith(Config{}))
	assert.True(t, env.argoSecretExists(t))
}

func TestReconcileRemovesAutoCopiedMetadataTheClusterLost(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	env := newReconcileEnv(t, "autocopy-stale", nil)
	autoCopy := Config{EnableAutoLabelCopy: true, EnableAutoAnnotationCopy: true}

	setClusterMetadata := func(labels, annotations map[string]string) {
		cluster := MockCluster(env.clusterVersion, reconcileEnvClusterName, env.capiNamespace, nil)
		require.NoError(t, env.client.Get(ctx, client.ObjectKeyFromObject(cluster), cluster))
		cluster.SetLabels(labels)
		cluster.SetAnnotations(annotations)
		require.NoError(t, env.client.Update(ctx, cluster))
	}

	key := types.NamespacedName{Name: "cluster-" + reconcileEnvClusterName, Namespace: env.argoNamespace}
	argoSecret := func() *corev1.Secret {
		var secret corev1.Secret
		require.NoError(t, env.client.Get(ctx, key, &secret))

		return &secret
	}

	setClusterMetadata(
		map[string]string{"env": "production", "team": "platform"},
		map[string]string{"branch": "feat/test", "example.com/owner": "me"},
	)
	require.NoError(t, env.reconcileWith(autoCopy))

	// Metadata that somebody else puts on the ArgoCD secret must survive.
	secret := argoSecret()
	secret.Labels["manual"] = "label"
	secret.Annotations["manual"] = "annotation"
	require.NoError(t, env.client.Update(ctx, secret))

	setClusterMetadata(map[string]string{"team": "platform"}, map[string]string{"example.com/owner": "me"})
	require.NoError(t, env.reconcileWith(autoCopy))

	secret = argoSecret()
	assert.NotContains(t, secret.Labels, "env")
	assert.NotContains(t, secret.Annotations, "branch")
	assert.Equal(t, "platform", secret.Labels["team"])
	assert.Equal(t, "me", secret.Annotations["example.com/owner"])
	assert.Equal(t, "label", secret.Labels["manual"])
	assert.Equal(t, "annotation", secret.Annotations["manual"])
	assert.Equal(t, "true", secret.Labels["capi-to-argocd/owned"])

	// A second run has nothing left to change.
	require.NoError(t, env.reconcileWith(autoCopy))
	assert.Equal(t, secret.ResourceVersion, argoSecret().ResourceVersion)

	setClusterMetadata(nil, nil)
	require.NoError(t, env.reconcileWith(autoCopy))

	secret = argoSecret()
	assert.NotContains(t, secret.Labels, "team")
	assert.Equal(t, map[string]string{"manual": "annotation"}, secret.Annotations)
}

func TestSyncMetadataMap(t *testing.T) {
	t.Parallel()

	const prefix = "taken-from."

	tests := []struct {
		testName        string
		existing        map[string]string
		desired         map[string]string
		expected        map[string]string
		expectedChanged bool
	}{
		{
			"adds missing entries",
			map[string]string{"own": "kept"},
			map[string]string{"env": "prod", prefix + "env": ""},
			map[string]string{"own": "kept", "env": "prod", prefix + "env": ""},
			true,
		},
		{
			"updates entries whose value changed",
			map[string]string{"env": "dev", prefix + "env": ""},
			map[string]string{"env": "prod", prefix + "env": ""},
			map[string]string{"env": "prod", prefix + "env": ""},
			true,
		},
		{
			"removes entries that are no longer taken along",
			map[string]string{"own": "kept", "env": "prod", prefix + "env": "", "team": "a", prefix + "team": ""},
			map[string]string{"env": "prod", prefix + "env": ""},
			map[string]string{"own": "kept", "env": "prod", prefix + "env": ""},
			true,
		},
		{
			"reports no change when already in sync",
			map[string]string{"own": "kept", "env": "prod", prefix + "env": ""},
			map[string]string{"env": "prod", prefix + "env": ""},
			map[string]string{"own": "kept", "env": "prod", prefix + "env": ""},
			false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.testName, func(t *testing.T) {
			t.Parallel()

			changed := syncMetadataMap(tt.existing, tt.desired, prefix, testLog, "label")

			assert.Equal(t, tt.expectedChanged, changed)
			assert.Equal(t, tt.expected, tt.existing)
		})
	}
}

func TestLoadConfigFromEnvCapiClusterName(t *testing.T) {
	tests := []struct {
		testName string
		value    string
		expected bool
	}{
		{"disabled when unset", "", false},
		{"enabled by true", "true", true},
		{"disabled by false", "false", false},
	}

	for _, tt := range tests {
		t.Run(tt.testName, func(t *testing.T) {
			t.Setenv("ENABLE_CAPI_CLUSTER_NAME", tt.value)

			cfg, err := LoadConfigFromEnv()
			require.NoError(t, err)

			assert.Equal(t, tt.expected, cfg.EnableCapiClusterName)
		})
	}
}

func TestValidateObjectOwner(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		labels        map[string]string
		expectedError bool
	}{
		{"owned by CACO", map[string]string{"capi-to-argocd/owned": "true"}, false},
		{"not owned by CACO", map[string]string{"capi-to-argocd/owned": "false"}, true},
		{"missing ownership label", map[string]string{}, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var o corev1.Secret

			o.ObjectMeta.Labels = tt.labels

			err := ValidateObjectOwner(o)
			if tt.expectedError {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestParseNamespaceList(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    string
		expected []string
	}{
		{"empty string returns nil", "", nil},
		{"single namespace", "default", []string{"default"}},
		{"multiple namespaces", "ns1,ns2,ns3", []string{"ns1", "ns2", "ns3"}},
		{"spaces are trimmed", " ns1 , ns2 , ns3 ", []string{"ns1", "ns2", "ns3"}},
		{"trailing comma ignored", "ns1,ns2,", []string{"ns1", "ns2"}},
		{"only commas returns nil", ",,,", nil},
		{"whitespace only returns nil", "  ,  ,  ", nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			result := parseNamespaceList(tt.input)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestParseExecProviderConfig(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		input       string
		expected    *ArgoExecProviderConfig
		expectedErr bool
	}{
		{"empty string disables exec auth", "", nil, false},
		{"empty object disables exec auth", " {} ", nil, false},
		{"null disables exec auth", "null", nil, false},
		{
			"valid config",
			`{"command":"/bin/sh","args":["-c","cat /t"],"env":{"A":"b"},"apiVersion":"client.authentication.k8s.io/v1","installHint":"none"}`,
			&ArgoExecProviderConfig{
				Command:     "/bin/sh",
				Args:        []string{"-c", "cat /t"},
				Env:         map[string]string{"A": "b"},
				APIVersion:  "client.authentication.k8s.io/v1",
				InstallHint: "none",
			},
			false,
		},
		{"invalid JSON", `{"command":`, nil, true},
		{"unknown field", `{"command":"x","apiVersion":"client.authentication.k8s.io/v1","comand":"y"}`, nil, true},
		{"data after the config", `{"command":"x","apiVersion":"client.authentication.k8s.io/v1"} garbage`, nil, true},
		{"second config after the first", `{"command":"x","apiVersion":"client.authentication.k8s.io/v1"}{"command":"y","apiVersion":"client.authentication.k8s.io/v1"}`, nil, true},
		{"closing brace after the config", `{"command":"x","apiVersion":"client.authentication.k8s.io/v1"}}`, nil, true},
		{"unsupported apiVersion", `{"command":"x","apiVersion":"client.authentication.k8s.io/v1alpha1"}`, nil, true},
		{
			"v1beta1 apiVersion",
			`{"command":"x","apiVersion":"client.authentication.k8s.io/v1beta1"}`,
			&ArgoExecProviderConfig{Command: "x", APIVersion: "client.authentication.k8s.io/v1beta1"},
			false,
		},
		{"missing command", `{"apiVersion":"client.authentication.k8s.io/v1"}`, nil, true},
		{"missing apiVersion", `{"command":"/bin/sh"}`, nil, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := parseExecProviderConfig(tt.input)
			if tt.expectedErr {
				assert.ErrorIs(t, err, ErrInvalidExecProviderConfig)
				assert.Nil(t, got)

				return
			}

			assert.NoError(t, err)
			assert.Equal(t, tt.expected, got)
		})
	}
}

func TestLoadConfigFromEnvAllowedNamespaces(t *testing.T) {
	tests := []struct {
		testName    string
		value       string
		expected    []string
		expectedErr error
	}{
		{"unset allows every namespace", "", nil, nil},
		{"exact names", "team-a,production", []string{"team-a", "production"}, nil},
		{"patterns and exact names", "cluster-*, argocd ,team-?", []string{"cluster-*", "argocd", "team-?"}, nil},
		{"unterminated character class", "cluster-[", nil, ErrInvalidNamespacePattern},
		{"malformed pattern after a valid one", "team-a,cluster-*[", nil, ErrInvalidNamespacePattern},
		{"trailing escape character", `cluster-\`, nil, ErrInvalidNamespacePattern},
	}

	for _, tt := range tests {
		t.Run(tt.testName, func(t *testing.T) {
			t.Setenv("ALLOWED_NAMESPACES", tt.value)

			cfg, err := LoadConfigFromEnv()
			if tt.expectedErr != nil {
				require.ErrorIs(t, err, tt.expectedErr)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.expected, cfg.AllowedNamespaces)
		})
	}
}

func TestIsNamespaceAllowed(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name              string
		allowedNamespaces []string
		namespace         string
		expected          bool
	}{
		{"all namespaces allowed when list is empty", nil, "anything", true},
		{"all namespaces allowed when list is empty slice", []string{}, "anything", true},
		{"namespace in allowed list", []string{"ns1", "ns2"}, "ns1", true},
		{"namespace not in allowed list", []string{"ns1", "ns2"}, "ns3", false},
		{"single allowed namespace matches", []string{"prod"}, "prod", true},
		{"single allowed namespace rejects", []string{"prod"}, "staging", false},
		{"exact name does not match a longer namespace", []string{"prod"}, "prod-eu", false},
		{"asterisk matches any suffix", []string{"cluster-*"}, "cluster-eu-west", true},
		{"asterisk matches an empty suffix", []string{"cluster-*"}, "cluster-", true},
		{"pattern rejects a namespace without the prefix", []string{"cluster-*"}, "team-a", false},
		{"pattern has to match the whole namespace", []string{"cluster-*"}, "my-cluster-eu", false},
		{"asterisk in the middle", []string{"team-*-prod"}, "team-payments-prod", true},
		{"asterisk in the middle rejects another suffix", []string{"team-*-prod"}, "team-payments-dev", false},
		{"question mark matches one character", []string{"team-?"}, "team-a", true},
		{"question mark does not match two characters", []string{"team-?"}, "team-ab", false},
		{"pattern next to an exact name", []string{"argocd", "cluster-*"}, "cluster-1", true},
		{"exact name next to a pattern", []string{"argocd", "cluster-*"}, "argocd", true},
		{"asterisk alone allows every namespace", []string{"*"}, "anything", true},
		{"malformed pattern allows nothing", []string{"cluster-["}, "cluster-[", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg := &Config{AllowedNamespaces: tt.allowedNamespaces}

			assert.Equal(t, tt.expected, cfg.IsNamespaceAllowed(tt.namespace))
		})
	}
}

func MockReconcileReq(name string, namespace string) reconcile.Request {
	return reconcile.Request{
		NamespacedName: types.NamespacedName{
			Namespace: namespace,
			Name:      name,
		},
	}
}

func MockReconcileEnv() error {
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: testNamespace}}
	if err := k8sClient.Create(context.Background(), ns); err != nil {
		return err
	}

	ns = &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: testConfig.ArgoNamespace}}
	if err := k8sClient.Create(context.Background(), ns); err != nil {
		return err
	}

	validMock := true
	validType := true
	validKey := true

	if err := k8sClient.Create(context.Background(), MockCapiSecret(validMock, validType, validKey, "valid-kubeconfig", testNamespace)); err != nil {
		return err
	}

	if err := k8sClient.Create(context.Background(), MockCapiSecret(validMock, !validType, validKey, "err-type-kubeconfig", testNamespace)); err != nil {
		return err
	}

	if err := k8sClient.Create(context.Background(), MockCapiSecret(validMock, validType, !validKey, "err-key-kubeconfig", testNamespace)); err != nil {
		return err
	}

	// Add Rancher-style secret (Opaque type).
	return k8sClient.Create(context.Background(), MockRancherSecret(validMock, validKey, "rancher-valid-kubeconfig", testNamespace))
}
