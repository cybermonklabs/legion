#!/usr/bin/env python3
import argparse
from concurrent.futures import ThreadPoolExecutor
from http.client import HTTPException, IncompleteRead
import json
import os
from pathlib import Path
import re
from socket import EAI_AGAIN, gaierror
from ssl import SSLEOFError
import subprocess
import sys
import tarfile
import time
from urllib.error import HTTPError, URLError
from urllib.parse import urljoin, urlsplit
from urllib.request import HTTPRedirectHandler, Request, build_opener

SCRIPT_DIR = Path(__file__).resolve().parent
sys.path.append(str(SCRIPT_DIR))
from mirror_digest import DigestMismatch, sha256 as sha, verify_digest

LOCK = SCRIPT_DIR.parent.parent / 'bazel/tools/alpine-tools.lock.json'
MIRROR_INPUTS = (
    'bazel/tools/alpine-tools.lock.json',
    'bazel/tools/alpine_tools.bzl',
    'bazel/tools/prepush_strace.bzl',
    '.github/ci-tools.yaml',
    '.github/scripts/ci-tools.sh',
    'bazel/ci_tools.bzl',
    '.github/scripts/alpine-tools-mirror.py',
    '.github/scripts/mirror_digest.py',
    '.github/workflows/alpine-tools-mirror.yaml',
)
MANIFEST = 'application/vnd.oci.image.manifest.v1+json'
CONFIG = 'application/vnd.oci.image.config.v1+json'
LAYER = 'application/vnd.oci.image.layer.v1.tar+gzip'
APK_SOURCE = re.compile(
    rb'https?://(?:dl[-.a-z0-9]*\.alpinelinux\.org\b|[^/\s"\']+(?:/[^/\s"\']+)*/alpine(?:linux)?(?:/|(?=$|[\s"\'])))'
    rb'|/alpine/[^\s"\']+/(?:main|community)/',
    re.IGNORECASE,
)
MIRRORED_SOURCES = {
    'bazel/tools/alpine_tools.bzl': {
        b'cdn = rctx.getenv("LEGION_ALPINE_CDN", "https://dl-cdn.' b'alpinelinux.org")',
        b'apk = "%s/alpine/' b'%s/main/%s/%s-%s.apk" % (cdn, release, arch, name, entry["version"])',
    },
    '.github/scripts/alpine-tools-mirror.py': {
        b"cdn = os.getenv('LEGION_ALPINE_CDN', 'https://dl-cdn." b"alpinelinux.org')",
        b"pins.append((f'{arch}/{apk}', f'/alpine/" b"{release}/main/{arch}/{apk}',",
    },
}


