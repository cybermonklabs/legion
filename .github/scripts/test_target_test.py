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


class TestTargetProof(unittest.TestCase):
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
        # The methods share the seed repositories, so a method that writes into a checkout copies
        # it first, as test_dirty_tested_source_is_refused does.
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

    def command_line(self, *args, succeeds=True, memory_limit=None, timeout=None):
        result = subprocess.run(
            [sys.executable, "-S", "-B", str(HELPER), *map(str, args)], text=True, capture_output=True,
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

    def collect(self, succeeds=True, command=None, **limits):
        (self.output / "proof.json").unlink(missing_ok=True)
        return (command or self.command)(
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

        for number, (name, heads, comparison, given) in enumerate((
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
        )):
            with self.subTest(name):
                answer, decision = self.root / "github-output", self.output / "cache.json"
                answer.write_text("")
                decision.unlink(missing_ok=True)
                heads, comparison = (item if isinstance(item, str) else json.dumps(item) for item in (heads, comparison))
                with patch.dict(
                    os.environ, PATH=path, HEADS=heads, COMPARISON=comparison,
                    TESTED=self.tested_sha, GITHUB_REPOSITORY="owner/repo", GITHUB_OUTPUT=str(answer),
                ):
                    (self.command if number else self.command_line)("cache", "--output", self.output, succeeds=given is not None)
                if given is None:
                    self.assertEqual(answer.read_text(), "")
                    self.assertFalse(decision.exists())
                else:
                    self.assertEqual(answer.read_text(), f"use={str(given).lower()}\n")
                    self.assertEqual(json.loads(decision.read_text()), {"tested_sha": self.tested_sha, "shared_cache": given})

    def test_the_run_asks_bazel_to_reuse_no_test_result(self):
        self.prepare()
        path = self.fake_tool(
            "bazel",
            'case "$1" in\n'
            '  query) echo "sh_test rule $ASKED" ;;\n'
            '  info) echo "$RECORD.testlogs" ;;\n'
            '  test) printf "%s\\n" "$@" > "$RECORD" ;;\n'
            "  *) exit 1 ;;\n"
            "esac\n",
        )
        record = self.root / "bazel-test-arguments"
        with patch.dict(os.environ, PATH=path, ASKED=LABEL, RECORD=str(record)):
            self.command_line("run", "--tested-checkout", self.tested, "--output", self.output)
        arguments = record.read_text().splitlines()
        self.assertIn("--nocache_test_results", arguments)
        self.assertEqual(arguments[-1], LABEL)

    def test_evidence_mode_is_retained_and_invalid_mode_keeps_raw_inputs(self):
        self.prepare()
        self.assertEqual(json.loads((self.output / "request.json").read_text()).get("evidence"), "target-exit")
        for mode, succeeds in (("go-cases", True), ("--bad-mode", False)):
            result = self.command_line(
                "prepare", "--workflow-checkout", self.workflow, "--workflow-sha", self.workflow_sha,
                f"--tested-sha={self.tested_sha}", f"--labels={LABEL}", f"--evidence={mode}",
                "--output", self.output, succeeds=succeeds,
            )
            inputs = json.loads((self.output / "inputs.json").read_text())
            self.assertEqual(inputs["evidence"], mode, result.stderr)
            if succeeds:
                self.assertEqual(json.loads((self.output / "request.json").read_text())["evidence"], mode)

    def test_go_cases_bind_passing_events_to_native_xml_and_result(self):
        events, report, _ = self.go_fixture()
        for kind, native in (("sh_test", "//example:native"), ("service_test", "//example:native"),
                             ("timed_service_test", "//example:native"), ("go_test", LABEL)):
            with self.subTest(kind=kind):
                graph = [{"type": "RULE", "rule": {"name": LABEL, "ruleClass": kind, "attribute": [
                    {"name": "data", "stringListValue": ["//example:native"]},
                ]}}]
                if kind != "go_test":
                    graph.append({"type": "RULE", "rule": {
                        "name": "//example:native", "ruleClass": "go_test_binary", "attribute": [
                            {"name": "tags", "stringListValue": ["ci-inner"]},
                        ],
                    }})
                (self.output / "go-producers-query.jsonl").write_text("".join(json.dumps(row) + "\n" for row in graph))
                self.save_provider(native, GO_PACKAGE)
                (self.output / "go-producers.json").write_text(json.dumps({LABEL: {"kind": kind, "native": native, "importpath": GO_PACKAGE}}))
                events[-3]["configured"]["targetKind"] = kind + " rule"
                self.save_events(events)
                self.collect()
                proof = json.loads((self.output / "proof.json").read_text())
                self.assertEqual(proof.get("evidence"), "go-cases")
                self.assertEqual(proof["cases"], {LABEL: 2})
                record = proof["report_evidence"][LABEL][0]
                self.assertEqual(record["provenance"], "go_test2json_and_xml")
                self.assertEqual(record["nested_case_completeness"], "verified")
                self.assertEqual(record["native"], native)
                converted = self.output / record["events"]
                self.assertEqual({row["Test"] for row in map(json.loads, converted.read_text().splitlines())
                                  if row["Action"] == "pass" and row.get("Test")}, {"TestAlpha", "TestBeta"})
        log = GO_LOG.replace(
            "\x16=== RUN   TestAlpha\n\x16--- PASS: TestAlpha (0.25s)\n",
            "\x16=== RUN   TestAlpha\n\x16=== RUN   TestAlpha/child\n"
            "\x16--- PASS: TestAlpha (0.25s)\n\x16    --- PASS: TestAlpha/child (0.10s)\n",
        )
        xml = GO_XML.replace('tests="1"', 'tests="2"', 1).replace(
            '<testcase classname="example" name="TestAlpha" time="0.25"/>',
            '<testcase classname="example" name="TestAlpha" time="0.25"/>'
            '<testcase classname="example" name="TestAlpha/child" time="0.10"/>',
        )
        (report / "test.log").write_text(log)
        (report / "test.xml").write_text(xml)
        self.collect()
        proof = json.loads((self.output / "proof.json").read_text())
        self.assertEqual(proof["errors"], [])
        self.assertEqual(proof["cases"], {LABEL: 3})
        record = proof["report_evidence"][LABEL][0]
        self.assertEqual(record["provenance"], "go_test2json_and_xml")
        self.assertEqual(record["nested_case_completeness"], "verified")
        converted = self.output / record["events"]
        self.assertEqual({row["Test"] for row in map(json.loads, converted.read_text().splitlines())
                          if row["Action"] == "pass" and row.get("Test")},
                         {"TestAlpha", "TestAlpha/child", "TestBeta"})

    def test_go_cases_printed_cached_text_does_not_imply_bep_reuse(self):
        _, report, _ = self.go_fixture()
        log = GO_LOG.replace(
            "\x16=== RUN   TestAlpha\n",
            "\x16=== RUN   TestAlpha\n    cache response (cached)\n",
        )
        (report / "test.log").write_text(log)
        self.collect()
        proof = json.loads((self.output / "proof.json").read_text())
        self.assertEqual(proof["errors"], [])
        self.assertEqual(proof["cases"], {LABEL: 2})
        evidence = proof["report_evidence"][LABEL][0]
        self.assertEqual(evidence["provenance"], "go_test2json_and_xml")
        self.assertEqual(evidence["nested_case_completeness"], "verified")
        retained = self.output / "test-reports" / "example" / "proof_test" / "run-1-shard-1-attempt-1"
        self.assertEqual((retained / "test.log").read_text(), log)

    def test_interrupted_client_never_certifies_completed_reports(self):
        for mode in ("target-exit", "go-cases"):
            events, files = self.request_fixture(mode)
            exit_path = self.output / "bazel-exit-code"
            for name, exit_value, terminal in (
                ("missing-exit-and-finish", None, False),
                ("missing-exit", None, True),
                ("signal-with-terminal-events", "-15", True),
            ):
                with self.subTest(evidence=mode, name=name):
                    if exit_value is None:
                        exit_path.unlink(missing_ok=True)
                    else:
                        exit_path.write_text(exit_value + "\n")
                    self.save_events(events if terminal else events[:-1])
                    self.collect(succeeds=False)
                    proof = self.assert_refusal(
                        files, termination="interrupted",
                        exit_code=int(exit_value) if exit_value is not None else None,
                    )
                    self.assertEqual(proof["report_evidence"], {})

    def test_incomplete_bep_never_certifies_completed_reports(self):
        for mode in ("target-exit", "go-cases"):
            events, files = self.request_fixture(mode)
            no_last = json.loads(json.dumps(events))
            no_last[-1].pop("lastMessage")
            no_exit = json.loads(json.dumps(events))
            no_exit[-1]["finished"].pop("exitCode")
            wrong_finish_id = json.loads(json.dumps(events))
            wrong_finish_id[-1]["id"] = {"progress": {"opaqueCount": 1}}
            unmatched_finish_id = json.loads(json.dumps(events[-1]))
            unmatched_finish_id.pop("finished")
            unmatched_finish_id.pop("lastMessage")
            duplicate_finish = json.loads(json.dumps(events[-1]))
            duplicate_finish.pop("lastMessage")
            failed_finish = json.loads(json.dumps(duplicate_finish))
            failed_finish["finished"]["exitCode"]["code"] = 3
            decoder_depth = b'{"message":' + b"[" * 100_000 + b"0" + b"]" * 100_000 + b"}\n"
            variants = (
                ("missing-last-message", no_last, b""),
                ("missing-finish", events[:-1], b""),
                ("finish-without-exit", no_exit, b""),
                ("truncated-json-after-finish", events, b'{"unfinished":'),
                ("finish-under-progress-id", wrong_finish_id, b""),
                ("unmatched-finish-id", [*events[:-1], unmatched_finish_id, events[-1]], b""),
                ("duplicate-finish", [*events[:-1], duplicate_finish, events[-1]], b""),
                ("failed-then-successful-finish", [*events[:-1], failed_finish, events[-1]], b""),
                ("decoder-depth-before-finish", events[:-1], decoder_depth),
                ("decoder-depth-after-finish", events, decoder_depth),
            )
            for name, prefix, suffix in variants:
                with self.subTest(evidence=mode, name=name):
                    self.save_events(prefix)
                    if suffix:
                        with (self.output / "bep.json").open("ab") as stream:
                            stream.write(suffix)
                    self.collect(succeeds=False)
                    self.assert_refusal(files)

    def test_orderly_failed_client_retains_attempt_status_without_case_certification(self):
        for mode in ("target-exit", "go-cases"):
            events, files = self.request_fixture(mode)
            for status in ("PASSED", "FAILED"):
                with self.subTest(evidence=mode, attempt_status=status):
                    next(event["testResult"] for event in events if "testResult" in event)["status"] = status
                    next(event["testSummary"] for event in events if "testSummary" in event)["overallStatus"] = status
                    events[-1]["finished"]["exitCode"]["code"] = 3
                    self.save_events(events)
                    (self.output / "bazel-exit-code").write_text("3\n")
                    self.collect(succeeds=False)
                    proof = self.assert_refusal(files, exit_code=3)
                    if status == "FAILED":
                        self.assertTrue(any("attempt status is FAILED" in error for error in proof["errors"]))
                    self.assertFalse(any("interrupted" in error for error in proof["errors"]))

    def test_truncated_utf8_bep_retains_unverified_reports_and_writes_proof(self):
        for mode in ("target-exit", "go-cases"):
            events, files = self.request_fixture(mode)
            for complete_prefix in (False, True):
                with self.subTest(evidence=mode, complete_prefix=complete_prefix):
                    self.save_events(events if complete_prefix else events[:-1])
                    with (self.output / "bep.json").open("ab") as stream:
                        stream.write(b'{"message":"cut \xe2\x82')
                    self.collect(succeeds=False)
                    proof = self.assert_refusal(files)
                    self.assertTrue(any("incomplete or malformed BEP" in error for error in proof["errors"]))

    def test_go_cases_bind_canonical_main_labels_and_declared_importpath(self):
        events, report, graph = self.go_fixture()
        imported = "example.com/declared/actual"
        for prefix in ("@", "@@"):
            with self.subTest(prefix=prefix):
                graph[0]["rule"]["name"] = prefix + LABEL
                graph[0]["rule"]["attribute"][0]["stringListValue"] = [prefix + "//example:native"]
                graph[1]["rule"]["name"] = prefix + "//example:native"
                graph[1]["rule"]["attribute"] = [
                    {"name": "tags", "stringListValue": ["ci-inner"]},
                    {"name": "importpath", "stringValue": imported},
                ]
                (self.output / "go-producers-query.jsonl").write_text("".join(json.dumps(row) + "\n" for row in graph))
                self.save_provider(prefix + "//example:native", imported)
                (self.output / "go-producers.json").write_text(json.dumps({
                    LABEL: {"kind": "sh_test", "native": "//example:native", "importpath": imported},
                }))
                (report / "test.xml").write_text(GO_XML.replace(GO_PACKAGE, imported).replace('classname="example"', 'classname="actual"'))
                self.collect()
                proof = json.loads((self.output / "proof.json").read_text())
                self.assertEqual(proof["cases"], {LABEL: 2})
                self.assertEqual(proof["report_evidence"][LABEL][0]["native"], "//example:native")

    def test_go_cases_bind_effective_inferred_and_inherited_provider_importpaths(self):
        _, report, graph = self.go_fixture()
        for imported in ("example/native", "example.com/inherited/pkg"):
            with self.subTest(importpath=imported):
                graph[1]["rule"]["attribute"] = [
                    {"name": "tags", "stringListValue": ["ci-inner"]},
                    {"name": "importpath", "stringValue": ""},
                    {"name": "embed", "stringListValue": ["//library:embedded"]},
                ]
                (self.output / "go-producers-query.jsonl").write_text("".join(json.dumps(row) + "\n" for row in graph))
                self.save_provider("//example:native", imported)
                (self.output / "go-producers.json").write_text(json.dumps({
                    LABEL: {"kind": "sh_test", "native": "//example:native", "importpath": imported},
                }))
                (report / "test.xml").write_text(GO_XML.replace(GO_PACKAGE, imported).replace('classname="example"', f'classname="{imported.rsplit("/", 1)[-1]}"'))
                self.collect()
                proof = json.loads((self.output / "proof.json").read_text())
                self.assertEqual(proof["cases"], {LABEL: 2})

    def test_go_cases_refuse_missing_ambiguous_or_wrong_provider_identity(self):
        _, report, _ = self.go_fixture()
        provider = self.output / "go-producers-cquery.jsonl"
        valid = json.loads(provider.read_text())
        for name in ("missing", "ambiguous", "wrong-label", "wrong-name", "empty-importpath"):
            with self.subTest(name=name):
                row = json.loads(json.dumps(valid))
                if name == "missing":
                    provider.unlink(missing_ok=True)
                else:
                    if name == "ambiguous":
                        row["archives"].append(dict(row["archives"][0]))
                    elif name == "wrong-label":
                        row["archives"][0]["label"] = "//other:native"
                    elif name == "wrong-name":
                        row["archives"][0]["name"] = "native_test"
                    else:
                        row["archives"][0]["importpath"] = ""
                    provider.write_text(json.dumps(row) + "\n")
                result = self.collect(succeeds=False)
                self.assertIn("Go producer", result.stderr)
                self.assert_refusal({LABEL: [report / "test.xml", report / "test.log"]})

    def test_go_cases_refuse_skipped_unfinished_missing_and_mismatched_reports(self):
        _, report, _ = self.go_fixture()
        variants = (
            ("skip", GO_LOG.replace("--- PASS: TestBeta", "--- SKIP: TestBeta"), GO_XML, "non-passing Go case"),
            ("unfinished", GO_LOG.replace("\x16--- PASS: TestBeta (0.50s)\n", ""), GO_XML, "unfinished Go cases"),
            ("missing", "ordinary shell output\n", GO_XML, "no completed Go cases"),
            ("mismatch", GO_LOG, GO_XML.replace('name="TestBeta"', 'name="TestOther"').replace(".TestBeta", ".TestOther"), "XML cases do not match"),
            ("duplicate", GO_LOG, GO_XML.replace('name="TestBeta"', 'name="TestAlpha"'), "repeats Go case identities"),
            ("package", GO_LOG, GO_XML.replace(GO_PACKAGE, "example.com/other"), "package does not match"),
            ("bare-package", GO_LOG, GO_XML.replace(".TestAlpha", "").replace(".TestBeta", ""), "package does not match"),
            ("suite-top", GO_LOG, GO_XML.replace(".TestBeta", ".TestOther"), "another top-level test"),
            ("classname", GO_LOG, GO_XML.replace('classname="example"', 'classname="wrong"'), "classname"),
            ("package-terminal", GO_LOG.removesuffix("\x16PASS\n") + "\x16=== NAME  \n", GO_XML, "no completed Go cases"),
            ("failure", GO_LOG.replace("--- PASS: TestBeta", "--- FAIL: TestBeta"), GO_XML, "non-passing Go case"),
            ("skipped-xml", GO_LOG, GO_XML.replace('name="TestBeta" time="0.50"/>', 'name="TestBeta" time="0.50"><skipped/></testcase>'), "skipped"),
            ("wrapper", GO_LOG, generated_xml(GO_LOG.replace("\x16", "?")), "Bazel-generated wrapper"),
        )
        for name, log, xml, error in variants:
            with self.subTest(name=name):
                (report / "test.log").write_text(log)
                (report / "test.xml").write_text(xml)
                result = self.collect(succeeds=False)
                self.assertIn(error, result.stderr)
                self.assert_refusal({LABEL: [report / "test.xml", report / "test.log"]})
        labels = (LABEL, "//example:second_test")
        _, files = self.request_fixture("go-cases", labels=labels)
        report = next(path for path in files[labels[1]] if path.suffix == ".xml")
        alpha = (
            f'<testsuite name="{GO_PACKAGE}.TestAlpha" tests="1" failures="0" errors="0">'
            '<testcase classname="example" name="TestAlpha" time="0.25"/></testsuite>'
        )
        beta = '<testcase classname="example" name="TestBeta" time="0.50"/>'
        wrapped = f'<reports><testsuite name="{GO_PACKAGE}.TestBeta" tests="1">{beta}</testsuite></reports>'
        for name, uncovered in (
            ("orphan-classname", beta.replace('classname="example"', 'classname="wrong"')),
            ("orphan", beta),
            ("wrapped-suite", wrapped),
        ):
            with self.subTest(name=name):
                report.write_text(f"<testsuites>{alpha}{uncovered}</testsuites>")
                result = self.collect(succeeds=False)
                self.assertIn("outside the bound producer suites", result.stderr)
                proof = self.assert_refusal(files)
                self.assertEqual(proof["labels"], list(labels))
                for label in labels:
                    self.assertEqual(len(proof["report_evidence"][label]), 1)
                self.assertTrue((self.output / "test-reports/example/proof_test/run-1-shard-1-attempt-1/go-events.jsonl").is_file())

    def test_a_reused_result_certifies_no_case_in_either_mode(self):
        for mode in ("target-exit", "go-cases"):
            events, files = self.request_fixture(mode)
            next(event["testSummary"] for event in events if "testSummary" in event)["totalNumCached"] = 0
            self.save_events(events)
            self.collect()
            for payload, path, value in (
                ("testResult", ("cachedLocally",), True),
                ("testResult", ("executionInfo", "cachedRemotely"), True),
                ("testSummary", ("totalNumCached",), 1),
            ):
                with self.subTest(mode=mode, path=path):
                    changed = json.loads(json.dumps(events))
                    field = next(event[payload] for event in changed if payload in event)
                    for key in path[:-1]:
                        field = field[key]
                    field[path[-1]] = value
                    self.save_events(changed)
                    self.assertIn("was reused, not executed", self.collect(succeeds=False).stderr)
                    self.assert_refusal(files)

    def test_go_cases_refuse_unbound_and_changed_outputs(self):
        events, report, graph = self.go_fixture()
        variants = []
        changed = json.loads(json.dumps(events))
        changed[-2]["id"]["targetCompleted"]["configuration"] = {"id": "wrong-config"}
        variants.append(("configuration", changed, "configured/completed"))
        changed = json.loads(json.dumps(events))
        changed[-4].pop("started")
        variants.append(("started", changed, "configured/completed"))
        for name, changed, error in variants:
            with self.subTest(name=name):
                self.save_events(changed)
                result = self.collect(succeeds=False)
                self.assertIn(error, result.stderr)
                self.assert_refusal({LABEL: [report / "test.xml", report / "test.log"]})
        self.save_events(events)
        graph[0]["rule"]["attribute"] = []
        (self.output / "go-producers-query.jsonl").write_text("".join(json.dumps(row) + "\n" for row in graph))
        result = self.collect(succeeds=False)
        self.assertIn("Go producer", result.stderr)
        self.assert_refusal({LABEL: [report / "test.xml", report / "test.log"]})

    def test_go_cases_reject_actual_skipped_unittest_wrapper(self):
        _, report, _ = self.go_fixture()
        (report / "test.log").write_text(SKIPPED_UNITTEST_LOG)
        (report / "test.xml").write_text(generated_xml(SKIPPED_UNITTEST_LOG))
        result = self.collect(succeeds=False)
        self.assertIn("Bazel-generated wrapper", result.stderr)
        self.assert_refusal({LABEL: [report / "test.xml", report / "test.log"]})

    def test_declared_results_missing_from_the_stream_certify_no_cases(self):
        for mode in ("target-exit", "go-cases"):
            events, files = self.request_fixture(mode)
            for name, declaration in (
                ("attempt", {"totalRunCount": 2}),
                ("run", {"totalRunCount": 1, "runCount": 2}),
                ("shard", {"totalRunCount": 1, "runCount": 1, "shardCount": 2}),
            ):
                with self.subTest(evidence=mode, missing=name):
                    changed = json.loads(json.dumps(events))
                    next(event["testSummary"] for event in changed if "testSummary" in event).update(declaration)
                    self.save_events(changed)
                    self.collect(succeeds=False)
                    proof = self.assert_refusal(files)
                    self.assertEqual(len(proof["report_evidence"][LABEL]), 1)
                    expected = "missing test attempts" if name == "attempt" else "missing run or shard"
                    self.assertTrue(any(expected in error for error in proof["errors"]))

    def test_an_unreadable_report_encoding_keeps_its_refusal_and_diagnostics(self):
        labels = (LABEL, "//example:second_test")
        for mode in ("target-exit", "go-cases"):
            _, files = self.request_fixture(mode, labels=labels)
            xml = GO_XML if mode == "go-cases" else XML
            for unsupported in labels:
                with self.subTest(evidence=mode, unsupported=unsupported):
                    for label in labels:
                        report = next(path for path in files[label] if path.suffix == ".xml")
                        declaration = '<?xml version="1.0" encoding="unsupported-example"?>' if label == unsupported else ""
                        report.write_text(declaration + xml)
                    self.collect(succeeds=False)
                    proof = self.assert_refusal(files)
                    valid = next(label for label in labels if label != unsupported)
                    self.assertEqual(len(proof["report_evidence"][valid]), 1)
                    self.assertTrue(any("unsupported-example" in error for error in proof["errors"]))
                    request = json.loads((self.output / "request.json").read_text())
                    request["labels"].reverse()
                    (self.output / "request.json").write_text(json.dumps(request))
                    self.collect(succeeds=False)
                    proof = self.assert_refusal(files)
                    self.assertTrue(any("unsupported-example" in error for error in proof["errors"]))
                    valid = next(label for label in labels if label != unsupported)
                    self.assertEqual(len(proof["report_evidence"][valid]), 1)

    def test_complete_multi_label_run_and_shard_requests_publish_all_cases(self):
        labels = (LABEL, "//example:second_test")
        coordinates = ((1, 1, 1), (1, 2, 1), (2, 1, 1), (2, 2, 2), (2, 2, 1))
        for mode in ("target-exit", "go-cases"):
            with self.subTest(evidence=mode):
                self.request_fixture(mode, labels=labels, coordinates=coordinates)
                self.collect()
                proof = json.loads((self.output / "proof.json").read_text())
                self.assertEqual(proof["errors"], [])
                self.assertEqual(proof["unverified_reports"], [])
                self.assertEqual(proof["cases"], {label: 10 for label in labels})
                for label in labels:
                    records = proof["report_evidence"][label]
                    self.assertEqual(len(records), 5)
                    self.assertEqual({(row["run"], row["shard"], row["attempt"]) for row in records}, set(coordinates))
                    for record in records:
                        self.assertEqual(record["cases"], 2)
                        self.assertEqual(record["nested_case_completeness"], "verified" if mode == "go-cases" else "reported")
                        self.assertEqual(record["provenance"], "go_test2json_and_xml" if mode == "go-cases" else "test_xml")
                        destination = self.output / "test-reports" / "example" / label.split(":")[1] / (
                            f"run-{record['run']}-shard-{record['shard']}-attempt-{record['attempt']}"
                        )
                        self.assertEqual((destination / "test.xml").read_bytes(), (GO_XML if mode == "go-cases" else XML).encode())
                        self.assertEqual((destination / "test.log").read_bytes(),
                                         GO_LOG.encode() if mode == "go-cases" else b"both cases executed\n")
                        if mode == "go-cases":
                            self.assertEqual(record["native"], "//example:native")
                            self.assertEqual(record["configuration"], "fixture-config")
                            converted = [json.loads(line) for line in (self.output / record["events"]).read_text().splitlines()]
                            self.assertEqual({row["Test"] for row in converted if row["Action"] == "pass" and row.get("Test")},
                                             {"TestAlpha", "TestBeta"})

    def test_invalid_and_duplicate_attempt_coordinates_withdraw_all_cases(self):
        for mode in ("target-exit", "go-cases"):
            events, files = self.request_fixture(mode, coordinates=((1, 1, 1), (1, 1, 2)))
            for name, value in (
                ("run", 0), ("shard", -1), ("attempt", "2"), ("attempt", True), ("duplicate", 1),
                ("run", 2147483648), ("shard", 1.5), ("attempt", 10 ** 400),
            ):
                with self.subTest(evidence=mode, coordinate=name, value=value):
                    changed = json.loads(json.dumps(events))
                    second = [event for event in changed if "testResult" in event][1]
                    second["id"]["testResult"]["attempt" if name == "duplicate" else name] = value
                    self.save_events(changed)
                    self.collect(succeeds=False)
                    proof = self.assert_refusal(files)
                    self.assertTrue(any("invalid or duplicate run/shard/attempt" in error for error in proof["errors"]))

    def test_missing_first_and_gapped_attempt_histories_withdraw_all_cases(self):
        for mode in ("target-exit", "go-cases"):
            events, files = self.request_fixture(mode, coordinates=((1, 1, 1), (1, 1, 2), (1, 2, 1)))
            for name, shard, attempt, replacement in (
                ("missing-first-in-one-shard", 2, 1, 2),
                ("gap-in-one-shard", 1, 2, 2147483647),
            ):
                with self.subTest(evidence=mode, history=name):
                    changed = json.loads(json.dumps(events))
                    for event in changed:
                        identities = [event["id"]["testResult"]] if "testResult" in event else []
                        identities.extend(child["testResult"] for child in event.get("children", []) if "testResult" in child)
                        for identity in identities:
                            if (identity["shard"], identity["attempt"]) == (shard, attempt):
                                identity["attempt"] = replacement
                    self.save_events(changed)
                    self.collect(succeeds=False)
                    proof = self.assert_refusal(files)
                    self.assertEqual(len(proof["report_evidence"][LABEL]), 3)
                    self.assertTrue(any("noncontiguous test attempts" in error for error in proof["errors"]))

    def test_summary_configuration_conflicts_withdraw_all_cases(self):
        for mode in ("target-exit", "go-cases"):
            with self.subTest(evidence=mode):
                events, files = self.request_fixture(mode)
                summary_id = next(event["id"]["testSummary"] for event in events if "testSummary" in event)
                summary_id["configuration"] = {"id": "wrong-config"}
                self.save_events(events)
                self.collect(succeeds=False)
                proof = self.assert_refusal(files)
                self.assertEqual(len(proof["report_evidence"][LABEL]), 1)
                self.assertTrue(any("summary configuration" in error for error in proof["errors"]))

    def test_out_of_range_run_and_shard_coordinates_withdraw_all_cases(self):
        for mode in ("target-exit", "go-cases"):
            events, files = self.request_fixture(mode, coordinates=((1, 1, 1), (1, 1, 2)))
            for coordinate in ("run", "shard"):
                with self.subTest(evidence=mode, coordinate=coordinate):
                    changed = json.loads(json.dumps(events))
                    for event in changed:
                        if "testResult" in event:
                            event["id"]["testResult"][coordinate] = 2
                        for child in event.get("children", []):
                            if "testResult" in child:
                                child["testResult"][coordinate] = 2
                    self.save_events(changed)
                    self.collect(succeeds=False)
                    proof = self.assert_refusal(files)
                    self.assertEqual(len(proof["report_evidence"][LABEL]), 2)
                    self.assertTrue(any("missing run or shard" in error for error in proof["errors"]))

    def test_large_declared_coverage_refuses_with_bounded_collector_resources(self):
        events, files = self.request_fixture("target-exit")
        for declaration in (
            {"runCount": 2147483647},
            {"shardCount": 2147483647},
            {"runCount": 2147483647, "shardCount": 2147483647},
        ):
            with self.subTest(declaration=declaration):
                changed = json.loads(json.dumps(events))
                next(event["testSummary"] for event in changed if "testSummary" in event).update(declaration)
                self.save_events(changed)
                self.collect(succeeds=False, command=self.command_line, memory_limit=256 * 1024 * 1024, timeout=10)
                proof = self.assert_refusal(files)
                self.assertEqual(len(proof["report_evidence"][LABEL]), 1)
                self.assertTrue(any("missing run or shard" in error for error in proof["errors"]))

    def test_announced_result_absent_from_stream_withdraws_all_cases(self):
        for mode in ("target-exit", "go-cases"):
            with self.subTest(evidence=mode):
                events, files = self.request_fixture(mode)
                completed = next(event for event in events if "targetCompleted" in event["id"])
                missing = dict(completed["children"][0]["testResult"], attempt=2)
                completed["children"].append({"testResult": missing})
                self.save_events(events)
                self.collect(succeeds=False)
                proof = self.assert_refusal(files)
                self.assertTrue(any("missing announced" in error for error in proof["errors"]))

    def test_one_missing_or_nonpassing_label_withdraws_the_whole_request_in_either_order(self):
        labels = (LABEL, "//example:second_test")
        for mode in ("target-exit", "go-cases"):
            events, files = self.request_fixture(mode, labels=labels)
            for bad_label in labels:
                for defect in ("missing", "nonpassing", "missing-log", "skipped-xml"):
                    with self.subTest(evidence=mode, bad_label=bad_label, defect=defect):
                        for label in labels:
                            for path in files[label]:
                                path.write_bytes(
                                    (GO_XML if mode == "go-cases" else XML).encode() if path.suffix == ".xml"
                                    else GO_LOG.encode() if mode == "go-cases" else b"both cases executed\n"
                                )
                        changed = json.loads(json.dumps(events))
                        if defect == "missing":
                            changed = [
                                event for event in changed
                                if not (event["id"].get("testResult", {}).get("label") == bad_label
                                        or event["id"].get("testSummary", {}).get("label") == bad_label)
                            ]
                        elif defect == "nonpassing":
                            for event in changed:
                                if event["id"].get("testResult", {}).get("label") == bad_label:
                                    event["testResult"]["status"] = "FAILED"
                                if event["id"].get("testSummary", {}).get("label") == bad_label:
                                    event["testSummary"]["overallStatus"] = "FAILED"
                        elif defect == "missing-log":
                            next(path for path in files[bad_label] if path.suffix == ".log").unlink()
                        else:
                            path = next(path for path in files[bad_label] if path.suffix == ".xml")
                            path.write_text('<testsuite tests="1"><testcase name="skip"><skipped/></testcase></testsuite>')
                        available = {label: [path for path in paths if path.is_file()] for label, paths in files.items()}
                        self.save_events(changed)
                        self.collect(succeeds=False)
                        proof = self.assert_refusal(available)
                        valid_label = next(label for label in labels if label != bad_label)
                        self.assertEqual(len(proof["report_evidence"][valid_label]), 1)
                        if defect == "nonpassing":
                            self.assertTrue(any("attempt status is FAILED" in error for error in proof["errors"]))
                        request = json.loads((self.output / "request.json").read_text())
                        request["labels"].reverse()
                        (self.output / "request.json").write_text(json.dumps(request))
                        self.collect(succeeds=False)
                        self.assert_refusal(available)

    def test_later_attempt_output_or_go_binding_failure_withdraws_earlier_certification(self):
        events, files = self.request_fixture("go-cases", coordinates=((1, 1, 1), (1, 1, 2)))
        for defect in ("digest", "length", "binding"):
            with self.subTest(defect=defect):
                changed = json.loads(json.dumps(events))
                second = [event for event in changed if "testResult" in event][1]
                if defect == "binding":
                    second["id"]["testResult"]["configuration"] = {"id": "wrong-config"}
                else:
                    output = next(item for item in second["testResult"]["testActionOutput"] if item["name"] == "test.xml")
                    output[defect] = "0" * 64 if defect == "digest" else 1
                self.save_events(changed)
                self.collect(succeeds=False)
                proof = self.assert_refusal(files)
                self.assertTrue(any(("configured/completed" if defect == "binding" else defect) in error for error in proof["errors"]))
                self.assertTrue((self.output / "test-reports/example/proof_test/run-1-shard-1-attempt-1/go-events.jsonl").is_file())

    def test_utf8_and_utf16_reports_preserve_mode_appropriate_case_evidence(self):
        for mode in ("target-exit", "go-cases"):
            _, files = self.request_fixture(mode)
            xml = GO_XML if mode == "go-cases" else XML
            for encoding in ("UTF-8", "UTF-16"):
                with self.subTest(evidence=mode, encoding=encoding):
                    report = next(path for path in files[LABEL] if path.suffix == ".xml")
                    content = ('<?xml version="1.0" encoding="' + encoding + '"?>' + xml).encode(encoding)
                    report.write_bytes(content)
                    self.collect()
                    proof = json.loads((self.output / "proof.json").read_text())
                    self.assertEqual(proof["errors"], [])
                    self.assertEqual(proof["cases"], {LABEL: 2})
                    self.assertEqual(proof["report_evidence"][LABEL][0]["nested_case_completeness"],
                                     "verified" if mode == "go-cases" else "reported")
                    retained = self.output / "test-reports/example/proof_test/run-1-shard-1-attempt-1/test.xml"
                    self.assertEqual(retained.read_bytes(), content)

    def test_wrong_shaped_bep_writes_refusal_and_retains_reports(self):
        variants = (
            ("event-array", []),
            ("id-array", {"id": []}),
            ("children-object", {"id": {}, "children": {}}),
            ("child-array", {"id": {}, "children": [[]]}),
            ("child-result-array", {"id": {}, "children": [{"testResult": []}]}),
            ("result-id-array", {"id": {"testResult": []}}),
            ("result-missing-label", {"id": {"testResult": {}}}),
            ("result-label-array", {"id": {"testResult": {"label": []}}}),
            ("result-array", {"id": {"testResult": {"label": LABEL}}, "testResult": []}),
            ("execution-array", {"id": {}, "testResult": {"executionInfo": []}}),
            ("outputs-object", {"id": {}, "testResult": {"testActionOutput": {}}}),
            ("output-array", {"id": {}, "testResult": {"testActionOutput": [[]]}}),
            ("uri-array", {"id": {}, "testResult": {"testActionOutput": [{"name": "test.xml", "uri": []}]}}),
            ("configuration-array", {"id": {"testResult": {"label": LABEL, "configuration": []}}}),
            ("configuration-id-array", {"id": {"testResult": {"label": LABEL, "configuration": {"id": []}}}}),
            ("summary-array", {"id": {"testSummary": {"label": LABEL}}, "testSummary": []}),
            ("configured-array", {"id": {"targetConfigured": {"label": LABEL}}, "configured": []}),
            ("completed-array", {"id": {"targetCompleted": {"label": LABEL}}, "completed": []}),
            ("started-array", {"id": {}, "started": []}),
            ("metadata-array", {"id": {}, "buildMetadata": {"metadata": []}}),
            ("finished-array", {"id": {}, "finished": []}),
            ("exit-code-array", {"id": {}, "finished": {"exitCode": []}}),
        )
        for mode in ("target-exit", "go-cases"):
            events, files = self.request_fixture(mode, labels=(LABEL, "//example:second_test"))
            for name, malformed in variants:
                with self.subTest(evidence=mode, malformed=name):
                    self.save_events([*events[:-1], malformed, events[-1]])
                    self.collect(succeeds=False)
                    proof = self.assert_refusal(files)
                    self.assertTrue(any("incomplete or malformed BEP" in error for error in proof["errors"]))
                    self.assertEqual(set(proof["report_evidence"]), {LABEL, "//example:second_test"})

    def test_malformed_bep_scalars_refuse_before_certification_and_retain_reports(self):
        variants = (
            ("finished", ("exitCode", "code"), False),
            ("finished", ("exitCode", "code"), 0.0),
            ("finished", ("exitCode", "code"), 2147483648),
            ("finished", ("exitCode", "code"), None),
            ("started", ("command",), []),
            ("configured", ("targetKind",), []),
            ("completed", ("success",), "true"),
            ("completed", ("success",), 1),
            ("buildMetadata", ("metadata", "COMMIT_SHA"), []),
            ("buildMetadata", ("metadata", "WORKFLOW_COMMIT_SHA"), False),
            ("testSummary", ("overallStatus",), True),
            ("testSummary", ("totalRunCount",), True),
            ("testSummary", ("totalRunCount",), 1.0),
            ("testSummary", ("runCount",), 1.5),
            ("testSummary", ("runCount",), float("inf")),
            ("testSummary", ("runCount",), -1),
            ("testSummary", ("runCount",), 2147483648),
            ("testSummary", ("shardCount",), True),
            ("testSummary", ("shardCount",), -1),
            ("testSummary", ("totalRunCount",), None),
            ("testSummary", ("runCount",), "1"),
            ("testSummary", ("shardCount",), 1.5),
            ("testSummary", ("totalNumCached",), -1),
            ("testSummary", ("totalNumCached",), True),
            ("testResult", ("status",), ["PASSED"]),
            ("testResult", ("executionInfo", "strategy"), ["remote"]),
            ("testResult", ("executionInfo", "strategy"), None),
            ("testResult", ("cachedLocally",), 0),
            ("testResult", ("executionInfo", "cachedRemotely"), ""),
            ("testResult", ("testActionOutput", 0, "name"), []),
            ("testResult", ("testActionOutput", 0, "uri"), []),
            ("testResult", ("testActionOutput", 0, "digest"), []),
            ("testResult", ("testActionOutput", 0, "length"), True),
            ("testResult", ("testActionOutput", 0, "length"), -1),
            ("testResult", ("testActionOutput", 0, "length"), "1.5"),
            ("testResult", ("testActionOutput", 0, "length"), "9223372036854775808"),
            ("testResult", ("testActionOutput", 0, "length"), "1e10000"),
            ("testResult", ("testAttemptDurationMillis",), True),
            ("testResult", ("testAttemptDurationMillis",), 1.5),
            ("testResult", ("testAttemptDurationMillis",), float("nan")),
            ("testResult", ("testAttemptDurationMillis",), 10 ** 400),
            ("testResult", ("testAttemptDurationMillis",), "x"),
            ("testResult", ("testAttemptDurationMillis",), "Infinity"),
            ("testResult", ("testAttemptDurationMillis",), "-1"),
            ("testResult", ("testAttemptDurationMillis",), None),
            ("testResult", ("testAttemptDurationMillis",), "1e10000"),
            ("testResult", ("testAttemptDuration",), "NaNs"),
            ("testResult", ("testAttemptDuration",), "1.5"),
            ("testResult", ("testAttemptDuration",), "1e10000s"),
            ("testResult", ("testAttemptDuration",), "1.0000000001s"),
            ("testResult", ("testAttemptDuration",), "315576000001s"),
            ("testResult", ("testAttemptDuration",), "-0.001s"),
            ("testResult", ("testAttemptDuration",), None),
            ("testResult", ("testAttemptDuration",), 1.5),
        )
        for mode in ("target-exit", "go-cases"):
            events, files = self.request_fixture(mode)
            for payload, path, value in variants:
                duration_field = path[0] in {"testAttemptDurationMillis", "testAttemptDuration"}
                if path[0] != "totalNumCached" and duration_field != (mode == "go-cases"):
                    continue
                with self.subTest(evidence=mode, payload=payload, path=path, value=value):
                    changed = json.loads(json.dumps(events))
                    field = next(event[payload] for event in changed if payload in event)
                    for key in path[:-1]:
                        field = field[key]
                    field[path[-1]] = value
                    self.save_events(changed)
                    self.collect(succeeds=False)
                    proof = self.assert_refusal(files)
                    self.assertTrue(any("incomplete or malformed BEP" in error for error in proof["errors"]))

    def test_bep_integer_encodings_finite_durations_and_omitted_defaults_pass(self):
        for mode in ("target-exit", "go-cases"):
            events, files = self.request_fixture(mode)
            for name, milliseconds, duration, shard_count, summary_configuration in (
                ("integer-milliseconds", 1500, None, 0, {"id": "fixture-config"}),
                ("string-milliseconds", "1500", None, None, None),
                ("exponent-integer-strings", "15e2", None, 0, {}),
                ("duration-seconds", None, "1.5s", None, {"id": ""}),
                ("duration-nanoseconds", None, "0.000000001s", 0, None),
                ("maximum-milliseconds", "9223372036854775807", None, None, None),
                ("maximum-duration", None, "315576000000.999999999s", 0, None),
                ("both-duration-forms", "1500", "1.5s", None, None),
            ):
                with self.subTest(evidence=mode, encoding=name):
                    changed = json.loads(json.dumps(events))
                    summary = next(event["testSummary"] for event in changed if "testSummary" in event)
                    if summary_configuration is not None:
                        summary_id = next(event["id"]["testSummary"] for event in changed if "testSummary" in event)
                        summary_id["configuration"] = summary_configuration
                    summary.pop("runCount")
                    if shard_count is None:
                        summary.pop("shardCount")
                    else:
                        summary["shardCount"] = shard_count
                    result = next(event["testResult"] for event in changed if "testResult" in event)
                    if name == "integer-milliseconds":
                        result["cachedLocally"] = False
                        result["executionInfo"] = {"strategy": "", "cachedRemotely": False}
                    else:
                        result.pop("cachedLocally", None)
                        result.pop("executionInfo")
                    result.pop("testAttemptDurationMillis", None)
                    if milliseconds is not None:
                        result["testAttemptDurationMillis"] = milliseconds
                    if duration is not None:
                        result["testAttemptDuration"] = duration
                    for output, path in zip(result["testActionOutput"], files[LABEL]):
                        size = path.stat().st_size
                        output["length"] = (
                            f"{size}e0" if name == "exponent-integer-strings"
                            else size if name == "integer-milliseconds" else str(size)
                        )
                    changed[-1]["finished"]["exitCode"].pop("code")
                    if name == "integer-milliseconds":
                        changed[-1].pop("lastMessage")
                        changed[-1]["children"] = [{"buildToolLogs": {}}]
                        changed.append({"id": {"buildToolLogs": {}}, "buildToolLogs": {}, "lastMessage": True})
                    self.save_events(changed)
                    self.collect()
                    proof = json.loads((self.output / "proof.json").read_text())
                    self.assertEqual(proof["errors"], [])
                    self.assertEqual(proof["unverified_reports"], [])
                    self.assertEqual(proof["cases"], {LABEL: 2})
                    self.assertEqual(proof["report_evidence"][LABEL][0]["nested_case_completeness"],
                                     "verified" if mode == "go-cases" else "reported")

    def test_independent_commits_and_complete_reports_are_retained(self):
        self.fixture()
        self.command_line("check", "--tested-checkout", self.tested, "--output", self.output)
        self.collect(command=self.command_line)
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

    def test_native_go_report_preserves_reported_case_evidence(self):
        xml = (
            '<testsuites><testsuite name="example" tests="1" failures="0" errors="0" time="0.001">'
            '<testcase classname="example" name="TestRequired" time="0.001"/>'
            '</testsuite></testsuites>'
        )
        self.fixture(xml=xml)
        self.collect()
        proof = json.loads((self.output / "proof.json").read_text())
        self.assertEqual(proof["cases"], {LABEL: 1})
        self.assertEqual(proof["errors"], [])
        self.assertEqual(proof["report_evidence"][LABEL], [{
            "run": 1, "shard": 1, "attempt": 1, "provenance": "test_xml",
            "cases": 1, "nested_case_completeness": "reported",
        }])
        reports = self.output / "test-reports" / "example" / "proof_test" / "run-1-shard-1-attempt-1"
        self.assertEqual((reports / "test.xml").read_text(), xml)

    def test_generated_unittest_wrapper_does_not_certify_nested_cases(self):
        runner = subprocess.run([sys.executable, "-B", "-c", SKIPPED_UNITTEST_SOURCE], text=True, capture_output=True)
        self.assertEqual(runner.returncode, 0, runner.stdout + runner.stderr)
        self.assertIn("OK (skipped=1)", runner.stderr)
        _, report = self.fixture()
        for log in (SKIPPED_UNITTEST_LOG, runner.stderr):
            with self.subTest(log=log):
                xml = generated_xml(log)
                (report / "test.xml").write_text(xml)
                (report / "test.log").write_text(log)
                self.collect()
                proof = json.loads((self.output / "proof.json").read_text())
                self.assertNotIn(LABEL, proof["cases"])
                evidence = proof["report_evidence"][LABEL]
                self.assertEqual(len(evidence), 1)
                self.assertEqual(evidence[0]["provenance"], "bazel_generated_wrapper")
                self.assertEqual(evidence[0]["nested_case_completeness"], "unknown")
                self.assertIsNone(evidence[0]["cases"])
                reports = self.output / "test-reports" / "example" / "proof_test" / "run-1-shard-1-attempt-1"
                self.assertEqual((reports / "test.xml").read_text(), xml)
                self.assertEqual((reports / "test.log").read_text(), log)

    def test_generated_shell_wrapper_preserves_target_evidence_not_native_cases(self):
        shell = subprocess.run(["bash", "-c", "printf 'shell proof executed\\n'"], text=True, capture_output=True)
        self.assertEqual(shell.returncode, 0, shell.stderr)
        _, report = self.fixture(xml=generated_xml(shell.stdout))
        (report / "test.log").write_text(shell.stdout)
        self.collect()
        proof = json.loads((self.output / "proof.json").read_text())
        self.assertNotIn(LABEL, proof["cases"])
        evidence = proof["report_evidence"][LABEL][0]
        self.assertEqual(evidence["provenance"], "bazel_generated_wrapper")
        self.assertEqual(evidence["nested_case_completeness"], "unknown")
        self.assertIsNone(evidence["cases"])
        reports = self.output / "test-reports" / "example" / "proof_test" / "run-1-shard-1-attempt-1"
        self.assertEqual((reports / "test.log").read_text(), shell.stdout)

    def test_moving_and_malformed_commit_inputs_are_refused(self):
        for sha in ("main", "HEAD", "a" * 39, "A" * 40):
            with self.subTest(sha=sha):
                self.prepare(tested_sha=sha, succeeds=False)

    def test_dashed_commit_input_reaches_validation_and_retains_raw_inputs(self):
        result = self.prepare(tested_sha="-not-a-sha", request_id="-raw-request", succeeds=False, command=self.command_line)
        self.assertIn("tested_sha must be a full 40-character lowercase commit SHA", result.stderr)
        inputs = json.loads((self.output / "inputs.json").read_text())
        self.assertEqual(inputs["tested_sha"], "-not-a-sha")
        self.assertEqual(inputs["request_id"], "-raw-request")
        self.assertFalse((self.output / "request.json").exists())

    def test_dashed_request_id_is_preserved_for_a_valid_request(self):
        self.prepare(request_id="-raw-request", command=self.command_line)
        request = json.loads((self.output / "request.json").read_text())
        self.assertEqual(request["request_id"], "-raw-request")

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
        self.tested = self.root / "tested"
        shutil.copytree(self.seeds / "tested", self.tested, copy_function=shutil.copyfile)
        self.prepare()
        (self.tested / "input").write_text("modified source")
        self.command("check", "--tested-checkout", self.tested, "--output", self.output, succeeds=False)

    def test_missing_summary_and_missing_attempt_are_refused(self):
        events, report = self.fixture()
        for absent in ("testSummary", "testResult"):
            with self.subTest(absent=absent):
                self.save_events([event for event in events if absent not in event["id"]])
                self.collect(succeeds=False)
                self.assert_refusal({LABEL: [report / "test.xml", report / "test.log"]})

    def test_skipped_incompatible_failed_and_remote_results_are_refused(self):
        events, report = self.fixture()
        for status in ("NO_STATUS", "INCOMPLETE", "FAILED", "FAILED_TO_BUILD", "TOOL_HALTED_BEFORE_TESTING"):
            with self.subTest(status=status):
                events[1]["testResult"]["status"] = status
                self.save_events(events)
                self.collect(succeeds=False)
                self.assert_refusal({LABEL: [report / "test.xml", report / "test.log"]})
        events[1]["testResult"]["status"] = "PASSED"
        events[1]["testResult"]["executionInfo"]["strategy"] = "remote"
        self.save_events(events)
        self.collect(succeeds=False)
        self.assert_refusal({LABEL: [report / "test.xml", report / "test.log"]})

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
                self.assert_refusal({LABEL: [report / "test.xml", report / "test.log"]})

    def test_missing_reports_and_escaping_report_paths_are_refused(self):
        events, report = self.fixture()
        (report / "test.log").unlink()
        self.collect(succeeds=False)
        self.assert_refusal({LABEL: [report / "test.xml"]})
        outside = self.root / "outside.xml"
        outside.write_text(XML)
        events[1]["testResult"]["testActionOutput"][0]["uri"] = outside.as_uri()
        self.save_events(events)
        self.collect(succeeds=False)
        self.assert_refusal({LABEL: [report / "test.xml"]})

    def test_truncated_stream_retains_available_failure_evidence(self):
        _, report = self.fixture()
        with (self.output / "bep.json").open("a") as stream:
            stream.write('{"truncated":')
        self.collect(succeeds=False)
        self.assert_refusal({LABEL: [report / "test.xml", report / "test.log"]})
        reports = list((self.output / "test-reports").rglob("test.xml"))
        self.assertEqual(len(reports), 1)

    def test_incomplete_stream_retains_unverified_reports_without_attempt_proof(self):
        label = "//hidden/.tests:proof_test"
        events, report = self.fixture(label=label)
        expected = {
            "test.log": b"partial log\n" * 20000,
            "shard_2_of_2/test_attempts/attempt_2.log": b"second failed attempt\n",
            "shard_2_of_2/test_attempts/attempt_2.xml": b"<testsuite tests=\"1\"><testcase name=\"failure\"><failure/></testcase></testsuite>",
            "run_1_of_2/test.log": b"repeated run log\n",
            "run_1_of_2/test.xml": XML.encode(),
            "shard_1_of_2_run_2_of_2/test.log": b"sharded repeated run log\n",
            "shard_1_of_2_run_2_of_2/test.xml": XML.encode(),
            "test.xml": XML.encode(),
            "shard_2_of_2/test_attempts/attempt_1.log": b"earlier failed attempt\n",
            "shard_2_of_2/test_attempts/attempt_1.xml": b"<testsuite",
            "shard_2_of_2/test.log": b"later partial attempt\n",
            "shard_2_of_2/test.xml": b"<testsuite tests=\"0\"/>",
        }
        for relative, content in expected.items():
            path = report / relative
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(content)
        unrelated = report.parent / "other_test"
        unrelated.mkdir()
        (unrelated / "test.log").write_text("unrelated target\n")
        nested = report / "unrelated_test"
        nested.mkdir()
        (nested / "test.log").write_text("unrelated nested target\n")
        outside = self.root / "outside"
        outside.mkdir()
        (outside / "test.log").write_text("outside target\n")
        (outside / "test.xml").write_text(XML)
        escaped = report / "run_2_of_2"
        escaped.mkdir()
        (escaped / "test.xml").symlink_to(outside / "test.xml")
        (report / "run_3_of_3").symlink_to(outside, target_is_directory=True)
        self.save_events(events[:1])
        with (self.output / "bep.json").open("a") as stream:
            stream.write('{"unfinished":')
        self.collect(succeeds=False)
        proof = json.loads((self.output / "proof.json").read_text())
        self.assertEqual(proof["cases"], {})
        self.assertTrue(proof["errors"])
        self.assertTrue(any("missing test attempts" in error for error in proof["errors"]))
        diagnostics = proof.get("unverified_reports", [])
        self.assertEqual({item["source"] for item in diagnostics}, {
            f"hidden/.tests/proof_test/{relative}" for relative in expected
        })
        for item in diagnostics:
            self.assertEqual(item["label"], label)
            self.assertEqual(item["evidence"], "UNVERIFIED")
            relative = item["source"].removeprefix("hidden/.tests/proof_test/")
            self.assertEqual((self.output / item["report"]).read_bytes(), expected[relative])
        self.assertFalse((self.output / "test-reports" / "hidden" / ".tests" / "proof_test" / "run-1-shard-1-attempt-1").exists())

    def test_failed_attempt_retains_reports_missing_from_result_outputs(self):
        events, report = self.fixture()
        events[1]["testResult"].update(status="FAILED", testActionOutput=[])
        events[2]["testSummary"]["overallStatus"] = "FAILED"
        (report / "test.log").write_bytes(b"failure\x00details\n")
        self.save_events(events)
        self.collect(succeeds=False)
        self.assert_refusal({LABEL: [report / "test.xml", report / "test.log"]})

    def test_unverified_report_scan_does_not_follow_requested_label_symlinks(self):
        events, report = self.fixture()
        outside = self.root / "outside-target"
        report.rename(outside)
        report.symlink_to(outside, target_is_directory=True)
        self.save_events(events[:1])
        self.collect(succeeds=False)
        proof = json.loads((self.output / "proof.json").read_text())
        self.assertEqual(proof["cases"], {})
        self.assertEqual(proof.get("unverified_reports", []), [])
        retained = self.output / "unverified-reports"
        self.assertEqual(list(retained.rglob("*.xml")) if retained.exists() else [], [])

    def test_unrequested_tests_and_wrong_commit_metadata_are_refused(self):
        events, report = self.fixture()
        variants = []
        wrong_label = json.loads(json.dumps(events))
        wrong_label[1]["id"]["testResult"]["label"] = "//extra:unrequested_test"
        variants.append(wrong_label)
        wrong_commit = json.loads(json.dumps(events))
        wrong_commit[0]["buildMetadata"]["metadata"]["COMMIT_SHA"] = "0" * 40
        variants.append(wrong_commit)
        for variant in variants:
            with self.subTest(variant=variant):
                self.save_events(variant)
                self.collect(succeeds=False)
                self.assert_refusal({LABEL: [report / "test.xml", report / "test.log"]})


if __name__ == "__main__":
    unittest.main()
