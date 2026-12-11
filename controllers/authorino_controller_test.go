package controllers

import (
	"context"
	"fmt"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	k8sapps "k8s.io/api/apps/v1"
	k8score "k8s.io/api/core/v1"
	k8srbac "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/uuid"
	"k8s.io/utils/env"
	"k8s.io/utils/pointer"
	controllerruntime "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	api "github.com/kuadrant/authorino-operator/api/v1beta1"
	"github.com/kuadrant/authorino-operator/pkg/reconcilers"
	authorinoResources "github.com/kuadrant/authorino-operator/pkg/resources"
)

const (
	testAuthorinoNamespace = "default"
	testAuthorinoReplicas  = 1

	testTimeout  = time.Minute * 1
	testInterval = time.Second * 5
)

var _ = Describe("Authorino controller", func() {

	SetDefaultEventuallyTimeout(testTimeout)
	SetDefaultEventuallyPollingInterval(testInterval)

	Context("Creating an new instance of authorino", func() {
		var authorinoInstance *api.Authorino

		BeforeEach(func(ctx context.Context) {

			createOrUpdateCfgMap := func(ctx context.Context) error {
				_, err := controllerruntime.CreateOrUpdate(ctx, k8sClient, newExtServerConfigMap(), func() error {
					return nil // noop as we pass entire object
				})

				return err
			}

			Expect(createOrUpdateCfgMap(ctx)).To(Succeed())

			authorinoInstance = newFullAuthorinoInstance()
			Expect(k8sClient.Create(ctx, authorinoInstance)).To(Succeed())
		})

		It("Should create authorino required services", func(ctx context.Context) {
			desiredServices := []*k8score.Service{
				authorinoResources.NewOIDCService(authorinoInstance.Name, authorinoInstance.Namespace, reconcilers.DefaultOIDCServicePort, authorinoInstance.Labels),
				authorinoResources.NewAuthService(authorinoInstance.Name, authorinoInstance.Namespace, reconcilers.DefaultAuthGRPCServicePort, reconcilers.DefaultAuthHTTPServicePort, authorinoInstance.Labels),
			}

			for _, service := range desiredServices {
				nsdName := namespacedName(service.GetNamespace(), service.GetName())
				clusterService := &k8score.Service{}
				Eventually(func(ctx context.Context) error {
					return k8sClient.Get(ctx, nsdName, clusterService)
				}).WithContext(ctx).Should(Succeed())

				Expect(clusterService.Labels).ShouldNot(HaveKeyWithValue("control-plane", "controller-manager"))
				Expect(clusterService.Labels).ShouldNot(HaveKeyWithValue("authorino-resource", authorinoInstance.Name))
				Expect(clusterService.Labels).Should(HaveKeyWithValue("thisLabel", "willPropagate"))

				Expect(clusterService.Spec.Selector).Should(HaveKeyWithValue("control-plane", "controller-manager"))
				Expect(clusterService.Spec.Selector).Should(HaveKeyWithValue("authorino-resource", authorinoInstance.Name))

				// Check owner reference
				Expect(clusterService.GetOwnerReferences()).To(HaveLen(1))
				ownerRef := clusterService.GetOwnerReferences()[0]
				Expect(ownerRef.APIVersion).To(Equal(api.GroupVersion.String()))
				Expect(ownerRef.Kind).To(Equal("Authorino"))
				Expect(ownerRef.Name).To(Equal(authorinoInstance.Name))
				Expect(ownerRef.UID).To(Equal(authorinoInstance.UID))
				Expect(ownerRef.Controller).ToNot(BeNil())
				Expect(*ownerRef.Controller).To(BeTrue())
			}

			metricsService := authorinoResources.NewMetricsService(authorinoInstance.Name, authorinoInstance.Namespace, reconcilers.DefaultMetricsServicePort, authorinoInstance.Labels)
			clusterService := &k8score.Service{}
			nsdName := namespacedName(metricsService.GetNamespace(), metricsService.GetName())
			Eventually(func(ctx context.Context) error {
				return k8sClient.Get(ctx, nsdName, clusterService)
			}).WithContext(ctx).Should(Succeed())

			Expect(clusterService.Labels).Should(HaveKeyWithValue("control-plane", "controller-manager"))
			Expect(clusterService.Labels).Should(HaveKeyWithValue("authorino-resource", authorinoInstance.Name))
			Expect(clusterService.Labels).Should(HaveKeyWithValue("app.kubernetes.io/component", "metrics"))
			Expect(clusterService.Labels).Should(HaveKeyWithValue("thisLabel", "willPropagate"))
			Expect(clusterService.Spec.Selector).Should(HaveKeyWithValue("control-plane", "controller-manager"))
			Expect(clusterService.Spec.Selector).Should(HaveKeyWithValue("authorino-resource", authorinoInstance.Name))

			// Check owner reference
			Expect(clusterService.GetOwnerReferences()).To(HaveLen(1))
			ownerRef := clusterService.GetOwnerReferences()[0]
			Expect(ownerRef.APIVersion).To(Equal(api.GroupVersion.String()))
			Expect(ownerRef.Kind).To(Equal("Authorino"))
			Expect(ownerRef.Name).To(Equal(authorinoInstance.Name))
			Expect(ownerRef.UID).To(Equal(authorinoInstance.UID))
			Expect(ownerRef.Controller).ToNot(BeNil())
			Expect(*ownerRef.Controller).To(BeTrue())
		})

		It("Should create authorino permission", func(ctx context.Context) {
			// Authorino ClusterRoleBinding
			var binding client.Object
			var bindingNsdName types.NamespacedName
			if authorinoInstance.Spec.ClusterWide {
				binding = &k8srbac.ClusterRoleBinding{}
				bindingNsdName = types.NamespacedName{Name: authorinoInstance.Namespace + "." + authorinoInstance.Name + "-" + reconcilers.AuthorinoManagerClusterRoleBindingName}
			} else {
				binding = &k8srbac.RoleBinding{}
				bindingNsdName = namespacedName(testAuthorinoNamespace, authorinoInstance.Name+"-authorino")
			}

			Eventually(func() error {
				return k8sClient.Get(ctx, bindingNsdName, binding)
			}).WithContext(ctx).Should(Succeed())

			// Authorino Auth ClusterRoleBinding
			k8sAuthBinding := &k8srbac.ClusterRoleBinding{}
			k8sAuthBindingNsdName := types.NamespacedName{Name: authorinoInstance.Namespace + "." + authorinoInstance.Name + "-" + reconcilers.AuthorinoK8sAuthClusterRoleBindingName}

			Eventually(func(ctx context.Context) error {
				return k8sClient.Get(ctx, k8sAuthBindingNsdName, k8sAuthBinding)
			}).WithContext(ctx).Should(Succeed())

			// Authorino leaderElection ClusterRoleBinding
			leaderElectionRole := &k8srbac.Role{}
			leaderElectionNsdName := namespacedName(testAuthorinoNamespace, reconcilers.AuthorinoLeaderElectionRoleName)
			Eventually(func(ctx context.Context) error {
				return k8sClient.Get(ctx, leaderElectionNsdName, leaderElectionRole)
			}).WithContext(ctx).Should(Succeed())
		})

		It("Should create authorino deployment", func(ctx context.Context) {
			deployment := &k8sapps.Deployment{}

			nsdName := namespacedName(testAuthorinoNamespace, authorinoInstance.Name)

			Eventually(func(ctx context.Context) error {
				return k8sClient.Get(ctx, nsdName, deployment)
			}).WithContext(ctx).Should(Succeed())

			replicas := int32(testAuthorinoReplicas)
			image := authorinoInstance.Spec.Image
			existContainer := false

			Expect(deployment.Spec.Replicas).To(Equal(&replicas))

			Expect(deployment.Labels).Should(Equal(map[string]string{"thisLabel": "willPropagate"}))
			Expect(deployment.Spec.Selector.MatchLabels).ShouldNot(HaveKeyWithValue("thisLabel", "willPropagate"))
			Expect(deployment.Spec.Template.Labels).ShouldNot(HaveKeyWithValue("thisLabel", "willPropagate"))

			Expect(deployment.Labels).ShouldNot(HaveKeyWithValue("control-plane", "controller-manager"))
			Expect(deployment.Spec.Selector.MatchLabels).Should(HaveKeyWithValue("control-plane", "controller-manager"))
			Expect(deployment.Spec.Template.Labels).Should(HaveKeyWithValue("control-plane", "controller-manager"))

			Expect(deployment.Labels).ShouldNot(HaveKeyWithValue("authorino-resource", authorinoInstance.Name))
			Expect(deployment.Spec.Selector.MatchLabels).Should(HaveKeyWithValue("authorino-resource", authorinoInstance.Name))
			Expect(deployment.Spec.Template.Labels).Should(HaveKeyWithValue("authorino-resource", authorinoInstance.Name))
			for _, container := range deployment.Spec.Template.Spec.Containers {
				if container.Name == reconcilers.AuthorinoContainerName {
					if image == "" {
						image = env.GetString(reconcilers.RelatedImageAuthorino, reconcilers.DefaultAuthorinoImage)
					}
					Expect(container.Image).Should(Equal(image))
					Expect(container.ImagePullPolicy).Should(Equal(k8score.PullAlways))
					checkAuthorinoArgs(authorinoInstance, container.Args)
					Expect(container.Env).To(BeEmpty())
					existContainer = true
				}
			}
			Expect(existContainer).To(BeTrue())

			// Check deployment owner reference
			Expect(deployment.GetOwnerReferences()).To(HaveLen(1))
			deploymentOwnerRef := deployment.GetOwnerReferences()[0]
			Expect(deploymentOwnerRef.APIVersion).To(Equal(api.GroupVersion.String()))
			Expect(deploymentOwnerRef.Kind).To(Equal("Authorino"))
			Expect(deploymentOwnerRef.Name).To(Equal(authorinoInstance.Name))
			Expect(deploymentOwnerRef.UID).To(Equal(authorinoInstance.UID))
			Expect(deploymentOwnerRef.Controller).ToNot(BeNil())
			Expect(*deploymentOwnerRef.Controller).To(BeTrue())
		})

		It("Should create authorino serviceaccount", func(ctx context.Context) {
			// service account
			sa := authorinoResources.GetAuthorinoServiceAccount(testAuthorinoNamespace, authorinoInstance.Name, authorinoInstance.Labels)
			nsdName := namespacedName(sa.GetNamespace(), sa.GetName())
			Eventually(func(ctx context.Context) bool {
				err := k8sClient.Get(ctx, nsdName, sa)
				return err == nil
			}).WithContext(ctx).Should(BeTrue())

			// Check service account owner reference
			Expect(sa.GetOwnerReferences()).To(HaveLen(1))
			saOwnerRef := sa.GetOwnerReferences()[0]
			Expect(saOwnerRef.APIVersion).To(Equal(api.GroupVersion.String()))
			Expect(saOwnerRef.Kind).To(Equal("Authorino"))
			Expect(saOwnerRef.Name).To(Equal(authorinoInstance.Name))
			Expect(saOwnerRef.UID).To(Equal(authorinoInstance.UID))
			Expect(saOwnerRef.Controller).ToNot(BeNil())
			Expect(*saOwnerRef.Controller).To(BeTrue())

		})
	})

	Context("Updating a instance of authorino object", func() {
		var authorinoInstance *api.Authorino

		BeforeEach(func(ctx context.Context) {
			authorinoInstance = newFullAuthorinoInstance()
			Expect(k8sClient.Create(ctx, authorinoInstance)).Should(Succeed())
		})

		It("Should change the number of replicas", func() {
			existingAuthorinoInstance := &api.Authorino{}

			nsdName := namespacedName(testAuthorinoNamespace, authorinoInstance.Name)

			Eventually(func(g Gomega, ctx context.Context) {
				g.Expect(k8sClient.Get(ctx, nsdName, existingAuthorinoInstance)).ToNot(HaveOccurred())
				g.Expect(controllerutil.ContainsFinalizer(existingAuthorinoInstance, authorinoFinalizer)).To(BeTrue())
			}).WithContext(ctx).Should(Succeed())

			replicas := int32(testAuthorinoReplicas + 1)
			existingAuthorinoInstance.Spec.Replicas = &replicas
			existingAuthorinoInstance.Spec.LogLevel = "debug"
			Expect(k8sClient.Update(context.TODO(), existingAuthorinoInstance)).Should(Succeed())

			desiredDeployment := &k8sapps.Deployment{}

			Eventually(func(g Gomega, ctx context.Context) {
				g.Expect(k8sClient.Get(ctx, nsdName, desiredDeployment)).ToNot(HaveOccurred())
				g.Expect(desiredDeployment.Spec.Replicas).Should(Equal(&replicas))
			}).WithContext(ctx).Should(Succeed())

			for _, container := range desiredDeployment.Spec.Template.Spec.Containers {
				if container.Name == reconcilers.AuthorinoContainerName {
					checkAuthorinoArgs(existingAuthorinoInstance, container.Args)
					Expect(container.Env).To(BeEmpty())
				}
			}
		})
	})

	Context("Updating the labels on the deployment", func() {
		var authorinoInstance *api.Authorino

		BeforeEach(func() {
			_ = k8sClient.Create(context.TODO(), newExtServerConfigMap())

			authorinoInstance = newFullAuthorinoInstance()
			Expect(k8sClient.Create(context.TODO(), authorinoInstance)).Should(Succeed())
		})

		It("Should not have the label removed", func() {

			desiredDeployment := &k8sapps.Deployment{}
			nsdName := namespacedName(testAuthorinoNamespace, authorinoInstance.Name)

			Eventually(func(ctx context.Context) error {
				return k8sClient.Get(ctx,
					nsdName,
					desiredDeployment)
			}).WithContext(ctx).Should(Succeed())
			Expect(desiredDeployment.Spec.Template.Labels).ShouldNot(HaveKeyWithValue("user-added-label", "value"))
			Expect(desiredDeployment.Labels).ShouldNot(HaveKeyWithValue("user-added-label", "value"))
			Expect(desiredDeployment.Spec.Selector.MatchLabels).ShouldNot(HaveKeyWithValue("user-added-label", "value"))
			Expect(desiredDeployment.Labels).ShouldNot(HaveKeyWithValue("control-plane", "controller-manager"))
			Expect(desiredDeployment.Spec.Selector.MatchLabels).Should(HaveKeyWithValue("control-plane", "controller-manager"))
			Expect(desiredDeployment.Spec.Template.Labels).Should(HaveKeyWithValue("control-plane", "controller-manager"))

			Expect(desiredDeployment.Labels).ShouldNot(HaveKeyWithValue("authorino-resource", authorinoInstance.Name))
			Expect(desiredDeployment.Spec.Selector.MatchLabels).Should(HaveKeyWithValue("authorino-resource", authorinoInstance.Name))
			Expect(desiredDeployment.Spec.Template.Labels).Should(HaveKeyWithValue("authorino-resource", authorinoInstance.Name))

			desiredDeployment.Spec.Template.Labels["user-added-label"] = "value"
			Expect(k8sClient.Update(context.TODO(), desiredDeployment)).Should(Succeed())

			Eventually(func(ctx context.Context) error {
				return k8sClient.Get(ctx,
					nsdName,
					authorinoInstance)
			}).WithContext(ctx).Should(Succeed())
			replicas := int32(testAuthorinoReplicas + 1)
			authorinoInstance.Spec.Replicas = &replicas
			Expect(k8sClient.Update(context.TODO(), authorinoInstance)).Should(Succeed())

			updatedDeployment := &k8sapps.Deployment{}

			Eventually(func(ctx context.Context) error {
				return k8sClient.Get(ctx,
					nsdName,
					updatedDeployment)
			}).WithContext(ctx).Should(Succeed())
			Expect(updatedDeployment.Spec.Template.Labels).Should(HaveKeyWithValue("user-added-label", "value"))
			Expect(updatedDeployment.Labels).ShouldNot(HaveKeyWithValue("user-added-label", "value"))
			Expect(updatedDeployment.Spec.Selector.MatchLabels).ShouldNot(HaveKeyWithValue("user-added-label", "value"))

			Expect(updatedDeployment.Labels).ShouldNot(HaveKeyWithValue("control-plane", "controller-manager"))
			Expect(updatedDeployment.Spec.Selector.MatchLabels).Should(HaveKeyWithValue("control-plane", "controller-manager"))
			Expect(updatedDeployment.Spec.Template.Labels).Should(HaveKeyWithValue("control-plane", "controller-manager"))

			Expect(updatedDeployment.Labels).ShouldNot(HaveKeyWithValue("authorino-resource", authorinoInstance.Name))
			Expect(updatedDeployment.Spec.Selector.MatchLabels).Should(HaveKeyWithValue("authorino-resource", authorinoInstance.Name))
			Expect(updatedDeployment.Spec.Template.Labels).Should(HaveKeyWithValue("authorino-resource", authorinoInstance.Name))

		})
	})

	Context("Deploy an old version of Authorino", func() {
		var authorinoInstance *api.Authorino

		BeforeEach(func(ctx context.Context) {
			authorinoInstance = newFullAuthorinoInstance()
			authorinoInstance.Spec.Image = "quay.io/kuadrant/authorino:v0.8.0"
			Expect(k8sClient.Create(ctx, authorinoInstance)).To(Succeed())
		})

		It("Should have injected env vars", func(ctx context.Context) {
			deployment := &k8sapps.Deployment{}
			nsdName := namespacedName(testAuthorinoNamespace, authorinoInstance.Name)

			Eventually(func(ctx context.Context) error {
				return k8sClient.Get(ctx, nsdName, deployment)
			}).WithContext(ctx).Should(Succeed())

			for _, container := range deployment.Spec.Template.Spec.Containers {
				if container.Name == reconcilers.AuthorinoContainerName {
					checkAuthorinoEnvVar(authorinoInstance, container.Env)
					Expect(len(container.Args) <= 2).To(BeTrue())
				}
			}
		})
	})

	Context("Creating cluster wide authorino object", func() {
		var authorinoInstance *api.Authorino

		BeforeEach(func(ctx context.Context) {
			authorinoInstance = newFullAuthorinoInstance()
			authorinoInstance.Spec.ClusterWide = true
			Expect(k8sClient.Create(ctx, authorinoInstance)).Should(Succeed())
		})

		It("Should create authorino permission", func(ctx context.Context) {
			// service account
			sa := authorinoResources.GetAuthorinoServiceAccount(testAuthorinoNamespace, authorinoInstance.Name, authorinoInstance.Labels)
			nsdName := namespacedName(sa.GetNamespace(), sa.GetName())
			Eventually(func(g Gomega, ctx context.Context) {
				g.Expect(k8sClient.Get(ctx, nsdName, sa)).ToNot(HaveOccurred())
			}).WithContext(ctx).Should(Succeed())

			// Check service account owner reference
			Expect(sa.GetOwnerReferences()).To(HaveLen(1))
			saOwnerRef := sa.GetOwnerReferences()[0]
			Expect(saOwnerRef.APIVersion).To(Equal(api.GroupVersion.String()))
			Expect(saOwnerRef.Kind).To(Equal("Authorino"))
			Expect(saOwnerRef.Name).To(Equal(authorinoInstance.Name))
			Expect(saOwnerRef.UID).To(Equal(authorinoInstance.UID))
			Expect(saOwnerRef.Controller).ToNot(BeNil())
			Expect(*saOwnerRef.Controller).To(BeTrue())

			// Authorino ClusterRoleBinding
			binding := &k8srbac.ClusterRoleBinding{}
			bindingNsdName := types.NamespacedName{Name: authorinoInstance.Namespace + "." + authorinoInstance.Name + "-" + reconcilers.AuthorinoManagerClusterRoleBindingName}

			Eventually(func(g Gomega, ctx context.Context) {
				g.Expect(k8sClient.Get(ctx, bindingNsdName, binding)).ToNot(HaveOccurred())
			}).WithContext(ctx).Should(Succeed())
			Expect(binding.Subjects).To(ContainElement(
				authorinoResources.GetSubjectForRoleBinding(sa),
			))

			// Authorino Auth ClusterRoleBinding
			k8sAuthBinding := &k8srbac.ClusterRoleBinding{}
			k8sAuthBindingNsdName := types.NamespacedName{Name: authorinoInstance.Namespace + "." + authorinoInstance.Name + "-" + reconcilers.AuthorinoK8sAuthClusterRoleBindingName}

			Eventually(func(g Gomega, ctx context.Context) {
				g.Expect(k8sClient.Get(ctx, k8sAuthBindingNsdName, k8sAuthBinding)).ToNot(HaveOccurred())
			}).WithContext(ctx).Should(Succeed())

			// Authorino leaderElection ClusterRoleBinding
			leaderElectionRole := &k8srbac.Role{}
			leaderElectionNsdName := namespacedName(testAuthorinoNamespace, reconcilers.AuthorinoLeaderElectionRoleName)
			Eventually(func(ctx context.Context) error {
				return k8sClient.Get(ctx, leaderElectionNsdName, leaderElectionRole)
			}).WithContext(ctx).Should(Succeed())

			//  delete authorino CR
			Expect(k8sClient.Delete(ctx, authorinoInstance)).ToNot(HaveOccurred())

			// manager cluster role removed
			Eventually(func(g Gomega, ctx context.Context) {
				err := k8sClient.Get(ctx, bindingNsdName, binding)
				g.Expect(apierrors.IsNotFound(err)).To(BeTrue())
			}).WithContext(ctx).Should(Succeed())

			// Create authorino CR back
			authorinoInstance = newFullAuthorinoInstance()
			authorinoInstance.Spec.ClusterWide = true
			Expect(k8sClient.Create(ctx, authorinoInstance)).Should(Succeed())

			// Update binding name for the new instance
			bindingNsdName = types.NamespacedName{Name: authorinoInstance.Namespace + "." + authorinoInstance.Name + "-" + reconcilers.AuthorinoManagerClusterRoleBindingName}

			// manager cluster role binding should get service account added
			Eventually(func(g Gomega, ctx context.Context) {
				sa := authorinoResources.GetAuthorinoServiceAccount(testAuthorinoNamespace, authorinoInstance.Name, authorinoInstance.Labels)
				g.Expect(k8sClient.Get(ctx, bindingNsdName, binding)).ToNot(HaveOccurred())
				g.Expect(binding.Subjects).To(ContainElement(
					authorinoResources.GetSubjectForRoleBinding(sa),
				))
			}).WithContext(ctx).Should(Succeed())
		})
	})

	// Regression coverage for
	// https://github.com/Kuadrant/authorino-operator/issues/348: two cluster-wide
	// Authorino instances that share the same CR name in different namespaces must
	// each own a distinct, namespace-qualified k8s-auth ClusterRoleBinding and must
	// not evict each other's ServiceAccount.
	Context("Same-named cluster-wide instances across namespaces", func() {
		const sharedName = "authorino"
		const nsA = "authorino-ns-a"
		const nsB = "authorino-ns-b"

		newClusterWideInstance := func(name, namespace string) *api.Authorino {
			return &api.Authorino{
				TypeMeta: v1.TypeMeta{
					APIVersion: api.GroupVersion.String(),
					Kind:       "Authorino",
				},
				ObjectMeta: v1.ObjectMeta{
					Name:      name,
					Namespace: namespace,
				},
				Spec: api.AuthorinoSpec{
					Image:       "example.com/authorino:latest",
					Replicas:    pointer.Int32(1),
					ClusterWide: true,
					Listener:    api.Listener{Tls: api.Tls{Enabled: pointer.Bool(false)}},
					OIDCServer:  api.OIDCServer{Tls: api.Tls{Enabled: pointer.Bool(false)}},
				},
			}
		}

		k8sAuthBindingName := func(namespace, name string) types.NamespacedName {
			return types.NamespacedName{Name: namespace + "." + name + "-" + reconcilers.AuthorinoK8sAuthClusterRoleBindingName}
		}

		BeforeEach(func(ctx context.Context) {
			for _, ns := range []string{nsA, nsB} {
				namespace := &k8score.Namespace{ObjectMeta: v1.ObjectMeta{Name: ns}}
				if err := k8sClient.Create(ctx, namespace); err != nil && !apierrors.IsAlreadyExists(err) {
					Expect(err).ToNot(HaveOccurred())
				}
			}
		})

		It("Should give each instance its own binding without evicting the other", func(ctx context.Context) {
			instanceA := newClusterWideInstance(sharedName, nsA)
			instanceB := newClusterWideInstance(sharedName, nsB)
			Expect(k8sClient.Create(ctx, instanceA)).To(Succeed())
			Expect(k8sClient.Create(ctx, instanceB)).To(Succeed())

			subjectA := authorinoResources.GetSubjectForRoleBinding(authorinoResources.GetAuthorinoServiceAccount(nsA, sharedName, nil))
			subjectB := authorinoResources.GetSubjectForRoleBinding(authorinoResources.GetAuthorinoServiceAccount(nsB, sharedName, nil))

			// Each instance provisions its own namespace-qualified binding pointing
			// at its own ServiceAccount.
			Eventually(func(g Gomega, ctx context.Context) {
				bindingA := &k8srbac.ClusterRoleBinding{}
				g.Expect(k8sClient.Get(ctx, k8sAuthBindingName(nsA, sharedName), bindingA)).To(Succeed())
				g.Expect(bindingA.Subjects).To(ContainElement(subjectA))

				bindingB := &k8srbac.ClusterRoleBinding{}
				g.Expect(k8sClient.Get(ctx, k8sAuthBindingName(nsB, sharedName), bindingB)).To(Succeed())
				g.Expect(bindingB.Subjects).To(ContainElement(subjectB))
			}).WithContext(ctx).Should(Succeed())

			// Force instance A to reconcile by mutating a label, which propagates
			// from the CR to its ClusterRoleBinding.
			const propagatedLabel = "test.authorino.kuadrant.io/propagated"
			Eventually(func(g Gomega, ctx context.Context) {
				g.Expect(k8sClient.Get(ctx, namespacedName(nsA, sharedName), instanceA)).To(Succeed())
				if instanceA.Labels == nil {
					instanceA.Labels = map[string]string{}
				}
				instanceA.Labels[propagatedLabel] = "yes"
				g.Expect(k8sClient.Update(ctx, instanceA)).To(Succeed())
			}).WithContext(ctx).Should(Succeed())

			// Wait until binding A reflects the change, confirming instance A has
			// reconciled its permissions.
			Eventually(func(g Gomega, ctx context.Context) {
				bindingA := &k8srbac.ClusterRoleBinding{}
				g.Expect(k8sClient.Get(ctx, k8sAuthBindingName(nsA, sharedName), bindingA)).To(Succeed())
				g.Expect(bindingA.Labels).To(HaveKeyWithValue(propagatedLabel, "yes"))
			}).WithContext(ctx).Should(Succeed())

			// Instance B's binding must still contain only its own ServiceAccount
			// (no cross-instance eviction).
			Consistently(func(g Gomega, ctx context.Context) {
				bindingB := &k8srbac.ClusterRoleBinding{}
				g.Expect(k8sClient.Get(ctx, k8sAuthBindingName(nsB, sharedName), bindingB)).To(Succeed())
				g.Expect(bindingB.Subjects).To(ConsistOf(subjectB))
			}, "5s", "1s").WithContext(ctx).Should(Succeed())
		})
	})

	Context("Cluster-wide authorino in a namespace that is not allowed", func() {
		const tenantNamespace = "authorino-tenant"

		BeforeEach(func(ctx context.Context) {
			namespace := &k8score.Namespace{ObjectMeta: v1.ObjectMeta{Name: tenantNamespace}}
			if err := k8sClient.Create(ctx, namespace); err != nil && !apierrors.IsAlreadyExists(err) {
				Expect(err).ToNot(HaveOccurred())
			}
		})

		It("Should reject it without granting cluster-scoped permissions, and recover once namespaced", func(ctx context.Context) {
			instance := &api.Authorino{
				TypeMeta:   v1.TypeMeta{APIVersion: api.GroupVersion.String(), Kind: "Authorino"},
				ObjectMeta: v1.ObjectMeta{Name: "tenant-authorino", Namespace: tenantNamespace},
				Spec: api.AuthorinoSpec{
					Image:       "example.com/authorino:latest",
					Replicas:    pointer.Int32(1),
					ClusterWide: true,
					Listener:    api.Listener{Tls: api.Tls{Enabled: pointer.Bool(false)}},
					OIDCServer:  api.OIDCServer{Tls: api.Tls{Enabled: pointer.Bool(false)}},
				},
			}
			Expect(k8sClient.Create(ctx, instance)).Should(Succeed())
			instanceKey := namespacedName(tenantNamespace, instance.Name)

			Eventually(func(g Gomega, ctx context.Context) {
				current := &api.Authorino{}
				g.Expect(k8sClient.Get(ctx, instanceKey, current)).To(Succeed())
				g.Expect(current.Status.Conditions).To(ContainElement(SatisfyAll(
					HaveField("Type", api.ConditionReady),
					HaveField("Status", k8score.ConditionFalse),
					HaveField("Reason", "ClusterWideNotPermitted"),
				)))
			}).WithContext(ctx).Should(Succeed())

			managerBindingKey := types.NamespacedName{Name: tenantNamespace + "." + instance.Name + "-" + reconcilers.AuthorinoManagerClusterRoleBindingName}
			Consistently(func(g Gomega, ctx context.Context) {
				err := k8sClient.Get(ctx, managerBindingKey, &k8srbac.ClusterRoleBinding{})
				g.Expect(apierrors.IsNotFound(err)).To(BeTrue())
				err = k8sClient.Get(ctx, instanceKey, &k8sapps.Deployment{})
				g.Expect(apierrors.IsNotFound(err)).To(BeTrue())
			}, "2s", "500ms").WithContext(ctx).Should(Succeed())

			// Switching to a namespaced instance is reconciled normally.
			Eventually(func(g Gomega, ctx context.Context) {
				current := &api.Authorino{}
				g.Expect(k8sClient.Get(ctx, instanceKey, current)).To(Succeed())
				current.Spec.ClusterWide = false
				g.Expect(k8sClient.Update(ctx, current)).To(Succeed())
			}).WithContext(ctx).Should(Succeed())

			sa := authorinoResources.GetAuthorinoServiceAccount(tenantNamespace, instance.Name, nil)
			roleBinding := authorinoResources.GetAuthorinoRoleBinding(tenantNamespace, instance.Name, reconcilers.AuthorinoManagerClusterRoleBindingName, "ClusterRole", reconcilers.AuthorinoManagerClusterRoleName, sa, nil)
			Eventually(func(g Gomega, ctx context.Context) {
				g.Expect(k8sClient.Get(ctx, instanceKey, &k8sapps.Deployment{})).To(Succeed())
				g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(roleBinding), &k8srbac.RoleBinding{})).To(Succeed())
			}).WithContext(ctx).Should(Succeed())
			Expect(apierrors.IsNotFound(k8sClient.Get(ctx, managerBindingKey, &k8srbac.ClusterRoleBinding{}))).To(BeTrue())
		})
	})

	Context("Legacy ClusterRoleBinding migration", func() {
		It("Should remove the pre-namespace-qualified ClusterRoleBinding after reconcile", func(ctx context.Context) {
			authorinoInstance := newFullAuthorinoInstance()
			authorinoInstance.Spec.ClusterWide = true

			// Simulate a binding created by an older operator version, whose name
			// omits the namespace, owned by this instance's ServiceAccount.
			sa := authorinoResources.GetAuthorinoServiceAccount(testAuthorinoNamespace, authorinoInstance.Name, nil)
			legacyName := authorinoInstance.Name + "-" + reconcilers.AuthorinoK8sAuthClusterRoleBindingName
			legacyBinding := &k8srbac.ClusterRoleBinding{
				ObjectMeta: v1.ObjectMeta{Name: legacyName},
				RoleRef: k8srbac.RoleRef{
					APIGroup: k8srbac.GroupName,
					Kind:     "ClusterRole",
					Name:     reconcilers.AuthorinoK8sAuthClusterRoleName,
				},
				Subjects: []k8srbac.Subject{authorinoResources.GetSubjectForRoleBinding(sa)},
			}
			Expect(k8sClient.Create(ctx, legacyBinding)).To(Succeed())

			Expect(k8sClient.Create(ctx, authorinoInstance)).To(Succeed())

			// The namespace-qualified binding is provisioned.
			newBindingName := types.NamespacedName{Name: testAuthorinoNamespace + "." + authorinoInstance.Name + "-" + reconcilers.AuthorinoK8sAuthClusterRoleBindingName}
			Eventually(func(g Gomega, ctx context.Context) {
				g.Expect(k8sClient.Get(ctx, newBindingName, &k8srbac.ClusterRoleBinding{})).To(Succeed())
			}).WithContext(ctx).Should(Succeed())

			// The legacy binding is cleaned up.
			Eventually(func(g Gomega, ctx context.Context) {
				err := k8sClient.Get(ctx, types.NamespacedName{Name: legacyName}, &k8srbac.ClusterRoleBinding{})
				g.Expect(apierrors.IsNotFound(err)).To(BeTrue())
			}).WithContext(ctx).Should(Succeed())
		})

		It("Should not remove a legacy ClusterRoleBinding owned by an instance in another namespace", func(ctx context.Context) {
			authorinoInstance := newFullAuthorinoInstance()
			authorinoInstance.Spec.ClusterWide = true

			// A legacy binding whose name collides with this instance's (same CR
			// name) but which belongs to an instance in a different namespace:
			// its subject references a ServiceAccount in that other namespace.
			foreignSA := authorinoResources.GetAuthorinoServiceAccount("other-namespace", authorinoInstance.Name, nil)
			legacyName := authorinoInstance.Name + "-" + reconcilers.AuthorinoK8sAuthClusterRoleBindingName
			foreignBinding := &k8srbac.ClusterRoleBinding{
				ObjectMeta: v1.ObjectMeta{Name: legacyName},
				RoleRef: k8srbac.RoleRef{
					APIGroup: k8srbac.GroupName,
					Kind:     "ClusterRole",
					Name:     reconcilers.AuthorinoK8sAuthClusterRoleName,
				},
				Subjects: []k8srbac.Subject{authorinoResources.GetSubjectForRoleBinding(foreignSA)},
			}
			Expect(k8sClient.Create(ctx, foreignBinding)).To(Succeed())
			DeferCleanup(func(ctx context.Context) {
				_ = k8sClient.Delete(ctx, foreignBinding)
			})

			Expect(k8sClient.Create(ctx, authorinoInstance)).To(Succeed())

			// Once this instance's own namespace-qualified binding exists, the
			// cleanup has run; the foreign legacy binding must still be present.
			newBindingName := types.NamespacedName{Name: testAuthorinoNamespace + "." + authorinoInstance.Name + "-" + reconcilers.AuthorinoK8sAuthClusterRoleBindingName}
			Eventually(func(g Gomega, ctx context.Context) {
				g.Expect(k8sClient.Get(ctx, newBindingName, &k8srbac.ClusterRoleBinding{})).To(Succeed())
			}).WithContext(ctx).Should(Succeed())

			Consistently(func(g Gomega, ctx context.Context) {
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: legacyName}, &k8srbac.ClusterRoleBinding{})).To(Succeed())
			}, "2s", "500ms").WithContext(ctx).Should(Succeed())
		})
	})

	Context("Authorino with part TLS enabled", func() {
		var authorinoInstance *api.Authorino

		BeforeEach(func(ctx context.Context) {
			authorinoInstance = newFullAuthorinoInstance()
		})

		It("Should create deployment when only listener tls is enabled", func(ctx context.Context) {
			authorinoInstance.Spec.OIDCServer.Tls.Enabled = pointer.Bool(false)

			Expect(k8sClient.Create(ctx, authorinoInstance)).Should(Succeed())

			deployment := &k8sapps.Deployment{}
			nsdName := namespacedName(testAuthorinoNamespace, authorinoInstance.Name)
			Eventually(func(ctx context.Context) error {
				return k8sClient.Get(ctx, nsdName, deployment)
			}).WithContext(ctx).Should(Succeed())
		})

		It("Should create deployment when only oidc tls is enabled", func(ctx context.Context) {
			authorinoInstance.Spec.Listener.Tls.Enabled = pointer.Bool(false)

			Expect(k8sClient.Create(ctx, authorinoInstance)).Should(Succeed())

			deployment := &k8sapps.Deployment{}
			nsdName := namespacedName(testAuthorinoNamespace, authorinoInstance.Name)
			Eventually(func(ctx context.Context) error {
				return k8sClient.Get(ctx, nsdName, deployment)
			}).WithContext(ctx).Should(Succeed())
		})
	})

	Context("Server-Side Apply preserves sidecars", func() {
		var authorinoInstance *api.Authorino

		BeforeEach(func(ctx context.Context) {
			authorinoInstance = newFullAuthorinoInstance()
			Expect(k8sClient.Create(ctx, authorinoInstance)).Should(Succeed())
		})

		It("Should preserve sidecar containers when reconciling", func(ctx context.Context) {
			// Wait for deployment to be created
			deployment := &k8sapps.Deployment{}
			nsdName := namespacedName(testAuthorinoNamespace, authorinoInstance.Name)
			Eventually(func(ctx context.Context) error {
				return k8sClient.Get(ctx, nsdName, deployment)
			}).WithContext(ctx).Should(Succeed())

			Expect(deployment.Spec.Template.Spec.Containers).To(HaveLen(1))
			Expect(deployment.Spec.Template.Spec.Containers[0].Name).To(Equal(reconcilers.AuthorinoContainerName))

			sidecarContainer := k8score.Container{
				Name:    "envoy-sidecar",
				Image:   "envoyproxy/envoy:v1.28.0",
				Command: []string{"envoy", "-c", "/etc/envoy/envoy.yaml"},
			}
			deployment.Spec.Template.Spec.Containers = append(deployment.Spec.Template.Spec.Containers, sidecarContainer)
			Expect(k8sClient.Update(ctx, deployment)).Should(Succeed())

			Eventually(func(ctx context.Context) int {
				err := k8sClient.Get(ctx, nsdName, deployment)
				if err != nil {
					return 0
				}
				return len(deployment.Spec.Template.Spec.Containers)
			}).WithContext(ctx).Should(Equal(2))

			Eventually(func(ctx context.Context) error {
				if err := k8sClient.Get(ctx, nsdName, authorinoInstance); err != nil {
					return err
				}
				newReplicas := int32(2)
				authorinoInstance.Spec.Replicas = &newReplicas
				return k8sClient.Update(ctx, authorinoInstance)
			}).WithContext(ctx).Should(Succeed())

			Eventually(func(ctx context.Context) int32 {
				err := k8sClient.Get(ctx, nsdName, deployment)
				if err != nil || deployment.Spec.Replicas == nil {
					return 0
				}
				return *deployment.Spec.Replicas
			}).WithContext(ctx).Should(Equal(int32(2)))

			Expect(k8sClient.Get(ctx, nsdName, deployment)).Should(Succeed())
			Expect(deployment.Spec.Template.Spec.Containers).To(HaveLen(2))

			containerNames := []string{}
			for _, container := range deployment.Spec.Template.Spec.Containers {
				containerNames = append(containerNames, container.Name)
			}
			Expect(containerNames).To(ContainElement(reconcilers.AuthorinoContainerName))
			Expect(containerNames).To(ContainElement("envoy-sidecar"))
		})
	})

	// This Context exercises the real kube-apiserver (via envtest) to verify that
	// isClusterIPImmutableError correctly detects the 422 the API server emits when
	// a pre-existing ClusterIP service is reconciled to headless, and that the
	// delete+recreate migration path runs to completion.
	Context("Migrating auth service from ClusterIP to headless", func() {
		var authorinoInstance *api.Authorino

		BeforeEach(func(ctx context.Context) {
			authorinoInstance = newFullAuthorinoInstance()

			// Simulate a pre-upgrade installation by creating the authorization
			// service with a concrete ClusterIP before the Authorino CR exists.
			// The envtest kube-apiserver assigns a real VIP just like production.
			legacySvc := &k8score.Service{
				ObjectMeta: v1.ObjectMeta{
					Name:      authorinoInstance.Name + "-authorino-authorization",
					Namespace: testAuthorinoNamespace,
				},
				Spec: k8score.ServiceSpec{
					Ports: []k8score.ServicePort{
						{Name: "grpc", Port: 50051, Protocol: k8score.ProtocolTCP},
					},
					Selector: map[string]string{"placeholder": "true"},
					// ClusterIP intentionally omitted — Kubernetes assigns a VIP
				},
			}
			Expect(k8sClient.Create(ctx, legacySvc)).To(Succeed())

			DeferCleanup(func(ctx context.Context) {
				// Authorino CR deletion cascades to owned resources; the legacy
				// service (no owner ref) must be cleaned up separately if still present.
				_ = k8sClient.Delete(ctx, authorinoInstance)
				svc := &k8score.Service{}
				if err := k8sClient.Get(ctx, namespacedName(testAuthorinoNamespace, legacySvc.Name), svc); err == nil {
					_ = k8sClient.Delete(ctx, svc)
				}
			})

			// Now create the Authorino CR. The controller reconciles and attempts
			// to SSA the service with ClusterIP: None. The real API server returns
			// a 422 with spec.clusterIPs[0] in the cause field. The reconciler
			// detects it via isClusterIPImmutableError and runs delete+recreate.
			Expect(k8sClient.Create(ctx, authorinoInstance)).To(Succeed())
		})

		It("recreates the auth service as headless after detecting ClusterIP immutability", func(ctx context.Context) {
			svcName := namespacedName(testAuthorinoNamespace, authorinoInstance.Name+"-authorino-authorization")
			svc := &k8score.Service{}

			Eventually(func(ctx context.Context) string {
				if err := k8sClient.Get(ctx, svcName, svc); err != nil {
					return ""
				}
				return svc.Spec.ClusterIP
			}).WithContext(ctx).Should(Equal("None"),
				"auth service should be recreated as headless after ClusterIP immutability migration")
		})
	})
})

