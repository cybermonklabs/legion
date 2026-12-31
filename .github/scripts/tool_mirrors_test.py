"""Check publish-tool-mirrors.py: what it covers, and each of its decisions against a registry.

CoverageTest holds the publisher's manifest list to every manifest a reader names: the shell
helper's default (read from .github/scripts/ci-tools.sh), and each `ci_tools = "//..."` label of
MODULE.bazel and the files it includes, which bazel/ci_tools.bzl's repository rules read. A
manifest with a ghcr-mirror row that the publisher does not read is a copy no route fills. It also
holds the workflow's triggers and job conditions to the events its header names.

PublishTest runs the publisher with ORAS against `crane registry serve`, an OCI registry on
loopback, and serves the upstream assets from a local HTTP server. Each test uses its own
repository path in that registry, and reads the registry's request log to say which writes (POST,
PUT, PATCH, DELETE) each decision made.
"""

import contextlib
import dataclasses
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
import time
import unittest
import urllib.error
import urllib.request
import uuid
import zipfile
from pathlib import Path
from unittest import mock

import yaml

from ci_concurrency_test import Expression, truthy

ROOT = Path(__file__).resolve().parents[2]
SCRIPT = ROOT / ".github/scripts/publish-tool-mirrors.py"
WORKFLOW = ROOT / ".github/workflows/tool-mirrors.yaml"
SHELL_HELPER = ".github/scripts/ci-tools.sh"
# Starlark takes either quote; the label's package and name, by name.
INCLUDE = re.compile(r'^include\(\s*(["\'])//(?P<package>[^:"\']*):(?P<name>[^"\']+)\1\s*,?\s*\)', re.MULTILINE)
MANIFEST_LABEL = re.compile(r'\bci_tools\s*=\s*(["\'])//(?P<package>[^:"\']*):(?P<name>[^"\']+)\1')
# ci_tools__manifest's default: the manifest beside the helper's directory.
SHELL_DEFAULT = re.compile(r'printf \'%s\\n\' "\$here/([^"]+)"')
WRITES = ("POST", "PUT", "PATCH", "DELETE")


def load_publisher():
    spec = importlib.util.spec_from_file_location("publish_tool_mirrors", SCRIPT)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


publisher = load_publisher()


def label_path(package, name):
    return f"{package}/{name}" if package else name


def shell_default(root):
    """The manifest .github/scripts/ci-tools.sh reads when CI_TOOLS_MANIFEST is unset."""
    match = SHELL_DEFAULT.search((Path(root) / SHELL_HELPER).read_text())
    if not match:
        raise AssertionError(f"{SHELL_HELPER} names no default manifest this test can read")
    return os.path.normpath(os.path.join(os.path.dirname(SHELL_HELPER), match.group(1)))


def reader_manifests(root):
    """Every manifest a reader names: the shell helper's default, and each ci_tools label of
    MODULE.bazel and the module files it includes."""
    found, pending, seen = {shell_default(root)}, ["MODULE.bazel"], set()
    while pending:
        module = pending.pop()
        if module in seen:
            continue
        seen.add(module)
        text = (Path(root) / module).read_text()
        pending += [label_path(match["package"], match["name"]) for match in INCLUDE.finditer(text)]
        found |= {label_path(match["package"], match["name"]) for match in MANIFEST_LABEL.finditer(text)}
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


def starts(job, event, ref):
    """Whether the job's `if` lets it start for the event on the ref. An expression the evaluator
    cannot read raises, so it cannot pass as true."""
    condition = str(job.get("if", "true")).strip()
    if condition.startswith("${{") and condition.endswith("}}"):
        condition = condition[3:-2]
    context = {"github": {"event_name": event, "ref": ref}, "inputs": {}}
    return truthy(Expression(condition, context).evaluate())


