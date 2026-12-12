#!/usr/bin/env python3
"""Exercise the committed memory-guard-kill-retry declaration through the real stable-proof CLI.

The configured plan, terminal BEP, invocation identity and JUnit files are constructed fixtures, not
evidence that runtime tests ran. The report names every declared parent and leaf; the negative
controls change its JUnit result while leaving the successful producer and BEP intact, so neither can
mask it. .github/scripts/ci-unit-results.test.sh tests the evaluator's general rules; this file
tests what this one declaration requires. --write-fixtures DIR keeps passed, skipped, failed and
absent artifact trees for direct CLI use.
"""

import copy
import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
import xml.etree.ElementTree as ET

sys.dont_write_bytecode = True

SCRIPTS = Path(__file__).absolute().parent
# The composite action invokes the CLI through a path containing parent-directory segments.
READER = SCRIPTS / ".." / "scripts" / "ci_unit_results.py"
MEMORY_REPORT = SCRIPTS / "testdata/ci-unit-results/memory-guard-test.xml"
TARGET = "//packages/daemon/internal/runtime/sandbox:sandbox_test"
OTHER = "//fixture:other_test"
PROOF = "memory-guard-kill-retry"
# Where a refusal names the case list, so a renamed test finds its declaration.
DECLARATION = f"stable-proofs.json proof '{PROOF}'"
CONTROL_CASE = "TestMemoryGuardAKillTheReceiverRefusesTwiceAppliesOnTheThirdAttempt/controller_pod"
# The identity the fixture plan and every fixture leg record, and every judgement expects.
HEAD, RUN_ID, RUN_ATTEMPT = "a" * 40, "1", "1"
WORKFLOW = ".github/workflows/ci-job-daemon-go.yaml"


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


def plan_entry(plan_dir, leg, labels):
    """One requested daemon-go-legs leg of a configured plan, its labels bound by digest and count."""
    name = f"daemon-go-legs-{leg}"
    relative = f"configured-plan-labels/{name}.txt"
    body = "".join(label + "\n" for label in sorted(labels))
    (plan_dir / relative).parent.mkdir(parents=True, exist_ok=True)
    (plan_dir / relative).write_text(body)
    return {
        "entry": name, "caller": "daemon-go", "unit": "legs", "leg": leg, "architecture": "amd64",
        "workflow": WORKFLOW, "job": "daemon-go-legs", "matrix": {"leg": leg},
        "deadline_minutes": 88, "selected": True,
        "groups": [{
            "configuration": "daemon-go-legs", "execution": "bazel", "command": "test",
            "startup_flags": [], "flags": [], "labels_file": relative,
            "labels_sha256": hashlib.sha256(body.encode()).hexdigest(), "count": len(labels),
        }],
    }


def artifact(root, leg, reports, plan_sha256):
    """Write every event announced by this small, complete Bazel test invocation, and the leg's
    invocation identity as .github/actions/bazel-test records it."""
    folder = root / "evidence" / f"bazel-bep-daemon-go-legs-{leg}"
    folder.mkdir(parents=True, exist_ok=True)
    write_json(folder / "invocation.json", {
        "head": HEAD, "run_id": RUN_ID, "plan_run_attempt": RUN_ATTEMPT, "run_attempt": RUN_ATTEMPT,
        "plan_sha256": plan_sha256, "workflow": WORKFLOW, "entry": f"daemon-go-legs-{leg}",
        "configuration": "daemon-go-legs"})
    (folder / "targets.txt").write_text("".join(label + "\n" for label in sorted(reports)))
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


def fixture(root, reports=None, extra_leg=False, profile="pull-request", planner_failed=False):
    """A configured plan that requests daemon-go-legs leg 1 (and leg 2 with extra_leg), and each
    requested leg's artifact. Leg 1 holds the given reports; leg 2 holds an unrelated target."""
    if reports is None:
        reports = {TARGET: ET.parse(MEMORY_REPORT).getroot()}
    legs = {1: reports}
    if extra_leg:
        legs[2] = {OTHER: report(["TestOther"])}
    plan_dir = root / "plan"
    entries = [plan_entry(plan_dir, leg, list(body)) for leg, body in legs.items()]
    outputs = {"planner_failed": "true" if planner_failed else "false", "held_back": "{}"}
    document = {
        "schema": 1, "selection_complete": True, "head": HEAD, "event": "pull_request",
        "profile": profile, "run_id": RUN_ID, "run_attempt": RUN_ATTEMPT, "ci_base_sha": "b" * 40,
        "registry_mode": "head", "entries": entries, "outputs": outputs,
        "requested": {"daemon-go": {"legs": sorted(legs)}},
    }
    if planner_failed:
        document["placement_error"] = "negative control"
    write_json(plan_dir / "configured-plan.json", document)
    digest = hashlib.sha256((plan_dir / "configured-plan.json").read_bytes()).hexdigest()
    folders = {leg: artifact(root, leg, body, digest) for leg, body in legs.items()}
    return folders[1]


def write_controls(root):
    for state in ("passed", "skipped", "failed", "absent"):
        xml = ET.parse(MEMORY_REPORT).getroot()
        if state != "passed":
            change_case(xml, CONTROL_CASE, state)
        fixture(root / state, reports={TARGET: xml})


