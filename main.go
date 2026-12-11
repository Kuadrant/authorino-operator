/*
Copyright 2021.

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

package main

import (
	"flag"
	"fmt"
	"os"
	"runtime"

	// Import all Kubernetes client auth plugins (e.g. Azure, GCP, OIDC, etc.)
	// to ensure that exec-entrypoint and run can make use of them.
	_ "k8s.io/client-go/plugin/pkg/client/auth"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/webhook"

	apimachineryruntime "k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"

	"github.com/kuadrant/authorino-operator/pkg/log"
	"github.com/kuadrant/authorino-operator/pkg/reconcilers"

	authorinooperatorv1beta1 "github.com/kuadrant/authorino-operator/api/v1beta1"
	"github.com/kuadrant/authorino-operator/controllers"
	//+kubebuilder:scaffold:imports
)

var (
	scheme   = apimachineryruntime.NewScheme()
	setupLog = ctrl.Log.WithName("setup")
	logger   log.Logger
	version  string // value injected in compilation-time
	gitSHA   string // value injected in compilation-time
	dirty    string // value injected in compilation-time
)

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))

	utilruntime.Must(authorinooperatorv1beta1.AddToScheme(scheme))
	//+kubebuilder:scaffold:scheme
}

type logOptions struct {
	level string
	mode  string
}

func setupLogger(opts logOptions) {
	logOpts := log.Options{Level: log.ToLogLevel(opts.level), Mode: log.ToLogMode(opts.mode)}
	logger = log.NewLogger(logOpts).WithName("authorino-operator").WithName("controller").WithName("Authorino")
	log.SetLogger(logger)
}

func main() {
	var metricsAddr string
	var enableLeaderElection bool
	var probeAddr string
	var pprofAddr string
	logOpts := logOptions{}

	flag.StringVar(&metricsAddr, "metrics-bind-address", ":8080", "The address the metric endpoint binds to.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "The address the probe endpoint binds to.")
	flag.StringVar(&pprofAddr, "pprof-bind-address", "", "The address the pprof endpoint binds to (disabled by default; set to an address such as :8084 to enable).")
	flag.BoolVar(&enableLeaderElection, "leader-elect", false,
		"Enable leader election for controller manager. "+
			"Enabling this will ensure there is only one active controller manager.")
	flag.StringVar(&logOpts.level, "log-level", "info", "Log level (info, debug, error, etc.)")
	flag.StringVar(&logOpts.mode, "log-mode", "production", "Log mode (development or production)")

	opts := zap.Options{
		Development: true,
	}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()

	setupLogger(logOpts)

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))

	setupLog.Info("booting up authorino operator",
		"version", version,
		"commit", gitSHA,
		"dirty", dirty,
		"default authorino image", reconcilers.DefaultAuthorinoImage,
		"go version", runtime.Version(),
		"go os/arch", fmt.Sprintf("%s/%s", runtime.GOOS, runtime.GOARCH))

	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsserver.Options{BindAddress: metricsAddr},
		WebhookServer:          webhook.NewServer(webhook.Options{Port: 9443}),
		HealthProbeBindAddress: probeAddr,
		PprofBindAddress:       pprofAddr,
		LeaderElection:         enableLeaderElection,
		LeaderElectionID:       "aac3a15d.authorino.kuadrant.io",
	})
	if err != nil {
		setupLog.Error(err, "unable to start manager")
		os.Exit(1)
	}

	clusterWidePolicy, operatorNamespace := reconcilers.ClusterWidePolicyFromEnv()
	if operatorNamespace == "" {
		setupLog.Info("could not determine the operator namespace; cluster-wide Authorino instances are only allowed in namespaces listed in " + reconcilers.EnvClusterWideNamespaces)
	}
	setupLog.Info("cluster-wide authorino instances allowed", "namespaces", clusterWidePolicy.String())

	authorinoReconciler := &reconcilers.AuthorinoReconciler{
		Client:      mgr.GetClient(),
		Log:         logger,
		Scheme:      mgr.GetScheme(),
		ClusterWide: clusterWidePolicy,
	}

	if err = (&controllers.AuthorinoReconciler{
		AuthorinoReconciler: authorinoReconciler,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "Authorino")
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

	setupLog.Info("starting manager")
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		setupLog.Error(err, "problem running manager")
		os.Exit(1)
	}
}
