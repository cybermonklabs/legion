#!/usr/bin/env python3
"""Whether a pull request's run of .github/workflows/ci.yaml tests its head, and what an approval does.

The `gate` job of ci.yaml runs .github/scripts/ci-targets/gate.sh: it reads the pull request
(pr-state.sh), runs `decide` here, and cancels the runs that decision replaces (cancel-runs.sh).
.github/workflows/ci-approved.yaml runs start-approved-tests.sh, which runs `approved` here.
Why: .github/ci-notes/ci-job-targets.md#the-pull-request-gate

decide --event <payload> --state <pr-state.json> --head-runs <file> --out <dir>
  The first row of `decide_run` that matches. It prints the whole record first, as one log line
  `gate-record: <json>` (each attempt's record, which outlives a re-run as the job's log does),
  then writes it to <dir>/gate.json (the newest attempt's file), and appends `decision`, `tests`
  (`none` where the run tests nothing, else empty), `check` (the name ci-ok posts under), `head`,
  `run` and `why` to $GITHUB_OUTPUT. It reads --head-runs on a run of the held label's event and
  where the pull request carries that label, and refuses to miss it there.

approved --state <pr-state.json> --head-runs <file>
  Prints one JSON object: what ci-approved.yaml does for the pull request's current head.

record --log <file> --run-id <id> --run-attempt <n>
  Reads one attempt's record from its gate job's log, as GitHub serves it: prints the record, or
  refuses with UNREAD where the log holds no `gate-record:` line, more than one, one that is not a
  gate record, or one of another run or attempt (`read_record`). The contract INFRA-7964's
  ci-gate checker reads by.

A refusal prints an ::error:: line and exits 1.
"""

import argparse
import json
import os
import re
import sys
from pathlib import Path

# The label the merge window writes while it holds a pull request (dispatch://INFRA-7964/spec#b-r-ci-gate),
# the actions of a push run, and the review decision GitHub gives a pull request whose required
# review stands.
HELD_LABEL = "merge-window:held"
PUSH_ACTIONS = ("opened", "reopened", "synchronize", "ready_for_review")
LABEL_ACTIONS = ("labeled", "unlabeled")
APPROVED = "APPROVED"
# The required check, and the names a run that tested nothing posts its verdict under instead.
CHECK = "ci-ok"
NOT_TESTED = {
    "draft": "ci-ok (not tested: a draft)",
    "held": "ci-ok (not tested: the merge window holds this pull request)",
    "unapproved": "ci-ok (not tested: needs an approving review at this head)",
}
DECISIONS = ("test", "tested-before", "draft", "stale", "held", "testing-now", "unapproved")
# The decisions whose plain ci-ok reports no test of their own: the gate failed it itself (a hold,
# an older head), or re-posted an earlier run's pass (tested-before).
NOT_A_TEST = ("held", "stale", "tested-before")
# The decisions of a run that an approval re-runs: the run that its new attempt then tests.
RERUN = ("unapproved", "held")


def reruns(run):
    """Whether an approval re-runs this run of the head: its new attempt's gate decides again, from
    the pull request as it is then, and tests the head. A run whose gate tested nothing for want of
    an approval or for a hold (RERUN); and a run that ended with no record that tested nothing, as
    its jobs show (pr-state.sh reads them for a run that ended, not skipped, with no record): its
    gate job ended `cancelled` or `failure` (cancelled before it decided, cut at its timeout, failed
    before its record, or its record's upload failed) and no test job started, so it tested nothing
    (a gate cut or failed lets the tests run as with no gate, so the test jobs are counted); and its
    targets job did not skip, so its event is no draft's and no other label's, whose new attempt
    would test nothing again (on #10405, the ready run that a re-run of the draft's run cancelled in
    their concurrency group). Never a run that decided `test`, a draft's run, or a run with no
    record whose jobs do not show that it tested nothing."""
    if run["decision"] is None:
        jobs = run["jobs"] or {}
        return (run["status"] == "completed" and jobs.get("gate") in ("cancelled", "failure")
                and jobs.get("tests_started") == 0 and jobs.get("targets") not in (None, "skipped"))
    return run["decision"] in RERUN


