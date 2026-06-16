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
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/client-go/dynamic"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	namespacev1alpha1 "github.com/zhangxiaojieaa/NamespaceClass/api/v1alpha1"
)

const (
	NamespaceClassLabelKey     = "namespaceclass.akuity.io/name"
	ApplyErrorAnnotationKey    = "namespaceclass.akuity.io/apply-error"
	ManagedLabelKey            = "namespaceclass.akuity.io/managed"
	ManagedClassLabelKey       = "namespaceclass.akuity.io/class"
	ManagedNamespaceLabelKey   = "namespaceclass.akuity.io/namespace"
	ManagedResourceKeyAnnotKey = "namespaceclass.akuity.io/resource-key"

	inventoryConfigMapNamePrefix = "namespaceclass-inventory-"
	inventoryConfigMapKey        = "inventory.json"

	managedLabelValue      = "true"
	namespaceRequestMarker = "__namespaceclass_namespace__"

	ConditionValid           = "Valid"
	ConditionInvalidTemplate = "InvalidTemplate"
	ConditionReconcileFailed = "ReconcileFailed"
)

// NamespaceClassReconciler reconciles NamespaceClass resources and namespaces
// that select them.
type NamespaceClassReconciler struct {
	client.Client
	Scheme              *runtime.Scheme
	DynamicClient       dynamic.Interface
	RESTMapper          meta.RESTMapper
	ControllerNamespace string
}

type inventoryEntry struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Resource   string `json:"resource"`
	Name       string `json:"name"`
}

type desiredResource struct {
	Entry   inventoryEntry
	Mapping *meta.RESTMapping
	Object  *unstructured.Unstructured
}

// +kubebuilder:rbac:groups=namespace.akuity.io,resources=namespaceclasses,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=namespace.akuity.io,resources=namespaceclasses/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=namespace.akuity.io,resources=namespaceclasses/finalizers,verbs=update
// +kubebuilder:rbac:groups="",resources=namespaces,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups="",resources=serviceaccounts;configmaps;secrets,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=networking.k8s.io,resources=networkpolicies,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=roles;rolebindings,verbs=get;list;watch;create;update;patch;delete

// Reconcile handles two request shapes:
//   - NamespaceClass requests use the class name and an empty namespace.
//   - Namespace requests use the namespace name and namespaceRequestMarker.
func (r *NamespaceClassReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	if req.Namespace == namespaceRequestMarker {
		namespace := &corev1.Namespace{}
		if err := r.Get(ctx, types.NamespacedName{Name: req.Name}, namespace); err != nil {
			if apierrors.IsNotFound(err) {
				return ctrl.Result{}, r.deleteInventoryConfigMap(ctx, req.Name)
			}
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: time.Minute * 5}, r.reconcileNamespaceAndRecordResult(ctx, namespace)
	}

	namespaceClass := &namespacev1alpha1.NamespaceClass{}
	if err := r.Get(ctx, req.NamespacedName, namespaceClass); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, r.recordMissingClassForNamespaces(ctx, req.Name)
		}
		return ctrl.Result{}, err
	}

	return ctrl.Result{}, r.reconcileNamespaceClass(ctx, namespaceClass)
}

func (r *NamespaceClassReconciler) recordMissingClassForNamespaces(ctx context.Context, className string) error {
	namespaceList := &corev1.NamespaceList{}
	if err := r.List(ctx, namespaceList, client.MatchingLabels{NamespaceClassLabelKey: className}); err != nil {
		return err
	}

	message := fmt.Sprintf("namespace references missing NamespaceClass %q", className)
	var errs []error
	for i := range namespaceList.Items {
		namespace := &namespaceList.Items[i]
		if err := r.writeNamespaceApplyError(ctx, namespace.Name, message); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", namespace.Name, err))
		}
	}
	return errors.Join(errs...)
}

