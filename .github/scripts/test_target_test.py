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
from unittest.mock import patch


HELPER = Path(__file__).with_name("test-target.py")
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
        (path / "go.mod").write_text("module example.com/proof\n")
        self.git(path, "add", "input", "go.mod")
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

    def prepare(self, labels=LABEL, tested_sha=None, request_id="fixture-request", succeeds=True):
        return self.command(
            "prepare", "--workflow-checkout", self.workflow,
            "--workflow-sha", self.workflow_sha,
            f"--tested-sha={tested_sha or self.tested_sha}",
            f"--labels={labels}", f"--request-id={request_id}",
            "--output", self.output, succeeds=succeeds,
        )

    def fixture(self, xml=XML, label=LABEL):
        self.prepare(labels=label)
        self.command("check", "--tested-checkout", self.tested, "--output", self.output)
        logs = self.root / "testlogs"
        package, target = label[2:].split(":")
        report = logs / package / target
        report.mkdir(parents=True)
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

    def collect(self, succeeds=True):
        return self.command("collect", "--tested-checkout", self.tested, "--output", self.output, succeeds=succeeds)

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
            tools = self.root / "tools"
            tools.mkdir()
            executable = tools / "go"
            executable.write_text('#!/bin/sh\n[ "$1 $2" = "tool test2json" ] || exit 2\nshift 2\nexec "$TEST_TARGET_TEST2JSON" "$@"\n')
            executable.chmod(0o755)
            self.enterContext(patch.dict(os.environ, PATH=str(tools) + os.pathsep + os.environ["PATH"],
                                         TEST_TARGET_TEST2JSON=str(converter)))
        self.save_events(events)
        return events, report, graph

    def save_provider(self, native, importpath):
        (self.output / "go-producers-cquery.jsonl").write_text(json.dumps({
            "label": native, "archives": [{
                "label": native, "name": native.split(":")[1], "importpath": importpath,
            }],
        }) + "\n")

    def test_evidence_mode_is_retained_and_invalid_mode_keeps_raw_inputs(self):
        self.prepare()
        self.assertEqual(json.loads((self.output / "request.json").read_text()).get("evidence"), "target-exit")
        for mode, succeeds in (("go-cases", True), ("--bad-mode", False)):
            result = self.command(
                "prepare", "--workflow-checkout", self.workflow, "--workflow-sha", self.workflow_sha,
                f"--tested-sha={self.tested_sha}", f"--labels={LABEL}", f"--evidence={mode}",
                "--output", self.output, succeeds=succeeds,
            )
            inputs = json.loads((self.output / "inputs.json").read_text())
            self.assertEqual(inputs["evidence"], mode, result.stderr)
            if succeeds:
                self.assertEqual(json.loads((self.output / "request.json").read_text())["evidence"], mode)

    def test_go_cases_bind_passing_events_to_native_xml_and_result(self):
        events, _, _ = self.go_fixture()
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
        self.go_fixture()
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
                self.assertEqual(json.loads((self.output / "proof.json").read_text())["cases"], {})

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
                self.assertEqual(json.loads((self.output / "proof.json").read_text())["cases"], {})

    def test_go_cases_refuse_unbound_reused_and_changed_outputs(self):
        events, report, graph = self.go_fixture()
        variants = []
        for key in ("cachedLocally", "cachedRemotely"):
            changed = json.loads(json.dumps(events))
            if key == "cachedLocally":
                changed[1]["testResult"][key] = True
            else:
                changed[1]["testResult"]["executionInfo"][key] = True
            variants.append((key, changed, "reused"))
        changed = json.loads(json.dumps(events))
        changed[-2]["id"]["targetCompleted"]["configuration"] = {"id": "wrong-config"}
        variants.append(("configuration", changed, "configured/completed"))
        changed = json.loads(json.dumps(events))
        changed[1]["testResult"]["testActionOutput"][0]["digest"] = "0" * 64
        variants.append(("digest", changed, "digest"))
        changed = json.loads(json.dumps(events))
        changed[-2]["children"].append({"testResult": {
            "label": LABEL, "configuration": {"id": "fixture-config"}, "run": 2, "shard": 1, "attempt": 1,
        }})
        variants.append(("announced", changed, "missing announced"))
        changed = json.loads(json.dumps(events))
        changed[-4].pop("started")
        variants.append(("started", changed, "configured/completed"))
        for name, changed, error in variants:
            with self.subTest(name=name):
                self.save_events(changed)
                result = self.collect(succeeds=False)
                self.assertIn(error, result.stderr)
        self.save_events(events)
        graph[0]["rule"]["attribute"] = []
        (self.output / "go-producers-query.jsonl").write_text("".join(json.dumps(row) + "\n" for row in graph))
        result = self.collect(succeeds=False)
        self.assertIn("Go producer", result.stderr)

    def test_go_cases_reject_actual_skipped_unittest_wrapper(self):
        _, report, _ = self.go_fixture()
        (report / "test.log").write_text(SKIPPED_UNITTEST_LOG)
        (report / "test.xml").write_text(generated_xml(SKIPPED_UNITTEST_LOG))
        result = self.collect(succeeds=False)
        self.assertIn("Bazel-generated wrapper", result.stderr)
        self.assertEqual(json.loads((self.output / "proof.json").read_text())["cases"], {})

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
        result = self.prepare(tested_sha="-not-a-sha", request_id="-raw-request", succeeds=False)
        self.assertIn("tested_sha must be a full 40-character lowercase commit SHA", result.stderr)
        inputs = json.loads((self.output / "inputs.json").read_text())
        self.assertEqual(inputs["tested_sha"], "-not-a-sha")
        self.assertEqual(inputs["request_id"], "-raw-request")
        self.assertFalse((self.output / "request.json").exists())

    def test_dashed_request_id_is_preserved_for_a_valid_request(self):
        self.prepare(request_id="-raw-request")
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
        proof = json.loads((self.output / "proof.json").read_text())
        self.assertEqual(proof["cases"], {})
        diagnostics = proof.get("unverified_reports", [])
        self.assertEqual({item["source"] for item in diagnostics}, {
            "example/proof_test/test.log", "example/proof_test/test.xml",
        })
        log = next(item for item in diagnostics if item["source"].endswith("test.log"))
        self.assertEqual((self.output / log["report"]).read_bytes(), b"failure\x00details\n")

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
