#!/usr/bin/env bash
# Retained expression/matrix reader regressions and real ci.yaml workflow-field behaviors
# (concurrency, scope step refusals/admission, specialized outputs, and base/MIGRATION_BASE handoff)
# evaluated directly through workflow_expressions.py over actual .github/workflows/ci.yaml, and the
# proof that a merge bot staging dispatch runs every job, leg and step an attempt-1 merge group runs
# (StagingRunsWhatAMergeGroupRuns).
set -euo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
PYTHONDONTWRITEBYTECODE=1 python3 - "$script_dir" <<'PY'
import copy
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import unittest
import yaml

sys.path.insert(0, sys.argv[1])
import workflow_expression_unit_cases
from workflow_expressions import (Evaluator, Refused, Skipped, Succeeded, evaluated_env,
                                  interpolate, resolved_matrix, runs, text_of, truthy,
                                  workflow_inputs)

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
    for name in ("ref_is_main", "pull_request", "base", "test", "envoy_go", "envoy_go_race_docs",
                 "dispatch_two_builds", "dispatch_two_builds_go", "formal_models"):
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


class Expressions(workflow_expression_unit_cases.Expressions):
    def test_real_go_event_environment(self):
        action = yaml.safe_load((REPO / ".github/actions/bazel-test/action.yml").read_text())
        step = next(step for step in action["runs"]["steps"]
                    if step.get("name") == "Keep each Go test target's test2json events")
        evaluator = Evaluator({"runner": {"temp": "/runner/temp"},
                               "inputs": {"job": "daemon-go", "unit": "legs", "leg": "2"}})
        self.assertEqual(evaluated_env(step, evaluator),
                         {"LEG": "2", "OUT": "/runner/temp/bazel-test/daemon-go-legs-2", "UNIT": "legs"})

    def test_go_event_collector_handles_service_wrappers_and_cache(self):
        action = yaml.safe_load((REPO / ".github/actions/bazel-test/action.yml").read_text())
        step = next(step for step in action["runs"]["steps"]
                    if step.get("name") == "Keep each Go test target's test2json events")
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            workspace = root / "workspace"
            package = workspace / "packages/example"
            package.mkdir(parents=True)
            (package / "go.mod").write_text("module example.org/example\n")
            out = root / "bazel-test/job-unit-1"
            out.mkdir(parents=True)
            index = root / "go-test-events/bazel/job-unit-1"
            index.mkdir(parents=True)
            (index / "executed.jsonl").write_text("")
            log = root / "test.log"
            log.write_text('{"Action":"pass","Test":"TestRuns"}\n'
                           '{"Action":"skip","Test":"TestSkipped"}\n'
                           '{"Action":"pass"}\n')
            labels = {
                "plain": "go_test rule",
                "wrapped": "service_test rule",
                "shell": "service_test rule",
                "cached": "service_test rule",
                "local": "service_test rule",
            }
            bep = []
            for name, kind in labels.items():
                label = f"//packages/example:{name}"
                bep.append({"id": {"targetConfigured": {"label": label}},
                            "configured": {"targetKind": kind}})
                result = {"testActionOutput": [{"name": "test.log", "uri": log.as_uri()}],
                          "testAttemptDurationMillis": "1200"}
                if name == "cached":
                    result["executionInfo"] = {"cachedRemotely": True}
                if name == "local":
                    result["cachedLocally"] = True
                bep.append({"id": {"testResult": {"label": label}}, "testResult": result})
            (out / "bep.json").write_text("\n".join(map(json.dumps, bep)) + "\n")
            bin_dir = root / "bin"
            bin_dir.mkdir()
            bazel = bin_dir / "bazel"
            query_log = root / "bazel-args.txt"
            bazel.write_text("#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$BAZEL_ARGS\"\n"
                             "printf '%s\\n' "
                             "'@@//packages/example:wrapped_inner' "
                             "'//packages/example:cached_inner' "
                             "'//packages/example:local_inner'\n")
            bazel.chmod(0o755)
            go = bin_dir / "go"
            go.write_text("#!/bin/sh\ncat\n")
            go.chmod(0o755)
            env = dict(os.environ, PATH=f"{bin_dir}:{os.environ.get('PATH', '')}",
                       RUNNER_TEMP=str(root), GITHUB_WORKSPACE=str(workspace),
                       OUT=str(out), UNIT="unit", LEG="1", BAZEL_ARGS=str(query_log))
            run = subprocess.run(["bash", "-c", step["run"]], cwd=workspace,
                                 env=env, capture_output=True, text=True)
            self.assertEqual(run.returncode, 0, run.stderr)
            rows = [json.loads(line) for line in (index / "executed.jsonl").read_text().splitlines()]
            self.assertEqual({row["id"]["label"] for row in rows},
                             {"//packages/example:plain", "//packages/example:wrapped"})
            for row in rows:
                events = [json.loads(line) for line in
                          (root / "go-test-events" / row["events"]).read_text().splitlines()]
                self.assertIn({"Action": "skip", "Test": "TestSkipped"}, events)
                self.assertIn({"Action": "pass", "Elapsed": 1.2}, events)
            self.assertEqual((index / "go-targets.txt").read_text().splitlines(),
                             ["//packages/example:cached", "//packages/example:local",
                              "//packages/example:plain", "//packages/example:wrapped"])
            query = query_log.read_text()
            self.assertIn("query --output=label kind('go_test rule', deps(set(", query)
            for name in ("wrapped", "shell", "cached", "local"):
                self.assertIn(f"//packages/example:{name}", query)
            self.assertNotIn("//packages/example:plain", query)

            build = root / "bazel-test/job-build-1"
            build.mkdir()
            (build / "bep.json").write_text("".join(json.dumps(event) + "\n" for event in bep
                                                    if "targetConfigured" in event["id"]))
            build_env = dict(env, OUT=str(build), UNIT="build")
            built = subprocess.run(["bash", "-c", step["run"]], cwd=workspace,
                                   env=build_env, capture_output=True, text=True)
            self.assertEqual(built.returncode, 0, built.stderr)
            self.assertFalse((root / "go-test-events/bazel/job-build-1").exists())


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
        # A recovery resend of the same durable intent must not cancel its first run. Each run
        # gets its own group; the bot binds one by intent and cancels only same-intent extras.
        intent = "019404f0-0000-7000-8000-000000000001"
        bot_inputs = {"merge-bot-staging": "true", "merge-bot-intent": intent}
        first = eval_concurrency(CI_DOC, "workflow_dispatch", ref="refs/heads/feature",
                                 run_id="41", inputs=bot_inputs)
        second = eval_concurrency(CI_DOC, "workflow_dispatch", ref="refs/heads/feature",
                                  run_id="42", inputs=bot_inputs)
        self.assertNotEqual(first[0], second[0])
        self.assertFalse(first[1])
        self.assertFalse(second[1])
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
        no_input = mutate_ci(("          MIGRATION_BASE: ${{ inputs.migration-base }}\n          BOT_STAGING: ${{ inputs.merge-bot-staging }}\n          BOT_INTENT: ${{ inputs.merge-bot-intent }}\n        run: |\n          [ \"$GITHUB_EVENT_NAME\" = workflow_dispatch ] && [ -n \"$TWO_BUILDS_PREVIOUS\" ]",
                              "          BOT_STAGING: ${{ inputs.merge-bot-staging }}\n          BOT_INTENT: ${{ inputs.merge-bot-intent }}\n        run: |\n          [ \"$GITHUB_EVENT_NAME\" = workflow_dispatch ] && [ -n \"$TWO_BUILDS_PREVIOUS\" ]"))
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
            "        env:\n          MIGRATION_BASE: ${{ inputs.migration-base }}\n          BOT_STAGING: ${{ inputs.merge-bot-staging }}\n        run: |\n          if [ \"$GITHUB_EVENT_NAME\" = workflow_dispatch ] && [ \"$BOT_STAGING\" = true ]; then",
            "        env:\n          BOT_STAGING: ${{ inputs.merge-bot-staging }}\n        run: |\n          if [ \"$GITHUB_EVENT_NAME\" = workflow_dispatch ] && [ \"$BOT_STAGING\" = true ]; then",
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


