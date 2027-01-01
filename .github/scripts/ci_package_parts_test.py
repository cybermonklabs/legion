import json
import os
import runpy
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path


SCRIPT = Path(__file__).absolute().with_name('ci-package-parts.py')
ROUTER = runpy.run_path(str(SCRIPT))
LAYOUT = sorted(f'//packages/dispatch:e2e_layout_shard_{number}' for number in range(1, 25))
DASHBOARD = sorted(f'//packages/dispatch:e2e_multiprocess_dashboard_{number}' for number in range(1, 29))
WEB = '//packages/dispatch:browser_cover_operator_test'
DISPATCH = '//packages/envoy/cmd/dispatch:dispatch_test'
API = '//packages/envoy/internal/dispatch/api:api_test'
WRITER = '//packages/envoy/infra/writerhold:writerhold_test'
GRAPH = list(ROUTER['GRAPH_PARTS'])


def selection(groups):
    return sorted(label for group in groups.values() for label in group)


class RoutingTest(unittest.TestCase):
    def test_client_and_envoy_vets_run_separately_when_api_and_pi_legion_change(self):
        client = '//packages/envoy-client:bun_test_nats_wss'
        plugin = '//packages/pi-legion:bun_test_controller_p0_t36'
        vets = ['//packages/envoy:go_vet_darwin', '//packages/envoy:go_vet_linux']
        self.assert_parts(client=[client], vets=vets, other=['//packages/daemon:go_vet_darwin', API, plugin])
        self.assert_parts(client=[client], vets=[], other=[API, plugin])
        packages = {label[2:].partition(':')[0] for label in (client, API, plugin)}
        for missing in packages:
            self.assertEqual([], ROUTER['plan'](packages - {missing}))
        self.assertEqual(['tools', 'other'], ROUTER['plan'](packages | {'', 'scripts'}))

    def test_contracts_with_shared_server_packages_split_without_the_dispatch_command(self):
        contracts = '//packages/contracts:bun_test'
        delivery = '//packages/envoy/internal/dispatch/delivery:delivery_test'
        load = '//packages/envoy/loadtest:loadtest_test'
        search = '//packages/envoy/internal/dispatch/api/tests/search:search_test'
        store = '//packages/envoy/internal/dispatch/store:store_test'
        telemetry = '//packages/envoy/internal/dispatch/telemetry:telemetry_test'
        text = '//packages/envoy/internal/dispatch/text:text_test'
        vet = '//packages/envoy:go_vet_linux'
        self.assert_parts(client=[store, load], tools=[contracts], events=[telemetry], vets=[vet],
                          other=[search, delivery, text])
        packages = {label[2:].partition(':')[0]
                    for label in (contracts, delivery, load, search, store, telemetry, text, vet)}
        for missing in ('packages/contracts', 'packages/envoy/internal/dispatch/text',
                        'packages/envoy/internal/dispatch/telemetry'):
            with self.subTest(missing=missing):
                self.assertEqual([], ROUTER['plan'](packages - {missing}))
                self.assertEqual([], ROUTER['plan'](packages - {missing} | {missing + '-old'}))
        shared = {label[2:].partition(':')[0] for label in (contracts, telemetry, text)}
        self.assertEqual(['client', 'tools', 'events', 'vets', 'other'], ROUTER['plan'](shared))
        self.assertEqual([], ROUTER['plan'](shared | {'packages/envoy/cmd/dispatch'}))

    def test_programs_shares_api_when_load_and_store_run_together(self):
        load = '//packages/envoy/loadtest:cluster_test'
        store = '//packages/envoy/internal/dispatch/store:store_test'
        listener = '//packages/envoy/cmd/listener:listener_test'
        issue = '//packages/envoy/internal/dispatch/api/tests/issues:issues_test'
        sibling = '//packages/envoy/internal/dispatch/apiclient:client_test'
        vet = '//packages/envoy:go_vet_linux'
        self.assert_parts(tools=['//:guard'], programs=[DISPATCH, issue, API],
                          vets=[listener, vet], other=[sibling, store, load])
        parts = ['tools', 'programs', 'vets', 'other']
        labels = [DISPATCH, load, store, API, issue]
        for missing in (DISPATCH, load, store):
            with self.subTest(missing=missing):
                groups = ROUTER['divide']([label for label in labels if label != missing], parts)
                self.assertEqual([API, issue], groups['other'][-2:])
        for missing in ('tools', 'vets'):
            with self.subTest(missing=missing):
                groups = ROUTER['divide'](labels, [part for part in parts if part != missing])
                self.assertEqual([API, issue], groups['other'][-2:])
        self.assertEqual([API, issue], ROUTER['divide'](labels, [*parts, 'api'])['api'])

    def test_full_web_server_plan_shares_root_checks_with_vets(self):
        parts = ['tools', 'api', 'other', 'programs', 'scripts', 'events', 'infra', 'vets', 'web', 'layout']
        labels = ['//:guard', '//packages/daemon:unit', '//packages/envoy:go_vet_linux',
                  '//packages/envoy/scripts:fixture', '//scripts:check']
        groups = ROUTER['divide'](labels, parts)
        self.assertEqual(sorted(labels), selection(groups))
        self.assertEqual(['//:guard', '//packages/envoy:go_vet_linux', '//scripts:check'], groups['vets'])
        self.assertEqual(['//packages/daemon:unit'], groups['tools'])
        self.assertEqual(['//packages/envoy/scripts:fixture'], groups['scripts'])
        smaller = ROUTER['divide'](labels, parts[:-1])
        self.assertEqual(['//:guard', '//packages/daemon:unit', '//scripts:check'], smaller['tools'])

    def assert_parts(self, **expected):
        labels = selection(expected)
        packages = {label[2:].partition(':')[0] for label in labels}
        parts = ROUTER['plan'](packages)
        self.assertCountEqual(parts, expected.keys())
        self.assertEqual(ROUTER['divide'](labels, parts), expected)

    def test_root_checks_with_plugins_client_and_bus(self):
        self.assert_parts(plugins=['//packages/claude-envoy:unit', '//packages/envoy-client:unit',
                                   '//packages/pi-envoy:unit'],
                          other=['//:guard', '//packages/envoy/internal/bus:bus_test', '//scripts:unit'])
        packages = {'', 'scripts', 'packages/claude-envoy', 'packages/pi-envoy', 'packages/envoy-client',
                    'packages/envoy/internal/bus'}
        for package in packages:
            with self.subTest(without=package):
                self.assertEqual(ROUTER['plan'](packages - {package}), [])
                self.assertEqual(ROUTER['plan'](packages - {package} | {package + '-old'}), [])

    def test_root_checks_with_daemon_and_cloud_infrastructure(self):
        self.assert_parts(tools=['//:guard', '//packages/daemon/internal/daemon:daemon_test'],
                          other=['//packages/envoy/infra/gcp:gcp_test'])
        packages = {'', 'packages/daemon/internal/daemon', 'packages/envoy/infra/gcp'}
        for package in packages:
            with self.subTest(without=package):
                self.assertEqual(ROUTER['plan'](packages - {package}), [])
                self.assertEqual(ROUTER['plan'](packages - {package} | {package + '-old'}), [])

    def test_mixed_web(self):
        self.assert_parts(
            layout=LAYOUT, web=[WEB], scripts=['//packages/envoy/scripts:smoke_test'],
            infra=['//packages/envoy/infra/writerholder:test', '//packages/envoy/infra:go_vet_live'],
            writer=[WRITER], client=['//packages/envoy-client:client_test'], programs=[DISPATCH],
            tools=['//:root_test', '//packages/daemon:test', '//packages/dispatch-old:e2e_layout_shard_1',
                   '//packages/envoy-client-old:test', '//scripts:test'],
            vets=['//packages/envoy:go_vet_linux'],
            other=['//packages/envoy/infrastructure:test', '//packages/envoy/scripts-old:test'],
        )

    def test_web_and_scripts_share_root_ci_and_release_checks_with_layout(self):
        parts = ['layout', 'web', 'scripts', 'tools', 'other']
        checks = ['//:ci_build_and_test_test', '//:release_paths_test']
        carry = '//tools/moves/cmd/legion-carry:native_clock_test'
        model = '//tests/models:order_test'
        keep = ['//:guard', '//bazel:ci_build_and_test_test', '//tools-old:release_paths_test']
        groups = ROUTER['divide']([*checks, carry, model, *keep], parts)
        self.assertEqual(checks, groups['layout'])
        self.assertEqual([carry, *keep], groups['tools'])
        for missing in (carry, model, 'scripts'):
            with self.subTest(without=missing):
                labels = [label for label in [*checks, carry, model] if label != missing]
                groups = ROUTER['divide'](labels, [part for part in parts if part != missing])
                self.assertEqual(checks, groups['tools'][:2])

    def test_web_and_scripts_share_the_tools_worker_load(self):
        design = '//packages/design:consumer_browser_shard_5'
        editor = '//packages/proof-editor:editor_test'
        script = '//scripts:delivery_test'
        library = '//scripts/e2e/lib:check'
        model = '//tests/models:order_test'
        root = '//:root_test'
        smoke = '//packages/envoy/scripts:smoke_test'
        self.assert_parts(layout=[design, LAYOUT[0], editor], web=[WEB], scripts=[smoke, library, script],
                          tools=[root, '//packages/design-old:test', '//scripts-old:test', '//tests/models-old:test'],
                          other=[model])
        self.assert_parts(layout=[LAYOUT[0]], web=[WEB], tools=[root, design, editor, library, script, model],
                          other=['//packages/envoy:test'])
        self.assert_parts(layout=[LAYOUT[0]], web=[WEB], scripts=[smoke],
                          tools=[root, design, editor, library, script, '//tests/models-old:test'], other=[])

    def test_server_and_infra_without_api_or_root_changes(self):
        self.assert_parts(infra=[WRITER], programs=[DISPATCH], vets=['//packages/envoy:go_vet_linux'],
                          other=['//packages/envoy/internal/bus:test'])
        self.assert_parts(layout=LAYOUT, web=[WEB], infra=[WRITER], programs=[DISPATCH],
                          tools=['//packages/daemon/internal/store:test'], vets=['//packages/envoy:go_vet_linux'],
                          events=['//packages/envoy/internal/bus:test', '//packages/envoy/internal/dispatch/telemetry:test'],
                          other=['//packages/envoy/internal/busy:test', '//packages/envoy/internal/dispatch/telemetry2:test'])

    def test_client_shares_load_and_store_tests_when_events_run_separately(self):
        client = '//packages/envoy-client:build'
        bus = '//packages/envoy/internal/bus:test'
        shared = ['//packages/envoy/internal/dispatch/store/advisorystore:test',
                  '//packages/envoy/internal/dispatch/store:test',
                  '//packages/envoy/loadtest/browsertype:test', '//packages/envoy/loadtest:test']
        others = ['//packages/envoy/internal/dispatch/storehouse:test', '//packages/envoy/loadtesting:test']
        labels = [client, bus, *shared, *others]
        groups = ROUTER['divide'](labels, ['client', 'events', 'other'])
        self.assertEqual(sorted(labels), selection(groups))
        self.assertEqual([client, *shared], groups['client'])
        self.assertEqual([bus], groups['events'])
        self.assertEqual(others, groups['other'])
        for parts in (['client', 'other'], ['events', 'other']):
            self.assertEqual(shared, ROUTER['divide'](shared, parts)['other'])

    def test_dispatch_and_api(self):
        self.assert_parts(programs=[DISPATCH], other=[API])
        self.assert_parts(programs=[DISPATCH], api=[API],
                          other=['//packages/envoy/cmdline:test', '//packages/envoy/internal/bus:test',
                                 '//packages/envoy/internal/dispatch/apiv2:test'])
        self.assert_parts(infra=[WRITER], other=[DISPATCH])

    def test_dispatch_with_an_api_subpackage(self):
        delivery = '//packages/envoy/internal/dispatch/api/tests/delivery:test'
        sibling = '//packages/envoy/internal/dispatch/apiv2:test'
        self.assert_parts(programs=[DISPATCH], vets=['//packages/envoy:go_vet_linux'], other=[delivery])
        self.assert_parts(programs=[DISPATCH], api=[delivery],
                          other=['//packages/envoy/internal/bus:test', sibling])
        server = 'packages/envoy/cmd/dispatch'
        self.assertEqual(ROUTER['plan']({server, 'packages/envoy/internal/dispatch/apiv2'}), [])
        self.assertEqual(ROUTER['plan']({'packages/envoy/internal/dispatch/api/tests/delivery'}), [])

    def test_api_subpackage_without_dispatch_keeps_the_existing_split(self):
        self.assert_parts(scripts=['//packages/envoy/scripts:smoke_test'],
                          other=['//packages/envoy/internal/dispatch/api/tests/delivery:envoy_gofmt_test',
                                 '//packages/envoy:go_vet_linux'])

    def test_listener_runs_apart_from_scripts_and_dispatch(self):
        listener = '//packages/envoy/cmd/listener:listener_multiprocess_state_test'
        sibling = '//packages/envoy/cmd/listener-tools:test'
        control = '//packages/envoy/cmd/listener:control_double_refusal_count'
        script = '//packages/envoy/scripts:smoke_test'
        bus = '//packages/envoy/internal/bus:bus_test'
        vet = '//packages/envoy:go_vet_linux'
        self.assert_parts(scripts=[script], programs=[DISPATCH, sibling], api=[listener], other=[bus, vet])
        parts = ['scripts', 'programs', 'api', 'controls', 'other']
        labels = [DISPATCH, listener, sibling, control, script, bus, vet]
        self.assertEqual(ROUTER['divide'](labels, parts), {
            'scripts': [script], 'programs': [DISPATCH, sibling], 'api': [listener], 'controls': [control],
            'other': [bus, vet]})
        for command in ('//packages/envoy/cmd/dispatch-seed:test', '//packages/envoy/cmd/cipherd:test'):
            self.assertEqual(ROUTER['divide']([command, listener], parts)['programs'], [command, listener])
        self.assert_parts(scripts=[script], programs=[DISPATCH, sibling], other=[bus])

    def test_dispatch_and_listener_share_work_with_existing_api_part(self):
        listener = '//packages/envoy/cmd/listener:listener_multiprocess_election_6_to_10_test'
        sibling = '//packages/envoy/cmd/listener-tools:test'
        bus = '//packages/envoy/internal/bus:test'
        self.assert_parts(infra=[WRITER], programs=[DISPATCH, sibling], api=[listener, API],
                          vets=['//packages/envoy:go_vet_linux'], other=[bus])
        self.assert_parts(programs=[DISPATCH, listener], other=[API])
        self.assert_parts(programs=['//packages/envoy/cmd/dispatch-seed:test', listener],
                          api=[API], tools=['//:check'], scripts=['//packages/envoy/scripts:smoke_test'], other=[])

    def test_listener_shares_vets_when_dispatch_has_no_api_part(self):
        listener = '//packages/envoy/cmd/listener:listener_test'
        sibling = '//packages/envoy/cmd/listener-tools:test'
        vet = '//packages/envoy:go_vet_linux'
        self.assert_parts(infra=[WRITER], programs=[DISPATCH, sibling], vets=[listener, vet], other=[])
        self.assertEqual(ROUTER['divide'](['//packages/envoy/cmd/dispatch-seed:test', listener, vet],
                                          ['programs', 'vets', 'other']),
                         {'programs': ['//packages/envoy/cmd/dispatch-seed:test', listener], 'vets': [vet], 'other': []})

    def test_listener_with_cipherd_dispatch_and_api(self):
        cipherd = '//packages/envoy/cmd/cipherd:login_test'
        listener = '//packages/envoy/cmd/listener:listener_multiprocess_kill_delivery_test'
        delivery = '//packages/envoy/cmd/dispatch:event_store_delivery_test'
        self.assert_parts(programs=[cipherd, delivery], api=[listener, API],
                          vets=['//packages/envoy:go_vet_linux'], other=['//packages/envoy/internal/session:test'])
        for sibling in (cipherd, delivery, listener):
            labels = [label.replace(':', '-tools:') if label == sibling else label
                      for label in (cipherd, delivery, listener, API)]
            parts = ROUTER['plan']({label[2:].partition(':')[0] for label in labels})
            self.assertNotIn('api', parts)

    def test_listener_with_infrastructure_and_client(self):
        listener = 'packages/envoy/cmd/listener'
        client = 'packages/envoy-client'
        infra = 'packages/envoy/infra/gcp'
        self.assert_parts(infra=[f'//{infra}:test', '//packages/envoy/infra:go_vet_live'],
                          client=[f'//{client}:bun_test'], programs=[f'//{listener}:test'],
                          other=['//packages/envoy/internal/bus:test', '//packages/envoy:go_vet_linux'])
        packages = {listener, client, infra}
        for package in [listener, infra]:
            with self.subTest(package=package):
                self.assertEqual(ROUTER['plan'](packages - {package}), [])
        self.assertEqual(ROUTER['plan']({listener + '-old', client, infra}), [])
        self.assertEqual(ROUTER['plan']({listener, client, 'packages/envoy/infrastructure'}), [])
        self.assertEqual(ROUTER['plan']({'', *packages}), ['infra', 'client', 'tools', 'programs', 'other'])

    def test_dispatch_with_delivery_and_vets(self):
        delivery = '//packages/envoy/internal/dispatch/delivery:delivery_test_shard_4'
        vet = '//packages/envoy:go_vet_linux'
        self.assert_parts(programs=[DISPATCH], vets=[vet], other=[delivery])
        packages = {label[2:].partition(':')[0] for label in (DISPATCH, delivery, vet)}
        for package in packages:
            with self.subTest(sibling=package + '-old'):
                self.assertEqual(ROUTER['plan'](packages - {package} | {package + '-old'}), [])
        listener = 'packages/envoy/cmd/listener'
        self.assertNotIn('vets', ROUTER['plan'](packages | {listener}))
        self.assertEqual(ROUTER['plan'](packages | {'packages/envoy/cmd/cipherd', 'packages/daemon'}),
                         ['tools', 'other'])

    def test_listener_with_infrastructure_without_client(self):
        listener = 'packages/envoy/cmd/listener'
        infra = 'packages/envoy/infra/core'
        self.assert_parts(infra=[f'//{infra}:test'], programs=[f'//{listener}:test'],
                          other=['//packages/envoy/internal/bus:test', '//packages/envoy:go_vet_linux'])
        for packages in [{listener}, {infra}, {listener + '-old', infra},
                         {listener, 'packages/envoy/infrastructure'}]:
            with self.subTest(packages=packages):
                self.assertEqual(ROUTER['plan'](packages), [])
        self.assertEqual(ROUTER['plan']({'', listener, infra}), ROUTER['plan']({'', listener}))

    def test_listener_with_both_plugins_and_client(self):
        listener = 'packages/envoy/cmd/listener'
        client = 'packages/envoy-client'
        claude = 'packages/claude-envoy'
        pi = 'packages/pi-envoy'
        self.assert_parts(client=[f'//{client}:bun_test'], programs=[f'//{listener}:test'],
                          plugins=[f'//{claude}:relay', f'//{pi}:handbacks'],
                          other=['//packages/envoy/internal/store:test', '//packages/envoy:go_vet_linux'])
        packages = {listener, client, claude, pi}
        for package in packages:
            with self.subTest(without=package):
                self.assertEqual(ROUTER['plan'](packages - {package}), [])

    def test_both_commands_and_delivery_get_separate_workers(self):
        listener = '//packages/envoy/cmd/listener:listener_test'
        delivery = '//packages/envoy/internal/dispatch/delivery:delivery_alone_test'
        self.assert_parts(programs=[DISPATCH], api=[listener], other=[delivery])
        packages = {label[2:].partition(':')[0] for label in (DISPATCH, listener, delivery)}
        for package in packages:
            with self.subTest(sibling=package + '-old'):
                self.assertEqual(ROUTER['plan'](packages - {package} | {package + '-old'}), [])

    def test_both_commands_and_load_tests_get_separate_workers(self):
        listener = '//packages/envoy/cmd/listener:listener_test'
        load = '//packages/envoy/loadtest:cluster_test'
        vet = '//packages/envoy:go_vet_linux'
        self.assert_parts(programs=[DISPATCH], vets=[listener, vet], other=[load])
        packages = {label[2:].partition(':')[0] for label in (DISPATCH, listener, load)}
        for package in packages:
            with self.subTest(sibling=package + '-old'):
                self.assertEqual(ROUTER['plan'](packages - {package} | {package + '-old'}), [])
        self.assertEqual(ROUTER['plan'](packages | {'packages/envoy/internal/dispatch/delivery'}),
                         ['programs', 'api', 'other'])

    def test_listener_shares_tools_when_client_bus_and_api_change(self):
        client = '//packages/envoy-client:client_test'
        bus = '//packages/envoy/internal/bus:bus_test'
        listener = '//packages/envoy/cmd/listener:listener_test'
        sibling = '//packages/envoy/cmd/listener-old:test'
        self.assert_parts(tools=[client, listener], other=[sibling, bus, API])
        labels = [client, bus, API, listener]
        for label in (client, bus, API):
            with self.subTest(sibling=label):
                changed = [value if value != label else value.replace(':', '-old:') for value in labels]
                groups = ROUTER['divide'](changed, ['tools', 'other'])
                self.assertIn(listener, groups['other'])
        groups = ROUTER['divide'](labels, ['tools', 'programs', 'other'])
        self.assertEqual(groups['programs'], [listener])

    def test_listener_with_client_and_bus(self):
        listener = 'packages/envoy/cmd/listener'
        client = 'packages/envoy-client'
        bus = 'packages/envoy/internal/bus'
        self.assert_parts(tools=[f'//{client}:bun_test'],
                          other=[f'//{listener}:test', f'//{bus}:test', '//packages/envoy:go_vet_linux'])
        packages = {listener, client, bus}
        self.assertEqual(ROUTER['plan'](packages | {''}), ROUTER['plan']({'', listener}))
        self.assertEqual(ROUTER['plan'](packages | {'packages/dispatch'}), ['layout', 'web', 'client', 'other'])
        for package in packages:
            with self.subTest(without=package):
                self.assertEqual(ROUTER['plan'](packages - {package}), [])
                self.assertEqual(ROUTER['plan'](packages - {package} | {package + '-old'}), [])

    def test_listener_with_bus_and_delivery(self):
        listener = 'packages/envoy/cmd/listener'
        bus = 'packages/envoy/internal/bus'
        delivery = 'packages/envoy/internal/dispatch/delivery'
        self.assert_parts(programs=[f'//{listener}:listener_multiprocess_short_drop_test'],
                          other=[f'//{bus}:test', f'//{delivery}:test'])
        packages = {listener, bus, delivery}
        for package in packages:
            with self.subTest(without=package):
                self.assertEqual(ROUTER['plan'](packages - {package}), [])
                self.assertEqual(ROUTER['plan'](packages - {package} | {package + '-old'}), [])
        self.assertEqual(ROUTER['plan'](packages | {'packages/envoy/cmd/dispatch'}), ['programs', 'api', 'other'])
        self.assertEqual(ROUTER['plan'](packages | {'packages/envoy-client'}), ['tools', 'other'])

    def test_listener_and_vets_run_apart_from_the_request_layers_of_dispatch(self):
        listener = '//packages/envoy/cmd/listener:listener_multiprocess_roll_test'
        accesslog = '//packages/envoy/internal/dispatch/accesslog:accesslog_test'
        auth = '//packages/envoy/internal/dispatch/auth:auth_test'
        subjects = '//packages/envoy/checks/subject-order:subject_order_test'
        control = '//packages/envoy/cmd/listener:control_lost_take'
        self.assert_parts(programs=[listener], vets=['//packages/envoy:go_vet_darwin', '//packages/envoy:go_vet_linux'],
                          other=[subjects, accesslog, auth])
        self.assertEqual([control], ROUTER['divide']([control, listener], ['programs', 'vets', 'controls', 'other'])['controls'])
        packages = {label[2:].partition(':')[0] for label in (listener, accesslog, auth)}
        for package in packages:
            with self.subTest(without=package):
                self.assertEqual(ROUTER['plan'](packages - {package}), [])
                self.assertEqual(ROUTER['plan'](packages - {package} | {package + '-old'}), [])

    def test_web_with_both_plugins_client_and_root_checks(self):
        self.assert_parts(layout=LAYOUT, web=[WEB],
                          plugins=['//packages/claude-envoy:unit', '//packages/envoy-client:unit',
                                   '//packages/pi-envoy:unit'],
                          other=['//:guard', '//scripts:unit'])
        packages = {'', 'scripts', 'packages/dispatch', 'packages/claude-envoy', 'packages/pi-envoy',
                    'packages/envoy-client'}
        for missing in packages - {'packages/dispatch'}:
            with self.subTest(missing=missing):
                self.assertEqual(ROUTER['plan'](packages - {missing}), ['layout', 'web', 'other'])

    def test_envoy_vets_run_apart_from_both_plugins_with_web_and_client(self):
        self.assert_parts(layout=LAYOUT, web=[WEB], client=['//packages/envoy-client:unit'],
                          vets=['//packages/envoy:go_vet_darwin', '//packages/envoy:go_vet_linux'],
                          other=['//packages/claude-envoy:unit', '//packages/contracts:unit',
                                 '//packages/envoy/checks/dead-code:unused_test',
                                 '//packages/envoy/checks/subject-order:subject_order_windows_test',
                                 '//packages/envoy:edited_migrations', '//packages/pi-envoy:unit'])
        packages = {'packages/dispatch', 'packages/envoy', 'packages/envoy-client', 'packages/claude-envoy',
                    'packages/pi-envoy'}
        plan = ['layout', 'web', 'client', 'vets', 'other']
        self.assertEqual(ROUTER['plan'](packages), plan)
        for missing, part in {'packages/envoy': {'client', 'vets'}, 'packages/envoy-client': {'client', 'vets'},
                              'packages/claude-envoy': {'vets'}, 'packages/pi-envoy': {'vets'}}.items():
            with self.subTest(missing=missing):
                self.assertEqual(ROUTER['plan'](packages - {missing}), [name for name in plan if name not in part])
        self.assertEqual(ROUTER['plan'](packages | {'scripts'}), ['layout', 'web', 'client', 'tools', 'plugins', 'other'])

    def test_daemon_and_envoy_vets_run_apart_from_the_daemon_tests(self):
        self.assert_parts(vets=['//packages/daemon:go_vet_darwin', '//packages/envoy:go_vet_linux'],
                          other=['//packages/daemon/internal/daemon:unit', '//packages/envoy:unit'])
        packages = {'packages/daemon', 'packages/daemon/internal/daemon', 'packages/envoy'}
        for missing in packages:
            with self.subTest(missing=missing):
                self.assertEqual(ROUTER['plan'](packages - {missing}), [])
        self.assertEqual(ROUTER['plan'](packages | {'', 'packages/envoy/infra/gcp'}), ['tools', 'other'])
        self.assertEqual(ROUTER['plan'](packages | {'packages/envoy-client'}), [])
        self.assertEqual(ROUTER['divide'](['//packages/daemon:go_vet_darwin'], ['programs', 'vets', 'other']),
                         {'programs': [], 'vets': [], 'other': ['//packages/daemon:go_vet_darwin']})

    def test_web_only(self):
        self.assert_parts(layout=LAYOUT, other=[WEB])
        self.assert_parts(layout=LAYOUT, other=['//packages/dispatch/e2e:test', WEB])

    def test_web_and_non_envoy_packages(self):
        self.assert_parts(layout=LAYOUT, web=[WEB], other=['//packages/envoy-client:client_test'])
        self.assert_parts(
            layout=LAYOUT + DASHBOARD,
            web=[WEB],
            other=['//:ci_required_test', '//scripts:consumer_lag_judge_fixtures_part_6_test'],
        )

    def test_dashboard_shares_layout_but_not_the_previous_release_build(self):
        remaining = sorted([WEB, '//packages/dispatch:e2e_multiprocess_two_builds_1_assets'])
        layout = sorted(LAYOUT + DASHBOARD)
        self.assert_parts(layout=layout, other=remaining)
        self.assert_parts(layout=layout, web=remaining, other=[API])

    def test_scripts_and_both_plugins_with_both_go_modules(self):
        self.assert_parts(tools=['//scripts:control'],
                          plugins=['//packages/claude-envoy:test', '//packages/daemon:go_vet_darwin', '//packages/pi-envoy:test'],
                          other=['//packages/envoy:go_vet_linux'])
        packages = {'scripts', 'packages/claude-envoy', 'packages/pi-envoy', 'packages/daemon', 'packages/envoy'}
        for package in packages:
            with self.subTest(without=package):
                self.assertEqual(ROUTER['plan'](packages - {package}), [])

    def test_root_and_listener_command(self):
        listener = 'packages/envoy/cmd/listener'
        root = '//:ci_required_test'
        bus = '//packages/envoy/internal/bus:bus_test'
        command = f'//{listener}:listener_test'
        self.assert_parts(tools=[root, '//packages/daemon:go_vet_darwin'],
                          programs=['//packages/envoy/cmd/cipherd:test', command],
                          other=['//packages/envoy/cmdline:test', bus])
        self.assert_parts(tools=[root, '//packages/contracts:test'], programs=[command],
                          other=['//packages/envoy/infra/core:test', bus])
        self.assertEqual(ROUTER['plan']({listener}), [])
        self.assertEqual(ROUTER['plan']({'', listener + '-old'}), [])
        self.assertEqual(ROUTER['plan']({'', listener, 'packages/envoy/cmd/dispatch'}),
                         ['tools', 'programs', 'other'])

    def test_root_scripts_and_api_split_checks_from_server(self):
        self.assert_parts(tools=['//:check', '//scripts:guard'], other=[API])
        packages = {'', 'scripts', ROUTER['API']}
        for missing in packages:
            self.assertEqual([], ROUTER['plan'](packages - {missing}))

    def test_root_and_dispatch_command(self):
        self.assert_parts(tools=['//:ci_required_test', '//docs/site:typecheck'],
                          programs=sorted([DISPATCH, '//packages/envoy/cmd/dispatch-seed:dispatch-seed_test']),
                          other=sorted(['//packages/envoy:go_vet_linux',
                                        '//packages/envoy/internal/dispatch/store:store_bm25_ranker_test']))
        self.assertEqual(ROUTER['plan']({'', 'packages/envoy/cmd/dispatch-seed'}), [])

    def test_envoy_scripts_bus_and_dispatch_command(self):
        scripts = '//packages/envoy/scripts:smoke_test'
        bus = '//packages/envoy/internal/bus:bus_test'
        self.assert_parts(scripts=[scripts], programs=[DISPATCH],
                          other=[bus, '//packages/envoy/internal/dispatch/delivery:delivery_test_shard_14'])
        for sibling in (scripts, bus, DISPATCH):
            packages = {label[2:].partition(':')[0] + ('-old' if label == sibling else '')
                        for label in (scripts, bus, DISPATCH)}
            self.assertNotIn('programs', ROUTER['plan'](packages))

    def test_scripts_and_dispatch_command(self):
        self.assert_parts(tools=['//docs/site:check', '//scripts:control'], programs=[DISPATCH],
                          other=['//packages/envoy/internal/dispatch/store:store_test', '//packages/envoy:go_vet_linux'])
        for packages in [{'scripts', 'packages/envoy/cmd/dispatch-old'}, {'scripts-old', 'packages/envoy/cmd/dispatch'}]:
            with self.subTest(packages=packages):
                self.assertEqual(ROUTER['plan'](packages), [])

    def test_dispatch_api_and_cross_platform_vets(self):
        self.assert_parts(layout=LAYOUT, web=[WEB], programs=[DISPATCH],
                          vets=['//packages/envoy:go_vet_cipher_no_google', '//packages/envoy:go_vet_darwin',
                                '//packages/envoy:go_vet_linux'],
                          other=[API, '//packages/envoy:receiver_image_test'])

    def test_web_plugins_and_api_do_not_share_the_root_checks(self):
        self.assert_parts(layout=LAYOUT, web=[WEB], scripts=['//packages/envoy/scripts:smoke_test'],
                          api=[API], tools=['//:root_test', '//scripts:test'], programs=[DISPATCH],
                          plugins=['//packages/claude-envoy:test', '//packages/contracts:test', '//packages/pi-envoy:test'],
                          other=['//packages/envoy/infra:go_vet_live'])

    def test_cipherd_with_daemon(self):
        cipherd = 'packages/envoy/cmd/cipherd'
        daemon = 'packages/daemon/internal/api'
        self.assert_parts(tools=['//:root_test', f'//{daemon}:test', '//packages/pi-legion:test'],
                          other=[f'//{cipherd}:test', '//packages/envoy:go_vet_linux'])
        self.assertEqual(ROUTER['plan']({cipherd, 'packages/daemon'}), ['tools', 'other'])
        for packages in [{daemon}, {cipherd}, {cipherd, 'packages/daemon-old'}, {daemon, cipherd + '-old'}]:
            self.assertEqual(ROUTER['plan'](packages), [])

    def test_api_tests_and_document_tests_run_apart_without_the_dispatch_command(self):
        docs = '//packages/envoy/internal/dispatch/docs:docs_norace_rebuild_past_cap_test'
        issues = '//packages/envoy/internal/dispatch/api/tests/issuelists:issue_list_test'
        routes = '//packages/envoy/internal/dispatch/api/tests/routes:caller_reads_1_test'
        vet = '//packages/envoy:go_vet_linux'
        subjects = '//packages/envoy/checks/subject-order:subject_order_test'
        contracts = '//packages/contracts:bun_test'
        self.assert_parts(api=[issues, routes, API], vets=[vet], other=[contracts, subjects, docs])
        packages = {label[2:].partition(':')[0] for label in (docs, issues, routes, vet)}
        for missing in packages:
            with self.subTest(missing=missing):
                self.assertEqual([], ROUTER['plan'](packages - {missing}))
        self.assertIn('programs', ROUTER['plan'](packages | {'packages/envoy/cmd/dispatch', API[2:].partition(':')[0]}))

    def test_small_jobs_stay_together(self):
        for packages in [set(), {'', 'scripts', 'packages/envoy-client'}, {'packages/envoy/infra'},
                         {'packages/envoy/cmd/dispatch'}, {'packages/envoy/internal/dispatch/api'},
                         {'packages/envoy/cmd/dispatch', 'packages/envoy/infrastructure'},
                         {'packages/dispatch-old', 'packages/envoy/scripts-old'}]:
            with self.subTest(packages=packages):
                self.assertEqual(ROUTER['plan'](packages), [])

    def test_controls_of_the_listener_leave_every_other_test_in_its_part(self):
        listener = '//packages/envoy/cmd/listener'
        controls = [f'{listener}:control_double_refusal_count', f'{listener}:control_first_seen_tomorrow']
        own = [f'{listener}:listener_observation_control_test', f'{listener}:listener_test']
        audit = '//packages/daemon/internal/agentsession/auditcontrols:control_audit_wake'
        sibling = '//packages/envoy/cmd/listener-tools:control_double_refusal_count'
        vet = '//packages/envoy:go_vet_linux'
        everything = dict(layout=[], web=[], scripts=[], infra=[], tools=[audit], programs=[DISPATCH, sibling],
                          api=own, events=[], vets=[vet, '//scripts:control_runs'], other=[])
        for rest in (everything,
                     dict(tools=[audit, '//scripts:control_runs'], programs=[sibling, *own], other=[vet]),
                     dict(layout=['//packages/design:test'], web=[], scripts=['//scripts:control_runs'], tools=[audit],
                          other=sorted(['//tests/models:test', vet])),
                     dict(other=sorted([audit, sibling, *own, vet]))):
            with self.subTest(parts=list(rest)):
                expected = rest | {'controls': controls}
                self.assertEqual(ROUTER['divide'](selection(expected), list(expected)), expected)

    def test_graph_parts_take_the_tests_of_packages_dispatch_and_keep_the_split_of_the_others(self):
        client = '//packages/envoy-client:client_test'
        bus = '//packages/envoy/internal/bus:bus_test'
        listener = '//packages/envoy/cmd/listener:listener_test'
        control = '//packages/envoy/cmd/listener:control_one'
        others = sorted([client, bus, API, listener, control, DISPATCH, '//:root_test'])
        graphed = {GRAPH[0]: sorted([*LAYOUT, *DASHBOARD]), GRAPH[1]: [WEB]}
        for parts in (['other'], ['tools', 'other'], ['tools', 'programs', 'other'], ['dispatch', 'controls', 'other']):
            with self.subTest(parts=parts):
                groups = ROUTER['divide'](sorted([*others, *LAYOUT, *DASHBOARD, WEB]), [*parts[:-1], *GRAPH, 'other'])
                self.assertEqual(groups, ROUTER['divide'](others, parts) | graphed)

    def test_rejects_duplicates_and_patterns(self):
        for labels, parts in [([WEB, WEB], ['other']), ([WEB], ['other', 'other']),
                              ([WEB], ['other', '../../unexpected']), ([WEB], ['web']),
                              ([WEB], [GRAPH[0], 'other']), ([WEB], [GRAPH[1], 'other']),
                              *[([label], ['other']) for label in ('//...', '//...:all', '//pkg:all',
                                                                  '//pkg:all-targets', '//pkg:*', '//p/../q:test',
                                                                  '//p//q:test', '///pkg:test', '//pkg:two words')]]:
            with self.subTest(labels=labels, parts=parts), self.assertRaises(SystemExit):
                ROUTER['divide'](labels, parts)


