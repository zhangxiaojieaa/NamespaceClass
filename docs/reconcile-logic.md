# NamespaceClass Reconcile Logic

This document diagrams the current controller logic in
`internal/controller/namespaceclass_controller.go`. It focuses on how events are
watched, how reconcile requests are routed, how namespace resources are applied,
and where errors are recorded.

## Key Data Model

The controller uses a small set of labels, annotations, and one inventory
ConfigMap per target namespace to connect a `Namespace` to a `NamespaceClass`
and to remember what it created. Inventory ConfigMaps are stored in the
controller namespace.

| Name | Value | Location | Purpose |
|---|---|---|---|
| `NamespaceClassLabelKey` | `namespaceclass.akuity.io/name` | Namespace label | Selects the `NamespaceClass` by name. |
| `inventoryConfigMapNamePrefix` | `namespaceclass-inventory-` | ConfigMap name prefix | Names inventory ConfigMaps in the controller namespace. |
| `inventoryConfigMapKey` | `inventory.json` | ConfigMap data key | Stores the JSON inventory payload. |
| `ApplyErrorAnnotationKey` | `namespaceclass.akuity.io/apply-error` | Namespace annotation | Stores the latest namespace apply error. Cleared after success. |
| `ManagedLabelKey` | `namespaceclass.akuity.io/managed` | Managed resource label | Marks a resource as controller-managed. |
| `ManagedClassLabelKey` | `namespaceclass.akuity.io/class` | Managed resource label | Records the class that produced the resource. |
| `ManagedNamespaceLabelKey` | `namespaceclass.akuity.io/namespace` | Managed resource label | Records the namespace the resource belongs to. |
| `ManagedResourceKeyAnnotKey` | `namespaceclass.akuity.io/resource-key` | Managed resource annotation | Stores the inventory key for the resource. |

## Controller Setup

`SetupWithManager` wires the reconciler into controller-runtime. The manager
provides config, cache, client, REST mapper, lifecycle, metrics, health checks,
and leader election.

```mermaid
flowchart TD
    A["SetupWithManager(mgr) starts"] --> B{"DynamicClient already set?"}
    B -- "no" --> C["dynamic.NewForConfig(mgr.GetConfig())"]
    C --> D{"dynamic client creation failed?"}
    D -- "yes" --> E["return error"]
    D -- "no" --> F["r.DynamicClient = dynamicClient"]
    B -- "yes" --> G["keep existing DynamicClient"]
    F --> H{"RESTMapper already set?"}
    G --> H
    H -- "no" --> I["r.RESTMapper = mgr.GetRESTMapper()"]
    H -- "yes" --> J["keep existing RESTMapper"]
    I --> K["Build controller"]
    J --> K
    K --> L["ctrl.NewControllerManagedBy(mgr)"]
    L --> M["For(NamespaceClass)"]
    M --> N["Watches(Namespace, requestsForNamespace)"]
    N --> O["Named(namespaceclass)"]
    O --> P["Complete(r)"]
    P --> Q["controller-runtime owns start, stop, queue, retries"]
```

## Watch Sources And Queue Requests

The controller has two event sources:

- `NamespaceClass` events enqueue normal requests.
- `Namespace` events enqueue marker requests using
  `namespaceRequestMarker = "__namespaceclass_namespace__"`.

```mermaid
flowchart LR
    subgraph "Kubernetes API events"
        A["NamespaceClass create/update/delete"]
        B["Namespace create/update/delete"]
    end

    subgraph "controller-runtime watches"
        C["For(&NamespaceClass{})"]
        D["Watches(&Namespace{}, EnqueueRequestsFromMapFunc)"]
    end

    subgraph "Workqueue"
        E["Request{Name: className, Namespace: empty}"]
        F["Request{Name: namespaceName, Namespace: __namespaceclass_namespace__}"]
    end

    A --> C --> E
    B --> D --> G["requestsForNamespace(namespace)"]
    G --> F
```

## Top-Level Reconcile Router

`Reconcile` handles two request shapes. It does not inspect the event type
directly. It looks at the request namespace field.

