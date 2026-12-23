// Package controllers implements functions for manipulating CAPI generated
// cluster secrets into Argo definitions.
package controllers

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
)

const (
	clusterTakeAlongKey        = "take-along-label.capi-to-argocd."
	clusterTakenFromClusterKey = "taken-from-cluster-label.capi-to-argocd."
	clusterIgnoreKey           = "ignore-cluster.capi-to-argocd"

	// clusterAuthModeKey selects how ArgoCD authenticates to the cluster.
	clusterAuthModeKey = "auth-mode.capi-to-argocd"
	// AuthModeExec makes ArgoCD authenticate through Config.ExecProviderConfig
	// instead of the credentials found in the CAPI kubeconfig.
	AuthModeExec = "exec"

	// Annotation sync constants.
	annotationTakeAlongKey        = "take-along-annotation.capi-to-argocd."
	annotationTakenFromClusterKey = "taken-from-cluster-annotation.capi-to-argocd."

	// Annotations of the ArgoCD secret that list the keys copied by the auto
	// copy modes, so that a key can be removed once the Cluster loses it.
	autoCopiedLabelsKey      = "capi-to-argocd/auto-copied-labels"
	autoCopiedAnnotationsKey = "capi-to-argocd/auto-copied-annotations"
)

// GetArgoCommonLabels holds a map of labels that reconciled objects must have.
func GetArgoCommonLabels() map[string]string {
	return map[string]string{
		"capi-to-argocd/owned":           "true",
		"argocd.argoproj.io/secret-type": "cluster",
	}
}

// ArgoCluster holds all information needed for CAPI --> Argo Cluster conversion.
type ArgoCluster struct {
	NamespacedName       types.NamespacedName
	ClusterName          string
	ClusterServer        string
	ClusterLabels        map[string]string
	TakeAlongLabels      map[string]string
	TakeAlongAnnotations map[string]string
	ClusterConfig        ArgoConfig
}

// ArgoConfig represents Argo Cluster.JSON.config.
type ArgoConfig struct {
	TLSClientConfig    *ArgoTLS                `json:"tlsClientConfig,omitempty"`
	BearerToken        *string                 `json:"bearerToken,omitempty"`
	ExecProviderConfig *ArgoExecProviderConfig `json:"execProviderConfig,omitempty"`
}

// ArgoExecProviderConfig represents Argo Cluster.JSON.config.execProviderConfig.
type ArgoExecProviderConfig struct {
	Command     string            `json:"command,omitempty"`
	Args        []string          `json:"args,omitempty"`
	Env         map[string]string `json:"env,omitempty"`
	APIVersion  string            `json:"apiVersion,omitempty"`
	InstallHint string            `json:"installHint,omitempty"`

	// ProvideClusterInfo passes the server URL and CA of the cluster to the
	// command in KUBERNETES_EXEC_INFO, and Config is handed to it as cluster
	// config. ArgoCD supports both since 3.5; older versions ignore them.
	ProvideClusterInfo bool                  `json:"provideClusterInfo,omitempty"`
	Config             *runtime.RawExtension `json:"config,omitempty"`
}

// ArgoTLS represents Argo Cluster.JSON.config.tlsClientConfig.
type ArgoTLS struct {
	CaData   *string `json:"caData,omitempty"`
	CertData *string `json:"certData,omitempty"`
	KeyData  *string `json:"keyData,omitempty"`
}

