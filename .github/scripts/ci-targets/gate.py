#!/usr/bin/env python3
"""What a pull request's run of .github/workflows/ci.yaml decides, and the name its ci-ok posts under.

A pull request's run whose gate decides `check` runs the cheap checks: targets' selection, pr-title,
build of the reached targets and the reached fast tests; every other decision starts no build and no
test (dispatch://INFRA-6469/spec, R4). The `gate` job of ci.yaml runs
.github/scripts/ci-targets/gate.sh: it reads the pull request (pr-state.sh), runs `decide` here,
and cancels the runs that decision replaces (cancel-runs.sh).
Why: .github/ci-notes/ci-job-targets.md#the-pull-request-gate

decide --event <payload> --state <pr-state.json> --head-runs <file> --out <dir>
  The first row of `decide_run` that matches. It prints the whole record first, as one log line
  `gate-record: <json>` (each attempt's record, which outlives a re-run as the job's log does),
  then writes it to <dir>/gate.json (the newest attempt's file), and appends `decision`, `check`
  (the name ci-ok posts under), `head`, `run` and `why` to $GITHUB_OUTPUT. It reads --head-runs
  where the pull request carries the held label, and refuses to miss it there.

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
# and the actions of a push run and of a label run, which ci.yaml starts on every label.
HELD_LABEL = "merge-window:held"
PUSH_ACTIONS = ("opened", "reopened", "synchronize", "ready_for_review")
LABEL_ACTIONS = ("labeled", "unlabeled")
# The required check, and the names a run whose ci-ok judges nothing posts its verdict under instead.
CHECK = "ci-ok"
NOT_TESTED = {
    "draft": "ci-ok (not tested: a draft)",
    "held": "ci-ok (not tested: the merge window holds this pull request)",
}
DECISIONS = ("check", "draft", "stale", "held")
# The decisions of a run that posts no passing plain ci-ok: a draft's posts under a name of its
# own, and an older head's and a hold's post a failed plain ci-ok, or a hold's a name of its own.
NO_PLAIN_PASS = ("draft", "stale", "held")
# The ends of a gate job after which its attempt posts no passing plain ci-ok: ci-ok judges every
# job it needs, gate among them (ci-ok-judge.sh), so such a gate fails it, and where that gate gave
# no decision ci-ok posts under `ci-ok (not decided: the gate gave no decision)` and build and the
# tests skip.
GATE_JOB_NO_PASS = ("cancelled", "failure")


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
    or `label` for a run of any label's labeled or unlabeled event (LABEL_ACTIONS), which checks
    the head again and decides HELD_LABEL's hold from the labels it reads; the head the event
    carries; and whether the pull request was a draft then. ci.yaml starts the gate on no other
    pull_request event, so any other is refused."""
    pull = event.get("pull_request") if isinstance(event, dict) else None
    if not isinstance(pull, dict):
        raise Refusal("the event payload holds no pull_request, and the gate decides a pull_request run alone")
    action = event.get("action")
    if action in PUSH_ACTIONS:
        kind = "push"
    elif action in LABEL_ACTIONS:
        kind = "label"
    else:
        raise Refusal(f"a pull_request event of action {action!r} has no gate: ci.yaml starts it on "
                      f"{', '.join(PUSH_ACTIONS + LABEL_ACTIONS)} alone")
    head = (pull.get("head") or {}).get("sha")
    if not isinstance(head, str) or not re.fullmatch(r"[0-9a-f]{40}", head):
        raise Refusal(f"the event's pull request head is {head!r}, not a commit id")
    return kind, head, pull.get("draft") is True


def read_state(path):
    """pr-state.sh's read of the pull request, either {"unread": true, "why": ...} or its current
    head and labels. A file of any other shape is a fault of the reader, so it is refused rather
    than read as either."""
    state = read_json(path, "the pull request's state")
    if isinstance(state, dict) and state.get("unread") is True and isinstance(state.get("why"), str):
        return state
    if not (isinstance(state, dict) and isinstance(state.get("head"), str) and re.fullmatch(r"[0-9a-f]{40}", state["head"])
            and isinstance(state.get("labels"), list) and all(isinstance(label, str) for label in state["labels"])):
        raise Refusal(f"the pull request's state ({path}) is neither unread nor a head and its labels: "
                      f"{one_line(json.dumps(state))}")
    return state


NO_RUNS = {"verdicts": [], "runs": []}


def read_head_runs(path):
    """pr-state.sh's read of the head's other runs: each plain ci-ok verdict at the head, one for
    each run of this pull request's ci.yaml (the newest attempt's: GitHub's `filter=latest`), with
    its conclusion (`verdicts`); and each other run of ci.yaml at the head (`runs`) with its status;
    its gate decision, null where the gate job its current attempt carries recorded none; for a run
    that has not ended with no such record, how its current attempt's gate job ended (`gate_job`,
    null while it runs, or where not read); and `read`, false where that record or those jobs could
    not be read. A decision outside DECISIONS, one an earlier version of this gate wrote such as
    `test`, is kept as read, so could_pass counts that run as one whose plain pass could still
    come. Unread as a whole, it holds nothing and says so (`unread`): the gate then counts no pass
    and no run, and a hold fails the plain ci-ok, since a pass it could not read may stand at the
    head."""
    runs = read_json(path, "the head's other runs")
    if isinstance(runs, dict) and runs.get("unread") is True:
        print(f"gate: the head's other runs could not be read ({runs.get('why')}), so none is counted", file=sys.stderr)
        return {**NO_RUNS, "unread": True}
    if not (isinstance(runs, dict) and isinstance(runs.get("verdicts"), list)
            and all(isinstance(verdict, dict) and is_run_id(verdict.get("run")) and isinstance(verdict.get("conclusion"), str)
                    for verdict in runs["verdicts"])
            and isinstance(runs.get("runs"), list)
            and all(isinstance(run, dict) and is_run_id(run.get("id")) and isinstance(run.get("status"), str)
                    and (run.get("decision") is None or isinstance(run.get("decision"), str))
                    and "gate_job" in run and (run["gate_job"] is None or isinstance(run["gate_job"], str))
                    and isinstance(run.get("read"), bool) for run in runs["runs"])):
        raise Refusal(f"the head's other runs ({path}) are neither unread nor verdicts and runs with their status, "
                      f"decision, gate job's end and read flag: {one_line(json.dumps(runs))}")
    return runs


