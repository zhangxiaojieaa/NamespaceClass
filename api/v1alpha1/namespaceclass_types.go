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

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// NamespaceClassSpec defines the desired state of NamespaceClass
type NamespaceClassSpec struct {
	// resources are Kubernetes resource templates to create in namespaces that
	// select this NamespaceClass. The controller injects metadata.namespace and
	// only supports namespaced resources.
	// +optional
	// +kubebuilder:pruning:PreserveUnknownFields
	Resources []runtime.RawExtension `json:"resources,omitempty"`
}

// NamespaceClassStatus defines the observed state of NamespaceClass.
type NamespaceClassStatus struct {
	// observedGeneration is the latest generation reconciled by the controller.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// matchedNamespaces is the number of namespaces currently selecting this class.
	// +optional
	MatchedNamespaces int32 `json:"matchedNamespaces,omitempty"`

	// reconciledNamespaces is the number of matching namespaces successfully
	// reconciled during the most recent class reconciliation.
	// +optional
	ReconciledNamespaces int32 `json:"reconciledNamespaces,omitempty"`

	// namespaceNames are the namespaces selecting this class during reconciliation.
	// +optional
	NamespaceNames []string `json:"namespaceNames,omitempty"`

	// conditions represent the current state of the NamespaceClass resource.
	// Expected condition types are Valid, InvalidTemplate, and ReconcileFailed.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster

// NamespaceClass is the Schema for the namespaceclasses API
type NamespaceClass struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec defines the desired state of NamespaceClass
	// +required
	Spec NamespaceClassSpec `json:"spec"`

	// status defines the observed state of NamespaceClass
	// +optional
	Status NamespaceClassStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// NamespaceClassList contains a list of NamespaceClass
type NamespaceClassList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []NamespaceClass `json:"items"`
}

func init() {
	SchemeBuilder.Register(&NamespaceClass{}, &NamespaceClassList{})
}
