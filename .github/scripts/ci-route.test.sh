#!/usr/bin/env bash
# Holds .github/scripts/ci-route.sh and the job conditions of .github/workflows/ci.yaml to each
# other. One case per route and per refusal, each an event fixture (event, ref, actor, inputs):
# the case runs the real ci-route.sh, and evaluates every job's `if:` in the real ci.yaml over the
# same fixture with the shared evaluator, .github/scripts/workflow_expressions.py, following each
# job's needs (a job that needs `targets` starts only where `targets` succeeded, unless its `if:`
# says otherwise) and each called workflow's own jobs. It asserts that the jobs the conditions
# start are exactly the route's jobs, and that a refusal fails the script and starts no work job.
# The fixture's context holds the event fields and the run attempt alone, so a job condition that
# read anything else (a job's output among them) would be unresolved here and fail. Broken copies of ci.yaml are the
# negative controls. The verdict step of ci-ok is run over fixtures of its needs, too, and every job
# of ci.yaml is in ci-ok's needs or exempt by name, with why; and one leg of one test job that ci-ok
# needs runs the graph checks, which targets does not.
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
import unittest

import yaml

SCRIPTS = Path(sys.argv[1])
sys.path.insert(0, str(SCRIPTS))
from workflow_expressions import Evaluator, expression_of, interpolate, matrix_rows, runs  # noqa: E402
from workflow_paths import PROTECTED_CHECKS  # noqa: E402

REPO = SCRIPTS.parent.parent
CI_PATH = REPO / ".github/workflows/ci.yaml"
CI_TEXT = CI_PATH.read_text()
ROUTE = SCRIPTS / "ci-route.sh"

WORK_JOBS = {"test-arm64", "test-x86_64", "test-browser", "envoy-go-legs", "envoy-go-race-docs"}
EVERY_JOB = WORK_JOBS | {"targets", "pr-title", "ci-ok"}
ROUTE_JOBS = {"pull_request": EVERY_JOB, "group": EVERY_JOB, "full": EVERY_JOB,
              "release": {"targets", "test-x86_64"}}
STATUS = re.compile(r"\b(success|failure|always|cancelled)\s*\(", re.I)
LEGS = {"test-arm64": [1, 2, 3], "test-x86_64": [1, 2], "test-browser": [1, 2]}
STAGING_ID = "0190f3a4-1b2c-7d3e-8f40-123456789abc"
STAGING_REF = f"refs/heads/automation/merge-bot/{STAGING_ID}"
QUEUE_REF = "refs/heads/gh-readonly-queue/main/pr-42-" + "a" * 40
INTENT_INPUTS = {"merge-bot-intent": STAGING_ID, "migration-base": "1" * 40}


def load(text):
    return yaml.safe_load(text)


def mutate(*replacements):
    text = CI_TEXT
    for old, new in replacements:
        if text.count(old) != 1:
            raise AssertionError(f"expected one match for {old!r}, found {text.count(old)}")
        text = text.replace(old, new, 1)
    return load(text)


def dispatch_inputs(document, event, given):
    triggers = document.get("on", document.get(True)) or {}
    declared = (triggers.get("workflow_dispatch") or {}).get("inputs") or {}
    if event != "workflow_dispatch":
        return {str(name): None for name in declared}
    defaults = {"boolean": False, "string": "", "choice": ""}
    values = {str(name): spec.get("default", defaults.get(spec.get("type"), "")) for name, spec in declared.items()}
    unknown = set(given or {}) - set(values)
    if unknown:
        raise AssertionError(f"a fixture gives inputs ci.yaml does not declare: {sorted(unknown)}")
    values.update(given or {})
    return values


class Case:
    def __init__(self, name, event, ref, *, actor="someone", inputs=None, draft=False, attempt="1",
                 route=None, job=None, refusal=None):
        self.name, self.event, self.ref, self.actor = name, event, ref, actor
        self.inputs, self.draft, self.attempt = inputs or {}, draft, attempt
        self.route, self.job, self.refusal = route, job, refusal

    def context(self, document):
        # The event fields alone: a job `if:` that reads any other context is unresolved.
        return {"github": {"event_name": self.event, "ref": self.ref, "triggering_actor": self.actor,
                           "run_attempt": self.attempt, "run_id": "123", "sha": "a" * 40,
                           "event": {"pull_request": {"draft": self.draft if self.event == "pull_request" else None,
                                                       "number": 42 if self.event == "pull_request" else None}}},
                "inputs": dispatch_inputs(document, self.event, self.inputs)}

    def run_route(self):
        env = {"PATH": os.environ.get("PATH", "/usr/bin:/bin"), "GITHUB_EVENT_NAME": self.event,
               "GITHUB_REF": self.ref, "GITHUB_TRIGGERING_ACTOR": self.actor, "GITHUB_RUN_ATTEMPT": self.attempt,
               "CI_JOB": str(self.inputs.get("job", "") or ""),
               "TWO_BUILDS_PREVIOUS": str(self.inputs.get("two-builds-previous", "") or ""),
               "MERGE_BOT_INTENT": str(self.inputs.get("merge-bot-intent", "") or ""),
               "MIGRATION_BASE": str(self.inputs.get("migration-base", "") or "")}
        return subprocess.run(["bash", str(ROUTE)], env=env, capture_output=True, text=True)


