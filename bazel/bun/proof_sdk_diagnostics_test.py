import os
import shutil
import signal
import subprocess
import sys
import tarfile
import tempfile
import time
import unittest
from pathlib import Path
from types import SimpleNamespace

import proof_sdk_diagnostics as diagnostics

HERE = Path(__file__).resolve().parent


class FetchFailure(Exception):
    pass


def executable(path, body):
    path.write_text(body)
    path.chmod(0o755)
    return path


def rule_namespace():
    def fail(message):
        raise FetchFailure(message)

    namespace = {
        "load": lambda *args: None,
        "Label": lambda value: value,
        "attr": SimpleNamespace(label=lambda **kwargs: None),
        "repository_rule": lambda **kwargs: None,
        "fail": fail,
        "copy_bun_install_inputs": lambda *args: None,
    }
    path = HERE / "proof_sdk_offline.bzl"
    exec(compile(path.read_text(), str(path), "exec"), namespace)
    return namespace


class RepositoryFixture:
    def __init__(self, root, stage="success", collector=None):
        self.root = root
        self.stage = stage
        self.calls = []
        self.payload_result = None
        project = self.root / "work/project"
        (project / "packages/pi-legion").mkdir(parents=True)
        (project / "package.json").write_text('{"workspaces":["packages/pi-legion"]}')
        (project / "bun.lock").write_text("copied-lock\n")
        (project / "packages/pi-legion/package.json").write_text('{"name":"fixture"}')
        self.bin = root / "fixture-bin"
        self.bin.mkdir()
        self.tar = shutil.which("tar")
        if not self.tar:
            raise RuntimeError("fixture requires its declared tar tool")
        self.bun = executable(self.bin / "bun-fixture", f'''#!/usr/bin/env python3
import os
import sys
import time
from pathlib import Path
root = Path({str(root)!r})
args = sys.argv[1:]
if args[0] == "-e":
    Path(os.environ["SEED_MANIFEST"]).write_text('{{"name":"role-skill-cache"}}')
elif "--cwd" in args:
    if {stage!r} == "seed-failure":
        sys.exit(19)
    seed = Path(args[args.index("--cwd") + 1])
    (seed / "bun.lock").write_text("generated-lock")
    for name in ("@T@sha512-one@@@1", "@T@sha512-two@@@1"):
        path = Path(os.environ["BUN_INSTALL_CACHE_DIR"]) / name
        path.mkdir(parents=True)
        (path / "payload").write_text("archive fixture")
else:
    with (root / "work/diagnostics/proxy.log").open("a") as log:
        log.write("ci-fault-proxy: pass GET http://registry.npmjs.org/private?token=SECRET\\n")
        if {stage!r} == "refusal":
            log.write("ci-fault-proxy: 504 CONNECT api.github.com:443\\n")
    if {stage!r} == "frozen-timeout":
        (root / "reached").write_text("frozen")
        time.sleep(30)
    if {stage!r} == "frozen-failure":
        sys.exit(23)
''')
        self.proxy = executable(self.bin / "proxy-fixture.py", '''#!/usr/bin/env python3
import sys
import time
from pathlib import Path
args = sys.argv[1:]
print("ci-fault-proxy: 504 CONNECT api.github.com:443", file=sys.stderr, flush=True)
print("ci-fault-proxy: pass CONNECT registry.npmjs.org:443", file=sys.stderr, flush=True)
Path(args[args.index("--port-file") + 1]).write_text("12345")
time.sleep(30)
''')
        executable(self.bin / "curl", '''#!/usr/bin/env python3
import sys
sys.exit(56 if sys.argv[-1] == "https://api.github.com/meta" else 0)
''')
        executable(self.bin / "tar", f'''#!/usr/bin/env python3
import os
import sys
import time
from pathlib import Path
if {stage!r} == "tar-failure":
    print("fixture final tar failed", file=sys.stderr)
    sys.exit(27)
if {stage!r} == "tar-timeout":
    Path({str(root / "reached")!r}).write_text("tar")
    time.sleep(30)
os.execv({self.tar!r}, [{self.tar!r}, *sys.argv[1:]])
''')
        self.attr = SimpleNamespace(
            _manifest=project / "package.json",
            _bun=self.bun,
            _script=HERE / "proof-sdk-offline.sh",
            _proxy=self.proxy,
            _diagnostics=collector or HERE / "proof_sdk_diagnostics.py",
            _rule=HERE / "proof_sdk_offline.bzl",
        )

    def path(self, value):
        path = Path(value)
        return str(path if path.is_absolute() else self.root / path)

    def watch(self, path):
        pass

    def execute(self, argv, environment=None, timeout=None, **kwargs):
        argv = [str(arg) for arg in argv]
        self.calls.append((argv, timeout))
        env = dict(os.environ)
        env.update(environment or {})
        env["PATH"] = str(self.bin) + os.pathsep + os.environ["PATH"]
        child = subprocess.Popen(
            argv, cwd=self.root, env=env, stdout=subprocess.PIPE,
            stderr=subprocess.PIPE, text=True, start_new_session=True,
        )
        payload = timeout == 300
        try:
            if payload and self.stage.endswith("timeout"):
                deadline = time.monotonic() + 30
                while not (self.root / "reached").exists():
                    if child.poll() is not None or time.monotonic() >= deadline:
                        raise AssertionError("fixture child did not reach its timed phase")
                    time.sleep(0.01)
                stdout, stderr = child.communicate(timeout=0.1)
            else:
                stdout, stderr = child.communicate(timeout=timeout)
            result = SimpleNamespace(return_code=child.returncode, stdout=stdout, stderr=stderr)
        except subprocess.TimeoutExpired:
            os.killpg(child.pid, signal.SIGKILL)
            child.communicate()
            result = SimpleNamespace(return_code=256, stdout="", stderr="Timed out")
        finally:
            if child.poll() is None:
                os.killpg(child.pid, signal.SIGKILL)
                child.communicate()
        if payload:
            self.payload_result = result
        return result

    def delete(self, path):
        shutil.rmtree(self.root / path)

    def file(self, path, content):
        (self.root / path).write_text(content)

    def run(self):
        rule_namespace()["_proof_sdk_fetch_repository_impl"](self)


