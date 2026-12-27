#!/usr/bin/env python3
import contextlib
import errno
import fcntl
import hashlib
import http.server
import json
import os
from pathlib import Path
import platform
import re
import shutil
import stat
import subprocess
import sys
import tarfile
import tempfile
import threading
import urllib.parse
import urllib.request

KERNEL_EXEC_REFUSED = 42

OMP_RELEASES = 'https://github.com/cybermonklabs/oh-my-pi/releases/download'
IMAGE_DEFAULTS = Path('/opt/legion/harness-defaults')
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


def open_executable(path):
    binary = os.fdopen(os.open(path, os.O_RDONLY | os.O_NONBLOCK), 'rb')
    info = os.fstat(binary.fileno())
    if stat.S_ISREG(info.st_mode) and info.st_size <= MAX_ARCHIVE_BYTES:
        return binary
    binary.close()
    raise ValueError('harness executable is no bounded regular file')


def executable_sha256(path):
    with open_executable(path) as binary:
        return hashlib.file_digest(binary, 'sha256').hexdigest()


def selection(tool, check_minimum=True, env=None):
    env = os.environ if env is None else env
    key = 'OMP' if tool == 'omp' else 'CLAUDE'
    version = env.get(f'LEGION_HARNESS_{key}_VERSION', '')
    digest = env.get(f'LEGION_HARNESS_{key}_SHA256', '')
    if tool == 'omp' and 'LEGION_HARNESS_OMP_VERSION' not in env and 'LEGION_HARNESS_OMP_SHA256' not in env:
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


class VerifiedExecRefusal(Exception):
    pass


def verify_version(binary, tool, version, digest):
    env = dict(os.environ, DISABLE_AUTOUPDATER='1')
    with sealed_executable(binary, tool, digest) as fd:
        try:
            output = subprocess.check_output([f'/proc/self/fd/{fd}', '--version'], text=True, env=env,
                                             timeout=20, pass_fds=(fd,), stderr=subprocess.PIPE).strip()
        except OSError as error:
            if error.errno in (errno.ENOEXEC, errno.ELIBBAD):
                raise VerifiedExecRefusal(str(error)) from error
            raise
    expected = version if tool == 'claude' else 'omp/' + version.split('-')[0]
    if output.split()[:1] != [expected]:
        raise ValueError(f'{tool} executable reports {output!r}, expected {expected!r}')


def cache_root():
    root = os.environ.get('LEGION_HARNESS_CACHE_DIR') or str(
        Path(os.environ.get('XDG_CACHE_HOME') or Path.home() / '.cache') / 'legion-harness')
    return Path(root).resolve()


def cached_executable(tool, version, digest):
    return cache_root() / tool / version / digest / tool


def prune_cache(root, keep, pinned=()):
    tool = keep.name
    preserve = {keep, *(cached_executable(*artifact) for artifact in pinned if artifact[0] == tool)}
    others = (path for path in (root / tool).glob(f'*/*/{tool}') if path not in preserve and path.is_file())
    ordered = sorted(others, key=lambda path: path.stat().st_mtime_ns, reverse=True)
    for expired in ordered[1 if len(preserve) == 1 else 0:]:
        expired.unlink()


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
                verify_version(received, tool, version, expected)
            received.replace(target)
    return target, version, actual, cache


class CacheServer(http.server.ThreadingHTTPServer):
    def artifacts(self):
        allowed = {}
        for name, default in (('LEGION_HARNESS_CONFIG_FILE', os.environ), ('LEGION_HARNESS_RETAIN_FILE', {})):
            file = os.environ.get(name)
            env = json.loads(Path(file).read_text()) if file else default
            if file and (not isinstance(env, dict) or any(not isinstance(value, str) for value in env.values())):
                raise ValueError('harness selection requires a JSON object of strings')
            for tool, key in (('omp', 'OMP'), ('claude', 'CLAUDE')):
                if f'LEGION_HARNESS_{key}_VERSION' in env or f'LEGION_HARNESS_{key}_SHA256' in env:
                    version, digest = selection(tool, check_minimum=False, env=env)
                    allowed[artifact_path(tool, version, digest)] = tool, version, digest
        if (IMAGE_DEFAULTS / 'runtime').is_file() and os.environ.get('LEGION_HARNESS_REQUIRE_ROLE_OMP') != '1':
            version, digest = selection('omp', check_minimum=False, env={})
            allowed[artifact_path('omp', version, digest)] = 'omp', version, digest
        return allowed

    def __init__(self, address):
        self.requests = threading.BoundedSemaphore(32)
        self.fills = {tool: threading.Lock() for tool in ('omp', 'claude')}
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
            try:
                if not self.server.artifacts():
                    raise ValueError('no configured harnesses')
                root = cache_root()
                root.mkdir(parents=True, exist_ok=True)
                with tempfile.TemporaryFile(dir=root) as probe:
                    probe.write(b'ready')
                    probe.flush()
            except (OSError, ValueError) as error:
                self.log_error('harness cache is not ready: %s', error)
                self.send_error(503, 'harness cache mounts unavailable')
                return
            self.send_response(204)
            self.end_headers()
            return
        with contextlib.ExitStack() as resources:
            try:
                selected = self.server.artifacts().get(self.path)
                if selected is None:
                    path, version, actual, cache = self.previous()
                    if path is None:
                        self.send_error(404)
                        return
                    binary = resources.enter_context(open_executable(path))
                else:
                    with self.server.fills[selected[0]]:
                        if self.path not in self.server.artifacts():
                            self.send_error(404)
                            return
                        path, version, actual, cache = resolve(*selected, verify=False)
                        binary = resources.enter_context(open_executable(path))
                        os.utime(path, None)
                        if cache == 'download':
                            prune_cache(cache_root(), path, self.server.artifacts().values())
            except FileNotFoundError:
                self.send_error(404)
                return
            except (OSError, ValueError, tarfile.TarError, LookupError) as error:
                self.log_error('harness cache fill failed: %s', error)
                self.send_error(502, 'configured harness artifact unavailable')
                return
            self.log_message('release=%s executable_sha256=%s cache=%s', version, actual, cache)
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


