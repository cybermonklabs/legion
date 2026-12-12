#!/usr/bin/env bash
# Retained expression/matrix reader regressions and real ci.yaml workflow-field behaviors
# (concurrency, and the targets job's base step and its MIGRATION_BASE handoff, run through
# edited-migrations-base.sh over a fixture git remote) evaluated directly through
# workflow_expressions.py over actual .github/workflows/ci.yaml. Which jobs each route starts is
# ci-route.test.sh's.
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
                                  interpolate, matrix_rows, resolved_matrix, runs, truthy)

SCRIPTS = Path(sys.argv[1])
REPO = SCRIPTS.parent.parent
CI_PATH = REPO / ".github/workflows/ci.yaml"
CI_TEXT = CI_PATH.read_text()
CI_DOC = yaml.safe_load(CI_TEXT)

OLD_SHA = "1111111111111111111111111111111111111111"
NEW_SHA = "2222222222222222222222222222222222222222"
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


BASE_STEP = "Find the commit this run's change is measured against"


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


class RealCiWorkflowBehaviors(unittest.TestCase):
    def test_ci_concurrency_by_event_and_broken_copy_controls(self):
        self.assertEqual(eval_concurrency(CI_DOC, "pull_request", pr_number=42), ("ci-42", True))
        self.assertEqual(eval_concurrency(CI_DOC, "merge_group", sha=OLD_SHA), (f"ci-{OLD_SHA}", False))
        for sha in (OLD_SHA, NEW_SHA):
            self.assertEqual(eval_concurrency(CI_DOC, "workflow_dispatch", ref="refs/heads/main", sha=sha),
                             (f"ci-{sha}", False))
        # GitHub expression comparison is case-insensitive on refs/heads/Main.
        self.assertEqual(eval_concurrency(CI_DOC, "workflow_dispatch", ref="refs/heads/Main", sha=OLD_SHA),
                         (f"ci-{OLD_SHA}", False))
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
        self.assertEqual(eval_concurrency(CI_DOC, "workflow_dispatch", ref="refs/heads/main", sha=OLD_SHA,
                                          inputs={"job": "test-browser"}), (f"ci-{OLD_SHA}-test-browser", False))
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
        no_prev = mutate_ci(("${{ inputs.two-builds-previous && '-' || '' }}${{ inputs.two-builds-previous }}", ""))
        self.assertEqual(eval_concurrency(no_prev, "workflow_dispatch", ref="refs/tags/legion-envoy-v1.2.3",
                                          inputs={"two-builds-previous": NEW_SHA}),
                         ("ci-refs/tags/legion-envoy-v1.2.3", True))
        no_job = mutate_ci(("${{ inputs.job && '-' || '' }}${{ inputs.job }}", ""))
        self.assertEqual(eval_concurrency(no_job, "workflow_dispatch", ref="refs/heads/feature",
                                          inputs={"job": "test-arm64"}), ("ci-refs/heads/feature", True))
        no_dispatch = mutate_ci(("github.event_name == 'workflow_dispatch' && github.ref != 'refs/heads/main' && github.ref || ", ""))
        self.assertEqual(eval_concurrency(no_dispatch, "workflow_dispatch", ref="refs/heads/feature", sha=OLD_SHA)[0],
                         f"ci-{OLD_SHA}")
        no_schedule = mutate_ci(("github.event_name == 'schedule' && format('schedule-{0}', github.run_id) || ", ""))
        self.assertEqual(eval_concurrency(no_schedule, "schedule", sha=OLD_SHA, run_id="46000000001"),
                         (f"ci-{OLD_SHA}", False))

    def test_the_base_step_runs_on_every_route_and_hands_on_migration_base(self):
        for event, kwargs, migration_base in (
            ("pull_request", {"pull_base": EVENT_BASE}, ""),
            ("merge_group", {"group_base": GROUP_AHEAD}, ""),
            ("schedule", {}, ""),
            ("workflow_dispatch", {"ref": "refs/heads/feature"}, ""),
            ("workflow_dispatch", {"ref": "refs/heads/feature", "inputs": {"migration-base": NAMED_BASE}}, NAMED_BASE),
            ("workflow_dispatch", {"ref": "refs/heads/main", "inputs": {"migration-base": NAMED_BASE}}, NAMED_BASE),
            ("workflow_dispatch", {"ref": "refs/tags/v1", "inputs": {"two-builds-previous": OLD_SHA}}, ""),
            ("workflow_dispatch", {"ref": "refs/heads/feature", "inputs": {"job": "test-arm64"}}, ""),
        ):
            ran, env = base_step_env(CI_DOC, event, **kwargs)
            self.assertTrue(ran, (event, kwargs))
            self.assertEqual(env, {"MIGRATION_BASE": migration_base}, (event, kwargs))
        # It writes base.txt, which the selection, the changelog warning and the quality report
        # read after it, and the legs from the selection's artifact; nothing takes the event's base.
        names = [step.get("name") for step in targets_steps(CI_DOC)]
        base_at = names.index(BASE_STEP)
        step = targets_steps(CI_DOC)[base_at]
        self.assertIn('> "$RUNNER_TEMP/ci-targets/base.txt"', step["run"])
        for reader in ("Select each leg's tests from the graph", "Warn about added changelog fragments",
                       "Start the quality report on the base and the head"):
            self.assertGreater(names.index(reader), base_at, reader)
            self.assertIn("$RUNNER_TEMP/ci-targets/base.txt", targets_steps(CI_DOC)[names.index(reader)]["run"], reader)
        self.assertLess(names.index("Refuse a run no route admits"), base_at)
        self.assertNotIn("pull_request.base.sha", CI_TEXT)
        self.assertNotIn("merge_group.base_sha", CI_TEXT)
        # Broken copy: a base step skipped on a dispatch would leave the dispatch's legs no base.
        skipped = mutate_ci((f"      - name: {BASE_STEP}\n", f"      - name: {BASE_STEP}\n        if: github.event_name != 'workflow_dispatch'\n"))
        self.assertFalse(base_step_env(skipped, "workflow_dispatch", ref="refs/heads/main")[0])

        # Real execution of edited-migrations-base.sh fed the exact env evaluated from ci.yaml's base step.
        no_mig_doc = mutate_ci((
            "        env:\n          MIGRATION_BASE: ${{ inputs.migration-base }}\n        run: .github/scripts/edited-migrations-base.sh",
            "        run: .github/scripts/edited-migrations-base.sh",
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
                ran, step_env = base_step_env(doc, event, ref=ref, sha=sha, inputs=inputs)
                self.assertTrue(ran)
                clone = root / f"clone-{name}"
                subprocess.run(["git", "init", str(clone)], env=env, check=True, capture_output=True)
                subprocess.run(["git", "-C", str(clone), "remote", "add", "origin", f"file://{origin}"],
                               env=env, check=True, capture_output=True)
                subprocess.run(["git", "-C", str(clone), "fetch", "--depth=1", "--no-tags", "origin", sha],
                               env=env, check=True, capture_output=True)
                subprocess.run(["git", "-C", str(clone), "checkout", "--detach", "FETCH_HEAD"],
                               env=env, check=True, capture_output=True)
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

            mg = run_base_script(CI_DOC, "mg", "merge_group", "refs/heads/gh-readonly-queue/main/pr-1", mg_head)
            self.assertEqual((mg.returncode, mg.stdout.strip()), (0, c3), mg.stderr)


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


unittest.main(argv=[sys.argv[0]], verbosity=2)
PY
