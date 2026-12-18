package reconcilers

import (
	"context"
	"errors"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	k8score "k8s.io/api/core/v1"
	k8srbac "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/utils/pointer"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"

	api "github.com/kuadrant/authorino-operator/api/v1beta1"
	authorinoResources "github.com/kuadrant/authorino-operator/pkg/resources"
)

var namespace = "test-namespace"

var authorinoInstance = &api.Authorino{
	ObjectMeta: metav1.ObjectMeta{
		Name:      "test-authorino",
		Namespace: namespace,
	},
	Spec: api.AuthorinoSpec{
		Replicas: pointer.Int32(2),
		Image:    "quay.io/kuadrant/authorino:latest",
		Listener: api.Listener{
			Tls: api.Tls{
				Enabled: pointer.Bool(false),
			},
		},
		OIDCServer: api.OIDCServer{
			Tls: api.Tls{
				Enabled: pointer.Bool(false),
			},
		},
	},
}

func setupTestEnvironment(t *testing.T, objs []client.Object) (*AuthorinoReconciler, context.Context) {
	t.Helper()

	logger := zap.New(zap.UseDevMode(true))
	ctx := log.IntoContext(context.Background(), logger)

	s := scheme.Scheme
	if err := api.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := appsv1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}

	cl := fake.NewClientBuilder().WithScheme(s).WithStatusSubresource(&api.Authorino{}, &appsv1.Deployment{}).WithObjects(objs...).Build()

	return &AuthorinoReconciler{
		Client: cl,
		Log:    logger,
		Scheme: s,
	}, ctx
}

func hasArg(args []string, flag string) bool {
	prefix := "--" + flag
	for _, a := range args {
		if a == prefix || strings.HasPrefix(a, prefix+"=") {
			return true
		}
	}
	return false
}

func getArgValue(args []string, flag string) string {
	prefix := "--" + flag + "="
	for _, a := range args {
		if strings.HasPrefix(a, prefix) {
			return strings.TrimPrefix(a, prefix)
		}
	}
	return ""
}

