package controllers

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/yaml"
)

func TestExtractTakeAlongLabel(t *testing.T) {
	t.Parallel()

	tests := []struct {
		testName           string
		testMock           string
		testExpectedError  bool
		testExpectedValues string
	}{
		{"Test with valid take-along-labels label", fmt.Sprintf("%s%s", clusterTakeAlongKey, "foo"), false, "foo"},
		{"Test with complex and valid take-along-labels label", fmt.Sprintf("%s%s", clusterTakeAlongKey, "my.mydomain.com/subkey"), false, "my.mydomain.com/subkey"},
		{"Test with no take-along-labels labels", clusterTakeAlongKey, true, ""},
		{"Test with standard label", "mylabel", false, ""},
	}
	for _, tt := range tests {
		t.Run(tt.testName, func(t *testing.T) {
			t.Parallel()

			v, err := extractTakeAlongLabel(tt.testMock)
			if tt.testExpectedError {
				assert.NotNil(t, err)
			} else {
				assert.Nil(t, err)
				assert.Equal(t, v, tt.testExpectedValues)
			}
		})
	}
}

func TestBuildTakeAlongLabels(t *testing.T) {
	t.Parallel()

	cfg := &Config{
		ArgoNamespace:       "argocd",
		EnableAutoLabelCopy: false,
	}

	tests := []struct {
		testName           string
		testMock           *metav1.PartialObjectMetadata
		testExpectedError  bool
		testExpectedValues map[string]string
	}{
		{"Test with no take-along-labels label",
			&metav1.PartialObjectMetadata{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test",
					Namespace: "test",
					Labels: map[string]string{
						"foo": "bar",
					},
				},
			}, false, map[string]string{}},
		{"Test with take-along-labels label (multiple)",
			&metav1.PartialObjectMetadata{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test",
					Namespace: "test",
					Labels: map[string]string{
						"test":                   "dont-take-along",
						"foo":                    "bar",
						"my.mydomain.com/subkey": "foo",
						fmt.Sprintf("%s%s", clusterTakeAlongKey, "foo"):                    "",
						fmt.Sprintf("%s%s", clusterTakeAlongKey, "my.mydomain.com/subkey"): "",
					},
				},
			}, false, map[string]string{
				"foo":                    "bar",
				"my.mydomain.com/subkey": "foo",
				fmt.Sprintf("%s%s", clusterTakenFromClusterKey, "foo"):                    "",
				fmt.Sprintf("%s%s", clusterTakenFromClusterKey, "my.mydomain.com/subkey"): "",
			}},
		{"Test with take-along-labels label (single)",
			&metav1.PartialObjectMetadata{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test",
					Namespace: "test",
					Labels: map[string]string{
						"test": "dont-take-along",
						"bar":  "foo",
						"foo":  "bar",
						fmt.Sprintf("%s%s", clusterTakeAlongKey, "foo"): "",
					},
				},
			}, false, map[string]string{
				"foo": "bar",
				fmt.Sprintf("%s%s", clusterTakenFromClusterKey, "foo"): "",
			}},
		{"Test with take-along-labels label (single) and take-along-labels label not found",
			&metav1.PartialObjectMetadata{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test",
					Namespace: "test",
					Labels: map[string]string{
						"test": "dont-take-along",
						"bar":  "foo",
						"foo":  "bar",
						fmt.Sprintf("%s%s", clusterTakeAlongKey, "invalid"): "",
					},
				},
			}, true, map[string]string{}},
		{"Test with take-along-labels label (multiple) and take-along-labels label not found",
			&metav1.PartialObjectMetadata{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test",
					Namespace: "test",
					Labels: map[string]string{
						"test":                   "dont-take-along",
						"bar":                    "foo",
						"my.mydomain.com/subkey": "bar",
						fmt.Sprintf("%s%s", clusterTakeAlongKey, "my.mydomain.com/subkey"): "",
						fmt.Sprintf("%s%s", clusterTakeAlongKey, "invalid"):                "",
					},
				},
			}, true, map[string]string{
				"my.mydomain.com/subkey": "bar",
				fmt.Sprintf("%s%s", clusterTakenFromClusterKey, "my.mydomain.com/subkey"): "",
			}},
	}
	for _, tt := range tests {
		t.Run(tt.testName, func(t *testing.T) {
			t.Parallel()

			v, errs := buildTakeAlongLabels(tt.testMock, cfg)
			if tt.testExpectedError {
				assert.NotEmpty(t, errs)
			} else {
				assert.Empty(t, errs)
			}

			assert.Equal(t, v, tt.testExpectedValues)
		})
	}
}