def needs_of(job):
    needs = job.get("needs") or []
    return [needs] if isinstance(needs, str) else list(needs)


def started(document, case, refused):
    """Each job's result as the run would leave it: a job starts where its needs and its `if:` let
    it, and `targets` fails on a refused route; every other job that starts succeeds."""
    results, inner = {}, {}
    context = case.context(document)
    for name, job in document["jobs"].items():
        need_results = [results[need] for need in needs_of(job)]
        text = job.get("if")
        expression = expression_of(text) if isinstance(text, str) else None
        condition = expression if expression is not None else (text if isinstance(text, str) else "")
        if text is None or not STATUS.search(condition):
            go = all(result == "success" for result in need_results) and runs(job, Evaluator(context), name)
        else:
            evaluator = Evaluator(context, failure=any(result == "failure" for result in need_results))
            evaluator.status["success"] = all(result == "success" for result in need_results)
            go = runs(job, evaluator, name)
        results[name] = "skipped" if not go else ("failure" if name == "targets" and refused else "success")
        called = str(job.get("uses", ""))
        if go and called.startswith("./.github/workflows/"):
            body = load((REPO / called[2:]).read_text())
            inner[name] = {inner_name: runs(inner_job, Evaluator(context), f"{called} {inner_name}")
                           for inner_name, inner_job in body["jobs"].items()}
    return results, inner


