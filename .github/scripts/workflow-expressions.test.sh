#!/usr/bin/env bash
# Retained expression/matrix reader regressions and real ci.yaml workflow-field behaviors
# (concurrency, scope step refusals/admission, specialized outputs, and base/MIGRATION_BASE handoff)
# evaluated directly through workflow_expressions.py over actual .github/workflows/ci.yaml, and
# release.yaml's floor-gated publication conditions.
set -euo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
PYTHONDONTWRITEBYTECODE=1 python3 - "$script_dir" <<'PY'
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
import yaml

sys.path.insert(0, sys.argv[1])
from workflow_expressions import (Evaluator, Refused, Skipped, Succeeded, Unknown, evaluated_env, input_enabled,
                                  interpolate, matrix_rows, resolved_matrix, runs, text_of, truthy)

SCRIPTS = Path(sys.argv[1])
REPO = SCRIPTS.parent.parent
CI_PATH = REPO / ".github/workflows/ci.yaml"
CI_TEXT = CI_PATH.read_text()
CI_DOC = yaml.safe_load(CI_TEXT)

OLD_SHA = "1111111111111111111111111111111111111111"
NEW_SHA = "2222222222222222222222222222222222222222"
MERGE_BASE = "3333333333333333333333333333333333333333"
EVENT_BASE = "4444444444444444444444444444444444444444"
NAMED_BASE = "5555555555555555555555555555555555555555"
GROUP_AHEAD = "6666666666666666666666666666666666666666"


def mutate_ci(*replacements):
    text = CI_TEXT
    for old, new in replacements:
        if text.count(old) != 1:
            raise AssertionError(f"expected one match for {old!r}, found {text.count(old)}")
        text = text.replace(old, new, 1)
    return yaml.safe_load(text)


def dispatch_inputs(document, event, given=None):
    triggers = document.get("on", document.get(True)) or {}
    declared = ((triggers.get("workflow_dispatch") if isinstance(triggers, dict) else None) or {}).get("inputs") or {}
    if event != "workflow_dispatch":
        return {str(name): None for name in declared}
    defaults = {"boolean": False, "number": 0, "string": "", "choice": ""}
    values = {str(name): (spec or {}).get("default", defaults.get((spec or {}).get("type"), ""))
              for name, spec in declared.items()}
    if given:
        values.update(given)
    return values


def make_context(document, event, *, ref=None, sha=OLD_SHA, run_id="46000000001", pr_number=1,
                 pull_base=EVENT_BASE, group_base=GROUP_AHEAD, inputs=None, steps=None):
    if ref is None:
        ref = {"pull_request": f"refs/pull/{pr_number}/merge",
               "merge_group": f"refs/heads/gh-readonly-queue/main/pr-{pr_number}-{sha}",
               "schedule": "refs/heads/main",
               "workflow_dispatch": "refs/heads/main"}[event]
    return {
        "github": {
            "event_name": event,
            "ref": ref,
            "sha": sha,
            "run_id": str(run_id),
            "run_attempt": "1",
            "event": {
                "pull_request": {"number": pr_number, "draft": False, "base": {"sha": pull_base}},
                "merge_group": {"base_sha": group_base},
            },
        },
        "inputs": dispatch_inputs(document, event, inputs),
        "steps": steps or {},
    }


def eval_concurrency(document, event, **kwargs):
    evaluator = Evaluator(make_context(document, event, **kwargs))
    concurrency = document["concurrency"]
    group = interpolate(concurrency["group"], evaluator)
    cancel = truthy(interpolate(concurrency["cancel-in-progress"], evaluator))
    return group, cancel


def parse_github_output(path):
    outputs = {}
    if path.exists():
        for line in path.read_text().splitlines():
            if "=" in line:
                key, value = line.split("=", 1)
                outputs[key] = value
    return outputs


def run_changes_prefix(document, event, *, base_sha=MERGE_BASE, select_outputs=None, **kwargs):
    """Execute ci.yaml's actual ref and scope shell steps in workflow order and evaluate base,
    select env, and changes outputs through workflow_expressions.Evaluator."""
    changes = document["jobs"]["changes"]
    step_list = changes["steps"]
    steps_ctx = {step["id"]: Skipped() for step in step_list if step.get("id")}
    ctx = make_context(document, event, steps=steps_ctx, **kwargs)
    base_ran = False
    base_env = None
    select_env = None

    with tempfile.TemporaryDirectory() as tmp:
        tmp_path = Path(tmp)
        for step in step_list:
            step_id = step.get("id")
            evaluator = Evaluator(ctx)
            if not runs(step, evaluator, f"changes step {step.get('name', step_id)}"):
                if step_id:
                    steps_ctx[step_id] = Skipped()
                continue
            if step_id in ("ref", "scope"):
                out_file = tmp_path / f"{step_id}.out"
                out_file.write_text("")
                env = {
                    "PATH": os.environ.get("PATH", "/usr/bin:/bin"),
                    "GITHUB_EVENT_NAME": ctx["github"]["event_name"],
                    "GITHUB_REF": ctx["github"]["ref"],
                    "GITHUB_SHA": ctx["github"]["sha"],
                    "GITHUB_OUTPUT": str(out_file),
                }
                env.update(evaluated_env(step, evaluator))
                proc = subprocess.run(["bash", "-c", step["run"]], env=env, capture_output=True, text=True)
                if proc.returncode != 0:
                    return {"refused": True, "step": step_id, "returncode": proc.returncode,
                            "stderr": proc.stderr, "stdout": proc.stdout}
                steps_ctx[step_id] = {"outcome": "success", "outputs": parse_github_output(out_file)}
            elif step_id == "base":
                base_ran = True
                base_env = evaluated_env(step, evaluator)
                steps_ctx["base"] = {"outcome": "success", "outputs": {"sha": base_sha}}
            elif step_id == "select":
                select_env = evaluated_env(step, evaluator)
                steps_ctx["select"] = {"outcome": "success", "outputs": dict(select_outputs or {})}

    outputs = {}
    final_eval = Evaluator(ctx)
    for name in changes["outputs"]:
        outputs[name] = interpolate(changes["outputs"][name], final_eval)
    return {
        "refused": False,
        "steps": steps_ctx,
        "base_ran": base_ran,
        "base_env": base_env,
        "select_env": select_env,
        "outputs": outputs,
    }


def clean_git_env(home_dir):
    env = {k: v for k, v in os.environ.items()
           if not k.startswith(("GIT_", "LEGION_", "OMP_")) and k != "MIGRATION_BASE"}
    env.update({
        "HOME": str(home_dir),
        "GIT_CONFIG_NOSYSTEM": "1",
        "GIT_CONFIG_GLOBAL": "/dev/null",
        "GIT_AUTHOR_NAME": "Test",
        "GIT_AUTHOR_EMAIL": "test@example.invalid",
        "GIT_COMMITTER_NAME": "Test",
        "GIT_COMMITTER_EMAIL": "test@example.invalid",
    })
    return env