func TestConvertToSecret(t *testing.T) {
	t.Parallel()

	cfg := &Config{ArgoNamespace: "argocd"}

	tests := []struct {
		testName           string
		testMock           *ArgoCluster
		testExpectedError  bool
		testExpectedValues map[string]string
	}{
		{"test type with valid fields", MockArgoCluster(true, cfg), false,
			map[string]string{
				"Kind":            "Secret",
				"APIVersion":      "v1",
				"Name":            "cluster-test",
				"Namespace":       cfg.ArgoNamespace,
				"OperatorLabel":   GetArgoCommonLabels()["capi-to-argocd/owned"],
				"ArgoLabel":       GetArgoCommonLabels()["argocd.argoproj.io/secret-type"],
				"SecretNameLabel": "test-kubeconfig",
				"NamespaceLabel":  "test",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.testName, func(t *testing.T) {
			t.Parallel()

			s, err := tt.testMock.ConvertToSecret()
			if !tt.testExpectedError {
				assert.NotNil(t, s)
				assert.Nil(t, err)

				if tt.testExpectedValues != nil {
					assert.Equal(t, tt.testExpectedValues["Kind"], s.TypeMeta.Kind)
					assert.Equal(t, tt.testExpectedValues["APIVersion"], s.TypeMeta.APIVersion)
					assert.Equal(t, tt.testExpectedValues["Name"], s.ObjectMeta.Name)
					assert.Equal(t, tt.testExpectedValues["Namespace"], s.ObjectMeta.Namespace)
					assert.Equal(t, tt.testExpectedValues["OperatorLabel"], s.ObjectMeta.Labels["capi-to-argocd/owned"])
					assert.Equal(t, tt.testExpectedValues["ArgoLabel"], s.ObjectMeta.Labels["argocd.argoproj.io/secret-type"])
					assert.Equal(t, tt.testExpectedValues["SecretNameLabel"], s.ObjectMeta.Labels["capi-to-argocd/cluster-secret-name"])
					assert.Equal(t, tt.testExpectedValues["NamespaceLabel"], s.ObjectMeta.Labels["capi-to-argocd/cluster-namespace"])
					_, err = yaml.Marshal(s)
					assert.Nil(t, err)
				}
			} else {
				assert.Nil(t, s)
				assert.NotNil(t, err)
			}
		})
	}
}

func TestBuildAutoLabelCopy(t *testing.T) {
	t.Parallel()

	tests := []struct {
		testName           string
		testMock           map[string]string
		testExpectedValues map[string]string
	}{
		{
			"Test with user labels only",
			map[string]string{
				"foo":                       "bar",
				"my.domain.com/environment": "prod",
			},
			map[string]string{
				"foo":                       "bar",
				"my.domain.com/environment": "prod",
			},
		},
		{
			"Test with mixed labels (user + system)",
			map[string]string{
				"foo":                                 "bar",
				"kubernetes.io/cluster-name":          "test",
				"cluster.x-k8s.io/cluster-name":       "test",
				"capi-to-argocd/owned":                "true",
				"take-along-label.capi-to-argocd.foo": "",
				"ignore-cluster.capi-to-argocd":       "",
				"auth-mode.capi-to-argocd":            "exec",
				"my.domain.com/environment":           "prod",
			},
			map[string]string{
				"foo":                       "bar",
				"my.domain.com/environment": "prod",
			},
		},
		{
			"Test with only system labels",
			map[string]string{
				"kubernetes.io/cluster-name":    "test",
				"cluster.x-k8s.io/cluster-name": "test",
			},
			map[string]string{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.testName, func(t *testing.T) {
			t.Parallel()

			result := buildAutoLabelCopy(tt.testMock)
			assert.Equal(t, tt.testExpectedValues, result)
		})
	}
}

func TestBuildTakeAlongLabelsWithAutoMode(t *testing.T) {
	t.Parallel()

	cfg := &Config{
		ArgoNamespace:       "argocd",
		EnableAutoLabelCopy: true,
	}

	tests := []struct {
		testName           string
		testMock           *metav1.PartialObjectMetadata
		testExpectedValues map[string]string
	}{
		{
			"Test auto mode with user labels",
			&metav1.PartialObjectMetadata{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test",
					Namespace: "test",
					Labels: map[string]string{
						"foo":                           "bar",
						"my.domain.com/environment":     "prod",
						"cluster.x-k8s.io/cluster-name": "test",
					},
				},
			},
			map[string]string{
				"foo":                       "bar",
				"my.domain.com/environment": "prod",
			},
		},
		{
			"Test auto mode filters out system labels",
			&metav1.PartialObjectMetadata{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test",
					Namespace: "test",
					Labels: map[string]string{
						"user-label":                    "value",
						"kubernetes.io/cluster-name":    "test",
						"cluster.x-k8s.io/cluster-name": "test",
						"capi-to-argocd/owned":          "true",
					},
				},
			},
			map[string]string{
				"user-label": "value",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.testName, func(t *testing.T) {
			t.Parallel()

			result, errs := buildTakeAlongLabels(tt.testMock, cfg)
			assert.Empty(t, errs)
			assert.Equal(t, tt.testExpectedValues, result)
		})
	}
}

func TestBuildNamespacedName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		testName           string
		testMock           string
		testNamespace      string
		testConfig         *Config
		testExpectedValues types.NamespacedName
	}{
		{"test type with valid fields", "test-XXX-kubeconfig", "test-ns",
			&Config{ArgoNamespace: "argocd", EnableNamespacedNames: false},
			types.NamespacedName{
				Name:      "cluster-test-XXX",
				Namespace: "argocd",
			},
		},
		{"test type with valid fields and namespaced names", "test-XXX-kubeconfig", "test-ns",
			&Config{ArgoNamespace: "argocd", EnableNamespacedNames: true},
			types.NamespacedName{
				Name:      "cluster-test-ns-test-XXX",
				Namespace: "argocd",
			},
		},
		{"test type with non-valid fields", "capi-XXX", "test-ns",
			&Config{ArgoNamespace: "argocd", EnableNamespacedNames: false},
			types.NamespacedName{
				Name:      "cluster-capi-XXX",
				Namespace: "argocd",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.testName, func(t *testing.T) {
			t.Parallel()

			s := BuildNamespacedName(tt.testMock, tt.testNamespace, tt.testConfig)
			assert.Equal(t, tt.testExpectedValues.Name, s.Name)
			assert.Equal(t, tt.testExpectedValues.Namespace, s.Namespace)
		})
	}
}

