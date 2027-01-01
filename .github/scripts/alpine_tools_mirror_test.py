from contextlib import redirect_stderr, redirect_stdout
from http.client import HTTPResponse
import importlib.util
import io
import json
from pathlib import Path
from socket import EAI_AGAIN, gaierror
from ssl import SSLCertVerificationError
import subprocess
import tarfile
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch
from urllib.error import URLError

SPEC = importlib.util.spec_from_file_location('mirror', Path(__file__).with_name('alpine-tools-mirror.py'))
mirror = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(mirror)


class AlpineToolsMirrorTest(unittest.TestCase):
    def test_archive_file_is_accepted_only_with_the_pinned_digest(self):
        contents = b'locked apk'
        digest = mirror.sha(contents)
        with TemporaryDirectory() as temporary, patch.object(mirror.time, 'sleep'):
            archive = Path(temporary) / 'mirror.tgz'
            for data in (b'wrong bytes', contents):
                with tarfile.open(archive, 'w:gz') as bundle:
                    member = tarfile.TarInfo(f'files/{digest}')
                    member.size = len(data)
                    bundle.addfile(member, io.BytesIO(data))
                with patch.object(mirror, 'request', return_value=(404, {}, b'')) as cdn:
                    if data == contents:
                        self.assertEqual(mirror.get_apk('https://cdn.example', '/git.apk', digest, archive), contents)
                    else:
                        with self.assertRaisesRegex(ValueError, 'archive has invalid bytes'):
                            mirror.get_apk('https://cdn.example', '/git.apk', digest, archive)
                    self.assertEqual(cdn.call_count, 3)


APK = b'locked apk'
DIGEST = '68b8f43cbc55fd25173a34cca061b55104226eeb756a9c93f3cb17f135255bc9'
REGISTRY = 'https://registry.example/v2/tools'
PIN = ('x86_64/git.apk', '/git.apk', DIGEST)
BLOB = f'{REGISTRY}/blobs/sha256:{DIGEST}'
MANIFEST = f'{REGISTRY}/manifests/alpine-test'


class AlpineMirrorRegressions(unittest.TestCase):
    def run_registry_check(self, blob_replies, *, sleep=None):
        replies = iter(blob_replies)
        urls = []

        def request(url, *, token, media=''):
            self.assertEqual(token, 'test-pull-token')
            urls.append(url)
            if url == BLOB:
                reply = next(replies)
                if isinstance(reply, Exception):
                    raise reply
                return reply, {}, APK if reply == 200 else b''
            self.assertEqual(url, MANIFEST)
            self.assertEqual(media, 'application/vnd.oci.image.manifest.v1+json')
            return 200, {}, json.dumps({'layers': [{'digest': f'sha256:{DIGEST}'}]}).encode()

        diagnostic = io.StringIO()
        with (patch.object(mirror, 'request', side_effect=request),
              patch.object(mirror.time, 'sleep', side_effect=sleep)):
            with redirect_stderr(diagnostic), redirect_stdout(io.StringIO()):
                result = mirror.check(REGISTRY, 'test-pull-token', 'alpine-test', [PIN])
        return result, urls, diagnostic.getvalue()

    def test_check_recovers_transient_blob_read_before_verifying_bytes(self):
        failures = (503, 429, 408, TimeoutError('read timed out'),
                    URLError(gaierror(EAI_AGAIN, 'temporary DNS failure')))
        for failure in failures:
            with self.subTest(failure=failure):
                result, urls, diagnostic = self.run_registry_check([failure, 200])
                self.assertEqual(result, 0, diagnostic)
                self.assertEqual(urls, [BLOB, BLOB, MANIFEST])

    def test_check_recovers_after_three_second_registry_outage(self):
        for failure in (503, ConnectionResetError('registry reset the connection')):
            with self.subTest(failure=failure):
                elapsed = 0

                def advance_clock(seconds):
                    nonlocal elapsed
                    elapsed += seconds

                def replies():
                    while elapsed < 3:
                        yield failure
                    yield 200

                result, urls, diagnostic = self.run_registry_check(replies(), sleep=advance_clock)
                self.assertEqual(result, 0, diagnostic)
                self.assertEqual(urls, [BLOB, BLOB, MANIFEST])

    def test_check_refuses_a_missing_blob_on_its_first_response(self):
        result, urls, diagnostic = self.run_registry_check([404, 200])
        self.assertEqual(result, 1)
        self.assertEqual(urls, [BLOB])
        self.assertIn('missing or invalid mirror copy', diagnostic)
        self.assertIn(DIGEST, diagnostic)

    def test_check_does_not_repeat_a_permanent_registry_failure(self):
        failures = (501, URLError(SSLCertVerificationError('certificate verify failed')))
        for failure in failures:
            with self.subTest(failure=failure):
                result, urls, diagnostic = self.run_registry_check([failure, 200])
                self.assertEqual(result, 1)
                self.assertEqual(urls, [BLOB])
                self.assertIn('could not read', diagnostic)

    def test_check_reports_persistent_registry_error_without_calling_it_missing(self):
        result, urls, diagnostic = self.run_registry_check([503, 503, 200])
        self.assertEqual(result, 1)
        self.assertEqual(urls, [BLOB, BLOB])
        self.assertIn('could not read', diagnostic)
        self.assertIn('503', diagnostic)
        self.assertNotIn('missing or invalid mirror copy', diagnostic)

    def test_registry_token_error_reports_why_the_helper_failed(self):
        detail = 'the pull token request answered no .token this run could read'
        error = subprocess.CalledProcessError(1, ['bash'], output=detail + '\n')
        with patch.object(mirror.subprocess, 'check_output', side_effect=error):
            with self.assertRaisesRegex(ValueError, 'pull token request answered no'):
                mirror.registry_helper('ci_tools_ghcr_token 20')

    def test_lock_refuses_a_missing_strace_package_set(self):
        document = {
            'release': 'v3.22',
            'packages': {'git': {'version': '1.0', 'x86_64': DIGEST, 'aarch64': DIGEST}},
        }
        with TemporaryDirectory() as temporary:
            lock = Path(temporary) / 'alpine-tools.lock.json'
            lock.write_text(json.dumps(document))
            with self.assertRaisesRegex(ValueError, 'strace_packages'):
                mirror.read_lock(lock)

    def test_cut_off_cdn_body_recovers_from_the_verified_archive(self):
        class ShortBodySocket:
            def makefile(self, _mode):
                return io.BytesIO(b'HTTP/1.1 200 OK\r\nContent-Length: 500\r\n\r\ncut off')

        def open_short_response(*_args, **_kwargs):
            response = HTTPResponse(ShortBodySocket())
            response.begin()
            return response

        with TemporaryDirectory() as temporary, patch.object(mirror.time, 'sleep'):
            archive = Path(temporary) / 'recovery.tgz'
            with tarfile.open(archive, 'w:gz') as bundle:
                member = tarfile.TarInfo(f'files/{DIGEST}')
                member.size = len(APK)
                bundle.addfile(member, io.BytesIO(APK))
            with patch.object(mirror, 'build_opener') as build_opener:
                build_opener.return_value.open.side_effect = open_short_response
                self.assertEqual(mirror.get_apk('https://cdn.example', '/git.apk', DIGEST, archive), APK)