class Refusal(Exception):
    pass


def one_line(text):
    return " ".join(text.split())


def read_json(path, what):
    try:
        return json.loads(Path(path).read_text())
    except (OSError, ValueError) as error:
        raise Refusal(f"{what} ({path}) could not be read as JSON: {one_line(str(error))}")


def is_run_id(value):
    return isinstance(value, int) and not isinstance(value, bool) and value > 0


def gate_event(event):
    """The run a pull_request event starts, from its payload: `push` for a push run (PUSH_ACTIONS)
    or `held-label` for a run of HELD_LABEL's labeled or unlabeled event; the head the event
    carries; and whether the pull request was a draft then. ci.yaml starts the gate on no other
    pull_request event, so any other is refused."""
    pull = event.get("pull_request") if isinstance(event, dict) else None
    if not isinstance(pull, dict):
        raise Refusal("the event payload holds no pull_request, and the gate decides a pull_request run alone")
    action = event.get("action")
    label = (event.get("label") or {}).get("name")
    if action in PUSH_ACTIONS:
        kind = "push"
    elif action in LABEL_ACTIONS and label == HELD_LABEL:
        kind = "held-label"
    else:
        raise Refusal(f"a pull_request event of action {action!r}{f' for label {label!r}' if label else ''} has no gate: "
                      f"ci.yaml starts it on {', '.join(PUSH_ACTIONS)} and on {HELD_LABEL}'s "
                      f"{' and '.join(LABEL_ACTIONS)} alone")
    head = (pull.get("head") or {}).get("sha")
    if not isinstance(head, str) or not re.fullmatch(r"[0-9a-f]{40}", head):
        raise Refusal(f"the event's pull request head is {head!r}, not a commit id")
    return kind, head, pull.get("draft") is True


def read_state(path):
    """pr-state.sh's read of the pull request, either {"unread": true, "why": ...} or its current
    head, labels, review decision, draft flag and state. A file of any other shape is a fault of
    the reader, so it is refused rather than read as either."""
    state = read_json(path, "the pull request's state")
    if isinstance(state, dict) and state.get("unread") is True and isinstance(state.get("why"), str):
        return state
    if not (isinstance(state, dict) and isinstance(state.get("head"), str) and re.fullmatch(r"[0-9a-f]{40}", state["head"])
            and isinstance(state.get("labels"), list) and all(isinstance(label, str) for label in state["labels"])
            and (state.get("review_decision") is None or isinstance(state.get("review_decision"), str))
            and isinstance(state.get("draft"), bool) and isinstance(state.get("state"), str)):
        raise Refusal(f"the pull request's state ({path}) is neither unread nor a head, its labels, its review decision, "
                      f"its draft flag and its state: {one_line(json.dumps(state))}")
    return state


NO_RUNS = {"verdicts": [], "runs": []}