func TestResolveClusterNameSource(t *testing.T) {
	t.Parallel()

	capiCluster := &CapiCluster{
		Name: "my-cluster",
		KubeConfig: KubeConfig{
			Clusters: []Cluster{
				{Name: "gke_my-project_europe-west1_my-cluster"},
			},
		},
	}

	tests := []struct {
		testName           string
		testConfig         *Config
		testExpectedValues string
	}{
		{"defaults to kubeconfig cluster name", &Config{EnableCapiClusterName: false}, "gke_my-project_europe-west1_my-cluster"},
		{"uses CAPI cluster name when enabled", &Config{EnableCapiClusterName: true}, "my-cluster"},
	}
	for _, tt := range tests {
		t.Run(tt.testName, func(t *testing.T) {
			t.Parallel()

			s := resolveClusterNameSource(capiCluster, tt.testConfig)
			assert.Equal(t, tt.testExpectedValues, s)
		})
	}
}

func TestValidateClusterIgnoreLabel(t *testing.T) {
	t.Parallel()

	tests := []struct {
		testName          string
		testMock          *metav1.PartialObjectMetadata
		testExpectedValue bool
	}{
		{
			"Test with nil cluster",
			nil,
			false,
		},
		{
			"Test with cluster without ignore label",
			&metav1.PartialObjectMetadata{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test",
					Namespace: "test",
					Labels: map[string]string{
						"foo": "bar",
					},
				},
			},
			false,
		},
		{
			"Test with cluster with ignore label",
			&metav1.PartialObjectMetadata{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test",
					Namespace: "test",
					Labels: map[string]string{
						"foo":                           "bar",
						"ignore-cluster.capi-to-argocd": "",
					},
				},
			},
			true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.testName, func(t *testing.T) {
			t.Parallel()

			result := validateClusterIgnoreLabel(tt.testMock)
			assert.Equal(t, tt.testExpectedValue, result)
		})
	}
}