```mermaid
flowchart TD
    A["Reconcile(ctx, req)"] --> B{"req.Namespace == namespaceRequestMarker?"}

    B -- "yes: Namespace event" --> C["Get Namespace by req.Name"]
    C --> D{"Get failed?"}
    D -- "NotFound" --> E["delete inventory ConfigMap in controller namespace"]
    E --> F0["return success"]
    D -- "other error" --> F["return error: controller-runtime retries"]
    D -- "no" --> G["reconcileNamespaceAndRecordResult(namespace)"]
    G --> H["return its error or success"]

    B -- "no: NamespaceClass event" --> I["Get NamespaceClass by req.NamespacedName"]
    I --> J{"Get failed?"}
    J -- "NotFound" --> K["record missing-class apply-error on matching namespaces"]
    K --> K2["return success unless recording failed"]
    J -- "other error" --> L["return error: controller-runtime retries"]
    J -- "no" --> M["reconcileNamespaceClass(namespaceClass)"]
    M --> N["return its error or success"]
```

## NamespaceClass Reconcile Path

This path validates the class templates, lists all namespaces that select the
class, reconciles each namespace, and updates `NamespaceClass.status`.

```mermaid
flowchart TD
    A["reconcileNamespaceClass(class)"] --> B["original = class.DeepCopy()"]
    B --> C["desiredResourcesForClass(class, empty namespace)"]
    C --> D{"template validation failed?"}

    D -- "yes" --> E["set Valid=False"]
    E --> F["set InvalidTemplate=True"]
    F --> G["ObservedGeneration = class.Generation"]
    G --> H["MatchedNamespaces = 0"]
    H --> I["ReconciledNamespaces = 0"]
    I --> J["NamespaceNames = nil"]
    J --> K["patchNamespaceClassStatus(original, class)"]
    K --> L["return patch result"]

    D -- "no" --> M["List Namespaces matching label namespaceclass.akuity.io/name=class.Name"]
    M --> N{"list failed?"}
    N -- "yes" --> O["return error"]
    N -- "no" --> P["initialize namespaceNames, reconciled count, errors"]

    P --> Q{"for each matching namespace"}
    Q --> R["append namespace.Name to namespaceNames"]
    R --> S["reconcileNamespaceAndRecordResult(namespace)"]
    S --> T{"namespace reconcile failed?"}
    T -- "yes" --> U["append namespace-specific error"]
    U --> V["log error"]
    V --> Q
    T -- "no" --> W["reconciled++"]
    W --> Q

    Q --> X["sort namespaceNames"]
    X --> Y["update ObservedGeneration, MatchedNamespaces, ReconciledNamespaces, NamespaceNames"]
    Y --> Z["set Valid=True and InvalidTemplate=False"]
    Z --> AA{"any namespace errors?"}
    AA -- "yes" --> AB["set ReconcileFailed=True"]
    AB --> AC["Reason=NamespaceReconcileFailed"]
    AC --> AD["Message=joined namespace errors"]
    AA -- "no" --> AE["set ReconcileFailed=False"]
    AE --> AF["Reason=ReconcileSucceeded"]
    AF --> AG["Message=all matching namespaces reconciled"]
    AD --> AH["patchNamespaceClassStatus(original, class)"]
    AG --> AH
    AH --> AI{"status patch failed?"}
    AI -- "yes" --> AJ["return status patch error"]
    AI -- "no" --> AK{"any namespace errors?"}
    AK -- "yes" --> AL["return joined namespace errors for retry"]
    AK -- "no" --> AM["return success"]
```

## Namespace Reconcile With Error Recording

`reconcileNamespaceAndRecordResult` wraps the real namespace reconcile. It is
used for both namespace-triggered and class-triggered paths.

```mermaid
flowchart TD
    A["reconcileNamespaceAndRecordResult(namespace)"] --> B["err = reconcileNamespace(namespace)"]
    B --> C{"err != nil?"}

    C -- "yes" --> D["writeNamespaceApplyError(namespace.Name, err.Error())"]
    D --> E{"recording annotation failed?"}
    E -- "yes" --> F["return joined original error and recording error"]
    E -- "no" --> G["return original error"]

    C -- "no" --> H["writeNamespaceApplyError(namespace.Name, empty string)"]
    H --> I{"clearing annotation failed?"}
    I -- "yes" --> J["return clearing error"]
    I -- "no" --> K["return success"]
```

## Namespace Reconcile Path

This path is responsible for the resources inside one namespace.

