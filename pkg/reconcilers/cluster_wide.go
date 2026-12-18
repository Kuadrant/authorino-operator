package reconcilers

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/go-logr/logr"
	k8srbac "k8s.io/api/rbac/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	api "github.com/kuadrant/authorino-operator/api/v1beta1"
	authorinoResources "github.com/kuadrant/authorino-operator/pkg/resources"
)

const (
	// EnvOperatorNamespace overrides the namespace the operator considers its own.
	// When unset, the namespace of the operator's ServiceAccount is used.
	EnvOperatorNamespace = "OPERATOR_NAMESPACE"

	// EnvClusterWideNamespaces turns on the restriction of cluster-wide instances.
	// It is a comma-separated list of namespaces, in addition to the operator's
	// own, whose Authorino CRs may set spec.clusterWide: true. When unset or empty,
	// or set to "*", every namespace is allowed.
	EnvClusterWideNamespaces = "CLUSTER_WIDE_NAMESPACES"

	serviceAccountNamespaceFile = "/var/run/secrets/kubernetes.io/serviceaccount/namespace"

	statusClusterWideNotPermitted = "ClusterWideNotPermitted"
)

// ClusterWidePolicy decides which namespaces may host cluster-wide Authorino
// instances.
//
// A cluster-wide instance gets its ServiceAccount bound to the
// authorino-manager-role ClusterRole, which grants read access to Secrets in
// every namespace. Without a restriction, anyone allowed to create Authorino
// CRs in a single namespace could obtain that access. By default only the
// operator's own namespace is trusted; administrators can extend the list.
//
// The zero value allows no namespace.
type ClusterWidePolicy struct {
	allowAll   bool
	namespaces map[string]struct{}
}

// NewClusterWidePolicy returns a policy that allows the operator namespace
// plus every namespace in allowed. An entry of "*" allows any namespace.
// Empty entries are ignored.
func NewClusterWidePolicy(operatorNamespace string, allowed []string) ClusterWidePolicy {
	p := ClusterWidePolicy{namespaces: map[string]struct{}{}}
	for _, ns := range append([]string{operatorNamespace}, allowed...) {
		ns = strings.TrimSpace(ns)
		switch ns {
		case "":
			continue
		case "*":
			p.allowAll = true
		default:
			p.namespaces[ns] = struct{}{}
		}
	}
	return p
}

// ClusterWidePolicyFromEnv builds the policy from EnvClusterWideNamespaces and
// the operator namespace (EnvOperatorNamespace, falling back to the mounted
// ServiceAccount namespace). The restriction is opt-in: when
// EnvClusterWideNamespaces is unset or empty, every namespace is allowed.
func ClusterWidePolicyFromEnv() (ClusterWidePolicy, string) {
	operatorNamespace := strings.TrimSpace(os.Getenv(EnvOperatorNamespace))
	if operatorNamespace == "" {
		if b, err := os.ReadFile(serviceAccountNamespaceFile); err == nil {
			operatorNamespace = strings.TrimSpace(string(b))
		}
	}
	allowed := strings.TrimSpace(os.Getenv(EnvClusterWideNamespaces))
	if allowed == "" {
		return NewClusterWidePolicy(operatorNamespace, []string{"*"}), operatorNamespace
	}
	return NewClusterWidePolicy(operatorNamespace, strings.Split(allowed, ",")), operatorNamespace
}

// Allows reports whether an Authorino CR in namespace may be cluster-wide.
func (p ClusterWidePolicy) Allows(namespace string) bool {
	if p.allowAll {
		return true
	}
	_, ok := p.namespaces[namespace]
	return ok
}

// String describes the policy for logging.
func (p ClusterWidePolicy) String() string {
	if p.allowAll {
		return "*"
	}
	ns := make([]string, 0, len(p.namespaces))
	for n := range p.namespaces {
		ns = append(ns, n)
	}
	sort.Strings(ns)
	return strings.Join(ns, ",")
}

// RejectClusterWide handles an Authorino CR that requests spec.clusterWide: true
// from a namespace the policy does not allow. It revokes any cluster-scoped
// manager binding previously granted to the instance (e.g. before upgrading to
// an operator version with this restriction) and reports the rejection in the
// Ready condition. Nothing else is reconciled until the CR is fixed or the
// namespace is allowed.
func (r *AuthorinoReconciler) RejectClusterWide(ctx context.Context, authorino *api.Authorino) error {
	logger, err := logr.FromContext(ctx)
	if err != nil {
		return err
	}

	if err := r.revokeManagerClusterRoleBindings(ctx, authorino); err != nil {
		return fmt.Errorf("failed to revoke cluster-wide permissions of %s/%s: %w", authorino.Namespace, authorino.Name, err)
	}

	message := fmt.Sprintf("spec.clusterWide is not permitted in namespace %q; set spec.clusterWide to false, or ask a cluster administrator to add the namespace to %s on the operator", authorino.Namespace, EnvClusterWideNamespaces)
	logger.Info("rejected cluster-wide authorino instance", "namespace", authorino.Namespace, "name", authorino.Name)

	return r.updateStatusConditions(authorino, statusNotReady(statusClusterWideNotPermitted, message))
}

