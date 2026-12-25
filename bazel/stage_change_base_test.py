import ast
import importlib.util
import json
import os
import subprocess
import tarfile
import tempfile
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest import mock


SPEC = importlib.util.spec_from_file_location("stage_change_base", Path(__file__).with_name("stage-change-base.py"))
staging = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(staging)


class StageChangeBaseTest(unittest.TestCase):
    def setUp(self):
        self.enterContext(mock.patch.dict(os.environ))
        os.environ.pop("REGISTRY_MODE", None)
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
        self.producer('''shift 4
git -C "$1" update-ref HEAD "$2" || exit
printf '%s\\n' '{"version":2,"mode":"head","lists":{},"maps":[]}'
''')
        destination = Path(self.scratch.name) / "snapshots"
        with self.assertRaises(ValueError):
            staging.stage(self.root, base, destination, False, "origins")
        self.assertEqual(self.git("rev-parse", "HEAD"), base)
        self.assertFalse(destination.exists())

    def test_registry_mode_is_bound_and_passed_to_the_producer(self):
        base = self.commit()
        self.put("tools/moves/registry/20261220000000-rename/manifest.json", "{}\n")
        self.commit()
        self.producer('''[ "$1" = "--mode" ] || exit 11
mode=$2
shift 2
[ "$1" = "--head" ] || exit 12
shift 2
printf '{"version":2,"mode":"%s","lists":{},"maps":[]}\\n' "$mode"
''')
        for mode in ("head", "merged-range"):
            with self.subTest(mode=mode), mock.patch.dict(os.environ, {"REGISTRY_MODE": mode}):
                destination = Path(self.scratch.name) / mode
                staging.stage(self.root, base, destination, False, "origins")
                payload = self.archive(destination, "origins")
                self.assertEqual(json.loads(payload["snapshot.json"])["mode"], mode)
                self.assertEqual(json.loads(payload["origins.json"])["mode"], mode)

    def test_merged_range_without_maps_still_records_continuity(self):
        base = self.commit()
        self.producer('''[ "$1" = "--mode" ] && [ "$2" = "merged-range" ] || exit 11
printf '%s\\n' '{"version":2,"mode":"merged-range","lists":{},"maps":[],"tail":{"imports":[],"packages":[],"lists":[]}}'
''')
        destination = Path(self.scratch.name) / "snapshots"
        with mock.patch.dict(os.environ, {"REGISTRY_MODE": "merged-range"}):
            staging.stage(self.root, base, destination, False, "origins")
        self.assertIn("tail", json.loads(self.archive(destination, "origins")["origins.json"]))

    def test_invalid_registry_mode_is_refused(self):
        base = self.commit()
        destination = Path(self.scratch.name) / "snapshots"
        with mock.patch.dict(os.environ, {"REGISTRY_MODE": "other"}), self.assertRaises(ValueError):
            staging.stage(self.root, base, destination, False, "origins")
        self.assertFalse(destination.exists())

    def test_snapshot_mode_must_match_the_selected_mode(self):
        source = Path(__file__).with_name("change_base.bzl")
        tree = ast.parse(source.read_text(), filename=str(source))
        function = next(node for node in tree.body if isinstance(node, ast.FunctionDef) and node.name == "_extract_snapshot")
        namespace = {"json": SimpleNamespace(decode=json.loads)}

        def fail(message):
            raise ValueError(message)

        namespace["fail"] = fail
        exec(compile(ast.Module(body=[function], type_ignores=[]), str(source), "exec"), namespace)

        class SnapshotPath:
            def __init__(self, value):
                self.value = Path(value)

            @property
            def exists(self):
                return self.value.exists()

            def get_child(self, name):
                return SnapshotPath(self.value / name)

            def __str__(self):
                return str(self.value)

        class SnapshotContext:
            def __init__(self, workspace, snapshots, mode, head):
                self.workspace = workspace
                self.original_name = "origins"
                self.attr = SimpleNamespace(archive=False, move_origins=True, names=["manifest.json"], paths=["one.txt", "two.txt"])
                self.environment = {"LEGION_BASE_SNAPSHOTS": str(snapshots), "REGISTRY_MODE": mode, "REGISTRY_HEAD_SHA": head}

            def getenv(self, name, default):
                return self.environment.get(name, default)

            def path(self, value):
                return SnapshotPath(self.workspace / value)

            def watch(self, value):
                pass

            def extract(self, archive, watch_archive):
                with tarfile.open(archive.value) as payload:
                    payload.extractall(self.workspace)

            def read(self, file, watch):
                return file.value.read_text()

            def file(self, name, content, executable):
                (self.workspace / name).write_text(content)

            def delete(self, file):
                file.value.unlink()

        base = self.commit()
        self.put("tools/moves/registry/20261220000000-rename/manifest.json", "{}\n")
        head = self.commit()
        self.producer('''printf '%s\\n' '{"version":2,"mode":"head","lists":{},"maps":[]}'
''')
        for recorded in ("head", "merged-range"):
            snapshots = Path(self.scratch.name) / ("snapshots-" + recorded)
            with mock.patch.dict(os.environ, {"REGISTRY_MODE": recorded}):
                staging.stage(self.root, base, snapshots, False, "origins")
            for selected in ("head", "merged-range"):
                with self.subTest(recorded=recorded, selected=selected):
                    workspace = Path(self.scratch.name) / (recorded + "-" + selected)
                    workspace.mkdir()
                    context = SnapshotContext(workspace, snapshots, selected, head)
                    if selected == recorded:
                        namespace["_extract_snapshot"](context, base)
                        self.assertEqual((workspace / "registry-mode").read_text(), selected + "\n")
                        self.assertFalse((workspace / "snapshot.json").exists())
                    else:
                        with self.assertRaises(ValueError):
                            namespace["_extract_snapshot"](context, base)
                        self.assertTrue((workspace / "snapshot.json").exists())


if __name__ == "__main__":
    unittest.main()
