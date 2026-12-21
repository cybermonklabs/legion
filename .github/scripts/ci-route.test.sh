#!/usr/bin/env bash
# Holds .github/scripts/ci-route.sh and the job conditions of .github/workflows/ci.yaml to each
# other. One case per route and per refusal, each an event fixture (event, ref, actor, inputs):
# the case runs the real ci-route.sh, and evaluates every job's `if:` in the real ci.yaml over the
# same fixture with the shared evaluator, .github/scripts/workflow_expressions.py, following each
# job's needs (a job that needs `targets` starts only where `targets` succeeded, unless its `if:`
# says otherwise). It asserts that the jobs the conditions
# start are exactly the route's jobs, and that a refusal fails the script and starts no work job.
# The fixture's context holds the event fields and the run attempt alone, so a job condition that
# read anything else (a job's output among them) would be unresolved here and fail. Broken copies of ci.yaml are the
# negative controls. The verdict step of ci-ok is run over fixtures of its needs, too, a merge
# group's re-run attempt is held to run its checks as attempt 1 does, ci-ok's refusal of the merge
# bot's re-run attempt is evaluated over
# every case, ci-ok's own `if:` and each leg's evidence, upload and verdict steps run after a
# failure and on no cancelled run, every job of ci.yaml is in ci-ok's needs or exempt by name,
# with why, and no job of any workflow but ci.yaml's ci-ok has a plain name `ci-ok` or `ci-ok (…`,
# the job id `ci-ok` with no name, or a name expression that holds `ci-ok`. The same
# fixtures prove exactly one graph-check invocation per admitted route with targets: test-arm64
# leg 1 on pull_request, group, full and named test-arm64, and targets on release and other named
# jobs. Drafts and refused routes invoke none. Each test job's matrix is the legs targets writes
# (its `legs` output, read by strategy.matrix alone), and the jobs each route starts with every test
# job at its most legs (ci-targets/targets.py's JOBS) are held to recorded numbers, so a change that
# starts more jobs is seen. A leg that ci-leg.sh restores marks empty=true (an empty part whose
# entry says no docker) runs only the leg's own steps, and leg 1 of test-arm64 the graph checks'
# setup and the checks too, whatever restores' docker says; a leg with empty=false runs its setup,
# and the check of the test Docker's contract exactly where docker is true, in test-arm64 and
# test-x86_64 alone. The merge bot's staging push, a push of its automation/merge-bot/ branch,
# takes the group route, posts private-names on its first attempt, and is never cancelled; a push
# of any other branch is refused. On every route that writes a manifest, the test jobs the
# conditions start are exactly the manifest's `started` jobs (ci-targets/targets.py's
# started_jobs), which the readers of a run's evidence owe artifacts by.
# Pull-request fixtures also hold the quality producer and its setup, wait and artifact to the
# quality job, which ci-ok does not need, and pr-title to its text check alone. Each variable a
# test job's step gives a pull request a value no merge group gives it is in ci-targets/targets.py's
# PULL_REQUEST_VALUES, whose readers a change to what a run executes selects on the pull request.
set -euo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
PYTHONDONTWRITEBYTECODE=1 python3 - "$script_dir" <<'PY'
import importlib.util
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import unittest

import yaml

SCRIPTS = Path(sys.argv[1])
sys.path.insert(0, str(SCRIPTS))
from workflow_expressions import (Evaluator, Refused, Unknown, evaluated_env, expression_of,  # noqa: E402
                                  interpolate, resolved_matrix, runs, truthy, workflow_inputs)

REPO = SCRIPTS.parent.parent
CI_PATH = REPO / ".github/workflows/ci.yaml"
CI_TEXT = CI_PATH.read_text()
ROUTE = SCRIPTS / "ci-route.sh"

WORK_JOBS = {"test-arm64", "test-x86_64", "test-browser"}
EVERY_JOB = WORK_JOBS | {"gate", "targets", "pr-title", "ci-ok"}
ROUTE_JOBS = {"pull_request": EVERY_JOB, "group": EVERY_JOB, "full": EVERY_JOB,
              "release": {"targets", "test-x86_64"}}
STATUS = re.compile(r"\b(success|failure|always|cancelled)\s*\(", re.I)
TEST_JOBS = ("test-arm64", "test-x86_64", "test-browser")


def targets_module():
    # targets.py imports packing.py from beside it, as a run of it as a script finds it.
    sys.path.insert(0, str(SCRIPTS / "ci-targets"))
    spec = importlib.util.spec_from_file_location("ci_targets", SCRIPTS / "ci-targets/targets.py")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


# Each test job's most legs, read from targets.py, the one place they are written.
MOST = {job: most for job, (_, most) in targets_module().JOBS.items()}
MERGE_BOT_PREFIX = "refs/heads/automation/merge-bot/"
STAGING_REF = f"{MERGE_BOT_PREFIX}0193b6c4-1111-7000-8000-000000000001/1"
RUN_ID = "46000000001"
GRAPH_COMMAND = '.github/scripts/graph-checks.sh --execution "$RUNNER_TEMP/ci-targets/ci-executed.json"'
# ALL's clause for the train, as each job of ci.yaml writes it, which the broken copies take out.
TRAIN_CLAUSE = ("(startsWith(github.ref, 'refs/heads/force-march/') && (github.triggering_actor == 'sjawhar' "
                "|| github.triggering_actor == 'sjawhar-agent[bot]'))")
# private-names' condition, which the broken copies narrow and widen.
PRIVATE_NAMES_IF = ("    if: ((github.event_name == 'merge_group' || github.event_name == 'push' && "
                    "github.run_attempt == '1')) || github.event_name == 'schedule'")


def legs_needs(counts):
    """The needs context of a test job: targets succeeded and wrote each job's legs, 1 to its count."""
    legs = {job: list(range(1, count + 1)) for job, count in counts.items()}
    return {"targets": {"result": "success", "outputs": {"legs": json.dumps(legs)}}}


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


HELD = "merge-window:held"
HEAD_SHA = "d" * 40


class Case:
    def __init__(self, name, event, ref, *, actor="someone", inputs=None, draft=False, attempt="1",
                 route=None, job=None, refusal=None, action=None, label=None):
        self.name, self.event, self.ref, self.actor = name, event, ref, actor
        self.inputs, self.draft, self.attempt = inputs or {}, draft, attempt
        self.route, self.job, self.refusal = route, job, refusal
        # A pull request's event action, synchronize where a case names none, and the label of a
        # labeled or unlabeled event.
        self.action = action or ("synchronize" if event == "pull_request" else None)
        self.label = label

    @property
    def bot(self):
        """The merge bot's staging push that ci-route.sh admits: the group route on its branch."""
        return self.event == "push" and self.route == "group" and self.ref.startswith(MERGE_BOT_PREFIX)

    @property
    def other_label(self):
        """A run of a labeled or unlabeled event of another label than the merge window's."""
        return self.action in ("labeled", "unlabeled") and self.label != HELD

    def context(self, document):
        # The event fields alone: a job `if:` that reads any other context is unresolved.
        pull = self.event == "pull_request"
        return {"github": {"event_name": self.event, "ref": self.ref, "triggering_actor": self.actor,
                           "run_attempt": self.attempt, "run_id": RUN_ID, "sha": "c" * 40,
                           "event": {"action": self.action,
                                     "label": {"name": self.label},
                                     "pull_request": {"draft": self.draft if pull else None,
                                                      "number": 42 if pull else None,
                                                      "head": {"sha": HEAD_SHA if pull else None}}}},
                "inputs": dispatch_inputs(document, self.event, self.inputs)}

    def environment(self):
        return {"PATH": os.environ.get("PATH", "/usr/bin:/bin"), "GITHUB_EVENT_NAME": self.event,
                "GITHUB_REF": self.ref, "GITHUB_TRIGGERING_ACTOR": self.actor, "GITHUB_RUN_ATTEMPT": self.attempt}

    def run_route(self, document):
        """The real ci-route.sh, with the env ci.yaml's route step gives it over this fixture, so a
        copy whose step drops an input it needs routes the run wrongly here too."""
        validator = next(step for step in document["jobs"]["targets"]["steps"]
                         if "ci-route.sh" in str(step.get("run", "")))
        env = {**self.environment(), **evaluated_env(validator, Evaluator(self.context(document)))}
        return subprocess.run(["bash", str(ROUTE)], env=env, capture_output=True, text=True)


def needs_of(job):
    needs = job.get("needs") or []
    return [needs] if isinstance(needs, str) else list(needs)


def targets_outputs(document):
    """targets' outputs as a job that needs it reads them: every one unresolved, so a condition
    that read one fails here."""
    return {name: Unknown(f"needs.targets.outputs.{name} is no event field") for name in document["jobs"]["targets"]["outputs"]}


def started(document, case, refused, tests=""):
    """Each job's result as the run would leave it: a job starts where its needs and its `if:` let
    it, and `targets` fails on a refused route; every other job that starts succeeds. tests is
    targets' tests output: `none` where the pull request's gate tests nothing. As GitHub does, a
    job with no status function in its `if:` reads success() over every job up its needs chain, not
    its direct needs alone, so a job skipped anywhere up the chain skips it too."""
    results, ancestors = {}, {}
    for name, job in document["jobs"].items():
        ancestors[name] = set(needs_of(job)).union(*(ancestors[need] for need in needs_of(job)))
        chain = [results[ancestor] for ancestor in ancestors[name]]
        needs = {need: {"result": results[need], "outputs": {"tests": tests} if need == "gate"
                        else targets_outputs(document) if need == "targets" else {}}
                 for need in needs_of(job)}
        context = {**case.context(document), "needs": needs}
        text = job.get("if")
        expression = expression_of(text) if isinstance(text, str) else None
        condition = expression if expression is not None else (text if isinstance(text, str) else "")
        if text is None or not STATUS.search(condition):
            go = all(result == "success" for result in chain) and runs(job, Evaluator(context), name)
        else:
            evaluator = Evaluator(context, failure=any(result == "failure" for result in chain))
            evaluator.status["success"] = all(result == "success" for result in chain)
            go = runs(job, evaluator, name)
        results[name] = "skipped" if not go else ("failure" if name == "targets" and refused else "success")
    return results


def job_rows(job, context, where):
    """A job's matrix rows over the context; a job with no matrix is one row."""
    rows, unresolved = resolved_matrix((job.get("strategy") or {}).get("matrix", {}), Evaluator(context))
    if unresolved:
        raise AssertionError(f"{where}: the matrix reads what the fixture does not hold: {unresolved}")
    return rows


def started_jobs(document, case, counts, tests=""):
    """How many jobs the run starts, with each test job at counts' legs: one for each matrix row of
    each job that starts."""
    results = started(document, case, case.refusal is not None, tests)
    context = {**case.context(document), "needs": legs_needs(counts)}
    total = 0
    for name, job in document["jobs"].items():
        if results[name] == "skipped":
            continue
        total += len(job_rows(job, context, name))
    return total


CASES = [
    Case("pull request", "pull_request", "refs/pull/42/merge", route="pull_request"),
    Case("draft pull request", "pull_request", "refs/pull/42/merge", draft=True, route="pull_request"),
    Case("pull request opened", "pull_request", "refs/pull/42/merge", action="opened", route="pull_request"),
    Case("pull request ready for review", "pull_request", "refs/pull/42/merge", action="ready_for_review",
         route="pull_request"),
    # The merge window's label gates the tests (dispatch://INFRA-7964/spec#b-r-ci-gate): a run of its
    # labeled or unlabeled event starts every job a push run starts, and targets decides; a run of
    # another label's event starts none.
    *[Case(f"pull request {action} {HELD}", "pull_request", "refs/pull/42/merge", action=action, label=HELD,
           route="pull_request") for action in ("labeled", "unlabeled")],
    *[Case(f"pull request {action} another label", "pull_request", "refs/pull/42/merge", action=action,
           label="ci:extra", route="pull_request") for action in ("labeled", "unlabeled")],
    Case("draft pull request labeled another label", "pull_request", "refs/pull/42/merge", draft=True,
         action="labeled", label="ci:extra", route="pull_request"),
    Case("merge group", "merge_group", "refs/heads/gh-readonly-queue/main/pr-42-abc", route="group"),
    Case("merge group re-run", "merge_group", "refs/heads/gh-readonly-queue/main/pr-42-abc", attempt="2",
         route="group"),
    Case("train by sjawhar", "workflow_dispatch", "refs/heads/force-march/train-1", actor="sjawhar", route="group"),
    Case("train re-run by sjawhar-agent[bot]", "workflow_dispatch", "refs/heads/force-march/train-1",
         actor="sjawhar-agent[bot]", attempt="2", route="group"),
    Case("schedule", "schedule", "refs/heads/main", route="full"),
    Case("train with daily-comparison", "workflow_dispatch", "refs/heads/force-march/daily-1",
         actor="sjawhar-agent[bot]", inputs={"daily-comparison": True}, route="group"),
    Case("named test-arm64 with daily-comparison", "workflow_dispatch", "refs/heads/feature",
         inputs={"job": "test-arm64", "daily-comparison": True}, route="named", job="test-arm64"),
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
    Case("an event ci.yaml does not run on", "workflow_run", "refs/heads/main", refusal="not on workflow_run"),
    # The merge bot's staging push: its numbered branch, which ci.yaml's push trigger names alone.
    Case("merge bot staging push", "push", STAGING_REF, actor="legion-implementer[bot]", route="group"),
    Case("merge bot staging push re-run", "push", STAGING_REF, actor="legion-implementer[bot]", attempt="2",
         route="group"),
    # ci-route.sh and every job's condition read the bot's prefix alone: a push with an id in upper
    # case after it, or with no id, is the bot's staging push too.
    Case("merge bot staging push of an upper-case id", "push",
         MERGE_BOT_PREFIX + STAGING_REF.removeprefix(MERGE_BOT_PREFIX).upper(), actor="legion-implementer[bot]",
         route="group"),
    Case("merge bot staging push with no id", "push", f"{MERGE_BOT_PREFIX}1", actor="legion-implementer[bot]",
         route="group"),
    # A push of any other branch, which the trigger does not name: ci-route.sh refuses it as well.
    Case("a push of main", "push", "refs/heads/main", refusal="not of refs/heads/main"),
    Case("a push of a merge group's branch", "push", f"refs/heads/gh-readonly-queue/main/pr-42-{'4' * 40}",
         refusal="alone, not of refs/heads/gh-readonly-queue/main/"),
]


