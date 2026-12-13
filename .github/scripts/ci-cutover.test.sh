#!/usr/bin/env bash
set -euo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
PYTHONDONTWRITEBYTECODE=1 python3 - "$script_dir" <<'PY'
import copy
from pathlib import Path
import re
import sys
import unittest

import yaml

scripts = Path(sys.argv[1])
sys.path.insert(0, str(scripts))
from workflow_expressions import Evaluator, Skipped, expression_of, runs

workflow = yaml.safe_load((scripts.parent / "workflows/ci.yaml").read_text())
status_call = re.compile(r"\b(success|failure|always|cancelled)\s*\(", re.I)


def outcomes(document, event, attempt="1", changes_failure=False, staging=False):
    jobs = document["jobs"]
    results = {}
    triggers = document.get("on", document.get(True)) or {}
    declared = (triggers.get("workflow_dispatch") or {}).get("inputs") or {}
    inputs = {name: spec.get("default", False if spec.get("type") == "boolean" else "")
              for name, spec in declared.items()}
    if staging:
        inputs["merge-bot-staging"] = "true"
    output_names = (jobs["changes"].get("outputs") or {}).keys()
    for name, job in jobs.items():
        needs = job.get("needs") or []
        needs = [needs] if isinstance(needs, str) else needs
        dependencies = [results[need]["result"] for need in needs]
        context = {
            "github": {"event_name": event, "run_attempt": attempt,
                       "event": {"pull_request": {"draft": False if event == "pull_request" else None}}},
            "needs": results,
            "inputs": inputs,
        }
        condition = str(job.get("if") or "")
        condition = expression_of(condition) or condition
        evaluator = Evaluator(context, failure="failure" in dependencies)
        evaluator.status["success"] = all(value == "success" for value in dependencies)
        starts = (bool(status_call.search(condition)) or evaluator.status["success"]) and runs(job, evaluator, name)
        result = "skipped" if not starts else "failure" if name == "changes" and changes_failure else "success"
        outputs = {key: "true" for key in output_names} if name == "changes" and result == "success" else Skipped()
        results[name] = {"result": result, "outputs": outputs}
    return {name for name, result in results.items() if result["result"] != "skipped"}


class Cutover(unittest.TestCase):
    def test_merge_group_runs_only_checks_and_canceller(self):
        self.assertEqual(outcomes(workflow, "merge_group"), {"pr-title", "private-names", "cancel-started"})
        self.assertEqual(outcomes(workflow, "merge_group", "2"), {"pr-title"})

    def test_normal_and_failed_planner_paths_keep_running(self):
        for event in ("pull_request", "workflow_dispatch"):
            for failed in (False, True):
                begun = outcomes(workflow, event, changes_failure=failed)
                self.assertTrue({"changes", "lint", "priority-conflicts", "typecheck", "test", "ci-ok"} <= begun)

    def test_staging_dispatch_keeps_group_work(self):
        begun = outcomes(workflow, "workflow_dispatch", staging=True)
        self.assertTrue({"changes", "lint", "priority-conflicts", "worker-image", "private-names", "ci-ok"} <= begun)
        self.assertNotIn("cancel-started", begun)

    def test_group_controls_detect_missing_gates(self):
        for name in ("changes", "lint", "priority-conflicts", "typecheck", "ci-ok"):
            broken = copy.deepcopy(workflow)
            broken["jobs"][name]["if"] = "${{ !cancelled() }}"
            self.assertNotEqual(outcomes(broken, "merge_group"), {"pr-title", "private-names", "cancel-started"}, name)


unittest.main(argv=[sys.argv[0]], verbosity=2)
PY
