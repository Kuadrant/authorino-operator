package reconcilers

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/go-logr/logr"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"

	api "github.com/kuadrant/authorino-operator/api/v1beta1"
	authorinoResources "github.com/kuadrant/authorino-operator/pkg/resources"
)

const (
	// EnvOperatorNamespace overrides the namespace the operator considers its own.
	// When unset, the namespace of the operator's ServiceAccount is used.
	EnvOperatorNamespace = "OPERATOR_NAMESPACE"

	// EnvClusterWideNamespaces is a comma-separated list of additional namespaces
	// whose Authorino CRs may set spec.clusterWide: true. The value "*" allows any
	// namespace, which restores the behaviour prior to this restriction.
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

// ClusterWidePolicyFromEnv builds the policy from the operator namespace
// (EnvOperatorNamespace, falling back to the mounted ServiceAccount namespace)
// and EnvClusterWideNamespaces.
func ClusterWidePolicyFromEnv() (ClusterWidePolicy, string) {
	operatorNamespace := strings.TrimSpace(os.Getenv(EnvOperatorNamespace))
	if operatorNamespace == "" {
		if b, err := os.ReadFile(serviceAccountNamespaceFile); err == nil {
			operatorNamespace = strings.TrimSpace(string(b))
		}
	}
	return NewClusterWidePolicy(operatorNamespace, strings.Split(os.Getenv(EnvClusterWideNamespaces), ",")), operatorNamespace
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

	sa := authorinoResources.GetAuthorinoServiceAccount(authorino.Namespace, authorino.Name, authorino.Labels)
	binding := authorinoResources.GetAuthorinoClusterRoleBinding(authorino.Namespace, authorino.Name, AuthorinoManagerClusterRoleBindingName, AuthorinoManagerClusterRoleName, sa, authorino.Labels)
	if err := r.Client.Delete(ctx, binding); err != nil && !k8serrors.IsNotFound(err) {
		return fmt.Errorf("failed to revoke cluster-wide permissions of %s/%s: %w", authorino.Namespace, authorino.Name, err)
	}

	message := fmt.Sprintf("spec.clusterWide is not permitted in namespace %q; set spec.clusterWide to false, or ask a cluster administrator to add the namespace to %s on the operator", authorino.Namespace, EnvClusterWideNamespaces)
	logger.Info("rejected cluster-wide authorino instance", "namespace", authorino.Namespace, "name", authorino.Name)

	return r.updateStatusConditions(authorino, statusNotReady(statusClusterWideNotPermitted, message))
}
