"""Offline tests for the hub RBAC sync and actual OLM bundle manifests."""
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch
from contextlib import contextmanager

import yaml

import sync_hub_rbac as hub


class HubRBACTest(unittest.TestCase):
    def test_sync_guards(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            base = root / 'config/hub/crd/bases'
            base.mkdir(parents=True)
            source = {}
            for kind in hub.KINDS:
                name = f'{hub.GROUP}_{kind.lower()}s.yaml'
                (base / name).write_bytes(b'test schema')
                source['config/crd/bases/' + name] = b'test schema'
            source['config/rbac/service_account.yaml'] = 'kind: ServiceAccount\nmetadata: {name: controller-manager}'
            manager = {'apiVersion': hub.RBAC + '/v1', 'kind': 'ClusterRole',
                       'metadata': {'name': 'hub-operator-manager-role'}, 'rules': hub.FLEET + hub.LOCAL}
            local = {'apiVersion': hub.RBAC + '/v1', 'kind': 'Role',
                     'metadata': {'name': 'hub-operator-manager-role', 'namespace': 'system'},
                     'rules': hub.LOCAL_SECRETS}
            source['config/rbac/role.yaml'] = yaml.safe_dump_all([local, manager])
            source['config/rbac/leader_election_role.yaml'] = yaml.safe_dump({'rules': hub.LEASE})

            @contextmanager
            def revision(repo, ref):
                yield 'abc', source.__getitem__

            with patch.object(hub, 'hub_revision', revision):
                hub.sync('repo', 'ref', root)
                output = root / 'config/hub/rbac/resources.yaml'
                expected = output.read_bytes()
                hub.sync('repo', 'ref', root)
                self.assertEqual(output.read_bytes(), expected)
                # A matching rule in the wrong scope must not satisfy the check.
                local['rules'] = local['rules'] + manager['rules']
                manager['rules'] = []
                source['config/rbac/role.yaml'] = yaml.safe_dump_all([manager, local])
                with self.assertRaisesRegex(ValueError, 'missing from upstream'):
                    hub.sync('repo', 'ref', root)
                (base / name).write_bytes(b'different schema')
                with self.assertRaisesRegex(ValueError, 'differs'):
                    hub.sync('repo', 'ref', root)
                self.assertEqual(output.read_bytes(), expected)

    def test_shipped_identity_and_permissions(self):
        manifests = hub.ROOT / 'bundle/manifests'
        expected = list(yaml.safe_load_all((hub.ROOT / 'config/hub/rbac/resources.yaml').read_bytes()))
        actual = [yaml.safe_load(p.read_bytes()) for p in manifests.glob('lightspeed-hub-*.yaml')]
        self.assertEqual(len(actual), len(expected))
        for obj in expected:
            kind, name = obj['kind'], obj['metadata']['name']
            match, = [x for x in actual if (x['kind'], x['metadata']['name']) == (kind, name)]
            if kind.endswith('Binding'):
                self.assertEqual(match['subjects'], [{'kind': 'ServiceAccount', 'name': hub.SA, 'namespace': hub.NS}])
                self.assertEqual(match['roleRef'], obj['roleRef'])
            elif kind.endswith('Role'):
                self.assertEqual(match['rules'], obj['rules'])
                for r in match['rules']:
                    self.assertFalse({'*', 'bind', 'escalate', 'impersonate'} & set(r['verbs']))
                    self.assertNotIn('*', r['resources'])
                    if set(r['resources']) & {'roles', 'rolebindings'} and set(r['verbs']) & {'list', 'watch'}:
                        self.assertEqual(kind, 'Role')
                        self.assertEqual(r['resourceNames'], [hub.ADAPTER])
                    if kind == 'ClusterRole' and 'secrets' in r['resources']:
                        self.assertEqual(set(r['verbs']), {'get', 'list', 'watch'})
                        self.assertEqual(r['resourceNames'], ['lightspeed-hub-agent'])
        csv = yaml.safe_load(next(manifests.glob('*.clusterserviceversion.yaml')).read_bytes())
        install = csv['spec']['install']['spec']
        self.assertEqual({d['name'] for d in install['deployments']},
                         {'lightspeed-operator-controller-manager', 'lightspeed-agentic-operator-controller-manager'})
        for section in ('permissions', 'clusterPermissions'):
            self.assertNotIn(hub.SA, [p['serviceAccountName'] for p in install[section]])


if __name__ == '__main__':
    unittest.main()