func TestBuildAuthorinoArgs(t *testing.T) {
	t.Run("configurable logging fields are opt-in", func(t *testing.T) {
		a := &api.Authorino{}
		args := buildAuthorinoArgs(a)
		if hasArg(args, FlagEnableLoggingFields) {
			t.Errorf("expected --%s to be absent by default", FlagEnableLoggingFields)
		}
		if hasArg(args, FlagLoggingFieldsMaxValueBytes) {
			t.Errorf("expected --%s to be absent by default", FlagLoggingFieldsMaxValueBytes)
		}

		maxValueBytes := 2048
		a.Spec.EnableLoggingFields = true
		a.Spec.LoggingFieldsMaxValueBytes = &maxValueBytes
		args = buildAuthorinoArgs(a)
		if !hasArg(args, FlagEnableLoggingFields) {
			t.Errorf("expected --%s when enabled", FlagEnableLoggingFields)
		}
		if value := getArgValue(args, FlagLoggingFieldsMaxValueBytes); value != "2048" {
			t.Errorf("expected --%s=2048, got %q", FlagLoggingFieldsMaxValueBytes, value)
		}

		envs := buildAuthorinoEnv(a)
		envValues := make(map[string]string, len(envs))
		for _, env := range envs {
			envValues[env.Name] = env.Value
		}
		if value := envValues[EnvEnableLoggingFields]; value != "true" {
			t.Errorf("expected %s=true, got %q", EnvEnableLoggingFields, value)
		}
		if value := envValues[EnvLoggingFieldsMaxValueBytes]; value != "2048" {
			t.Errorf("expected %s=2048, got %q", EnvLoggingFieldsMaxValueBytes, value)
		}
	})

	t.Run("TLS disabled omits all TLS flags", func(t *testing.T) {
		a := &api.Authorino{
			Spec: api.AuthorinoSpec{
				Listener: api.Listener{
					Tls: api.Tls{
						Enabled:      pointer.Bool(false),
						MinVersion:   "1.2",
						CipherSuites: []string{"TLS_AES_128_GCM_SHA256"},
					},
				},
				OIDCServer: api.OIDCServer{
					Tls: api.Tls{
						Enabled:      pointer.Bool(false),
						MinVersion:   "1.3",
						CipherSuites: []string{"TLS_AES_256_GCM_SHA384"},
					},
				},
			},
		}
		args := buildAuthorinoArgs(a)
		for _, flag := range []string{
			FlagTlsCertPath, FlagTlsCertKeyPath, FlagTlsMinVersion, FlagTlsMaxVersion, FlagTlsCipherSuites,
			FlagOidcTLSCertPath, FlagOidcTLSCertKeyPath, FlagOidcTlsMinVersion, FlagOidcTlsMaxVersion, FlagOidcTlsCipherSuites,
		} {
			if hasArg(args, flag) {
				t.Errorf("expected --%s to be absent when TLS is disabled, but it was present", flag)
			}
		}
	})

	t.Run("TLS enabled includes cert and version flags", func(t *testing.T) {
		a := &api.Authorino{
			Spec: api.AuthorinoSpec{
				Listener: api.Listener{
					Tls: api.Tls{
						Enabled:      pointer.Bool(true),
						MinVersion:   "1.2",
						MaxVersion:   "1.3",
						CipherSuites: []string{"TLS_AES_128_GCM_SHA256", "TLS_AES_256_GCM_SHA384"},
					},
				},
				OIDCServer: api.OIDCServer{
					Tls: api.Tls{
						Enabled:      pointer.Bool(true),
						MinVersion:   "1.3",
						CipherSuites: []string{"TLS_CHACHA20_POLY1305_SHA256"},
					},
				},
			},
		}
		args := buildAuthorinoArgs(a)

		if v := getArgValue(args, FlagTlsMinVersion); v != "1.2" {
			t.Errorf("expected --%s=1.2, got %q", FlagTlsMinVersion, v)
		}
		if v := getArgValue(args, FlagTlsMaxVersion); v != "1.3" {
			t.Errorf("expected --%s=1.3, got %q", FlagTlsMaxVersion, v)
		}
		if v := getArgValue(args, FlagTlsCipherSuites); v != "TLS_AES_128_GCM_SHA256,TLS_AES_256_GCM_SHA384" {
			t.Errorf("expected --%s=TLS_AES_128_GCM_SHA256,TLS_AES_256_GCM_SHA384, got %q", FlagTlsCipherSuites, v)
		}
		if v := getArgValue(args, FlagOidcTlsMinVersion); v != "1.3" {
			t.Errorf("expected --%s=1.3, got %q", FlagOidcTlsMinVersion, v)
		}
		if hasArg(args, FlagOidcTlsMaxVersion) {
			t.Errorf("expected --%s to be absent when not set, but it was present", FlagOidcTlsMaxVersion)
		}
		if v := getArgValue(args, FlagOidcTlsCipherSuites); v != "TLS_CHACHA20_POLY1305_SHA256" {
			t.Errorf("expected --%s=TLS_CHACHA20_POLY1305_SHA256, got %q", FlagOidcTlsCipherSuites, v)
		}
		if !hasArg(args, FlagTlsCertPath) {
			t.Errorf("expected --%s to be present when TLS is enabled", FlagTlsCertPath)
		}
		if !hasArg(args, FlagOidcTLSCertPath) {
			t.Errorf("expected --%s to be present when TLS is enabled", FlagOidcTLSCertPath)
		}
	})

	t.Run("TLS enabled nil defaults to enabled", func(t *testing.T) {
		a := &api.Authorino{
			Spec: api.AuthorinoSpec{
				Listener: api.Listener{
					Tls: api.Tls{
						MinVersion: "1.2",
					},
				},
				OIDCServer: api.OIDCServer{
					Tls: api.Tls{
						MinVersion: "1.3",
					},
				},
			},
		}
		args := buildAuthorinoArgs(a)

		if !hasArg(args, FlagTlsCertPath) {
			t.Errorf("expected --%s when Enabled is nil (defaults to true)", FlagTlsCertPath)
		}
		if v := getArgValue(args, FlagTlsMinVersion); v != "1.2" {
			t.Errorf("expected --%s=1.2, got %q", FlagTlsMinVersion, v)
		}
		if !hasArg(args, FlagOidcTLSCertPath) {
			t.Errorf("expected --%s when Enabled is nil (defaults to true)", FlagOidcTLSCertPath)
		}
		if v := getArgValue(args, FlagOidcTlsMinVersion); v != "1.3" {
			t.Errorf("expected --%s=1.3, got %q", FlagOidcTlsMinVersion, v)
		}
	})

	t.Run("empty version and cipher fields are omitted", func(t *testing.T) {
		a := &api.Authorino{
			Spec: api.AuthorinoSpec{
				Listener: api.Listener{
					Tls: api.Tls{
						Enabled: pointer.Bool(true),
					},
				},
				OIDCServer: api.OIDCServer{
					Tls: api.Tls{
						Enabled: pointer.Bool(true),
					},
				},
			},
		}
		args := buildAuthorinoArgs(a)

		if !hasArg(args, FlagTlsCertPath) {
			t.Errorf("expected --%s when TLS is enabled", FlagTlsCertPath)
		}
		for _, flag := range []string{FlagTlsMinVersion, FlagTlsMaxVersion, FlagTlsCipherSuites, FlagOidcTlsMinVersion, FlagOidcTlsMaxVersion, FlagOidcTlsCipherSuites} {
			if hasArg(args, flag) {
				t.Errorf("expected --%s to be absent when value is empty, but it was present", flag)
			}
		}
	})
}