class BlobRedirect(HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        if req.get_method() in ('GET', 'HEAD') and urlsplit(newurl).scheme == 'https':
            return Request(newurl, method=req.get_method())
        return None


def registry_helper(command):
    try:
        return subprocess.check_output(
            ['bash', '-c', 'set -e; source "$1"; ' + command, 'bash', str(SCRIPT_DIR / 'ci-tools.sh')],
            text=True,
        ).strip()
    except subprocess.CalledProcessError as error:
        detail = (error.stdout or '').strip()
        if not detail:
            detail = f'exit {error.returncode}'
        raise ValueError(f'registry helper failed: {detail}') from None


def read_lock(path):
    raw = path.read_bytes()
    lock = json.loads(raw)
    if not isinstance(lock, dict):
        raise ValueError('the lock must be a JSON object')
    unknown = lock.keys() - {'comment', 'release', 'packages', 'strace_packages'}
    if unknown:
        raise ValueError(f'unknown top-level lock field: {", ".join(sorted(unknown))}')
    release = lock['release']
    packages = lock['packages']
    if not packages:
        raise ValueError('UNKNOWN: lock contains zero package digests')
    strace_packages = lock.get('strace_packages')
    if not strace_packages:
        raise ValueError('UNKNOWN: strace_packages contains zero package digests')
    if packages.keys() & strace_packages.keys():
        raise ValueError('an Alpine package appears in both package sets')
    packages = packages | strace_packages
    pins = []
    for name in sorted(packages, key=lambda name: (name != 'musl', name)):
        entry = packages[name]
        for arch in ('x86_64', 'aarch64'):
            digest = entry[arch]
            if not re.fullmatch('[0-9a-f]{64}', digest):
                raise ValueError(f'invalid sha256 for {name} {arch}')
            apk = f'{name}-{entry["version"]}.apk'
            pins.append((f'{arch}/{apk}', f'/alpine/{release}/main/{arch}/{apk}',
                         digest))
    return f'alpine-tools-{sha(raw)}', pins


def request(url, *, token='', method='GET', data=None, media=''):
    headers = {'Authorization': 'Bearer ' + token} if token else {}
    if media:
        headers['Accept' if method == 'GET' else 'Content-Type'] = media
    try:
        with build_opener(BlobRedirect()).open(Request(url, data, headers, method=method), timeout=20) as response:
            return response.status, response.headers, response.read()
    except HTTPError as error:
        with error:
            return error.code, error.headers, b''


class RegistryReadError(ValueError):
    pass


def read_registry(url, *, token, media=''):
    for attempt in range(2):
        try:
            response = request(url, token=token, media=media)
        except (OSError, HTTPException) as error:
            detail = str(error)
            cause = error.reason if isinstance(error, URLError) else error
            if not (
                isinstance(cause, (ConnectionError, IncompleteRead, SSLEOFError, TimeoutError))
                or (isinstance(cause, gaierror) and cause.errno == EAI_AGAIN)
            ):
                break
        else:
            status = response[0]
            if status in (200, 404):
                return response
            detail = f'HTTP {status}'
            if status not in (408, 429, 500, 502, 503, 504):
                break
        if attempt == 0:
            time.sleep(5)
    raise RegistryReadError(f'could not read {url}: {detail}')


def require(actual, expected, context):
    if actual != expected:
        raise ValueError(f'{context}: HTTP {actual}, expected {expected}')


def upload_blob(registry, token, data, digest):
    status, headers, _ = request(f'{registry}/blobs/uploads/', token=token, method='POST', data=b'')
    require(status, 202, f'POST {registry}/blobs/uploads/')
    location = urljoin(registry + '/', headers['Location'])
    start, target = urlsplit(registry), urlsplit(location)
    if (start.scheme, start.netloc) != (target.scheme, target.netloc):
        raise ValueError('registry returned an upload URL on a different origin')
    separator = '&' if target.query else '?'
    status, _, _ = request(f'{location}{separator}digest=sha256:{digest}', token=token,
                           method='PUT', data=data, media='application/octet-stream')
    require(status, 201, f'upload of sha256:{digest}')


def get_apk(cdn, path, digest, archive):
    status = 0
    for attempt in range(3):
        try:
            status, _, data = request(cdn + path)
            if status == 200:
                verify_digest(data, digest)
                return data
        except (OSError, HTTPException):
            status = 0
        except DigestMismatch:
            pass
        if attempt < 2:
            time.sleep(attempt + 1)
    if archive is not None:
        with tarfile.open(archive, mode='r:gz') as bundle:
            try:
                member = bundle.getmember(f'files/{digest}')
            except KeyError:
                member = None
            if member is not None and member.isfile():
                with bundle.extractfile(member) as apk:
                    data = apk.read()
                try:
                    verify_digest(data, digest)
                except DigestMismatch:
                    raise ValueError(f'{path}: archive has invalid bytes for sha256:{digest}') from None
                return data
        raise ValueError(f'{path}: CDN returned HTTP {status:03d} and archive has no file for sha256:{digest}')
    raise ValueError(f'{path}: Alpine CDN did not serve sha256:{digest} (HTTP {status:03d})')


def descriptor(media, digest, size):
    return {'mediaType': media, 'digest': f'sha256:{digest}', 'size': size}


def publish(registry, tag, pins, pull_token, cdn, archive):
    push_token = registry_helper('ci_tools_ghcr_token 20 pull,push "${GITHUB_ACTOR:?}:${GITHUB_TOKEN:?}"')
    layers = []
    for title, path, digest in pins:
        status, headers, _ = request(f'{registry}/blobs/sha256:{digest}', token=pull_token, method='HEAD')
        if status == 404:
            data = get_apk(cdn, path, digest, archive)
            upload_blob(registry, push_token, data, digest)
            size = len(data)
        else:
            require(status, 200, title)
            size = int(headers['Content-Length'])
        layer = descriptor(LAYER, digest, size)
        layer['annotations'] = {'org.opencontainers.image.title': title}
        layers.append(layer)
        print(f'{title} sha256:{digest} {"uploaded" if status == 404 else "already stored"}', flush=True)
    config = json.dumps({'architecture': 'amd64', 'os': 'linux',
                         'rootfs': {'type': 'layers', 'diff_ids': [layer['digest'] for layer in layers]}}).encode()
    config_digest = sha(config)
    upload_blob(registry, push_token, config, config_digest)
    manifest = json.dumps({'schemaVersion': 2, 'mediaType': MANIFEST,
                           'config': descriptor(CONFIG, config_digest, len(config)), 'layers': layers}).encode()
    status, _, _ = request(f'{registry}/manifests/{tag}', token=push_token,
                           method='PUT', data=manifest, media=MANIFEST)
    require(status, 201, f'publishing {tag}')
    print(f'{tag} references {len(layers)} APKs', flush=True)


def check(registry, token, tag, pins):
    def check_blob(pin):
        title, _, digest = pin
        try:
            status, _, data = read_registry(f'{registry}/blobs/sha256:{digest}', token=token)
        except RegistryReadError as error:
            print(f'::error file=bazel/tools/alpine-tools.lock.json::{title}: {error}', file=sys.stderr)
            return False
        match = status == 200 and sha(data) == digest
        if not match:
            print('::error file=bazel/tools/alpine-tools.lock.json::'
                  f'missing or invalid mirror copy for {title} sha256:{digest}. '
                  'Run Publish Alpine tools mirror with the commit that contains this lock.', file=sys.stderr)
        print(f'{title} sha256:{digest} HTTP {status} SHA-256 {"match" if match else "unverified"}', flush=True)
        return match

    with ThreadPoolExecutor(max_workers=8) as executor:
        matched = sum(executor.map(check_blob, pins))
    print(f'{matched}/{len(pins)} blobs returned 200 and matched SHA-256', flush=True)
    if matched != len(pins):
        return 1
    status, _, data = read_registry(f'{registry}/manifests/{tag}', token=token, media=MANIFEST)
    if status == 404:
        raise ValueError(f'{tag} is missing. Run Publish Alpine tools mirror with the commit that contains this lock.')
    actual = {layer['digest'] for layer in json.loads(data)['layers']}
    if actual != {'sha256:' + digest for _, _, digest in pins}:
        raise ValueError(f'{tag} does not reference all pinned APKs. '
                         'Run Publish Alpine tools mirror with the commit that contains this lock.')
    print(f'{tag} retains all {matched} APKs')
    return 0


def check_sources(root, base):
    changed = subprocess.check_output(
        ['git', 'diff', '--name-only', '-z', '--diff-filter=ACMRT', base, 'HEAD', '--'], cwd=root,
    )
    missing = False
    for path in changed.rstrip(b'\0').split(b'\0') if changed else []:
        name = os.fsdecode(path)
        source = root / name
        if source.suffix in ('.md', '.mdx', '.rst') or source.is_symlink():
            continue
        with source.open('rb') as handle:
            if b'\0' in handle.peek(8192):
                continue
            allowed = MIRRORED_SOURCES.get(name, ())
            for line_number, line in enumerate(handle, 1):
                if APK_SOURCE.search(line) and line.strip() not in allowed:
                    print(f'::error file={name},line={line_number}::'
                          'fetch pinned Alpine APKs through the shared mirror downloader', file=sys.stderr)
                    missing = True
    return int(missing)


def main():
    parser = argparse.ArgumentParser(description='Publish or verify the digest-addressed Alpine APK mirror.')
    parser.add_argument('action', choices=('publish', 'check', 'check-sources', 'check-ci'))
    parser.add_argument('--lock', type=Path, default=LOCK)
    parser.add_argument('--archive', type=Path, help='Fallback tar.gz with raw APKs at files/<sha256>.')
    parser.add_argument('--base', help='Comparison commit for check-sources or check-ci.')
    args = parser.parse_args()
    try:
        if args.action in ('check-sources', 'check-ci'):
            if not args.base or not re.fullmatch('[0-9a-f]{40}', args.base):
                parser.error(f'{args.action} requires the full --base commit SHA')
            root = LOCK.parent.parent.parent
            result = check_sources(root, args.base)
            if result or args.action == 'check-sources':
                return result
            changed = subprocess.check_output(
                ['git', 'diff', '--name-only', args.base, 'HEAD', '--', *MIRROR_INPUTS], cwd=root,
            )
            if not changed:
                return 0
        tag, pins = read_lock(args.lock)
        registry = registry_helper('ci_tools_registry_url')
        token = registry_helper('ci_tools_ghcr_token 20')
        if args.action == 'publish':
            cdn = os.getenv('LEGION_ALPINE_CDN', 'https://dl-cdn.alpinelinux.org')
            publish(registry, tag, pins, token, cdn, args.archive)
            return 0
        return check(registry, token, tag, pins)
    except (ValueError, OSError, HTTPException, KeyError, TypeError, tarfile.TarError, subprocess.CalledProcessError) as error:
        print(f'::error file=bazel/tools/alpine-tools.lock.json::{error}', file=sys.stderr)
        return 1


if __name__ == '__main__':
    sys.exit(main())