class CoverageTest(unittest.TestCase):
    def test_every_ghcr_mirror_row_a_reader_fetches_is_published(self):
        self.assertEqual(".github/ci-tools.yaml", shell_default(ROOT))
        self.assertEqual([], uncovered(ROOT, publisher.MANIFESTS))
        rows = publisher.mirror_rows(ROOT, publisher.MANIFESTS)
        # The count is the control against a reader of nothing: these two files hold 79 rows today.
        self.assertGreater(len(rows), 70)
        self.assertIn(("bazel/tools/pins.yaml", "docker"), {(row.manifest, row.name) for row in rows})

    def test_a_manifest_the_publisher_skips_is_reported(self):
        with tempfile.TemporaryDirectory() as root:
            # A call split over lines, as a formatter writes a long one, and a call and a label in
            # single quotes.
            Path(root, "MODULE.bazel").write_text(
                'include(\n    "//extra:extra.MODULE.bazel",\n)\ninclude(\'//other:other.MODULE.bazel\')\n')
            Path(root, "extra").mkdir()
            Path(root, "extra/extra.MODULE.bazel").write_text('tool(ci_tools = "//extra:pins.yaml")\n')
            Path(root, "extra/pins.yaml").write_text(
                "registry: ghcr.io/a/b\ntools:\n  - name: kept\n    second_source: ghcr-mirror\n"
                "  - name: npm-row\n    second_source: npm\n")
            Path(root, "other").mkdir()
            Path(root, "other/other.MODULE.bazel").write_text("tool(ci_tools = '//other:pins.yaml')\n")
            Path(root, "other/pins.yaml").write_text(
                "registry: ghcr.io/a/b\ntools:\n  - name: quoted\n    second_source: ghcr-mirror\n")
            Path(root, ".github/scripts").mkdir(parents=True)
            Path(root, SHELL_HELPER).write_text('  printf \'%s\\n\' "$here/../shell.yaml"\n')
            Path(root, ".github/shell.yaml").write_text(
                "registry: ghcr.io/a/b\ntools:\n  - name: shell-row\n    second_source: ghcr-mirror\n")
            self.assertEqual([(".github/shell.yaml", "shell-row"), ("extra/pins.yaml", "kept"),
                              ("other/pins.yaml", "quoted")],
                             uncovered(root, ()))
            self.assertEqual([], uncovered(root, (".github/shell.yaml", "extra/pins.yaml", "other/pins.yaml")))

    def test_the_workflow_publishes_on_each_manifest_change(self):
        workflow = yaml.safe_load(WORKFLOW.read_text())
        triggers = workflow[True]  # PyYAML reads the key `on` as True.
        self.assertEqual(["main"], triggers["push"]["branches"])
        self.assertIn("workflow_dispatch", triggers)
        self.assertIn("schedule", triggers)
        expected = {*publisher.MANIFESTS, ".github/scripts/publish-tool-mirrors.py", ".github/workflows/tool-mirrors.yaml"}
        self.assertLessEqual(expected, set(triggers["push"]["paths"]))
        self.assertLessEqual(expected, set(triggers["pull_request"]["paths"]))

    def test_only_main_reaches_the_job_that_writes(self):
        workflow = yaml.safe_load(WORKFLOW.read_text())
        self.assertEqual({"contents": "read"}, workflow["permissions"])
        writers = {name for name, job in workflow["jobs"].items()
                   if (job.get("permissions") or {}).get("packages") == "write"}
        self.assertEqual({"publish"}, writers)
        publish, check = workflow["jobs"]["publish"], workflow["jobs"]["check"]
        main = "refs/heads/main"
        for event in ("push", "schedule", "workflow_dispatch"):
            self.assertTrue(starts(publish, event, main), event)
            self.assertFalse(starts(check, event, main), event)
        self.assertFalse(starts(publish, "workflow_dispatch", "refs/heads/feature"))
        self.assertFalse(starts(publish, "pull_request", "refs/pull/1/merge"))
        self.assertTrue(starts(check, "pull_request", "refs/pull/1/merge"))

        def runs(job):
            return [step.get("run", "") for step in job["steps"] if "publish-tool-mirrors.py" in step.get("run", "")]
        self.assertTrue(runs(publish) and not any("--check" in run for run in runs(publish)), runs(publish))
        self.assertTrue(runs(check) and all("--check" in run for run in runs(check)), runs(check))
        # One group for every writer, no expression in it, and no waiting run replaced.
        self.assertEqual({"group": "tool-mirrors-publish", "cancel-in-progress": False, "queue": "max"},
                         publish["concurrency"])
        # One check group for each pull request and head, and no running check cancelled: no event
        # stops a check of the same head, and a late event for an older head lands in its own group.
        self.assertEqual({"group": "tool-mirrors-check-${{ github.event.pull_request.number }}-"
                                   "${{ github.event.pull_request.head.sha }}",
                          "cancel-in-progress": False}, check["concurrency"])
        # Every step of both jobs runs: a step's `if` could switch off the fill or the check while
        # its job still starts.
        self.assertEqual([], [(name, step.get("name") or step.get("uses")) for name, job in workflow["jobs"].items()
                              for step in job["steps"] if "if" in step])


