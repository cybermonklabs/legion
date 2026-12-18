#!/usr/bin/env bash
# The cases of .github/scripts/ci-targets/gate.py, run through the real program, and of the scripts
# around it (pr-state.sh, cancel-runs.sh, gate.sh and start-approved-tests.sh) over a stand-in gh
# that logs and counts each call, so nothing here calls GitHub.
#
# decide: each row of "What a run does" (dispatch://INFRA-7964/spec, "The CI gate") with the
# approval row of INFRA-6469 and a draft's row first, each with the event's copy of the labels set
# apart from the labels GitHub gives now; the name ci-ok posts under for each (the plain ci-ok only
# where the run tests, re-posts the head's standing pass, or fails an older head or a hold over a
# pass); the head's standing pass read from the newest attempt's verdicts, leaving out the ones the
# gate failed itself, so an attempt 1 that passed and an attempt 2 that failed is no pass; and a
# planted fault in a copy of the program that each row catches.
# approved: what an approval's run does for the current head, cancel-then-re-run of a gated run
# that has not ended among it, each row with a planted fault.
# The scripts: two reads at a head no other run of the pull request has, the head's verdicts and
# runs where one has, the run itself left out; the cancel of older runs alone, and of the head's
# draft runs; the approval's re-run, its cancel first, and its refusals.
set -euo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
PYTHONDONTWRITEBYTECODE=1 python3 - "$script_dir" <<'PY'
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest

HERE = Path(sys.argv[1])
GATE = HERE / "gate.py"
HELD = "merge-window:held"
EVENT_HEAD = "e" * 40
NEW_HEAD = "f" * 40
RUN_ID = "46000000001"
NOT_TESTED = {
    "draft": "ci-ok (not tested: a draft)",
    "held": "ci-ok (not tested: the merge window holds this pull request)",
    "unapproved": "ci-ok (not tested: needs an approving review at this head)",
}


def event(action="synchronize", label=None, copied=(), draft=False):
    """A pull_request event payload; copied is its copy of the pull request's labels, which the gate
    must not read."""
    payload = {"action": action, "pull_request": {"number": 42, "draft": draft,
                                                  "head": {"sha": EVENT_HEAD, "ref": "feature/x"},
                                                  "labels": [{"name": name} for name in copied]}}
    if label:
        payload["label"] = {"name": label}
    return payload


def state(head=EVENT_HEAD, labels=(), review="APPROVED", draft=False, open_state="OPEN"):
    return {"head": head, "labels": list(labels), "review_decision": review, "draft": draft, "state": open_state}


def head_runs(verdicts=(), *runs):
    """The head's verdicts, (run, conclusion) each, and its other runs, (id, status, decision) each."""
    return {"verdicts": [{"run": run, "conclusion": conclusion} for run, conclusion in verdicts],
            "runs": [{"id": run_id, "status": status, "decision": decision} for run_id, status, decision in runs]}


UNREAD = {"unread": True, "why": "GitHub did not answer"}
NONE = head_runs()


def planted(old, new, *more):
    """A copy of gate.py with each (old, new) pair replaced, every old text found exactly once."""
    text = GATE.read_text()
    for before, after in ((old, new), *zip(more[::2], more[1::2])):
        assert text.count(before) == 1, before
        text = text.replace(before, after)
    directory = Path(tempfile.mkdtemp(prefix="gate-planted-"))
    copy = directory / "gate.py"
    copy.write_text(text)
    return copy