func TestReconcileService(t *testing.T) {
	t.Run("update existing service", func(t *testing.T) {
		existingService := &k8score.Service{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-authorino",
				Namespace: namespace,
			},
			TypeMeta: metav1.TypeMeta{
				Kind:       "Service",
				APIVersion: k8score.SchemeGroupVersion.String(),
			},
			Spec: k8score.ServiceSpec{
				Selector: map[string]string{"old-label": "old-value"},
			},
		}

		r, ctx := setupTestEnvironment(t, []client.Object{authorinoInstance, existingService})

		newLabels := map[string]string{"new-label": "new-value"}
		desiredService := existingService.DeepCopy()
		desiredService.Spec.Selector = newLabels
		desiredService.Labels = newLabels
		err := r.reconcileService(ctx, desiredService, authorinoInstance)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		updated := &k8score.Service{}
		err = r.Client.Get(ctx, client.ObjectKeyFromObject(desiredService), updated)
		if err != nil {
			t.Fatalf("expected service to exist: %v", err)
		}

		if updated.Spec.Selector["new-label"] != "new-value" {
			t.Errorf("expected selector 'new-label' to be 'new-value', got %s", updated.Spec.Selector["new-label"])
		}

		if updated.Labels["new-label"] != "new-value" {
			t.Errorf("expected label 'new-label' to be 'new-value', got %s", updated.Labels["new-label"])
		}
	})
}