def read_head_runs(path):
    """pr-state.sh's read of the head's other runs: each plain ci-ok verdict at the head, one for
    each run of this pull request's ci.yaml (the newest attempt's: GitHub's `filter=latest`), with
    its conclusion (`verdicts`); and each other run of ci.yaml at the head with its status, its gate
    decision, null where the gate job its current attempt carries recorded none, for a run that
    ended, not skipped, with no record how its gate and targets jobs ended and how many test jobs
    started, else null, and `read`, false where that record or those jobs could not be read: such
    a run may test, so an approval waits for it or starts nothing, and a hold's end that would test
    counts it as testing while it runs (`unread_going`) (`runs`). Unread as a whole,
    it holds nothing and says so (`unread`): the gate then counts no pass and no run, and a hold
    fails the plain ci-ok, since a pass it could not read may stand at the head."""
    runs = read_json(path, "the head's other runs")
    if isinstance(runs, dict) and runs.get("unread") is True:
        print(f"gate: the head's other runs could not be read ({runs.get('why')}), so none is counted", file=sys.stderr)
        return {**NO_RUNS, "unread": True}
    if not (isinstance(runs, dict) and isinstance(runs.get("verdicts"), list)
            and all(isinstance(verdict, dict) and is_run_id(verdict.get("run")) and isinstance(verdict.get("conclusion"), str)
                    for verdict in runs["verdicts"])
            and isinstance(runs.get("runs"), list)
            and all(isinstance(run, dict) and is_run_id(run.get("id")) and isinstance(run.get("status"), str)
                    and (run.get("decision") is None or run.get("decision") in DECISIONS)
                    and isinstance(run.get("read"), bool)
                    and "jobs" in run and (run["jobs"] is None or (
                        isinstance(run["jobs"], dict) and set(run["jobs"]) == {"gate", "targets", "tests_started"}
                        and all(run["jobs"][job] is None or isinstance(run["jobs"][job], str) for job in ("gate", "targets"))
                        and isinstance(run["jobs"]["tests_started"], int) and not isinstance(run["jobs"]["tests_started"], bool)))
                    for run in runs["runs"])):
        raise Refusal(f"the head's other runs ({path}) are neither unread nor verdicts and runs with their status, "
                      f"decision, jobs and read flag: {one_line(json.dumps(runs))}")
    return runs


def standing_pass(head_runs):
    """The run whose plain ci-ok is the head's standing pass, or None: the newest verdict at the
    head, leaving out each one that reports no test of its own (NOT_A_TEST), where it passed."""
    not_a_test = {run["id"] for run in head_runs["runs"] if run["decision"] in NOT_A_TEST}
    verdicts = sorted((verdict for verdict in head_runs["verdicts"] if verdict["run"] not in not_a_test),
                      key=lambda verdict: verdict["run"])
    if verdicts and verdicts[-1]["conclusion"] == "success":
        return verdicts[-1]["run"]
    return None


def held_cutoff(head_runs):
    """The id of the head's newest run that decided `held`, 0 where none did. That run cancelled
    each older run of its head (cancel-runs.sh), and a cancelled run reads in_progress for minutes
    while its ci-ok waits for a runner, so an older run tests nothing more and its verdict will fail."""
    return max((run["id"] for run in head_runs["runs"] if run["decision"] == "held"), default=0)


def live_tests(head_runs):
    """The head's other runs that decided `test` and that no later hold cancelled (held_cutoff),
    newest first."""
    held = held_cutoff(head_runs)
    return sorted((run for run in head_runs["runs"] if run["decision"] == "test" and run["id"] > held),
                  key=lambda run: run["id"], reverse=True)


def unread_going(head_runs):
    """The ids of the head's other runs that have not ended, whose record could not be read, and
    that no later hold cancelled (held_cutoff), newest first: each may test the head now."""
    held = held_cutoff(head_runs)
    return sorted((run["id"] for run in head_runs["runs"]
                   if not run["read"] and run["status"] != "completed" and run["id"] > held), reverse=True)


# The decisions of a run whose plain ci-ok can still pass: it tests, or it re-posts the head's
# standing pass.
CAN_PASS = ("test", "tested-before")


def could_pass(head_runs, state):
    """The head's other runs that have not ended and whose plain ci-ok could still pass, oldest
    first: those that decided one of CAN_PASS, and those whose decision is unknown, at any review
    state. A run that decided `draft`, `unapproved`, `held`, `stale` or `testing-now` posts no
    plain pass, so a hold over it needs no failing ci-ok of its own: one would stay the head's
    verdict after the hold ends wherever the hold's end posts under a name of its own, as
    `ci-ok (not tested: needs an approving review at this head)` on an unapproved head.

    An unknown decision (no record yet, or one that could not be read) counts whatever the review
    says, because a run can still decide `test` on an unapproved head: `decide_run` tests where it
    cannot read the pull request's state, before it reads the approval, and the approval's workflow
    starts no re-run under a hold."""
    return [run["id"] for run in head_runs["runs"] if run["status"] != "completed"
            and (run["decision"] in CAN_PASS or run["decision"] is None)]