// NewArgoCluster returns a new ArgoCluster constructed from CAPI resources.
func NewArgoCluster(c *CapiCluster, s *corev1.Secret, cluster *metav1.PartialObjectMetadata, cfg *Config) (*ArgoCluster, error) {
	log := ctrl.Log.WithName("argoCluster")

	takeAlongLabels := map[string]string{}
	takeAlongAnnotations := map[string]string{}

	var errList []string

	if cluster != nil {
		takeAlongLabels, errList = buildTakeAlongLabels(cluster, cfg)
		for _, e := range errList {
			log.Info(e)
		}

		var annotationErrs []string

		takeAlongAnnotations, annotationErrs = buildTakeAlongAnnotations(cluster, cfg)
		for _, e := range annotationErrs {
			log.Info(e)
		}

		takeAlongAnnotations = recordAutoCopiedKeys(takeAlongLabels, takeAlongAnnotations, cfg)
	}

	clusterConfig, err := buildArgoConfig(c, cluster, cfg)
	if err != nil {
		return nil, err
	}

	return &ArgoCluster{
		NamespacedName: BuildNamespacedName(s.ObjectMeta.Name, s.ObjectMeta.Namespace, cfg),
		ClusterName:    BuildClusterName(resolveClusterNameSource(c, cfg), s.ObjectMeta.Namespace, cfg),
		ClusterServer:  c.KubeConfig.Clusters[0].Cluster.Server,
		ClusterLabels: map[string]string{
			"capi-to-argocd/cluster-secret-name": c.Name + "-kubeconfig",
			"capi-to-argocd/cluster-namespace":   c.Namespace,
		},
		TakeAlongLabels:      takeAlongLabels,
		TakeAlongAnnotations: takeAlongAnnotations,
		ClusterConfig:        clusterConfig,
	}, nil
}

// buildArgoConfig returns the ArgoCD connection config for a cluster. Clusters
// labelled with clusterAuthModeKey=exec get the CA from the kubeconfig and the
// configured exec provider, without any credential copied from the kubeconfig.
// Clusters without the label get the kubeconfig credentials.
//
// A cluster that carries the label never gets the kubeconfig credentials: when
// the value is not a known auth mode, or no exec provider is configured, an
// error is returned so that nothing is written for that cluster.
func buildArgoConfig(c *CapiCluster, cluster *metav1.PartialObjectMetadata, cfg *Config) (ArgoConfig, error) {
	caData := c.KubeConfig.Clusters[0].Cluster.CaData

	mode, labelled := clusterAuthMode(cluster)
	if !labelled {
		return ArgoConfig{
			BearerToken: c.KubeConfig.Users[0].User.Token,
			TLSClientConfig: &ArgoTLS{
				CaData:   &caData,
				CertData: c.KubeConfig.Users[0].User.CertData,
				KeyData:  c.KubeConfig.Users[0].User.KeyData,
			},
		}, nil
	}

	if mode != AuthModeExec {
		return ArgoConfig{}, fmt.Errorf("%w %q in label %s, supported: %q", ErrUnknownAuthMode, mode, clusterAuthModeKey, AuthModeExec)
	}

	if cfg.ExecProviderConfig == nil {
		return ArgoConfig{}, ErrExecProviderNotConfigured
	}

	return ArgoConfig{
		TLSClientConfig:    &ArgoTLS{CaData: &caData},
		ExecProviderConfig: cfg.ExecProviderConfig,
	}, nil
}

// clusterAuthMode returns the value of the clusterAuthModeKey label and
// whether the cluster carries that label at all.
func clusterAuthMode(cluster *metav1.PartialObjectMetadata) (string, bool) {
	if cluster == nil {
		return "", false
	}

	mode, labelled := cluster.Labels[clusterAuthModeKey]

	return mode, labelled
}

// extractTakeAlongLabel returns the take-along label key from a cluster resource.
func extractTakeAlongLabel(key string) (string, error) {
	if strings.HasPrefix(key, clusterTakeAlongKey) {
		splitResult := strings.Split(key, clusterTakeAlongKey)
		if len(splitResult) >= 2 {
			if splitResult[1] != "" {
				return splitResult[1], nil
			}
		}

		return "", fmt.Errorf("invalid take-along label, missing key after '/': %s", key)
	}

	// Not a take-along label.
	return "", nil
}

// validateClusterIgnoreLabel returns true when the cluster has the clusterIgnoreKey label.
func validateClusterIgnoreLabel(cluster *metav1.PartialObjectMetadata) bool {
	if cluster == nil {
		return false
	}

	_, exists := cluster.Labels[clusterIgnoreKey]

	return exists
}