func (r *NamespaceClassReconciler) reconcileNamespaceClass(ctx context.Context, namespaceClass *namespacev1alpha1.NamespaceClass) error {
	log := logf.FromContext(ctx)
	original := namespaceClass.DeepCopy()

	_, validateErr := r.desiredResourcesForClass(namespaceClass, "")
	if validateErr != nil {
		setClassValidationStatus(namespaceClass, false, validateErr.Error())
		namespaceClass.Status.ObservedGeneration = namespaceClass.Generation
		namespaceClass.Status.MatchedNamespaces = 0
		namespaceClass.Status.ReconciledNamespaces = 0
		namespaceClass.Status.NamespaceNames = nil
		return r.patchNamespaceClassStatus(ctx, original, namespaceClass)
	}

	namespaceList := &corev1.NamespaceList{}
	if err := r.List(ctx, namespaceList, client.MatchingLabels{NamespaceClassLabelKey: namespaceClass.Name}); err != nil {
		return err
	}

	namespaceNames := make([]string, 0, len(namespaceList.Items))
	var reconciled int32
	var reconcileErrors []error

	for i := range namespaceList.Items {
		namespace := &namespaceList.Items[i]
		namespaceNames = append(namespaceNames, namespace.Name)

		if err := r.reconcileNamespaceAndRecordResult(ctx, namespace); err != nil {
			reconcileErrors = append(reconcileErrors, fmt.Errorf("%s: %w", namespace.Name, err))
			log.Error(err, "Failed to reconcile namespace for NamespaceClass", "namespaceClass", namespaceClass.Name, "namespace", namespace.Name)
			continue
		}
		reconciled++
	}

	sort.Strings(namespaceNames)
	namespaceClass.Status.ObservedGeneration = namespaceClass.Generation
	namespaceClass.Status.MatchedNamespaces = int32(len(namespaceNames))
	namespaceClass.Status.ReconciledNamespaces = reconciled
	namespaceClass.Status.NamespaceNames = namespaceNames
	setClassValidationStatus(namespaceClass, true, "All resource templates are valid.")

	if len(reconcileErrors) > 0 {
		meta.SetStatusCondition(&namespaceClass.Status.Conditions, metav1.Condition{
			Type:               ConditionReconcileFailed,
			Status:             metav1.ConditionTrue,
			Reason:             "NamespaceReconcileFailed",
			Message:            joinErrors(reconcileErrors),
			ObservedGeneration: namespaceClass.Generation,
		})
	} else {
		meta.SetStatusCondition(&namespaceClass.Status.Conditions, metav1.Condition{
			Type:               ConditionReconcileFailed,
			Status:             metav1.ConditionFalse,
			Reason:             "ReconcileSucceeded",
			Message:            "All matching namespaces reconciled successfully.",
			ObservedGeneration: namespaceClass.Generation,
		})
	}

	if err := r.patchNamespaceClassStatus(ctx, original, namespaceClass); err != nil {
		return err
	}

	if len(reconcileErrors) > 0 {
		return errors.Join(reconcileErrors...)
	}
	return nil
}

func (r *NamespaceClassReconciler) reconcileNamespaceAndRecordResult(ctx context.Context, namespace *corev1.Namespace) error {
	err := r.reconcileNamespace(ctx, namespace)
	if err != nil {
		if recordErr := r.writeNamespaceApplyError(ctx, namespace.Name, err.Error()); recordErr != nil {
			return errors.Join(err, fmt.Errorf("record namespace apply error: %w", recordErr))
		}
		return err
	}
	return r.writeNamespaceApplyError(ctx, namespace.Name, "")
}