func TestBuildTakeAlongMap(t *testing.T) {
	t.Parallel()

	tests := []struct {
		testName           string
		source             map[string]string
		testExpectedError  bool
		testExpectedValues map[string]string
	}{
		{
			"valid key extraction",
			map[string]string{
				"my-branch-name": "feat/test",
				fmt.Sprintf("%s%s", annotationTakeAlongKey, "my-branch-name"):    "",
				fmt.Sprintf("%s%s", annotationTakeAlongKey, "my.domain.com/rev"): "",
				"my.domain.com/rev": "abc",
			},
			false,
			map[string]string{
				"my-branch-name":    "feat/test",
				"my.domain.com/rev": "abc",
				fmt.Sprintf("%s%s", annotationTakenFromClusterKey, "my-branch-name"):    "",
				fmt.Sprintf("%s%s", annotationTakenFromClusterKey, "my.domain.com/rev"): "",
			},
		},
		{
			"empty key after prefix returns error",
			map[string]string{
				annotationTakeAlongKey: "",
			},
			true,
			nil,
		},
		{
			"no markers returns empty map",
			map[string]string{
				"some-annotation": "value",
			},
			false,
			map[string]string{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.testName, func(t *testing.T) {
			t.Parallel()

			result, errs := buildTakeAlongMap("test", "test", tt.source, annotationTakeAlongKey, annotationTakenFromClusterKey, "annotation")
			if tt.testExpectedError {
				assert.NotEmpty(t, errs)
			} else {
				assert.Empty(t, errs)
				assert.Equal(t, tt.testExpectedValues, result)
			}
		})
	}
}

func TestBuildAutoAnnotationCopy(t *testing.T) {
	t.Parallel()

	tests := []struct {
		testName           string
		testMock           map[string]string
		testExpectedValues map[string]string
	}{
		{
			"Test with user annotations only",
			map[string]string{
				"my-branch-name":            "feat/test",
				"my.domain.com/environment": "prod",
			},
			map[string]string{
				"my-branch-name":            "feat/test",
				"my.domain.com/environment": "prod",
			},
		},
		{
			"Test with mixed annotations (user + system)",
			map[string]string{
				"my-branch-name":                                   "feat/test",
				"kubernetes.io/description":                        "test",
				"cluster.x-k8s.io/paused":                          "true",
				"capi-to-argocd/some-internal":                     "true",
				"take-along-annotation.capi-to-argocd.foo":         "",
				"kubectl.kubernetes.io/last-applied-configuration": "{}",
				"my.domain.com/environment":                        "prod",
			},
			map[string]string{
				"my-branch-name":            "feat/test",
				"my.domain.com/environment": "prod",
			},
		},
		{
			"Test with only system annotations",
			map[string]string{
				"kubernetes.io/description":  "test",
				"cluster.x-k8s.io/paused":    "true",
				"kubectl.kubernetes.io/last": "{}",
			},
			map[string]string{},
		},
		{
			"Test with nil annotations",
			nil,
			map[string]string{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.testName, func(t *testing.T) {
			t.Parallel()

			result := buildAutoAnnotationCopy(tt.testMock)
			assert.Equal(t, tt.testExpectedValues, result)
		})
	}
}

func TestBuildTakeAlongAnnotations(t *testing.T) {
	t.Parallel()

	cfg := &Config{
		ArgoNamespace:            "argocd",
		EnableAutoAnnotationCopy: false,
	}

	tests := []struct {
		testName           string
		testMock           *metav1.PartialObjectMetadata
		testExpectedError  bool
		testExpectedValues map[string]string
	}{
		{"Test with no take-along annotations",
			&metav1.PartialObjectMetadata{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test",
					Namespace: "test",
					Annotations: map[string]string{
						"some-annotation": "value",
					},
				},
			}, false, map[string]string{}},
		{"Test with single take-along annotation",
			&metav1.PartialObjectMetadata{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test",
					Namespace: "test",
					Annotations: map[string]string{
						"my-branch-name": "feat/test",
						"other":          "ignored",
						fmt.Sprintf("%s%s", annotationTakeAlongKey, "my-branch-name"): "",
					},
				},
			}, false, map[string]string{
				"my-branch-name": "feat/test",
				fmt.Sprintf("%s%s", annotationTakenFromClusterKey, "my-branch-name"): "",
			}},
		{"Test with multiple take-along annotations",
			&metav1.PartialObjectMetadata{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test",
					Namespace: "test",
					Annotations: map[string]string{
						"my-branch-name":         "feat/test",
						"my.domain.com/revision": "abc123",
						fmt.Sprintf("%s%s", annotationTakeAlongKey, "my-branch-name"):         "",
						fmt.Sprintf("%s%s", annotationTakeAlongKey, "my.domain.com/revision"): "",
					},
				},
			}, false, map[string]string{
				"my-branch-name":         "feat/test",
				"my.domain.com/revision": "abc123",
				fmt.Sprintf("%s%s", annotationTakenFromClusterKey, "my-branch-name"):         "",
				fmt.Sprintf("%s%s", annotationTakenFromClusterKey, "my.domain.com/revision"): "",
			}},
		{"Test with take-along annotation not found on cluster",
			&metav1.PartialObjectMetadata{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test",
					Namespace: "test",
					Annotations: map[string]string{
						"other": "value",
						fmt.Sprintf("%s%s", annotationTakeAlongKey, "missing"): "",
					},
				},
			}, true, map[string]string{}},
	}
	for _, tt := range tests {
		t.Run(tt.testName, func(t *testing.T) {
			t.Parallel()

			v, errs := buildTakeAlongAnnotations(tt.testMock, cfg)
			if tt.testExpectedError {
				assert.NotEmpty(t, errs)
			} else {
				assert.Empty(t, errs)
			}

			assert.Equal(t, tt.testExpectedValues, v)
		})
	}
}

