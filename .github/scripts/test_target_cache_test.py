from contextlib import redirect_stderr, redirect_stdout
import hashlib
import importlib.util
import io
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tarfile
import tempfile
import unittest
from unittest.mock import patch


HELPER = Path(__file__).with_name("test-target.py")
HELPER_SPEC = importlib.util.spec_from_file_location("test_target", HELPER)
TEST_TARGET = importlib.util.module_from_spec(HELPER_SPEC)
HELPER_SPEC.loader.exec_module(TEST_TARGET)
LABEL = "//example:proof_test"
INVOCATION = "cf60ae62-efd5-4b93-9468-e58237ec4a44"
EARLIER_INVOCATION = "af38744a-7361-4349-b24b-34b5ed036284"


def compact_xml_fixture(xml, invocation, *, retried=False):
    def message(field, data):
        if len(data) >= 128:
            raise ValueError("compact fixture needs a one-byte message length")
        return bytes([(field << 3) | 2, len(data)]) + data

    def entry(field, data, prefix=b""):
        payload = prefix + message(field, data)
        return bytes([len(payload)]) + payload

    output = message(6, b"\x28\x01") + message(7, LABEL.encode()) + message(8, b"TestRunner")
    failed_attempt = entry(7, output + b"\x48\x01") if retried else b""
    return b"".join((
        entry(2, message(1, b"SHA-256") + message(4, invocation.encode())),
        entry(3, message(1, b"testlogs/example/proof_test/test.xml") +
              message(2, message(1, hashlib.sha256(xml.encode()).hexdigest().encode())), prefix=b"\x08\x01"),
        failed_attempt,
        entry(7, output),
    ))


