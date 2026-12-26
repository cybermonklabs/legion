import hashlib
import importlib.util
import json
import os
import subprocess
import tarfile
import tempfile
import unittest
from pathlib import Path


def load_stage_module():
    path = Path(__file__).resolve().parent / "stage-change-base.py"
    spec = importlib.util.spec_from_file_location("stage_change_base", path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def git_blob_oid(data: bytes) -> str:
    return hashlib.sha1(f"blob {len(data)}\0".encode() + data).hexdigest()


class StageChangeBaseTest(unittest.TestCase):
    def setUp(self):
        self.stage = load_stage_module()
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name) / "repo"
        self.root.mkdir()
        self.git("init", "-q", "-b", "main")
        self.git("config", "user.name", "Test")
        self.git("config", "user.email", "test@example.invalid")

    def git(self, *args):
        env = {
            k: v
            for k, v in os.environ.items()
            if k not in {"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR"}
        }
        return subprocess.check_output(["git", "-C", str(self.root), *args], env=env, text=True).strip()

    def write(self, rel: str, content: bytes):
        path = self.root / rel
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(content)

    def commit_all(self, message: str) -> str:
        self.git("add", "-A")
        self.git("commit", "-q", "--no-verify", "-m", message)
        return self.git("rev-parse", "HEAD")

    def test_blobs_and_filtered_archive_modes(self):
        self.write(
            "MODULE.bazel",
            (
                'change_base(\n'
                '    name = "source_blobs",\n'
                '    blobs = True,\n'
                '    paths = ["packages/envoy/"],\n'
                '    suffixes = [".go", ".sql"],\n'
                ')\n'
                'change_base(\n'
                '    name = "source_archive",\n'
                '    archive = True,\n'
                '    paths = ["packages/envoy/"],\n'
                '    suffixes = [".go", ".sql"],\n'
                ')\n'
                'change_base(\n'
                '    name = "plain_files",\n'
                '    paths = ["packages/envoy/plain/"],\n'
                ')\n'
            ).encode(),
        )
        self.write("packages/envoy/a.go", b"package a\n")
        self.write("packages/envoy/m.sql", b"select 1;\n")
        self.write("packages/envoy/plain/note.txt", b"hello\n")
        link = self.root / "packages/envoy/link.md"
        link.symlink_to("plain/note.txt")
        commit = self.commit_all("initial")

        dest = Path(self.temp.name) / "out"
        self.stage.stage(self.root, commit, dest, False, None)

        with tarfile.open(dest / "source_blobs.tar", "r") as archive:
            names = archive.getnames()
            self.assertEqual(names, ["blobs", "snapshot.json"])
            blobs = archive.extractfile("blobs").read().decode()
            self.assertEqual(
                blobs,
                git_blob_oid(b"package a\n") + "\tpackages/envoy/a.go\n"
                + git_blob_oid(b"select 1;\n") + "\tpackages/envoy/m.sql\n",
            )
            manifest = json.loads(archive.extractfile("snapshot.json").read().decode())
            self.assertEqual(
                manifest,
                {
                    "archive": False,
                    "blobs": True,
                    "commit": commit,
                    "name": "source_blobs",
                    "names": [],
                    "paths": ["packages/envoy/"],
                    "suffixes": [".go", ".sql"],
                },
            )

        with tarfile.open(dest / "source_archive.tar", "r") as archive:
            self.assertEqual(archive.getnames(), ["files.tar", "snapshot.json"])
            with tarfile.open(fileobj=archive.extractfile("files.tar"), mode="r") as inner:
                self.assertEqual(
                    sorted(m.name for m in inner.getmembers()),
                    ["./packages/envoy/a.go", "./packages/envoy/m.sql"],
                )

        with tarfile.open(dest / "plain_files.tar", "r") as archive:
            self.assertEqual(archive.getnames(), ["files/packages/envoy/plain/note.txt", "snapshot.json"])

    def test_matching_symlink_fails_closed(self):
        self.write(
            "MODULE.bazel",
            (
                'change_base(\n'
                '    name = "source_blobs",\n'
                '    blobs = True,\n'
                '    paths = ["packages/envoy/"],\n'
                '    suffixes = [".go"],\n'
                ')\n'
            ).encode(),
        )
        self.write("packages/envoy/real.go", b"package a\n")
        (self.root / "packages/envoy/bad.go").symlink_to("real.go")
        commit = self.commit_all("symlink")

        with self.assertRaises(subprocess.CalledProcessError):
            self.stage.stage(self.root, commit, Path(self.temp.name) / "out", False, "source_blobs")

    def test_rejects_archive_with_blobs_and_invalid_suffix(self):
        self.write(
            "MODULE.bazel",
            'change_base(name = "both", archive = True, blobs = True, paths = ["a/"])\n'.encode(),
        )
        with self.assertRaises(ValueError):
            self.stage.declarations(self.root / "MODULE.bazel")

        self.write(
            "MODULE.bazel",
            'change_base(name = "bad", blobs = True, paths = ["a/"], suffixes = ["a/b"])\n'.encode(),
        )
        with self.assertRaises(ValueError):
            self.stage.declarations(self.root / "MODULE.bazel")


if __name__ == "__main__":
    unittest.main()
