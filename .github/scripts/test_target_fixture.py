from contextlib import redirect_stderr, redirect_stdout
import importlib.util
import io
import json
import os
from pathlib import Path
import resource
import shutil
import subprocess
import sys
import tempfile
import traceback
import unittest
from unittest.mock import patch


HELPER = Path(__file__).with_name("test-target.py")
HELPER_SPEC = importlib.util.spec_from_file_location("test_target", HELPER)
TEST_TARGET = importlib.util.module_from_spec(HELPER_SPEC)
HELPER_SPEC.loader.exec_module(TEST_TARGET)
LABEL = "//example:proof_test"
XML = '<testsuite tests="2" failures="0" errors="0"><testcase name="first"/><testcase name="second"/></testsuite>'
SKIPPED_UNITTEST_LOG = (
    "test_required (__main__.RequiredProof.test_required) ... skipped 'fixture prerequisite unavailable'\n"
    "\n----------------------------------------------------------------------\nRan 1 test in 0.000s\n\nOK (skipped=1)\n"
)
SKIPPED_UNITTEST_SOURCE = (
    "import unittest\n"
    "class RequiredProof(unittest.TestCase):\n"
    "    @unittest.skip('fixture prerequisite unavailable')\n"
    "    def test_required(self):\n"
    "        raise AssertionError('must not run')\n"
    "unittest.main(verbosity=2)\n"
)
GO_PACKAGE = "example.com/proof/example"
GO_LOG = (
    "\x16=== RUN   TestAlpha\n\x16--- PASS: TestAlpha (0.25s)\n"
    "\x16=== RUN   TestBeta\n\x16--- PASS: TestBeta (0.50s)\n\x16PASS\n"
)
GO_XML = (
    f'<testsuites><testsuite name="{GO_PACKAGE}.TestAlpha" tests="1" failures="0" errors="0">'
    '<testcase classname="example" name="TestAlpha" time="0.25"/></testsuite>'
    f'<testsuite name="{GO_PACKAGE}.TestBeta" tests="1" failures="0" errors="0">'
    '<testcase classname="example" name="TestBeta" time="0.50"/></testsuite></testsuites>'
)


def generated_xml(log):
    encoded = log.rstrip("\n").replace("]]>", "]]>]]<![CDATA[>")
    return (
        '<?xml version="1.0" encoding="UTF-8"?>\n<testsuites>\n'
        '  <testsuite name="required_suite" tests="1" failures="0" errors="0">\n'
        '    <testcase name="required_suite" status="run" duration="0" time="0"></testcase>\n'
        '      <system-out>\n'
        'Generated test.log (if the file is not UTF-8, then this may be unreadable):\n'
        f'<![CDATA[{encoded}]]>\n'
        '      </system-out>\n    </testsuite>\n</testsuites>\n'
    )


