#!/usr/bin/env bash
# Retained expression/matrix reader regressions and real ci.yaml workflow-field behaviors
<<<<<<< refs/ports/pr/8087
# (concurrency, scope step refusals/admission, specialized outputs, and base/MIGRATION_BASE handoff)
# evaluated directly through workflow_expressions.py over actual .github/workflows/ci.yaml, and
# release.yaml's floor-gated publication conditions.
=======
# (concurrency, and the targets job's base step and its MIGRATION_BASE handoff, run through
# edited-migrations-base.sh over a fixture git remote) evaluated directly through
# workflow_expressions.py over actual .github/workflows/ci.yaml. Which jobs each route starts is
# ci-route.test.sh's.
>>>>>>> refs/ports/new-main
set -euo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
PYTHONDONTWRITEBYTECODE=1 python3 - "$script_dir" <<'PY'
import copy
import json
import os
import re
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
import yaml

sys.path.insert(0, sys.argv[1])
<<<<<<< refs/ports/pr/8087
from workflow_expressions import (Evaluator, Refused, Skipped, Succeeded, Unknown, evaluated_env, input_enabled,
                                  interpolate, matrix_rows, resolved_matrix, runs, text_of, truthy)
=======
from workflow_expressions import (Evaluator, Refused, Skipped, Unknown, evaluated_env, input_enabled,
                                  interpolate, matrix_rows, resolved_matrix, runs, truthy)
>>>>>>> refs/ports/new-main

SCRIPTS = Path(sys.argv[1])
REPO = SCRIPTS.parent.parent
CI_PATH = REPO / ".github/workflows/ci.yaml"
CI_TEXT = CI_PATH.read_text()
CI_DOC = yaml.safe_load(CI_TEXT)