def decide_run(kind, event_head, draft, state, head_runs):
    """The gate's decision, (decision, check, head, run, why): the first row of "What a run does"
    in dispatch://INFRA-7964/spec ("The CI gate") that matches, with the approval gate of
    INFRA-6469 (dispatch://INFRA-6469/ask/22e20d53-124b-4d57-930a-a5d3e84e8ab8) as the row before
    the last, and a draft's run first. check is the name ci-ok posts its verdict under: the plain
    ci-ok only where the run tests, re-posts the head's standing pass, or must fail it (an older
    head; a hold over a head whose ci-ok passed); else a name of its own, so no failed ci-ok stands
    for a head that was not tested. head is the pull request's current head (the event's where the
    state is unread or the run is a draft's), run the run that the decision names."""
    if draft:
        return ("draft", NOT_TESTED["draft"], event_head, None, f"the pull request was a draft when this run's event "
                "came; marking it ready starts the run that decides")
    if state.get("unread"):
        return ("test", CHECK, event_head, None, f"the pull request's state could not be read ({state['why']}), so this "
                "run tests its head as it would with no gate")
    head = state["head"]
    if head != event_head:
        return ("stale", CHECK, head, None, f"this run's head {event_head} is no longer the pull request's head: a newer "
                f"head exists, {head}, whose own run tests it")
    if HELD_LABEL in state["labels"]:
        passed = standing_pass(head_runs)
        going = could_pass(head_runs, state)
        if passed or going or head_runs.get("unread"):
            held_over = (f"run {passed}'s pass" if passed else f"the pass run {going[0]} could still post" if going
                         else "any pass, which could not be read,")
            return ("held", CHECK, head, passed or (going[0] if going else None), f"the merge window holds this pull "
                    f"request (label {HELD_LABEL}), so this run ran no test, and its ci-ok fails so that {held_over} at "
                    f"{head} does not admit it to the queue while held; the merge-window check run names the holder")
        return ("held", NOT_TESTED["held"], head, None, f"the merge window holds this pull request (label {HELD_LABEL}), "
                "so this run ran no test; the merge-window check run names the holder")
    if kind == "held-label":
        passed = standing_pass(head_runs)
        if passed:
            return ("tested-before", CHECK, head, passed, f"run {passed} tested {head} and its ci-ok, the head's newest "
                    "verdict that tested, passed, so the hold's end needs no second test of it")
        testing = [run["id"] for run in live_tests(head_runs) if run["status"] != "completed"]
        if testing:
            return ("testing-now", f"ci-ok (run {testing[0]} tests this head)", head, testing[0],
                    f"run {testing[0]} tests {head} now, and its ci-ok is the head's verdict")
    if state["review_decision"] != APPROVED:
        return ("unapproved", NOT_TESTED["unapproved"], head, None, f"not tested: {head} needs an approving review. A "
                "pull request's CI runs its test jobs once an approving review stands on it (GitHub's review decision "
                f"reads {state['review_decision'] or 'none'} now); the approval re-runs this run, which then tests the head")
    # At the hold's end, a run of the head that has not ended and whose record could not be read
    # may test it now: this run starts no second test.
    going = unread_going(head_runs) if kind == "held-label" else []
    if going:
        return ("testing-now", f"ci-ok (run {going[0]} may test this head)", head, going[0],
                f"run {going[0]} of {head} has not ended and its record could not be read, so it may test {head} "
                f"now, and this run starts no second test of it; where run {going[0]} tests nothing, re-run this run "
                "once it ends")
    return ("test", CHECK, head, None, f"{head} is the pull request's head, an approving review stands, and no hold does")