func newExtServerConfigMap() *k8score.ConfigMap {
	return &k8score.ConfigMap{
		ObjectMeta: v1.ObjectMeta{
			Name:      "external-metadata-server-tls",
			Namespace: testAuthorinoNamespace,
		},
		Data: map[string]string{
			"tls.crt": "-----BEGIN CERTIFICATE-----\nMIIGwjCCBKqgAwIBAgIUc13V+5zSFtQhEdAzXhtVXXh3D3MwDQYJKoZIhvcNAQEL\nBQAwgaIxCzAJBgNVBAYTAkVTMRIwEAYDVQQIDAlCYXJjZWxvbmExEjAQBgNVBAcM\nCUJhcmNlbG9uYTEWMBQGA1UECgwNUmVkIEhhdCwgSW5jLjEXMBUGA1UECwwOUmVk\nIEhhdCAzc2NhbGUxOjA4BgNVBAMMMUtleWNsb2FrIFNlcnZlciBvbiAzc2NhbGUg\nT3BlblNoaWZ0IGRldmVsIGNsdXN0ZXIwHhcNMjExMjE2MTkyMDA3WhcNMzExMjE0\nMTkyMDA3WjCBojELMAkGA1UEBhMCRVMxEjAQBgNVBAgMCUJhcmNlbG9uYTESMBAG\nA1UEBwwJQmFyY2Vsb25hMRYwFAYDVQQKDA1SZWQgSGF0LCBJbmMuMRcwFQYDVQQL\nDA5SZWQgSGF0IDNzY2FsZTE6MDgGA1UEAwwxS2V5Y2xvYWsgU2VydmVyIG9uIDNz\nY2FsZSBPcGVuU2hpZnQgZGV2ZWwgY2x1c3RlcjCCAiIwDQYJKoZIhvcNAQEBBQAD\nggIPADCCAgoCggIBAL1aPyDtqDBNziWLA2AhYPlOq4VBtnSNZJYwxWb1PMzZDw2M\nQxcaN+2/TGrFELv9RLFmJTYd9yMXk6ASJnx513bEqcMp4le2lREF+hUNFVNjQcF7\n3peoJNe06NcZIbLmCwJ8lR7SQD+lhjqr7rqsr9/+q9ZxCAMuCIkhF4BcBQV9Q2uH\n7juhJ0fEUOofqXfdGlyhTLecqQzfw/ZWEDc+uJWFWMB5OdBYJAphwIpyu6dFh245\nInuIHkO17MmFEWJX1HjkTNgIS+JHfJNmlwUBEG9d5/Lwy/NmLMnif6zdHfyjhEHv\nb0GI9n9zu1n6tcOpXSRL9bhYWYY9jxnVxZ2ubsKT0BZe8KHJDGdU1sOX6TWSA8zL\nDN2mIxQvPjGPq36pX32fesg+jUb2Y1ZEbXlrCm25K3L/TNe5G8EolowCd9EwyuYk\nwf1JlU2wO1zd1Y3V7/b3kHyQ4xlr9hjwnc4xcbZV3FGVyasxvtykvsgT3XtHroE9\nrqXcT+Rh6hMSIUFSWqIyON1h6ft8VPZjVhu51JdYk7h2VWFPsEzGi7SSU+f7Zdzj\nZ/9hyDINbUlHbluCBJxiTJb7Ig4t+XPj5etL0yvBh3/MLSHO9CCF8auGCmbTPR2/\njNESuJAs18uRA15EqqHGa0hC4NHuQqxRGsVgIxLKGi9kdPFvWI8pcCYw199RAgMB\nAAGjge0wgeowHQYDVR0OBBYEFCHy/ieeCgOXZvGrM/Qhvp5+Jt7IMB8GA1UdIwQY\nMBaAFCHy/ieeCgOXZvGrM/Qhvp5+Jt7IMA8GA1UdEwEB/wQFMAMBAf8wgZYGA1Ud\nEQSBjjCBi4I7a2V5Y2xvYWstYXBpY3VyaW8tcmVnaXN0cnkuYXBwcy5kZXYtZW5n\nLW9jcDQtOC5kZXYuM3NjYS5uZXSCHmtleWNsb2FrLWFwaWN1cmlvLXJlZ2lzdHJ5\nLnN2Y4Isa2V5Y2xvYWstYXBpY3VyaW8tcmVnaXN0cnkuc3ZjLmNsdXN0ZXIubG9j\nYWwwDQYJKoZIhvcNAQELBQADggIBAG5Dim4JDcYWeLrLyFs6byyV641FIaIRUlcd\ndj7L61LfjCMC7kjhl7ynLjiMxCtRBB04h56xGtncDG8kFFOAT26caNSkWzNnDFXI\n026gMSaamioqXoEKlRjbp2Lf+cLzqpaMN0vXJxdHoBrg74h7uptWkyWMqHVmaFy8\nlLi6T2ET9q/vXDPzKHHjwaN4KynRKgYfShY/UE3G/WmvstrrHF8zWQz5JN0TPhuv\n31LuSJkq1yRA9HNrLpBK685WYZ9vyPs+KUcG84sjTf1aaO8beAppYJc94knO28PA\nObT6YGQW1RxjH1XiCHFGXF5KL9HXMFfOpLK/FlFt5gUxUlqCKncK1ilyiRtNaNKZ\npJsmBnqPVV/ZbgR/Y1l1ucUT9OoEsPOPC/nBzQj4nue7seACGD9HJlapQml75Ix6\n5Ypmq+KyDU8GX+ejbeTnFY84xNqZPQhE7/lbTHKPj6zLD98IQt4FvOmKzdfZUhIG\nP8iWHYvV5NQ4XQUxu0s0kWJhSuTDZmrg9HtlXD2x1zi8ilAKCoJ7nu/avLvHemO5\nBgNixHMHTILZrd2xZ9xjyNPGi92EDK+WG6BHD3JAgLvbcBqB4eAi9EONj7qmw3Ry\n6FlViwpQjDQf3Aj2JZvGgqtCrj5TlvMXiwTdE3p29JTSiY9JE8jJVuqv93Af/HZJ\njqr1zGh3\n-----END CERTIFICATE-----",
		},
	}
}

