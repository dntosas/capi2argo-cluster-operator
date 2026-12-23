package controllers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strconv"
	"time"

	"slices"
	"strings"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
)

// Config holds the controller configuration.
type Config struct {
	// ArgoNamespace is the namespace where ArgoCD cluster secrets are created.
	ArgoNamespace string

	// AllowedNamespaces limits the controller to watch secrets only in the
	// namespaces matching one of these names or shell patterns ("team-*").
	// An empty slice means all namespaces are watched.
	AllowedNamespaces []string

	// EnableGarbageCollection enables deletion of ArgoCD secrets when the
	// corresponding CAPI secret is deleted.
	EnableGarbageCollection bool

	// EnableNamespacedNames prepends the cluster namespace to the generated
	// ArgoCD secret name to avoid collisions across namespaces.
	EnableNamespacedNames bool

	// EnableAutoLabelCopy enables automatic copying of all non-system labels
	// from CAPI Cluster resources to ArgoCD secrets.
	EnableAutoLabelCopy bool

	// EnableAutoAnnotationCopy enables automatic copying of all non-system
	// annotations from CAPI Cluster resources to ArgoCD secrets.
	EnableAutoAnnotationCopy bool

	// EnableCapiClusterName names the ArgoCD cluster after the CAPI Cluster
	// instead of the cluster entry found in its kubeconfig.
	EnableCapiClusterName bool

	// ExecProviderConfig is written to the ArgoCD secret of every cluster
	// labelled auth-mode.capi-to-argocd=exec, in place of the kubeconfig
	// credentials. When nil, clusters carrying that label are not synced.
	ExecProviderConfig *ArgoExecProviderConfig

	// ArgoKubeconfig is the path to a kubeconfig for the cluster where ArgoCD
	// runs. When set, the ArgoCD cluster secrets are written there instead of
	// to the cluster the operator runs in. Empty means the local cluster.
	ArgoKubeconfig string
}

// Exec credential API versions that the Kubernetes client used by ArgoCD
// can run. Any other version fails when ArgoCD connects to the cluster.
const (
	execAPIVersionV1      = "client.authentication.k8s.io/v1"
	execAPIVersionV1beta1 = "client.authentication.k8s.io/v1beta1"
)

// Sentinel errors for exec provider configuration.
var (
	ErrInvalidExecProviderConfig = errors.New("invalid exec provider config")
	ErrExecProviderNotConfigured = errors.New("cluster requests exec auth but no exec provider config is set")
	ErrUnknownAuthMode           = errors.New("unknown auth mode")
	ErrInvalidNamespacePattern   = errors.New("invalid namespace pattern")
)

// LoadConfigFromEnv builds a Config from environment variables with sensible defaults.
func LoadConfigFromEnv() (Config, error) {
	argoNS := os.Getenv("ARGOCD_NAMESPACE")
	if argoNS == "" {
		argoNS = "argocd"
	}

	gc, _ := strconv.ParseBool(os.Getenv("ENABLE_GARBAGE_COLLECTION"))
	ns, _ := strconv.ParseBool(os.Getenv("ENABLE_NAMESPACED_NAMES"))
	al, _ := strconv.ParseBool(os.Getenv("ENABLE_AUTO_LABEL_COPY"))
	aa, _ := strconv.ParseBool(os.Getenv("ENABLE_AUTO_ANNOTATION_COPY"))
	cn, _ := strconv.ParseBool(os.Getenv("ENABLE_CAPI_CLUSTER_NAME"))

	execCfg, err := parseExecProviderConfig(os.Getenv("ARGOCD_EXEC_PROVIDER_CONFIG"))
	if err != nil {
		return Config{}, err
	}

	allowedNamespaces := parseNamespaceList(os.Getenv("ALLOWED_NAMESPACES"))
	if err := validateNamespacePatterns(allowedNamespaces); err != nil {
		return Config{}, err
	}

	return Config{
		ArgoNamespace:            argoNS,
		AllowedNamespaces:        allowedNamespaces,
		EnableGarbageCollection:  gc,
		EnableNamespacedNames:    ns,
		EnableAutoLabelCopy:      al,
		EnableAutoAnnotationCopy: aa,
		EnableCapiClusterName:    cn,
		ExecProviderConfig:       execCfg,
		ArgoKubeconfig:           strings.TrimSpace(os.Getenv("ARGOCD_KUBECONFIG")),
	}, nil
}

