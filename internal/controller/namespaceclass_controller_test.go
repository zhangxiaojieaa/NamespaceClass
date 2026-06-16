/*
Copyright 2026 zhangxiaojieaa.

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

package controller

import (
	"context"
	"encoding/json"
	"fmt"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/restmapper"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	namespacev1alpha1 "github.com/zhangxiaojieaa/NamespaceClass/api/v1alpha1"
)

const testControllerNamespace = "namespaceclass-controller-test"

var _ = Describe("NamespaceClass Controller", func() {
	ctx := context.Background()

	It("creates class resources in a labeled namespace", func() {
		reconciler := newTestReconciler()
		className := "public-network-create"
		namespaceName := "namespaceclass-create"

		createNamespaceClass(ctx, className, serviceAccountTemplate("default-public-sa"))
		createNamespace(ctx, namespaceName, className)
		defer cleanupNamespaceAndClass(ctx, namespaceName, className)

		_, err := reconciler.Reconcile(ctx, namespaceRequest(namespaceName))
		Expect(err).NotTo(HaveOccurred())

		serviceAccount := &corev1.ServiceAccount{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Namespace: namespaceName, Name: "default-public-sa"}, serviceAccount)).To(Succeed())
		Expect(serviceAccount.Labels).To(HaveKeyWithValue(ManagedLabelKey, managedLabelValue))
		Expect(serviceAccount.Labels).To(HaveKeyWithValue(ManagedClassLabelKey, className))
		Expect(serviceAccount.Labels).To(HaveKeyWithValue(ManagedNamespaceLabelKey, namespaceName))

		namespace := &corev1.Namespace{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: namespaceName}, namespace)).To(Succeed())

		inventoryConfig := &corev1.ConfigMap{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Namespace: testControllerNamespace, Name: inventoryConfigMapNameForNamespace(namespaceName)}, inventoryConfig)).To(Succeed())
		Expect(inventoryConfig.Labels).To(HaveKeyWithValue(ManagedLabelKey, managedLabelValue))
		Expect(inventoryConfig.Labels).To(HaveKeyWithValue(ManagedNamespaceLabelKey, namespaceName))

		inventory, err := reconciler.readInventory(ctx, namespace)
		Expect(err).NotTo(HaveOccurred())
		Expect(inventory).To(ConsistOf(inventoryEntry{
			APIVersion: "v1",
			Kind:       "ServiceAccount",
			Resource:   "serviceaccounts",
			Name:       "default-public-sa",
		}))
	})

	It("deletes old managed resources when a namespace switches classes", func() {
		reconciler := newTestReconciler()
		namespaceName := "namespaceclass-switch"
		publicClass := "public-network-switch"
		internalClass := "internal-network-switch"

		createNamespaceClass(ctx, publicClass, serviceAccountTemplate("public-sa"))
		createNamespaceClass(ctx, internalClass, serviceAccountTemplate("internal-sa"))
		createNamespace(ctx, namespaceName, publicClass)
		defer cleanupNamespaceAndClass(ctx, namespaceName, publicClass, internalClass)

		_, err := reconciler.Reconcile(ctx, namespaceRequest(namespaceName))
		Expect(err).NotTo(HaveOccurred())

		namespace := &corev1.Namespace{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: namespaceName}, namespace)).To(Succeed())
		namespace.Labels[NamespaceClassLabelKey] = internalClass
		Expect(k8sClient.Update(ctx, namespace)).To(Succeed())

		_, err = reconciler.Reconcile(ctx, namespaceRequest(namespaceName))
		Expect(err).NotTo(HaveOccurred())

		oldServiceAccount := &corev1.ServiceAccount{}
		err = k8sClient.Get(ctx, types.NamespacedName{Namespace: namespaceName, Name: "public-sa"}, oldServiceAccount)
		Expect(apierrors.IsNotFound(err)).To(BeTrue())

		newServiceAccount := &corev1.ServiceAccount{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Namespace: namespaceName, Name: "internal-sa"}, newServiceAccount)).To(Succeed())
		Expect(newServiceAccount.Labels).To(HaveKeyWithValue(ManagedClassLabelKey, internalClass))
	})

	It("deletes managed resources and inventory when the namespace label is removed", func() {
		reconciler := newTestReconciler()
		className := "public-network-remove-label"
		namespaceName := "namespaceclass-remove-label"

		createNamespaceClass(ctx, className, serviceAccountTemplate("removed-sa"), configMapTemplate("removed-config"))
		createNamespace(ctx, namespaceName, className)
		defer cleanupNamespaceAndClass(ctx, namespaceName, className)

		_, err := reconciler.Reconcile(ctx, namespaceRequest(namespaceName))
		Expect(err).NotTo(HaveOccurred())

		namespace := &corev1.Namespace{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: namespaceName}, namespace)).To(Succeed())
		delete(namespace.Labels, NamespaceClassLabelKey)
		Expect(k8sClient.Update(ctx, namespace)).To(Succeed())

		_, err = reconciler.Reconcile(ctx, namespaceRequest(namespaceName))
		Expect(err).NotTo(HaveOccurred())

		serviceAccount := &corev1.ServiceAccount{}
		err = k8sClient.Get(ctx, types.NamespacedName{Namespace: namespaceName, Name: "removed-sa"}, serviceAccount)
		Expect(apierrors.IsNotFound(err)).To(BeTrue())

		configMap := &corev1.ConfigMap{}
		err = k8sClient.Get(ctx, types.NamespacedName{Namespace: namespaceName, Name: "removed-config"}, configMap)
		Expect(apierrors.IsNotFound(err)).To(BeTrue())

		inventoryConfig := &corev1.ConfigMap{}
		err = k8sClient.Get(ctx, types.NamespacedName{Namespace: testControllerNamespace, Name: inventoryConfigMapNameForNamespace(namespaceName)}, inventoryConfig)
		Expect(apierrors.IsNotFound(err)).To(BeTrue())
	})

	It("deletes controller namespace inventory when the target namespace is gone", func() {
		reconciler := newTestReconciler()
		namespaceName := "namespaceclass-gone"

		Expect(k8sClient.Create(ctx, inventoryConfigMap(testControllerNamespace, namespaceName, "[]"))).To(Succeed())

		_, err := reconciler.Reconcile(ctx, namespaceRequest(namespaceName))
		Expect(err).NotTo(HaveOccurred())

		inventoryConfig := &corev1.ConfigMap{}
		err = k8sClient.Get(ctx, types.NamespacedName{Namespace: testControllerNamespace, Name: inventoryConfigMapNameForNamespace(namespaceName)}, inventoryConfig)
		Expect(apierrors.IsNotFound(err)).To(BeTrue())
	})

	It("reconciles matching namespaces when a class changes", func() {
		reconciler := newTestReconciler()
		className := "public-network-update"
		namespaceName := "namespaceclass-class-update"

		createNamespaceClass(ctx, className, serviceAccountTemplate("first-sa"))
		createNamespace(ctx, namespaceName, className)
		defer cleanupNamespaceAndClass(ctx, namespaceName, className)

		_, err := reconciler.Reconcile(ctx, namespaceRequest(namespaceName))
		Expect(err).NotTo(HaveOccurred())

		namespaceClass := &namespacev1alpha1.NamespaceClass{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: className}, namespaceClass)).To(Succeed())
		namespaceClass.Spec.Resources = []runtime.RawExtension{serviceAccountTemplate("second-sa")}
		Expect(k8sClient.Update(ctx, namespaceClass)).To(Succeed())

		_, err = reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{Name: className}})
		Expect(err).NotTo(HaveOccurred())

		first := &corev1.ServiceAccount{}
		err = k8sClient.Get(ctx, types.NamespacedName{Namespace: namespaceName, Name: "first-sa"}, first)
		Expect(apierrors.IsNotFound(err)).To(BeTrue())

		second := &corev1.ServiceAccount{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Namespace: namespaceName, Name: "second-sa"}, second)).To(Succeed())

		reconciledClass := &namespacev1alpha1.NamespaceClass{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: className}, reconciledClass)).To(Succeed())
		Expect(reconciledClass.Status.MatchedNamespaces).To(Equal(int32(1)))
		Expect(reconciledClass.Status.ReconciledNamespaces).To(Equal(int32(1)))
		Expect(reconciledClass.Status.NamespaceNames).To(ConsistOf(namespaceName))
	})

	It("records apply errors for namespaces that reference a deleted class", func() {
		reconciler := newTestReconciler()
		className := "public-network-delete"
		namespaceName := "namespaceclass-class-delete"

		createNamespaceClass(ctx, className, serviceAccountTemplate("kept-sa"))
		createNamespace(ctx, namespaceName, className)
		defer cleanupNamespaceAndClass(ctx, namespaceName, className)

		_, err := reconciler.Reconcile(ctx, namespaceRequest(namespaceName))
		Expect(err).NotTo(HaveOccurred())

		Expect(k8sClient.Delete(ctx, &namespacev1alpha1.NamespaceClass{ObjectMeta: metav1.ObjectMeta{Name: className}})).To(Succeed())

		_, err = reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{Name: className}})
		Expect(err).NotTo(HaveOccurred())

		namespace := &corev1.Namespace{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: namespaceName}, namespace)).To(Succeed())
		Expect(namespace.Annotations).To(HaveKeyWithValue(ApplyErrorAnnotationKey, ContainSubstring("namespace references missing NamespaceClass")))

		serviceAccount := &corev1.ServiceAccount{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Namespace: namespaceName, Name: "kept-sa"}, serviceAccount)).To(Succeed())

		inventoryConfig := &corev1.ConfigMap{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Namespace: testControllerNamespace, Name: inventoryConfigMapNameForNamespace(namespaceName)}, inventoryConfig)).To(Succeed())
	})

	It("does not adopt an existing unmanaged resource", func() {
		reconciler := newTestReconciler()
		className := "public-network-conflict"
		namespaceName := "namespaceclass-conflict"

		createNamespaceClass(ctx, className, serviceAccountTemplate("conflict-sa"))
		createNamespace(ctx, namespaceName, className)
		defer cleanupNamespaceAndClass(ctx, namespaceName, className)

		Expect(k8sClient.Create(ctx, &corev1.ServiceAccount{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "conflict-sa",
				Namespace: namespaceName,
			},
		})).To(Succeed())

		_, err := reconciler.Reconcile(ctx, namespaceRequest(namespaceName))
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("already exists and is not managed"))

		existing := &corev1.ServiceAccount{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Namespace: namespaceName, Name: "conflict-sa"}, existing)).To(Succeed())
		Expect(existing.Labels).NotTo(HaveKey(ManagedLabelKey))

		failedNamespace := &corev1.Namespace{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: namespaceName}, failedNamespace)).To(Succeed())
		Expect(failedNamespace.Annotations).To(HaveKeyWithValue(ApplyErrorAnnotationKey, ContainSubstring("already exists and is not managed")))

		Expect(k8sClient.Delete(ctx, existing)).To(Succeed())
		_, err = reconciler.Reconcile(ctx, namespaceRequest(namespaceName))
		Expect(err).NotTo(HaveOccurred())

		recoveredNamespace := &corev1.Namespace{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: namespaceName}, recoveredNamespace)).To(Succeed())
		Expect(recoveredNamespace.Annotations).NotTo(HaveKey(ApplyErrorAnnotationKey))
	})

	It("does not read an unmanaged inventory ConfigMap from the controller namespace", func() {
		reconciler := newTestReconciler()
		className := "public-network-inventory-conflict"
		namespaceName := "namespaceclass-inventory-conflict"

		createNamespaceClass(ctx, className, serviceAccountTemplate("managed-sa"))
		createNamespace(ctx, namespaceName, className)
		defer cleanupNamespaceAndClass(ctx, namespaceName, className)

		Expect(k8sClient.Create(ctx, &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{
				Name:      inventoryConfigMapNameForNamespace(namespaceName),
				Namespace: testControllerNamespace,
			},
			Data: map[string]string{
				inventoryConfigMapKey: "[]",
			},
		})).To(Succeed())

		_, err := reconciler.Reconcile(ctx, namespaceRequest(namespaceName))
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("already exists and is not managed"))

		namespace := &corev1.Namespace{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: namespaceName}, namespace)).To(Succeed())
		Expect(namespace.Annotations).To(HaveKeyWithValue(ApplyErrorAnnotationKey, ContainSubstring("inventory ConfigMap")))
	})

	It("marks a class invalid when a template is cluster-scoped", func() {
		reconciler := newTestReconciler()
		className := "invalid-cluster-scoped"
		namespaceName := "namespaceclass-invalid-template"

		createNamespaceClass(ctx, className, namespaceTemplate("not-allowed"))
		createNamespace(ctx, namespaceName, className)
		defer cleanupNamespaceAndClass(ctx, namespaceName, className)

		_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{Name: className}})
		Expect(err).NotTo(HaveOccurred())

		namespaceClass := &namespacev1alpha1.NamespaceClass{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: className}, namespaceClass)).To(Succeed())
		Expect(meta.FindStatusCondition(namespaceClass.Status.Conditions, ConditionValid).Status).To(Equal(metav1.ConditionFalse))
		Expect(meta.FindStatusCondition(namespaceClass.Status.Conditions, ConditionInvalidTemplate).Status).To(Equal(metav1.ConditionTrue))
		Expect(namespaceClass.Status.MatchedNamespaces).To(Equal(int32(0)))
		Expect(namespaceClass.Status.ReconciledNamespaces).To(Equal(int32(0)))

		_, err = reconciler.Reconcile(ctx, namespaceRequest(namespaceName))
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("cluster-scoped"))

		namespace := &corev1.Namespace{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: namespaceName}, namespace)).To(Succeed())
		Expect(namespace.Annotations).To(HaveKeyWithValue(ApplyErrorAnnotationKey, ContainSubstring("cluster-scoped")))

		inventoryConfig := &corev1.ConfigMap{}
		err = k8sClient.Get(ctx, types.NamespacedName{Namespace: testControllerNamespace, Name: inventoryConfigMapNameForNamespace(namespaceName)}, inventoryConfig)
		Expect(apierrors.IsNotFound(err)).To(BeTrue())
	})

	It("rejects templates that would overwrite controller namespace inventory", func() {
		reconciler := newTestReconciler()
		className := "invalid-reserved-inventory"

		createNamespaceClass(ctx, className, configMapTemplate(inventoryConfigMapNameForNamespace(testControllerNamespace)))
		labelNamespace(ctx, testControllerNamespace, className)
		defer cleanupNamespaceAndClass(ctx, "", className)
		defer labelNamespace(ctx, testControllerNamespace, "")

		_, err := reconciler.Reconcile(ctx, namespaceRequest(testControllerNamespace))
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("reserved inventory ConfigMap name"))
	})
})

func newTestReconciler() *NamespaceClassReconciler {
	ensureNamespace(context.Background(), testControllerNamespace)

	dynamicClient, err := dynamic.NewForConfig(cfg)
	Expect(err).NotTo(HaveOccurred())

	discoveryClient, err := discovery.NewDiscoveryClientForConfig(cfg)
	Expect(err).NotTo(HaveOccurred())

	groupResources, err := restmapper.GetAPIGroupResources(discoveryClient)
	Expect(err).NotTo(HaveOccurred())

	return &NamespaceClassReconciler{
		Client:              k8sClient,
		Scheme:              k8sClient.Scheme(),
		DynamicClient:       dynamicClient,
		RESTMapper:          restmapper.NewDiscoveryRESTMapper(groupResources),
		ControllerNamespace: testControllerNamespace,
	}
}

func namespaceRequest(name string) reconcile.Request {
	return reconcile.Request{
		NamespacedName: types.NamespacedName{
			Namespace: namespaceRequestMarker,
			Name:      name,
		},
	}
}

func createNamespace(ctx context.Context, name, className string) {
	namespace := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
			Labels: map[string]string{
				NamespaceClassLabelKey: className,
			},
		},
	}
	Expect(k8sClient.Create(ctx, namespace)).To(Succeed())
}

func ensureNamespace(ctx context.Context, name string) {
	err := k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name}})
	if apierrors.IsAlreadyExists(err) {
		return
	}
	Expect(err).NotTo(HaveOccurred())
}

func labelNamespace(ctx context.Context, name, className string) {
	namespace := &corev1.Namespace{}
	Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name}, namespace)).To(Succeed())
	if className == "" {
		delete(namespace.Labels, NamespaceClassLabelKey)
	} else {
		if namespace.Labels == nil {
			namespace.Labels = map[string]string{}
		}
		namespace.Labels[NamespaceClassLabelKey] = className
	}
	Expect(k8sClient.Update(ctx, namespace)).To(Succeed())
}

func createNamespaceClass(ctx context.Context, name string, resources ...runtime.RawExtension) {
	namespaceClass := &namespacev1alpha1.NamespaceClass{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: namespacev1alpha1.NamespaceClassSpec{
			Resources: resources,
		},
	}
	Expect(k8sClient.Create(ctx, namespaceClass)).To(Succeed())
}

func cleanupNamespaceAndClass(ctx context.Context, namespaceName string, classNames ...string) {
	if namespaceName != "" {
		_ = k8sClient.Delete(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespaceName}})
		_ = k8sClient.Delete(ctx, &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{
				Name:      inventoryConfigMapNameForNamespace(namespaceName),
				Namespace: testControllerNamespace,
			},
		})
	}

	for _, className := range classNames {
		_ = k8sClient.Delete(ctx, &namespacev1alpha1.NamespaceClass{ObjectMeta: metav1.ObjectMeta{Name: className}})
	}
}

func serviceAccountTemplate(name string) runtime.RawExtension {
	return rawTemplate(map[string]any{
		"apiVersion": "v1",
		"kind":       "ServiceAccount",
		"metadata": map[string]any{
			"name": name,
		},
	})
}

func namespaceTemplate(name string) runtime.RawExtension {
	return rawTemplate(map[string]any{
		"apiVersion": "v1",
		"kind":       "Namespace",
		"metadata": map[string]any{
			"name": name,
		},
	})
}

func configMapTemplate(name string) runtime.RawExtension {
	return rawTemplate(map[string]any{
		"apiVersion": "v1",
		"kind":       "ConfigMap",
		"metadata": map[string]any{
			"name": name,
		},
	})
}

func rawTemplate(obj map[string]any) runtime.RawExtension {
	raw, err := json.Marshal(obj)
	Expect(err).NotTo(HaveOccurred(), fmt.Sprintf("failed to marshal template %#v", obj))
	return runtime.RawExtension{Raw: raw}
}