func TestReconcileServiceClusterIPMigration(t *testing.T) {
	t.Run("migrates ClusterIP service to headless via delete+recreate", func(t *testing.T) {
		// Existing service has a concrete ClusterIP (simulating a pre-headless install).
		existingService := &k8score.Service{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-authorino-authorization",
				Namespace: namespace,
				UID:       "existing-uid",
			},
			TypeMeta: metav1.TypeMeta{
				Kind:       "Service",
				APIVersion: k8score.SchemeGroupVersion.String(),
			},
			Spec: k8score.ServiceSpec{
				ClusterIP: "10.0.0.1",
				Selector:  map[string]string{"app": "authorino"},
			},
		}

		logger := zap.New(zap.UseDevMode(true))
		ctx := log.IntoContext(context.Background(), logger)
		s := scheme.Scheme
		if err := api.AddToScheme(s); err != nil {
			t.Fatal(err)
		}
		if err := appsv1.AddToScheme(s); err != nil {
			t.Fatal(err)
		}

		// Intercept Patch (SSA) to simulate the 422 Invalid returned by the API server
		// when ClusterIP is mutated, which is immutable after Service creation.
		patchCallCount := 0
		cl := fake.NewClientBuilder().
			WithScheme(s).
			WithStatusSubresource(&api.Authorino{}).
			WithObjects(authorinoInstance, existingService).
			WithInterceptorFuncs(interceptor.Funcs{
				Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
					svc, ok := obj.(*k8score.Service)
					if ok && svc.Name == existingService.Name && patchCallCount == 0 {
						patchCallCount++
						return &apierrors.StatusError{
							ErrStatus: metav1.Status{
								Code:   422,
								Reason: metav1.StatusReasonInvalid,
								Details: &metav1.StatusDetails{
									Causes: []metav1.StatusCause{
										// API server reports "spec.clusterIPs[0]" (plural, indexed),
										// not "spec.clusterIP" — the HasPrefix check must handle both.
										{Field: "spec.clusterIPs[0]", Message: "may not change once set"},
									},
								},
							},
						}
					}
					return c.Patch(ctx, obj, patch, opts...)
				},
			}).
			Build()

		r := &AuthorinoReconciler{Client: cl, Scheme: s}

		// Desired service is headless.
		headlessSvc := existingService.DeepCopy()
		headlessSvc.Spec.ClusterIP = "None"
		headlessSvc.ResourceVersion = ""

		err := r.reconcileService(ctx, headlessSvc, authorinoInstance)
		if err != nil {
			t.Fatalf("unexpected error during ClusterIP migration: %v", err)
		}

		// Service should now exist and be headless.
		recreated := &k8score.Service{}
		if err := cl.Get(ctx, client.ObjectKeyFromObject(headlessSvc), recreated); err != nil {
			t.Fatalf("expected service to exist after recreation: %v", err)
		}
		if recreated.Spec.ClusterIP != "None" {
			t.Errorf("expected ClusterIP to be 'None', got %q", recreated.Spec.ClusterIP)
		}
	})
}

func TestReconcileDeployment(t *testing.T) {
	t.Run("create new deployment", func(t *testing.T) {
		r, ctx := setupTestEnvironment(t, []client.Object{authorinoInstance})
		logger := log.FromContext(ctx)

		deployment := AuthorinoDeployment(authorinoInstance)
		err := r.reconcileDeployment(ctx, logger, deployment, authorinoInstance)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		created := &appsv1.Deployment{}
		err = r.Client.Get(ctx, client.ObjectKeyFromObject(deployment), created)
		if err != nil {
			t.Fatalf("expected deployment to exist: %v", err)
		}
	})

	t.Run("update existing deployment", func(t *testing.T) {
		existingDeployment := &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-authorino",
				Namespace: namespace,
			},
			Spec: appsv1.DeploymentSpec{
				Replicas: pointer.Int32(1),
			},
		}

		r, ctx := setupTestEnvironment(t, []client.Object{authorinoInstance, existingDeployment})
		logger := log.FromContext(ctx)

		authorinoInstance.Spec.Replicas = pointer.Int32(3)
		authorinoInstance.Labels = map[string]string{"test": "test1"}
		desiredDeployment := AuthorinoDeployment(authorinoInstance)
		err := r.reconcileDeployment(ctx, logger, desiredDeployment, authorinoInstance)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		updated := &appsv1.Deployment{}
		err = r.Client.Get(ctx, client.ObjectKeyFromObject(desiredDeployment), updated)
		if err != nil {
			t.Fatalf("expected deployment to exist: %v", err)
		}

		if *updated.Spec.Replicas != 3 {
			t.Errorf("expected 3 replicas after update, got %d", *updated.Spec.Replicas)
		}

		if updated.ObjectMeta.Labels["test"] != "test1" {
			t.Errorf("expected label 'test' to be 'test1', got %s", updated.Labels["test"])
		}
	})

	t.Run("update existing deployment with no replica mutators", func(t *testing.T) {
		existingDeployment := &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-authorino",
				Namespace: namespace,
			},
			Spec: appsv1.DeploymentSpec{
				Replicas: pointer.Int32(1),
			},
		}

		r, ctx := setupTestEnvironment(t, []client.Object{authorinoInstance, existingDeployment})
		logger := log.FromContext(ctx)

		authorinoInstance.Spec.Replicas = pointer.Int32(3)
		authorinoInstance.Labels = map[string]string{"test": "test1"}
		desiredDeployment := AuthorinoDeployment(authorinoInstance)
		err := r.reconcileDeployment(ctx, logger, desiredDeployment, authorinoInstance)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		updated := &appsv1.Deployment{}
		err = r.Client.Get(ctx, client.ObjectKeyFromObject(desiredDeployment), updated)
		if err != nil {
			t.Fatalf("expected deployment to exist: %v", err)
		}

		// With Server-Side Apply, all fields in the desired state are applied
		// Even if ReplicasMutator is not included, replicas will be updated because
		// they are part of the desired deployment state
		if *updated.Spec.Replicas != *authorinoInstance.Spec.Replicas {
			t.Errorf("expected replicas to be updated to %d, got %d", *authorinoInstance.Spec.Replicas, *updated.Spec.Replicas)
		}

	})

	t.Run("deployment not ready", func(t *testing.T) {
		existingDeployment := &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-authorino",
				Namespace: namespace,
			},
			Status: appsv1.DeploymentStatus{},
		}

		r, ctx := setupTestEnvironment(t, []client.Object{authorinoInstance, existingDeployment})
		logger := log.FromContext(ctx)

		desiredDeployment := AuthorinoDeployment(authorinoInstance)
		err := r.reconcileDeployment(ctx, logger, desiredDeployment, authorinoInstance)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		updated := &api.Authorino{}
		err = r.Client.Get(ctx, client.ObjectKeyFromObject(authorinoInstance), updated)
		if err != nil {
			t.Fatalf("expected deployment to exist: %v", err)
		}

		if updated.Status.Conditions[0].Type != api.ConditionReady || updated.Status.Conditions[0].Status != k8score.ConditionFalse {
			t.Errorf("expected condition type to be %s:%s, got %s", api.ConditionReady, k8score.ConditionFalse, updated.Status.Conditions[0])
		}
	})
}