def mismatches(document, case):
    """What the run would start that the route does not admit, or the reverse, as text lines."""
    faults = []
    result = case.run_route(document)
    refused = case.refusal is not None
    if refused:
        if result.returncode == 0:
            faults.append(f"ci-route.sh admitted it as {result.stdout.strip()!r}")
        elif f"::error::" not in result.stderr or case.refusal not in result.stderr:
            faults.append(f"ci-route.sh's refusal does not say {case.refusal!r}: {result.stderr.strip()}")
    elif result.returncode != 0 or result.stdout != f"{case.route}\n":
        faults.append(f"ci-route.sh printed {result.stdout!r}, exit {result.returncode}, not {case.route!r}: "
                      f"{result.stderr.strip()}")
    results = started(document, case, refused)
    begun = {name for name, outcome in results.items() if outcome != "skipped"}
    if refused:
        if begun & WORK_JOBS:
            faults.append(f"a refused route starts work jobs {sorted(begun & WORK_JOBS)}")
        return faults
    want = set(ROUTE_JOBS.get(case.route) or {"targets", case.job}) - {"pr-title"}
    # The gate starts on every pull_request run, a draft's too, and on no other event.
    if case.event != "pull_request":
        want.discard("gate")
    if case.event == "pull_request" and case.draft:
        want = {"gate", "ci-ok"}
    # pr-title runs on every event but a dispatch, where none of its steps checks anything, and the
    # merge bot's staging push, which no pull request's text is the change of, so a release or named
    # dispatch starts only its route's jobs. It admits drafts, whose text check its step condition
    # skips.
    if case.event not in ("workflow_dispatch", "push"):
        want.add("pr-title")
    # quality runs on every pull request, a draft too, and on no other event.
    if case.event == "pull_request":
        want.add("quality")
    # A run of another label's event starts nothing, a draft's neither.
    if case.other_label:
        want = set()
    # private-names keeps its own condition too: every attempt of a merge group, the merge bot's
    # staging push's first attempt, and the scheduled run.
    if case.event == "merge_group" or (case.event == "push" and case.attempt == "1") or case.event == "schedule":
        want.add("private-names")
    if case.event == "schedule" or case.inputs.get("daily-comparison"):
        want.add("daily-report")
    if begun != want:
        faults.append(f"the conditions start {sorted(begun)}, the route {case.route} starts {sorted(want)}")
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
        self.assertGreaterEqual(sum(1 for case in CASES if case.refusal), 8)

    def test_ci_route_admits_only_the_jobs_the_cases_name(self):
        # The jobs ci-route.sh lets a dispatch name, read from its own refusal of one that names
        # none: exactly the jobs the named cases above run through ci.yaml, so a job ci.yaml no
        # longer has is refused, not admitted.
        case = next(case for case in CASES if case.name == "dispatch off main naming nothing")
        ran = case.run_route(load(CI_TEXT))
        named = re.search(r"must name a job \(one of ([^)]*)\)", ran.stderr)
        self.assertIsNotNone(named, ran.stderr)
        self.assertEqual(set(named.group(1).split()), WORK_JOBS)

    def manifest_faults(self, document, case, manifest_started):
        """Where the test jobs this case's `if:` conditions start and the jobs the manifest says
        the route started differ, as text lines. manifest_started is targets.py's started_jobs (the
        jobs the readers of a run's evidence owe an artifact by, .github/scripts/leg_selection.py),
        or a planted copy of it."""
        results = started(document, case, False)
        begun = sorted(job for job in TEST_JOBS if results[job] != "skipped")
        written = manifest_started(case.route, case.job or "")
        return [] if begun == written else [f"the conditions start {begun}, the manifest says {written}"]

    def test_the_manifest_names_the_test_jobs_the_conditions_start(self):
        # A draft starts no targets job, so it writes no manifest; a refused route starts nothing.
        module = targets_module()
        document = load(CI_TEXT)
        written = [case for case in CASES if not case.refusal and not case.draft and not case.other_label]
        self.assertEqual({case.route for case in written}, set(module.ROUTES))
        for case in written:
            with self.subTest(case=case.name):
                self.assertEqual(self.manifest_faults(document, case, module.started_jobs), [])

    def test_a_manifest_or_a_condition_that_disagrees_is_caught(self):
        module = targets_module()
        cases = {case.name: case for case in CASES}
        # The controls: the real file and the real started_jobs agree on each case planted here.
        for name in ("named test-browser on a branch", "release at a tag"):
            self.assertEqual(self.manifest_faults(load(CI_TEXT), cases[name], module.started_jobs), [], name)
        # test-browser's condition forgets its named dispatch: the manifest still says it started.
        document = mutate(("|| inputs.job == 'test-browser') }}", ") }}"))
        self.assertEqual(self.manifest_faults(document, cases["named test-browser on a branch"], module.started_jobs),
                         ["the conditions start [], the manifest says ['test-browser']"])
        # started_jobs forgets that the release route starts test-x86_64 alone.
        self.assertEqual(self.manifest_faults(load(CI_TEXT), cases["release at a tag"],
                                              lambda route, named: sorted(module.JOBS)),
                         ["the conditions start ['test-x86_64'], the manifest says "
                          "['test-arm64', 'test-browser', 'test-x86_64']"])

    def graph_check_invocations(self, document, case, counts=MOST, tests=""):
        """Evaluate admitted jobs and matrix rows, using the real validator step's outputs. tests is
        targets' `tests` output, `none` where the pull request's gate tests nothing.

        Other steps succeed; only the validator runs, so the proof invokes no graph check.
        """
        results = started(document, case, case.refusal is not None, tests)
        # Each test job's matrix is the legs targets wrote; by default every job at its most legs.
        needs = legs_needs(counts)
        needs["gate"] = {"result": "success", "outputs": {"tests": tests}}
        context = {**case.context(document), "needs": needs}
        validator = next(step for step in document["jobs"]["targets"]["steps"]
                         if "ci-route.sh" in str(step.get("run", "")))
        with tempfile.TemporaryDirectory(prefix="ci-route-graph-") as directory:
            output = Path(directory) / "outputs"
            env = {**case.environment(), **evaluated_env(validator, Evaluator(context)),
                   "RUNNER_TEMP": directory, "GITHUB_OUTPUT": str(output)}
            ran = subprocess.run(["bash", "-eo", "pipefail", "-c", validator["run"]],
                                 cwd=REPO, env=env, capture_output=True, text=True)
            outputs = dict(line.split("=", 1) for line in output.read_text().splitlines()) if output.exists() else {}
        # The run's checks that the queue still holds its group, and a leg's checkout, selection
        # download and Bazel setup, succeed, as every step but the validator does here.
        held = {step: {"outcome": "success", "outputs": {}}
                for step in ("held", "held-test", "checkout", "selection", "setup-bazel")}
        held["graph-bazel"] = {"outcome": "skipped", "outputs": {}}
        steps = {validator["id"]: {"outputs": outputs}, "held": held["held"]}
        invocations = []
        for name, job in document["jobs"].items():
            if results[name] == "skipped":
                continue
            rows, unresolved = resolved_matrix((job.get("strategy") or {}).get("matrix", {}), Evaluator(context))
            self.assertEqual(unresolved, {}, name)
            for row in rows:
                evaluator = Evaluator({**context, "matrix": row, "steps": steps if name == "targets" else held},
                                      failure=name == "targets" and ran.returncode != 0)
                for step in job.get("steps") or []:
                    commands = [line.strip() for line in str(step.get("run", "")).splitlines()
                                if "graph-checks.sh" in line]
                    if not commands:
                        continue
                    condition = str(step.get("if", ""))
                    if not evaluator.status["success"] and not STATUS.search(condition):
                        continue
                    if runs(step, evaluator, f"{name} {row} graph checks"):
                        invocations.extend((name, row.get("leg"), command) for command in commands)
        return invocations

    def test_exactly_one_graph_check_runs_on_every_admitted_route(self):
        document = load(CI_TEXT)
        for case in CASES:
            with self.subTest(case=case.name):
                if case.refusal or (case.event == "pull_request" and case.draft) or case.other_label:
                    expected = []
                elif case.route == "release" or (case.route == "named" and case.job != "test-arm64"):
                    expected = [("targets", None, GRAPH_COMMAND)]
                else:
                    expected = [("test-arm64", 1, GRAPH_COMMAND)]
                self.assertEqual(self.graph_check_invocations(document, case), expected)

    def test_a_run_whose_gate_tests_nothing_starts_no_test_job(self):
        # Every decision of the pull request's gate but test makes targets' tests output `none`:
        # no test job starts, so no leg runs, no service starts and no graph check runs; targets,
        # pr-title, quality and ci-ok still run.
        document = load(CI_TEXT)
        case = next(case for case in CASES if case.name == "pull request")
        tiny = {job: 1 for job in TEST_JOBS}
        self.assertEqual({name for name, result in started(document, case, False, "none").items() if result != "skipped"},
                         {"gate", "targets", "pr-title", "quality", "ci-ok"})
        self.assertEqual(started_jobs(document, case, MOST, "none"), 5)
        self.assertEqual(self.graph_check_invocations(document, case, tiny, tests="none"), [])
        self.assertEqual(self.graph_check_invocations(document, case, tiny), [("test-arm64", 1, GRAPH_COMMAND)])
        # A route other than a pull request's has no gate, so its tests output is empty and every job starts.
        group = next(case for case in CASES if case.name == "merge group")
        self.assertEqual(started_jobs(document, group, MOST), Shape.STARTED["merge group"])
        # The control: test-arm64 without the gate starts its legs, and the graph checks, on a run
        # that tests nothing.
        broken = mutate(("  test-arm64:\n    needs: [gate, targets]\n    if: ${{ !cancelled() && needs.targets.result == 'success' && needs.gate.outputs.tests != 'none' && (",
                         "  test-arm64:\n    needs: [gate, targets]\n    if: ${{ !cancelled() && needs.targets.result == 'success' && ("))
        self.assertEqual(self.graph_check_invocations(broken, case, tiny, tests="none"), [("test-arm64", 1, GRAPH_COMMAND)])

    def test_missing_and_duplicate_graph_check_placements_are_caught(self):
        for job, leg, case_name in (("test-arm64", 1, "pull request"), ("targets", None, "release at a tag")):
            case = next(case for case in CASES if case.name == case_name)
            invocation = (job, leg, GRAPH_COMMAND)
            self.assertEqual(self.graph_check_invocations(load(CI_TEXT), case), [invocation])
            for mutation, expected in (("remove", []), ("duplicate", [invocation, invocation])):
                with self.subTest(job=job, mutation=mutation):
                    document = load(CI_TEXT)
                    steps = document["jobs"][job]["steps"]
                    step = next(step for step in steps if "graph-checks.sh" in str(step.get("run", "")))
                    if mutation == "remove":
                        steps.remove(step)
                    else:
                        steps.insert(steps.index(step) + 1, dict(step))
                    actual = self.graph_check_invocations(document, case)
                    self.assertEqual(actual, expected)
                    self.assertNotEqual(actual, [invocation])

    def test_broken_graph_check_gates_change_observable_invocations(self):
        arm = ("test-arm64", 1, GRAPH_COMMAND)
        targets = ("targets", None, GRAPH_COMMAND)
        held = "steps.held.outcome != 'failure' && steps.held-test.outcome != 'failure'"
        checked = "steps.checkout.outcome == 'success' && steps.selection.outcome == 'success'"
        for label, replacements, case_name, expected, broken in (
            ("test-arm64 forgets its named dispatch",
             [("|| inputs.job == 'test-arm64') }}", ") }}")],
             "named test-arm64 on a branch", [arm], []),
            ("the leg gate omits only merge groups",
             [(f"{checked} && matrix.leg == 1 && {held} && ",
               f"{checked} && matrix.leg == 1 && {held} && github.event_name != 'merge_group' && ")],
             "merge group", [arm], []),
            ("the leg gate is removed",
             [(f"{checked} && matrix.leg == 1 && {held} && ", f"{checked} && {held} && ")],
             "pull request", [arm], [("test-arm64", leg, GRAPH_COMMAND) for leg in range(1, MOST["test-arm64"] + 1)]),
            ("the targets gate is removed",
             [("        if: ${{ !cancelled() && steps.held.outcome != 'failure' && (steps.route.outputs.route == 'release' || "
               "(steps.route.outputs.route == 'named' && inputs.job != 'test-arm64')) }}\n", "")],
             "pull request", [arm], [targets, arm]),
            ("a second targets gate duplicates only release",
             [("      # Routes with no arm64 leg run the graph checks here; no job condition reads this step.\n",
               '      - name: Duplicate the graph checks on release\n'
               "        if: ${{ steps.route.outputs.route == 'release' }}\n"
               f'        run: {GRAPH_COMMAND}\n'
               "      # Routes with no arm64 leg run the graph checks here; no job condition reads this step.\n")],
             "release at a tag", [targets], [targets, targets]),
        ):
            with self.subTest(label=label):
                case = next(case for case in CASES if case.name == case_name)
                self.assertEqual(self.graph_check_invocations(load(CI_TEXT), case), expected)
                actual = self.graph_check_invocations(mutate(*replacements), case)
                self.assertEqual(actual, broken)
                self.assertNotEqual(actual, expected)

    def test_broken_copies_are_caught(self):
        for label, replacements, case_name in (
            ("test-arm64 forgets its named dispatch",
             [("|| inputs.job == 'test-arm64') }}", ") }}")], "named test-arm64 on a branch"),
            ("test-x86_64 forgets the release",
             [("|| inputs.job == 'test-x86_64' || (inputs.two-builds-previous != '' && inputs.job == '')) }}",
               "|| inputs.job == 'test-x86_64') }}")], "release at a tag"),
            ("ci-ok without the train",
             [(f"|| {TRAIN_CLAUSE}) }}", ") }}")], "train by sjawhar"),
            ("pr-title on the merge bot's staging push",
             [("    if: github.event_name != 'workflow_dispatch' && github.event_name != 'push' && ",
               "    if: github.event_name != 'workflow_dispatch' && ")], "merge bot staging push"),
            ("private-names on a merge group's first attempt alone",
             [(PRIVATE_NAMES_IF, "    if: ((github.event_name == 'merge_group' || github.event_name == 'push') && github.run_attempt == '1') || github.event_name == 'schedule'")],
             "merge group re-run"),
            ("private-names on every attempt of the merge bot's push",
             [(PRIVATE_NAMES_IF, "    if: (github.event_name == 'merge_group' || github.event_name == 'push') || github.event_name == 'schedule'")],
             "merge bot staging push re-run"),
            ("private-names off the scheduled run",
             [(PRIVATE_NAMES_IF, "    if: ((github.event_name == 'merge_group' || github.event_name == 'push' && github.run_attempt == '1'))")],
             "schedule"),
            ("private-names off the merge bot's staging push",
             [(PRIVATE_NAMES_IF, "    if: (github.event_name == 'merge_group') || github.event_name == 'schedule'")],
             "merge bot staging push"),
            ("a test job that reads a job's output",
             [("|| inputs.job == 'test-arm64') }}", "|| inputs.job == 'test-arm64' || needs.targets.outputs.timeouts != '') }}")],
             "pull request"),
        ):
            with self.subTest(label=label):
                case = next(case for case in CASES if case.name == case_name)
                # The control: the real file agrees on this case. A replacement that matches no
                # text fails here, in mutate, never as a fault the copy did not cause.
                self.assertEqual(mismatches(load(CI_TEXT), case), [], label)
                document = mutate(*replacements)
                try:
                    faults = mismatches(document, case)
                except Exception as error:  # an unresolved context is caught too
                    faults = [str(error)]
                self.assertNotEqual(faults, [], label)

    def test_the_graph_checks_run_on_a_leg_every_selection_starts(self):
        # A pull request whose arm64 class takes one leg still runs the graph checks, on leg 1; a
        # gate on leg 3, as when every run took twelve legs, would run them nowhere.
        case = next(case for case in CASES if case.name == "pull request")
        tiny = {job: 1 for job in TEST_JOBS}
        self.assertEqual(self.graph_check_invocations(load(CI_TEXT), case, tiny), [("test-arm64", 1, GRAPH_COMMAND)])
        held = "steps.held.outcome != 'failure' && steps.held-test.outcome != 'failure'"
        checked = "steps.checkout.outcome == 'success' && steps.selection.outcome == 'success'"
        broken = mutate((f"{checked} && matrix.leg == 1 && {held} && ",
                         f"{checked} && matrix.leg == 3 && {held} && "))
        self.assertEqual(self.graph_check_invocations(broken, case, tiny), [])

    def test_browser_widened_to_every_dispatch_is_caught(self):
        # Every test job needs targets alone, so on an x86 dispatch the browser job's own
        # condition decides whether it starts.
        case = next(case for case in CASES if case.name == "named test-x86_64 on a branch")
        document = load(CI_TEXT)
        self.assertEqual(mismatches(document, case), [])
        self.assertEqual(started(document, case, False)["test-browser"], "skipped")
        browser = document["jobs"]["test-browser"]
        old = "inputs.job == 'test-browser'"
        self.assertEqual(browser["if"].count(old), 1)
        browser["if"] = browser["if"].replace(old, "github.event_name == 'workflow_dispatch'")
        self.assertEqual(started(document, case, False)["test-browser"], "success")
        self.assertNotEqual(mismatches(document, case), [])

    def test_draft_targets_gate_is_required_without_excluding_other_routes(self):
        document = load(CI_TEXT)
        document["jobs"]["targets"].pop("if", None)
        draft = next(case for case in CASES if case.name == "draft pull request")
        self.assertNotEqual(mismatches(document, draft), [])
        for name in ("pull request", "merge group", "schedule"):
            case = next(case for case in CASES if case.name == name)
            self.assertEqual(mismatches(document, case), [])

    def test_browser_accounting_skips_drafts_and_untested_runs_but_runs_on_ready_group_and_schedule(self):
        # A pull request's run whose gate tests nothing ran no browser leg, so it owes no row.
        document = load(CI_TEXT)
        step = next(step for step in document["jobs"]["ci-ok"]["steps"]
                    if step.get("name") == "Account for every browser target's rows")
        for name, tests, expected in (("draft pull request", "none", False), ("pull request", "", True),
                                      ("pull request", "none", False), ("merge group", "", True), ("schedule", "", True)):
            case = next(case for case in CASES if case.name == name)
            with self.subTest(case=name, tests=tests):
                needs = {"gate": {"result": "success", "outputs": {"tests": tests}}}
                self.assertEqual(runs(step, Evaluator({**case.context(document), "needs": needs}), name), expected)


def quality_kind(job, step):
    command = str(step.get("run", ""))
    action = str(step.get("uses", "")).split("@")[0]
    if "pr-title-check.sh" in command:
        return "title"
    if "quality/quality report" in command:
        return "producer"
    if "harness-pool/quality" in command and " wait " in command:
        return "wait"
    if "provenance.json" in command:
        return "provenance"
    if action == "actions/upload-artifact" and (step.get("with") or {}).get("name") == "quality-report":
        return "upload"
    # The report's own native Go cache; the test legs restore go-envoy-test for their host-go tests.
    if job in {"targets", "pr-title", "quality"} and action == "actions/cache/restore" and \
            str((step.get("with") or {}).get("key", "")).startswith("go-envoy-"):
        return "restore"
    if job in {"targets", "pr-title", "quality"} and "bun install" in command:
        return "dependencies"
    if job in {"targets", "pr-title", "quality"} and action == "./.github/actions/setup-bun":
        return "setup-bun"
    if job in {"pr-title", "quality"}:
        if "fetch-main-history.sh" in command:
            return "history"
        if "edited-migrations-base.sh" in command:
            return "base"
        if action == "actions/setup-go":
            return "setup-go"
    return None


def walked_steps(document, case, name, *, failed=(), cancelled=False, variables=None):
    """Evaluate the real step conditions in order; only the named external operations fail.
    variables are the repository variables (vars) the run reads; None reads every one as unset."""
    results = started(document, case, case.refusal is not None)
    if results[name] == "skipped":
        return [], False
    history, active, failure = {}, [], False
    for index, step in enumerate(document["jobs"][name].get("steps") or []):
        evaluator = Evaluator({**case.context(document), "steps": history,
                               **({"vars": variables} if variables is not None else {})},
                              failure=failure, cancelled=cancelled)
        condition = str(step.get("if", ""))
        admitted = (evaluator.status["success"] or STATUS.search(condition)) and runs(
            step, evaluator, f"{name} step {index}")
        kind = quality_kind(name, step)
        if admitted:
            active.append((index, kind, step))
            refused = step.get("name") == "Refuse a re-run attempt of a merge-bot staging run"
            outcome = "failure" if kind in failed or refused else "success"
            # continue-on-error is a boolean or an expression, as GitHub reads it.
            spared = step.get("continue-on-error", False)
            if isinstance(spared, str):
                spared = truthy(interpolate(spared, evaluator))
            failure |= outcome == "failure" and spared is not True
        else:
            outcome = "skipped"
        if "id" in step:
            history[step["id"]] = {"outcome": outcome, "outputs": {}}
    return active, failure


