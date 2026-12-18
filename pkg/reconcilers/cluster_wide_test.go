package reconcilers

import (
	"context"
	"testing"

	k8srbac "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"

	api "github.com/kuadrant/authorino-operator/api/v1beta1"
	authorinoResources "github.com/kuadrant/authorino-operator/pkg/resources"
)

func TestClusterWidePolicyAllows(t *testing.T) {
	tests := []struct {
		name              string
		operatorNamespace string
		allowed           []string
		namespace         string
		want              bool
	}{
		{name: "operator namespace", operatorNamespace: "kuadrant-system", namespace: "kuadrant-system", want: true},
		{name: "other namespace denied by default", operatorNamespace: "kuadrant-system", namespace: "tenant", want: false},
		{name: "allow-listed namespace", operatorNamespace: "kuadrant-system", allowed: []string{"authorino"}, namespace: "authorino", want: true},
		{name: "entries are trimmed", operatorNamespace: "kuadrant-system", allowed: []string{" authorino ", ""}, namespace: "authorino", want: true},
		{name: "wildcard allows any namespace", operatorNamespace: "kuadrant-system", allowed: []string{"*"}, namespace: "tenant", want: true},
		{name: "unknown operator namespace denies", operatorNamespace: "", namespace: "kuadrant-system", want: false},
		{name: "empty namespace never matches an unknown operator namespace", operatorNamespace: "", namespace: "", want: false},
		{name: "env-style empty list", operatorNamespace: "kuadrant-system", allowed: []string{""}, namespace: "tenant", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := NewClusterWidePolicy(tt.operatorNamespace, tt.allowed)
			if got := p.Allows(tt.namespace); got != tt.want {
				t.Errorf("Allows(%q) = %v, want %v (policy %q)", tt.namespace, got, tt.want, p.String())
			}
		})
	}
}

func TestClusterWidePolicyZeroValueDeniesAll(t *testing.T) {
	var p ClusterWidePolicy
	if p.Allows("kuadrant-system") {
		t.Error("zero-value policy must not allow any namespace")
	}
}

func TestClusterWidePolicyFromEnvIsOptIn(t *testing.T) {
	for name, value := range map[string]string{"unset": "", "blank": "  "} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(EnvOperatorNamespace, "op-ns")
			t.Setenv(EnvClusterWideNamespaces, value)

			p, _ := ClusterWidePolicyFromEnv()
			if !p.Allows("tenant") {
				t.Errorf("without %s every namespace must be allowed (policy %q)", EnvClusterWideNamespaces, p.String())
			}
		})
	}
}

func TestClusterWidePolicyFromEnv(t *testing.T) {
	t.Setenv(EnvOperatorNamespace, "op-ns")
	t.Setenv(EnvClusterWideNamespaces, "a, b")

	p, operatorNamespace := ClusterWidePolicyFromEnv()
	if operatorNamespace != "op-ns" {
		t.Errorf("operator namespace = %q, want %q", operatorNamespace, "op-ns")
	}
	for ns, want := range map[string]bool{"op-ns": true, "a": true, "b": true, "c": false} {
		if got := p.Allows(ns); got != want {
			t.Errorf("Allows(%q) = %v, want %v", ns, got, want)
		}
	}
}