class MemoryGuardProof(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory(
            dir=os.environ.get("TEST_TMPDIR") or os.environ.get("TMPDIR") or os.environ.get("RUNNER_TEMP"))
        self.addCleanup(self.temporary.cleanup)
        self.root = Path(self.temporary.name)
        self.folder = fixture(self.root)

    def judge(self, mode="evaluate", output=None):
        args = [mode, "--proof", PROOF, "--plan", self.root / "plan/configured-plan.json",
                "--head", HEAD, "--run-id", RUN_ID, "--run-attempt", RUN_ATTEMPT]
        if mode == "evaluate":
            args += ["--evidence", self.root / "evidence", "--result", "success"]
        if output is not None:
            args += ["--github-output", output]
        env = dict(os.environ, PYTHONDONTWRITEBYTECODE="1")
        env.pop("GITHUB_OUTPUT", None)
        env.pop("GITHUB_STEP_SUMMARY", None)
        done = subprocess.run([sys.executable, str(READER), *map(str, args)],
                              env=env, capture_output=True, text=True, check=False)
        self.assertEqual(done.stderr, "", done.stderr)
        return done.returncode, json.loads(done.stdout)

    def expect(self, observed, status, state, reason=""):
        code, result = observed
        self.assertEqual((code, result["state"]), (status, state), result)
        if reason:
            self.assertIn(reason, "\n".join(result["reasons"]))
        return result

    def change_events(self, change):
        path = self.folder / "bep.json"
        events = [json.loads(line) for line in path.read_text().splitlines()]
        change(events)
        path.write_text("".join(json.dumps(event) + "\n" for event in events))

    def test_complete_report_proves_the_declared_check_and_every_case(self):
        expected = sorted(case.get("name") for case in ET.parse(MEMORY_REPORT).iter("testcase"))
        for execution in ("executed", "reused-local", "reused-remote"):
            with self.subTest(execution=execution):
                self.folder = fixture(self.root)
                def cache(events):
                    result = next(event["testResult"] for event in events if "testResult" in event)
                    if execution == "reused-local":
                        result["cachedLocally"] = True
                    elif execution == "reused-remote":
                        result["executionInfo"] = {"cachedRemotely": True}
                self.change_events(cache)
                result = self.expect(self.judge(), 0, "proven")
                self.assertEqual(result["name"], "daemon-go / unit daemon-go/memory-guard-kill-retry")
                self.assertEqual(result["unit"], "daemon-go/legs")
                self.assertEqual(result["assertions"], {TARGET: expected})
                self.assertEqual(result["legs"]["1"]["results"][0]["execution"], execution)

    def test_each_declared_parent_and_leaf_refuses_skipped_failed_and_absent(self):
        original = ET.parse(MEMORY_REPORT).getroot()
        for case in original.iter("testcase"):
            name = case.get("name")
            for state in ("skipped", "failed", "absent"):
                with self.subTest(case=name, state=state):
                    xml = copy.deepcopy(original)
                    change_case(xml, name, state)
                    fixture(self.root, reports={TARGET: xml})
                    result = self.expect(self.judge(), 1, "refused", DECLARATION)
                    self.assertIn(name, "\n".join(result["reasons"]))

    def test_plan_outputs_select_the_daemon_go_leg_artifacts(self):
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

    def test_failed_planner_refuses_plan_and_evaluation(self):
        fixture(self.root, planner_failed=True)
        self.expect(self.judge(mode="plan"), 1, "refused", "planner_failed")
        self.expect(self.judge(), 1, "refused", "planner_failed")

    def test_unselected_sandbox_target_is_absent_on_a_pull_request_and_refused_on_a_full_plan(self):
        unrelated = {OTHER: report(["TestOther"])}
        fixture(self.root, reports=unrelated)
        self.expect(self.judge(mode="plan"), 0, "absent", TARGET)
        self.expect(self.judge(), 1, "absent", TARGET)
        fixture(self.root, reports=unrelated, profile="full")
        self.expect(self.judge(mode="plan"), 1, "refused", TARGET)
        self.expect(self.judge(), 1, "refused", TARGET)

    def test_declared_name_filter_policy_refuses_each_filter_spelling(self):
        for name, value in (("test_filter", "TestMemoryGuard"), ("test_arg", "-test.run=TestMemoryGuard"),
                            ("test_arg", "--test.skip=TestMemoryGuard"), ("test_env", "TESTBRIDGE_TEST_ONLY")):
            with self.subTest(option=name, value=value):
                self.folder = fixture(self.root)
                def filtered(events):
                    canonical = next(event["structuredCommandLine"] for event in events
                                     if "structuredCommandLine" in event)
                    canonical["sections"] = [{"optionList": {"option": [{"optionName": name, "optionValue": value}]}}]
                self.change_events(filtered)
                self.expect(self.judge(), 1, "refused", "test-name filter")


if __name__ == "__main__":
    if len(sys.argv) == 3 and sys.argv[1] == "--write-fixtures":
        write_controls(Path(sys.argv[2]))
    else:
        unittest.main(verbosity=2)
