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
# The scripts: two reads on a push run, the head's verdicts and runs on a label run or under a
# hold; the cancel of older runs alone; the approval's re-run, its cancel first, and its refusals.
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
    """The head's verdicts, (run, conclusion) each, and its other runs, (id, status, decision), or
    with (gate job's end, targets job's end, test jobs started), the jobs pr-state.sh reads for a
    run that ended, not skipped, with no gate record (else null), and then whether its record was read."""
    return {"verdicts": [{"run": run, "conclusion": conclusion} for run, conclusion in verdicts],
            "runs": [{"id": run_id, "status": status, "decision": decision,
                      "jobs": dict(zip(("gate", "targets", "tests_started"), rest[0])) if rest and rest[0] else None,
                      "read": rest[1] if len(rest) > 1 else True}
                     for run_id, status, decision, *rest in runs]}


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
        ("a push run of an approved head", event(), state(), None, "test", "ci-ok", None),
        ("a draft's run", event(draft=True), state(draft=True), None, "draft", NOT_TESTED["draft"], None),
        ("a draft's run whose state could not be read", event("opened", draft=True), UNREAD, None, "draft",
         NOT_TESTED["draft"], None),
        ("a state that could not be read", event(), UNREAD, None, "test", "ci-ok", None),
        ("a push run of an older head", event(), state(head=NEW_HEAD), None, "stale", "ci-ok", None),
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
        ("a hold that ended after the event", event(copied=[HELD]), state(), None, "test", "ci-ok", None),
        ("no approving review", event(), state(review="REVIEW_REQUIRED"), None, "unapproved", NOT_TESTED["unapproved"],
         None),
        ("changes requested", event(), state(review="CHANGES_REQUESTED"), None, "unapproved", NOT_TESTED["unapproved"],
         None),
        ("no review decision at all", event(), state(review=None), None, "unapproved", NOT_TESTED["unapproved"], None),
        ("a push run where another run passed", event(), state(), head_runs([(7, "success")]), "test", "ci-ok", None),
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
        # A run whose record could not be read: an ended one is read by its verdict, so one failed
        # read does not make the hold's end test a head another run tested.
        ("the hold's end where one run's record could not be read", event("unlabeled", HELD), state(),
         head_runs([(7, "success")], (7, "completed", None, None, False)), "tested-before", "ci-ok", 7),
        # One that has not ended may test the head now, so the hold's end starts no second test run.
        ("the hold's end beside a running run whose record could not be read", event("unlabeled", HELD), state(),
         head_runs((), (8, "in_progress", None, None, False)), "testing-now", "ci-ok (run 8 may test this head)", 8),
        ("the hold's end beside an ended run whose record could not be read", event("unlabeled", HELD), state(),
         head_runs((), (8, "completed", None, None, False)), "test", "ci-ok", None),
        ("the hold's end beside a running run it could not read, older than the hold", event("unlabeled", HELD),
         state(), head_runs((), (8, "in_progress", None, None, False), (9, "completed", "held")), "test", "ci-ok", None),
        ("the hold's end beside a running run it could not read, with no approval", event("unlabeled", HELD),
         state(review="REVIEW_REQUIRED"), head_runs((), (8, "in_progress", None, None, False)), "unapproved",
         NOT_TESTED["unapproved"], None),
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
        result, record, lines = self.run_decide(event(), state(review="REVIEW_REQUIRED"))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual((lines["decision"], lines["tests"], lines["check"], lines["head"], lines["run"]),
                         ("unapproved", "none", NOT_TESTED["unapproved"], EVENT_HEAD, ""))
        self.assertEqual((record["kind"], record["read"], record["run_id"], record["run_attempt"]), ("push", True, RUN_ID, "2"))
        result, record, lines = self.run_decide(event(), state())
        self.assertEqual((lines["decision"], lines["tests"], lines["check"]), ("test", "", "ci-ok"))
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
        failed = subprocess.run([sys.executable, str(GATE), "decide", "--event", str(directory / "event.json"), "--state",
                                 str(directory / "pr-state.json"), "--head-runs", str(directory / "none.json"),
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
        result, record, _ = self.run_decide(event(), state(review="REVIEW_REQUIRED"))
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
                # A push run reads no other run of its head and decides no hold's end: both guards at once.
                ('    if kind == "held-label":\n', "    if True:\n",
                 '(kind == "held-label" or HELD_LABEL in state["labels"])', "True",
                 "a push run where another run passed"),
                ("if verdict[\"run\"] not in not_a_test", "if True",
                 "the hold's end after its own failed ci-ok over a pass"),
                ('NOT_A_TEST = ("held", "stale", "tested-before")', 'NOT_A_TEST = ("held", "stale")',
                 "a hold after a re-posted pass whose test then failed"),
                ('    if verdicts and verdicts[-1]["conclusion"] == "success":',
                 '    if any(verdict["conclusion"] == "success" for verdict in verdicts):',
                 "the hold's end where a newer test failed"),
                ('        testing = [run["id"] for run in live_tests(head_runs) if run["status"] != "completed"]',
                 '        testing = [run["id"] for run in head_runs["runs"] if run["status"] != "completed"]',
                 "the hold's end beside a run that tests nothing"),
                ('if run["decision"] == "test" and run["id"] > held)', 'if run["decision"] == "test")',
                 "the hold's end at a head whose test run the hold cancelled"),
                # The rule before #10635: a running run whose record could not be read is undecided.
                ('    going = unread_going(head_runs) if kind == "held-label" else []', "    going = []",
                 "the hold's end beside a running run whose record could not be read"),
                ('if not run["read"] and run["status"] != "completed" and run["id"] > held)',
                 'if not run["read"] and run["id"] > held)', "the hold's end beside an ended run whose record could not be read"),
                ('if not run["read"] and run["status"] != "completed" and run["id"] > held)',
                 'if not run["read"] and run["status"] != "completed")',
                 "the hold's end beside a running run it could not read, older than the hold"),
                ('if not run["read"] and run["status"] != "completed" and run["id"] > held)',
                 'if run["status"] != "completed" and run["id"] > held)', "the hold's end beside a run that tests nothing"),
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
        # #10405: the draft's run decided `draft`, and a re-run of it cancelled the ready run in their
        # concurrency group before the ready run's gate decided: its gate job ended cancelled with no
        # test job started, and its targets job did not skip, so its event is a ready one and its
        # new attempt tests.
        ("a ready run cancelled before its gate decided, after a draft's run", state(),
         head_runs((), (5, "completed", "draft"), (6, "completed", None, ("cancelled", "cancelled", 0))), "rerun", 6),
        # A draft's run cancelled before its gate decided: targets skipped on its draft event, and its
        # new attempt would decide `draft` again.
        ("a draft's run cancelled before its gate decided", state(),
         head_runs((), (5, "completed", None, ("cancelled", "skipped", 0))), "none", None),
        # A gate cut at its timeout ends cancelled too, while its run goes on and its tests run as with
        # no gate; that run, cancelled later, tested.
        ("a run whose gate timed out and whose tests started", state(),
         head_runs((), (5, "completed", None, ("cancelled", "success", 2))), "none", None),
        # A gate that failed before its record lets the tests run as with no gate: where none
        # started, the run tested nothing and is re-run; where they ran, it tested.
        ("a run whose gate failed before its record, with no test started", state(),
         head_runs((), (5, "completed", None, ("failure", "success", 0))), "rerun", 5),
        ("a run whose gate failed before its record and whose tests ran", state(),
         head_runs((), (5, "completed", None, ("failure", "success", 3))), "none", None),
        # A gate that succeeded wrote its record; a run read with none (its record expired) is not
        # read as one that tested nothing.
        ("a run whose gate succeeded and whose record is gone", state(),
         head_runs((), (5, "completed", None, ("success", "success", 0))), "none", None),
        ("a run cancelled with no targets job listed", state(),
         head_runs((), (5, "completed", None, ("cancelled", None, 0))), "none", None),
        # No record and no jobs read: another label's run, which skipped every job.
        ("another label's run, its jobs not read", state(), head_runs((), (5, "completed", None)), "none", None),
        # A run whose record or jobs could not be read may have tested: the job fails, to be re-run.
        ("a run whose record could not be read", state(),
         head_runs((), (5, "completed", "unapproved"), (6, "completed", None, None, False)), "fail", None),
        # One that has not ended may test now: the approval waits for it.
        ("a running run whose record could not be read", state(),
         head_runs((), (5, "completed", "unapproved"), (6, "in_progress", None, None, False)), "wait", 6),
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
                ('RERUN = ("unapproved", "held")', 'RERUN = ("unapproved", "held", "draft")', "a draft's run alone"),
                # main's rule before #10405: a run with no decision is never re-run.
                ('        return (run["status"] == "completed" and', '        return False and (run["status"] == "completed" and',
                 "a ready run cancelled before its gate decided, after a draft's run"),
                ('jobs.get("gate") in ("cancelled", "failure")', 'jobs.get("gate") == "cancelled"',
                 "a run whose gate failed before its record, with no test started"),
                ('jobs.get("gate") in ("cancelled", "failure")', "True", "a run whose gate succeeded and whose record is gone"),
                (' and jobs.get("tests_started") == 0', "", "a run whose gate timed out and whose tests started"),
                (' and jobs.get("tests_started") == 0', "", "a run whose gate failed before its record and whose tests ran"),
                ('jobs.get("targets") not in (None, "skipped")', "True", "a draft's run cancelled before its gate decided"),
                ('jobs.get("targets") not in (None, "skipped")', 'jobs.get("targets") != "skipped"',
                 "a run cancelled with no targets job listed"),
                ('        jobs = run["jobs"] or {}\n', '        return run["status"] == "completed"\n',
                 "another label's run, its jobs not read"),
                ("    if unread:\n", "    if False:\n", "a run whose record could not be read")):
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
            {"id": int(RUN_ID), "head_sha": EVENT_HEAD, "status": "in_progress", "conclusion": None, "run_attempt": 1},
            {"id": 7, "head_sha": EVENT_HEAD, "status": "completed", "conclusion": "success", "run_attempt": 1},
            {"id": 8, "head_sha": EVENT_HEAD, "status": "in_progress", "conclusion": None, "run_attempt": 2},
            {"id": 5, "head_sha": "a" * 40, "status": "in_progress", "conclusion": None, "run_attempt": 1},
            {"id": 46000000009, "head_sha": NEW_HEAD, "status": "queued", "conclusion": None, "run_attempt": 1}]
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
                    "runs": [{"id": 7, "status": "completed", "decision": "test", "jobs": None, "read": True},
                             {"id": 8, "status": "in_progress", "decision": None, "jobs": None, "read": True}]})
                checks = [call for call in self.made() if "check-runs" in call]
                self.assertEqual(len(checks), 1)
                self.assertIn("filter=latest", checks[0])
                self.assertEqual([call.split()[2] for call in self.made() if call.startswith("run download")], ["7", "8"])
        # A completed run's decision is kept: a second read downloads only the running one's.
        self.script("pr-state.sh", "--head-runs", str(self.out))
        self.assertEqual([call.split()[2] for call in self.made() if call.startswith("run download")], ["8"])

    def test_a_run_reads_the_record_of_the_gate_its_attempt_carries(self):
        # The approval's re-run is a second attempt of the same run, whose gate uploads ci-gate-2;
        # GitHub deletes a re-run job's artifacts of the attempt before, so the newest ci-gate-<n> a
        # run that ended holds is its current attempt's gate's. An attempt that re-ran only failed
        # jobs keeps the earlier attempt's gate job and its ci-gate-<n> (#10525: run 50378409354's
        # attempt 2 re-ran only ci-ok and kept attempt 1's gate, which decided unapproved). A run
        # that has not ended reads its current attempt's record alone: its gate may upload it yet.
        for name, status, conclusion, records, want in (
                ("a re-run whose gate decided", "completed", "success", [(1, "unapproved"), (2, "test")], "test"),
                ("a re-run of failed jobs that kept the gate", "completed", "success", [(1, "unapproved")], "unapproved"),
                ("a re-run that has not ended", "in_progress", None, [(1, "unapproved")], None)):
            with self.subTest(case=name):
                shutil.rmtree(self.out, ignore_errors=True)
                shutil.rmtree(self.fake / "artifacts", ignore_errors=True)
                self.answers(runs=[{"id": int(RUN_ID), "head_sha": EVENT_HEAD, "status": "in_progress", "run_attempt": 1},
                                   {"id": 7, "head_sha": EVENT_HEAD, "status": status, "conclusion": conclusion,
                                    "run_attempt": 2}], checks=[])
                for attempt, decision in records:
                    self.gate_artifact(7, attempt, decision)
                result = self.script("pr-state.sh", "--head-runs", str(self.out))
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(json.loads((self.out / "head-runs.json").read_text())["runs"],
                                 [{"id": 7, "status": status, "decision": want, "jobs": None, "read": True}])
                self.assertEqual([call.split()[call.split().index("--pattern") + 1] for call in self.made()
                                  if call.startswith("run download")], ["ci-gate-*"])

    def test_an_ended_run_with_no_record_reads_its_jobs_and_a_failed_read_is_unread(self):
        # A run that ended with no gate record and did not skip (cancelled, failed): one read of its
        # current attempt's jobs, which tells a run that tested nothing from one that may have
        # tested: a test job that took a runner or ran a step started. Another label's run
        # (skipped) reads none.
        runs = [{"id": int(RUN_ID), "head_sha": EVENT_HEAD, "status": "in_progress", "run_attempt": 1},
                {"id": 7, "head_sha": EVENT_HEAD, "status": "completed", "conclusion": "cancelled", "run_attempt": 2},
                {"id": 8, "head_sha": EVENT_HEAD, "status": "completed", "conclusion": "skipped", "run_attempt": 1},
                {"id": 9, "head_sha": EVENT_HEAD, "status": "completed", "conclusion": "failure", "run_attempt": 1}]
        self.answers(runs=runs, checks=[])
        (self.fake / "jobs-9-1.json").write_text(json.dumps({"jobs": [
            {"name": "gate", "conclusion": "failure", "steps": [{"name": "x"}]},
            {"name": "targets", "conclusion": "success", "steps": [{"name": "x"}]}]}))
        failed = {"id": 9, "status": "completed", "decision": None, "read": True,
                  "jobs": {"gate": "failure", "targets": "success", "tests_started": 0}}
        for name, tests, started in (
                ("no test job started", [{"name": "test-arm64", "conclusion": "cancelled", "steps": [], "runner_name": ""}], 0),
                ("test jobs started", [{"name": "test-arm64 (1)", "conclusion": "cancelled", "steps": [{"name": "x"}]},
                                       {"name": "test-x86_64 (1)", "conclusion": "cancelled", "steps": [],
                                        "runner_name": "GitHub Actions 3"},
                                       {"name": "test-browser", "conclusion": "skipped", "steps": [], "runner_name": ""}], 2)):
            with self.subTest(case=name):
                shutil.rmtree(self.out, ignore_errors=True)
                (self.fake / "jobs-7-2.json").write_text(json.dumps({"jobs": [
                    {"name": "gate", "conclusion": "cancelled", "steps": []},
                    {"name": "targets", "conclusion": "cancelled", "steps": []}, *tests]}))
                result = self.script("pr-state.sh", "--head-runs", str(self.out))
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(json.loads((self.out / "head-runs.json").read_text())["runs"], [
                    {"id": 7, "status": "completed", "decision": None, "read": True,
                     "jobs": {"gate": "cancelled", "targets": "cancelled", "tests_started": started}},
                    {"id": 8, "status": "completed", "decision": None, "jobs": None, "read": True}, failed])
                self.assertEqual([call for call in self.made() if "/jobs?" in call],
                                 ["api repos/o/r/actions/runs/7/attempts/2/jobs?per_page=100",
                                  "api repos/o/r/actions/runs/9/attempts/1/jobs?per_page=100"])
        # A download that fails other than for want of an artifact, and a jobs read that fails, mark
        # that run unread, never a run with no record, since it may have tested; the head's other
        # runs stay read for the gate.
        for name, fault in (("download", "fail-download-7"), ("jobs", "fail-jobs-7-2.json")):
            with self.subTest(read=name):
                shutil.rmtree(self.out, ignore_errors=True)
                (self.fake / fault).write_text("gh: HTTP 502: Bad Gateway\n")
                result = self.script("pr-state.sh", "--head-runs", str(self.out))
                (self.fake / fault).unlink()
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(json.loads((self.out / "head-runs.json").read_text())["runs"], [
                    {"id": 7, "status": "completed", "decision": None, "jobs": None, "read": False},
                    {"id": 8, "status": "completed", "decision": None, "jobs": None, "read": True}, failed])
                self.assertIn("::warning::pr-state.sh: head-runs.json: GitHub did not answer", result.stderr)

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

    def test_the_hold_end_counts_a_running_run_it_cannot_read_as_testing(self):
        # The hold's end (run 302, unlabeled) beside run 301 of the same head, which has not ended:
        # where the download of 301's record fails, 301 may test the head now, so 302 decides
        # testing-now and starts no second test run; it cancels nothing.
        runs = [(301, EVENT_HEAD, "in_progress"), (302, EVENT_HEAD, "in_progress")]
        (self.fake / "fail-download-301").write_text("gh: HTTP 502: Bad Gateway\n")
        decision, record, cancelled = self.gate_step(302, EVENT_HEAD, EVENT_HEAD, runs, action="unlabeled", label=HELD)
        self.assertEqual((decision, record["check"], record["run"], cancelled),
                         ("testing-now", "ci-ok (run 301 may test this head)", 301, []))
        lines = dict(line.split("=", 1) for line in (self.dir / "output").read_text().splitlines())
        self.assertEqual(lines["tests"], "none")
        # The control: run 301 read, with no record yet, is undecided as before, and the hold's end tests.
        (self.fake / "fail-download-301").unlink()
        self.assertEqual(self.gate_step(302, EVENT_HEAD, EVENT_HEAD, runs, action="unlabeled", label=HELD)[0], "test")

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

    def approve(self, *, runs, checks=(), artifacts=(), others=(), **extra):
        """start-approved-tests.sh over runs, their gate records (run, attempt, decision) and other
        artifacts (run, name), which hold no gate record."""
        self.answers(runs=runs, checks=list(checks))
        shutil.rmtree(self.fake / "artifacts")
        (self.fake / "artifacts").mkdir()
        for run, attempt, decision in artifacts:
            self.gate_artifact(run, attempt, decision)
        for run, name in others:
            (self.fake / "artifacts" / str(run) / name).mkdir(parents=True)
        result = self.script("start-approved-tests.sh", payload={
            "action": "submitted", "review": {"state": "approved"},
            "pull_request": {"number": 42, "head": {"sha": EVENT_HEAD, "ref": "feature/x"}}},
            WAIT_MINUTES="0", WAIT_SECONDS="0", END_SECONDS="0", **extra)
        writes = [tuple(call.split()[3].split("/")[-2:]) for call in self.made() if call.startswith("api -X POST")]
        return result, writes

    def test_a_run_holding_other_artifacts_and_no_gate_record_has_no_record(self):
        # gh says "no artifact matches any of the names or patterns provided" for a run that holds
        # other artifacts and no ci-gate-* (its gate failed or was cut before its upload, after
        # targets uploaded ci-targets): no record, as for a run with no artifact, never unread, so
        # the approval reads it by its jobs and re-runs the newer run that decided unapproved,
        # rather than failing its job. Here run 7's gate failed before its record and its tests ran
        # as with no gate, so run 7 tested, under no plain ci-ok.
        failed = {"id": 7, "head_sha": EVENT_HEAD, "status": "completed", "conclusion": "failure", "run_attempt": 1}
        gated = {"id": 8, "head_sha": EVENT_HEAD, "status": "completed", "conclusion": "success", "run_attempt": 1}
        jobs = self.fake / "jobs-7-1.json"
        ran = {"name": "test-arm64 (1)", "conclusion": "failure", "steps": [{"name": "x"}], "runner_name": "GitHub Actions 3"}
        jobs.write_text(json.dumps({"jobs": [
            {"name": "gate", "conclusion": "failure", "steps": [{"name": "x"}], "runner_name": "GitHub Actions 1"},
            {"name": "targets", "conclusion": "success", "steps": [{"name": "x"}], "runner_name": "GitHub Actions 2"}, ran]}))
        result, writes = self.approve(runs=[failed, gated], artifacts=[(8, 1, "unapproved")], others=[(7, "ci-targets")])
        self.assertEqual((result.returncode, writes), (0, [("8", "rerun")]), result.stdout + result.stderr)
        self.assertEqual(len([call for call in self.made() if call.startswith("run download 7 ")]), 1)
        # #10405 with a longer wait: a ready run cancelled before its gate decided, after targets
        # uploaded ci-targets, tested nothing and is re-run.
        cut = {**failed, "conclusion": "cancelled"}
        unstarted = {"name": "test-arm64", "conclusion": "cancelled", "steps": [], "runner_name": ""}
        jobs.write_text(json.dumps({"jobs": [
            {"name": "gate", "conclusion": "cancelled", "steps": [], "runner_name": ""},
            {"name": "targets", "conclusion": "success", "steps": [{"name": "x"}], "runner_name": "GitHub Actions 2"},
            unstarted]}))
        result, writes = self.approve(runs=[cut], others=[(7, "ci-targets")])
        self.assertEqual((result.returncode, writes), (0, [("7", "rerun")]), result.stdout + result.stderr)
        # The control: that run cancelled after its gate was cut at its timeout, with its tests
        # started, tested: nothing is re-run.
        jobs.write_text(json.dumps({"jobs": [
            {"name": "gate", "conclusion": "cancelled", "steps": [{"name": "x"}], "runner_name": "GitHub Actions 1"},
            {"name": "targets", "conclusion": "success", "steps": [{"name": "x"}], "runner_name": "GitHub Actions 2"},
            {**ran, "conclusion": "cancelled"}]}))
        result, writes = self.approve(runs=[cut], others=[(7, "ci-targets")])
        self.assertEqual((result.returncode, writes), (0, []), result.stdout + result.stderr)
        self.assertIn("nothing to start", result.stdout)
        # The fake answers gh's own line for that run (read from gh 2.106.0 on run 50404337824).
        made = subprocess.run([str(self.dir / "bin/gh"), "run", "download", "7", "--repo", "o/r", "--pattern", "ci-gate-*",
                               "--dir", str(self.dir / "probe")], env=self.env(), capture_output=True, text=True)
        self.assertEqual((made.returncode, made.stderr), (1, "no artifact matches any of the names or patterns provided\n"))

    def test_an_approval_re_runs_the_heads_run_that_tested_nothing(self):
        done = {"id": 7, "head_sha": EVENT_HEAD, "status": "completed", "conclusion": "success", "run_attempt": 1}
        result, writes = self.approve(runs=[done], artifacts=[(7, 1, "unapproved")])
        self.assertEqual((result.returncode, writes), (0, [("7", "rerun")]), result.stdout + result.stderr)
        self.assertIn("re-ran run 7", result.stdout)
        # A gated run that has not ended is cancelled, read until it ends, then re-run.
        going = {**done, "status": "in_progress", "conclusion": None}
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
        result, writes = self.approve(runs=[{**done, "status": "queued", "conclusion": None}])
        self.assertEqual((result.returncode, writes), (1, []))
        self.assertIn("still waiting after 0 minutes", result.stdout)
        self.assertIn("re-run this job", result.stdout)
        # The control: a refused re-run fails the job.
        (self.fake / "post-7-rerun.txt").write_text("gh: Resource not accessible by integration (HTTP 403)\n")
        result, writes = self.approve(runs=[done], artifacts=[(7, 1, "unapproved")])
        self.assertEqual(result.returncode, 1)
        self.assertIn("was not sent rerun", result.stdout)

    def test_an_approval_re_runs_a_ready_run_cancelled_before_its_gate_decided(self):
        # #10405 at 9e1c3b91: the ready run 50396545481 started at 21:55:51Z; a re-run of the draft's
        # run 50387876538 (attempt 2, 21:59:17Z) joined their concurrency group and cancelled it
        # ("a higher priority waiting request ... exists") while its gate job waited for a runner,
        # so it holds no ci-gate record, and its jobs read gate `cancelled`, targets `cancelled`.
        # The draft's run decided `draft`. The approval re-runs the ready run, whose new attempt
        # reads the ready event and the approval; never the draft's run, whose new attempt reads the
        # same draft event and tests nothing again.
        draft = {"id": 50387876538, "head_sha": EVENT_HEAD, "status": "completed", "conclusion": "success",
                 "run_attempt": 2}
        ready = {"id": 50396545481, "head_sha": EVENT_HEAD, "status": "completed", "conclusion": "cancelled",
                 "run_attempt": 1}
        jobs = self.fake / "jobs-50396545481-1.json"
        unstarted = [{"name": name, "conclusion": "cancelled", "steps": [], "runner_name": ""}
                     for name in ("test-browser", "test-arm64", "test-x86_64")]
        jobs.write_text(json.dumps({"jobs": [{"name": "gate", "conclusion": "cancelled", "steps": [], "runner_name": ""},
                                             {"name": "targets", "conclusion": "cancelled", "steps": [], "runner_name": ""},
                                             *unstarted]}))
        result, writes = self.approve(runs=[ready, draft], artifacts=[(50387876538, 2, "draft")])
        self.assertEqual((result.returncode, writes), (0, [("50396545481", "rerun")]), result.stdout + result.stderr)
        self.assertIn("re-ran run 50396545481", result.stdout)
        self.assertIn("ended with no gate record and no test job started", result.stdout)
        # The controls: in the ready run's place, a draft's run cancelled before its gate decided
        # (targets skipped on its draft event), or another label's run (skipped, no jobs read): the
        # new attempt of either would test nothing, so nothing is re-run.
        jobs.write_text(json.dumps({"jobs": [{"name": "gate", "conclusion": "cancelled", "steps": [], "runner_name": ""},
                                             {"name": "targets", "conclusion": "skipped", "steps": [], "runner_name": ""},
                                             *unstarted]}))
        for name, run in (("a draft's run", ready), ("another label's run", {**ready, "conclusion": "skipped"})):
            with self.subTest(control=name):
                result, writes = self.approve(runs=[run, draft], artifacts=[(50387876538, 2, "draft")])
                self.assertEqual((result.returncode, writes), (0, []), result.stdout + result.stderr)
                self.assertIn("nothing to start", result.stdout)
        # A failed read of the ready run's jobs starts nothing and fails the job, to be re-run.
        (self.fake / "fail-jobs-50396545481-1.json").write_text("gh: HTTP 502: Bad Gateway\n")
        result, writes = self.approve(runs=[ready, draft], artifacts=[(50387876538, 2, "draft")])
        self.assertEqual((result.returncode, writes), (1, []), result.stdout + result.stderr)
        self.assertIn("re-run this job", result.stdout)

    def test_an_approval_re_runs_a_run_whose_re_run_of_failed_jobs_kept_its_gate(self):
        # #10525 at fb3df9f8: run 50378409354's attempt 1 decided `unapproved` and was cancelled in
        # its ci-ok job; attempt 2 re-ran only the failed jobs, so it kept attempt 1's gate job and
        # its ci-gate-1, uploaded no ci-gate-2, and passed `ci-ok (not tested: needs an approving
        # review at this head)`. The approval re-runs it.
        run = {"id": 50378409354, "head_sha": EVENT_HEAD, "status": "completed", "conclusion": "success",
               "run_attempt": 2}
        result, writes = self.approve(runs=[run], artifacts=[(50378409354, 1, "unapproved")])
        self.assertEqual((result.returncode, writes), (0, [("50378409354", "rerun")]), result.stdout + result.stderr)
        self.assertIn("run 50378409354 decided unapproved", result.stdout)
        # The control: where that kept gate decided `test`, the head was tested and nothing is re-run.
        result, writes = self.approve(runs=[run], artifacts=[(50378409354, 1, "test")])
        self.assertEqual((result.returncode, writes), (0, []), result.stdout + result.stderr)
        self.assertIn("nothing to start: run 50378409354 tested", result.stdout)


unittest.main(argv=[sys.argv[0]], verbosity=2)
PY