func TestRejectClusterWideRevokesBindingAndSetsStatus(t *testing.T) {
	s := scheme.Scheme
	if err := api.AddToScheme(s); err != nil {
		t.Fatal(err)
	}

	instance := &api.Authorino{
		TypeMeta:   metav1.TypeMeta{APIVersion: api.GroupVersion.String(), Kind: "Authorino"},
		ObjectMeta: metav1.ObjectMeta{Name: "tenant-authorino", Namespace: "tenant"},
		Spec:       api.AuthorinoSpec{ClusterWide: true},
	}
	sa := authorinoResources.GetAuthorinoServiceAccount(instance.Namespace, instance.Name, instance.Labels)
	ownSubject := authorinoResources.GetSubjectForRoleBinding(sa)
	otherSA := authorinoResources.GetAuthorinoServiceAccount("other", instance.Name, nil)
	otherSubject := authorinoResources.GetSubjectForRoleBinding(otherSA)
	managerRoleRef := k8srbac.RoleRef{APIGroup: k8srbac.GroupName, Kind: "ClusterRole", Name: AuthorinoManagerClusterRoleName}

	// Bindings granted before the restriction existed, in each layout used by
	// past operator versions.
	staleBinding := authorinoResources.GetAuthorinoClusterRoleBinding(instance.Namespace, instance.Name, AuthorinoManagerClusterRoleBindingName, AuthorinoManagerClusterRoleName, sa, instance.Labels)
	legacyBinding := &k8srbac.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: instance.Name + "-" + AuthorinoManagerClusterRoleBindingName},
		RoleRef:    managerRoleRef,
		Subjects:   []k8srbac.Subject{ownSubject},
	}
	legacyK8sAuthBinding := &k8srbac.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: instance.Name + "-" + AuthorinoK8sAuthClusterRoleBindingName},
		RoleRef:    k8srbac.RoleRef{APIGroup: k8srbac.GroupName, Kind: "ClusterRole", Name: AuthorinoK8sAuthClusterRoleName},
		Subjects:   []k8srbac.Subject{ownSubject},
	}
	sharedBinding := &k8srbac.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: AuthorinoManagerClusterRoleBindingName},
		RoleRef:    managerRoleRef,
		Subjects:   []k8srbac.Subject{ownSubject, otherSubject},
	}

	c := fake.NewClientBuilder().
		WithScheme(s).
		WithObjects(instance, staleBinding, legacyBinding, legacyK8sAuthBinding, sharedBinding).
		WithStatusSubresource(&api.Authorino{}).
		Build()
	r := &AuthorinoReconciler{Client: c, Scheme: s, ClusterWide: NewClusterWidePolicy("kuadrant-system", nil)}

	ctx := log.IntoContext(context.Background(), zap.New())
	if err := r.RejectClusterWide(ctx, instance); err != nil {
		t.Fatalf("RejectClusterWide() error = %v", err)
	}

	for _, b := range []*k8srbac.ClusterRoleBinding{staleBinding, legacyBinding, legacyK8sAuthBinding} {
		err := c.Get(ctx, client.ObjectKeyFromObject(b), &k8srbac.ClusterRoleBinding{})
		if !apierrors.IsNotFound(err) {
			t.Errorf("expected ClusterRoleBinding %s to be deleted, got err = %v", b.Name, err)
		}
	}

	gotShared := &k8srbac.ClusterRoleBinding{}
	if err := c.Get(ctx, client.ObjectKeyFromObject(sharedBinding), gotShared); err != nil {
		t.Fatalf("shared ClusterRoleBinding must be kept: %v", err)
	}
	if len(gotShared.Subjects) != 1 || gotShared.Subjects[0] != otherSubject {
		t.Errorf("shared ClusterRoleBinding subjects = %+v, want only %+v", gotShared.Subjects, otherSubject)
	}

	got := &api.Authorino{}
	if err := c.Get(ctx, client.ObjectKeyFromObject(instance), got); err != nil {
		t.Fatal(err)
	}
	if len(got.Status.Conditions) != 1 {
		t.Fatalf("expected 1 condition, got %+v", got.Status.Conditions)
	}
	cond := got.Status.Conditions[0]
	if cond.Type != api.ConditionReady || cond.Status != "False" || cond.Reason != statusClusterWideNotPermitted {
		t.Errorf("unexpected condition %+v", cond)
	}

	// Rejecting again when no binding exists is not an error.
	if err := r.RejectClusterWide(ctx, got); err != nil {
		t.Errorf("second RejectClusterWide() error = %v", err)
	}
}

func TestRejectClusterWideKeepsBindingsOfOtherInstances(t *testing.T) {
	s := scheme.Scheme
	if err := api.AddToScheme(s); err != nil {
		t.Fatal(err)
	}

	instance := &api.Authorino{
		TypeMeta:   metav1.TypeMeta{APIVersion: api.GroupVersion.String(), Kind: "Authorino"},
		ObjectMeta: metav1.ObjectMeta{Name: "authorino", Namespace: "tenant"},
		Spec:       api.AuthorinoSpec{ClusterWide: true},
	}
	otherSubject := authorinoResources.GetSubjectForRoleBinding(authorinoResources.GetAuthorinoServiceAccount("kuadrant-system", instance.Name, nil))

	// A legacy binding with this instance's name, but owned by the same-named
	// instance in another namespace.
	otherLegacy := &k8srbac.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: instance.Name + "-" + AuthorinoManagerClusterRoleBindingName},
		RoleRef:    k8srbac.RoleRef{APIGroup: k8srbac.GroupName, Kind: "ClusterRole", Name: AuthorinoManagerClusterRoleName},
		Subjects:   []k8srbac.Subject{otherSubject},
	}
	// An unrelated binding that happens to be named "authorino".
	unrelatedShared := &k8srbac.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: AuthorinoManagerClusterRoleBindingName},
		RoleRef:    k8srbac.RoleRef{APIGroup: k8srbac.GroupName, Kind: "ClusterRole", Name: "something-else"},
		Subjects:   []k8srbac.Subject{authorinoResources.GetSubjectForRoleBinding(authorinoResources.GetAuthorinoServiceAccount(instance.Namespace, instance.Name, nil))},
	}

	// A legacy binding of CR "tenant.authorino" in namespace "team", whose name
	// equals this instance's namespace-qualified binding name.
	collidingLegacy := &k8srbac.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: instance.Namespace + "." + instance.Name + "-" + AuthorinoManagerClusterRoleBindingName},
		RoleRef:    k8srbac.RoleRef{APIGroup: k8srbac.GroupName, Kind: "ClusterRole", Name: AuthorinoManagerClusterRoleName},
		Subjects:   []k8srbac.Subject{authorinoResources.GetSubjectForRoleBinding(authorinoResources.GetAuthorinoServiceAccount("team", instance.Namespace+"."+instance.Name, nil))},
	}

	c := fake.NewClientBuilder().
		WithScheme(s).
		WithObjects(instance, otherLegacy, unrelatedShared, collidingLegacy).
		WithStatusSubresource(&api.Authorino{}).
		Build()
	r := &AuthorinoReconciler{Client: c, Scheme: s}

	ctx := log.IntoContext(context.Background(), zap.New())
	if err := r.RejectClusterWide(ctx, instance); err != nil {
		t.Fatalf("RejectClusterWide() error = %v", err)
	}

	if err := c.Get(ctx, client.ObjectKeyFromObject(otherLegacy), &k8srbac.ClusterRoleBinding{}); err != nil {
		t.Errorf("legacy binding of another instance must be kept: %v", err)
	}
	if err := c.Get(ctx, client.ObjectKeyFromObject(collidingLegacy), &k8srbac.ClusterRoleBinding{}); err != nil {
		t.Errorf("legacy binding colliding with the namespace-qualified name must be kept: %v", err)
	}
	got := &k8srbac.ClusterRoleBinding{}
	if err := c.Get(ctx, client.ObjectKeyFromObject(unrelatedShared), got); err != nil {
		t.Fatalf("unrelated binding must be kept: %v", err)
	}
	if len(got.Subjects) != 1 {
		t.Errorf("unrelated binding subjects changed: %+v", got.Subjects)
	}
}

