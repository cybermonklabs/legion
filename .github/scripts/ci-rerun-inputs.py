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
            subprocess.run(['git', 'worktree', 'remove', '--force', str(path)], cwd=self.worktree,
                           check=True, timeout=30)

    def selection(self, *args):
        return self.command(self.worktree, sys.executable, '-I', str(HERE / 'ci-selection-inputs.py'), *args).splitlines()

    def fingerprints(self, scratch, revision, base, labels, repos):
        known = {label for label in labels if LABEL.fullmatch(label)}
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
            output = scratch / 'hashes.json'
            output.unlink(missing_ok=True)
            expression = scratch / 'roots.query'
            expression.write_text('set(' + ' '.join(sorted(known)) + ')\n', encoding='utf-8')
            self.command(source, 'bazel-diff', 'generate-hashes', '--workspacePath', str(source),
                         '--bazelPath', os.environ.get('BAZEL') or 'bazel',
                         f'--bazelStartupOptions=--batch --output_base={bazel_output}',
                         f'--fineGrainedHashExternalRepos={repos}', '--useCquery',
                         f'--cqueryRootExpressionFile={expression}', '--bazelCommandOptions=--config=ci',
                         '--cqueryCommandOptions=--config=ci --config=test-env --config=ci-test-env --symlink_prefix=/',
                         str(output), env=env)
            document = json.loads(output.read_bytes())
            hashes = document.get('hashes') if isinstance(document, dict) else None
            if not isinstance(hashes, dict) or not hashes:
                raise ValueError('Bazel Diff did not produce target fingerprints')
            return {label: value for label in known
                    if isinstance(value := hashes.get(label) or hashes.get(f'@{label}') or hashes.get(f'@@{label}'), str)
                    and HASH.fullmatch(value)}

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
        required = labels | wrappers
        with tempfile.TemporaryDirectory(prefix='earlier-attempt-inputs-') as directory:
            scratch = Path(directory)
            repos = self.fine_grained_repos(scratch, previous_head)
            # Use the same paths and hashing options on both sides. A generated path can
            # otherwise change a fingerprint even where the test reads the same input bytes.
            current = self.fingerprints(scratch, self.tested_sha, current_base, required, repos)
            prior = self.fingerprints(scratch, previous_head, previous_base, required, repos)
        common_unchanged = not shared and old_wrappers == new_wrappers and all(
            label in prior and label in current and prior[label] == current[label] for label in wrappers
        )
        return {label: prior[label] != current[label] for label in labels
                if label in prior and label in current and (common_unchanged or prior[label] != current[label])}