class StagingRange(unittest.TestCase):
    def context(self, event, staging):
        return {
            "github": {"event_name": event, "event": {"pull_request": {"base": {"sha": ""}}}},
            "inputs": {"merge-bot-staging": staging, "ci-ok-changes": json.dumps({
                "outputs": {"base": NAMED_BASE, "pull_request": ""}})},
            "steps": {"base": {"outputs": {"sha": MERGE_BASE}}},
            "job": {"status": "success"},
        }

    def lint_result(self, document, event, staging):
        steps = document["jobs"]["lint"]["steps"]
        fetch = next(step for step in steps if step.get("name", "").startswith("Fetch the base commits"))
        check = next(step for step in steps if step.get("name", "").startswith("Check the daemon API contract:"))
        evaluator = Evaluator(self.context(event, staging))
        return (runs(fetch, evaluator, "fetch"), runs(check, evaluator, "check"),
                interpolate(fetch["env"]["BASE"], evaluator), interpolate(check["env"]["BASE"], evaluator),
                interpolate(check["env"]["DAEMON_API_CONTRACT_BASE"], evaluator))

    def test_lint_staging_uses_router_base_and_ordinary_dispatch_stays_skipped(self):
        document = yaml.safe_load(workflow_text("ci-job-lint.yaml"))
        self.assertEqual(self.lint_result(document, "workflow_dispatch", "true"),
                         (True, True, NAMED_BASE, NAMED_BASE, NAMED_BASE))
        self.assertEqual(self.lint_result(document, "workflow_dispatch", "false")[:2], (False, False))
        self.assertEqual(self.lint_result(document, "merge_group", "false"),
                         (True, True, MERGE_BASE, MERGE_BASE, MERGE_BASE))
        broken = copy.deepcopy(document)
        steps = broken["jobs"]["lint"]["steps"]
        check = next(step for step in steps if step.get("name", "").startswith("Check the daemon API contract:"))
        check["if"] = "github.event_name == 'merge_group'"
        self.assertFalse(self.lint_result(broken, "workflow_dispatch", "true")[1])
        check["env"]["DAEMON_API_CONTRACT_BASE"] = "${{ steps.base.outputs.sha }}"
        self.assertNotEqual(self.lint_result(broken, "workflow_dispatch", "true")[4], NAMED_BASE)

    def test_fallback_checkout_uses_router_base_only_for_staging(self):
        document = yaml.safe_load(workflow_text("ci-job-tool-fallback.yaml"))
        checkout = next(step for step in document["jobs"]["tool-fallback"]["steps"]
                        if step.get("name") == "Check out the merge base the negative control installs from")
        context = self.context("workflow_dispatch", "true")
        context["github"]["sha"] = NEW_SHA
        self.assertEqual(interpolate(checkout["with"]["ref"], Evaluator(context)), NAMED_BASE)
        context["inputs"]["merge-bot-staging"] = "false"
        context["steps"]["base"]["outputs"]["sha"] = ""
        self.assertEqual(interpolate(checkout["with"]["ref"], Evaluator(context)), NEW_SHA)
        broken = copy.deepcopy(checkout)
        broken["with"]["ref"] = "${{ github.event.pull_request.base.sha || steps.base.outputs.sha || github.sha }}"
        context["inputs"]["merge-bot-staging"] = "true"
        self.assertNotEqual(interpolate(broken["with"]["ref"], Evaluator(context)), NAMED_BASE)

    def test_fallback_rejects_missing_staging_base_before_checkout(self):
        document = yaml.safe_load(workflow_text("ci-job-tool-fallback.yaml"))
        steps = document["jobs"]["tool-fallback"]["steps"]
        require = next(step for step in steps if step.get("name") == "Require the staging base")
        checkout = next(step for step in steps if step.get("name") == "Check out the merge base the negative control installs from")
        self.assertLess(steps.index(require), steps.index(checkout))
        context = self.context("workflow_dispatch", "true")
        self.assertTrue(runs(require, Evaluator(context), "require staging base"))
        for base, expected in ((NAMED_BASE, 0), ("", 1)):
            context["inputs"]["ci-ok-changes"] = json.dumps({"outputs": {"base": base}})
            env = {**os.environ, **evaluated_env(require, Evaluator(context))}
            self.assertEqual(subprocess.run(["bash", "-c", require["run"]], env=env).returncode, expected)
        context["inputs"]["merge-bot-staging"] = "false"
        self.assertFalse(runs(require, Evaluator(context), "ordinary dispatch"))


