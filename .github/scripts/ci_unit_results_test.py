#!/usr/bin/env python3
"""Exercise the real stable-proof CLI with selector, terminal BEP and JUnit artifact files.

The reports are constructed fixtures, not evidence that runtime tests ran. The independent
memory-guard report names every approved parent and leaf; the negative controls change its
JUnit result while leaving the successful producer and BEP intact, so neither can mask it.
--write-fixtures DIR keeps passed, skipped, failed and absent artifact trees for direct CLI use.
"""

import copy
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
import xml.etree.ElementTree as ET

sys.dont_write_bytecode = True
import ci_unit_results as evaluator  # noqa: E402

SCRIPTS = Path(__file__).absolute().parent
# The composite action invokes the CLI through a path containing parent-directory segments.
READER = SCRIPTS / ".." / "scripts" / "ci_unit_results.py"
MEMORY_REPORT = SCRIPTS / "testdata/ci-unit-results/memory-guard-test.xml"
TARGET = "//packages/daemon/internal/runtime/sandbox:sandbox_test"
PROOF = "memory-guard-kill-retry"
CASE_LIST = "MEMORY_GUARD_RETRY_CASES in .github/scripts/ci_unit_results.py"
CONTROL_CASE = "TestMemoryGuardAKillTheReceiverRefusesTwiceAppliesOnTheThirdAttempt/controller_pod"


def write_json(path, value):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(value) + "\n")


def report(names):
    root = ET.Element("testsuites")
    suite = ET.SubElement(root, "testsuite", name="fixture", tests=str(len(names)))
    for name in names:
        ET.SubElement(suite, "testcase", name=name)
    return root


def change_case(root, name, state):
    for suite in root.iter("testsuite"):
        for case in list(suite):
            if case.tag == "testcase" and case.get("name") == name:
                if state == "absent":
                    suite.remove(case)
                    suite.set("tests", str(int(suite.get("tests")) - 1))
                else:
                    tag = "skipped" if state == "skipped" else "failure"
                    ET.SubElement(case, tag, message="negative control")
                    suite.set("skipped" if state == "skipped" else "failures", "1")
                return
    raise ValueError(f"fixture has no case {name}")


def artifact(root, unit, leg, reports):
    """Write every event announced by this small, complete Bazel test invocation."""
    folder = root / "evidence" / ("bazel-bep-" + unit.replace("/", "-") + f"-{leg}")
    folder.mkdir(parents=True, exist_ok=True)
    (folder / "targets.txt").write_text("".join(label + "\n" for label in reports))
    events = [{"id": {"structuredCommandLine": {"commandLineLabel": "canonical"}},
               "structuredCommandLine": {"commandLineLabel": "canonical", "sections": []}}]
    for label, xml in reports.items():
        package, target = label[2:].split(":")
        relative = f"{package}/{target}/test.xml"
        path = folder / "testlogs" / relative
        path.parent.mkdir(parents=True, exist_ok=True)
        ET.ElementTree(xml).write(path, encoding="unicode")
        events.extend([
            {"id": {"testResult": {"label": label, "run": 1, "shard": 1, "attempt": 1}},
             "testResult": {"status": "PASSED", "testActionOutput": [
                 {"name": "test.xml", "uri": "file:///fixture/testlogs/" + relative}]}},
            {"id": {"testSummary": {"label": label}},
             "testSummary": {"overallStatus": "PASSED", "totalRunCount": 1}},
        ])
    events.append({"id": {"buildFinished": {}}, "finished": {"exitCode": {"code": 0}}, "lastMessage": True})
    events.insert(0, {"id": {"started": {}}, "started": {"command": "test"},
                      "children": [event["id"] for event in events]})
    (folder / "bep.json").write_text("".join(json.dumps(event) + "\n" for event in events))
    return folder


def fixture(root, unit="daemon-go/legs", reports=None, extra_leg=False):
    root.mkdir(parents=True, exist_ok=True)
    if reports is None:
        reports = {TARGET: ET.parse(MEMORY_REPORT).getroot()}
    caller, name = unit.split("/")
    legs = [1, 2] if extra_leg else [1]
    write_json(root / "changes.json", {"result": "success", "outputs": {
        "selector_failed": "false", "bazel_units": json.dumps({caller: {name: legs}})}})
    reached = root / "reached" / caller
    reached.mkdir(parents=True, exist_ok=True)
    (reached / f"{name}.1.txt").write_text("".join(label + "\n" for label in reports))
    first = artifact(root, unit, 1, reports)
    if extra_leg:
        other = "//fixture:other_test"
        (reached / f"{name}.2.txt").write_text(other + "\n")
        artifact(root, unit, 2, {other: report(["TestOther"])})
    return first


def write_controls(root):
    for state in ("passed", "skipped", "failed", "absent"):
        xml = ET.parse(MEMORY_REPORT).getroot()
        if state != "passed":
            change_case(xml, CONTROL_CASE, state)
        fixture(root / state, reports={TARGET: xml})