func TestRevokeClusterScopedPermissions(t *testing.T) {
	s := scheme.Scheme
	if err := api.AddToScheme(s); err != nil {
		t.Fatal(err)
	}

	instance := &api.Authorino{
		ObjectMeta: metav1.ObjectMeta{Name: "authorino", Namespace: "tenant"},
		Spec:       api.AuthorinoSpec{ClusterWide: true},
	}
	sa := authorinoResources.GetAuthorinoServiceAccount(instance.Namespace, instance.Name, nil)
	ownSubject := authorinoResources.GetSubjectForRoleBinding(sa)
	otherSubject := authorinoResources.GetSubjectForRoleBinding(authorinoResources.GetAuthorinoServiceAccount("other", instance.Name, nil))
	managerRoleRef := k8srbac.RoleRef{APIGroup: k8srbac.GroupName, Kind: "ClusterRole", Name: AuthorinoManagerClusterRoleName}

	managerBinding := authorinoResources.GetAuthorinoClusterRoleBinding(instance.Namespace, instance.Name, AuthorinoManagerClusterRoleBindingName, AuthorinoManagerClusterRoleName, sa, nil)
	k8sAuthBinding := authorinoResources.GetAuthorinoClusterRoleBinding(instance.Namespace, instance.Name, AuthorinoK8sAuthClusterRoleBindingName, AuthorinoK8sAuthClusterRoleName, sa, nil)
	legacyBinding := &k8srbac.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: instance.Name + "-" + AuthorinoManagerClusterRoleBindingName},
		RoleRef:    managerRoleRef,
		Subjects:   []k8srbac.Subject{ownSubject},
	}
	sharedBinding := &k8srbac.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: AuthorinoManagerClusterRoleBindingName},
		RoleRef:    managerRoleRef,
		Subjects:   []k8srbac.Subject{ownSubject, otherSubject},
	}

	c := fake.NewClientBuilder().
		WithScheme(s).
		WithObjects(managerBinding, k8sAuthBinding, legacyBinding, sharedBinding).
		Build()
	r := &AuthorinoReconciler{Client: c, Scheme: s}
	ctx := log.IntoContext(context.Background(), zap.New())

	if err := r.RevokeClusterScopedPermissions(ctx, instance); err != nil {
		t.Fatalf("RevokeClusterScopedPermissions() error = %v", err)
	}

	for _, b := range []*k8srbac.ClusterRoleBinding{managerBinding, k8sAuthBinding, legacyBinding} {
		err := c.Get(ctx, client.ObjectKeyFromObject(b), &k8srbac.ClusterRoleBinding{})
		if !apierrors.IsNotFound(err) {
			t.Errorf("expected ClusterRoleBinding %s to be deleted, got err = %v", b.Name, err)
		}
	}
	gotShared := &k8srbac.ClusterRoleBinding{}
	if err := c.Get(ctx, client.ObjectKeyFromObject(sharedBinding), gotShared); err != nil {
		t.Fatalf("shared ClusterRoleBinding must be kept: %v", err)
	}
	if len(gotShared.Subjects) != 1 || gotShared.Subjects[0] != otherSubject {
		t.Errorf("shared ClusterRoleBinding subjects = %+v, want only %+v", gotShared.Subjects, otherSubject)
	}
}