class FetchBoundaryTest(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.root = Path(self.temporary.name)

    def test_success_has_no_report_and_exports_only_the_original_payload(self):
        fixture = RepositoryFixture(self.root)
        fixture.run()
        self.assertEqual(fixture.payload_result.return_code, 0)
        self.assertFalse((self.root / "work").exists())
        self.assertEqual(len(fixture.calls), 2)
        with tarfile.open(self.root / "fetch") as archive:
            names = archive.getnames()
            self.assertIn("./cache/@T@sha512-one@@@1/payload", names)
            self.assertFalse(any("diagnostic" in name or "seed" in name for name in names))
            log = archive.extractfile("./proxy.log").read().decode()
        self.assertEqual(log, "# proof-sdk-offline fetch: the cold frozen install exited 0\n"
                         "ci-fault-proxy: pass GET http://registry.npmjs.org/private?token=SECRET\n")
        expected = self.root / "expected"
        (expected / "cache/@T@sha512-one@@@1").mkdir(parents=True)
        (expected / "cache/@T@sha512-two@@@1").mkdir()
        for name in ("one", "two"):
            (expected / f"cache/@T@sha512-{name}@@@1/payload").write_text("archive fixture")
        (expected / "proxy.log").write_text(log)
        archive = self.root / "expected.tar"
        subprocess.run(
            [fixture.tar, "--sort=name", "--mtime=@0", "--owner=0", "--group=0",
             "-C", str(expected), "-cf", str(archive), "."],
            check=True, capture_output=True, timeout=5,
        )
        self.assertEqual((self.root / "fetch").read_bytes(), archive.read_bytes())

    def test_timed_frozen_child_keeps_live_phase_and_sanitized_proxy_evidence(self):
        fixture = RepositoryFixture(self.root, "frozen-timeout")
        with self.assertRaises(FetchFailure) as caught:
            fixture.run()
        text = str(caught.exception)
        self.assertIn("Timed out", text)
        self.assertIn("enter frozen-install", text)
        self.assertNotIn("exit frozen-install", text)
        self.assertIn("pass GET registry.npmjs.org", text)
        self.assertNotIn("SECRET", text)
        self.assertNotIn("/private", text)
        self.assertTrue((self.root / "work").exists())
        self.assertEqual(fixture.calls[-1][1], 1)

    def test_outer_tar_timeout_is_not_misattributed_to_the_helper(self):
        fixture = RepositoryFixture(self.root, "tar-timeout")
        with self.assertRaises(FetchFailure) as caught:
            fixture.run()
        text = str(caught.exception)
        self.assertIn("Timed out", text)
        self.assertIn("exit helper 0", text)
        self.assertIn("enter final-tar", text)
        self.assertNotIn("exit final-tar", text)

    def test_seed_and_final_tar_failures_preserve_shell_status(self):
        for stage, status, phase in (("seed-failure", 19, "seed-install"),
                                     ("tar-failure", 27, "final-tar")):
            with self.subTest(stage=stage), tempfile.TemporaryDirectory() as temporary:
                fixture = RepositoryFixture(Path(temporary), stage)
                with self.assertRaises(FetchFailure) as caught:
                    fixture.run()
                self.assertEqual(fixture.payload_result.return_code, status)
                self.assertIn(phase, str(caught.exception))
                if stage == "tar-failure":
                    self.assertIn("fixture final tar failed", str(caught.exception))

    def test_frozen_failure_and_refusal_keep_original_fault_policy(self):
        for stage, outcome in (("frozen-failure", 1), ("refusal", 0)):
            with self.subTest(stage=stage), tempfile.TemporaryDirectory() as temporary:
                fixture = RepositoryFixture(Path(temporary), stage)
                if outcome:
                    with self.assertRaises(FetchFailure) as caught:
                        fixture.run()
                    self.assertIn("status 23", str(caught.exception))
                else:
                    fixture.run()
                    with tarfile.open(Path(temporary) / "fetch") as archive:
                        log = archive.extractfile("./proxy.log").read()
                    self.assertIn(b"ci-fault-proxy: 504 CONNECT api.github.com:443\n", log)
                self.assertEqual(fixture.payload_result.return_code, outcome)

    def test_collector_failure_or_timeout_cannot_replace_the_original_error(self):
        for body in ("import sys; print('UNSAFE SECRET'); sys.exit(31)",
                     "import time; time.sleep(30)"):
            with self.subTest(body=body), tempfile.TemporaryDirectory() as temporary:
                root = Path(temporary)
                collector = root / "collector.py"
                collector.write_text(body)
                fixture = RepositoryFixture(root, "tar-failure", collector)
                with self.assertRaises(FetchFailure) as caught:
                    fixture.run()
                text = str(caught.exception)
                self.assertIn("fixture final tar failed", text)
                self.assertIn("diagnostics incomplete", text)
                self.assertNotIn("UNSAFE SECRET", text)
                self.assertEqual(fixture.payload_result.return_code, 27)

    def test_unwritable_diagnostic_destination_does_not_change_child_status(self):
        fixture = RepositoryFixture(self.root, "seed-failure")
        (self.root / "work/diagnostics").write_text("not a directory")
        with self.assertRaises(FetchFailure) as caught:
            fixture.run()
        self.assertEqual(fixture.payload_result.return_code, 19)
        self.assertIn("incomplete", str(caught.exception))


class CollectorTest(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.root = Path(self.temporary.name)
        self.project = self.root / "project"
        self.project.mkdir()
        self.evidence = self.root / "evidence"
        self.evidence.mkdir()

    def identify(self, tools=()):
        diagnostics.identify(self.project, tools, self.evidence)
        return (self.evidence / "identities").read_text()

    def collect(self):
        result = subprocess.run(
            [sys.executable, "-I", "-S", str(HERE / "proof_sdk_diagnostics.py"),
             "collect", str(self.evidence)],
            capture_output=True, timeout=2,
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stderr, b"")
        self.assertLessEqual(len(result.stdout), 16384)
        return result.stdout.decode()

    def test_hashes_actual_copied_bytes_and_generated_seed_bytes(self):
        (self.project / "package.json").write_bytes(b"abc")
        (self.project / "bun.lock").write_bytes(b"lock")
        (self.project / "packages/workspace").mkdir(parents=True)
        (self.project / "packages/workspace/package.json").write_bytes(b"manifest")
        (self.project / "packages/local.tgz").write_bytes(b"tarball")
        (self.project / "patches").mkdir()
        (self.project / "patches/fix.patch").write_bytes(b"patch")
        tool = self.root / "bun"
        tool.write_bytes(b"tool")
        first = self.identify([("bun", tool)])
        self.assertIn("ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad package.json", first)
        for name in ("bun.lock", "packages/workspace/package.json", "packages/local.tgz", "patches/fix.patch", "tool/bun"):
            self.assertIn(name, first)
        (self.evidence / "seed-package.json").write_bytes(b"abc")
        (self.evidence / "seed-bun.lock").write_bytes(b"lock")
        report = self.collect()
        self.assertIn("ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad seed-package.json", report)
        self.assertIn("status=complete", report)
        before_seed = next(line.split()[1] for line in report.splitlines() if line.startswith("aggregate "))
        (self.evidence / "seed-bun.lock").write_bytes(b"changed seed")
        after_seed = next(line.split()[1] for line in self.collect().splitlines() if line.startswith("aggregate "))
        self.assertNotEqual(before_seed, after_seed)
        (self.project / "packages/local.tgz").write_bytes(b"changed")
        second = self.identify([("bun", tool)])
        first_aggregate = next(line.split()[1] for line in first.splitlines() if line.startswith("aggregate "))
        second_aggregate = next(line.split()[1] for line in second.splitlines() if line.startswith("aggregate "))
        self.assertNotEqual(first_aggregate, second_aggregate)
        for relative in ("package.json", "bun.lock", "packages/workspace/package.json",
                         "patches/fix.patch"):
            before = second_aggregate
            (self.project / relative).write_bytes(b"changed input")
            second = self.identify([("bun", tool)])
            second_aggregate = next(line.split()[1] for line in second.splitlines() if line.startswith("aggregate "))
            self.assertNotEqual(before, second_aggregate, relative)
        tool.write_bytes(b"changed tool")
        changed_tool = self.identify([("bun", tool)])
        tool_aggregate = next(line.split()[1] for line in changed_tool.splitlines() if line.startswith("aggregate "))
        self.assertNotEqual(second_aggregate, tool_aggregate)

    def test_file_and_byte_bounds_are_explicitly_incomplete(self):
        for number in range(300):
            (self.project / f"file-{number:03}").write_bytes(b"x")
        text = self.identify()
        self.assertLessEqual(len(text.encode()), 3584)
        self.assertIn("incomplete", text)
        self.assertIn("file-limit", text)
        self.assertIn("listing-limit", text)
        self.assertLessEqual(text.count("input "), 254)
        shutil.rmtree(self.project)
        self.project.mkdir()
        with (self.project / "oversized").open("wb") as handle:
            handle.truncate(256 * 1024 * 1024 + 1)
        text = self.identify()
        self.assertIn("byte-limit", text)
        self.assertIn("incomplete", text)

    def test_expired_hash_deadline_does_not_claim_complete_identity(self):
        (self.project / "file").write_bytes(b"abc")
        diagnostics.identify(self.project, (), self.evidence, deadline=time.monotonic() - 1)
        text = (self.evidence / "identities").read_text()
        self.assertIn("time-limit", text)
        self.assertIn("incomplete", text)

    def test_valid_evidence_sections_stay_bounded_when_every_section_is_full(self):
        (self.evidence / "phases").write_text("1234567890.123456 enter frozen-install\n" * 200)
        (self.evidence / "proxy.log").write_text("ci-fault-proxy: pass CONNECT registry.npmjs.org:443\n" * 200)
        for number in range(100):
            (self.project / f"input-{number}").write_bytes(b"x")
        self.identify()
        report = self.collect()
        self.assertIn("frozen-install", report)
        self.assertIn("registry.npmjs.org", report)
        self.assertIn("aggregate ", report)
        self.assertIn("incomplete", report)

    def test_recent_excerpt_never_prints_paths_credentials_headers_or_unknown_hosts(self):
        log = self.evidence / "proxy.log"
        log.write_text("ci-fault-proxy: pass CONNECT registry.npmjs.org:443\n" * 200 +
                       "ci-fault-proxy: pass GET http://user:SECRET@registry.npmjs.org/private?key=SECRET\n"
                       "ci-fault-proxy: 502 CONNECT api.github.com:443: [Errno 28] SECRET\n"
                       "ci-fault-proxy: 504 CONNECT secret-host.invalid:443\n"
                       "Authorization: Bearer SECRET\n"
                       "ci-fault-proxy: pass GET http://registry.npmjs.org?SECRET\n")
        before = log.read_bytes()
        report = self.collect()
        self.assertIn("pass GET registry.npmjs.org", report)
        self.assertIn("502 CONNECT api.github.com", report)
        self.assertIn("504 CONNECT other", report)
        for secret in ("SECRET", "private", "user:", "Authorization", "secret-host", "http://"):
            self.assertNotIn(secret, report)
        self.assertIn("incomplete", report)
        self.assertEqual(log.read_bytes(), before)

    def test_missing_fifo_and_oversized_records_are_bounded_without_raw_dump(self):
        report = self.collect()
        self.assertIn("missing", report)
        os.mkfifo(self.evidence / "phases")
        (self.evidence / "proxy.log").write_bytes(b"SECRET" * 20000)
        (self.evidence / "identities").write_bytes(b"SECRET" * 20000)
        report = self.collect()
        self.assertIn("not-regular", report)
        self.assertIn("oversized", report)
        self.assertNotIn("SECRET", report)
        self.assertNotIn("Traceback", report)

    def test_unreadable_file_is_explicit_and_not_opened_as_raw_text(self):
        (self.evidence / "phases").symlink_to("phases")
        report = self.collect()
        self.assertIn("unreadable", report)
        self.assertNotIn("Traceback", report)

    def test_interrupted_identity_record_never_claims_a_complete_budget(self):
        (self.evidence / "identities").write_text("input " + "a" * 64 + " package.json\n")
        (self.evidence / "seed-package.json").write_bytes(b"abc")
        self.assertIn("identity-budget-unavailable", self.collect())

    def test_wrong_command_is_rejected_without_a_dump(self):
        result = subprocess.run(
            [sys.executable, "-I", "-S", str(HERE / "proof_sdk_diagnostics.py"), "wrong"],
            capture_output=True, timeout=2,
        )
        self.assertEqual(result.returncode, 2)
        self.assertEqual(result.stdout, b"")
        self.assertNotIn(b"SECRET", result.stderr)


if __name__ == "__main__":
    unittest.main()
