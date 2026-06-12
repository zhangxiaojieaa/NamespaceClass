# NamespaceClass

`NamespaceClass` is a Go/Kubebuilder Kubernetes operator. The initial
`NamespaceClass` custom resource selects namespaces by label and applies desired
labels and annotations to each selected namespace.

## API

The API group is `namespace.akuity.io/v1alpha1` and the
`NamespaceClass` resource is cluster-scoped.

Example:

```yaml
apiVersion: namespace.akuity.io/v1alpha1
kind: NamespaceClass
metadata:
  name: sandbox
spec:
  namespaceSelector:
    environment: sandbox
  labels:
    platform.example.com/class: sandbox
  annotations:
    platform.example.com/owner: platform-team
```

The controller watches both `NamespaceClass` resources and namespace changes.
On reconciliation it patches matching namespaces and reports:

- `status.observedGeneration`
- `status.matchedNamespaces`
- `status.updatedNamespaces`
- `status.namespaceNames`
- `status.conditions`


```bash
make manifests generate
make test
make build
make install
make run
```