```mermaid
flowchart TD
    A["reconcileNamespace(namespace)"] --> B{"namespace is deleting?"}
    B -- "yes" --> C["delete inventory ConfigMap in controller namespace"]
    B -- "no" --> D["readInventory(ctx, namespace)"]
    D --> E{"inventory ConfigMap invalid?"}
    E -- "yes" --> F["return invalid inventory error"]
    E -- "no" --> G["className = namespace.labels[namespaceclass.akuity.io/name]"]

    G --> H{"className is empty?"}
    H -- "yes" --> I["deleteStaleResources(namespace, previousInventory, desired=nil)"]
    I --> J{"stale cleanup failed?"}
    J -- "yes" --> K["return cleanup error"]
    J -- "no" --> L["writeInventory(namespace, nil)"]
    L --> M["delete inventory ConfigMap in controller namespace"]

    H -- "no" --> N["Get NamespaceClass by className"]
    N --> O{"Get failed?"}
    O -- "NotFound" --> P["return missing NamespaceClass error"]
    O -- "other error" --> Q["return Get error"]
    O -- "no" --> R["desiredResourcesForClass(class, namespace.Name)"]
    R --> S{"template resolution failed?"}
    S -- "yes" --> T["return template error"]
    S -- "no" --> U["initialize desiredKeys and nextInventory"]

    U --> V{"for each desired resource"}
    V --> W["applyManagedResource(namespace, className, resource)"]
    W --> X{"apply failed?"}
    X -- "yes" --> Y["return apply error immediately"]
    X -- "no" --> Z["desiredKeys.Insert(resource key)"]
    Z --> AA["nextInventory append(resource entry)"]
    AA --> V

    V --> AB["deleteStaleResources(namespace, previousInventory, desiredKeys)"]
    AB --> AC{"stale cleanup failed?"}
    AC -- "yes" --> AD["return cleanup error"]
    AC -- "no" --> AE["sort nextInventory by key"]
    AE --> AF["writeInventory(namespace, nextInventory)"]
    AF --> AG["write inventory ConfigMap in controller namespace"]
```

## Template Resolution

`desiredResourcesForClass` converts raw templates from
`NamespaceClass.spec.resources` into dynamic-client-ready objects.

```mermaid
flowchart TD
    A["desiredResourcesForClass(class, namespaceName)"] --> B["seen = empty set"]
    B --> C["desired = empty list"]
    C --> D{"for each RawExtension template"}

    D --> E["decodeTemplate(raw)"]
    E --> F{"decode failed?"}
    F -- "yes" --> G["return template N invalid"]
    F -- "no" --> H["gvk = obj.GroupVersionKind()"]

    H --> I{"apiVersion, kind, version present?"}
    I -- "no" --> J["return missing apiVersion/kind error"]
    I -- "yes" --> K{"metadata.name present?"}
    K -- "no" --> L["return missing metadata.name error"]
    K -- "yes" --> M["RESTMapper.RESTMapping(gvk.GroupKind(), gvk.Version)"]

    M --> N{"mapping failed?"}
    N -- "yes" --> O["return cannot be mapped error"]
    N -- "no" --> P{"mapping scope is namespaced?"}
    P -- "no" --> Q["return cluster-scoped not supported error"]
    P -- "yes" --> R{"namespaceName provided?"}

    R -- "yes" --> S["obj.SetNamespace(namespaceName)"]
    R -- "no" --> T["obj.SetNamespace(empty)"]
    S --> U["build inventoryEntry"]
    T --> U
    U --> V{"entry key already seen?"}
    V -- "yes" --> W["return duplicate resource template error"]
    V -- "no" --> X{"target is controller namespace and ConfigMap name equals its inventory ConfigMap?"}
    X -- "yes" --> Y["return reserved inventory ConfigMap name error"]
    X -- "no" --> Z["seen.Insert(entry key)"]
    Z --> AA["append desiredResource{Entry, Mapping, Object}"]
    AA --> D

    D --> AB["return desired list"]
```

## Managed Resource Apply

`applyManagedResource` uses the dynamic client so the controller can apply
several namespaced resource kinds from templates.