class PackagePartsCommandTest(unittest.TestCase):
    groups = {'layout': LAYOUT, 'web': [WEB], 'infra': ['//packages/envoy/infra:go_vet_live'],
              'writer': [WRITER], 'tools': ['//:root_test'], 'other': []}

    def git(self, *args):
        return subprocess.check_output(['git', '-c', 'user.name=test', '-c', 'user.email=test@example.com', *args],
                                       cwd=self.repo, env=self.env, text=True).strip()

    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.repo = self.root / 'merge'
        workspace = self.root / 'base'
        self.env = dict(PATH=os.environ['PATH'], GIT_CONFIG_GLOBAL=os.devnull, GIT_CONFIG_NOSYSTEM='1',
                        RUNNER_TEMP=str(self.root), GITHUB_WORKSPACE=str(workspace),
                        GITHUB_RUN_ID='123', GITHUB_RUN_ATTEMPT='2')
        self.make_merge(workspace)
        self.env.update(LEGION_BASE_SHA=self.base, TESTED_SHA=self.merge,
                        LEGION_PACKAGE_PARTS=json.dumps(list(self.groups)))
        self.selected = self.root / 'affected-targets.txt'
        self.selection = ''.join(label + '\n' for label in selection(self.groups))
        self.selected.write_text(self.selection)
        self.results = self.root / 'package-results'
        self.results.mkdir()

    def make_merge(self, workspace):
        scripts = self.repo / '.github/scripts'
        scripts.mkdir(parents=True)
        self.git('init', '-q')
        for script in (SCRIPT, SCRIPT.with_name('ci-required.py')):
            shutil.copyfile(script, scripts / script.name)
        (scripts.parent / 'changelog-packages').write_text('packages/envoy\n')
        packages = [self.repo / 'packages/dispatch', self.repo / 'packages/envoy/infra/writerhold']
        for package in [self.repo, *packages]:
            package.mkdir(parents=True, exist_ok=True)
            (package / 'BUILD.bazel').touch()
        self.git('add', '.')
        self.base = self.git('commit-tree', self.git('write-tree'), '-m', 'base')
        self.git('worktree', 'add', '-q', '--detach', str(workspace), self.base)
        self.script = workspace / '.github/scripts' / SCRIPT.name
        (scripts / 'ci-required.py').write_text('raise SystemExit("ran the head selector")\n')
        for package in packages:
            (package / 'changed').touch()
        self.git('add', '.')
        tree = self.git('write-tree')
        head = self.git('commit-tree', tree, '-p', self.base, '-m', 'head')
        self.merge = self.git('commit-tree', tree, '-p', self.base, '-p', head, '-m', 'merge')
        self.git('update-ref', 'HEAD', self.merge)

    def command(self, *args, fails=False, **env):
        result = subprocess.run([sys.executable, '-I', self.script, *args], cwd=self.repo, env=self.env | env,
                                text=True, capture_output=True)
        if fails:
            self.assertNotEqual(result.returncode, 0, result)
            return result.stderr
        self.assertEqual(result.returncode, 0, result.stderr)
        return result.stdout

    def test_plan_uses_base_selector_and_committed_owners(self):
        (self.repo / 'packages/dispatch/BUILD.bazel').unlink()
        plan = self.command('plan', self.base, self.merge)
        self.assertEqual(json.loads(plan), list(self.groups))
        self.assertEqual(self.command('plan', self.merge, self.merge), '')
        self.command('plan', 'HEAD', self.merge, fails=True)
        self.command('plan', self.base, self.base, fails=True)

    def test_a_plan_with_the_build_service_has_no_parts(self):
        # Build and test sends its actions to the build service, so ci runs every required test itself. Without the
        # secret, as on a pull request from a fork or when the secret is gone, the plan divides the same change.
        for switch, want in (('true', ''), ('false', json.dumps(list(self.groups), separators=(',', ':')) + '\n'),
                             ('', json.dumps(list(self.groups), separators=(',', ':')) + '\n')):
            with self.subTest(switch=switch):
                self.assertEqual(self.command('plan', self.base, self.merge, LEGION_RUN_BUILD_SERVICE=switch), want)

    def take_parts(self, groups):
        selected = ''.join(label + '\n' for label in selection(groups))
        for name, labels in groups.items():
            folder = self.results / f'ci-report-part-2-{name}'
            self.selected.write_text(selected)
            self.command('take', LEGION_PACKAGE_PART=name, BEP_DIR=str(folder))
            self.assertEqual(self.selected.read_text().splitlines(), labels)
        self.selected.write_text(self.selection)

    def merge_change(self, main, change):
        """Commit a main with the files `main` and the merge of a pull request that adds the files `change`."""
        self.git('read-tree', '-u', '--reset', self.base)
        commits = []
        for paths in (main, change):
            for path in paths:
                file = self.repo / path
                file.parent.mkdir(parents=True, exist_ok=True)
                file.touch()
            self.git('add', '.')
            parents = [flag for parent in commits for flag in ('-p', parent)]
            commits.append(self.git('commit-tree', self.git('write-tree'), *parents, '-m', 'files'))
        self.git('update-ref', 'HEAD', commits[-1])
        return commits

    def test_a_change_of_a_listener_with_controls_plans_a_part_for_them(self):
        listener, client, bus = 'packages/envoy/cmd/listener', 'packages/envoy-client', 'packages/envoy/internal/bus'
        dispatch = 'packages/envoy/cmd/dispatch'
        main = [f'{package}/BUILD.bazel' for package in (listener, client, bus, dispatch, 'packages/envoy')]
        control = f'{listener}/faults/double_refusal_count.patch'
        controlled = [*main, control]
        # Each change but the last one leaves packages/dispatch as it is, so the selector reads the graph for it.
        for name, held, changed, want in (
            ('the listener has no control', main, [f'{listener}/1.go'], [*GRAPH, 'other']),
            ('the change adds the first control', main, [control], ['controls', *GRAPH, 'other']),
            ('the listener alone', controlled, [f'{listener}/2.go'], ['controls', *GRAPH, 'other']),
            ('both commands without controls', main, [f'{listener}/2.go', f'{dispatch}/2.go'], [*GRAPH, 'other']),
            ('both commands with controls', controlled, [f'{listener}/2.go', f'{dispatch}/2.go'],
             ['dispatch', 'controls', *GRAPH, 'other']),
            ('with the client and the bus', controlled, [f'{listener}/3.go', f'{client}/3.ts', f'{bus}/3.go'],
             ['tools', 'controls', *GRAPH, 'other']),
            ('with the root too', controlled, [f'{listener}/4.go', f'{client}/4.ts', f'{bus}/4.go', '4.md'],
             ['tools', 'programs', 'controls', *GRAPH, 'other']),
            ('the client and the bus', controlled, [f'{client}/5.ts', f'{bus}/5.go'], [*GRAPH, 'other']),
            ('the web', controlled, ['packages/dispatch/6.ts'], ['layout', 'other']),
        ):
            with self.subTest(name):
                plan = self.command('plan', *self.merge_change(held, changed))
                self.assertEqual(json.loads(plan or '[]'), want)

    def test_a_change_that_the_selector_reads_the_graph_for_plans_parts_for_the_tests_it_selects(self):
        contracts, legiond, envoy = 'packages/contracts', 'packages/daemon/cmd/legiond', 'packages/envoy'
        main = [f'{package}/BUILD.bazel' for package in (contracts, legiond, envoy)]
        for name, changed, want in (
            ('a package of the graph', [f'{contracts}/1.ts'], [*GRAPH, 'other']),
            ('legiond, whose test the graph also holds', [f'{legiond}/1.go'], [*GRAPH, 'other']),
            ('a changelog entry, which no test reads', [f'{envoy}/.changes/unreleased/1.yaml'], []),
            ('packages/dispatch too, whose plan has its parts', ['packages/dispatch/1.ts', f'{contracts}/1.ts'],
             ['layout', 'web', 'other']),
        ):
            with self.subTest(name):
                plan = self.command('plan', *self.merge_change(main, changed))
                self.assertEqual(json.loads(plan or '[]'), want)
        base, merge = self.merge_change(main, [f'{contracts}/2.ts'])
        groups = {'graph-layout': sorted([*LAYOUT, *DASHBOARD]), 'graph-web': [WEB], 'other': [f'//{contracts}:bun_test']}
        self.env.update(LEGION_BASE_SHA=base, TESTED_SHA=merge, LEGION_PACKAGE_PARTS=json.dumps(list(groups)))
        self.selection = ''.join(label + '\n' for label in selection(groups))
        self.take_parts(groups)
        self.assertEqual(self.command('check').splitlines(), [f'ci-report-part-2-{name}' for name in groups])

    def test_memory_and_results_rules_tests_of_the_dispatch_command_run_apart(self):
        dispatch, listener, envoy = 'packages/envoy/cmd/dispatch', 'packages/envoy/cmd/listener', 'packages/envoy'
        api, delivery = f'{envoy}/internal/dispatch/api', f'{envoy}/internal/dispatch/delivery'
        web, daemon = 'packages/dispatch', 'packages/daemon'
        main = [f'{package}/BUILD.bazel' for package in (dispatch, listener, envoy, api, delivery, daemon)]
        memory = [f'//{dispatch}:{name}' for name in ('dispatch_full_margin_memory_other_test_shard_2',
                                                      'dispatch_memory_stored_headings_test',
                                                      'results_rules_ambiguous_event_test')]
        labels = sorted([*memory, f'//{dispatch}-seed:results_rules_test', f'//{dispatch}:dispatch_named_later_test',
                         f'//{dispatch}:results_ci_test', f'//{listener}:listener_test', f'//{envoy}:go_vet_linux',
                         f'//{envoy}/loadtest:cluster_test', f'//{envoy}/internal/dispatch/store:store_test', API, WEB])
        for name, held, changed, want in (
            ('the root', main, ['1.md', f'{dispatch}/1.go'], ['tools', 'programs', 'memory', *GRAPH, 'other']),
            ('delivery', main, [f'{package}/1.go' for package in (dispatch, envoy, delivery)],
             ['programs', 'vets', 'memory', *GRAPH, 'other']),
            ('the root and the API', main, ['1.md', *(f'{package}/1.go' for package in (dispatch, envoy, api))],
             ['tools', 'programs', 'vets', 'memory', *GRAPH, 'other']),
            ('the web and the API', main, [f'{package}/1.go' for package in (dispatch, envoy, api, web)],
             ['layout', 'web', 'programs', 'vets', 'memory', 'other']),
            ('the web, the daemon and the API', main, [f'{package}/1.go' for package in (dispatch, envoy, api, web, daemon)],
             ['layout', 'web', 'tools', 'programs', 'vets', 'memory', 'other']),
            ('controls too', [*main, f'{listener}/faults/one.patch'],
             ['1.md', *(f'{package}/1.go' for package in (dispatch, envoy, api, listener))],
             ['tools', 'programs', 'vets', 'memory', 'controls', *GRAPH, 'other']),
        ):
            with self.subTest(name):
                parts = json.loads(self.command('plan', *self.merge_change(held, changed)))
                self.assertEqual(parts, want)
                groups = ROUTER['divide'](labels, [part for part in parts if part != 'memory'])
                groups['programs'] = [label for label in groups['programs'] if label not in memory]
                self.assertEqual(ROUTER['divide'](labels, parts), groups | {'memory': memory})

    def test_dispatch_leaves_listener_controls_and_other_tests_apart(self):
        control = '//packages/envoy/cmd/listener:control_first_seen_tomorrow'
        listener = '//packages/envoy/cmd/listener:listener_test'
        sibling = '//packages/envoy/cmd/dispatch-seed:test'
        groups = {'dispatch': [DISPATCH], 'controls': [control], 'other': [sibling, listener]}
        self.assertEqual(ROUTER['divide'](selection(groups), list(groups)), groups)

    def test_each_control_of_the_listener_runs_in_one_part(self):
        listener = 'packages/envoy/cmd/listener'
        base, merge = self.merge_change([f'{listener}/BUILD.bazel', f'{listener}/faults/one.patch', 'packages/envoy/BUILD.bazel'],
                                        [f'{listener}/changed.go'])
        controls = [f'//{listener}:control_first_seen_tomorrow', f'//{listener}:control_one']
        rest = [f'//{listener}:listener_test', '//packages/envoy:go_vet_linux']
        self.env.update(LEGION_BASE_SHA=base, TESTED_SHA=merge,
                        LEGION_PACKAGE_PARTS=json.dumps(['controls', *GRAPH, 'other']))
        groups = {'controls': controls, **{name: [] for name in GRAPH}, 'other': rest}
        self.selection = ''.join(label + '\n' for label in selection(groups))
        self.take_parts(groups)
        self.assertEqual(self.command('check').splitlines(), ['ci-report-part-2-controls', 'ci-report-part-2-other'])

    def test_check_recovers_exact_nonempty_lists(self):
        self.take_parts(self.groups)
        folders = self.command('check').splitlines()
        expected = {f'ci-report-part-2-{name}': labels for name, labels in self.groups.items() if labels}
        self.assertCountEqual(folders, expected.keys())
        for folder in folders:
            self.assertEqual((self.root / f'{folder}.txt').read_text().splitlines(), expected[folder])

    def test_wrong_stale_or_duplicate_manifest(self):
        self.take_parts(self.groups)
        path = self.results / 'ci-report-part-2-web/part.json'
        valid = json.loads(path.read_text())
        for change in [{'labels': []}, {'labels': [WRITER]}, {'labels': [WEB, WEB]}, {'part': 'writer'},
                       {'head': self.base}, {'base': self.merge}, {'run': '122'}, {'attempt': '1'}]:
            with self.subTest(change=change):
                path.write_text(json.dumps(valid | change))
                self.command('check', fails=True)

    def test_parts_taken_from_a_shorter_selection_cannot_pass(self):
        self.take_parts(self.groups | {'layout': LAYOUT[1:]})
        self.command('check', fails=True)

    def test_missing_or_extra_artifact_even_for_empty_part(self):
        self.take_parts(self.groups)
        empty = self.results / 'ci-report-part-2-other'
        shutil.copytree(empty, self.results / 'duplicate')
        self.command('check', fails=True)
        shutil.rmtree(self.results / 'duplicate')
        (empty / 'part.json').unlink()
        self.command('check', fails=True)
        empty.rmdir()
        self.command('check', fails=True)

    def test_cannot_narrow_the_plan(self):
        folder = self.results / 'ci-report-part-2-other'
        self.env['LEGION_PACKAGE_PARTS'] = '["other"]'
        self.command('take', fails=True, LEGION_PACKAGE_PART='other', BEP_DIR=str(folder))
        self.assertEqual(self.selected.read_text(), self.selection)
        folder.mkdir()
        receipt = dict(part='other', labels=selection(self.groups), head=self.merge, base=self.base,
                       run='123', attempt='2')
        (folder / 'part.json').write_text(json.dumps(receipt))
        self.command('check', fails=True)


if __name__ == '__main__':
    unittest.main()
