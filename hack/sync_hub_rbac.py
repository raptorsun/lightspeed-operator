"""Generate explicit OLM hub permissions from the reviewed subset of upstream RBAC."""

import argparse
from pathlib import Path
import subprocess

import yaml

from sync_hub_crds import GROUP, KINDS, hub_revision

ROOT = Path(__file__).resolve().parents[1]
NS = 'openshift-lightspeed'
SA = 'lightspeed-hub-controller-manager'
RBAC = 'rbac.authorization.k8s.io'
ADAPTER = 'lightspeed-hub-alerts-adapter'


def rule(group, resources, verbs, names=None):
    result = dict(apiGroups=[group], resources=resources.split(), verbs=verbs.split())
    if names:
        result['resourceNames'] = names.split()
    return result


# Never turn a change in upstream manager permissions into an automatic grant.
# Every rule here must also be covered by the fetched source role.
FLEET = [
    rule(GROUP, 'hubconfigs', 'get list watch'),
    rule(GROUP, 'hubconfigs/status', 'patch', 'cluster'),
    rule(GROUP, 'hubconfigs hubconfigs/finalizers', 'update', 'cluster'),
    rule(GROUP, 'hubconfigs', 'patch', 'cluster'),
    rule(GROUP, 'spokeclusters', 'create delete get list watch update patch'),
    rule(GROUP, 'spokeclusters/status', 'get update patch'),
    rule(GROUP, 'spokeclusters/finalizers', 'update'),
    rule('cluster.open-cluster-management.io', 'managedclusters', 'get list watch'),
    rule('multicluster.openshift.io', 'multiclusterengines', 'get list watch'),
    rule('authentication.open-cluster-management.io', 'managedserviceaccounts', 'create delete get list watch'),
    rule('work.open-cluster-management.io', 'manifestworks', 'create delete get list update watch'),
    rule('', 'secrets', 'get list watch', 'lightspeed-hub-agent'),
    rule('', 'services', 'get', 'cluster-proxy-addon-user'),
    rule('agentic.openshift.io', 'agenticolsconfigs', 'get', 'cluster'),
    rule(RBAC, 'clusterroles clusterrolebindings', 'create'),
    rule(RBAC, 'clusterroles clusterrolebindings', 'get update delete', ADAPTER + '-cluster'),
]
LOCAL_SECRETS = [rule('', 'secrets', 'get list watch create update delete')]
LOCAL = [
    rule('', 'configmaps serviceaccounts', 'get list watch create delete'),
    rule('', 'events', 'create patch'),
    rule('apps', 'deployments', 'get list watch create update delete'),
    rule(RBAC, 'roles rolebindings', 'create'),
    rule(RBAC, 'roles rolebindings', 'get list watch update delete', ADAPTER),
    rule('agentic.openshift.io', 'agenticruns', 'create list get'),
]
LEASE = [rule('coordination.k8s.io', 'leases', 'create'),
         rule('coordination.k8s.io', 'leases', 'get update', 'lightspeed-hub.openshift.io')]


def verify_subset(rules, source):
    for r in rules:
        for resource in r['resources']:
            for verb in r['verbs']:
                if not any(r['apiGroups'][0] in s['apiGroups'] and resource in s['resources']
                           and verb in s['verbs'] and (not s.get('resourceNames') or
                           (r.get('resourceNames') and set(r['resourceNames']) <= set(s['resourceNames'])))
                           for s in source):
                    raise ValueError(f'grant missing from upstream: {r}')


def role_pair(name, namespace, rules):
    kind = 'Role' if namespace else 'ClusterRole'
    metadata = {'name': name}
    if namespace:
        metadata['namespace'] = namespace
    base = {'apiVersion': RBAC + '/v1', 'metadata': metadata}
    return [dict(base, kind=kind, rules=rules),
            dict(base, kind=kind + 'Binding', roleRef={'apiGroup': RBAC, 'kind': kind, 'name': name},
                 subjects=[{'kind': 'ServiceAccount', 'namespace': NS, 'name': SA}])]


def sync(repo, revision, root):
    hub = root / 'config/hub'
    with hub_revision(repo, revision) as (sha, read):
        for kind in KINDS:
            name = f'{GROUP}_{kind.lower()}s.yaml'
            if read(f'config/crd/bases/{name}') != (hub / 'crd/bases' / name).read_bytes():
                raise ValueError(f'{name} differs: sync and review the CRDs at {sha} first')
        sa = yaml.safe_load(read('config/rbac/service_account.yaml'))
        if sa['kind'] != 'ServiceAccount' or sa['metadata']['name'] != 'controller-manager':
            raise ValueError('unexpected upstream service account')
        # controller-gen emits both roles in one stream. Never use a
        # namespaced grant as evidence for a cluster-wide permission.
        roles = list(yaml.safe_load_all(read('config/rbac/role.yaml')))
        for kind, namespace, needed in (('ClusterRole', None, FLEET + LOCAL),
                                        ('Role', 'system', LOCAL_SECRETS)):
            matches = [r for r in roles if r and r.get('apiVersion') == RBAC + '/v1'
                       and r.get('kind') == kind and r.get('metadata', {}).get('name') == 'hub-operator-manager-role'
                       and r['metadata'].get('namespace') == namespace]
            if len(matches) != 1:
                raise ValueError(f'expected one upstream manager {kind} in scope {namespace!r}')
            verify_subset(needed, matches[0]['rules'])
        verify_subset(LEASE, yaml.safe_load(read('config/rbac/leader_election_role.yaml'))['rules'])
    sa = {'apiVersion': 'v1', 'kind': 'ServiceAccount', 'metadata': {'name': SA, 'namespace': NS}}
    resources = [sa, *role_pair('lightspeed-hub-fleet', None, FLEET),
                 *role_pair('lightspeed-hub-runtime', NS, LOCAL_SECRETS + LOCAL + LEASE)]
    output = hub / 'rbac/resources.yaml'
    output.parent.mkdir(parents=True, exist_ok=True)
    output.write_text(f'# Generated by make sync-hub-rbac from lightspeed-hub {sha}; do not edit.\n'
                      + yaml.safe_dump_all(resources, sort_keys=False))


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('repo')
    parser.add_argument('revision')
    args = parser.parse_args()
    try:
        sync(args.repo, args.revision, ROOT)
    except (OSError, ValueError, KeyError, yaml.YAMLError, subprocess.CalledProcessError) as exc:
        parser.exit(1, f'sync-hub-rbac: {exc}\n')
