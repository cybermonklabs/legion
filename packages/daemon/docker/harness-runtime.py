#!/usr/bin/env python3
import contextlib
import fcntl
import hashlib
import http.server
import json
import os
from pathlib import Path
import platform
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile
import threading
import urllib.parse
import urllib.request


OMP_RELEASES = 'https://github.com/cybermonklabs/oh-my-pi/releases/download'
IMAGE_DEFAULTS = Path('/opt/omp/harness-defaults')
CLAUDE_REGISTRY = 'https://registry.npmjs.org'
VERSION = r'(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)'
STAMP = r'(?:-sami\.([0-9]{8})-([0-9]{6}))?'
MAX_ARCHIVE_BYTES = 512 * 1024 * 1024


def version_key(tool, version):
    match = re.fullmatch(VERSION + (STAMP if tool == 'omp' else ''), version, re.ASCII)
    if match is None:
        raise ValueError(f'invalid {tool} release {version!r}')
    major, minor, patch, *stamp = match.groups()
    return int(major), int(minor), int(patch), ''.join(part or '' for part in stamp)


def artifact_path(tool, version, digest):
    return f'/{tool}/{version}/{digest}'


def source(tool, version):
    if platform.system() != 'Linux' or platform.machine() != 'x86_64':
        raise ValueError(f'no selected {tool} executable digest for this platform (requires Linux x86_64)')
    if tool == 'omp':
        name = f'omp-v{version}-linux-x64'
        base = os.environ.get('LEGION_HARNESS_OMP_MIRROR', OMP_RELEASES)
        return f'{base.rstrip("/")}/v{version}/{name}.tar.gz', f'{name}/bin/omp'
    base = os.environ.get('LEGION_HARNESS_CLAUDE_MIRROR', CLAUDE_REGISTRY)
    package = 'claude-code-linux-x64'
    return f'{base.rstrip("/")}/@anthropic-ai/{package}/-/{package}-{version}.tgz', 'package/claude'


