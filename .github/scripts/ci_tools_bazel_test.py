"""Exercise the shared archive implementation with local tarballs and repository-context IO."""

import builtins
import hashlib
import io
import json
import os
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile
import unittest
from pathlib import Path
from types import SimpleNamespace

import yaml


ROOT = Path(sys.argv.pop(1))


def fail(reason):
    raise ValueError(reason)


def decode(text, default=None):
    try:
        return json.loads(text)
    except ValueError:
        return default


def load_source(path, **scope):
    attributes = SimpleNamespace(**{
        name: lambda **options: options.get("default")
        for name in ("bool", "label", "string", "string_dict")
    })
    scope.update(
        attr=attributes,
        fail=fail,
        json=SimpleNamespace(decode=decode),
        load=lambda *_: None,
        repository_rule=lambda **options: SimpleNamespace(**options),
        type=lambda value: {str: "string", dict: "dict"}.get(builtins.type(value), builtins.type(value).__name__),
    )
    exec(compile(path.read_text(), str(path), "exec"), scope)
    return scope


ARCHIVES = load_source(ROOT / "bazel/ci_tools.bzl")
TOOLS = load_source(
    ROOT / "bazel/tools/repositories.bzl",
    ci_tools_extract=ARCHIVES["ci_tools_extract"],
)


def archive_bytes(member, payload):
    output = io.BytesIO()
    with tarfile.open(fileobj=output, mode="w:gz") as archive:
        entry = tarfile.TarInfo(member)
        entry.size = len(payload)
        entry.mode = 0o755
        archive.addfile(entry, io.BytesIO(payload))
    return output.getvalue()


class Repository:
    def __init__(self, root, row, filename, archive, source="primary", arch="x86_64"):
        self.root = root
        self.archive = archive
        self.digest = hashlib.sha256(archive).hexdigest()
        self.primary = "https://releases.invalid/" + filename
        self.blob = "https://registry.invalid/v2/example/tools/blobs/sha256:" + self.digest
        self.token = "https://registry.invalid/token?service=registry.invalid&scope=repository:example/tools:pull"
        self.source = source
        self.http = []
        self.os = SimpleNamespace(name="linux", arch=arch)
        self.attr = SimpleNamespace(
            ci_tools="manifest.yaml",
            row=row,
            build_file_content='exports_files(["nats-server"])\n',
            strip_top_directory=ARCHIVES["ci_tools_archive"].attrs["strip_top_directory"],
            executable="changie",
            rows={"linux_amd64": "changie", "linux_arm64": "changie-aarch64"},
        )
        self.path("manifest.yaml").write_text(
            "registry: registry.invalid/example/tools\ntools:\n"
            f"  - name: {row}\n"
            f"    digest: {self.digest}\n"
            f"    primary: {self.primary}\n"
            "    primary_source: github-release\n"
            "    second_source: ghcr-mirror\n"
            '    mirror_member: ""\n'
        )

    def path(self, path):
        return self.root / path

    def read(self, path):
        return self.path(path).read_text()

    def file(self, path, content):
        self.path(path).write_text(content)

    def delete(self, path):
        location = self.path(path)
        if location.is_dir():
            shutil.rmtree(location)
        else:
            location.unlink(missing_ok=True)

    def download(self, url, output, sha256=None, allow_fail=False, **_):
        if url.startswith("file:///nonexistent/"):
            content = self.archive if self.source == "cache" else None
        elif url.startswith("file://"):
            content = Path(url[len("file://"):]).read_bytes()
        else:
            self.http.append(url)
            if url == self.token:
                content = b'{"token":"anonymous-fixture"}'
            elif url == self.primary and self.source in ("primary", "bad-primary"):
                content = b"wrong primary bytes" if self.source == "bad-primary" else self.archive
            elif url == self.blob and self.source in ("mirror", "bad-primary", "bad-mirror"):
                content = b"wrong mirror bytes" if self.source == "bad-mirror" else self.archive
            else:
                content = None
        if content is None:
            if not allow_fail:
                raise OSError(url)
            return SimpleNamespace(success=False)
        digest = hashlib.sha256(content).hexdigest()
        if sha256 is not None and digest != sha256:
            raise ValueError("repository cache checksum mismatch")
        destination = self.path(output)
        destination.parent.mkdir(parents=True, exist_ok=True)
        destination.write_bytes(content)
        return SimpleNamespace(success=True, sha256=digest)

    def extract(self, archive, strip_prefix):
        with tempfile.TemporaryDirectory(dir=self.root) as temporary:
            with tarfile.open(self.path(archive), "r:gz") as bundle:
                bundle.extractall(temporary, filter="data")
            source = Path(temporary) / strip_prefix
            for path in source.iterdir():
                shutil.move(str(path), self.root / path.name)


