#!/usr/bin/env bash
# The cases of .github/scripts/ci-targets/gate.py, run through the real program, and of the scripts
# around it (pr-state.sh, cancel-runs.sh and gate.sh) over a stand-in gh that logs and counts each
# call, so nothing here calls GitHub.
#
# decide: each row of "What a run does" (dispatch://INFRA-7964/spec, "The CI gate") with a draft's
# row first, each with the event's copy of the labels set apart from the labels GitHub gives now;
# the name ci-ok posts under for each (the plain ci-ok where the run checks its head, or fails an
# older head or a hold over a pass); the head's standing pass read from the newest attempt's
# verdicts, leaving out the ones the gate failed itself, so an attempt 1 that passed and an
# attempt 2 that failed is no pass; a run an earlier version of the gate decided counted as one
# whose pass could still come, and a run with no record whose gate job was cancelled or failed as
# one whose pass cannot; and a planted fault in a copy of the program that each row catches.
# The scripts: two reads on a run with no hold, the head's verdicts and runs under a hold, each
# run's record read from the gate job its attempt carries, gh's two lines for no record told from a
# failed download, and the gate job's end of a running run with none; the cancel of older runs
# alone.
set -euo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
PYTHONDONTWRITEBYTECODE=1 python3 - "$script_dir" <<'PY'
import atexit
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
}
# Every directory this run makes lies under one of its own, removed when the run ends.
tempfile.tempdir = tempfile.mkdtemp(prefix="gate-test-")
atexit.register(shutil.rmtree, tempfile.tempdir, ignore_errors=True)


def event(action="synchronize", label=None, copied=(), draft=False):
    """A pull_request event payload; copied is its copy of the pull request's labels, which the gate
    must not read."""
    payload = {"action": action, "pull_request": {"number": 42, "draft": draft,
                                                  "head": {"sha": EVENT_HEAD, "ref": "feature/x"},
                                                  "labels": [{"name": name} for name in copied]}}
    if label:
        payload["label"] = {"name": label}
    return payload


def state(head=EVENT_HEAD, labels=()):
    return {"head": head, "labels": list(labels)}