func clusterRoleBindingSubject(namespace, crName string) k8srbac.Subject {
	sa := authorinoResources.GetAuthorinoServiceAccount(namespace, crName, nil)
	return authorinoResources.GetSubjectForRoleBinding(sa)
}

func TestCleanupLegacyClusterRoleBindings(t *testing.T) {
	const suffix = AuthorinoK8sAuthClusterRoleBindingName

	t.Run("deletes legacy binding owned by this instance", func(t *testing.T) {
		instance := &api.Authorino{
			ObjectMeta: metav1.ObjectMeta{Name: "gateway", Namespace: "team-a"},
		}
		legacyName := instance.Name + "-" + suffix
		binding := &k8srbac.ClusterRoleBinding{
			ObjectMeta: metav1.ObjectMeta{Name: legacyName},
			RoleRef:    k8srbac.RoleRef{APIGroup: k8srbac.GroupName, Kind: "ClusterRole", Name: AuthorinoK8sAuthClusterRoleName},
			Subjects:   []k8srbac.Subject{clusterRoleBindingSubject("team-a", "gateway")},
		}
		r, ctx := setupTestEnvironment(t, []client.Object{binding})

		if err := r.cleanupLegacyClusterRoleBindings(ctx, instance); err != nil {
			t.Fatalf("cleanupLegacyClusterRoleBindings() error = %v", err)
		}

		err := r.Client.Get(ctx, client.ObjectKey{Name: legacyName}, &k8srbac.ClusterRoleBinding{})
		if !apierrors.IsNotFound(err) {
			t.Fatalf("expected legacy binding %q to be deleted, got err=%v", legacyName, err)
		}
	})

	t.Run("preserves colliding legacy binding owned by another instance", func(t *testing.T) {
		// A legacy CR named "team-a.gateway" (in namespace "team") produced a
		// binding named "team-a.gateway-<suffix>", which is byte-identical to the
		// new canonical name for namespace "team-a" / CR "gateway". Reconciling
		// the "team-a.gateway" instance must not delete (or alter) a binding that
		// belongs to the "team-a"/"gateway" instance.
		instance := &api.Authorino{
			ObjectMeta: metav1.ObjectMeta{Name: "team-a.gateway", Namespace: "team"},
		}
		legacyName := instance.Name + "-" + suffix // "team-a.gateway-<suffix>"

		foreignSubject := clusterRoleBindingSubject("team-a", "gateway")
		binding := &k8srbac.ClusterRoleBinding{
			ObjectMeta: metav1.ObjectMeta{Name: legacyName},
			RoleRef:    k8srbac.RoleRef{APIGroup: k8srbac.GroupName, Kind: "ClusterRole", Name: AuthorinoK8sAuthClusterRoleName},
			Subjects:   []k8srbac.Subject{foreignSubject},
		}
		r, ctx := setupTestEnvironment(t, []client.Object{binding})

		if err := r.cleanupLegacyClusterRoleBindings(ctx, instance); err != nil {
			t.Fatalf("cleanupLegacyClusterRoleBindings() error = %v", err)
		}

		got := &k8srbac.ClusterRoleBinding{}
		if err := r.Client.Get(ctx, client.ObjectKey{Name: legacyName}, got); err != nil {
			t.Fatalf("expected colliding binding %q to be preserved, got err=%v", legacyName, err)
		}
		if len(got.Subjects) != 1 || got.Subjects[0] != foreignSubject {
			t.Errorf("expected legacy subject to be preserved, got %+v", got.Subjects)
		}
	})

	t.Run("removes only this instance from the shared legacy manager binding", func(t *testing.T) {
		instance := &api.Authorino{
			ObjectMeta: metav1.ObjectMeta{Name: "gateway", Namespace: "team-a"},
		}
		ownSubject := clusterRoleBindingSubject("team-a", "gateway")
		otherSubject := clusterRoleBindingSubject("team-b", "gateway")
		shared := &k8srbac.ClusterRoleBinding{
			ObjectMeta: metav1.ObjectMeta{Name: AuthorinoManagerClusterRoleBindingName},
			RoleRef:    k8srbac.RoleRef{APIGroup: k8srbac.GroupName, Kind: "ClusterRole", Name: AuthorinoManagerClusterRoleName},
			Subjects:   []k8srbac.Subject{ownSubject, otherSubject},
		}
		r, ctx := setupTestEnvironment(t, []client.Object{shared})

		if err := r.cleanupLegacyClusterRoleBindings(ctx, instance); err != nil {
			t.Fatalf("cleanupLegacyClusterRoleBindings() error = %v", err)
		}

		got := &k8srbac.ClusterRoleBinding{}
		if err := r.Client.Get(ctx, client.ObjectKey{Name: shared.Name}, got); err != nil {
			t.Fatalf("expected shared binding to be preserved, got err=%v", err)
		}
		if len(got.Subjects) != 1 || got.Subjects[0] != otherSubject {
			t.Errorf("expected only %+v to remain, got %+v", otherSubject, got.Subjects)
		}
	})
}