def digest_of(data):
    return hashlib.sha256(data).hexdigest()


class Assets(http.server.SimpleHTTPRequestHandler):
    """The asset directory, and three upstreams that misbehave:

      /truncated   promises eight bytes and sends four.
      /slow        sends 40 bytes, one each quarter second: 10 s, past a max_time of 1.
      /once/NAME   answers 404 to its first request, then serves the asset NAME.

    Each request's path is added to `seen`."""

    asked, seen = set(), []

    def do_GET(self):
        Assets.seen.append(self.path)
        if self.path.startswith("/once/"):
            if self.path not in Assets.asked:
                Assets.asked.add(self.path)
                return self.send_error(404)
            self.path = self.path.removeprefix("/once")
            return super().do_GET()
        if self.path not in ("/truncated", "/slow"):
            return super().do_GET()
        self.send_response(200)
        self.send_header("Content-Length", "8" if self.path == "/truncated" else "40")
        self.end_headers()
        self.close_connection = True
        if self.path == "/truncated":
            self.wfile.write(b"half")
            return
        with contextlib.suppress(OSError):  # curl hangs up at its max_time
            for _ in range(40):
                self.wfile.write(b"x")
                self.wfile.flush()
                time.sleep(0.25)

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
        handler = functools.partial(Assets, directory=str(cls.assets))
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
        cls.log, cls.logged = [], threading.Condition()
        threading.Thread(target=cls.read_log, daemon=True).start()
        # One try in place of ci_tools_curl's ladder of a minute; the test of the ladder adds a retry.
        publisher.CURL_ARGS = ("--retry", "0")

    @classmethod
    def read_log(cls):
        for line in cls.registry.stderr:
            with cls.logged:
                cls.log.append(line.rstrip("\n"))
                cls.logged.notify_all()

    @classmethod
    def tearDownClass(cls):
        cls.registry.kill()
        cls.registry.wait()
        cls.http.shutdown()

    def setUp(self):
        self.repo = f"{self.host}/legion/{self.id().rsplit('.', 1)[-1]}"
        self.rows = []
        self.mark = len(self.log)

    def writes(self):
        """The writes to this test's repository since the last call, as `METHOD path` lines from
        the registry's log. A request of its own marks where the log has caught up to."""
        marker = f"/v2/marker-{uuid.uuid4().hex}/tags/list"
        with contextlib.suppress(urllib.error.HTTPError):
            urllib.request.urlopen(f"http://{self.host}{marker}").close()
        with self.logged:
            self.assertTrue(self.logged.wait_for(lambda: any(marker in line for line in self.log[self.mark:]), 10))
            lines, self.mark = self.log[self.mark:], len(self.log)
        prefix = f"/v2/{self.repo.split('/', 1)[1]}/"
        requests = [line.split()[2:4] for line in lines if len(line.split()) >= 4]
        return [f"{method} {path}" for method, path in requests if method in WRITES and path.startswith(prefix)]

    def asset(self, name, data):
        (self.assets / name).write_bytes(data)
        return f"{self.base}/{name}"

    def row(self, name, data, url, member="", max_time=5):
        self.rows.append({"name": name, "version": "1.0", "digest": digest_of(data),
                          "second_source": "ghcr-mirror", "max_time": max_time,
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

    def push_file(self, name, data, tag):
        path = self.work / name
        path.write_bytes(data)
        pushed = subprocess.run(["oras", "push", "--plain-http", "--no-tty", f"{self.repo}:{tag}", name],
                                cwd=self.work, check=False, capture_output=True, text=True)
        self.assertEqual(0, pushed.returncode, pushed.stderr)

    def blob(self, data):
        result = self.oras("blob", "fetch", "--output", "-", f"{self.repo}@sha256:{digest_of(data)}")
        return result.stdout if result.returncode == 0 else None

    def tagged(self, tag):
        return self.oras("manifest", "fetch", "--descriptor", f"{self.repo}:{tag}").returncode == 0

    def names(self, tag, data):
        return f"sha256:{digest_of(data)}" in (publisher.Registry(True).tag_layers(f"{self.repo}:{tag}") or ())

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
        writes = self.writes()
        for data, tag in zip((whole, member, zipped), tags):
            self.assertEqual(data.decode(), self.blob(data))
            self.assertTrue(self.names(tag, data), tag)
            self.assertTrue(any(f"digest=sha256%3A{digest_of(data)}" in write for write in writes), writes)
            self.assertIn(f"PUT /v2/{self.repo.split('/', 1)[1]}/manifests/{tag}", writes)

    def test_holds_a_filled_row_and_writes_nothing(self):
        data = b"held\n"
        self.row("held", data, self.asset("held", data))
        self.assertEqual(0, self.publish()[0])
        self.assertTrue(self.writes(), "the fill wrote nothing, so the empty list below proves nothing")
        status, out, err = self.publish()
        self.assertEqual(0, status, err)
        self.assertIn("1 ghcr-mirror rows: 1 held", out)
        self.assertEqual([], self.writes())

    def test_repairs_a_missing_tag_from_the_package_s_own_blob(self):
        data = b"held blob\n"
        path = self.work / "loose"
        path.write_bytes(data)
        pushed = self.oras("blob", "push", f"{self.repo}@sha256:{digest_of(data)}", str(path))
        self.assertEqual(0, pushed.returncode, pushed.stderr)
        self.writes()
        # The upstream is down, so a fill from it would be cold: `tagged` proves it read the package.
        tag = self.row("loose", data, f"{self.dead}/loose")
        status, out, err = self.publish()
        self.assertEqual(0, status, err)
        self.assertIn(f"tagged {self.repo.rsplit('/', 1)[-1]}.yaml loose", out)
        self.assertTrue(self.names(tag, data))
        writes = self.writes()
        self.assertIn(f"PUT /v2/{self.repo.split('/', 1)[1]}/manifests/{tag}", writes)
        self.assertFalse(any(f"digest=sha256%3A{digest_of(data)}" in write for write in writes), writes)

    def test_tags_again_a_tag_that_names_other_bytes(self):
        data = b"pinned bytes\n"
        tag = self.row("moved", data, f"{self.dead}/moved")
        self.push_file("pinned", data, "elsewhere")
        self.push_file("other", b"other bytes\n", tag)
        self.assertFalse(self.names(tag, data))
        status, out, err = self.publish()
        self.assertEqual(0, status, err)
        self.assertIn("1 ghcr-mirror rows: 1 tagged", out)
        self.assertTrue(self.names(tag, data))

    def test_refuses_a_tag_whose_blob_is_gone(self):
        data = b"lost later\n"
        self.row("erased", data, self.asset("erased", data))
        self.assertEqual(0, self.publish()[0])
        name, path = self.repo.split("/", 1)
        request = urllib.request.Request(f"http://{name}/v2/{path}/blobs/sha256:{digest_of(data)}", method="DELETE")
        urllib.request.urlopen(request).close()
        self.writes()
        with mock.patch.object(publisher, "READ_BACK_WAITS", (0,)):
            status, out, err = self.publish()
        self.assertEqual(1, status, out)
        self.assertIn("the package lost this copy", err)
        self.assertIn("::erased: ", err)  # the refusal names the row
        self.assertIsNone(self.blob(data), "a lost copy is not filled again")
        self.assertEqual([], self.writes())

    def test_a_copy_another_run_writes_between_the_reads_is_not_lost(self):
        data = b"raced\n"
        tag = self.row("raced", data, self.asset("raced", data))
        run, reads = publisher.Registry.run, []

        def other_run_after_first_read(registry, *args, **kwargs):
            result = run(registry, *args, **kwargs)
            if "fetch" in args:
                reads.append(args)
                if len(reads) == 1:
                    self.push_file("raced", data, tag)
            return result

        with mock.patch.object(publisher.Registry, "run", other_run_after_first_read):
            status, _, err = self.publish()
        self.assertEqual(0, status, err)
        self.assertNotIn("lost", err)
        self.assertTrue(self.names(tag, data))

    def test_leaves_a_row_cold_when_its_upstream_does_not_answer(self):
        data = b"never served\n"
        tag = self.row("cold", data, f"{self.dead}/cold")
        status, out, err = self.publish()
        self.assertEqual(0, status, err)
        self.assertIn("cold ", out)
        self.assertIn("::warning", err)
        self.assertIsNone(self.blob(data))
        self.assertFalse(self.tagged(tag))
        self.assertEqual([], self.writes())

    def test_a_response_cut_short_is_an_outage_not_a_mismatch(self):
        self.row("cut", b"eight by", f"{self.base}/truncated")
        status, out, err = self.publish()
        self.assertEqual(0, status, err)
        self.assertIn("cold ", out)
        self.assertIn("curl exit 18", err)
        self.assertEqual([], self.writes())

    def test_a_download_still_running_at_max_time_is_an_outage(self):
        self.row("slow", b"x" * 40, f"{self.base}/slow", max_time=1)
        status, out, err = self.publish()
        self.assertEqual(0, status, err)
        self.assertIn("cold ", out)
        self.assertIn("curl exit 28", err)
        self.assertEqual([], self.writes())

    def test_retries_an_upstream_that_answers_404_once(self):
        data = b"there on the second ask\n"
        tag = self.row("once", data, f"{self.base}/once/{self.asset('once', data).rsplit('/', 1)[-1]}")
        with mock.patch.object(publisher, "CURL_ARGS", ("--retry", "1")):
            status, out, err = self.publish()
        self.assertEqual(0, status, err)
        self.assertIn("filled ", out)
        self.assertEqual(data.decode(), self.blob(data))
        self.assertTrue(self.names(tag, data))

    def test_a_row_whose_upstream_keeps_answering_404_stays_cold(self):
        self.row("gone", b"gone\n", f"{self.base}/no-such-asset")
        status, out, err = self.publish()
        self.assertEqual(0, status, err)
        self.assertIn("cold ", out)
        self.assertIn("::warning", err)
        self.assertIn("curl exit 22", err)
        self.assertEqual([], self.writes())

    def test_a_download_this_run_cannot_make_fails_the_row(self):
        url = self.asset("own", b"own\n")
        with self.assertRaisesRegex(publisher.RowError, "curl exit 23"):
            publisher.fetch(url, self.work / "no-such-directory" / "own", 5)
        with mock.patch.object(publisher, "CI_TOOLS", self.work / "no-such-helper.sh"), \
                self.assertRaisesRegex(publisher.RowError, "could not load"):
            publisher.fetch(url, self.work / "own", 5)

    def test_pushes_nothing_for_bytes_that_are_not_the_row_s(self):
        data = b"pinned\n"
        tag = self.row("swapped", data, self.asset("swapped", b"something else\n"))
        status, _, err = self.publish()
        self.assertEqual(1, status)
        self.assertIn(f"the row pins {digest_of(data)}", err)
        self.assertIsNone(self.blob(b"something else\n"))
        self.assertFalse(self.tagged(tag))
        self.assertEqual([], self.writes())

    def test_fails_a_row_whose_archive_lacks_the_member(self):
        archive = io.BytesIO()
        with zipfile.ZipFile(archive, "w") as bundle:
            bundle.writestr("elsewhere", b"x")
        self.row("misplaced", b"x", self.asset("misplaced.zip", archive.getvalue()), "dist/tool")
        status, _, err = self.publish()
        self.assertEqual(1, status)
        self.assertIn("holds no member dist/tool", err)
        self.assertEqual([], self.writes())

    def test_a_failed_upload_fails_the_row(self):
        data = b"refused upload\n"
        self.row("refused", data, self.asset("refused", data))
        push, dead = publisher.Registry.push, self.dead.removeprefix("http://")

        def push_to_a_registry_that_does_not_answer(registry, row, path):
            return push(registry, dataclasses.replace(row, registry=f"{dead}/legion/refused"), path)

        with mock.patch.object(publisher.Registry, "push", push_to_a_registry_that_does_not_answer):
            status, _, err = self.publish()
        self.assertEqual(1, status)
        self.assertIn("oras push", err)
        self.assertIn("failed", err)
        self.assertIsNone(self.blob(data))

    def test_a_blob_not_found_after_the_push_fails_the_row(self):
        data = b"vanishes\n"
        self.row("vanishes", data, self.asset("vanishes", data))
        present, pushed = publisher.Registry.blob_present, []
        original_push = publisher.Registry.push

        def push(registry, row, path):
            pushed.append(row)
            return original_push(registry, row, path)

        def blob_present(registry, ref):
            return False if pushed else present(registry, ref)

        with mock.patch.object(publisher.Registry, "push", push), \
                mock.patch.object(publisher.Registry, "blob_present", blob_present), \
                mock.patch.object(publisher, "READ_BACK_WAITS", (0,)):
            status, _, err = self.publish()
        self.assertEqual(1, status)
        self.assertIn("is still not found", err)

    def test_a_tag_that_does_not_name_the_blob_after_the_push_fails_the_row(self):
        data = b"untagged after\n"
        self.row("untagged", data, self.asset("untagged", data))
        layers, pushed = publisher.Registry.tag_layers, []
        original_push = publisher.Registry.push

        def push(registry, row, path):
            pushed.append(row)
            return original_push(registry, row, path)

        def tag_layers(registry, ref):
            return set() if pushed else layers(registry, ref)

        with mock.patch.object(publisher.Registry, "push", push), \
                mock.patch.object(publisher.Registry, "tag_layers", tag_layers), \
                mock.patch.object(publisher, "READ_BACK_WAITS", (0,)):
            status, _, err = self.publish()
        self.assertEqual(1, status)
        self.assertIn("does not name", err)

    def test_one_failed_row_does_not_stop_the_others(self):
        good = b"good\n"
        self.row("swapped", b"pinned\n", self.asset("swapped2", b"other\n"))
        tag = self.row("good", good, self.asset("good", good))
        status, out, _ = self.publish()
        self.assertEqual(1, status)
        self.assertIn("1 failed, 1 filled", out)
        self.assertTrue(self.names(tag, good))

    def test_check_pushes_nothing(self):
        data = b"checked\n"
        tag = self.row("checked", data, self.asset("checked", data))
        status, out, err = self.publish("--check")
        self.assertEqual(0, status, err)
        self.assertIn("would-fill ", out)
        self.assertIsNone(self.blob(data))
        self.assertFalse(self.tagged(tag))
        self.assertEqual([], self.writes())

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

    def test_a_mirror_from_curl_could_read_as_an_option_fails_before_any_download(self):
        config = self.work / "curl-config"
        config.write_text(f'url = "{self.base}/from-config"\n')
        self.row("option", b"x", f"--config={config}")
        status, out, err = self.publish("--check")
        self.assertEqual(1, status, out)
        self.assertIn("not an http or https URL", err)
        self.assertNotIn("/from-config", Assets.seen)

    def test_a_mirror_from_that_is_not_text_names_its_row(self):
        self.row("number", b"x", 123)
        status, out, err = self.publish("--check")
        self.assertEqual(1, status, out)
        self.assertIn("row number has mirror_from '123', not an http or https URL", err)


if __name__ == "__main__":
    unittest.main()