func newFullAuthorinoInstance() *api.Authorino {
	name := "a" + string(uuid.NewUUID())
	image := reconcilers.DefaultAuthorinoImage
	replicas := int32(testAuthorinoReplicas)
	tslEnable := true
	portGRPC := int32(30051)
	portHTTP := int32(3000)
	cacheSize := 10
	label := "authorino"
	return &api.Authorino{
		TypeMeta: v1.TypeMeta{
			APIVersion: api.GroupVersion.String(),
			Kind:       "Authorino",
		},
		ObjectMeta: v1.ObjectMeta{
			Name:      name,
			Namespace: testAuthorinoNamespace,
			Labels:    map[string]string{"thisLabel": "willPropagate"},
		},
		Spec: api.AuthorinoSpec{
			Image:           image,
			Replicas:        &replicas,
			ImagePullPolicy: k8score.PullAlways,
			Volumes: api.VolumesSpec{
				Items: []api.VolumeSpec{
					{
						Name:       "external-metadata-server-tls-cert",
						MountPath:  "/etc/ssl/certs",
						ConfigMaps: []string{"external-metadata-server-tls"},
						Items: []k8score.KeyToPath{
							{
								Key:  "tls.crt",
								Path: "tls.crt",
							},
						},
					},
				},
			},
			LogLevel:                 "info",
			LogMode:                  "production",
			ClusterWide:              false,
			AuthConfigLabelSelectors: label,
			SecretLabelSelectors:     label,
			EvaluatorCacheSize:       &cacheSize,
			Listener: api.Listener{
				Tls: api.Tls{
					Enabled: &tslEnable,
					CertSecret: &k8score.LocalObjectReference{
						Name: testCertSecretName,
					},
				},
				Ports: api.Ports{
					GRPC: &portGRPC,
					HTTP: &portHTTP,
				},
			},
			OIDCServer: api.OIDCServer{
				Port: &portHTTP,
				Tls: api.Tls{
					Enabled: &tslEnable,
					CertSecret: &k8score.LocalObjectReference{
						Name: testCertSecretName,
					},
				},
			},
			Tracing: api.Tracing{
				Endpoint: "http://tracing/authorino",
				Tags: map[string]string{
					"env":     "test",
					"version": "1.0.0",
				},
				Insecure: true,
			},
		},
	}
}

