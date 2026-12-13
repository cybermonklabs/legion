import contextlib
import hashlib
import io
import json
import os
from pathlib import Path
import subprocess
import signal
import sys
import tempfile
import unittest
from types import SimpleNamespace

import stall_diagnostic as diagnostic


class DiagnosticTests(unittest.TestCase):
    def test_commands_exclude_version_probes_and_hide_private_values(self):
        parser = diagnostic.GoOutput()
        lines = [
            b'WORK=/private/build\n',
            b'/sdk/pkg/tool/linux_arm64/compile -V=full\n',
            b'/sdk/pkg/tool/linux_arm64/compile -o /private/object -p private/module /private/source.go\n',
            b'/sdk/pkg/tool/linux_arm64/cgo -objdir /private/obj -- -I/private/module/parser/include source.go\n',
            b'/sdk/pkg/tool/linux_arm64/asm -gensymabis -o /private/symabis private.s\n',
            b'/sdk/pkg/tool/linux_arm64/asm -o /private/object private.s\n',
            b'/sdk/pkg/tool/linux_arm64/link -o /private/program main.a\n',
            b'TERM=dumb gcc -I /private/module/parser/include -c /private/source.c -o /private/object\n',
            b'gcc --version\n',
            b'gcc -o /private/program /private/object.o\n',
        ]
        for line in lines:
            self.assertIsNone(parser.consume(line))
        summary = parser.summary(0)
        self.assertEqual(summary['counts'], {'compile': 1, 'cgo': 1, 'asm': 1, 'link': 1, 'c_compile': 1, 'c_link': 1})
        self.assertEqual(summary['version_probes'], 2)
        self.assertEqual(summary['asm_symabis'], 1)
        self.assertEqual(len(summary['include_root_hashes']), 1)
        self.assertNotIn('private', json.dumps(summary))
        self.assertNotIn('source.go', json.dumps(summary))

    def test_ordinary_errors_survive_and_unknown_commands_are_not_zero(self):
        parser = diagnostic.GoOutput()
        error = b'main.go:3:1: undefined: missing\n'
        self.assertEqual(parser.consume(error), error)
        self.assertIsNone(parser.consume(b'/private/new-tool --secret /private/input\n'))
        result = parser.summary(7)
        self.assertEqual(result['unknown_commands'], 1)
        self.assertEqual(result['observation'], 'incomplete')
        self.assertIsNone(result['counts'])
        self.assertEqual(result['observed_lower_bounds']['compile'], 0)
        self.assertNotIn('secret', json.dumps(result))

    def test_bounds_keep_counts_unknown(self):
        parser = diagnostic.GoOutput(byte_limit=8)
        parser.consume(b'WORK=x\n')
        parser.consume(b'gcc -c private.c\n')
        result = parser.summary(0)
        self.assertTrue(result['truncated'])
        self.assertIsNone(result['counts'])
        self.assertEqual(result['observation'], 'incomplete')

    def test_unterminated_diagnostic_is_not_forwarded(self):
        parser = diagnostic.GoOutput()
        self.assertIsNone(parser.consume(b'/private/compile -p secret', oversized=True))
        self.assertTrue(parser.summary(0)['truncated'])

    def test_cache_states_and_branch_are_typed(self):
        with tempfile.TemporaryDirectory(dir=os.environ['TMPDIR']) as scratch:
            root = Path(scratch)
            empty = diagnostic.cache_state(str(root))
            self.assertTrue(empty['present'])
            self.assertTrue(empty['empty'])
            (root / 'object').write_bytes(b'cached')
            full = diagnostic.cache_state(str(root))
            self.assertFalse(full['empty'])
            self.assertEqual(empty['root_hash'], full['root_hash'])
            self.assertIsNone(diagnostic.cache_state(None)['empty'])
            self.assertEqual(diagnostic.cache_branch({'LEGION_STALL_CACHE_BRANCH': 'private_fallback'}), 'private_fallback')
            self.assertEqual(diagnostic.cache_branch({'LEGION_STALL_CACHE_BRANCH': '/private/injected'}), 'not_observed')
            self.assertNotIn(scratch, json.dumps(full))

    def test_inventory_distinguishes_missing_and_truncated(self):
        with tempfile.TemporaryDirectory(dir=os.environ['TMPDIR']) as scratch:
            root = Path(scratch)
            self.assertEqual(diagnostic.inventory(str(root))['files'], 0)
            (root / 'one').write_bytes(b'abc')
            (root / 'two').write_bytes(b'de')
            result = diagnostic.inventory(str(root))
            self.assertEqual((result['files'], result['bytes']), (2, 5))
            self.assertFalse(diagnostic.inventory(str(root), entry_limit=1)['complete'])
            self.assertIsNone(diagnostic.inventory(None)['files'])

    def test_scope_requires_both_diagnostic_flag_and_exact_target(self):
        env = {'LEGION_STALL_DIAGNOSTIC': 'true', 'TEST_TARGET': '//packages/envoy-client:bun_test_comment_mention'}
        self.assertTrue(diagnostic.target_selected(env))
        for change in ({'LEGION_STALL_DIAGNOSTIC': 'false'}, {'TEST_TARGET': '//packages/envoy-client:bun_test_followers'}, {'TEST_TARGET': ''}):
            self.assertFalse(diagnostic.target_selected(dict(env, **change)))

    def test_native_failure_and_ordinary_stderr_survive_transport(self):
        with tempfile.TemporaryDirectory(dir=os.environ['TMPDIR']) as scratch:
            tool = Path(scratch) / 'go'
            tool.write_text('#!/bin/sh\nprintf "/sdk/compile -o /private/out source.go\\n" >&2\nprintf "source.go:2: undefined: missing\\n" >&2\nexit 7\n')
            tool.chmod(0o700)
            result = subprocess.run([sys.executable, diagnostic.__file__, 'go', '--scope', 'prebuild-main', '--', str(tool), 'build'], capture_output=True, text=True)
            self.assertEqual(result.returncode, 7)
            self.assertEqual(result.stderr, 'source.go:2: undefined: missing\n')
            summary = json.loads(result.stdout.splitlines()[-1].removeprefix(diagnostic.PREFIX))
            self.assertEqual(summary['native_status'], 7)
            self.assertEqual(summary['go']['observed_lower_bounds']['compile'], 1)
            self.assertIsNone(summary['go']['counts'])
            self.assertNotIn('/private', result.stdout + result.stderr)

    def test_unselected_target_refuses_without_running_command(self):
        result = subprocess.run([sys.executable, diagnostic.__file__, 'go', '--scope', 'comment-mention', '--', '/does/not/exist', 'build'], env=dict(os.environ, LEGION_STALL_DIAGNOSTIC='false'), capture_output=True, text=True)
        self.assertEqual(result.returncode, 2)
        self.assertNotIn('/does/not/exist', result.stderr)


    def test_missing_trace_and_private_config_are_not_zero_or_public(self):
        parser = diagnostic.GoOutput()
        self.assertIsNone(parser.summary(0)['counts'])
        for line in [b"cat >$WORK/private << 'EOF' # internal\n", b"secret=/private/input\n", b"EOF\n"]:
            self.assertIsNone(parser.consume(line))
        self.assertNotIn('secret', json.dumps(parser.summary(0)))

    def test_ordinary_quoted_and_long_errors_are_preserved(self):
        parser = diagnostic.GoOutput()
        error = b"source.go:2: isn't declared\n"
        self.assertEqual(parser.consume(error), error)
        for line in [b"/usr/bin/ld: /build/input.o: undefined reference\n", b"mkdir /build/output: permission denied\n"]:
            self.assertEqual(parser.consume(line), line)
        long_error = b'source.go:3: ' + b'x' * 65536
        self.assertEqual(parser.consume(long_error, oversized=True), long_error)
        self.assertEqual(parser.consume(b'end\n', oversized=True), b'end\n')

    def test_native_signal_is_preserved(self):
        with tempfile.TemporaryDirectory(dir=os.environ['TMPDIR']) as scratch:
            tool = Path(scratch) / 'go'
            tool.write_text('#!/bin/sh\nkill -TERM $$\n')
            tool.chmod(0o700)
            result = subprocess.run([sys.executable, diagnostic.__file__, 'go', '--scope', 'prebuild-main', '--', str(tool), 'build'], capture_output=True, text=True)
            self.assertEqual(result.returncode, -signal.SIGTERM)
            record = json.loads(result.stdout.splitlines()[-1].removeprefix(diagnostic.PREFIX))
            self.assertEqual(record['native_status'], -signal.SIGTERM)

    def test_invalid_scope_hides_argument(self):
        result = subprocess.run([sys.executable, diagnostic.__file__, 'go', '--scope', '/private/invalid'], capture_output=True, text=True)
        self.assertEqual(result.returncode, 2)
        self.assertNotIn('/private', result.stderr)