CASES = [
    Case("pull request", "pull_request", "refs/pull/42/merge", route="pull_request"),
    Case("draft pull request", "pull_request", "refs/pull/42/merge", draft=True, route="pull_request"),
    Case("merge group", "merge_group", "refs/heads/gh-readonly-queue/main/pr-42-abc", route="group"),
    Case("merge group re-run", "merge_group", "refs/heads/gh-readonly-queue/main/pr-42-abc", attempt="2",
         route="group"),
    Case("staging push", "push", f"{STAGING_REF}/1", route="group"),
    Case("staging restart push", "push", f"{STAGING_REF}/2", route="group"),
    Case("merge-bot tree check", "workflow_dispatch", QUEUE_REF, inputs=INTENT_INPUTS, route="group"),
    Case("tree check on a feature branch", "workflow_dispatch", "refs/heads/feature",
         inputs=INTENT_INPUTS, refusal="must run on a merge group ref"),
    Case("tree check on main", "workflow_dispatch", "refs/heads/main", inputs=INTENT_INPUTS,
         refusal="must run on a merge group ref"),
    Case("tree check beside a job", "workflow_dispatch", QUEUE_REF,
         inputs={**INTENT_INPUTS, "job": "test-arm64"}, refusal="cannot name a job or two-builds-previous"),
    Case("tree check beside a release", "workflow_dispatch", QUEUE_REF,
         inputs={**INTENT_INPUTS, "two-builds-previous": "2" * 40},
         refusal="cannot name a job or two-builds-previous"),
    Case("tree check without migration base", "workflow_dispatch", QUEUE_REF,
         inputs={"merge-bot-intent": STAGING_ID}, refusal="must name a 40-character lowercase hexadecimal migration-base"),
    Case("tree check with invalid intent", "workflow_dispatch", QUEUE_REF,
         inputs={**INTENT_INPUTS, "merge-bot-intent": "not-a-uuid"}, refusal="merge-bot-intent must be a lowercase UUIDv7"),
    Case("tree check with invalid migration base", "workflow_dispatch", QUEUE_REF,
         inputs={**INTENT_INPUTS, "migration-base": "A" * 40}, refusal="must name a 40-character lowercase hexadecimal migration-base"),
    Case("tree check with malformed queue ref", "workflow_dispatch",
         "refs/heads/gh-readonly-queue/main/pr-0-" + "a" * 40, inputs=INTENT_INPUTS,
         refusal="must run on a merge group ref"),
    Case("train by sjawhar", "workflow_dispatch", "refs/heads/force-march/train-1", actor="sjawhar", route="group"),
    Case("train re-run by sjawhar-agent[bot]", "workflow_dispatch", "refs/heads/force-march/train-1",
         actor="sjawhar-agent[bot]", attempt="2", route="group"),
    Case("schedule", "schedule", "refs/heads/main", route="full"),
    Case("bypass check's dispatch of main", "workflow_dispatch", "refs/heads/main",
         inputs={"migration-base": "1" * 40}, route="full"),
    Case("release at a tag", "workflow_dispatch", "refs/tags/legion-envoy-v1.2.3",
         inputs={"two-builds-previous": "legion-envoy-v1.2.2"}, route="release"),
    Case("release on a branch", "workflow_dispatch", "refs/heads/feature",
         inputs={"two-builds-previous": "2" * 40}, route="release"),
    *[Case(f"named {job} on a branch", "workflow_dispatch", "refs/heads/feature",
           inputs={"job": job, "fresh": True}, route="named", job=job) for job in sorted(WORK_JOBS)],
    Case("named job on main", "workflow_dispatch", "refs/heads/main", inputs={"job": "test-browser"},
         route="named", job="test-browser"),
    Case("named job on a force-march ref by another actor", "workflow_dispatch", "refs/heads/force-march/x",
         actor="someone", inputs={"job": "test-x86_64"}, route="named", job="test-x86_64"),
    Case("dispatch off main naming nothing", "workflow_dispatch", "refs/heads/feature",
         refusal="must name a job (one of"),
    Case("unknown job off main", "workflow_dispatch", "refs/heads/feature", inputs={"job": "lint"},
         refusal="job 'lint' is no job a dispatch can name"),
    Case("unknown job on main", "workflow_dispatch", "refs/heads/main", inputs={"job": "ci-ok"},
         refusal="job 'ci-ok' is no job a dispatch can name"),
    Case("two-builds-previous on main", "workflow_dispatch", "refs/heads/main",
         inputs={"two-builds-previous": "legion-envoy-v1.2.2"}, refusal="not on refs/heads/main"),
    Case("two-builds-previous beside a job", "workflow_dispatch", "refs/heads/feature",
         inputs={"job": "test-x86_64", "two-builds-previous": "legion-envoy-v1.2.2"}, refusal="without job 'test-x86_64'"),
    Case("two-builds-previous on the train", "workflow_dispatch", "refs/heads/force-march/train-1", actor="sjawhar",
         inputs={"two-builds-previous": "legion-envoy-v1.2.2"}, refusal="cannot ride the train"),
    Case("a job on the train", "workflow_dispatch", "refs/heads/force-march/train-1", actor="sjawhar",
         inputs={"job": "test-arm64"}, refusal="is the train, which starts every job"),
    Case("force-march by another actor naming nothing", "workflow_dispatch", "refs/heads/force-march/train-1",
         actor="someone", refusal="who does not drive the train, must name a job"),
    Case("force-march by another actor with a release", "workflow_dispatch", "refs/heads/force-march/train-1",
         actor="someone", inputs={"two-builds-previous": "legion-envoy-v1.2.2"},
         refusal="who does not drive the train, must name a job"),
    Case("main spelled in another case", "workflow_dispatch", "refs/heads/Main", refusal="which is not refs/heads/main"),
    Case("train prefix in another case", "workflow_dispatch", "refs/heads/Force-March/t", actor="sjawhar",
         refusal="which is not refs/heads/main"),
    Case("push to main", "push", "refs/heads/main", refusal="is no staging ref of the merge bot"),
    Case("one-level staging push", "push", STAGING_REF, refusal="is no staging ref of the merge bot"),
    Case("zero staging push", "push", f"{STAGING_REF}/0", refusal="is no staging ref of the merge bot"),
    Case("leading zero staging push", "push", f"{STAGING_REF}/01", refusal="is no staging ref of the merge bot"),
    Case("uppercase staging id", "push", f"refs/heads/automation/merge-bot/{STAGING_ID.upper()}/1",
         refusal="is no staging ref of the merge bot"),
    Case("non-v7 staging id", "push",
         "refs/heads/automation/merge-bot/0190f3a4-1b2c-4d3e-8f40-123456789abc/1",
         refusal="is no staging ref of the merge bot"),
    Case("invalid staging uuid variant", "push",
         "refs/heads/automation/merge-bot/0190f3a4-1b2c-7d3e-0f40-123456789abc/1",
         refusal="is no staging ref of the merge bot"),
    Case("invalid staging id", "push", "refs/heads/automation/merge-bot/x/1",
         refusal="is no staging ref of the merge bot"),
    Case("an event ci.yaml does not run on", "workflow_run", "refs/heads/main", refusal="not on workflow_run"),
]