def decide(args):
    kind, event_head, draft = gate_event(read_json(args.event, "the event payload"))
    state = read_state(args.state)
    head_runs = NO_RUNS
    if not draft and not state.get("unread") and (kind == "held-label" or HELD_LABEL in state["labels"]):
        head_runs = read_head_runs(args.head_runs)
    decision, check, head, run, why = decide_run(kind, event_head, draft, state, head_runs)
    record = {"decision": decision, "check": check, "kind": kind, "head": head, "event_head": event_head, "run": run,
              "why": why, "read": not state.get("unread"), "run_id": os.environ.get("GITHUB_RUN_ID", ""),
              "run_attempt": os.environ.get("GITHUB_RUN_ATTEMPT", "")}
    # The record of this attempt that outlives a re-run: GitHub deletes a re-run job's artifacts of
    # the attempt before, and keeps each attempt's job log, so the whole record is this one line,
    # printed before anything here can fail. ci-gate-<attempt> keeps the newest attempt's file.
    print(f"{RECORD_PREFIX}{json.dumps(record, sort_keys=True, separators=(',', ':'))}", file=sys.stderr, flush=True)
    out = Path(args.out)
    out.mkdir(parents=True, exist_ok=True)
    (out / "gate.json").write_text(json.dumps(record, indent=2, sort_keys=True) + "\n")
    outputs = {"decision": decision, "tests": "" if decision == "test" else "none", "check": check, "head": head,
               "run": "" if run is None else str(run), "why": why}
    output = os.environ.get("GITHUB_OUTPUT")
    if output:
        with open(output, "a") as handle:
            handle.writelines(f"{name}={value}\n" for name, value in outputs.items())
    summary = os.environ.get("GITHUB_STEP_SUMMARY")
    if summary:
        with open(summary, "a") as handle:
            handle.write(f"**{decision}** (`{check}`): {why}\n")
    print(f"gate: {decision}: {why}", file=sys.stderr)


def approved(args):
    """What an approval's run (ci-approved.yaml) does for the pull request's current head, printed
    as one JSON object: `rerun` the head's newest run that an approval re-runs (`reruns`),
    `cancel-rerun` that run where it has not ended (it tests nothing, so its cancel loses nothing),
    `wait` for a run of the head that has not decided (its gate reads the approval), `fail` where
    the state or the runs could not be read, or `none`, each with why."""
    state = read_state(args.state)
    raw = read_json(args.head_runs, "the head's other runs")
    head_runs = read_head_runs(args.head_runs)

    def answer(action, why, run=None):
        print(json.dumps({"action": action, "run": run, "why": why}, sort_keys=True))

    if state.get("unread"):
        return answer("fail", f"the pull request's state could not be read ({state['why']})")
    if isinstance(raw, dict) and raw.get("unread") is True:
        return answer("fail", f"the head's runs could not be read ({raw.get('why')})")
    head = state["head"]
    if state["state"] != "OPEN" or state["draft"]:
        return answer("none", f"the pull request is {'a draft' if state['draft'] else state['state'].lower()}: its "
                      "next ready run decides")
    if HELD_LABEL in state["labels"]:
        return answer("none", f"the merge window holds the pull request ({HELD_LABEL}): the label's removal starts its test")
    if state["review_decision"] != APPROVED:
        return answer("none", f"no approving review stands (GitHub's review decision reads "
                      f"{state['review_decision'] or 'none'})")
    passed = standing_pass(head_runs)
    if passed:
        return answer("none", f"run {passed} tested {head} and its ci-ok passed")
    runs = sorted(head_runs["runs"], key=lambda run: run["id"], reverse=True)
    tested = live_tests(head_runs)
    if tested:
        verb = "tests" if tested[0]["status"] != "completed" else "tested"
        return answer("none", f"run {tested[0]['id']} {verb} {head}; its result is the head's")
    pending = [run for run in runs if run["status"] != "completed" and run["decision"] is None]
    if pending:
        return answer("wait", f"run {pending[0]['id']} of {head} has not decided yet; its gate reads the approval",
                      pending[0]["id"])
    unread = [run for run in runs if not run["read"]]
    if unread:
        return answer("fail", f"the record of run {unread[0]['id']} of {head} could not be read, and that run may have "
                      "tested it")
    gated = [run for run in runs if reruns(run)]
    if not gated:
        return answer("none", f"no run of {head} can test it on a re-run: GitHub starts no pull_request run for a head "
                      "that conflicts with its base, a draft's run tests nothing on a re-run, and another label's run "
                      "skips every job; a push starts the head's run")
    what = f"decided {gated[0]['decision']}" if gated[0]["decision"] else "ended with no gate record and no test job started"
    if gated[0]["status"] != "completed":
        return answer("cancel-rerun", f"run {gated[0]['id']} {what} at {head} and has not ended", gated[0]["id"])
    return answer("rerun", f"run {gated[0]['id']} {what} at {head}, before the approval", gated[0]["id"])


