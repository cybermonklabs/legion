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
# of ci.yaml is in ci-ok's needs or exempt by name, with why. The same fixtures prove exactly one
# graph-check invocation per admitted route with targets: test-arm64 leg 3 on pull_request,
# group, full and named test-arm64, and targets on release and other named jobs. Drafts and refused routes invoke none.
# Pull-request fixtures also hold the quality producer and its setup, wait and artifact to
# pr-title, independently of the text check's draft eligibility and verdict.
set -euo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
PYTHONDONTWRITEBYTECODE=1 python3 - "$script_dir" <<'PY'
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import unittest

import yaml

SCRIPTS = Path(sys.argv[1])
sys.path.insert(0, str(SCRIPTS))
from workflow_expressions import Evaluator, evaluated_env, expression_of, interpolate, resolved_matrix, runs  # noqa: E402

REPO = SCRIPTS.parent.parent
CI_PATH = REPO / ".github/workflows/ci.yaml"
CI_TEXT = CI_PATH.read_text()
ROUTE = SCRIPTS / "ci-route.sh"

WORK_JOBS = {"test-arm64", "test-x86_64", "test-browser", "envoy-go-legs", "envoy-go-race-docs"}
EVERY_JOB = WORK_JOBS | {"targets", "pr-title", "smoke-image", "ci-ok"}
ROUTE_JOBS = {"pull_request": EVERY_JOB, "group": EVERY_JOB, "full": EVERY_JOB,
              "release": {"targets", "smoke-image", "test-x86_64"}}
STATUS = re.compile(r"\b(success|failure|always|cancelled)\s*\(", re.I)
LEGS = {"test-arm64": list(range(1, 13)), "test-x86_64": list(range(1, 16)),
        "test-browser": list(range(1, 8))}
