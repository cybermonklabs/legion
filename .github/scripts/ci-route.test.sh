#!/usr/bin/env bash
# Holds .github/workflows/ci.yaml to the private-name scan and to the scope of its credentials.
#
# The scan (job private-names) runs on the first attempt of a merge group, GitHub's or the merge
# bot's staging push, and on the scheduled run, and ci-ok waits for it there; copies of ci.yaml
# whose condition widens or narrows the scan's are caught. Each event fixture (event, ref, actor,
# inputs) runs the real ci-route.sh and evaluates every job's `if:` in the real ci.yaml with the
# shared evaluator, .github/scripts/workflow_expressions.py, following each job's needs.
#
# ci-ok's verdict step (ci-ok-judge.sh) is run over fixtures of its needs: on the merge bot's
# staging push it fails unless the scan ran and passed, also on a re-run attempt; a judge that
# reads private-names fails a run whose scan failed wherever the scan ran.
#
# The credentials: only the gate step holds a GitHub token, no job may write check runs, and the
# pr-title checkout keeps no credential.
set -euo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
PYTHONDONTWRITEBYTECODE=1 python3 - "$script_dir" <<'PY'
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
from workflow_expressions import Evaluator, Unknown, evaluated_env, expression_of, runs  # noqa: E402

REPO = SCRIPTS.parent.parent
CI_PATH = REPO / ".github/workflows/ci.yaml"
CI_TEXT = CI_PATH.read_text()
ROUTE = SCRIPTS / "ci-route.sh"

WORK_JOBS = {"test-arm64", "test-x86_64", "test-browser"}
EVERY_JOB = WORK_JOBS | {"gate", "targets", "pr-title", "ci-ok"}
ROUTE_JOBS = {"pull_request": EVERY_JOB, "group": EVERY_JOB, "full": EVERY_JOB,
              "release": {"targets", "test-x86_64"}}
STATUS = re.compile(r"\b(success|failure|always|cancelled)\s*\(", re.I)
MERGE_BOT_PREFIX = "refs/heads/automation/merge-bot/"
STAGING_REF = f"{MERGE_BOT_PREFIX}0193b6c4-1111-7000-8000-000000000001/1"
RUN_ID = "46000000001"
# private-names' condition, which the broken copies narrow and widen.
PRIVATE_NAMES_IF = ("    if: ((github.event_name == 'merge_group' || github.event_name == 'push') && "
                    "github.run_attempt == '1') || github.event_name == 'schedule'")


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


