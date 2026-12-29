import json
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

import yaml

SCRIPT = Path(__file__).absolute().with_name('ci-required.py')
WORKFLOWS = SCRIPT.parents[1] / 'workflows'


class RequiredTest(unittest.TestCase):
    def setUp(self):
        work = tempfile.TemporaryDirectory()
        self.addCleanup(work.cleanup)
        self.root = Path(work.name)
        self.env = dict(os.environ, GIT_CONFIG_NOSYSTEM='1', GIT_CONFIG_GLOBAL=os.devnull,
                        BAZEL=str(self.root / 'bazel'))
        self.git('init', '-q')
        self.git('config', 'user.email', 'test@example.com')
        self.git('config', 'user.name', 'test')
        self.write('bazel', '#!/bin/sh\nset -eu\nprintf "%s\\n" "$@" > query\ncat results\nexit "${STATUS:-0}"\n')
        (self.root / 'bazel').chmod(0o755)
        for path in ('BUILD.bazel', 'scripts/BUILD', 'pkg/BUILD.bazel', 'pkg/nested/BUILD',
                     'packages/daemon/sub/BUILD.bazel', 'packages/envoy/sub/BUILD.bazel',
                     'packages/envoy/infra/sub/BUILD.bazel', 'pkg/old', 'pkg/nested/removed'):
            self.write(path)
        self.base = self.commit()

    def write(self, path, data=''):
        file = self.root / path
        file.parent.mkdir(parents=True, exist_ok=True)
        file.write_text(data)

    def git(self, *args):
        return subprocess.check_output(['git', *args], env=self.env, cwd=self.root, text=True).strip()

    def commit(self):
        self.git('add', '-A')
        self.git('commit', '-qm', 'fixture')
        return self.git('rev-parse', 'HEAD')

    def results(self, rows, tags=None):
        entries = []
        for line in rows.splitlines():
            kind, _, label = line.rpartition(' ')
            if kind == 'source file':
                entry = {'type': 'SOURCE_FILE', 'sourceFile': {'name': label}}
            else:
                attrs = [{'name': 'tags', 'stringListValue': (tags or {}).get(label, [])}]
                entry = {'type': 'RULE', 'rule': {'name': label, 'ruleClass': kind.removesuffix(' rule'), 'attribute': attrs}}
            entries.append(json.dumps(entry))
        self.write('results', '\n'.join(entries))

    def select(self, head, rows='', *, fails=False, tags=None, mode=()):
        self.results(rows, tags)
        result = subprocess.run([sys.executable, '-I', SCRIPT, self.base, head, *mode], env=self.env,
                                cwd=self.root, capture_output=True, text=True)
        if fails:
            self.assertNotEqual(0, result.returncode, result)
            self.assertEqual('', result.stdout)
        else:
            self.assertEqual(0, result.returncode, result.stderr)
        return result

    def test_rename_deletion_and_root(self):
        (self.root / 'pkg/old').rename(self.root / 'scripts/new\n-file')
        (self.root / 'pkg/nested/removed').unlink()
        self.write('.github/scripts/ci-required.py', 'raise SystemExit(99)')
        result = self.select(self.commit(), '''source file //:BUILD.bazel
source file //pkg:BUILD.bazel
source file //pkg/nested:BUILD
source file //scripts:BUILD
sh_test rule //scripts:sub_architect_test
sh_test rule //scripts:sub_architect_test_extra
sh_test rule //pkg/nested:unit_shard_2
sh_test rule //:root_test
sh_test rule //pkg/nested:unit
''')
        self.assertEqual(['//:root_test', '//pkg/nested:unit', '//pkg/nested:unit_shard_2',
                          '//scripts:sub_architect_test_extra'], result.stdout.splitlines())
        self.assertIn('fails on main): //scripts:sub_architect_test\n', result.stderr)
        self.assertNotIn('bun_test_e2e_guide_links', result.stderr)
        query = (self.root / 'query').read_text()
        self.assertIn('set(//:* //pkg:* //pkg/nested:* //scripts:*)', query)
        self.assertIn('attr(size, "^small$"', query)
        self.assertIn('--package_path=%workspace%', query)
        self.assertNotIn('//...', query)
        self.assertNotIn(':all', query)

    def test_module_uses_its_own_vets_once_even_without_tests(self):
        self.write('packages/envoy/infra/sub/new')
        self.write('packages/envoy/infra/sub/other')
        result = self.select(self.commit(), 'source file //packages/envoy/infra/sub:BUILD.bazel\n')
        self.assertEqual(['//packages/envoy/infra:go_vet_darwin', '//packages/envoy/infra:go_vet_live'],
                         result.stdout.splitlines())

    def test_modules_together(self):
        self.write('packages/daemon/sub/new')
        self.write('packages/envoy/sub/new')
        result = self.select(self.commit(), '''source file //packages/daemon/sub:BUILD.bazel
source file //packages/envoy/sub:BUILD.bazel
service_test rule //packages/envoy/sub:smoke
''')
        self.assertEqual(['//packages/daemon:go_vet_darwin', '//packages/daemon:go_vet_e2e',
                          '//packages/envoy/sub:smoke', '//packages/envoy:code_rules_vet',
                          '//packages/envoy:go_vet_darwin', '//packages/envoy:go_vet_linux'],
                         result.stdout.splitlines())

    def test_empty_diff_runs_no_query(self):
        self.assertEqual('', self.select(self.base).stdout)
        self.assertFalse((self.root / 'query').exists())

    def test_larger_tests_have_no_vets_or_omissions(self):
        self.write('packages/envoy/internal/dispatch/api/BUILD.bazel')
        result = self.select(self.commit(), '''source file //:BUILD.bazel
source file //packages/envoy/internal/dispatch/api:BUILD.bazel
go_test rule //packages/envoy/internal/dispatch/api:api_test_shard_44
go_test rule //packages/envoy/internal/dispatch/api:api_alone_test
''', mode=('larger',))
        self.assertEqual(['//packages/envoy/internal/dispatch/api:api_alone_test',
                          '//packages/envoy/internal/dispatch/api:api_test_shard_44'], result.stdout.splitlines())
        self.assertNotIn('Omitted', result.stderr)
        self.assertIn('attr(size, "^(medium|large|enormous)$"', (self.root / 'query').read_text())
        self.select(self.git('rev-parse', 'HEAD'), mode=('unknown',), fails=True)

    def test_changed_boundary_keeps_a_surviving_old_package(self):
        self.write('pkg/promoted/old')
        self.base = self.commit()
        self.write('pkg/promoted/BUILD.bazel')
        result = self.select(self.commit(), '''source file //pkg:BUILD.bazel
source file //pkg/promoted:BUILD.bazel
sh_test rule //pkg:parent
sh_test rule //pkg/promoted:child
''')
        self.assertEqual(['//pkg/promoted:child', '//pkg:parent'], result.stdout.splitlines())

    def test_only_the_exact_manual_tag_excludes_a_test(self):
        self.write('pkg/new')
        result = self.select(self.commit(), '''source file //pkg:BUILD.bazel
sh_test rule //pkg:manual
sh_test rule //pkg:similar
''', tags={'//pkg:manual': ['cpu:2', 'manual'], '//pkg:similar': ['[manual]']})
        self.assertEqual(['//pkg:similar'], result.stdout.splitlines())

    def test_incomplete_or_unexpected_query_cannot_pass(self):
        self.write('pkg/new')
        head = self.commit()
        build = 'source file //pkg:BUILD.bazel\n'
        for rows in ('', 'sh_test rule //pkg:one\n', build + 'sh_test rule //bad:two\n',
                     build + 'sh_test rule //pkg:*\n', build + 'other rule //pkg:wrong\n'):
            self.select(head, rows, fails=True)
        self.env['STATUS'] = '7'
        self.select(head, build + 'sh_test rule //pkg:one\n', fails=True)
        self.select(self.base, fails=True)

    def test_untrusted_package_name_or_build_file_never_reaches_query(self):
        self.write('pkg/bad) union set(//other/BUILD')
        self.select(self.commit(), fails=True)
        self.assertFalse((self.root / 'query').exists())
        (self.root / 'pkg/bad) union set(//other/BUILD').unlink()
        (self.root / 'pkg/BUILD.bazel').unlink()
        (self.root / 'pkg/BUILD.bazel').symlink_to('../BUILD.bazel')
        self.select(self.commit(), fails=True)
        self.assertFalse((self.root / 'query').exists())

    def test_full_pr_runs_separately_and_staging_has_only_ci(self):
        required = yaml.safe_load((WORKFLOWS / 'ci.yaml').read_text())
        full = yaml.safe_load((WORKFLOWS / 'ci-full.yaml').read_text())
        self.assertEqual(['ci'], list(required['jobs']))
        self.assertEqual({'pull_request': required[True]['pull_request']}, full[True])
        for job_id, mode in [('full', 'affected'), ('larger', 'larger')]:
            self.assertEqual('./.github/workflows/ci.yaml', full['jobs'][job_id]['uses'])
            self.assertEqual({'selection': mode}, full['jobs'][job_id]['with'])
        self.assertIn("format('{0}-', inputs.selection)", required['concurrency']['group'])
        job = required['jobs']['ci']
        self.assertEqual("${{ inputs.selection == 'larger' && '-larger' || '' }}", job['env']['LEGION_REPORT_SUFFIX'])
        self.assertEqual('bazel-bep${{ env.LEGION_REPORT_SUFFIX }}', job['steps'][-1]['with']['name'])
        for name in ('Build and test', 'Record failed targets and how Bazel ended'):
            step, = [step for step in job['steps'] if step.get('name') == name]
            self.assertIn('$GITHUB_JOB${LEGION_REPORT_SUFFIX:-}', step['run'])
        self.assertIn("github.event_name == 'pull_request' && inputs.selection != 'affected' && (inputs.selection || 'required')",
                      job['env']['LEGION_PACKAGE_TESTS'])
        inventory, = [step for step in job['steps'] if step.get('name', '').startswith('Check test inventory')]
        self.assertNotIn('if', inventory)
        for mode in ('required', 'larger'):
            result = subprocess.run(['bash', '-c', inventory['run']], cwd=self.root, text=True, capture_output=True,
                                    env=dict(self.env, LEGION_PACKAGE_TESTS=mode))
            self.assertEqual(0, result.returncode, result.stderr)
            self.assertIn('Full selection checks the test inventory.', result.stdout)

    def test_workflow_uses_only_the_base_selector_and_marks_only_success(self):
        steps = yaml.safe_load((WORKFLOWS / 'ci.yaml').read_text())['jobs']['ci']['steps']
        select, = [step for step in steps if step.get('name') == 'Select affected targets with bazel-diff']
        self.write('.github/scripts/ci-required.py', 'print("//:candidate")')
        head = self.commit()
        self.results('source file //:BUILD.bazel\nsh_test rule //:trusted\n')
        runner = self.root / 'runner'
        runner.mkdir()
        for status, mode in [('7', 'required'), ('0', 'required'), ('0', 'larger')]:
            environment = runner / 'env'
            environment.write_text('')
            result = subprocess.run(['bash', '-c', select['run']], cwd=self.root, text=True, capture_output=True,
                                    env=dict(self.env, LEGION_PACKAGE_TESTS=mode, GITHUB_WORKSPACE=str(SCRIPT.parents[2]),
                                             RUNNER_TEMP=str(runner), GITHUB_ENV=str(environment),
                                             STATUS=status, LEGION_BASE_SHA=self.base, TESTED_SHA=head))
            if status == '7':
                self.assertNotEqual(0, result.returncode)
                self.assertEqual('', environment.read_text())
            else:
                self.assertEqual(0, result.returncode, result.stderr)
                self.assertEqual(f'LEGION_SELECTION_COMPLETE={head}\n', environment.read_text())
                self.assertEqual('//:trusted\n', (runner / 'affected-targets.txt').read_text())
                self.assertIn('^small$' if mode == 'required' else '^(medium|large|enormous)$',
                              (self.root / 'query').read_text())
