import importlib.util
import io
from pathlib import Path
import tarfile
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch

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
