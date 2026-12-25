import functools
import hashlib
from http.server import SimpleHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import threading
import unittest


HELPER = Path(__file__).with_name("test-target.py")
LABEL = "//example:proof_test"
XML = '<testsuite tests="2" failures="0" errors="0"><testcase name="first"/><testcase name="second"/></testsuite>'


class TestTargetProof(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.workflow = self.root / "workflow"
        self.tested = self.root / "tested"
        self.output = self.root / "evidence"
        self.workflow_sha = self.repository(self.workflow, "runner")
        self.tested_sha = self.repository(self.tested, "source")

    def repository(self, path, content):
        path.mkdir()
        self.git(path, "init", "--quiet")
        (path / "input").write_text(content)
        self.git(path, "add", "input")
        self.git(path, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "--quiet", "-m", "fixture")
        return self.git(path, "rev-parse", "HEAD").strip()

    def git(self, path, *args):
        env = dict(os.environ, GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull)
        return subprocess.check_output(["git", "-C", str(path), *args], text=True, env=env)

    def command(self, *args, succeeds=True):
        result = subprocess.run([sys.executable, "-B", str(HELPER), *map(str, args)], text=True, capture_output=True)
        if succeeds:
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        else:
            self.assertNotEqual(result.returncode, 0, result.stdout + result.stderr)
        return result

    def prepare(self, labels=LABEL, tested_sha=None, succeeds=True):
        return self.command(
            "prepare", "--workflow-checkout", self.workflow,
            "--workflow-sha", self.workflow_sha,
            "--tested-sha", tested_sha or self.tested_sha,
            f"--labels={labels}", "--request-id", "fixture-request",
            "--output", self.output, succeeds=succeeds,
        )

    def fixture(self, xml=XML):
        self.prepare()
        self.command("check", "--tested-checkout", self.tested, "--output", self.output)
        logs = self.root / "testlogs"
        report = logs / "example" / "proof_test"
        report.mkdir(parents=True)
        (report / "test.xml").write_text(xml)
        (report / "test.log").write_text("both cases executed\n")
        (self.output / "testlogs-path").write_text(str(logs))
        (self.output / "bazel.log").write_text("Bazel full console output\n")
        (self.output / "bazel-exit-code").write_text("0\n")
        events = [
            {"id": {"buildMetadata": {}}, "buildMetadata": {"metadata": {"COMMIT_SHA": self.tested_sha, "WORKFLOW_COMMIT_SHA": self.workflow_sha}}},
            {"id": {"testResult": {"label": LABEL, "run": 1, "shard": 1, "attempt": 1}}, "testResult": {
                "status": "PASSED", "executionInfo": {"strategy": "local"},
                "testActionOutput": [{"name": name, "uri": (report / name).as_uri()} for name in ("test.xml", "test.log")],
            }},
            {"id": {"testSummary": {"label": LABEL}}, "testSummary": {"overallStatus": "PASSED", "totalRunCount": 1, "runCount": 1, "shardCount": 1}},
            {"id": {"buildFinished": {}}, "finished": {"exitCode": {"code": 0}}, "lastMessage": True},
        ]
        self.save_events(events)
        return events, report

    def save_events(self, events):
        (self.output / "bep.json").write_text("".join(json.dumps(event) + "\n" for event in events))

    def collect(self, succeeds=True):
        return self.command("collect", "--tested-checkout", self.tested, "--output", self.output, succeeds=succeeds)

    def test_independent_commits_and_complete_reports_are_retained(self):
        self.fixture()
        self.collect()
        proof = json.loads((self.output / "proof.json").read_text())
        self.assertEqual(proof["errors"], [])
        self.assertEqual(proof["cases"], {LABEL: 2})
        request = json.loads((self.output / "request.json").read_text())
        self.assertEqual(request["workflow_sha"], self.workflow_sha)
        self.assertEqual(request["tested_sha"], self.tested_sha)
        self.assertNotEqual(self.workflow_sha, self.tested_sha)
        reports = self.output / "test-reports" / "example" / "proof_test" / "run-1-shard-1-attempt-1"
        self.assertEqual((reports / "test.xml").read_text(), XML)
        self.assertEqual((reports / "test.log").read_text(), "both cases executed\n")

    def test_moving_and_malformed_commit_inputs_are_refused(self):
        for sha in ("main", "HEAD", "a" * 39, "A" * 40):
            with self.subTest(sha=sha):
                self.prepare(tested_sha=sha, succeeds=False)

    def test_patterns_suites_flags_and_queries_are_not_labels(self):
        for labels in ("", "//...", "//example/...", "//example", "//example:all", "//example:*", "//example:all-targets", "--config=remote", "tests(//example:proof_test)", "//example:../test", LABEL + " " + LABEL):
            with self.subTest(labels=labels):
                self.prepare(labels=labels, succeeds=False)
                request = json.loads((self.output / "inputs.json").read_text())
                self.assertEqual(request["labels"], labels)

    def test_wrong_tested_head_is_refused_and_recorded(self):
        self.prepare(tested_sha=self.workflow_sha)
        self.command("check", "--tested-checkout", self.tested, "--output", self.output, succeeds=False)
        commits = json.loads((self.output / "commits.json").read_text())
        self.assertEqual(commits["tested_sha"], self.tested_sha)

    def test_dirty_tested_source_is_refused(self):
        self.prepare()
        (self.tested / "input").write_text("modified source")
        self.command("check", "--tested-checkout", self.tested, "--output", self.output, succeeds=False)

    def test_missing_summary_and_missing_attempt_are_refused(self):
        events, _ = self.fixture()
        for absent in ("testSummary", "testResult"):
            with self.subTest(absent=absent):
                self.save_events([event for event in events if absent not in event["id"]])
                self.collect(succeeds=False)

    def test_skipped_incompatible_failed_and_remote_results_are_refused(self):
        events, _ = self.fixture()
        for status in ("NO_STATUS", "INCOMPLETE", "FAILED", "FAILED_TO_BUILD", "TOOL_HALTED_BEFORE_TESTING"):
            with self.subTest(status=status):
                events[1]["testResult"]["status"] = status
                self.save_events(events)
                self.collect(succeeds=False)
        events[1]["testResult"]["status"] = "PASSED"
        events[1]["testResult"]["executionInfo"]["strategy"] = "remote"
        self.save_events(events)
        self.collect(succeeds=False)

    def test_missing_skipped_disabled_failed_and_miscounted_cases_are_refused(self):
        _, report = self.fixture()
        for xml in (
            '<testsuite tests="0"/>',
            '<testsuite tests="1"><testcase name="skip"><skipped/></testcase></testsuite>',
            '<testsuite tests="1" skipped="1"><testcase name="skip"/></testsuite>',
            '<testsuite tests="1"><testcase name="off" status="notrun"/></testsuite>',
            '<testsuite tests="1" disabled="1"><testcase name="off"/></testsuite>',
            '<testsuite tests="1"><testcase name="bad"><failure/></testcase></testsuite>',
            '<testsuite tests="2"><testcase name="missing"/></testsuite>',
            '<testsuite tests="1">',
            '<testsuite tests="1"><testcase/></testsuite>',
        ):
            with self.subTest(xml=xml):
                (report / "test.xml").write_text(xml)
                self.collect(succeeds=False)

    def test_missing_reports_and_escaping_report_paths_are_refused(self):
        events, report = self.fixture()
        (report / "test.log").unlink()
        self.collect(succeeds=False)
        outside = self.root / "outside.xml"
        outside.write_text(XML)
        events[1]["testResult"]["testActionOutput"][0]["uri"] = outside.as_uri()
        self.save_events(events)
        self.collect(succeeds=False)

    def test_truncated_stream_retains_available_failure_evidence(self):
        self.fixture()
        with (self.output / "bep.json").open("a") as stream:
            stream.write('{"truncated":')
        self.collect(succeeds=False)
        reports = list((self.output / "test-reports").rglob("test.xml"))
        self.assertEqual(len(reports), 1)

    def test_unrequested_tests_missing_shards_and_wrong_commit_metadata_are_refused(self):
        events, _ = self.fixture()
        variants = []
        wrong_label = json.loads(json.dumps(events))
        wrong_label[1]["id"]["testResult"]["label"] = "//extra:unrequested_test"
        variants.append(wrong_label)
        missing_shard = json.loads(json.dumps(events))
        missing_shard[2]["testSummary"].update(totalRunCount=2, shardCount=2)
        variants.append(missing_shard)
        wrong_commit = json.loads(json.dumps(events))
        wrong_commit[0]["buildMetadata"]["metadata"]["COMMIT_SHA"] = "0" * 40
        variants.append(wrong_commit)
        for variant in variants:
            with self.subTest(variant=variant):
                self.save_events(variant)
                self.collect(succeeds=False)

    def test_nonzero_bazel_exit_and_unfinished_stream_are_refused(self):
        events, _ = self.fixture()
        (self.output / "bazel-exit-code").write_text("4\n")
        self.collect(succeeds=False)
        (self.output / "bazel-exit-code").write_text("0\n")
        self.save_events(events[:-1])
        self.collect(succeeds=False)


class TestedSetupInputs(unittest.TestCase):
    def test_runner_installer_uses_tested_manifest_bazel_pin_and_downloader(self):
        import yaml

        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            runner = root / "runner"
            tested = root / "tested"
            home = root / "home"
            downloads = root / "downloads"
            action_path = Path(__file__).resolve().parents[1] / "actions" / "setup-bazel"
            for directory in (runner, tested, home, downloads, tested / ".github" / "actions" / "setup-bazel"):
                directory.mkdir(parents=True, exist_ok=True)
            (runner / ".bazelversion").write_text("0.0.0")
            (tested / ".bazelversion").write_text("9.9.9")
            (tested / "go.work").write_text("go 1.27.0\n")
            (runner / "go.work").write_text("go 1.1.0\n")
            configuration = tested / ".github" / "actions" / "setup-bazel"
            (configuration / "downloader.cfg").write_text("rewrite example.invalid tested.invalid\n")
            (configuration / "sandbox.bazelrc").write_text("build --sandbox_block_path=/tested-only\n")
            tools = []
            for name in ("bazelisk", "bazel", "bazelisk-aarch64", "bazel-aarch64"):
                binary = f"#!/bin/sh\nprintf 'tested-{name}\\n'\n".encode()
                (downloads / name).write_bytes(binary)
                tools.append({
                    "name": name, "version": "9.9.9",
                    "digest": hashlib.sha256(binary).hexdigest(), "digest_of": "fixture binary",
                    "primary": f"https://github.com/{name}", "primary_source": "github-release",
                    "primary_digest": "", "primary_digest_of": "", "primary_member": "", "max_time": 5,
                })
            manifest = tested / ".github" / "ci-tools.yaml"
            manifest.write_text(yaml.safe_dump({"tools": tools}))
            runner_configuration = runner / ".github" / "actions" / "setup-bazel"
            runner_configuration.mkdir(parents=True)
            (runner / ".github" / "ci-tools.yaml").write_text("tools: []\n")
            (runner_configuration / "downloader.cfg").write_text("rewrite example.invalid runner.invalid\n")
            (runner_configuration / "sandbox.bazelrc").write_text("build --sandbox_block_path=/runner-only\n")
            handler = functools.partial(SimpleHTTPRequestHandler, directory=downloads)
            server = ThreadingHTTPServer(("127.0.0.1", 0), handler)
            thread = threading.Thread(target=server.serve_forever, daemon=True)
            thread.start()
            self.addCleanup(server.server_close)
            self.addCleanup(thread.join)
            self.addCleanup(server.shutdown)
            action = yaml.safe_load((action_path / "action.yml").read_text())
            step = next(step for step in action["runs"]["steps"] if step.get("name", "").startswith("Install bazelisk"))
            env = dict(os.environ, HOME=str(home), RUNNER_TEMP=str(root), GITHUB_WORKSPACE=str(runner),
                       GITHUB_ACTION_PATH=str(action_path), GITHUB_ENV=str(root / "github-env"),
                       GITHUB_PATH=str(root / "github-path"), CI_TOOLS_GITHUB_BASE=f"http://127.0.0.1:{server.server_port}")
            env.pop("CI_TOOLS_AR_GHCR", None)
            env.pop("CI_TOOLS_AR_NPM", None)
            for name, value in step["env"].items():
                env[name] = value.replace("${{ inputs.workspace }}", str(tested)).replace("${{ inputs.bazel-diff }}", "false")
            result = subprocess.run(["bash", "-c", step["run"]], cwd=runner, env=env, capture_output=True, text=True)
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            machine = "bazelisk-aarch64" if os.uname().machine in {"aarch64", "arm64"} else "bazelisk"
            self.assertEqual((root / "bazel-bin" / "bazel").read_bytes(), (downloads / machine).read_bytes())
            self.assertEqual((root / "bazel-downloader.cfg").read_text(), "rewrite example.invalid tested.invalid\n")
            go = subprocess.check_output(["bash", str(action_path / "go-version.sh"), str(tested / "go.work")], env=env, text=True)
            self.assertEqual(go, "1.27.0\n")
            (tested / "go.work").write_text("go 1.27\n")
            host = next(step for step in action["runs"]["steps"] if step.get("id") == "host-go")
            host_result = subprocess.run(["bash", "-e", "-c", host["run"]], cwd=runner, env=env, capture_output=True, text=True)
            self.assertNotEqual(host_result.returncode, 0, host_result.stdout + host_result.stderr)
            self.assertIn("names Go 1.27, which has no patch number", host_result.stderr)
            privilege_tools = root / "privilege-tools"
            privilege_tools.mkdir()
            for name in ("sudo", "unshare"):
                executable = privilege_tools / name
                executable.write_text("#!/bin/sh\nexit 0\n")
                executable.chmod(0o755)
            sandbox_env = dict(env, PATH=str(privilege_tools) + os.pathsep + env["PATH"], GOCACHE="", GOMODCACHE="")
            sandbox_step = next(step for step in action["runs"]["steps"] if step.get("name") == "Allow linux-sandbox's user namespaces")
            sandbox_result = subprocess.run(["bash", "-e", "-c", sandbox_step["run"]], cwd=runner, env=sandbox_env, capture_output=True, text=True)
            self.assertEqual(sandbox_result.returncode, 0, sandbox_result.stdout + sandbox_result.stderr)
            home_rc = (home / ".bazelrc").read_text()
            self.assertIn("build --sandbox_block_path=/tested-only\n", home_rc)
            self.assertNotIn("--sandbox_block_path=/runner-only", home_rc)
            platform = tested / "bazel" / "sh" / "platform-identity.sh"
            platform.parent.mkdir(parents=True)
            platform.write_text("#!/bin/sh\nprintf 'LEGION_PLATFORM=" + "1" * 64 + "\\n'\n")
            runner_platform = runner / "bazel" / "sh" / "platform-identity.sh"
            runner_platform.parent.mkdir(parents=True)
            runner_platform.write_text("#!/bin/sh\nexit 1\n")
            platform_step = next(step for step in action["runs"]["steps"] if step.get("name") == "Record the cacheable test platform")
            platform_result = subprocess.run(["bash", "-e", "-c", platform_step["run"]], cwd=runner, env=env, capture_output=True, text=True)
            self.assertEqual(platform_result.returncode, 0, platform_result.stdout + platform_result.stderr)
            self.assertIn("LEGION_PLATFORM=" + "1" * 64, (root / "github-env").read_text())
            (tested / ".bazelversion").write_text("8.8.8")
            refused = subprocess.run(["bash", "-c", step["run"]], cwd=runner, env=env, capture_output=True, text=True)
            self.assertNotEqual(refused.returncode, 0, refused.stdout + refused.stderr)


if __name__ == "__main__":
    unittest.main()
