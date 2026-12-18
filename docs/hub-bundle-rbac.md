# Static hub identity (OLS-4784, draft)

OLM owns `system:serviceaccount:openshift-lightspeed:lightspeed-hub-controller-manager` and its bindings for the installation lifetime. The bundle does not reference this SA in a Deployment. The Classic operator does not acquire these grants and must not create or delete them when reconciling a HubConfig. Creating a Deployment that uses an SA is itself a trusted operation; the distinct identities are not a security boundary against an operator that can deploy arbitrary Pods.

## Source and update procedure

Current RBAC source: `03f673e03c16007bfc7d1f57f83a393d2ac8e4a0` from [hub #221](https://github.com/openshift/lightspeed-hub/pull/221) (review pin; replace with the merged revision before release). The CRDs are unchanged from OLS-4430. Refresh `make sync-hub-crds`, then `make sync-hub-rbac HUB_COMMIT=<resolved-full-sha>`; review before bundling. The RBAC target checks that both CRDs match the fetched revision and that every grant is supported by its upstream manager or leader-election role. It emits only explicitly selected rules, not arbitrary new upstream privileges. Regenerate the unified bundle and run `make test-hub-sync`. Bundle builds are offline with respect to the hub repository.

| Operations | Scope and rationale |
|---|---|
| HubConfig, SpokeCluster and their status/finalizers | Cluster-scoped APIs. HubConfig writes restricted to singleton `cluster`. |
| ManagedClusters, MultiClusterEngine, ManagedServiceAccounts, ManifestWorks | Discover MCE inventory and provision/decommission in namespaces named by ManagedClusters. No optional ACM overlay. Spoke-side grants delivered by ManifestWork are not grants on the hub. |
| MCE access to a spoke | Named `get/list/watch` on the `lightspeed-hub-agent` token Secret; list/watch requests must select `metadata.name=lightspeed-hub-agent`. The hub currently uses named GETs for the token and `cluster-proxy-addon-user` Service. MCE supplies the spoke token. No general cross-namespace Secret read or write. |
| Generated credentials, adapter Deployment, SA, ConfigMaps, namespaced RBAC and AgenticRuns | Role bound only in `openshift-lightspeed`. AgenticRun rights support delegation to the adapter Role without `escalate` or `bind`. |
| Adapter ClusterRole/Binding | Creation cannot be name-restricted by Kubernetes RBAC; get/update/delete restricted to the adapter's fixed name. `AgenticOLSConfig/cluster` get and SpokeCluster list/watch cover the rules delegated to the adapter. |
| Leader election | Namespaced Lease create and named get/update. Do not import obsolete ConfigMap-lock grants or grant cluster-wide Lease writes. |

## Outstanding integration gates — do not merge as a complete runtime policy

The merged hub no longer manages a hub-local Alertmanager RoleBinding. No cross-namespace monitoring grant is needed here; spoke-issued adapter credentials and spoke-side bindings are unchanged.

1. **Reader and cache scope:** [hub #221](https://github.com/openshift/lightspeed-hub/pull/221) uses a direct reader for MCE credentials and limits the Secret cache to the operator namespace. A restricted-SA check on a live MCE hub verified those reads with synthetic credentials, without cluster-wide Secret list/watch. Use a hub build with the fix and check remaining typed reads (e.g. adapter Deployment/RBAC) and cluster-scoped event recording under the installed identity. Do not widen Secret access to accommodate an informer.
2. **Installed identity/lifetime:** use an explicitly designated disposable OpenShift cluster with the unified bundle installed. With no HubConfig, check the actual SA/RoleBindings, `oc auth can-i` as the SA for HubConfig status, ManagedClusters, MSA/ManifestWorks, local credential writes and leases; deny unrelated Secret reads/writes and `bind`/`escalate`. Verify the Classic SA received no new grants. Exercise actual reconciliation, including adapter deployment and MCE credential bootstrap, not just authorization checks. With OLS-4661/4639, delete HubConfig and verify the hub runtime goes away but the same SA and bindings remain. A bundle build or an impersonated check made before installation does not establish those results.