// parseExecProviderConfig decodes the JSON exec provider config. An empty or
// "{}" input returns nil (exec auth disabled). Unknown fields, trailing data
// and unsupported API versions are rejected so a mistake fails at startup
// instead of producing a broken ArgoCD secret.
func parseExecProviderConfig(raw string) (*ArgoExecProviderConfig, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "{}" || raw == "null" {
		return nil, nil //nolint:nilnil // nil config means exec auth is disabled.
	}

	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()

	var c ArgoExecProviderConfig
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidExecProviderConfig, err)
	}

	// Decode stops after the first JSON value, so make sure nothing follows it.
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: unexpected data after the JSON object", ErrInvalidExecProviderConfig)
	}

	if c.Command == "" || c.APIVersion == "" {
		return nil, fmt.Errorf("%w: command and apiVersion are required", ErrInvalidExecProviderConfig)
	}

	if c.APIVersion != execAPIVersionV1 && c.APIVersion != execAPIVersionV1beta1 {
		return nil, fmt.Errorf("%w: apiVersion must be %s or %s, got %q",
			ErrInvalidExecProviderConfig, execAPIVersionV1, execAPIVersionV1beta1, c.APIVersion)
	}

	return &c, nil
}

// parseNamespaceList splits a comma-separated namespace string into a cleaned slice.
// An empty input returns nil (meaning all namespaces are allowed).
func parseNamespaceList(raw string) []string {
	if raw == "" {
		return nil
	}

	parts := strings.Split(raw, ",")
	result := make([]string, 0, len(parts))

	for _, p := range parts {
		ns := strings.TrimSpace(p)
		if ns != "" {
			result = append(result, ns)
		}
	}

	if len(result) == 0 {
		return nil
	}

	return result
}

// validateNamespacePatterns reports the first entry that is not a well-formed
// pattern, so that a mistake stops the operator instead of silently matching
// no namespace.
func validateNamespacePatterns(patterns []string) error {
	for _, pattern := range patterns {
		if _, err := path.Match(pattern, ""); err != nil {
			return fmt.Errorf("%w %q: %w", ErrInvalidNamespacePattern, pattern, err)
		}
	}

	return nil
}

// IsNamespaceAllowed returns true if the namespace matches an entry of
// AllowedNamespaces, or if no namespace filtering is configured (empty
// AllowedNamespaces).
//
// Entries are shell patterns as understood by path.Match: "*" stands for any
// run of characters and "?" for a single one. Namespace names cannot contain
// those characters, so an entry without them matches that namespace only.
func (c *Config) IsNamespaceAllowed(namespace string) bool {
	if len(c.AllowedNamespaces) == 0 {
		return true
	}

	for _, pattern := range c.AllowedNamespaces {
		// A malformed pattern matches nothing; LoadConfigFromEnv rejects it at startup.
		if matched, err := path.Match(pattern, namespace); err == nil && matched {
			return true
		}
	}

	return false
}

// Capi2Argo reconciles a Secret object.
type Capi2Argo struct {
	client.Client

	Log        logr.Logger
	Scheme     *runtime.Scheme
	SyncPeriod time.Duration
	Config     Config

	// ArgoClient reads and writes the ArgoCD cluster secrets. When nil, they
	// live in the cluster the operator runs in and Client is used.
	ArgoClient client.Client
}

// +kubebuilder:rbac:groups=core,resources=secrets,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=core,resources=secrets/status,verbs=get;update;patch