func checkAuthorinoArgs(authorinoInstance *api.Authorino, args []string) {
	tslEnable := true

	for _, arg := range args {
		flagAndValue := strings.Split(strings.TrimPrefix(arg, "--"), "=")
		flag := flagAndValue[0]
		var value string
		if len(flagAndValue) > 1 {
			value = strings.Join(flagAndValue[1:], "=")
		}

		switch flag {
		case reconcilers.FlagWatchNamespace:
			Expect(authorinoInstance.Spec.ClusterWide).To(BeFalse())
			Expect(value).Should(Equal(testAuthorinoNamespace))
		case reconcilers.FlagWatchedAuthConfigLabelSelector:
			Expect(value).Should(Equal(authorinoInstance.Spec.AuthConfigLabelSelectors))
		case reconcilers.FlagWatchedSecretLabelSelector:
			Expect(value).Should(Equal(authorinoInstance.Spec.SecretLabelSelectors))
		case reconcilers.FlagSupersedingHostSubsets:
			Expect(authorinoInstance.Spec.SupersedingHostSubsets).To(BeTrue())
		case reconcilers.FlagLogLevel:
			Expect(value).Should(Equal(authorinoInstance.Spec.LogLevel))
		case reconcilers.FlagLogMode:
			Expect(value).Should(Equal(authorinoInstance.Spec.LogMode))
		case reconcilers.FlagTimeout:
			Expect(value).Should(Equal(fmt.Sprintf("%v", *authorinoInstance.Spec.Listener.Timeout)))
		case reconcilers.FlagExtAuthGRPCPort:
			Expect(value).Should(Equal(fmt.Sprintf("%v", *authorinoInstance.Spec.Listener.Ports.GRPC)))
		case reconcilers.FlagExtAuthHTTPPort:
			Expect(value).Should(Equal(fmt.Sprintf("%v", *authorinoInstance.Spec.Listener.Ports.HTTP)))
		case reconcilers.FlagTlsCertPath, reconcilers.FlagTlsCertKeyPath:
			Expect(authorinoInstance.Spec.Listener.Tls.Enabled).Should(SatisfyAny(BeNil(), Equal(&tslEnable)))
			Expect(value).Should(SatisfyAny(Equal(reconcilers.DefaultTlsCertPath), Equal(reconcilers.DefaultTlsCertKeyPath)))
		case reconcilers.FlagOidcHTTPPort:
			Expect(value).Should(Equal(fmt.Sprintf("%v", *authorinoInstance.Spec.OIDCServer.Port)))
		case reconcilers.FlagOidcTLSCertPath, reconcilers.FlagOidcTLSCertKeyPath:
			Expect(authorinoInstance.Spec.OIDCServer.Tls.Enabled).To(SatisfyAny(Equal(&tslEnable), BeNil()))
			Expect(value).Should(SatisfyAny(Equal(reconcilers.DefaultOidcTlsCertPath), Equal(reconcilers.DefaultOidcTlsCertKeyPath)))
		case reconcilers.FlagEvaluatorCacheSize:
			Expect(value).Should(Equal(fmt.Sprintf("%v", *authorinoInstance.Spec.EvaluatorCacheSize)))
		case reconcilers.FlagTracingServiceEndpoint:
			Expect(value).Should(Equal(authorinoInstance.Spec.Tracing.Endpoint))
		case reconcilers.FlagTracingServiceTag:
			kv := strings.Split(value, "=")
			Expect(len(kv)).Should(Equal(2))
			Expect(kv[1]).Should(Equal(authorinoInstance.Spec.Tracing.Tags[kv[0]]))
		case reconcilers.FlagTracingServiceInsecure:
			Expect(authorinoInstance.Spec.Tracing.Insecure).To(BeTrue())
		case reconcilers.FlagDeepMetricsEnabled:
			Expect(authorinoInstance.Spec.Metrics.DeepMetricsEnabled).ShouldNot(BeNil())
			Expect(*authorinoInstance.Spec.Metrics.DeepMetricsEnabled).To(BeTrue())
		case reconcilers.FlagMetricsAddr:
			metricsAddr := fmt.Sprintf(":%d", reconcilers.DefaultMetricsServicePort)
			if port := authorinoInstance.Spec.Metrics.Port; port != nil {
				metricsAddr = fmt.Sprintf(":%d", *port)
			}
			Expect(value).Should(Equal(metricsAddr))
		case reconcilers.FlagHealthProbeAddr:
			healthProbeAddr := fmt.Sprintf(":%d", reconcilers.DefaultHealthProbePort)
			if port := authorinoInstance.Spec.Healthz.Port; port != nil {
				healthProbeAddr = fmt.Sprintf(":%d", *port)
			}
			Expect(value).Should(Equal(healthProbeAddr))
		case reconcilers.FlagEnableLeaderElection:
			replicas := authorinoInstance.Spec.Replicas
			if replicas == nil {
				value := int32(0)
				replicas = &value
			}
			Expect(*replicas > 1).To(BeTrue())
		case reconcilers.FlagMaxHttpRequestBodySize:
			Expect(value).Should(Equal(fmt.Sprintf("%v", *authorinoInstance.Spec.Listener.MaxHttpRequestBodySize)))
		}
	}
}