class Expressions(unittest.TestCase):
    def test_real_go_event_environment(self):
        action = yaml.safe_load((REPO / ".github/actions/bazel-test/action.yml").read_text())
        step = next(step for step in action["runs"]["steps"]
                    if step.get("name") == "Keep each Go test target's test2json events")
        evaluator = Evaluator({"runner": {"temp": "/runner/temp"},
                               "inputs": {"job": "daemon-go", "unit": "legs", "leg": "2"}})
        self.assertEqual(evaluated_env(step, evaluator),
                         {"LEG": "2", "OUT": "/runner/temp/bazel-test/daemon-go-legs-2", "UNIT": "legs"})

    def test_interpolation_preserves_native_types(self):
        evaluator = Evaluator({})
        for expression, expected in [("${{ false }}", False), ("${{ 2.5 }}", 2.5),
                                     ("${{ null }}", None), ("${{ fromJSON('[1,2]') }}", [1, 2]),
                                     ('''${{ fromJSON('{"legs":[1,2]}') }}''', {"legs": [1, 2]})]:
            self.assertEqual(interpolate(expression, evaluator), expected)
        self.assertEqual(interpolate("${{ false }}${{ 0 }}${{ null }}", evaluator), "false0")
        self.assertEqual(interpolate("before-${{ 'a}}''b' }}-${{ true }}-after", evaluator), "before-a}}'b-true-after")
        self.assertEqual(interpolate("literal }} text", evaluator), "literal }} text")
        self.assertEqual(interpolate("${{ 'left}}''${{right' }}", evaluator), "left}}'${{right")
        with self.assertRaises(Refused):
            interpolate("prefix-${{ 'not closed }}", evaluator)

    def test_format_and_primitive_comparison(self):
        evaluator = Evaluator({"github": {"event_name": "schedule"}})
        self.assertEqual(evaluator.evaluate("format('{{{0}}}-{1}-{0}', github.event_name, 2)"),
                         "{schedule}-2-schedule")
        self.assertTrue(evaluator.evaluate("'TRUE' == 'true'"))
        self.assertTrue(evaluator.evaluate("'1' == 1"))
        self.assertFalse(evaluator.evaluate("fromJSON('[]') == fromJSON('[]')"))
        for expression in ("format('{0}-{1}', github.event_name)", "format('{', 1)", "fromJSON('not-json')"):
            with self.assertRaises(Refused):
                evaluator.evaluate(expression)

    def test_matrix_and_cache_switch_values(self):
        evaluator = Evaluator({"matrix": {"job": "lint", "leg": 2}})
        self.assertEqual(interpolate("${{ matrix.job }}-${{ matrix.leg }}", evaluator), "lint-2")
        self.assertEqual([input_enabled(value) for value in
                          (False, "false", "FALSE", True, "true", "", None, " false ")],
                         [False, False, False, True, True, True, True, True])
        self.assertTrue(input_enabled())
        rows = matrix_rows({"os": ["linux", "mac"], "leg": [1, 2]},
                           excludes=[{"os": "mac", "leg": 2}])
        self.assertEqual(rows, [{"os": "linux", "leg": 1}, {"os": "linux", "leg": 2},
                                {"os": "mac", "leg": 1}])

    def test_unresolved_matrix_is_not_empty_selection(self):
        rows, unresolved = resolved_matrix({"leg": "${{ inputs.unknown }}"}, Evaluator({"inputs": {"unknown": Unknown("runtime")}}))
        self.assertTrue(unresolved)
        self.assertTrue(rows)
        self.assertTrue(any(isinstance(value, Unknown) for row in rows for value in row.values()))
        with self.assertRaises(Refused):
            Evaluator({}).evaluate("unmodelled.context")