// Reconcile holds all the logic for syncing CAPI to Argo Clusters.
func (r *Capi2Argo) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := r.Log.WithValues("secret", req.NamespacedName)

	// Validate Secret.Metadata.Name complies with CAPI pattern: <clusterName>-kubeconfig.
	// Don't requeue; the watch predicate already filters non-matching secrets,
	// but this is a safety check.
	if !ValidateCapiNaming(req.NamespacedName) {
		return ctrl.Result{}, nil
	}

	// Fetch CapiSecret.
	var capiSecret corev1.Secret

	err := r.Get(ctx, req.NamespacedName, &capiSecret)
	if err != nil {
		// If we get an unexpected error reading the object, requeue the request.
		if client.IgnoreNotFound(err) != nil {
			return ctrl.Result{}, err
		}

		// Secret was deleted. If GC is enabled, clean up the corresponding ArgoSecret.
		if r.Config.EnableGarbageCollection {
			if err := r.deleteArgoSecretByLabels(ctx, log, req.NamespacedName); err != nil {
				return ctrl.Result{}, err
			}

			return ctrl.Result{RequeueAfter: r.SyncPeriod}, nil
		}

		return ctrl.Result{RequeueAfter: r.SyncPeriod}, nil
	}

	log.Info("Fetched CapiSecret")

	// Validate CapiSecret.type is matching CAPI convention.
	if err = ValidateCapiSecret(&capiSecret); err != nil {
		log.Info("Ignoring secret, missing proper CAPI type", "type", capiSecret.Type)

		return ctrl.Result{}, err
	}

	// Construct CapiCluster from CapiSecret.
	nn := strings.TrimSuffix(req.NamespacedName.Name, "-kubeconfig")
	ns := req.NamespacedName.Namespace
	capiCluster := NewCapiCluster(nn, ns)

	if err = capiCluster.Unmarshal(&capiSecret); err != nil {
		log.Error(err, "Failed to unmarshal CapiCluster")

		return ctrl.Result{}, err
	}

	clusterObject, err := r.getCluster(ctx, types.NamespacedName{Name: capiSecret.Labels[capiClusterNameLabel], Namespace: req.Namespace})
	if err != nil {
		if apierrors.IsNotFound(err) || apimeta.IsNoMatchError(err) {
			log.Info("CAPI Cluster not found, cleaning up ArgoCD secret if exists")

			if delErr := r.deleteArgoSecretByLabels(ctx, log, req.NamespacedName); delErr != nil {
				return ctrl.Result{RequeueAfter: r.SyncPeriod}, delErr
			}

			return ctrl.Result{RequeueAfter: r.SyncPeriod}, nil
		}

		log.Error(err, "Failed to get CAPI Cluster object")

		return ctrl.Result{RequeueAfter: r.SyncPeriod}, err
	}

	// Check if the cluster has the ignore label.
	if validateClusterIgnoreLabel(clusterObject) {
		log.Info("Cluster has ignore label, skipping")

		return ctrl.Result{RequeueAfter: r.SyncPeriod}, nil
	}

	// Construct ArgoCluster from CapiCluster and CapiSecret.Metadata.
	argoCluster, err := NewArgoCluster(capiCluster, &capiSecret, clusterObject, &r.Config)
	if err != nil {
		log.Error(err, "Failed to construct ArgoCluster")

		return ctrl.Result{}, err
	}

	// Convert ArgoCluster into ArgoSecret to work natively on k8s objects.
	log = r.Log.WithValues("cluster", argoCluster.NamespacedName)

	argoSecret, err := argoCluster.ConvertToSecret()
	if err != nil {
		log.Error(err, "Failed to convert ArgoCluster to ArgoSecret")

		return ctrl.Result{}, err
	}

	// Check if ArgoSecret exists.
	var existingSecret corev1.Secret

	err = r.argoClient().Get(ctx, argoCluster.NamespacedName, &existingSecret)
	if apierrors.IsNotFound(err) {
		// ArgoSecret does not exist, create it.
		log.Info("ArgoSecret does not exist, creating")

		if err := r.argoClient().Create(ctx, argoSecret); err != nil {
			log.Error(err, "Failed to create ArgoSecret")

			return ctrl.Result{}, err
		}

		secretsCreatedTotal.Inc()
		log.Info("Created ArgoSecret")

		return ctrl.Result{RequeueAfter: r.SyncPeriod}, nil
	} else if err != nil {
		log.Error(err, "Failed to fetch ArgoSecret")

		return ctrl.Result{}, err
	}

	// ArgoSecret exists, check if it needs updating.
	log.Info("ArgoSecret exists, checking state")

	if err := ValidateObjectOwner(existingSecret); err != nil {
		log.Info("ArgoSecret not managed by controller, skipping")

		return ctrl.Result{RequeueAfter: r.SyncPeriod}, nil
	}

	log.Info("Checking if ArgoSecret is out-of-sync")

	changed := false

	if !bytes.Equal(existingSecret.Data["name"], []byte(argoCluster.ClusterName)) {
		existingSecret.Data["name"] = []byte(argoCluster.ClusterName)
		changed = true
	}

	if !bytes.Equal(existingSecret.Data["server"], []byte(argoCluster.ClusterServer)) {
		existingSecret.Data["server"] = []byte(argoCluster.ClusterServer)
		changed = true
	}

	if !bytes.Equal(existingSecret.Data["config"], argoSecret.Data["config"]) {
		existingSecret.Data["config"] = argoSecret.Data["config"]
		changed = true
	}

	// Remove auto-copied labels and annotations that the Cluster no longer has.
	if removeStaleCopies(existingSecret.Labels, existingSecret.Annotations, argoCluster.TakeAlongLabels, argoCluster.TakeAlongAnnotations, autoCopiedLabelsKey) {
		changed = true
	}

	if removeStaleCopies(existingSecret.Annotations, existingSecret.Annotations, argoCluster.TakeAlongAnnotations, argoCluster.TakeAlongAnnotations, autoCopiedAnnotationsKey) {
		changed = true
	}

	// Synchronize take-along labels.
	if syncMetadataMap(existingSecret.Labels, argoCluster.TakeAlongLabels, clusterTakenFromClusterKey, log, "label") {
		changed = true
	}

	// Synchronize take-along annotations.
	if existingSecret.Annotations == nil {
		existingSecret.Annotations = make(map[string]string)
	}

	if syncMetadataMap(existingSecret.Annotations, argoCluster.TakeAlongAnnotations, annotationTakenFromClusterKey, log, "annotation") {
		changed = true
	}

	if changed {
		log.Info("Updating out-of-sync ArgoSecret")

		if err := r.argoClient().Update(ctx, &existingSecret); err != nil {
			log.Error(err, "Failed to update ArgoSecret")

			return ctrl.Result{}, err
		}

		secretsUpdatedTotal.Inc()
		log.Info("Updated ArgoSecret")

		return ctrl.Result{RequeueAfter: r.SyncPeriod}, nil
	}

	log.Info("ArgoSecret is in-sync, skipping")

	return ctrl.Result{RequeueAfter: r.SyncPeriod}, nil
}