class QualityReport(unittest.TestCase):
    REPORT = ["history", "base", "setup-go", "restore", "setup-bun", "dependencies",
              "producer", "wait", "provenance", "upload"]

    def trace(self, document, case, name, **kwargs):
        return [kind for _, kind, _ in walked_steps(document, case, name, **kwargs)[0] if kind]

    def test_report_off_uploads_no_artifact_and_unset_keeps_the_upload(self):
        # QUALITY_REPORT=off runs no report, so the quality job uploads no artifact, and
        # quality-report-post.yaml, finding none, posts no check. pr-title's text check runs either way.
        document = load(CI_TEXT)
        for name in ("pull request", "draft pull request"):
            case = next(case for case in CASES if case.name == name)
            text = [] if case.draft else ["title"]
            with self.subTest(case=name, variables="off"):
                self.assertEqual(self.trace(document, case, "quality", variables={"QUALITY_REPORT": "off"}),
                                 [kind for kind in self.REPORT if kind != "upload"])
                self.assertEqual(self.trace(document, case, "pr-title", variables={"QUALITY_REPORT": "off"}), text)
            for variables in (None, {}, {"QUALITY_REPORT": "on"}):
                with self.subTest(case=name, variables=variables):
                    self.assertEqual(self.trace(document, case, "quality", variables=variables), self.REPORT)

    def assert_placement(self, document, case):
        # The report's steps are the quality job's alone, and pr-title holds the text check and the
        # history a merge group's check reads, so the required check waits for no report.
        for name, job in document["jobs"].items():
            kinds = [quality_kind(name, step) for step in job.get("steps") or [] if quality_kind(name, step)]
            self.assertEqual(kinds, {"quality": self.REPORT, "pr-title": ["history", "title"]}.get(name, []), name)
        # The text check runs on every event but a dispatch, a schedule, the merge bot's staging push
        # and a draft, a merge group's on every attempt; only a merge group's reads history. The
        # report runs on every pull request, a draft's too. A run of another label's event runs
        # neither.
        title = case.event not in {"workflow_dispatch", "schedule", "push"} and not case.draft and \
            not case.other_label
        history = ["history"] if case.event == "merge_group" else []
        self.assertEqual(self.trace(document, case, "pr-title"), (history + ["title"]) if title else [], case.name)
        self.assertEqual(self.trace(document, case, "quality"),
                         self.REPORT if case.event == "pull_request" and not case.other_label else [], case.name)
        self.assertEqual(needs_of(document["jobs"]["quality"]), [])
        self.assertNotIn("quality", needs_of(document["jobs"]["ci-ok"]))

    def test_the_title_and_the_report_run_in_their_own_jobs(self):
        document = load(CI_TEXT)
        for case in CASES:
            with self.subTest(case=case.name):
                self.assert_placement(document, case)

    def test_a_failed_history_fetch_fails_a_merge_groups_text_check_and_spares_the_report(self):
        # A merge group's text check reads the group's range from the history, so a failed fetch
        # fails pr-title before the check runs on a history it could not read. The report's fetch
        # feeds the report alone, which never fails its job.
        document = load(CI_TEXT)
        group = next(case for case in CASES if case.event == "merge_group" and case.attempt == "1")
        active, failure = walked_steps(document, group, "pr-title", failed={"history"})
        self.assertTrue(failure)
        self.assertNotIn("title", [kind for _, kind, _ in active])
        pull = next(case for case in CASES if case.name == "pull request")
        active, failure = walked_steps(document, pull, "quality", failed={"history"})
        self.assertFalse(failure)
        self.assertEqual([kind for _, kind, _ in active if kind in {"wait", "provenance", "upload"}],
                         ["wait", "provenance", "upload"])
        # The control: without its continue-on-error the report's failed fetch would fail its job.
        step = next(step for step in document["jobs"]["quality"]["steps"]
                    if quality_kind("quality", step) == "history")
        step.pop("continue-on-error")
        self.assertTrue(walked_steps(document, pull, "quality", failed={"history"})[1])

    def test_report_and_setup_failures_do_not_fail_the_job(self):
        document = load(CI_TEXT)
        case = next(case for case in CASES if case.name == "pull request")
        for kind in self.REPORT:
            with self.subTest(failed=kind):
                active, failure = walked_steps(document, case, "quality", failed={kind})
                self.assertFalse(failure)
                self.assertEqual([k for _, k, _ in active if k in {"wait", "provenance", "upload"}],
                                 ["wait", "provenance", "upload"])
                if kind in {"base", "setup-go", "dependencies"}:
                    self.assertNotIn("producer", [k for _, k, _ in active])

    def test_cancellation_starts_no_report_step(self):
        document = load(CI_TEXT)
        for case in CASES:
            for name in ("pr-title", "quality"):
                with self.subTest(case=case.name, job=name):
                    self.assertEqual(self.trace(document, case, name, cancelled=True), [])

    def test_moved_skipped_draft_waited_for_and_duplicate_producers_are_caught(self):
        for mutation, case_name in (("back into pr-title", "pull request"), ("into targets", "pull request"),
                                    ("skip draft", "draft pull request"), ("needed by ci-ok", "pull request"),
                                    ("duplicate producer", "pull request")):
            with self.subTest(mutation=mutation):
                document = load(CI_TEXT)
                job = document["jobs"]["quality"]
                report = [step for step in job["steps"] if quality_kind("quality", step) in self.REPORT[1:]]
                if mutation == "back into pr-title":
                    # The layout this replaced: the report in the required job, after its text check.
                    job["steps"] = [step for step in job["steps"] if step not in report]
                    document["jobs"]["pr-title"]["steps"].extend(report)
                elif mutation == "into targets":
                    job["steps"] = [step for step in job["steps"] if step not in report]
                    document["jobs"]["targets"]["steps"].extend(report)
                elif mutation == "skip draft":
                    job["if"] = "${{ github.event_name == 'pull_request' && !github.event.pull_request.draft }}"
                elif mutation == "needed by ci-ok":
                    document["jobs"]["ci-ok"]["needs"].append("quality")
                else:
                    producer = next(step for step in job["steps"] if quality_kind("quality", step) == "producer")
                    job["steps"].insert(job["steps"].index(producer) + 1, dict(producer))
                case = next(case for case in CASES if case.name == case_name)
                with self.assertRaises(AssertionError):
                    self.assert_placement(document, case)

    def test_a_blocking_report_control_is_caught(self):
        case = next(case for case in CASES if case.name == "pull request")
        document = load(CI_TEXT)
        producer = next(step for step in document["jobs"]["quality"]["steps"]
                        if quality_kind("quality", step) == "producer")
        producer.pop("continue-on-error")
        self.assertTrue(walked_steps(document, case, "quality", failed={"producer"})[1])

    def test_report_artifact_keeps_pr_head_provenance_and_upload_contract(self):
        steps = load(CI_TEXT)["jobs"]["quality"]["steps"]
        provenance = next(step for step in steps if quality_kind("quality", step) == "provenance")
        self.assertEqual(provenance["env"], {"HEAD_SHA": "${{ github.event.pull_request.head.sha }}"})
        with tempfile.TemporaryDirectory(prefix="ci-route-quality-") as directory:
            env = {"PATH": os.environ.get("PATH", "/usr/bin:/bin"), "RUNNER_TEMP": directory,
                   "GITHUB_RUN_ID": "41", "GITHUB_RUN_ATTEMPT": "2", "HEAD_SHA": "a" * 40}
            ran = subprocess.run(["bash", "-eo", "pipefail", "-c", provenance["run"]],
                                 env=env, capture_output=True, text=True)
            self.assertEqual(ran.returncode, 0, ran.stdout + ran.stderr)
            self.assertEqual(json.loads((Path(directory) / "quality/provenance.json").read_text()),
                             {"run_id": "41", "run_attempt": "2", "head_sha": "a" * 40})
        upload = next(step for step in steps if quality_kind("quality", step) == "upload")
        self.assertEqual(upload["with"], {"name": "quality-report", "path": "${{ runner.temp }}/quality",
                                        "retention-days": 30, "if-no-files-found": "error", "overwrite": True})
        # The report reads the whole merge tree; pr-title's text check reads .github alone, on a
        # pull request as on a merge group.
        for name, sparse in (("quality", None), ("pr-title", ".github")):
            checkout = next(step for step in load(CI_TEXT)["jobs"][name]["steps"]
                            if str(step.get("uses", "")).startswith("actions/checkout@"))
            self.assertEqual(checkout["with"].get("sparse-checkout"), sparse, name)
            self.assertNotIn("ref", checkout["with"])
            self.assertIs(checkout["with"]["persist-credentials"], False)


class QualityGoCache(unittest.TestCase):
    def assert_restore_before_quality_go(self, document, case):
        producers = [(name, job) for name, job in document["jobs"].items()
                     if any(quality_kind(name, step) == "producer" for step in job.get("steps") or [])]
        self.assertEqual(len(producers), 1)
        name, job = producers[0]
        self.assertEqual(name, "quality")
        steps = job["steps"]
        active = []
        for index, _, step in walked_steps(document, case, name)[0]:
            action = str(step.get("uses", "")).split("@")[0]
            if action == "actions/cache/restore":
                active.append(("restore", index, step))
            elif re.search(r"(?m)^\s*go\s", str(step.get("run", ""))):
                active.append(("go", index, step))
        report = case.event == "pull_request" and not case.other_label
        self.assertEqual([kind for kind, _, _ in active], ["restore", "go"] if report else [], case.name)
        if report:
            _, restore_index, _ = active[0]
            _, go_index, build = active[1]
            setup_index = next(index for index, step in enumerate(steps)
                               if str(step.get("uses", "")).startswith("actions/setup-go@"))
            self.assertIn(setup_index, [index for index, _, _ in walked_steps(document, case, name)[0]])
            self.assertEqual(restore_index, setup_index + 1)
            self.assertLess(restore_index, go_index)
            self.assertIn("go -C tools/quality/cmd/quality build .", build["run"])

    def test_only_pull_requests_restore_before_the_first_quality_go_build(self):
        document = load(CI_TEXT)
        for case in CASES:
            with self.subTest(case=case.name):
                self.assert_restore_before_quality_go(document, case)

    def test_quality_go_restore_reads_the_existing_producer(self):
        steps = load(CI_TEXT)["jobs"]["quality"]["steps"]
        setup = next(step for step in steps if str(step.get("uses", "")).startswith("actions/setup-go@"))
        self.assertEqual(setup["id"], "setup-go")
        self.assertIs(setup["with"]["cache"], False)
        restore = next(step for step in steps if str(step.get("uses", "")).startswith("actions/cache/restore@"))
        key = "go-envoy-${{ runner.os }}-${{ runner.arch }}-go${{ steps.setup-go.outputs.go-version }}"
        self.assertEqual(restore["with"], {
            "path": "~/go/pkg/mod\n~/.cache/go-build\n",
            "key": key,
            "restore-keys": key + "-",
        })
        producer = load((REPO / ".github/workflows/ci-caches.yaml").read_text())["jobs"]["envoy"]["steps"]
        saved = next(step for step in producer if str(step.get("uses", "")).startswith("actions/cache/save@"))
        self.assertEqual(saved["with"]["path"], restore["with"]["path"])
        self.assertEqual(saved["with"]["key"], key + "-${{ github.sha }}")

    def test_late_disabled_and_widened_quality_go_restores_are_caught(self):
        for mutation, case_name in (("after build", "pull request"), ("disabled on PR", "pull request"),
                                    ("also on merge groups", "merge group")):
            with self.subTest(mutation=mutation):
                document = load(CI_TEXT)
                steps = document["jobs"]["quality"]["steps"]
                restore = next(step for step in steps
                               if str(step.get("uses", "")).startswith("actions/cache/restore@"))
                if mutation == "after build":
                    steps.remove(restore)
                    build_index = next(index for index, step in enumerate(steps)
                                       if "go -C tools/quality/cmd/quality build ." in str(step.get("run", "")))
                    steps.insert(build_index + 1, restore)
                elif mutation == "disabled on PR":
                    restore["if"] = "github.event_name != 'pull_request'"
                else:
                    # The job runs on pull requests alone, so the restore reaches a merge group
                    # only where both conditions widen.
                    document["jobs"]["quality"]["if"] = "github.event_name != 'workflow_dispatch'"
                    restore.pop("if")
                case = next(case for case in CASES if case.name == case_name)
                with self.assertRaises(AssertionError):
                    self.assert_restore_before_quality_go(document, case)