class RealCiWorkflowBehaviors(unittest.TestCase):
    def test_ci_concurrency_by_event_and_broken_copy_controls(self):
        self.assertEqual(eval_concurrency(CI_DOC, "pull_request", pr_number=42), ("ci-42", True))
        self.assertEqual(eval_concurrency(CI_DOC, "merge_group", sha=OLD_SHA), (f"ci-{OLD_SHA}", False))
        self.assertEqual(eval_concurrency(CI_DOC, "workflow_dispatch", ref="refs/heads/main", sha=OLD_SHA),
                         (f"ci-{OLD_SHA}", False))
        self.assertEqual(eval_concurrency(CI_DOC, "workflow_dispatch", ref="refs/heads/main", sha=NEW_SHA),
                         (f"ci-{NEW_SHA}", False))
        # GitHub expression comparison is case-insensitive on refs/heads/Main.
        self.assertEqual(eval_concurrency(CI_DOC, "workflow_dispatch", ref="refs/heads/Main", sha=OLD_SHA),
                         (f"ci-{OLD_SHA}", False))
        self.assertEqual(eval_concurrency(CI_DOC, "workflow_dispatch", ref="refs/heads/feature", sha=OLD_SHA),
                         ("ci-refs/heads/feature", True))
        self.assertEqual(eval_concurrency(CI_DOC, "workflow_dispatch", ref="refs/heads/feature", sha=NEW_SHA),
                         ("ci-refs/heads/feature", True))
        self.assertEqual(eval_concurrency(CI_DOC, "workflow_dispatch", ref="refs/heads/other", sha=OLD_SHA),
                         ("ci-refs/heads/other", True))
        self.assertEqual(eval_concurrency(CI_DOC, "workflow_dispatch", ref="refs/tags/v1", sha=OLD_SHA),
                         ("ci-refs/tags/v1", True))
        self.assertEqual(eval_concurrency(CI_DOC, "workflow_dispatch", ref="refs/heads/feature",
                                          sha=OLD_SHA, run_id="7654321", inputs={"formal-models-deep": True}),
                         ("ci-formal-models-deep-7654321", False))
        self.assertEqual(eval_concurrency(CI_DOC, "schedule", sha=OLD_SHA, run_id="46000000001"),
                         ("ci-schedule-46000000001", False))
        self.assertEqual(eval_concurrency(CI_DOC, "schedule", sha=OLD_SHA, run_id="46000000002"),
                         ("ci-schedule-46000000002", False))
        for ref in ("refs/tags/legion-envoy-v1.2.3", "refs/heads/feature"):
            self.assertEqual(eval_concurrency(CI_DOC, "workflow_dispatch", ref=ref, sha=OLD_SHA,
                                              inputs={"two-builds-previous": ""}),
                             (f"ci-{ref}", True))
            for sha in (OLD_SHA, NEW_SHA):
                self.assertEqual(eval_concurrency(CI_DOC, "workflow_dispatch", ref=ref, sha=sha,
                                                  inputs={"two-builds-previous": OLD_SHA}),
                                 (f"ci-{ref}-{OLD_SHA}", True))
            self.assertEqual(eval_concurrency(CI_DOC, "workflow_dispatch", ref=ref, sha=OLD_SHA,
                                              inputs={"two-builds-previous": NEW_SHA}),
                             (f"ci-{ref}-{NEW_SHA}", True))
        self.assertEqual(eval_concurrency(CI_DOC, "workflow_dispatch", ref="refs/heads/main", sha=OLD_SHA,
                                          inputs={"two-builds-previous": NEW_SHA}),
                         (f"ci-{OLD_SHA}-{NEW_SHA}", False))

        # Negative broken-copy controls against real ci.yaml concurrency expressions.
        no_prev = mutate_ci(("}}${{ inputs.two-builds-previous && '-' || '' }}${{ inputs.two-builds-previous }}", "}}"))
        self.assertEqual(eval_concurrency(no_prev, "workflow_dispatch", ref="refs/tags/legion-envoy-v1.2.3",
                                          inputs={"two-builds-previous": NEW_SHA}),
                         ("ci-refs/tags/legion-envoy-v1.2.3", True))
        no_dispatch = mutate_ci(("github.event_name == 'workflow_dispatch' && github.ref != 'refs/heads/main' && github.ref || ", ""))
        self.assertEqual(eval_concurrency(no_dispatch, "workflow_dispatch", ref="refs/heads/feature", sha=OLD_SHA)[0],
                         f"ci-{OLD_SHA}")
        no_schedule = mutate_ci(("github.event_name == 'schedule' && format('schedule-{0}', github.run_id) || ", ""))
        self.assertEqual(eval_concurrency(no_schedule, "schedule", sha=OLD_SHA, run_id="46000000001"),
                         (f"ci-{OLD_SHA}", False))

    def test_scope_step_admission_refusals_and_broken_copy_controls(self):
        all_false = {"dispatch_two_builds": "false", "dispatch_two_builds_go": "false", "formal_models": "false"}
        empty_scope = {"two_builds_alone": "", "formal_models_deep": ""}
        # A dispatch of main names the commit main pointed at before the push it tests.
        on_main = run_changes_prefix(CI_DOC, "workflow_dispatch", ref="refs/heads/main",
                                     inputs={"migration-base": NAMED_BASE}, select_outputs=all_false)
        self.assertFalse(on_main["refused"])
        self.assertEqual(on_main["steps"]["scope"]["outputs"], empty_scope)
        self.assertEqual(on_main["outputs"]["ref_is_main"], "true")
        self.assertEqual(on_main["outputs"]["pull_request"], "")
        self.assertEqual(on_main["outputs"]["test"], "true")
        # Without it the scope step refuses the run, naming the input, before the base step runs.
        main_missing = run_changes_prefix(CI_DOC, "workflow_dispatch", ref="refs/heads/main")
        self.assertTrue(main_missing["refused"])
        self.assertEqual(main_missing["step"], "scope")
        self.assertIn("::error::a dispatch of main must name migration-base", main_missing["stderr"])

        on_schedule = run_changes_prefix(CI_DOC, "schedule", select_outputs=all_false)
        self.assertFalse(on_schedule["refused"])
        self.assertEqual(on_schedule["steps"]["scope"]["outputs"], empty_scope)
        self.assertEqual(on_schedule["outputs"]["ref_is_main"], "true")
        self.assertEqual(on_schedule["outputs"]["envoy_go"], "true")

        for ref, inputs in (("refs/heads/feature", None), ("refs/heads/feature", {"every-job": True}),
                            ("refs/tags/main", None), ("refs/tags/v1", None)):
            ordinary = run_changes_prefix(CI_DOC, "workflow_dispatch", ref=ref, inputs=inputs, select_outputs=all_false)
            self.assertFalse(ordinary["refused"], (ref, inputs))
            self.assertEqual(ordinary["steps"]["scope"]["outputs"], empty_scope, (ref, inputs))
            self.assertEqual(ordinary["outputs"]["ref_is_main"], "false")

        on_pr = run_changes_prefix(CI_DOC, "pull_request", select_outputs=all_false)
        self.assertEqual(on_pr["steps"]["scope"]["outputs"], empty_scope)
        self.assertEqual(on_pr["outputs"]["pull_request"], "true")
        self.assertEqual(on_pr["outputs"]["envoy_go_race_docs"], "true")

        # Specialized two-builds-previous mode on tag and branch suppresses native fallbacks and turns on both two-build outputs.
        for ref in ("refs/tags/legion-envoy-v1.2.3", "refs/heads/feature"):
            two = run_changes_prefix(CI_DOC, "workflow_dispatch", ref=ref,
                                     inputs={"two-builds-previous": OLD_SHA}, select_outputs=all_false)
            self.assertFalse(two["refused"])
            self.assertEqual(two["steps"]["scope"]["outputs"], {"two_builds_alone": "true", "formal_models_deep": ""})
            self.assertEqual(two["outputs"]["dispatch_two_builds"], "true")
            self.assertEqual(two["outputs"]["dispatch_two_builds_go"], "true")
            for native in ("test", "envoy_go", "envoy_go_race_docs"):
                self.assertEqual(two["outputs"][native], "false")
            self.assertTrue(two["base_ran"])
        # Empty two-builds-previous on a tag stays an ordinary tag dispatch.
        empty_two = run_changes_prefix(CI_DOC, "workflow_dispatch", ref="refs/tags/v1",
                                       inputs={"two-builds-previous": ""}, select_outputs=all_false)
        self.assertEqual(empty_two["steps"]["scope"]["outputs"], empty_scope)
        # Refused combinations for two-builds-previous.
        for ref, inputs in (("refs/heads/main", {"two-builds-previous": OLD_SHA, "migration-base": NAMED_BASE}),
                            ("refs/heads/feature", {"two-builds-previous": OLD_SHA, "every-job": True})):
            refused = run_changes_prefix(CI_DOC, "workflow_dispatch", ref=ref, inputs=inputs)
            self.assertTrue(refused["refused"])
            self.assertEqual(refused["step"], "scope")
            self.assertIn("::error::two-builds-previous runs the two-build job alone", refused["stderr"])

        # Specialized formal-models-deep mode on branch and main skips base (so main needs no
        # migration-base), suppresses native fallbacks, turns on formal_models.
        for ref in ("refs/heads/feature", "refs/heads/main"):
            deep = run_changes_prefix(CI_DOC, "workflow_dispatch", ref=ref,
                                      inputs={"formal-models-deep": True}, select_outputs=all_false)
            self.assertFalse(deep["refused"])
            self.assertEqual(deep["steps"]["scope"]["outputs"], {"two_builds_alone": "", "formal_models_deep": "true"})
            self.assertFalse(deep["base_ran"])
            self.assertEqual(deep["select_env"]["BASE"], "")
            self.assertEqual(deep["outputs"]["formal_models"], "true")
            for native in ("test", "envoy_go", "envoy_go_race_docs"):
                self.assertEqual(deep["outputs"][native], "false")
        # Refused combinations for formal-models-deep.
        for ref, inputs in (("refs/tags/v1", {"formal-models-deep": True}),
                            ("refs/heads/feature", {"formal-models-deep": True, "every-job": True}),
                            ("refs/heads/feature", {"formal-models-deep": True, "two-builds-previous": OLD_SHA})):
            refused = run_changes_prefix(CI_DOC, "workflow_dispatch", ref=ref, inputs=inputs)
            self.assertTrue(refused["refused"])
            self.assertEqual(refused["step"], "scope")
            self.assertIn("::error::formal-models-deep runs alone", refused["stderr"])

        # Negative broken-copy controls against the real scope step and specialized outputs.
        no_refusal = mutate_ci(('[ "$IS_MAIN" = true ] && [ -z "$d" ] && [ -z "$MIGRATION_BASE" ]', 'false'))
        self.assertFalse(run_changes_prefix(no_refusal, "workflow_dispatch", ref="refs/heads/main")["refused"])
        no_input = yaml.safe_load(CI_TEXT)
        scope = next(step for step in no_input["jobs"]["changes"]["steps"] if step.get("id") == "scope")
        del scope["env"]["MIGRATION_BASE"]
        self.assertTrue(run_changes_prefix(no_input, "workflow_dispatch", ref="refs/heads/main",
                                           inputs={"migration-base": NAMED_BASE})["refused"])
        deep_refused = mutate_ci(('[ "$IS_MAIN" = true ] && [ -z "$d" ] && [ -z "$MIGRATION_BASE" ]',
                                  '[ "$IS_MAIN" = true ] && [ -z "$MIGRATION_BASE" ]'))
        self.assertTrue(run_changes_prefix(deep_refused, "workflow_dispatch", ref="refs/heads/main",
                                           inputs={"formal-models-deep": True})["refused"])
        branch_refused = mutate_ci(('[ "$IS_MAIN" = true ] && [ -z "$d" ] && [ -z "$MIGRATION_BASE" ]',
                                    '[ -z "$d" ] && [ -z "$MIGRATION_BASE" ]'))
        self.assertTrue(run_changes_prefix(branch_refused, "workflow_dispatch", ref="refs/heads/feature")["refused"])
        two_writes_false = mutate_ci(('[ -n "$TWO_BUILDS_PREVIOUS" ] && t=true || t=', '[ -n "$TWO_BUILDS_PREVIOUS" ] && t=true || t=false'))
        self.assertEqual(run_changes_prefix(two_writes_false, "pull_request", select_outputs=all_false)["outputs"]["test"], "false")
        no_go_term = mutate_ci(("steps.scope.outputs.two_builds_alone && 'true' || steps.select.outputs.dispatch_two_builds_go",
                                "steps.select.outputs.dispatch_two_builds_go"))
        self.assertEqual(run_changes_prefix(no_go_term, "workflow_dispatch", ref="refs/tags/legion-envoy-v1.2.3",
                                            inputs={"two-builds-previous": OLD_SHA}, select_outputs=all_false)["outputs"]["dispatch_two_builds_go"], "false")

    def test_omp_payload_root_admission_and_verdict_identity(self):
        raw = dict.fromkeys(CI_DOC["jobs"]["changes"]["outputs"], "false")
        raw.update(held_back="{}", pull_request_legs="{}", bazel_units="{}", planner_failed="false")
        proof = {"download-retry": True, "download-retry-scope": "omp-payload"}
        for ref in ("refs/heads/feature", "refs/heads/main", "refs/tags/v1"):
            given = dict(proof, **{"migration-base": NAMED_BASE}) if ref == "refs/heads/main" else proof
            prefix = run_changes_prefix(CI_DOC, "workflow_dispatch", ref=ref, inputs=given, select_outputs=raw)
            self.assertFalse(prefix["refused"])
            self.assertEqual(prefix["steps"]["scope"]["outputs"],
                             {"two_builds_alone": "", "formal_models_deep": "", "omp_payload": "true"})
            self.assertTrue(prefix["base_ran"])
            for native in ("test", "envoy_go", "envoy_go_race_docs"):
                self.assertEqual(prefix["outputs"][native], "false")
            ctx = make_context(CI_DOC, "workflow_dispatch", ref=ref, inputs=given)
            ctx["needs"] = {"changes": {"result": "success", "outputs": prefix["outputs"]}}
            ctx["steps"] = {"verdict": {"outcome": "success"}}
            admitted = {name for name, job in CI_DOC["jobs"].items() if runs(job, Evaluator(ctx), name)}
            self.assertEqual(admitted, {"changes", "download-retry", "ci-ok"})
            verdict = CI_DOC["jobs"]["ci-ok"]
            self.assertEqual(interpolate(verdict["name"], Evaluator(ctx)), "ci-ok (dispatch)")
            reconcile = next(step for step in verdict["steps"]
                             if step.get("name") == "Set every other ci-ok on this head to this job's conclusion")
            self.assertFalse(runs(reconcile, Evaluator(ctx), "scoped reconcile"))
            # Failed planning must fail the verdict, not start native fail-open populations.
            ctx["needs"]["changes"]["result"] = "failure"
            self.assertFalse(any(runs(CI_DOC["jobs"][name], Evaluator(ctx, failure=True), name)
                                 for name in ("test", "envoy-go", "envoy-go-race-docs", "lint",
                                              "priority-conflicts", "browser-image",
                                              "pgvector-textsearch-image", "typecheck")))

        for extra in ({"every-job": True}, {"two-builds-previous": OLD_SHA}, {"formal-models-deep": True}):
            refused = run_changes_prefix(CI_DOC, "workflow_dispatch", ref="refs/heads/feature",
                                         inputs={**proof, **extra})
            self.assertTrue(refused["refused"])
            self.assertEqual(refused["step"], "scope")
            self.assertIn("::error::omp-payload runs its download-retry proof alone", refused["stderr"])

        # Scope alone is not a proof invocation and does not suppress ordinary native CI.
        for enabled in (False, None):
            given = {"download-retry-scope": "omp-payload"}
            if enabled is not None:
                given["download-retry"] = enabled
            prefix = run_changes_prefix(CI_DOC, "workflow_dispatch", ref="refs/heads/feature",
                                        inputs=given, select_outputs=raw)
            self.assertFalse(prefix["refused"])
            self.assertEqual(prefix["outputs"]["download_retry"], "false")
            self.assertEqual(prefix["outputs"]["test"], "true")

    def test_omp_payload_child_steps_and_image_jobs(self):
        child = yaml.safe_load((REPO / ".github/workflows/ci-job-download-retry.yaml").read_text())
        prefix = run_changes_prefix(CI_DOC, "workflow_dispatch", ref="refs/heads/feature",
                                    inputs={"download-retry": True, "download-retry-scope": "omp-payload"})
        ctx = make_context(CI_DOC, "workflow_dispatch", ref="refs/heads/feature",
                           inputs={"download-retry": True, "download-retry-scope": "omp-payload"})
        ctx["needs"] = {"changes": {"result": "success", "outputs": prefix["outputs"]}}
        from workflow_expressions import workflow_inputs
        passed = workflow_inputs(child, CI_DOC["jobs"]["download-retry"]["with"], ctx)
        evaluator = Evaluator({"inputs": passed})
        self.assertEqual({name for name, job in child["jobs"].items() if runs(job, evaluator, name)},
                         {"download-retry", "download-retry-images", "download-retry-images-apk",
                          "download-retry-images-worker"})
        sites = child["jobs"]["download-retry"]["steps"]
        selected = [step for step in sites if runs(step, evaluator, "sites step")]
        self.assertEqual([step["id"] for step in selected if "id" in step],
                         ["recover-omp-github-proxy", "recover-omp-github", "report-recover-omp-github",
                          "recover-omp-assets-proxy", "recover-omp-assets", "report-recover-omp-assets",
                          "recover-go-index-proxy", "recover-go-index", "report-recover-go-index",
                          "recover-go-zips-proxy", "recover-go-zips", "report-recover-go-zips"])
        self.assertEqual([step.get("name", step.get("uses")) for step in selected if "id" not in step],
                         ["Clear the proxy bypass this runner image may carry",
                          next(step["uses"] for step in sites if str(step.get("uses", "")).startswith("actions/checkout@")),
                          next(step["uses"] for step in sites if str(step.get("uses", "")).startswith("actions/setup-go@")),
                          "Empty the Go module cache before the storage.googleapis.com run",
                          "Leave no proxy behind the ci-ok report", "Check report outcomes",
                          "Report ci-ok when this is the run's last job"])
        self.assertEqual([step["uses"] for step in selected if str(step.get("uses", "")).startswith("./")],
                         ["./.github/actions/install-omp", "./.github/actions/install-omp",
                          "./.github/actions/ci-ok-report"])
        workers = child["jobs"]["download-retry-images-worker"]
        rows, unresolved = resolved_matrix(workers["strategy"]["matrix"], evaluator)
        self.assertFalse(unresolved)
        self.assertEqual([row["run"] for row in rows],
                         ["worker", "worker-2", "worker-3", "worker-4", "worker-5", "worker-6"])
        for row in rows:
            worker_eval = Evaluator({"inputs": passed, "matrix": row})
            self.assertTrue(all(runs(step, worker_eval, "worker step") for step in workers["steps"]))
        # The all scope still admits every sites step, including the stall and carried arms.
        all_eval = Evaluator({"inputs": dict(passed, download_retry_scope="all")})
        self.assertTrue(all(runs(step, all_eval, "all sites step") for step in sites))

    def test_comparison_base_and_real_migration_base_handoff(self):
        # Every non-deep event runs base before select and hands steps.base.outputs.sha to select's BASE
        # rather than pull_request.base.sha or merge_group.base_sha.
        for event, kwargs in (
            ("pull_request", {"pull_base": EVENT_BASE}),
            ("merge_group", {"group_base": GROUP_AHEAD}),
            ("schedule", {}),
            ("workflow_dispatch", {"ref": "refs/heads/feature"}),
            ("workflow_dispatch", {"ref": "refs/heads/main", "inputs": {"migration-base": NAMED_BASE}}),
            ("workflow_dispatch", {"ref": "refs/tags/v1"}),
        ):
            ran = run_changes_prefix(CI_DOC, event, base_sha=MERGE_BASE, **kwargs)
            self.assertFalse(ran["refused"])
            self.assertTrue(ran["base_ran"], event)
            self.assertEqual(ran["select_env"]["BASE"], MERGE_BASE, event)
            self.assertEqual(ran["outputs"]["base"], MERGE_BASE, event)

        # MIGRATION_BASE handoff from ci.yaml's base step env.
        branch_named = run_changes_prefix(CI_DOC, "workflow_dispatch", ref="refs/heads/feature",
                                          inputs={"migration-base": NAMED_BASE})
        self.assertEqual(branch_named["base_env"]["MIGRATION_BASE"], NAMED_BASE)
        branch_plain = run_changes_prefix(CI_DOC, "workflow_dispatch", ref="refs/heads/feature")
        self.assertEqual(branch_plain["base_env"]["MIGRATION_BASE"], "")
        pr_run = run_changes_prefix(CI_DOC, "pull_request")
        self.assertEqual(pr_run["base_env"]["MIGRATION_BASE"], "")

        # Broken-copy negative controls on base step order, condition, and BASE/MIGRATION_BASE expressions.
        event_pr_base = mutate_ci(("BASE: ${{ steps.base.outputs.sha }}",
                                   "BASE: ${{ github.event.pull_request.base.sha || steps.base.outputs.sha }}"))
        self.assertEqual(run_changes_prefix(event_pr_base, "pull_request", base_sha=MERGE_BASE,
                                            pull_base=EVENT_BASE)["select_env"]["BASE"], EVENT_BASE)
        event_mg_base = mutate_ci(("BASE: ${{ steps.base.outputs.sha }}",
                                   "BASE: ${{ github.event.merge_group.base_sha || steps.base.outputs.sha }}"))
        self.assertEqual(run_changes_prefix(event_mg_base, "merge_group", base_sha=MERGE_BASE,
                                            group_base=GROUP_AHEAD)["select_env"]["BASE"], GROUP_AHEAD)
        base_always = mutate_ci(("        if: ${{ !steps.scope.outputs.formal_models_deep }}\n", ""))
        self.assertTrue(run_changes_prefix(base_always, "workflow_dispatch", ref="refs/heads/main",
                                           inputs={"formal-models-deep": True})["base_ran"])
        reordered = yaml.safe_load(CI_TEXT)
        steps = reordered["jobs"]["changes"]["steps"]
        base_idx = next(i for i, s in enumerate(steps) if s.get("id") == "base")
        select_idx = next(i for i, s in enumerate(steps) if s.get("id") == "select")
        base_step_obj = steps.pop(base_idx)
        steps.insert(select_idx, base_step_obj)
        self.assertEqual(run_changes_prefix(reordered, "workflow_dispatch", ref="refs/heads/feature",
                                            base_sha=MERGE_BASE)["select_env"]["BASE"], "")

        # Real execution of edited-migrations-base.sh fed the exact env evaluated from ci.yaml's base step.
        no_mig_doc = mutate_ci((
            "        env:\n          MIGRATION_BASE: ${{ inputs.migration-base }}\n        run: |\n          sha=$(.github/scripts/edited-migrations-base.sh)",
            "        run: |\n          sha=$(.github/scripts/edited-migrations-base.sh)",
        ))
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            env = clean_git_env(root / "home")
            (root / "home").mkdir()
            origin = root / "origin.git"
            builder = root / "builder"
            subprocess.run(["git", "init", "--bare", "-b", "main", str(origin)], env=env, check=True, capture_output=True)
            subprocess.run(["git", "-C", str(origin), "config", "uploadpack.allowAnySHA1InWant", "true"],
                           env=env, check=True, capture_output=True)
            subprocess.run(["git", "clone", str(origin), str(builder)], env=env, check=True, capture_output=True)
            subprocess.run(["git", "-C", str(builder), "checkout", "-B", "main"], env=env, check=True, capture_output=True)

            def commit(msg):
                subprocess.run(["git", "-C", str(builder), "commit", "--allow-empty", "-m", msg],
                               env=env, check=True, capture_output=True)
                return subprocess.check_output(["git", "-C", str(builder), "rev-parse", "HEAD"],
                                               env=env, text=True).strip()

            c1 = commit("c1")
            c2 = commit("c2")
            subprocess.run(["git", "-C", str(builder), "push", "origin", "main"], env=env, check=True, capture_output=True)
            # Branch feature forks at c2 (so explicit migration-base c1 != merge-base c2).
            subprocess.run(["git", "-C", str(builder), "checkout", "-b", "feature", c2], env=env, check=True, capture_output=True)
            f1 = commit("f1")
            subprocess.run(["git", "-C", str(builder), "push", "origin", "feature"], env=env, check=True, capture_output=True)
            # Main moves forward to c3.
            subprocess.run(["git", "-C", str(builder), "checkout", "main"], env=env, check=True, capture_output=True)
            c3 = commit("c3")
            subprocess.run(["git", "-C", str(builder), "push", "origin", "main"], env=env, check=True, capture_output=True)
            # PR merge commit on c3 merging f1: HEAD^1 is c3.
            subprocess.run(["git", "-C", str(builder), "checkout", "--detach", c3], env=env, check=True, capture_output=True)
            subprocess.run(["git", "-C", str(builder), "merge", "--no-ff", "-m", "merge pr", f1],
                           env=env, check=True, capture_output=True)
            pr_merge = subprocess.check_output(["git", "-C", str(builder), "rev-parse", "HEAD"], env=env, text=True).strip()
            subprocess.run(["git", "-C", str(builder), "push", "origin", f"{pr_merge}:refs/pull/1/merge"],
                           env=env, check=True, capture_output=True)
            # Merge group stacked on an ahead group commit above c3: merge-base with main is c3, not mg_ahead.
            subprocess.run(["git", "-C", str(builder), "checkout", "--detach", c3], env=env, check=True, capture_output=True)
            _mg_ahead = commit("group-ahead")
            mg_head = commit("group-head")
            subprocess.run(["git", "-C", str(builder), "push", "origin", f"{mg_head}:refs/heads/gh-readonly-queue/main/pr-1"],
                           env=env, check=True, capture_output=True)

            def run_base_script(doc, name, event, ref, sha, *, inputs=None):
                step_res = run_changes_prefix(doc, event, ref=ref, sha=sha, inputs=inputs)
                self.assertTrue(step_res["base_ran"])
                clone = root / f"clone-{name}"
                subprocess.run(["git", "init", str(clone)], env=env, check=True, capture_output=True)
                subprocess.run(["git", "-C", str(clone), "remote", "add", "origin", f"file://{origin}"],
                               env=env, check=True, capture_output=True)
                subprocess.run(["git", "-C", str(clone), "fetch", "--depth=1", "--no-tags", "origin", sha],
                               env=env, check=True, capture_output=True)
                subprocess.run(["git", "-C", str(clone), "checkout", "--detach", "FETCH_HEAD"],
                               env=env, check=True, capture_output=True)
                run_env = {**env, "GITHUB_EVENT_NAME": event, "GITHUB_REF": ref, "GITHUB_SHA": sha,
                           **step_res["base_env"]}
                return subprocess.run(["bash", str(SCRIPTS / "edited-migrations-base.sh")],
                                      cwd=str(clone), env=run_env, capture_output=True, text=True)

            named = run_base_script(CI_DOC, "branch-named", "workflow_dispatch", "refs/heads/feature", f1,
                                    inputs={"migration-base": c1})
            self.assertEqual((named.returncode, named.stdout.strip()), (0, c1), named.stderr)

            # Broken copy without MIGRATION_BASE falls back to merge-base c2 instead of explicit c1.
            broken = run_base_script(no_mig_doc, "branch-broken", "workflow_dispatch", "refs/heads/feature", f1,
                                     inputs={"migration-base": c1})
            self.assertEqual((broken.returncode, broken.stdout.strip()), (0, c2), broken.stderr)

            plain = run_base_script(CI_DOC, "branch-plain", "workflow_dispatch", "refs/heads/feature", f1)
            self.assertEqual((plain.returncode, plain.stdout.strip()), (0, c2), plain.stderr)

            main_named = run_base_script(CI_DOC, "main-named", "workflow_dispatch", "refs/heads/main", c3,
                                         inputs={"migration-base": c1})
            self.assertEqual((main_named.returncode, main_named.stdout.strip()), (0, c1), main_named.stderr)

            # The script still refuses a dispatch of main with no migration-base, but the scope step
            # refuses it first (test_scope_step_admission_refusals_and_broken_copy_controls).
            self.assertTrue(run_changes_prefix(CI_DOC, "workflow_dispatch", ref="refs/heads/main", sha=c3)["refused"])

            pr = run_base_script(CI_DOC, "pr", "pull_request", "refs/pull/1/merge", pr_merge)
            self.assertEqual((pr.returncode, pr.stdout.strip()), (0, c3), pr.stderr)

            mg = run_base_script(CI_DOC, "mg", "merge_group", "refs/heads/gh-readonly-queue/main/pr-1", mg_head)
            self.assertEqual((mg.returncode, mg.stdout.strip()), (0, c3), mg.stderr)