class ArchiveBehavior(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory(prefix="ci-tools-bazel-")
        self.addCleanup(self.temporary.cleanup)
        self.root = Path(self.temporary.name)

    def test_existing_archive_caller_strips_its_directory_by_default(self):
        payload = b"upstream server bytes"
        context = Repository(self.root, "nats-server", "nats-v1.tar.gz", archive_bytes("nats-v1/nats-server", payload))
        ARCHIVES["ci_tools_archive"].implementation(context)
        self.assertEqual((self.root / "nats-server").read_bytes(), payload)
        self.assertFalse((self.root / "nats-v1").exists())

    def rootless(self, arch, row, source):
        payload = (row + " executable bytes").encode()
        context = Repository(self.root, row, row + ".tar.gz", archive_bytes("changie", payload), source, arch)
        context.attr.strip_top_directory = False
        TOOLS["ci_tool"].implementation(context)
        executable = self.root / "changie"
        self.assertEqual(executable.read_bytes(), payload)
        self.assertTrue(os.access(executable, os.X_OK))
        return context

    def test_rootless_amd64_primary(self):
        context = self.rootless("x86_64", "changie", "primary")
        self.assertEqual(context.http, [context.primary])

    def test_rootless_arm64_repository_cache(self):
        context = self.rootless("aarch64", "changie-aarch64", "cache")
        self.assertEqual(context.http, [])

    def test_rootless_arm64_mirror_after_unavailable_primary(self):
        context = self.rootless("arm64", "changie-aarch64", "mirror")
        self.assertEqual(context.http, [context.primary, context.token, context.blob])

    def test_primary_checksum_mismatch_does_not_fall_back(self):
        context = Repository(self.root, "changie", "changie.tar.gz", archive_bytes("changie", b"pinned"), "bad-primary")
        context.attr.strip_top_directory = False
        with self.assertRaises(ValueError):
            TOOLS["ci_tool"].implementation(context)
        self.assertEqual(context.http, [context.primary])
        self.assertFalse((self.root / "BUILD.bazel").exists())
        self.assertFalse((self.root / "changie").exists())

    def test_mirror_checksum_mismatch_does_not_extract(self):
        context = Repository(self.root, "changie", "changie.tar.gz", archive_bytes("changie", b"pinned"), "bad-mirror")
        context.attr.strip_top_directory = False
        with self.assertRaises(ValueError):
            TOOLS["ci_tool"].implementation(context)
        self.assertEqual(context.http, [context.primary, context.token, context.blob])
        self.assertFalse((self.root / "BUILD.bazel").exists())
        self.assertFalse((self.root / "changie").exists())

    def test_unsupported_host_refuses_before_download(self):
        context = Repository(self.root, "changie", "changie.tar.gz", archive_bytes("changie", b"pinned"), arch="riscv64")
        with self.assertRaises(ValueError):
            TOOLS["ci_tool"].implementation(context)
        self.assertEqual(context.http, [])
        self.assertFalse((self.root / "BUILD.bazel").exists())


class ReaderCensus(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory(prefix="ci-tool-readers-")
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        scripts = self.root / ".github/scripts"
        scripts.mkdir(parents=True)
        actions = self.root / ".github/actions"
        actions.mkdir()
        (actions / "mentions.yaml").write_text('description: "changie and changie-aarch64"\n')
        (scripts / "ci-tools-proof.sh").touch()
        for name in ("ci-tools.sh", "tool-fallback-row-call-sites.sh"):
            shutil.copy2(ROOT / ".github/scripts" / name, scripts / name)
        self.rows = ("changie", "changie-aarch64", "nats-server")
        self.manifest = self.root / ".github/ci-tools.yaml"
        document = yaml.safe_load((ROOT / ".github/ci-tools.yaml").read_text())
        document["tools"] = [row for row in document["tools"] if row["name"] in self.rows]
        self.manifest.write_text(yaml.safe_dump(document))
        self.module = [
            'archive = use_repo_rule("//bazel:ci_tools.bzl", "ci_tools_archive")',
            'host = use_repo_rule("//bazel/tools:repositories.bzl", "ci_tool")',
            'notes = {"linux_amd64": "changie"}',
            'unrelated(rows = {"linux_amd64": "changie-aarch64"})',
            '# row = "changie",',
            'archive(name = "server",',
            '    row = "nats-server",',
            ')',
            'host(name = "renderer",',
            '    rows = {',
            '        "linux_amd64": "changie",',
            '        "linux_arm64": "changie-aarch64",',
            '    },',
            ')',
            'archive(name = "other",',
            '    row = "nats-server-aarch64",',
            ')',
        ]

    def run_census(self):
        (self.root / "MODULE.bazel").write_text("\n".join(self.module) + "\n")
        return subprocess.run(
            ["bash", ".github/scripts/tool-fallback-row-call-sites.sh"],
            cwd=self.root,
            env=dict(os.environ, CI_TOOLS_MANIFEST=str(self.manifest)),
            capture_output=True,
            text=True,
            timeout=30,
        )

    def test_legacy_and_all_platform_rows_have_exact_active_reader_locations(self):
        result = self.run_census()
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        reported = {row: [] for row in self.rows}
        current = None
        for line in result.stdout.splitlines():
            if line.partition(":")[0] in reported:
                current = line.partition(":")[0]
            match = re.search(r"MODULE\.bazel:(\d+):", line)
            if match:
                self.assertIsNotNone(current)
                reported[current].append(int(match[1]))
        self.assertEqual(reported, {"changie": [11], "changie-aarch64": [12], "nats-server": [7]})

    def test_nonliteral_active_rows_cannot_be_reported_as_a_complete_census(self):
        self.module = self.module[:2] + [
            'platform_rows = {"linux_amd64": "changie", "linux_arm64": "changie-aarch64"}',
            'host(name = "renderer", rows = platform_rows)',
        ]
        (self.root / ".github/actions/readers.sh").write_text(
            "".join(f"ci_tools_digest {row}\n" for row in self.rows)
        )
        result = self.run_census()
        self.assertNotEqual(result.returncode, 0)
        self.assertNotIn("MODULE.bazel:", result.stdout)


if __name__ == "__main__":
    unittest.main(verbosity=2)
