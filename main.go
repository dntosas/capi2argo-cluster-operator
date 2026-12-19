/*
Copyright 2022.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Package main includes CACO init and runtime routines.
package main

import (
	"flag"
	"os"
	"time"

	"github.com/dntosas/capi2argo-cluster-operator/controllers"

	// Import all Kubernetes client auth plugins (e.g. Azure, GCP, OIDC, etc.)
	// to ensure that exec-entrypoint and run can make use of them.
	_ "k8s.io/client-go/plugin/pkg/client/auth"

	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/clientcmd"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/metrics/server"
)

// Version and CommitHash identify the build. Both are set through -ldflags.
var (
	Version    = "dev"
	CommitHash = "unknown"
)

var (
	scheme   = runtime.NewScheme()
	setupLog = ctrl.Log.WithName("setup")
)

// +kubebuilder:scaffold:scheme
func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
}

func main() {
	var (
		metricsAddr          string
		probeAddr            string
		syncDuration         time.Duration
		enableLeaderElection bool
		enableDryRun         bool
		enableDebugMode      bool
	)

	flag.StringVar(&metricsAddr, "metrics-bind-address", ":8080", "The address the metric endpoint binds to.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "The address the probe endpoint binds to.")
	flag.DurationVar(&syncDuration, "sync-duration", 45*time.Second, "How often to re-sync cluster secrets.")
	flag.BoolVar(&enableDryRun, "dry-run", false, "Run in dry-run mode.")
	flag.BoolVar(&enableDebugMode, "debug", false, "Run in debug mode.")
	flag.BoolVar(&enableLeaderElection, "leader-elect", false,
		"Enable leader election for controller manager. "+
			"Use this when deploying multiple pods to ensure there is only one active controller manager.")

	opts := zap.Options{
		Development: enableDebugMode,
	}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))

	cfg, err := controllers.LoadConfigFromEnv()
	if err != nil {
		setupLog.Error(err, "unable to load configuration")
		os.Exit(1)
	}

	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme:                 scheme,
		HealthProbeBindAddress: probeAddr,
		LeaderElection:         enableLeaderElection,
		LeaderElectionID:       "37cf8926.capi-cluster.x-argoproj.io",
		Metrics: server.Options{
			BindAddress: metricsAddr,
		},
	})
	if err != nil {
		setupLog.Error(err, "unable to start manager")
		os.Exit(1)
	}

	//+kubebuilder:scaffold:builder

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up health check")
		os.Exit(1)
	}

	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up ready check")
		os.Exit(1)
	}

	// The ArgoCD cluster secrets live in another cluster when a kubeconfig is
	// set. The client is not cached: reconciles are already driven by the sync
	// period, so there is no informer to run against the remote cluster.
	var argoClient client.Client

	if cfg.ArgoKubeconfig != "" {
		argoRestCfg, err := clientcmd.BuildConfigFromFlags("", cfg.ArgoKubeconfig)
		if err != nil {
			setupLog.Error(err, "unable to load the ArgoCD kubeconfig", "path", cfg.ArgoKubeconfig)
			os.Exit(1)
		}

		argoClient, err = client.New(argoRestCfg, client.Options{Scheme: scheme})
		if err != nil {
			setupLog.Error(err, "unable to create the ArgoCD cluster client")
			os.Exit(1)
		}

		setupLog.Info("writing ArgoCD cluster secrets to the cluster of the ArgoCD kubeconfig")
	}

	if err = (&controllers.Capi2Argo{
		Client:     mgr.GetClient(),
		ArgoClient: argoClient,
		Log:        ctrl.Log.WithName("capi2argo"),
		Scheme:     mgr.GetScheme(),
		SyncPeriod: syncDuration,
		Config:     cfg,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "Capi2Argo")
		os.Exit(1)
	}

	setupLog.Info("starting manager", "version", Version, "commit", CommitHash)

	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		setupLog.Error(err, "problem running manager")
		os.Exit(1)
	}
}