// buildAutoLabelCopy copies all cluster labels except system and internal labels.
// It filters out:
// - kubernetes.io/* labels (system labels)
// - cluster.x-k8s.io/* labels (CAPI internal labels)
// - capi-to-argocd/* labels (controller internal labels)
// - take-along-label.capi-to-argocd.* labels (take-along markers)
// - ignore-cluster.capi-to-argocd label (ignore marker)
// - auth-mode.capi-to-argocd label (auth mode selector).
func buildAutoLabelCopy(clusterLabels map[string]string) map[string]string {
	copyLabels := make(map[string]string)

	for key, value := range clusterLabels {
		if strings.HasPrefix(key, "kubernetes.io/") ||
			strings.HasPrefix(key, "cluster.x-k8s.io/") ||
			strings.HasPrefix(key, "capi-to-argocd/") ||
			strings.HasPrefix(key, clusterTakeAlongKey) ||
			key == clusterIgnoreKey ||
			key == clusterAuthModeKey {
			continue
		}

		copyLabels[key] = value
	}

	return copyLabels
}

// buildTakeAlongLabels returns valid take-along labels from a cluster.
// If Config.EnableAutoLabelCopy is true, it copies all non-system labels automatically.
// Otherwise, it uses the take-along label mechanism via buildTakeAlongMap.
func buildTakeAlongLabels(cluster *metav1.PartialObjectMetadata, cfg *Config) (map[string]string, []string) {
	if cfg.EnableAutoLabelCopy {
		return buildAutoLabelCopy(cluster.Labels), []string{}
	}

	return buildTakeAlongMap(
		cluster.Name, cluster.Namespace,
		cluster.Labels,
		clusterTakeAlongKey, clusterTakenFromClusterKey,
		"label",
	)
}

// buildTakeAlongMap is the shared implementation for take-along labels and annotations.
// It extracts keys marked with takeAlongPrefix, looks up their values in source,
// and tracks them with takenFromPrefix markers.
func buildTakeAlongMap(
	clusterName, clusterNamespace string,
	source map[string]string,
	takeAlongPrefix, takenFromPrefix string,
	kind string,
) (map[string]string, []string) {
	takeAlongKeys := []string{}

	for k := range source {
		if key, ok := strings.CutPrefix(k, takeAlongPrefix); ok {
			if key == "" {
				return nil, []string{fmt.Sprintf("invalid take-along %s, missing key after '/': %s", kind, k)}
			}

			takeAlongKeys = append(takeAlongKeys, key)
		}
	}

	result := make(map[string]string)

	var errMsgs []string

	for _, key := range takeAlongKeys {
		if _, ok := source[key]; !ok {
			errMsgs = append(errMsgs, fmt.Sprintf("take-along %s '%s' not found on cluster resource: %s, namespace: %s. Ignoring", kind, key, clusterName, clusterNamespace))

			continue
		}

		result[key] = source[key]
		result[takenFromPrefix+key] = ""
	}

	return result, errMsgs
}

// buildAutoAnnotationCopy copies all cluster annotations except system and internal annotations.
// It filters out:
// - kubernetes.io/* annotations (system)
// - cluster.x-k8s.io/* annotations (CAPI internal)
// - capi-to-argocd/* annotations (controller internal)
// - take-along-annotation.capi-to-argocd.* annotations (take-along markers)
// - kubectl.kubernetes.io/* annotations (kubectl bookkeeping).
func buildAutoAnnotationCopy(clusterAnnotations map[string]string) map[string]string {
	copyAnnotations := make(map[string]string)

	for key, value := range clusterAnnotations {
		if strings.HasPrefix(key, "kubernetes.io/") ||
			strings.HasPrefix(key, "cluster.x-k8s.io/") ||
			strings.HasPrefix(key, "capi-to-argocd/") ||
			strings.HasPrefix(key, annotationTakeAlongKey) ||
			strings.HasPrefix(key, "kubectl.kubernetes.io/") {
			continue
		}

		copyAnnotations[key] = value
	}

	return copyAnnotations
}