class OfflineProxyControls(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.root = Path(__file__).resolve().parents[2]
        if not (cls.root / 'bazel/tools/go_workspace_proxy.py').is_file():
            raise unittest.SkipTest('this side has no offline proxy or private-cache branch')

    def test_actual_wrapper_retains_cache_or_selects_private_fallback(self):
        wrapper = self.root / 'bazel/tools/with-tools.sh'
        with tempfile.TemporaryDirectory(dir=os.environ['TMPDIR']) as scratch:
            root = Path(scratch)
            (root / 'runfiles/_main/sdk/bin').mkdir(parents=True)
            go = root / 'runfiles/_main/sdk/bin/go'
            go.write_text('#!/bin/sh\nexit 99\n')
            go.chmod(0o700)
            (root / 'runfiles/_main/proxy').mkdir()
            (root / 'runfiles/_main/proxy/ROOT').write_text('')
            wrapped = root / 'runfiles/_main/wrapped'
            wrapped.write_text('#!' + sys.executable + '\nimport hashlib,json,os\nprint(json.dumps({"branch":os.environ.get("LEGION_STALL_CACHE_BRANCH"),"cache":hashlib.sha256(os.fsencode(os.environ["GOCACHE"])).hexdigest(),"module_rewritten":os.environ["GOMODCACHE"]!=os.environ["LEGION_STALL_OUTER_GOMODCACHE"]}))\n')
            wrapped.chmod(0o700)
            retained = root / 'retained'
            retained.mkdir()
            for cache, branch in [(retained, 'retained'), (root / 'missing', 'private_fallback')]:
                state = root / branch
                state.mkdir(exist_ok=True)
                env = dict(PATH=os.environ['PATH'], TMPDIR=scratch, TEST_TMPDIR=str(state), TEST_SRCDIR=str(root / 'runfiles'), TEST_TARGET=diagnostic.TARGET, LEGION_TOOL_PATH='_main/sdk/bin/go', LEGION_TOOL_DIRS='LEGION_GO_WORKSPACE_PROXY', LEGION_GO_WORKSPACE_PROXY='_main/proxy/ROOT', LEGION_WRAPPED_TEST='_main/wrapped', LEGION_STALL_DIAGNOSTIC='true', GOCACHE=str(cache), GOMODCACHE=str(root / 'outer-module-cache'))
                result = subprocess.run(['bash', str(wrapper)], env=env, capture_output=True, text=True)
                self.assertEqual(result.returncode, 0, 'tool wrapper control failed')
                record = json.loads(result.stdout)
                self.assertEqual(record['branch'], branch)
                self.assertTrue(record['module_rewritten'])
                retained_hash = hashlib.sha256(os.fsencode(retained)).hexdigest()
                self.assertEqual(record['cache'] == retained_hash, branch == 'retained')
                self.assertNotIn(scratch, result.stdout)

    def test_repository_transports_only_bounded_typed_success_record(self):
        class RepositoryPath:
            @property
            def dirname(self):
                return self

            def get_child(self, name):
                return self

            def __str__(self):
                return '/private/repository'

        class Json:
            @staticmethod
            def decode(value, default=None):
                try:
                    return json.loads(value)
                except ValueError:
                    return default

            encode = staticmethod(json.dumps)

        def fail(message):
            raise RuntimeError(message)

        namespace = dict(load=lambda *args: None, repository_rule=lambda **kwargs: None, attr=SimpleNamespace(label=lambda **kwargs: None, string=lambda **kwargs: None), HOST_COMPATIBLE_SDK=SimpleNamespace(same_package_label=lambda name: None), json=Json, type=lambda value: {dict: 'dict', bool: 'bool', int: 'int', str: 'string'}.get(type(value), 'other'), fail=fail)
        source = self.root / 'bazel/tools/repositories.bzl'
        exec(compile(source.read_text(), str(source), 'exec'), namespace)
        record = dict(schema=1, diagnostic=True, kind='offline-proxy-materialization', elapsed_ns=10, download_verify_extract_ns=7, info_files=1, mod_files=2, zip_files=1, protocol_bytes=42)
        valid = diagnostic.PREFIX + json.dumps(record)
        cases = [
            (valid, True),
            (diagnostic.PREFIX + json.dumps(dict(record, private='/private/secret')), False),
            (diagnostic.PREFIX + json.dumps(dict(record, protocol_bytes='/private/secret')), False),
            (diagnostic.PREFIX + json.dumps(dict(record, diagnostic=1)), False),
            (diagnostic.PREFIX + json.dumps(dict(record, elapsed_ns=9007199254740992)), False),
            (diagnostic.PREFIX + '{', False),
            (diagnostic.PREFIX + 'x' * 3000, False),
            ('ordinary raw /private/secret', False),
            (valid + '\n' + valid, False),
        ]
        trees = []
        for stderr, admitted in cases:
            replies = iter([SimpleNamespace(return_code=0, stdout='[]', stderr=''), SimpleNamespace(return_code=0, stderr=stderr)])
            files = {}
            rctx = SimpleNamespace(attr=SimpleNamespace(go_root=None, go_work=None, _materializer=None, goproxy='unchanged'), path=lambda label: RepositoryPath(), watch=lambda value: None, which=lambda name: 'python3', execute=lambda *args, **kwargs: next(replies), file=lambda name, content: files.update({name: content}))
            output = io.StringIO()
            with contextlib.redirect_stdout(output):
                namespace['_go_workspace_proxy_impl'](rctx)
            text = output.getvalue()
            self.assertNotIn('/private', text)
            public = json.loads(text.strip().removeprefix(diagnostic.PREFIX))
            self.assertEqual(public.get('kind') == 'offline-proxy-materialization', admitted)
            if admitted:
                self.assertEqual(public, record)
            trees.append(files)
        self.assertTrue(all(tree == trees[0] for tree in trees))


class GoCacheMicroScenario(unittest.TestCase):
    @unittest.skipUnless(os.environ.get('LEGION_STALL_RUN_GO_MICRO') == 'true', 'parent opts into the actual Go cache scenario')
    def test_warm_cache_stays_warm_and_cold_control_compiles(self):
        with tempfile.TemporaryDirectory(dir=os.environ['TMPDIR']) as scratch:
            root = Path(scratch)
            (root / 'go.mod').write_text('module example.invalid/cache-neutral\n\ngo 1.24\n')
            (root / 'main.go').write_text('package main\nfunc main() {}\n')
            env = dict(os.environ, GOCACHE=str(root / 'warm'), GOMODCACHE=str(root / 'modules'), GOPATH=str(root / 'gopath'), GOPROXY='off', GOSUMDB='off', GOWORK='off', GOENV='off', GOTOOLCHAIN='local', GOFLAGS='', CGO_ENABLED='0')
            command = ['go', 'build', '-o', str(root / 'program'), '.']
            warm = subprocess.run(command, cwd=root, env=env, capture_output=True)
            self.assertEqual(warm.returncode, 0, 'uninstrumented fixture build failed')
            for cache, want_compile in [('warm', False), ('cold', True)]:
                env['GOCACHE'] = str(root / cache)
                observed = subprocess.run([sys.executable, diagnostic.__file__, 'go', '--scope', 'micro', '--', *command], cwd=root, env=env, capture_output=True, text=True)
                self.assertEqual(observed.returncode, 0, 'observed fixture build failed')
                record = json.loads(observed.stdout.splitlines()[-1].removeprefix(diagnostic.PREFIX))
                self.assertEqual(record['go']['observation'], 'complete', record['go'])
                counts = record['go']['counts']
                self.assertEqual(counts['compile'] > 0, want_compile, record['go'])
                if not want_compile:
                    self.assertEqual(counts, {'compile': 0, 'cgo': 0, 'asm': 0, 'link': 0, 'c_compile': 0, 'c_link': 0})


if __name__ == '__main__':
    unittest.main()
