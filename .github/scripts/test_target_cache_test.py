from contextlib import redirect_stderr, redirect_stdout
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
import traceback
import unittest
from unittest.mock import patch


HELPER = Path(__file__).with_name("test-target.py")
HELPER_SPEC = importlib.util.spec_from_file_location("test_target", HELPER)
TEST_TARGET = importlib.util.module_from_spec(HELPER_SPEC)
HELPER_SPEC.loader.exec_module(TEST_TARGET)
LABEL = "//example:proof_test"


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
            except Exception:
                traceback.print_exc()
                returncode = 1
        return self.exited(subprocess.CompletedProcess(argv, returncode, stdout.getvalue(), stderr.getvalue()), succeeds)

    def command_line(self, *args, succeeds=True):
        result = subprocess.run([sys.executable, "-S", "-B", str(HELPER), *map(str, args)], text=True, capture_output=True)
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

    def test_only_a_commit_of_this_repository_gets_the_shared_cache(self):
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
                    self.command_line("cache", "--output", self.output, succeeds=given is not None)
                if given is None:
                    self.assertEqual(answer.read_text(), "")
                    self.assertFalse(decision.exists())
                else:
                    self.assertEqual(answer.read_text(), f"use={str(given).lower()}\n")
                    self.assertEqual(json.loads(decision.read_text()), {"tested_sha": self.tested_sha, "shared_cache": given})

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
        shutil.copytree(self.seeds / "tested", self.tested)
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
  info) printf '%s/testlogs\\n' "$PWD" ;;
  test) : ;;
  *) exit 2 ;;
esac
""")
        with patch.dict(os.environ, PATH=path, BASE=base, SNAPSHOTS=str(snapshots)):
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

    def write_test_result(self, *, xml, exit_code=0, cached=False, include_result=True):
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
            {"id": {"started": {}}, "started": {"command": "test"}},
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
        (self.output / "bazel.log").write_text("bazel test output\n")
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
            ("required skipped case", skipped, 0, False, True, "passed", False, None, "reports skipped"),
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
                                           succeeds=accepted)
                proof = json.loads((self.output / "proof.json").read_text())
                self.assertEqual(proof.get("execution_status"), execution)
                self.assertEqual(proof.get("certification_status"), "accepted" if accepted else "refused")
                self.assertEqual(proof["cases"], {LABEL: count} if count is not None else {})
                if failure:
                    self.assertIn(failure, result.stderr)
                if xml == skipped:
                    row, = proof["xml_skips"]
                    self.assertEqual(row["label"], LABEL)
                    self.assertEqual(row["cases"], [{"name": "TestNeedsFixture", "classname": "suite"}])
                    self.assertEqual((self.output / row["report"]).read_text(), skipped)
                else:
                    self.assertEqual(proof["xml_skips"], [])

    def test_go_report_refusal_names_the_observed_problem(self):
        fixtures = self.root
        skips = '<testsuite skipped="1"><testcase name="TestOptIn"><skipped/></testcase></testsuite>'
        package = "example.com/proof"
        for xml, problem in ((skips, "skipped"), (None, "missing or nonlocal test.xml")):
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


if __name__ == "__main__":
    unittest.main()