func (r *NamespaceClassReconciler) reconcileNamespace(ctx context.Context, namespace *corev1.Namespace) error {
	if namespace.DeletionTimestamp != nil {
		return r.deleteInventoryConfigMap(ctx, namespace.Name)
	}

	previousInventory, err := r.readInventory(ctx, namespace)
	if err != nil {
		return err
	}

	className := namespace.Labels[NamespaceClassLabelKey]
	if className == "" {
		if err := r.deleteStaleResources(ctx, namespace.Name, previousInventory, nil); err != nil {
			return err
		}
		return r.writeInventory(ctx, namespace, nil)
	}

	namespaceClass := &namespacev1alpha1.NamespaceClass{}
	if err := r.Get(ctx, types.NamespacedName{Name: className}, namespaceClass); err != nil {
		if apierrors.IsNotFound(err) {
			return fmt.Errorf("namespace references missing NamespaceClass %q", className)
		}
		return err
	}

	desired, err := r.desiredResourcesForClass(namespaceClass, namespace.Name)
	if err != nil {
		return err
	}

	desiredKeys := sets.New[string]()
	nextInventory := make([]inventoryEntry, 0, len(desired))
	for _, resource := range desired {
		if err := r.applyManagedResource(ctx, namespace.Name, className, resource); err != nil {
			return err
		}
		desiredKeys.Insert(resource.Entry.Key())
		nextInventory = append(nextInventory, resource.Entry)
	}

	if err := r.deleteStaleResources(ctx, namespace.Name, previousInventory, desiredKeys); err != nil {
		return err
	}

	sort.Slice(nextInventory, func(i, j int) bool {
		return nextInventory[i].Key() < nextInventory[j].Key()
	})
	return r.writeInventory(ctx, namespace, nextInventory)
}

func (r *NamespaceClassReconciler) desiredResourcesForClass(namespaceClass *namespacev1alpha1.NamespaceClass, namespaceName string) ([]desiredResource, error) {
	seen := sets.New[string]()
	desired := make([]desiredResource, 0, len(namespaceClass.Spec.Resources))

	for i, raw := range namespaceClass.Spec.Resources {
		obj, err := decodeTemplate(raw)
		if err != nil {
			return nil, fmt.Errorf("resource template %d is invalid: %w", i, err)
		}

		gvk := obj.GroupVersionKind()
		if gvk.Empty() || gvk.Kind == "" || gvk.Version == "" {
			return nil, fmt.Errorf("resource template %d must set apiVersion and kind", i)
		}
		if obj.GetName() == "" {
			return nil, fmt.Errorf("resource template %d (%s) must set metadata.name", i, gvk.String())
		}

		mapping, err := r.RESTMapper.RESTMapping(gvk.GroupKind(), gvk.Version)
		if err != nil {
			return nil, fmt.Errorf("resource template %d (%s) cannot be mapped: %w", i, gvk.String(), err)
		}
		if mapping.Scope.Name() != meta.RESTScopeNameNamespace {
			return nil, fmt.Errorf("resource template %d (%s) is cluster-scoped; only namespaced resources are supported", i, gvk.String())
		}

		if namespaceName != "" {
			obj.SetNamespace(namespaceName)
		} else {
			obj.SetNamespace("")
		}

		entry := inventoryEntry{
			APIVersion: gvk.GroupVersion().String(),
			Kind:       gvk.Kind,
			Resource:   mapping.Resource.Resource,
			Name:       obj.GetName(),
		}
		if namespaceName != "" &&
			namespaceName == r.ControllerNamespace &&
			entry.Resource == "configmaps" &&
			entry.Name == inventoryConfigMapNameForNamespace(namespaceName) {
			return nil, fmt.Errorf("resource template %d (%s) uses reserved inventory ConfigMap name %q", i, gvk.String(), inventoryConfigMapNameForNamespace(namespaceName))
		}
		if seen.Has(entry.Key()) {
			return nil, fmt.Errorf("duplicate resource template %q", entry.Key())
		}
		seen.Insert(entry.Key())

		desired = append(desired, desiredResource{
			Entry:   entry,
			Mapping: mapping,
			Object:  obj,
		})
	}

	return desired, nil
}