class Decide(unittest.TestCase):
    # name, event, the state read now, the head's other runs (None: no file), decision, check, run.
    ROWS = [
        ("a push run of an approved head", event(), state(), NONE, "test", "ci-ok", None),
        ("a draft's run", event(draft=True), state(draft=True), None, "draft", NOT_TESTED["draft"], None),
        ("a draft's run whose state could not be read", event("opened", draft=True), UNREAD, None, "draft",
         NOT_TESTED["draft"], None),
        ("a state that could not be read", event(), UNREAD, None, "test", "ci-ok", None),
        ("a push run of an older head", event(), state(head=NEW_HEAD), NONE, "stale", "ci-ok", None),
        ("a hold over a head with no pass", event(), state(labels=[HELD]), NONE, "held", NOT_TESTED["held"], None),
        ("a hold over a head whose ci-ok passed", event(), state(labels=[HELD]), head_runs([(7, "success")]), "held",
         "ci-ok", 7),
        ("a hold whose head's verdicts could not be read", event(), state(labels=[HELD]), UNREAD, "held", "ci-ok", None),
        ("a hold over a head whose test run has not ended", event("labeled", HELD), state(labels=[HELD]),
         head_runs((), (8, "in_progress", "test")), "held", "ci-ok", 8),
        # A run that re-posts the head's standing pass can still post that plain pass, so a hold
        # over it fails the plain ci-ok as it does over a test run.
        ("a hold over a head whose tested-before run has not ended", event("labeled", HELD), state(labels=[HELD]),
         head_runs((), (8, "in_progress", "tested-before")), "held", "ci-ok", 8),
        # The same at a head with no approving review: a run decides `test` there where its state
        # read fails, and the hold's end decides `tested-before` before it reads the approval.
        ("a hold over a head whose test run has not ended, unapproved", event("labeled", HELD),
         state(labels=[HELD], review="REVIEW_REQUIRED"), head_runs((), (8, "in_progress", "test")), "held", "ci-ok", 8),
        ("a hold over a head whose tested-before run has not ended, unapproved", event("labeled", HELD),
         state(labels=[HELD], review="REVIEW_REQUIRED"), head_runs((), (8, "in_progress", "tested-before")), "held",
         "ci-ok", 8),
        # A run that cannot post a plain pass needs no failing ci-ok of its own: one would stay the
        # head's verdict after the hold ends wherever the hold's end posts under a name of its own.
        ("a hold over a head whose unapproved run has not ended", event("labeled", HELD),
         state(labels=[HELD], review="REVIEW_REQUIRED"), head_runs((), (8, "in_progress", "unapproved")), "held",
         NOT_TESTED["held"], None),
        ("a hold over a head whose draft run has not ended", event("labeled", HELD), state(labels=[HELD]),
         head_runs((), (8, "in_progress", "draft")), "held", NOT_TESTED["held"], None),
        # An unknown decision counts at any review state: a run can still decide `test` on an
        # unapproved head, since decide_run tests where it cannot read the state, before it reads
        # the approval, and the approval's workflow starts no re-run under a hold.
        ("a hold over a head whose run has not decided, approved", event("labeled", HELD), state(labels=[HELD]),
         head_runs((), (8, "in_progress", None)), "held", "ci-ok", 8),
        ("a hold over a head whose run has not decided, unapproved", event("labeled", HELD),
         state(labels=[HELD], review="REVIEW_REQUIRED"), head_runs((), (8, "in_progress", None)), "held", "ci-ok", 8),
        ("a hold over a head whose run's record could not be read", event("labeled", HELD),
         state(labels=[HELD], review="CHANGES_REQUESTED"), head_runs((), (8, "in_progress", None)), "held", "ci-ok", 8),
        ("a hold the event's copy does not show", event(), state(labels=[HELD]), head_runs([(7, "success")]), "held",
         "ci-ok", 7),
        ("a hold that ended after the event", event(copied=[HELD]), state(), NONE, "test", "ci-ok", None),
        ("no approving review", event(), state(review="REVIEW_REQUIRED"), NONE, "unapproved", NOT_TESTED["unapproved"],
         None),
        ("changes requested", event(), state(review="CHANGES_REQUESTED"), NONE, "unapproved", NOT_TESTED["unapproved"],
         None),
        ("no review decision at all", event(), state(review=None), NONE, "unapproved", NOT_TESTED["unapproved"], None),
        # A push run decides from the verdict of its head's newest other run that decided `test`,
        # before the approval, as the hold's end does. A run cancelled, or with no verdict, did not
        # do the work. A re-run attempt's own run is no other run (pr-state.sh lists the head's
        # runs but itself), so its earlier attempt's verdict alone tests again.
        ("a push run where another run passed", event(), state(), head_runs([(7, "success")], (7, "completed", "test")),
         "tested-before", "ci-ok", 7),
        ("a push run where another run failed", event("reopened"), state(),
         head_runs([(7, "failure")], (7, "completed", "test")), "tested-before", "ci-ok (run 7 tested this head)", 7),
        ("a push run where the newest test failed after an older one passed", event(), state(),
         head_runs([(5, "success"), (7, "failure")], (5, "completed", "test"), (7, "completed", "test")),
         "tested-before", "ci-ok (run 7 tested this head)", 7),
        ("a push run where another run tests", event("ready_for_review"), state(),
         head_runs((), (8, "in_progress", "test")), "testing-now", "ci-ok (run 8 tests this head)", 8),
        ("a push run where another run was cancelled", event(), state(),
         head_runs([(7, "cancelled")], (7, "completed", "test")), "test", "ci-ok", None),
        ("a push run whose head's runs could not be read", event(), state(), UNREAD, "test", "ci-ok", None),
        ("a re-run of a run whose ci-ok failed", event(), state(), head_runs([(7, "failure")]), "test", "ci-ok", None),
        ("a re-run of a run whose ci-ok passed", event(), state(), head_runs([(7, "success")]), "test", "ci-ok", None),
        ("a push run where another run passed, unapproved", event(), state(review="REVIEW_REQUIRED"),
         head_runs([(7, "success")], (7, "completed", "test")), "tested-before", "ci-ok", 7),
        ("a push run where another run failed, unapproved", event(), state(review="REVIEW_REQUIRED"),
         head_runs([(7, "failure")], (7, "completed", "test")), "tested-before", "ci-ok (run 7 tested this head)", 7),
        ("a push run where another run was cancelled, unapproved", event(), state(review="REVIEW_REQUIRED"),
         head_runs([(7, "cancelled")], (7, "completed", "test")), "unapproved", NOT_TESTED["unapproved"], None),
        ("the hold's label added", event("labeled", HELD), state(labels=[HELD]), NONE, "held", NOT_TESTED["held"], None),
        ("the hold's label added and gone already", event("labeled", HELD), state(), NONE, "test", "ci-ok", None),
        ("the hold's end at a head that passed", event("unlabeled", HELD, copied=[HELD]), state(),
         head_runs([(7, "success")]), "tested-before", "ci-ok", 7),
        ("the hold's end after its own failed ci-ok over a pass", event("unlabeled", HELD), state(),
         head_runs([(7, "success"), (9, "failure")], (9, "completed", "held")), "tested-before", "ci-ok", 7),
        ("a hold after a re-posted pass whose test then failed", event("unlabeled", HELD), state(),
         head_runs([(7, "failure"), (9, "success")], (7, "completed", "test"), (9, "completed", "tested-before")),
         "test", "ci-ok", None),
        ("the hold's end where a newer test failed", event("unlabeled", HELD), state(),
         head_runs([(7, "success"), (9, "failure")], (9, "completed", "test")), "test", "ci-ok", None),
        ("the hold's end where attempt 2 failed after attempt 1 passed", event("unlabeled", HELD), state(),
         head_runs([(7, "failure")], (7, "completed", "test")), "test", "ci-ok", None),
        ("the hold's end at a head another run tests", event("unlabeled", HELD), state(),
         head_runs((), (8, "in_progress", "test")), "testing-now", "ci-ok (run 8 tests this head)", 8),
        ("the hold's end beside a run that tests nothing", event("unlabeled", HELD), state(),
         head_runs((), (8, "in_progress", "unapproved"), (9, "completed", "test")), "test", "ci-ok", None),
        ("the hold's end at a head whose test run the hold cancelled", event("unlabeled", HELD), state(),
         head_runs((), (8, "in_progress", "test"), (9, "completed", "held")), "test", "ci-ok", None),
        ("the hold's end with no approval", event("unlabeled", HELD), state(review="REVIEW_REQUIRED"), NONE,
         "unapproved", NOT_TESTED["unapproved"], None),
        ("the hold's end where the head's runs could not be read", event("unlabeled", HELD), state(), UNREAD,
         "test", "ci-ok", None),
        ("the hold's end at an older head", event("unlabeled", HELD), state(head=NEW_HEAD),
         head_runs([(7, "success")]), "stale", "ci-ok", None),
    ]

    def run_decide(self, payload, read, runs=None, program=GATE):
        directory = Path(tempfile.mkdtemp(prefix="gate-decide-"))
        self.addCleanup(shutil.rmtree, directory, ignore_errors=True)
        (directory / "event.json").write_text(json.dumps(payload))
        (directory / "pr-state.json").write_text(json.dumps(read))
        if runs is not None:
            (directory / "head-runs.json").write_text(json.dumps(runs))
        output = directory / "output"
        result = subprocess.run([sys.executable, str(program), "decide", "--event", str(directory / "event.json"),
                                 "--state", str(directory / "pr-state.json"), "--head-runs", str(directory / "head-runs.json"),
                                 "--out", str(directory / "record")],
                                env={**os.environ, "GITHUB_OUTPUT": str(output), "GITHUB_RUN_ID": RUN_ID,
                                     "GITHUB_RUN_ATTEMPT": "2", "GITHUB_STEP_SUMMARY": str(directory / "summary")},
                                capture_output=True, text=True)
        record = json.loads((directory / "record/gate.json").read_text()) if result.returncode == 0 else None
        lines = dict(line.split("=", 1) for line in output.read_text().splitlines()) if output.exists() else {}
        return result, record, lines

    def decisions(self, program=GATE):
        made = {}
        for name, payload, read, runs, *_ in self.ROWS:
            result, record, _ = self.run_decide(payload, read, runs, program)
            made[name] = (record["decision"], record["check"], record["run"]) if record else ("refused", result.stderr[-200:])
        return made

    def test_each_row_decides_as_the_table_says(self):
        self.assertEqual(self.decisions(), {row[0]: tuple(row[4:]) for row in self.ROWS})

    def test_the_outputs_and_record(self):
        result, record, lines = self.run_decide(event(), state(review="REVIEW_REQUIRED"), NONE)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual((lines["decision"], lines["tests"], lines["check"], lines["head"], lines["run"]),
                         ("unapproved", "none", NOT_TESTED["unapproved"], EVENT_HEAD, ""))
        self.assertEqual((record["kind"], record["read"], record["run_id"], record["run_attempt"]), ("push", True, RUN_ID, "2"))
        result, record, lines = self.run_decide(event(), state(), NONE)
        self.assertEqual((lines["decision"], lines["tests"], lines["check"]), ("test", "", "ci-ok"))
        # A push run whose read of the head's runs failed tests, and its log says why.
        result, record, lines = self.run_decide(event(), state(), UNREAD)
        self.assertEqual(lines["decision"], "test")
        self.assertIn("gate: the head's other runs could not be read (GitHub did not answer)", result.stderr)
        result, record, lines = self.run_decide(event(), UNREAD)
        self.assertIs(record["read"], False)

    def test_the_log_line_is_the_whole_record_and_comes_first(self):
        # GitHub deletes a re-run job's artifacts of the attempt before and keeps each attempt's
        # log, so each attempt's record is its one `gate-record:` line: every field of gate.json,
        # printed before anything that can fail. An --out that cannot be written still logs it.
        result, record, _ = self.run_decide(event(), state(labels=[HELD]), head_runs([(7, "success")]))
        logged = [line for line in result.stderr.splitlines() if line.startswith("gate-record: ")]
        self.assertEqual(len(logged), 1, result.stderr)
        self.assertEqual(json.loads(logged[0].removeprefix("gate-record: ")), record)
        blocked = Path(tempfile.mkdtemp(prefix="gate-blocked-")) / "file"
        blocked.write_text("")
        directory = Path(tempfile.mkdtemp(prefix="gate-decide-"))
        (directory / "event.json").write_text(json.dumps(event()))
        (directory / "pr-state.json").write_text(json.dumps(state()))
        (directory / "head-runs.json").write_text(json.dumps(NONE))
        failed = subprocess.run([sys.executable, str(GATE), "decide", "--event", str(directory / "event.json"), "--state",
                                 str(directory / "pr-state.json"), "--head-runs", str(directory / "head-runs.json"),
                                 "--out", str(blocked / "record")], capture_output=True, text=True)
        self.assertNotEqual(failed.returncode, 0)
        self.assertIn('gate-record: {"check":"ci-ok","decision":"test"', failed.stderr)

    def read_log(self, text, run_id=RUN_ID, attempt="2"):
        log = Path(tempfile.mkdtemp(prefix="gate-log-")) / "gate.log"
        log.write_text(text)
        return subprocess.run([sys.executable, str(GATE), "record", "--log", str(log), "--run-id", run_id,
                               "--run-attempt", attempt], capture_output=True, text=True)

    def test_an_attempts_record_is_read_from_its_one_log_line(self):
        # The record a real decide prints, inside a log as GitHub serves it (each line led by a
        # timestamp), reads back whole; a missing, a second, a malformed and another run's or
        # attempt's line are UNREAD, never a decision.
        result, record, _ = self.run_decide(event(), state(review="REVIEW_REQUIRED"), NONE)
        line = next(line for line in result.stderr.splitlines() if line.startswith("gate-record: "))
        stamp = "2026-12-17T13:49:53.1710565Z "
        log = f"{stamp}##[group]Run .github/scripts/ci-targets/gate.sh\n{stamp}{line}\n{stamp}gate: unapproved: ...\n"
        read = self.read_log(log)
        self.assertEqual(read.returncode, 0, read.stderr)
        self.assertEqual(json.loads(read.stdout), record)
        other = line.replace(f'"run_id":"{RUN_ID}"', '"run_id":"46000000002"')
        self.assertNotEqual(other, line)
        for name, text, attempt, want in (
                ("missing", f"{stamp}gate: unapproved: ...\n", "2", "holds no gate-record: line"),
                ("duplicate", log + f"{stamp}{line}\n", "2", "holds 2 gate-record: lines, not one"),
                ("malformed", f"{stamp}gate-record: {{\"decision\": \n", "2", "is no JSON"),
                ("not a record", f"{stamp}gate-record: {{\"decision\": \"test\"}}\n", "2", "is no gate record"),
                ("another run", f"{stamp}{other}\n", "2", "names run 46000000002 attempt 2"),
                ("another attempt", log, "1", f"names run {RUN_ID} attempt 2")):
            with self.subTest(name):
                read = self.read_log(text, attempt=attempt)
                self.assertEqual(read.returncode, 1, read.stdout)
                self.assertIn("::error::UNREAD: ", read.stderr)
                self.assertIn(want, read.stderr)
        # The control: a reader that took the first of two lines reads the duplicate as a decision.
        loose = planted('    if len(lines) > 1:\n', '    if False:\n')
        log_path = Path(tempfile.mkdtemp(prefix="gate-log-")) / "gate.log"
        log_path.write_text(log + f"{stamp}{line}\n")
        self.assertEqual(subprocess.run([sys.executable, str(loose), "record", "--log", str(log_path), "--run-id", RUN_ID,
                                         "--run-attempt", "2"], capture_output=True, text=True).returncode, 0)

    def test_what_the_gate_refuses(self):
        for why, payload, read, runs in (
                ("another label's event", event("labeled", "ci:extra"), state(), None),
                ("a closed event", event("closed"), state(), None),
                ("a state of no known shape", event(), {"head": "nope"}, None),
                ("a label run whose head runs are missing", event("unlabeled", HELD), state(), None),
                ("a hold whose head runs are missing", event(), state(labels=[HELD]), None),
                ("head runs of the old shape", event("unlabeled", HELD), state(), {"passed": [7], "runs": []})):
            with self.subTest(why=why):
                result, _, _ = self.run_decide(payload, read, runs)
                self.assertEqual(result.returncode, 1, result.stderr)
                self.assertIn("::error::", result.stderr)

    def test_each_planted_fault_is_caught_by_its_row(self):
        want = {row[0]: tuple(row[4:]) for row in self.ROWS}
        for *pairs, row in (
                ("    if draft:\n", "    if False:\n", "a draft's run"),
                ("    if head != event_head:\n", "    if False:\n", "a push run of an older head"),
                ('    if HELD_LABEL in state["labels"]:\n        passed', '    if False:\n        passed',
                 "a hold the event's copy does not show"),
                ('        if passed or going or head_runs.get("unread"):\n', "        if True:\n",
                 "a hold over a head with no pass"),
                ('        if passed or going or head_runs.get("unread"):\n', "        if passed or going:\n",
                 "a hold whose head's verdicts could not be read"),
                ("        going = could_pass(head_runs, state)\n", "        going = []\n",
                 "a hold over a head whose test run has not ended"),
                # The line before the fix: every unfinished run counted, whatever it decided.
                ('            and (run["decision"] in CAN_PASS or run["decision"] is None)]',
                 "            ]", "a hold over a head whose unapproved run has not ended"),
                ('and (run["decision"] in CAN_PASS or run["decision"] is None)]', "and True]",
                 "a hold over a head whose draft run has not ended"),
                # The rule before W-1: an undecided run counted only while an approving review stood.
                ('run["decision"] is None)]', 'run["decision"] is None and state["review_decision"] == APPROVED)]',
                 "a hold over a head whose run has not decided, unapproved"),
                ('run["decision"] in CAN_PASS or run["decision"] is None)]',
                 'run["decision"] in CAN_PASS)]', "a hold over a head whose run has not decided, approved"),
                ('CAN_PASS = ("test", "tested-before")', 'CAN_PASS = ("test",)',
                 "a hold over a head whose tested-before run has not ended"),
                # W1d3: a test or tested-before run counts only while an approving review stands.
                ('    return [run["id"] for run in head_runs["runs"] if run["status"] != "completed"\n',
                 '    return [run["id"] for run in head_runs["runs"] if run["status"] != "completed" and (run["decision"] '
                 'not in CAN_PASS or state["review_decision"] == APPROVED)\n',
                 "a hold over a head whose test run has not ended, unapproved"),
                ('    return [run["id"] for run in head_runs["runs"] if run["status"] != "completed"\n',
                 '    return [run["id"] for run in head_runs["runs"] if run["status"] != "completed" and (run["decision"] '
                 'not in CAN_PASS or state["review_decision"] == APPROVED)\n',
                 "a hold over a head whose tested-before run has not ended, unapproved"),
                ('    if state["review_decision"] != APPROVED:\n        return ("unapproved"',
                 '    if False:\n        return ("unapproved"', "no approving review"),
                # A push run that reads no other run of its head tests it again.
                ('    if not draft and not state.get("unread"):\n',
                 '    if not draft and not state.get("unread") and (kind == "held-label" or HELD_LABEL in state["labels"]):\n',
                 "a push run where another run passed"),
                ('f"ci-ok (run {earlier[0]} tested this head)"', "CHECK", "a push run where another run failed"),
                ('key=lambda run: run["id"])\n', 'key=lambda run: -run["id"])\n',
                 "a push run where the newest test failed after an older one passed"),
                ('    testing = [run["id"] for run in live_tests(head_runs) if run["status"] != "completed"]',
                 '    testing = [run["id"] for run in live_tests(head_runs) if run["status"] != "completed" and kind != "push"]',
                 "a push run where another run tests"),
                ('conclusion in ("success", "failure")', "conclusion is not None", "a push run where another run was cancelled"),
                ('conclusion in ("success", "failure")', "conclusion is not None",
                 "a push run where another run was cancelled, unapproved"),
                ('        return {**NO_RUNS, "unread": True}', '        raise Refusal("unread")',
                 "a push run whose head's runs could not be read"),
                # A push branch that reads the head's newest verdict, its own earlier attempt's among them.
                ("        earlier = tested_verdict(head_runs)\n", '        earlier = (lambda v: v and (v[-1]["run"], '
                 'v[-1]["conclusion"]))(sorted(head_runs["verdicts"], key=lambda v: v["run"]))\n',
                 "a re-run of a run whose ci-ok failed"),
                ("        earlier = tested_verdict(head_runs)\n", '        earlier = (lambda v: v and (v[-1]["run"], '
                 'v[-1]["conclusion"]))(sorted(head_runs["verdicts"], key=lambda v: v["run"]))\n',
                 "a re-run of a run whose ci-ok passed"),
                ("    else:\n        earlier = tested_verdict(head_runs)\n",
                 '    elif state["review_decision"] == APPROVED:\n        earlier = tested_verdict(head_runs)\n',
                 "a push run where another run passed, unapproved"),
                ("    else:\n        earlier = tested_verdict(head_runs)\n",
                 '    elif state["review_decision"] == APPROVED:\n        earlier = tested_verdict(head_runs)\n',
                 "a push run where another run failed, unapproved"),
                ("if verdict[\"run\"] not in not_a_test", "if True",
                 "the hold's end after its own failed ci-ok over a pass"),
                ('NOT_A_TEST = ("held", "stale", "tested-before")', 'NOT_A_TEST = ("held", "stale")',
                 "a hold after a re-posted pass whose test then failed"),
                ('    if verdicts and verdicts[-1]["conclusion"] == "success":',
                 '    if any(verdict["conclusion"] == "success" for verdict in verdicts):',
                 "the hold's end where a newer test failed"),
                ('    testing = [run["id"] for run in live_tests(head_runs) if run["status"] != "completed"]',
                 '    testing = [run["id"] for run in head_runs["runs"] if run["status"] != "completed"]',
                 "the hold's end beside a run that tests nothing"),
                ('if run["decision"] == "test" and run["id"] > held)', 'if run["decision"] == "test")',
                 "the hold's end at a head whose test run the hold cancelled"),
                ('        return ("test", CHECK, event_head, None, f"the pull request\'s state could not be read',
                 '        return ("held", CHECK, event_head, None, f"the pull request\'s state could not be read',
                 "a state that could not be read")):
            with self.subTest(row=row):
                self.assertNotEqual(self.decisions(planted(*pairs))[row], want[row], row)