// buildTakeAlongAnnotations returns valid take-along annotations from a cluster.
// If Config.EnableAutoAnnotationCopy is true, it copies all non-system annotations automatically.
// Otherwise, it uses the take-along annotation mechanism via buildTakeAlongMap.
func buildTakeAlongAnnotations(cluster *metav1.PartialObjectMetadata, cfg *Config) (map[string]string, []string) {
	if cfg.EnableAutoAnnotationCopy {
		return buildAutoAnnotationCopy(cluster.Annotations), []string{}
	}

	return buildTakeAlongMap(
		cluster.Name, cluster.Namespace,
		cluster.Annotations,
		annotationTakeAlongKey, annotationTakenFromClusterKey,
		"annotation",
	)
}

// recordAutoCopiedKeys returns annotations plus the lists of keys that the
// enabled auto copy modes took from the cluster.
func recordAutoCopiedKeys(labels, annotations map[string]string, cfg *Config) map[string]string {
	records := map[string]string{}

	if cfg.EnableAutoLabelCopy && len(labels) > 0 {
		records[autoCopiedLabelsKey] = strings.Join(slices.Sorted(maps.Keys(labels)), ",")
	}

	if cfg.EnableAutoAnnotationCopy && len(annotations) > 0 {
		records[autoCopiedAnnotationsKey] = strings.Join(slices.Sorted(maps.Keys(annotations)), ",")
	}

	maps.Copy(records, annotations)

	return records
}

// BuildNamespacedName returns the Kubernetes NamespacedName for the ArgoCD secret.
func BuildNamespacedName(s string, namespace string, cfg *Config) types.NamespacedName {
	return types.NamespacedName{
		Name:      "cluster-" + BuildClusterName(strings.TrimSuffix(s, "-kubeconfig"), namespace, cfg),
		Namespace: cfg.ArgoNamespace,
	}
}

// resolveClusterNameSource picks the source string for the ArgoCD cluster
// name: the name of the cluster entry in the kubeconfig by default, or the
// CAPI Cluster name when Config.EnableCapiClusterName is set.
func resolveClusterNameSource(c *CapiCluster, cfg *Config) string {
	if cfg.EnableCapiClusterName {
		return c.Name
	}

	return c.KubeConfig.Clusters[0].Name
}

// BuildClusterName returns the cluster name with optional namespace prefix.
func BuildClusterName(s string, namespace string, cfg *Config) string {
	prefix := ""
	if cfg.EnableNamespacedNames {
		prefix += namespace + "-"
	}

	return prefix + s
}

// ConvertToSecret converts an ArgoCluster into a Kubernetes Secret.
func (a *ArgoCluster) ConvertToSecret() (*corev1.Secret, error) {
	c, err := json.Marshal(a.ClusterConfig) //nolint:gosec // G117: the credentials are the payload of the ArgoCD cluster Secret.
	if err != nil {
		return nil, fmt.Errorf("marshalling ArgoCluster config: %w", err)
	}

	mergedLabels := make(map[string]string)
	for key, value := range GetArgoCommonLabels() {
		mergedLabels[key] = value
	}

	for key, value := range a.ClusterLabels {
		mergedLabels[key] = value
	}

	for key, value := range a.TakeAlongLabels {
		mergedLabels[key] = value
	}

	var mergedAnnotations map[string]string
	if len(a.TakeAlongAnnotations) > 0 {
		mergedAnnotations = make(map[string]string, len(a.TakeAlongAnnotations))
		for key, value := range a.TakeAlongAnnotations {
			mergedAnnotations[key] = value
		}
	}

	argoSecret := &corev1.Secret{
		TypeMeta: metav1.TypeMeta{
			Kind:       "Secret",
			APIVersion: "v1",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:        a.NamespacedName.Name,
			Namespace:   a.NamespacedName.Namespace,
			Labels:      mergedLabels,
			Annotations: mergedAnnotations,
		},
		Data: map[string][]byte{
			"name":   []byte(a.ClusterName),
			"server": []byte(a.ClusterServer),
			"config": c,
		},
	}

	return argoSecret, nil
}
