import ast
import importlib.util
import io
import json
import os
import shutil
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


def extraction_functions():
    source = Path(__file__).with_name("change_base.bzl")
    tree = ast.parse(source.read_text(), filename=str(source))
    nodes = [node for node in tree.body if
             isinstance(node, ast.FunctionDef) and node.name in ("_extract_snapshot", "_change_base_impl") or
             isinstance(node, ast.Assign) and any(isinstance(target, ast.Name) and target.id == "_BUILD" for target in node.targets)]

    def fail(message):
        raise ValueError(message)

    namespace = {
        "json": SimpleNamespace(decode=json.loads),
        "fail": fail,
        "Label": lambda value: value,
        "type": lambda value: type(value).__name__,
    }
    exec(compile(ast.Module(body=nodes, type_ignores=[]), str(source), "exec"), namespace)
    return namespace


class SnapshotPath:
    def __init__(self, value):
        self.value = Path(value)

    @property
    def exists(self):
        return self.value.exists()

    @property
    def is_dir(self):
        return self.value.is_dir()

    @property
    def dirname(self):
        return str(self.value.parent)

    def get_child(self, name):
        return SnapshotPath(self.value / name)

    def __str__(self):
        return str(self.value)


class SnapshotContext:
    def __init__(self, workspace, snapshots, mode, head, base, archive=False):
        self.workspace = workspace
        self.original_name = "origins"
        self.attr = SimpleNamespace(archive=archive, move_origins=True, names=["manifest.json"], paths=["one.txt", "two.txt"], scan_root="packages/envoy")
        self.environment = {
            "LEGION_BASE_SNAPSHOTS": str(snapshots),
            "REGISTRY_MODE": mode,
            "REGISTRY_HEAD_SHA": head,
            "LEGION_BASE_SHA": base,
        }

    def getenv(self, name, default=None):
        return self.environment.get(name, default)

    def path(self, value):
        return SnapshotPath(self.workspace / value)

    def watch(self, value):
        pass

    def watch_tree(self, value):
        pass

    def extract(self, archive, watch_archive, output=""):
        directory = self.workspace / output
        directory.mkdir(parents=True, exist_ok=True)
        with tarfile.open(archive.value) as payload:
            payload.extractall(directory)

    def read(self, file, watch):
        return file.value.read_text()

    def file(self, name, content, executable):
        (self.workspace / name).write_text(content)

    def delete(self, file):
        if file.value.is_dir():
            shutil.rmtree(file.value)
        else:
            file.value.unlink()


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
        self.put("MODULE.bazel", '''change_base(name="plain", paths=["plain.txt"], scan_root="")
change_base(name="archived", archive=True, names=["manifest.json"], paths=["tree/"])
change_base(name="origins", move_origins=True, names=["manifest.json"], paths=["one.txt", "two.txt"], scan_root="packages/envoy")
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

    def write_archive(self, destination, contents):
        destination.mkdir(parents=True, exist_ok=True)
        with tarfile.open(destination / "origins.tar", "w") as archive:
            for name, data in contents.items():
                entry = tarfile.TarInfo(name)
                entry.size = len(data)
                archive.addfile(entry, io.BytesIO(data))

    def context(self, snapshots, mode, head, base, archive=False):
        workspace = Path(tempfile.mkdtemp(dir=self.scratch.name, prefix="extracted-"))
        return SnapshotContext(workspace, snapshots, mode, head, base, archive)

    def runfiles(self, workspace):
        groups = []
        exec((workspace / "BUILD.bazel").read_text(), {
            "filegroup": lambda **attributes: groups.append(attributes),
            "glob": lambda patterns, allow_empty: [
                path.relative_to(workspace).as_posix() for path in (workspace / "files").rglob("*") if path.is_file()
            ],
        })
        return groups[0]["data"]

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
        for name, paths, names in (("plain", ["plain.txt"], []), ("archived", ["tree/"], ["manifest.json"])):
            context = self.context(destination, "head", "", base)
            context.original_name = name
            context.attr = SimpleNamespace(archive=name == "archived", move_origins=False, names=names, paths=paths, scan_root="")
            extraction_functions()["_change_base_impl"](context)
            data = self.runfiles(context.workspace)
            self.assertNotIn("lists-present", data)
            self.assertNotIn("selection-validated", data)
            self.assertNotIn("registry-mode", data)
            self.assertFalse((context.workspace / "snapshot.json").exists())
        self.assertEqual(json.loads(archived["snapshot.json"]), {
            "commit": base, "name": "archived", "archive": True, "names": ["manifest.json"], "paths": ["tree/"],
        })

    def test_bootstrap_does_not_start_a_producer(self):
        (self.root / "one.txt").unlink()
        (self.root / "two.txt").unlink()
        base = self.commit()
        self.put("tools/moves/registry/20261220000000-rename/manifest.json", "{}\n")
        destination = Path(self.scratch.name) / "snapshots"
        staging.stage(self.root, base, destination, False, "origins")
        contents = self.archive(destination, "origins")
        self.assertNotIn("origins.json", contents)
        self.assertEqual(json.loads(contents["snapshot.json"])["lists"], {"one.txt": False, "two.txt": False})
        context = self.context(destination, "head", base, base)
        extraction_functions()["_change_base_impl"](context)
        self.assertFalse((context.workspace / "files/one.txt").exists())
        self.assertFalse((context.workspace / "files/two.txt").exists())
        self.assertEqual((context.workspace / "lists-present").read_text(), "")
        self.assertEqual((context.workspace / "selection-validated").read_text(), "validated\n")

    def test_empty_lists_are_present_in_snapshot_metadata(self):
        self.put("one.txt", "")
        self.put("two.txt", "")
        base = self.commit()
        destination = Path(self.scratch.name) / "snapshots"
        staging.stage(self.root, base, destination, False, "origins")
        contents = self.archive(destination, "origins")
        self.assertEqual(contents["files/one.txt"], b"")
        self.assertEqual(contents["files/two.txt"], b"")
        self.assertEqual(json.loads(contents["snapshot.json"])["lists"], {"one.txt": True, "two.txt": True})
        context = self.context(destination, "head", base, base)
        extraction_functions()["_change_base_impl"](context)
        self.assertEqual((context.workspace / "lists-present").read_text(), "one.txt\ntwo.txt\n")
        self.assertEqual((context.workspace / "selection-validated").read_text(), "validated\n")
        self.assertEqual((context.workspace / "state").read_text(), "base\n")
        self.assertFalse((context.workspace / "snapshot.json").exists())
        data = self.runfiles(context.workspace)
        for name in ("lists-present", "selection-validated", "files/one.txt", "files/two.txt"):
            self.assertIn(name, data)
        self.assertNotIn("snapshot.json", data)

    def test_snapshot_rejects_missing_base_lists(self):
        extract = extraction_functions()["_extract_snapshot"]
        for empty in (False, True):
            with self.subTest(empty=empty):
                if empty:
                    self.put("one.txt", "")
                    self.put("two.txt", "")
                base = self.commit()
                destination = Path(self.scratch.name) / ("snapshots-" + str(empty))
                staging.stage(self.root, base, destination, False, "origins")
                contents = self.archive(destination, "origins")
                del contents["files/one.txt"]
                del contents["files/two.txt"]
                damaged = Path(self.scratch.name) / ("damaged-" + str(empty))
                self.write_archive(damaged, contents)
                context = self.context(damaged, "head", base, base)
                with self.assertRaises(ValueError):
                    extract(context, base)
                self.assertFalse((context.workspace / "selection-validated").exists())

    def test_partial_base_lists_are_refused(self):
        (self.root / "two.txt").unlink()
        base = self.commit()
        destination = Path(self.scratch.name) / "snapshots"
        with self.assertRaises(ValueError):
            staging.stage(self.root, base, destination, False, "origins")
        self.assertFalse(destination.exists())

    def test_snapshot_requires_complete_boolean_list_presence(self):
        base = self.commit()
        destination = Path(self.scratch.name) / "snapshots"
        staging.stage(self.root, base, destination, False, "origins")
        contents = self.archive(destination, "origins")
        snapshot = json.loads(contents["snapshot.json"])
        for defect in ("missing", "partial", "non-boolean"):
            with self.subTest(defect=defect):
                altered = {**contents}
                metadata = {**snapshot, "lists": {"one.txt": True, "two.txt": True}}
                if defect == "missing":
                    del metadata["lists"]
                elif defect == "partial":
                    metadata["lists"] = {"one.txt": True}
                else:
                    metadata["lists"] = {"one.txt": 1, "two.txt": 1}
                altered["snapshot.json"] = json.dumps(metadata).encode()
                damaged = Path(tempfile.mkdtemp(dir=self.scratch.name, prefix="damaged-"))
                self.write_archive(damaged, altered)
                context = self.context(damaged, "head", base, base)
                with self.assertRaises(ValueError):
                    extraction_functions()["_extract_snapshot"](context, base)
                self.assertFalse((context.workspace / "selection-validated").exists())

    def test_snapshot_rejects_unexpected_base_lists(self):
        base = self.commit()
        destination = Path(self.scratch.name) / "snapshots"
        staging.stage(self.root, base, destination, False, "origins")
        contents = self.archive(destination, "origins")
        lists = {"one.txt": False, "two.txt": False}
        snapshot = json.loads(contents["snapshot.json"])
        snapshot["lists"] = lists
        contents["snapshot.json"] = json.dumps(snapshot).encode()
        damaged = Path(self.scratch.name) / "damaged"
        self.write_archive(damaged, contents)
        context = self.context(damaged, "head", base, base)
        with self.assertRaises(ValueError):
            extraction_functions()["_extract_snapshot"](context, base)
        self.assertFalse((context.workspace / "selection-validated").exists())

    def test_same_content_comparisons_have_identical_runfiles(self):
        snapshots = []
        for index in range(2):
            self.put("unselected.txt", str(index))
            base = self.commit()
            self.put("unselected.txt", str(index) + "-head")
            head = self.commit()
            destination = Path(self.scratch.name) / ("snapshots-" + str(index))
            staging.stage(self.root, base, destination, False, "origins")
            context = self.context(destination, "head", head, base)
            extraction_functions()["_change_base_impl"](context)
            data = self.runfiles(context.workspace)
            self.assertNotIn("snapshot.json", data)
            snapshots.append({
                name: (context.workspace / name).read_bytes() for name in ["state", *data]
            })
        self.assertEqual(snapshots[0], snapshots[1])

    def test_no_base_keeps_validation_outputs_absent(self):
        for kind, state in ((None, "unset\n"), ("none", "none\n")):
            with self.subTest(kind=kind):
                context = self.context(Path(self.scratch.name) / "missing", "head", "", "")
                if kind is not None:
                    context.environment["CI_COMPARISON_KIND"] = kind
                extraction_functions()["_change_base_impl"](context)
                self.assertEqual((context.workspace / "state").read_text(), state)
                for name in ("lists-present", "selection-validated", "registry-mode"):
                    self.assertFalse((context.workspace / name).exists())
                    self.assertNotIn(name, self.runfiles(context.workspace))

    def test_snapshot_marker_requires_selected_identity(self):
        base = self.commit()
        self.put("tools/moves/registry/20261220000000-rename/manifest.json", "{}\n")
        head = self.commit()
        self.producer('''printf '%s\\n' '{"version":2,"mode":"head","lists":{},"maps":[]}'
''')
        destination = Path(self.scratch.name) / "snapshots"
        staging.stage(self.root, base, destination, False, "origins")
        for selected_base, selected_head in ((base, ""), (base, base), (head, head)):
            with self.subTest(base=selected_base, head=selected_head):
                context = self.context(destination, "head", selected_head, selected_base)
                with self.assertRaises(ValueError):
                    extraction_functions()["_extract_snapshot"](context, selected_base)
                self.assertFalse((context.workspace / "selection-validated").exists())

    def test_move_origins_rejects_a_head_changed_by_the_producer(self):
        base = self.commit()
        self.put("tools/moves/registry/20261220000000-rename/manifest.json", "{}\n")
        self.commit()
        self.producer('''shift 6
git -C "$1" update-ref HEAD "$2" || exit
printf '%s\\n' '{"version":2,"mode":"head","lists":{},"maps":[]}'
''')
        destination = Path(self.scratch.name) / "snapshots"
        with self.assertRaises(ValueError):
            staging.stage(self.root, base, destination, False, "origins")
        self.assertEqual(self.git("rev-parse", "HEAD"), base)
        self.assertFalse(destination.exists())

    def test_invalid_registry_mode_is_refused(self):
        base = self.commit()
        destination = Path(self.scratch.name) / "snapshots"
        with mock.patch.dict(os.environ, {"REGISTRY_MODE": "other"}), self.assertRaises(ValueError):
            staging.stage(self.root, base, destination, False, "origins")
        self.assertFalse(destination.exists())

    def test_snapshot_mode_must_match_the_selected_mode(self):
        extract = extraction_functions()["_extract_snapshot"]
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
                    context = self.context(snapshots, selected, head, base)
                    workspace = context.workspace
                    if selected == recorded:
                        extract(context, base)
                        self.assertEqual((workspace / "registry-mode").read_text(), selected + "\n")
                        self.assertFalse((workspace / "snapshot.json").exists())
                    else:
                        with self.assertRaises(ValueError):
                            extract(context, base)
                        self.assertTrue((workspace / "snapshot.json").exists())

    def test_snapshot_scan_root_must_match_the_selected_root(self):
        base = self.commit()
        self.put("tools/moves/registry/20261220000000-rename/manifest.json", "{}\n")
        head = self.commit()
        self.producer('''printf '%s\\n' '{"version":2,"mode":"head","lists":{},"maps":[]}'
''')
        destination = Path(self.scratch.name) / "snapshots"
        staging.stage(self.root, base, destination, False, "origins")
        contents = self.archive(destination, "origins")
        self.assertEqual(json.loads(contents["snapshot.json"])["scan_root"], "packages/envoy")
        for root in ("packages/envoy", "packages/other", ""):
            with self.subTest(root=root):
                context = self.context(destination, "head", head, base)
                context.attr.scan_root = root
                if root == "packages/envoy":
                    extraction_functions()["_extract_snapshot"](context, base)
                    self.assertTrue((context.workspace / "selection-validated").exists())
                else:
                    with self.assertRaises(ValueError):
                        extraction_functions()["_extract_snapshot"](context, base)
                    self.assertFalse((context.workspace / "selection-validated").exists())

    def test_invalid_scan_roots_are_refused(self):
        for root in ("/absolute", "../outside", "packages/../envoy", "packages//envoy", "packages/envoy/", "packages\\envoy", "packages/envoy\n", 7):
            with self.subTest(root=root):
                self.put("MODULE.bazel", f'change_base(name="origins", move_origins=True, paths=["one.txt", "two.txt"], scan_root={root!r})\n')
                with self.assertRaises(ValueError):
                    staging.declarations(self.root / "MODULE.bazel")
                context = self.context(Path(self.scratch.name) / "missing", "head", "", "")
                if isinstance(root, str):
                    context.attr.scan_root = root
                    with self.assertRaises(ValueError):
                        extraction_functions()["_change_base_impl"](context)


if __name__ == "__main__":
    unittest.main()