func TestCleanupLegacyClusterRoleBindingsReturnsSharedBindingFailure(t *testing.T) {
	instance := &api.Authorino{
		ObjectMeta: metav1.ObjectMeta{Name: "gateway", Namespace: "team-a"},
	}
	shared := &k8srbac.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: AuthorinoManagerClusterRoleBindingName},
		RoleRef:    k8srbac.RoleRef{APIGroup: k8srbac.GroupName, Kind: "ClusterRole", Name: AuthorinoManagerClusterRoleName},
		Subjects:   []k8srbac.Subject{clusterRoleBindingSubject("team-a", "gateway")},
	}
	s := scheme.Scheme
	if err := api.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	cl := fake.NewClientBuilder().WithScheme(s).WithObjects(shared).
		WithInterceptorFuncs(interceptor.Funcs{
			Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
				return apierrors.NewConflict(k8srbac.Resource("clusterrolebindings"), obj.GetName(), nil)
			},
		}).Build()
	r := &AuthorinoReconciler{Client: cl, Scheme: s}
	ctx := log.IntoContext(context.Background(), zap.New())

	if err := r.cleanupLegacyClusterRoleBindings(ctx, instance); err == nil {
		t.Fatal("expected a failure to remove the instance from the shared binding to be returned")
	}
}