class Shape(unittest.TestCase):
    def conditions(self):
        documents = {"ci.yaml": load(CI_TEXT)}
        for file, document in documents.items():
            for job_name, job in document["jobs"].items():
                yield f"{file} job {job_name}", job.get("if"), True
                for index, step in enumerate(job.get("steps") or []):
                    yield f"{file} job {job_name} step {index}", step.get("if"), False

    GATE = "!cancelled() && needs.targets.result == 'success' && needs.gate.outputs.tests != 'none' && ("

    def test_the_test_jobs_start_off_a_pull_request_where_the_gate_is_skipped(self):
        # Off a pull request the gate job is skipped, and GitHub's implicit success() reads every
        # job up the needs chain, so a test job starts after targets only through its own status
        # function: !cancelled() and targets' own success.
        document = load(CI_TEXT)
        cases = [case for case in CASES if case.name in ("merge group", "schedule", "merge bot staging push",
                                                         "bypass check's dispatch of main")]
        self.assertEqual(len(cases), 4)
        for case in cases:
            with self.subTest(case=case.name):
                results = started(document, case, False)
                self.assertEqual(results["gate"], "skipped")
                self.assertEqual({job for job in WORK_JOBS if results[job] == "success"}, WORK_JOBS)
        # The control: test-x86_64's condition without its status function starts it on no such run.
        broken = load(CI_TEXT)
        broken["jobs"]["test-x86_64"]["if"] = broken["jobs"]["test-x86_64"]["if"].replace(
            "!cancelled() && needs.targets.result == 'success' && ", "")
        for case in cases:
            with self.subTest(control=case.name):
                self.assertEqual(started(broken, case, False)["test-x86_64"], "skipped")

    def test_no_condition_reads_a_job_output_but_the_gates_tests(self):
        # A job's `if:` reads the event alone, since ci-ok counts a job its own `if:` skipped as
        # passed; the test jobs' also read the gate's tests output, first, as a whole, so a run that
        # tests nothing starts no leg, and ci-ok judges the gate's decision for it. One step reads
        # it too: targets' no-tests, which records that the run tests nothing.
        document = load(CI_TEXT)
        for where, condition, is_job in self.conditions():
            text = str(condition or "")
            job = where.split()[2]
            if is_job and job in TEST_JOBS:
                self.assertTrue(text.startswith("${{ " + self.GATE) and text.endswith(") }}"), where)
                text = text.replace(self.GATE, "(", 1)
            if not is_job and job == "ci-ok":
                text = text.replace("needs.gate.outputs.tests != 'none'", "")
            self.assertNotRegex(text, r"needs\.[A-Za-z0-9_-]+\.outputs", where)
        self.assertLessEqual(set(TEST_JOBS), set(document["jobs"]))

    def test_job_outputs_are_read_by_the_test_jobs_targets_and_ci_ok_alone(self):
        document = load(CI_TEXT)
        readers = {"targets": set(), "gate": set()}
        for name, job in document["jobs"].items():
            for key, value in job.items():
                for producer in readers:
                    if f"needs.{producer}.outputs" in json.dumps(value):
                        self.assertIn(key, ("timeout-minutes", "strategy", "if", "name", "steps", "outputs"),
                                      f"job {name}'s {key} reads {producer}' outputs")
                        readers[producer].add((name, key))
                if key == "steps":
                    for step in value:
                        for step_key, step_value in step.items():
                            if "needs.targets.outputs" in json.dumps(step_value):
                                self.assertEqual(step_key, "timeout-minutes", f"job {name}'s step {step.get('name')}")
                                readers["targets"].add((name, f"step {step.get('name')}"))
        self.assertEqual(readers["targets"], {(job, key) for job in TEST_JOBS for key in
                                              ("timeout-minutes", "strategy", "steps",
                                               "step Run this leg's ordinary bazel test",
                                               "step Run the daily pair from nothing and compare it")})
        self.assertEqual(readers["gate"], {(job, "if") for job in TEST_JOBS} | {("ci-ok", "name"), ("ci-ok", "steps")})
        self.assertEqual(set(document["jobs"]["targets"]["outputs"]),
                         {"legs", "timeouts", "ordinary-timeouts", "daily-timeouts"})

    def test_each_test_step_reads_its_own_legs_limit(self):
        # The test step's timeout-minutes is the ordinary-timeouts value of its own job and leg, and
        # the daily step's the daily-timeouts value, each a number below the job's own limit, so a
        # stalled run ends `failure` before the job is cut.
        document = load(CI_TEXT)
        limits = {f"{job}-{leg}": 40 + leg for job in TEST_JOBS for leg in (1, 2)}
        steps = {key: value - 20 for key, value in limits.items()}
        dailies = {key: value - 30 for key, value in limits.items()}
        needs = {"targets": {"result": "success", "outputs": {
            "legs": json.dumps({job: [1, 2] for job in TEST_JOBS}), "timeouts": json.dumps(limits),
            "ordinary-timeouts": json.dumps(steps), "daily-timeouts": json.dumps(dailies)}}}
        for job in TEST_JOBS:
            for leg in (1, 2):
                evaluator = Evaluator({"github": {"job": job}, "matrix": {"leg": leg}, "needs": needs})
                own = interpolate(document["jobs"][job]["timeout-minutes"], evaluator)
                named = {step.get("name"): step for step in document["jobs"][job]["steps"]}
                step = named["Run this leg's ordinary bazel test"]
                daily = named["Run the daily pair from nothing and compare it"]
                with self.subTest(job=job, leg=leg):
                    self.assertEqual((own, interpolate(step["timeout-minutes"], evaluator),
                                      interpolate(daily["timeout-minutes"], evaluator)),
                                     (limits[f"{job}-{leg}"], steps[f"{job}-{leg}"], dailies[f"{job}-{leg}"]))

    def image_faults(self, document):
        """What builds, ships or waits for the listener image outside the image leg's prepare step
        (ci-leg.sh, in the one test-x86_64 leg whose part holds the image's readers): a job of its
        own, a need on one, or a step that names its producer, its artifact or its image target."""
        faults = set()
        for name, job in document["jobs"].items():
            if name == "smoke-image":
                faults.add("a smoke-image job")
            if "smoke-image" in needs_of(job):
                faults.add(f"{name} needs smoke-image")
            for step in job.get("steps") or []:
                text = json.dumps(step)
                if "ci-smoke-image" in text or "//packages/envoy:smoke_image" in text:
                    faults.add(f"a step of {name} builds or ships the listener image")
        return faults

    def test_no_job_builds_ships_or_waits_for_the_listener_image(self):
        document = load(CI_TEXT)
        self.assertEqual(self.image_faults(document), set())
        for name in ("test-arm64", "test-x86_64", "test-browser"):
            self.assertEqual(needs_of(document["jobs"][name]), ["gate", "targets"], name)
        # The controls: the layout this replaced, its job, a need on it and its download, each named.
        document["jobs"]["smoke-image"] = {"needs": "targets", "runs-on": "ubuntu-24.04",
                                           "steps": [{"run": "bash .github/scripts/ci-smoke-image.sh produce"}]}
        document["jobs"]["test-browser"]["needs"] = ["targets", "smoke-image"]
        document["jobs"]["test-x86_64"]["steps"].insert(2, {"uses": "actions/download-artifact@v8",
                                                            "with": {"name": "ci-smoke-image"}})
        self.assertEqual(self.image_faults(document), {
            "a smoke-image job", "test-browser needs smoke-image",
            "a step of smoke-image builds or ships the listener image",
            "a step of test-x86_64 builds or ships the listener image"})
        # A step of a test job that runs the image target, outside ci-leg.sh's prepare, is named too.
        document = load(CI_TEXT)
        document["jobs"]["test-arm64"]["steps"].append(
            {"run": "bazel test --config=ci --nocache_test_results //packages/envoy:smoke_image"})
        self.assertEqual(self.image_faults(document), {"a step of test-arm64 builds or ships the listener image"})

    # The jobs each route starts with every test job at its most legs (targets.py's JOBS), held here
    # so that a change that starts more jobs on a route is seen.
    STARTED = {
        "pull request": 39, "draft pull request": 4, "merge group": 38, "merge group re-run": 38,
        "pull request opened": 39, "pull request ready for review": 39,
        f"pull request labeled {HELD}": 39, f"pull request unlabeled {HELD}": 39,
        "pull request labeled another label": 0, "pull request unlabeled another label": 0,
        "draft pull request labeled another label": 0,
        "train by sjawhar": 36, "train re-run by sjawhar-agent[bot]": 36, "schedule": 39,
        "train with daily-comparison": 37, "named test-arm64 with daily-comparison": 14,
        "bypass check's dispatch of main": 36, "release at a tag": 16, "release on a branch": 16,
        "named test-arm64 on a branch": 13, "named test-browser on a branch": 8,
        "named test-x86_64 on a branch": 16, "named job on main": 8,
        "named job on a force-march ref by another actor": 16,
        "merge bot staging push": 37, "merge bot staging push re-run": 36,
        "merge bot staging push of an upper-case id": 37, "merge bot staging push with no id": 37,
    }

    def test_each_route_starts_the_jobs_it_did(self):
        document = load(CI_TEXT)
        admitted = [case for case in CASES if not case.refusal]
        self.assertEqual({case.name for case in admitted}, set(self.STARTED))
        for case in admitted:
            with self.subTest(case=case.name):
                self.assertEqual(started_jobs(document, case, MOST), self.STARTED[case.name])
        # The controls: a job added beside pr-title, and a test job's maximum raised by one, each
        # start one more job on a pull request.
        case = next(case for case in CASES if case.name == "pull request")
        added = load(CI_TEXT)
        added["jobs"]["extra"] = {"runs-on": "ubuntu-24.04-arm", "steps": [{"run": "true"}]}
        self.assertEqual(started_jobs(added, case, MOST), self.STARTED["pull request"] + 1)
        self.assertEqual(started_jobs(document, case, {**MOST, "test-x86_64": MOST["test-x86_64"] + 1}),
                         self.STARTED["pull request"] + 1)
        # A tiny pull request: one leg a class, two of them empty.
        self.assertEqual(started_jobs(document, case, {job: 1 for job in TEST_JOBS}), 8)

    def test_browser_container_allows_sandbox_namespaces(self):
        options = load(CI_TEXT)["jobs"]["test-browser"]["container"]["options"]
        for option in ("--security-opt seccomp=unconfined", "--security-opt apparmor=linux-sandbox",
                       "--security-opt systempaths=unconfined"):
            self.assertIn(option, options)

    def test_the_browser_producer_reads_the_containers_own_image_and_options(self):
        # ci-leg.sh's service step runs `runtime-inputs browser <lane>` with BROWSER_IMAGE and
        # BROWSER_CONTAINER_OPTIONS, whose identities key the cacheable shards. Each is an alias of
        # the container's own value, so a change to a container option reaches the shards' keys,
        # and a change elsewhere in the workflow leaves both as they were.
        def browser_inputs(text):
            job = load(text)["jobs"]["test-browser"]
            return job["env"]["BROWSER_IMAGE"], job["env"]["BROWSER_CONTAINER_OPTIONS"], job["container"]
        image, options, container = browser_inputs(CI_TEXT)
        self.assertEqual((image, options), (container["image"], container["options"]))
        anchor = "options: &browser-options "
        self.assertEqual(CI_TEXT.count(anchor), 1)
        changed = CI_TEXT.replace(anchor, anchor + "--cap-add=SYS_PTRACE ", 1)
        _, changed_options, changed_container = browser_inputs(changed)
        self.assertEqual(changed_options, "--cap-add=SYS_PTRACE " + options)
        self.assertEqual(changed_options, changed_container["options"])
        unrelated = CI_TEXT.replace("timeout-minutes: 60\n", "timeout-minutes: 61\n", 1)
        self.assertNotEqual(unrelated, CI_TEXT)
        self.assertEqual(browser_inputs(unrelated)[:2], (image, options))

    def test_each_test_job_builds_its_matrix_from_the_selection(self):
        document = load(CI_TEXT)
        self.assertEqual(set(MOST), set(TEST_JOBS))
        for job in TEST_JOBS:
            self.assertEqual(document["jobs"][job]["strategy"]["matrix"],
                             {"leg": f"${{{{ fromJSON(needs.targets.outputs.legs)['{job}'] }}}}"}, job)

    def test_ci_ok_needs_every_job_but_the_report_and_no_job_writes_checks(self):
        # private-names is needed too: the verdict judges it wherever it ran, ci-ok posts only once the
        # scan ended, and the merge bot reads ci-ok alone, so its staging push's verdict requires the
        # public scan (rule 13).
        document = load(CI_TEXT)
        self.assertEqual(set(document["jobs"]) - EVERY_JOB, {"private-names", "daily-report", "quality"})
        self.assertEqual(set(document["jobs"]["ci-ok"]["needs"]), EVERY_JOB - {"ci-ok"} | {"private-names", "daily-report"})
        for name, job in document["jobs"].items():
            self.assertNotIn("checks", job.get("permissions") or {}, name)
        self.assertNotIn("checks", document.get("permissions") or {})

    @staticmethod
    def workflow_documents():
        return {path.name: load(path.read_text()) or {} for path in sorted((REPO / ".github/workflows").iterdir())
                if path.suffix in (".yaml", ".yml")}

    @staticmethod
    def verdict_name_carriers(documents):
        """Each (file, job) whose name's text can carry the verdict's name: a plain name, the job's id where it
        names none, that is `ci-ok` or starts `ci-ok (`, or a name expression that holds `ci-ok`. It reads every
        workflow file on purpose, those that run only when another calls them too, though GitHub prefixes their
        checks with the caller's job. A name built another way, by format() or from a matrix value, is not read."""
        found = set()
        for file, document in documents.items():
            for job_id, job in (document.get("jobs") or {}).items():
                name = str((job or {}).get("name", job_id))
                if ("${{" in name and "ci-ok" in name) or name == "ci-ok" or name.startswith("ci-ok ("):
                    found.add((file, job_id))
        return found

    def test_no_job_but_ci_yamls_verdict_can_carry_its_name(self):
        # main's ruleset and the merge bot read the check run named ci-ok: a second job that can carry
        # the name posts a verdict that judged nothing, and under always() posts one on a cancelled run
        # too.
        documents = self.workflow_documents()
        self.assertIn("pr-title.yaml", documents)
        self.assertEqual(self.verdict_name_carriers(documents), {("ci.yaml", "ci-ok")})

        # The controls: an added job named ci-ok (plainly, by its id, or with a suffix), an added job whose
        # name expression yields ci-ok, and an existing job's name expression changed to yield it.
        def added(file, job_id, job):
            changed = {name: dict(document) for name, document in documents.items()}
            changed[file]["jobs"] = {**changed[file]["jobs"], job_id: job}
            return changed
        controls = {
            "plain name": (added("pr-title.yaml", "verdict", {"name": "ci-ok", "runs-on": "x"}),
                           ("pr-title.yaml", "verdict")),
            "job id, no name": (added("pr-title.yaml", "ci-ok", {"runs-on": "x"}), ("pr-title.yaml", "ci-ok")),
            "plain name with a suffix": (added("ci.yaml", "verdict", {"name": "ci-ok (merge)", "runs-on": "x"}),
                                         ("ci.yaml", "verdict")),
            "added name expression": (added("ci.yaml", "verdict", {
                "name": "${{ github.event_name == 'push' && 'ci-ok' || 'verdict' }}", "runs-on": "x"}),
                ("ci.yaml", "verdict")),
            "changed name expression": ({**documents, "ci.yaml": mutate(("'private-names (not run)'", "'ci-ok'"))},
                                        ("ci.yaml", "private-names")),
        }
        for label, (changed, carrier) in controls.items():
            with self.subTest(control=label):
                self.assertEqual(self.verdict_name_carriers(changed), {("ci.yaml", "ci-ok"), carrier})

    @staticmethod
    def ci_ok_names_on_dispatch(document):
        """For each admitted dispatch on which ci-ok starts: its ref, and the name ci-ok posts there."""
        names = []
        for case in CASES:
            if case.event != "workflow_dispatch" or case.refusal is not None:
                continue
            if started(document, case, False)["ci-ok"] == "skipped":
                continue
            context = {**case.context(document), "needs": gate_needs("", "")}
            names.append((case.name, case.ref, interpolate(document["jobs"]["ci-ok"]["name"], Evaluator(context))))
        return names

    def test_only_a_dispatch_of_main_posts_a_plain_ci_ok(self):
        # main's ruleset reads the plain name ci-ok: a dispatch of main posts it as the bypass verdict on
        # main's tip, and every other dispatch, the train's among them, posts ci-ok (dispatch), so its
        # branch-tree result is never read as a pull request's.
        names = self.ci_ok_names_on_dispatch(load(CI_TEXT))
        self.assertLessEqual({"refs/heads/main", "refs/heads/force-march/train-1", "refs/heads/force-march/daily-1"},
                             {ref for _, ref, _ in names})
        for case, ref, name in names:
            with self.subTest(case=case):
                self.assertEqual(name, "ci-ok" if ref == "refs/heads/main" else "ci-ok (dispatch)", ref)
        # The control: a name with no dispatch arm posts a plain ci-ok on the train's dispatch.
        broken = mutate(("github.event_name == 'workflow_dispatch' && github.ref != 'refs/heads/main' && 'ci-ok (dispatch)' || ",
                         ""))
        self.assertIn(("refs/heads/force-march/train-1", "ci-ok"),
                      {(ref, name) for _, ref, name in self.ci_ok_names_on_dispatch(broken)})

    # The jobs of ci.yaml that ci-ok does not need, each with why. The old catalog harness's
    # every-job-has-a-class, whose lasting duty is this: a job either decides the verdict or says
    # here why it does not, so a job added to ci.yaml cannot fall outside the verdict unseen.
    VERDICT_EXEMPT = {
        "ci-ok": "the verdict itself",
        "quality": "the advisory quality report, whose check quality-report-post.yaml posts after the run and "
                   "no ruleset requires, so the verdict does not wait for it",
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
        for name in ("test-browser", "pr-title"):
            with self.subTest(dropped=name):
                dropped = load(CI_TEXT)
                dropped["jobs"]["ci-ok"]["needs"].remove(name)
                self.assertEqual(self.verdict_faults(dropped), [f"{name} is neither in ci-ok's needs nor exempt"])
        # The report put back on the verdict's clock is named.
        waited = load(CI_TEXT)
        waited["jobs"]["ci-ok"]["needs"].append("quality")
        self.assertEqual(self.verdict_faults(waited), ["quality is exempt and in ci-ok's needs"])

    def reading_exempt(self, text):
        """CI_OK_EXEMPT as the CI reading's critical path reads it (ci-test-results' pinned ci-reading-v23.py,
        parse_exempt): the first line of the file that sets it, a quoted one-line JSON list."""
        lines = re.findall(r"(?m)^\s*CI_OK_EXEMPT:\s*(.*)$", text)
        self.assertEqual(len(lines), 1, lines)
        return set(json.loads(lines[0].strip().strip("'\"")))

    def test_the_ci_reading_leaves_out_the_jobs_ci_ok_does_not_need(self):
        # The reading judges every job but those CI_OK_EXEMPT names, so a job ci-ok does not need that the list
        # leaves out would read as the run's critical path whenever it ended last.
        self.assertEqual(self.reading_exempt(CI_TEXT), set(self.VERDICT_EXEMPT) - {"ci-ok"})
        self.assertEqual(json.loads(load(CI_TEXT)["jobs"]["ci-ok"]["env"]["CI_OK_EXEMPT"]),
                         sorted(set(self.VERDICT_EXEMPT) - {"ci-ok"}))
        # The control: a list that leaves quality out is named.
        dropped = CI_TEXT.replace("CI_OK_EXEMPT: '[\"quality\"]'", "CI_OK_EXEMPT: '[]'", 1)
        self.assertNotEqual(dropped, CI_TEXT)
        self.assertNotEqual(self.reading_exempt(dropped), set(self.VERDICT_EXEMPT) - {"ci-ok"})

    # ci-ok needs private-names, and private-names runs on a merge group's first attempt and on the
    # merge bot's staging push, so on both ci-ok starts only once the scan has ended: no verdict
    # posts while the scan still runs.
    PRIVATE_NAMES_WAIT = {"ci-ok needs private-names": True, "private-names runs": True, "ci-ok runs": True}

    def private_names_wait(self, document, name):
        case = next(case for case in CASES if case.name == name)
        results = started(document, case, False)
        return {"ci-ok needs private-names": "private-names" in needs_of(document["jobs"]["ci-ok"]),
                "private-names runs": results["private-names"] == "success",
                "ci-ok runs": results["ci-ok"] == "success"}

    def assert_ci_ok_waits_for_private_names(self, name):
        self.assertEqual(self.private_names_wait(load(CI_TEXT), name), self.PRIVATE_NAMES_WAIT)
        # The control: ci-ok without the need is named.
        dropped = load(CI_TEXT)
        dropped["jobs"]["ci-ok"]["needs"].remove("private-names")
        self.assertEqual(self.private_names_wait(dropped, name),
                         {**self.PRIVATE_NAMES_WAIT, "ci-ok needs private-names": False})

    def test_ci_ok_waits_for_private_names_on_a_merge_group(self):
        self.assert_ci_ok_waits_for_private_names("merge group")

    def test_ci_ok_waits_for_private_names_on_the_merge_bots_staging_push(self):
        self.assert_ci_ok_waits_for_private_names("merge bot staging push")


SOURCE_CHECKOUT = "Check out this run's commit from the targets job's checkout"


def leg_own(step):
    """A step a leg whose part is empty still runs: its checkout (the targets job's, downloaded
    and unpacked), its one fetch of history, which validate reads the change base in, its
    selection's download, its evidence's upload, ci-leg.sh's subcommands, which decide an empty
    part themselves, and group-held.sh's checks that the queue still holds the run's group."""
    action = str(step.get("uses", "")).split("@")[0]
    run = str(step.get("run", ""))
    return ("ci-leg.sh" in run or "group-held.sh" in run or run == ".github/scripts/fetch-main-history.sh"
            or step.get("name") == SOURCE_CHECKOUT
            or action in ("actions/download-artifact", "actions/upload-artifact"))


def graph_step(step):
    """The graph checks and the step that sets up their Bazel and host go on an empty test-arm64 leg 1."""
    return "graph-checks.sh" in str(step.get("run", "")) or str(step.get("name", "")).endswith("for the graph checks")


class EmptyLegs(unittest.TestCase):
    """A class that selected nothing takes one leg with an empty part (targets.py); ci-leg.sh
    restores writes empty=true for it, and every restore, install and setup step skips on that
    step output of the leg's own job. restores' docker says the leg starts the test Docker, and
    the step that checks that Docker's contract runs only where the leg sets up and docker is
    true: a test-arm64 or test-x86_64 leg, never a test-browser one, whose container has no
    dockerd (targets.py refuses a browser test tagged requires-docker). An empty part whose entry
    says docker gets empty=false, so a leg with docker=true sets up whether or not its part holds
    a label."""

    CANARY = "Check the test Docker's contract"
    CANARIES = {"test-arm64": 1, "test-x86_64": 1, "test-browser": 0}

    def ran(self, document, job, leg, empty, docker="false", **tools):
        """The steps of a leg of job that run on a pull request, where restores wrote empty, docker
        and, for each variable tool named (uv, docker_plugin), its output."""
        case = next(case for case in CASES if case.name == "pull request")
        steps = document["jobs"][job]["steps"]
        outputs = {step["id"]: {"outcome": "success", "outputs": {}} for step in steps if "id" in step}
        outputs["restores"]["outputs"] = {"empty": empty, "go-envoy-infra": "false", "dispatch-build-cache": "false",
                                          "docker": docker,
                                          **{tool.replace("_", "-"): value for tool, value in tools.items()}}
        evaluator = Evaluator({**case.context(document), "matrix": {"leg": leg}, "steps": outputs})
        return [step for index, step in enumerate(steps) if runs(step, evaluator, f"{job} step {index}")]

    def test_an_empty_leg_runs_only_its_own_steps(self):
        document = load(CI_TEXT)
        for job in TEST_JOBS:
            for leg in (1, 2):
                for docker in ("false", "true"):
                    with self.subTest(job=job, leg=leg, docker=docker):
                        steps = document["jobs"][job]["steps"]
                        ran = self.ran(document, job, leg, "true", docker)
                        graph = job == "test-arm64" and leg == 1
                        self.assertEqual([step.get("name") or step.get("uses") for step in ran
                                          if not leg_own(step) and not (graph and graph_step(step))], [])
                        owed = [step for step in steps
                                if leg_own(step) and "github.event_name == 'schedule'" not in str(step.get("if", ""))
                                and "inputs.daily-comparison" not in str(step.get("if", ""))]
                        self.assertEqual([step.get("name") or step.get("uses") for step in owed if step not in ran], [])
                        self.assertEqual(sum(1 for step in ran if graph_step(step)), 2 if graph else 0)

    def test_a_leg_with_tests_runs_its_setup(self):
        document = load(CI_TEXT)
        for job in TEST_JOBS:
            for docker in ("false", "true"):
                with self.subTest(job=job, docker=docker):
                    steps = document["jobs"][job]["steps"]
                    ran = self.ran(document, job, 1, "false", docker)
                    setup = [step for step in steps if "steps.restores.outputs.empty != 'true'" in str(step.get("if", ""))]
                    self.assertTrue(setup)
                    # The canary is set-up work too, which runs exactly where docker is true.
                    canaries = [step for step in setup if step.get("name") == self.CANARY]
                    self.assertEqual(len(canaries), self.CANARIES[job])
                    self.assertEqual([step["name"] for step in canaries if (step in ran) != (docker == "true")], [])
                    self.assertEqual([step.get("name") or step.get("uses") for step in setup
                                      if step not in ran and step not in canaries], [])
                    self.assertIn("Set up Bazel", [step.get("name") for step in ran])
                    # The graph checks' own setup runs only on an empty leg 1: a leg with tests set up already.
                    self.assertEqual([step["name"] for step in ran if str(step.get("name", "")).endswith("for the graph checks")], [])

    def graph_runs(self, document, job, variables):
        steps = document["jobs"][job]["steps"]
        reader = next(step for step in steps
                      if step.get("name") == "Read whether this leg runs a test that reads the build graph")
        writer = next(step for step in steps
                      if step.get("name") == "Write the build graph for this leg's tests that read it")
        case = next(case for case in CASES if case.name == "pull request")
        with tempfile.TemporaryDirectory() as work:
            root = Path(work)
            selection = root / "ci-targets"
            selection.mkdir()
            (selection / "selection.json").write_text(json.dumps({
                "legs": {job: {"2": {"labels": ["//fixture:graph_test"], "env_inherit": variables}}}}))
            output = root / "output"
            output.touch()
            text = interpolate(str(reader["run"]), Evaluator({"matrix": {"leg": 2}}))
            result = subprocess.run(["bash", "-e", "-c", text], cwd=work, capture_output=True, text=True,
                                    env={**os.environ, "GITHUB_JOB": job, "RUNNER_TEMP": work,
                                         "GITHUB_OUTPUT": str(output)})
            self.assertEqual(result.returncode, 0, result.stderr)
            outputs = dict(line.split("=", 1) for line in output.read_text().splitlines())
        context = {**case.context(document), "matrix": {"leg": 2},
                   "steps": {"restores": {"outcome": "success", "outputs": {"empty": "false"}},
                             reader["id"]: {"outcome": "success", "outputs": outputs}}}
        self.assertTrue(runs(reader, Evaluator(context), f"{job} graph read"))
        self.assertLess(steps.index(reader), steps.index(writer))
        return runs(writer, Evaluator(context), f"{job} graph write")

    def test_a_leg_writes_a_graph_only_when_its_selection_names_the_graph_variable(self):
        document = load(CI_TEXT)
        for job in TEST_JOBS:
            for variables, wanted in ((["CI_SIZE_GRAPH", "GITHUB_EVENT_NAME"], True),
                                      (["CI_SIZE_GRAPH_X"], False), ([], False)):
                with self.subTest(job=job, variables=variables):
                    self.assertEqual(self.graph_runs(document, job, variables), wanted)

    def test_graph_writing_gated_on_empty_alone_is_caught(self):
        document = load(CI_TEXT)
        for job in TEST_JOBS:
            writer = next(step for step in document["jobs"][job]["steps"]
                          if step.get("name") == "Write the build graph for this leg's tests that read it")
            writer["if"] = "steps.restores.outputs.empty != 'true'"
            with self.subTest(job=job):
                self.assertTrue(self.graph_runs(document, job, []))

    def test_a_setup_step_without_the_empty_condition_is_caught(self):
        document = load(CI_TEXT)
        install = next(step for step in document["jobs"]["test-x86_64"]["steps"]
                       if str(step.get("uses", "")) == "./.github/actions/install-pulumi")
        install.pop("if")
        ran = self.ran(document, "test-x86_64", 2, "true")
        self.assertEqual([step.get("uses") for step in ran if not leg_own(step)], ["./.github/actions/install-pulumi"])

    CHECKOUT_READERS = ("Keep the ordinary run's evidence", "Set up Bazel for the graph checks",
                        "Check the graph, its inputs, the image triggers and the Go test name lists")

    def checkout_readers_run(self, document, job, checkout, selection=None, outcomes=None, empty="false"):
        """Which of CHECKOUT_READERS run on leg 1 of the job in a merge group after a step failed,
        with the leg's checkout step ended as given: failure, or skipped after a failed download, or
        success with the tests failed later; or, with selection="failure", the checkout succeeded
        and the selection's download failed, so every step after it skipped. outcomes overrides the
        outcome of the steps it names; empty is restores' output where the checkout succeeded."""
        case = next(case for case in CASES if case.name == "merge group")
        steps = document["jobs"][job]["steps"]
        later = "success" if checkout == "success" and selection is None else "skipped"
        outputs = {step["id"]: {"outcome": later, "outputs": {}} for step in steps if "id" in step}
        outputs["checkout"] = {"outcome": checkout, "outputs": {}}
        if selection is not None:
            outputs["selection"] = {"outcome": selection, "outputs": {}}
        elif checkout == "success":
            outputs["restores"] = {"outcome": "success", "outputs": {"empty": empty}}
            outputs["ordinary"] = {"outcome": "failure", "outputs": {}}
            outputs["graph-bazel"] = {"outcome": "skipped", "outputs": {}}
        for name, outcome in (outcomes or {}).items():
            outputs[name] = {"outcome": outcome, "outputs": {}}
        evaluator = Evaluator({**case.context(document), "matrix": {"leg": 1}, "steps": outputs}, failure=True)
        return sorted(step["name"] for step in steps if step.get("name") in self.CHECKOUT_READERS
                      and runs(step, evaluator, f"{job} {step['name']}"))

    def test_after_a_failed_checkout_no_step_runs_a_script_it_would_have_written(self):
        # Such a step fails too, and is no setup step, so the merge bot would read a leg whose
        # download or checkout failed as the change's failure rather than restart it.
        document = load(CI_TEXT)
        graph = "Check the graph, its inputs, the image triggers and the Go test name lists"
        for job in TEST_JOBS:
            for checkout in ("failure", "skipped"):
                with self.subTest(job=job, checkout=checkout):
                    self.assertEqual(self.checkout_readers_run(document, job, checkout), [])
            with self.subTest(job=job, checkout="success"):
                want = ["Keep the ordinary run's evidence"] + ([graph] if job == "test-arm64" else [])
                self.assertEqual(self.checkout_readers_run(document, job, "success"), sorted(want))
        # The control: with the checkout's and the selection's outcomes out of their conditions,
        # they run after the checkout failed, the graph setup succeeding as it would.
        broken = load(CI_TEXT)
        for job in TEST_JOBS:
            for step in broken["jobs"][job]["steps"]:
                if step.get("name") in self.CHECKOUT_READERS:
                    step["if"] = (str(step["if"]).replace("steps.checkout.outcome == 'success' && ", "")
                                  .replace("steps.selection.outcome == 'success' && ", "")
                                  .replace(" && steps.checkout.outcome == 'success'", ""))
        ran = {"graph-bazel": "success"}
        self.assertEqual(self.checkout_readers_run(broken, "test-x86_64", "failure", outcomes=ran),
                         ["Keep the ordinary run's evidence"])
        self.assertEqual(self.checkout_readers_run(broken, "test-arm64", "failure", outcomes=ran),
                         sorted(self.CHECKOUT_READERS))

    def test_after_a_failed_selection_download_leg_1_runs_no_graph_check_nor_its_setup(self):
        # The graph check reads the selection's ci-executed.json and is no setup step, so after a
        # failed download it would fail and the merge bot would read the leg as the change's failure;
        # and its setup step would set up for a check that does not run.
        graph = "Check the graph, its inputs, the image triggers and the Go test name lists"
        self.assertEqual(self.checkout_readers_run(load(CI_TEXT), "test-arm64", "success", selection="failure"),
                         ["Keep the ordinary run's evidence"])
        # The control: with the selection's outcome out of their conditions, the setup step runs and
        # succeeds, and so the graph check runs.
        broken = load(CI_TEXT)
        for step in broken["jobs"]["test-arm64"]["steps"]:
            if step.get("name") in self.CHECKOUT_READERS:
                step["if"] = str(step["if"]).replace("steps.selection.outcome == 'success' && ", "")
        ran = self.checkout_readers_run(broken, "test-arm64", "success", selection="failure",
                                        outcomes={"graph-bazel": "success"})
        self.assertIn(graph, ran)
        self.assertIn("Set up Bazel for the graph checks", ran)

    def test_after_a_failed_setup_step_leg_1_runs_no_graph_check(self):
        # Without Bazel set up the graph check fails, and it is no setup step, so the merge bot
        # would read the leg's setup failure as the change's.
        graph = "Check the graph, its inputs, the image triggers and the Go test name lists"
        cases = (
            ("a leg with tests whose Go version step failed", "false",
             {"setup-go": "failure", "setup-bazel": "skipped", "ordinary": "skipped"}),
            ("a leg with tests whose Bazel or host Go setup failed", "false",
             {"setup-bazel": "failure", "ordinary": "skipped"}),
            ("an empty leg whose fallback Bazel or host Go setup failed", "true",
             {"setup-go": "skipped", "setup-bazel": "skipped", "graph-bazel": "failure",
              "ordinary": "skipped"}),
        )
        bazel = " && (steps.setup-bazel.outcome == 'success' || steps.graph-bazel.outcome == 'success')"
        broken = load(CI_TEXT)
        step = next(step for step in broken["jobs"]["test-arm64"]["steps"] if step.get("name") == graph)
        self.assertIn(bazel, str(step["if"]))
        step["if"] = str(step["if"]).replace(bazel, "")
        for label, empty, outcomes in cases:
            with self.subTest(case=label):
                self.assertNotIn(graph, self.checkout_readers_run(
                    load(CI_TEXT), "test-arm64", "success", outcomes=outcomes, empty=empty))
                # The control: without the Bazel clause, the graph check runs there.
                self.assertIn(graph, self.checkout_readers_run(
                    broken, "test-arm64", "success", outcomes=outcomes, empty=empty))
        # An empty leg attempts the fallback, even where that composite setup then fails.
        self.assertIn("Set up Bazel for the graph checks", self.checkout_readers_run(
            load(CI_TEXT), "test-arm64", "success", outcomes=cases[2][2], empty="true"))

    def test_the_graph_checks_set_up_host_go_with_bazel(self):
        document = load(CI_TEXT)
        targets = document["jobs"]["targets"]["steps"]
        leg = document["jobs"]["test-arm64"]["steps"]
        setups = (
            next(step for step in targets if step.get("name") == "Set up Bazel and bazel-diff"),
            next(step for step in leg if step.get("id") == "setup-bazel"),
            next(step for step in leg if step.get("id") == "graph-bazel"),
        )
        for setup in setups:
            with self.subTest(step=setup["name"]):
                self.assertEqual(setup["with"].get("host-go"), "true")

    def test_a_variable_tool_installs_only_where_restores_says_a_test_declares_it(self):
        # ci-leg.sh restores writes <tool>=true where a test of the part declares the tool's
        # variable in env_inherit; each install of such a tool runs on that output alone.
        document = load(CI_TEXT)
        installs = {
            "test-x86_64": {"uv": ["./.github/actions/install-uv"],
                            "docker_plugin": ["./.github/actions/install-docker-plugin",
                                              "Hand the live tests the docker provider plugin"]},
        }
        tools = ("uv", "docker_plugin")
        for job, gated in installs.items():
            for tool, names in gated.items():
                with self.subTest(job=job, tool=tool):
                    wanted = self.ran(document, job, 1, "false", **{name: "true" if name == tool else "false" for name in tools})
                    unwanted = self.ran(document, job, 1, "false", **{name: "false" for name in tools})
                    def named(steps):
                        return [step.get("name") or step.get("uses") for step in steps]
                    self.assertEqual([name for name in names if name not in named(wanted)], [])
                    self.assertEqual([name for name in names if name in named(unwanted)], [])
        # No test leg installs Oh My Pi (ci-leg.sh omp lays it out from Bazel's repository, in a
        # step of its own), Claude Code or Codex (declared tools of the tests that run them,
        # bazel/tools/defs.bzl).
        for job in TEST_JOBS:
            for action in ("install-omp", "install-claude-code", "install-codex"):
                with self.subTest(job=job, action=action):
                    self.assertNotIn(f"./.github/actions/{action}",
                                     [str(step.get("uses", "")) for step in document["jobs"][job]["steps"]])

    def test_a_variable_tool_install_gated_on_empty_alone_is_caught(self):
        document = load(CI_TEXT)
        install = next(step for step in document["jobs"]["test-x86_64"]["steps"]
                       if str(step.get("uses", "")) == "./.github/actions/install-uv")
        install["if"] = "steps.restores.outputs.empty != 'true'"
        ran = self.ran(document, "test-x86_64", 1, "false", uv="false")
        self.assertIn("./.github/actions/install-uv", [step.get("uses") for step in ran])

    def verdict_runs(self, document, job, ordinary):
        case = next(case for case in CASES if case.name == "pull request")
        steps = document["jobs"][job]["steps"]
        outputs = {step["id"]: {"outcome": "success", "outputs": {}} for step in steps if "id" in step}
        outputs["ordinary"]["outcome"] = ordinary
        evaluator = Evaluator({**case.context(document), "matrix": {"leg": 1}, "steps": outputs})
        verdict = next(step for step in steps if step.get("name") == "Judge this leg")
        return runs(verdict, evaluator, f"{job} verdict")

    def test_the_verdict_runs_after_the_tests_ran_and_not_after_a_failure_before_them(self):
        # The merge bot restarts a leg whose only failed steps are setup; a verdict that failed on
        # the evidence the skipped tests never wrote made every such failure count against the change.
        document = load(CI_TEXT)
        for job in TEST_JOBS:
            for ordinary, want in (("success", True), ("failure", True), ("cancelled", True), ("skipped", False)):
                with self.subTest(job=job, ordinary=ordinary):
                    self.assertEqual(self.verdict_runs(document, job, ordinary), want)
        broken = load(CI_TEXT)
        for job in TEST_JOBS:
            next(step for step in broken["jobs"][job]["steps"] if step.get("name") == "Judge this leg")["if"] = "always()"
            self.assertTrue(self.verdict_runs(broken, job, "skipped"), job)

    def failed_targets_runs(self, document, job, case_name, verdict):
        """Whether "Keep the failed targets" runs on that route after an earlier step failed, with
        the verdict's outcome as given."""
        case = next(case for case in CASES if case.name == case_name)
        steps = document["jobs"][job]["steps"]
        outputs = {step["id"]: {"outcome": "success", "outputs": {}} for step in steps if "id" in step}
        outputs["ordinary"]["outcome"] = "skipped" if verdict == "skipped" else "failure"
        outputs["verdict"]["outcome"] = verdict
        evaluator = Evaluator({**case.context(document), "matrix": {"leg": 1}, "steps": outputs}, failure=True)
        kept = next(step for step in steps if step.get("name") == "Keep the failed targets")
        return runs(kept, evaluator, f"{job} failed targets")

    def test_the_failed_targets_are_kept_after_a_failed_verdict_and_not_after_a_failure_before_the_tests(self):
        # Its exit after a step before the tests failed (no verdict, so no failed-targets file)
        # made the merge bot read the setup failure as the change's (reads.go clears SetupOnly).
        document = load(CI_TEXT)
        for job in TEST_JOBS:
            for case_name in ("merge group", "merge bot staging push"):
                for verdict, want in (("failure", True), ("skipped", False)):
                    with self.subTest(job=job, case=case_name, verdict=verdict):
                        self.assertEqual(self.failed_targets_runs(document, job, case_name, verdict), want)
        broken = load(CI_TEXT)
        for job in TEST_JOBS:
            kept = next(step for step in broken["jobs"][job]["steps"] if step.get("name") == "Keep the failed targets")
            kept["if"] = "failure() && (github.event_name == 'merge_group' || github.event_name == 'push')"
            for case_name in ("merge group", "merge bot staging push"):
                self.assertTrue(self.failed_targets_runs(broken, job, case_name, "skipped"), (job, case_name))


class FreshPacking(unittest.TestCase):
    def test_selector_receives_the_same_fresh_input_as_the_test_step(self):
        document = load(CI_TEXT)
        selector = next(step for step in document["jobs"]["targets"]["steps"] if step.get("id") == "select")
        ordinary = next(step for step in document["jobs"]["test-arm64"]["steps"]
                        if "ci-leg.sh ordinary" in str(step.get("run", "")))
        self.assertEqual(selector.get("env", {}).get("CI_LEG_FRESH"),
                         ordinary["env"]["CI_LEG_FRESH"])
        self.assertEqual(selector["env"]["CI_LEG_FRESH"], "${{ inputs.fresh }}")
        del selector["env"]["CI_LEG_FRESH"]
        self.assertNotEqual(selector["env"].get("CI_LEG_FRESH"), ordinary["env"]["CI_LEG_FRESH"])


class DailyPair(unittest.TestCase):
    def spellings(self, document, case, checkout="success", failure=False):
        steps = {"checkout": {"outcome": checkout, "outputs": {}}}
        evaluator = Evaluator({**case.context(document), "steps": steps}, failure=failure)
        daily = next(step for step in document["jobs"]["test-arm64"]["steps"]
                     if "ci-leg.sh daily" in str(step.get("run", "")))
        return {"CI_DAILY_PAIR": evaluated_env(document, evaluator)["CI_DAILY_PAIR"] == "true",
                "the daily step": runs(daily, evaluator, "the daily step"),
                "daily-report": runs(document["jobs"]["daily-report"], evaluator, "daily-report")}

    def test_the_three_agree_on_every_case(self):
        document = load(CI_TEXT)
        for case in CASES:
            with self.subTest(case=case.name):
                want = case.event == "schedule" or bool(case.inputs.get("daily-comparison"))
                self.assertEqual(self.spellings(document, case), dict.fromkeys(
                    ("CI_DAILY_PAIR", "the daily step", "daily-report"), want))
        broken = mutate(("        if: ${{ !cancelled() && steps.checkout.outcome == 'success' && (github.event_name == 'schedule' "
                         "&& github.ref == 'refs/heads/main' || inputs.daily-comparison == true) }}",
                         "        if: ${{ !cancelled() && steps.checkout.outcome == 'success' && github.event_name == 'schedule' "
                         "&& github.ref == 'refs/heads/main' }}"))
        case = next(case for case in CASES if case.name == "train with daily-comparison")
        self.assertEqual(self.spellings(broken, case),
                         {"CI_DAILY_PAIR": True, "the daily step": False, "daily-report": True})

    def test_after_a_failed_checkout_the_daily_step_does_not_run(self):
        # It runs ci-leg.sh, which a failed checkout never wrote.
        for name in ("train with daily-comparison", "schedule"):
            case = next(case for case in CASES if case.name == name)
            for checkout in ("failure", "skipped"):
                with self.subTest(case=name, checkout=checkout):
                    self.assertFalse(self.spellings(load(CI_TEXT), case, checkout, failure=True)["the daily step"])
        # The control: with the checkout's outcome out of its condition, it runs after the failure.
        broken = mutate(("        if: ${{ !cancelled() && steps.checkout.outcome == 'success' && (github.event_name",
                         "        if: ${{ !cancelled() && (github.event_name"))
        case = next(case for case in CASES if case.name == "train with daily-comparison")
        self.assertTrue(self.spellings(broken, case, "failure", failure=True)["the daily step"])


class PullRequestValues(unittest.TestCase):
    """Every variable a test step of the three test jobs gives one value on a pull request and
    another in a merge group is in targets.py's PULL_REQUEST_VALUES: a change to what a run
    executes selects that variable's readers on the pull request, since the merge group runs them
    with its own value (ci-targets/targets.py's select). A dispatch's own inputs (fresh), which
    neither event has, are no such value."""

    def values(self, document, case):
        evaluator = Evaluator(case.context(document))
        values = {}
        for job in TEST_JOBS:
            for step in document["jobs"][job]["steps"]:
                for name, text in (step.get("env") or {}).items():
                    try:
                        values[(job, step.get("name"), str(name))] = interpolate(text, evaluator)
                    except Refused:
                        # A value that reads what only the running job holds (its workflow sha) is
                        # the same mechanism on every event, unless it reads the event too.
                        self.assertNotIn("event_name", str(text), (job, step.get("name"), name))
        return values

    def apart(self, document):
        pull = next(case for case in CASES if case.name == "pull request")
        pulled = self.values(document, pull)
        names = set()
        for case in CASES:
            if case.event == "merge_group" and not case.refusal:
                grouped = self.values(document, case)
                names |= {key[2] for key in pulled.keys() | grouped.keys() if pulled.get(key) != grouped.get(key)}
        return names

    def test_every_value_a_pull_request_spells_apart_is_listed(self):
        listed = set(targets_module().PULL_REQUEST_VALUES)
        apart = self.apart(load(CI_TEXT))
        self.assertEqual(apart, {"LEGION_KEPT_PROPERTY_RUNS", "LEGION_RUN_FUZZ_ITERS"})
        self.assertLessEqual(apart, listed)
        # The control: a test step that comes to give a pull request a value of its own is seen. The
        # targets job's selector names CI_LEG_FRESH too, so the plant goes into the test steps' env.
        broken = mutate(("        env: &test-env\n          CI_LEG_FRESH: ${{ inputs.fresh }}\n",
                         "        env: &test-env\n          CI_LEG_FRESH: ${{ inputs.fresh }}\n"
                         "          LEGION_PR_ONLY: ${{ github.event_name == 'pull_request' && '1' || '' }}\n"))
        self.assertEqual(self.apart(broken) - listed, {"LEGION_PR_ONLY"})

class MergeBotPush(unittest.TestCase):
    def concurrency(self, document, case):
        evaluator = Evaluator(case.context(document))
        return (interpolate(document["concurrency"]["group"], evaluator),
                truthy(interpolate(document["concurrency"]["cancel-in-progress"], evaluator)))

    def test_the_merge_bots_staging_push_is_never_cancelled(self):
        # A run of its own group, never cancelled: the bot binds the lowest push run of its branch,
        # and nothing else may cancel it.
        document = load(CI_TEXT)
        for case in CASES:
            if case.refusal:
                continue
            with self.subTest(case=case.name):
                group, cancel = self.concurrency(document, case)
                if case.bot:
                    self.assertEqual((group, cancel), (f"ci-merge-bot-{RUN_ID}", False))
                else:
                    self.assertNotIn("merge-bot", group)
        # The control: without its group, two pushes at one commit would share the commit's group.
        case = next(case for case in CASES if case.name == "merge bot staging push")
        self.assertEqual(self.concurrency(mutate(
            ("github.event_name == 'push' && format('merge-bot-{0}', github.run_id) || ", "")), case), (f"ci-{'c' * 40}", False))

    def test_ci_yaml_runs_on_a_push_of_the_bots_branches_alone(self):
        triggers = load(CI_TEXT).get("on", load(CI_TEXT).get(True)) or {}
        self.assertEqual(triggers.get("push"), {"branches": ["automation/merge-bot/**"]})
        self.assertNotIn("merge-bot", load(CI_TEXT)["run-name"])
        self.assertNotIn("merge-bot-staging", (triggers.get("workflow_dispatch") or {}).get("inputs") or {})


class Verdict(unittest.TestCase):
    def script(self, document=None):
        step = next(step for step in (document or load(CI_TEXT))["jobs"]["ci-ok"]["steps"]
                    if step.get("name") == "Judge every job of this run")
        self.assertEqual(step["run"], ".github/scripts/ci-ok-judge.sh")
        self.assertEqual(step["env"]["NEEDS"], "${{ toJSON(needs) }}")
        self.assertEqual(step["env"]["UNTOUCHED"], "${{ steps.untouched.outputs.verdict }}")
        self.assertEqual(step["env"]["DECISION"], "${{ needs.gate.outputs.decision }}")
        self.assertEqual(step["env"]["CHECK"], "${{ needs.gate.outputs.check }}")
        self.assertEqual(step["env"]["WHY"], "${{ needs.gate.outputs.why }}")
        return (REPO / step["run"]).read_text()

    def verdict(self, results, text=None, event="pull_request", untouched="", decision="", why="", check="", ref=""):
        needs = {name: {"result": result, "outputs": {}} for name, result in results.items()}
        return self.judged(json.dumps(needs), text, event=event, untouched=untouched, decision=decision, why=why,
                           check=check, ref=ref)

    def judged(self, needs, text=None, event="pull_request", untouched="", decision="", why="", check="", ref=""):
        """The judge run with NEEDS exactly as given; None leaves it unset."""
        with tempfile.TemporaryDirectory(prefix="ci-route-verdict-") as directory:
            script = Path(directory) / "ci-ok-judge.sh"
            script.write_text(self.script() if text is None else text)
            env = {**os.environ, "GITHUB_EVENT_NAME": event, "GITHUB_REF": ref, "UNTOUCHED": untouched,
                   "DECISION": decision, "CHECK": check, "WHY": why,
                   "GITHUB_STEP_SUMMARY": str(Path(directory) / "summary")}
            env.pop("NEEDS", None)
            if needs is not None:
                env["NEEDS"] = needs
            return subprocess.run(["bash", str(script)], env=env, capture_output=True, text=True)

    def broken(self, old, new):
        text = self.script()
        self.assertIn(old, text)
        return text.replace(old, new)

    @staticmethod
    def verdict_starts(document, case, **status):
        """Whether ci-ok's own `if:` starts it on a run in that status: failure=True, a job it needs
        failed; cancelled=True, the run was cancelled."""
        return runs(document["jobs"]["ci-ok"], Evaluator(case.context(document), **status), f"ci-ok {case.name}")

    @staticmethod
    def judge_starts(document, case, **status):
        """Whether ci-ok's step "Judge every job of this run" runs after earlier steps in that status."""
        step = next(step for step in document["jobs"]["ci-ok"]["steps"]
                    if step.get("name") == "Judge every job of this run")
        return runs(step, Evaluator(case.context(document), **status), f"ci-ok judge {case.name}")

    JOB_IF = "${{ (github.event_name == 'merge_group' && always() || !cancelled()) && !(github.event.label.name"
    JUDGE_IF = "- name: Judge every job of this run\n        if: ${{ github.event_name == 'merge_group' && always() || !cancelled() }}\n"

    def test_a_cancelled_run_starts_no_verdict_and_a_failed_one_does(self):
        # A cancelled run starts no ci-ok on a runner, which held the next run of its group until it
        # ended; a run whose job failed or was skipped still starts it, so a failed router or test
        # fails the verdict. A merge group is the exception: main's queue builds one entry at a time
        # and waits up to 180 minutes for ci-ok, so a merge group cancelled by hand still starts
        # ci-ok and its judge step, which fail it within minutes.
        document = load(CI_TEXT)
        admitted = [case for case in CASES if started(document, case, case.refusal is not None)["ci-ok"] != "skipped"]
        self.assertTrue(any(case.event == "pull_request" for case in admitted))
        self.assertTrue(any(case.event == "merge_group" for case in admitted))
        for case in admitted:
            with self.subTest(case=case.name):
                self.assertTrue(self.verdict_starts(document, case, failure=True))
                self.assertTrue(self.judge_starts(document, case, failure=True))
                merge_group = case.event == "merge_group"
                self.assertEqual(self.verdict_starts(document, case, cancelled=True), merge_group)
                self.assertEqual(self.judge_starts(document, case, cancelled=True), merge_group)
        merge_groups = [case for case in admitted if case.event == "merge_group"]
        others = [case for case in admitted if case.event != "merge_group"]
        # Every other admitted route is held to no start on a cancelled run above, the merge bot's
        # staging push among them: the bot pushes a cancelled staging again.
        self.assertLessEqual({"merge bot staging push", "pull request", "train by sjawhar", "schedule"},
                             {case.name for case in others})
        # The controls. The job under always(), as #9174 left it, starts on every cancelled run.
        broken = mutate((self.JOB_IF, "${{ always() && !(github.event.label.name"))
        self.assertTrue(all(self.verdict_starts(broken, case, cancelled=True) for case in others))
        # The job without its merge_group term starts on no cancelled merge group.
        broken = mutate((self.JOB_IF, "${{ !cancelled() && !(github.event.label.name"))
        self.assertFalse(any(self.verdict_starts(broken, case, cancelled=True) for case in merge_groups))
        # The judge step: without its merge_group term it skips on a cancelled merge group; under
        # success() it skips after a failed job; under always() it runs on every cancelled run.
        for replacement, status, cases, expect in (
                ("${{ !cancelled() }}", {"cancelled": True}, merge_groups, False),
                ("success()", {"failure": True}, admitted, False),
                ("always()", {"cancelled": True}, others, True)):
            with self.subTest(judge=replacement):
                broken = mutate((self.JUDGE_IF, self.JUDGE_IF.replace(
                    "${{ github.event_name == 'merge_group' && always() || !cancelled() }}", replacement)))
                self.assertTrue(all(self.judge_starts(broken, case, **status) == expect for case in cases))

    LEG_STEPS = ("Keep the ordinary run's evidence", "Keep this leg's evidence", "Judge this leg",
                 "Warn that this leg's evidence was not kept")
    # The warning step is the host legs' alone; test-browser's upload fails its leg, so it needs none.
    WARNING = "Warn that this leg's evidence was not kept"
    WARNING_JOBS = ("test-arm64", "test-x86_64")

    @staticmethod
    def leg_steps_run(document, upload="failure", **status):
        """Whether each test job's evidence, upload, verdict and warning steps run in a pull
        request's leg after earlier steps in that status, by (job, step); the warning reads the
        upload step's outcome, `upload`. The leg's checkout succeeded and its ordinary run ran (and
        failed), so the steps that read those outcomes are judged on the run's status alone."""
        case = next(case for case in CASES if case.name == "pull request")
        context = case.context(document)
        steps = {**context.get("steps", {}), "upload": {"outcome": upload},
                 "checkout": {"outcome": "success"}, "ordinary": {"outcome": "failure"}}
        evaluator = Evaluator({**context, "steps": steps}, **status)
        return {(job, step["name"]): runs(step, evaluator, f"{job} {step['name']}")
                for job in TEST_JOBS for step in document["jobs"][job]["steps"]
                if step.get("name") in Verdict.LEG_STEPS}

    def test_a_cancelled_leg_keeps_no_evidence_and_a_failed_one_does(self):
        # They keep a failed test's evidence and verdict, but a cancelled leg runs none of them: each
        # would hold the newer run of the group until it ended.
        document = load(CI_TEXT)
        after_failure = self.leg_steps_run(document, failure=True)
        self.assertEqual(len(after_failure),
                         len(TEST_JOBS) * (len(self.LEG_STEPS) - 1) + len(self.WARNING_JOBS), after_failure)
        self.assertTrue(all(after_failure.values()), after_failure)
        self.assertFalse(any(self.leg_steps_run(document, cancelled=True).values()))
        # The warning is the host legs' alone, and it names no artifact that the upload kept.
        self.assertEqual({job for (job, name) in after_failure if name == self.WARNING}, set(self.WARNING_JOBS))
        after_upload = self.leg_steps_run(document, upload="success")
        self.assertEqual({key for key, go in after_upload.items() if not go},
                         {(job, self.WARNING) for job in self.WARNING_JOBS})
        # The controls: each step back under always() runs on a cancelled run, in every test job.
        # The upload carries `id: upload` on the host legs, and test-browser has an upload step of
        # its own, so both of its places go back.
        cancelled_if, always_if = "        if: ${{ !cancelled() }}\n", "        if: always()\n"
        places = {name: [(f"        name: {name}\n", cancelled_if, always_if)] for name in self.LEG_STEPS}
        places["Keep the ordinary run's evidence"] = [
            ("        name: Keep the ordinary run's evidence\n",
             "        if: ${{ !cancelled() && steps.checkout.outcome == 'success' }}\n",
             "        if: always() && steps.checkout.outcome == 'success'\n")]
        places["Judge this leg"] = [
            ("        name: Judge this leg\n",
             "        if: ${{ !cancelled() && steps.ordinary.outcome != 'skipped' }}\n",
             "        if: always() && steps.ordinary.outcome != 'skipped'\n")]
        places["Keep this leg's evidence"] = [
            ("        name: Keep this leg's evidence\n        id: upload\n", cancelled_if, always_if),
            ("      - name: Keep this leg's evidence\n", cancelled_if, always_if)]
        places[self.WARNING] = [(f"        name: {self.WARNING}\n",
                                 "        if: ${{ !cancelled() && steps.upload.outcome != 'success' }}\n",
                                 "        if: always() && steps.upload.outcome != 'success'\n")]
        for name in self.LEG_STEPS:
            with self.subTest(step=name):
                broken = mutate(*[(head + old, head + new) for head, old, new in places[name]])
                ran = self.leg_steps_run(broken, cancelled=True)
                jobs = self.WARNING_JOBS if name == self.WARNING else TEST_JOBS
                self.assertEqual({key for key, go in ran.items() if go}, {(job, name) for job in jobs})

    NEEDS_REFUSED = "::error::ci-ok fails: NEEDS, the results of the jobs ci-ok needs, is not a non-empty JSON object"

    def test_a_needs_that_is_no_non_empty_object_fails_before_any_job_is_judged(self):
        # An empty NEEDS or an empty object would judge no job and pass, so a step whose NEEDS evaluated to
        # nothing would pass every run; every other NEEDS that is not one non-empty object gets the same error.
        for needs in ("", "{}", "null", "[]", None, '{} {"targets": {"result": "success"}}'):
            with self.subTest(needs=needs):
                ran = self.judged(needs)
                self.assertNotEqual(ran.returncode, 0)
                self.assertIn(self.NEEDS_REFUSED, ran.stdout)
        # The control: the judge without its refusal passes an empty NEEDS and an empty object.
        broken = self.broken("""if ! jq -se 'length == 1""", "if false && ! jq -se '.")
        for needs in ("", "{}"):
            with self.subTest(control=needs):
                self.assertEqual(self.judged(needs, broken).returncode, 0)

    def test_the_judge_step_hands_it_every_needed_jobs_result(self):
        self.script()
        # The control: a copy of ci.yaml whose step hands the judge anything but toJSON(needs) is refused.
        for changed in ("${{ toJSON(needs.targets) }}", "${{ toJSON(steps) }}", "''"):
            with self.subTest(needs=changed):
                document = mutate(("NEEDS: ${{ toJSON(needs) }}", f"NEEDS: {changed}"))
                with self.assertRaises(AssertionError):
                    self.script(document)

    # The refs each event's run carries, off the merge bot's staging push.
    OTHER_REFS = (("merge_group", f"refs/heads/gh-readonly-queue/main/pr-42-{'4' * 40}"), ("pull_request", "refs/pull/42/merge"),
                  ("workflow_dispatch", "refs/heads/main"), ("schedule", "refs/heads/main"))

    def test_a_scan_its_own_condition_skipped_fails_nothing_off_the_staging_push(self):
        every = {name: "success" for name in EVERY_JOB - {"ci-ok"}}
        for event, ref in self.OTHER_REFS:
            with self.subTest(event=event):
                self.assertEqual(self.verdict({**every, "private-names": "skipped"}, event=event, ref=ref).returncode, 0)

    # The runs off the staging push where the scan runs: a merge group's first attempt and the
    # scheduled run.
    SCANNED_REFS = (OTHER_REFS[0], OTHER_REFS[3])

    def failed_scan_faults(self, text=None):
        """Each run where the scan ran and ended failed or cancelled that the judge (text, or the real
        one) does not fail by naming private-names."""
        every = {name: "success" for name in EVERY_JOB - {"ci-ok"}}
        faults = []
        for event, ref in self.SCANNED_REFS:
            for result in ("failure", "cancelled"):
                ran = self.verdict({**every, "private-names": result}, text, event=event, ref=ref)
                if ran.returncode != 1 or "::error::ci-ok fails: private-names did not succeed" not in ran.stdout:
                    faults.append((event, result))
        return faults

    def test_a_failed_scan_fails_the_verdict_wherever_it_ran(self):
        self.assertEqual(self.failed_scan_faults(), [])

    def test_the_failed_scan_row_holds_on_a_judge_that_reads_private_names(self):
        # The control for the row above: a judge without the exclusion meets its check, and one that
        # leaves private-names out of the jobs it judges is named on every run.
        exclusion = ' | select(.key != "private-names")'
        anchor = ".targets.result as $targets | to_entries[]"
        reads = self.script().replace(exclusion, "")
        self.assertIn(anchor, reads)
        self.assertEqual(self.failed_scan_faults(reads), [])
        self.assertEqual(self.failed_scan_faults(reads.replace(anchor, anchor + exclusion, 1)),
                         [(event, result) for event, _ in self.SCANNED_REFS for result in ("failure", "cancelled")])

    def test_a_failed_private_names_fails_the_verdict_wherever_it_ran(self):
        # main's ruleset requires ci-ok, not the scan's own check run, so ci-ok fails wherever the scan
        # ran and failed, whatever the event: a merge group's first attempt, the scheduled run and the
        # merge bot's staging push.
        every = {name: "success" for name in EVERY_JOB - {"ci-ok"}} | {"private-names": "success"}
        ran_on = (*self.SCANNED_REFS, ("push", STAGING_REF))
        for event, ref in ran_on:
            self.assertEqual(self.verdict(every, event=event, ref=ref).returncode, 0, event)
            for result in ("failure", "cancelled"):
                with self.subTest(event=event, result=result):
                    ran = self.verdict({**every, "private-names": result}, event=event, ref=ref)
                    self.assertEqual(ran.returncode, 1)
                    self.assertIn("::error::ci-ok fails: private-names did not succeed", ran.stdout)
        # A pull request's run, where the scan skipped by its own condition, still passes.
        self.assertEqual(self.verdict({**every, "private-names": "skipped"}, event="pull_request").returncode, 0)
        # The control: a copy that leaves private-names out of the jobs it judges passes each run
        # whose scan failed but the staging push's.
        broken = self.broken("'.targets.result as $targets | to_entries[]\n",
                             "'.targets.result as $targets | to_entries[] | select(.key != \"private-names\")\n")
        for event, ref in self.SCANNED_REFS:
            self.assertEqual(self.verdict({**every, "private-names": "failure"}, broken, event=event,
                                          ref=ref).returncode, 0, event)

    def test_the_staging_push_requires_private_names_to_have_run_and_passed(self):
        # The merge bot reads ci-ok alone, so on its staging push ci-ok fails unless the scan ran and
        # succeeded: absent, skipped, failed or cancelled. A scan that ran and did not succeed fails as
        # every other job does, and one that did not run fails by the staging rule.
        every = {name: "success" for name in EVERY_JOB - {"ci-ok"}}
        self.assertEqual(self.verdict({**every, "private-names": "success"}, event="push", ref=STAGING_REF).returncode, 0)
        for scan in ("skipped", None, "failure", "cancelled"):
            with self.subTest(scan=scan):
                results = every if scan is None else {**every, "private-names": scan}
                ran = self.verdict(results, event="push", ref=STAGING_REF)
                self.assertEqual(ran.returncode, 1)
                self.assertIn("::error::ci-ok fails: private-names did not succeed" if scan in ("failure", "cancelled")
                              else f"private-names ended {scan or 'absent'}; a merge-bot staging push requires its public scan",
                              ran.stdout)
        # The control: a copy whose judge drops the staging rule passes a staging push whose scan skipped.
        broken = self.broken('[ "$staging" = false ] ||', "true ||")
        self.assertEqual(self.verdict({**every, "private-names": "skipped"}, broken, event="push",
                                      ref=STAGING_REF).returncode, 0)

    def test_a_re_run_attempt_of_the_staging_push_reads_the_scan_attempt_1_left(self):
        # GitHub re-runs failed jobs and the jobs that need them, and a job it leaves keeps attempt 1's
        # result, which the re-run jobs read (docs.github.com, "Re-running workflows and jobs"). The
        # scan runs on attempt 1 alone, so a re-run attempt's ci-ok reads one of two things.
        document = load(CI_TEXT)
        rerun = next(case for case in CASES if case.name == "merge bot staging push re-run")
        self.assertFalse(runs(document["jobs"]["private-names"], Evaluator(rerun.context(document)), rerun.name))
        every = {name: "success" for name in EVERY_JOB - {"ci-ok"}}
        # A failed-jobs re-run after attempt 1's scan passed leaves the scan, whose kept success the
        # rule passes.
        self.assertEqual(self.verdict({**every, "private-names": "success"}, event="push", ref=STAGING_REF).returncode, 0)
        # A failed-jobs re-run after attempt 1's scan failed re-runs it, and so does a re-run of every
        # job: on attempt 2 it skips, and the rule fails the unscanned run.
        ran = self.verdict({**every, "private-names": "skipped"}, event="push", ref=STAGING_REF)
        self.assertEqual(ran.returncode, 1)
        self.assertIn("private-names ended skipped; a merge-bot staging push requires its public scan", ran.stdout)
        # Either way ci-ok's first step fails every re-run attempt of the push
        # (test_ci_ok_refuses_a_merge_groups_re_run_attempt), so no reading of attempt 2 lands a group.

    def test_every_job_passed_or_skipped_by_its_own_condition(self):
        every = {name: "success" for name in EVERY_JOB - {"ci-ok"}}
        self.assertEqual(self.verdict(every).returncode, 0)
        skipped = {**every, "test-browser": "skipped"}
        self.assertEqual(self.verdict(skipped).returncode, 0)

    def test_a_failure_or_a_skip_after_targets_failed_fails(self):
        every = {name: "success" for name in EVERY_JOB - {"ci-ok"}}
        for job, result in (("pr-title", "failure"), ("test-x86_64", "failure"),
                            ("test-browser", "cancelled"), ("test-arm64", "failure")):
            ran = self.verdict({**every, job: result})
            self.assertEqual(ran.returncode, 1, job)
            self.assertIn(f"{job} did not succeed", ran.stdout + ran.stderr)
        refused = {name: "skipped" for name in WORK_JOBS} | {"targets": "failure", "pr-title": "success"}
        ran = self.verdict(refused)
        self.assertEqual(ran.returncode, 1)
        self.assertIn("targets", ran.stdout)
        self.assertRegex(ran.stdout, r"::error::ci-ok fails: (\S+,)*test-arm64")

    def test_skipped_targets_never_passes_even_if_every_other_job_succeeded(self):
        every = {name: "success" for name in EVERY_JOB - {"ci-ok"}}
        for results in ({**every, "targets": "skipped"},
                        {**every, **{name: "skipped" for name in WORK_JOBS}, "targets": "skipped"}):
            ran = self.verdict(results)
            self.assertEqual(ran.returncode, 1)
            self.assertIn("targets", ran.stdout)
        broken = self.broken(' or $targets != "success"', "")
        self.assertEqual(self.verdict({**every, "targets": "skipped"}, broken).returncode, 0)

    def test_only_a_pass_of_the_untouched_step_admits_a_failed_test_job(self):
        every = {name: "success" for name in EVERY_JOB - {"ci-ok"}}
        for job in ("test-arm64", "test-x86_64", "test-browser"):
            ran = self.verdict({**every, job: "failure"}, event="merge_group", untouched="pass")
            self.assertEqual(ran.returncode, 0, (job, ran.stdout, ran.stderr))
            self.assertIn(f"ci-ok passes with {job} failed", ran.stdout)
            for untouched in ("", "fail", "unknown", "PASS"):
                self.assertEqual(self.verdict({**every, job: "failure"}, event="merge_group",
                                              untouched=untouched).returncode, 1, (job, untouched))
            self.assertEqual(self.verdict({**every, job: "cancelled"}, event="merge_group",
                                          untouched="pass").returncode, 1, job)
        for job in ("pr-title", "envoy-go-legs", "envoy-go-race-docs", "targets"):
            self.assertEqual(self.verdict({**every, "test-arm64": "failure", job: "failure"}, event="merge_group",
                                          untouched="pass").returncode, 1, job)
        # The control: a copy that admits whatever the step said passes a failure it did not read.
        broken = self.broken('if [ "${UNTOUCHED:-}" = pass ]; then', "if true; then")
        self.assertEqual(self.verdict({**every, "test-arm64": "failure"}, broken, event="merge_group").returncode, 0)

    def test_the_untouched_step_runs_only_on_a_groups_first_attempt_after_a_failed_test_job(self):
        document = load(CI_TEXT)
        step = next(step for step in document["jobs"]["ci-ok"]["steps"] if step.get("id") == "untouched")
        for case in CASES:
            if case.refusal:
                continue
            context = case.context(document)
            group = case.attempt == "1" and (case.event == "merge_group" or case.bot)
            for results, failed in (({"test-arm64": "failure"}, True), ({"test-browser": "failure"}, True),
                                    ({"test-arm64": "cancelled"}, False), ({"pr-title": "failure"}, False)):
                context["needs"] = {job: {"result": "success", "outputs": {}} for job in EVERY_JOB - {"ci-ok"}}
                for job, result in results.items():
                    context["needs"][job]["result"] = result
                with self.subTest(case=case.name, results=results):
                    self.assertEqual(runs(step, Evaluator(context), case.name), group and failed)

    def test_a_merge_groups_re_run_attempt_is_checked_and_the_bots_is_refused(self):
        # A merge group's failed jobs may be re-run on the same commit, GitHub's standard retry: no
        # step of pr-title or ci-ok that reads the attempt runs on a merge group's attempt 2. The
        # merge bot reads attempt 1 of its staging run alone, so ci-ok's first step refuses its
        # re-run attempts (.github/ci-notes/ci-job-targets.md#the-selection-and-the-verdict).
        refusal = "Refuse a re-run attempt of a merge-bot staging run"

        def attempt_steps(document, case):
            context = case.context(document)
            context["needs"] = {job: {"result": "success", "outputs": {}} for job in EVERY_JOB - {"ci-ok"}}
            return [f"{job}: {step.get('name') or step.get('id')}" for job in ("pr-title", "ci-ok")
                    for step in document["jobs"][job]["steps"]
                    if "github.run_attempt" in str(step.get("if", "")) and runs(step, Evaluator(context), case.name)]

        document = load(CI_TEXT)
        group = next(case for case in CASES if case.name == "merge group re-run")
        bot = next(case for case in CASES if case.name == "merge bot staging push re-run")
        self.assertEqual(attempt_steps(document, group), [])
        self.assertEqual(attempt_steps(document, bot), [f"ci-ok: {refusal}"])
        steps = document["jobs"]["ci-ok"]["steps"]
        step = next(step for step in steps if step.get("name") == refusal)
        self.assertEqual(steps.index(step), 0)
        for case in CASES:
            if case.refusal:
                continue
            with self.subTest(case=case.name):
                self.assertEqual(runs(step, Evaluator(case.context(document)), case.name), case.attempt != "1" and case.bot)
        ran = subprocess.run(["bash", "-eo", "pipefail", "-c", step["run"]], env={**os.environ, "RUN_ATTEMPT": "2"},
                             capture_output=True, text=True)
        self.assertEqual(ran.returncode, 1)
        self.assertIn("::error::ci-ok is failure on attempt 2 of this merge-bot staging run", ran.stdout)
        # The controls: the refusal of every merge-group attempt, as before, fails the group's
        # re-run; and the condition without the bot's push lets the bot's re-run pass.
        bot_only = "github.event_name == 'push' && github.run_attempt != '1'"
        broken = mutate((bot_only, "(github.event_name == 'merge_group' || github.event_name == 'push') && github.run_attempt != '1'"))
        self.assertEqual(attempt_steps(broken, group), [f"ci-ok: {refusal}"])
        broken = mutate((bot_only, "github.event_name == 'merge_group' && github.run_attempt != '1'"))
        self.assertEqual(attempt_steps(broken, bot), [])
        # And pr-title's refusal of a group's re-run attempt, as main held it, is seen.
        broken = load(CI_TEXT)
        broken["jobs"]["pr-title"]["steps"].insert(0, {
            "name": "Refuse a re-run attempt of a merge-group run", "run": "exit 1",
            "if": "${{ github.event_name == 'merge_group' && github.run_attempt != '1' }}"})
        self.assertEqual(attempt_steps(broken, group), ["pr-title: Refuse a re-run attempt of a merge-group run"])


def step_conditions(document, case, overrides=None):
    """What the case's attempt 1 runs below the jobs: each job's key with whether it starts, and in
    each job it starts, each step of each matrix row, and each step of a local composite action such
    a step uses, keyed by where it is, with whether it runs (True or False) or the refusal its `if:`
    met, a value the fixture does not hold, which two events meet alike unless the condition reads
    the event. overrides replaces a file's text."""
    overrides = overrides or {}

    def read(path):
        return load(overrides[path] if path in overrides else (REPO / path).read_text())

    results = started(document, case, False)
    base = {**case.context(document), "needs": legs_needs(MOST)}
    found = {}

    def walk_steps(prefix, steps, context):
        seen = {}
        for index, step in enumerate(steps or []):
            label = step.get("name") or step.get("id") or str(step.get("uses", "")).split("@")[0] or f"step {index + 1}"
            seen[label] = seen.get(label, 0) + 1
            key = f"{prefix} / {label}" + (f" #{seen[label]}" if seen[label] > 1 else "")
            try:
                found[key] = runs(step, Evaluator(context), key)
            except Refused as refused:
                found[key] = f"refused: {refused}"
            uses = str(step.get("uses", ""))
            if found[key] is True and uses.startswith("./.github/actions/"):
                path = next(p for p in (f"{uses[2:]}/action.yml", f"{uses[2:]}/action.yaml")
                            if p in overrides or (REPO / p).exists())
                action = read(path)
                given = {}
                for name, value in (step.get("with") or {}).items():
                    try:
                        given[str(name)] = interpolate(value, Evaluator(context))
                    except Refused as refused:
                        # A value no event decides, such as a secret: both events read the same mark.
                        given[str(name)] = f"<{refused}>"
                defaults = {str(name): (spec or {}).get("default", "") for name, spec in (action.get("inputs") or {}).items()}
                walk_steps(f"{key} ({uses[2:]})", (action.get("runs") or {}).get("steps"),
                           {**context, "inputs": {**defaults, **given}})

    def walk_job(prefix, job, context):
        try:
            rows = job_rows(job, context, prefix)
        except AssertionError:
            rows = [{}]
        for number, row in enumerate(rows, 1):
            walk_steps(f"{prefix}[{number}]", job.get("steps"), {**context, "matrix": row})

    for name, job in document["jobs"].items():
        found[f"ci.yaml {name}"] = results[name] != "skipped"
        if found[f"ci.yaml {name}"]:
            walk_job(f"ci.yaml {name}", job, base)
    return found


class StagingRunsWhatAMergeGroupRuns(unittest.TestCase):
    """The merge bot's attempt-1 staging push runs every job, matrix row, step and composite-action
    step a merge group's attempt 1 runs, but MERGE_GROUP_ONLY, each with why the staging push does
    without it.
    Routes holds which jobs each route starts; this holds what runs inside them."""

    MERGE_GROUP_ONLY = {
        "ci.yaml pr-title": "pr-title checks a pull request's text; a staging push is no pull request's, and "
                            "the window holds pr-title at each member's head (main's ruleset requires it)",
    }
    GROUP = "merge group"
    BOT = ("merge bot staging push",)

    def gaps(self, document, overrides=None):
        group = step_conditions(document, next(case for case in CASES if case.name == self.GROUP), overrides)
        missing = {}
        for name in self.BOT:
            bot = step_conditions(document, next(case for case in CASES if case.name == name), overrides)
            missing[name] = sorted(key for key, value in group.items() if value is True and bot.get(key) is not True)
        return group, missing

    def unexcused(self, keys):
        return [key for key in keys
                if not any(key == owner or key.startswith((owner + " ", owner + "[")) for owner in self.MERGE_GROUP_ONLY)]

    def test_the_bots_push_runs_what_a_merge_group_runs(self):
        group, missing = self.gaps(load(CI_TEXT))
        # An instrument that read nothing proves nothing: the walk reaches the steps of ci.yaml's
        # jobs and of the composite actions they use.
        steps = [key for key in group if " / " in key]
        self.assertGreater(len(steps), 100, len(steps))
        self.assertTrue(any("(.github/actions/" in key for key in group))
        for name, keys in missing.items():
            with self.subTest(push=name):
                self.assertEqual(self.unexcused(keys), [])
                for owner in self.MERGE_GROUP_ONLY:
                    self.assertIn(owner, keys, f"{owner} is excused but the push runs it")

    def test_a_planted_merge_group_only_gate_is_named(self):
        # A step of ci.yaml's test legs gated to merge groups: the walk names it for the bot's push.
        # The plant drops the step's read of the checkout's outcome, which no fixture holds, so the
        # walk decides the planted condition on both events.
        ci_plant = mutate(("name: Keep the ordinary run's evidence\n        if: ${{ !cancelled() && steps.checkout.outcome == 'success' }}",
                           "name: Keep the ordinary run's evidence\n        if: ${{ !cancelled() && github.event_name == 'merge_group' }}"))
        _, missing = self.gaps(ci_plant)
        for name, keys in missing.items():
            self.assertIn("ci.yaml test-arm64[1] / Keep the ordinary run's evidence", self.unexcused(keys), name)


RECOVERY = REPO / "packages/envoy/internal/dispatch/mergebot/staging_recovery.go"


def setup_steps(text):
    """staging_recovery.go's stagingSetupSteps: the steps whose failure alone runs a staging again."""
    block = re.search(r"^var stagingSetupSteps = \[\.\.\.\]string\{\n(.*?)^\}", text, re.S | re.M)
    if block is None:
        raise AssertionError("staging_recovery.go holds no stagingSetupSteps list")
    return re.findall(r'^\t"([^"\\]*)",$', block.group(1), re.M)


def listed_name(step, context):
    """A step's name in GitHub's jobs listing: its own name, else `Run ` and its action without the
    pinned ref (StagingSetupStep drops the ref too), else `Run ` and its script's first line."""
    if "name" in step:
        return str(interpolate(step["name"], Evaluator(context)))
    if "uses" in step:
        return "Run " + str(step["uses"]).split("@")[0]
    return "Run " + str(step.get("run", "")).strip().splitlines()[0]


def started_steps(document, case):
    """The step names GitHub lists in the jobs the case's attempt 1 starts: each step that runs on
    some matrix row, or whose `if:` reads what the fixture does not hold, such as an earlier step's
    output. The runner adds its own steps no workflow names: Set up job and Complete job to every
    job, Initialize containers and Stop containers to a job with services or a container, and
    `Post <step>` after a step whose action has a post hook. The action's own file says which do,
    so every step that uses an action gets its Post step here; placement places it where its step
    is, as StagingSetupStep reads it."""
    results = started(document, case, False)
    base = {**case.context(document), "needs": legs_needs(MOST)}
    names = set()

    def walk(where, job, context):
        names.update(("Set up job", "Complete job"))
        if job.get("services") or job.get("container"):
            names.update(("Initialize containers", "Stop containers"))
        try:
            rows = job_rows(job, context, where)
        except AssertionError:
            rows = [{}]
        for row in rows:
            row_context = {**context, "matrix": row}
            for step in job.get("steps") or []:
                try:
                    ran = runs(step, Evaluator(row_context), where)
                except Refused:
                    ran = True
                if ran:
                    names.add(listed_name(step, row_context))
                    if "uses" in step:
                        names.add("Post " + listed_name(step, row_context))

    for name, job in document["jobs"].items():
        if results[name] != "skipped":
            walk(f"ci.yaml {name}", job, base)
    return names


class StagingSetupSteps(unittest.TestCase):
    """recoveryOf runs a staging again when its jobs failed only in setup steps (staging_recovery.go's
    stagingSetupSteps), and a job that failed in any other step is the group's own failure. Every
    step the merge bot's staging push runs, the runner's own included, is placed in exactly one of
    the two: in stagingSetupSteps when it prepares the runner, its tools, caches, images or service,
    reads what the run already selected, or uploads evidence earlier steps wrote, so its failure
    comes from outside the members' change; else in WORK. A `Post <step>` is placed where its step
    is. A step added to ci.yaml fails here until it is placed, and a list entry that names no step
    the push runs fails too."""

    WORK = {
        # targets: the route, the base and the selection.
        "Refuse a run no route admits", "Find the commit this run's change is measured against",
        "Select each leg's tests from the graph", "Keep the selection for the legs and ci-ok",
        "Check the graph, its inputs, the image triggers and the Go test name lists",
        # private-names.
        "Check no file names the private deployment repository, company or internal host",
        # The graph route's test legs, from the leg's own selection check to its verdict. The daily
        # pair's run from nothing runs the leg's tests, and the failed targets are kept only after a
        # verdict that failed; the walk counts both as run, since each `if:` reads an earlier step's
        # outcome.
        "Validate this leg's selection", "Prepare this leg's tests", "Write and freeze this leg's runtime.bazelrc",
        "Run this leg's ordinary bazel test", "Keep the ordinary run's evidence", "Judge this leg",
        "Run the daily pair from nothing and compare it", "Keep the failed targets",
        # ci-ok. Its refusal of a merge group's re-run attempt never runs on attempt 1; its reading
        # of failed legs against the group's change is a judgement, as its verdict is.
        "Account for every browser target's rows", "Judge the failed test legs against the group's change",
        "Judge every job of this run",
    }
    BOT = ("merge bot staging push",)
    maxDiff = None

    def placement(self, document, setup):
        ran = set()
        for name in self.BOT:
            ran |= started_steps(document, next(case for case in CASES if case.name == name))
        # A Post step is the cleanup half of its step, placed with it (StagingSetupStep).
        ran = {name.removeprefix("Post ") for name in ran}
        setup = set(setup)
        return {"unplaced": sorted(ran - setup - self.WORK), "in both": sorted(setup & self.WORK),
                "setup the push never runs": sorted(setup - ran), "work the push never runs": sorted(self.WORK - ran)}

    def test_every_step_of_the_push_is_setup_or_work(self):
        setup = setup_steps(RECOVERY.read_text())
        # An instrument that read nothing proves nothing: the list parsed, and the walk reached
        # the test legs and GitHub's service start.
        self.assertGreater(len(setup), 20, setup)
        self.assertEqual(len(setup), len(set(setup)), "stagingSetupSteps repeats an entry")
        ran = started_steps(load(CI_TEXT), next(case for case in CASES if case.name == self.BOT[0]))
        self.assertTrue({"Validate this leg's selection", "Run this leg's ordinary bazel test", "Initialize containers",
                         "Complete job", "Post Run actions/checkout"} <= ran, ran)
        self.assertEqual(self.placement(load(CI_TEXT), setup),
                         {"unplaced": [], "in both": [], "setup the push never runs": [], "work the push never runs": []})

    def test_a_new_step_a_dead_entry_and_a_doubly_placed_step_are_named(self):
        setup = setup_steps(RECOVERY.read_text())
        planted = mutate(("      - &validate\n",
                          "      - name: Install the planted tool\n        run: \"true\"\n"
                          "      - name: Use the planted action\n        uses: acme/planted@v1\n      - &validate\n"))
        self.assertEqual(self.placement(planted, setup)["unplaced"], ["Install the planted tool", "Use the planted action"])
        faults = self.placement(load(CI_TEXT), [*setup, "Install Playwright Chromium", "Judge this leg"])
        self.assertEqual(faults["setup the push never runs"], ["Install Playwright Chromium"])
        self.assertEqual(faults["in both"], ["Judge this leg"])


def gate_module():
    spec = importlib.util.spec_from_file_location("ci_gate", SCRIPTS / "ci-targets/gate.py")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


GATE = gate_module()


def gate_verdicts(gate=GATE):
    """Each (decision, check) the gate's policy gives, from one fixture of each row of its table:
    a run that tests, and every way a run tests nothing."""
    head, other = HEAD_SHA, "e" * 40

    def state(labels=(), review=gate.APPROVED):
        return {"head": head, "labels": list(labels), "review_decision": review, "draft": False, "state": "OPEN"}

    passed = {"verdicts": [{"run": 7, "conclusion": "success"}], "runs": []}
    testing = {"verdicts": [], "runs": [{"id": 8, "status": "in_progress", "decision": "test"}]}
    rows = [("push", head, False, state(), gate.NO_RUNS), ("push", head, True, state(), gate.NO_RUNS),
            ("push", other, False, state(), gate.NO_RUNS), ("push", head, False, state([gate.HELD_LABEL]), passed),
            ("push", head, False, state([gate.HELD_LABEL]), gate.NO_RUNS), ("held-label", head, False, state(), passed),
            ("held-label", head, False, state(), testing), ("push", head, False, state(review="REVIEW_REQUIRED"), gate.NO_RUNS)]
    return [gate.decide_run(kind, event_head, draft, read, runs)[:2] for kind, event_head, draft, read, runs in rows]


def gate_needs(decision, check):
    """The needs of ci-ok on a pull request whose gate decided `decision` and named `check`: every
    job succeeded."""
    tests = "" if decision in ("", "test") else "none"
    needs = {job: {"result": "success", "outputs": {}} for job in EVERY_JOB - {"ci-ok"} | {"private-names"}}
    needs["gate"]["outputs"] = {"decision": decision, "check": check, "tests": tests, "why": f"the gate decided {decision}"}
    needs["targets"]["outputs"] = {"tests": tests}
    return needs


class Gate(unittest.TestCase):
    """The pull request's gate (dispatch://INFRA-7964/spec#b-r-ci-gate and INFRA-6469's approval
    gate) as ci.yaml wires it: each run's concurrency group, the gate job that reads, decides and
    cancels first, the names ci-ok posts, and the one invariant that a head enters the merge queue
    on no ci-ok that ran no test."""

    def concurrency(self, document, case):
        evaluator = Evaluator(case.context(document))
        return (interpolate(document["concurrency"]["group"], evaluator),
                truthy(interpolate(document["concurrency"]["cancel-in-progress"], evaluator)))

    def groups(self, document):
        cases = {case.name: case for case in CASES}
        return {name: self.concurrency(document, cases[name]) for name in (
            "pull request", "pull request opened", "pull request ready for review", f"pull request labeled {HELD}",
            f"pull request unlabeled {HELD}", "pull request labeled another label", "merge group")}

    def test_each_pull_request_run_is_grouped_by_its_head(self):
        push = (f"ci-42-{HEAD_SHA}", True)
        self.assertEqual(self.groups(load(CI_TEXT)), {
            "pull request": push, "pull request opened": push, "pull request ready for review": push,
            f"pull request labeled {HELD}": (f"ci-42-{HEAD_SHA}-held", True),
            f"pull request unlabeled {HELD}": (f"ci-42-{HEAD_SHA}-held", True),
            "pull request labeled another label": (f"ci-42-label-{RUN_ID}", False),
            "merge group": ("ci-" + "c" * 40, False)})
        # The closed pull request's workflow joins its head's push group, which it cancels.
        closed = load((REPO / ".github/workflows/tests-closed.yaml").read_text())
        evaluator = Evaluator(next(case for case in CASES if case.name == "pull request").context(load(CI_TEXT)))
        self.assertEqual(interpolate(closed["concurrency"]["group"], evaluator), push[0])
        # The control: the group of the pull request's number alone, as before, puts the label runs
        # and every head in one group, where a late run of one cancels the run another needs.
        broken = mutate(("format('{0}-{1}', github.event.pull_request.number, github.event.label.name && "
                         "(github.event.label.name == 'merge-window:held' && format('{0}-held', github.event.pull_request.head.sha) "
                         "|| format('label-{0}', github.run_id)) || github.event.pull_request.head.sha)",
                         "github.event.pull_request.number"))
        self.assertEqual(len({group for group, _ in list(self.groups(broken).values())[:6]}), 1)

    def test_another_labels_run_starts_nothing(self):
        document = load(CI_TEXT)
        for case in CASES:
            if case.refusal or not case.other_label:
                continue
            with self.subTest(case=case.name):
                self.assertEqual({name for name, outcome in started(document, case, False).items() if outcome != "skipped"},
                                 set())

    def name_of_ci_ok(self, document, decision, check, case_name="pull request"):
        case = next(case for case in CASES if case.name == case_name)
        return interpolate(document["jobs"]["ci-ok"]["name"],
                           Evaluator({**case.context(document), "needs": gate_needs(decision, check)}))

    def judged(self, decision, check, text=None):
        """The real judge over a pull request's run whose every job succeeded and whose gate
        decided `decision` and named `check`; text, a planted copy of the judge."""
        results = {name: "success" for name in EVERY_JOB - {"ci-ok"}}
        return Verdict().verdict(results, text, decision=decision, check=check, why=f"the gate decided {decision}")

    def admitting(self, document, judge=None, verdicts=None):
        """Each (decision, check) of a run that tests nothing on which the run would leave a passing
        check named ci-ok: the head could enter the merge queue on a ci-ok that ran no test.
        tested-before re-posts the pass of the head's newest verdict that tested, so it is no
        untested head."""
        return [(decision, check) for decision, check in (verdicts or gate_verdicts())
                if decision not in ("test", "tested-before") and self.name_of_ci_ok(document, decision, check) == "ci-ok"
                and self.judged(decision, check, judge).returncode == 0]

    def test_no_decision_that_tests_nothing_leaves_a_passing_ci_ok(self):
        document = load(CI_TEXT)
        verdicts = gate_verdicts()
        self.assertEqual(verdicts, [
            ("test", "ci-ok"), ("draft", GATE.NOT_TESTED["draft"]), ("stale", "ci-ok"), ("held", "ci-ok"),
            ("held", GATE.NOT_TESTED["held"]), ("tested-before", "ci-ok"), ("testing-now", "ci-ok (run 8 tests this head)"),
            ("unapproved", GATE.NOT_TESTED["unapproved"])])
        self.assertEqual(self.admitting(document), [])
        # A run whose gate gave no decision (cancelled before it, or failed) posts no ci-ok either.
        self.assertEqual(self.name_of_ci_ok(document, "", ""), "ci-ok (not decided: the gate gave no decision)")
        self.assertEqual(self.name_of_ci_ok(document, "", "", "merge group"), "ci-ok")
        # The controls: ci-ok's name that ignores the gate's check, and a judge that passes a plain
        # ci-ok the gate failed, each leave a passing ci-ok on a head no test ran on.
        ignoring = mutate(("(needs.gate.outputs.check || 'ci-ok (not decided: the gate gave no decision)')", "'ci-ok'"))
        self.assertEqual([decision for decision, _ in self.admitting(ignoring)],
                         ["draft", "held", "testing-now", "unapproved"])
        judge = Verdict().broken('    if [ "${CHECK:-ci-ok}" = ci-ok ]; then', "    if false; then")
        self.assertEqual([decision for decision, _ in self.admitting(document, judge)], ["stale", "held"])

    def test_a_hold_fails_ci_ok_only_over_a_standing_pass(self):
        # A hold over a head whose ci-ok passed fails the plain ci-ok, so that pass does not admit
        # the head to the queue while held; a hold over a head with no pass posts no ci-ok, so no
        # failure stands for a head that was not tested.
        document = load(CI_TEXT)
        verdicts = dict(enumerate(gate_verdicts()))
        over_pass, no_pass = verdicts[3], verdicts[4]
        self.assertEqual((self.name_of_ci_ok(document, *over_pass), self.judged(*over_pass).returncode), ("ci-ok", 1))
        self.assertEqual((self.name_of_ci_ok(document, *no_pass), self.judged(*no_pass).returncode),
                         (GATE.NOT_TESTED["held"], 0))

    def test_the_judge_reads_each_decision(self):
        for decision, check, status, line in (
                # The title leads the message as well, so the job log, which carries the message
                # alone, and the annotation both hold the text the roles' skill names.
                ("held", "ci-ok", 1, "::error title=Not tested: the merge window holds this pull request::Not tested: the merge "
                                     "window holds this pull request. ci-ok fails, gate decision held: "),
                ("stale", "ci-ok", 1, "::error title=Not tested: a newer head exists::Not tested: a newer head exists. ci-ok "
                                      "fails, gate decision stale: "),
                ("held", GATE.NOT_TESTED["held"], 0, f"::notice title={GATE.NOT_TESTED['held']}::"),
                ("unapproved", GATE.NOT_TESTED["unapproved"], 0, f"::notice title={GATE.NOT_TESTED['unapproved']}::"),
                ("draft", GATE.NOT_TESTED["draft"], 0, f"::notice title={GATE.NOT_TESTED['draft']}::"),
                ("testing-now", "ci-ok (run 8 tests this head)", 0, "::notice title=ci-ok (run 8 tests this head)::"),
                ("tested-before", "ci-ok", 0, "::notice::ci-ok judges this run's jobs: "),
                ("test", "ci-ok", 0, None), ("", "", 0, None),
                ("shrugged", "ci-ok", 1, "::error title=Not tested: the gate decided shrugged::Not tested: the gate decided shrugged. "),
                ("shrugged", "", 1, "::error title=Not tested: the gate decided shrugged::Not tested: the gate decided shrugged. ")):
            with self.subTest(decision=decision, check=check):
                ran = self.judged(decision, check)
                self.assertEqual(ran.returncode, status, ran.stdout + ran.stderr)
                if line:
                    self.assertIn(line, ran.stdout)
        # tested-before still judges the jobs: a failed pr-title fails it.
        results = {name: "success" for name in EVERY_JOB - {"ci-ok"}} | {"pr-title": "failure"}
        self.assertEqual(Verdict().verdict(results, decision="tested-before", check="ci-ok").returncode, 1)
        # The control: the judge's line before the title led its message carries the title only
        # as the annotation's, so the job log a role reads would not name the hold.
        old = Verdict().broken("::$title. ci-ok fails, gate decision", "::ci-ok fails, gate decision")
        held = self.judged("held", "ci-ok", old)
        self.assertEqual(held.returncode, 1)
        self.assertNotIn("::Not tested: the merge window holds this pull request. ci-ok fails", held.stdout)

    def test_the_gate_job_reads_decides_and_cancels_first_and_alone_holds_the_writes(self):
        document = load(CI_TEXT)
        jobs = document["jobs"]
        gate = jobs["gate"]
        self.assertEqual(list(jobs)[0], "gate")
        self.assertEqual(gate["permissions"], {"contents": "read", "pull-requests": "read", "actions": "write"})
        self.assertEqual(jobs["targets"]["permissions"], {"contents": "read"})
        self.assertNotIn("needs", jobs["targets"])
        self.assertEqual({job: jobs[job]["needs"] for job in TEST_JOBS}, {job: ["gate", "targets"] for job in TEST_JOBS})
        self.assertEqual([step.get("run") or step.get("uses", "").split("@")[0] for step in gate["steps"]],
                         ["actions/checkout", ".github/scripts/ci-targets/gate.sh", "actions/upload-artifact"])
        self.assertEqual(gate["steps"][2]["with"]["name"], "ci-gate-${{ github.run_attempt }}")
        self.assertNotIn("overwrite", gate["steps"][2]["with"])
        self.assertEqual(set(gate["outputs"]), {"tests", "decision", "check", "why"})
        tokened = [(name, step.get("id") or step.get("name")) for name, job in jobs.items()
                   for step in job.get("steps") or [] if "GH_TOKEN" in (step.get("env") or {})]
        self.assertIn(("gate", "gate"), tokened)
        self.assertNotIn("targets", {name for name, _ in tokened})
        self.assertEqual([step for step in jobs["targets"]["steps"] if "no-tests" in str(step.get("run", ""))], [])
        # The gate starts on every pull_request run, a draft's too, and on no other route.
        for case in CASES:
            if case.refusal:
                continue
            with self.subTest(case=case.name):
                outcome = started(document, case, False)["gate"]
                self.assertEqual(outcome != "skipped", case.event == "pull_request" and not case.other_label)

    def test_a_run_whose_gate_tests_nothing_starts_five_jobs(self):
        # gate, targets, pr-title, quality and ci-ok, and no leg of a test job, whatever the selection.
        case = next(case for case in CASES if case.name == "pull request")
        self.assertEqual(started_jobs(load(CI_TEXT), case, MOST, "none"), 5)

    def test_a_cancelled_pull_request_run_starts_no_ci_ok(self):
        # A run that a newer head or a hold cancelled is no verdict of its head, so on a pull
        # request ci-ok starts only while the run is not cancelled; a job always() starts after the
        # cancel reads cancelled() false in its steps, so no step could fail it. A merge group keeps
        # always(), so a cancelled merge group still posts its failed verdict (and no other route
        # starts ci-ok on a cancelled run, test_a_cancelled_run_starts_no_verdict_and_a_failed_one_does).
        prefix = "(github.event_name == 'merge_group' && always() || !cancelled())"

        def starts(document, event, cancelled):
            case = next(case for case in CASES if case.event == event and not case.refusal and not case.draft)
            return runs(document["jobs"]["ci-ok"], Evaluator({**case.context(document), "needs": {}}, cancelled=cancelled), "ci-ok")

        document = load(CI_TEXT)
        self.assertEqual({(event, cancelled): starts(document, event, cancelled)
                          for event in ("pull_request", "merge_group") for cancelled in (False, True)},
                         {("pull_request", False): True, ("pull_request", True): False,
                          ("merge_group", False): True, ("merge_group", True): True})
        # The control: ci-ok on always() alone starts on a cancelled pull request's run.
        self.assertTrue(starts(mutate((prefix, "always()")), "pull_request", True))

    def test_the_trigger_starts_a_run_on_each_event_the_gate_decides(self):
        def types(document):
            return (document.get("on") or document.get(True))["pull_request"]["types"]
        self.assertEqual(types(load(CI_TEXT)), [*GATE.PUSH_ACTIONS, *GATE.LABEL_ACTIONS])
        # The control: without labeled and unlabeled no label run starts, so a hold stops no run.
        broken = mutate(("types: [opened, reopened, synchronize, ready_for_review, labeled, unlabeled]",
                         "types: [opened, reopened, synchronize, ready_for_review]"))
        self.assertNotEqual(types(broken), [*GATE.PUSH_ACTIONS, *GATE.LABEL_ACTIONS])

    ROWS = None

    def step_outputs(self):
        """Each row run through the real gate.sh (pr-state.sh, gate.py decide, cancel-runs.sh) over
        the stand-in GitHub that gate.test.sh uses (ci-targets/fake-gh.py), as the gate step runs:
        the step outputs it appends to GITHUB_OUTPUT."""
        if Gate.ROWS is None:
            head, other, held, me = HEAD_SHA, "e" * 40, GATE.HELD_LABEL, 900
            # action, label, event head, draft, labels now, review now, other runs (id, status),
            # verdicts (run, conclusion), records (run, decision).
            rows = [("synchronize", None, head, False, [], "APPROVED", [], [], []),
                    ("synchronize", None, head, True, [], "APPROVED", [], [], []),
                    ("synchronize", None, other, False, [], "APPROVED", [], [], []),
                    ("synchronize", None, head, False, [held], "APPROVED", [(7, "completed")], [(7, "success")], [(7, "test")]),
                    ("synchronize", None, head, False, [held], "APPROVED", [], [], []),
                    ("unlabeled", held, head, False, [], "APPROVED", [(7, "completed")], [(7, "success")], [(7, "test")]),
                    ("unlabeled", held, head, False, [], "APPROVED", [(8, "in_progress")], [], [(8, "test")]),
                    ("synchronize", None, head, False, [], "REVIEW_REQUIRED", [], [], [])]
            outputs = []
            for action, label, event_head, draft, labels, review, others, verdicts, records in rows:
                with tempfile.TemporaryDirectory(prefix="ci-route-gate-") as directory:
                    files = Path(directory)
                    fake = files / "fake"
                    (files / "bin").mkdir()
                    shutil.copy(SCRIPTS / "ci-targets/fake-gh.py", files / "bin/gh")
                    (files / "bin/gh").chmod(0o755)
                    for run, decision in records:
                        (fake / "artifacts" / str(run) / "ci-gate-1").mkdir(parents=True)
                        (fake / "artifacts" / str(run) / "ci-gate-1" / "gate.json").write_text(
                            json.dumps({"run_id": str(run), "run_attempt": "1", "decision": decision}))
                    fake.mkdir(exist_ok=True)
                    (fake / "state.json").write_text(json.dumps({"data": {"repository": {"pullRequest": {
                        "headRefOid": head, "isDraft": draft, "state": "OPEN", "reviewDecision": review,
                        "labels": {"totalCount": len(labels), "nodes": [{"name": name} for name in labels]}}}}}))
                    mine = {"head_repository": {"full_name": "o/r"}, "pull_requests": [{"number": 42}], "run_attempt": 1}
                    (fake / "runs.json").write_text(json.dumps({"workflow_runs": [
                        {"id": run, "head_sha": head, "status": status, **mine}
                        for run, status in [(me, "in_progress"), *others]]}))
                    (fake / "checks.json").write_text(json.dumps({"check_runs": [
                        {"app": {"id": 15368}, "status": "completed", "conclusion": conclusion,
                         "details_url": f"https://github.com/o/r/actions/runs/{run}/job/1"} for run, conclusion in verdicts]}))
                    payload = {"action": action, "pull_request": {"number": 42, "draft": draft,
                                                                  "head": {"sha": event_head, "ref": "feature/x"}}}
                    if label:
                        payload["label"] = {"name": label}
                    (files / "event.json").write_text(json.dumps(payload))
                    subprocess.run(["bash", str(SCRIPTS / "ci-targets/gate.sh")], check=True, capture_output=True, text=True,
                                   env={**os.environ, "PATH": f"{files / 'bin'}:{os.environ['PATH']}", "FAKE_DIR": str(fake),
                                        "FAKE_CALLS": str(files / "calls"), "GH_TOKEN": "t", "GITHUB_REPOSITORY": "o/r",
                                        "GH_RETRY_SECONDS": "0", "GITHUB_EVENT_PATH": str(files / "event.json"),
                                        "GITHUB_RUN_ID": str(me), "GITHUB_RUN_ATTEMPT": "1", "RUNNER_TEMP": str(files),
                                        "GITHUB_OUTPUT": str(files / "output"), "TMPDIR": str(files)})
                    outputs.append(dict(line.split("=", 1) for line in (files / "output").read_text().splitlines()))
            Gate.ROWS = outputs
        return Gate.ROWS

    def wired(self, document, step_outputs):
        """The needs of the jobs after the gate, resolved through ci.yaml's own outputs: the gate
        step's outputs through `jobs.gate.outputs`, and those through `jobs.targets.outputs`."""
        gate_outputs = {name: interpolate(expression, Evaluator({"steps": {"gate": {"outcome": "success",
                                                                                   "outputs": step_outputs}}}))
                        for name, expression in document["jobs"]["gate"]["outputs"].items()}
        needs = {job: {"result": "success", "outputs": {}} for job in EVERY_JOB - {"ci-ok"} | {"private-names"}}
        needs["gate"]["outputs"] = gate_outputs
        selected = {"outcome": "success", "outputs": {"legs": "{}", "timeouts": "{}"}}
        needs["targets"]["outputs"] = {
            name: interpolate(expression, Evaluator({"steps": {"select": selected, "empty": selected},
                                                     "needs": {"gate": needs["gate"]}}))
            for name, expression in document["jobs"]["targets"]["outputs"].items()}
        return needs

    def untested_passes(self, document):
        """Each decision of a run that tests nothing, through the wiring, that starts a test job,
        leaves a passing check named ci-ok, or posts a failed check named ci-ok where no earlier
        pass needs failing (a draft, an approval missing, another run testing the head, a hold over
        no pass): only an older head and a hold over a pass may post a plain ci-ok, failed."""
        case = next(case for case in CASES if case.name == "pull request")
        step = next(step for step in document["jobs"]["ci-ok"]["steps"] if step.get("name") == "Judge every job of this run")
        faults = []
        for outputs in self.step_outputs():
            decision = outputs["decision"]
            if decision in ("test", "tested-before"):
                continue
            needs = self.wired(document, outputs)
            context = {**case.context(document), "needs": needs}
            begun = {name for name, outcome in started(document, case, False, needs["gate"]["outputs"]["tests"]).items()
                     if outcome != "skipped"}
            if begun & WORK_JOBS:
                faults.append((decision, "starts", sorted(begun & WORK_JOBS)))
            name = interpolate(document["jobs"]["ci-ok"]["name"], Evaluator(context))
            env = {key: interpolate(value, Evaluator(context)) for key, value in step["env"].items()
                   if key in ("DECISION", "CHECK", "WHY")}
            judged = Verdict().verdict({job: "success" for job in EVERY_JOB - {"ci-ok"}}, decision=env["DECISION"],
                                       check=env["CHECK"], why=env["WHY"])
            if name == "ci-ok":
                if judged.returncode == 0:
                    faults.append((decision, "passes ci-ok"))
                elif not (decision == "stale" or decision == "held" and outputs["check"] == "ci-ok"):
                    faults.append((decision, "posts a failed ci-ok"))
        return faults

    def test_the_gate_reaches_the_test_jobs_and_ci_ok_through_the_wiring(self):
        self.assertEqual([(outputs["decision"], outputs["check"]) for outputs in self.step_outputs()], [
            ("test", "ci-ok"), ("draft", GATE.NOT_TESTED["draft"]), ("stale", "ci-ok"), ("held", "ci-ok"),
            ("held", GATE.NOT_TESTED["held"]), ("tested-before", "ci-ok"), ("testing-now", "ci-ok (run 8 tests this head)"),
            ("unapproved", GATE.NOT_TESTED["unapproved"])])
        self.assertEqual(self.untested_passes(load(CI_TEXT)), [])
        # The controls: ci-ok's decision wired to an output the gate never writes lets a hold and an
        # older head pass ci-ok; targets' tests wired to the selection starts every test job; and
        # ci-ok named and judged without the gate's check (the draft runs before the gate named
        # it) posts a failed plain ci-ok for a draft, a hold over no pass, another run's test and
        # a missing approval.
        verdictless = mutate(("decision: ${{ steps.gate.outputs.decision }}", "decision: ${{ steps.gate.outputs.verdict }}"))
        self.assertEqual(self.untested_passes(verdictless), [("stale", "passes ci-ok"), ("held", "passes ci-ok")])
        selectless = mutate(("tests: ${{ steps.gate.outputs.tests }}", "tests: ${{ steps.gate.outputs.test }}"))
        self.assertEqual({fault[0] for fault in self.untested_passes(selectless) if fault[1] == "starts"},
                         {"draft", "stale", "held", "testing-now", "unapproved"})
        checkless = mutate(("(needs.gate.outputs.check || 'ci-ok (not decided: the gate gave no decision)')", "'ci-ok'"),
                           ("CHECK: ${{ needs.gate.outputs.check }}", "CHECK: ''"))
        self.assertEqual(self.untested_passes(checkless), [("draft", "posts a failed ci-ok"), ("held", "posts a failed ci-ok"),
                                                          ("testing-now", "posts a failed ci-ok"),
                                                          ("unapproved", "posts a failed ci-ok")])


unittest.main(argv=[sys.argv[0]], verbosity=2)
PY
