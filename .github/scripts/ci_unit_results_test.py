"""The CI evaluator refuses incomplete or filtered proof artifacts, even with passing parents."""

import json
from pathlib import Path
import shutil
import tempfile
import unittest
import xml.etree.ElementTree as ET

import ci_unit_results as ci


class ProofEvidence(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.root = Path(self.temporary.name)

    def fixture(self, proof_name):
        self.proof = ci.PROOFS[proof_name]
        self.base = self.root / proof_name
        self.reached = self.base / "reached"
        self.evidence = self.base / "evidence"
        caller, self.unit_name = self.proof.unit.split("/")
        self.plan_dir = self.reached / caller
        self.plan_dir.mkdir(parents=True)
        # Two nonconsecutive shares ensure that neither their numbers nor artifact discovery
        # supplies membership. A planned share without a required target must still be judged.
        targets = list(self.proof.cases)
        if len(targets) == 1:
            targets.insert(0, "//unrelated:target_test")
        self.folders, self.xml, self.events = {}, {}, {}
        for leg, label in zip((2, 7), targets):
            (self.plan_dir / f"{self.unit_name}.{leg}.txt").write_text(label + "\n")
            folder = self.evidence / f"{ci.artifact_prefix(self.proof.unit)}-{leg}"
            folder.mkdir(parents=True)
            (folder / "targets.txt").write_text(label + "\n")
            relative = label[2:].replace(":", "/") + "/test.xml"
            report = folder / "testlogs" / relative
            report.parent.mkdir(parents=True)
            suites = ET.Element("testsuites")
            suite = ET.SubElement(suites, "testsuite")
            for name in self.proof.cases.get(label, ("TestUnrelated",)):
                ET.SubElement(suite, "testcase", name=name)
            ET.ElementTree(suites).write(report)
            events = [
                {"id": {"started": {}}, "started": {"command": "test"}},
                {"id": {"structuredCommandLine": {"commandLineLabel": "canonical"}},
                 "structuredCommandLine": {"commandLineLabel": "canonical", "sections": [
                     {"optionList": {"option": []}}]}},
                {"id": {"testResult": {"label": label, "run": 1, "shard": 1, "attempt": 1}},
                 "testResult": {"status": "PASSED", "testActionOutput": [
                     {"name": "test.xml", "uri": "file:///sandbox/testlogs/" + relative}]}},
                {"id": {"testSummary": {"label": label}},
                 "testSummary": {"overallStatus": "PASSED", "totalRunCount": 1}},
                {"id": {"buildFinished": {}}, "finished": {"exitCode": {"code": 0}}, "lastMessage": True},
            ]
            self.folders[leg], self.xml[label], self.events[leg] = folder, report, events
        self.changes = self.base / "changes.json"
        self.changes.write_text(json.dumps({"result": "success", "outputs": {
            "bazel_units": json.dumps({caller: {self.unit_name: [2, 7]}})}}))
        self.save_events()

    def save_events(self):
        for leg, events in self.events.items():
            (self.folders[leg] / "bep.json").write_text("".join(json.dumps(e) + "\n" for e in events))

    def evaluate(self, producer="success"):
        return ci.verdict(self.proof.name, self.proof.unit, self.changes, self.reached,
                          self.proof, self.evidence, producer)

    def test_complete_proofs_keep_execution_provenance(self):
        for proof_name in ci.PROOFS:
            with self.subTest(proof=proof_name):
                self.fixture(proof_name)
                self.events[2][2]["testResult"]["cachedLocally"] = True
                self.events[7][2]["testResult"]["executionInfo"] = {"cachedRemotely": True}
                self.save_events()
                result = self.evaluate()
                self.assertEqual(result["state"], "proven", result)
                self.assertEqual(result["legs"]["2"]["results"][0]["execution"], "reused-local")
                self.assertEqual(result["legs"]["7"]["results"][0]["execution"], "reused-remote")

    def test_missing_required_target_supplies_no_pass(self):
        self.fixture("workflow-regression")
        (self.plan_dir / f"{self.unit_name}.7.txt").write_text("//other:target_test\n")
        self.assertEqual(self.evaluate()["state"], "absent")

    def test_every_planned_artifact_is_required(self):
        self.fixture("workflow-regression")
        shutil.rmtree(self.folders[2])
        self.assertEqual(self.evaluate()["state"], "refused")

    def test_each_required_case_must_pass_even_when_parent_passes(self):
        self.fixture("workflow-regression")
        report = self.xml[ci.WORKFLOW]
        original = report.read_bytes()
        # Every listed case, not just the parent: omission, skip and failure cannot be hidden
        # by a PASSED BEP summary or by the other XML testcases.
        for name in self.proof.cases[ci.WORKFLOW]:
            for state in ("missing", "skipped", "failure", "error"):
                with self.subTest(case=name, state=state):
                    root = ET.fromstring(original)
                    suite = root.find("testsuite")
                    case = next(c for c in suite if c.get("name") == name)
                    if state == "missing":
                        suite.remove(case)
                    else:
                        ET.SubElement(case, state)
                    ET.ElementTree(root).write(report)
                    self.assertEqual(self.evaluate()["state"], "refused")

    def test_failed_or_cancelled_producer_cannot_prove_passing_artifacts(self):
        self.fixture("workflow-regression")
        for producer in ("failure", "cancelled", "skipped", ""):
            with self.subTest(producer=producer):
                self.assertEqual(self.evaluate(producer)["state"], "refused")

    def test_filters_cannot_hide_required_cases(self):
        self.fixture("workflow-regression")
        options = self.events[7][1]["structuredCommandLine"]["sections"][0]["optionList"]["option"]
        for flag, value in (("test_filter", "TestParent"), ("test_arg", "-test.run=TestParent"),
                            ("test_arg", "--test.skip=TestChild"),
                            ("test_env", "TESTBRIDGE_TEST_ONLY=TestParent")):
            with self.subTest(flag=flag, value=value):
                options[:] = [{"optionName": flag, "optionValue": value}]
                self.save_events()
                self.assertEqual(self.evaluate()["state"], "refused")

    def test_component_golden_output_override_remains_refused(self):
        self.fixture("component-inputs")
        options = self.events[7][1]["structuredCommandLine"]["sections"][0]["optionList"]["option"]
        options.append({"optionName": "test_env", "optionValue": "PRODUCTION_RENDER_OUT=/tmp/output"})
        self.save_events()
        self.assertEqual(self.evaluate()["state"], "refused")

    def test_unfinished_bep_cannot_supply_terminal_proof(self):
        self.fixture("workflow-regression")
        self.events[7][-1].pop("lastMessage")
        self.save_events()
        self.assertEqual(self.evaluate()["state"], "refused")


if __name__ == "__main__":
    unittest.main()
