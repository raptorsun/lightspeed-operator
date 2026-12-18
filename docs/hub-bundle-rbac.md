# Static hub identity (OLS-4784, draft)

OLM owns `system:serviceaccount:openshift-lightspeed:lightspeed-hub-controller-manager` and its bindings for the installation lifetime. The bundle does not reference this SA in a Deployment. The Classic operator does not acquire these grants and must not create or delete them when reconciling a HubConfig. Creating a Deployment that uses an SA is itself a trusted operation; the distinct identities are not a security boundary against an operator that can deploy arbitrary Pods.

## Source and update procedure

Current review: `openshift/lightspeed-hub@1268d0ddc18162cf99bdd59f5085a83b41702ab8`. Refresh `make sync-hub-crds`, then `make sync-hub-rbac HUB_COMMIT=<resolved-full-sha>`; review before bundling. The RBAC target checks that both CRDs match the fetched revision and that every grant is supported by its upstream manager or leader-election role. It emits only explicitly selected rules, not arbitrary new upstream privileges. Regenerate the unified bundle and run `make test-hub-sync`. Bundle builds are offline with respect to the hub repository.

| Operations | Scope and rationale |
|---|---|
| HubConfig, SpokeCluster and their status/finalizers | Cluster-scoped APIs. HubConfig writes restricted to singleton `cluster`. |
| ManagedClusters, MultiClusterEngine, ManagedServiceAccounts, ManifestWorks | Discover MCE inventory and provision/decommission in namespaces named by ManagedClusters. No optional ACM overlay. Spoke-side grants delivered by ManifestWork are not grants on the hub. |
| MCE access to a spoke | Named `get` on the `lightspeed-hub-agent` token Secret and `cluster-proxy-addon-user` Service across namespaces. MCE supplies the spoke token. No general cross-namespace Secret read or write. |
| Generated credentials, adapter Deployment, SA, ConfigMaps, namespaced RBAC and AgenticRuns | Role bound only in `openshift-lightspeed`. AgenticRun rights support delegation to the adapter Role without `escalate` or `bind`. |
| Adapter ClusterRole/Binding | Creation cannot be name-restricted by Kubernetes RBAC; get/update/delete restricted to the adapter's fixed name. `AgenticOLSConfig/cluster` get and SpokeCluster list/watch cover the rules delegated to the adapter. |
| Leader election | Namespaced Lease create and named get/update. Do not import obsolete ConfigMap-lock grants or grant cluster-wide Lease writes. |

## Outstanding integration gates — do not merge as a complete runtime policy

1. **Monitoring binding:** upstream `adapterMonitoringRoleBinding` manages a RoleBinding in `openshift-monitoring` to `monitoring-alertmanager-view`. The SDK stripped the target namespace when trial Role/RoleBinding manifests were rendered. A successful `operator-sdk bundle validate` does not prove a binding is installed there. Do not replace it with cluster-wide RoleBinding writes. Settle a supported cross-namespace installation/ownership path, or change the hub-side arrangement first. This draft does not grant this operation.
2. **Controller-runtime cache:** the pinned hub creates a manager without per-kind namespace restrictions and uses `mgr.GetClient()` for typed reads. Even a named `Get` may start an all-namespaces list/watch informer. The hub needs namespace-scoped caches and/or direct readers for cross-namespace named lookups before the narrow policy can be relied on. Do not add cluster-wide Secret list/watch to fix a cache startup error. Check event recording for cluster-scoped objects as well.
3. **Installed identity/lifetime:** use an explicitly designated disposable OpenShift cluster with the unified bundle installed. With no HubConfig, check the actual SA/RoleBindings, `oc auth can-i` as the SA for HubConfig status, ManagedClusters, MSA/ManifestWorks, local credential writes and leases; deny unrelated Secret reads/writes and `bind`/`escalate`. Verify the Classic SA received no new grants. Exercise actual reconciliation, including adapter monitoring and MCE credential bootstrap, not just authorization checks. With OLS-4661/4639, delete HubConfig and verify the hub runtime goes away but the same SA and bindings remain. A bundle build or an impersonated check made before installation does not establish those results.