def mismatches(document, case):
    """What the run would start that the route does not admit, or the reverse, as text lines."""
    faults = []
    result = case.run_route()
    refused = case.refusal is not None
    if refused:
        if result.returncode == 0:
            faults.append(f"ci-route.sh admitted it as {result.stdout.strip()!r}")
        elif f"::error::" not in result.stderr or case.refusal not in result.stderr:
            faults.append(f"ci-route.sh's refusal does not say {case.refusal!r}: {result.stderr.strip()}")
    elif result.returncode != 0 or result.stdout != f"{case.route}\n":
        faults.append(f"ci-route.sh printed {result.stdout!r}, exit {result.returncode}, not {case.route!r}: "
                      f"{result.stderr.strip()}")
    results, inner = started(document, case, refused)
    begun = {name for name, outcome in results.items() if outcome != "skipped"}
    if refused:
        if begun & WORK_JOBS:
            faults.append(f"a refused route starts work jobs {sorted(begun & WORK_JOBS)}")
        return faults
    want = {"pr-title"} if case.event == "merge_group" else set(ROUTE_JOBS.get(case.route) or {"targets", case.job})
    want.discard("pr-title")
    if not case.draft:
        want.add("pr-title")
    if case.event in ("schedule", "push"):
        want.add("private-names")
    if begun != want:
        faults.append(f"the conditions start {sorted(begun)}, the route {case.route} starts {sorted(want)}")
    if "envoy-go-race-docs" in begun:
        legs = inner.get("envoy-go-race-docs", {})
        expected = {"envoy-go-race-docs-leg-3": True, "envoy-go-race-docs-legs": case.event != "pull_request"}
        if legs != expected:
            faults.append(f"the race-docs call starts {legs}, not {expected}")
    if "envoy-go-legs" in begun and inner.get("envoy-go-legs") != {"envoy-go-legs": True}:
        faults.append(f"the envoy-go call starts {inner.get('envoy-go-legs')}")
    return faults


class Routes(unittest.TestCase):
    def test_every_case_agrees(self):
        document = load(CI_TEXT)
        for case in CASES:
            with self.subTest(case=case.name):
                self.assertEqual(mismatches(document, case), [])

    def test_every_route_and_refusal_has_a_case(self):
        self.assertEqual({case.route for case in CASES if case.route}, {"pull_request", "group", "full", "release", "named"})
        self.assertEqual({case.job for case in CASES if case.route == "named"}, WORK_JOBS)
        self.assertGreaterEqual(sum(1 for case in CASES if case.refusal is not None), 16)

    def test_broken_copies_are_caught(self):
        for label, replacements, case_name in (
            ("test-arm64 forgets its named dispatch",
             [("|| inputs.job == 'test-arm64' }}", "}}")], "named test-arm64 on a branch"),
            ("test-x86_64 forgets the release",
             [("|| inputs.job == 'test-x86_64' || (inputs.two-builds-previous != '' && inputs.job == '') }}",
               "|| inputs.job == 'test-x86_64' }}")], "release at a tag"),
            ("test-browser widened to every dispatch",
             [("|| inputs.job == 'test-browser' }}", "|| github.event_name == 'workflow_dispatch' }}")],
             "named test-arm64 on a branch"),
            ("targets starts on a merge group",
             [("  targets:\n    if: github.event_name != 'merge_group'", "  targets:")], "merge group"),
            ("ci-ok starts on a merge group",
             [("always() && github.event_name != 'merge_group' && (", "always() && (")], "merge group"),
            ("private-names starts on a merge group",
             [("    if: github.event_name == 'schedule' || github.event_name == 'push'",
               "    if: github.event_name == 'merge_group' || github.event_name == 'schedule' || github.event_name == 'push'")], "merge group"),
            ("private-names off the scheduled run",
             [("    if: github.event_name == 'schedule' || github.event_name == 'push'",
               "    if: github.event_name == 'push'")], "schedule"),
            ("private-names off staging",
             [("    if: github.event_name == 'schedule' || github.event_name == 'push'",
               "    if: github.event_name == 'schedule'")], "staging push"),
            ("a test job that reads a job's output",
             [("|| inputs.job == 'test-arm64' }}", "|| inputs.job == 'test-arm64' || needs.targets.outputs.timeouts != '' }}")],
             "pull request"),
        ):
            with self.subTest(label=label):
                case = next(case for case in CASES if case.name == case_name)
                broken = mutate(*replacements)
                try:
                    faults = mismatches(broken, case)
                except Exception as error:  # an unresolved context is caught too
                    faults = [str(error)]
                self.assertNotEqual(faults, [], label)

    def test_tree_check_arm_and_train_controls(self):
        document = load(CI_TEXT)
        intent = next(case for case in CASES if case.name == "merge-bot tree check")
        train = next(case for case in CASES if case.name == "train by sjawhar")
        for job, case, arm in (
            ("test-arm64", intent, " || (github.event_name == 'workflow_dispatch' && inputs.merge-bot-intent != '')"),
            ("ci-ok", intent, " || (github.event_name == 'workflow_dispatch' && inputs.merge-bot-intent != '')"),
            ("ci-ok", train, " || (startsWith(github.ref, 'refs/heads/force-march/') && "
             "(github.triggering_actor == 'sjawhar' || github.triggering_actor == 'sjawhar-agent[bot]'))"),
        ):
            with self.subTest(job=job, case=case.name):
                self.assertEqual(mismatches(document, case), [])
                broken = copy.deepcopy(document)
                condition = broken["jobs"][job]["if"]
                self.assertEqual(condition.count(arm), 1)
                broken["jobs"][job]["if"] = condition.replace(arm, "", 1)
                self.assertNotEqual(mismatches(broken, case), [])


