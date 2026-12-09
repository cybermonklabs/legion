import json
import os
from pathlib import Path
import stat
import subprocess
import sys
import tempfile
import unittest
import xml.etree.ElementTree as ET

import ci_unit_results as evaluator


SCRIPT = Path(__file__).resolve().with_name("ci_unit_results.py")
GCP = evaluator.GCP
PROVIDER = evaluator.PROVIDER


def run_cli(*args, env=None):
    merged = {**os.environ, **(env or {})}
    return subprocess.run(
        [sys.executable, str(SCRIPT), *args],
        capture_output=True, text=True, check=False, env=merged,
    )


def write_xml(path, passed=(), failed=(), skipped=()):
    root = ET.Element("testsuites")
    suite = ET.SubElement(root, "testsuite", name="suite")
    for name in passed:
        ET.SubElement(suite, "testcase", name=name, classname="pkg", time="0.01")
    for name in failed:
        case = ET.SubElement(suite, "testcase", name=name, classname="pkg", time="0.01")
        ET.SubElement(case, "failure", message="failed")
    for name in skipped:
        case = ET.SubElement(suite, "testcase", name=name, classname="pkg", time="0.01")
        ET.SubElement(case, "skipped", message="skipped")
    path.parent.mkdir(parents=True, exist_ok=True)
    ET.ElementTree(root).write(path, encoding="utf-8", xml_declaration=True)


def make_bep(folder, targets, *, status_by_target=None, execution_by_target=None,
             summary_by_target=None, options=(), xml_by_target=None,
             exit_code=0, last_message=True, missing_child=False,
             write_index=False, index_override=None, aborted=False,
             omit_targets=(), shards=1):
    folder = Path(folder)
    folder.mkdir(parents=True, exist_ok=True)
    (folder / "targets.txt").write_text("\n".join(targets) + ("\n" if targets else ""))
    status_by_target = status_by_target or {}
    execution_by_target = execution_by_target or {}
    summary_by_target = summary_by_target or {}
    xml_by_target = xml_by_target or {}
    active = [t for t in targets if t not in set(omit_targets)]
    children = [{"structuredCommandLine": {"commandLineLabel": "canonical"}}, {"buildFinished": {}}]
    for label in active:
        children.append({"testSummary": {"label": label}})
        for shard in range(1, shards + 1):
            children.append({"testResult": {"label": label, "run": 1, "shard": shard, "attempt": 1}})
    if missing_child:
        children.append({"testResult": {"label": "//missing:never_arrived", "run": 1, "shard": 1, "attempt": 1}})
    events = [
        {"id": {"started": {}}, "children": children, "started": {"command": "test"}},
        {
            "id": {"structuredCommandLine": {"commandLineLabel": "canonical"}},
            "structuredCommandLine": {
                "commandLineLabel": "canonical",
                "sections": [{"sectionLabel": "command options", "optionList": {"option": list(options)}}],
            },
        },
    ]
    index_rows = []
    for label in active:
        rel_pkg = label[2:].replace(":", "/")
        overall = summary_by_target.get(label, status_by_target.get(label, "PASSED"))
        for shard in range(1, shards + 1):
            rid = {"label": label, "run": 1, "shard": shard, "attempt": 1}
            status = status_by_target.get(label, "PASSED")
            source = execution_by_target.get(label, "executed")
            rel_xml = Path(rel_pkg) / (f"shard_{shard}_of_{shards}" if shards > 1 else ".") / "test.xml"
            if label in xml_by_target:
                passed, failed, skipped = xml_by_target[label]
                write_xml(folder / "testlogs" / rel_xml, passed, failed, skipped)
            payload = {
                "status": status,
                "testActionOutput": [{"name": "test.xml", "uri": f"file:///execroot/bazel-out/testlogs/{rel_xml.as_posix()}"}],
            }
            if source == "reused-local":
                payload["cachedLocally"] = True
            elif source == "reused-remote":
                payload["executionInfo"] = {"cachedRemotely": True}
            event = {"id": {"testResult": rid}, "testResult": payload}
            if aborted:
                event["aborted"] = {"reason": "USER_INTERRUPTED"}
            events.append(event)
            index_rows.append({"id": rid, "status": status, "execution": source})
        events.append({
            "id": {"testSummary": {"label": label}},
            "testSummary": {"overallStatus": overall, "totalRunCount": shards},
        })
    finished = {"id": {"buildFinished": {}}, "finished": {"exitCode": {"code": exit_code}}}
    if last_message:
        finished["lastMessage"] = True
    events.append(finished)
    (folder / "bep.json").write_text("\n".join(json.dumps(e) for e in events) + "\n")
    if write_index:
        rows = index_override if index_override is not None else index_rows
        (folder / "test-results.jsonl").write_text("\n".join(json.dumps(r) for r in rows) + "\n")


class StableProofEvaluatorTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.root = Path(self.tmp.name)
        self.reached = self.root / "reached"
        self.evidence = self.root / "evidence"
        self.receipts = self.root / "receipts"
        self.changes = self.root / "changes.json"
        self.outcomes = self.root / "outcomes.json"

    def tearDown(self):
        self.tmp.cleanup()

    def write_changes(self, units, result="success", selector_failed="false"):
        self.changes.write_text(json.dumps({
            "result": result,
            "outputs": {"bazel_units": json.dumps(units), "selector_failed": selector_failed},
        }))

    def write_outcomes(self, outcomes):
        self.outcomes.write_text(json.dumps(outcomes))

    def write_reached(self, job, unit, leg, body):
        path = self.reached / job / f"{unit}.{leg}.txt"
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text("\n".join(body) + ("\n" if body else ""))

    def make_dispatch(self, body):
        path = self.root / "bin" / "dispatch"
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text("#!/usr/bin/env bash\n" + body + "\n")
        path.chmod(path.stat().st_mode | stat.S_IXUSR)
        return path

    def evaluate(self, *identity, run_id="100", attempt="1", mode="evaluate", github_output=None):
        proc = run_cli(
            mode, *identity,
            "--changes", str(self.changes),
            "--reached", str(self.reached),
            "--evidence", str(self.evidence),
            "--receipts", str(self.receipts),
            "--outcomes", str(self.outcomes),
            "--run-id", run_id, "--run-attempt", attempt,
            *(("--github-output", str(github_output)) if github_output else ()),
        )
        return proc.returncode, json.loads(proc.stdout)

    def test_multi_leg_unit_proves_when_every_planned_leg_passes_with_provenance(self):
        self.write_changes({"envoy-go": {"legs": [1, 2]}})
        self.write_outcomes({"1": "success", "2": "success"})
        self.write_reached("envoy-go", "legs", 1, ["//pkg/a:a_test"])
        self.write_reached("envoy-go", "legs", 2, ["//pkg/b:b_test"])
        make_bep(self.evidence / "bazel-bep-envoy-go-legs-1", ["//pkg/a:a_test"],
                 execution_by_target={"//pkg/a:a_test": "executed"}, write_index=True)
        make_bep(self.evidence / "bazel-bep-envoy-go-legs-2", ["//pkg/b:b_test"],
                 execution_by_target={"//pkg/b:b_test": "reused-remote"}, write_index=True)
        code, data = self.evaluate("--unit", "envoy-go/legs")
        self.assertEqual((code, data["state"], data["name"]), (0, "proven", "envoy-go / unit envoy-go/legs"))
        self.assertEqual(data["legs"]["1"]["results"][0]["execution"], "executed")
        self.assertEqual(data["legs"]["2"]["results"][0]["execution"], "reused-remote")

    def test_failed_changes_job_refuses_plan_and_evaluation(self):
        self.write_changes({"envoy-go": {"legs": [1]}}, result="failure")
        self.write_outcomes({"1": "success"})
        for mode in ("plan", "evaluate"):
            with self.subTest(mode=mode):
                code, data = self.evaluate("--unit", "envoy-go/legs", mode=mode)
                self.assertEqual((code, data["state"]), (1, "refused"))
                self.assertIn("changes did not succeed", "\n".join(data["reasons"]))

    def test_selector_failure_refuses_plan_and_evaluation(self):
        self.write_changes({"envoy-go": {"legs": [1]}}, selector_failed="true")
        self.write_outcomes({"1": "success"})
        for mode in ("plan", "evaluate"):
            with self.subTest(mode=mode):
                code, data = self.evaluate("--unit", "envoy-go/legs", mode=mode)
                self.assertEqual((code, data["state"]), (1, "refused"))
                self.assertIn("selector_failed=true", "\n".join(data["reasons"]))

    def test_repeated_leg_refuses_plan_and_evaluation(self):
        self.write_changes({"envoy-go": {"legs": [1, 1]}})
        self.write_outcomes({"1": "success"})
        for mode in ("plan", "evaluate"):
            with self.subTest(mode=mode):
                code, data = self.evaluate("--unit", "envoy-go/legs", mode=mode)
                self.assertEqual((code, data["state"]), (1, "refused"))
                self.assertIn("the plan repeats a leg", "\n".join(data["reasons"]))

    def test_unreadable_plan_reports_exception_type(self):
        self.write_changes({"envoy-go": {"legs": [1]}})
        self.write_outcomes({"1": "success"})
        for mode in ("plan", "evaluate"):
            with self.subTest(mode=mode):
                code, data = self.evaluate("--unit", "envoy-go/legs", mode=mode)
                self.assertEqual((code, data["state"]), (1, "refused"))
                self.assertIn("FileNotFoundError:", "\n".join(data["reasons"]))
                self.assertIn("legs.1.txt", "\n".join(data["reasons"]))

    def test_non_passed_result_is_refused(self):
        self.write_changes({"envoy-go": {"legs": [1]}})
        self.write_outcomes({"1": "success"})
        self.write_reached("envoy-go", "legs", 1, ["//pkg/a:a_test"])
        make_bep(self.evidence / "bazel-bep-envoy-go-legs-1", ["//pkg/a:a_test"],
                 status_by_target={"//pkg/a:a_test": "FAILED"},
                 summary_by_target={"//pkg/a:a_test": "PASSED"})
        code, data = self.evaluate("--unit", "envoy-go/legs")
        self.assertEqual((code, data["state"]), (1, "refused"))
        self.assertIn("a test result is not PASSED", "\n".join(data["reasons"]))

    def test_non_passed_summary_is_refused(self):
        self.write_changes({"envoy-go": {"legs": [1]}})
        self.write_outcomes({"1": "success"})
        self.write_reached("envoy-go", "legs", 1, ["//pkg/a:a_test"])
        make_bep(self.evidence / "bazel-bep-envoy-go-legs-1", ["//pkg/a:a_test"],
                 summary_by_target={"//pkg/a:a_test": "FAILED"})
        code, data = self.evaluate("--unit", "envoy-go/legs")
        self.assertEqual((code, data["state"]), (1, "refused"))
        self.assertIn("terminal summary is not PASSED", "\n".join(data["reasons"]))

    def test_aborted_event_is_refused(self):
        self.write_changes({"envoy-go": {"legs": [1]}})
        self.write_outcomes({"1": "success"})
        self.write_reached("envoy-go", "legs", 1, ["//pkg/a:a_test"])
        make_bep(self.evidence / "bazel-bep-envoy-go-legs-1", ["//pkg/a:a_test"], aborted=True)
        code, data = self.evaluate("--unit", "envoy-go/legs")
        self.assertEqual((code, data["state"]), (1, "refused"))
        self.assertIn("an event was aborted", "\n".join(data["reasons"]))

    def test_nonzero_bazel_exit_is_refused(self):
        self.write_changes({"envoy-go": {"legs": [1]}})
        self.write_outcomes({"1": "success"})
        self.write_reached("envoy-go", "legs", 1, ["//pkg/a:a_test"])
        make_bep(self.evidence / "bazel-bep-envoy-go-legs-1", ["//pkg/a:a_test"], exit_code=3)
        code, data = self.evaluate("--unit", "envoy-go/legs")
        self.assertEqual((code, data["state"]), (1, "refused"))
        self.assertIn("the Bazel invocation did not finish successfully", "\n".join(data["reasons"]))

    def test_shard_count_mismatch_is_refused(self):
        self.write_changes({"envoy-go": {"legs": [1]}})
        self.write_outcomes({"1": "success"})
        self.write_reached("envoy-go", "legs", 1, ["//pkg/a:a_test"])
        folder = self.evidence / "bazel-bep-envoy-go-legs-1"
        make_bep(folder, ["//pkg/a:a_test"], shards=2)
        bep = folder / "bep.json"
        events = [json.loads(line) for line in bep.read_text().splitlines()]
        for event in events:
            if "testSummary" in event:
                event["testSummary"]["totalRunCount"] = 3
        bep.write_text("\n".join(json.dumps(event) for event in events) + "\n")
        code, data = self.evaluate("--unit", "envoy-go/legs")
        self.assertEqual((code, data["state"]), (1, "refused"))
        self.assertIn("missing shard, run or attempt results", "\n".join(data["reasons"]))

    def test_repeated_bep_event_id_is_refused(self):
        self.write_changes({"envoy-go": {"legs": [1]}})
        self.write_outcomes({"1": "success"})
        self.write_reached("envoy-go", "legs", 1, ["//pkg/a:a_test"])
        folder = self.evidence / "bazel-bep-envoy-go-legs-1"
        make_bep(folder, ["//pkg/a:a_test"])
        bep = folder / "bep.json"
        events = bep.read_text().splitlines()
        events.insert(1, events[0])
        bep.write_text("\n".join(events) + "\n")
        code, data = self.evaluate("--unit", "envoy-go/legs")
        self.assertEqual((code, data["state"]), (1, "refused"))
        self.assertIn("the BEP repeats an event id", "\n".join(data["reasons"]))

    def test_targets_differing_from_plan_are_refused(self):
        self.write_changes({"envoy-go": {"legs": [1]}})
        self.write_outcomes({"1": "success"})
        self.write_reached("envoy-go", "legs", 1, ["//pkg/a:a_test"])
        make_bep(self.evidence / "bazel-bep-envoy-go-legs-1", ["//pkg/b:b_test"])
        code, data = self.evaluate("--unit", "envoy-go/legs")
        self.assertEqual((code, data["state"]), (1, "refused"))
        self.assertIn("targets.txt differs from the selector's planned targets", "\n".join(data["reasons"]))

    def test_empty_whole_share_is_accepted_beside_executed_work(self):
        self.write_changes({"envoy-go": {"legs": [1, 2]}})
        self.write_outcomes({"1": "success", "2": "success"})
        for leg in (1, 2):
            self.write_reached("envoy-go", "legs", leg, ["whole", "//pkg/..."])
        make_bep(self.evidence / "bazel-bep-envoy-go-legs-1", ["//pkg/a:a_test"])
        empty = self.evidence / "bazel-bep-envoy-go-legs-2"
        empty.mkdir(parents=True)
        (empty / "targets.txt").write_text("")
        code, data = self.evaluate("--unit", "envoy-go/legs")
        self.assertEqual((code, data["state"]), (0, "proven"))
        self.assertEqual(data["planned_legs"], [1, 2])
        self.assertEqual(data["legs"]["2"],
                         {"state": "proven", "targets": [], "results": [], "assertions": {}})

        # An empty share still verifies any optional provenance index.
        (empty / "test-results.jsonl").write_text("{}\n")
        code, data = self.evaluate("--unit", "envoy-go/legs")
        self.assertEqual((code, data["state"]), (1, "refused"))
        self.assertIn("provenance index differs from raw BEP", "\n".join(data["reasons"]))

    def test_failed_empty_whole_share_is_refused(self):
        self.write_changes({"envoy-go": {"legs": [1, 2]}})
        self.write_outcomes({"1": "success", "2": "failure"})
        for leg in (1, 2):
            self.write_reached("envoy-go", "legs", leg, ["whole", "//pkg/..."])
        make_bep(self.evidence / "bazel-bep-envoy-go-legs-1", ["//pkg/a:a_test"])
        empty = self.evidence / "bazel-bep-envoy-go-legs-2"
        empty.mkdir(parents=True)
        (empty / "targets.txt").write_text("")
        code, data = self.evaluate("--unit", "envoy-go/legs")
        self.assertEqual((code, data["state"]), (1, "refused"))
        self.assertIn("planned leg 2 ended failure, not success", "\n".join(data["reasons"]))

    def test_all_empty_whole_shares_are_refused(self):
        self.write_changes({"envoy-go": {"legs": [1, 2]}})
        self.write_outcomes({"1": "success", "2": "success"})
        for leg in (1, 2):
            self.write_reached("envoy-go", "legs", leg, ["whole", "//pkg/..."])
            empty = self.evidence / f"bazel-bep-envoy-go-legs-{leg}"
            empty.mkdir(parents=True)
            (empty / "targets.txt").write_text("")
        code, data = self.evaluate("--unit", "envoy-go/legs")
        self.assertEqual((code, data["state"]), (1, "refused"))
        self.assertIn("empty selected work cannot produce a successful proof", "\n".join(data["reasons"]))

    def test_empty_non_whole_share_is_refused(self):
        self.write_changes({"envoy-go": {"legs": [1]}})
        self.write_outcomes({"1": "success"})
        self.write_reached("envoy-go", "legs", 1, ["//pkg/a:a_test"])
        empty = self.evidence / "bazel-bep-envoy-go-legs-1"
        empty.mkdir(parents=True)
        (empty / "targets.txt").write_text("")
        code, data = self.evaluate("--unit", "envoy-go/legs")
        self.assertEqual((code, data["state"]), (1, "refused"))
        self.assertIn("targets.txt differs from the selector's planned targets", "\n".join(data["reasons"]))

    def test_empty_targets_beside_bep_are_refused(self):
        self.write_changes({"envoy-go": {"legs": [1]}})
        self.write_outcomes({"1": "success"})
        self.write_reached("envoy-go", "legs", 1, ["whole", "//pkg/..."])
        make_bep(self.evidence / "bazel-bep-envoy-go-legs-1", [])
        code, data = self.evaluate("--unit", "envoy-go/legs")
        self.assertEqual((code, data["state"]), (1, "refused"))
        self.assertIn("a selected leg has no targets", "\n".join(data["reasons"]))

    def test_multi_leg_unit_rejects_missing_skipped_cancelled_and_failed_legs(self):
        for outcome in ("missing", "skipped", "cancelled", "failure"):
            with self.subTest(outcome=outcome):
                self.write_changes({"envoy-go": {"legs": [1, 2]}})
                outcomes = {"1": "success"} if outcome == "missing" else {"1": "success", "2": outcome}
                self.write_outcomes(outcomes)
                self.write_reached("envoy-go", "legs", 1, ["//pkg/a:a_test"])
                self.write_reached("envoy-go", "legs", 2, ["//pkg/b:b_test"])
                make_bep(self.evidence / "bazel-bep-envoy-go-legs-1", ["//pkg/a:a_test"])
                if outcome != "missing":
                    make_bep(self.evidence / "bazel-bep-envoy-go-legs-2", ["//pkg/b:b_test"])
                code, data = self.evaluate("--unit", "envoy-go/legs")
                self.assertEqual((code, data["state"]), (1, "refused"))
                self.assertIn(f"planned leg 2 ended {outcome}, not success", "\n".join(data["reasons"]))

    def test_empty_selection_and_unselected_unit_cannot_pass(self):
        self.write_changes({"envoy-go": {"legs": []}})
        self.write_outcomes({})
        code, data = self.evaluate("--unit", "envoy-go/legs")
        self.assertEqual((code, data["state"]), (1, "refused"))
        self.assertIn("the planned leg list must be nonempty positive integers", "\n".join(data["reasons"]))

        self.write_changes({"other-job": {"other": [1]}})
        code, data = self.evaluate("--unit", "envoy-go/legs", mode="plan")
        self.assertEqual((code, data["state"]), (3, "absent"))
        self.assertIn("envoy-go/legs was not selected", "\n".join(data["reasons"]))

    def test_truncated_bep_omitted_target_and_tampered_provenance_index_fail(self):
        self.write_changes({"envoy-go": {"legs": [1]}})
        self.write_outcomes({"1": "success"})
        self.write_reached("envoy-go", "legs", 1, ["//pkg/a:a_test", "//pkg/b:b_test"])

        make_bep(self.evidence / "bazel-bep-envoy-go-legs-1", ["//pkg/a:a_test", "//pkg/b:b_test"], last_message=False)
        code, data = self.evaluate("--unit", "envoy-go/legs")
        self.assertEqual((code, data["state"]), (1, "refused"))
        self.assertIn("the BEP stream has no terminal lastMessage", "\n".join(data["reasons"]))

        make_bep(self.evidence / "bazel-bep-envoy-go-legs-1", ["//pkg/a:a_test", "//pkg/b:b_test"], missing_child=True)
        code, data = self.evaluate("--unit", "envoy-go/legs")
        self.assertEqual((code, data["state"]), (1, "refused"))
        self.assertIn("the BEP omits announced terminal evidence", "\n".join(data["reasons"]))

        make_bep(self.evidence / "bazel-bep-envoy-go-legs-1", ["//pkg/a:a_test", "//pkg/b:b_test"], omit_targets=["//pkg/b:b_test"])
        code, data = self.evaluate("--unit", "envoy-go/legs")
        self.assertEqual((code, data["state"]), (1, "refused"))
        self.assertIn("selected targets and terminal test evidence differ", "\n".join(data["reasons"]))

        # Claiming replayed execution as executed fails against raw BEP.
        make_bep(
            self.evidence / "bazel-bep-envoy-go-legs-1", ["//pkg/a:a_test", "//pkg/b:b_test"],
            execution_by_target={"//pkg/a:a_test": "reused-local", "//pkg/b:b_test": "executed"},
            write_index=True,
            index_override=[
                {"id": {"label": "//pkg/a:a_test", "run": 1, "shard": 1, "attempt": 1}, "status": "PASSED", "execution": "executed"},
                {"id": {"label": "//pkg/b:b_test", "run": 1, "shard": 1, "attempt": 1}, "status": "PASSED", "execution": "executed"},
            ],
        )
        code, data = self.evaluate("--unit", "envoy-go/legs")
        self.assertEqual((code, data["state"]), (1, "refused"))
        self.assertIn("provenance index differs from raw BEP", "\n".join(data["reasons"]))

    def test_github_output_reports_plan_and_evaluation_states(self):
        self.write_reached("envoy-go", "legs", 1, ["//pkg/a:a_test"])
        self.write_reached("envoy-go", "legs", 2, ["//pkg/b:b_test"])
        make_bep(self.evidence / "bazel-bep-envoy-go-legs-1", ["//pkg/a:a_test"])
        output = self.root / "github-output"
        one = ("artifact-name=bazel-bep-envoy-go-legs-1", "artifact-pattern=")
        none = ("artifact-name=", "artifact-pattern=")
        for mode, legs, outcome, expected_code, expected_state, artifacts in (
            ("plan", [1], "success", 0, "planned", one),
            ("plan", [1, 2], "success", 0, "planned", ("artifact-name=", "artifact-pattern=bazel-bep-envoy-go-legs-*")),
            ("evaluate", [1], "success", 0, "proven", one),
            ("evaluate", [1], "failure", 1, "refused", one),
            ("plan", None, "success", 3, "absent", none),
            ("evaluate", None, "success", 3, "absent", none),
        ):
            with self.subTest(mode=mode, legs=legs, outcome=outcome):
                self.write_changes({"envoy-go": {"legs": legs}} if legs else {})
                self.write_outcomes({"1": outcome})
                output.write_text("")
                code, data = self.evaluate("--unit", "envoy-go/legs", mode=mode, github_output=output)
                self.assertEqual((code, data["state"]), (expected_code, expected_state))
                if expected_state in ("refused", "absent"):
                    reason = "ended failure, not success" if legs else "envoy-go/legs was not selected"
                    self.assertIn(reason, "\n".join(data["reasons"]))
                self.assertEqual(output.read_text().splitlines(), [f"state={expected_state}", *artifacts])

    def test_lone_artifact_of_two_planned_legs_is_refused(self):
        self.write_changes({"envoy-go": {"legs": [1, 2]}})
        self.write_outcomes({"1": "success", "2": "success"})
        self.write_reached("envoy-go", "legs", 1, ["//pkg/a:a_test"])
        self.write_reached("envoy-go", "legs", 2, ["//pkg/b:b_test"])
        # The pattern download extracts a lone match into the evidence folder itself.
        make_bep(self.evidence, ["//pkg/a:a_test"])
        code, data = self.evaluate("--unit", "envoy-go/legs")
        self.assertEqual((code, data["state"]), (1, "refused"))
        self.assertIn("planned leg 1 has no bazel-bep-envoy-go-legs-1 artifact", "\n".join(data["reasons"]))

    def test_native_openapi_requires_real_execution_over_both_versions(self):
        self.write_changes({})
        self.write_outcomes({"native": "success"})
        # Omitted receipt fails.
        code, data = self.evaluate("--proof", "openapi")
        self.assertEqual((code, data["state"]), (1, "refused"))
        self.assertIn("the native OpenAPI command has no receipt", "\n".join(data["reasons"]))

        # Partial version coverage fails even with exit 0.
        ok = self.make_dispatch("exit 0")
        proc = run_cli("record-openapi", "--receipt", str(self.receipts / "openapi.json"),
                       "--run-id", "100", "--run-attempt", "1", "--", str(ok), "openapi", "--check", "--version", "1")
        self.assertEqual(proc.returncode, 0)
        code, data = self.evaluate("--proof", "openapi")
        self.assertEqual((code, data["state"]), (1, "refused"))
        self.assertIn("did not check both API versions", "\n".join(data["reasons"]))

        # Failing command records its real nonzero exit and fails proof.
        bad = self.make_dispatch("exit 1")
        proc = run_cli("record-openapi", "--receipt", str(self.receipts / "openapi.json"),
                       "--run-id", "100", "--run-attempt", "1", "--", str(bad), "openapi", "--check")
        self.assertEqual(proc.returncode, 1)
        code, data = self.evaluate("--proof", "openapi")
        self.assertEqual((code, data["state"]), (1, "refused"))
        self.assertIn("the native command did not complete successfully", "\n".join(data["reasons"]))

        # Both versions must complete successfully in the matching run and attempt.
        ok = self.make_dispatch("exit 0")
        proc = run_cli("record-openapi", "--receipt", str(self.receipts / "openapi.json"),
                       "--run-id", "100", "--run-attempt", "1", "--", str(ok), "openapi", "--check")
        self.assertEqual(proc.returncode, 0)
        code, data = self.evaluate("--proof", "openapi")
        self.assertEqual((code, data["state"], data["name"]), (0, "proven", "envoy-go-build / unit envoy-go-build/openapi"))
        code, data = self.evaluate("--proof", "openapi", attempt="2")
        self.assertEqual((code, data["state"]), (1, "refused"))
        self.assertIn("the receipt belongs to another run or attempt", "\n".join(data["reasons"]))
        code, data = self.evaluate("--proof", "openapi", run_id="101")
        self.assertEqual((code, data["state"]), (1, "refused"))
        self.assertIn("the receipt belongs to another run or attempt", "\n".join(data["reasons"]))

        # A later producer-job failure does not invalidate a completed command.
        for outcomes in ({"native": "failure"}, {}):
            with self.subTest(outcomes=outcomes):
                self.write_outcomes(outcomes)
                code, data = self.evaluate("--proof", "openapi")
                self.assertEqual((code, data["state"]), (0, "proven"))

        # An unfinished, skipped or wrong command cannot use the successful receipt's other fields.
        receipt = self.receipts / "openapi.json"
        completed = json.loads(receipt.read_text())
        for fields, reason in (
            ({"state": "started", "exit_code": None}, "the native command did not complete successfully"),
            ({"state": "started", "exit_code": 0}, "the native command did not complete successfully"),
            ({"state": "skipped", "exit_code": None}, "the native command did not complete successfully"),
            ({"exit_code": None}, "the native command did not complete successfully"),
            ({"argv": [str(ok), "version", "--check"]}, "did not execute the dispatch binary's openapi command"),
            ({"argv": [str(ok), "openapi", "--version", "1"]}, "not openapi --check over committed entries"),
            ({"versions": [1]}, "version coverage differs from the recorded command"),
        ):
            with self.subTest(fields=fields):
                receipt.write_text(json.dumps({**completed, **fields}) + "\n")
                code, data = self.evaluate("--proof", "openapi")
                self.assertEqual((code, data["state"]), (1, "refused"))
                self.assertIn(reason, "\n".join(data["reasons"]))

    def seed_component_run(self, *, reached_targets=(GCP, PROVIDER), b_targets=(GCP, PROVIDER),
                           gcp_cases=None, provider_cases=None, options=(),
                           gcp_skipped=(), provider_skipped=(), whole=False):
        self.write_changes({"envoy-infra-build": {"envoy-infra-build": [1]}})
        self.write_outcomes({"1": "success"})
        body = ["whole", "//packages/envoy/infra/...", "-//packages/envoy/infra/scripts:all"] if whole else list(reached_targets)
        self.write_reached("envoy-infra-build", "envoy-infra-build", 1, body)
        xml = {}
        if GCP in b_targets:
            xml[GCP] = (evaluator.COMPONENT_CASES[GCP] if gcp_cases is None else gcp_cases, (), gcp_skipped)
        if PROVIDER in b_targets:
            xml[PROVIDER] = (evaluator.COMPONENT_CASES[PROVIDER] if provider_cases is None else provider_cases, (), provider_skipped)
        make_bep(
            self.evidence / "bazel-bep-envoy-infra-build-envoy-infra-build-1",
            list(b_targets),
            execution_by_target={GCP: "executed", PROVIDER: "reused-local"},
            options=options,
            xml_by_target=xml,
            write_index=True,
        )

    def test_component_proof_passes_complete_coverage_and_blocks_partial_assertions(self):
        self.seed_component_run()
        code, data = self.evaluate("--proof", "component-inputs")
        self.assertEqual((code, data["state"], data["name"]),
                         (0, "proven", "envoy-infra-build / unit envoy-infra-build/component-inputs"))

        # Whole-unit mode still verifies both targets and complete assertions.
        self.seed_component_run(whole=True)
        self.assertEqual(self.evaluate("--proof", "component-inputs")[0], 0)

        # Missing custom-audience assertion fails.
        without_audience = tuple(c for c in evaluator.COMPONENT_CASES[GCP] if c != "TestDispatchProjectsTheTokenForTheGivenAudience")
        self.seed_component_run(gcp_cases=without_audience)
        code, data = self.evaluate("--proof", "component-inputs")
        self.assertEqual((code, data["state"]), (1, "refused"))
        self.assertIn("missing passing assertions: TestDispatchProjectsTheTokenForTheGivenAudience",
                      "\n".join(data["reasons"]))

        # Test-name filters fail even with complete assertion reports.
        for option in (
            {"optionName": "test_filter", "optionValue": "^TestProductionRender$"},
            {"optionName": "test_arg", "optionValue": "-test.run=^TestProductionRender$"},
        ):
            with self.subTest(option=option):
                self.seed_component_run(options=[option])
                code, data = self.evaluate("--proof", "component-inputs")
                self.assertEqual((code, data["state"]), (1, "refused"))
                self.assertIn("uses a test-name filter instead of the complete assertions",
                              "\n".join(data["reasons"]))

        # PRODUCTION_RENDER_OUT disables golden comparison and fails.
        self.seed_component_run(options=[{"optionName": "test_env", "optionValue": "PRODUCTION_RENDER_OUT=/output"}])
        code, data = self.evaluate("--proof", "component-inputs")
        self.assertEqual((code, data["state"]), (1, "refused"))
        self.assertIn("PRODUCTION_RENDER_OUT disables golden comparison", "\n".join(data["reasons"]))

        # Skipped required assertion fails.
        self.seed_component_run(provider_skipped=("TestSchemaServesTheDispatchComponentWithItsSecrets",),
                                provider_cases=("TestConstructRefusesAFractionInEveryIntegerInput",))
        code, data = self.evaluate("--proof", "component-inputs")
        self.assertEqual((code, data["state"]), (1, "refused"))
        self.assertIn("a required assertion was skipped or failed", "\n".join(data["reasons"]))

    def test_unrelated_or_neighboring_component_selection_is_absent_not_red_ci(self):
        # Legitimate partial selection touching only render_test or only one of G/P is absent (exit 3), not proven.
        for subset in (
            ["//packages/envoy/infra/render:render_test"],
            [GCP],
            [PROVIDER],
        ):
            with self.subTest(subset=subset):
                self.seed_component_run(reached_targets=subset, b_targets=subset)
                plan_code, plan_data = self.evaluate("--proof", "component-inputs", mode="plan")
                eval_code, eval_data = self.evaluate("--proof", "component-inputs", mode="evaluate")
                self.assertEqual((plan_code, plan_data["state"]), (3, "absent"))
                self.assertEqual((eval_code, eval_data["state"]), (3, "absent"))
                self.assertIn("not selected for complete component coverage", "\n".join(plan_data["reasons"]))
                self.assertIn("not selected for complete component coverage", "\n".join(eval_data["reasons"]))

        # Planned whole coverage that omits P from execution is refused, not absent.
        self.seed_component_run(whole=True, b_targets=(GCP,))
        code, data = self.evaluate("--proof", "component-inputs")
        self.assertEqual((code, data["state"]), (1, "refused"))
        self.assertIn("a required component target was planned but omitted from execution", "\n".join(data["reasons"]))


if __name__ == "__main__":
    unittest.main()
