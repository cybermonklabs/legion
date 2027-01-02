import io
import json
import re
import tarfile
import tempfile
import unittest
from pathlib import Path

from inventory import check_layer

HERE = Path(__file__).absolute().parent
LISTING = HERE.parents[2] / ".github" / "legion-cli.json"


def layer_of(path, mode):
    stream = io.BytesIO()
    with tarfile.open(fileobj=stream, mode="w:gz") as archive:
        member = tarfile.TarInfo("./" + path)
        member.mode = mode
        member.size = 1
        archive.addfile(member, io.BytesIO(b"x"))
    stream.seek(0)
    return stream


class InventoryTest(unittest.TestCase):
    def test_checks_every_packaged_path(self):
        root = "opt/legion/pi-envoy/"
        wrapper = "opt/legion/bin/git"
        bunx = "usr/local/bin/bunx"
        codex = "opt/legion/codex/bin/codex"
        host = "opt/legion/codex/bin/codex-code-mode-host"
        dispatch = "opt/legion/codex-envoy/bin/dispatch"
        pi_dispatch = "opt/legion/pi-dispatch/bin/dispatch"
        executable = {wrapper, "usr/local/bin/bun", codex, host, dispatch, pi_dispatch}
        expected = executable | {root + "dist/envoy.js", bunx}
        cases = (
            ("missing", expected - {root + "dist/envoy.js"}, "missing: .*envoy.js"),
            ("stray", expected | {root + "extra.js"}, "unexpected: .*extra.js"),
            ("stray directory", expected, "unexpected: .*extra-dir"),
            ("inert wrapper", expected, "not executable: .*opt/legion/bin/git"),
            ("inert Codex", expected, "not executable: .*codex/bin/codex"),
            ("inert code mode host", expected, "not executable: .*codex-code-mode-host"),
            ("inert Codex Dispatch", expected, "not executable: .*codex-envoy/bin/dispatch"),
            ("inert Pi Dispatch", expected, "not executable: .*pi-dispatch/bin/dispatch"),
            ("dangling bunx", expected, "must link to bun"),
            ("exact", expected, None),
        )
        for name, paths, error in cases:
            with self.subTest(name=name), tempfile.TemporaryDirectory() as tmp:
                layer = Path(tmp) / "layer.tar.gz"
                with tarfile.open(layer, "w:gz") as archive:
                    if name == "stray directory":
                        directory = tarfile.TarInfo("./" + root + "extra-dir")
                        directory.type = tarfile.DIRTYPE
                        directory.mode = 0o755
                        archive.addfile(directory)
                    for path in paths:
                        member = tarfile.TarInfo("./" + path)
                        member.mode = 0o755 if path in executable else 0o644
                        if (name, path) in {
                            ("inert wrapper", wrapper),
                            ("inert Codex", codex),
                            ("inert code mode host", host),
                            ("inert Codex Dispatch", dispatch),
                            ("inert Pi Dispatch", pi_dispatch),
                        }:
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

    def test_fixed_list_holds_each_listed_command_where_the_image_installs_it(self):
        fixed = set((HERE / "inventory.txt").read_text().splitlines())
        plugins = {path.split("/")[2] for path in fixed if path.startswith("opt/legion/")}
        want = set()
        for name, entry in json.loads(LISTING.read_text())["binaries"].items():
            if entry["image"]:
                want.add(f"opt/legion/bin/{name}")
            want |= {f"opt/legion/{plugin}/bin/{name}" for plugin in entry["plugins"] if plugin in plugins}
        self.assertIn("opt/legion/bin/dispatch", want)
        self.assertEqual(sorted(want - fixed), [])
        self.assertEqual(sorted(path for path in fixed if path.endswith("/dist/dispatch.js")), [])
        for path in sorted(want):
            with self.subTest(path=path):
                with self.assertRaisesRegex(ValueError, f"not executable: {re.escape(path)}$"):
                    check_layer(layer_of(path, 0o644), {path})
                self.assertEqual(check_layer(layer_of(path, 0o755), {path}), [path])


if __name__ == "__main__":
    unittest.main()