class StableProofCLI(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory(
            dir=os.environ.get("TEST_TMPDIR") or os.environ.get("TMPDIR") or os.environ.get("RUNNER_TEMP"))
        self.addCleanup(self.temporary.cleanup)
        self.root = Path(self.temporary.name)
        self.folder = fixture(self.root)

    def cli(self, *args):
        env = dict(os.environ, PYTHONDONTWRITEBYTECODE="1")
        env.pop("GITHUB_OUTPUT", None)
        env.pop("GITHUB_STEP_SUMMARY", None)
        done = subprocess.run([sys.executable, str(READER), *map(str, args)],
                              env=env, capture_output=True, text=True, check=False)
        self.assertEqual(done.stderr, "", done.stderr)
        return done.returncode, json.loads(done.stdout)

    def judge(self, mode="evaluate", identity=("--proof", PROOF), producer="success", root=None, output=None):
        root = root or self.root
        args = [mode, *identity, "--changes", root / "changes.json", "--reached", root / "reached"]
        if mode == "evaluate":
            args += ["--evidence", root / "evidence", "--result", producer]
        if output is not None:
            args += ["--github-output", output]
        return self.cli(*args)

    def expect(self, observed, status, state, reason=""):
        code, result = observed
        self.assertEqual((code, result["state"]), (status, state), result)
        if reason:
            self.assertIn(reason, "\n".join(result["reasons"]))
        return result

    def change_events(self, folder, change):
        path = folder / "bep.json"
        events = [json.loads(line) for line in path.read_text().splitlines()]
        change(events)
        path.write_text("".join(json.dumps(event) + "\n" for event in events))

    def test_complete_report_proves_the_canonical_subject_and_keeps_provenance(self):
        expected = sorted(case.get("name") for case in ET.parse(MEMORY_REPORT).iter("testcase"))
        for provenance in ("executed", "reused-local", "reused-remote"):
            with self.subTest(provenance=provenance):
                self.folder = fixture(self.root)
                def cache(events):
                    result = next(event["testResult"] for event in events if "testResult" in event)
                    if provenance == "reused-local":
                        result["cachedLocally"] = True
                    elif provenance == "reused-remote":
                        result["executionInfo"] = {"cachedRemotely": True}
                self.change_events(self.folder, cache)
                result = self.expect(self.judge(), 0, "proven")
                self.assertEqual(result["name"], "daemon-go / unit daemon-go/memory-guard-kill-retry")
                self.assertEqual(result["unit"], "daemon-go/legs")
                self.assertEqual(result["assertions"], {TARGET: expected})
                self.assertEqual(result["legs"]["1"]["results"][0]["execution"], provenance)

    def test_each_required_parent_and_leaf_refuses_skipped_failed_and_absent(self):
        original = ET.parse(MEMORY_REPORT).getroot()
        for case in original.iter("testcase"):
            name = case.get("name")
            for state in ("skipped", "failed", "absent"):
                with self.subTest(case=name, state=state):
                    xml = copy.deepcopy(original)
                    change_case(xml, name, state)
                    fixture(self.root, reports={TARGET: xml})
                    result = self.expect(self.judge(), 1, "refused", CASE_LIST)
                    self.assertIn(name, "\n".join(result["reasons"]))

    def test_plan_outputs_select_the_artifacts_without_judging_execution(self):
        output = self.root / "output"
        self.expect(self.judge(mode="plan", output=output), 0, "planned")
        self.assertEqual(output.read_text(),
                         "state=planned\nartifact-name=bazel-bep-daemon-go-legs-1\nartifact-pattern=\n")
        fixture(self.root, extra_leg=True)
        output.unlink()
        result = self.expect(self.judge(mode="plan", output=output), 0, "planned")
        self.assertEqual(result["planned_legs"], [1, 2])
        self.assertEqual(output.read_text(),
                         "state=planned\nartifact-name=\nartifact-pattern=bazel-bep-daemon-go-legs-*\n")
        self.expect(self.judge(), 0, "proven")
        (self.root / "evidence/bazel-bep-daemon-go-legs-2/bep.json").unlink()
        self.expect(self.judge(), 1, "refused", "bep.json")

    def test_failed_cancelled_skipped_or_missing_producer_never_proves(self):
        for producer in ("failure", "cancelled", "skipped", ""):
            with self.subTest(producer=producer):
                self.expect(self.judge(producer=producer), 1, "refused", "not success")

    def test_failed_selector_refuses_plan_and_evaluation(self):
        for changes in ({"result": "failure"}, {"result": "success", "outputs": {"selector_failed": "true"}}):
            write_json(self.root / "changes.json", changes)
            self.expect(self.judge(mode="plan"), 1, "refused")
            self.expect(self.judge(), 1, "refused")

    def test_unselected_target_is_absent_and_whole_patterns_cover_it(self):
        other = "//fixture:other_test"
        fixture(self.root, reports={other: report(["TestOther"])})
        self.expect(self.judge(mode="plan"), 0, "absent", TARGET)
        self.expect(self.judge(), 1, "absent", TARGET)
        fixture(self.root)
        reached = self.root / "reached/daemon-go/legs.1.txt"
        reached.write_text("whole\n//packages/daemon/...\n")
        self.expect(self.judge(), 0, "proven")
        reached.write_text("whole\n//packages/daemon/...\n-" + TARGET + "\n")
        self.expect(self.judge(mode="plan"), 0, "absent", TARGET)

    def test_incomplete_evidence_and_test_name_filters_refuse(self):
        self.change_events(self.folder, lambda events: events[-1].pop("lastMessage"))
        self.expect(self.judge(), 1, "refused", "lastMessage")
        fixture(self.root)
        (self.folder / "targets.txt").write_text("//fixture:other_test\n")
        self.expect(self.judge(), 1, "refused", "targets.txt")
        for name, value in (("test_filter", "TestMemoryGuard"), ("test_arg", "-test.run=TestMemoryGuard"),
                            ("test_arg", "--test.skip=TestMemoryGuard"), ("test_env", "TESTBRIDGE_TEST_ONLY")):
            fixture(self.root)
            def filtered(events):
                canonical = next(event["structuredCommandLine"] for event in events if "structuredCommandLine" in event)
                canonical["sections"] = [{"optionList": {"option": [{"optionName": name, "optionValue": value}]}}]
            self.change_events(self.folder, filtered)
            self.expect(self.judge(), 1, "refused", "test-name filter")

    def test_generic_units_do_not_gain_named_case_requirements(self):
        xml = report(["TestOther"])
        change_case(xml, "TestOther", "skipped")
        fixture(self.root, reports={TARGET: xml})
        result = self.expect(self.judge(identity=("--unit", "daemon-go/legs")), 0, "proven")
        self.assertEqual(result["assertions"], {})
        self.expect(self.judge(), 1, "refused", CASE_LIST)

    def test_component_inputs_still_requires_both_targets_and_their_cases(self):
        root = self.root / "component"
        reports = {label: report(names) for label, names in evaluator.COMPONENT_CASES.items()}
        identity = ("--proof", "component-inputs")
        fixture(root, unit="envoy-infra-build/envoy-infra-build", reports=reports)
        result = self.expect(self.judge(identity=identity, root=root), 0, "proven")
        self.assertEqual(result["assertions"], {label: sorted(names) for label, names in evaluator.COMPONENT_CASES.items()})
        for state in ("skipped", "failed", "absent"):
            changed = copy.deepcopy(reports)
            change_case(changed[evaluator.GCP], evaluator.COMPONENT_CASES[evaluator.GCP][1], state)
            fixture(root, unit="envoy-infra-build/envoy-infra-build", reports=changed)
            self.expect(self.judge(identity=identity, root=root), 1, "refused",
                        "COMPONENT_CASES in .github/scripts/ci_unit_results.py")
        folder = fixture(root, unit="envoy-infra-build/envoy-infra-build", reports=reports)
        def rendered_instead_of_compared(events):
            canonical = next(event["structuredCommandLine"] for event in events if "structuredCommandLine" in event)
            canonical["sections"] = [{"optionList": {"option": [
                {"optionName": "test_env", "optionValue": "PRODUCTION_RENDER_OUT=fixture"}]}}]
        self.change_events(folder, rendered_instead_of_compared)
        self.expect(self.judge(identity=identity, root=root), 1, "refused", "disables golden comparison")
        fixture(root, unit="envoy-infra-build/envoy-infra-build", reports={evaluator.GCP: reports[evaluator.GCP]})
        self.expect(self.judge(mode="plan", identity=identity, root=root), 0, "absent", evaluator.PROVIDER)

    def test_openapi_still_requires_completed_receipts_for_both_versions_and_this_attempt(self):
        receipts = self.root / "receipts"
        row = {"schema": 1, "kind": "openapi", "run_id": "10", "run_attempt": "2",
               "state": "completed", "exit_code": 0, "argv": ["dispatch", "openapi", "--check"], "versions": [1, 2]}
        def judge():
            return self.cli("openapi", "--receipts", receipts, "--run-id", "10", "--run-attempt", "2")
        write_json(receipts / "check.json", row)
        self.expect(judge(), 0, "proven")
        for field, value in (("state", "started"), ("exit_code", 1), ("run_attempt", "1")):
            write_json(receipts / "check.json", dict(row, **{field: value}))
            self.expect(judge(), 1, "refused")
        write_json(receipts / "check.json", dict(row, argv=["dispatch", "openapi", "--check", "--version", "1"], versions=[1]))
        self.expect(judge(), 1, "refused", "both API versions")


if __name__ == "__main__":
    if len(sys.argv) == 3 and sys.argv[1] == "--write-fixtures":
        write_controls(Path(sys.argv[2]))
    else:
        unittest.main(verbosity=2)
