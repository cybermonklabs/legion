#!/usr/bin/env python3
import hashlib
from http.client import HTTPConnection
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import tarfile
import tempfile
import threading
import time
from urllib.request import Request, urlopen
import uuid

import yaml

BASE = '1ea46dc51e839b846ed66dab3f4fd26d7ca43bd0'
REGISTRY = 'docker.io/library/registry@sha256:b16f50434f3fc0f545c4b340b166b0d80f229c027859729bff1407396d006586'
workflow = '.github/workflows/worker-image.yaml'
repo = Path.cwd()
name = 'worker-manifest-proof-' + uuid.uuid4().hex[:10]
requests = []


def command(*args, **kw):
    return subprocess.run(args, text=True, capture_output=True, timeout=90, **kw)


def output(*args, **kw):
    result = command(*args, **kw)
    assert result.returncode == 0, (args, result.stdout, result.stderr)
    return result.stdout.strip()


def steps(content):
    return {step['id']: step['run'] for step in yaml.safe_load(content)['jobs']['publish']['steps']
            if 'id' in step and 'run' in step}


class Proxy(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def request_body(self):
        if self.headers.get('Transfer-Encoding', '').lower() != 'chunked':
            return self.rfile.read(int(self.headers.get('Content-Length', '0')))
        parts = []
        while size := int(self.rfile.readline().split(b';', 1)[0], 16):
            parts.append(self.rfile.read(size))
            assert self.rfile.read(2) == b'\r\n'
        assert self.rfile.readline() == b'\r\n'
        return b''.join(parts)

    def forward(self):
        requests.append((self.command, self.path))
        if self.command == 'GET' and '/manifests/sha256:' in self.path:
            error = b'{"errors":[{"code":"MANIFEST_UNKNOWN","message":"proof delays digest visibility"}]}'
            self.send_response(404)
            self.send_header('Content-Type', 'application/json')
            self.send_header('Content-Length', str(len(error)))
            self.end_headers()
            self.wfile.write(error)
            return
        headers = {key: value for key, value in self.headers.items()
                   if key.lower() not in ('connection', 'transfer-encoding', 'content-length')}
        backend = HTTPConnection('127.0.0.1', self.server.registry_port, timeout=15)
        try:
            body = self.request_body()
            backend.request(self.command, self.path, body=body, headers=headers)
            response = backend.getresponse()
            data = response.read()
            self.send_response(response.status)
            for key, value in response.getheaders():
                if key.lower() not in ('connection', 'transfer-encoding', 'content-length'):
                    self.send_header(key, value)
            length = response.getheader('Content-Length', str(len(data))) if self.command == 'HEAD' else str(len(data))
            self.send_header('Content-Length', length)
            self.end_headers()
            if data:
                self.wfile.write(data)
        finally:
            backend.close()

    do_GET = do_HEAD = do_POST = do_PATCH = do_PUT = forward


with tempfile.TemporaryDirectory() as directory:
    root = Path(directory)
    build = root / 'build'
    build.mkdir()
    (build / 'Dockerfile').write_text('FROM scratch\nCOPY proof /proof\n')
    (build / 'proof').write_text('exact worker manifest proof\n')
    archive = root / 'worker.oci.tar'
    output('docker', 'buildx', 'build', '--network=none', '--platform=linux/amd64', '--provenance=false',
           f'--output=type=oci,dest={archive}', str(build))
    with tarfile.open(archive) as tar:
        [descriptor] = json.load(tar.extractfile('index.json'))['manifests']
    digest = descriptor['digest']
    assert re.fullmatch(r'sha256:[0-9a-f]{64}', digest), digest

    output('docker', 'run', '--detach', '--init', '--name', name, '-p', '127.0.0.1::5000',
           '-e', 'REGISTRY_HTTP_RELATIVEURLS=true', REGISTRY)
    try:
        binding = output('docker', 'port', name, '5000/tcp')
        assert re.fullmatch(r'127\.0\.0\.1:[0-9]+', binding), binding
        for _ in range(40):
            try:
                with urlopen(f'http://{binding}/v2/', timeout=1) as response:
                    if response.status == 200:
                        break
            except OSError:
                time.sleep(0.25)
        else:
            raise RuntimeError('loopback registry failed to start')
        with ThreadingHTTPServer(('127.0.0.1', 0), Proxy) as proxy:
            proxy.registry_port = int(binding.rsplit(':', 1)[1])
            thread = threading.Thread(target=proxy.serve_forever, daemon=True)
            thread.start()
            try:
                endpoint = f'127.0.0.1:{proxy.server_port}'
                config = root / 'registries.conf'
                config.write_text(f'[[registry]]\nlocation = "{endpoint}"\ninsecure = true\n')
                skopeo = shutil.which('skopeo')
                assert skopeo, 'the hosted release runner is missing Skopeo'
                shim = root / 'skopeo'
                shim.write_text(f'#!/bin/sh\nexec "{skopeo}" --registries-conf "{config}" "$@"\n')
                shim.chmod(0o755)
                for arm in ('original', 'wrong', 'fixed'):
                    target = root / arm
                    target.mkdir()
                    shutil.copyfile(archive, target / archive.name)
                scripts = root / '.github/scripts'
                scripts.mkdir(parents=True)
                (scripts / 'release-registry-image.sh').symlink_to(repo / '.github/scripts/release-registry-image.sh')
                reserve = scripts / 'release-create.sh'
                reserve.write_text('#!/bin/bash -e\ntest "$1 $2" = "--reserve legion-v1.2.3"\n')
                reserve.chmod(0o755)
                before = steps(output('git', 'show', f'{BASE}:{workflow}'))
                after = steps((repo / workflow).read_text())

                def step(snapshot, step_id, arm, expected=digest):
                    env = dict(os.environ, PATH=f'{root}:{os.environ["PATH"]}', RUNNER_TEMP=str(root / arm),
                               GITHUB_WORKSPACE=str(root), WORKER_IMAGE=f'{endpoint}/{arm}', WORKER_DIGEST=expected,
                               GITHUB_SHA=BASE, GITHUB_REPOSITORY='example/proof', LEGION='1.2.3', PRESENT='')
                    return command('bash', '-e', '-o', 'pipefail', '-c', snapshot[step_id], env=env)

                pushed = step(before, 'worker_push', 'original')
                assert pushed.returncode == 0, pushed.stderr
                accept = {'Accept': 'application/vnd.oci.image.manifest.v1+json'}
                probe = Request(f'http://{endpoint}/v2/original/manifests/{digest}', headers=accept, method='HEAD')
                with urlopen(probe, timeout=10) as head:
                    assert head.status == 200 and head.headers['Docker-Content-Digest'] == digest
                red = step(before, 'worker', 'original')
                assert red.returncode and digest in red.stderr and 'not found' in red.stderr.lower(), red
                assert any(method == 'GET' and path == f'/v2/original/manifests/{digest}'
                           for method, path in requests), requests
                print('RED: the real digest-only upload succeeded; Buildx promotion encountered a manifest 404.')

                wrong = step(after, 'worker_layout', 'wrong', 'sha256:' + '0' * 64)
                assert wrong.returncode and digest in wrong.stderr and 'expected' in wrong.stderr, wrong
                assert not any(path.startswith('/v2/wrong/') for _, path in requests), requests
                print('CONTROL: mismatched archive fails before any registry request.')
                for step_id in ('worker_layout', 'worker', 'worker_version'):
                    green = step(after, step_id, 'fixed')
                    assert green.returncode == 0, (step_id, green.stderr)
                assert not any(method in ('GET', 'HEAD') and path.startswith('/v2/fixed/manifests/sha256:')
                               for method, path in requests), requests
                for tag in (f'sha-{BASE[:12]}', '1.2.3'):
                    tagged = Request(f'http://{endpoint}/v2/fixed/manifests/{tag}', headers=accept)
                    with urlopen(tagged, timeout=10) as response:
                        data = response.read()
                        assert f'sha256:{hashlib.sha256(data).hexdigest()}' == digest
                    print(f'GREEN: {tag} holds exactly {digest} while digest reads are still unavailable.')
            finally:
                proxy.shutdown()
                thread.join()
    finally:
        command('docker', 'stop', '--timeout', '2', name)
        command('docker', 'container', 'rm', name)