func (r *NamespaceClassReconciler) applyManagedResource(ctx context.Context, namespaceName, className string, resource desiredResource) error {
	obj := resource.Object.DeepCopy()
	ensureManagedMetadata(obj, namespaceName, className, resource.Entry)

	resourceClient := r.DynamicClient.Resource(resource.Mapping.Resource).Namespace(namespaceName)
	existing, err := resourceClient.Get(ctx, obj.GetName(), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, createErr := resourceClient.Create(ctx, obj, metav1.CreateOptions{})
		return createErr
	}
	if err != nil {
		return err
	}

	if !isManagedByNamespace(existing, namespaceName) {
		return fmt.Errorf("%s %s/%s already exists and is not managed by NamespaceClass", resource.Entry.Kind, namespaceName, resource.Entry.Name)
	}

	obj.SetResourceVersion(existing.GetResourceVersion())
	_, err = resourceClient.Update(ctx, obj, metav1.UpdateOptions{})
	return err
}

func (r *NamespaceClassReconciler) deleteStaleResources(ctx context.Context, namespaceName string, previous []inventoryEntry, desired sets.Set[string]) error {
	var errs []error
	for _, entry := range previous {
		if desired != nil && desired.Has(entry.Key()) {
			continue
		}

		gvr, err := entry.GroupVersionResource()
		if err != nil {
			errs = append(errs, err)
			continue
		}

		resourceClient := r.DynamicClient.Resource(gvr).Namespace(namespaceName)
		existing, err := resourceClient.Get(ctx, entry.Name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !isManagedByNamespace(existing, namespaceName) {
			errs = append(errs, fmt.Errorf("stale resource %q is no longer managed by NamespaceClass", entry.Key()))
			continue
		}

		if err := resourceClient.Delete(ctx, entry.Name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (r *NamespaceClassReconciler) writeNamespaceApplyError(ctx context.Context, namespaceName, message string) error {
	current := &corev1.Namespace{}
	if err := r.Get(ctx, types.NamespacedName{Name: namespaceName}, current); err != nil {
		return err
	}

	before := current.DeepCopy()
	if message == "" {
		if current.Annotations != nil {
			delete(current.Annotations, ApplyErrorAnnotationKey)
			if len(current.Annotations) == 0 {
				current.Annotations = nil
			}
		}
	} else {
		if current.Annotations == nil {
			current.Annotations = map[string]string{}
		}
		current.Annotations[ApplyErrorAnnotationKey] = message
	}

	if reflect.DeepEqual(before.Annotations, current.Annotations) {
		return nil
	}
	return r.Patch(ctx, current, client.MergeFrom(before))
}

func (r *NamespaceClassReconciler) writeInventory(ctx context.Context, namespace *corev1.Namespace, inventory []inventoryEntry) error {
	if len(inventory) == 0 {
		return r.deleteInventoryConfigMap(ctx, namespace.Name)
	}

	raw, err := json.Marshal(inventory)
	if err != nil {
		return err
	}

	desired := inventoryConfigMap(r.ControllerNamespace, namespace.Name, string(raw))
	current := &corev1.ConfigMap{}
	err = r.Get(ctx, types.NamespacedName{Namespace: r.ControllerNamespace, Name: inventoryConfigMapNameForNamespace(namespace.Name)}, current)
	if apierrors.IsNotFound(err) {
		return r.Create(ctx, desired)
	}
	if err != nil {
		return err
	}
	if !isManagedInventoryConfigMap(current, namespace.Name) {
		return fmt.Errorf("inventory ConfigMap %s/%s already exists and is not managed by NamespaceClass", r.ControllerNamespace, inventoryConfigMapNameForNamespace(namespace.Name))
	}

	before := current.DeepCopy()
	current.Labels = desired.Labels
	current.Data = desired.Data
	if !reflect.DeepEqual(before.Labels, current.Labels) || !reflect.DeepEqual(before.Data, current.Data) {
		if err := r.Patch(ctx, current, client.MergeFrom(before)); err != nil {
			return err
		}
	}
	return nil
}

func (r *NamespaceClassReconciler) readInventory(ctx context.Context, namespace *corev1.Namespace) ([]inventoryEntry, error) {
	current := &corev1.ConfigMap{}
	err := r.Get(ctx, types.NamespacedName{Namespace: r.ControllerNamespace, Name: inventoryConfigMapNameForNamespace(namespace.Name)}, current)
	if err == nil {
		if !isManagedInventoryConfigMap(current, namespace.Name) {
			return nil, fmt.Errorf("inventory ConfigMap %s/%s already exists and is not managed by NamespaceClass", r.ControllerNamespace, inventoryConfigMapNameForNamespace(namespace.Name))
		}
		return decodeInventory(current.Data[inventoryConfigMapKey], "inventory ConfigMap")
	}
	if err != nil && !apierrors.IsNotFound(err) {
		return nil, err
	}
	return nil, nil
}

func (r *NamespaceClassReconciler) deleteInventoryConfigMap(ctx context.Context, namespaceName string) error {
	current := &corev1.ConfigMap{}
	err := r.Get(ctx, types.NamespacedName{Namespace: r.ControllerNamespace, Name: inventoryConfigMapNameForNamespace(namespaceName)}, current)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !isManagedInventoryConfigMap(current, namespaceName) {
		return fmt.Errorf("inventory ConfigMap %s/%s already exists and is not managed by NamespaceClass", r.ControllerNamespace, inventoryConfigMapNameForNamespace(namespaceName))
	}
	if err := r.Delete(ctx, current); err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	return nil
}

func inventoryConfigMap(controllerNamespace, namespaceName, rawInventory string) *corev1.ConfigMap {
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      inventoryConfigMapNameForNamespace(namespaceName),
			Namespace: controllerNamespace,
			Labels: map[string]string{
				ManagedLabelKey:          managedLabelValue,
				ManagedNamespaceLabelKey: namespaceName,
			},
		},
		Data: map[string]string{
			inventoryConfigMapKey: rawInventory,
		},
	}
}

func inventoryConfigMapNameForNamespace(namespaceName string) string {
	return inventoryConfigMapNamePrefix + namespaceName
}

func isManagedInventoryConfigMap(configMap *corev1.ConfigMap, namespaceName string) bool {
	labels := configMap.GetLabels()
	return labels[ManagedLabelKey] == managedLabelValue && labels[ManagedNamespaceLabelKey] == namespaceName
}

func (r *NamespaceClassReconciler) patchNamespaceClassStatus(ctx context.Context, original, updated *namespacev1alpha1.NamespaceClass) error {
	if reflect.DeepEqual(original.Status, updated.Status) {
		return nil
	}
	return r.Status().Patch(ctx, updated, client.MergeFrom(original))
}

// SetupWithManager sets up the controller with the Manager.
func (r *NamespaceClassReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if r.ControllerNamespace == "" {
		return errors.New("controller namespace must be set")
	}
	if r.DynamicClient == nil {
		dynamicClient, err := dynamic.NewForConfig(mgr.GetConfig())
		if err != nil {
			return err
		}
		r.DynamicClient = dynamicClient
	}
	if r.RESTMapper == nil {
		r.RESTMapper = mgr.GetRESTMapper()
	}

	return ctrl.NewControllerManagedBy(mgr).
		For(&namespacev1alpha1.NamespaceClass{}).
		Watches(&corev1.Namespace{}, handler.EnqueueRequestsFromMapFunc(r.requestsForNamespace)).
		Named("namespaceclass").
		Complete(r)
}

func (r *NamespaceClassReconciler) requestsForNamespace(_ context.Context, namespace client.Object) []reconcile.Request {
	return []reconcile.Request{{
		NamespacedName: types.NamespacedName{
			Namespace: namespaceRequestMarker,
			Name:      namespace.GetName(),
		},
	}}
}

func decodeTemplate(raw runtime.RawExtension) (*unstructured.Unstructured, error) {
	if len(raw.Raw) == 0 {
		if raw.Object == nil {
			return nil, errors.New("empty resource template")
		}
		if obj, ok := raw.Object.(*unstructured.Unstructured); ok {
			return obj.DeepCopy(), nil
		}
		return nil, fmt.Errorf("unsupported in-memory template type %T", raw.Object)
	}

	obj := &unstructured.Unstructured{}
	if err := json.Unmarshal(raw.Raw, &obj.Object); err != nil {
		return nil, err
	}
	return obj, nil
}

func ensureManagedMetadata(obj *unstructured.Unstructured, namespaceName, className string, entry inventoryEntry) {
	labels := obj.GetLabels()
	if labels == nil {
		labels = map[string]string{}
	}
	labels[ManagedLabelKey] = managedLabelValue
	labels[ManagedClassLabelKey] = className
	labels[ManagedNamespaceLabelKey] = namespaceName
	obj.SetLabels(labels)

	annotations := obj.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	annotations[ManagedResourceKeyAnnotKey] = entry.Key()
	obj.SetAnnotations(annotations)
}

func isManagedByNamespace(obj *unstructured.Unstructured, namespaceName string) bool {
	labels := obj.GetLabels()
	return labels[ManagedLabelKey] == managedLabelValue && labels[ManagedNamespaceLabelKey] == namespaceName
}

func decodeInventory(raw, source string) ([]inventoryEntry, error) {
	if raw == "" {
		return nil, nil
	}
	var inventory []inventoryEntry
	if err := json.Unmarshal([]byte(raw), &inventory); err != nil {
		return nil, fmt.Errorf("invalid %s: %w", source, err)
	}
	return inventory, nil
}

func setClassValidationStatus(namespaceClass *namespacev1alpha1.NamespaceClass, valid bool, message string) {
	if valid {
		meta.SetStatusCondition(&namespaceClass.Status.Conditions, metav1.Condition{
			Type:               ConditionValid,
			Status:             metav1.ConditionTrue,
			Reason:             "ResourcesValidated",
			Message:            message,
			ObservedGeneration: namespaceClass.Generation,
		})
		meta.SetStatusCondition(&namespaceClass.Status.Conditions, metav1.Condition{
			Type:               ConditionInvalidTemplate,
			Status:             metav1.ConditionFalse,
			Reason:             "NoInvalidTemplates",
			Message:            "No invalid templates were found.",
			ObservedGeneration: namespaceClass.Generation,
		})
		return
	}

	meta.SetStatusCondition(&namespaceClass.Status.Conditions, metav1.Condition{
		Type:               ConditionValid,
		Status:             metav1.ConditionFalse,
		Reason:             "InvalidTemplate",
		Message:            message,
		ObservedGeneration: namespaceClass.Generation,
	})
	meta.SetStatusCondition(&namespaceClass.Status.Conditions, metav1.Condition{
		Type:               ConditionInvalidTemplate,
		Status:             metav1.ConditionTrue,
		Reason:             "TemplateValidationFailed",
		Message:            message,
		ObservedGeneration: namespaceClass.Generation,
	})
	meta.SetStatusCondition(&namespaceClass.Status.Conditions, metav1.Condition{
		Type:               ConditionReconcileFailed,
		Status:             metav1.ConditionFalse,
		Reason:             "ReconcileSkipped",
		Message:            "Namespace reconciliation skipped because the class template is invalid.",
		ObservedGeneration: namespaceClass.Generation,
	})
}

func joinErrors(errs []error) string {
	messages := make([]string, 0, len(errs))
	for _, err := range errs {
		messages = append(messages, err.Error())
	}
	return strings.Join(messages, "; ")
}

func (e inventoryEntry) Key() string {
	return fmt.Sprintf("%s/%s/%s/%s", e.APIVersion, e.Resource, e.Kind, e.Name)
}

func (e inventoryEntry) GroupVersionResource() (schema.GroupVersionResource, error) {
	gv, err := schema.ParseGroupVersion(e.APIVersion)
	if err != nil {
		return schema.GroupVersionResource{}, fmt.Errorf("invalid inventory apiVersion %q: %w", e.APIVersion, err)
	}
	if e.Resource == "" {
		return schema.GroupVersionResource{}, fmt.Errorf("inventory entry %q has empty resource", e.Key())
	}
	return gv.WithResource(e.Resource), nil
}