// SetupWithManager registers the controller with the manager and configures event filtering.
func (r *Capi2Argo) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&corev1.Secret{}, builder.WithPredicates(predicate.NewPredicateFuncs(func(obj client.Object) bool {
			nn := types.NamespacedName{Name: obj.GetName(), Namespace: obj.GetNamespace()}

			return ValidateCapiNaming(nn) && r.Config.IsNamespaceAllowed(obj.GetNamespace())
		}))).
		Complete(r)
}

// argoClient returns the client for the ArgoCD cluster secrets.
func (r *Capi2Argo) argoClient() client.Client {
	if r.ArgoClient != nil {
		return r.ArgoClient
	}

	return r.Client
}

// getCluster fetches the metadata of a CAPI Cluster.
//
// Name, labels and annotations are all the operator uses of a Cluster, and
// they are the same in every API version. So the Cluster is read through the
// version the API server prefers instead of a fixed one: v1beta2 where it is
// served, v1beta1 on Cluster API releases before v1.11.
func (r *Capi2Argo) getCluster(ctx context.Context, key types.NamespacedName) (*metav1.PartialObjectMetadata, error) {
	mapping, err := r.RESTMapper().RESTMapping(schema.GroupKind{Group: capiClusterGroup, Kind: capiClusterKind})
	if err != nil {
		return nil, err
	}

	cluster := &metav1.PartialObjectMetadata{}
	cluster.SetGroupVersionKind(mapping.GroupVersionKind)

	if err := r.Get(ctx, key, cluster); err != nil {
		return nil, err
	}

	return cluster, nil
}