class Approved(unittest.TestCase):
    ROWS = [
        ("a state that could not be read", UNREAD, NONE, "fail", None),
        ("head runs that could not be read", state(), UNREAD, "fail", None),
        ("a draft", state(draft=True), NONE, "none", None),
        ("a closed pull request", state(open_state="CLOSED"), NONE, "none", None),
        ("a hold", state(labels=[HELD]), head_runs((), (5, "completed", "unapproved")), "none", None),
        ("no approving review", state(review="REVIEW_REQUIRED"), head_runs((), (5, "completed", "unapproved")),
         "none", None),
        ("a head whose ci-ok passed", state(), head_runs([(4, "success")], (5, "completed", "unapproved")), "none", None),
        ("a head a run tested and failed", state(),
         head_runs([(5, "failure")], (5, "completed", "test"), (6, "completed", "unapproved")), "none", None),
        ("a head a run tests now", state(), head_runs((), (5, "in_progress", "test")), "none", None),
        ("a head whose test run a hold cancelled", state(),
         head_runs((), (5, "in_progress", "test"), (6, "completed", "held")), "rerun", 6),
        ("a run of the head that has not decided", state(),
         head_runs((), (5, "completed", "unapproved"), (6, "queued", None)), "wait", 6),
        ("a gated run that has not ended", state(), head_runs((), (5, "in_progress", "unapproved")), "cancel-rerun", 5),
        ("the newest gated run", state(),
         head_runs((), (5, "completed", "unapproved"), (6, "completed", "held"), (7, "completed", None)), "rerun", 6),
        ("a draft's run alone", state(), head_runs((), (5, "completed", "draft")), "none", None),
        ("no run that decided", state(), head_runs((), (5, "completed", None)), "none", None),
    ]

    def answers(self, program=GATE):
        made = {}
        with tempfile.TemporaryDirectory(prefix="gate-approved-") as directory:
            for name, read, runs, _, _ in self.ROWS:
                (Path(directory) / "state.json").write_text(json.dumps(read))
                (Path(directory) / "runs.json").write_text(json.dumps(runs))
                result = subprocess.run([sys.executable, str(program), "approved", "--state", f"{directory}/state.json",
                                         "--head-runs", f"{directory}/runs.json"], capture_output=True, text=True)
                self.assertEqual(result.returncode, 0, result.stderr)
                answer = json.loads(result.stdout)
                made[name] = (answer["action"], answer["run"])
        return made

    def test_each_row(self):
        self.assertEqual(self.answers(), {name: (action, run) for name, _, _, action, run in self.ROWS})

    def test_each_planted_fault_is_caught_by_its_row(self):
        want = {name: (action, run) for name, _, _, action, run in self.ROWS}
        for old, new, row in (
                ("    if tested:\n", "    if False:\n", "a head a run tested and failed"),
                ("    if passed:\n        return answer", "    if False:\n        return answer", "a head whose ci-ok passed"),
                ("    if pending:\n", "    if False:\n", "a run of the head that has not decided"),
                ('    if HELD_LABEL in state["labels"]:\n        return answer', '    if False:\n        return answer', "a hold"),
                ('    if gated[0]["status"] != "completed":\n', "    if False:\n", "a gated run that has not ended"),
                ('RERUN = ("unapproved", "held")', 'RERUN = ("unapproved", "held", "draft")', "a draft's run alone")):
            with self.subTest(row=row):
                self.assertNotEqual(self.answers(planted(old, new))[row], want[row], row)