// RevokeClusterScopedPermissions removes every cluster-scoped grant to the
// instance's ServiceAccount: the namespace-qualified manager and k8s-auth
// bindings, and the legacy layouts handled by revokeManagerClusterRoleBindings.
// It is called when the CR is deleted. A failure is returned so the finalizer
// is kept and the cleanup retried: a grant left behind still names the
// ServiceAccount, which anyone able to create ServiceAccounts in the namespace
// could recreate.
func (r *AuthorinoReconciler) RevokeClusterScopedPermissions(ctx context.Context, authorino *api.Authorino) error {
	if err := r.revokeManagerClusterRoleBindings(ctx, authorino); err != nil {
		return err
	}

	sa := authorinoResources.GetAuthorinoServiceAccount(authorino.Namespace, authorino.Name, authorino.Labels)
	k8sAuthBinding := authorinoResources.GetAuthorinoClusterRoleBinding(authorino.Namespace, authorino.Name, AuthorinoK8sAuthClusterRoleBindingName, AuthorinoK8sAuthClusterRoleName, sa, authorino.Labels)
	return r.deleteOwnedClusterRoleBinding(ctx, k8sAuthBinding.Name, ownSubject(authorino))
}

// revokeManagerClusterRoleBindings removes every cluster-scoped grant of the
// authorino-manager-role ClusterRole to the instance's ServiceAccount, across
// the binding layouts used by past operator versions:
//
//   - <namespace>.<crName>-authorino, the current per-instance binding;
//   - <crName>-authorino (and <crName>-authorino-k8s-auth), the per-instance
//     bindings before names were namespace-qualified;
//   - authorino, the binding shared by all cluster-wide instances in early
//     versions, from which only this instance's subject is removed.
//
// Per-instance bindings are only deleted if they reference this instance's
// ServiceAccount: a legacy name can equal a namespace-qualified one, so a
// binding found under this instance's name may belong to another instance.
func (r *AuthorinoReconciler) revokeManagerClusterRoleBindings(ctx context.Context, authorino *api.Authorino) error {
	sa := authorinoResources.GetAuthorinoServiceAccount(authorino.Namespace, authorino.Name, authorino.Labels)
	subject := ownSubject(authorino)

	binding := authorinoResources.GetAuthorinoClusterRoleBinding(authorino.Namespace, authorino.Name, AuthorinoManagerClusterRoleBindingName, AuthorinoManagerClusterRoleName, sa, authorino.Labels)
	if err := r.deleteOwnedClusterRoleBinding(ctx, binding.Name, subject); err != nil {
		return err
	}

	// Unlike ReconcileAuthorinoPermissions, return failures so the
	// reconciliation is retried.
	for _, suffix := range []string{AuthorinoManagerClusterRoleBindingName, AuthorinoK8sAuthClusterRoleBindingName} {
		if err := r.deleteOwnedLegacyClusterRoleBinding(ctx, authorino, suffix); err != nil {
			return err
		}
	}

	return r.removeFromSharedManagerClusterRoleBinding(ctx, subject)
}

// removeFromSharedManagerClusterRoleBinding removes subject from the shared
// "authorino" ClusterRoleBinding created by early operator versions, if that
// binding exists, grants authorino-manager-role and lists the subject. Other
// subjects are kept. The update carries the resourceVersion that was read, so
// a concurrent change makes it fail and the reconciliation is retried.
func (r *AuthorinoReconciler) removeFromSharedManagerClusterRoleBinding(ctx context.Context, subject k8srbac.Subject) error {
	shared := &k8srbac.ClusterRoleBinding{}
	if err := r.Client.Get(ctx, client.ObjectKey{Name: AuthorinoManagerClusterRoleBindingName}, shared); err != nil {
		if k8serrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("failed to get ClusterRoleBinding %s: %w", AuthorinoManagerClusterRoleBindingName, err)
	}

	if shared.RoleRef.Kind != "ClusterRole" || shared.RoleRef.Name != AuthorinoManagerClusterRoleName {
		return nil
	}

	subjects := make([]k8srbac.Subject, 0, len(shared.Subjects))
	for _, s := range shared.Subjects {
		if s.Kind == subject.Kind && s.Name == subject.Name && s.Namespace == subject.Namespace {
			continue
		}
		subjects = append(subjects, s)
	}
	if len(subjects) == len(shared.Subjects) {
		return nil
	}

	shared.Subjects = subjects
	if err := r.Client.Update(ctx, shared); err != nil {
		return fmt.Errorf("failed to remove %s/%s from ClusterRoleBinding %s: %w", subject.Namespace, subject.Name, AuthorinoManagerClusterRoleBindingName, err)
	}
	return nil
}