class StagingDispatch(unittest.TestCase):
    def context(self, value):
        ctx = make_context(CI_DOC, "workflow_dispatch", ref="refs/heads/automation/merge-bot/example",
                           inputs={"merge-bot-staging": value, "migration-base": NAMED_BASE})
        ctx["needs"] = {"changes": {"result": "success", "outputs": {"worker_image": "true"}}}
        return ctx

    def test_staging_admits_image_and_public_scan_but_ordinary_dispatch_does_not(self):
        for name in ("worker-image", "private-names"):
            job = CI_DOC["jobs"][name]
            self.assertTrue(runs(job, Evaluator(self.context("true")), name))
            self.assertFalse(runs(job, Evaluator(self.context("false")), name))
            broken = copy.deepcopy(job)
            broken["if"] = "(github.event_name == 'merge_group' && github.run_attempt == '1') || github.event_name == 'schedule'"
            self.assertFalse(runs(broken, Evaluator(self.context("true")), name))
        self.assertEqual(interpolate(CI_DOC["jobs"]["private-names"]["name"], Evaluator(self.context("true"))),
                         "private-names (dispatch)")
        self.assertIn("private-names", CI_DOC["jobs"]["ci-ok"]["needs"])

    def test_priority_check_receives_the_staging_base(self):
        ctx = self.context("true")
        ctx["needs"]["changes"]["outputs"]["base"] = NAMED_BASE
        step = next(s for s in CI_DOC["jobs"]["priority-conflicts"]["steps"]
                    if s.get("run") == ".github/scripts/priority-conflicts.sh")
        self.assertEqual(interpolate(step["env"]["BOT_STAGING"], Evaluator(ctx)), "true")
        self.assertEqual(interpolate(step["env"]["MIGRATION_BASE"], Evaluator(ctx)), NAMED_BASE)
        ctx["inputs"]["merge-bot-staging"] = "false"
        self.assertEqual(interpolate(step["env"]["BOT_STAGING"], Evaluator(ctx)), "false")

    def test_staging_skips_queue_housekeeping(self):
        ctx = self.context("true")
        ctx["needs"]["changes"]["outputs"]["ref_is_main"] = "true"
        ctx["steps"] = {"verdict": {"outcome": "failure"}}
        self.assertFalse(runs(CI_DOC["jobs"]["cancel-started"], Evaluator(ctx), "cancel-started"))
        steps = CI_DOC["jobs"]["ci-ok"]["steps"]
        hold = next(s for s in steps if s.get("name", "").startswith("Hold a failing verdict"))
        reconcile = next(s for s in steps if s.get("name", "").startswith("Set every other ci-ok"))
        self.assertFalse(runs(hold, Evaluator(ctx), "hold"))
        self.assertFalse(runs(reconcile, Evaluator(ctx), "reconcile"))
        ctx["inputs"]["merge-bot-staging"] = "false"
        self.assertTrue(runs(reconcile, Evaluator(ctx), "ordinary main reconcile"))

    def test_same_build_runs_only_for_a_selected_staging_dispatch(self):
        document = yaml.safe_load(workflow_text("ci-job-dispatch-two-builds.yaml"))
        job = document["jobs"]["dispatch-two-builds-same"]
        def context(event, flag, selected):
            units = {"dispatch-two-builds": {"same": [1]}} if selected else {}
            return {"github": {"event_name": event}, "inputs": {
                "merge-bot-staging": flag,
                "ci-ok-changes": json.dumps({"outputs": {"bazel_units": json.dumps(units)}})}}
        self.assertTrue(runs(job, Evaluator(context("workflow_dispatch", "true", True)), "same"))
        self.assertFalse(runs(job, Evaluator(context("workflow_dispatch", "false", True)), "same"))
        self.assertFalse(runs(job, Evaluator(context("workflow_dispatch", "true", False)), "same"))
        self.assertTrue(runs(job, Evaluator(context("merge_group", "false", True)), "same"))
        broken = copy.deepcopy(job)
        broken["if"] = broken["if"].replace(" || (github.event_name == 'workflow_dispatch' && inputs.merge-bot-staging == 'true')", "")
        self.assertFalse(runs(broken, Evaluator(context("workflow_dispatch", "true", True)), "same"))

    def test_staging_requires_its_base_and_disallows_narrow_dispatch(self):
        ref = "refs/heads/automation/merge-bot/example"
        for inputs in ({"merge-bot-staging": "true"},
                       {"merge-bot-staging": "true", "migration-base": NAMED_BASE, "two-builds-previous": OLD_SHA},
                       {"merge-bot-staging": "true", "migration-base": NAMED_BASE, "formal-models-deep": True}):
            self.assertTrue(run_changes_prefix(CI_DOC, "workflow_dispatch", ref=ref, inputs=inputs)["refused"])
        passed = run_changes_prefix(CI_DOC, "workflow_dispatch", ref=ref,
                                    inputs={"merge-bot-staging": "true", "migration-base": NAMED_BASE})
        self.assertFalse(passed["refused"])
        self.assertEqual(passed["base_env"]["MIGRATION_BASE"], NAMED_BASE)
        self.assertEqual(passed["select_env"]["BOT_STAGING"], "true")
        ordinary = run_changes_prefix(CI_DOC, "workflow_dispatch", ref=ref)
        self.assertFalse(ordinary["refused"])

    def test_scope_refuses_non_canonical_staging_values(self):
        ref = "refs/heads/automation/merge-bot/example"
        for bad in ("True", "TRUE", "yes", "1", "foo"):
            result = run_changes_prefix(CI_DOC, "workflow_dispatch", ref=ref,
                                        inputs={"merge-bot-staging": bad, "migration-base": NAMED_BASE})
            self.assertTrue(result["refused"], f"expected refusal for merge-bot-staging={bad!r}")
        for good in ("true", "false", ""):
            result = run_changes_prefix(CI_DOC, "workflow_dispatch", ref=ref,
                                        inputs={"merge-bot-staging": good, "migration-base": NAMED_BASE})
            self.assertFalse(result["refused"], f"expected acceptance for merge-bot-staging={good!r}")

    def test_scope_binds_staging_dispatch_to_uuid_intent(self):
        ref = "refs/heads/automation/merge-bot/example/1"
        valid = "019404f0-0000-7000-8000-000000000001"
        for intent, staging, refused in (
            (valid, "true", False),
            ("019404F0-0000-7000-8000-000000000001", "true", False),
            ("", "true", False),
            (valid, "false", True),
            (valid, "", True),
            ("not-a-uuid", "true", True),
            ("019404f0-0000-7000-8000-00000000000Z", "true", True),
        ):
            with self.subTest(intent=intent, staging=staging):
                result = run_changes_prefix(CI_DOC, "workflow_dispatch", ref=ref,
                    inputs={"merge-bot-intent": intent, "merge-bot-staging": staging,
                            "migration-base": NAMED_BASE})
                self.assertEqual(refused, result["refused"], result)
        self.assertIn("merge-bot-intent", CI_DOC.get("on", CI_DOC.get(True))["workflow_dispatch"]["inputs"])
        ctx = make_context(CI_DOC, "workflow_dispatch", ref=ref,
                           inputs={"merge-bot-staging": "true", "merge-bot-intent": valid})
        self.assertEqual("merge-bot check " + valid, interpolate(CI_DOC["run-name"], Evaluator(ctx)))

    def test_bot_intent_refuses_non_default_scope_inputs(self):
        ref = "refs/heads/gh-readonly-queue/main/pr-3-parent"
        inputs = {"merge-bot-staging": "true", "merge-bot-intent": "019404f0-0000-7000-8000-000000000001",
                  "migration-base": NAMED_BASE}
        accepted = run_changes_prefix(CI_DOC, "workflow_dispatch", ref=ref, inputs=inputs)
        self.assertFalse(accepted["refused"], accepted)
        for changed in ({"round-trips": "delay-1ms"}, {"round-trips": "sample-alone"}, {"every-job": True},
                        {"formal-models-models": "not-default"}):
            with self.subTest(changed=changed):
                result = run_changes_prefix(CI_DOC, "workflow_dispatch", ref=ref, inputs={**inputs, **changed})
                self.assertTrue(result["refused"], result)
                self.assertEqual("scope", result["step"])

    def test_staging_base_requires_ancestry(self):
        step = next(s for s in CI_DOC["jobs"]["changes"]["steps"] if s.get("id") == "base")
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            script = root / ".github/scripts/edited-migrations-base.sh"
            script.parent.mkdir(parents=True)
            script.write_text('#!/bin/sh\nprintf "%s" "$*" > "$PROBE"\nprintf "%s\\n" "$MIGRATION_BASE"\n')
            script.chmod(0o755)
            for value, expected in (("true", "--require-ancestor"), ("false", "")):
                probe = root / "probe"
                output = root / "output"
                env = {"PATH": os.environ["PATH"], "GITHUB_EVENT_NAME": "workflow_dispatch",
                       "MIGRATION_BASE": NAMED_BASE, "BOT_STAGING": value,
                       "GITHUB_OUTPUT": str(output), "PROBE": str(probe)}
                subprocess.run(["bash", "-c", step["run"]], cwd=root, env=env, check=True)
                self.assertEqual(probe.read_text(), expected)
                self.assertIn(f"sha={NAMED_BASE}", output.read_text())

    def test_staging_planner_uses_merged_range(self):
        step = next(s for s in CI_DOC["jobs"]["changes"]["steps"] if s.get("id") == "select")
        prefix = step["run"].split('mkdir -p "$RUNNER_TEMP/configured-plan"', 1)[0]
        def mode(flag):
            env = {"PATH": os.environ["PATH"], "GITHUB_EVENT_NAME": "workflow_dispatch",
                   "GITHUB_REF": "refs/heads/automation/merge-bot/example", "BOT_STAGING": flag}
            result = subprocess.run(["bash", "-c", prefix + '\nprintf "%s" "$mode"'], env=env,
                                    capture_output=True, text=True, check=True)
            return result.stdout
        self.assertEqual(mode("true"), "merged-range")
        self.assertEqual(mode("false"), "head")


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
        self.assertEqual(len(positions), 4)
        expected = {("success", "true"): (True,) * 4, ("success", "false"): (False,) * 4,
                    ("failure", "false"): (True,) * 4, ("cancelled", "false"): (True,) * 4}
        self.assertEqual(self.lint_notices(document, positions), expected)
        # Broken copy: the notices step that dropped the fail-open term skips when changes failed.
        broken = broken_workflow("ci-job-lint.yaml",
                                 f"        if: {self.NOTICES}\n        run: .github/scripts/harness-pool.sh start go-release-notices",
                                 "        if: inputs.go_notices == 'true'\n        run: .github/scripts/harness-pool.sh start go-release-notices")
        self.assertNotEqual(self.lint_notices(broken, positions), expected)
        self.assertEqual(self.lint_notices(broken, positions)[("failure", "false")], (True, False, True, True))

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
        self.assertEqual(failed, {"daemon-go-legs": (1, 2, 3), "daemon-go-race-legs": (1, 2, 3, 4),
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
        # step's name and proof pick the memory-guard plan step: the workflow-regression and
        # held-merge-close plan steps have the same gate.
        broken = broken_workflow("ci-job-daemon-go.yaml",
                                 "        name: Read whether this run selected the memory-guard kill retry tests\n"
                                 "        if: ${{ !cancelled() && fromJSON(inputs.ci-ok-changes || '{}').result == 'success' }}\n"
                                 "        uses: ./.github/actions/ci-unit-result\n        with:\n          proof: memory-guard-kill-retry",
                                 "        name: Read whether this run selected the memory-guard kill retry tests\n"
                                 "        if: ${{ !cancelled() }}\n"
                                 "        uses: ./.github/actions/ci-unit-result\n        with:\n          proof: memory-guard-kill-retry")
        self.assertTrue(self.memory_guard_plan(broken, "merge_group", changes_input("failure")))

    def test_workflow_regression_proof_skips_a_failed_changes(self):
        # The legs run whole after a failed `changes`, but the native proof's plan step reads no
        # configured plan then, so its consumer is skipped and supplies no proof.
        document = yaml.safe_load(workflow_text("ci-job-daemon-go.yaml"))
        plans = [step for step in document["jobs"]["daemon-go-legs"]["steps"]
                 if step.get("id") == "workflow-regression-plan"]
        self.assertEqual(len(plans), 1)

        def plan_runs(doc, result):
            step = [s for s in doc["jobs"]["daemon-go-legs"]["steps"] if s.get("id") == "workflow-regression-plan"][0]
            ctx = called_context("merge_group", {"ci-ok-changes": changes_input(result, {"daemon-go": {"legs": [1]}})})
            return runs(step, Evaluator(ctx), "workflow-regression plan")

        self.assertEqual({result: plan_runs(document, result) for result in ("success", "failure", "cancelled")},
                         {"success": True, "failure": False, "cancelled": False})
        consumer = document["jobs"]["unit-workflow-regression"]
        for state, expected in (("planned", True), ("absent", False), ("", False)):
            ctx = called_context("merge_group", {"ci-ok-changes": changes_input("success")})
            ctx["needs"] = {"daemon-go-legs": {"result": "success", "outputs": {"workflow_regression": state}}}
            self.assertEqual(runs(consumer, Evaluator(ctx), "unit-workflow-regression"), expected, state)
        broken = broken_workflow("ci-job-daemon-go.yaml",
                                 "        if: ${{ !cancelled() && fromJSON(inputs.ci-ok-changes || '{}').result == 'success' }}\n"
                                 "        uses: ./.github/actions/ci-unit-result\n        with:\n          proof: workflow-regression",
                                 "        if: ${{ !cancelled() }}\n"
                                 "        uses: ./.github/actions/ci-unit-result\n        with:\n          proof: workflow-regression")
        self.assertTrue(plan_runs(broken, "failure"))

    def text_checks(self, document, event, changes):
        ctx = called_context(event, {"ci-ok-changes": changes})
        return {job: runs(document["jobs"][job], Evaluator(ctx), job)
                for job in ("text-checks", "text-checks-daemon-textcheck")}

    def test_fail_open_text_checks_sub_jobs(self):
        document = yaml.safe_load(workflow_text("ci-job-text-checks.yaml"))
        both = {"text-checks": True, "text-checks-daemon-textcheck": True}
        neither = {"text-checks": False, "text-checks-daemon-textcheck": False}
        held = {"text-checks": True, "text-checks-daemon-textcheck": False}
        daemon = {"text-checks": False, "text-checks-daemon-textcheck": True}
        for changes, expected in ((changes_input("failure"), both), (changes_input("success", {}), neither),
                                  (changes_input("success", {"text-checks": {"text-checks": [1]}}), held),
                                  (changes_input("success", {"text-checks": {"daemon-textcheck": [1]}}), daemon)):
            self.assertEqual(self.text_checks(document, "merge_group", changes), expected, changes)
        # A pull request runs the daemon's text checks alone: the held job skips whether changes
        # failed or reached its unit.
        for changes in (changes_input("failure"),
                        changes_input("success", {"text-checks": {"text-checks": [1], "daemon-textcheck": [1]}})):
            self.assertEqual(self.text_checks(document, "pull_request", changes), daemon, changes)
        # Broken copies: each job's fail-open term, and the held job's pull-request guard.
        held_if = ("    if: github.event_name != 'pull_request' && (fromJSON(inputs.ci-ok-changes || '{}').result != 'success'"
                   " || fromJSON(fromJSON(inputs.ci-ok-changes || '{}').outputs.bazel_units || '{}')['text-checks']['text-checks'] != null)")
        no_held_term = broken_workflow("ci-job-text-checks.yaml", held_if,
                                       "    if: github.event_name != 'pull_request' && fromJSON(fromJSON(inputs.ci-ok-changes || '{}').outputs.bazel_units || '{}')['text-checks']['text-checks'] != null")
        self.assertFalse(self.text_checks(no_held_term, "merge_group", changes_input("failure"))["text-checks"])
        no_daemon_term = broken_workflow("ci-job-text-checks.yaml",
                                         "    if: fromJSON(inputs.ci-ok-changes || '{}').result != 'success' || ",
                                         "    if: ")
        self.assertFalse(self.text_checks(no_daemon_term, "merge_group", changes_input("failure"))["text-checks-daemon-textcheck"])
        no_guard = broken_workflow("ci-job-text-checks.yaml", held_if,
                                   held_if.replace("github.event_name != 'pull_request' && ", ""))
        self.assertTrue(self.text_checks(no_guard, "pull_request", changes_input("failure"))["text-checks"])


class BrowserProducerAdmission(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.path = REPO / ".github/workflows/dispatch-browser.yaml"
        cls.document = yaml.safe_load(cls.path.read_text())

    def context(self, lane, unit=None, *, direct=False, event=None):
        caller = "dispatch-browser-pr" if lane == "pull-request" else "dispatch-browser"
        units = {caller: {unit: [1]}} if unit else {}
        context = {
            "github": {"event_name": event or ("pull_request" if lane == "pull-request" else "merge_group")},
            "inputs": {"job": caller, "lane": lane,
                       "ci-ok-changes": "" if direct else json.dumps({"result": "success", "outputs": {"bazel_units": json.dumps(units)}})},
            "needs": {name: {"result": "skipped", "outputs": {}} for name in self.document["jobs"]},
            "steps": Succeeded(),
        }
        for name in self.document["jobs"]["merge"]["needs"]:
            job = self.document["jobs"][name]
            if runs(job, Evaluator(context), f"browser producer {name}"):
                context["needs"][name]["result"] = "success"
        return context

    def admitted(self, document, context):
        return {name for name, job in document["jobs"].items()
                if runs(job, Evaluator(context), f"browser job {name}")}

    def test_each_consumer_keeps_only_its_jobs_and_merge(self):
        for lane, unit, expected in (
            ("pull-request", None, set()),
            ("pull-request", "ask-card", {"ask-card"}),
            ("pull-request", "embedder", {"embedder"}),
            ("pull-request", "shard", {"shard", "merge"}),
            ("full", "visual", {"visual"}),
            ("full", "multiprocess", {"multiprocess"}),
            ("full", "multiprocess-witness", {"multiprocess-witness"}),
            ("full", "alone", {"alone", "merge"}),
            ("full", "shard", {"shard", "merge"}),
            ("full", "embedder", {"embedder"}),
            ("full", "ask-card", set()),
            ("pull-request", "alone", set()),
            ("pull-request", "multiprocess-witness", set()),
        ):
            with self.subTest(lane=lane, unit=unit):
                self.assertEqual(self.admitted(self.document, self.context(lane, unit)), expected)
        for lane, expected in (
            ("pull-request", {"shard", "embedder", "ask-card", "merge"}),
            ("full", {"shard", "alone", "multiprocess", "multiprocess-witness", "embedder", "visual", "merge"}),
        ):
            self.assertEqual(self.admitted(self.document, self.context(lane, direct=True)), expected)

    def test_catching_jobs_remain_admitted_on_pull_requests_and_groups(self):
        for unit in ("alone", "visual", "multiprocess"):
            for event in ("pull_request", "merge_group", "workflow_dispatch"):
                with self.subTest(unit=unit, event=event):
                    context = self.context("full", unit, event=event)
                    self.assertIn(unit, self.admitted(self.document, context))
            broken = yaml.safe_load(self.path.read_text())
            broken["jobs"][unit]["if"] = (
                "github.event_name != 'pull_request' && (" + broken["jobs"][unit]["if"] + ")"
            )
            self.assertNotIn(unit, self.admitted(broken, self.context("full", unit, event="pull_request")))

    def test_redundant_full_jobs_wait_for_group_events(self):
        for unit in ("embedder",):
            with self.subTest(unit=unit):
                pr = self.context("full", unit, event="pull_request")
                self.assertNotIn(unit, self.admitted(self.document, pr))
                for event in ("merge_group", "workflow_dispatch"):
                    self.assertIn(unit, self.admitted(self.document, self.context("full", unit, event=event)))
                broken = yaml.safe_load(self.path.read_text())
                guard = "(inputs.job != 'dispatch-browser' || github.event_name != 'pull_request') && "
                self.assertIn(guard, broken["jobs"][unit]["if"])
                broken["jobs"][unit]["if"] = broken["jobs"][unit]["if"].replace(guard, "", 1)
                self.assertIn(unit, self.admitted(broken, pr))

    def test_admitted_shard_runs_its_steps_and_uploads(self):
        steps = self.document["jobs"]["shard"]["steps"]
        normal = [step for step in steps if (step.get("with") or {}).get("unit") == "shard"]
        direct_step = next(step for step in steps if "the leg's target by name" in step.get("name", ""))
        uploads = [step for step in steps if str(step.get("uses", "")).startswith("actions/upload-artifact@")]
        record = next(step for step in steps if step.get("name") == "Restore the shard's test outputs")
        self.assertEqual(len(normal), 2)
        self.assertEqual(len(uploads), 3)
        for lane in ("pull-request", "full"):
            for direct in (False, True):
                with self.subTest(lane=lane, direct=direct):
                    context = self.context(lane, "shard", direct=direct)
                    self.assertIn("shard", self.admitted(self.document, context))
                    self.assertEqual(sum(runs(step, Evaluator(context), "normal shard step") for step in normal),
                                     0 if direct else 1)
                    self.assertEqual(runs(direct_step, Evaluator(context), "direct shard step"), direct)
                    self.assertTrue(runs(record, Evaluator(context, failure=True), "shard record"))
                    self.assertTrue(all(runs(step, Evaluator(context, failure=True), "shard upload")
                                        for step in uploads))
            self.assertNotIn("shard", self.admitted(self.document, self.context(lane, "visual")))

    def test_shard_runtime_projection_builds_its_own_program(self):
        # A job with no remote cache, a fork's or the nightly's, gets no runtime-inputs from
        # setup-bazel, so $RUNNER_TEMP holds none here: the step must build the program itself.
        step = next(step for step in self.document["jobs"]["shard"]["steps"]
                    if step.get("id") == "browser-inputs")
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / "runner-temp").mkdir()
            execution_root = root / "execroot"
            program = execution_root / "bazel-out/bin/runtime-inputs"
            program.parent.mkdir(parents=True)
            program.write_text(
                "#!/bin/bash\nset -eu\n"
                "case \"$1\" in\n"
                "browser) printf '%s\\n' \"$@\" > \"$CALLS\"; "
                "printf 'LEGION_SERVICE_IMAGES=images-key\\nLEGION_SERVICE_SETTINGS=settings-key\\n' ;;\n"
                "*) exit 1 ;;\nesac\n")
            program.chmod(0o755)
            fake_bin = root / "fake-bin"
            fake_bin.mkdir()
            bazel = fake_bin / "bazel"
            bazel.write_text(
                "#!/bin/bash\nset -eu\n"
                "printf '%s\\n' \"$*\" >> \"$BAZEL_CALLS\"\n"
                "case \"$1\" in\n"
                "build) ;;\n"
                "info) printf '%s\\n' \"$EXECUTION_ROOT\" ;;\n"
                "cquery) printf 'bazel-out/bin/runtime-inputs\\n' ;;\n"
                "*) exit 1 ;;\nesac\n")
            bazel.chmod(0o755)
            output, environment, calls, bazel_calls = (
                root / name for name in ("output", "environment", "calls", "bazel-calls"))
            command = interpolate(step["run"], Evaluator(self.context("full", direct=True)))
            shell = step.get("shell", "sh")
            shell_flags = ["-euo", "pipefail"] if shell == "bash" else ["-eu"]
            result = subprocess.run([shell, *shell_flags, "-c", command],
                                    env={**os.environ, "PATH": f"{fake_bin}:{os.environ['PATH']}",
                                         "RUNNER_TEMP": str(root / "runner-temp"),
                                         "GITHUB_OUTPUT": str(output), "GITHUB_ENV": str(environment),
                                         "CALLS": str(calls), "BAZEL_CALLS": str(bazel_calls),
                                         "EXECUTION_ROOT": str(execution_root)},
                                    text=True, capture_output=True)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertIn("build --config=ci //tools/bazelci/cmd/runtime-inputs",
                          bazel_calls.read_text().splitlines())
            self.assertEqual(calls.read_text().splitlines(), ["browser", "full"])
            self.assertEqual(environment.read_text(),
                             "LEGION_SERVICE_IMAGES=images-key\nLEGION_SERVICE_SETTINGS=settings-key\n")

    def test_browser_calls_only_current_bazel_test_inputs(self):
        action = yaml.safe_load((REPO / ".github/actions/bazel-test/action.yml").read_text())
        for job in self.document["jobs"].values():
            for step in job.get("steps", []):
                if step.get("uses") == "./.github/actions/bazel-test":
                    self.assertLessEqual(set(step.get("with", {})), set(action["inputs"]))

    def test_merge_uses_producer_results_and_obeys_cancellation(self):
        merge = self.document["jobs"]["merge"]
        unselected = self.context("pull-request", "embedder")
        self.assertEqual(unselected["needs"]["shard"]["result"], "skipped")
        self.assertEqual(unselected["needs"]["alone"]["result"], "skipped")
        self.assertFalse(runs(merge, Evaluator(unselected), "merge with skipped producers"))
        for status in ("success", "failure", "cancelled"):
            with self.subTest(status=status):
                selected = self.context("pull-request", "shard")
                selected["needs"]["shard"]["result"] = status
                self.assertTrue(runs(merge, Evaluator(selected), "merge with admitted shard"))
                self.assertFalse(runs(merge, Evaluator(selected, cancelled=True), "cancelled merge"))
        alone = self.context("full", "alone")
        self.assertTrue(runs(merge, Evaluator(alone), "merge with admitted alone"))
        alone["needs"]["alone"]["result"] = "skipped"
        self.assertFalse(runs(merge, Evaluator(alone), "merge with skipped alone"))


# A merge bot staging dispatch: ci.yaml by workflow_dispatch on the bot's staging ref, with the
# inputs the bot gives it. Its ci-ok (dispatch) stands where an attempt-1 merge_group run's ci-ok
# stood, so it must run all that run runs for the same `changes` outputs.
BOT_INTENT = "019404f0-0000-7000-8000-000000000001"
STAGING_REF = f"refs/heads/automation/merge-bot/{BOT_INTENT}/1"
STAGING_INPUTS = {"merge-bot-staging": "true", "merge-bot-intent": BOT_INTENT, "migration-base": NAMED_BASE}
# Every path of a pull request's payload the modelled contexts read, each null: neither event
# carries a pull request, and GitHub reads a property of a missing object as null.
NO_PULL_REQUEST = {"number": None, "draft": None, "base": {"sha": None},
                   "head": {"sha": None, "repo": {"full_name": None}}}
STATUS_CALL = re.compile(r"\b(?:always|success|failure|cancelled)\s*\(", re.I)
EVENT_TERM = re.compile(r"github\.|merge-bot-staging", re.I)
# The job's state at a step: every step before it succeeded, one failed, or the run was cancelled.
STEP_STATES = ({}, {"failure": True}, {"cancelled": True})
LITERAL_OUTPUT = re.compile(r"\b(needs|steps)\.([\w-]+)\.outputs\.([\w-]+)\s*==\s*'([^']*)'")
LITERAL_OUTCOME = re.compile(r"\bsteps\.([\w-]+)\.outcome\s*==\s*'([^']*)'")
RUNNER = {"temp": "/runner/temp"}


def attempt_one_github(event):
    """github as attempt 1 of a merge group's run, or of a merge bot staging dispatch, sees it."""
    staging = event == "workflow_dispatch"
    return {"event_name": event, "sha": NEW_SHA, "run_id": "46000000001", "run_attempt": "1",
            "repository": "cybermonklabs/legion",
            "ref": STAGING_REF if staging else f"refs/heads/gh-readonly-queue/main/pr-1-{OLD_SHA}",
            "event": {"pull_request": NO_PULL_REQUEST,
                      "merge_group": {"base_sha": None if staging else GROUP_AHEAD}}}


def step_labels(steps):
    """Each step's name, else its id, else the action it uses without its ref, else its place; a
    label repeated in one job is numbered from its second use."""
    seen, labels = {}, []
    for index, step in enumerate(steps):
        label = (step.get("name") or step.get("id") or str(step.get("uses") or "").split("@")[0]
                 or f"step {index + 1}")
        seen[label] = seen.get(label, 0) + 1
        labels.append(label if seen[label] == 1 else f"{label} ({seen[label]})")
    return labels


def needs_of(job):
    given = job.get("needs") or []
    return [given] if isinstance(given, str) else list(given)


def in_order(jobs):
    """The jobs' names, each after every job it needs."""
    placed = []

    def place(name):
        if name not in placed:
            for need in needs_of(jobs[name]):
                place(need)
            placed.append(name)
    for name in jobs:
        place(name)
    return placed


def row_key(row):
    return json.dumps(row, sort_keys=True, default=lambda value: f"<{getattr(value, 'description', value)}>")


class AttemptOne:
    """What one attempt-1 run of ci.yaml runs, as a merge group's run or as a merge bot staging
    dispatch: each job, the legs of each job's matrix, each step, and each step of a local composite
    action a step uses, in ci.yaml and in every workflow it calls, keyed by where each is. The
    `changes` job's ref and scope steps run as Actions runs them; its base step names MERGE_BASE
    and its select step answers `select`, so the two events read one comparison and one plan.

    A job's `if:` is read as GitHub reads it: with no status function it also needs every job it
    needs to have succeeded. A step's is read in each of STEP_STATES. With `literal`, each
    `needs.<job>.outputs.<name>`, `steps.<id>.outputs.<name>` and `steps.<id>.outcome` an `if:`
    compares with a literal holds that literal, so a gate on a value only the run writes is read
    open too. A condition or matrix the reader refuses (env, a step's conclusion, JSON a step
    writes) is kept as the refusal, the inputs it reads and whether it reads the event, so the two
    events agree on it only where it reads the same inputs and no event term."""

    # The checkout's documents, read once for every run; a run reads them and changes none.
    checkout = {}

    def __init__(self, event, select, changes_result, *, literal, documents=None):
        self.event, self.select, self.changes_result, self.literal = event, select, changes_result, literal
        self.documents = dict(documents or {})
        self.github = attempt_one_github(event)
        self.verdicts = {}
        self.outputs = None

    def document(self, path):
        if path in self.documents:
            return self.documents[path]
        if path not in self.checkout:
            self.checkout[path] = yaml.safe_load((REPO / path).read_text())
        return self.checkout[path]

    def condition(self, holder, context, where, **state):
        try:
            return runs(holder, Evaluator(context, **state), where)
        except Refused as error:
            return self.unreadable(holder.get("if"), context, error)

    @staticmethod
    def unreadable(read, context, error):
        text = read if isinstance(read, str) else json.dumps(read)
        inputs = context.get("inputs") or {}
        reads = tuple(sorted((name, row_key(inputs.get(name)))
                             for name in set(re.findall(r"\binputs\.([\w-]+)", text))))
        return ("unreadable", str(error), reads, bool(EVENT_TERM.search(text)))

    def held_steps(self, steps):
        held = {}
        for step in steps if self.literal else []:
            text = str(step.get("if", ""))
            for kind, step_id, name, value in LITERAL_OUTPUT.findall(text):
                if kind == "steps":
                    held.setdefault(step_id, {"outcome": "success", "outputs": {}})["outputs"][name] = value
            for step_id, value in LITERAL_OUTCOME.findall(text):
                held.setdefault(step_id, {"outcome": "success", "outputs": {}})["outcome"] = value
        return Succeeded(held)

    def held_needs(self, jobs):
        held = {}
        for job in jobs.values() if self.literal else []:
            for kind, name, output, value in LITERAL_OUTPUT.findall(str(job.get("if", ""))):
                if kind == "needs":
                    held.setdefault(name, {})[output] = value
        return held

    def run(self):
        ci = self.document(".github/workflows/ci.yaml")
        inputs = dispatch_inputs(ci, self.event, STAGING_INPUTS if self.event == "workflow_dispatch" else None)
        context = {"github": self.github, "inputs": inputs, "runner": RUNNER}
        self.jobs("ci.yaml:", ci["jobs"], context, {"changes": self.changes(ci["jobs"]["changes"], context)})
        return self.verdicts

    def changes(self, job, context):
        key = "ci.yaml:changes"
        steps = {step["id"]: Skipped() for step in job["steps"] if step.get("id")}
        context = dict(context, steps=steps)
        self.verdicts[key] = self.condition(job, context, key)
        given = {"base": {"sha": MERGE_BASE}, "select": self.select}
        with tempfile.TemporaryDirectory() as tmp:
            for step, label in zip(job["steps"], step_labels(job["steps"])):
                where = f"{key} / {label}"
                verdict = tuple(self.condition(step, context, where, **state) for state in STEP_STATES)
                self.verdicts[where] = verdict
                if verdict[0] is not True or not step.get("id"):
                    continue
                if step["id"] in ("ref", "scope"):
                    out = Path(tmp) / step["id"]
                    out.write_text("")
                    env = {"PATH": os.environ.get("PATH", "/usr/bin:/bin"), "GITHUB_EVENT_NAME": self.event,
                           "GITHUB_REF": self.github["ref"], "GITHUB_SHA": NEW_SHA, "GITHUB_OUTPUT": str(out),
                           **evaluated_env(step, Evaluator(context))}
                    done = subprocess.run(["bash", "-c", step["run"]], env=env, capture_output=True, text=True)
                    if done.returncode != 0:
                        raise AssertionError(f"{self.event}: {where} refused the run: {done.stderr}")
                    steps[step["id"]] = {"outcome": "success", "outputs": parse_github_output(out)}
                else:
                    steps[step["id"]] = {"outcome": "success", "outputs": dict(given.get(step["id"], {}))}
        self.outputs = {name: text_of(interpolate(value, Evaluator(context))) for name, value in job["outputs"].items()}
        return {"result": self.changes_result, "outputs": self.outputs if self.changes_result == "success" else {}}

    def jobs(self, prefix, jobs, context, decided=None):
        decided, held = dict(decided or {}), self.held_needs(jobs)
        for name in in_order(jobs):
            if name in decided:
                continue
            job, key = jobs[name], f"{prefix}{name}"
            job_context = dict(context, needs={need: decided[need] for need in needs_of(job)})
            if not STATUS_CALL.search(str(job.get("if", ""))) and any(
                    need["result"] != "success" for need in job_context["needs"].values()):
                ran = False
            else:
                ran = self.condition(job, job_context, key)
            self.verdicts[key] = ran
            decided[name] = {"result": "success" if ran is True else "skipped",
                             "outputs": dict(held.get(name, {})) if ran is True else {}}
            if ran is not True:
                continue
            if "uses" in job:
                path = job["uses"].removeprefix("./")
                called = self.document(path)
                inputs = workflow_inputs(called, job.get("with") or {}, job_context)
                self.jobs(f"{key} > {Path(path).name}:", called["jobs"],
                          {"github": self.github, "inputs": inputs, "runner": RUNNER})
            else:
                self.legs(key, job, job_context)

    def legs(self, key, job, context):
        matrix = (job.get("strategy") or {}).get("matrix")
        if matrix is None:
            self.steps(key, job.get("steps") or [], context)
            return
        try:
            rows, _ = resolved_matrix(matrix, Evaluator(context))
            self.verdicts[f"{key} legs"] = frozenset(row_key(row) for row in rows)
        except Refused as error:
            rows = [{}]
            self.verdicts[f"{key} legs"] = self.unreadable(matrix, context, error)
        for row in rows:
            self.steps(f"{key} [{row_key(row)}]", job.get("steps") or [], dict(context, matrix=row))

    def steps(self, key, steps, context):
        context = dict(context, steps=self.held_steps(steps))
        for step, label in zip(steps, step_labels(steps)):
            where = f"{key} / {label}"
            verdict = tuple(self.condition(step, context, where, **state) for state in STEP_STATES)
            self.verdicts[where] = verdict
            uses = str(step.get("uses") or "")
            if uses.startswith("./.github/actions/") and True in verdict:
                self.action(where, uses, step.get("with") or {}, context)

    def action(self, key, uses, given, context):
        document = self.document(uses.removeprefix("./") + "/action.yml")
        declared = {str(name): (spec or {}).get("default", "") for name, spec in (document.get("inputs") or {}).items()}
        inputs = {}
        for name, value in [*declared.items(), *((str(name), value) for name, value in given.items())]:
            try:
                inputs[name] = text_of(interpolate(value, Evaluator(context)))
            except Refused:
                inputs.pop(name, None)
        steps = (document.get("runs") or {}).get("steps") or []
        self.steps(f"{key} > {uses.removeprefix('./.github/actions/')}", steps,
                   {"github": self.github, "inputs": inputs, "runner": RUNNER})


def left_out(group, staging):
    """Each key whose job, leg or step the merge group's run runs and the staging dispatch does
    not. A refusal counts as run unless the dispatch refused it the same way and it reads no event."""
    def missed(ours, theirs):
        if isinstance(ours, tuple) and ours[:1] == ("unreadable",):
            return ours[3] or theirs != ours
        return ours is True and theirs is not True

    found = []
    for key, ours in group.items():
        theirs = staging.get(key)
        if isinstance(ours, frozenset):
            gone = ours - theirs if isinstance(theirs, frozenset) else ours
            found.extend(f"{key} [{row}]" for row in sorted(gone))
        elif isinstance(ours, tuple) and ours[:1] != ("unreadable",):
            theirs = theirs if isinstance(theirs, tuple) else (None,) * len(ours)
            if any(missed(one, other) for one, other in zip(ours, theirs)):
                found.append(key)
        elif missed(ours, theirs):
            found.append(key)
    return found


def covered(key, owners):
    """The entry of owners that is key or holds it: a job's steps, legs and called jobs, or a
    step's composite action steps."""
    return next((owner for owner in owners if key == owner or key.startswith(owner + " ")), None)


class StagingVerdictNames(unittest.TestCase):
    """The merge bot's staging gates, merge-bot-check's staging verdicts and the merge bot runtime
    stand-in's verdict jobs are the names ci.yaml gives its ci-ok, pr-title and private-names jobs on
    a merge-bot staging dispatch, so none can require or serve a job ci.yaml does not make."""

    BOT = REPO / "packages/envoy/internal/dispatch/mergebot/staging_judge.go"
    CHECKER = REPO / "packages/envoy/cmd/merge-bot-check/staging.go"
    STAND_IN = REPO / "packages/envoy/cmd/dispatch/testdata/merge-bot-runtime/jobs.json"

    @staticmethod
    def named(document):
        """Each verdict job's name as GitHub evaluates it on the bot's dispatch: event
        workflow_dispatch, merge-bot-staging true, the bot's intent, and a staging ref, not main."""
        evaluator = Evaluator({
            "github": {"event_name": "workflow_dispatch", "run_attempt": "1"},
            "inputs": {"merge-bot-staging": "true", "merge-bot-intent": "019b0234-1234-7000-8000-000000000001",
                       "formal-models-deep": False, "migration-base": NAMED_BASE},
            "needs": {"changes": {"outputs": {"ref_is_main": "false"}}},
        })
        return {job: text_of(interpolate(document["jobs"][job].get("name", job), evaluator))
                for job in ("ci-ok", "pr-title", "private-names")}

    def checker(self):
        found = re.search(r"var stagingVerdicts = \[\]string\{([^}]*)\}", self.CHECKER.read_text())
        self.assertIsNotNone(found, f"{self.CHECKER} declares no stagingVerdicts")
        return set(re.findall(r'"([^"]+)"', found.group(1)))

    def bot(self):
        """The bot's gate constants: StagingCIOKCheck and StagingPrivateNamesCheck."""
        text = self.BOT.read_text()
        gates = {}
        for name in ("StagingCIOKCheck", "StagingPrivateNamesCheck"):
            found = re.search(rf'^\s*{name}\s*=\s*"([^"]+)"', text, re.M)
            self.assertIsNotNone(found, f"{self.BOT} declares no {name}")
            gates[name] = found.group(1)
        return gates

    def stand_in(self):
        return {name for name in json.loads(self.STAND_IN.read_text()) if name.endswith(" (dispatch)")}

    def test_the_bot_the_checker_and_the_stand_in_name_ci_yamls_verdict_jobs(self):
        named = self.named(CI_DOC)
        self.assertEqual(len(set(named.values())), 3, named)
        self.assertEqual(self.bot(), {"StagingCIOKCheck": named["ci-ok"], "StagingPrivateNamesCheck": named["private-names"]})
        self.assertEqual(self.checker(), set(named.values()))
        self.assertEqual(self.stand_in(), set(named.values()))

    def test_a_verdict_job_renamed_in_ci_yaml_is_caught(self):
        broken = copy.deepcopy(CI_DOC)
        broken["jobs"]["private-names"]["name"] = broken["jobs"]["private-names"]["name"].replace(
            "'private-names (dispatch)'", "'private-names (staging)'")
        self.assertNotEqual(self.named(broken), self.named(CI_DOC))
        self.assertNotEqual(self.checker(), set(self.named(broken).values()))


class StagingRunsWhatAMergeGroupRuns(unittest.TestCase):
    """A staging dispatch runs every job, leg and step an attempt-1 merge group runs, for the same
    `changes` outputs, in ci.yaml and every workflow and composite action it calls, but the
    MERGE_GROUP_ONLY work, each entry with why the dispatch does without it."""

    MERGE_GROUP_ONLY = {
        "ci.yaml:cancel-started":
            "force-cancels the merge-group runs the queue replaced (cancel-started-act.sh); a staging "
            "dispatch is no queue group and its recovery is the bot's intent (the run's concurrency group)",
        "ci.yaml:ci-ok / Hold a failing verdict until this group is the front of the queue":
            "waits for GitHub's queue to reach the group (ci-ok-hold.sh); the bot orders its own stagings",
        "ci.yaml:ci-ok / Set every other ci-ok on this head to this job's conclusion":
            "reconciles the required ci-ok name on a group's head; a staging run reports ci-ok "
            "(dispatch) on a staging ref, which no ruleset reads (ci_workflow_rules.reconcile_condition)",
        "ci.yaml:lint > ci-job-lint.yaml:lint / Find main's commit under this merge group":
            "a group's base; a staging dispatch's base is the changes job's, from migration-base, which "
            "the next two steps read (StagingRange.test_lint_staging_uses_router_base_and_ordinary_dispatch_stays_skipped)",
        "ci.yaml:tool-fallback > ci-job-tool-fallback.yaml:tool-fallback / Find main's commit under this merge group":
            "a group's base; on a staging dispatch 'Require the staging base' and the checkout read the "
            "changes job's base (StagingRange.test_fallback_checkout_uses_router_base_only_for_staging)",
        "ci.yaml:pr-title / actions/checkout":
            "pr-title's text check of every pull request the group lands, outside every ci-ok's "
            "accounting (CI_OK_EXEMPT): the ruleset's pr-title stays on the merge group the bot enters, "
            "and the bot requires pr-title at each member's head (workflow_paths.BOT_READINESS_CHECKS)",
        "ci.yaml:pr-title / Check the pull request's title, body, branch name, commits, comments and reviews":
            "the same check as the entry above",
    }

    @classmethod
    def setUpClass(cls):
        catalog = json.loads((REPO / ".github/ci/configurations.json").read_text())
        units = {}
        for configuration in catalog["configurations"]:
            legs = list(range(1, len(configuration["executor"]["matrix"]) + 1))
            for pattern_set in configuration["pattern_sets"]:
                caller, unit = pattern_set["from"].split("/", 1)
                units.setdefault(caller, {})[unit] = legs
        reads = sorted({name for value in CI_DOC["jobs"]["changes"]["outputs"].values()
                        for name in re.findall(r"steps\.select\.outputs\.([\w-]+)", value)})

        def select(answer, bazel_units):
            return {**{name: answer for name in reads}, "bazel_units": json.dumps(bazel_units),
                    "planner_failed": "false", "held_back": "{}", "pull_request_legs": "{}"}
        cls.reads = reads
        cls.scenarios = {"every unit selected": (select("true", units), "success"),
                         "no unit selected": (select("false", {}), "success"),
                         "changes failed": ({}, "failure")}

    def runs_of(self, scenario, literal, documents=None):
        select, result = self.scenarios[scenario]
        return tuple(AttemptOne(event, select, result, literal=literal, documents=documents)
                     for event in ("merge_group", "workflow_dispatch"))

    def gaps(self, documents=None, scenarios=None):
        """Each key a merge group runs and a staging dispatch does not, with the scenarios it is
        left out in."""
        found = {}
        for scenario in scenarios or self.scenarios:
            for literal in (False, True):
                group, staging = self.runs_of(scenario, literal, documents)
                for key in left_out(group.run(), staging.run()):
                    found.setdefault(key, []).append(f"{scenario}{' (literal outputs)' if literal else ''}")
        return found

    def unexcused(self, found):
        return {key: where for key, where in found.items() if covered(key, self.MERGE_GROUP_ONLY) is None}

    @staticmethod
    def listed(found):
        """One line per outermost key left out, with the scenarios, and how many keys under it."""
        lines = []
        for key, where in sorted(found.items()):
            if covered(key, [other for other in found if other != key]) is None:
                under = sum(1 for other in found if other != key and covered(other, [key]))
                lines.append(f"\n  {key}  [{'; '.join(where)}]" + (f" and {under} under it" if under else ""))
        return "".join(lines)

    def test_changes_answers_both_events_alike(self):
        for scenario in self.scenarios:
            with self.subTest(scenario=scenario):
                group, staging = self.runs_of(scenario, False)
                group.run(), staging.run()
                self.assertEqual(set(group.outputs), set(CI_DOC["jobs"]["changes"]["outputs"]))
                self.assertEqual(group.outputs, staging.outputs)
        select = next(s for s in CI_DOC["jobs"]["changes"]["steps"] if s.get("id") == "select")
        prefix = select["run"].split('mkdir -p "$RUNNER_TEMP/configured-plan"', 1)[0]
        modes = {}
        for event in ("merge_group", "workflow_dispatch"):
            github = attempt_one_github(event)
            env = {"PATH": os.environ["PATH"], "GITHUB_EVENT_NAME": event, "GITHUB_REF": github["ref"],
                   "BOT_STAGING": "true" if event == "workflow_dispatch" else ""}
            modes[event] = subprocess.run(["bash", "-c", prefix + '\nprintf "%s" "$mode"'], env=env,
                                          capture_output=True, text=True, check=True).stdout
        self.assertEqual(modes, {"merge_group": "merged-range", "workflow_dispatch": "merged-range"})

    def test_staging_runs_every_job_leg_and_step_a_merge_group_runs(self):
        group, staging = self.runs_of("every unit selected", False)
        group_verdicts = group.run()
        # An instrument that read nothing proves nothing: the walk reaches every job of ci.yaml and
        # every workflow and composite action it calls.
        self.assertEqual({key.split(" ", 1)[0] for key in group_verdicts if key.startswith("ci.yaml:")},
                         {f"ci.yaml:{name}" for name in CI_DOC["jobs"]})
        called = {job["uses"].removeprefix("./.github/workflows/") for job in CI_DOC["jobs"].values() if "uses" in job}
        self.assertEqual({name for name in called if not any(f"> {name}:" in key for key in group_verdicts)}, set())
        self.assertGreater(sum(1 for key in group_verdicts if " > " in key and "/" in key.rsplit(" > ", 1)[1]), 1000)
        found = self.gaps()
        unexcused = self.unexcused(found)
        if unexcused:
            self.fail("a merge group runs each of these and a staging dispatch does not, so ci-ok "
                      f"(dispatch) would pass without them:{self.listed(unexcused)}")
        stale = sorted(owner for owner in self.MERGE_GROUP_ONLY
                       if not any(covered(key, [owner]) for key in found))
        self.assertEqual(stale, [], "MERGE_GROUP_ONLY names work a staging dispatch now runs")

    def planted(self, path, old, new):
        text = (REPO / path).read_text()
        self.assertEqual(text.count(old), 1, f"{path}: {old!r}")
        return {path: yaml.safe_load(text.replace(old, new, 1))}

    def test_a_planted_merge_group_only_gate_is_named(self):
        # Controls: each plant leaves out one job, leg or step (and what it holds), the gap is named,
        # and nothing else is left out beside what the checkout's own tree leaves out.
        checkout = set(self.unexcused(self.gaps(scenarios=["every unit selected"])))
        lint_step = ("Check every Go package's BUILD.bazel is the one Gazelle writes, then every job's units, "
                     "step files, lock and pin inputs and Go name lists against the Bazel graph")
        race_docs = "ci.yaml:envoy-go-race-docs > ci-job-envoy-go-race-docs.yaml:envoy-go-race-docs-legs"
        for path, old, new, owner, named in (
            (".github/workflows/ci.yaml",
             "    if: needs.changes.outputs.contracts == 'true' && (github.event_name != 'merge_group' || github.run_attempt == '1')",
             "    if: needs.changes.outputs.contracts == 'true' && github.event_name == 'merge_group' && github.run_attempt == '1'",
             "ci.yaml:contracts", "ci.yaml:contracts"),
            (".github/workflows/ci-job-envoy-go.yaml",
             "    if: github.event_name != 'pull_request' && fromJSON(fromJSON(inputs.ci-ok-changes || '{}').outputs.bazel_units || '{}')['envoy-go']['alone'] != null",
             "    if: github.event_name == 'merge_group' && fromJSON(fromJSON(inputs.ci-ok-changes || '{}').outputs.bazel_units || '{}')['envoy-go']['alone'] != null",
             "ci.yaml:envoy-go > ci-job-envoy-go.yaml:envoy-go-alone", "ci.yaml:envoy-go > ci-job-envoy-go.yaml:envoy-go-alone"),
            (".github/workflows/ci-job-envoy-go-race-docs.yaml",
             "|| fromJSON('[1, 2, 3]') }}",
             "|| (github.event_name == 'merge_group' && fromJSON('[1, 2, 3]') || fromJSON('[1]')) }}",
             race_docs, f'{race_docs} legs [{{"leg": 3}}]'),
            (".github/workflows/ci-job-lint.yaml",
             f"      - name: {lint_step}\n",
             f"      - name: {lint_step}\n        if: github.event_name == 'merge_group'\n",
             f"ci.yaml:lint > ci-job-lint.yaml:lint / {lint_step}", f"ci.yaml:lint > ci-job-lint.yaml:lint / {lint_step}"),
        ):
            with self.subTest(path=path):
                found = set(self.unexcused(self.gaps(self.planted(path, old, new), ["every unit selected"]))) - checkout
                self.assertIn(named, found, f"the plant in {path} is not named")
                self.assertEqual({key for key in found if covered(key, [owner]) is None}, set())
        # A composite action's step: every job that uses the action leaves it out.
        step = "Post the failing ci-ok when this job's result decides a merge-group run"
        found = set(self.unexcused(self.gaps(self.planted(
            ".github/actions/ci-ok-report/action.yml", "      if: always()\n      shell: bash\n",
            "      if: always() && github.event_name == 'merge_group'\n      shell: bash\n"), ["every unit selected"]))) - checkout
        self.assertIn(f"ci.yaml:lint > ci-job-lint.yaml:lint / Report ci-ok when this job decides a merge-group run"
                      f" > ci-ok-report / {step}", found)
        self.assertEqual({key for key in found if not key.endswith(f"> ci-ok-report / {step}")}, set())

    def test_placement_projects_both_events_alike(self):
        # The planner hands its outputs to the measured-placement reader with the actual event
        # (bazel-shards plan's projectPlacement); for any event but a pull request it holds nothing.
        outputs = dict(self.scenarios["every unit selected"][0])
        with tempfile.TemporaryDirectory() as tmp:
            payloads = {"merge_group": {"merge_group": {"head_ref": f"refs/heads/gh-readonly-queue/main/pr-1-{OLD_SHA}"}},
                        "workflow_dispatch": {"inputs": {**STAGING_INPUTS, "round-trips": "default"}},
                        "pull_request": {"pull_request": {"number": 1, "draft": False}}}
            projected = {}
            for event, payload in payloads.items():
                path = Path(tmp) / f"{event}.json"
                path.write_text(json.dumps(payload))
                done = subprocess.run([sys.executable, str(SCRIPTS / "ci_ok_classes.py"), "--configured-plan",
                                       "--root", str(REPO), "--event", event, "--event-path", str(path)],
                                      input=json.dumps(outputs), capture_output=True, text=True)
                self.assertEqual(done.returncode, 0, done.stderr)
                projected[event] = json.loads(done.stdout)["outputs"]
        self.assertEqual(projected["workflow_dispatch"], projected["merge_group"])
        self.assertEqual(projected["merge_group"]["held_back"], "{}")
        # Control: a pull request's projection holds measured work back, so the comparison can differ.
        self.assertNotEqual(projected["pull_request"], projected["merge_group"])


unittest.main(argv=[sys.argv[0]], verbosity=2)
PY