@contextlib.contextmanager
def sealed_executable(path, tool, digest):
    with os.fdopen(os.memfd_create('legion-harness-' + digest, os.MFD_ALLOW_SEALING), 'w+b') as binary:
        with open_executable(path) as source_file:
            while chunk := source_file.read(1024 * 1024):
                if binary.tell() + len(chunk) > MAX_ARCHIVE_BYTES:
                    raise ValueError(f'{tool} executable exceeds 512 MiB')
                binary.write(chunk)
        binary.flush()
        binary.seek(0)
        if hashlib.file_digest(binary, 'sha256').hexdigest() != digest:
            raise ValueError(f'{tool} executable changed before launch')
        os.fchmod(binary.fileno(), 0o555)
        fcntl.fcntl(binary.fileno(), fcntl.F_ADD_SEALS,
                    fcntl.F_SEAL_WRITE | fcntl.F_SEAL_GROW | fcntl.F_SEAL_SHRINK | fcntl.F_SEAL_SEAL)
        yield binary.fileno()


def exec_prepared(tool, version, digest, args):
    given = os.environ.pop('LEGION_HARNESS_PREPARED_FD')
    if not re.fullmatch('[0-9]+', given) or int(given) < 3:
        raise ValueError('prepared harness descriptor must be a decimal file descriptor of at least 3')
    fd = int(given)
    required = fcntl.F_SEAL_WRITE | fcntl.F_SEAL_GROW | fcntl.F_SEAL_SHRINK | fcntl.F_SEAL_SEAL
    if fcntl.fcntl(fd, fcntl.F_GET_SEALS) & required != required:
        raise ValueError('prepared harness executable is not sealed')
    info = os.fstat(fd)
    if not stat.S_ISREG(info.st_mode) or info.st_size > MAX_ARCHIVE_BYTES:
        raise ValueError('prepared harness executable is no bounded regular file')
    with os.fdopen(os.dup(fd), 'rb') as binary:
        binary.seek(0)
        actual = hashlib.file_digest(binary, 'sha256').hexdigest()
    if actual != digest:
        raise ValueError(f'prepared harness executable digest mismatch: received {actual}, selected {digest}')
    if tool == 'claude':
        os.environ['DISABLE_AUTOUPDATER'] = '1'
    print(f'legion harness {tool}: release={version} executable_sha256={actual} cache=prepared', file=sys.stderr)
    if args[:1] == ['--']:
        args.pop(0)
    os.set_inheritable(fd, False)
    os.execve(fd, [tool, *args], os.environ)


def main():
    if len(sys.argv) == 3 and sys.argv[1] == 'serve':
        serve(sys.argv[2])
        return
    if len(sys.argv) < 2 or sys.argv[1] not in ('omp', 'claude'):
        sys.exit('usage: harness-runtime.py {omp|claude} [--path|--verify|-- ARGS...]')
    tool, *args = sys.argv[1:]
    try:
        version, digest = selection(tool)
        if 'LEGION_HARNESS_PREPARED_FD' in os.environ and args not in (['--path'], ['--prepare-path'], ['--verify']):
            exec_prepared(tool, version, digest, args)
            return
        cache_url = os.environ.get('LEGION_HARNESS_CACHE_URL')
        path, version, digest, cache = resolve(tool, version, digest, cache_url,
                                               verify=args not in (['--prepare-path'], ['--verify']))
        print(f'legion harness {tool}: release={version} executable_sha256={digest} cache={cache}', file=sys.stderr)
        if args in (['--path'], ['--prepare-path']):
            print(path)
        elif args == ['--verify']:
            verify_version(path, tool, version, digest)
            print(f'legion harness verified: {tool} {version} {digest}')
        else:
            if args[:1] == ['--']:
                args.pop(0)
            if tool == 'claude':
                os.environ['DISABLE_AUTOUPDATER'] = '1'
            with sealed_executable(path, tool, digest) as fd:
                os.execve(fd, [str(path), *args], os.environ)
    except VerifiedExecRefusal as error:
        print(f'legion harness {tool}: {error}', file=sys.stderr)
        sys.exit(KERNEL_EXEC_REFUSED if args == ['--verify'] else 1)
    except (OSError, ValueError, tarfile.TarError, LookupError, subprocess.SubprocessError) as error:
        sys.exit(f'legion harness {tool}: {error}')


if __name__ == '__main__':
    main()