RECORD_PREFIX = "gate-record: "
RECORD_FIELDS = {"decision", "check", "kind", "head", "event_head", "run", "why", "read", "run_id", "run_attempt"}


def read_record(text, run_id, run_attempt):
    """The record of one attempt from its gate job's log text: the one line holding
    `gate-record: <json>` (a log line may lead with GitHub's timestamp), every field of gate.json,
    naming that run and attempt. A log with none, more than one, one that is not that JSON, or one
    of another run or attempt is unread (Refusal, prefixed UNREAD), never a decision."""
    lines = [line.split(RECORD_PREFIX, 1)[1] for line in text.splitlines() if RECORD_PREFIX in line]
    if not lines:
        raise Refusal(f"UNREAD: run {run_id} attempt {run_attempt}: its gate log holds no {RECORD_PREFIX.strip()} line")
    if len(lines) > 1:
        raise Refusal(f"UNREAD: run {run_id} attempt {run_attempt}: its gate log holds {len(lines)} "
                      f"{RECORD_PREFIX.strip()} lines, not one")
    try:
        record = json.loads(lines[0])
    except ValueError as error:
        raise Refusal(f"UNREAD: run {run_id} attempt {run_attempt}: its {RECORD_PREFIX.strip()} line is no JSON ({error})")
    if not isinstance(record, dict) or set(record) != RECORD_FIELDS or record.get("decision") not in DECISIONS:
        raise Refusal(f"UNREAD: run {run_id} attempt {run_attempt}: its {RECORD_PREFIX.strip()} line is no gate record: "
                      f"{one_line(lines[0])[:200]}")
    if (str(record["run_id"]), str(record["run_attempt"])) != (str(run_id), str(run_attempt)):
        raise Refusal(f"UNREAD: run {run_id} attempt {run_attempt}: its {RECORD_PREFIX.strip()} line names run "
                      f"{record['run_id']} attempt {record['run_attempt']}")
    return record


def record_command(args):
    print(json.dumps(read_record(Path(args.log).read_text(errors="replace"), args.run_id, args.run_attempt), sort_keys=True))



def main(argv):
    parser = argparse.ArgumentParser(description=__doc__.split("\n", 1)[0])
    commands = parser.add_subparsers(dest="command", required=True)
    decider = commands.add_parser("decide")
    decider.add_argument("--event", required=True, help="the event payload, GITHUB_EVENT_PATH")
    decider.add_argument("--state", required=True, help="pr-state.sh's pr-state.json")
    decider.add_argument("--head-runs", required=True, help="pr-state.sh's head-runs.json, read where it is due")
    decider.add_argument("--out", required=True, help="where gate.json goes")
    decider.set_defaults(run=decide)
    approver = commands.add_parser("approved")
    approver.add_argument("--state", required=True, help="pr-state.sh's pr-state.json")
    approver.add_argument("--head-runs", required=True, help="pr-state.sh's head-runs.json")
    approver.set_defaults(run=approved)
    reader = commands.add_parser("record")
    reader.add_argument("--log", required=True, help="one attempt's gate job log, as GitHub serves it")
    reader.add_argument("--run-id", required=True)
    reader.add_argument("--run-attempt", required=True)
    reader.set_defaults(run=record_command)
    args = parser.parse_args(argv)
    try:
        args.run(args)
    except Refusal as refusal:
        print(f"::error::{refusal}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
