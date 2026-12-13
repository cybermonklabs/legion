#!/usr/bin/env bash
# Downloads are fixture executables; the installer must verify them without running them.
set -euo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
PYTHONDONTWRITEBYTECODE=1 python3 - "$script_dir" "$@" <<'PY'
import hashlib
import http.server
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import threading
import unittest
import yaml

REPO = Path(sys.argv[1]).parent.parent
BOOTSTRAP = REPO / '.github/actions/setup-bazel/bootstrap.sh'
ACTION = yaml.safe_load((REPO / '.github/actions/setup-bazel/action.yml').read_text())['runs']['steps'][0]['run']


class Bootstrap(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.temp = tempfile.TemporaryDirectory(prefix='setup-bazel-test.')
        cls.addClassCleanup(cls.temp.cleanup)
        cls.root = Path(cls.temp.name)
        cls.payloads = {name: ('#!/bin/sh\necho ' + name + ' >> "$BOOTSTRAP_EXECUTIONS"\n').encode()
                        for suffix in ('', '-aarch64')
                        for name in ('bazelisk' + suffix, 'bazel' + suffix, 'bazel-diff' + suffix)}
        cls.digests = {name: hashlib.sha256(body).hexdigest() for name, body in cls.payloads.items()}
        cls.requests = []
        cls.mode, cls.row = 'ok', 'bazelisk'
        owner = cls
        class Origin(http.server.BaseHTTPRequestHandler):
            def do_GET(self):
                owner.requests.append(self.path)
                if self.path.startswith('/ghcr/token?'):
                    body = b'{"token":"fixture-token"}'
                else:
                    primary = self.path.startswith('/github/')
                    row = self.path.rsplit('/', 1)[-1] if primary else next(
                        (name for name, digest in owner.digests.items() if self.path.endswith(':' + digest)), None)
                    if row not in owner.payloads or owner.mode == 'all-fail' or row == owner.row and (
                            owner.mode == 'both-fail' or primary and owner.mode in ('primary-fail', 'mirror-corrupt')):
                        self.send_error(404)
                        return
                    body = owner.payloads[row]
                    if row == owner.row and (primary and owner.mode == 'primary-corrupt' or
                                             not primary and owner.mode == 'mirror-corrupt'):
                        body += b'changed bytes\n'
                self.send_response(200)
                self.send_header('Content-Length', str(len(body)))
                self.end_headers()
                self.wfile.write(body)
            def log_message(self, *args):
                pass
        cls.server = http.server.HTTPServer(('127.0.0.1', 0), Origin)
        threading.Thread(target=cls.server.serve_forever, daemon=True).start()
        cls.addClassCleanup(cls.server.server_close)
        cls.addClassCleanup(cls.server.shutdown)
        cls.base = 'http://127.0.0.1:' + str(cls.server.server_address[1])
        cls.checkout = cls.root / 'checkout'
        (cls.checkout / '.github/scripts').mkdir(parents=True)
        shutil.copy2(REPO / '.github/scripts/ci-tools.sh', cls.checkout / '.github/scripts/ci-tools.sh')
        (cls.checkout / '.bazelversion').write_text('9.9.9\n')
        rows = []
        for suffix in ('', '-aarch64'):
            for name, version in (('bazelisk', '1.0.0'), ('bazel', '9.9.9'), ('bazel-diff', '2.0.0')):
                row = name + suffix
                rows.append(dict(name=row, version=version, digest=cls.digests[row], digest_of='fixture executable',
                    primary_source='github-release', primary=f'https://github.com/example/{row}/releases/download/v{version}/{row}',
                    primary_digest='', primary_digest_of='', primary_member='', second_source='ghcr-mirror', max_time=2))
        cls.manifest = yaml.safe_dump(dict(registry='ghcr.io/example/fixture/ci', tools=rows))
        (cls.checkout / '.github/ci-tools.yaml').write_text(cls.manifest)
        cls.bin = cls.root / 'bin'
        cls.bin.mkdir()
        for name, text in {
            'curl': '#!/bin/sh\nexec ' + shutil.which('curl') + ' "$@" --retry 0\n',
            'uname': '#!/bin/sh\ncase "$1" in -s) echo "${FIXTURE_KERNEL:-Linux}";; -m) echo "$FIXTURE_MACHINE";; *) exit 1;; esac\n',
            'go': '#!/bin/sh\nprintf "%s\\n" "$*" >> "$GO_READS"\ncase "$*" in "env GOCACHE") echo /fixture/go-build;; "env GOMODCACHE") echo /fixture/go-mod;; "env GOROOT") echo /fixture/go-root;; *) exit 1;; esac\n',
        }.items():
            path = cls.bin / name
            path.write_text(text)
            path.chmod(0o755)

    def setUp(self):
        type(self).mode, type(self).row = 'ok', 'bazelisk'
        self.requests.clear()
        self.dest = self.root / self.id().split('.')[-1]
        self.dest.mkdir()
        self.home = self.dest / 'home'
        self.home.mkdir()
        (self.home / '.bazelrc').write_text('caller rc\n')
        self.env = dict(PATH=str(self.bin) + os.pathsep + os.environ['PATH'], HOME=str(self.home), TMPDIR=str(self.dest),
            FIXTURE_MACHINE='x86_64', BOOTSTRAP_EXECUTIONS=str(self.dest / 'executed'), GO_READS=str(self.dest / 'go-reads'),
            CI_TOOLS_GITHUB_BASE=self.base + '/github', CI_TOOLS_GHCR_BASE=self.base + '/ghcr')

    def install(self, machine='x86_64', diff='true', reuse='true', **extra):
        body = '''source "$1" || exit 1
setup_bazel_install "$2" "$3" "$4" "$5" "$6" || exit $?
printf 'PATH=%s\nBAZELISK_HOME=%s\nBAZELISK_VERIFY_SHA256=%s\n' "$PATH" "$BAZELISK_HOME" "$BAZELISK_VERIFY_SHA256"
'''
        self.result = subprocess.run(['bash', '-c', body, '_', str(BOOTSTRAP), str(self.checkout),
            str(self.dest / 'private bin'), str(self.dest / 'bazelisk'), diff, reuse], cwd=self.dest,
            env={**self.env, 'FIXTURE_MACHINE': machine, **extra}, capture_output=True, text=True, timeout=20)
        return self.result.returncode

    def files_match(self, suffix='', diff=True):
        digest = self.digests['bazel' + suffix]
        paths = [(self.dest / 'private bin/bazel', 'bazelisk' + suffix),
                 (self.dest / f'bazelisk/downloads/sha256/{digest}/bin/bazel', 'bazel' + suffix)]
        if diff:
            paths.append((self.dest / 'private bin/bazel-diff', 'bazel-diff' + suffix))
        for path, row in paths:
            self.assertEqual(path.read_bytes(), self.payloads[row])
            self.assertTrue(os.access(path, os.X_OK))
        metadata = self.dest / f'bazelisk/downloads/metadata/bazelbuild/bazel-9.9.9-linux-{"arm64" if suffix else "x86_64"}'
        self.assertEqual(metadata.read_text(), digest)
        self.assertEqual(metadata.stat().st_mode & 0o777, 0o644)
        self.assertFalse((self.dest / 'executed').exists())
        self.assertEqual((self.home / '.bazelrc').read_text(), 'caller rc\n')

    def test_source_has_no_side_effects(self):
        done = subprocess.run(['bash', '-c', 'options=$-; path=$PATH; source "$1"; [ "$options" = "$-" ] && [ "$path" = "$PATH" ] && [ -z "${BAZELISK_HOME+x}${BAZELISK_VERIFY_SHA256+x}" ] && declare -F setup_bazel_install >/dev/null && ! declare -F ci_tools_fetch >/dev/null', '_', str(BOOTSTRAP)], env=self.env)
        self.assertEqual(done.returncode, 0)
        self.assertFalse(self.requests)

    def test_fresh_warm_corruption_and_action_refetch(self):
        self.assertEqual(self.install(), 0, self.result.stderr)
        self.files_match()
        type(self).mode = 'all-fail'
        self.requests.clear()
        (self.dest / 'private bin/bazel').chmod(0o644)
        self.assertEqual(self.install(), 0, self.result.stderr)
        self.files_match()
        self.assertFalse(self.requests)
        for path in (self.dest / 'private bin/bazel', self.dest / 'private bin/bazel-diff',
                     self.dest / f'bazelisk/downloads/sha256/{self.digests["bazel"]}/bin/bazel'):
            original = path.read_bytes()
            path.write_text('corrupt\n')
            self.assertEqual(self.install(), 1)
            self.assertEqual(path.read_text(), 'corrupt\n')
            self.assertFalse(self.requests)
            path.write_bytes(original)
        type(self).mode = 'ok'
        self.assertEqual(self.install(reuse='false'), 0, self.result.stderr)
        self.files_match()
        self.assertEqual(len([p for p in self.requests if p.startswith('/github/')]), 3)

    def test_machine_optional_diff_pin_and_platform(self):
        for machine, suffix in (('aarch64', '-aarch64'), ('arm64', '-aarch64'), ('x86_64', '')):
            self.assertEqual(self.install(machine=machine, reuse='false'), 0, self.result.stderr)
            self.files_match(suffix)
        (self.dest / 'private bin/bazel-diff').unlink()
        self.requests.clear()
        self.assertEqual(self.install(diff='false'), 0, self.result.stderr)
        self.files_match(diff=False)
        self.assertFalse((self.dest / 'private bin/bazel-diff').exists())
        self.assertFalse(self.requests)
        for machine, kernel in (('ppc64le', 'Linux'), ('arm64', 'Darwin')):
            self.assertEqual(self.install(machine=machine, FIXTURE_KERNEL=kernel), 1)
            self.assertFalse(self.requests)
        (self.checkout / '.bazelversion').write_text('0.0.0\n')
        try:
            self.assertEqual(self.install(), 1)
            self.assertFalse(self.requests)
        finally:
            (self.checkout / '.bazelversion').write_text('9.9.9\n')
        manifest = self.dest / 'override.yaml'
        manifest.write_text(self.manifest)
        (self.checkout / '.github/ci-tools.yaml').write_text('tools: []\n')
        try:
            self.assertEqual(self.install(CI_TOOLS_MANIFEST=str(manifest)), 0, self.result.stderr)
        finally:
            (self.checkout / '.github/ci-tools.yaml').write_text(self.manifest)

    def test_both_origins_and_digest_refusals(self):
        for mode, status in (('primary-fail', 0), ('both-fail', 1), ('primary-corrupt', 1), ('mirror-corrupt', 1)):
            for row in ('bazelisk', 'bazel', 'bazel-diff'):
                for path in (self.dest / 'private bin', self.dest / 'bazelisk'):
                    if path.exists():
                        shutil.rmtree(path)
                type(self).mode, type(self).row = mode, row
                self.requests.clear()
                self.assertEqual(self.install(), status, self.result.stderr)
                if status == 0:
                    self.files_match()
                else:
                    failed = self.dest / ('bazelisk/downloads/sha256/' + self.digests['bazel'] + '/bin/bazel'
                        if row == 'bazel' else 'private bin/bazel' if row == 'bazelisk' else 'private bin/bazel-diff')
                    self.assertFalse(failed.exists())
                if mode == 'primary-corrupt':
                    self.assertFalse(any(path.startswith('/ghcr/') for path in self.requests))
                self.assertFalse((self.dest / 'executed').exists())

    def action(self, diff='true', go='true'):
        runner = self.dest / 'runner'
        runner.mkdir(exist_ok=True)
        self.result = subprocess.run(['bash', '-c', ACTION], cwd=self.checkout, env={**self.env,
            'GITHUB_ACTION_PATH': str(REPO / '.github/actions/setup-bazel'), 'GITHUB_WORKSPACE': str(self.checkout),
            'RUNNER_TEMP': str(runner), 'GITHUB_ENV': str(self.dest / 'github-env'), 'GITHUB_PATH': str(self.dest / 'github-path'),
            'WITH_BAZEL_DIFF': diff, 'EXPORT_GO_ENV': go}, capture_output=True, text=True, timeout=20)
        return self.result.returncode

    def test_actual_action_exports_and_refetches(self):
        self.assertEqual(self.action(), 0, self.result.stderr)
        self.assertEqual((self.dest / 'github-env').read_text(),
            f'BAZELISK_HOME={self.dest}/runner/bazelisk\nBAZELISK_VERIFY_SHA256={self.digests["bazel"]}\nGOCACHE=/fixture/go-build\nGOMODCACHE=/fixture/go-mod\nGOROOT=/fixture/go-root\n')
        self.assertEqual((self.dest / 'github-path').read_text(), str(self.dest / 'runner/bazel-bin') + '\n')
        self.requests.clear()
        type(self).mode, type(self).row = 'primary-fail', 'bazel'
        self.assertEqual(self.action(), 0, self.result.stderr)
        self.assertEqual(len([p for p in self.requests if p.startswith('/github/')]), 3)
        self.assertTrue(any(p.startswith('/ghcr/') for p in self.requests))
        self.assertFalse((self.dest / 'executed').exists())

    def test_actual_action_failed_and_omitted_optional_setup(self):
        type(self).mode, type(self).row = 'both-fail', 'bazel-diff'
        self.assertEqual(self.action(), 1)
        self.assertIn('GOROOT=/fixture/go-root', (self.dest / 'github-env').read_text())
        self.assertFalse((self.dest / 'github-path').exists())
        self.assertEqual((self.home / '.bazelrc').read_text(), 'caller rc\n')
        type(self).mode = 'ok'
        self.requests.clear()
        self.assertEqual(self.action(diff='false', go='false'), 0, self.result.stderr)
        self.assertFalse((self.dest / 'runner/bazel-bin/bazel-diff').exists())
        self.assertEqual((self.home / '.bazelrc').read_text(), 'common --repository_cache=/tmp/legion-bazel/repository-cache\n')


    def test_split_installers_require_the_first_install(self):
        body = '''source "$1" || exit 1
status=0
setup_bazel_install_diff "$3" false || status=$?
[ "$status" -eq 2 ] || exit 1
setup_bazel_install_bazel "$2" "$3" "$4" false || exit 1
status=0
setup_bazel_install_diff || status=$?
[ "$status" -eq 2 ] || exit 1
setup_bazel_install_diff "$3" false || exit 1
'''
        done = subprocess.run(['bash', '-c', body, '_', str(BOOTSTRAP), str(self.checkout),
            str(self.dest / 'private bin'), str(self.dest / 'bazelisk')], cwd=self.dest, env=self.env,
            capture_output=True, text=True, timeout=20)
        self.assertEqual(done.returncode, 0, done.stderr)
        self.files_match()

    def test_metadata_publication_keeps_open_readers_and_cleans_only_its_stage(self):
        self.assertEqual(self.install(), 0, self.result.stderr)
        metadata = self.dest / 'bazelisk/downloads/metadata/bazelbuild/bazel-9.9.9-linux-x86_64'
        unrelated = metadata.with_suffix('.unrelated')
        unrelated.write_text('unrelated')
        real = shutil.which('mv')
        wrapper = self.dest / 'mv'
        wrapper.write_text('''#!/usr/bin/env python3
import json,os,subprocess,sys
from pathlib import Path
stage,target=map(Path,sys.argv[-2:])
with target.open() as held:
    before=held.read()
    status=73 if os.environ['REFUSE']=='true' else subprocess.run([REAL,*sys.argv[1:]]).returncode
    held.seek(0)
    Path(os.environ['OBSERVATION']).write_text(json.dumps(dict(before=before,held=held.read(),
        visible=target.read_text(),stage=str(stage))))
sys.exit(status)
'''.replace('REAL', repr(real)))
        wrapper.chmod(0o755)
        for refuse in ('false', 'true'):
            metadata.write_text('previous digest')
            self.assertEqual(self.install(PATH=str(self.dest) + os.pathsep + self.env['PATH'],
                REFUSE=refuse, OBSERVATION=str(self.dest / 'observation')), 1 if refuse == 'true' else 0)
            observed = json.loads((self.dest / 'observation').read_text())
            self.assertEqual(observed['before'], 'previous digest')
            self.assertEqual(observed['held'], 'previous digest')
            self.assertEqual(observed['visible'], 'previous digest' if refuse == 'true' else self.digests['bazel'])
            self.assertFalse(Path(observed['stage']).exists())
            self.assertEqual(unrelated.read_text(), 'unrelated')

    def test_actual_action_refuses_failed_go_setup(self):
        go = self.bin / 'go'
        original = go.read_text()
        go.write_text('#!/bin/sh\nexit 1\n')
        try:
            self.assertEqual(self.action(), 1)
            self.assertFalse((self.dest / 'github-path').exists())
            self.assertNotIn('GOROOT=', (self.dest / 'github-env').read_text())
        finally:
            go.write_text(original)


unittest.main(argv=[sys.argv[0], *sys.argv[2:]], verbosity=2)
PY