// deleteArgoSecretByLabels finds and deletes an ArgoCD secret matching the given CAPI source labels.
func (r *Capi2Argo) deleteArgoSecretByLabels(ctx context.Context, log logr.Logger, nn types.NamespacedName) error {
	labelSelector := map[string]string{
		"capi-to-argocd/cluster-secret-name": nn.Name,
		"capi-to-argocd/cluster-namespace":   nn.Namespace,
	}

	secretList := &corev1.SecretList{}

	err := r.argoClient().List(ctx, secretList, client.MatchingLabels(labelSelector), client.InNamespace(r.Config.ArgoNamespace))
	if err != nil {
		log.Error(err, "Failed to list ArgoCD secrets")

		return err
	}

	if len(secretList.Items) == 0 {
		log.Info("No ArgoSecret found to delete")

		return nil
	}

	if err := r.argoClient().Delete(ctx, &secretList.Items[0]); err != nil && !apierrors.IsNotFound(err) {
		log.Error(err, "Failed to delete ArgoSecret")

		return err
	}

	secretsDeletedTotal.Inc()
	log.Info("Deleted ArgoSecret", "name", secretList.Items[0].Name)

	return nil
}

// removeStaleCopies deletes the keys listed in the recordKey annotation from
// existing when they are not in desired, and the record itself when it is no
// longer desired. Returns true if any change was made.
func removeStaleCopies(existing, annotations, desired, desiredAnnotations map[string]string, recordKey string) bool {
	record, ok := annotations[recordKey]
	if !ok {
		return false
	}

	changed := false

	for _, key := range strings.Split(record, ",") {
		if _, ok := desired[key]; ok {
			continue
		}

		if _, ok := existing[key]; ok {
			delete(existing, key)

			changed = true
		}
	}

	if _, ok := desiredAnnotations[recordKey]; !ok {
		delete(annotations, recordKey)

		changed = true
	}

	return changed
}

// syncMetadataMap synchronizes a desired map of key-value pairs into an existing
// metadata map (labels or annotations). It removes stale entries tracked by the
// takenFromPrefix marker and upserts current values. Returns true if any change was made.
func syncMetadataMap(existing, desired map[string]string, takenFromPrefix string, log logr.Logger, kind string) bool {
	changed := false

	// Collect keys that are currently desired via the taken-from marker.
	desiredTracked := []string{}

	for k := range desired {
		if key, ok := strings.CutPrefix(k, takenFromPrefix); ok {
			desiredTracked = append(desiredTracked, key)
		}
	}

	// Remove stale entries whose taken-from marker is no longer desired.
	for k := range existing {
		if key, ok := strings.CutPrefix(k, takenFromPrefix); ok {
			if !slices.Contains(desiredTracked, key) {
				delete(existing, k)
				delete(existing, key)

				changed = true
			}
		}
	}

	// Upsert desired entries.
	for k, v := range desired {
		if val, ok := existing[k]; ok {
			if val != v {
				log.V(1).Info("Updating "+kind+" in ArgoSecret", kind, k, "oldValue", val, "newValue", v)

				existing[k] = v
				changed = true
			}
		} else {
			log.V(1).Info("Adding "+kind+" to ArgoSecret", kind, k)

			existing[k] = v
			changed = true
		}
	}

	return changed
}

// ValidateObjectOwner checks whether reconciled object is managed by CACO or not.
func ValidateObjectOwner(s corev1.Secret) error {
	if s.ObjectMeta.Labels["capi-to-argocd/owned"] != "true" {
		return errors.New("not owned by CACO")
	}

	return nil
}
