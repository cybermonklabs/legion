"""Check publish-tool-mirrors.py: what it covers, and each of its decisions against a registry.

CoverageTest holds the publisher's manifest list to every manifest a reader names: the shell
helper's default (.github/ci-tools.yaml), and each `ci_tools = "//..."` label of MODULE.bazel and
the files it includes, which bazel/ci_tools.bzl's repository rules read. A manifest with a
ghcr-mirror row that the publisher does not read is a copy no route fills.

PublishTest runs the publisher with ORAS against `crane registry serve`, an OCI registry on
loopback, and serves the upstream assets from a local HTTP server. Each test uses its own
repository path in that registry.
"""

import contextlib
import functools
import hashlib
import http.server
import importlib.util
import io
import os
import re
import socket
import subprocess
import tarfile
import tempfile
import threading
import unittest
import urllib.request
import zipfile
from pathlib import Path

import yaml

ROOT = Path(__file__).resolve().parents[2]
SCRIPT = ROOT / ".github/scripts/publish-tool-mirrors.py"
WORKFLOW = ROOT / ".github/workflows/tool-mirrors.yaml"
SHELL_DEFAULT = ".github/ci-tools.yaml"
INCLUDE = re.compile(r'^include\("//([^:"]*):([^"]+)"\)', re.MULTILINE)
MANIFEST_LABEL = re.compile(r'\bci_tools\s*=\s*"//([^:"]*):([^"]+)"')


def load_publisher():
    spec = importlib.util.spec_from_file_location("publish_tool_mirrors", SCRIPT)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


publisher = load_publisher()


def label_path(package, name):
    return f"{package}/{name}" if package else name


def reader_manifests(root):
    """Every manifest a reader names: the shell helper's default, and each ci_tools label of
    MODULE.bazel and the module files it includes."""
    found, pending, seen = {SHELL_DEFAULT}, ["MODULE.bazel"], set()
    while pending:
        module = pending.pop()
        if module in seen:
            continue
        seen.add(module)
        text = (Path(root) / module).read_text()
        pending += [label_path(*match) for match in INCLUDE.findall(text)]
        found |= {label_path(*match) for match in MANIFEST_LABEL.findall(text)}
    return sorted(found)


def uncovered(root, published):
    """(manifest, row) for each ghcr-mirror row of a reader's manifest the publisher skips."""
    missing = []
    for manifest in reader_manifests(root):
        if manifest in published:
            continue
        document = yaml.safe_load((Path(root) / manifest).read_text()) or {}
        missing += [(manifest, row.get("name")) for row in document.get("tools") or []
                    if row.get("second_source") == "ghcr-mirror"]
    return missing


class CoverageTest(unittest.TestCase):
    def test_every_ghcr_mirror_row_a_reader_fetches_is_published(self):
        self.assertEqual([], uncovered(ROOT, publisher.MANIFESTS))
        rows = publisher.mirror_rows(ROOT, publisher.MANIFESTS)
        # The count is the control against a reader of nothing: these two files hold 77 rows today.
        self.assertGreater(len(rows), 70)
        self.assertIn(("bazel/tools/pins.yaml", "docker"), {(row.manifest, row.name) for row in rows})

    def test_a_manifest_the_publisher_skips_is_reported(self):
        with tempfile.TemporaryDirectory() as root:
            Path(root, "MODULE.bazel").write_text('include("//extra:extra.MODULE.bazel")\n')
            Path(root, "extra").mkdir()
            Path(root, "extra/extra.MODULE.bazel").write_text('tool(ci_tools = "//extra:pins.yaml")\n')
            Path(root, "extra/pins.yaml").write_text(
                "registry: ghcr.io/a/b\ntools:\n  - name: kept\n    second_source: ghcr-mirror\n"
                "  - name: npm-row\n    second_source: npm\n")
            Path(root, ".github").mkdir()
            Path(root, SHELL_DEFAULT).write_text("registry: ghcr.io/a/b\ntools: []\n")
            self.assertEqual([("extra/pins.yaml", "kept")], uncovered(root, (SHELL_DEFAULT,)))
            self.assertEqual([], uncovered(root, (SHELL_DEFAULT, "extra/pins.yaml")))

    def test_the_workflow_publishes_on_each_manifest_change(self):
        workflow = yaml.safe_load(WORKFLOW.read_text())
        triggers = workflow[True]  # PyYAML reads the key `on` as True.
        paths = set(triggers["push"]["paths"])
        self.assertEqual(["main"], triggers["push"]["branches"])
        self.assertIn("workflow_dispatch", triggers)
        expected = {*publisher.MANIFESTS, ".github/scripts/publish-tool-mirrors.py", ".github/workflows/tool-mirrors.yaml"}
        self.assertLessEqual(expected, paths)
        self.assertLessEqual(expected, set(triggers["pull_request"]["paths"]))
        runs = [step.get("run", "") for job in workflow["jobs"].values() for step in job["steps"]]
        self.assertTrue(any("publish-tool-mirrors.py" in run for run in runs))