OLD_SHA = "1111111111111111111111111111111111111111"
NEW_SHA = "2222222222222222222222222222222222222222"
HEAD_SHA = "3333333333333333333333333333333333333333"
HELD = "merge-window:held"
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
                 pull_base=EVENT_BASE, group_base=GROUP_AHEAD, inputs=None, steps=None, head_sha=HEAD_SHA,
                 label=None):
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
            # An event that carries no label reads github.event.label.name as null, as GitHub does.
            "event": {
                "pull_request": {"number": pr_number, "draft": False, "base": {"sha": pull_base},
                                 "head": {"sha": head_sha}},
                "merge_group": {"base_sha": group_base},
                "label": {"name": label},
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


BASE_STEP = "Find the commit this run's change is measured against"
HISTORY_STEP = "Fetch HEAD's and main's history, without their files"


def targets_steps(document):
    return document["jobs"]["targets"]["steps"]


def base_step_env(document, event, **kwargs):
    """Whether ci.yaml's targets job runs its base step over this event, and the env that step
    hands edited-migrations-base.sh, evaluated through workflow_expressions.Evaluator."""
    step = next(step for step in targets_steps(document) if step.get("name") == BASE_STEP)
    evaluator = Evaluator(make_context(document, event, **kwargs))
    return runs(step, evaluator, BASE_STEP), evaluated_env(step, evaluator)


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

    def test_repository_variables_read_as_given_or_unset(self):
        self.assertEqual(Evaluator({}).evaluate("vars.QUALITY_REPORT"), "")
        self.assertTrue(Evaluator({}).evaluate("vars.QUALITY_REPORT != 'off'"))
        given = Evaluator({"vars": {"QUALITY_REPORT": "off"}})
        self.assertEqual(given.evaluate("vars.quality_report"), "off")
        self.assertFalse(given.evaluate("vars.QUALITY_REPORT != 'off'"))
        self.assertEqual(given.evaluate("vars.OTHER"), "")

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

    def test_starts_with_as_github_reads_it(self):
        evaluator = Evaluator({"github": {"ref": "refs/heads/force-march/train-7"}})
        # A match, and the same match whatever the case of either side.
        self.assertIs(evaluator.evaluate("startsWith(github.ref, 'refs/heads/force-march/')"), True)
        self.assertIs(evaluator.evaluate("startsWith(github.ref, 'REFS/Heads/Force-March/')"), True)
        self.assertIs(Evaluator({"github": {"ref": "REFS/HEADS/FORCE-MARCH/x"}}).evaluate(
            "startsWith(github.ref, 'refs/heads/force-march/')"), True)
        # A non-match: a prefix of the prefix is not enough, and neither is the text elsewhere.
        self.assertIs(evaluator.evaluate("startsWith(github.ref, 'refs/heads/force-march/train-7/')"), False)
        self.assertIs(evaluator.evaluate("startsWith('refs/heads/x-force-march/', 'refs/heads/force-march/')"), False)
        # Primitives are cast as GitHub writes them: null as nothing, a number with no fraction
        # as its digits, a boolean as true or false.
        self.assertIs(evaluator.evaluate("startsWith(null, '')"), True)
        self.assertIs(evaluator.evaluate("startsWith(null, 'refs')"), False)
        self.assertIs(evaluator.evaluate("startsWith('refs', null)"), True)
        self.assertIs(evaluator.evaluate("startsWith(12, 1)"), True)
        self.assertIs(evaluator.evaluate("startsWith(12, '2')"), False)
        self.assertIs(evaluator.evaluate("startsWith(1.5, '1.')"), True)
        self.assertIs(evaluator.evaluate("startsWith(true, 'TR')"), True)
        # An array or an object on either side is false, never an error.
        self.assertIs(evaluator.evaluate("startsWith(fromJSON('[\"refs\"]'), 'refs')"), False)
        self.assertIs(evaluator.evaluate("startsWith('refs', fromJSON('{}'))"), False)
        for expression in ("startsWith(github.ref)", "startsWith(github.ref, 'a', 'b')"):
            with self.assertRaises(Refused):
                evaluator.evaluate(expression)

    def test_triggering_actor_is_read_and_compared(self):
        allowed = "github.triggering_actor == 'sjawhar' || github.triggering_actor == 'sjawhar-agent[bot]'"
        for actor, expected in (("sjawhar", True), ("sjawhar-agent[bot]", True), ("SJAWHAR", True),
                                ("someone-else", False), ("sjawhar-agent", False), ("", False)):
            evaluator = Evaluator({"github": {"triggering_actor": actor}})
            self.assertEqual(evaluator.evaluate("github.triggering_actor"), actor)
            self.assertIs(evaluator.evaluate(allowed), expected, actor)
        # The context is modelled: a fixture that leaves it out is unresolved, not empty.
        with self.assertRaises(Refused):
            Evaluator({"github": {}}).evaluate("github.triggering_actor == 'sjawhar'")
        # Its neighbours stay outside the modelled contexts.
        with self.assertRaises(Refused):
            Evaluator({"github": {"actor": "sjawhar"}}).evaluate("github.actor == 'sjawhar'")

    def test_the_pull_request_gate_contexts_are_read(self):
        context = {"github": {"event": {"action": "labeled", "label": {"name": HELD},
                                        "pull_request": {"head": {"sha": HEAD_SHA}}}}}
        evaluator = Evaluator(context)
        self.assertEqual(evaluator.evaluate("github.event.action"), "labeled")
        self.assertIs(evaluator.evaluate(f"github.event.label.name == '{HELD}'"), True)
        self.assertEqual(evaluator.evaluate("github.event.pull_request.head.sha"), HEAD_SHA)
        self.assertIsNone(Evaluator({"github": {"event": {"label": {"name": None}}}}).evaluate("github.event.label.name"))
        # The contexts are modelled: a fixture that leaves one out is unresolved, not empty.
        for expression in ("github.event.action", "github.event.label.name", "github.event.pull_request.head.sha"):
            with self.assertRaises(Refused):
                Evaluator({"github": {"event": {"pull_request": {}}}}).evaluate(expression)
        # Their neighbours stay outside the modelled contexts.
        with self.assertRaises(Refused):
            Evaluator(context).evaluate("github.event.label.color")


class RealCiWorkflowBehaviors(unittest.TestCase):
    def test_run_name_titles_a_keyed_dispatch_alone(self):
        # `legion gh` finds a keyed dispatch's run by the request_id its title holds
        # (recoverDispatch in packages/daemon/cmd/legion/gh_relay_dispatch.go). Every other run,
        # the merge bot's staging push among them (the bot binds that run by its branch), keeps the
        # title GitHub gives it.
        request = "0123456789abcdef"
        staging = "refs/heads/automation/merge-bot/019404f0-0000-7000-8000-000000000001/1"
        def title(event, ref, inputs):
            return interpolate(CI_DOC["run-name"], Evaluator(make_context(CI_DOC, event, ref=ref, inputs=inputs)))
        for name, event, ref, inputs, want in (
            ("a keyed agent dispatch", "workflow_dispatch", "refs/heads/feature", {"request_id": request}, "CI · " + request),
            ("a plain dispatch", "workflow_dispatch", "refs/heads/feature", {}, ""),
            ("the merge bot's staging push", "push", staging, {}, ""),
        ):
            with self.subTest(name):
                self.assertEqual(want, title(event, ref, inputs))
        self.assertNotIn("merge-bot", CI_DOC["run-name"])
        # recoverDispatch binds a run whose title holds the attempt's id, and ghDeclaresRequestID
        # keys a workflow only where request_id is a string input its run-name carries.
        self.assertIn(request, title("workflow_dispatch", "refs/heads/feature", {"request_id": request}))
        self.assertIn("inputs.request_id", CI_DOC["run-name"])
        self.assertEqual("string", CI_DOC.get("on", CI_DOC.get(True))["workflow_dispatch"]["inputs"]["request_id"]["type"])

    def test_ci_concurrency_by_event_and_broken_copy_controls(self):
        self.assertEqual(eval_concurrency(CI_DOC, "pull_request", pr_number=42), (f"ci-42-{HEAD_SHA}", True))
        # A pull request's runs group by head, so a newer head's run never waits on an older head's,
        # and a run of any label's labeled or unlabeled event joins its head's group, the hold's
        # too, and cancels the older run there, which did the same work.
        self.assertEqual(eval_concurrency(CI_DOC, "pull_request", pr_number=42, head_sha=NEW_SHA),
                         (f"ci-42-{NEW_SHA}", True))
        self.assertEqual(eval_concurrency(CI_DOC, "pull_request", pr_number=42, label=HELD),
                         (f"ci-42-{HEAD_SHA}", True))
        self.assertEqual(eval_concurrency(CI_DOC, "pull_request", pr_number=42, label="ci-refresh"),
                         (f"ci-42-{HEAD_SHA}", True))
        self.assertEqual(eval_concurrency(CI_DOC, "merge_group", sha=OLD_SHA), (f"ci-{OLD_SHA}", False))
        for sha in (OLD_SHA, NEW_SHA):
            self.assertEqual(eval_concurrency(CI_DOC, "workflow_dispatch", ref="refs/heads/main", sha=sha),
                             ("ci-main", False))
        # GitHub expression comparison is case-insensitive on refs/heads/Main.
        self.assertEqual(eval_concurrency(CI_DOC, "workflow_dispatch", ref="refs/heads/Main", sha=OLD_SHA),
                         ("ci-main", False))
        for ref in ("refs/heads/feature", "refs/heads/force-march/train", "refs/tags/v1"):
            for sha in (OLD_SHA, NEW_SHA):
                self.assertEqual(eval_concurrency(CI_DOC, "workflow_dispatch", ref=ref, sha=sha), (f"ci-{ref}", True))
        self.assertEqual(eval_concurrency(CI_DOC, "schedule", sha=OLD_SHA, run_id="46000000001"),
                         ("ci-schedule-46000000001", False))
        self.assertEqual(eval_concurrency(CI_DOC, "schedule", sha=OLD_SHA, run_id="46000000002"),
                         ("ci-schedule-46000000002", False))
        # A named job's dispatch has a group of its own, so the named dispatches of one head, one per
        # test job, run beside each other and a newer one of the same job cancels the older.
        for job in ("test-arm64", "test-x86_64"):
            self.assertEqual(eval_concurrency(CI_DOC, "workflow_dispatch", ref="refs/heads/feature",
                                              inputs={"job": job, "fresh": True}),
                             (f"ci-refs/heads/feature-{job}", True))
        for sha in (OLD_SHA, NEW_SHA):
            self.assertEqual(eval_concurrency(CI_DOC, "workflow_dispatch", ref="refs/heads/main", sha=sha,
                                              inputs={"job": "test-browser"}), ("ci-main-test-browser", False))
        for ref in ("refs/tags/legion-envoy-v1.2.3", "refs/heads/feature"):
            self.assertEqual(eval_concurrency(CI_DOC, "workflow_dispatch", ref=ref, sha=OLD_SHA,
                                              inputs={"two-builds-previous": ""}), (f"ci-{ref}", True))
            for sha in (OLD_SHA, NEW_SHA):
                self.assertEqual(eval_concurrency(CI_DOC, "workflow_dispatch", ref=ref, sha=sha,
                                                  inputs={"two-builds-previous": OLD_SHA}),
                                 (f"ci-{ref}-{OLD_SHA}", True))
            self.assertEqual(eval_concurrency(CI_DOC, "workflow_dispatch", ref=ref, sha=OLD_SHA,
                                              inputs={"two-builds-previous": NEW_SHA}), (f"ci-{ref}-{NEW_SHA}", True))

        # Negative broken-copy controls against real ci.yaml concurrency expressions.
        # A group of the pull request's number alone would put every head in one group.
        number_only = mutate_ci(("format('{0}-{1}', github.event.pull_request.number, github.event.pull_request.draft && "
                                 "format('{0}-draft', github.event.pull_request.head.sha) || github.event.pull_request.head.sha)",
                                 "github.event.pull_request.number"))
        self.assertEqual(eval_concurrency(number_only, "pull_request", pr_number=42, head_sha=NEW_SHA)[0], "ci-42")
        # A pull request's run that did not cancel the older run of its head would leave two runs
        # of the same work running.
        no_cancel = mutate_ci(("cancel-in-progress: ${{ github.event_name == 'pull_request' || github.event_name == 'workflow_dispatch'",
                               "cancel-in-progress: ${{ github.event_name == 'workflow_dispatch'"))
        self.assertIs(eval_concurrency(no_cancel, "pull_request", pr_number=42, label="ci-refresh")[1], False)
        no_prev = mutate_ci(("${{ inputs.two-builds-previous && '-' || '' }}${{ inputs.two-builds-previous }}", ""))
        self.assertEqual(eval_concurrency(no_prev, "workflow_dispatch", ref="refs/tags/legion-envoy-v1.2.3",
                                          inputs={"two-builds-previous": NEW_SHA}),
                         ("ci-refs/tags/legion-envoy-v1.2.3", True))
        no_job = mutate_ci(("${{ inputs.job && '-' || '' }}${{ inputs.job }}", ""))
        self.assertEqual(eval_concurrency(no_job, "workflow_dispatch", ref="refs/heads/feature",
                                          inputs={"job": "test-arm64"}), ("ci-refs/heads/feature", True))
        no_dispatch = mutate_ci(("github.event_name == 'workflow_dispatch' && github.ref != 'refs/heads/main' && github.ref || ", ""))
        self.assertEqual(eval_concurrency(no_dispatch, "workflow_dispatch", ref="refs/heads/feature", sha=OLD_SHA)[0],
                         "ci-main")
        no_main_group = mutate_ci(("github.event_name == 'workflow_dispatch' && 'main' || ", ""))
        self.assertEqual(eval_concurrency(no_main_group, "workflow_dispatch", ref="refs/heads/main", sha=OLD_SHA),
                         (f"ci-{OLD_SHA}", False))
        no_schedule = mutate_ci(("github.event_name == 'schedule' && format('schedule-{0}', github.run_id) || ", ""))
        self.assertEqual(eval_concurrency(no_schedule, "schedule", sha=OLD_SHA, run_id="46000000001"),
                         (f"ci-{OLD_SHA}", False))

    def test_the_base_step_runs_on_every_route_and_hands_on_migration_base(self):
        staging_ref = "refs/heads/automation/merge-bot/0193b6c4-1111-7000-8000-000000000001/1"
        for event, kwargs, migration_base in (
            ("pull_request", {"pull_base": EVENT_BASE}, ""),
            ("merge_group", {"group_base": GROUP_AHEAD}, ""),
            ("push", {"ref": staging_ref}, ""),
            ("schedule", {}, ""),
            ("workflow_dispatch", {"ref": "refs/heads/feature"}, ""),
            ("workflow_dispatch", {"ref": "refs/heads/feature", "inputs": {"migration-base": NAMED_BASE}}, NAMED_BASE),
            ("workflow_dispatch", {"ref": "refs/heads/main", "inputs": {"migration-base": NAMED_BASE}}, NAMED_BASE),
            ("workflow_dispatch", {"ref": "refs/tags/v1", "inputs": {"two-builds-previous": OLD_SHA}}, ""),
            ("workflow_dispatch", {"ref": "refs/heads/feature", "inputs": {"job": "test-arm64"}}, ""),
        ):
            ran, env = base_step_env(CI_DOC, event, **kwargs)
            self.assertTrue(ran, (event, kwargs))
            self.assertEqual(set(env), {"MIGRATION_BASE"}, (event, kwargs))
            self.assertEqual(env["MIGRATION_BASE"], migration_base, (event, kwargs))
        # The changelog warning and the legs (through the ci-targets artifact, which holds this
        # directory) read targets' base.txt. The report uses the same base writer in pr-title, so
        # no selection dependency delays it and neither job chooses a base.
        names = [step.get("name") for step in targets_steps(CI_DOC)]
        base_at = names.index(BASE_STEP)
        step = targets_steps(CI_DOC)[base_at]
        self.assertIn('> "$RUNNER_TEMP/ci-targets/base.txt"', step["run"])
        reader = "Warn about added changelog fragments"
        self.assertGreater(names.index(reader), base_at, reader)
        self.assertIn("$RUNNER_TEMP/ci-targets/base.txt", targets_steps(CI_DOC)[names.index(reader)]["run"], reader)
        upload = targets_steps(CI_DOC)[names.index("Keep the selection for the legs and ci-ok")]
        self.assertGreater(names.index("Keep the selection for the legs and ci-ok"), base_at)
        self.assertEqual(upload["with"]["path"], "${{ runner.temp }}/ci-targets")
        self.assertLess(names.index("Refuse a run no route admits"), base_at)
        self.assertNotIn("pull_request.base.sha", CI_TEXT)
        self.assertNotIn("merge_group.base_sha", CI_TEXT)
        report_steps = CI_DOC["jobs"]["pr-title"]["steps"]
        report_base = next(step for step in report_steps if "edited-migrations-base.sh" in str(step.get("run", "")))
        report = next(step for step in report_steps if "quality/quality report" in str(step.get("run", "")))
        self.assertLess(report_steps.index(report_base), report_steps.index(report))
        self.assertIn('.github/scripts/edited-migrations-base.sh > "$RUNNER_TEMP/base.txt"', report_base["run"])
        self.assertIn('BASE=$(cat "$RUNNER_TEMP/base.txt")', report["run"])
        for event in ("pull_request", "merge_group", "schedule", "workflow_dispatch"):
            self.assertEqual(runs(report_base, Evaluator(make_context(CI_DOC, event)), "quality base"),
                             event == "pull_request")
        # Broken copy: a base step skipped on a dispatch would leave the dispatch's legs no base.
        skipped = mutate_ci((f"      - name: {BASE_STEP}\n", f"      - name: {BASE_STEP}\n        if: github.event_name != 'workflow_dispatch'\n"))
        self.assertFalse(base_step_env(skipped, "workflow_dispatch", ref="refs/heads/main")[0])

        # Every job that reads history runs the one history step after its checkout and before
        # the reader: the base writer in targets, the text check and the report's base writer in
        # pr-title, the graph checks in build's leg 1 on a pull request, and `ci-leg.sh validate`
        # in each test job, which reads the base in the leg's own checkout. The scripts refuse a
        # shallow repository, so a job that lost this step would fail rather than fetch history of
        # its own.
        def step_index(steps, matches, what):
            found = [at for at, step in enumerate(steps) if matches(step)]
            self.assertEqual(len(found), 1, f"{what}: {len(found)} steps match")
            return found[0]

        def named(name):
            return lambda step: step.get("name") == name

        def runs_text(text):
            return lambda step: text in str(step.get("run", ""))

        def uses_checkout(step):
            return str(step.get("uses", "")).startswith("actions/checkout@")

        history_readers = {
            "targets": [runs_text("edited-migrations-base.sh")],
            "pr-title": [runs_text("pr-title-check.sh"), runs_text("edited-migrations-base.sh")],
            "build": [runs_text("graph-checks.sh")],
            "test-arm64": [runs_text("ci-leg.sh validate")],
            "test-x86_64": [runs_text("ci-leg.sh validate")],
            "test-browser": [runs_text("ci-leg.sh validate")],
        }
        for job, readers in history_readers.items():
            steps = CI_DOC["jobs"][job]["steps"]
            fetch_at = step_index(steps, named(HISTORY_STEP), f"{job}: the history step")
            self.assertEqual(steps[fetch_at]["run"], ".github/scripts/fetch-main-history.sh", job)
            self.assertGreater(fetch_at, step_index(steps, uses_checkout, f"{job}: its checkout"), job)
            for reader in readers:
                self.assertLess(fetch_at, step_index(steps, reader, f"{job}: a history reader"), job)
        # No other job fetches history, and no step of a run runs that script under another name:
        # ci-ok and private-names read the head's files alone.
        ran_by = [(job, step.get("name")) for job, document in CI_DOC["jobs"].items()
                  for step in document.get("steps", []) or []
                  if "fetch-main-history.sh" in str(step.get("run", ""))]
        self.assertEqual(sorted(ran_by), sorted((job, HISTORY_STEP) for job in history_readers))

        # Real execution of edited-migrations-base.sh fed the exact env evaluated from ci.yaml's base step.
        no_mig_doc = mutate_ci((
            "        env:\n          MIGRATION_BASE: ${{ inputs.migration-base }}\n        run: .github/scripts/edited-migrations-base.sh",
            "        run: .github/scripts/edited-migrations-base.sh",
        ))
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            env = clean_git_env(root / "home")
            (root / "home").mkdir()
            # The history step's own pkill and pgrep, after a fetch that does not complete, would
            # kill every git process of the machine the harness runs on
            # (fetch-main-history.test.sh), so stand-ins that find no process come first on its PATH.
            stubs = root / "history-stubs"
            stubs.mkdir()
            for tool in ("pkill", "pgrep"):
                (stubs / tool).write_text("#!/usr/bin/env bash\nexit 1\n")
                (stubs / tool).chmod(0o755)
            history_env = {**env, "PATH": f"{stubs}:{env.get('PATH', os.environ.get('PATH', ''))}"}
            origin = root / "origin.git"
            builder = root / "builder"
            subprocess.run(["git", "init", "--bare", "-b", "main", str(origin)], env=env, check=True, capture_output=True)
            for setting in ("uploadpack.allowAnySHA1InWant", "uploadpack.allowFilter"):
                subprocess.run(["git", "-C", str(origin), "config", setting, "true"],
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

            def run_base_script(doc, name, event, ref, sha, *, inputs=None, step=None, history=True):
                """The base script in the repository its job runs it in: a checkout one commit
                deep, with the history step run in it unless a case drops that step."""
                if step is None:
                    ran, step_env = base_step_env(doc, event, ref=ref, sha=sha, inputs=inputs)
                else:
                    evaluator = Evaluator(make_context(doc, event, ref=ref, sha=sha, inputs=inputs))
                    ran, step_env = runs(step, evaluator, name), evaluated_env(step, evaluator)
                self.assertTrue(ran)
                clone = root / f"clone-{name}"
                subprocess.run(["git", "init", str(clone)], env=env, check=True, capture_output=True)
                subprocess.run(["git", "-C", str(clone), "remote", "add", "origin", f"file://{origin}"],
                               env=env, check=True, capture_output=True)
                subprocess.run(["git", "-C", str(clone), "fetch", "--depth=1", "--no-tags", "origin", sha],
                               env=env, check=True, capture_output=True)
                subprocess.run(["git", "-C", str(clone), "checkout", "--detach", "FETCH_HEAD"],
                               env=env, check=True, capture_output=True)
                if history:
                    subprocess.run(["bash", str(SCRIPTS / "fetch-main-history.sh")],
                                   cwd=str(clone), env=history_env, check=True, capture_output=True)
                run_env = {**env, "GITHUB_EVENT_NAME": event, "GITHUB_REF": ref, "GITHUB_SHA": sha, **step_env}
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

            # A dispatch of main that names no migration-base has no base: the script refuses it, and
            # with it the targets job, so no leg starts.
            main_missing = run_base_script(CI_DOC, "main-missing", "workflow_dispatch", "refs/heads/main", c3)
            self.assertEqual(main_missing.returncode, 2, main_missing.stderr)

            pr = run_base_script(CI_DOC, "pr", "pull_request", "refs/pull/1/merge", pr_merge)
            self.assertEqual((pr.returncode, pr.stdout.strip()), (0, c3), pr.stderr)
            report_pr = run_base_script(CI_DOC, "quality-pr", "pull_request", "refs/pull/1/merge",
                                        pr_merge, step=report_base)
            self.assertEqual((report_pr.returncode, report_pr.stdout.strip()), (0, c3), report_pr.stderr)

            mg = run_base_script(CI_DOC, "mg", "merge_group", "refs/heads/gh-readonly-queue/main/pr-1", mg_head)
            self.assertEqual((mg.returncode, mg.stdout.strip()), (0, c3), mg.stderr)

            # A job that lost its history step leaves actions/checkout's one-commit tree, and
            # the writer refuses it by name rather than fetching the history itself.
            no_history = run_base_script(CI_DOC, "pr-no-history", "pull_request", "refs/pull/1/merge",
                                         pr_merge, history=False)
            self.assertEqual(no_history.returncode, 2, no_history.stdout)
            self.assertIn("this repository is shallow", no_history.stderr)
            self.assertIn("fetch-main-history.sh", no_history.stderr)
            self.assertEqual(no_history.stdout.strip(), "")


class StagingVerdictNames(unittest.TestCase):
    """The attempt-1 jobs named by both CI layouts match the merge bot's exact verdict names and
    the split runtime stand-in. The Go staging tests exercise selection: ci-ok takes precedence,
    and ci is a verdict only when it is the sole job."""

    MERGEBOT = REPO / "packages/envoy/internal/dispatch/mergebot"
    ONE_JOB_CI = MERGEBOT / "runner/testdata/native/50944622511/ci.yaml"
    STAND_IN = REPO / "packages/envoy/cmd/dispatch/testdata/merge-bot-runtime/jobs.json"
    # The bot pushes each staging to its own branch.
    REF = "refs/heads/automation/merge-bot/019b0234-1234-7000-8000-000000000001/1"
    VERDICTS = ("ci-ok", "ci", "pr-title", "private-names")

    @classmethod
    def named(cls, document):
        """Each verdict job ci.yaml runs on the bot's attempt-1 push, by its name there."""
        context = make_context(document, "push", ref=cls.REF)
        context["github"]["triggering_actor"] = "merge-bot[bot]"
        # The gate runs on pull requests alone, so on the push ci-ok's name reads its skipped
        # outputs, each empty.
        context["needs"] = {"gate": {"result": "skipped", "outputs": {}}}
        evaluator = Evaluator(context)
        return {job: interpolate(document["jobs"][job].get("name", job), evaluator)
                for job in cls.VERDICTS if job in document["jobs"] and runs(document["jobs"][job], evaluator, job)}

    def bot_names(self):
        ready = (self.MERGEBOT / "ready.go").read_text()
        contracts = (REPO / "packages/envoy/internal/contracts/ci_ok.go").read_text()

        def value(source, name):
            found = re.search(rf'^(?:const |[ \t]+){name}[ \t]*=[ \t]*(?:"([^"]+)"|contracts\.(\w+))$',
                              source, re.M)
            self.assertIsNotNone(found, f"missing literal or contract alias for {name}")
            return found[1] if found[1] is not None else value(contracts, found[2])

        return {job: value(ready, name) for job, name in (
            ("ci-ok", "CIOKCheck"), ("ci", "CICheck"), ("private-names", "PrivateNamesCheck"))}

    def stand_in(self):
        return set(json.loads(self.STAND_IN.read_text()))

    def test_the_bot_reads_both_workflows_verdict_jobs_by_their_names_on_its_push(self):
        split = self.named(CI_DOC)
        one_job_doc = yaml.safe_load(self.ONE_JOB_CI.read_text())
        one_job = self.named(one_job_doc)
        self.assertEqual(split, {"ci-ok": "ci-ok", "private-names": "private-names"})
        self.assertEqual(set(one_job_doc["jobs"]), {"ci"})
        self.assertEqual(one_job, {"ci": "ci"})
        self.assertEqual(self.bot_names(), split | one_job)
        stand_in = self.stand_in()
        self.assertLessEqual(set(split.values()), stand_in, "the runtime stand-in's jobs")
        self.assertNotIn("pr-title", stand_in, "the runtime stand-in lists a job ci.yaml skips on the push")

    def test_renamed_or_unexpected_verdict_jobs_are_detected(self):
        # Renaming either verdict or the private-names job breaks the name match.
        bot = self.bot_names()
        for document, job in ((CI_DOC, "ci-ok"), (yaml.safe_load(self.ONE_JOB_CI.read_text()), "ci")):
            renamed = copy.deepcopy(document)
            renamed["jobs"][job]["name"] = f"{job} (dispatch)"
            self.assertEqual(self.named(renamed)[job], f"{job} (dispatch)")
            self.assertNotEqual(bot[job], self.named(renamed)[job])
        renamed = mutate_ci(("'private-names' || github.event_name == 'schedule'", "'private-names (push)' || github.event_name == 'schedule'"))
        self.assertNotEqual(bot["private-names"], self.named(renamed)["private-names"])
        # pr-title run on the push: the bot would then read a pull request's title check on no pull request.
        on_push = mutate_ci(("    if: github.event_name != 'workflow_dispatch' && github.event_name != 'push'\n", ""))
        self.assertIn("pr-title", self.named(on_push))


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