def head_runs(verdicts=(), *runs):
    """The head's verdicts, (run, conclusion) each, and its other runs, (id, status, decision), or
    with how its gate job ended, which pr-state.sh reads for a run that has not ended with no gate
    record (else null), and then whether its record and jobs were read."""
    return {"verdicts": [{"run": run, "conclusion": conclusion} for run, conclusion in verdicts],
            "runs": [{"id": run_id, "status": status, "decision": decision, "gate_job": rest[0] if rest else None,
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
        ("a push run", event(), state(), None, "check", "ci-ok", None),
        ("a draft's run", event(draft=True), state(), None, "draft", NOT_TESTED["draft"], None),
        ("a draft's run whose state could not be read", event("opened", draft=True), UNREAD, None, "draft",
         NOT_TESTED["draft"], None),
        ("a state that could not be read", event(), UNREAD, None, "check", "ci-ok", None),
        ("a push run of an older head", event(), state(head=NEW_HEAD), None, "stale", "ci-ok", None),
        ("a hold over a head with no pass", event(), state(labels=[HELD]), NONE, "held", NOT_TESTED["held"], None),
        ("a hold over a head whose ci-ok passed", event(), state(labels=[HELD]), head_runs([(7, "success")]), "held",
         "ci-ok", 7),
        ("a hold whose head's verdicts could not be read", event(), state(labels=[HELD]), UNREAD, "held", "ci-ok", None),
        ("a hold over a head whose check run has not ended", event("labeled", HELD), state(labels=[HELD]),
         head_runs((), (8, "in_progress", "check")), "held", "ci-ok", 8),
        # A run an earlier version of the gate decided, as `test`, can still post a plain pass.
        ("a hold over a head whose run of an earlier gate has not ended", event("labeled", HELD), state(labels=[HELD]),
         head_runs((), (8, "in_progress", "test")), "held", "ci-ok", 8),
        # A run that cannot post a plain pass needs no failing ci-ok of its own.
        ("a hold over a head whose draft run has not ended", event("labeled", HELD), state(labels=[HELD]),
         head_runs((), (8, "in_progress", "draft")), "held", NOT_TESTED["held"], None),
        ("a hold over a head whose older hold run has not ended", event("labeled", HELD), state(labels=[HELD]),
         head_runs((), (8, "in_progress", "held")), "held", NOT_TESTED["held"], None),
        ("a hold over a head whose run has not decided", event("labeled", HELD), state(labels=[HELD]),
         head_runs((), (8, "in_progress", None)), "held", "ci-ok", 8),
        # A run with no record whose gate job was cancelled (#10405: a re-run of the draft's run
        # cancelled the ready run while its gate waited for a runner) or failed posts no plain pass:
        # ci-ok judges the gate among its needs.
        ("a hold over a head whose run was cancelled before its gate decided", event("labeled", HELD),
         state(labels=[HELD]), head_runs((), (8, "in_progress", None, "cancelled")), "held", NOT_TESTED["held"], None),
        ("a hold over a head whose run's gate failed before its record", event("labeled", HELD), state(labels=[HELD]),
         head_runs((), (8, "in_progress", None, "failure")), "held", NOT_TESTED["held"], None),
        # A gate job that succeeded wrote a record the read has not found yet, so its pass may come.
        ("a hold over a head whose run's gate succeeded and whose record is not found", event("labeled", HELD),
         state(labels=[HELD]), head_runs((), (8, "in_progress", None, "success")), "held", "ci-ok", 8),
        # A run whose record or jobs could not be read may pass, whatever gate job end it carries.
        ("a hold over a head whose cancelled run could not be read", event("labeled", HELD), state(labels=[HELD]),
         head_runs((), (8, "in_progress", None, "cancelled", False)), "held", "ci-ok", 8),
        ("a hold the event's copy does not show", event(), state(labels=[HELD]), head_runs([(7, "success")]), "held",
         "ci-ok", 7),
        ("a hold after its own failed ci-ok over a pass", event(), state(labels=[HELD]),
         head_runs([(7, "success"), (9, "failure")], (9, "completed", "held")), "held", "ci-ok", 7),
        ("a hold where a newer check failed", event(), state(labels=[HELD]),
         head_runs([(7, "success"), (9, "failure")], (9, "completed", "check")), "held", NOT_TESTED["held"], None),
        ("a hold over the pass of a run an earlier gate decided", event(), state(labels=[HELD]),
         head_runs([(7, "success")], (7, "completed", "test")), "held", "ci-ok", 7),
        ("a hold that ended after the event", event(copied=[HELD]), state(), None, "check", "ci-ok", None),
        ("the hold's label added", event("labeled", HELD), state(labels=[HELD]), NONE, "held", NOT_TESTED["held"], None),
        ("the hold's label added and gone already", event("labeled", HELD), state(), None, "check", "ci-ok", None),
        ("the hold's end", event("unlabeled", HELD, copied=[HELD]), state(), None, "check", "ci-ok", None),
        ("the hold's end at an older head", event("unlabeled", HELD), state(head=NEW_HEAD), None, "stale", "ci-ok", None),
        # Another label's run checks its head again: a label added then removed refreshes ci-ok.
        ("another label added", event("labeled", "ci-refresh"), state(labels=["ci-refresh"]), None, "check", "ci-ok",
         None),
        ("another label removed", event("unlabeled", "ci-refresh"), state(), None, "check", "ci-ok", None),
        ("another label added under a hold", event("labeled", "ci-refresh"), state(labels=[HELD, "ci-refresh"]),
         head_runs([(7, "success")]), "held", "ci-ok", 7),
        ("another label removed at an older head", event("unlabeled", "ci-refresh"), state(head=NEW_HEAD), None,
         "stale", "ci-ok", None),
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
        result, record, lines = self.run_decide(event(), state())
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(lines, {"decision": "check", "check": "ci-ok", "head": EVENT_HEAD, "run": "", "why": record["why"]})
        self.assertEqual((record["kind"], record["read"], record["run_id"], record["run_attempt"]), ("push", True, RUN_ID, "2"))
        for payload in (event("unlabeled", HELD), event("labeled", "ci-refresh")):
            result, record, lines = self.run_decide(payload, state())
            self.assertEqual((record["kind"], lines["decision"]), ("label", "check"))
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
        self.assertIn('gate-record: {"check":"ci-ok","decision":"check"', failed.stderr)

    def read_log(self, text, run_id=RUN_ID, attempt="2"):
        log = Path(tempfile.mkdtemp(prefix="gate-log-")) / "gate.log"
        log.write_text(text)
        return subprocess.run([sys.executable, str(GATE), "record", "--log", str(log), "--run-id", run_id,
                               "--run-attempt", attempt], capture_output=True, text=True)

    def test_an_attempts_record_is_read_from_its_one_log_line(self):
        # The record a real decide prints, inside a log as GitHub serves it (each line led by a
        # timestamp), reads back whole; a missing, a second, a malformed and another run's or
        # attempt's line are UNREAD, never a decision.
        result, record, _ = self.run_decide(event(), state())
        line = next(line for line in result.stderr.splitlines() if line.startswith("gate-record: "))
        stamp = "2026-12-17T13:49:53.1710565Z "
        log = f"{stamp}##[group]Run .github/scripts/ci-targets/gate.sh\n{stamp}{line}\n{stamp}gate: check: ...\n"
        read = self.read_log(log)
        self.assertEqual(read.returncode, 0, read.stderr)
        self.assertEqual(json.loads(read.stdout), record)
        other = line.replace(f'"run_id":"{RUN_ID}"', '"run_id":"46000000002"')
        self.assertNotEqual(other, line)
        earlier = line.replace('"decision":"check"', '"decision":"test"')
        self.assertNotEqual(earlier, line)
        for name, text, attempt, want in (
                ("missing", f"{stamp}gate: check: ...\n", "2", "holds no gate-record: line"),
                ("duplicate", log + f"{stamp}{line}\n", "2", "holds 2 gate-record: lines, not one"),
                ("malformed", f"{stamp}gate-record: {{\"decision\": \n", "2", "is no JSON"),
                ("not a record", f"{stamp}gate-record: {{\"decision\": \"check\"}}\n", "2", "is no gate record"),
                ("a decision the gate no longer writes", f"{stamp}{earlier}\n", "2", "is no gate record"),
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
                ("an edited event", event("edited"), state(), None),
                ("a closed event", event("closed"), state(), None),
                ("a state of no known shape", event(), {"head": "nope"}, None),
                ("a hold whose head runs are missing", event(), state(labels=[HELD]), None),
                ("head runs of the old shape", event(), state(labels=[HELD]), {"passed": [7], "runs": []}),
                ("a run whose decision is no string", event(), state(labels=[HELD]), head_runs((), (8, "queued", 7))),
                ("a run with no gate job field", event(), state(labels=[HELD]),
                 {"verdicts": [], "runs": [{"id": 8, "status": "queued", "decision": None, "read": True}]}),
                ("a run whose gate job end is no string", event(), state(labels=[HELD]),
                 head_runs((), (8, "queued", None, 1))),
                ("a run whose read flag is no boolean", event(), state(labels=[HELD]),
                 head_runs((), (8, "queued", None, None, "yes")))):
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
                ("        going = could_pass(head_runs)\n", "        going = []\n",
                 "a hold over a head whose check run has not ended"),
                # Every unfinished run counted, whatever it decided and however its gate job ended.
                ('            and run["decision"] not in NO_PLAIN_PASS and not gate_job_ended_with_no_pass(run)]',
                 "            ]", "a hold over a head whose draft run has not ended"),
                ('            and run["decision"] not in NO_PLAIN_PASS and not gate_job_ended_with_no_pass(run)]',
                 "            ]", "a hold over a head whose run was cancelled before its gate decided"),
                # Only the decisions this gate writes counted, so an earlier gate's run is missed.
                ('run["decision"] not in NO_PLAIN_PASS and not', 'run["decision"] in ("check", None) and not',
                 "a hold over a head whose run of an earlier gate has not ended"),
                ('run["decision"] not in NO_PLAIN_PASS and not', 'run["decision"] == "check" and not',
                 "a hold over a head whose run has not decided"),
                # Before this rule: a run with no record counted whatever its gate job's end.
                ('and not gate_job_ended_with_no_pass(run)]', "]",
                 "a hold over a head whose run's gate failed before its record"),
                ('GATE_JOB_NO_PASS = ("cancelled", "failure")', 'GATE_JOB_NO_PASS = ("cancelled",)',
                 "a hold over a head whose run's gate failed before its record"),
                # A gate job that ended in any way read as one with no pass.
                ('run["gate_job"] in GATE_JOB_NO_PASS', 'run["gate_job"] is not None',
                 "a hold over a head whose run's gate succeeded and whose record is not found"),
                # A gate job's end trusted where the run could not be read.
                ('run["decision"] is None and run["read"] and', 'run["decision"] is None and',
                 "a hold over a head whose cancelled run could not be read"),
                ('NO_PLAIN_PASS = ("draft", "stale", "held")', 'NO_PLAIN_PASS = ("draft", "stale")',
                 "a hold over a head whose older hold run has not ended"),
                ('if verdict["run"] not in failed)', "if True)", "a hold after its own failed ci-ok over a pass"),
                ('    if verdicts and verdicts[-1]["conclusion"] == "success":',
                 '    if any(verdict["conclusion"] == "success" for verdict in verdicts):',
                 "a hold where a newer check failed"),
                ('failed = {run["id"] for run in head_runs["runs"] if run["decision"] in NO_PLAIN_PASS}',
                 'failed = {run["id"] for run in head_runs["runs"] if run["decision"] not in ("check", None)}',
                 "a hold over the pass of a run an earlier gate decided"),
                # A run with no hold reads no other run of its head.
                ('state.get("unread") and HELD_LABEL in state["labels"]:', 'state.get("unread"):', "the hold's end"),
                ('        return ("check", CHECK, event_head, None, f"the pull request\'s state could not be read',
                 '        return ("held", CHECK, event_head, None, f"the pull request\'s state could not be read',
                 "a state that could not be read"),
                # The gate of a label run of the hold's label alone, as before every label ran it.
                ("    elif action in LABEL_ACTIONS:\n",
                 '    elif action in LABEL_ACTIONS and (event.get("label") or {}).get("name") == HELD_LABEL:\n',
                 "another label added")):
            with self.subTest(row=row):
                self.assertNotEqual(self.decisions(planted(*pairs))[row], want[row], row)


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

    def answers(self, *, labels=("ci:extra",), runs=None, checks=None):
        pull = {"headRefOid": EVENT_HEAD, "labels": {"totalCount": len(labels), "nodes": [{"name": name} for name in labels]}}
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

    def test_a_run_with_no_hold_reads_the_state_and_the_runs_in_two_calls(self):
        for event_payload in (event(), event("unlabeled", HELD)):
            with self.subTest(action=event_payload["action"]):
                shutil.rmtree(self.out, ignore_errors=True)
                self.answers()
                result = self.script("pr-state.sh", str(self.out), payload=event_payload)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(json.loads((self.out / "pr-state.json").read_text()),
                                 {"head": EVENT_HEAD, "labels": ["ci:extra"]})
                # This pull request's runs of this repository alone: not run 99 (another pull request) nor 98 (a fork).
                self.assertEqual([run["id"] for run in json.loads((self.out / "runs.json").read_text())],
                                 [int(RUN_ID), 7, 8, 5, 46000000009])
                self.assertEqual(len(self.made()), 2, self.made())
                self.assertIn("branch=feature%2Fx", self.made()[1])
                self.assertFalse((self.out / "head-runs.json").exists())

    def jobs(self, run, attempt, gate, *others):
        """An attempt's jobs as GitHub lists them: its gate job, ended as gate (None while it waits
        or runs; no gate job listed where gate is ...), and others, (name, conclusion) each."""
        listed = ([] if gate is ... else [("gate", gate)]) + [("targets", None), *others]
        (self.fake / f"jobs-{run}-{attempt}.json").write_text(json.dumps({"total_count": len(listed), "jobs": [
            {"name": name, "status": "queued" if conclusion is None else "completed", "conclusion": conclusion}
            for name, conclusion in listed]}))

    def planted_script(self, name, old, new, *args):
        """A copy of the scripts beside this file whose <name> has old replaced by new, found
        once, run as script() runs the real one."""
        copy_dir = Path(tempfile.mkdtemp(prefix="gate-scripts-planted-"))
        self.addCleanup(shutil.rmtree, copy_dir, ignore_errors=True)
        shutil.copytree(HERE, copy_dir / "ci-targets")
        shutil.copy(HERE.parent / "gh-read.sh", copy_dir / "gh-read.sh")
        text = (HERE / name).read_text()
        self.assertEqual(text.count(old), 1, old)
        (copy_dir / "ci-targets" / name).write_text(text.replace(old, new))
        if self.calls.exists():
            self.calls.unlink()
        return subprocess.run(["bash", str(copy_dir / "ci-targets" / name), *args], env=self.env(),
                              capture_output=True, text=True)

    def head_runs_read(self):
        return json.loads((self.out / "head-runs.json").read_text())["runs"]

    def test_a_hold_reads_the_heads_verdicts_and_runs(self):
        self.answers(labels=(HELD,))
        self.gate_artifact(7, 1, "check")
        self.gate_artifact(8, 1, "check")  # an earlier attempt's record: run 8 runs attempt 2
        self.jobs(8, 2, None)
        result = self.script("pr-state.sh", str(self.out))
        self.assertEqual(result.returncode, 0, result.stderr)
        # The newest attempt's plain ci-ok verdicts of this pull request's runs, by the Actions App
        # and completed: run 7's; not run 6 (not this pull request's) nor run 8's.
        self.assertEqual(json.loads((self.out / "head-runs.json").read_text()), {
            "verdicts": [{"run": 7, "conclusion": "success"}],
            "runs": [{"id": 7, "status": "completed", "decision": "check", "gate_job": None, "read": True},
                     {"id": 8, "status": "in_progress", "decision": None, "gate_job": None, "read": True}]})
        checks = [call for call in self.made() if "check-runs" in call]
        self.assertEqual(len(checks), 1)
        self.assertIn("filter=latest", checks[0])
        self.assertEqual([call.split()[2] for call in self.made() if call.startswith("run download")], ["7", "8"])
        # Run 8 has not ended and holds no record of its attempt: one read of that attempt's jobs.
        self.assertEqual([call for call in self.made() if "/jobs?" in call],
                         ["api repos/o/r/actions/runs/8/attempts/2/jobs?per_page=100"])
        # A completed run's decision is kept: a second read downloads only the running one's.
        self.script("pr-state.sh", str(self.out))
        self.assertEqual([call.split()[2] for call in self.made() if call.startswith("run download")], ["8"])

    def test_a_run_reads_the_record_of_the_gate_its_attempt_carries(self):
        # A re-run is a second attempt of the same run, whose gate uploads ci-gate-2; GitHub deletes a
        # re-run job's artifacts of the attempt before, so the newest ci-gate-<n> a run that ended
        # holds is its current attempt's gate's. An attempt that re-ran only failed jobs keeps the
        # earlier attempt's gate job and its ci-gate-<n> (#10525: run 50378409354's attempt 2 re-ran
        # only ci-ok and kept attempt 1's gate). A run that has not ended reads its current attempt's
        # record alone: its gate may upload it yet.
        cases = (("a re-run whose gate decided", "completed", [(1, "draft"), (2, "check")], "check", None),
                 ("a re-run of failed jobs that kept the gate", "completed", [(1, "held")], "held", None),
                 ("a re-run that has not ended", "in_progress", [(1, "held")], None, "success"))
        for name, status, records, want, gate_job in cases:
            with self.subTest(case=name):
                shutil.rmtree(self.out, ignore_errors=True)
                shutil.rmtree(self.fake / "artifacts", ignore_errors=True)
                self.answers(labels=(HELD,), checks=[], runs=[
                    {"id": int(RUN_ID), "head_sha": EVENT_HEAD, "status": "in_progress", "run_attempt": 1},
                    {"id": 7, "head_sha": EVENT_HEAD, "status": status, "run_attempt": 2}])
                for attempt, decision in records:
                    self.gate_artifact(7, attempt, decision)
                self.jobs(7, 2, "success")
                result = self.script("pr-state.sh", str(self.out))
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(self.head_runs_read(),
                                 [{"id": 7, "status": status, "decision": want, "gate_job": gate_job, "read": True}])
                self.assertEqual([call.split()[call.split().index("--pattern") + 1] for call in self.made()
                                  if call.startswith("run download")], ["ci-gate-*"])
        # The control: a reader of the current attempt's record alone reads the kept gate's as none.
        shutil.rmtree(self.out, ignore_errors=True)
        shutil.rmtree(self.fake / "artifacts", ignore_errors=True)
        self.answers(labels=(HELD,), checks=[], runs=[
            {"id": int(RUN_ID), "head_sha": EVENT_HEAD, "status": "in_progress", "run_attempt": 1},
            {"id": 7, "head_sha": EVENT_HEAD, "status": "completed", "run_attempt": 2}])
        self.gate_artifact(7, 1, "held")
        result = self.planted_script("pr-state.sh", '[ "$3" = completed ] && [ "$n" -gt 1 ]', "false", str(self.out))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.head_runs_read()[0]["decision"], None)

    def test_no_record_is_told_from_a_failed_download(self):
        # gh says a run holds no ci-gate-* record in one of two lines: "no valid artifacts found to
        # download" for a run with no artifact (run 9), and "no artifact matches any of the names or
        # patterns provided" for a run with others, such as ci-targets (run 7, whose gate failed or
        # was cut before its upload). Both are no record, never unread.
        runs = [{"id": int(RUN_ID), "head_sha": EVENT_HEAD, "status": "in_progress", "run_attempt": 1},
                {"id": 7, "head_sha": EVENT_HEAD, "status": "completed", "run_attempt": 1},
                {"id": 9, "head_sha": EVENT_HEAD, "status": "completed", "run_attempt": 1}]
        self.answers(labels=(HELD,), checks=[], runs=runs)
        (self.fake / "artifacts/7/ci-targets").mkdir(parents=True)
        none = [{"id": 7, "status": "completed", "decision": None, "gate_job": None, "read": True},
                {"id": 9, "status": "completed", "decision": None, "gate_job": None, "read": True}]
        result = self.script("pr-state.sh", str(self.out))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.head_runs_read(), none)
        self.assertEqual([call.split()[2] for call in self.made() if call.startswith("run download")], ["7", "9"])
        # The stand-in answers gh's own line for each (read from gh 2.106.0 on runs 50404337824 and
        # 50396545481).
        for run, line in (("7", "no artifact matches any of the names or patterns provided\n"),
                          ("9", "no valid artifacts found to download\n")):
            made = subprocess.run([str(self.dir / "bin/gh"), "run", "download", run, "--repo", "o/r", "--pattern",
                                   "ci-gate-*", "--dir", str(self.dir / "probe")], env=self.env(), capture_output=True,
                                  text=True)
            self.assertEqual((made.returncode, made.stderr), (1, line))
        # The control: a reader that knows the first line alone reads run 7 as unread.
        shutil.rmtree(self.out)
        result = self.planted_script("pr-state.sh", " -e 'no artifact matches any of the names or patterns provided'", "",
                                     str(self.out))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual([run["read"] for run in self.head_runs_read()], [False, True])
        # A download that fails for any other reason is tried three times, then marks that run
        # alone unread, never a run with no record; the head's other runs stay read.
        shutil.rmtree(self.out)
        (self.fake / "fail-download-7").write_text("gh: HTTP 502: Bad Gateway\n")
        result = self.script("pr-state.sh", str(self.out))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.head_runs_read(), [{**none[0], "read": False}, none[1]])
        self.assertEqual([call.split()[2] for call in self.made() if call.startswith("run download")], ["7", "7", "7", "9"])
        self.assertIn("::warning::pr-state.sh: head-runs.json: GitHub did not answer the download of run 7's gate record",
                      result.stderr)

    def test_a_running_run_with_no_record_reads_how_its_gate_job_ended(self):
        # Run 7 has not ended and holds no record: one read of its current attempt's jobs gives how
        # its gate job ended. Run 8, which holds its record, and run 9, which ended, read none.
        runs = [{"id": int(RUN_ID), "head_sha": EVENT_HEAD, "status": "in_progress", "run_attempt": 1},
                {"id": 7, "head_sha": EVENT_HEAD, "status": "in_progress", "run_attempt": 2},
                {"id": 8, "head_sha": EVENT_HEAD, "status": "in_progress", "run_attempt": 1},
                {"id": 9, "head_sha": EVENT_HEAD, "status": "completed", "run_attempt": 1}]
        others = [{"id": 8, "status": "in_progress", "decision": "check", "gate_job": None, "read": True},
                  {"id": 9, "status": "completed", "decision": None, "gate_job": None, "read": True}]
        for name, gate, want in (("cancelled before its gate decided", "cancelled", "cancelled"),
                                 ("its gate failed", "failure", "failure"),
                                 ("its gate waits for a runner", None, None),
                                 ("no gate job listed yet", ..., None)):
            with self.subTest(case=name):
                shutil.rmtree(self.out, ignore_errors=True)
                self.answers(labels=(HELD,), checks=[], runs=runs)
                self.gate_artifact(8, 1, "check")
                self.jobs(7, 2, gate, ("test-arm64 (1)", None))
                result = self.script("pr-state.sh", str(self.out))
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(self.head_runs_read(),
                                 [{"id": 7, "status": "in_progress", "decision": None, "gate_job": want, "read": True},
                                  *others])
                self.assertEqual([call for call in self.made() if "/jobs?" in call],
                                 ["api repos/o/r/actions/runs/7/attempts/2/jobs?per_page=100"])
        # A jobs read that fails marks that run alone unread, so it still counts as one that could pass.
        shutil.rmtree(self.out)
        (self.fake / "fail-jobs-7-2.json").write_text("gh: HTTP 502: Bad Gateway\n")
        result = self.script("pr-state.sh", str(self.out))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.head_runs_read(),
                         [{"id": 7, "status": "in_progress", "decision": None, "gate_job": None, "read": False}, *others])
        self.assertIn("::warning::pr-state.sh: head-runs.json: GitHub did not answer the read of run 7's jobs",
                      result.stderr)
        # The control: a reader that also reads the jobs of a run that ended reads run 9's.
        (self.fake / "fail-jobs-7-2.json").unlink()
        self.jobs(9, 1, "cancelled")
        shutil.rmtree(self.out)
        result = self.planted_script("pr-state.sh", '[ "$status" != completed ] && ', "", str(self.out))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.head_runs_read()[2]["gate_job"], "cancelled")

    def test_a_read_that_fails_or_answers_less_is_unread(self):
        self.answers(labels=(HELD,))
        (self.fake / "state.json").write_text(json.dumps({"data": {"repository": {"pullRequest": {
            "headRefOid": EVENT_HEAD, "labels": {"totalCount": 101, "nodes": [{"name": HELD}]}}}}}))
        result = self.script("pr-state.sh", str(self.out))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIs(json.loads((self.out / "pr-state.json").read_text())["unread"], True)
        # A state that could not be read shows no hold, so the head's runs are not read.
        self.assertFalse((self.out / "head-runs.json").exists())
        shutil.rmtree(self.out)
        self.answers(labels=(HELD,))
        (self.fake / "fail-runs.json").write_text("HTTP 502\n")
        result = self.script("pr-state.sh", str(self.out))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIs(json.loads((self.out / "runs.json").read_text())["unread"], True)
        self.assertIn("::warning::pr-state.sh: runs.json", result.stderr)
        self.assertIs(json.loads((self.out / "head-runs.json").read_text())["unread"], True)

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
        self.assertEqual(self.cancel("check", "push"), ["5"])
        self.assertEqual(self.cancel("draft", "push"), ["5"])
        # A hold cancels the head's older runs too; a label run that is no hold cancels nothing.
        self.assertEqual(self.cancel("held", "push"), ["5", "8"])
        self.assertEqual(self.cancel("held", "label"), ["8"])
        self.assertEqual(self.cancel("check", "label"), [])
        # An older head's run, and a run whose state could not be read, cancel nothing.
        self.assertEqual(self.cancel("stale", "push", head=NEW_HEAD), [])
        self.assertEqual(self.cancel("check", "push", read=False), [])
        # A run that ended in between, and a fork's token, are notices.
        (self.fake / "post-5-cancel.txt").write_text("gh: Cannot cancel a workflow run that is completed. (HTTP 409)\n")
        self.cancel("check", "push")
        (self.fake / "post-5-cancel.txt").write_text("gh: Resource not accessible by integration (HTTP 403)\n")
        self.assertEqual(self.cancel("check", "push"), ["5"])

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
        (self.out / "gate.json").write_text(json.dumps({"decision": "check", "kind": "push", "head": EVENT_HEAD, "read": True}))
        if self.calls.exists():
            self.calls.unlink()
        result = subprocess.run(["bash", str(planted_dir / "ci-targets/cancel-runs.sh"), str(self.out), str(self.out / "gate.json")],
                                env=self.env(), capture_output=True, text=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("46000000009", [call.split()[3].split("/")[-2] for call in self.made() if call.startswith("api -X POST")])

    def test_gate_sh_reads_decides_and_cancels(self):
        self.answers()
        output = self.dir / "output"
        result = self.script("gate.sh", GITHUB_OUTPUT=str(output))
        self.assertEqual(result.returncode, 0, result.stderr)
        lines = dict(line.split("=", 1) for line in output.read_text().splitlines())
        self.assertEqual((lines["decision"], lines["check"]), ("check", "ci-ok"))
        self.assertNotIn("tests", lines)
        self.assertEqual(json.loads((self.dir / "ci-gate-record/gate.json").read_text())["decision"], "check")
        self.assertEqual([call.split()[3].split("/")[-2] for call in self.made() if call.startswith("api -X POST")], ["5"])
        # A draft's run decides draft and still cancels the older head's run.
        result = self.script("gate.sh", payload=event(draft=True), GITHUB_OUTPUT=str(output))
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(json.loads((self.dir / "ci-gate-record/gate.json").read_text())["check"], NOT_TESTED["draft"])
        self.assertEqual([call.split()[3].split("/")[-2] for call in self.made() if call.startswith("api -X POST")], ["5"])

    H1, H2 = "1" * 40, "2" * 40

    def gate_step(self, run_id, event_head, current, runs, *, labels=(), action="synchronize", label=None, checks=()):
        """One run's gate.sh over the stand-in gh: the pull request's head is `current` now, the
        event carries `event_head`, and runs (id, head, status) are this pull request's runs of
        ci.yaml; a run that has not ended lists its gate job as still waiting, unless a test gave it
        jobs of its own (jobs). Returns the decision, the record and the runs it cancelled."""
        pull = {"headRefOid": current, "labels": {"totalCount": len(labels), "nodes": [{"name": name} for name in labels]}}
        (self.fake / "state.json").write_text(json.dumps({"data": {"repository": {"pullRequest": pull}}}))
        mine = {"head_repository": {"full_name": "o/r"}, "pull_requests": [{"number": 42}], "run_attempt": 1}
        (self.fake / "runs.json").write_text(json.dumps({"workflow_runs": [
            {"id": run, "head_sha": head, "status": status, **mine} for run, head, status in runs]}))
        for run, _, status in runs:
            if status != "completed" and not (self.fake / f"jobs-{run}-1.json").exists():
                self.jobs(run, 1, None)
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
        self.assertEqual(self.gate_step(102, H2, H2, runs)[::2], ("check", [101]))
        decision, record, cancelled = self.gate_step(101, H1, H2, runs)
        self.assertEqual((decision, record["head"], cancelled), ("stale", H2, []))
        self.assertEqual(json.loads((self.dir / "ci-gate/pr-state.json").read_text())["head"], H2)
        # H2's run, then a late run of H1 (a higher id): neither cancels the other, and H1's is stale.
        runs = [(201, H2, "in_progress"), (202, H1, "in_progress")]
        self.assertEqual(self.gate_step(201, H2, H2, runs)[::2], ("check", []))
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
        # The hold's end at H2: the run checks the head and posts its plain ci-ok, nothing cancelled.
        self.gate_artifact(305, 1, "check")
        runs = [(305, H2, "completed"), (306, H2, "in_progress")]
        decision, record, cancelled = self.gate_step(306, H2, H2, runs, action="unlabeled", label=HELD,
                                                     checks=[(305, "success")])
        self.assertEqual((decision, record["check"], record["run"], cancelled), ("check", "ci-ok", None, []))
        # A hold over H2 after run 305's pass fails the plain ci-ok, naming that pass.
        decision, record, cancelled = self.gate_step(307, H2, H2, runs + [(307, H2, "in_progress")], labels=[HELD],
                                                     action="labeled", label=HELD, checks=[(305, "success")])
        self.assertEqual((decision, record["check"], record["run"], cancelled), ("held", "ci-ok", 305, [306]))

    def test_a_hold_over_a_run_cancelled_before_its_gate_decided_fails_no_ci_ok(self):
        # #10405's ready run: run 301 of the head reads in_progress, holds no gate record, and its
        # gate job was cancelled before it decided, so it posts no plain pass. The hold's run 302
        # posts the hold's own passing name, fails no ci-ok, and cancels run 301.
        runs = [(301, EVENT_HEAD, "in_progress"), (302, EVENT_HEAD, "in_progress")]
        self.jobs(301, 1, "cancelled", ("test-arm64", "cancelled"))
        decision, record, cancelled = self.gate_step(302, EVENT_HEAD, EVENT_HEAD, runs, labels=[HELD], action="labeled",
                                                     label=HELD)
        self.assertEqual((decision, record["check"], record["run"], cancelled), ("held", NOT_TESTED["held"], None, [301]))
        # The control: while run 301's gate job waits for a runner, its pass could still come, so the
        # hold fails the plain ci-ok, naming it.
        self.jobs(301, 1, None)
        decision, record, cancelled = self.gate_step(302, EVENT_HEAD, EVENT_HEAD, runs, labels=[HELD], action="labeled",
                                                     label=HELD)
        self.assertEqual((decision, record["check"], record["run"], cancelled), ("held", "ci-ok", 301, [301]))

    def test_a_graphql_failure_checks_as_with_no_gate_and_cancels_nothing(self):
        runs = [(101, self.H1, "in_progress"), (102, EVENT_HEAD, "in_progress")]
        self.gate_step(102, EVENT_HEAD, EVENT_HEAD, runs)
        (self.fake / "fail-state.json").write_text("gh: HTTP 502: Bad Gateway\n")
        decision, record, cancelled = self.gate_step(102, EVENT_HEAD, EVENT_HEAD, runs)
        self.assertEqual((decision, record["read"], record["check"], cancelled), ("check", False, "ci-ok", []))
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


unittest.main(argv=[sys.argv[0]], verbosity=2)
PY