func TestReconcileManagerClusterRoleBindingNamespaced(t *testing.T) {
	managerRole := &k8srbac.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: AuthorinoManagerClusterRoleName}}

	t.Run("deletes the instance's cluster-wide binding", func(t *testing.T) {
		instance := &api.Authorino{ObjectMeta: metav1.ObjectMeta{Name: "gateway", Namespace: "team-a"}}
		sa := authorinoResources.GetAuthorinoServiceAccount(instance.Namespace, instance.Name, nil)
		binding := authorinoResources.GetAuthorinoClusterRoleBinding(instance.Namespace, instance.Name, AuthorinoManagerClusterRoleBindingName, AuthorinoManagerClusterRoleName, sa, nil)
		r, ctx := setupTestEnvironment(t, []client.Object{managerRole, instance, binding})

		if err := r.reconcileManagerClusterRoleBinding(ctx, instance); err != nil {
			t.Fatalf("reconcileManagerClusterRoleBinding() error = %v", err)
		}
		err := r.Client.Get(ctx, client.ObjectKeyFromObject(binding), &k8srbac.ClusterRoleBinding{})
		if !apierrors.IsNotFound(err) {
			t.Fatalf("expected binding %q to be deleted, got err=%v", binding.Name, err)
		}
	})

	t.Run("keeps a colliding binding of another instance", func(t *testing.T) {
		// A legacy CR "team-a.gateway" in namespace "team" produced
		// "team-a.gateway-authorino", the canonical name for "team-a"/"gateway".
		instance := &api.Authorino{ObjectMeta: metav1.ObjectMeta{Name: "gateway", Namespace: "team-a"}}
		foreign := clusterRoleBindingSubject("team", "team-a.gateway")
		binding := &k8srbac.ClusterRoleBinding{
			ObjectMeta: metav1.ObjectMeta{Name: "team-a.gateway-" + AuthorinoManagerClusterRoleBindingName},
			RoleRef:    k8srbac.RoleRef{APIGroup: k8srbac.GroupName, Kind: "ClusterRole", Name: AuthorinoManagerClusterRoleName},
			Subjects:   []k8srbac.Subject{foreign},
		}
		r, ctx := setupTestEnvironment(t, []client.Object{managerRole, instance, binding})

		if err := r.reconcileManagerClusterRoleBinding(ctx, instance); err != nil {
			t.Fatalf("reconcileManagerClusterRoleBinding() error = %v", err)
		}
		if err := r.Client.Get(ctx, client.ObjectKeyFromObject(binding), &k8srbac.ClusterRoleBinding{}); err != nil {
			t.Fatalf("expected colliding binding %q to be kept, got err=%v", binding.Name, err)
		}
	})

	t.Run("returns a failure to delete the binding", func(t *testing.T) {
		instance := &api.Authorino{ObjectMeta: metav1.ObjectMeta{Name: "gateway", Namespace: "team-a"}}
		sa := authorinoResources.GetAuthorinoServiceAccount(instance.Namespace, instance.Name, nil)
		binding := authorinoResources.GetAuthorinoClusterRoleBinding(instance.Namespace, instance.Name, AuthorinoManagerClusterRoleBindingName, AuthorinoManagerClusterRoleName, sa, nil)
		s := scheme.Scheme
		if err := api.AddToScheme(s); err != nil {
			t.Fatal(err)
		}
		cl := fake.NewClientBuilder().WithScheme(s).WithObjects(managerRole, instance, binding).
			WithInterceptorFuncs(interceptor.Funcs{
				Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
					return apierrors.NewInternalError(errors.New("boom"))
				},
			}).Build()
		r := &AuthorinoReconciler{Client: cl, Scheme: s}
		ctx := log.IntoContext(context.Background(), zap.New())

		if err := r.reconcileManagerClusterRoleBinding(ctx, instance); err == nil {
			t.Fatal("expected the delete failure to be returned")
		}
	})
}