```mermaid
flowchart TD
    A["applyManagedResource(namespaceName, className, resource)"] --> B["obj = resource.Object.DeepCopy()"]
    B --> C["ensureManagedMetadata(obj, namespaceName, className, entry)"]
    C --> D["resourceClient = DynamicClient.Resource(GVR).Namespace(namespaceName)"]
    D --> E["Get existing object by obj.GetName()"]

    E --> F{"Get result"}
    F -- "NotFound" --> G["Create obj"]
    G --> H{"Create failed?"}
    H -- "yes" --> I["return create error"]
    H -- "no" --> J["return success"]

    F -- "other error" --> K["return Get error"]

    F -- "found" --> L["isManagedByNamespace(existing, namespaceName)"]
    L --> M{"managed by this namespace?"}
    M -- "no" --> N["return conflict: already exists and is not managed"]
    M -- "yes" --> O["obj.SetResourceVersion(existing.ResourceVersion)"]
    O --> P["Update obj"]
    P --> Q{"Update failed?"}
    Q -- "yes" --> R["return update error"]
    Q -- "no" --> S["return success"]
```

## Stale Resource Cleanup

The controller does not list every possible resource kind to find stale objects.
It uses the inventory ConfigMap from the previous successful reconcile.

```mermaid
flowchart TD
    A["deleteStaleResources(namespaceName, previousInventory, desiredKeys)"] --> B["errs = empty list"]
    B --> C{"for each previous inventory entry"}
    C --> D{"desiredKeys is not nil and contains entry?"}
    D -- "yes" --> C
    D -- "no" --> E["entry.GroupVersionResource()"]
    E --> F{"entry cannot become GVR?"}
    F -- "yes" --> G["append error and continue"]
    F -- "no" --> H["DynamicClient.Resource(gvr).Namespace(namespaceName)"]
    H --> I["Get stale resource by entry.Name"]
    I --> J{"Get result"}
    J -- "NotFound" --> C
    J -- "other error" --> K["append error and continue"]
    J -- "found" --> L["isManagedByNamespace(existing, namespaceName)"]
    L --> M{"still managed?"}
    M -- "no" --> N["append stale resource no longer managed error"]
    M -- "yes" --> O["Delete stale resource"]
    O --> P{"Delete failed and not NotFound?"}
    P -- "yes" --> Q["append delete error"]
    P -- "no" --> C
    G --> C
    K --> C
    N --> C
    Q --> C
    C --> R["return errors.Join(errs...)"]
```

## Inventory And Namespace Annotations

Inventory is stored in the controller namespace as
`ConfigMap/namespaceclass-inventory-<target-namespace>`. Namespace annotations
are still used for the visible apply-error signal.

```mermaid
stateDiagram-v2
    [*] --> NoInventory
    NoInventory --> HasInventoryConfigMap: successful class reconcile with desired resources
    HasInventoryConfigMap --> HasInventoryConfigMap: successful reconcile with same desired resource keys
    HasInventoryConfigMap --> NoInventory: label removed, namespace deleted, or class has no resources
    HasInventoryConfigMap --> HasInventoryConfigMap: class template changes and new inventory is written
```

```mermaid
stateDiagram-v2
    [*] --> NoApplyError
    NoApplyError --> HasApplyError: namespace reconcile returns error
    HasApplyError --> HasApplyError: later reconcile still fails
    HasApplyError --> NoApplyError: reconcile succeeds and annotation is deleted
    NoApplyError --> NoApplyError: reconcile succeeds with no existing error
```

## Error Handling Matrix

| Failure point | Returned from reconcile? | Namespace apply-error annotation? | NamespaceClass status? | Retry behavior |
|---|---:|---:|---:|---|
| Namespace request cannot fetch namespace because it is gone | No, unless inventory cleanup fails | No | No | Deletes central inventory, then no retry unless cleanup fails. |
| Namespace request cannot fetch namespace for another reason | Yes | No | No | controller-runtime retries. |
| NamespaceClass request cannot fetch class because it is gone | No, unless recording missing-class errors fails | Yes, for namespaces still labeled with the class | No | No retry unless recording fails. |
| NamespaceClass request cannot fetch class for another reason | Yes | No | No | controller-runtime retries. |
| NamespaceClass template validation fails before namespace list | No, unless status patch fails | No | `Valid=False`, `InvalidTemplate=True` | No retry unless status patch fails. |
| Namespace list for a class fails | Yes | No | No new status update | controller-runtime retries. |
| Namespace references missing `NamespaceClass` | Yes | Yes | Only if reached through class reconcile loop | controller-runtime retries. |
| Resource template cannot map to a namespaced resource | Yes | Yes | Only if reached through class reconcile loop | controller-runtime retries. |
| Desired resource create/update fails | Yes | Yes | Only if reached through class reconcile loop | controller-runtime retries. |
| Desired resource already exists and is not managed | Yes | Yes | Only if reached through class reconcile loop | controller-runtime retries. |
| Stale resource cleanup fails | Yes | Yes | Only if reached through class reconcile loop | controller-runtime retries. |
| Inventory ConfigMap read or write fails | Yes | Yes | Only if reached through class reconcile loop | controller-runtime retries. |
| Desired template would overwrite the controller-namespace inventory ConfigMap | Namespace path: Yes | Yes | Only if reached through class reconcile loop | controller-runtime retries. |
| Recording apply-error annotation fails after another error | Yes | Recording failed | Only if reached through class reconcile loop | controller-runtime retries with joined error. |
| Clearing apply-error annotation fails after success | Yes | Old annotation may remain | Only if reached through class reconcile loop | controller-runtime retries. |