class RetainedCallerAdmission(unittest.TestCase):
    def test_native_fallbacks_and_scheduled_browser_use_actual_router_conditions(self):
        callers = {"test": "test", "envoy-go": "envoy_go", "envoy-go-race-docs": "envoy_go_race_docs"}
        for event in ("pull_request", "merge_group", "schedule", "workflow_dispatch"):
            for graph_answer in ("false", "true"):
                with self.subTest(event=event, graph_answer=graph_answer):
                    given = {"migration-base": NAMED_BASE} if event == "workflow_dispatch" else None
                    prefix = run_changes_prefix(CI_DOC, event, inputs=given, select_outputs={
                        output: graph_answer for output in callers.values()})
                    ctx = make_context(CI_DOC, event)
                    ctx["needs"] = {"changes": {"result": "success", "outputs": prefix["outputs"]}}
                    for caller, output in callers.items():
                        self.assertEqual(prefix["outputs"][output], "true")
                        self.assertTrue(runs(CI_DOC["jobs"][caller], Evaluator(ctx), caller))

        for event, expected in (("pull_request", True), ("schedule", True),
                                ("merge_group", False), ("workflow_dispatch", False)):
            ctx = make_context(CI_DOC, event)
            ctx["needs"] = {"changes": {"result": "success", "outputs": {
                "pull_request": interpolate(CI_DOC["jobs"]["changes"]["outputs"]["pull_request"], Evaluator(ctx)),
                "dispatch_browser_pr": "true",
            }}}
            self.assertEqual(runs(CI_DOC["jobs"]["dispatch-browser-pr"], Evaluator(ctx), "PR browser"), expected)
            if event == "schedule":
                ctx["github"]["run_attempt"] = "2"
                self.assertTrue(runs(CI_DOC["jobs"]["dispatch-browser-pr"], Evaluator(ctx), "scheduled retry"))
            ctx["needs"]["changes"]["outputs"]["dispatch_browser_pr"] = "false"
            self.assertFalse(runs(CI_DOC["jobs"]["dispatch-browser-pr"], Evaluator(ctx), "unselected PR browser"))