class TestTargetSharedCache(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        seeds = tempfile.TemporaryDirectory()
        cls.addClassCleanup(seeds.cleanup)
        cls.seeds = Path(seeds.name)
        cls.workflow_sha = cls.repository(cls.seeds / "workflow", "runner")
        cls.tested_sha = cls.repository(cls.seeds / "tested", "source")

    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.workflow = self.seeds / "workflow"
        self.tested = self.seeds / "tested"
        self.output = self.root / "evidence"

    @classmethod
    def repository(cls, path, content):
        path.mkdir()
        cls.git(path, "init", "--quiet", "--template=")
        (path / "input").write_text(content)
        cls.git(path, "add", "input")
        cls.git(path, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "--quiet", "-m", "fixture")
        return cls.git(path, "rev-parse", "HEAD").strip()

    @staticmethod
    def git(path, *args):
        env = dict(os.environ, GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull)
        return subprocess.check_output(["git", "-C", str(path), *args], text=True, env=env)

    def command(self, *args, succeeds=True):
        argv = [str(HELPER), *map(str, args)]
        stdout, stderr = io.StringIO(), io.StringIO()
        with patch.object(sys, "argv", argv), redirect_stdout(stdout), redirect_stderr(stderr):
            try:
                returncode = TEST_TARGET.main()
            except SystemExit as error:
                returncode = error.code if isinstance(error.code, int) else 0 if error.code is None else 1
        return self.exited(subprocess.CompletedProcess(argv, returncode, stdout.getvalue(), stderr.getvalue()), succeeds)

    def command_line(self, *args, succeeds=True, bazel_step_outcome="success", in_process=False):
        if args[0] == "collect" and bazel_step_outcome is not None:
            args = (*args, f"--bazel-step-outcome={bazel_step_outcome}")
        if in_process:
            return self.command(*args, succeeds=succeeds)
        result = subprocess.run(
            [sys.executable, "-S", "-B", str(HELPER), *map(str, args)], text=True, capture_output=True, timeout=10,
        )
        return self.exited(result, succeeds)

    def exited(self, result, succeeds):
        if succeeds:
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        else:
            self.assertNotEqual(result.returncode, 0, result.stdout + result.stderr)
        return result

    def fake_tool(self, name, script):
        tools = self.root / "tools"
        tools.mkdir(exist_ok=True)
        executable = tools / name
        executable.write_text("#!/bin/sh\n" + script)
        executable.chmod(0o755)
        return str(tools) + os.pathsep + os.environ["PATH"]

    def prepare(self, tested_sha=None, succeeds=True, evidence=None, base_sha=None):
        evidence_args = [] if evidence is None else [f"--evidence={evidence}"]
        base_args = [] if base_sha is None else [f"--base-sha={base_sha}"]
        self.command(
            "prepare", "--workflow-checkout", self.workflow,
            "--workflow-sha", self.workflow_sha,
            f"--tested-sha={tested_sha or self.tested_sha}",
            f"--labels={LABEL}", "--request-id=fixture-request",
            *evidence_args, *base_args,
            "--output", self.output, succeeds=succeeds,
        )

    def test_repository_and_fork_commits_use_local_execution(self):
        self.prepare()
        path = self.fake_tool(
            "gh",
            'case "$2" in\n'
            '  repos/owner/repo/commits/$TESTED/branches-where-head) answer=$HEADS ;;\n'
            '  "repos/owner/repo/compare/main...$TESTED?per_page=1") answer=$COMPARISON ;;\n'
            "  *) exit 1 ;;\n"
            "esac\n"
            '[ "$answer" != refused ] || exit 1\n'
            'echo "$answer"\n'
        )
        def branch(**changed):
            return {"name": "topic", "commit": {"sha": self.tested_sha}, "protected": False} | changed

        for name, heads, comparison, given in (
            ("the head of a branch", [branch()], {"status": "diverged"}, True),
            ("an earlier commit of main", [], {"status": "behind"}, True),
            ("the tip of main", [], {"status": "identical"}, True),
            ("a commit of a fork", [], {"status": "diverged"}, False),
            ("a commit of a fork made on main", [], {"status": "ahead"}, False),
            ("a refused question about its branches", "refused", {"status": "behind"}, None),
            ("no answer about its branches", "", {"status": "behind"}, None),
            ("an object in place of its branches", {"message": "moved"}, {"status": "behind"}, None),
            ("a list of something else than branches", [None], {"status": "behind"}, None),
            ("a branch with no name", [{"commit": {"sha": self.tested_sha}}], {"status": "behind"}, None),
            ("a branch whose name is null", [branch(name=None)], {"status": "behind"}, None),
            ("a branch whose name is empty", [branch(name="")], {"status": "behind"}, None),
            ("a branch whose name is a list", [branch(name=[])], {"status": "behind"}, None),
            ("a branch with no commit", [{"name": "topic"}], {"status": "behind"}, None),
            ("a branch whose commit is a text", [branch(commit=self.tested_sha)], {"status": "behind"}, None),
            ("a branch at another commit", [branch(commit={"sha": self.workflow_sha})], {"status": "behind"}, None),
            ("a branch beside something else", [branch(), {"message": "moved"}], {"status": "behind"}, None),
            ("a refused question about main", [], "refused", None),
            ("no answer about main", [], "", None),
            ("a list in place of the comparison", [], [], None),
            ("a comparison with no status", [], {}, None),
            ("an unknown standing against main", [], {"status": "merged"}, None),
        ):
            with self.subTest(name):
                answer, decision = self.root / "github-output", self.output / "cache.json"
                answer.write_text("")
                decision.unlink(missing_ok=True)
                heads, comparison = (item if isinstance(item, str) else json.dumps(item) for item in (heads, comparison))
                with patch.dict(
                    os.environ, PATH=path, HEADS=heads, COMPARISON=comparison,
                    TESTED=self.tested_sha, GITHUB_REPOSITORY="owner/repo", GITHUB_OUTPUT=str(answer),
                ):
                    self.command_line("cache", "--output", self.output, succeeds=given is not None,
                                      in_process=given is None)
                if given is None:
                    self.assertEqual(answer.read_text(), "")
                    self.assertFalse(decision.exists())
                else:
                    self.assertEqual(answer.read_text(), "use=false\n")
                    self.assertEqual(json.loads(decision.read_text()), {
                        "tested_sha": self.tested_sha, "shared_cache": False, "repository_commit": given,
                    })

    def test_moving_and_malformed_commit_inputs_are_refused(self):
        for sha in ("main", "HEAD", "a" * 39, "A" * 40):
            with self.subTest(sha=sha):
                self.prepare(tested_sha=sha, succeeds=False)

    def test_wrong_tested_head_is_refused_and_recorded(self):
        self.prepare(tested_sha=self.workflow_sha)
        self.command("check", "--tested-checkout", self.tested, "--output", self.output, succeeds=False)
        commits = json.loads((self.output / "commits.json").read_text())
        self.assertEqual(commits["tested_sha"], self.tested_sha)

    def test_dirty_tested_source_is_refused(self):
        self.tested = self.root / "tested"
        shutil.copytree(self.seeds / "tested", self.tested, copy_function=shutil.copyfile)
        self.prepare()
        (self.tested / "input").write_text("modified source")
        self.command("check", "--tested-checkout", self.tested, "--output", self.output, succeeds=False)

    def test_exact_migration_label_reads_the_requested_ancestor_snapshot(self):
        self.tested = self.root / "tested"
        shutil.copytree(self.seeds / "tested", self.tested, copy_function=shutil.copyfile)
        base = self.tested_sha
        (self.tested / "MODULE.bazel").write_text(
            'change_base(name = "dispatch_migrations_base", paths = ["input"])\n'
        )
        (self.tested / "input").write_text("changed source")
        self.git(self.tested, "add", "MODULE.bazel", "input")
        self.git(self.tested, "-c", "user.name=Test", "-c", "user.email=test@example.com",
                 "commit", "--quiet", "-m", "migration change")
        head = self.git(self.tested, "rev-parse", "HEAD").strip()
        label = "//packages/envoy:edited_migrations"
        self.command(
            "prepare", "--workflow-checkout", self.workflow, "--workflow-sha", self.workflow_sha,
            f"--tested-sha={head}", f"--base-sha={base}", f"--labels={label}", "--output", self.output,
        )
        self.assertEqual(json.loads((self.output / "request.json").read_text())["base_sha"], base)
        checkout_args = ["--tested-checkout", self.tested, "--output", self.output]
        snapshots = self.output.with_name("test-target-change-base")
        compact = self.root / "spawns.proto"
        compact.write_bytes(compact_xml_fixture('<testsuite tests="1"><testcase name="comparison"/></testsuite>', INVOCATION))
        self.fake_tool("zstd", "exec cat\n")
        path = self.fake_tool("bazel", """
base=
snapshots=
for option do
  case "$option" in
    "--repo_env=LEGION_BASE_SHA=$BASE") base=1 ;;
    "--repo_env=LEGION_BASE_SNAPSHOTS=$SNAPSHOTS") snapshots=1 ;;
  esac
done
[ "$base:$snapshots" = 1:1 ] && [ -f "$SNAPSHOTS/dispatch_migrations_base.tar" ] || exit 2
case "$1" in
  query) printf 'sh_test rule //packages/envoy:edited_migrations\\n' ;;
  info) printf 'bazel-testlogs: %s/testlogs\\nexecution_root: %s\\n' "$PWD" "$PWD" ;;
  test)
    for option do
      case "$option" in
        --build_event_json_file=*)
          printf '{"id":{"started":{}},"started":{"uuid":"%s"}}\\n' "$INVOCATION" > "${option#*=}" || exit 99 ;;
        --execution_log_compact_file=*) cp "$COMPACT_LOG" "${option#*=}" || exit 99 ;;
      esac
    done ;;
  *) exit 2 ;;
esac
""")
        with patch.dict(os.environ, PATH=path, BASE=base, SNAPSHOTS=str(snapshots),
                        COMPACT_LOG=str(compact), INVOCATION=INVOCATION):
            self.command_line("run", *checkout_args, succeeds=False)
            self.command_line("stage-base", *checkout_args)
            with tarfile.open(snapshots / "dispatch_migrations_base.tar") as snapshot:
                self.assertEqual(json.load(snapshot.extractfile("snapshot.json"))["commit"], base)
                self.assertEqual(snapshot.extractfile("files/input").read(), b"source")
            self.command_line("run", *checkout_args)
        command = json.loads((self.output / "command.json").read_text())
        self.assertEqual(command[-1], label)
        self.assertIn(f"--repo_env=LEGION_BASE_SHA={base}", command)

    def test_moving_or_self_comparison_base_is_refused(self):
        outcome = self.command(
            "prepare", "--workflow-checkout", self.workflow, "--workflow-sha", self.workflow_sha,
            f"--tested-sha={self.tested_sha}", "--base-sha=main", f"--labels={LABEL}",
            "--output", self.output, succeeds=False,
        )
        self.assertIn("base_sha must be a full 40-character lowercase commit SHA", outcome.stderr)
        self.prepare(base_sha=self.tested_sha)
        outcome = self.command_line(
            "stage-base", "--tested-checkout", self.tested, "--output", self.output, succeeds=False,
        )
        self.assertIn("strict ancestor", outcome.stderr)
        self.assertFalse(self.output.with_name("test-target-change-base").exists())

    def write_test_result(self, *, xml, exit_code=0, cached=False, include_result=True, legacy=False):
        logs = self.root / "testlogs"
        report_dir = logs / "example" / "proof_test"
        report_dir.mkdir(parents=True)
        test_log = report_dir / "test.log"
        test_log.write_text("test runner output\n")
        outputs = [{"name": test_log.name, "uri": test_log.as_uri()}]
        if xml is not None:
            report = report_dir / "test.xml"
            report.write_text(xml)
            outputs.append({"name": report.name, "uri": report.as_uri()})
        status = "PASSED" if exit_code in (None, 0) else "FAILED"
        target = {"label": LABEL, "configuration": {"id": "fixture"}}
        attempt = {**target, "run": 1, "shard": 1, "attempt": 1}
        events = [
            {"id": {"started": {}}, "started": {"command": "test", "uuid": INVOCATION}},
            {"id": {"buildMetadata": {}}, "buildMetadata": {"metadata": {
                "COMMIT_SHA": self.tested_sha, "WORKFLOW_COMMIT_SHA": self.workflow_sha,
            }}},
            {"id": {"targetCompleted": target}, "completed": {"success": True},
             "children": [{"testResult": attempt}]},
            {"id": {"testSummary": target}, "testSummary": {
                "overallStatus": status, "totalRunCount": 1, "totalNumCached": int(cached),
            }},
        ]
        if include_result:
            events.append({"id": {"testResult": attempt}, "testResult": {
                "status": status, "executionInfo": {"strategy": "linux-sandbox"},
                "cachedLocally": cached, "testActionOutput": outputs,
            }})
        events.append({"id": {"buildFinished": {}}, "finished": {
            "exitCode": {"code": exit_code or 0},
        }, "lastMessage": True})
        (self.output / "bep.json").write_text("".join(json.dumps(event) + "\n" for event in events))
        (self.output / "testlogs-path").write_text(str(logs) + "\n")
        (self.output / "bazel.log").write_text(
            f"INFO: Invocation ID: {EARLIER_INVOCATION}\nINFO: Invocation ID: {INVOCATION}\n"
            "INFO: Build Event Protocol files produced successfully.\n"
        )
        if legacy:
            request_path = self.output / "request.json"
            request = json.loads(request_path.read_text())
            request.pop("requires_bazel_log_size", None)
            request.pop("requires_bazel_invocation", None)
            request.pop("requires_bazel_step_outcome", None)
            request_path.write_text(json.dumps(request))
        else:
            log = self.output / "bazel.log"
            (self.output / "bazel-log-size").write_text(f"{log.stat().st_size}\n")
            digest_paths = [test_log] if xml is None else [test_log, report]
            (self.output / "bazel-result.json").write_text(json.dumps({
                "invocation": INVOCATION,
                "console_sha256": hashlib.sha256(log.read_bytes()).hexdigest(),
                "reports": {path.as_uri(): hashlib.sha256(path.read_bytes()).hexdigest() for path in digest_paths},
            }))
        if exit_code is not None:
            (self.output / "bazel-exit-code").write_text(f"{exit_code}\n")

    def test_collector_distinguishes_execution_from_required_report(self):
        fixtures = self.root
        native = '<testsuite tests="1"><testcase name="TestAssertion"/></testsuite>'
        skipped = (
            '<testsuite tests="2" skipped="1"><testcase name="TestAssertion"/>'
            '<testcase classname="suite" name="TestNeedsFixture"><skipped message="missing fixture"/>'
            '</testcase></testsuite>'
        )
        wrapper = (
            '<testsuites><testsuite name="wrapper"><testcase name="wrapper"/>'
            '<system-out>Generated test.log (if the file is not UTF-8, then this may be unreadable):'
            '</system-out></testsuite></testsuites>'
        )
        for case, xml, command_status, cached, has_result, execution, accepted, count, failure in (
            ("real report", native, 0, False, True, "passed", True, 1, None),
            ("case the test declared as skipped", skipped, 0, False, True, "passed", True, 1, None),
            ("missing report", None, 0, False, True, "passed", False, None, "missing or nonlocal test.xml"),
            ("failed command", native, 3, False, True, "failed", False, None, "did not exit successfully"),
            ("cached result", native, 0, True, True, "unverified", False, None, "reused, not executed"),
            ("wrapper with execution", wrapper, 0, False, True, "passed", True, None, None),
            ("wrapper without result", wrapper, 0, False, False, "unverified", False, None, "missing announced"),
            ("missing command receipt", native, None, False, True, "unverified", False, None, "missing Bazel command result"),
        ):
            with self.subTest(case):
                self.root = fixtures / case
                self.output = self.root / "evidence"
                self.prepare()
                self.write_test_result(xml=xml, exit_code=command_status, cached=cached, include_result=has_result)
                result = self.command_line("collect", "--tested-checkout", self.tested, "--output", self.output,
                                           succeeds=accepted, bazel_step_outcome="failure" if command_status == 3 else "success",
                                           in_process=True)
                proof = json.loads((self.output / "proof.json").read_text())
                self.assertEqual(proof.get("execution_status"), execution)
                self.assertEqual(proof.get("certification_status"), "accepted" if accepted else "refused")
                self.assertEqual(proof["cases"], {LABEL: count} if count is not None else {})
                if failure:
                    self.assertIn(failure, result.stderr)
                if command_status == 3:
                    self.assertIn("status=FAILED", result.stdout)
                    self.assertEqual(proof["bazel_step_outcome"], "failure")
                    retained, = (row for row in proof["unverified_reports"] if row["report"].endswith("/test.xml"))
                    self.assertEqual((self.output / retained["report"]).read_text(), xml)
                if xml == skipped:
                    row, = proof["xml_skips"]
                    self.assertEqual(row["label"], LABEL)
                    self.assertEqual(row["cases"], [{"name": "TestNeedsFixture", "classname": "suite"}])
                    self.assertEqual((self.output / row["report"]).read_text(), skipped)
                else:
                    self.assertEqual(proof["xml_skips"], [])

    def test_collect_certifies_a_declared_skip_and_refuses_a_skip_of_what_was_asked_for(self):
        fixtures = self.root
        declared = (
            '<testsuite tests="2" skipped="1"><testcase name="TestRan"/>'
            '<testcase classname="suite" name="TestNeedsFixture"><skipped message="missing fixture"/>'
            '</testcase></testsuite>'
        )
        captures_the_phrase = (
            '<testsuites><testsuite name="cross-build.e2e.ts" tests="2" skipped="1">'
            '<testcase name="TestRan"><system-out>Generated test.log (if the file is not UTF-8, then this may be'
            ' unreadable): printed by the test</system-out></testcase>'
            '<testcase classname="suite" name="TestNeedsFixture"><skipped message="missing fixture"/></testcase>'
            '<system-out>Generated test.log (if the file is not UTF-8, then this may be unreadable):</system-out>'
            '</testsuite></testsuites>'
        )
        names_a_case_after_itself = (
            '<testsuites><testsuite name="TestRan" tests="2" skipped="1">'
            '<testcase classname="native" name="TestRan"/>'
            '<testcase classname="suite" name="TestNeedsFixture"><skipped message="missing fixture"/></testcase>'
            '<system-out>diagnostic\nGenerated test.log (if the file is not UTF-8, then this may be unreadable):'
            '</system-out></testsuite></testsuites>'
        )
        every_case = (
            '<testsuite tests="1" skipped="1">'
            '<testcase classname="suite" name="TestNeedsFixture"><skipped message="missing fixture"/>'
            '</testcase></testsuite>'
        )
        wrapper_case = (
            '<testsuites><testsuite name="wrapper" tests="1" skipped="1">'
            '<testcase name="wrapper"><skipped message="missing fixture"/></testcase>'
            '<system-out>Generated test.log (if the file is not UTF-8, then this may be unreadable):'
            '</system-out></testsuite></testsuites>'
        )
        declared_failure = (
            '<testsuite tests="2" skipped="1" failures="1"><testcase name="TestRan"/>'
            '<testcase name="TestNeedsFixture"><skipped/></testcase></testsuite>'
        )
        reported_failure = (
            '<testsuite tests="2" skipped="1"><testcase name="TestRan"><failure/></testcase>'
            '<testcase name="TestNeedsFixture"><skipped/></testcase></testsuite>'
        )
        uncounted = (
            '<testsuite tests="2" skipped="0"><testcase name="TestRan"/>'
            '<testcase name="TestNeedsFixture"><skipped/></testcase></testsuite>'
        )
        outside_a_case = '<testsuite tests="1" skipped="1"><testcase name="TestRan"/><skipped/></testsuite>'
        inside_a_skip = (
            '<testsuite tests="2" skipped="1">'
            '<testcase name="TestNeedsFixture"><skipped><testcase name="TestGhost"/></skipped>'
            '</testcase></testsuite>'
        )
        suite_inside_a_skip = (
            '<testsuite tests="2" skipped="1">'
            '<testcase name="TestNeedsFixture"><skipped><testsuite><testcase name="TestGhost"/></testsuite>'
            '</skipped></testcase></testsuite>'
        )
        beside_a_suite = (
            '<testsuites><testsuite tests="1" skipped="1">'
            '<testcase name="TestNeedsFixture"><skipped/></testcase></testsuite>'
            '<testcase name="TestGhost"/></testsuites>'
        )
        wrapper_beside_a_skip = (
            '<testsuites><testsuite name="wrapper"><testcase name="wrapper"/>'
            '<system-out>Generated test.log (if the file is not UTF-8, then this may be unreadable):'
            '</system-out></testsuite><testsuite tests="1" skipped="1">'
            '<testcase name="TestNeedsFixture"><skipped/></testcase></testsuite></testsuites>'
        )
        marker = '<system-out>Generated test.log (if the file is not UTF-8, then this may be unreadable):</system-out>'
        two_wrappers = (
            f'<testsuites><testsuite name="first"><testcase name="first"/>{marker}</testsuite>'
            f'<testsuite name="second"><testcase name="second"><skipped/></testcase>{marker}</testsuite></testsuites>'
        )
        wrapper_with_properties = (
            f'<testsuites><testsuite name="wrapper"><properties/><testcase name="wrapper"/>{marker}</testsuite>'
            '<testsuite tests="1" skipped="1"><testcase name="TestNeedsFixture"><skipped/></testcase>'
            '</testsuite></testsuites>'
        )
        declared_error = (
            '<testsuite tests="2" skipped="1" errors="1"><testcase name="TestRan"/>'
            '<testcase name="TestNeedsFixture"><skipped/></testcase></testsuite>'
        )
        reported_error = (
            '<testsuite tests="2" skipped="1"><testcase name="TestRan"><error/></testcase>'
            '<testcase name="TestNeedsFixture"><skipped/></testcase></testsuite>'
        )
        declared_disabled = (
            '<testsuite tests="2" skipped="1" disabled="1"><testcase name="TestRan"/>'
            '<testcase name="TestNeedsFixture"><skipped/></testcase></testsuite>'
        )
        for case, xml, ran, failure in (
            ("a case the test declares as skipped", declared, 1, None),
            ("a case whose output quotes Bazel's log phrase", captures_the_phrase, 1, None),
            ("a native suite with a case of its own name and the phrase", names_a_case_after_itself, 1, None),
            ("a generated wrapper with a line before its log beside a skip",
             wrapper_beside_a_skip.replace("<system-out>Generated", "<system-out>diagnostic\nGenerated"), None,
             "mixes a Bazel-generated wrapper with other suites"),
            ("every case skipped", every_case, None, "test.xml reports only skipped cases"),
            ("the generated wrapper case skipped", wrapper_case, None, "test.xml reports only skipped cases"),
            ("a declared failure beside a skip", declared_failure, None, "test.xml reports failures cases"),
            ("a reported failure beside a skip", reported_failure, None, "test.xml contains a failure case"),
            ("a skip no suite counts", uncounted, None, "skip count does not match"),
            ("a skip outside a case", outside_a_case, None, "declares a skip outside a test case"),
            ("a case inside a skip", inside_a_skip, None, "test.xml has a test case outside a suite"),
            ("a suite inside a skip", suite_inside_a_skip, None, "test.xml has a test case outside a suite"),
            ("a case beside a suite", beside_a_suite, None, "test.xml has a test case outside a suite"),
            ("a generated wrapper beside a skip", wrapper_beside_a_skip, None,
             "mixes a Bazel-generated wrapper with other suites"),
            ("two generated wrappers, one skipped", two_wrappers, None,
             "mixes a Bazel-generated wrapper with other suites"),
            ("a generated wrapper with properties beside a skip", wrapper_with_properties, None,
             "mixes a Bazel-generated wrapper with other suites"),
            ("a declared error beside a skip", declared_error, None, "test.xml reports errors cases"),
            ("a reported error beside a skip", reported_error, None, "test.xml contains a error case"),
            ("a disabled count beside a skip", declared_disabled, None, "test.xml reports disabled cases"),
        ):
            with self.subTest(case):
                self.root = fixtures / case
                self.output = self.root / "evidence"
                self.prepare()
                self.write_test_result(xml=xml)
                result = self.command_line("collect", "--tested-checkout", self.tested, "--output", self.output,
                                           succeeds=failure is None, in_process=True)
                proof = json.loads((self.output / "proof.json").read_text())
                self.assertEqual(proof["execution_status"], "passed")
                if failure is not None:
                    self.assertEqual(proof["certification_status"], "refused")
                    self.assertEqual(proof["cases"], {})
                    self.assertEqual(proof["skipped_cases"], {})
                    self.assertEqual(len(proof["errors"]), 1, proof["errors"])
                    self.assertIn(failure, proof["errors"][0])
                    continue
                self.assertEqual(proof["certification_status"], "accepted")
                self.assertEqual(proof["cases"], {LABEL: ran})
                self.assertEqual(proof["skipped_cases"], {LABEL: 1})
                self.assertEqual([item["skipped"] for item in proof["report_evidence"][LABEL]], [1])
                self.assertIn(f"cases={ran} skipped=1", result.stdout)
                self.assertIn(f"Cases the tests themselves declared as skipped: {LABEL}=1", result.stdout)
                row, = proof["xml_skips"]
                self.assertEqual(row["cases"], [{"name": "TestNeedsFixture", "classname": "suite"}])

    def test_collect_marks_failed_command_skips_without_an_event_digest_unverified(self):
        self.prepare()
        original = '<testsuite failures="1"><testcase name="TestFailure"><failure/></testcase></testsuite>'
        self.write_test_result(xml=original, exit_code=3)
        receipt_path = self.output / "bazel-result.json"
        receipt = json.loads(receipt_path.read_text())
        receipt["reports"] = {}
        receipt_path.write_text(json.dumps(receipt))

        report = self.root / "testlogs/example/proof_test/test.xml"
        substituted = original.replace(
            "</testsuite>", '<testcase name="TestAddedSkip"><skipped/></testcase></testsuite>',
        )
        report.write_text(substituted)
        result = self.command_line("collect", "--tested-checkout", self.tested, "--output", self.output,
                                   bazel_step_outcome="failure", succeeds=False)
        proof = json.loads((self.output / "proof.json").read_text())
        self.assertEqual(proof["exit_code"], 3)
        self.assertEqual(proof["execution_status"], "failed")
        self.assertEqual(proof["certification_status"], "refused")
        self.assertEqual(proof["cases"], {})
        self.assertIn("status=FAILED", result.stdout)
        row, = proof["xml_skips"]
        self.assertEqual(row["cases"], [{"name": "TestAddedSkip", "classname": None}])
        self.assertEqual(row.get("evidence"), "UNVERIFIED")
        self.assertEqual((self.output / row["report"]).read_text(), substituted)
        self.assertEqual(proof["report_evidence"], {})

    def test_collect_reports_unverified_skips_when_exit_receipt_is_missing(self):
        self.prepare()
        xml = '<testsuite skipped="1"><testcase name="TestOptIn"><skipped/></testcase></testsuite>'
        self.write_test_result(xml=xml, exit_code=None)
        (self.output / "bazel-result.json").unlink()
        (self.output / "bazel-run-id").write_text(INVOCATION + "\n")
        result = self.command_line("collect", "--tested-checkout", self.tested, "--output", self.output,
                                   succeeds=False)
        proof = json.loads((self.output / "proof.json").read_text())
        self.assertIn("missing Bazel command result", result.stderr)
        self.assertEqual(proof["execution_status"], "unverified")
        self.assertEqual(proof["cases"], {})
        self.assertEqual(proof["report_evidence"], {})
        row, = proof["xml_skips"]
        self.assertEqual(row["label"], LABEL)
        self.assertEqual(row["evidence"], "UNVERIFIED")
        self.assertEqual(row["cases"], [{"name": "TestOptIn", "classname": None}])
        self.assertEqual((self.output / row["report"]).read_text(), xml)
        self.command_line("collect", "--tested-checkout", self.tested, "--output", self.output, succeeds=False)
        repeated = json.loads((self.output / "proof.json").read_text())
        self.assertEqual(repeated["xml_skips"], [row])
        next_xml = xml.replace("TestOptIn", "TestNewOptIn")
        (self.root / "testlogs/example/proof_test/test.xml").write_text(next_xml)
        (self.output / "bazel-run-id").write_text(EARLIER_INVOCATION + "\n")
        self.command_line("collect", "--tested-checkout", self.tested, "--output", self.output, succeeds=False)
        retried = json.loads((self.output / "proof.json").read_text())
        new_row, = retried["xml_skips"]
        self.assertEqual(new_row["cases"], [{"name": "TestNewOptIn", "classname": None}])
        self.assertEqual((self.output / new_row["report"]).read_text(), next_xml)
        self.assertEqual((self.output / row["report"]).read_text(), xml)

    def test_collect_binds_the_requested_parent_to_the_canonical_bazel_base(self):
        first = "26ccbd71ab7dcd9561b4e84205216ea0c239cdf9"
        second = "2cdef6009c01963882dde7aae03546057c106c3f"
        xml = '<testsuite tests="1"><testcase name="TestMigration"/></testsuite>'
        fixtures = self.root
        for name, requested, used, accepted in (
            ("substituted first parent", second, [first], False),
            ("explicit second parent", second, [second], True),
            ("explicit first parent", first, [first], True),
            ("repeated matching base", second, [second, second], True),
            ("missing base", second, [], False),
            ("ambiguous base", second, [first, second], False),
        ):
            with self.subTest(name):
                self.root = fixtures / name
                self.output = self.root / "evidence"
                self.prepare(base_sha=requested)
                self.write_test_result(xml=xml)
                bep = self.output / "bep.json"
                events = bep.read_text().splitlines()
                for kind, bases in (("original", [requested]), ("canonical", used)):
                    events.insert(-1, json.dumps({
                        "id": {"structuredCommandLine": {"commandLineLabel": kind}},
                        "structuredCommandLine": {
                            "commandLineLabel": kind,
                            "sections": [{"optionList": {"option": [
                                {"optionName": "repo_env", "optionValue": f"LEGION_BASE_SHA={base}"}
                                for base in bases
                            ]}}],
                        },
                    }))
                bep.write_text("\n".join(events) + "\n")
                command = ("collect", "--tested-checkout", self.tested, "--output", self.output)
                result = self.command_line(*command, succeeds=accepted, in_process=True)
                proof = json.loads((self.output / "proof.json").read_text())
                self.assertEqual(proof["base_sha"], requested)
                self.assertEqual(proof["cases"], {LABEL: 1} if accepted else {})
                if not accepted:
                    self.assertIn("BEP LEGION_BASE_SHA does not match the request", result.stderr)
                    self.assertEqual(proof["certification_status"], "refused")
                    self.assertNotIn("status=PASSED", result.stdout)
                    continue
                self.command_line(*command, "--replay", bazel_step_outcome=None, in_process=True)
                proof_path = self.output / "proof.json"
                del proof["base_sha"]
                proof_path.write_text(json.dumps(proof))
                self.command_line(*command, "--replay", bazel_step_outcome=None, in_process=True)
                proof["base_sha"] = second if requested == first else first
                proof_path.write_text(json.dumps(proof))
                result = self.command_line(*command, "--replay", bazel_step_outcome=None, succeeds=False, in_process=True)
                self.assertIn("archived proof belongs to a different request", result.stderr)

    def test_collect_refuses_bad_start_identity_and_incomplete_console(self):
        fixtures = self.root
        native = '<testsuite tests="1"><testcase name="TestAssertion"/></testsuite>'
        for problem in ("start identity", "mixed start", "log prefix", "log size", "missing log size", "log pipe"):
            with self.subTest(problem):
                self.root = fixtures / problem
                self.output = self.root / "evidence"
                self.prepare()
                self.write_test_result(xml=native, legacy=problem == "log prefix")
                bep = self.output / "bep.json"
                log = self.output / "bazel.log"
                if problem in {"start identity", "mixed start"}:
                    events = bep.read_text().splitlines()
                    start = json.loads(events[0])
                    if problem == "start identity":
                        start["id"] = {}
                    else:
                        start["buildMetadata"] = json.loads(events.pop(1))["buildMetadata"]
                    events[0] = json.dumps(start)
                    bep.write_text("\n".join(events) + "\n")
                    error = "BEP started identity"
                elif problem == "log prefix":
                    log.write_bytes(log.read_bytes()[:16])
                    error = "completion line"
                elif problem == "log pipe":
                    log.unlink()
                    os.mkfifo(log)
                    error = "regular file"
                else:
                    log.write_bytes(log.read_bytes().split(b"\n", 1)[1])
                    if problem == "missing log size":
                        (self.output / "bazel-log-size").unlink()
                        error = "bazel-log-size"
                    else:
                        error = "console log size differs"
                result = self.command_line("collect", "--tested-checkout", self.tested, "--output", self.output,
                                           succeeds=False, in_process=problem != "log pipe")
                self.assertIn(error, result.stderr)
                proof = json.loads((self.output / "proof.json").read_text())
                self.assertEqual(proof["execution_status"], "unverified")
                self.assertEqual(proof["cases"], {})

    def test_collect_keeps_skips_without_reporting_attempts_from_an_incomplete_stream(self):
        self.prepare()
        xml = '<testsuite skipped="1"><testcase name="TestOptIn"><skipped/></testcase></testsuite>'
        self.write_test_result(xml=xml)
        with (self.output / "bep.json").open("ab") as stream:
            stream.write(b'{"id":\n')
        result = self.command_line("collect", "--tested-checkout", self.tested, "--output", self.output,
                                   succeeds=False)
        proof = json.loads((self.output / "proof.json").read_text())
        self.assertEqual(proof["execution_status"], "unverified")
        self.assertEqual(proof["certification_status"], "refused")
        self.assertEqual(proof["cases"], {})
        self.assertEqual(proof["report_evidence"], {})
        self.assertNotIn("status=PASSED", result.stdout)
        row, = proof["xml_skips"]
        self.assertEqual(row["cases"], [{"name": "TestOptIn", "classname": None}])
        self.assertEqual(row["evidence"], "UNVERIFIED")
        self.assertEqual((self.output / row["report"]).read_text(), xml)

    def test_collect_requires_a_successful_hosted_step_or_explicit_replay(self):
        self.prepare()
        xml = '<testsuite tests="1"><testcase name="TestAssertion"/></testsuite>'
        self.write_test_result(xml=xml)
        command = ("collect", "--tested-checkout", self.tested, "--output", self.output)
        proof_path = self.output / "proof.json"
        replay_path = self.output / "replay-proof.json"
        for outcome in ("failure", "cancelled", "skipped", "", "Success", None):
            with self.subTest(outcome=outcome):
                result = self.command_line(*command, bazel_step_outcome=outcome, succeeds=False, in_process=True)
                original = proof_path.read_bytes()
                proof = json.loads(original)
                self.assertEqual(proof["exit_code"], 0)
                self.assertEqual(proof["execution_status"], "unverified")
                self.assertEqual(proof["certification_status"], "refused")
                self.assertEqual(proof["cases"], {})
                self.assertEqual(proof["bazel_step_outcome_raw"], outcome)
                self.assertNotIn("status=PASSED", result.stdout)
                row, = (row for row in proof["unverified_reports"] if row["report"].endswith("/test.xml"))
                self.assertEqual((self.output / row["report"]).read_text(), xml)
                result = self.command_line(*command, "--replay", bazel_step_outcome=None, succeeds=False, in_process=True)
                self.assertNotIn("status=PASSED", result.stdout)
                saved = json.loads(replay_path.read_text())
                self.assertEqual(saved["certification_status"], "refused")
                self.assertEqual(saved["bazel_step_outcome"], proof["bazel_step_outcome"])
                self.assertEqual(saved["bazel_step_outcome_raw"], outcome)
                self.assertEqual(saved["unverified_reports"], proof["unverified_reports"])
                self.assertTrue(saved["replay"])
                self.assertEqual(proof_path.read_bytes(), original)
        self.command_line(*command, bazel_step_outcome="success")
        original = proof_path.read_bytes()
        self.command_line(*command, "--replay", bazel_step_outcome=None)
        saved = json.loads(replay_path.read_text())
        self.assertEqual(saved["cases"], {LABEL: 1})
        self.assertEqual(saved["bazel_step_outcome"], "success")
        self.assertTrue(saved["replay"])
        self.assertEqual(proof_path.read_bytes(), original)

    def test_replay_requires_recorded_outcome_for_new_evidence(self):
        fixtures = self.root
        native = '<testsuite tests="1"><testcase name="TestAssertion"/></testsuite>'
        for legacy in (False, True):
            with self.subTest(legacy=legacy):
                self.root = fixtures / str(legacy)
                self.output = self.root / "evidence"
                self.prepare()
                self.write_test_result(xml=native, legacy=legacy)
                self.command_line("collect", "--tested-checkout", self.tested, "--output", self.output,
                                  "--replay", bazel_step_outcome=None, succeeds=legacy)
                self.assertFalse((self.output / "proof.json").exists())
                replay = json.loads((self.output / "replay-proof.json").read_text())
                self.assertEqual(replay["cases"], {LABEL: 1} if legacy else {})
                self.assertEqual(replay["certification_status"], "accepted" if legacy else "refused")
                self.assertTrue(replay["replay"])

    def test_collect_requires_xml_from_the_declared_shard(self):
        self.prepare()
        native = '<testsuite tests="1"><testcase name="TestAssertion"/></testsuite>'
        self.write_test_result(xml=native)
        target_logs = self.root / "testlogs/example/proof_test"
        bep = self.output / "bep.json"
        events = [json.loads(line) for line in bep.read_text().splitlines()]
        first, = (event for event in events if "testResult" in event)
        second = json.loads(json.dumps(first))
        second["id"]["testResult"]["shard"] = 2
        completed, = (event for event in events if "completed" in event)
        completed["children"].append(second["id"])
        summary, = (event["testSummary"] for event in events if "testSummary" in event)
        summary.update(shardCount=2, totalRunCount=2)
        paths = []
        for shard, result in enumerate((first, second), 1):
            directory = target_logs / f"shard_{shard}_of_2"
            directory.mkdir()
            for item in result["testResult"]["testActionOutput"]:
                path = directory / item["name"]
                shutil.copyfile(target_logs / item["name"], path)
                item["uri"] = path.as_uri()
                if item["name"] == "test.xml":
                    paths.append(path)
        events.insert(-1, second)
        receipt_path = self.output / "bazel-result.json"
        receipt = json.loads(receipt_path.read_text())
        for path in paths:
            receipt["reports"][path.as_uri()] = hashlib.sha256(path.read_bytes()).hexdigest()
        receipt_path.write_text(json.dumps(receipt))
        bep.write_text("".join(json.dumps(event) + "\n" for event in events))
        args = ("collect", "--tested-checkout", self.tested, "--output", self.output)
        self.command_line(*args)
        proof_path = self.output / "proof.json"
        self.assertEqual(json.loads(proof_path.read_text())["cases"], {LABEL: 2})

        skipped = '<testsuite skipped="1"><testcase name="TestNeedsSetup"><skipped/></testcase></testsuite>'
        paths[1].write_text(skipped)
        receipt["reports"][paths[1].as_uri()] = hashlib.sha256(skipped.encode()).hexdigest()
        receipt_path.write_text(json.dumps(receipt))
        for item in second["testResult"]["testActionOutput"]:
            if item["name"] == "test.xml":
                item["uri"] = paths[0].as_uri()
        bep.write_text("".join(json.dumps(event) + "\n" for event in events))
        result = self.command_line(*args, succeeds=False)
        self.assertIn("test.xml does not match its Bazel attempt path", result.stderr)
        proof = json.loads(proof_path.read_text())
        self.assertEqual(proof["certification_status"], "refused")
        self.assertEqual(proof["cases"], {})
        row, = proof["xml_skips"]
        self.assertEqual((row["shard"], row["evidence"]), (2, "UNVERIFIED"))
        self.assertEqual((self.output / row["report"]).read_text(), skipped)

    def test_compact_log_does_not_certify_a_reused_retry_output(self):
        xml = '<testsuite><testcase name="TestFirstAttempt"/></testsuite>'
        compact = compact_xml_fixture(xml, INVOCATION, retried=True)
        invocation, digests = TEST_TARGET.spawn_xml_digests(io.BytesIO(compact))
        self.assertEqual(invocation, INVOCATION)
        self.assertEqual(digests, {})

    def test_collect_requires_current_invocation_and_recognized_strategy(self):
        fixtures = self.root
        native = '<testsuite tests="1"><testcase name="TestAssertion"/></testsuite>'
        for problem, error in (
            ("old invocation", "invocation"),
            ("old invocation receipt with current console", "invocation"),
            ("old legacy invocation", "invocation"),
            ("old legacy invocation with truncated console", "invocation"),
            ("missing invocation receipt", "invocation"),
            ("missing execution info", "execution strategy"),
            ("unknown execution strategy", "execution strategy"),
        ):
            with self.subTest(problem):
                self.root = fixtures / problem
                self.output = self.root / "evidence"
                self.prepare()
                self.write_test_result(xml=native, legacy=problem.startswith("old legacy invocation"))
                bep = self.output / "bep.json"
                events = [json.loads(line) for line in bep.read_text().splitlines()]
                if problem.startswith("old "):
                    events[0]["started"]["uuid"] = EARLIER_INVOCATION
                    if problem.endswith("truncated console"):
                        log = self.output / "bazel.log"
                        log.write_bytes(b"\n".join(log.read_bytes().splitlines()[:-1]) + b"\n")
                    if problem == "old invocation receipt with current console":
                        receipt_path = self.output / "bazel-result.json"
                        receipt = json.loads(receipt_path.read_text())
                        receipt["invocation"] = EARLIER_INVOCATION
                        old_console = (self.output / "bazel.log").read_bytes().replace(
                            INVOCATION.encode(), EARLIER_INVOCATION.encode(),
                        )
                        receipt["console_sha256"] = hashlib.sha256(old_console).hexdigest()
                        receipt_path.write_text(json.dumps(receipt))
                elif problem == "missing invocation receipt":
                    (self.output / "bazel-result.json").unlink()
                else:
                    attempt, = (event["testResult"] for event in events if "testResult" in event)
                    if problem == "missing execution info":
                        del attempt["executionInfo"]
                    else:
                        attempt["executionInfo"]["strategy"] = "unknown-runner"
                bep.write_text("".join(json.dumps(event) + "\n" for event in events))
                result = self.command_line("collect", "--tested-checkout", self.tested, "--output", self.output,
                                           succeeds=False, in_process=True)
                proof = json.loads((self.output / "proof.json").read_text())
                self.assertIn(error, result.stderr)
                self.assertEqual(proof["execution_status"], "unverified")
                self.assertEqual(proof["certification_status"], "refused")
                self.assertEqual(proof["cases"], {})
                if "invocation" in problem:
                    self.assertNotIn("status=PASSED", result.stdout)

    def test_collect_refuses_xml_replaced_after_a_successful_command(self):
        self.prepare()
        self.write_test_result(xml='<testsuite skipped="1"><testcase name="TestOptIn"><skipped/></testcase></testsuite>')
        (self.root / "testlogs/example/proof_test/test.xml").write_text(
            '<testsuite tests="1"><testcase name="TestOptIn"/></testsuite>'
        )
        result = self.command_line("collect", "--tested-checkout", self.tested, "--output", self.output,
                                   succeeds=False)
        proof = json.loads((self.output / "proof.json").read_text())
        self.assertIn("test.xml report differs from the Bazel invocation", result.stderr)
        self.assertEqual(proof["execution_status"], "passed")
        self.assertEqual(proof["certification_status"], "refused")
        self.assertEqual(proof["cases"], {})

    def test_collect_keeps_unverified_skips_from_an_unmatched_report(self):
        self.prepare()
        self.write_test_result(xml='<testsuite tests="1"><testcase name="TestOptIn"/></testsuite>')
        xml = '<testsuite skipped="1"><testcase name="TestOptIn"><skipped/></testcase></testsuite>'
        (self.root / "testlogs/example/proof_test/test.xml").write_text(xml)
        result = self.command_line("collect", "--tested-checkout", self.tested, "--output", self.output,
                                   succeeds=False)
        self.assertIn("test.xml report differs from the Bazel invocation", result.stderr)
        proof = json.loads((self.output / "proof.json").read_text())
        self.assertEqual(proof["certification_status"], "refused")
        self.assertEqual(proof["cases"], {})
        row, = proof["xml_skips"]
        self.assertEqual(row["cases"], [{"name": "TestOptIn", "classname": None}])
        self.assertEqual(row["evidence"], "UNVERIFIED")
        self.assertEqual((self.output / row["report"]).read_text(), xml)

    def test_collect_reports_failed_bazel_query_as_a_prerequisite(self):
        self.prepare()
        path = self.fake_tool("bazel", '[ "$1" = query ] || exit 99\nprintf "no such target\\n" >&2\nexit 7\n')
        with patch.dict(os.environ, PATH=path):
            run = self.command_line("run", "--tested-checkout", self.tested, "--output", self.output,
                                    succeeds=False)
        self.assertIn("bazel query failed", run.stderr)
        self.assertIn("no such target", (self.output / "bazel.log").read_text())
        result = self.command_line("collect", "--tested-checkout", self.tested, "--output", self.output,
                                   succeeds=False)
        proof = json.loads((self.output / "proof.json").read_text())
        self.assertEqual(proof["termination"], "prerequisite_failed")
        self.assertEqual(proof["execution_status"], "unverified")
        self.assertEqual(proof["cases"], {})
        self.assertIsNone(proof["exit_code"])
        self.assertIn(f"prerequisite failed: bazel query failed for {LABEL} (exit 7)", result.stderr)
        self.assertNotIn("status=PASSED", result.stdout)

    def test_failed_go_query_with_partial_output_is_reported(self):
        self.prepare(evidence="go-cases")
        path = self.fake_tool(
            "bazel",
            'case " $* " in\n'
            '  *" --output=label_kind "*) printf "go_test rule //example:proof_test\\n";;\n'
            '  *" --output=streamed_jsonproto "*) printf \'{"type":"RULE"}\\n\'; printf "query failed\\n" >&2; exit 7;;\n'
            '  *) exit 99;;\nesac\n',
        )
        with patch.dict(os.environ, PATH=path):
            self.command_line("run", "--tested-checkout", self.tested, "--output", self.output, succeeds=False)
        self.command_line("collect", "--tested-checkout", self.tested, "--output", self.output, succeeds=False)
        proof = json.loads((self.output / "proof.json").read_text())
        self.assertEqual(proof["termination"], "prerequisite_failed")
        self.assertIn("Go producer query failed", proof["errors"][0])
        self.assertEqual(proof["cases"], {})

    def test_successful_retry_replaces_failed_prerequisite(self):
        self.prepare()
        xml = '<testsuite><testcase name="TestAssertion"/></testsuite>'
        self.write_test_result(xml=xml)
        bep = self.root / "source-bep.json"
        shutil.copyfile(self.output / "bep.json", bep)
        spawn_log = self.root / "source-spawns.proto"
        spawn_log.write_bytes(compact_xml_fixture(xml, EARLIER_INVOCATION))
        self.fake_tool("zstd", 'exec cat\n')
        path = self.fake_tool("bazel", '[ "$1" = query ] || exit 99\nexit 7\n')
        with patch.dict(os.environ, PATH=path):
            self.command_line("run", "--tested-checkout", self.tested, "--output", self.output, succeeds=False)
        result = self.command_line("collect", "--tested-checkout", self.tested, "--output", self.output, succeeds=False)
        self.assertIn("prerequisite failed", result.stderr)
        self.assertNotIn("status=PASSED", result.stdout)
        path = self.fake_tool(
            "bazel",
            'case "$1" in\n'
            '  query) printf "sh_test rule //example:proof_test\\n";;\n'
            '  info) printf "bazel-testlogs: %s/testlogs\\nexecution_root: %s\\n" "$FIXTURE_ROOT" "$FIXTURE_ROOT";;\n'
            '  test) for arg do case "$arg" in\n'
            '    --build_event_json_file=*) output="${arg#*=}";;\n'
            '    --execution_log_compact_file=*) spawns="${arg#*=}";;\n'
            '  esac; done\n'
            '  cp "$FIXTURE_ROOT/source-spawns.proto" "$spawns" || exit 99\n'
            '  if [ "${FIXTURE_OLD_BEP:-}" = 1 ]; then\n'
            '    cp "$FIXTURE_ROOT/source-bep.json" "$output" || exit 99\n'
            '  else\n'
            f'    sed "s/{INVOCATION}/{EARLIER_INVOCATION}/" "$FIXTURE_ROOT/source-bep.json" > "$output" || exit 99\n'
            '  fi\n'
            f'  printf "INFO: Invocation ID: {EARLIER_INVOCATION}\\nnew test output\\n";;\n'
            '  *) exit 99;;\nesac\n',
        )
        with patch.dict(os.environ, PATH=path, FIXTURE_ROOT=str(self.root)):
            self.command_line("run", "--tested-checkout", self.tested, "--output", self.output)
        self.command_line("collect", "--tested-checkout", self.tested, "--output", self.output)
        proof = json.loads((self.output / "proof.json").read_text())
        self.assertEqual(proof["termination"], "exited")
        self.assertEqual(proof["cases"], {LABEL: 1})

        skipped = '<testsuite skipped="1"><testcase name="TestOptIn"><skipped/></testcase></testsuite>'
        spawn_log.write_bytes(compact_xml_fixture(skipped, EARLIER_INVOCATION))
        with patch.dict(os.environ, PATH=path, FIXTURE_ROOT=str(self.root)):
            self.command_line("run", "--tested-checkout", self.tested, "--output", self.output)
        result = self.command_line("collect", "--tested-checkout", self.tested, "--output", self.output,
                                   succeeds=False)
        self.assertIn("test.xml report differs from the Bazel invocation", result.stderr)
        proof = json.loads((self.output / "proof.json").read_text())
        self.assertEqual(proof["execution_status"], "passed")
        self.assertEqual(proof["cases"], {})

        (self.root / "testlogs/example/proof_test/test.xml").write_text(skipped)
        with patch.dict(os.environ, PATH=path, FIXTURE_ROOT=str(self.root), FIXTURE_OLD_BEP="1"):
            result = self.command_line("run", "--tested-checkout", self.tested, "--output", self.output,
                                       succeeds=False)
        self.assertIn("BEP invocation differs from the current Bazel execution log", result.stderr)
        result = self.command_line("collect", "--tested-checkout", self.tested, "--output", self.output,
                                   succeeds=False)
        self.assertNotIn("status=PASSED", result.stdout)
        proof = json.loads((self.output / "proof.json").read_text())
        self.assertEqual(proof["execution_status"], "unverified")
        self.assertEqual(proof["cases"], {})
        row, = proof["xml_skips"]
        self.assertEqual(row["evidence"], "UNVERIFIED")
        self.assertEqual((self.output / row["report"]).read_text(), skipped)

    def service_graph(self, args, inner=LABEL + "_inner", *, timed=True, runner_src="//bazel/go:service-test-run.sh",
                      wrapped=None, guest_tagged=True, runner_holds_inner=True, public_holds_inner=True, script=None):
        service, runner, guest = "//example:service", "//example:runner", "//sim:guest"

        def rule(name, kind, **attributes):
            def attribute(key, value):
                if isinstance(value, dict):
                    return {"name": key, "stringDictValue": [{"key": k, "value": v} for k, v in value.items()]}
                return {"name": key, ("stringValue" if isinstance(value, str) else "stringListValue"): value}

            return json.dumps({"type": "RULE", "rule": {"name": name, "ruleClass": kind, "attribute": [
                attribute(key, value) for key, value in attributes.items()
            ]}})

        runner_data = [guest, "//bazel/go:wrapper.sh"]
        if runner_holds_inner:
            runner_data.append(inner)
        if runner_src == "//bazel/tools:with-tools.sh":
            runner_data.append(script or "//packages/envoy/scripts:dispatch-build-test.sh")
        public_data = [guest, inner] if public_holds_inner else [guest]
        env = {"env": {"LEGION_WRAPPED_TEST": wrapped}} if wrapped is not None else {}
        if timed:
            services = [
                rule(LABEL, "timed_service_test", service=service, args=args, data=[service, *public_data]),
                rule(service, "service_test_binary", test=runner, data=[guest, inner], **env),
            ]
        else:
            services = [rule(LABEL, "service_test", test=runner, args=args, data=public_data, **env)]
        return "\n".join([
            *services,
            rule(runner, "sh_binary", srcs=[runner_src], data=runner_data),
            rule(guest, "go_test_binary", tags=["ci-inner"] if guest_tagged else []),
            rule(inner, "go_test_binary", tags=["ci-inner"]),
        ])

    def test_run_requests_service_and_runner_and_records_only_the_named_producer(self):
        inner = LABEL + "_inner"
        provider = json.dumps({"label": inner, "archives": [
            {"label": inner, "name": "proof_test_inner", "importpath": "example.com/proof"},
        ]})
        path = self.fake_tool("bazel", r"""
case "$1" in
  query)
    attrs=
    for option do
      case "$option" in
        --output=label_kind) printf '%s rule //example:proof_test\n' "$KIND"; exit 0 ;;
        --proto:output_rule_attrs=*) attrs=",${option#*=}," ;;
      esac
      expression=$option
    done
    for attribute in args service test srcs env data tags; do
      case "$attrs" in *",$attribute,"*) ;; *) exit 2 ;; esac
    done
    for operator in 'labels(data,' 'labels(service,' 'labels(test, $services)'; do
      case "$expression" in *"$operator"*) ;; *) exit 2 ;; esac
    done
    echo "$GRAPH" ;;
  cquery)
    for option do last=$option; done
    [ "$last" = 'set(//example:proof_test_inner)' ] || exit 3
    echo "$PROVIDER" ;;
  info) printf 'bazel-testlogs: %s/testlogs\nexecution_root: %s\n' "$PWD" "$PWD" ;;
  test) exit 7 ;;
  *) exit 99 ;;
esac
""")
        executable = "$(rootpath :proof_test_inner)"
        for kind, args in (
            ("service_test", [executable]),
            ("timed_service_test", ["60", "$(rootpath :service)", executable]),
        ):
            with self.subTest(kind=kind):
                self.output = self.root / kind
                self.prepare(evidence="go-cases")
                graph = self.service_graph(args, timed=kind == "timed_service_test")
                with patch.dict(os.environ, PATH=path, KIND=kind, GRAPH=graph, PROVIDER=provider):
                    result = self.command_line("run", "--tested-checkout", self.tested, "--output", self.output,
                                               succeeds=False)
                self.assertIn("bazel test exited 7", result.stderr)
                saved = json.loads((self.output / "go-producers.json").read_text())
                self.assertEqual(saved[LABEL], {"kind": kind, "native": inner, "importpath": "example.com/proof"})

    def test_old_service_graph_without_runner_requires_fresh_evidence(self):
        args = ["60", "$(rootpath :service)", "$(rootpath :proof_test_inner)"]
        graph = self.service_graph(args, guest_tagged=False)
        old_graph = "\n".join(line for line in graph.splitlines() if json.loads(line)["rule"]["ruleClass"] != "sh_binary")
        (self.root / "go-producers-query.jsonl").write_text(old_graph)
        with self.assertRaisesRegex(ValueError, "missing declared service runner.*rerun.*refresh"):
            TEST_TARGET.go_graph(self.root, [LABEL])

    def test_service_rejects_a_guest_launcher_or_missing_executable(self):
        executable = "$(rootpath :proof_test_inner)"
        for launcher, words, problem in (
            ("guest", [executable], "invalid timed service launcher"),
            ("service", [], "no unambiguous"),
            ("service", ["--", executable], "no unambiguous"),
        ):
            args = ["60", f"$(rootpath :{launcher})", "--shard", "0", "2", *words]
            graph = self.service_graph(args, runner_src="//bazel/go:wrapper.sh", guest_tagged=False)
            (self.root / "go-producers-query.jsonl").write_text(graph)
            with self.subTest(launcher=launcher, words=words), self.assertRaisesRegex(ValueError, problem):
                TEST_TARGET.go_graph(self.root, [LABEL])

    def test_service_producer_must_be_in_the_runners_direct_data(self):
        args = ["60", "$(rootpath :service)", "$(rootpath :proof_test_inner)"]
        graph = self.service_graph(args, runner_holds_inner=False)
        (self.root / "go-producers-query.jsonl").write_text(graph)
        with self.assertRaisesRegex(ValueError, "runner does not directly hold"):
            TEST_TARGET.go_graph(self.root, [LABEL])

    def test_service_producer_must_be_in_the_public_targets_direct_data(self):
        args = ["60", "$(rootpath :service)", "$(rootpath :proof_test_inner)"]
        graph = self.service_graph(args, guest_tagged=False, public_holds_inner=False)
        (self.root / "go-producers-query.jsonl").write_text(graph)
        with self.assertRaisesRegex(ValueError, "no unambiguous"):
            TEST_TARGET.go_graph(self.root, [LABEL])

    def test_legacy_service_rejects_an_invalid_tagged_executable_and_accepts_go_flags(self):
        prefix = ["60", "$(rootpath :service)"]
        graph = self.service_graph(
            [*prefix, "--tagged", "$(rootpath //tools/tagged-tests)", "smoke", "example",
             "not-a-label", "$(rootpath :proof_test_inner)"], runner_src="//example:legacy.sh", guest_tagged=False,
        )
        query = self.root / "go-producers-query.jsonl"
        query.write_text(graph)
        with self.assertRaisesRegex(ValueError, "no unambiguous"):
            TEST_TARGET.go_graph(self.root, [LABEL])
        query.write_text(self.service_graph([*prefix, "-test.run", "^TestA$$"], runner_src="//example:legacy.sh",
                                            guest_tagged=False))
        self.assertEqual(TEST_TARGET.go_graph(self.root, [LABEL])[LABEL]["native"], LABEL + "_inner")

    def test_service_guest_is_not_the_go_producer(self):
        for executable, expected in (
            ("$(rootpath proof_test_inner)", LABEL + "_inner"),
            ("$(rootpath :proof_test_inner)", LABEL + "_inner"),
            ("'$(rlocationpath :proof_test_inner)'", LABEL + "_inner"),
            ("$(rootpath //example)", "//example:example"),
            ("./$(rootpath @//example:proof_test_inner)", LABEL + "_inner"),
            ("--test TestA $(rootpath :proof_test_inner)", None),
            ("missing", None),
        ):
            inner = expected or LABEL + "_inner"
            args = ["60", "$(rootpath :service)", "--shard 0 2", executable, "-guest", "$(rootpath //sim:guest)"]
            (self.root / "go-producers-query.jsonl").write_text(self.service_graph(args, inner))
            with self.subTest(executable=executable):
                if expected is None:
                    with self.assertRaisesRegex(ValueError, "no unambiguous"):
                        TEST_TARGET.go_graph(self.root, [LABEL])
                else:
                    self.assertEqual(TEST_TARGET.go_graph(self.root, [LABEL])[LABEL]["native"], expected)

    def test_dispatch_service_uses_its_own_option_grammar(self):
        prefix = ["60", "$(rootpath :service)", "--wrapper", "$(rootpath //bazel/go:wrapper.sh)"]
        executable = "$(rootpath :proof_test_inner)"
        for words, expected in (
            (["--test", "TestA", "--", executable], LABEL + "_inner"),
            (["--shard", "0", "2", executable], None),
        ):
            args = [*prefix, *words]
            graph = self.service_graph(args, runner_src="//packages/envoy/scripts:dispatch-build-test.sh")
            (self.root / "go-producers-query.jsonl").write_text(graph)
            with self.subTest(words=words):
                if expected is None:
                    with self.assertRaisesRegex(ValueError, "no unambiguous"):
                        TEST_TARGET.go_graph(self.root, [LABEL])
                else:
                    self.assertEqual(TEST_TARGET.go_graph(self.root, [LABEL])[LABEL]["native"], expected)

    def test_dispatch_requires_the_go_wrapper_operand(self):
        args = ["60", "$(rootpath :service)", "--wrapper", "$(rootpath //sim:guest)",
                "$(rootpath :proof_test_inner)"]
        graph = self.service_graph(args, runner_src="//packages/envoy/scripts:dispatch-build-test.sh")
        (self.root / "go-producers-query.jsonl").write_text(graph)
        with self.assertRaisesRegex(ValueError, "no unambiguous"):
            TEST_TARGET.go_graph(self.root, [LABEL])

    def test_tools_service_reads_the_exact_wrapped_script_from_the_service_environment(self):
        args = ["60", "$(rootpath :service)", "--wrapper", "$(rootpath //bazel/go:wrapper.sh)",
                "--test", "TestA", "--", "$(rootpath :proof_test_inner)"]
        query = self.root / "go-producers-query.jsonl"
        runner_src = "//bazel/tools:with-tools.sh"
        query.write_text(self.service_graph(args, runner_src=runner_src,
                                            wrapped="$(rlocationpath //packages/envoy/scripts:dispatch-build-test.sh)"))
        self.assertEqual(TEST_TARGET.go_graph(self.root, [LABEL])[LABEL]["native"], LABEL + "_inner")
        query.write_text(self.service_graph(args, runner_src=runner_src, guest_tagged=False,
                                            wrapped="$(rlocationpath :dispatch-build-test.sh)"))
        with self.assertRaisesRegex(ValueError, "no unambiguous"):
            TEST_TARGET.go_graph(self.root, [LABEL])

    def test_custom_service_script_has_one_go_producer(self):
        query = self.root / "go-producers-query.jsonl"
        args = ["60", "$(rootpath :service)", "TestIssueCreateClientsLive"]
        for script in ("//example:issue-create.sh", "//example:step-models-chain-run.sh", "//bazel/sh:checkout.sh"):
            for guest in (False, True):
                graph = self.service_graph(args, runner_src="//bazel/tools:with-tools.sh", guest_tagged=guest,
                                           wrapped=f"$(rlocationpath {script})", script=script)
                query.write_text(graph)
                if guest:
                    with self.assertRaisesRegex(ValueError, "no unambiguous"):
                        TEST_TARGET.go_graph(self.root, [LABEL])
                else:
                    self.assertEqual(TEST_TARGET.go_graph(self.root, [LABEL])[LABEL]["native"], LABEL + "_inner")

    def test_go_report_refusal_names_the_observed_problem(self):
        fixtures = self.root
        skips = '<testsuite skipped="1"><testcase name="TestOptIn"><skipped/></testcase></testsuite>'
        package = "example.com/proof"
        for xml, problem in ((skips, "only skipped cases"), (None, "missing or nonlocal test.xml")):
            with self.subTest(problem):
                self.root = fixtures / problem
                self.output = self.root / "evidence"
                self.prepare(evidence="go-cases")
                self.write_test_result(xml=xml)
                (self.output / "go-producers-query.jsonl").write_text(json.dumps({
                    "type": "RULE", "rule": {"name": LABEL, "ruleClass": "go_test"},
                }) + "\n")
                (self.output / "go-producers-cquery.jsonl").write_text(json.dumps({
                    "label": LABEL, "archives": [{"label": LABEL, "name": "proof_test", "importpath": package}],
                }) + "\n")
                (self.output / "go-producers.json").write_text(json.dumps({
                    LABEL: {"kind": "go_test", "native": LABEL, "importpath": package},
                }))
                self.command_line("collect", "--tested-checkout", self.tested, "--output", self.output,
                                  succeeds=False)
                proof = json.loads((self.output / "proof.json").read_text())
                self.assertEqual(proof["cases"], {})
                self.assertEqual(len(proof["errors"]), 1, proof["errors"])
                self.assertIn(problem, proof["errors"][0])

    def test_go_cases_bind_a_declared_skip_and_refuse_a_skip_the_events_deny(self):
        fixtures = self.root
        package = "example.com/proof"

        def report(skips, cases=("TestRan", "TestAlso", "TestOptIn")):
            suites = "".join(
                f'<testsuite name="{package}.{case}" tests="1" skipped="{int(case in skips)}">'
                f'<testcase classname="proof" name="{case}">'
                + ('<skipped message="no fixture"/>' if case in skips else "")
                + "</testcase></testsuite>"
                for case in cases
            )
            return f"<testsuites>{suites}</testsuites>"

        events = [
            {"Action": "run", "Package": package, "Test": "TestRan"},
            {"Action": "pass", "Package": package, "Test": "TestRan", "Elapsed": 0},
            {"Action": "run", "Package": package, "Test": "TestAlso"},
            {"Action": "pass", "Package": package, "Test": "TestAlso", "Elapsed": 0},
            {"Action": "run", "Package": package, "Test": "TestOptIn"},
            {"Action": "skip", "Package": package, "Test": "TestOptIn", "Elapsed": 0},
            {"Action": "pass", "Package": package, "Elapsed": 0.1},
        ]
        for case, xml, failure in (
            ("the skip the events declare", report({"TestOptIn"}), None),
            ("a skip of a case that ran", report({"TestRan", "TestOptIn"}),
             "native XML skips do not match the Go events"),
            ("no skip where the events show one", report(set()),
             "native XML skips do not match the Go events"),
            ("a skip named in place of the one the events show", report({"TestRan"}),
             "native XML skips do not match the Go events"),
            ("a passing case the report leaves out", report({"TestOptIn"}, ("TestRan", "TestOptIn")),
             "native XML cases do not match the Go events"),
            ("a passing case the report names in place of one that ran",
             report({"TestOptIn"}, ("TestRan", "TestOther", "TestOptIn")),
             "native XML cases do not match the Go events"),
        ):
            with self.subTest(case):
                self.root = fixtures / case
                self.output = self.root / "evidence"
                self.prepare(evidence="go-cases")
                self.write_test_result(xml=xml)
                bep = self.output / "bep.json"
                lines = [json.loads(line) for line in bep.read_text().splitlines()]
                target = {"label": LABEL, "configuration": {"id": "fixture"}}
                for line in lines:
                    if "testResult" in line.get("id", {}):
                        line["testResult"]["testAttemptDurationMillis"] = 100
                lines.insert(1, {"id": {"targetConfigured": target}, "configured": {"targetKind": "go_test rule"}})
                bep.write_text("".join(json.dumps(line) + "\n" for line in lines))
                (self.output / "go-producers-query.jsonl").write_text(json.dumps({
                    "type": "RULE", "rule": {"name": LABEL, "ruleClass": "go_test"},
                }) + "\n")
                (self.output / "go-producers-cquery.jsonl").write_text(json.dumps({
                    "label": LABEL, "archives": [{"label": LABEL, "name": "proof_test", "importpath": package}],
                }) + "\n")
                (self.output / "go-producers.json").write_text(json.dumps({
                    LABEL: {"kind": "go_test", "native": LABEL, "importpath": package},
                }))
                path = self.fake_tool("go", "cat <<'EOF'\n" + "".join(json.dumps(event) + "\n" for event in events) + "EOF\n")
                with patch.dict(os.environ, PATH=path):
                    result = self.command_line("collect", "--tested-checkout", self.tested, "--output", self.output,
                                               succeeds=failure is None, in_process=True)
                proof = json.loads((self.output / "proof.json").read_text())
                if failure is not None:
                    self.assertEqual(proof["cases"], {})
                    self.assertEqual(len(proof["errors"]), 1, proof["errors"])
                    self.assertIn(failure, proof["errors"][0])
                    continue
                self.assertEqual(proof["errors"], [])
                self.assertEqual(proof["cases"], {LABEL: 2})
                self.assertEqual(proof["skipped_cases"], {LABEL: 1})
                self.assertEqual(proof["report_evidence"][LABEL][0]["nested_case_completeness"], "verified")
                self.assertIn("cases=2 skipped=1", result.stdout)

    def stopped(self, steps, succeeds=True, labels=LABEL, **environment):
        variables = {"GITHUB_RUN_ID": "52571754081", "GITHUB_RUN_ATTEMPT": "1", "GITHUB_JOB": "test-target"}
        variables.update(environment)
        if steps is not None:
            variables["STOP_STEPS"] = steps
        with patch.dict(os.environ, variables):
            self.command(
                "stopped", "--reason=cancelled", "--steps-env=STOP_STEPS",
                "--workflow-sha", self.workflow_sha, f"--tested-sha={self.tested_sha}",
                f"--labels={labels}", "--request-id=fixture-request", "--evidence=target-exit",
                "--output", self.output, succeeds=succeeds,
            )
        return json.loads((self.output / "stop-reason.json").read_text())

    def test_cancelled_job_records_what_ran_and_what_it_reached(self):
        self.prepare()
        (self.output / "bep.json").write_text('{"id": {"started": {}}}\n')
        record = self.stopped(json.dumps({
            "checkout-runner": {"outcome": "success", "conclusion": "success"},
            "exact-bazel": {"outcome": "cancelled", "conclusion": "cancelled"},
        }))
        self.assertEqual(record["reason"], "cancelled")
        self.assertEqual(record["run_id"], "52571754081")
        self.assertEqual(record["job"], "test-target")
        self.assertEqual(record["tested_sha"], self.tested_sha)
        self.assertEqual(record["labels"], [LABEL])
        self.assertEqual(record["steps"]["exact-bazel"], {"outcome": "cancelled", "conclusion": "cancelled"})
        self.assertEqual(record["steps"]["checkout-runner"]["outcome"], "success")
        reached = {item["name"]: item["bytes"] for item in record["evidence_files"]}
        self.assertIn("request.json", reached)
        self.assertEqual(reached["bep.json"], len('{"id": {"started": {}}}\n'))
        self.assertRegex(record["recorded_at"], r"^20[0-9]{2}-[01][0-9]-[0-3][0-9]T[0-9:]{8}Z$")

    def test_cancelled_job_with_no_validated_request_still_records_a_reason(self):
        record = self.stopped(None)
        self.assertEqual(record["reason"], "cancelled")
        self.assertEqual(record["labels"], [LABEL])
        self.assertEqual(record["steps"], {})
        self.assertEqual(record["evidence_files"], [])
        self.command("collect", "--tested-checkout", self.tested, "--output", self.output,
                     "--bazel-step-outcome=cancelled", succeeds=False)
        self.assertTrue((self.output / "stop-reason.json").exists())

    def test_stop_record_survives_a_malformed_steps_context(self):
        for steps in ("", "not json", "[]", '"text"', '{"free-disk": "success"}'):
            with self.subTest(steps=steps):
                (self.output / "stop-reason.json").unlink(missing_ok=True)
                record = self.stopped(steps)
                self.assertEqual(record["reason"], "cancelled")
                self.assertIn(record["steps"], (None, {}))

    def test_a_failed_record_write_leaves_no_partial_record_where_the_upload_reads(self):
        self.output.mkdir(parents=True)
        (self.output / "stop-reason.txt").write_text("cancellation seen\n")
        with patch.object(TEST_TARGET.os, "replace", side_effect=OSError("No space left on device")):
            with patch.dict(os.environ, {"STOP_STEPS": "{}"}):
                self.command(
                    "stopped", "--reason=cancelled", "--steps-env=STOP_STEPS",
                    f"--labels={LABEL}", "--output", self.output, succeeds=False,
                )
        self.assertEqual(["stop-reason.txt"], sorted(item.name for item in self.output.iterdir()))
        self.assertFalse((self.output.parent / "stop-reason.json.part").exists())


if __name__ == "__main__":
    unittest.main()
