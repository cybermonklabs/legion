"""Consumer controls for the shared checkout publisher and its refusal diagnostics."""

import hashlib
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest


PUBLISHER = Path(__file__).with_name("bun-checkout.sh").resolve()


class BunCheckoutTest(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory(
            prefix="bun-checkout-", dir=os.environ.get("TEST_TMPDIR") or os.environ.get("TMPDIR"),
        )
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.source = self.root / "source"
        self.checkout = self.root / "checkout"
        self.install = self.root / "install"
        self.members = ["node_modules", "packages/declared/node_modules"]
        self.payload = "node_modules/fixture/value.js"
        self.original = b"export const value = 'declared';\n"
        for root in (self.source, self.checkout):
            (root / "packages/declared").mkdir(parents=True)
            (root / "packages/undeclared").mkdir()
        (self.source / self.payload).parent.mkdir(parents=True)
        (self.source / self.payload).write_bytes(self.original)
        (self.source / "node_modules/.bin").mkdir()
        (self.source / "node_modules/.bin/fixture").symlink_to("../fixture/value.js")
        (self.source / self.payload).chmod(0o644)
        (self.source / self.members[1]).mkdir()
        (self.source / self.members[1] / "fixture").symlink_to("../../../node_modules/fixture")
        self.install.mkdir()
        self.archive = self.install / "install.tar"
        self.archive.write_bytes(self.archive_of(self.source))
        (self.install / "install.sha256").write_text(hashlib.sha256(self.archive.read_bytes()).hexdigest() + "\n")
        (self.install / "members.txt").write_text("\n".join(self.members) + "\n")
        (self.install / "workspaces.txt").write_text("packages/declared\npackages/undeclared\n")

    def archive_of(self, root):
        result = subprocess.run(
            ["bash", str(PUBLISHER), "archive", str(root), "-", *self.members],
            capture_output=True, timeout=30, check=True,
        )
        return result.stdout

    def publish(self):
        return subprocess.run(
            ["bash", str(PUBLISHER), "publish", str(self.archive), str(self.checkout)],
            capture_output=True, text=True, timeout=30,
        )

    def populate(self):
        result = self.publish()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, "")
        self.assertEqual(self.archive_of(self.checkout), self.archive.read_bytes())

    def refusal(self):
        before = self.archive_of(self.checkout)
        result = self.publish()
        self.assertEqual(result.returncode, 2, result.stderr)
        self.assertEqual(result.stdout, "")
        self.assertEqual(self.archive_of(self.checkout), before)
        self.assertLess(len(result.stderr), 8192)
        prefix = "bun-checkout.sh: first difference "
        records = [json.loads(line.removeprefix(prefix)) for line in result.stderr.splitlines() if line.startswith(prefix)]
        self.assertEqual(len(records), 1, result.stderr)
        return records[0], result.stderr

    def test_publishes_missing_members_then_verifies_the_same_archive(self):
        self.populate()
        self.populate()

    def test_changed_bytes_refuse_with_hashes_without_repairing_or_printing_contents(self):
        self.populate()
        changed = b"private changed bytes must not appear in diagnostics\n"
        (self.checkout / self.payload).write_bytes(changed)
        difference, stderr = self.refusal()
        self.assertEqual(difference["expected"]["path"], self.payload)
        self.assertEqual(difference["actual"]["path"], self.payload)
        self.assertEqual(difference["expected"]["type"], "file")
        self.assertEqual(difference["expected"]["sha256"], hashlib.sha256(self.original).hexdigest())
        self.assertEqual(difference["actual"]["sha256"], hashlib.sha256(changed).hexdigest())
        self.assertNotIn(changed.decode().strip(), stderr)

    def test_changed_entry_type_refuses_with_the_original_install_untouched(self):
        self.populate()
        path = self.checkout / self.payload
        path.unlink()
        path.symlink_to("/private/unread-target")
        difference, stderr = self.refusal()
        self.assertEqual(difference["expected"]["type"], "file")
        self.assertEqual(difference["actual"]["type"], "symlink")
        self.assertEqual(difference["actual"]["link_sha256"], hashlib.sha256(b"/private/unread-target").hexdigest())
        self.assertNotIn("/private/unread-target", stderr)
        self.assertEqual(os.readlink(path), "/private/unread-target")

    def test_changed_link_target_refuses_without_printing_the_target(self):
        self.populate()
        path = self.checkout / "node_modules/.bin/fixture"
        path.unlink()
        path.symlink_to("/private/another-target")
        difference, stderr = self.refusal()
        self.assertEqual(difference["expected"]["type"], "symlink")
        self.assertEqual(difference["actual"]["type"], "symlink")
        self.assertNotEqual(difference["expected"]["link_sha256"], difference["actual"]["link_sha256"])
        self.assertNotIn("/private/another-target", stderr)

    def test_changed_executable_mode_refuses_without_changing_it(self):
        self.populate()
        path = self.checkout / self.payload
        path.chmod(0o755)
        difference, _ = self.refusal()
        self.assertEqual(difference["expected"]["mode"], "0o644")
        self.assertEqual(difference["actual"]["mode"], "0o755")

    def test_extra_entry_refuses_without_removing_it(self):
        self.populate()
        (self.checkout / "node_modules/extra").write_bytes(b"extra dependency")
        difference, _ = self.refusal()
        self.assertEqual(difference["actual"]["path"], "node_modules/extra")

    def test_undeclared_workspace_install_refuses_without_touching_it(self):
        self.populate()
        path = self.checkout / "packages/undeclared/node_modules"
        path.mkdir()
        (path / "marker").write_bytes(b"leave untouched")
        result = self.publish()
        self.assertEqual(result.returncode, 2, result.stderr)
        self.assertEqual(result.stdout, "")
        self.assertEqual((path / "marker").read_bytes(), b"leave untouched")
        self.assertEqual(self.archive_of(self.checkout), self.archive.read_bytes())


if __name__ == "__main__":
    unittest.main()
