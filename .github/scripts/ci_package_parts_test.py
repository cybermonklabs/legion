import hashlib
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


def selection(groups):
    return sorted(label for group in groups.values() for label in group)


class RoutingTest(unittest.TestCase):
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
                          vets=['//packages/envoy:code_rules_vet', '//packages/envoy:code_rules_vet_tag_sets',
                                '//packages/envoy:go_vet_cipher_no_google', '//packages/envoy:go_vet_darwin',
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

    def test_small_jobs_stay_together(self):
        for packages in [set(), {'', 'scripts', 'packages/envoy-client'}, {'packages/envoy/infra'},
                         {'packages/envoy/cmd/dispatch'}, {'packages/envoy/internal/dispatch/api'},
                         {'packages/envoy/cmd/dispatch', 'packages/envoy/infrastructure'},
                         {'packages/dispatch-old', 'packages/envoy/scripts-old'}]:
            with self.subTest(packages=packages):
                self.assertEqual(ROUTER['plan'](packages), [])

    def test_rejects_duplicates_and_patterns(self):
        for labels, parts in [([WEB, WEB], ['other']), ([WEB], ['other', 'other']),
                              ([WEB], ['other', '../../unexpected']), ([WEB], ['web']),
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

    def take_parts(self, groups):
        selected = ''.join(label + '\n' for label in selection(groups))
        for name, labels in groups.items():
            folder = self.results / f'bazel-bep-part-2-{name}'
            self.selected.write_text(selected)
            self.command('take', LEGION_PACKAGE_PART=name, BEP_DIR=str(folder))
            self.assertEqual(self.selected.read_text().splitlines(), labels)
        self.selected.write_text(self.selection)

    def test_check_recovers_exact_nonempty_lists(self):
        self.take_parts(self.groups)
        folders = self.command('check').splitlines()
        expected = {f'bazel-bep-part-2-{name}': labels for name, labels in self.groups.items() if labels}
        self.assertCountEqual(folders, expected.keys())
        for folder in folders:
            self.assertEqual((self.root / f'{folder}.txt').read_text().splitlines(), expected[folder])

    def test_wrong_stale_or_duplicate_manifest(self):
        self.take_parts(self.groups)
        path = self.results / 'bazel-bep-part-2-web/part.json'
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
        empty = self.results / 'bazel-bep-part-2-other'
        shutil.copytree(empty, self.results / 'duplicate')
        self.command('check', fails=True)
        shutil.rmtree(self.results / 'duplicate')
        (empty / 'part.json').unlink()
        self.command('check', fails=True)
        empty.rmdir()
        self.command('check', fails=True)

    def test_cannot_narrow_the_plan(self):
        folder = self.results / 'bazel-bep-part-2-other'
        self.env['LEGION_PACKAGE_PARTS'] = '["other"]'
        self.command('take', fails=True, LEGION_PACKAGE_PART='other', BEP_DIR=str(folder))
        self.assertEqual(self.selected.read_text(), self.selection)
        folder.mkdir()
        receipt = dict(part='other', labels=selection(self.groups), head=self.merge, base=self.base,
                       run='123', attempt='2')
        (folder / 'part.json').write_text(json.dumps(receipt))
        self.command('check', fails=True)


LARGER = SCRIPT.with_name('ci-larger-parts.py')
PER_WORKER = runpy.run_path(str(LARGER))['LABELS_PER_WORKER']


def shards(count):
    return sorted(f'//packages/dispatch:e2e_full_shard_{number}' for number in range(1, count + 1))


def digest(labels):
    return hashlib.sha256(''.join(label + '\n' for label in sorted(labels)).encode()).hexdigest()


class LargerPartsCommandTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.env = dict(PATH=os.environ['PATH'], RUNNER_TEMP=str(self.root), LEGION_BASE_SHA='b' * 40,
                        TESTED_SHA='a' * 40, GITHUB_RUN_ID='123', GITHUB_RUN_ATTEMPT='2', LEGION_BUILD_SERVICE='true')
        self.selected = self.root / 'affected-targets.txt'
        self.results = self.root / 'package-results'
        self.results.mkdir()

    def command(self, *args, fails=False, **env):
        result = subprocess.run([sys.executable, '-I', LARGER, *args], cwd=self.root, env=self.env | env,
                                text=True, capture_output=True)
        if fails:
            self.assertNotEqual(result.returncode, 0, result)
            return result.stderr
        self.assertEqual(result.returncode, 0, result.stderr)
        return result.stdout

    def plan(self, labels, **given):
        listed = self.root / 'larger-targets.txt'
        listed.write_text(''.join(label + '\n' for label in labels))
        return self.command('plan', listed, **given)

    def take(self, labels, parts):
        self.env['LEGION_SELECTION_SHA256'] = digest(labels)
        taken = {}
        for name in parts:
            self.selected.write_text(''.join(label + '\n' for label in labels))
            self.command('take', LEGION_PACKAGE_PARTS=json.dumps(parts), LEGION_PACKAGE_PART=name,
                         BEP_DIR=str(self.results / f'bazel-bep-part-2-{name}'))
            taken[name] = self.selected.read_text().splitlines()
        self.selected.write_text(''.join(label + '\n' for label in labels))
        return taken

    def test_one_worker_until_the_selection_exceeds_one_workers_share(self):
        for count, workers in [(0, 0), (1, 0), (PER_WORKER, 0), (PER_WORKER + 1, 2),
                               (2 * PER_WORKER, 2), (9 * PER_WORKER + 19, 10)]:
            with self.subTest(count=count):
                planned = self.plan(shards(count))
                if workers:
                    self.assertEqual(json.loads(planned), [str(part) for part in range(1, workers + 1)])
                else:
                    self.assertEqual('', planned)

    def test_each_test_runs_in_one_part_and_ci_accepts_the_receipts(self):
        labels = shards(9 * PER_WORKER + 19)
        parts = json.loads(self.plan(reversed(labels)))
        taken = self.take(labels, parts)
        self.assertEqual(sorted(label for chunk in taken.values() for label in chunk), labels)
        for index, name in enumerate(parts):
            self.assertEqual(labels[index::len(parts)], taken[name])
            self.assertLessEqual(len(taken[name]), PER_WORKER)
        folders = self.command('check', LEGION_PACKAGE_PARTS=json.dumps(parts)).splitlines()
        self.assertEqual(folders, [f'bazel-bep-part-2-{name}' for name in parts])
        for name in parts:
            self.assertEqual((self.root / f'bazel-bep-part-2-{name}.txt').read_text().splitlines(), taken[name])

    def test_ci_rejects_another_division_a_changed_receipt_or_a_missing_part(self):
        labels = shards(2 * PER_WORKER + 1)
        self.take(labels, ['1', '2', '3'])
        self.command('check', fails=True, LEGION_PACKAGE_PARTS='["1","2","3","4"]')
        receipt = self.results / 'bazel-bep-part-2-2/part.json'
        valid = receipt.read_text()
        for change in [{'labels': labels}, {'labels': []}, {'part': '1'}, {'attempt': '1'}, {'head': 'b' * 40}]:
            with self.subTest(change=change):
                receipt.write_text(json.dumps(json.loads(valid) | change))
                self.command('check', fails=True, LEGION_PACKAGE_PARTS='["1","2","3"]')
        receipt.write_text(valid)
        self.command('check', LEGION_PACKAGE_PARTS='["1","2","3"]')
        shutil.rmtree(receipt.parent)
        self.command('check', fails=True, LEGION_PACKAGE_PARTS='["1","2","3"]')

    def test_workers_and_ci_need_the_planned_selection_and_build_service_switch(self):
        labels = shards(PER_WORKER + 2)
        parts = json.loads(self.plan(reversed(labels)))
        self.assertEqual(['1', '2'], parts)
        planned = self.command('digest', self.root / 'larger-targets.txt').strip()
        self.assertEqual(digest(labels), planned)
        one_less = labels[:-1]
        self.assertEqual(parts, json.loads(self.plan(one_less)))
        for selected in (one_less, labels[1:], [], labels + ['//packages/dispatch:extra_test']):
            with self.subTest(selected=len(selected)):
                self.selected.write_text(''.join(label + '\n' for label in selected))
                for name in parts:
                    self.assertIn('not the planned selection', self.command(
                        'take', fails=True, LEGION_SELECTION_SHA256=planned, LEGION_PACKAGE_PARTS=json.dumps(parts),
                        LEGION_PACKAGE_PART=name, BEP_DIR=str(self.root / 'bep')))
                self.assertFalse((self.root / 'bep').exists())
        self.take(one_less, parts)
        self.command('check', LEGION_PACKAGE_PARTS=json.dumps(parts))
        self.assertIn('not the planned selection',
                      self.command('check', fails=True, LEGION_SELECTION_SHA256=planned, LEGION_PACKAGE_PARTS=json.dumps(parts)))
        self.take(labels, parts)
        self.command('check', LEGION_PACKAGE_PARTS=json.dumps(parts))
        given = dict(LEGION_PACKAGE_PARTS=json.dumps(parts), LEGION_PACKAGE_PART='1', BEP_DIR=str(self.root / 'bep'))
        for value in ('false', None):
            with self.subTest(service=value):
                if value is None:
                    del self.env['LEGION_BUILD_SERVICE']
                switch = {} if value is None else {'LEGION_BUILD_SERVICE': value}
                self.assertIn('do not match', self.command('take', fails=True, **given, **switch))
                self.assertIn('do not match', self.command('check', fails=True, LEGION_PACKAGE_PARTS=json.dumps(parts), **switch))
                self.assertEqual(self.selected.read_text().splitlines(), labels)

    def test_ci_without_parts_needs_the_planned_selection(self):
        extra = '//packages/dispatch:extra_test'
        for count, service in [(0, 'true'), (1, 'true'), (PER_WORKER, 'true'), (9 * PER_WORKER + 19, 'false')]:
            with self.subTest(count=count, service=service):
                labels = shards(count)
                self.assertEqual('', self.plan(reversed(labels), LEGION_BUILD_SERVICE=service))
                planned = self.command('digest', self.root / 'larger-targets.txt').strip()
                given = dict(LEGION_SELECTION_SHA256=planned, LEGION_PACKAGE_PARTS='', LEGION_BUILD_SERVICE=service)
                self.selected.write_text(''.join(label + '\n' for label in labels))
                self.assertIn(f'planned larger tests ({count})', self.command('verify', **given))
                for selected in ([], labels[:-1], labels[1:], labels + [extra]):
                    if selected != labels:
                        self.selected.write_text(''.join(label + '\n' for label in selected))
                        self.assertIn('not the planned selection', self.command('verify', fails=True, **given))
                self.selected.write_text(''.join(label + '\n' for label in labels))
                self.assertIn('not the planned selection', self.command('verify', fails=True, **given | dict(
                    LEGION_SELECTION_SHA256='')))
        labels = shards(PER_WORKER + 2)
        self.assertEqual(['1', '2'], json.loads(self.plan(labels)))
        self.selected.write_text(''.join(label + '\n' for label in labels))
        for parts in ('', '[]'):
            with self.subTest(parts=parts):
                self.assertIn('do not match', self.command('verify', fails=True, LEGION_PACKAGE_PARTS=parts,
                                                           LEGION_SELECTION_SHA256=digest(labels)))
        self.selected.write_text('')
        self.assertIn('not the planned selection', self.command('verify', fails=True, LEGION_PACKAGE_PARTS='',
                                                                LEGION_SELECTION_SHA256=digest(labels)))

    def test_no_parts_without_the_build_service_and_only_true_or_false_switch_it(self):
        labels = shards(9 * PER_WORKER + 19)
        self.assertEqual(len(json.loads(self.plan(labels))), 10)
        self.assertEqual('', self.plan(labels, LEGION_BUILD_SERVICE='false'))
        del self.env['LEGION_BUILD_SERVICE']
        self.assertEqual('', self.plan(labels))
        for value in ('', 'True', '1', 'yes'):
            with self.subTest(value=value):
                self.assertIn('LEGION_BUILD_SERVICE', self.plan(labels, fails=True, LEGION_BUILD_SERVICE=value))

    def test_rejects_patterns_duplicates_and_other_part_lists(self):
        for labels in (['//...'], ['//pkg:all'], ['//pkg:*'], ['//p/../q:test'], ['pkg:test'], [WEB, WEB]):
            with self.subTest(labels=labels):
                self.plan(labels, fails=True)
                self.command('digest', self.root / 'larger-targets.txt', fails=True)
        labels = shards(PER_WORKER + 1)
        self.assertEqual(['1', '2'], json.loads(self.plan(labels)))
        self.selected.write_text(''.join(label + '\n' for label in labels))
        for parts, part in [('[]', '1'), ('["1"]', '1'), ('["2","1"]', '1'), ('["1","3"]', '1'),
                            ('["1","1"]', '1'), ('["a","b"]', 'a'), ('["1","2"]', '3'), ('["1","2"]', '')]:
            with self.subTest(parts=parts, part=part):
                self.command('take', fails=True, LEGION_PACKAGE_PARTS=parts, LEGION_PACKAGE_PART=part,
                             LEGION_SELECTION_SHA256=digest(labels), BEP_DIR=str(self.root / 'bep'))
                self.assertEqual(self.selected.read_text().splitlines(), labels)
        self.command(fails=True)
        self.command('plan', fails=True)
        self.command('digest', fails=True)
        self.command('verify', self.selected, fails=True)


if __name__ == '__main__':
    unittest.main()
