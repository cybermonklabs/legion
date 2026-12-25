import io
import tarfile
import tempfile
import unittest
from pathlib import Path

from inventory import check_layer


class InventoryTest(unittest.TestCase):
    def test_checks_every_packaged_path(self):
        root = "opt/legion/pi-envoy/"
        hook = "opt/legion/githooks/pre-push"
        bunx = "usr/local/bin/bunx"
        expected = {hook, root + "dist/envoy.js", "usr/local/bin/bun", bunx}
        cases = (
            ("missing", expected - {root + "dist/envoy.js"}, "missing: .*envoy.js"),
            ("stray", expected | {root + "extra.js"}, "unexpected: .*extra.js"),
            ("inert hook", expected, "not executable: .*pre-push"),
            ("dangling bunx", expected, "must link to bun"),
            ("exact", expected, None),
        )
        for name, paths, error in cases:
            with self.subTest(name=name), tempfile.TemporaryDirectory() as tmp:
                layer = Path(tmp) / "layer.tar.gz"
                with tarfile.open(layer, "w:gz") as archive:
                    for path in paths:
                        member = tarfile.TarInfo("./" + path)
                        member.mode = 0o755 if path in {hook, "usr/local/bin/bun"} else 0o644
                        if path == hook and name == "inert hook":
                            member.mode = 0o644
                        if path == bunx:
                            member.type = tarfile.SYMTYPE
                            member.linkname = "missing" if name == "dangling bunx" else "bun"
                            archive.addfile(member)
                            continue
                        member.size = 1
                        archive.addfile(member, io.BytesIO(b"x"))
                with layer.open("rb") as stream:
                    if error:
                        with self.assertRaisesRegex(ValueError, error):
                            check_layer(stream, expected)
                    else:
                        self.assertEqual(check_layer(stream, expected), sorted(expected))


if __name__ == "__main__":
    unittest.main()