func TestBuildTakeAlongAnnotationsWithAutoMode(t *testing.T) {
	t.Parallel()

	cfg := &Config{
		ArgoNamespace:            "argocd",
		EnableAutoAnnotationCopy: true,
	}

	tests := []struct {
		testName           string
		testMock           *metav1.PartialObjectMetadata
		testExpectedValues map[string]string
	}{
		{
			"Test auto mode with user annotations",
			&metav1.PartialObjectMetadata{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test",
					Namespace: "test",
					Annotations: map[string]string{
						"my-branch-name":            "feat/test",
						"my.domain.com/environment": "prod",
						"cluster.x-k8s.io/paused":   "true",
					},
				},
			},
			map[string]string{
				"my-branch-name":            "feat/test",
				"my.domain.com/environment": "prod",
			},
		},
		{
			"Test auto mode filters out system annotations",
			&metav1.PartialObjectMetadata{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test",
					Namespace: "test",
					Annotations: map[string]string{
						"user-annotation":                                  "value",
						"kubernetes.io/description":                        "test",
						"cluster.x-k8s.io/paused":                          "true",
						"capi-to-argocd/internal":                          "true",
						"kubectl.kubernetes.io/last-applied-configuration": "{}",
					},
				},
			},
			map[string]string{
				"user-annotation": "value",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.testName, func(t *testing.T) {
			t.Parallel()

			result, errs := buildTakeAlongAnnotations(tt.testMock, cfg)
			assert.Empty(t, errs)
			assert.Equal(t, tt.testExpectedValues, result)
		})
	}
}