def job_names(job_id, job, context):
    matrix = (job.get("strategy") or {}).get("matrix") or {}
    rows = matrix_rows({key: value for key, value in matrix.items() if key not in ("include", "exclude")},
                       matrix.get("include"), matrix.get("exclude"))
    if not rows:
        raise AssertionError(f"{job_id} has no matrix rows")
    for row in rows:
        if "name" in job:
            name = interpolate(job["name"], Evaluator({**context, "matrix": row}))
        else:
            name = job_id
            if row:
                name += " (" + ", ".join(str(value) for value in row.values()) + ")"
        yield name


class Shape(unittest.TestCase):
    def test_push_is_only_the_staging_filter(self):
        triggers = load(CI_TEXT).get("on", load(CI_TEXT).get(True)) or {}
        self.assertEqual(triggers.get("push"), {"branches": ["automation/merge-bot/**"]})

    def test_the_staging_run_posts_no_protected_name(self):
        document = load(CI_TEXT)
        staging = next(case for case in CASES if case.name == "staging push")
        tree = next(case for case in CASES if case.name == "merge-bot tree check")
        for case in (staging, tree):
            context = case.context(document)
            names = []
            for job_id, job in document["jobs"].items():
                caller_names = list(job_names(job_id, job, context))
                called = str(job.get("uses", ""))
                if called.startswith("./.github/workflows/"):
                    body = load((REPO / called[2:]).read_text())
                    for caller_name in caller_names:
                        for inner_id, inner_job in body["jobs"].items():
                            names.extend(f"{caller_name} / {name}" for name in job_names(inner_id, inner_job, context))
                else:
                    names.extend(caller_names)
            self.assertTrue(names, case.name)
            for name in names:
                self.assertNotIn(name, PROTECTED_CHECKS, f"{case.name} job posts protected name {name}")
        context = staging.context(document)
        self.assertEqual(list(job_names("ci-ok", document["jobs"]["ci-ok"], context)), ["ci-ok (staging)"])
        self.assertEqual(list(job_names("pr-title", document["jobs"]["pr-title"], context)), ["pr-title (staging)"])
        self.assertEqual(list(job_names("private-names", document["jobs"]["private-names"], context)),
                         ["private-names (staging)"])
        self.assertEqual(list(job_names("ci-ok", document["jobs"]["ci-ok"], tree.context(document))),
                         ["ci-ok (dispatch)"])

    def test_pr_title_does_not_read_a_pull_request_on_a_staging_push(self):
        document = load(CI_TEXT)
        steps = document["jobs"]["pr-title"]["steps"]
        checkout = next(step for step in steps if str(step.get("uses", "")).startswith("actions/checkout@"))
        check = next(step for step in steps if step.get("name") ==
                     "Check the pull request's title, body, branch name, commits, comments and reviews")
        for case_name, expected in (("staging push", False), ("pull request", True), ("merge group", True)):
            case = next(case for case in CASES if case.name == case_name)
            for step in (checkout, check):
                with self.subTest(case=case_name, step=step.get("name", "checkout")):
                    self.assertEqual(runs(step, Evaluator(case.context(document)), "pr-title"), expected)

    def test_replaced_group_cancellation_runs_only_on_first_group_attempt(self):
        document = load(CI_TEXT)
        job = document["jobs"]["pr-title"]
        step = next(step for step in job["steps"] if "cancel-started-act.sh" in str(step.get("run", "")))
        for case_name, expected in (("merge group", True), ("merge group re-run", False),
                                    ("pull request", False), ("staging push", False)):
            case = next(case for case in CASES if case.name == case_name)
            with self.subTest(case=case_name):
                self.assertEqual(runs(step, Evaluator(case.context(document)), "cancel"), expected)
        broken = copy.deepcopy(step)
        broken["if"] = "github.event_name != 'merge_group'"
        case = next(case for case in CASES if case.name == "merge group")
        self.assertFalse(runs(broken, Evaluator(case.context(document)), "cancel"))

    def test_the_intent_names_its_run(self):
        document = load(CI_TEXT)
        tree = next(case for case in CASES if case.name == "merge-bot tree check")
        pull = next(case for case in CASES if case.name == "pull request")
        name = document.get("run-name", "")
        self.assertEqual(interpolate(name, Evaluator(tree.context(document))), f"merge-bot check {STAGING_ID}")
        self.assertEqual(interpolate(name, Evaluator(pull.context(document))), "")

    def test_each_staging_push_and_intent_run_has_a_group_of_its_own(self):
        document = load(CI_TEXT)
        concurrency = document["concurrency"]
        first = next(case for case in CASES if case.name == "staging push").context(document)
        second = next(case for case in CASES if case.name == "staging restart push").context(document)
        tree = next(case for case in CASES if case.name == "merge-bot tree check").context(document)
        other_tree = copy.deepcopy(tree)
        other_tree["github"]["run_id"] = "124"
        bare_dispatch = copy.deepcopy(first)
        bare_dispatch["github"]["event_name"] = "workflow_dispatch"
        group = concurrency["group"]
        self.assertNotEqual(interpolate(group, Evaluator(first)), interpolate(group, Evaluator(second)))
        self.assertNotEqual(interpolate(group, Evaluator(first)), interpolate(group, Evaluator(bare_dispatch)))
        self.assertNotEqual(interpolate(group, Evaluator(tree)), interpolate(group, Evaluator(other_tree)))
        for context in (first, second):
            self.assertFalse(interpolate(concurrency["cancel-in-progress"], Evaluator(context)))

    # packages/envoy/internal/dispatch/mergebot/cause.go reads FailedTargetsStep,
    # FailedTargetsArtifactPrefix and ExecutedTargetsArtifactPrefix.
    def assert_leg_evidence(self, document):
        for job in LEGS:
            steps = document["jobs"][job]["steps"]
            names = [step.get("name") for step in steps]
            self.assertIn("Judge this leg", names, job)
            verdict = names.index("Judge this leg")
            if job == "test-arm64":
                self.assertEqual(names[verdict + 1:], ["Check the graph, its inputs, the image triggers and the Go test name lists"])
            else:
                self.assertEqual(verdict, len(steps) - 1, job)
            evidence = names.index("Keep the ordinary run's evidence")
            self.assertIn("Write this leg's evidence for the merge bot", names, job)
            attribute = names.index("Write this leg's evidence for the merge bot")
            self.assertLess(evidence, attribute, job)
            writer = steps[attribute]
            self.assertTrue(writer.get("continue-on-error"), job)
            self.assertEqual(writer.get("timeout-minutes"), 10, job)
            self.assertTrue(runs(writer, Evaluator({}, failure=True), job))
            self.assertFalse(runs(writer, Evaluator({}, cancelled=True), job), job)
            validate = steps[names.index("Validate this leg's selection")]
            self.assertEqual(validate.get("env", {}).get("CI_LEG_CHECK_RUN_ID"), "${{ job.check_run_id }}", job)
            for step_name, artifact, path in (
                ("Keep this leg's failed targets for the merge bot",
                 "bazel-failed-${{ job.check_run_id }}", "${{ runner.temp }}/merge-bot/failed-targets.json"),
                ("Keep this leg's executed targets for the merge bot",
                 "bazel-executed-${{ job.check_run_id }}", "${{ runner.temp }}/merge-bot/executed-targets.json"),
            ):
                self.assertIn(step_name, names, job)
                index = names.index(step_name)
                upload = steps[index]
                self.assertLess(attribute, index, job)
                self.assertLess(index, verdict, job)
                self.assertTrue(upload.get("continue-on-error"), job)
                self.assertTrue(runs(upload, Evaluator({}, failure=True), job))
                self.assertFalse(runs(upload, Evaluator({}, cancelled=True), job), job)
                self.assertTrue(upload.get("uses", "").startswith("actions/upload-artifact@"), job)
                self.assertEqual(upload.get("with", {}).get("name"), artifact, job)
                self.assertEqual(upload.get("with", {}).get("path"), path, job)
                self.assertEqual(upload.get("with", {}).get("if-no-files-found"), "ignore", job)
                self.assertEqual(upload.get("with", {}).get("retention-days"), 14, job)

    def test_each_leg_keeps_the_merge_bots_evidence(self):
        document = load(CI_TEXT)
        self.assert_leg_evidence(document)
        broken = copy.deepcopy(document)
        steps = broken["jobs"]["test-arm64"]["steps"]
        verdict = next(i for i, step in enumerate(steps) if step.get("name") == "Judge this leg")
        writer = next(i for i, step in enumerate(steps) if step.get("name") == "Write this leg's evidence for the merge bot")
        steps[verdict], steps[writer] = steps[writer], steps[verdict]
        with self.assertRaises(AssertionError):
            self.assert_leg_evidence(broken)

    def conditions(self):
        documents = {"ci.yaml": load(CI_TEXT)}
        for name in ("ci-job-envoy-go.yaml", "ci-job-envoy-go-race-docs.yaml"):
            documents[name] = load((REPO / ".github/workflows" / name).read_text())
        for file, document in documents.items():
            for job_name, job in document["jobs"].items():
                yield f"{file} job {job_name}", job.get("if")
                for index, step in enumerate(job.get("steps") or []):
                    yield f"{file} job {job_name} step {index}", step.get("if")

    def test_no_condition_reads_a_job_output(self):
        for where, condition in self.conditions():
            self.assertNotRegex(str(condition or ""), r"needs\.[A-Za-z0-9_-]+\.outputs", where)

    def test_timeouts_are_read_only_by_timeout_minutes(self):
        document = load(CI_TEXT)
        for name, job in document["jobs"].items():
            for key, value in job.items():
                if "needs.targets.outputs" in json.dumps(value):
                    self.assertEqual(key, "timeout-minutes", f"job {name}'s {key} reads targets' outputs")

    def test_a_run_starts_at_most_ten_jobs(self):
        self.assertLessEqual(len(load(CI_TEXT)["jobs"]), 10)

    def test_matrices_are_literal(self):
        document = load(CI_TEXT)
        for job, legs in LEGS.items():
            self.assertEqual(document["jobs"][job]["strategy"]["matrix"], {"leg": legs})
        envoy = load((REPO / ".github/workflows/ci-job-envoy-go.yaml").read_text())
        self.assertEqual(list(envoy["jobs"]), ["envoy-go-legs"])
        self.assertEqual(envoy["jobs"]["envoy-go-legs"]["strategy"]["matrix"], {"leg": [1, 2, 3, 4, 5]})
        docs = load((REPO / ".github/workflows/ci-job-envoy-go-race-docs.yaml").read_text())
        self.assertEqual(docs["jobs"]["envoy-go-race-docs-leg-3"]["strategy"]["matrix"], {"leg": [3]})
        self.assertNotIn("if", docs["jobs"]["envoy-go-race-docs-leg-3"])
        self.assertEqual(docs["jobs"]["envoy-go-race-docs-legs"]["strategy"]["matrix"], {"leg": [1, 2]})

    def test_ci_ok_needs_every_other_job_and_no_job_writes_checks(self):
        document = load(CI_TEXT)
        self.assertEqual(set(document["jobs"]) - EVERY_JOB, {"private-names"})
        self.assertEqual(set(document["jobs"]["ci-ok"]["needs"]), EVERY_JOB - {"ci-ok"})
        for name, job in document["jobs"].items():
            self.assertNotIn("checks", job.get("permissions") or {}, name)
        self.assertNotIn("checks", document.get("permissions") or {})

    # The jobs of ci.yaml that ci-ok does not need, each with why. The old catalog harness's
    # every-job-has-a-class, whose lasting duty is this: a job either decides the verdict or says
    # here why it does not, so a job added to ci.yaml cannot fall outside the verdict unseen.
    VERDICT_EXEMPT = {
        "ci-ok": "the verdict itself",
        "private-names": "the merge bot reads its staging check separately",
    }

    def verdict_faults(self, document):
        jobs = document["jobs"]
        needs = jobs["ci-ok"].get("needs") or []
        needs = [needs] if isinstance(needs, str) else needs
        faults = [f"{name} is neither in ci-ok's needs nor exempt" for name in jobs
                  if name not in needs and name not in self.VERDICT_EXEMPT]
        faults += [f"{name} is exempt and in ci-ok's needs" for name in needs if name in self.VERDICT_EXEMPT]
        faults += [f"{name} is exempt and no job of ci.yaml" for name in self.VERDICT_EXEMPT if name not in jobs]
        return faults

    def test_every_job_is_in_ci_ok_needs_or_exempt(self):
        self.assertEqual(self.verdict_faults(load(CI_TEXT)), [])
        # A job added to ci.yaml outside ci-ok's needs is named.
        added = load(CI_TEXT)
        added["jobs"]["extra"] = {"runs-on": "ubuntu-24.04-arm", "steps": [{"run": "true"}]}
        self.assertEqual(self.verdict_faults(added), ["extra is neither in ci-ok's needs nor exempt"])
        # A job taken out of ci-ok's needs is named.
        dropped = mutate(("needs: [targets, pr-title, test-arm64, test-x86_64, test-browser, envoy-go-legs, envoy-go-race-docs]",
                          "needs: [targets, pr-title, test-arm64, test-x86_64, envoy-go-legs, envoy-go-race-docs]"))
        self.assertEqual(self.verdict_faults(dropped), ["test-browser is neither in ci-ok's needs nor exempt"])

    def graph_check_faults(self, document):
        """The root ruling's fallback: the one graph-check command is a step of one leg of one test
        job that ci-ok needs, not of targets, which only selects."""
        steps = [(name, step) for name, job in document["jobs"].items() for step in job.get("steps") or []
                 if "graph-checks.sh" in str(step.get("run", ""))]
        if len(steps) != 1:
            return [f"{len(steps)} steps run graph-checks.sh, not one: {[name for name, _ in steps]}"]
        job, step = steps[0]
        faults = []
        if job not in LEGS:
            faults.append(f"{job} runs graph-checks.sh, and it is no test job")
        if job not in (document["jobs"]["ci-ok"].get("needs") or []):
            faults.append(f"{job} runs graph-checks.sh, and ci-ok does not need it")
        leg = re.fullmatch(r"\$\{\{ !cancelled\(\) && matrix\.leg == (\d+) \}\}", str(step.get("if")))
        if not leg or int(leg.group(1)) not in LEGS.get(job, []):
            faults.append(f"{job}'s graph-checks.sh step runs in no single leg of its matrix: if {step.get('if')!r}")
        return faults

    def test_one_leg_that_ci_ok_needs_runs_the_graph_checks(self):
        document = load(CI_TEXT)
        self.assertEqual(self.graph_check_faults(document), [])
        job = next(name for name, j in document["jobs"].items() for step in j.get("steps") or []
                   if "graph-checks.sh" in str(step.get("run", "")))
        # A ci.yaml whose ci-ok no longer needs that leg's job is named.
        dropped = load(CI_TEXT)
        dropped["jobs"]["ci-ok"]["needs"] = [name for name in dropped["jobs"]["ci-ok"]["needs"] if name != job]
        self.assertEqual(self.graph_check_faults(dropped), [f"{job} runs graph-checks.sh, and ci-ok does not need it"])
        # The command back in targets, beside the leg's, is named.
        twice = load(CI_TEXT)
        twice["jobs"]["targets"]["steps"].append({"run": ".github/scripts/graph-checks.sh"})
        self.assertIn("2 steps run graph-checks.sh", self.graph_check_faults(twice)[0])


