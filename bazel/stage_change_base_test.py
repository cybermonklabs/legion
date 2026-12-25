import importlib.util
import json
import os
import subprocess
import tarfile
import tempfile
import unittest
from pathlib import Path
from unittest import mock


SPEC = importlib.util.spec_from_file_location("stage_change_base", Path(__file__).with_name("stage-change-base.py"))
staging = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(staging)


class StageChangeBaseTest(unittest.TestCase):
    def setUp(self):
        self.scratch = tempfile.TemporaryDirectory()
        self.addCleanup(self.scratch.cleanup)
        self.root = Path(self.scratch.name) / "checkout"
        self.root.mkdir()
        self.env = os.environ.copy()
        self.env.update(GIT_AUTHOR_NAME="fixture", GIT_AUTHOR_EMAIL="fixture@example.invalid",
                        GIT_COMMITTER_NAME="fixture", GIT_COMMITTER_EMAIL="fixture@example.invalid")
        self.git("init", "-q")
        self.put("MODULE.bazel", '''change_base(name="plain", paths=["plain.txt"])
change_base(name="archived", archive=True, names=["manifest.json"], paths=["tree/"])
change_base(name="origins", move_origins=True, names=["manifest.json"], paths=["one.txt", "two.txt"])
''')
        self.put("plain.txt", "plain\n")
        self.put("tree/item.txt", "archived\n")
        self.put("one.txt", "one\n")
        self.put("two.txt", "two\n")

    def git(self, *args):
        return subprocess.check_output(["git", "-C", self.root, *args], env=self.env).decode().strip()

    def put(self, name, text):
        file = self.root / name
        file.parent.mkdir(parents=True, exist_ok=True)
        file.write_text(text)
        return file

    def commit(self):
        self.git("add", "-A")
        self.git("commit", "-q", "-m", "base")
        return self.git("rev-parse", "HEAD")

    def archive(self, destination, name):
        with tarfile.open(destination / f"{name}.tar") as archive:
            return {entry.name: archive.extractfile(entry).read() for entry in archive.getmembers()}

    def producer(self, commands):
        program = Path(self.scratch.name) / "crossing-provenance"
        program.write_text('''#!/bin/sh
if [ "$1" = "--no-lazy-fetch" ]; then shift; fi
''' + commands)
        program.chmod(0o755)
        self.enterContext(mock.patch.dict(os.environ, {"DISPATCH_CROSSING_PROVENANCE": str(program)}))

    def test_existing_consumers_keep_their_snapshot_contract(self):
        base = self.commit()
        destination = Path(self.scratch.name) / "snapshots"
        staging.stage(self.root, base, destination, False, None)
        plain = self.archive(destination, "plain")
        self.assertEqual(plain["files/plain.txt"], b"plain\n")
        self.assertEqual(json.loads(plain["snapshot.json"]), {
            "commit": base, "name": "plain", "archive": False, "names": [], "paths": ["plain.txt"],
        })
        archived = self.archive(destination, "archived")
        self.assertIn("files.tar", archived)
        self.assertEqual(archived["named"], b"")
        self.assertNotIn("origins.json", plain)
        self.assertNotIn("origins.json", archived)
        self.assertNotIn("origins.json", self.archive(destination, "origins"))

    def test_bootstrap_does_not_start_a_producer(self):
        (self.root / "one.txt").unlink()
        (self.root / "two.txt").unlink()
        base = self.commit()
        self.put("tools/moves/registry/20261220000000-rename/manifest.json", "{}\n")
        destination = Path(self.scratch.name) / "snapshots"
        staging.stage(self.root, base, destination, False, "origins")
        self.assertNotIn("origins.json", self.archive(destination, "origins"))

    def test_move_origins_rejects_a_head_changed_by_the_producer(self):
        base = self.commit()
        self.put("tools/moves/registry/20261220000000-rename/manifest.json", "{}\n")
        self.commit()
        self.producer('''git -C "$1" update-ref HEAD "$2" || exit
printf '%s\\n' '{"version":1,"lists":{},"maps":[]}'
''')
        destination = Path(self.scratch.name) / "snapshots"
        with self.assertRaises(ValueError):
            staging.stage(self.root, base, destination, False, "origins")
        self.assertEqual(self.git("rev-parse", "HEAD"), base)
        self.assertFalse(destination.exists())


if __name__ == "__main__":
    unittest.main()