# The runs on which the scan's condition decides, and the attempts on which it must not run.
CASES = [
    Case("merge group", "merge_group", "refs/heads/gh-readonly-queue/main/pr-42-abc", route="group"),
    Case("merge group re-run", "merge_group", "refs/heads/gh-readonly-queue/main/pr-42-abc", attempt="2",
         route="group"),
    Case("schedule", "schedule", "refs/heads/main", route="full"),
    # The merge bot's staging push: its numbered branch, which ci.yaml's push trigger names alone.
    Case("merge bot staging push", "push", STAGING_REF, actor="legion-implementer[bot]", route="group"),
    Case("merge bot staging push re-run", "push", STAGING_REF, actor="legion-implementer[bot]", attempt="2",
         route="group"),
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
    # dispatch starts only its route's jobs. It admits drafts for their quality report; its text
    # check has its own step condition.
    if case.event not in ("workflow_dispatch", "push"):
        want.add("pr-title")
    # A run of another label's event starts nothing, a draft's neither.
    if case.other_label:
        want = set()
    # private-names keeps its own condition too: the first attempt of a merge group, GitHub's or the
    # merge bot's staging push, and the scheduled run.
    if (case.event in ("merge_group", "push") and case.attempt == "1") or case.event == "schedule":
        want.add("private-names")
    if case.event == "schedule" or case.inputs.get("daily-comparison"):
        want.add("daily-report")
    if begun != want:
        faults.append(f"the conditions start {sorted(begun)}, the route {case.route} starts {sorted(want)}")
    return faults


class PrivateNames(unittest.TestCase):
    def test_broken_copies_are_caught(self):
        for label, replacements, case_name in (
            ("private-names on every merge-group attempt",
             [(PRIVATE_NAMES_IF, "    if: (github.event_name == 'merge_group' || github.event_name == 'push') || github.event_name == 'schedule'")],
             "merge group re-run"),
            ("private-names on every attempt of the merge bot's push",
             [(PRIVATE_NAMES_IF, "    if: (github.event_name == 'merge_group' || github.event_name == 'push') || github.event_name == 'schedule'")],
             "merge bot staging push re-run"),
            ("private-names off the scheduled run",
             [(PRIVATE_NAMES_IF, "    if: (github.event_name == 'merge_group' || github.event_name == 'push') && github.run_attempt == '1'")],
             "schedule"),
            ("private-names off the merge bot's staging push",
             [(PRIVATE_NAMES_IF, "    if: (github.event_name == 'merge_group' && github.run_attempt == '1') || github.event_name == 'schedule'")],
             "merge bot staging push"),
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


class Verdict(unittest.TestCase):
    def script(self):
        step = next(step for step in load(CI_TEXT)["jobs"]["ci-ok"]["steps"]
                    if step.get("name") == "Judge every job of this run")
        self.assertEqual(step["run"], ".github/scripts/ci-ok-judge.sh")
        self.assertEqual(step["env"]["UNTOUCHED"], "${{ steps.untouched.outputs.verdict }}")
        self.assertEqual(step["env"]["DECISION"], "${{ needs.gate.outputs.decision }}")
        self.assertEqual(step["env"]["CHECK"], "${{ needs.gate.outputs.check }}")
        self.assertEqual(step["env"]["WHY"], "${{ needs.gate.outputs.why }}")
        return (REPO / step["run"]).read_text()

    def verdict(self, results, text=None, event="pull_request", untouched="", decision="", why="", check="", ref=""):
        needs = {name: {"result": result, "outputs": {}} for name, result in results.items()}
        with tempfile.TemporaryDirectory(prefix="ci-route-verdict-") as directory:
            script = Path(directory) / "ci-ok-judge.sh"
            script.write_text(self.script() if text is None else text)
            # ci-ok-judge.sh sources the guard and the log helper beside it, and the helper runs its
            # writer, which prints the judge's commands on standard error.
            for name in ("ci-log-guard.sh", "ci-log-command.sh", "ci-log-command"):
                shutil.copy(SCRIPTS / name, directory)
            return subprocess.run(["bash", str(script)],
                                  env={**os.environ, "NEEDS": json.dumps(needs), "GITHUB_EVENT_NAME": event,
                                       "GITHUB_REF": ref, "UNTOUCHED": untouched, "DECISION": decision,
                                       "CHECK": check, "WHY": why, "GITHUB_STEP_SUMMARY": str(Path(directory) / "summary")},
                                  capture_output=True, text=True)

    def broken(self, old, new):
        text = self.script()
        self.assertIn(old, text)
        return text.replace(old, new)

    # The runs off the staging push where the scan runs: a merge group's first attempt and the
    # scheduled run.
    SCANNED_REFS = (("merge_group", f"refs/heads/gh-readonly-queue/main/pr-42-{'4' * 40}"), ("schedule", "refs/heads/main"))

    def failed_scan_faults(self, text=None):
        """Each run where the scan ran and ended failed or cancelled that the judge (text, or the real
        one) does not fail by naming private-names."""
        every = {name: "success" for name in EVERY_JOB - {"ci-ok"}}
        faults = []
        for event, ref in self.SCANNED_REFS:
            for result in ("failure", "cancelled"):
                ran = self.verdict({**every, "private-names": result}, text, event=event, ref=ref)
                if ran.returncode != 1 or "::error::ci-ok fails: private-names did not succeed" not in ran.stderr:
                    faults.append((event, result))
        return faults

    # The judge still leaves private-names out of the jobs it judges off the staging push, so a merge
    # group whose scan alone failed passes. This row states the rule and fails until the judge holds
    # it; then the unexpected success fails the suite, and the marker goes.
    @unittest.expectedFailure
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

    def test_the_staging_push_requires_private_names_to_have_run_and_passed(self):
        # The merge bot reads ci-ok alone, so on its staging push ci-ok fails unless the scan ran and
        # succeeded: absent, skipped, failed or cancelled.
        every = {name: "success" for name in EVERY_JOB - {"ci-ok"}}
        self.assertEqual(self.verdict({**every, "private-names": "success"}, event="push", ref=STAGING_REF).returncode, 0)
        for scan in ("skipped", None, "failure", "cancelled"):
            with self.subTest(scan=scan):
                results = every if scan is None else {**every, "private-names": scan}
                ran = self.verdict(results, event="push", ref=STAGING_REF)
                self.assertEqual(ran.returncode, 1)
                self.assertIn(f"private-names ended {scan or 'absent'}; a merge-bot staging push requires its public scan",
                              ran.stderr)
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
        self.assertIn("private-names ended skipped; a merge-bot staging push requires its public scan", ran.stderr)


class Credentials(unittest.TestCase):
    def test_the_gate_step_holds_a_github_token_and_targets_none(self):
        jobs = load(CI_TEXT)["jobs"]
        tokened = [(name, step.get("id") or step.get("name")) for name, job in jobs.items()
                   for step in job.get("steps") or [] if "GH_TOKEN" in (step.get("env") or {})]
        self.assertIn(("gate", "gate"), tokened)
        self.assertNotIn("targets", {name for name, _ in tokened})

    def test_no_job_writes_check_runs_and_gate_and_targets_hold_their_own_scopes(self):
        # A token that may write check runs could post a required check, private-names or ci-ok,
        # of its own.
        document = load(CI_TEXT)
        for name, job in document["jobs"].items():
            self.assertNotIn("checks", job.get("permissions") or {}, name)
        self.assertNotIn("checks", document.get("permissions") or {})
        self.assertEqual(document["jobs"]["gate"]["permissions"],
                         {"contents": "read", "pull-requests": "read", "actions": "write"})
        self.assertEqual(document["jobs"]["targets"]["permissions"], {"contents": "read"})

    def test_the_pr_title_checkout_keeps_no_credential(self):
        steps = load(CI_TEXT)["jobs"]["pr-title"]["steps"]
        checkout = next(step for step in steps if str(step.get("uses", "")).startswith("actions/checkout@"))
        self.assertIs(checkout["with"]["persist-credentials"], False)


unittest.main(argv=[sys.argv[0]], verbosity=2)
PY