class Verdict(unittest.TestCase):
    def verdict(self, results):
        step = next(step for step in load(CI_TEXT)["jobs"]["ci-ok"]["steps"] if step.get("name") == "Judge every job of this run")
        needs = {name: {"result": result, "outputs": {}} for name, result in results.items()}
        return subprocess.run(["bash", "-eo", "pipefail", "-c", step["run"]], env={**os.environ, "NEEDS": json.dumps(needs)},
                              capture_output=True, text=True)

    def test_every_job_passed_or_skipped_by_its_own_condition(self):
        every = {name: "success" for name in EVERY_JOB - {"ci-ok"}}
        self.assertEqual(self.verdict(every).returncode, 0)
        draft = {**every, "pr-title": "skipped"}
        self.assertEqual(self.verdict(draft).returncode, 0)

    def test_a_failure_or_a_skip_after_targets_failed_fails(self):
        every = {name: "success" for name in EVERY_JOB - {"ci-ok"}}
        for job, result in (("test-x86_64", "failure"), ("test-browser", "cancelled"), ("envoy-go-race-docs", "failure")):
            ran = self.verdict({**every, job: result})
            self.assertEqual(ran.returncode, 1, job)
            self.assertIn(f"{job} did not succeed", ran.stdout + ran.stderr)
        refused = {name: "skipped" for name in WORK_JOBS} | {"targets": "failure", "pr-title": "success"}
        ran = self.verdict(refused)
        self.assertEqual(ran.returncode, 1)
        self.assertIn("targets", ran.stdout)
        self.assertRegex(ran.stdout, r"::error::ci-ok fails: (\S+,)*test-arm64")


unittest.main(argv=[sys.argv[0]], verbosity=2)
PY
