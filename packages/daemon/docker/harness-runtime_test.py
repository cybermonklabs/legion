#!/usr/bin/env python3
import concurrent.futures
import fcntl
import hashlib
import http.server
import io
import json
import os
from pathlib import Path
import subprocess
import runpy
import sys
import tarfile
import tempfile
import threading
import unittest
import urllib.error
import urllib.request
from unittest.mock import patch


SCRIPT = Path(__file__).with_name('harness-runtime.py')


def release(version, data):
    stream = io.BytesIO()
    with tarfile.open(fileobj=stream, mode='w:gz') as archive:
        filename = f'omp-v{version}-linux-x64/bin/omp'
        member = tarfile.TarInfo(filename)
        member.size = len(data)
        archive.addfile(member, io.BytesIO(data))
    return stream.getvalue()


def executable(version):
    return f'#!/bin/sh\nprintf "%s\\n" omp/{version.split("-")[0]}\n# {version}\n'.encode()


class HarnessRuntime(unittest.TestCase):
    def test_execution_uses_the_bytes_validated_before_exec(self):
        seal = runpy.run_path(str(SCRIPT))['sealed_executable']
        good = Path('/usr/bin/true').read_bytes()
        with tempfile.TemporaryDirectory() as tmp:
            live = Path(tmp) / 'executable'
            live.write_bytes(Path('/usr/bin/false').read_bytes())
            live.chmod(0o755)
            digest = hashlib.sha256(good).hexdigest()
            with self.assertRaisesRegex(ValueError, 'changed before launch'):
                with seal(live, 'omp', digest):
                    self.fail('changed bytes reached the execution path')
            live.write_bytes(good)
            with seal(live, 'omp', digest) as fd:
                live.write_bytes(Path('/usr/bin/false').read_bytes())
                self.assertTrue(fcntl.fcntl(fd, fcntl.F_GET_SEALS) & fcntl.F_SEAL_WRITE)
                result = subprocess.run([f'/proc/self/fd/{fd}'], pass_fds=(fd,), timeout=5)
                self.assertEqual(result.returncode, 0)
            self.assertNotEqual(subprocess.run([str(live)], timeout=5).returncode, 0)

    def test_prepared_descriptor_starts_offline_only_with_the_selected_sealed_bytes(self):
        seal = runpy.run_path(str(SCRIPT))['sealed_executable']
        digest = hashlib.sha256(Path('/usr/bin/true').read_bytes()).hexdigest()
        with tempfile.TemporaryDirectory() as tmp:
            def launch(fd, expected):
                env = dict(os.environ, LEGION_HARNESS_PREPARED_FD=str(fd), LEGION_HARNESS_CACHE_DIR=tmp,
                           LEGION_HARNESS_OMP_VERSION='1.2.3', LEGION_OMP_MIN_VERSION='1.2.3',
                           LEGION_HARNESS_OMP_SHA256=expected,
                           LEGION_HARNESS_OMP_MIRROR='http://127.0.0.1:1', LEGION_HARNESS_CACHE_URL='')
                return subprocess.run([sys.executable, SCRIPT, 'omp', '--'], pass_fds=(fd,), env=env,
                                      text=True, capture_output=True, timeout=5)
            with seal(Path('/usr/bin/true'), 'omp', digest) as fd:
                wrong = launch(fd, '0' * 64)
                self.assertNotEqual(wrong.returncode, 0)
                self.assertIn('digest mismatch', wrong.stderr)
                prepared = launch(fd, digest)
                self.assertEqual(prepared.returncode, 0, prepared.stderr)
            fd = os.memfd_create('unsealed', os.MFD_ALLOW_SEALING)
            try:
                os.write(fd, Path('/usr/bin/true').read_bytes())
                unsealed = launch(fd, digest)
                self.assertNotEqual(unsealed.returncode, 0)
                self.assertIn('not sealed', unsealed.stderr)
            finally:
                os.close(fd)
            self.assertEqual(list(Path(tmp).iterdir()), [])

    def test_only_a_verified_kernel_exec_refusal_returns_the_terminal_status(self):
        with tempfile.TemporaryDirectory() as tmp:
            version = '1.2.3'
            for binary, expected_status in ((b'not an executable', 42), (b'#!/bin/sh\nexit 42\n', 1)):
                digest = hashlib.sha256(binary).hexdigest()
                cached = Path(tmp) / 'omp' / version / digest / 'omp'
                cached.parent.mkdir(parents=True)
                cached.write_bytes(binary)
                cached.chmod(0o755)
                env = dict(os.environ, LEGION_HARNESS_CACHE_DIR=tmp, LEGION_HARNESS_OMP_VERSION=version,
                           LEGION_OMP_MIN_VERSION=version, LEGION_HARNESS_OMP_SHA256=digest)
                result = subprocess.run([sys.executable, SCRIPT, 'omp', '--verify'], env=env,
                                        text=True, capture_output=True, timeout=5)
                self.assertEqual(result.returncode, expected_status, result.stderr)

    def test_cache_keeps_the_current_and_previous_version_per_tool(self):
        module = runpy.run_path(str(SCRIPT))
        prune = module['prune_cache']
        with tempfile.TemporaryDirectory() as tmp, patch.dict(os.environ, LEGION_HARNESS_CACHE_DIR=tmp):
            root = Path(tmp)
            paths = []
            for index in range(4):
                path = module['cached_executable']('omp', f'1.2.{index}', str(index) * 64)
                path.parent.mkdir(parents=True)
                path.write_bytes(str(index).encode())
                os.utime(path, (index + 1, index + 1))
                paths.append(path)
            vendor = module['cached_executable']('claude', '2.1.311', 'f' * 64)
            vendor.parent.mkdir(parents=True)
            vendor.write_bytes(b'vendor')
            prune(root, paths[2])
            self.assertTrue(paths[2].is_file())
            self.assertTrue(paths[3].is_file())
            self.assertTrue(vendor.is_file())
            self.assertFalse(paths[0].exists())
            self.assertFalse(paths[1].exists())

    def test_image_default_uses_the_shared_cache_without_an_operator_selection(self):
        runtime = runpy.run_path(str(SCRIPT))['main']
        version = '18.18.6'
        data = executable(version)
        digest = hashlib.sha256(data).hexdigest()
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / 'omp').write_text(f'{version} {digest}\n')
            (root / 'min-omp').write_text(version)
            (root / 'runtime').touch()
            with patch.dict(runtime.__globals__, IMAGE_DEFAULTS=root), patch.dict(os.environ, {
                    'LEGION_HARNESS_CACHE_DIR': str(root / 'cache'),
                    'LEGION_HARNESS_OMP_MIRROR': 'http://127.0.0.1:1',
            }, clear=True):
                cached = runtime.__globals__['cached_executable']('omp', version, digest)
                cached.parent.mkdir(parents=True)
                cached.write_bytes(data)
                with runtime.__globals__['CacheServer'](('127.0.0.1', 0)) as server:
                    thread = threading.Thread(target=server.serve_forever)
                    thread.start()
                    try:
                        env = dict(os.environ, LEGION_HARNESS_CACHE_DIR=str(root / 'fresh'),
                                   LEGION_HARNESS_CACHE_URL=f'http://127.0.0.1:{server.server_port}')
                        client = ("import runpy, sys, pathlib; main = runpy.run_path(sys.argv[1])['main']; "
                                  "main.__globals__['IMAGE_DEFAULTS'] = pathlib.Path(sys.argv[2]); "
                                  "sys.argv[1:] = ['omp', '--path']; main()")
                        result = subprocess.run([sys.executable, '-c', client, SCRIPT, root], env=env,
                                                text=True, capture_output=True, timeout=10)
                        self.assertEqual(result.returncode, 0, result.stderr)
                        self.assertIn('cache=regional-hit', result.stderr)
                        self.assertEqual(Path(result.stdout.strip()).read_bytes(), data)
                        for field in ('VERSION', 'SHA256'):
                            incomplete = dict(env, **{f'LEGION_HARNESS_OMP_{field}': ''})
                            refused = subprocess.run([sys.executable, '-c', client, SCRIPT, root], env=incomplete,
                                                     text=True, capture_output=True, timeout=10)
                            self.assertNotEqual(refused.returncode, 0, refused.stderr)
                            self.assertEqual(refused.stdout, '')
                    finally:
                        server.shutdown()
                        thread.join()

    def test_fetch_reuse_and_rollback(self):
        floor = '18.18.6-sami.20261225-051717'
        next_version = '18.18.6-sami.20261226-171551'
        requests = []
        upstream = {v: release(v, executable(v)) for v in (floor, next_version)}

        class Source(http.server.BaseHTTPRequestHandler):
            def do_GET(self):
                version = self.path.split('/')[-2].removeprefix('v')
                requests.append(version)
                if version not in upstream:
                    self.send_error(503)
                    return
                self.send_response(200)
                self.end_headers()
                self.wfile.write(upstream[version])

            def log_message(self, *_):
                pass

        with tempfile.TemporaryDirectory() as tmp, http.server.ThreadingHTTPServer(('127.0.0.1', 0), Source) as server:
            thread = threading.Thread(target=server.serve_forever)
            thread.start()
            try:
                mirror = f'http://127.0.0.1:{server.server_port}'

                def launch(version, label=None, digest=None, cache=tmp, cache_url=''):
                    env = dict(os.environ, LEGION_HARNESS_OMP_VERSION=version,
                               LEGION_HARNESS_OMP_SHA256=digest or hashlib.sha256(executable(version)).hexdigest(),
                               LEGION_HARNESS_OMP_MIRROR=mirror, LEGION_HARNESS_CACHE_DIR=cache,
                               LEGION_OMP_MIN_VERSION=floor if label is None else label,
                               LEGION_HARNESS_CACHE_URL=cache_url)
                    return subprocess.run([sys.executable, SCRIPT, 'omp', '--path'], env=env,
                                          text=True, capture_output=True, timeout=20)

                refused = launch('18.18.6-sami.20261224-010000')
                self.assertIn('below', refused.stderr)
                self.assertNotEqual(refused.returncode, 0)
                self.assertFalse(requests)
                rejected = launch(next_version, digest='f' * 64)
                self.assertIn('digest mismatch', rejected.stderr)
                self.assertNotEqual(rejected.returncode, 0)
                with concurrent.futures.ThreadPoolExecutor(max_workers=6) as pool:
                    initial = list(pool.map(launch, [floor] * 6))
                self.assertEqual(requests.count(floor), 1)
                paths = {x.stdout.strip() for x in initial}
                self.assertTrue(all(x.returncode == 0 for x in initial), [x.stderr for x in initial])
                self.assertEqual(len(paths), 1)
                original = Path(paths.pop())
                self.assertEqual(original.read_bytes(), executable(floor))

                replacement = launch(next_version)
                self.assertEqual(replacement.returncode, 0, replacement.stderr)
                self.assertEqual(Path(replacement.stdout.strip()).read_bytes(), executable(next_version))
                self.assertEqual(subprocess.check_output([original, '--version'], text=True).strip(), 'omp/18.18.6')
                upstream.clear()
                self.assertEqual(launch(floor).stdout.strip(), str(original))
                self.assertEqual(launch(next_version).stdout, replacement.stdout)
                self.assertEqual(requests, [next_version, floor, next_version])

                # A disposable upstream answers no requests from fresh workers once the
                # separate shared service has stored the selected build.
                cache_server = runpy.run_path(str(SCRIPT))['CacheServer']
                upstream[floor] = release(floor, executable(floor))
                requests.clear()
                digest = hashlib.sha256(executable(floor)).hexdigest()
                selected = Path(tmp) / 'selection.json'
                def select(version, checksum):
                    staged = selected.with_suffix('.next')
                    staged.write_text(json.dumps({
                        'LEGION_HARNESS_OMP_VERSION': version,
                        'LEGION_HARNESS_OMP_SHA256': checksum,
                    }))
                    staged.replace(selected)
                select(floor, digest)
                retained = Path(tmp) / 'retained.json'
                retained.write_bytes(selected.read_bytes())
                with patch.dict(os.environ, LEGION_HARNESS_CONFIG_FILE=str(selected),
                                LEGION_HARNESS_RETAIN_FILE=str(retained), LEGION_HARNESS_OMP_MIRROR=mirror,
                                LEGION_HARNESS_CACHE_DIR=str(Path(tmp) / 'regional')):
                    with cache_server(('127.0.0.1', 0)) as regional:
                        regional_thread = threading.Thread(target=regional.serve_forever)
                        regional_thread.start()
                        endpoint = f'http://127.0.0.1:{regional.server_port}'
                        try:
                            selected.write_text('{')
                            with self.assertRaises(urllib.error.HTTPError) as refused:
                                urllib.request.urlopen(endpoint + '/readyz', timeout=5)
                            self.assertEqual(refused.exception.code, 503)
                            self.assertFalse(requests)
                            select(floor, digest)
                            with urllib.request.urlopen(endpoint + '/readyz', timeout=5) as ready:
                                self.assertEqual(ready.status, 204)
                            denied = launch(next_version, cache=str(Path(tmp) / 'denied'), cache_url=endpoint)
                            self.assertIn('404', denied.stderr)
                            self.assertFalse(requests)
                            def fresh(i):
                                return launch(floor, cache=str(Path(tmp) / f'worker-{i}'), cache_url=endpoint)
                            with concurrent.futures.ThreadPoolExecutor(max_workers=6) as pool:
                                results = list(pool.map(fresh, range(6)))
                            self.assertEqual(requests, [floor])
                            self.assertEqual(sum('cache=download' in r.stderr for r in results), 1)
                            self.assertEqual(sum('cache=regional-hit' in r.stderr for r in results), 5)
                            for result in results:
                                self.assertEqual(result.returncode, 0, result.stderr)
                                self.assertEqual(Path(result.stdout.strip()).read_bytes(), executable(floor))
                            select(next_version, hashlib.sha256(executable(next_version)).hexdigest())
                            upstream[next_version] = release(next_version, executable(next_version))
                            next_worker = launch(next_version, cache=str(Path(tmp) / 'next'), cache_url=endpoint)
                            self.assertEqual(next_worker.returncode, 0, next_worker.stderr)
                            self.assertIn('cache=download', next_worker.stderr)
                            unusable = ['18.18.7', '18.18.8']
                            for version in unusable:
                                invalid = f'release {version} cannot execute'.encode()
                                bad_digest = hashlib.sha256(invalid).hexdigest()
                                upstream[version] = release(version, invalid)
                                select(version, bad_digest)
                                failed = launch(version, digest=bad_digest, cache=str(Path(tmp) / version), cache_url=endpoint)
                                self.assertIn('Exec format error', failed.stderr)
                                self.assertNotEqual(failed.returncode, 0)
                            expected_fetches = [floor, next_version, *unusable]
                            upstream.clear()
                            warm = fresh(7)
                            self.assertEqual(warm.returncode, 0, warm.stderr)
                            self.assertIn('cache=regional-hit', warm.stderr)
                            self.assertEqual(requests, expected_fetches)
                            select(floor, digest)
                            rolled_back = fresh(8)
                            self.assertEqual(rolled_back.returncode, 0, rolled_back.stderr)
                            self.assertIn('cache=regional-hit', rolled_back.stderr)
                            self.assertEqual(requests, expected_fetches)
                            self.assertIn('cache=local-hit', fresh(7).stderr)
                        finally:
                            regional.shutdown()
                            regional_thread.join()
            finally:
                server.shutdown()
                thread.join()


if __name__ == '__main__':
    unittest.main()