GRAPH_COMMAND = '.github/scripts/graph-checks.sh --execution "$RUNNER_TEMP/ci-targets/ci-executed.json"'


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
                           "run_attempt": self.attempt,
                           "event": {"pull_request": {"draft": self.draft if self.event == "pull_request" else None}}},
                "inputs": dispatch_inputs(document, self.event, self.inputs)}

    def environment(self):
        return {"PATH": os.environ.get("PATH", "/usr/bin:/bin"), "GITHUB_EVENT_NAME": self.event,
                "GITHUB_REF": self.ref, "GITHUB_TRIGGERING_ACTOR": self.actor, "GITHUB_RUN_ATTEMPT": self.attempt}

    def run_route(self):
        env = {**self.environment(), "CI_JOB": str(self.inputs.get("job", "") or ""),
               "TWO_BUILDS_PREVIOUS": str(self.inputs.get("two-builds-previous", "") or "")}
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
    Case("an event ci.yaml does not run on", "push", "refs/heads/main", refusal="not on push"),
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
    want = set(ROUTE_JOBS.get(case.route) or {"targets", case.job}) - {"pr-title"}
    if case.route == "named" and case.job in {"test-x86_64", "test-browser"}:
        want.add("smoke-image")
    if case.event == "pull_request" and case.draft:
        want = {"ci-ok"}
    # pr-title runs on every event but a dispatch, where none of its steps checks anything, so a
    # release or named dispatch starts only its route's jobs. It admits drafts for their quality
    # report; its text check has its own step condition.
    if case.event != "workflow_dispatch":
        want.add("pr-title")
    # private-names keeps its own condition too: a merge group's first attempt and the scheduled run.
    if (case.event == "merge_group" and case.attempt == "1") or case.event == "schedule":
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
        self.assertGreaterEqual(sum(1 for case in CASES if case.refusal), 8)

    def graph_check_invocations(self, document, case):
        """Evaluate admitted jobs and matrix rows, using the real validator step's outputs.

        Other steps succeed; only the validator runs, so the proof invokes no graph check.
        """
        results, _ = started(document, case, case.refusal is not None)
        context = case.context(document)
        validator = next(step for step in document["jobs"]["targets"]["steps"]
                         if "ci-route.sh" in str(step.get("run", "")))
        with tempfile.TemporaryDirectory(prefix="ci-route-graph-") as directory:
            output = Path(directory) / "outputs"
            env = {**case.environment(), **evaluated_env(validator, Evaluator(context)),
                   "RUNNER_TEMP": directory, "GITHUB_OUTPUT": str(output)}
            ran = subprocess.run(["bash", "-eo", "pipefail", "-c", validator["run"]],
                                 cwd=REPO, env=env, capture_output=True, text=True)
            outputs = dict(line.split("=", 1) for line in output.read_text().splitlines()) if output.exists() else {}
        steps = {validator["id"]: {"outputs": outputs}}
        invocations = []
        for name, job in document["jobs"].items():
            if results[name] == "skipped":
                continue
            rows, unresolved = resolved_matrix((job.get("strategy") or {}).get("matrix", {}), Evaluator(context))
            self.assertEqual(unresolved, {}, name)
            for row in rows:
                evaluator = Evaluator({**context, "matrix": row, "steps": steps if name == "targets" else {}},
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
                if case.refusal or (case.event == "pull_request" and case.draft):
                    expected = []
                elif case.route == "release" or (case.route == "named" and case.job != "test-arm64"):
                    expected = [("targets", None, GRAPH_COMMAND)]
                else:
                    expected = [("test-arm64", 3, GRAPH_COMMAND)]
                self.assertEqual(self.graph_check_invocations(document, case), expected)

    def test_missing_and_duplicate_graph_check_placements_are_caught(self):
        for job, leg, case_name in (("test-arm64", 3, "pull request"), ("targets", None, "release at a tag")):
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
        arm = ("test-arm64", 3, GRAPH_COMMAND)
        targets = ("targets", None, GRAPH_COMMAND)
        for label, replacements, case_name, expected, broken in (
            ("test-arm64 forgets its named dispatch",
             [("|| inputs.job == 'test-arm64' }}", "}}")],
             "named test-arm64 on a branch", [arm], []),
            ("the leg gate omits only merge groups",
             [("${{ !cancelled() && matrix.leg == 3 }}",
               "${{ !cancelled() && matrix.leg == 3 && github.event_name != 'merge_group' }}")],
             "merge group", [arm], []),
            ("the leg gate is removed",
             [("${{ !cancelled() && matrix.leg == 3 }}", "${{ !cancelled() }}")],
             "pull request", [arm], [("test-arm64", leg, GRAPH_COMMAND) for leg in range(1, 13)]),
            ("the targets gate is removed",
             [("        if: ${{ !cancelled() && (steps.route.outputs.route == 'release' || "
               "(steps.route.outputs.route == 'named' && inputs.job != 'test-arm64')) }}\n", "")],
             "pull request", [arm], [targets, arm]),
            ("a second targets gate duplicates only release",
             [('      - name: Check test placement tags\n',
               '      - name: Duplicate the graph checks on release\n'
               "        if: ${{ steps.route.outputs.route == 'release' }}\n"
               f'        run: {GRAPH_COMMAND}\n'
               '      - name: Check test placement tags\n')],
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
             [("|| inputs.job == 'test-arm64' }}", "}}")], "named test-arm64 on a branch"),
            ("test-x86_64 forgets the release",
             [("|| inputs.job == 'test-x86_64' || (inputs.two-builds-previous != '' && inputs.job == '') }}",
               "|| inputs.job == 'test-x86_64' }}")], "release at a tag"),
            ("ci-ok without the train",
             [("|| (startsWith(github.ref, 'refs/heads/force-march/') && (github.triggering_actor == 'sjawhar' || github.triggering_actor == 'sjawhar-agent[bot]'))) }}",
               ") }}")], "train by sjawhar"),
            ("private-names on every merge-group attempt",
             [("    if: (github.event_name == 'merge_group' && github.run_attempt == '1') || github.event_name == 'schedule'",
               "    if: github.event_name == 'merge_group' || github.event_name == 'schedule'")], "merge group re-run"),
            ("private-names off the scheduled run",
             [("    if: (github.event_name == 'merge_group' && github.run_attempt == '1') || github.event_name == 'schedule'",
               "    if: github.event_name == 'merge_group' && github.run_attempt == '1'")], "schedule"),
            ("a test job that reads a job's output",
             [("|| inputs.job == 'test-arm64' }}", "|| inputs.job == 'test-arm64' || needs.targets.outputs.timeouts != '' }}")],
             "pull request"),
        ):
            with self.subTest(label=label):
                case = next(case for case in CASES if case.name == case_name)
                try:
                    faults = mismatches(mutate(*replacements), case)
                except Exception as error:  # an unresolved context is caught too
                    faults = [str(error)]
                self.assertNotEqual(faults, [], label)

    def test_browser_widened_to_every_dispatch_is_caught(self):
        # An x86 dispatch starts smoke-image, so the browser job's own condition decides
        # whether the browser starts. An arm dispatch would mask the bug behind that need.
        case = next(case for case in CASES if case.name == "named test-x86_64 on a branch")
        document = load(CI_TEXT)
        self.assertEqual(mismatches(document, case), [])
        self.assertEqual(started(document, case, False)[0]["test-browser"], "skipped")
        browser = document["jobs"]["test-browser"]
        old = "inputs.job == 'test-browser'"
        self.assertEqual(browser["if"].count(old), 1)
        browser["if"] = browser["if"].replace(old, "github.event_name == 'workflow_dispatch'")
        self.assertEqual(started(document, case, False)[0]["test-browser"], "success")
        self.assertNotEqual(mismatches(document, case), [])

    def test_draft_targets_gate_is_required_without_excluding_other_routes(self):
        document = load(CI_TEXT)
        document["jobs"]["targets"].pop("if", None)
        draft = next(case for case in CASES if case.name == "draft pull request")
        self.assertNotEqual(mismatches(document, draft), [])
        for name in ("pull request", "merge group", "schedule"):
            case = next(case for case in CASES if case.name == name)
            self.assertEqual(mismatches(document, case), [])

    def test_browser_accounting_skips_drafts_but_runs_on_ready_group_and_schedule(self):
        document = load(CI_TEXT)
        step = next(step for step in document["jobs"]["ci-ok"]["steps"]
                    if step.get("name") == "Account for every browser target's rows")
        for name, expected in (("draft pull request", False), ("pull request", True),
                               ("merge group", True), ("schedule", True)):
            case = next(case for case in CASES if case.name == name)
            with self.subTest(case=name):
                self.assertEqual(runs(step, Evaluator(case.context(document)), name), expected)


class NativeStormRoute(unittest.TestCase):
    STORM = "TestACalloutStormAfterAServerRestartAdmitsEveryConnection"

    def skip_pattern(self, case):
        workflow = load((REPO / ".github/workflows/ci-job-envoy-go.yaml").read_text())
        steps = workflow["jobs"]["envoy-go-legs"]["steps"]
        step = next(step for step in steps if step.get("name") == "Unit test envoy Go package")
        command = step["run"].replace("${{ matrix.leg }}", "1").replace("${{ strategy.job-total }}", "5")
        self.assertNotIn("${{", command)
        with tempfile.TemporaryDirectory(prefix="ci-route-native-") as directory:
            directory = Path(directory)
            enumerator = directory / "python3"
            enumerator.write_text("#!/bin/sh\nprintf '%s\\n' example/package\n")
            enumerator.chmod(0o755)
            xargs = directory / "xargs"
            xargs.write_text("#!/bin/sh\ncat > /dev/null\nprintf '%s\\n' \"$@\" > \"$CAPTURE\"\n")
            xargs.chmod(0o755)
            capture = directory / "arguments"
            env = {**case.environment(), "PATH": str(directory) + os.pathsep + os.environ.get("PATH", "/usr/bin:/bin"),
                   "CAPTURE": str(capture)}
            env.update(evaluated_env(step, Evaluator(case.context(load(CI_TEXT)))))
            ran = subprocess.run(["bash", "-eo", "pipefail", "-c", command], cwd=directory,
                                 env=env, capture_output=True, text=True)
            self.assertEqual(ran.returncode, 0, ran.stdout + ran.stderr)
            arguments = capture.read_text().splitlines()
        self.assertEqual(arguments.count("--skip"), 1)
        self.assertIn("--count-table", arguments)
        pattern = arguments[arguments.index("--skip") + 1]
        self.assertRegex(pattern, r"^\^\(Test[A-Za-z0-9_]+(?:\|Test[A-Za-z0-9_]+)*\)\$$")
        return pattern, set(pattern[2:-2].split("|"))

    def test_only_pull_requests_skip_the_storm_and_other_skips_remain(self):
        cases = {case.name: case for case in CASES}
        baseline, old_names = self.skip_pattern(cases["merge group"])
        self.assertNotIn(self.STORM, old_names)
        self.assertGreater(len(old_names), 1)
        for name in ("schedule", "bypass check's dispatch of main", "train by sjawhar",
                     "named envoy-go-legs on a branch"):
            with self.subTest(case=name):
                self.assertEqual(self.skip_pattern(cases[name]), (baseline, old_names))
        pr_pattern, pr_names = self.skip_pattern(cases["pull request"])
        self.assertEqual(pr_names, old_names | {self.STORM})
        self.assertIsNone(re.search(baseline, self.STORM))
        self.assertIsNotNone(re.search(pr_pattern, self.STORM))
        self.assertIsNone(re.search(pr_pattern, self.STORM + "Extra"))
        for old_name in old_names:
            self.assertIsNotNone(re.search(pr_pattern, old_name), old_name)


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
    if job in {"targets", "pr-title"} and action == "actions/cache/restore" and \
            str((step.get("with") or {}).get("key", "")).startswith("go-envoy-"):
        return "restore"
    if job in {"targets", "pr-title"} and "bun install" in command:
        return "dependencies"
    if job in {"targets", "pr-title"} and action == "./.github/actions/setup-bun":
        return "setup-bun"
    if job == "pr-title":
        if "edited-migrations-base.sh" in command:
            return "base"
        if action == "actions/setup-go":
            return "setup-go"
    return None


def walked_steps(document, case, name, *, failed=(), cancelled=False):
    """Evaluate the real step conditions in order; only the named external operations fail."""
    results, _ = started(document, case, case.refusal is not None)
    if results[name] == "skipped":
        return [], False
    history, active, failure = {}, [], False
    for index, step in enumerate(document["jobs"][name].get("steps") or []):
        evaluator = Evaluator({**case.context(document), "steps": history},
                              failure=failure, cancelled=cancelled)
        condition = str(step.get("if", ""))
        admitted = (evaluator.status["success"] or STATUS.search(condition)) and runs(
            step, evaluator, f"{name} step {index}")
        kind = quality_kind(name, step)
        if admitted:
            active.append((index, kind, step))
            refused = step.get("name") == "Refuse a re-run attempt of a merge-group run"
            outcome = "failure" if kind in failed or refused else "success"
            failure |= outcome == "failure" and step.get("continue-on-error") is not True
        else:
            outcome = "skipped"
        if "id" in step:
            history[step["id"]] = {"outcome": outcome, "outputs": {}}
    return active, failure


class QualityReport(unittest.TestCase):
    REPORT = ["base", "setup-go", "restore", "setup-bun", "dependencies",
              "producer", "wait", "provenance", "upload"]

    def trace(self, document, case, **kwargs):
        return [kind for _, kind, _ in walked_steps(document, case, "pr-title", **kwargs)[0] if kind]

    def assert_placement(self, document, case):
        for name, job in document["jobs"].items():
            if name == "pr-title":
                continue
            self.assertEqual([quality_kind(name, step) for step in job.get("steps") or []
                              if quality_kind(name, step)], [], name)
        if case.event == "pull_request":
            expected = self.REPORT if case.draft else ["title", *self.REPORT]
        elif case.event in {"merge_group", "push"} and case.attempt == "1":
            expected = ["title"]
        else:
            expected = []
        self.assertEqual(self.trace(document, case), expected, case.name)
        self.assertEqual(needs_of(document["jobs"]["pr-title"]), [])

    def test_ready_title_precedes_one_report_and_draft_gets_only_one_report(self):
        document = load(CI_TEXT)
        for case in CASES:
            with self.subTest(case=case.name):
                self.assert_placement(document, case)

    def test_failed_title_does_not_suppress_report(self):
        document = load(CI_TEXT)
        case = next(case for case in CASES if case.name == "pull request")
        self.assertEqual(self.trace(document, case, failed={"title"}), ["title", *self.REPORT])
        self.assertTrue(walked_steps(document, case, "pr-title", failed={"title"})[1])

    def test_report_and_setup_failures_do_not_fail_a_valid_title(self):
        document = load(CI_TEXT)
        case = next(case for case in CASES if case.name == "pull request")
        for kind in self.REPORT:
            with self.subTest(failed=kind):
                active, failure = walked_steps(document, case, "pr-title", failed={kind})
                self.assertFalse(failure)
                self.assertEqual([k for _, k, _ in active if k in {"title", "wait", "provenance", "upload"}],
                                 ["title", "wait", "provenance", "upload"])
                if kind in {"base", "setup-go", "dependencies"}:
                    self.assertNotIn("producer", [k for _, k, _ in active])

    def test_cancellation_starts_no_report_step(self):
        document = load(CI_TEXT)
        for case in CASES:
            with self.subTest(case=case.name):
                self.assertEqual(self.trace(document, case, cancelled=True), [])

    def test_moved_skipped_draft_and_duplicate_producers_are_caught(self):
        for mutation, case_name in (("back to targets", "pull request"),
                                    ("skip draft", "draft pull request"), ("duplicate producer", "pull request")):
            with self.subTest(mutation=mutation):
                document = load(CI_TEXT)
                job = document["jobs"]["pr-title"]
                if mutation == "back to targets":
                    report = [step for step in job["steps"] if quality_kind("pr-title", step) in self.REPORT]
                    job["steps"] = [step for step in job["steps"] if step not in report]
                    document["jobs"]["targets"]["steps"].extend(report)
                elif mutation == "skip draft":
                    job["if"] = "${{ !github.event.pull_request.draft }}"
                else:
                    producer = next(step for step in job["steps"] if quality_kind("pr-title", step) == "producer")
                    job["steps"].insert(job["steps"].index(producer) + 1, dict(producer))
                case = next(case for case in CASES if case.name == case_name)
                with self.assertRaises(AssertionError):
                    self.assert_placement(document, case)

    def test_implicit_success_and_blocking_report_controls_are_caught(self):
        case = next(case for case in CASES if case.name == "pull request")
        document = load(CI_TEXT)
        producer = next(step for step in document["jobs"]["pr-title"]["steps"]
                        if quality_kind("pr-title", step) == "producer")
        producer["if"] = producer["if"].replace("!cancelled() && ", "")
        self.assertNotIn("producer", self.trace(document, case, failed={"title"}))
        document = load(CI_TEXT)
        producer = next(step for step in document["jobs"]["pr-title"]["steps"]
                        if quality_kind("pr-title", step) == "producer")
        producer.pop("continue-on-error")
        self.assertTrue(walked_steps(document, case, "pr-title", failed={"producer"})[1])

    def test_report_artifact_keeps_pr_head_provenance_and_upload_contract(self):
        steps = load(CI_TEXT)["jobs"]["pr-title"]["steps"]
        provenance = next(step for step in steps if quality_kind("pr-title", step) == "provenance")
        self.assertEqual(provenance["env"], {"HEAD_SHA": "${{ github.event.pull_request.head.sha }}"})
        with tempfile.TemporaryDirectory(prefix="ci-route-quality-") as directory:
            env = {"PATH": os.environ.get("PATH", "/usr/bin:/bin"), "RUNNER_TEMP": directory,
                   "GITHUB_RUN_ID": "41", "GITHUB_RUN_ATTEMPT": "2", "HEAD_SHA": "a" * 40}
            ran = subprocess.run(["bash", "-eo", "pipefail", "-c", provenance["run"]],
                                 env=env, capture_output=True, text=True)
            self.assertEqual(ran.returncode, 0, ran.stdout + ran.stderr)
            self.assertEqual(json.loads((Path(directory) / "quality/provenance.json").read_text()),
                             {"run_id": "41", "run_attempt": "2", "head_sha": "a" * 40})
        upload = next(step for step in steps if quality_kind("pr-title", step) == "upload")
        self.assertEqual(upload["with"], {"name": "quality-report", "path": "${{ runner.temp }}/quality",
                                        "retention-days": 30, "if-no-files-found": "error", "overwrite": True})
        checkout = next(step for step in steps if str(step.get("uses", "")).startswith("actions/checkout@"))
        for event, sparse in (("pull_request", ""), ("merge_group", ".github")):
            case = next(case for case in CASES if case.event == event)
            self.assertEqual(interpolate(checkout["with"].get("sparse-checkout", ""),
                                         Evaluator(case.context(load(CI_TEXT)))), sparse)
        self.assertNotIn("ref", checkout["with"])
        self.assertIs(checkout["with"]["persist-credentials"], False)


class QualityGoCache(unittest.TestCase):
    def assert_restore_before_quality_go(self, document, case):
        producers = [(name, job) for name, job in document["jobs"].items()
                     if any(quality_kind(name, step) == "producer" for step in job.get("steps") or [])]
        self.assertEqual(len(producers), 1)
        name, job = producers[0]
        self.assertEqual(name, "pr-title")
        steps = job["steps"]
        active = []
        for index, _, step in walked_steps(document, case, name)[0]:
            action = str(step.get("uses", "")).split("@")[0]
            if action == "actions/cache/restore":
                active.append(("restore", index, step))
            elif re.search(r"(?m)^\s*go\s", str(step.get("run", ""))):
                active.append(("go", index, step))
        self.assertEqual([kind for kind, _, _ in active],
                         ["restore", "go"] if case.event == "pull_request" else [], case.name)
        if case.event == "pull_request":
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
        steps = load(CI_TEXT)["jobs"]["pr-title"]["steps"]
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
                steps = document["jobs"]["pr-title"]["steps"]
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
                    restore.pop("if")
                case = next(case for case in CASES if case.name == case_name)
                with self.assertRaises(AssertionError):
                    self.assert_restore_before_quality_go(document, case)



class Shape(unittest.TestCase):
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

    def test_smoke_image_producer_gates_consumers_and_verdict(self):
        jobs = load(CI_TEXT)["jobs"]
        producer = jobs["smoke-image"]
        self.assertEqual(needs_of(producer), ["targets"])
        for name in ("test-x86_64", "test-browser"):
            self.assertIn("smoke-image", needs_of(jobs[name]))
            downloads = [s for s in jobs[name]["steps"]
                         if str(s.get("uses", "")).startswith("actions/download-artifact@")
                         and (s.get("with") or {}).get("name") == "ci-smoke-image"]
            self.assertEqual(len(downloads), 1, name)
        self.assertIn("smoke-image", needs_of(jobs["ci-ok"]))
        self.assertTrue(any("ci-smoke-image.sh produce" in str(s.get("run", ""))
                            for s in producer["steps"]))

    def test_a_run_starts_at_most_ten_jobs(self):
        self.assertLessEqual(len(load(CI_TEXT)["jobs"]), 10)

    def test_browser_container_allows_sandbox_namespaces(self):
        options = load(CI_TEXT)["jobs"]["test-browser"]["container"]["options"]
        for option in ("--security-opt seccomp=unconfined", "--security-opt apparmor=linux-sandbox",
                       "--security-opt systempaths=unconfined"):
            self.assertIn(option, options)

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
        # private-names is outside the verdict: its own check run is the required check.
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
        "private-names": "its own check run is the required check (.github/ci-notes/private-names.md)",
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


class Verdict(unittest.TestCase):
    def verdict(self, results, document=None):
        step = next(step for step in (document or load(CI_TEXT))["jobs"]["ci-ok"]["steps"]
                    if step.get("name") == "Judge every job of this run")
        needs = {name: {"result": result, "outputs": {}} for name, result in results.items()}
        return subprocess.run(["bash", "-eo", "pipefail", "-c", step["run"]], env={**os.environ, "NEEDS": json.dumps(needs)},
                              capture_output=True, text=True)

    def test_every_job_passed_or_skipped_by_its_own_condition(self):
        every = {name: "success" for name in EVERY_JOB - {"ci-ok"}}
        self.assertEqual(self.verdict(every).returncode, 0)
        skipped = {**every, "test-browser": "skipped"}
        self.assertEqual(self.verdict(skipped).returncode, 0)

    def test_a_failure_or_a_skip_after_targets_failed_fails(self):
        every = {name: "success" for name in EVERY_JOB - {"ci-ok"}}
        for job, result in (("pr-title", "failure"), ("test-x86_64", "failure"),
                            ("test-browser", "cancelled"), ("envoy-go-race-docs", "failure")):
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
        broken = load(CI_TEXT)
        step = next(step for step in broken["jobs"]["ci-ok"]["steps"]
                    if step.get("name") == "Judge every job of this run")
        self.assertIn(' or $targets != "success"', step["run"])
        step["run"] = step["run"].replace(' or $targets != "success"', "")
        self.assertEqual(self.verdict({**every, "targets": "skipped"}, broken).returncode, 0)


unittest.main(argv=[sys.argv[0]], verbosity=2)
PY