class Scripts(unittest.TestCase):
    def setUp(self):
        self.dir = Path(tempfile.mkdtemp(prefix="gate-scripts-"))
        self.addCleanup(shutil.rmtree, self.dir, ignore_errors=True)
        (self.dir / "bin").mkdir()
        shutil.copy(HERE / "fake-gh.py", self.dir / "bin/gh")
        (self.dir / "bin/gh").chmod(0o755)
        self.fake = self.dir / "fake"
        (self.fake / "artifacts").mkdir(parents=True)
        self.calls = self.dir / "calls"
        self.out = self.dir / "out"

    def answers(self, *, labels=("ci:extra",), review="APPROVED", runs=None, checks=None):
        pull = {"headRefOid": EVENT_HEAD, "isDraft": False, "state": "OPEN", "reviewDecision": review,
                "labels": {"totalCount": len(labels), "nodes": [{"name": name} for name in labels]}}
        (self.fake / "state.json").write_text(json.dumps({"data": {"repository": {"pullRequest": pull}}}))
        runs = runs if runs is not None else [
            {"id": int(RUN_ID), "head_sha": EVENT_HEAD, "status": "in_progress", "run_attempt": 1},
            {"id": 7, "head_sha": EVENT_HEAD, "status": "completed", "run_attempt": 1},
            {"id": 8, "head_sha": EVENT_HEAD, "status": "in_progress", "run_attempt": 2},
            {"id": 5, "head_sha": "a" * 40, "status": "in_progress", "run_attempt": 1},
            {"id": 46000000009, "head_sha": NEW_HEAD, "status": "queued", "run_attempt": 1}]
        mine = {"head_repository": {"full_name": "o/r"}, "pull_requests": [{"number": 42}]}
        (self.fake / "runs.json").write_text(json.dumps({"workflow_runs": [{**run, **mine} for run in runs] + [
            {"id": 99, "head_sha": "b" * 40, "status": "in_progress", "run_attempt": 1, **mine,
             "pull_requests": [{"number": 41}]},
            {"id": 98, "head_sha": EVENT_HEAD, "status": "in_progress", "run_attempt": 1,
             "head_repository": {"full_name": "fork/r"}, "pull_requests": [{"number": 42}]}]}))
        (self.fake / "checks.json").write_text(json.dumps({"check_runs": checks if checks is not None else [
            {"app": {"id": 15368}, "status": "completed", "conclusion": "success",
             "details_url": "https://github.com/o/r/actions/runs/7/job/70"},
            {"app": {"id": 15368}, "status": "completed", "conclusion": "failure",
             "details_url": "https://github.com/o/r/actions/runs/6/job/60"},
            {"app": {"id": 999}, "status": "completed", "conclusion": "success",
             "details_url": "https://github.com/o/r/actions/runs/8/job/80"},
            {"app": {"id": 15368}, "status": "in_progress", "conclusion": None,
             "details_url": "https://github.com/o/r/actions/runs/8/job/81"}]}))

    def gate_artifact(self, run, attempt, decision):
        """The ci-gate-<attempt> artifact of a run's attempt, holding its gate.json."""
        record = self.fake / "artifacts" / str(run) / f"ci-gate-{attempt}"
        record.mkdir(parents=True, exist_ok=True)
        (record / "gate.json").write_text(json.dumps({"run_id": str(run), "run_attempt": str(attempt), "decision": decision}))

    def env(self, payload=None, **extra):
        (self.dir / "event.json").write_text(json.dumps(payload or event()))
        return {**os.environ, "PATH": f"{self.dir / 'bin'}:{os.environ['PATH']}", "FAKE_DIR": str(self.fake),
                "FAKE_CALLS": str(self.calls), "GH_TOKEN": "t", "GITHUB_REPOSITORY": "o/r", "GH_RETRY_SECONDS": "0",
                "GITHUB_EVENT_PATH": str(self.dir / "event.json"), "GITHUB_RUN_ID": RUN_ID, "RUNNER_TEMP": str(self.dir),
                "GITHUB_SERVER_URL": "https://github.com", "TMPDIR": str(self.dir), **extra}

    def script(self, name, *args, payload=None, **extra):
        if self.calls.exists():
            self.calls.unlink()
        return subprocess.run(["bash", str(HERE / name), *args], env=self.env(payload, **extra),
                              capture_output=True, text=True)

    def made(self):
        """The calls the scripts made, the rate-limit probes of gh-read.sh left out."""
        return [line for line in self.calls.read_text().splitlines() if line != "api rate_limit"] if self.calls.exists() else []

    def test_a_push_run_reads_the_state_and_the_runs_in_two_calls(self):
        self.answers()
        result = self.script("pr-state.sh", str(self.out))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(json.loads((self.out / "pr-state.json").read_text()),
                         {"head": EVENT_HEAD, "draft": False, "state": "OPEN", "review_decision": "APPROVED",
                          "labels": ["ci:extra"]})
        # This pull request's runs of this repository alone: not run 99 (another pull request) nor 98 (a fork).
        self.assertEqual([run["id"] for run in json.loads((self.out / "runs.json").read_text())],
                         [int(RUN_ID), 7, 8, 5, 46000000009])
        self.assertEqual(len(self.made()), 2, self.made())
        self.assertIn("branch=feature%2Fx", self.made()[1])
        self.assertFalse((self.out / "head-runs.json").exists())
        # With --head-runs, as gate.sh runs it on each run: a head no other run of the pull request
        # has costs no further read, and has no verdict and no run.
        shutil.rmtree(self.out)
        self.answers(runs=[{"id": int(RUN_ID), "head_sha": EVENT_HEAD, "status": "in_progress", "run_attempt": 1},
                           {"id": 5, "head_sha": "a" * 40, "status": "in_progress", "run_attempt": 1}])
        result = self.script("pr-state.sh", "--head-runs", str(self.out))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(len(self.made()), 2, self.made())
        self.assertEqual(json.loads((self.out / "head-runs.json").read_text()), {"verdicts": [], "runs": []})

    def test_a_label_run_and_a_hold_read_the_heads_verdicts_and_runs(self):
        for name, args, labels in (("label run", ["--head-runs"], ()), ("hold", [], (HELD,))):
            with self.subTest(case=name):
                shutil.rmtree(self.out, ignore_errors=True)
                self.answers(labels=labels)
                self.gate_artifact(7, 1, "test")
                self.gate_artifact(8, 1, "test")  # an earlier attempt's record: run 8 runs attempt 2
                result = self.script("pr-state.sh", *args, str(self.out))
                self.assertEqual(result.returncode, 0, result.stderr)
                # The newest attempt's plain ci-ok verdicts of this pull request's runs, by the Actions
                # App and completed: run 7's; not run 6 (not this pull request's) nor run 8's.
                self.assertEqual(json.loads((self.out / "head-runs.json").read_text()), {
                    "verdicts": [{"run": 7, "conclusion": "success"}],
                    "runs": [{"id": 7, "status": "completed", "decision": "test"},
                             {"id": 8, "status": "in_progress", "decision": None}]})
                checks = [call for call in self.made() if "check-runs" in call]
                self.assertEqual(len(checks), 1)
                self.assertIn("filter=latest", checks[0])
                self.assertEqual([call.split()[2] for call in self.made() if call.startswith("run download")], ["7", "8"])
        # A completed run's decision is kept: a second read downloads only the running one's.
        self.script("pr-state.sh", "--head-runs", str(self.out))
        self.assertEqual([call.split()[2] for call in self.made() if call.startswith("run download")], ["8"])

    def test_a_re_run_reads_its_current_attempts_record(self):
        # The approval's re-run is a second attempt of the same run, whose gate uploads ci-gate-2:
        # the head's runs read the current attempt's record alone, never attempt 1's.
        for status, records, want in (("completed", [(1, "unapproved"), (2, "test")], "test"),
                                      ("in_progress", [(1, "unapproved")], None)):
            with self.subTest(status=status):
                shutil.rmtree(self.out, ignore_errors=True)
                shutil.rmtree(self.fake / "artifacts", ignore_errors=True)
                self.answers(runs=[{"id": int(RUN_ID), "head_sha": EVENT_HEAD, "status": "in_progress", "run_attempt": 1},
                                   {"id": 7, "head_sha": EVENT_HEAD, "status": status, "run_attempt": 2}], checks=[])
                for attempt, decision in records:
                    self.gate_artifact(7, attempt, decision)
                result = self.script("pr-state.sh", "--head-runs", str(self.out))
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(json.loads((self.out / "head-runs.json").read_text())["runs"],
                                 [{"id": 7, "status": status, "decision": want}])
                self.assertEqual([call.split()[call.split().index("--name") + 1] for call in self.made()
                                  if call.startswith("run download")], ["ci-gate-2"])

    def test_a_read_that_fails_or_answers_less_is_unread(self):
        self.answers()
        (self.fake / "state.json").write_text(json.dumps({"data": {"repository": {"pullRequest": {
            "headRefOid": EVENT_HEAD, "isDraft": False, "state": "OPEN", "reviewDecision": None,
            "labels": {"totalCount": 101, "nodes": [{"name": "x"}]}}}}}))
        result = self.script("pr-state.sh", "--head-runs", str(self.out))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIs(json.loads((self.out / "pr-state.json").read_text())["unread"], True)
        self.assertIs(json.loads((self.out / "head-runs.json").read_text())["unread"], True)
        self.answers()
        (self.fake / "fail-runs.json").write_text("HTTP 502\n")
        result = self.script("pr-state.sh", str(self.out))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIs(json.loads((self.out / "runs.json").read_text())["unread"], True)
        self.assertIn("::warning::pr-state.sh: runs.json", result.stderr)

    def cancel(self, decision, kind, head=EVENT_HEAD, read=True):
        self.out.mkdir(exist_ok=True)
        (self.out / "gate.json").write_text(json.dumps({"decision": decision, "kind": kind, "head": head, "read": read}))
        result = self.script("cancel-runs.sh", str(self.out), str(self.out / "gate.json"))
        self.assertEqual(result.returncode, 0, result.stderr)
        return sorted(call.split()[3].split("/")[-2] for call in self.made() if call.startswith("api -X POST"))

    def test_the_cancel_stops_only_this_pull_requests_older_runs_the_decision_replaces(self):
        self.answers()
        self.assertEqual(self.script("pr-state.sh", str(self.out)).returncode, 0)
        # A push run, a draft's too, cancels the older head's run: never its own, the head's others,
        # a newer run (46000000009, of a newer head GitHub listed between the reads), another pull
        # request's or a fork's.
        self.assertEqual(self.cancel("test", "push"), ["5"])
        self.assertEqual(self.cancel("draft", "push"), ["5"])
        self.assertEqual(self.cancel("unapproved", "push"), ["5"])
        # A hold cancels the head's older runs too; a label run that is no hold cancels nothing.
        self.assertEqual(self.cancel("held", "push"), ["5", "8"])
        self.assertEqual(self.cancel("held", "held-label"), ["8"])
        self.assertEqual(self.cancel("test", "held-label"), [])
        # An older head's run, and a run whose state could not be read, cancel nothing.
        self.assertEqual(self.cancel("stale", "push", head=NEW_HEAD), [])
        self.assertEqual(self.cancel("test", "push", read=False), [])
        # A run that ended in between, and a fork's token, are notices.
        (self.fake / "post-5-cancel.txt").write_text("gh: Cannot cancel a workflow run that is completed. (HTTP 409)\n")
        self.cancel("test", "push")
        (self.fake / "post-5-cancel.txt").write_text("gh: Resource not accessible by integration (HTTP 403)\n")
        self.assertEqual(self.cancel("test", "push"), ["5"])
        # A run of a head marked ready also cancels the head's older run whose gate decided `draft`,
        # which tests nothing; a draft's own run and a label run do not.
        self.gate_artifact(8, 2, "draft")
        self.assertEqual(self.script("pr-state.sh", "--head-runs", str(self.out)).returncode, 0)
        self.assertEqual(self.cancel("unapproved", "push"), ["5", "8"])
        self.assertEqual(self.cancel("tested-before", "push"), ["5", "8"])
        self.assertEqual(self.cancel("draft", "push"), ["5"])
        self.assertEqual(self.cancel("tested-before", "held-label"), [])

    def test_the_cancel_rule_is_what_keeps_the_newer_run(self):
        self.answers()
        self.assertEqual(self.script("pr-state.sh", str(self.out)).returncode, 0)
        text = (HERE / "cancel-runs.sh").read_text()
        self.assertEqual(text.count(".id < $self)"), 1)
        planted_dir = Path(tempfile.mkdtemp(prefix="cancel-planted-"))
        self.addCleanup(shutil.rmtree, planted_dir, ignore_errors=True)
        (planted_dir / "ci-targets").mkdir()
        shutil.copy(HERE.parent / "gh-read.sh", planted_dir / "gh-read.sh")
        (planted_dir / "ci-targets/cancel-runs.sh").write_text(text.replace(".id < $self)", ".id != $self)"))
        self.out.mkdir(exist_ok=True)
        (self.out / "gate.json").write_text(json.dumps({"decision": "test", "kind": "push", "head": EVENT_HEAD, "read": True}))
        if self.calls.exists():
            self.calls.unlink()
        result = subprocess.run(["bash", str(planted_dir / "ci-targets/cancel-runs.sh"), str(self.out), str(self.out / "gate.json")],
                                env=self.env(), capture_output=True, text=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("46000000009", [call.split()[3].split("/")[-2] for call in self.made() if call.startswith("api -X POST")])

    def test_gate_sh_reads_decides_and_cancels(self):
        self.answers(review="REVIEW_REQUIRED")
        output = self.dir / "output"
        result = self.script("gate.sh", GITHUB_OUTPUT=str(output))
        self.assertEqual(result.returncode, 0, result.stderr)
        lines = dict(line.split("=", 1) for line in output.read_text().splitlines())
        self.assertEqual((lines["decision"], lines["tests"], lines["check"]), ("unapproved", "none", NOT_TESTED["unapproved"]))
        self.assertEqual(json.loads((self.dir / "ci-gate-record/gate.json").read_text())["decision"], "unapproved")
        self.assertEqual([call.split()[3].split("/")[-2] for call in self.made() if call.startswith("api -X POST")], ["5"])
        # A draft's run decides draft and still cancels the older head's run.
        result = self.script("gate.sh", payload=event(draft=True), GITHUB_OUTPUT=str(output))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(json.loads((self.dir / "ci-gate-record/gate.json").read_text())["check"], NOT_TESTED["draft"])
        self.assertEqual([call.split()[3].split("/")[-2] for call in self.made() if call.startswith("api -X POST")], ["5"])
        # A push run reads its head's other runs: run 7 tested the head and passed, so this run
        # decides tested-before, before the approval; and it cancels run 8, whose gate decided draft.
        # The runs above kept run 7's missing record in pr-state.sh's cache, which this clears.
        shutil.rmtree(self.dir / "ci-gate")
        self.answers(review="REVIEW_REQUIRED")
        self.gate_artifact(7, 1, "test")
        self.gate_artifact(8, 2, "draft")
        result = self.script("gate.sh", GITHUB_OUTPUT=str(output))
        self.assertEqual(result.returncode, 0, result.stderr)
        record = json.loads((self.dir / "ci-gate-record/gate.json").read_text())
        self.assertEqual((record["decision"], record["check"], record["run"]), ("tested-before", "ci-ok", 7))
        self.assertEqual(sorted(call.split()[3].split("/")[-2] for call in self.made() if call.startswith("api -X POST")),
                         ["5", "8"])

    def test_a_re_run_attempt_tests_again(self):
        # A re-run attempt's gate lists the head's runs but its own, so neither its attempt before,
        # which decided test, nor that attempt's failed ci-ok makes it tested-before or testing-now.
        self.gate_artifact(101, 1, "unapproved")
        self.gate_artifact(102, 1, "test")
        runs = [(101, EVENT_HEAD, "completed"), (102, EVENT_HEAD, "in_progress")]
        decision, record, _ = self.gate_step(102, EVENT_HEAD, EVENT_HEAD, runs, checks=[(102, "failure")])
        self.assertEqual((decision, record["check"]), ("test", "ci-ok"))
        # The control: a pr-state.sh that lists the run itself reads its own test as another run's.
        copy_dir = Path(tempfile.mkdtemp(prefix="pr-state-planted-"))
        self.addCleanup(shutil.rmtree, copy_dir, ignore_errors=True)
        shutil.copytree(HERE, copy_dir / "ci-targets")
        shutil.copy(HERE.parent / "gh-read.sh", copy_dir / "gh-read.sh")
        text = (HERE / "pr-state.sh").read_text()
        self.assertEqual(text.count(" and .id != $self)"), 1)
        (copy_dir / "ci-targets/pr-state.sh").write_text(text.replace(" and .id != $self)", ")"))
        result = subprocess.run(["bash", str(copy_dir / "ci-targets/gate.sh")],
                                env=self.env(GITHUB_RUN_ID="102", GITHUB_OUTPUT=str(self.dir / "output")),
                                capture_output=True, text=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(json.loads((self.dir / "ci-gate-record/gate.json").read_text())["decision"], "testing-now")

    H1, H2 = "1" * 40, "2" * 40

    def gate_step(self, run_id, event_head, current, runs, *, labels=(), action="synchronize", label=None,
                  checks=(), review="APPROVED"):
        """One run's gate.sh over the stand-in gh: the pull request's head is `current` now, the
        event carries `event_head`, and runs (id, head, status) are this pull request's runs of
        ci.yaml. Returns the decision, the record and the runs it cancelled."""
        pull = {"headRefOid": current, "isDraft": False, "state": "OPEN", "reviewDecision": review,
                "labels": {"totalCount": len(labels), "nodes": [{"name": name} for name in labels]}}
        (self.fake / "state.json").write_text(json.dumps({"data": {"repository": {"pullRequest": pull}}}))
        mine = {"head_repository": {"full_name": "o/r"}, "pull_requests": [{"number": 42}], "run_attempt": 1}
        (self.fake / "runs.json").write_text(json.dumps({"workflow_runs": [
            {"id": run, "head_sha": head, "status": status, **mine} for run, head, status in runs]}))
        (self.fake / "checks.json").write_text(json.dumps({"check_runs": [
            {"app": {"id": 15368}, "status": "completed", "conclusion": conclusion,
             "details_url": f"https://github.com/o/r/actions/runs/{run}/job/1"} for run, conclusion in checks]}))
        payload = event(action, label)
        payload["pull_request"]["head"]["sha"] = event_head
        result = self.script("gate.sh", payload=payload, GITHUB_RUN_ID=str(run_id), GITHUB_OUTPUT=str(self.dir / "output"))
        self.assertEqual(result.returncode, 0, result.stderr)
        record = json.loads((self.dir / "ci-gate-record/gate.json").read_text())
        cancelled = sorted(int(call.split()[3].split("/")[-2]) for call in self.made() if call.startswith("api -X POST"))
        return record["decision"], record, cancelled

    def test_two_heads_in_either_order(self):
        H1, H2 = self.H1, self.H2
        # H1's run, then H2's: H2's run cancels H1's; H1's run, deciding late, is stale and cancels nothing.
        runs = [(101, H1, "in_progress"), (102, H2, "in_progress")]
        self.assertEqual(self.gate_step(102, H2, H2, runs)[::2], ("test", [101]))
        decision, record, cancelled = self.gate_step(101, H1, H2, runs)
        self.assertEqual((decision, record["head"], cancelled), ("stale", H2, []))
        self.assertEqual(json.loads((self.dir / "ci-gate/pr-state.json").read_text())["head"], H2)
        # H2's run, then a late run of H1 (a higher id): neither cancels the other, and H1's is stale.
        runs = [(201, H2, "in_progress"), (202, H1, "in_progress")]
        self.assertEqual(self.gate_step(201, H2, H2, runs)[::2], ("test", []))
        self.assertEqual(self.gate_step(202, H1, H2, runs)[::2], ("stale", []))

    def test_label_runs_crossed_with_a_change_of_head(self):
        H1, H2 = self.H1, self.H2
        # The hold's label run of H1 decides after H2 became the head: stale, no cancel.
        runs = [(300, H1, "in_progress"), (301, H1, "in_progress"), (302, H2, "in_progress")]
        self.assertEqual(self.gate_step(301, H1, H2, runs, labels=[HELD], action="labeled", label=HELD)[::2],
                         ("stale", []))
        # H2's push run under the hold: held, cancels H1's runs and H2's older one, never a newer run;
        # H2's older run 302 has not ended, so the plain ci-ok fails (its pass could still come).
        runs = [(300, H1, "in_progress"), (301, H1, "in_progress"), (302, H2, "in_progress"), (303, H2, "in_progress"),
                (304, H2, "queued")]
        decision, record, cancelled = self.gate_step(303, H2, H2, runs, labels=[HELD])
        self.assertEqual((decision, record["check"], record["run"], cancelled), ("held", "ci-ok", 302, [300, 301, 302]))
        # The hold's end at H2, whose ci-ok passed in run 305: the pass is re-posted, nothing cancelled.
        self.gate_artifact(305, 1, "test")
        runs = [(305, H2, "completed"), (306, H2, "in_progress")]
        decision, record, cancelled = self.gate_step(306, H2, H2, runs, action="unlabeled", label=HELD,
                                                     checks=[(305, "success")])
        self.assertEqual((decision, record["run"], cancelled), ("tested-before", 305, []))
        # A hold over H2 after run 305's pass fails the plain ci-ok, naming that pass.
        decision, record, cancelled = self.gate_step(307, H2, H2, runs + [(307, H2, "in_progress")], labels=[HELD],
                                                     action="labeled", label=HELD, checks=[(305, "success")])
        self.assertEqual((decision, record["check"], record["run"], cancelled), ("held", "ci-ok", 305, [306]))

    def test_a_graphql_failure_tests_in_full_and_cancels_nothing(self):
        runs = [(101, self.H1, "in_progress"), (102, EVENT_HEAD, "in_progress")]
        self.gate_step(102, EVENT_HEAD, EVENT_HEAD, runs)
        (self.fake / "fail-state.json").write_text("gh: HTTP 502: Bad Gateway\n")
        decision, record, cancelled = self.gate_step(102, EVENT_HEAD, EVENT_HEAD, runs)
        self.assertEqual((decision, record["read"], record["check"], cancelled), ("test", False, "ci-ok", []))
        lines = dict(line.split("=", 1) for line in (self.dir / "output").read_text().splitlines())
        self.assertEqual(lines["tests"], "")
        self.assertIs(json.loads((self.dir / "ci-gate/pr-state.json").read_text())["unread"], True)

    def test_gate_sh_without_its_cancel_is_caught(self):
        # The control for gate.sh's cancel: a copy without it cancels nothing on a push run.
        copy_dir = Path(tempfile.mkdtemp(prefix="gate-sh-planted-"))
        self.addCleanup(shutil.rmtree, copy_dir, ignore_errors=True)
        shutil.copytree(HERE, copy_dir / "ci-targets")
        shutil.copy(HERE.parent / "gh-read.sh", copy_dir / "gh-read.sh")
        text = (HERE / "gate.sh").read_text()
        self.assertEqual(text.count('"$script_dir/cancel-runs.sh"'), 1)
        (copy_dir / "ci-targets/gate.sh").write_text(
            "\n".join(line for line in text.splitlines() if "cancel-runs.sh\" \"$state\"" not in line) + "\n")
        runs = [(101, self.H1, "in_progress"), (102, EVENT_HEAD, "in_progress")]
        self.gate_step(102, EVENT_HEAD, EVENT_HEAD, runs)
        self.assertEqual(self.gate_step(102, EVENT_HEAD, EVENT_HEAD, runs)[2], [101])
        if self.calls.exists():
            self.calls.unlink()
        result = subprocess.run(["bash", str(copy_dir / "ci-targets/gate.sh")],
                                env=self.env(GITHUB_RUN_ID="102", GITHUB_OUTPUT=str(self.dir / "output")),
                                capture_output=True, text=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual([call for call in self.made() if call.startswith("api -X POST")], [])

    def approve(self, *, runs, checks=(), artifacts=(), **extra):
        self.answers(runs=runs, checks=list(checks))
        shutil.rmtree(self.fake / "artifacts")
        (self.fake / "artifacts").mkdir()
        for run, attempt, decision in artifacts:
            self.gate_artifact(run, attempt, decision)
        result = self.script("start-approved-tests.sh", payload={
            "action": "submitted", "review": {"state": "approved"},
            "pull_request": {"number": 42, "head": {"sha": EVENT_HEAD, "ref": "feature/x"}}},
            WAIT_MINUTES="0", WAIT_SECONDS="0", END_SECONDS="0", **extra)
        writes = [tuple(call.split()[3].split("/")[-2:]) for call in self.made() if call.startswith("api -X POST")]
        return result, writes

    def test_an_approval_re_runs_the_heads_run_that_tested_nothing(self):
        done = {"id": 7, "head_sha": EVENT_HEAD, "status": "completed", "run_attempt": 1}
        result, writes = self.approve(runs=[done], artifacts=[(7, 1, "unapproved")])
        self.assertEqual((result.returncode, writes), (0, [("7", "rerun")]), result.stdout + result.stderr)
        self.assertIn("re-ran run 7", result.stdout)
        # A gated run that has not ended is cancelled, read until it ends, then re-run.
        going = {**done, "status": "in_progress"}
        (self.fake / "status-7").write_text("in_progress completed")
        self.answers(runs=[going], checks=[])
        self.gate_artifact(7, 1, "unapproved")
        result = self.script("start-approved-tests.sh", payload={"action": "submitted", "review": {"state": "approved"},
                             "pull_request": {"number": 42, "head": {"sha": EVENT_HEAD, "ref": "feature/x"}}},
                             WAIT_MINUTES="0", WAIT_SECONDS="0", END_SECONDS="60")
        writes = [tuple(call.split()[3].split("/")[-2:]) for call in self.made() if call.startswith("api -X POST")]
        self.assertEqual((result.returncode, writes), (0, [("7", "cancel"), ("7", "rerun")]), result.stdout + result.stderr)
        # A head a run tested re-runs nothing.
        result, writes = self.approve(runs=[done], artifacts=[(7, 1, "test")])
        self.assertEqual((result.returncode, writes), (0, []))
        # A run that has not decided is waited for, then the job fails and says to re-run it.
        result, writes = self.approve(runs=[{**done, "status": "queued"}])
        self.assertEqual((result.returncode, writes), (1, []))
        self.assertIn("still waiting after 0 minutes", result.stdout)
        self.assertIn("re-run this job", result.stdout)
        # The control: a refused re-run fails the job.
        (self.fake / "post-7-rerun.txt").write_text("gh: Resource not accessible by integration (HTTP 403)\n")
        result, writes = self.approve(runs=[done], artifacts=[(7, 1, "unapproved")])
        self.assertEqual(result.returncode, 1)
        self.assertIn("was not sent rerun", result.stdout)


unittest.main(argv=[sys.argv[0]], verbosity=2)
PY
