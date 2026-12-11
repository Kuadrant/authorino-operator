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
	// A binding granted before the restriction existed.
	staleBinding := authorinoResources.GetAuthorinoClusterRoleBinding(instance.Namespace, instance.Name, AuthorinoManagerClusterRoleBindingName, AuthorinoManagerClusterRoleName, sa, instance.Labels)

	c := fake.NewClientBuilder().
		WithScheme(s).
		WithObjects(instance, staleBinding).
		WithStatusSubresource(&api.Authorino{}).
		Build()
	r := &AuthorinoReconciler{Client: c, Scheme: s, ClusterWide: NewClusterWidePolicy("kuadrant-system", nil)}

	ctx := log.IntoContext(context.Background(), zap.New())
	if err := r.RejectClusterWide(ctx, instance); err != nil {
		t.Fatalf("RejectClusterWide() error = %v", err)
	}

	err := c.Get(ctx, client.ObjectKeyFromObject(staleBinding), &k8srbac.ClusterRoleBinding{})
	if !apierrors.IsNotFound(err) {
		t.Errorf("expected cluster-wide binding to be deleted, got err = %v", err)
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