def digest_of(data):
    return hashlib.sha256(data).hexdigest()


class Quiet(http.server.SimpleHTTPRequestHandler):
    def log_message(self, *args):
        pass


class PublishTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.work = Path(tempfile.mkdtemp())
        os.environ["DOCKER_CONFIG"] = str(cls.work / "docker")  # no runner login is read
        (cls.work / "docker").mkdir()
        cls.assets = cls.work / "assets"
        cls.assets.mkdir()
        handler = functools.partial(Quiet, directory=str(cls.assets))
        cls.http = http.server.ThreadingHTTPServer(("127.0.0.1", 0), handler)
        threading.Thread(target=cls.http.serve_forever, daemon=True).start()
        cls.base = f"http://127.0.0.1:{cls.http.server_address[1]}"
        with socket.socket() as closed:
            closed.bind(("127.0.0.1", 0))
            cls.dead = f"http://127.0.0.1:{closed.getsockname()[1]}"
        cls.registry = subprocess.Popen(["crane", "registry", "serve", "--address", "127.0.0.1:0"],
                                        stderr=subprocess.PIPE, text=True)
        line = cls.registry.stderr.readline()
        match = re.search(r"serving on port (\d+)", line)
        if not match:
            cls.registry.kill()
            raise RuntimeError(f"crane registry serve printed {line!r}")
        cls.host = f"127.0.0.1:{match.group(1)}"
        threading.Thread(target=cls.registry.stderr.read, daemon=True).start()
        publisher.FETCH_ATTEMPTS = 1

    @classmethod
    def tearDownClass(cls):
        cls.registry.kill()
        cls.registry.wait()
        cls.http.shutdown()

    def setUp(self):
        self.repo = f"{self.host}/legion/{self.id().rsplit('.', 1)[-1]}"
        self.rows = []

    def asset(self, name, data):
        (self.assets / name).write_bytes(data)
        return f"{self.base}/{name}"

    def row(self, name, data, url, member=""):
        self.rows.append({"name": name, "version": "1.0", "digest": digest_of(data),
                          "second_source": "ghcr-mirror", "max_time": 5,
                          "mirror_from": url, "mirror_member": member})
        return f"tool-{name}-1.0-{digest_of(data)[:8]}"

    def publish(self, *flags):
        manifest = self.work / f"{self.repo.rsplit('/', 1)[-1]}.yaml"
        manifest.write_text(yaml.safe_dump({"registry": self.repo, "tools": self.rows}))
        out, err = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            status = publisher.main(["--plain-http", *flags, "--root", str(self.work), manifest.name])
        return status, out.getvalue(), err.getvalue()

    def oras(self, *args):
        return subprocess.run(["oras", *args, "--plain-http"], check=False, capture_output=True, text=True)

    def blob(self, data):
        result = self.oras("blob", "fetch", "--output", "-", f"{self.repo}@sha256:{digest_of(data)}")
        return result.stdout if result.returncode == 0 else None

    def tagged(self, tag):
        return self.oras("manifest", "fetch", "--descriptor", f"{self.repo}:{tag}").returncode == 0

    def test_fills_a_file_a_tar_member_and_a_zip_member_under_their_digests(self):
        whole = b"#!/bin/sh\necho whole\n"
        member = b"#!/bin/sh\necho tar member\n"
        zipped = b"#!/bin/sh\necho zip member\n"
        tar = io.BytesIO()
        with tarfile.open(fileobj=tar, mode="w:gz") as bundle:
            entry = tarfile.TarInfo("./tool")
            entry.size = len(member)
            bundle.addfile(entry, io.BytesIO(member))
        archive = io.BytesIO()
        with zipfile.ZipFile(archive, "w") as bundle:
            bundle.writestr("dist/bin/tool", zipped)
        tags = [self.row("whole", whole, self.asset("whole", whole)),
                self.row("tarred", member, self.asset("tool.tar.gz", tar.getvalue()), "./tool"),
                self.row("zipped", zipped, self.asset("tool.zip", archive.getvalue()), "dist/bin/tool")]
        status, out, err = self.publish()
        self.assertEqual(0, status, err)
        self.assertIn("3 ghcr-mirror rows: 3 filled", out)
        for data, tag in zip((whole, member, zipped), tags):
            self.assertEqual(data.decode(), self.blob(data))
            self.assertTrue(self.tagged(tag), tag)
        status, out, err = self.publish()
        self.assertEqual(0, status, err)
        self.assertIn("3 ghcr-mirror rows: 3 held", out)

    def test_repairs_a_missing_tag_from_the_package_s_own_blob(self):
        data = b"held blob\n"
        path = self.work / "loose"
        path.write_bytes(data)
        pushed = self.oras("blob", "push", f"{self.repo}@sha256:{digest_of(data)}", str(path))
        self.assertEqual(0, pushed.returncode, pushed.stderr)
        # The upstream is down, so a fill from it would be cold: `tagged` proves it read the package.
        tag = self.row("loose", data, f"{self.dead}/loose")
        status, out, err = self.publish()
        self.assertEqual(0, status, err)
        self.assertIn(f"tagged {self.repo.rsplit('/', 1)[-1]}.yaml loose", out)
        self.assertTrue(self.tagged(tag))

    def test_refuses_a_tag_whose_blob_is_gone(self):
        data = b"lost later\n"
        self.row("lost", data, self.asset("lost", data))
        self.assertEqual(0, self.publish()[0])
        name, path = self.repo.split("/", 1)
        request = urllib.request.Request(f"http://{name}/v2/{path}/blobs/sha256:{digest_of(data)}", method="DELETE")
        urllib.request.urlopen(request).close()
        status, out, err = self.publish()
        self.assertEqual(1, status, out)
        self.assertIn("the package lost this copy", err)
        self.assertIsNone(self.blob(data), "a lost copy is not filled again")

    def test_leaves_a_row_cold_when_its_upstream_does_not_answer(self):
        data = b"never served\n"
        tag = self.row("cold", data, f"{self.dead}/cold")
        status, out, err = self.publish()
        self.assertEqual(0, status, err)
        self.assertIn("cold ", out)
        self.assertIn("::warning", err)
        self.assertIsNone(self.blob(data))
        self.assertFalse(self.tagged(tag))

    def test_fails_a_row_whose_upstream_answers_404(self):
        self.row("gone", b"gone\n", f"{self.base}/no-such-asset")
        status, _, err = self.publish()
        self.assertEqual(1, status)
        self.assertIn("answered 404", err)

    def test_pushes_nothing_for_bytes_that_are_not_the_row_s(self):
        data = b"pinned\n"
        tag = self.row("swapped", data, self.asset("swapped", b"something else\n"))
        status, _, err = self.publish()
        self.assertEqual(1, status)
        self.assertIn(f"the row pins {digest_of(data)}", err)
        self.assertIsNone(self.blob(b"something else\n"))
        self.assertFalse(self.tagged(tag))

    def test_fails_a_row_whose_archive_lacks_the_member(self):
        archive = io.BytesIO()
        with zipfile.ZipFile(archive, "w") as bundle:
            bundle.writestr("elsewhere", b"x")
        self.row("misplaced", b"x", self.asset("misplaced.zip", archive.getvalue()), "dist/tool")
        status, _, err = self.publish()
        self.assertEqual(1, status)
        self.assertIn("holds no member dist/tool", err)

    def test_one_failed_row_does_not_stop_the_others(self):
        good = b"good\n"
        self.row("swapped", b"pinned\n", self.asset("swapped2", b"other\n"))
        tag = self.row("good", good, self.asset("good", good))
        status, out, _ = self.publish()
        self.assertEqual(1, status)
        self.assertIn("1 failed, 1 filled", out)
        self.assertTrue(self.tagged(tag))

    def test_check_pushes_nothing(self):
        data = b"checked\n"
        tag = self.row("checked", data, self.asset("checked", data))
        status, out, err = self.publish("--check")
        self.assertEqual(0, status, err)
        self.assertIn("would-fill ", out)
        self.assertIsNone(self.blob(data))
        self.assertFalse(self.tagged(tag))

    def test_a_registry_that_does_not_answer_fails_the_row(self):
        self.repo = f"{self.dead.removeprefix('http://')}/legion/dead"
        self.row("unreachable", b"x", self.asset("unreachable", b"x"))
        status, _, err = self.publish()
        self.assertEqual(1, status)
        self.assertIn("oras could not read", err)

    def test_a_manifest_with_no_ghcr_mirror_row_is_no_pass(self):
        status, _, err = self.publish()
        self.assertEqual(1, status)
        self.assertIn("nothing was checked", err)


if __name__ == "__main__":
    unittest.main()