func TestConvertToSecretWithAnnotations(t *testing.T) {
	t.Parallel()

	cfg := &Config{ArgoNamespace: "argocd"}

	a := MockArgoCluster(true, cfg)
	a.TakeAlongAnnotations = map[string]string{
		"my-branch-name": "feat/test",
		fmt.Sprintf("%s%s", annotationTakenFromClusterKey, "my-branch-name"): "",
	}

	s, err := a.ConvertToSecret()
	assert.NoError(t, err)
	assert.NotNil(t, s)
	assert.Equal(t, "feat/test", s.Annotations["my-branch-name"])
	assert.Equal(t, "", s.Annotations[fmt.Sprintf("%s%s", annotationTakenFromClusterKey, "my-branch-name")])
}

func TestConvertToSecretWithoutAnnotations(t *testing.T) {
	t.Parallel()

	cfg := &Config{ArgoNamespace: "argocd"}

	a := MockArgoCluster(true, cfg)
	a.TakeAlongAnnotations = map[string]string{}

	s, err := a.ConvertToSecret()
	assert.NoError(t, err)
	assert.NotNil(t, s)
	assert.Nil(t, s.Annotations)
}

func TestNewArgoClusterAuthMode(t *testing.T) {
	t.Parallel()

	// The kubeconfig of this secret authenticates with the bearer token "test".
	capiSecret := MockCapiSecret(true, true, true, "test-kubeconfig", "test")

	capiCluster := NewCapiCluster("test", "test")
	require.NoError(t, capiCluster.Unmarshal(capiSecret))

	execCfg := &ArgoExecProviderConfig{
		Command:    "/bin/sh",
		Args:       []string{"-c", "cat /var/run/token"},
		APIVersion: "client.authentication.k8s.io/v1",
	}

	clusterWithLabels := func(labels map[string]string) *metav1.PartialObjectMetadata {
		return &metav1.PartialObjectMetadata{ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "test", Labels: labels}}
	}

	tests := []struct {
		testName     string
		cluster      *metav1.PartialObjectMetadata
		execCfg      *ArgoExecProviderConfig
		expectedExec bool
		expectedErr  error
	}{
		{"no auth mode label uses kubeconfig credentials", clusterWithLabels(nil), execCfg, false, nil},
		{"nil cluster uses kubeconfig credentials", nil, execCfg, false, nil},
		{"exec label with exec provider config uses exec", clusterWithLabels(map[string]string{"auth-mode.capi-to-argocd": "exec"}), execCfg, true, nil},
		{"exec label without exec provider config is rejected", clusterWithLabels(map[string]string{"auth-mode.capi-to-argocd": "exec"}), nil, false, ErrExecProviderNotConfigured},
		{"unknown auth mode is rejected", clusterWithLabels(map[string]string{"auth-mode.capi-to-argocd": "kubeconfig"}), execCfg, false, ErrUnknownAuthMode},
		{"empty auth mode is rejected", clusterWithLabels(map[string]string{"auth-mode.capi-to-argocd": ""}), execCfg, false, ErrUnknownAuthMode},
	}

	for _, tt := range tests {
		t.Run(tt.testName, func(t *testing.T) {
			t.Parallel()

			cfg := &Config{ArgoNamespace: "argocd", ExecProviderConfig: tt.execCfg}

			argoCluster, err := NewArgoCluster(capiCluster, capiSecret, tt.cluster, cfg)
			if tt.expectedErr != nil {
				require.ErrorIs(t, err, tt.expectedErr)
				assert.Nil(t, argoCluster)

				return
			}

			require.NoError(t, err)

			got := argoCluster.ClusterConfig

			require.NotNil(t, got.TLSClientConfig)
			assert.Equal(t, capiCluster.KubeConfig.Clusters[0].Cluster.CaData, *got.TLSClientConfig.CaData)

			if tt.expectedExec {
				assert.Equal(t, execCfg, got.ExecProviderConfig)
				assert.Nil(t, got.BearerToken)
			} else {
				assert.Nil(t, got.ExecProviderConfig)
				require.NotNil(t, got.BearerToken)
				assert.Equal(t, "test", *got.BearerToken)
			}
		})
	}
}