def standing_pass(head_runs):
    """The run whose plain ci-ok is the head's standing pass, or None: the newest verdict at the
    head, leaving out each one the gate failed itself (NO_PLAIN_PASS), where it passed."""
    failed = {run["id"] for run in head_runs["runs"] if run["decision"] in NO_PLAIN_PASS}
    verdicts = sorted((verdict for verdict in head_runs["verdicts"] if verdict["run"] not in failed),
                      key=lambda verdict: verdict["run"])
    if verdicts and verdicts[-1]["conclusion"] == "success":
        return verdicts[-1]["run"]
    return None


def gate_job_ended_with_no_pass(run):
    """Whether a run with no gate record can post no plain pass any more, as its jobs show: its
    record was read and holds none, and its current attempt's gate job ended cancelled or failed
    (GATE_JOB_NO_PASS), as when the run was cancelled before its gate decided (#10405) or its gate
    was cut at its timeout. A gate job that is still queued or running, one GitHub did not list,
    and jobs or a record that could not be read leave it a run that could pass."""
    return run["decision"] is None and run["read"] and run["gate_job"] in GATE_JOB_NO_PASS


def could_pass(head_runs):
    """The head's other runs that have not ended and whose plain ci-ok could still pass, oldest
    first: each but those that decided one of NO_PLAIN_PASS and those with no record whose gate job
    ended with no pass (gate_job_ended_with_no_pass), so those that decided `check` and those whose
    decision is unknown (no record yet, one that could not be read, or one of an earlier version of
    this gate). A run that decided `draft`, `held` or `stale` posts no plain pass, nor does one
    whose gate job was cancelled or failed, so a hold over it needs no failing ci-ok of its own."""
    return [run["id"] for run in head_runs["runs"] if run["status"] != "completed"
            and run["decision"] not in NO_PLAIN_PASS and not gate_job_ended_with_no_pass(run)]


def decide_run(event_head, draft, state, head_runs):
    """The gate's decision, (decision, check, head, run, why): the first row that matches of the
    table in .github/ci-notes/ci-job-targets.md#the-pull-request-gate, which keeps the hold of
    dispatch://INFRA-7964/spec ("The CI gate"): `check` alone starts build and the test jobs, so a hold
    starts no test (dispatch://INFRA-6469/spec, R4), with a draft's run first.
    check is the name ci-ok posts its verdict under: the plain ci-ok where the run checks its head,
    or where it must fail it (an older head; a hold over a head whose ci-ok passed or could still
    pass); else a name of its own, so no failed ci-ok stands for a head that was not checked. head
    is the pull request's current head (the event's where the state is unread or the run is a
    draft's), run the run that the decision names."""
    if draft:
        return ("draft", NOT_TESTED["draft"], event_head, None, f"the pull request was a draft when this run's event "
                "came; marking it ready starts the run that decides")
    if state.get("unread"):
        return ("check", CHECK, event_head, None, f"the pull request's state could not be read ({state['why']}), so this "
                "run checks its head as it would with no gate")
    head = state["head"]
    if head != event_head:
        return ("stale", CHECK, head, None, f"this run's head {event_head} is no longer the pull request's head: a newer "
                f"head exists, {head}, whose own run checks it")
    if HELD_LABEL in state["labels"]:
        passed = standing_pass(head_runs)
        going = could_pass(head_runs)
        if passed or going or head_runs.get("unread"):
            held_over = (f"run {passed}'s pass" if passed else f"the pass run {going[0]} could still post" if going
                         else "any pass, which could not be read,")
            return ("held", CHECK, head, passed or (going[0] if going else None), f"the merge window holds this pull "
                    f"request (label {HELD_LABEL}), so this run's ci-ok fails so that {held_over} at {head} does not "
                    "admit it to the queue while held; the merge-window check run names the holder")
        return ("held", NOT_TESTED["held"], head, None, f"the merge window holds this pull request (label {HELD_LABEL}); "
                "the merge-window check run names the holder")
    return ("check", CHECK, head, None, f"{head} is the pull request's head and no hold stands: this run's cheap checks "
            "(targets, pr-title, build and the reached fast tests) decide its ci-ok")


def decide(args):
    kind, event_head, draft = gate_event(read_json(args.event, "the event payload"))
    state = read_state(args.state)
    head_runs = NO_RUNS
    if not draft and not state.get("unread") and HELD_LABEL in state["labels"]:
        head_runs = read_head_runs(args.head_runs)
    decision, check, head, run, why = decide_run(event_head, draft, state, head_runs)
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
    outputs = {"decision": decision, "check": check, "head": head, "run": "" if run is None else str(run), "why": why}
    output = os.environ.get("GITHUB_OUTPUT")
    if output:
        with open(output, "a") as handle:
            handle.writelines(f"{name}={value}\n" for name, value in outputs.items())
    summary = os.environ.get("GITHUB_STEP_SUMMARY")
    if summary:
        with open(summary, "a") as handle:
            handle.write(f"**{decision}** (`{check}`): {why}\n")
    print(f"gate: {decision}: {why}", file=sys.stderr)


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