## End-To-End Success Sequence

This sequence shows the happy path when a namespace is labeled with an existing
class.

```mermaid
sequenceDiagram
    participant User
    participant API as Kubernetes API
    participant Watch as Namespace watch
    participant Queue as Workqueue
    participant Reconciler
    participant Mapper as RESTMapper
    participant Dynamic as Dynamic client

    User->>API: label Namespace with namespaceclass.akuity.io/name=public-network
    API-->>Watch: Namespace update event
    Watch->>Queue: enqueue Request{Name: namespace, Namespace: marker}
    Queue->>Reconciler: Reconcile(request)
    Reconciler->>API: Get Namespace
    API-->>Reconciler: Namespace
    Reconciler->>API: Get NamespaceClass public-network
    API-->>Reconciler: NamespaceClass spec.resources
    Reconciler->>Mapper: map each template GVK to GVR
    Mapper-->>Reconciler: RESTMapping with namespaced scope
    loop each desired resource
        Reconciler->>Dynamic: Get namespaced resource
        Dynamic-->>Reconciler: NotFound or existing managed object
        Reconciler->>Dynamic: Create or Update managed object
        Dynamic-->>Reconciler: success
    end
    Reconciler->>Dynamic: delete stale resources from previous inventory
    Dynamic-->>Reconciler: success
    Reconciler->>API: create or patch ConfigMap namespaceclass-inventory-web-portal in controller namespace
    API-->>Reconciler: success
    Reconciler->>API: delete Namespace apply-error annotation if present
    API-->>Reconciler: success
    Reconciler-->>Queue: return success
```

## End-To-End Failure Sequence

This sequence shows a namespace label event where the desired object already
exists but is not managed by `NamespaceClass`.

```mermaid
sequenceDiagram
    participant User
    participant API as Kubernetes API
    participant Watch as Namespace watch
    participant Queue as Workqueue
    participant Reconciler
    participant Dynamic as Dynamic client

    User->>API: label Namespace with namespaceclass.akuity.io/name=public-network
    API-->>Watch: Namespace update event
    Watch->>Queue: enqueue marker request for Namespace
    Queue->>Reconciler: Reconcile(request)
    Reconciler->>API: Get Namespace
    API-->>Reconciler: Namespace
    Reconciler->>API: Get NamespaceClass public-network
    API-->>Reconciler: NamespaceClass
    Reconciler->>Dynamic: Get desired ServiceAccount
    Dynamic-->>Reconciler: existing ServiceAccount without managed labels
    Reconciler->>Reconciler: isManagedByNamespace returns false
    Reconciler->>API: patch Namespace annotation namespaceclass.akuity.io/apply-error
    API-->>Reconciler: success
    Reconciler-->>Queue: return conflict error
    Queue-->>Reconciler: retry later with rate limiting
```

## Important Design Consequences

- A labeled namespace selects an existing `NamespaceClass`; it does not create
  the class.
- Namespace-triggered failures are visible on the namespace through
  `namespaceclass.akuity.io/apply-error`.
- Class-triggered failures are visible both in controller logs and in
  `NamespaceClass.status.conditions` through `ReconcileFailed=True`.
- A resource that already exists without the controller's managed labels is not
  adopted or overwritten.
- Inventory is only updated after all desired resources apply and stale cleanup
  succeeds.
- Inventory ConfigMaps live in the controller namespace, so user namespaces do
  not need to reserve a bookkeeping ConfigMap name.
- The dynamic client can create or update template resource kinds without
  compile-time Go types, but it needs `RESTMapper` to convert GVK to GVR.
- Cluster-scoped templates are rejected because the controller is designed to
  apply resources into selected namespaces.