func TestConvertToSecretWithExecProvider(t *testing.T) {
	t.Parallel()

	cfg := &Config{ArgoNamespace: "argocd"}
	ca := "Y2E="

	a := MockArgoCluster(true, cfg)
	a.ClusterConfig = ArgoConfig{
		TLSClientConfig: &ArgoTLS{CaData: &ca},
		ExecProviderConfig: &ArgoExecProviderConfig{
			Command:    "/bin/sh",
			Args:       []string{"-c", "cat /var/run/token"},
			APIVersion: "client.authentication.k8s.io/v1",
		},
	}

	s, err := a.ConvertToSecret()
	require.NoError(t, err)

	assert.JSONEq(t,
		`{"tlsClientConfig":{"caData":"Y2E="},"execProviderConfig":{"command":"/bin/sh","args":["-c","cat /var/run/token"],"apiVersion":"client.authentication.k8s.io/v1"}}`,
		string(s.Data["config"]))
}

func TestExecProviderConfigKeepsClusterInfoFields(t *testing.T) {
	t.Parallel()

	execCfg, err := parseExecProviderConfig(
		`{"command":"/bin/sh","apiVersion":"client.authentication.k8s.io/v1","provideClusterInfo":true,"config":{"audience":"workload"}}`)
	require.NoError(t, err)

	ca := "Y2E="

	a := MockArgoCluster(true, &Config{ArgoNamespace: "argocd"})
	a.ClusterConfig = ArgoConfig{
		TLSClientConfig:    &ArgoTLS{CaData: &ca},
		ExecProviderConfig: execCfg,
	}

	s, err := a.ConvertToSecret()
	require.NoError(t, err)

	assert.JSONEq(t,
		`{"tlsClientConfig":{"caData":"Y2E="},"execProviderConfig":{"command":"/bin/sh","apiVersion":"client.authentication.k8s.io/v1","provideClusterInfo":true,"config":{"audience":"workload"}}}`,
		string(s.Data["config"]))
}

func TestSentinelErrors(t *testing.T) {
	t.Parallel()

	t.Run("ErrWrongSecretType is distinguishable", func(t *testing.T) {
		t.Parallel()

		wrapped := fmt.Errorf("context: %w", ErrWrongSecretType)

		assert.True(t, errors.Is(wrapped, ErrWrongSecretType))
		assert.False(t, errors.Is(wrapped, ErrWrongSecretKey))
	})

	t.Run("ErrWrongSecretKey is distinguishable", func(t *testing.T) {
		t.Parallel()

		wrapped := fmt.Errorf("context: %w", ErrWrongSecretKey)

		assert.True(t, errors.Is(wrapped, ErrWrongSecretKey))
		assert.False(t, errors.Is(wrapped, ErrWrongSecretType))
	})

	t.Run("ErrInvalidKubeConfig is distinguishable", func(t *testing.T) {
		t.Parallel()

		wrapped := fmt.Errorf("context: %w", ErrInvalidKubeConfig)

		assert.True(t, errors.Is(wrapped, ErrInvalidKubeConfig))
		assert.False(t, errors.Is(wrapped, ErrWrongSecretType))
	})
}