class HTTPSRedirects(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        if req.type == 'https' and urllib.parse.urlsplit(newurl).scheme != 'https':
            raise ValueError('HTTPS harness source redirected to a non-HTTPS URL')
        return super().redirect_request(req, fp, code, msg, headers, newurl)


def download(url, destination):
    parsed = urllib.parse.urlsplit(url)
    if parsed.scheme not in ('http', 'https') or not parsed.hostname or parsed.username or parsed.password or parsed.query or parsed.fragment:
        raise ValueError('harness source must be an HTTP(S) release URL without credentials, query or fragment')
    http = urllib.request.build_opener(HTTPSRedirects())
    with http.open(url, timeout=60) as response, destination.open('wb') as output:
        while chunk := response.read(1024 * 1024):
            if output.tell() + len(chunk) > MAX_ARCHIVE_BYTES:
                raise ValueError('harness transfer exceeds 512 MiB')
            output.write(chunk)
        return response.headers.get('X-Legion-Cache', 'download')


def extract(url, member, work):
    archive = work / 'release.tar.gz'
    download(url, archive)
    binary = work / 'executable'
    with tarfile.open(archive, 'r:gz') as packed:
        entry = packed.getmember(member)
        if not entry.isfile() or entry.size > MAX_ARCHIVE_BYTES:
            raise ValueError(f'release member {member} is no bounded regular executable')
        with packed.extractfile(entry) as contents, binary.open('wb') as output:
            shutil.copyfileobj(contents, output)
    return binary


def executable_sha256(path):
    with path.open('rb') as binary:
        return hashlib.file_digest(binary, 'sha256').hexdigest()


def selection(tool, check_minimum=True, env=None):
    env = os.environ if env is None else env
    key = 'OMP' if tool == 'omp' else 'CLAUDE'
    version = env.get(f'LEGION_HARNESS_{key}_VERSION', '')
    digest = env.get(f'LEGION_HARNESS_{key}_SHA256', '')
    if not version and not digest and tool == 'omp':
        version, digest = (IMAGE_DEFAULTS / 'omp').read_text().split()
    if not re.fullmatch('[0-9a-f]{64}', digest):
        raise ValueError(f'{tool} selection requires a 64-character lowercase executable SHA-256')
    selected = version_key(tool, version)
    if not check_minimum:
        return version, digest
    floor = IMAGE_DEFAULTS / ('min-' + tool)
    minimum = floor.read_text().strip() if floor.is_file() else os.environ.get(f'LEGION_{key}_MIN_VERSION', '')
    if not minimum:
        raise ValueError(f'worker image declares no {tool} compatibility minimum')
    if selected < version_key(tool, minimum):
        raise ValueError(f'{tool} release {version} is below image minimum {minimum}')
    return version, digest


def verify_version(binary, tool, version):
    env = dict(os.environ, DISABLE_AUTOUPDATER='1')
    output = subprocess.check_output([binary, '--version'], text=True, env=env, timeout=20).strip()
    expected = version if tool == 'claude' else 'omp/' + version.split('-')[0]
    if output.split()[:1] != [expected]:
        raise ValueError(f'{tool} executable reports {output!r}, expected {expected!r}')


def cached_executable(tool, version, digest):
    root = os.environ.get('LEGION_HARNESS_CACHE_DIR') or str(
        Path(os.environ.get('XDG_CACHE_HOME') or Path.home() / '.cache') / 'legion-harness')
    return Path(root).resolve() / tool / version / digest / tool


def resolve(tool, version, expected, cache_url=None, *, verify=True):
    url, member = source(tool, version)
    target = cached_executable(tool, version, expected)
    directory = target.parent
    directory.mkdir(mode=0o755, parents=True, exist_ok=True)
    if target.is_file() and executable_sha256(target) == expected:
        return target, version, expected, 'local-hit'
    with (directory / '.lock').open('a') as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        if target.exists():
            actual = executable_sha256(target)
            if actual == expected:
                return target, version, actual, 'local-hit'
        with tempfile.TemporaryDirectory(dir=directory) as work:
            if cache_url:
                received = Path(work) / 'executable'
                cache = download(cache_url.rstrip('/') + artifact_path(tool, version, expected), received)
            else:
                received = extract(url, member, Path(work))
                cache = 'download'
            actual = executable_sha256(received)
            if actual != expected:
                raise ValueError(f'{tool} {version} executable digest mismatch: received {actual}, selected {expected}')
            received.chmod(0o555)
            if verify:
                verify_version(received, tool, version)
            received.replace(target)
    return target, version, actual, cache


class CacheServer(http.server.ThreadingHTTPServer):
    def artifacts(self):
        file = os.environ.get('LEGION_HARNESS_CONFIG_FILE')
        env = json.loads(Path(file).read_text()) if file else os.environ
        artifacts = {}
        for tool, key in (('omp', 'OMP'), ('claude', 'CLAUDE')):
            if env.get(f'LEGION_HARNESS_{key}_VERSION'):
                version, digest = selection(tool, check_minimum=False, env=env)
                artifacts[artifact_path(tool, version, digest)] = tool, version, digest
        return artifacts

    def __init__(self, address):
        self.requests = threading.BoundedSemaphore(32)
        super().__init__(address, CacheRequest)

    def process_request(self, request, address):
        if not self.requests.acquire(blocking=False):
            self.shutdown_request(request)
            return
        try:
            super().process_request(request, address)
        except Exception:
            self.requests.release()
            raise

    def process_request_thread(self, request, address):
        try:
            request.settimeout(60)
            super().process_request_thread(request, address)
        finally:
            self.requests.release()


class CacheRequest(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        if self.path == '/readyz':
            self.send_response(204)
            self.end_headers()
            return
        try:
            selected = self.server.artifacts().get(self.path)
            if selected is None:
                path, version, actual, cache = self.previous()
                if path is None:
                    self.send_error(404)
                    return
            else:
                path, version, actual, cache = resolve(*selected, verify=False)
        except (OSError, ValueError, tarfile.TarError, LookupError, subprocess.SubprocessError) as error:
            self.log_error('harness cache fill failed: %s', error)
            self.send_error(502, 'configured harness artifact unavailable')
            return
        self.log_message('release=%s executable_sha256=%s cache=%s', version, actual, cache)
        with path.open('rb') as binary:
            self.send_response(200)
            self.send_header('Content-Type', 'application/octet-stream')
            self.send_header('Content-Length', str(os.fstat(binary.fileno()).st_size))
            self.send_header('X-Legion-Cache', 'regional-hit' if cache == 'local-hit' else 'download')
            self.end_headers()
            with contextlib.suppress(BrokenPipeError, ConnectionResetError):
                shutil.copyfileobj(binary, self.wfile)

    def previous(self):
        parts = self.path.removeprefix('/').split('/')
        if len(parts) != 3 or parts[0] not in ('omp', 'claude') or not re.fullmatch('[0-9a-f]{64}', parts[2]):
            return None, '', '', ''
        tool, version, digest = parts
        try:
            version_key(tool, version)
        except ValueError:
            return None, '', '', ''
        target = cached_executable(tool, version, digest)
        if target.is_file() and executable_sha256(target) == digest:
            return target, version, digest, 'local-hit'
        return None, '', '', ''


def serve(port):
    with CacheServer(('', int(port))) as server:
        server.serve_forever()


def main():
    if len(sys.argv) == 3 and sys.argv[1] == 'serve':
        serve(sys.argv[2])
        return
    if len(sys.argv) < 2 or sys.argv[1] not in ('omp', 'claude'):
        sys.exit('usage: harness-runtime.py {omp|claude} [--path|-- ARGS...]')
    tool, *args = sys.argv[1:]
    try:
        version, digest = selection(tool)
        key = 'OMP' if tool == 'omp' else 'CLAUDE'
        cache_url = os.environ.get('LEGION_HARNESS_CACHE_URL') if os.environ.get(f'LEGION_HARNESS_{key}_VERSION') else None
        path, version, digest, cache = resolve(tool, version, digest, cache_url)
        print(f'legion harness {tool}: release={version} executable_sha256={digest} cache={cache}', file=sys.stderr)
        if args == ['--path']:
            print(path)
        else:
            if args[:1] == ['--']:
                args.pop(0)
            if tool == 'claude':
                os.environ['DISABLE_AUTOUPDATER'] = '1'
            os.execv(path, [str(path), *args])
    except (OSError, ValueError, tarfile.TarError, LookupError, subprocess.SubprocessError) as error:
        sys.exit(f'legion harness {tool}: {error}')


if __name__ == '__main__':
    main()