func checkAuthorinoEnvVar(authorinoInstance *api.Authorino, envs []k8score.EnvVar) {
	tslEnable := true

	for _, env := range envs {
		switch env.Name {
		case reconcilers.EnvWatchNamespace:
			Expect(authorinoInstance.Spec.ClusterWide).To(BeFalse())
			Expect(env.Value).Should(Equal(testAuthorinoNamespace))
		case reconcilers.EnvAuthConfigLabelSelector:
			Expect(env.Value).Should(Equal(authorinoInstance.Spec.AuthConfigLabelSelectors))
		case reconcilers.EnvSecretLabelSelector:
			Expect(env.Value).Should(Equal(authorinoInstance.Spec.SecretLabelSelectors))
		case reconcilers.EnvEvaluatorCacheSize:
			Expect(env.Value).Should(Equal(fmt.Sprintf("%v", *authorinoInstance.Spec.EvaluatorCacheSize)))
		case reconcilers.EnvDeepMetricsEnabled:
			Expect(env.Value).Should(Equal(fmt.Sprintf("%v", *authorinoInstance.Spec.Metrics.DeepMetricsEnabled)))
		case reconcilers.EnvLogLevel:
			Expect(env.Value).Should(Equal(authorinoInstance.Spec.LogLevel))
		case reconcilers.EnvLogMode:
			Expect(env.Value).Should(Equal(authorinoInstance.Spec.LogMode))
		case reconcilers.EnvExtAuthGRPCPort:
			Expect(env.Value).Should(Equal(fmt.Sprintf("%v", *authorinoInstance.Spec.Listener.Ports.GRPC)))
		case reconcilers.EnvExtAuthHTTPPort:
			Expect(env.Value).Should(Equal(fmt.Sprintf("%v", *authorinoInstance.Spec.Listener.Ports.HTTP)))
		case reconcilers.EnvTlsCert, reconcilers.EnvTlsCertKey:
			Expect(authorinoInstance.Spec.Listener.Tls.Enabled).Should(SatisfyAny(BeNil(), Equal(&tslEnable)))
			Expect(env.Value).Should(SatisfyAny(Equal(reconcilers.DefaultTlsCertPath), Equal(reconcilers.DefaultTlsCertKeyPath)))
		case reconcilers.EnvTimeout:
			Expect(env.Value).Should(Equal(fmt.Sprintf("%v", *authorinoInstance.Spec.Listener.Timeout)))
		case reconcilers.EnvMaxHttpRequestBodySize:
			Expect(env.Value).Should(Equal(fmt.Sprintf("%v", *authorinoInstance.Spec.Listener.MaxHttpRequestBodySize)))
		case reconcilers.EnvOIDCHTTPPort:
			Expect(env.Value).Should(Equal(fmt.Sprintf("%v", *authorinoInstance.Spec.OIDCServer.Port)))
		case reconcilers.EnvOidcTlsCertPath, reconcilers.EnvOidcTlsCertKeyPath:
			Expect(authorinoInstance.Spec.OIDCServer.Tls.Enabled).To(SatisfyAny(Equal(&tslEnable), BeNil()))
			Expect(env.Value).Should(SatisfyAny(Equal(reconcilers.DefaultOidcTlsCertPath), Equal(reconcilers.DefaultOidcTlsCertKeyPath)))
		}
	}
}