FAIL_OPEN = "fromJSON(inputs.ci-ok-changes || '{}').result != 'success'"


def workflow_text(name):
    return (REPO / ".github/workflows" / name).read_text()


def broken_workflow(name, old, new):
    text = workflow_text(name)
    if text.count(old) != 1:
        raise AssertionError(f"expected one match for {old!r} in {name}, found {text.count(old)}")
    return yaml.safe_load(text.replace(old, new, 1))


def called_context(event, inputs):
    return {"github": {"event_name": event, "run_attempt": "1"}, "inputs": inputs}


def changes_input(result, units=None):
    outputs = {} if units is None else {"bazel_units": json.dumps(units)}
    return json.dumps({"result": result, "outputs": outputs})


class RetainedStepGates(unittest.TestCase):
    """The step gates and fail-open sub-jobs of the called workflows, read through the same
    reader as the changes job: each runs on the answer it reads, and on a failed `changes`."""

    def gated_steps(self, document, job, condition):
        steps = [step for step in document["jobs"][job]["steps"] if step.get("if") == condition]
        return steps

    NOTICES = "inputs.changes-result != 'success' || inputs.go_notices == 'true'"

    def lint_notices(self, document, positions):
        steps = document["jobs"]["lint"]["steps"]
        verdicts = {}
        for result, answer in (("success", "true"), ("success", "false"), ("failure", "false"), ("cancelled", "false")):
            ctx = called_context("merge_group", {"changes-result": result, "go_notices": answer})
            verdicts[(result, answer)] = tuple(runs(steps[i], Evaluator(ctx), steps[i].get("name", "go_notices step"))
                                               for i in positions)
        return verdicts

    def test_go_notices_steps_run_on_the_answer_and_on_a_failed_changes(self):
        document = yaml.safe_load(workflow_text("ci-job-lint.yaml"))
        positions = [i for i, step in enumerate(document["jobs"]["lint"]["steps"]) if step.get("if") == self.NOTICES]
        self.assertEqual(len(positions), 5)
        expected = {("success", "true"): (True,) * 5, ("success", "false"): (False,) * 5,
                    ("failure", "false"): (True,) * 5, ("cancelled", "false"): (True,) * 5}
        self.assertEqual(self.lint_notices(document, positions), expected)
        # Broken copy: the notices step that dropped the fail-open term skips when changes failed.
        broken = broken_workflow("ci-job-lint.yaml",
                                 f"        if: {self.NOTICES}\n        # why: .github/ci-notes/ci-job-lint.md#the-notices-step-whose-script-the-gate-does-not-read",
                                 "        if: inputs.go_notices == 'true'\n        # why: .github/ci-notes/ci-job-lint.md#the-notices-step-whose-script-the-gate-does-not-read")
        self.assertNotEqual(self.lint_notices(broken, positions), expected)
        self.assertEqual(self.lint_notices(broken, positions)[("failure", "false")], (True, True, False, True, True))

    def test_two_build_go_step_runs_on_its_answer(self):
        document = yaml.safe_load(workflow_text("ci-job-dispatch-two-builds.yaml"))
        condition = "inputs.dispatch_two_builds_go == 'true'"
        jobs = [job for job, body in document["jobs"].items()
                if any(step.get("if") == condition for step in body.get("steps") or [])]
        self.assertEqual(len(jobs), 1)
        steps = self.gated_steps(document, jobs[0], condition)
        self.assertEqual(len(steps), 1)
        for answer, expected in (("true", True), ("false", False), ("", False)):
            ctx = called_context("merge_group", {"dispatch_two_builds_go": answer})
            self.assertEqual(runs(steps[0], Evaluator(ctx), "two-build Go step"), expected, answer)
        # Broken copy: a gate that reads any non-empty answer runs the step on 'false'.
        broken = broken_workflow("ci-job-dispatch-two-builds.yaml", f"        if: {condition}\n        env:",
                                 "        if: inputs.dispatch_two_builds_go != ''\n        env:")
        step = [s for s in broken["jobs"][jobs[0]]["steps"] if s.get("name") == steps[0].get("name")][0]
        self.assertTrue(runs(step, Evaluator(called_context("merge_group", {"dispatch_two_builds_go": "false"})),
                             "broken two-build Go step"))

    def daemon_go(self, document, event, changes):
        ctx = called_context(event, {"ci-ok-changes": changes})
        seen = {}
        for job in ("daemon-go-legs", "daemon-go-race-legs", "daemon-go-race-rest"):
            body = document["jobs"][job]
            if not runs(body, Evaluator(ctx), job):
                seen[job] = None
                continue
            matrix = (body.get("strategy") or {}).get("matrix")
            if matrix is None:
                fail_open = [step for step in body["steps"] if FAIL_OPEN in str(step.get("if", ""))]
                seen[job] = tuple(runs(step, Evaluator(ctx), step.get("name", job)) for step in fail_open)
            else:
                try:
                    rows, unresolved = resolved_matrix(matrix, Evaluator(ctx))
                except Refused as error:
                    seen[job] = ("refused", str(error))
                    continue
                seen[job] = ("unresolved",) if unresolved else tuple(row["leg"] for row in rows)
        return seen

    def test_fail_open_daemon_go_sub_jobs_and_legs(self):
        document = yaml.safe_load(workflow_text("ci-job-daemon-go.yaml"))
        rest_steps = [step for step in document["jobs"]["daemon-go-race-rest"]["steps"] if FAIL_OPEN in str(step.get("if", ""))]
        self.assertGreaterEqual(len(rest_steps), 5)
        failed = self.daemon_go(document, "merge_group", changes_input("failure"))
        self.assertEqual(failed, {"daemon-go-legs": (1, 2, 3), "daemon-go-race-legs": (1, 2, 3),
                                  "daemon-go-race-rest": (True,) * len(rest_steps)})
        no_units = self.daemon_go(document, "merge_group", changes_input("success", {}))
        self.assertEqual(no_units, {"daemon-go-legs": None, "daemon-go-race-legs": None, "daemon-go-race-rest": None})
        reached = self.daemon_go(document, "merge_group", changes_input("success", {"daemon-go": {"legs": [2], "race-daemon": [3], "race": [1]}}))
        self.assertEqual(reached["daemon-go-legs"], (2,))
        self.assertEqual(reached["daemon-go-race-legs"], (3,))
        self.assertIsNotNone(reached["daemon-go-race-rest"])
        # A pull request whose changes failed runs the fast second leg alone; the race jobs skip.
        pr_failed = self.daemon_go(document, "pull_request", changes_input("failure"))
        self.assertEqual(pr_failed, {"daemon-go-legs": (2,), "daemon-go-race-legs": None, "daemon-go-race-rest": None})
        # Broken copies: the legs fallback and the job's fail-open term.
        no_legs = broken_workflow("ci-job-daemon-go.yaml",
                                  "|| (fromJSON(inputs.ci-ok-changes || '{}').result != 'success' && fromJSON('[1, 2, 3]') || fromJSON(fromJSON(inputs.ci-ok-changes || '{}').outputs.bazel_units || '{}')['daemon-go']['legs']) }}",
                                  "|| fromJSON(fromJSON(inputs.ci-ok-changes || '{}').outputs.bazel_units || '{}')['daemon-go']['legs'] }}")
        self.assertNotEqual(self.daemon_go(no_legs, "merge_group", changes_input("failure"))["daemon-go-legs"], (1, 2, 3))
        no_race_term = broken_workflow("ci-job-daemon-go.yaml",
                                       "    if: github.event_name != 'pull_request' && (fromJSON(inputs.ci-ok-changes || '{}').result != 'success' || fromJSON(fromJSON(inputs.ci-ok-changes || '{}').outputs.bazel_units || '{}')['daemon-go']['race-daemon'] != null)",
                                       "    if: github.event_name != 'pull_request' && fromJSON(fromJSON(inputs.ci-ok-changes || '{}').outputs.bazel_units || '{}')['daemon-go']['race-daemon'] != null")
        self.assertIsNone(self.daemon_go(no_race_term, "merge_group", changes_input("failure"))["daemon-go-race-legs"])

    def memory_guard_plan(self, document, event, changes, cancelled=False):
        steps = [step for step in document["jobs"]["daemon-go-legs"]["steps"] if step.get("id") == "memory-guard-plan"]
        self.assertEqual(len(steps), 1)
        ctx = called_context(event, {"ci-ok-changes": changes})
        return runs(steps[0], Evaluator(ctx, cancelled=cancelled), "memory-guard plan step")

    def test_memory_guard_plan_step_reads_only_a_successful_changes(self):
        # The stable proof's plan step: a failed changes leaves the producers running with no proof
        # plan, so the step skips, and so does the consumer job that needs its output.
        document = yaml.safe_load(workflow_text("ci-job-daemon-go.yaml"))
        reached = changes_input("success", {"daemon-go": {"legs": [2]}})
        for event in ("merge_group", "pull_request"):
            self.assertTrue(self.memory_guard_plan(document, event, reached), event)
            self.assertFalse(self.memory_guard_plan(document, event, changes_input("failure")), event)
            self.assertFalse(self.memory_guard_plan(document, event, reached, cancelled=True), event)
        # Broken copy: a step gated on !cancelled() alone reads a failed changes' missing plan. The
        # step's name picks the memory-guard plan step: the held-merge-close plan step has the same gate.
        broken = broken_workflow("ci-job-daemon-go.yaml",
                                 "        name: Read whether this run selected the memory-guard kill retry tests\n        if: ${{ !cancelled() && fromJSON(inputs.ci-ok-changes || '{}').result == 'success' }}\n        uses: ./.github/actions/ci-unit-result",
                                 "        name: Read whether this run selected the memory-guard kill retry tests\n        if: ${{ !cancelled() }}\n        uses: ./.github/actions/ci-unit-result")
        self.assertTrue(self.memory_guard_plan(broken, "merge_group", changes_input("failure")))

    def test_fail_open_text_checks_sub_job(self):
        document = yaml.safe_load(workflow_text("ci-job-text-checks.yaml"))
        job = document["jobs"]["text-checks"]
        for changes, expected in ((changes_input("failure"), True), (changes_input("success", {}), False),
                                  (changes_input("success", {"text-checks": {"text-checks": [1]}}), True)):
            ctx = called_context("merge_group", {"ci-ok-changes": changes})
            self.assertEqual(runs(job, Evaluator(ctx), "text-checks"), expected, changes)
        broken = broken_workflow("ci-job-text-checks.yaml",
                                 "    if: fromJSON(inputs.ci-ok-changes || '{}').result != 'success' || ",
                                 "    if: ")
        self.assertFalse(runs(broken["jobs"]["text-checks"],
                              Evaluator(called_context("merge_group", {"ci-ok-changes": changes_input("failure")})),
                              "broken text-checks"))