class TestTargetFixture(unittest.TestCase):
    """Hold the seed repositories that the tests of a class share.

    A test that writes into a checkout copies it first.
    """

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
        (path / "go.mod").write_text("module example.com/proof\n")
        cls.git(path, "add", "input", "go.mod")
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

    def command_line(self, *args, succeeds=True, memory_limit=None, timeout=None, forbidden_reads=()):
        command = [sys.executable, "-S", "-B", str(HELPER), *map(str, args)]
        if forbidden_reads:
            guard = (
                "import json, os, runpy, sys\n"
                "forbidden = json.loads(sys.argv.pop(1))\n"
                "def audit(event, args):\n"
                "    if event == 'open' and isinstance(args[0], (str, bytes, os.PathLike)):\n"
                "        path = os.path.realpath(os.fsdecode(args[0]))\n"
                "        if any(os.path.commonpath((path, root)) == root for root in forbidden):\n"
                "            os.write(2, b'forbidden diagnostic source opened\\n')\n"
                "            os._exit(97)\n"
                "sys.addaudithook(audit)\n"
                "original_open = os.open\n"
                "def guarded_open(path, flags, mode=0o777, *, dir_fd=None):\n"
                "    checked = os.fsdecode(path)\n"
                "    if dir_fd is not None and not os.path.isabs(checked):\n"
                "        checked = os.path.join(os.readlink('/proc/self/fd/' + str(dir_fd)), checked)\n"
                "    audit('open', (checked,))\n"
                "    return original_open(path, flags, mode, dir_fd=dir_fd)\n"
                "os.open = guarded_open\n"
                "sys.argv.pop(0)\n"
                "runpy.run_path(sys.argv[0], run_name='__main__')\n"
            )
            command = [
                sys.executable, "-S", "-B", "-c", guard,
                json.dumps([str(path.resolve()) for path in forbidden_reads]), str(HELPER), *map(str, args),
            ]
        result = subprocess.run(
            command, text=True, capture_output=True,
            preexec_fn=(lambda: resource.setrlimit(resource.RLIMIT_AS, (memory_limit, memory_limit)))
            if memory_limit is not None else None,
            timeout=timeout,
        )
        return self.exited(result, succeeds)

    def exited(self, result, succeeds):
        if succeeds:
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        else:
            self.assertNotEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertNotIn("forbidden diagnostic source opened", result.stderr)
        return result

    def fake_tool(self, name, script):
        tools = self.root / "tools"
        tools.mkdir(exist_ok=True)
        executable = tools / name
        executable.write_text("#!/bin/sh\n" + script)
        executable.chmod(0o755)
        return str(tools) + os.pathsep + os.environ["PATH"]

    def prepare(self, labels=LABEL, tested_sha=None, request_id="fixture-request", succeeds=True, command=None):
        return (command or self.command)(
            "prepare", "--workflow-checkout", self.workflow,
            "--workflow-sha", self.workflow_sha,
            f"--tested-sha={tested_sha or self.tested_sha}",
            f"--labels={labels}", f"--request-id={request_id}",
            "--output", self.output, succeeds=succeeds,
        )

    def fixture(self, xml=XML, label=LABEL):
        self.prepare(labels=label)
        logs = self.root / "testlogs"
        package, target = label[2:].split(":")
        report = logs / package / target
        report.mkdir(parents=True, exist_ok=True)
        (report / "test.xml").write_text(xml)
        (report / "test.log").write_text("both cases executed\n")
        (self.output / "testlogs-path").write_text(str(logs))
        (self.output / "bazel.log").write_text("Bazel full console output\n")
        (self.output / "bazel-exit-code").write_text("0\n")
        events = [
            {"id": {"buildMetadata": {}}, "buildMetadata": {"metadata": {"COMMIT_SHA": self.tested_sha, "WORKFLOW_COMMIT_SHA": self.workflow_sha}}},
            {"id": {"testResult": {"label": label, "run": 1, "shard": 1, "attempt": 1}}, "testResult": {
                "status": "PASSED", "executionInfo": {"strategy": "local"},
                "testActionOutput": [{"name": name, "uri": (report / name).as_uri()} for name in ("test.xml", "test.log")],
            }},
            {"id": {"testSummary": {"label": label}}, "testSummary": {"overallStatus": "PASSED", "totalRunCount": 1, "runCount": 1, "shardCount": 1}},
            {"id": {"buildFinished": {}}, "finished": {"exitCode": {"code": 0}}, "lastMessage": True},
        ]
        self.save_events(events)
        return events, report

    def save_events(self, events):
        (self.output / "bep.json").write_text("".join(json.dumps(event) + "\n" for event in events))

    def collect(self, succeeds=True, command=None, preserve_retained=False, **limits):
        (self.output / "proof.json").unlink(missing_ok=True)
        if not preserve_retained:
            for name in ("diagnostics", "unverified-reports"):
                shutil.rmtree(self.output / name, ignore_errors=True)
        runner = command or (self.command_line if limits else self.command)
        return runner(
            "collect", "--tested-checkout", self.tested, "--output", self.output,
            succeeds=succeeds, **limits,
        )

    def go_fixture(self):
        events, report = self.fixture(xml=GO_XML)
        request = json.loads((self.output / "request.json").read_text())
        request["evidence"] = "go-cases"
        (self.output / "request.json").write_text(json.dumps(request))
        configuration = {"id": "fixture-config"}
        events[1]["id"]["testResult"]["configuration"] = configuration
        events[1]["testResult"]["testAttemptDurationMillis"] = "1500"
        events[-1:-1] = [
            {"id": {"started": {}}, "started": {"command": "test"}},
            {"id": {"targetConfigured": {"label": LABEL}}, "configured": {"targetKind": "sh_test rule"}},
            {"id": {"targetCompleted": {"label": LABEL, "configuration": configuration}},
             "completed": {"success": True}, "children": [{"testResult": events[1]["id"]["testResult"]}]},
        ]
        (report / "test.log").write_text(GO_LOG)
        graph = [
            {"type": "RULE", "rule": {"name": LABEL, "ruleClass": "sh_test", "attribute": [
                {"name": "data", "stringListValue": ["//example:native"]},
            ]}},
            {"type": "RULE", "rule": {"name": "//example:native", "ruleClass": "go_test_binary", "attribute": [
                {"name": "tags", "stringListValue": ["ci-inner"]},
            ]}},
        ]
        (self.output / "go-producers-query.jsonl").write_text("".join(json.dumps(row) + "\n" for row in graph))
        self.save_provider("//example:native", GO_PACKAGE)
        (self.output / "go-producers.json").write_text(json.dumps({LABEL: {"kind": "sh_test", "native": "//example:native", "importpath": GO_PACKAGE}}))
        converter = os.environ.get("TEST_TARGET_TEST2JSON")
        if converter:
            converter = Path(converter)
            if not converter.is_absolute():
                workspace = Path(os.environ["TEST_SRCDIR"]) / os.environ.get("TEST_WORKSPACE", "_main") if "TEST_SRCDIR" in os.environ else HELPER.resolve().parents[2]
                converter = workspace / converter
            path = self.fake_tool(
                "go", '[ "$1 $2" = "tool test2json" ] || exit 2\nshift 2\nexec "$TEST_TARGET_TEST2JSON" "$@"\n'
            )
            self.enterContext(patch.dict(os.environ, PATH=path, TEST_TARGET_TEST2JSON=str(converter)))
        self.save_events(events)
        return events, report, graph

    def save_provider(self, native, importpath):
        (self.output / "go-producers-cquery.jsonl").write_text(json.dumps({
            "label": native, "archives": [{
                "label": native, "name": native.split(":")[1], "importpath": importpath,
            }],
        }) + "\n")

    def request_fixture(self, mode, labels=(LABEL,), coordinates=((1, 1, 1),)):
        if mode == "go-cases":
            original, report, graph = self.go_fixture()
        else:
            original, report = self.fixture()
        request = json.loads((self.output / "request.json").read_text())
        request["labels"] = list(labels)
        (self.output / "request.json").write_text(json.dumps(request))
        contents = {name: (report / name).read_bytes() for name in ("test.xml", "test.log")}
        template = original[1]["testResult"]
        runs = max(run for run, _, _ in coordinates)
        shards = max(shard for _, shard, _ in coordinates)
        configuration = {"id": "fixture-config"}
        events = [original[0], {"id": {"started": {}}, "started": {"command": "test"}}]
        files = {}
        for label in labels:
            package, target = label[2:].split(":")
            root = self.root / "testlogs" / package / target
            identities = []
            files[label] = []
            for run, shard, attempt in coordinates:
                directory = root
                if (run, shard) != (1, 1):
                    if runs > 1 and shards > 1:
                        directory /= f"shard_{shard}_of_{shards}_run_{run}_of_{runs}"
                    elif runs > 1:
                        directory /= f"run_{run}_of_{runs}"
                    else:
                        directory /= f"shard_{shard}_of_{shards}"
                if attempt > 1:
                    directory /= "test_attempts"
                directory.mkdir(parents=True, exist_ok=True)
                outputs = []
                for name, content in contents.items():
                    path = directory / (f"attempt_{attempt}{Path(name).suffix}" if attempt > 1 else name)
                    path.write_bytes(content)
                    files[label].append(path)
                    outputs.append({"name": name, "uri": path.as_uri()})
                identity = {
                    "label": label, "run": run, "shard": shard, "attempt": attempt,
                    "configuration": configuration,
                }
                result = json.loads(json.dumps(template))
                result["testActionOutput"] = outputs
                events.append({"id": {"testResult": identity}, "testResult": result})
                identities.append(identity)
            events.extend([
                {"id": {"testSummary": {"label": label}}, "testSummary": {
                    "overallStatus": "PASSED", "totalRunCount": len(coordinates),
                    "runCount": runs, "shardCount": shards,
                }},
                {"id": {"targetConfigured": {"label": label}}, "configured": {"targetKind": "sh_test rule"}},
                {"id": {"targetCompleted": {"label": label, "configuration": configuration}},
                 "completed": {"success": True}, "children": [{"testResult": identity} for identity in identities]},
            ])
        events.append(original[-1])
        if mode == "go-cases":
            for label in labels:
                if label != LABEL:
                    rule = json.loads(json.dumps(graph[0]))
                    rule["rule"]["name"] = label
                    graph.append(rule)
            (self.output / "go-producers-query.jsonl").write_text("".join(json.dumps(row) + "\n" for row in graph))
            (self.output / "go-producers.json").write_text(json.dumps({
                label: {"kind": "sh_test", "native": "//example:native", "importpath": GO_PACKAGE}
                for label in labels
            }))
        self.save_events(events)
        return events, files

    def assert_refusal(self, files, termination="exited", exit_code=0):
        proof = json.loads((self.output / "proof.json").read_text())
        self.assertTrue(proof["errors"])
        self.assertEqual(proof["cases"], {})
        self.assertEqual(proof["termination"], termination)
        self.assertEqual(proof["exit_code"], exit_code)
        for records in proof["report_evidence"].values():
            for record in records:
                self.assertIsNone(record["cases"])
                self.assertEqual(record["nested_case_completeness"], "unknown")
                self.assertIn(record["provenance"], {"test_xml", "bazel_generated_wrapper"})
                for claim in ("native", "events", "configuration"):
                    self.assertNotIn(claim, record)
        expected = {
            path.relative_to(self.root / "testlogs").as_posix(): (label, path.read_bytes())
            for label, paths in files.items() for path in paths
        }
        self.assertCountEqual([item["source"] for item in proof["unverified_reports"]], expected)
        for item in proof["unverified_reports"]:
            label, content = expected[item["source"]]
            self.assertEqual(item["label"], label)
            self.assertEqual(item["evidence"], "UNVERIFIED")
            self.assertEqual((self.output / item["report"]).read_bytes(), content)
        return proof

