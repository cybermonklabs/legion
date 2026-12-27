import functools
import json
import os
import shutil
import subprocess
import sys
import unittest
from unittest.mock import patch

from test_target_fixture import (
    GO_LOG,
    GO_PACKAGE,
    GO_XML,
    LABEL,
    SKIPPED_UNITTEST_LOG,
    SKIPPED_UNITTEST_SOURCE,
    XML,
    TestTargetFixture,
    generated_xml,
)


class TestTargetProof(TestTargetFixture):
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
                    command = self.command_line if name == "the head of a branch" else self.command
                    command("cache", "--output", self.output, succeeds=given is not None)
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
        patterns = [argument.partition("=")[2] for argument in arguments if argument.startswith("--remote_download_regex=")]
        self.assertEqual(len(patterns), 1, arguments)
        for report in (
            "test.log",
            "test.xml",
            "shard_1_of_2/test.log",
            "shard_1_of_2/test.xml",
            "test.outputs/dispatch-compose-credential-live/admitted.json",
            "test.outputs/outputs.zip",
            "test.outputs_manifest/MANIFEST",
            "shard_1_of_2/test.outputs/result.json",
            "shard_1_of_2/test.outputs_manifest/MANIFEST",
        ):
            with self.subTest(report=report):
                self.assertRegex(f"bazel-out/k8-fastbuild/testlogs/example/proof_test/{report}", f"^{patterns[0]}")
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
                self.collect(
                    succeeds=False,
                    command=functools.partial(self.command_line, memory_limit=256 * 1024 * 1024, timeout=10),
                )
                proof = self.assert_refusal(files)
                self.assertEqual(len(proof["report_evidence"][LABEL]), 1)
                self.assertTrue(any("missing run or shard" in error for error in proof["errors"]))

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
        duplicated = "labels must be a nonempty list without duplicates"
        inexact = "not an exact main-repository Bazel label: "
        pattern = "target patterns and noncanonical labels are not allowed: "
        for labels, reason in (
            ("", duplicated), ("//...", inexact), ("//example/...", inexact), ("//example", inexact),
            ("//example:all", pattern), ("//example:*", inexact), ("//example:all-targets", pattern),
            ("--config=remote", inexact), ("tests(//example:proof_test)", inexact),
            ("//example:../test", pattern), (LABEL + " " + LABEL, duplicated),
        ):
            with self.subTest(labels=labels):
                result = self.prepare(labels=labels, succeeds=False)
                self.assertIn(reason if reason == duplicated else reason + labels, result.stderr)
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


if __name__ == "__main__":
    unittest.main()