class BrowserProducerAdmission(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.path = REPO / ".github/workflows/dispatch-browser.yaml"
        cls.document = yaml.safe_load(cls.path.read_text())

    def context(self, lane, unit=None, *, direct=False):
        caller = "dispatch-browser-pr" if lane == "pull-request" else "dispatch-browser"
        units = {caller: {unit: [1]}} if unit else {}
        return {
            "github": {"event_name": "pull_request" if lane == "pull-request" else "merge_group"},
            "inputs": {"job": caller, "lane": lane,
                       "ci-ok-changes": "" if direct else json.dumps({"result": "success", "outputs": {"bazel_units": json.dumps(units)}})},
            "needs": {name: {"result": "success", "outputs": {}} for name in self.document["jobs"]},
            "steps": Succeeded(),
        }

    def admitted(self, document, context):
        return {name for name, job in document["jobs"].items()
                if runs(job, Evaluator(context), f"browser job {name}")}

    def test_each_consumer_keeps_only_its_producers_and_merge(self):
        for lane, unit, expected in (
            ("pull-request", None, set()),
            ("pull-request", "ask-card", {"dashboard", "ask-card"}),
            ("pull-request", "embedder", {"dashboard", "embedder"}),
            ("pull-request", "shard", {"binaries", "dashboard", "shard", "merge"}),
            ("pull-request", "references", {"binaries", "dashboard", "shard", "merge-references"}),
            ("full", "visual", {"dashboard", "visual"}),
            ("full", "multiprocess", {"dashboard", "multiprocess"}),
            ("full", "alone", {"binaries", "dashboard", "alone", "merge"}),
            ("full", "shard", {"binaries", "dashboard", "shard", "merge"}),
            ("full", "embedder", {"dashboard", "embedder"}),
            ("full", "references", set()),
            ("full", "ask-card", set()),
            ("pull-request", "alone", set()),
        ):
            with self.subTest(lane=lane, unit=unit):
                self.assertEqual(self.admitted(self.document, self.context(lane, unit)), expected)
        for lane, expected in (
            ("pull-request", {"binaries", "dashboard", "shard", "embedder", "ask-card", "merge"}),
            ("full", {"binaries", "dashboard", "shard", "alone", "multiprocess", "embedder", "visual", "merge"}),
        ):
            self.assertEqual(self.admitted(self.document, self.context(lane, direct=True)), expected)

    def test_references_keep_their_step_but_not_normal_shard_artifacts(self):
        steps = self.document["jobs"]["shard"]["steps"]
        normal = [step for step in steps if (step.get("with") or {}).get("unit") == "shard"]
        uploads = [step for step in steps if str(step.get("uses", "")).startswith("actions/upload-artifact@")
                   and "references-" not in str((step.get("with") or {}).get("name", ""))]
        record = next(step for step in steps if step.get("name") == "What the run left behind")
        reference = next(step for step in steps if step.get("id") == "references")
        self.assertEqual(len(normal), 2)
        self.assertEqual(len(uploads), 3)
        refs = self.context("pull-request", "references")
        self.assertTrue(runs(reference, Evaluator(refs), "reference browser step"))
        self.assertFalse(any(runs(step, Evaluator(refs), "normal shard step") for step in normal))
        self.assertFalse(any(runs(step, Evaluator(refs), "normal upload") for step in uploads))
        self.assertFalse(runs(record, Evaluator(refs), "normal record"))
        shards = self.context("pull-request", "shard")
        self.assertEqual(sum(runs(step, Evaluator(shards), "normal shard step") for step in normal), 1)
        self.assertTrue(all(runs(step, Evaluator(shards), "normal upload") for step in uploads))

    def test_missing_producer_and_widened_merge_controls(self):
        units = "fromJSON(fromJSON(inputs.ci-ok-changes || '{}').outputs.bazel_units || '{}')[inputs.job]"
        no_dashboard = yaml.safe_load(self.path.read_text())
        gate = no_dashboard["jobs"]["dashboard"]["if"]
        old = f"{units}['references'] != null || {units}['ask-card'] != null"
        self.assertEqual(gate.count(old), 1)
        no_dashboard["jobs"]["dashboard"]["if"] = gate.replace(old, f"{units}['references'] != null")
        admitted = self.admitted(no_dashboard, self.context("pull-request", "ask-card"))
        self.assertNotIn("dashboard", admitted)
        self.assertIn("ask-card", admitted)
        no_selection = yaml.safe_load(self.path.read_text())
        gate = no_selection["jobs"]["merge"]["if"]
        old = f"(needs.shard.result != 'skipped' && (inputs.ci-ok-changes == '' || {units}['shard'] != null))"
        self.assertEqual(gate.count(old), 1)
        no_selection["jobs"]["merge"]["if"] = gate.replace(old, "needs.shard.result != 'skipped'")
        refs = self.context("pull-request", "references")
        self.assertNotIn("merge", self.admitted(self.document, refs))
        self.assertIn("merge", self.admitted(no_selection, refs))


# legion's publication chain in release.yaml's publish job, in order: the step ids, then the
# changelog step, which has no id.
LEGION_CHAIN = ("legion_pair", "legion_download", "legion_assets", "legion_tag", "legion_attest",
                "legion_release", "legion_notes", "legion: Write the changelog into the release body")
LINKED = {"pi_envoy_version": "3.4.5", "pi_legion_version": "6.7.8"}
LEGION_VERSION = "26.200.0"
LEGION_TAG = "legion-v26.200.0"


def publish_needs(floor):
    """Every job publish needs, each eligible except the Dispatch floor, whose result is given."""
    plugin = {"result": "success", "outputs": {"skip": "false", "notes": "true", "version": "1.0.0"}}
    named = {"result": "success", "outputs": {}}
    return {
        "pi_envoy_build": plugin, "pi_envoy_names": named,
        "pi_legion_build": plugin, "pi_legion_names": named,
        "claude_envoy_build": plugin, "claude_envoy_names": {"result": "success", "outputs": {"codex_scan": "success"}},
        "legion_build": {"result": "success",
                         "outputs": {"skip": "false", "notes": "true", "version": LEGION_VERSION, **LINKED}},
        "legion_names": named,
        "legion_floor": {"result": floor, "outputs": {
            "job": "https://github.com/cybermonklabs/legion/actions/runs/1/job/2" if floor == "success" else ""}},
    }


# The outputs a selected step writes, where a later condition or a job output reads one. The
# pair step answers with the versions legion_build linked.
SELECTED_OUTPUTS = {
    "pair": {"ok": "true", **LINKED},
    "legion_assets": {"tag": LEGION_TAG},
    "legion_release": {"version": LEGION_VERSION, "tag": LEGION_TAG},
}


class FloorGatedPublication(unittest.TestCase):
    """release.yaml's committed publish conditions, read as data and evaluated through the same
    reader: only a successful Dispatch floor admits legion's publication chain. Each step's `if:`
    is evaluated in order over the outcomes of the steps before it; no step body or action runs."""

    @classmethod
    def setUpClass(cls):
        cls.document = yaml.safe_load(workflow_text("release.yaml"))

    def publish(self, document, floor):
        job = document["jobs"]["publish"]
        ctx = {"github": {"event_name": "push", "ref": "refs/heads/main", "sha": OLD_SHA, "run_attempt": "1"},
               "needs": publish_needs(floor), "steps": {}}
        self.assertEqual(set(job["needs"]), set(ctx["needs"]))
        self.assertTrue(runs(job, Evaluator(ctx), "publish"))
        ran = {}
        for step in job["steps"]:
            name = step.get("id") or step.get("name") or step.get("uses") or step.get("run")
            ran[name] = runs(step, Evaluator(ctx), f"publish step {name}")
            if step.get("id"):
                ctx["steps"][step["id"]] = ({"outcome": "success", "conclusion": "success",
                                             "outputs": dict(SELECTED_OUTPUTS.get(step["id"], {}))}
                                            if ran[name] else Skipped())
        outputs = {key: text_of(interpolate(value, Evaluator(ctx))) for key, value in job["outputs"].items()}
        return ran, outputs

    def worker_image_release(self, document, publish_result, publish_outputs):
        job = document["jobs"]["worker_image_release"]
        ctx = {"needs": {
            "worker_image": {"result": "success", "outputs": {"kept": "false", "image": "ghcr.io/cybermonklabs/legion-worker",
                                                              "digest": "sha256:" + "a" * 64, "ref": "ref"}},
            "worker_image_attest": {"result": "success", "outputs": {}},
            "publish": {"result": publish_result, "outputs": publish_outputs},
        }}
        self.assertEqual(set(job["needs"]), set(ctx["needs"]))
        return runs(job, Evaluator(ctx), "worker_image_release")

    def assertOtherPublicationEligible(self, ran, outputs):
        for step in ("pi_envoy_npm", "pi_envoy_release", "pi_legion_npm", "pi_legion_release",
                     "claude_envoy_npm", "claude_envoy_release", "codex_envoy_handed", "pair"):
            self.assertTrue(ran[step], step)
        self.assertEqual(outputs["pair_ok"], "true")

    def assertRefused(self, document, floor):
        ran, outputs = self.publish(document, floor)
        self.assertEqual({name: ran[name] for name in LEGION_CHAIN}, dict.fromkeys(LEGION_CHAIN, False))
        self.assertEqual((outputs["version"], outputs["tag"]), ("", ""))
        for result in ("success", "failure"):
            self.assertFalse(self.worker_image_release(document, result, outputs), f"publish {result}")
        self.assertOtherPublicationEligible(ran, outputs)

    def test_floor_success_admits_the_legion_publication_chain(self):
        ran, outputs = self.publish(self.document, "success")
        self.assertEqual({name: ran[name] for name in LEGION_CHAIN}, dict.fromkeys(LEGION_CHAIN, True))
        self.assertEqual((outputs["version"], outputs["tag"]), (LEGION_VERSION, LEGION_TAG))
        self.assertTrue(self.worker_image_release(self.document, "success", outputs))
        self.assertOtherPublicationEligible(ran, outputs)

    def test_floor_failure_refuses_the_legion_publication_chain(self):
        self.assertRefused(self.document, "failure")

    def test_floor_cancelled_refuses_the_legion_publication_chain(self):
        self.assertRefused(self.document, "cancelled")

    def test_floor_skipped_refuses_the_legion_publication_chain(self):
        self.assertRefused(self.document, "skipped")

    def test_control_without_the_floor_requirement_a_failed_floor_publishes(self):
        mutant = broken_workflow("release.yaml", " && needs.legion_floor.result == 'success' }}", " }}")
        ran, outputs = self.publish(mutant, "failure")
        self.assertEqual({name: ran[name] for name in LEGION_CHAIN}, dict.fromkeys(LEGION_CHAIN, True))
        self.assertEqual((outputs["version"], outputs["tag"]), (LEGION_VERSION, LEGION_TAG))
        with self.assertRaises(AssertionError):
            self.assertRefused(mutant, "failure")


unittest.main(argv=[sys.argv[0]], verbosity=2)
PY
