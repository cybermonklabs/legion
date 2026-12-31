"""Compare configured inputs of tests that failed on an earlier tested merge."""

from contextlib import contextmanager
import json
import os
from pathlib import Path
import re
import runpy
import shutil
import signal
import subprocess
import sys
import tempfile
import time

HERE = Path(__file__).resolve().parent
SHA = re.compile(r'[0-9a-f]{40}')
LABEL = re.compile(r'(?:@{1,2}[A-Za-z0-9_.+~-]*)?//[A-Za-z0-9_./+~-]*:[A-Za-z0-9_./+~=-]+')
HASH = re.compile(r'[0-9a-f]{64}~[0-9a-f]{64}')
FINE_GRAINED = '@go_module_proxy,@go_module_proxy_served,@go_module_proxy_go_licenses,@go_module_proxy_graph'
STAGER = HERE.parents[1] / 'bazel/stage-change-base.py'


def main_label(label):
    return label.lstrip('@') if label.startswith(('@//', '@@//')) else label


class Inputs:
    def __init__(self, worktree, tested_sha, pr_head):
        self.worktree = worktree
        self.tested_sha = tested_sha
        self.pr_head = pr_head
        self.deadline = time.monotonic() + 480

    def command(self, cwd, *argv, env=None):
        remaining = self.deadline - time.monotonic()
        if remaining < 1:
            raise TimeoutError('input comparison exceeded its time budget')
        with subprocess.Popen(argv, cwd=cwd, env=env, stdout=subprocess.PIPE, text=True,
                              start_new_session=True) as child:
            try:
                output, _ = child.communicate(timeout=remaining)
            except subprocess.TimeoutExpired:
                try:
                    os.killpg(child.pid, signal.SIGKILL)
                except ProcessLookupError:
                    pass
                child.wait()
                raise
        if child.returncode:
            raise subprocess.CalledProcessError(child.returncode, argv, output)
        return output.strip()

    def git(self, *argv):
        return self.command(self.worktree, 'git', *argv)

    def previous_merge(self, previous, base):
        try:
            revision = self.git('rev-parse', '--verify', f'{previous}^{{commit}}')
        except subprocess.CalledProcessError:
            try:
                self.git('cat-file', '-e', f'{base}^{{commit}}')
            except subprocess.CalledProcessError:
                self.git('-c', 'protocol.version=2', 'fetch', '--quiet', '--no-tags', '--filter=blob:none', 'origin', base)
            script = 'import runpy,sys; print(runpy.run_path(sys.argv[1])["merged"](*sys.argv[2:]))'
            revision = self.command(self.worktree, sys.executable, '-I', '-c', script,
                                    str(HERE / 'ci-merge.py'), base, self.pr_head)
        if revision != previous or self.git('show', '-s', '--format=%P', previous).split() != [base, self.pr_head]:
            raise ValueError('earlier tested merge does not match the recorded base and pull request head')
        return revision

    @contextmanager
    def checkout(self, scratch, revision):
        path = scratch / 'source'
        self.git('worktree', 'add', '--quiet', '--detach', str(path), revision)
        try:
            yield path
        finally:
            body_failed = sys.exc_info()[0] is not None
            try:
                subprocess.run(['git', 'worktree', 'remove', '--force', str(path)], cwd=self.worktree,
                               check=True, timeout=30)
            except (OSError, subprocess.SubprocessError) as error:
                if not body_failed:
                    raise
                print(f'Worktree removal after comparison failure: {error}', file=sys.stderr)

    def selection(self, *args):
        return self.command(self.worktree, sys.executable, '-I', str(HERE / 'ci-selection-inputs.py'), *args).splitlines()

    def list_labels(self, source, bazel, startup, env, patterns):
        expression = 'set(' + ' '.join(json.dumps(pattern) for pattern in sorted(patterns)) + ')'
        try:
            output = self.command(source, bazel, *startup, 'query', '--config=ci', '--package_path=%workspace%',
                                  '--output=label', '--noshow_progress', '--keep_going', expression, env=env)
        except subprocess.CalledProcessError as error:
            return {main_label(label) for label in error.stdout.splitlines()}, False
        return {main_label(label) for label in output.splitlines()}, True

    def inventory(self, source, labels, bazel, startup, env):
        packages = {}
        found, absent = set(), set()
        for label in labels:
            package = main_label(label).rpartition(':')[0]
            if package.startswith('//'):
                path = source / package[2:]
                if not path.is_relative_to(source) or '..' in path.relative_to(source).parts:
                    continue
                if not any((path / name).is_file() for name in ('BUILD.bazel', 'BUILD')):
                    absent.add(label)
                    continue
            packages.setdefault(package, set()).add(label)

        local = {f'{package}:*' for package in packages if package.startswith('//')}
        listed, complete = self.list_labels(source, bazel, startup, env, local) if local else (set(), True)
        local_names = {}
        for label in listed:
            package, _, name = label.rpartition(':')
            local_names.setdefault(package, set()).add(name)

        for package, targets in sorted(packages.items()):
            names = local_names.get(package, set())
            if not package.startswith('//') or (not complete and any(
                label.rpartition(':')[2] not in names for label in targets
            )):
                listed, package_complete = self.list_labels(source, bazel, startup, env, {f'{package}:*'})
                names = {label.rpartition(':')[2] for label in listed}
            else:
                package_complete = complete
            if '*' in names:
                listed, _ = self.list_labels(source, bazel, startup, env, targets)
                names = {label.rpartition(':')[2] for label in listed}
                package_complete = False
            for label in targets:
                if label.rpartition(':')[2] in names:
                    found.add(label)
                elif package_complete and names:
                    absent.add(label)
        return found, absent

    @contextmanager
    def bazel_session(self, source, output_base, env):
        bazel = os.environ.get('BAZEL') or 'bazel'
        startup = (f'--output_base={output_base}', '--max_idle_secs=60')
        try:
            yield bazel, startup
        finally:
            remaining = max(1, min(20, self.deadline - time.monotonic()))
            body_failed = sys.exc_info()[0] is not None
            try:
                subprocess.run([bazel, *startup, 'shutdown'], cwd=source, env=env, check=True, timeout=remaining)
            except (OSError, subprocess.SubprocessError) as error:
                if not body_failed:
                    raise
                print(f'Bazel shutdown after comparison failure: {error}', file=sys.stderr)

    def fingerprints(self, scratch, revision, base, labels, wrappers, repos, absent):
        known = {label for label in labels | wrappers if LABEL.fullmatch(label)}
        if not known:
            return {}
        snapshots, bazel_output = scratch / 'snapshots', scratch / 'output'
        for directory in (snapshots, bazel_output):
            if directory.exists():
                shutil.rmtree(directory)
        with self.checkout(scratch, revision) as source:
            stage = (
                'import pathlib, runpy, sys; '
                'runpy.run_path(sys.argv[1])["stage"](pathlib.Path.cwd(), sys.argv[2], '
                'pathlib.Path(sys.argv[3]), True, None)'
            )
            self.command(source, sys.executable, '-I', '-c', stage, str(STAGER), base, str(snapshots))
            env = dict(os.environ, LEGION_BASE_SHA=base, LEGION_BASE_SNAPSHOTS=str(snapshots),
                       LEGION_BASE_KIND='pull-request', REGISTRY_MODE='head',
                       REGISTRY_BASE_SHA=base, REGISTRY_HEAD_SHA=revision, TESTED_SHA=revision)
            env.pop('CI_COMPARISON_KIND', None)
            env.pop('GITHUB_TOKEN', None)
            with self.bazel_session(source, bazel_output, env) as (bazel, startup):
                known, missing = self.inventory(source, known, bazel, startup, env)
                absent.update(missing)
                if not known & labels:
                    return {}
                output = scratch / 'hashes.json'
                output.unlink(missing_ok=True)
                expression = scratch / 'roots.query'
                expression.write_text('set(' + ' '.join(json.dumps(label) for label in sorted(known)) + ')\n',
                                      encoding='utf-8')
                self.command(source, 'bazel-diff', 'generate-hashes', '--workspacePath', str(source),
                             '--bazelPath', bazel, '--bazelStartupOptions=' + ' '.join(startup),
                             f'--fineGrainedHashExternalRepos={repos}', '--useCquery',
                             f'--cqueryRootExpressionFile={expression}', '--bazelCommandOptions=--config=ci',
                             '--cqueryCommandOptions=--config=ci --config=test-env --config=ci-test-env '
                             '--package_path=%workspace% --symlink_prefix=/',
                             str(output), env=env)
                document = json.loads(output.read_bytes())
            hashes = document.get('hashes') if isinstance(document, dict) else None
            if not isinstance(hashes, dict) or not hashes:
                raise ValueError('Bazel Diff did not produce target fingerprints')
            hashes = {main_label(label): value for label, value in hashes.items()}
            values = {label: value for label in known
                      if isinstance(value := hashes.get(main_label(label)), str)
                      and HASH.fullmatch(value)}
            return values

    def fine_grained_repos(self, scratch, previous_head):
        declarations = runpy.run_path(str(STAGER))['declarations']
        manifests = [self.git('show', f'{revision}:MODULE.bazel') for revision in (previous_head, self.tested_sha)]
        repos = set(FINE_GRAINED.split(',')) | {'@registry_head_bazel', '@registry_inputs'}
        if all('name = "legion_release_modules"' in manifest for manifest in manifests):
            repos.add('@legion_release_modules')
        # These repository rules read the staged base and the tested tree. Hash their files
        # instead of only the rule declarations, which can be identical across revisions.
        path = scratch / 'MODULE.bazel'
        for manifest in manifests:
            path.write_text(manifest, encoding='utf-8')
            repos.update(f'@{name}' for name in declarations(path))
        return ','.join(sorted(repos))

    def changed(self, previous_head, previous_base, labels):
        if not all(SHA.fullmatch(value) for value in (self.tested_sha, self.pr_head, previous_head, previous_base)):
            raise ValueError('tested merge, base and pull request head must be commit IDs')
        current_base, current_pr = self.git('show', '-s', '--format=%P', self.tested_sha).split()
        if current_pr != self.pr_head or self.git('rev-parse', 'HEAD') != self.tested_sha:
            raise ValueError('current worktree does not hold the tested merge')
        self.previous_merge(previous_head, previous_base)
        same_tool = (self.git('show', f'{previous_head}:.bazelversion') ==
                     self.git('show', f'{self.tested_sha}:.bazelversion'))
        if not same_tool:
            raise ValueError('the two tested merges use different Bazel versions')
        shared = self.selection('shared', previous_head, self.tested_sha)
        old_wrappers = set(self.selection('run-under', previous_head))
        new_wrappers = set(self.selection('run-under', self.tested_sha))
        wrappers = old_wrappers | new_wrappers
        with tempfile.TemporaryDirectory(prefix='earlier-attempt-inputs-') as directory:
            scratch = Path(directory)
            repos = self.fine_grained_repos(scratch, previous_head)
            absent = set()
            try:
                current = self.fingerprints(scratch, self.tested_sha, current_base, labels, wrappers, repos, absent)
                remaining = labels & current.keys()
                if not remaining:
                    return dict.fromkeys(labels & absent, 'gone')
                prior = self.fingerprints(scratch, previous_head, previous_base, remaining, wrappers, repos, set())
            except (OSError, ValueError, subprocess.SubprocessError) as error:
                if not labels & absent:
                    raise
                print(f'Could not compare the remaining inputs: {error}', file=sys.stderr)
                return dict.fromkeys(labels & absent, 'gone')
        common_unchanged = not shared and old_wrappers == new_wrappers and all(
            label in prior and label in current and prior[label] == current[label] for label in wrappers
        )
        results = dict.fromkeys(labels & absent, 'gone')
        results.update({label: prior[label] != current[label] for label in labels
                        if label in prior and label in current and (common_unchanged or prior[label] != current[label])})
        return results
