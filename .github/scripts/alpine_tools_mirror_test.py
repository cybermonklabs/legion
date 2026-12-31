from contextlib import redirect_stderr, redirect_stdout
import importlib.util
import io
import json
from pathlib import Path
import tarfile
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch

SPEC = importlib.util.spec_from_file_location('mirror', Path(__file__).with_name('alpine-tools-mirror.py'))
mirror = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(mirror)


class AlpineToolsMirrorTest(unittest.TestCase):
    def test_check_rejects_one_missing_or_corrupt_blob(self):
        amd, arm = b'amd64 apk', b'arm64 apk'
        amd_digest, arm_digest = mirror.sha(amd), mirror.sha(arm)
        pins = [('x86_64/git.apk', '/amd', amd_digest, 7), ('aarch64/git.apk', '/arm', arm_digest, 8)]
        registry = 'https://registry.example/v2/ci'
        body = json.dumps({'layers': [{'digest': 'sha256:' + arm_digest},
                                      {'digest': 'sha256:' + amd_digest}]}).encode()
        replies = {f'/blobs/sha256:{mirror.ABSENT}': (404, {}, b''),
                   f'/blobs/sha256:{amd_digest}': (200, {}, amd),
                   '/manifests/tag': (200, {}, body)}
        for status, data, expected in [(404, b'', 1), (200, b'invalid arm64 apk', 1), (200, arm, 0)]:
            with self.subTest(status=status, data=data):
                replies[f'/blobs/sha256:{arm_digest}'] = (status, {}, data)
                stderr, stdout = io.StringIO(), io.StringIO()
                with patch.object(mirror, 'request', side_effect=lambda url, **_: replies[url.removeprefix(registry)]), \
                     redirect_stderr(stderr), redirect_stdout(stdout):
                    self.assertEqual(mirror.check(registry, 'anonymous token', 'tag', pins), expected)
                self.assertIn('HTTP 404 (expected 404)', stdout.getvalue())
                if expected:
                    self.assertIn('1/2 blobs', stdout.getvalue())
                    self.assertIn('alpine-tools.lock.json,line=8', stderr.getvalue())
                else:
                    self.assertIn('2/2 blobs', stdout.getvalue())
                    self.assertIn('tag retains all 2 APKs', stdout.getvalue())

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

    def test_empty_lock_is_unknown(self):
        with TemporaryDirectory() as temporary:
            lock = Path(temporary) / 'lock.json'
            lock.write_text('{"release":"v3.22","packages":{}}')
            with self.assertRaisesRegex(ValueError, 'UNKNOWN: lock contains zero'):
                mirror.read_lock(lock)

    def test_unknown_top_level_lock_field_is_rejected(self):
        with TemporaryDirectory() as temporary:
            lock_path = Path(temporary) / 'lock.json'
            pin = {'version': '1-r0', 'x86_64': '1' * 64, 'aarch64': '2' * 64}
            lock = {'release': 'v3.22', 'packages': {'musl': pin}}
            for field, value in [('other_packages', {'other': pin}), ('unexpected', True)]:
                with self.subTest(field=field):
                    lock_path.write_text(json.dumps({**lock, field: value}))
                    with self.assertRaisesRegex(ValueError, f'unknown top-level lock field.*{field}'):
                        mirror.read_lock(lock_path)

    def test_direct_alpine_downloads_are_refused_with_source_lines(self):
        with TemporaryDirectory() as temporary:
            root = Path(temporary)
            source = root / 'download.sh'
            source.write_text('curl https://example.org/tool.zip\n'
                              'curl https://dl-cdn.' 'alpinelinux.org/' 'alpine/v3.22/main/arm/tool.apk\n'
                              'curl https://mirror.example/' 'alpine/v3.22/main/arm/other.apk\n')
            stderr = io.StringIO()
            with patch.object(mirror.subprocess, 'check_output', return_value=b'download.sh\0'), redirect_stderr(stderr):
                self.assertEqual(mirror.check_sources(root, 'a' * 40), 1)
            self.assertNotIn('line=1', stderr.getvalue())
            self.assertIn('file=download.sh,line=2', stderr.getvalue())
            self.assertIn('file=download.sh,line=3', stderr.getvalue())
