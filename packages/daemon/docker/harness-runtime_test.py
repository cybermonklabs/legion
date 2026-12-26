#!/usr/bin/env python3
import concurrent.futures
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
                with patch.dict(os.environ, LEGION_HARNESS_CONFIG_FILE=str(selected),
                                LEGION_HARNESS_OMP_MIRROR=mirror, LEGION_HARNESS_CACHE_DIR=str(Path(tmp) / 'regional')):
                    with cache_server(('127.0.0.1', 0)) as regional:
                        regional_thread = threading.Thread(target=regional.serve_forever)
                        regional_thread.start()
                        endpoint = f'http://127.0.0.1:{regional.server_port}'
                        try:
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
                            upstream.clear()
                            warm = fresh(7)
                            self.assertEqual(warm.returncode, 0, warm.stderr)
                            self.assertIn('cache=regional-hit', warm.stderr)
                            self.assertEqual(requests, [floor, next_version])
                            select(floor, digest)
                            rolled_back = fresh(8)
                            self.assertEqual(rolled_back.returncode, 0, rolled_back.stderr)
                            self.assertIn('cache=regional-hit', rolled_back.stderr)
                            self.assertEqual(requests, [floor, next_version])
                            self.assertIn('cache=local-hit', fresh(7).stderr)
                        finally:
                            regional.shutdown()
                            regional_thread.join()
            finally:
                server.shutdown()
                thread.join()


if __name__ == '__main__':
    unittest.main()
