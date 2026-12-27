import hashlib
import importlib.util
import io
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
        (self.root / "packages/envoy/a.go").chmod(0o755)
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
                self.assertEqual(inner.getmember("./packages/envoy/a.go").mode, 0o644)

        with tarfile.open(dest / "plain_files.tar", "r") as archive:
            self.assertEqual(archive.getnames(), ["files/packages/envoy/plain/note.txt", "snapshot.json"])

    def test_revision_bound_archive_preserves_producer_inputs(self):
        self.write(
            "MODULE.bazel",
            b'change_base(name = "contract", archive = True, include_revision = True, exclude_paths = ["packages/envoy/queries/testdata/"], paths = ["packages/envoy/", "scripts/"])\n',
        )
        inputs = {
            "packages/envoy/go.mod": b"module example.com/historical\n\ngo 1.27\n",
            "packages/envoy/go.sum": b"dependency identities\n",
            "packages/envoy/queries/read.go": b"package queries\n",
            "packages/envoy/queries/query.txt": b"select id from entries\n",
            "packages/envoy/scripts/load.py": b"print('select label from entries')\n",
            "scripts/load.sh": b"exec psql -f \"$1\"\n",
        }
        for name, data in inputs.items():
            self.write(name, data)
        self.write("packages/envoy/queries/testdata/fixture.md", b"test-only fixture\n")
        (self.root / "packages/envoy/queries/testdata/link.md").symlink_to("fixture.md")
        self.write("packages/envoy/queries/testdata_extra/query.sql", b"select id from entries\n")
        inputs["packages/envoy/queries/testdata_extra/query.sql"] = b"select id from entries\n"
        first = self.commit_all("historical producer inputs")
        first_out = Path(self.temp.name) / "first"
        self.stage.stage(self.root, first, first_out, False, "contract")
        self.git("commit", "-q", "--allow-empty", "--no-verify", "-m", "same source, later revision")
        second = self.git("rev-parse", "HEAD")
        second_out = Path(self.temp.name) / "second"
        self.stage.stage(self.root, second, second_out, False, "contract")
        archives = []
        for directory, revision in ((first_out, first), (second_out, second)):
            with tarfile.open(directory / "contract.tar") as archive:
                self.assertEqual(archive.extractfile("revision").read().decode().strip(), revision)
                archives.append(archive.extractfile("files.tar").read())
                with tarfile.open(fileobj=archive.extractfile("files.tar"), mode="r") as source:
                    actual = {
                        entry.name.removeprefix("./"): source.extractfile(entry).read()
                        for entry in source.getmembers()
                        if entry.isfile()
                    }
                    self.assertEqual(actual, inputs)
        self.assertEqual(archives[0], archives[1])

    def test_full_historical_archive_preserves_links_modes_and_identity(self):
        config = {
            "name": "source", "archive": True, "include_revision": True, "preserve_symlinks": True,
            "exclude_paths": ["packages/envoy/internal/dispatch/architecture/notes/testdata/"], "paths": ["."],
        }
        self.write("MODULE.bazel", ("change_base(" + ", ".join(f"{key} = {value!r}" for key, value in config.items()) + ")\n").encode())
        inputs = {
            "packages/envoy/go.mod": b"module example.com/historical\n",
            "packages/envoy/query.txt": b"select id from entries;\n",
            "tools/producer.py": b"print('select label from entries;')\n",
            "skills/query/read.sql": b"select label from entries;\n",
            "z-canonical/helper.go": b"package helper\n",
            "skills/query/name\n.sql": b"select newline from entries;\n",
        }
        for name, data in inputs.items():
            self.write(name, data)
        (self.root / "tools/producer.py").chmod(0o755)
        links = {
            "a-forward.go": "z-canonical/helper.go",
            "packages/envoy/query.sql": "query.txt",
            "packages/claude-envoy/skills/query": "../../../skills/query",
            "packages/envoy/newline.sql": "../../skills/query/name\n.sql",
        }
        for name, target in links.items():
            path = self.root / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.symlink_to(target)
        excluded = "packages/envoy/internal/dispatch/architecture/notes/testdata/"
        self.write(excluded + "fixture.md", b"excluded fixture\n")
        (self.root / (excluded + "link.md")).symlink_to("missing")
        commit = self.commit_all("historical link inputs")
        inputs["MODULE.bazel"] = (self.root / "MODULE.bazel").read_bytes()
        self.write("tools/producer.py", b"current tree must not be read\n")
        snapshots = []
        for number in range(2):
            destination = Path(self.temp.name) / f"snapshot-{number}"
            previous_umask = os.umask(0o077 if number else 0o022)
            try:
                self.stage.stage(self.root, commit, destination, False, "source")
            finally:
                os.umask(previous_umask)
            snapshots.append((destination / "source.tar").read_bytes())
            with tarfile.open(fileobj=io.BytesIO(snapshots[-1])) as outer:
                self.assertEqual(outer.extractfile("revision").read(), (commit + "\n").encode())
                manifest = json.load(outer.extractfile("snapshot.json"))
                self.assertTrue(manifest["preserve_symlinks"])
                with tarfile.open(fileobj=outer.extractfile("files.tar")) as archive:
                    members = archive.getmembers()
                    self.assertEqual([entry.name for entry in members], sorted(entry.name for entry in members))
                    actual_files = {
                        entry.name.removeprefix("./"): archive.extractfile(entry).read()
                        for entry in members if entry.isfile()
                    }
                    actual_links = {
                        entry.name.removeprefix("./"): entry.linkname
                        for entry in members if entry.issym()
                    }
                    self.assertEqual(actual_files, inputs)
                    self.assertEqual(actual_links, links)
                    for entry in members:
                        self.assertEqual((entry.uid, entry.gid, entry.mtime), (0, 0, 0))
                        name = entry.name.removeprefix("./")
                        self.assertEqual(entry.mode, 0o777 if name in links else 0o755 if name == "tools/producer.py" else 0o644)
                        self.assertFalse(entry.islnk())
        self.assertEqual(snapshots[0], snapshots[1])
        direct = Path(self.temp.name) / "direct"
        subprocess.run(
            ["bash", self.stage.HERE / "change-base.sh", "--local-commit", "--preserve-symlinks",
             "--exclude-path", excluded, self.root, commit, direct, "."],
            check=True,
        )
        subprocess.run(
            ["bash", self.stage.HERE / "change-base-archive.sh", "--preserve-symlinks", direct],
            check=True,
        )
        with tarfile.open(fileobj=io.BytesIO(snapshots[0])) as outer:
            self.assertEqual((direct / "files.tar").read_bytes(), outer.extractfile("files.tar").read())
        git_archive = subprocess.check_output(
            ["git", "-C", str(self.root), "archive", "--format=tar", commit],
            env={**os.environ, "GIT_NO_REPLACE_OBJECTS": "1"},
        )
        with tarfile.open(fileobj=io.BytesIO(git_archive)) as original:
            self.assertEqual(
                {entry.name: original.extractfile(entry).read() for entry in original.getmembers()
                 if entry.isfile() and not entry.name.startswith(excluded)},
                inputs,
            )
            self.assertEqual(
                {entry.name: entry.linkname for entry in original.getmembers()
                 if entry.issym() and not entry.name.startswith(excluded)},
                links,
            )
        (self.root / "packages/envoy/query.sql").unlink()
        (self.root / "packages/envoy/query.sql").symlink_to("../../skills/query/read.sql")
        changed_link = self.commit_all("changed link text")
        changed_out = Path(self.temp.name) / "changed-link"
        self.stage.stage(self.root, changed_link, changed_out, False, "source")
        with tarfile.open(changed_out / "source.tar") as archive:
            self.assertEqual(archive.extractfile("revision").read(), (changed_link + "\n").encode())
            with tarfile.open(fileobj=archive.extractfile("files.tar")) as source:
                self.assertEqual(source.getmember("./packages/envoy/query.sql").linkname, "../../skills/query/read.sql")

    def test_link_resolution_follows_parent_before_dotdot(self):
        self.write("MODULE.bazel", b'change_base(name = "contract", archive = True, preserve_symlinks = True, paths = ["."])\n')
        self.write("canonical/read.sql", b"physical target\n")
        self.write("canonical/deep/marker", b"directory marker\n")
        (self.root / "wrong").mkdir(parents=True, exist_ok=True)
        (self.root / "wrong/parent").symlink_to("../canonical/deep")
        (self.root / "wrong/alias.sql").symlink_to("parent/../read.sql")
        commit = self.commit_all("physical link resolution")
        destination = Path(self.temp.name) / "physical"
        self.stage.stage(self.root, commit, destination, False, "contract")
        with tarfile.open(destination / "contract.tar") as archive:
            with tarfile.open(fileobj=archive.extractfile("files.tar")) as source:
                self.assertEqual(source.getmember("./wrong/alias.sql").linkname, "parent/../read.sql")
                self.assertEqual(source.extractfile("./canonical/read.sql").read(), b"physical target\n")
        (self.root / "canonical/read.sql").unlink()
        self.write("wrong/read.sql", b"lexical decoy\n")
        missing_physical = self.commit_all("missing physical target")
        with self.assertRaisesRegex(ValueError, "wrong/alias.sql"):
            self.stage.stage(self.root, missing_physical, Path(self.temp.name) / "lexical-only", False, "contract")

    def test_opted_in_archive_refuses_unbound_links(self):
        for number, (name, target, paths, excluded) in enumerate([
            ("alias.sql", "missing.sql", ["."], []),
            ("alias.sql", "canonical/read.sql", ["alias.sql"], []),
            ("alias.sql", "canonical/read.sql", ["."], ["canonical/"]),
            ("alias.sql", "../outside.sql", ["."], []),
            ("alias.sql", "/outside.sql", ["."], []),
            ("alias.sql", "parent/../canonical/read.sql", ["."], []),
            ("alias.sql", "canonical\\read.sql", ["."], []),
            ("cycle", "cycle", ["."], []),
        ]):
            with self.subTest(target=target, paths=paths, excluded=excluded):
                for path in self.root.iterdir():
                    if path.is_symlink():
                        path.unlink()
                config = {
                    "name": "contract", "archive": True, "preserve_symlinks": True,
                    "paths": paths, "exclude_paths": excluded,
                }
                self.write("MODULE.bazel", ("change_base(" + ", ".join(f"{key} = {value!r}" for key, value in config.items()) + ")\n").encode())
                self.write("canonical/read.sql", b"select id from entries;\n")
                (self.root / name).symlink_to(target)
                if name == "alias.sql" and target.startswith("parent/"):
                    (self.root / "parent").symlink_to("../outside")
                commit = self.commit_all(f"invalid link {number}")
                destination = Path(self.temp.name) / f"invalid-{number}"
                with self.assertRaisesRegex(ValueError, name):
                    self.stage.stage(self.root, commit, destination, False, "contract")
                self.assertFalse(destination.exists())
                direct = subprocess.run(
                    ["bash", self.stage.HERE / "change-base.sh", "--local-commit", "--preserve-symlinks",
                     *[arg for path in excluded for arg in ("--exclude-path", path)],
                     self.root, commit, Path(self.temp.name) / f"invalid-direct-{number}", *paths],
                    capture_output=True, text=True,
                )
                self.assertEqual(direct.returncode, 1, direct.stderr)

    def test_opted_in_archive_rejects_submodule_entries(self):
        self.write("MODULE.bazel", b'change_base(name = "contract", archive = True, preserve_symlinks = True, paths = ["."])\n')
        self.write("source.sql", b"select 1;\n")
        initial = self.commit_all("source")
        self.git("update-index", "--add", "--cacheinfo", f"160000,{initial},submodule")
        self.git("commit", "-q", "--no-verify", "-m", "gitlink")
        with self.assertRaises(subprocess.CalledProcessError):
            self.stage.stage(self.root, self.git("rev-parse", "HEAD"), Path(self.temp.name) / "gitlink", False, "contract")
        result = subprocess.run(
            ["bash", self.stage.HERE / "change-base.sh", "--local-commit", "--preserve-symlinks",
             self.root, self.git("rev-parse", "HEAD"), Path(self.temp.name) / "gitlink-direct", "."],
            capture_output=True, text=True,
        )
        self.assertEqual(result.returncode, 1, result.stderr)

    def test_preserve_symlinks_requires_archive_and_boolean(self):
        for attributes in (
            'preserve_symlinks = "yes", archive = True',
            'preserve_symlinks = True',
            'preserve_symlinks = True, blobs = True',
        ):
            with self.subTest(attributes=attributes):
                self.write("MODULE.bazel", f'change_base(name = "contract", paths = ["."], {attributes})\n'.encode())
                with self.assertRaisesRegex(ValueError, "preserve_symlinks"):
                    self.stage.declarations(self.root / "MODULE.bazel")

    def test_opted_in_archive_rejects_hardlinks_and_special_entries(self):
        for kind in ("fifo", "hardlink"):
            with self.subTest(kind=kind):
                payload = Path(self.temp.name) / kind
                files = payload / "files"
                files.mkdir(parents=True)
                (files / "canonical").write_bytes(b"canonical\n")
                if kind == "fifo":
                    os.mkfifo(files / "special")
                else:
                    os.link(files / "canonical", files / "alias")
                result = subprocess.run(
                    ["bash", self.stage.HERE / "change-base-archive.sh", "--preserve-symlinks", payload],
                    capture_output=True, text=True,
                )
                self.assertEqual(result.returncode, 1, result.stderr)
                self.assertIn("hard link", result.stderr)
                self.assertFalse((payload / "files.tar").exists())

    def test_opted_in_selection_refuses_missing_paths(self):
        self.write("MODULE.bazel", b'change_base(name = "contract", archive = True, preserve_symlinks = True, paths = ["missing/"])\n')
        commit = self.commit_all("missing selection")
        with self.assertRaises(subprocess.CalledProcessError):
            self.stage.stage(self.root, commit, Path(self.temp.name) / "missing", False, "contract")
        result = subprocess.run(
            ["bash", self.stage.HERE / "change-base.sh", "--local-commit", "--preserve-symlinks",
             self.root, commit, Path(self.temp.name) / "missing-direct", "missing/"],
            capture_output=True, text=True,
        )
        self.assertEqual(result.returncode, 1, result.stderr)

    def test_materializer_refuses_unsafe_entries_without_host_writes(self):
        outside = Path(self.temp.name) / "outside"
        outside.mkdir()
        marker = outside / "marker"
        marker.write_bytes(b"untouched\n")
        oid = git_blob_oid(b"replacement\n").encode()
        for number, records in enumerate([
            [(b"100644", b"../outside/marker")],
            [(b"100644", b"/absolute")],
            [(b"100644", b"parent\\marker")],
            [(b"100644", b"parent/./marker")],
            [(b"120000", b"parent"), (b"100644", b"parent/marker")],
            [(b"160000", b"submodule")],
        ]):
            with self.subTest(records=records):
                listing = b"".join(mode + b" " + oid + b"\t" + name + b"\0" for mode, name in records)
                with self.assertRaises(ValueError):
                    self.stage.materialize(self.root, Path(self.temp.name) / f"unsafe-{number}", listing, os.environ, True)
                self.assertEqual(marker.read_bytes(), b"untouched\n")
        files = Path(self.temp.name) / "existing"
        files.mkdir()
        (files / "parent").symlink_to(outside, target_is_directory=True)
        with self.assertRaises(ValueError):
            self.stage.materialize(self.root, files, b"100644 " + oid + b"\tparent/marker\0", os.environ, True)
        self.assertEqual(marker.read_bytes(), b"untouched\n")

    def test_materializer_batches_large_listings_without_changing_blob_framing(self):
        small = b"small\0blob\nwith framing bytes\n"
        large = bytes(range(256)) * 513
        self.write("small", small)
        self.write("large", large)
        self.write("empty", b"")
        self.commit_all("batch source objects")
        small_oid = git_blob_oid(small).encode()
        large_oid = git_blob_oid(large).encode()
        empty_oid = git_blob_oid(b"").encode()
        names = [f"batch/{number:04d}".encode() for number in range(2049)]
        records = [
            b"100644 " + small_oid + b"\t" + name + b"\0"
            for name in names
        ]
        records.extend([
            b"100755 " + large_oid + b"\tz-large\tname\n.bin\0",
            b"100644 " + empty_oid + b"\tz-empty\0",
            b"100644 " + small_oid + b"\tz-duplicate\0",
        ])
        files = Path(self.temp.name) / "batched"
        self.stage.materialize(self.root, files, b"".join(records), os.environ, True)
        self.assertEqual(len(list(files.rglob("*"))), len(names) + 4)
        for name in names:
            self.assertEqual((files / os.fsdecode(name)).read_bytes(), small)
        self.assertEqual((files / "z-large\tname\n.bin").read_bytes(), large)
        self.assertEqual((files / "z-large\tname\n.bin").stat().st_mode & 0o777, 0o755)
        self.assertEqual((files / "z-empty").read_bytes(), b"")
        self.assertEqual((files / "z-duplicate").read_bytes(), small)

    def test_materializer_refuses_missing_and_nonblob_batch_responses(self):
        self.write("source", b"committed source\n")
        self.write("large", bytes(range(256)) * 513)
        commit = self.commit_all("batch refusal objects")
        blob = git_blob_oid(b"committed source\n").encode()
        large_blob = git_blob_oid(bytes(range(256)) * 513).encode()
        env = {**os.environ, "GIT_NO_LAZY_FETCH": "1", "GIT_NO_REPLACE_OBJECTS": "1"}
        for preserve_symlinks in (False, True):
            for oid in (b"0" * 40, commit.encode()):
                with self.subTest(preserve_symlinks=preserve_symlinks, oid=oid):
                    prefix = b"100644 " if preserve_symlinks else b""
                    listing = (
                        prefix + blob + b"\tfirst\0"
                        + prefix + oid + b"\tsecond\0"
                        + prefix + large_blob + b"\tthird\0"
                    )
                    files = Path(self.temp.name) / f"refused-{preserve_symlinks}-{oid.decode()}"
                    with self.assertRaisesRegex(ValueError, "cannot read base blob"):
                        self.stage.materialize(self.root, files, listing, env, preserve_symlinks)
                    self.assertFalse((files / "second").exists())
                    self.assertEqual((files / "first").read_bytes(), b"committed source\n")
                    self.assertFalse((files / "third").exists())

    def test_plain_declaration_names_only_the_attributes_that_older_tooling_reads(self):
        self.write("MODULE.bazel", b'change_base(name = "plain", paths = ["a/"], blobs = False, suffixes = [])\n')
        self.write("a/note.txt", b"note\n")
        commit = self.commit_all("plain")
        destination = Path(self.temp.name) / "out"
        self.stage.stage(self.root, commit, destination, False, "plain")
        with tarfile.open(destination / "plain.tar") as archive:
            self.assertEqual(
                json.load(archive.extractfile("snapshot.json")),
                {"archive": False, "commit": commit, "name": "plain", "names": [], "paths": ["a/"]},
            )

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
