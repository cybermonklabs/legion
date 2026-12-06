#!/usr/bin/env python3
"""The API record channel probe's own reading of its two job logs.

An experiment, deleted with the probe before its branch's work completes. It is not ci-reading.py,
it delivers no part of the reader, and its PASS is evidence about the log channel in the probe's
three cases alone, never a pass of c-records or of the reading. .github/workflows/api-record-proof.yaml
says what each case does, and .github/scripts/api-record-channel-proof.cjs what a row holds.

What it reads. Each job's log as GitHub serves it, fetched after the run, for example:
    gh run list --repo <owner>/<repo> --branch legion/INFRA-8193 --workflow api-record-proof.yaml \\
        --limit 1 --json databaseId,attempt,conclusion
    gh api "repos/<owner>/<repo>/actions/runs/<run id>/jobs" \\
        --jq '.jobs[] | [.id, .name, .conclusion] | @tsv'
    gh api --allow-escape-sequences "repos/<owner>/<repo>/actions/jobs/<job id>/logs" > <case>.log
Each line loses the timestamp the runner put on it (TSRE below, the reading's own pattern), then
every ANSI escape sequence; a line with no timestamp is read no further. A line whose rest starts
with `api-record-channel: ` is a prefixed line, and only a prefixed line can be a record.

Whose records. A job's records are the prefixed lines whose uuid is that of the job's one open
row: a well-formed open whose run and job_id are the run and job ids given (and whose attempt is
the attempt, when one is given). No such open, or two that differ, and the job reads UNKNOWN. A
prefixed line under any other uuid, or that is no JSON object, is no record: the reading prints
`not a record: uuid <x> is not this job's` for it, counts nothing of it, and the job can still read
COMPLETE. So a row a caller printed out of a body it read, as case 3's step does, is no record.

What a job's records must be. Under the job's uuid, a line that is no well-formed row, or names
another run, attempt or job, a seq that repeats with different content, or a seq lower than one
before it in the log makes the job INVALID: those are no rows the job wrote. A seq repeated with
the same content is one row printed twice, read once. Else a seq missing below the highest, no
close, two closes, a row past the close, or a close whose counts (explicit and undici starts and
responses) or last_seq are not those of the records before it makes the job INCOMPLETE. Else the
job is COMPLETE. So a row forged under the job's own uuid, by one who read the live log, reads
INVALID or INCOMPLETE, never COMPLETE with changed counts.

What each case must show, besides. A call's records share its request id, method and route, come
in the order explicit start, undici start, undici response, explicit response, and the two
responses name one status.
  capture (cases 1 and 3): COMPLETE; GET /repos/{owner}/{repo} and POST /markdown/raw, each once,
  each with all four rows and a 200, and no other call; the caller's PASS line of case 1 and of
  case 3; the forged row whose uuid and seq case 3's PASS line names, standing at a log line's
  start and read as no record (else the risk of a caller that prints what it read went untried);
  no `channel-proof FAIL` line.
  cancel (case 2): INCOMPLETE for no reason but its missing close, read with its run and job ids,
  never COMPLETE: a job with no close is no complete record, and a job with no row is no zero; GET
  /repos/{owner}/{repo} once with all four rows and a 200; the force-cancel's explicit start after
  that GET's explicit response, and a 202 where its response row came before the cancellation; no
  other call; no `channel-proof FAIL` line (the step prints one when its hold ends uncancelled).

Usage:
    api-record-channel-read.py --run-id <id> [--run-attempt <n>]
        [--capture-job-id <id> --capture-log <path>] [--cancel-job-id <id> --cancel-log <path>]
    api-record-channel-read.py --inventory <file.json>
        {"run_id": 1, "run_attempt": 1, "jobs": {"capture": {"id": 2, "log": "capture.log"},
         "cancel": {"id": 3, "log": "cancel.log"}}}, each log path relative to the file
    api-record-channel-read.py --self-test
Exit 0 when each job given reads as its case expects, 1 when one does not, 2 on a usage error.

--self-test runs the workflow's own run: bodies, read from its file, each under a stand-in
Runner.Worker (bash under that name, as .github/scripts/gh-read.test.sh makes one) whose step
shell writes into a pipe, against a stand-in GitHub API on 127.0.0.1 that cancels the step's
process group a moment after it accepts the force-cancel. It reads the logs those steps wrote, then
variants of them that must, or must not, fail. It needs bash, node, jq and PyYAML, and makes no
call to GitHub.

Limits. It trusts a record by its shape, the open's uuid and an unbroken seq: any process that can
write to a step's pipe can write the open and every row after it, and a forger who writes the
job's next row before the job does is told apart only by the repeat the job's own row then makes.
It checks no digest and no contract, reads one attempt of one run, and cannot see a job's
conclusion: that case 2 ended in a cancellation, and not in the job's timeout, is the jobs API's
`conclusion` (`cancelled`), which the caller reads.
"""

from __future__ import annotations

import argparse
import json
import os
import re
import shutil
import signal
import subprocess
import sys
import tempfile
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

PREFIX = "api-record-channel: "
# The runner's timestamp, as the reading strips it, and any ANSI escape sequence after it.
TSRE = re.compile(r"^\d{4}-\d\d-\d\dT[\d:.]+Z ?")
ANSI = re.compile(r"\x1b\[[0-?]*[ -/]*[@-~]")
UUID = re.compile(r"[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}")
METHOD = re.compile(r"[A-Z]+")
DIGITS = re.compile(r"[0-9]+")
RATE = {"limit", "remaining", "used", "reset", "resource"}
BASE_KEYS = {"v", "uuid", "seq", "kind", "run", "attempt", "job", "job_id"}
CALL_KEYS = BASE_KEYS | {"via", "request", "method", "route"}
COUNTS = ("requests", "responses", "undici_starts", "undici_responses", "last_seq")
KEYS = {"open": BASE_KEYS, "start": CALL_KEYS, "response": CALL_KEYS | {"status", "rate"},
        "close": BASE_KEYS | set(COUNTS)}
SLOTS = (("explicit", "start"), ("undici", "start"), ("undici", "response"), ("explicit", "response"))
KNOWN = ("GET", "/repos/{owner}/{repo}")
FORGE = ("POST", "/markdown/raw")
CANCEL = ("POST", "/repos/{owner}/{repo}/actions/runs/{run_id}/force-cancel")
REDIRECTED_PASS = ("channel-proof PASS redirected: the captured stdout is the repository's JSON and holds no "
                   "row, and the redirected stderr holds no row")
FORGE_PASS = re.compile(r"channel-proof PASS forge: the rendered body holds forged row uuid (\S+) seq "
                        r"([0-9]+) as a line of its own, and the step printed that line alone")
FAILED = re.compile(r"(?:##\[error\])?channel-proof FAIL ")
VERDICT_NOTE = ("channel evidence for the probe's cases only: not ci-reading.py, and no pass of c-records "
                "or of the reading")


def indented(lines: list[str]) -> list[str]:
    return [f"  {line}" for line in lines]


def named(pair: tuple[str, str]) -> str:
    return " ".join(pair)


def is_count(value: object) -> bool:
    return isinstance(value, int) and not isinstance(value, bool) and value >= 0


def row_fault(row: object) -> str | None:
    """Why a parsed line is no well-formed row of the probe's, or None for one."""
    if not isinstance(row, dict):
        return "a row that is not a JSON object"
    kind = row.get("kind")
    if kind not in KEYS:
        return "a row of no kind the probe writes"
    if set(row) != KEYS[kind]:
        return f"a {kind} row whose keys differ from the probe's by {sorted(set(row) ^ KEYS[kind])}"
    if isinstance(row["v"], bool) or row["v"] != 1:
        return "a row of another version"
    if not is_count(row["seq"]) or row["seq"] < 1:
        return "a row whose seq is not a whole number from 1"
    for key in ("uuid", "run", "attempt", "job", "job_id"):
        if not isinstance(row[key], str) or not row[key]:
            return f"a row whose {key} is not a string"
    if not UUID.fullmatch(row["uuid"]):
        return "a row whose uuid is not a lowercase UUID"
    if kind == "open":
        return None
    if kind == "close":
        if not all(is_count(row[key]) for key in COUNTS):
            return "a close whose counts are not whole numbers"
        return None
    if row["via"] not in ("explicit", "undici"):
        return "a row whose via is neither explicit nor undici"
    if not isinstance(row["request"], str) or not UUID.fullmatch(row["request"]):
        return "a row whose request is not a lowercase UUID"
    if not isinstance(row["method"], str) or not METHOD.fullmatch(row["method"]):
        return "a row whose method is not an upper-case word"
    if not isinstance(row["route"], str) or not row["route"].startswith("/"):
        return "a row whose route does not start with /"
    if kind == "response":
        if not is_count(row["status"]):
            return "a response whose status is not a whole number"
        rate = row["rate"]
        if not isinstance(rate, dict) or set(rate) != RATE or not all(
                value is None or isinstance(value, str) for value in rate.values()):
            return "a response whose rate is not the five x-ratelimit headers"
    return None


def read_log(path: Path) -> list[tuple[int, str]]:
    """Each timestamped line of the log, by its number, with the timestamp and escape sequences off."""
    found = []
    text = path.read_text(encoding="utf-8-sig", errors="replace")
    for number, raw in enumerate(text.split("\n"), 1):
        raw = raw.removesuffix("\r")
        stamp = TSRE.match(raw)
        if stamp is not None:
            found.append((number, ANSI.sub("", raw[stamp.end():])))
    return found


def parsed(text: str) -> object:
    try:
        return json.loads(text[len(PREFIX):])
    except ValueError:
        return None


def tally(rows: list[dict], via: str, kind: str) -> int:
    return sum(1 for row in rows if row["kind"] == kind and row.get("via") == via)


class JobReading:
    """One job's records under its open's uuid, the prefixed lines that are none, and why the job
    is not COMPLETE."""

    def __init__(self, lines: list[str]) -> None:
        self.lines = lines
        self.unknown: list[str] = []
        self.invalid: list[str] = []
        self.incomplete: list[str] = []
        self.notes: list[str] = []
        self.outsiders: list[tuple[int, object]] = []
        self.records: list[dict] = []
        self.uuid: str | None = None
        self.attempt: str | None = None

    @property
    def verdict(self) -> str:
        if self.unknown:
            return "UNKNOWN"
        if self.invalid:
            return "INVALID"
        return "INCOMPLETE" if self.incomplete else "COMPLETE"

    def line(self, head: str) -> str:
        verdict = self.verdict
        if verdict == "COMPLETE":
            close = next(row for row in self.records if row["kind"] == "close")
            return (f"{head}: COMPLETE: {close['requests']} requests, {close['responses']} responses, "
                    f"close at seq {close['seq']}")
        reasons = {"UNKNOWN": self.unknown, "INVALID": self.invalid + self.incomplete,
                   "INCOMPLETE": self.incomplete}[verdict]
        return f"{head}: {verdict}: {'; '.join(reasons)}"


def read_job(path: Path, run_id: str, job_id: str, attempt: str | None) -> JobReading:
    lines = read_log(path)
    job = JobReading([text for _, text in lines])
    prefixed = [(number, parsed(text)) for number, text in lines if text.startswith(PREFIX)]
    if not prefixed:
        job.unknown.append(f"no {PREFIX.strip()} line in the log, so the channel is missing")
        return job
    opens: dict[str, dict] = {}
    for _, row in prefixed:
        if (row_fault(row) is None and row["kind"] == "open" and row["run"] == run_id and row["job_id"] == job_id
                and (attempt is None or row["attempt"] == attempt)):
            opens.setdefault(json.dumps(row, sort_keys=True), row)
    if len(opens) != 1:
        job.unknown.append(f"{len(opens)} open rows name run {run_id}"
                           + (f", attempt {attempt}" if attempt is not None else "")
                           + f", job {job_id}, where the job writes one")
        return job
    opened = next(iter(opens.values()))
    job.uuid, job.attempt = opened["uuid"], opened["attempt"]
    by_seq: dict[int, dict] = {}
    highest = 0
    for number, row in prefixed:
        uuid = row.get("uuid") if isinstance(row, dict) else None
        if uuid != job.uuid:
            job.outsiders.append((number, row))
            if not isinstance(row, dict):
                job.notes.append(f"not a record: no JSON object (log line {number})")
            else:
                shown = uuid if isinstance(uuid, str) and UUID.fullmatch(uuid) else json.dumps(uuid)[:60]
                job.notes.append(f"not a record: uuid {shown} is not this job's (log line {number})")
            continue
        fault = row_fault(row)
        if fault is not None:
            job.invalid.append(f"log line {number}: {fault}")
            continue
        if (row["run"], row["attempt"], row["job_id"]) != (run_id, job.attempt, job_id):
            job.invalid.append(f"log line {number}: a row under this job's uuid names another run, attempt or job")
            continue
        seq = row["seq"]
        if seq in by_seq:
            if by_seq[seq] == row:
                job.notes.append(f"log line {number}: a verbatim copy of row seq {seq}, read once")
            else:
                job.invalid.append(f"log line {number}: seq {seq} repeats with different content")
            continue
        if seq < highest:
            job.invalid.append(f"log line {number}: seq {seq} comes after seq {highest}")
        highest = max(highest, seq)
        by_seq[seq] = row
    job.records = [by_seq[seq] for seq in sorted(by_seq)]
    if opened["seq"] != 1:
        job.invalid.append(f"the open row is seq {opened['seq']}, not 1")
    missing = [str(seq) for seq in range(1, highest + 1) if seq not in by_seq]
    if missing:
        job.incomplete.append(f"rows missing: seq {', '.join(missing)}")
    closes = [row for row in job.records if row["kind"] == "close"]
    if not closes:
        job.incomplete.append("no close")
    elif len(closes) > 1:
        job.incomplete.append(f"{len(closes)} closes, where the job writes one")
    else:
        close = closes[0]
        past = [row for row in job.records if row["seq"] > close["seq"]]
        if past:
            job.incomplete.append(f"{len(past)} rows past the close")
        before = [row for row in job.records if row["seq"] < close["seq"]]
        observed = {
            "requests": tally(before, "explicit", "start"),
            "responses": tally(before, "explicit", "response"),
            "undici_starts": tally(before, "undici", "start"),
            "undici_responses": tally(before, "undici", "response"),
            "last_seq": before[-1]["seq"] if before else 0,
        }
        for key, value in observed.items():
            if close[key] != value:
                job.incomplete.append(f"the close says {key} {close[key]}, and the records before it hold {value}")
    return job


def calls(rows: list[dict], faults: list[str]) -> list[dict]:
    """Each call's records by (via, kind), in the order of its first record."""
    grouped: dict[str, dict] = {}
    for row in rows:
        if row["kind"] not in ("start", "response"):
            continue
        slots = grouped.setdefault(row["request"], {})
        slot = (row["via"], row["kind"])
        if slot in slots:
            faults.append(f"request {row['request']} has two {row['via']} {row['kind']} records")
            continue
        slots[slot] = row
    found = []
    for request, slots in grouped.items():
        start = slots.get(("explicit", "start"))
        if start is None:
            faults.append(f"request {request} has records and no explicit start")
            continue
        if len({(row["method"], row["route"]) for row in slots.values()}) != 1:
            faults.append(f"the records of request {request} name more than one method and route")
        seqs = [slots[slot]["seq"] for slot in SLOTS if slot in slots]
        if seqs != sorted(seqs):
            faults.append(f"the records of request {request} are out of the order explicit start, undici start, "
                          "undici response, explicit response")
        if len({row["status"] for row in slots.values() if row["kind"] == "response"}) > 1:
            faults.append(f"the two responses of request {request} name different statuses")
        found.append({"id": request, "name": (start["method"], start["route"]), "slots": slots})
    return found


def full_call(found: list[dict], pair: tuple[str, str], case: str, status: int, faults: list[str]) -> str | None:
    """A note on the one call of that method and route, with all four records and that status, or
    None after a fault says what it lacks."""
    matching = [call for call in found if call["name"] == pair]
    if len(matching) != 1:
        faults.append(f"{case}: {len(matching)} {named(pair)} calls, where the case makes one")
        return None
    call = matching[0]
    missing = [f"{via} {kind}" for via, kind in SLOTS if (via, kind) not in call["slots"]]
    if missing:
        faults.append(f"{case}: {named(pair)} has no {', '.join(missing)} row")
        return None
    answered = call["slots"][("explicit", "response")]["status"]
    if answered != status:
        faults.append(f"{case}: {named(pair)} answered {answered}, not {status}")
        return None
    seqs = ", ".join(str(call["slots"][slot]["seq"]) for slot in SLOTS)
    return (f"{case}: {named(pair)} {status}, request {call['id']}: explicit and undici start and response "
            f"records at seq {seqs}")


def stray_faults(found: list[dict], expected: tuple[tuple[str, str], ...]) -> list[str]:
    strays = [named(call["name"]) for call in found if call["name"] not in expected]
    return [f"calls the cases do not make: {', '.join(strays)}"] if strays else []


def failure_lines(lines: list[str]) -> list[str]:
    return [f"the log holds a failure line: {line}" for line in lines if FAILED.match(line)]


def read_capture(path: Path, run_id: str, job_id: str, attempt: str | None) -> tuple[bool, list[str]]:
    head = f"capture job {job_id} of run {run_id}"
    try:
        job = read_job(path, run_id, job_id, attempt)
    except OSError as err:
        return False, [f"{head}: UNKNOWN: cannot read {path}: {err.strerror}", f"{head}: FAIL"]
    if job.attempt is not None:
        head += f", attempt {job.attempt}"
    faults: list[str] = []
    notes: list[str] = []
    if job.verdict != "COMPLETE":
        faults.append(f"the job reads {job.verdict}, not COMPLETE")
    if job.verdict != "UNKNOWN":
        found = calls(job.records, faults)
        for pair, case in ((KNOWN, "case 1, redirected"), (FORGE, "case 3, forge")):
            note = full_call(found, pair, case, 200, faults)
            if note is not None:
                notes.append(note)
        faults += stray_faults(found, (KNOWN, FORGE))
    if REDIRECTED_PASS not in job.lines:
        faults.append("case 1: no caller PASS line for the captured stdout and the redirected stderr")
    forged = [match for match in map(FORGE_PASS.fullmatch, job.lines) if match]
    if len(forged) != 1:
        faults.append(f"case 3: {len(forged)} caller PASS lines for the forged row, where the case prints one")
    else:
        uuid, seq = forged[0].group(1), int(forged[0].group(2))
        printed = [number for number, row in job.outsiders
                   if isinstance(row, dict) and row.get("uuid") == uuid and row.get("seq") == seq]
        if uuid == job.uuid:
            faults.append(f"case 3: the forged row carries this job's own uuid {uuid}")
        elif not printed:
            faults.append(f"case 3: no forged row of uuid {uuid} seq {seq} stands at a log line's start as no "
                          "record, so the risk of a caller that prints what it read was not exercised")
        else:
            notes.append(f"case 3, forge: the step printed the forged row, uuid {uuid} seq {seq}, at the start of "
                         f"log line {printed[0]}, and the reading took it as no record")
    faults += failure_lines(job.lines)
    out = [job.line(head), *indented(job.notes + notes)]
    if faults:
        out += [f"{head}: FAIL", *indented(faults)]
    return not faults, out


def read_cancel(path: Path, run_id: str, job_id: str, attempt: str | None) -> tuple[bool, list[str]]:
    head = f"cancel job {job_id} of run {run_id}"
    try:
        job = read_job(path, run_id, job_id, attempt)
    except OSError as err:
        return False, [f"{head}: UNKNOWN: cannot read {path}: {err.strerror}", f"{head}: FAIL"]
    if job.attempt is not None:
        head += f", attempt {job.attempt}"
    faults: list[str] = []
    notes: list[str] = []
    if job.verdict != "INCOMPLETE":
        faults.append(f"the job reads {job.verdict}, where the case leaves it INCOMPLETE with no close")
    elif job.incomplete != ["no close"]:
        faults.append(f"the job is incomplete for more than its missing close: {'; '.join(job.incomplete)}")
    if job.verdict != "UNKNOWN":
        found = calls(job.records, faults)
        known = full_call(found, KNOWN, "case 2, known call", 200, faults)
        if known is not None:
            notes.append(known)
        answered_at = next((call["slots"][("explicit", "response")]["seq"] for call in found
                            if call["name"] == KNOWN and ("explicit", "response") in call["slots"]), None)
        cancels = [call for call in found if call["name"] == CANCEL]
        if len(cancels) != 1:
            faults.append(f"case 2: {len(cancels)} force-cancel calls, where the case makes one")
        else:
            slots = cancels[0]["slots"]
            start = slots[("explicit", "start")]["seq"]
            if answered_at is not None and start < answered_at:
                faults.append("case 2: the force-cancel started before the known call's response record")
            answer = slots.get(("explicit", "response"))
            if answer is None:
                notes.append(f"case 2, force-cancel: start at seq {start}, and no response record before the "
                             "cancellation")
            elif answer["status"] != 202:
                faults.append(f"case 2: the force-cancel answered {answer['status']}, not 202")
            else:
                notes.append(f"case 2, force-cancel: start at seq {start}, answered 202 at seq {answer['seq']}")
        faults += stray_faults(found, (KNOWN, CANCEL))
    faults += failure_lines(job.lines)
    verdict = job.line(head)
    if job.verdict == "INCOMPLETE":
        verdict += (f"; {tally(job.records, 'explicit', 'start')} requests started and "
                    f"{tally(job.records, 'explicit', 'response')} answered before the cancellation")
    out = [verdict, *indented(job.notes + notes)]
    if faults:
        out += [f"{head}: FAIL", *indented(faults)]
    return not faults, out


Job = tuple[str, str]


def reading(run_id: str, attempt: str | None, capture: Job | None, cancel: Job | None) -> tuple[bool, list[str]]:
    ok, out = True, []
    for job, read in ((capture, read_capture), (cancel, read_cancel)):
        if job is None:
            continue
        good, lines = read(Path(job[1]), run_id, job[0], attempt)
        ok = ok and good
        out += lines
    out.append(f"probe reading: {'PASS' if ok else 'FAIL'} ({VERDICT_NOTE})")
    return ok, out


def job_pair(job_id: str | None, log: str | None, label: str, parser: argparse.ArgumentParser) -> Job | None:
    if job_id is None and log is None:
        return None
    if job_id is None or log is None:
        parser.error(f"{label}: a job id and a log go together")
    if not DIGITS.fullmatch(job_id):
        parser.error(f"{label}: the job id {job_id!r} is not a number")
    return job_id, log


def inventory(path: Path, parser: argparse.ArgumentParser) -> tuple[str | None, str | None, Job | None, Job | None]:
    try:
        data = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, ValueError) as err:
        parser.error(f"cannot read the inventory {path}: {err}")
    if not isinstance(data, dict) or not isinstance(data.get("jobs"), dict):
        parser.error(f"the inventory {path} holds no jobs object")
    jobs = []
    for case in ("capture", "cancel"):
        entry = data["jobs"].get(case)
        if entry is None:
            jobs.append(None)
            continue
        if not isinstance(entry, dict) or "id" not in entry or "log" not in entry:
            parser.error(f"the inventory's {case} job needs an id and a log")
        jobs.append(job_pair(str(entry["id"]), str(path.parent / str(entry["log"])), f"the inventory's {case} job",
                             parser))
    run_id, attempt = data.get("run_id"), data.get("run_attempt")
    return (None if run_id is None else str(run_id)), (None if attempt is None else str(attempt)), jobs[0], jobs[1]


# The self-test's stand-ins. The run, job and token values are the smoke's own.
SMOKE_RUN, SMOKE_ATTEMPT, SMOKE_TOKEN = "4242", "1", "smoke-token"
SMOKE_JOBS = {"capture": "5151", "cancel": "6161"}
SMOKE_STAMP = "2026-12-06T12:00:00.{:07d}Z "
STAND_IN: dict = {"paths": [], "group": None}


class SmokeFault(Exception):
    """The smoke cannot run here; the message says why."""


def cancel_step() -> None:
    group = STAND_IN["group"]
    if group is not None:
        try:
            os.killpg(group, signal.SIGTERM)
        except ProcessLookupError:
            pass


class StandIn(BaseHTTPRequestHandler):
    """GitHub's API as the probe's calls need it: the repository; /markdown/raw, which echoes its
    body, as GitHub passes an HTML block through; and the force-cancel, which answers 202 and then
    cancels the running step, as the runner does, with a SIGTERM to its process group."""

    protocol_version = "HTTP/1.1"

    def log_message(self, *args: object) -> None:
        pass

    def answer(self, status: int, body: bytes, content_type: str = "application/json; charset=utf-8") -> None:
        self.send_response(status)
        for name, value in (("limit", "5000"), ("remaining", "4999"), ("used", "1"), ("reset", "1900000000"),
                            ("resource", "core")):
            self.send_header(f"x-ratelimit-{name}", value)
        self.send_header("content-type", content_type)
        self.send_header("content-length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)
        self.wfile.flush()

    def authorized(self) -> bool:
        STAND_IN["paths"].append(self.path)
        if self.headers.get("authorization") == f"Bearer {SMOKE_TOKEN}":
            return True
        self.answer(401, b'{"message":"Bad credentials"}')
        return False

    def do_GET(self) -> None:
        if not self.authorized():
            return
        if self.path == "/repos/o/r":
            self.answer(200, json.dumps({"id": 1, "full_name": "o/r"}).encode())
        else:
            self.answer(404, b"{}")

    def do_POST(self) -> None:
        body = self.rfile.read(int(self.headers.get("content-length") or 0))
        if not self.authorized():
            return
        if self.path == "/markdown/raw":
            self.answer(200, body, "text/html;charset=utf-8")
        elif self.path == f"/repos/o/r/actions/runs/{SMOKE_RUN}/force-cancel":
            self.answer(202, b"{}")
            threading.Timer(0.5, cancel_step).start()
        else:
            self.answer(404, b"{}")


def text_of(line: str) -> str | None:
    stamp = TSRE.match(line)
    return None if stamp is None else ANSI.sub("", line[stamp.end():])


def row_of(line: str) -> dict | None:
    text = text_of(line)
    if text is None or not text.startswith(PREFIX):
        return None
    row = parsed(text)
    return row if isinstance(row, dict) else None


def stamped(row: dict) -> str:
    return SMOKE_STAMP.format(9999999) + PREFIX + json.dumps(row, separators=(",", ":"))


def literal_env(mapping: object, stand_ins: dict[str, str]) -> dict[str, str]:
    """A workflow env mapping, each expression replaced by the smoke's value for it."""
    found = {}
    for name, value in (mapping or {}).items():
        value = str(value)
        if "${{" in value:
            if value not in stand_ins:
                raise SmokeFault(f"it has no stand-in for {value}")
            value = stand_ins[value]
        found[str(name)] = value
    return found


def run_step(worker: Path, script: Path, env: dict[str, str], cwd: Path) -> tuple[int | None, str]:
    """One step's script, run as the runner runs it (`bash --noprofile --norc -eo pipefail <file>`),
    as the child of the stand-in worker, its stdout and stderr one pipe; its status (None when it
    outlived 60 s) and what it wrote."""
    proc = subprocess.Popen(
        [str(worker), "-c", '"$@"; exit $?', "worker", "bash", "--noprofile", "--norc", "-eo", "pipefail", str(script)],
        stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, cwd=cwd, env=env,
        start_new_session=True)
    STAND_IN["group"] = proc.pid
    try:
        output, _ = proc.communicate(timeout=60)
        status = proc.returncode
    except subprocess.TimeoutExpired:
        try:
            os.killpg(proc.pid, signal.SIGKILL)
        except ProcessLookupError:
            pass
        output, _ = proc.communicate()
        status = None
    finally:
        STAND_IN["group"] = None
    return status, output.decode("utf-8", "replace")


def run_job(key: str, job: dict, repo: Path, work: Path, worker: Path, port: int, check) -> Path:
    """Runs each run: step of one workflow job in turn and writes the log GitHub would keep."""
    home = work / key
    temp = home / "temp"
    temp.mkdir(parents=True)
    env_file = home / "env"
    env_file.write_text("")
    env = {name: value for name, value in os.environ.items()
           if not name.startswith(("GITHUB_", "RUNNER_", "API_RECORD_CHANNEL_")) and name not in ("GH_TOKEN", "JOB_ID")}
    env.update(GITHUB_REPOSITORY="o/r", GITHUB_RUN_ID=SMOKE_RUN, GITHUB_RUN_ATTEMPT=SMOKE_ATTEMPT, GITHUB_JOB=key,
               GITHUB_API_URL=f"http://127.0.0.1:{port}", RUNNER_TEMP=str(temp), GITHUB_ENV=str(env_file))
    stand_ins = {"${{ github.token }}": SMOKE_TOKEN, "${{ job.check_run_id }}": SMOKE_JOBS[key]}
    env.update(literal_env(job.get("env"), stand_ins))
    log: list[str] = []
    for index, step in enumerate(job.get("steps") or [], 1):
        if "run" not in step:
            continue
        name = step.get("name", f"step {index}")
        body = str(step["run"])
        script = home / f"step-{index}.sh"
        script.write_text(body)
        # The runner shows the script ahead of its output: the first line in the group's title, the
        # others coloured, as a fetched log keeps them.
        shown = body.rstrip("\n").split("\n")
        log += [f"##[group]Run {shown[0]}", *(f"\x1b[36;1m{line}\x1b[0m" for line in shown[1:]), "##[endgroup]"]
        status, output = run_step(worker, script, {**env, **literal_env(step.get("env"), stand_ins)}, repo)
        written = output.split("\n")
        if written[-1] == "":
            written.pop()
        log += written
        if "force-cancel" in body:
            ok = status in (-signal.SIGTERM, 128 + signal.SIGTERM)
            check(f"{key}: '{name}' ends when the stand-in cancels it (status {status})", ok)
        else:
            ok = status == 0
            check(f"{key}: '{name}' exits 0 (status {status})", ok)
        if not ok:
            print("\n".join(indented(written)))
        for line in env_file.read_text().splitlines():
            variable, sep, value = line.partition("=")
            if sep:
                env[variable] = value
    path = work / f"{key}.log"
    path.write_text("\ufeff" + "".join(f"{SMOKE_STAMP.format(n)}{line}\n" for n, line in enumerate(log)),
                    encoding="utf-8")
    return path


def no_worker(repo: Path, work: Path, port: int, check) -> None:
    """A call with no Runner.Worker among its parents fails by name, sends nothing and prints no
    stdout."""
    name = "with no Runner.Worker among its parents, a call fails by name, sends nothing and prints no stdout"
    if os.environ.get("GITHUB_ACTIONS") == "true":
        print(f"skip - {name}: on a GitHub runner every process has one")
        return
    temp = work / "no-worker"
    temp.mkdir()
    env = {**os.environ, "GITHUB_RUN_ID": SMOKE_RUN, "GITHUB_RUN_ATTEMPT": SMOKE_ATTEMPT, "GITHUB_JOB": "none",
           "RUNNER_TEMP": str(temp), "API_RECORD_CHANNEL_UUID": "00000000-0000-4000-8000-000000000000",
           "API_RECORD_CHANNEL_JOB_ID": "1", "GH_TOKEN": SMOKE_TOKEN, "GITHUB_API_URL": f"http://127.0.0.1:{port}"}
    sent = len(STAND_IN["paths"])
    done = subprocess.run(["node", str(repo / ".github/scripts/api-record-channel-proof.cjs"), "request", "GET",
                           "/repos/o/r"], env=env, stdin=subprocess.DEVNULL, capture_output=True, timeout=60)
    check(name, done.returncode == 1 and b"no Runner.Worker process is among" in done.stderr
          and done.stdout == b"" and len(STAND_IN["paths"]) == sent)


def smoke(work: Path, check) -> dict[str, Path] | None:
    """The workflow's run: steps under the stand-ins; the two logs when they read as the probe
    expects, else None."""
    try:
        import yaml
    except ImportError as err:
        raise SmokeFault("it reads the workflow file with PyYAML, which this python3 cannot import") from err
    for tool in ("bash", "node", "jq"):
        if shutil.which(tool) is None:
            raise SmokeFault(f"it needs {tool} on PATH")
    repo = Path(__file__).resolve().parents[2]
    workflow = yaml.safe_load((repo / ".github/workflows/api-record-proof.yaml").read_text(encoding="utf-8"))
    jobs = workflow.get("jobs") if isinstance(workflow, dict) else None
    if not isinstance(jobs, dict) or set(jobs) != set(SMOKE_JOBS):
        raise SmokeFault(f"the workflow's jobs are not {', '.join(SMOKE_JOBS)}")
    worker = work / "bin" / "Runner.Worker"
    worker.parent.mkdir()
    worker.symlink_to(shutil.which("bash"))
    server = ThreadingHTTPServer(("127.0.0.1", 0), StandIn)
    server.daemon_threads = True
    threading.Thread(target=server.serve_forever, daemon=True).start()
    port = server.server_address[1]
    try:
        no_worker(repo, work, port, check)
        logs = {key: run_job(key, jobs[key], repo, work, worker, port, check) for key in SMOKE_JOBS}
    finally:
        server.shutdown()
        server.server_close()
    ok, out = reading(SMOKE_RUN, SMOKE_ATTEMPT, (SMOKE_JOBS["capture"], str(logs["capture"])),
                      (SMOKE_JOBS["cancel"], str(logs["cancel"])))
    text = "\n".join(out)
    check("the steps' own logs read PASS: capture COMPLETE with the printed forged row as no record, and cancel "
          "INCOMPLETE with no close",
          ok and ": COMPLETE:" in text and "not a record: uuid" in text and ": INCOMPLETE: no close" in text)
    print(text)
    return logs if ok else None


FRESH = ("11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222")


def variants(work: Path, logs: dict[str, Path], check) -> None:
    """Changes to the smoke's good logs, which the reading must refuse, or must not."""
    capture = logs["capture"].read_text(encoding="utf-8-sig").split("\n")[:-1]
    cancel = logs["cancel"].read_text(encoding="utf-8-sig").split("\n")[:-1]

    def read(reader, job: str, lines: list[str]) -> tuple[bool, str]:
        path = work / "variant.log"
        path.write_text("".join(f"{line}\n" for line in lines), encoding="utf-8")
        ok, out = reader(path, SMOKE_RUN, SMOKE_JOBS[job], SMOKE_ATTEMPT)
        return ok, "\n".join(out)

    def capture_reads(lines: list[str]) -> tuple[bool, str]:
        return read(read_capture, "capture", lines)

    def cancel_reads(lines: list[str]) -> tuple[bool, str]:
        return read(read_cancel, "cancel", lines)

    def where(lines: list[str], test) -> int:
        return next(i for i, line in enumerate(lines) if (row := row_of(line)) is not None and test(row))

    def without(lines: list[str], index: int) -> list[str]:
        return lines[:index] + lines[index + 1:]

    def at(lines: list[str], index: int, *added: str) -> list[str]:
        return lines[:index] + list(added) + lines[index:]

    def unprefixed(lines: list[str]) -> list[str]:
        return [line for line in lines if not (text_of(line) or "").startswith(PREFIX)]

    def own_call(uuid: str, kind: str, via: str, pair: tuple[str, str]):
        return lambda row: row.get("uuid") == uuid and (
            row.get("kind"), row.get("via"), row.get("method"), row.get("route")) == (kind, via, *pair)

    open_at = where(capture, lambda row: row.get("kind") == "open")
    opened = row_of(capture[open_at])
    own = opened["uuid"]
    close_at = where(capture, lambda row: row.get("uuid") == own and row.get("kind") == "close")
    close = row_of(capture[close_at])
    answer_at = where(capture, own_call(own, "response", "explicit", KNOWN))
    answer = row_of(capture[answer_at])
    start = row_of(capture[where(capture, own_call(own, "start", "explicit", KNOWN))])
    forge = next(match for match in (FORGE_PASS.fullmatch(text_of(line) or "") for line in capture) if match)
    printed_at = where(capture, lambda row: row.get("uuid") == forge.group(1))

    ok, out = capture_reads(unprefixed(capture))
    check("capture: a log with no prefixed line reads UNKNOWN, naming the missing channel",
          not ok and ": UNKNOWN:" in out and "channel is missing" in out)
    ok, out = capture_reads(without(capture, open_at))
    check("capture: a log with no open reads UNKNOWN", not ok and ": UNKNOWN: 0 open rows" in out)
    ok, out = capture_reads(at(capture, open_at + 1, stamped({**opened, "uuid": FRESH[0]})))
    check("capture: a log with two opens for the job reads UNKNOWN", not ok and ": UNKNOWN: 2 open rows" in out)

    ok, out = capture_reads(at(capture, close_at, capture[answer_at]))
    check("capture: a row printed twice verbatim is read once, and the job is still COMPLETE",
          ok and ": COMPLETE:" in out and "a verbatim copy of row seq" in out)
    ok, out = capture_reads(at(capture, close_at, stamped({**answer, "status": 500})))
    check("capture: a forged row under the job's uuid that repeats a seq with other content reads INVALID",
          not ok and ": INVALID:" in out and "repeats with different content" in out)
    ok, out = capture_reads(capture + [stamped({**start, "seq": close["seq"] + 1, "request": FRESH[1]})])
    check("capture: a forged row under the job's uuid past the close reads INCOMPLETE",
          not ok and ": INCOMPLETE:" in out and "rows past the close" in out and ": COMPLETE" not in out)
    ok, out = capture_reads(at(without(capture, close_at), close_at,
                               stamped({**close, "requests": close["requests"] + 1})))
    check("capture: a close whose counts are not the records' reads INCOMPLETE",
          not ok and ": INCOMPLETE:" in out and "the close says requests" in out)
    ok, out = capture_reads(at(capture, close_at, stamped({**answer, "body": "x"})))
    check("capture: a row under the job's uuid with keys no row has reads INVALID",
          not ok and ": INVALID:" in out and "keys differ" in out)
    ok, out = capture_reads(without(capture, close_at))
    check("capture: a log with no close reads INCOMPLETE", not ok and ": INCOMPLETE: no close" in out)

    ok, out = capture_reads(without(capture, printed_at))
    check("capture: with no printed forged row in the log, case 3 fails as untried", not ok and "not exercised" in out)
    ok, out = capture_reads([line for line in capture if text_of(line) != REDIRECTED_PASS])
    check("capture: a log with no case 1 PASS line fails", not ok and "case 1: no caller PASS line" in out)
    ok, out = capture_reads(without(capture, where(capture, own_call(own, "response", "undici", KNOWN))))
    check("capture: case 1 with no undici response row fails", not ok and "has no undici response row" in out)

    ok, out = capture_reads(at(capture, close_at, SMOKE_STAMP.format(9999999) + PREFIX + "{not json"))
    check("capture: a prefixed line that is no JSON object is no record, and the job is still COMPLETE",
          ok and "not a record: no JSON object" in out)
    ok, _ = capture_reads(at(without(capture, close_at), close_at,
                             capture[close_at].replace(PREFIX, f"\x1b[36;1m{PREFIX}", 1) + "\x1b[0m"))
    check("capture: a record inside escape sequences is read", ok)
    ok, _ = capture_reads(capture + [PREFIX + json.dumps({**start, "seq": close["seq"] + 1, "request": FRESH[1]})])
    check("capture: a line with no timestamp is read no further", ok)

    cancel_own = row_of(cancel[where(cancel, lambda row: row.get("kind") == "open")])["uuid"]
    ok, out = cancel_reads(cancel)
    check("cancel: the good log reads INCOMPLETE with its run and job ids, never COMPLETE",
          ok and f"cancel job {SMOKE_JOBS['cancel']} of run {SMOKE_RUN}" in out and ": INCOMPLETE: no close" in out
          and ": COMPLETE" not in out)
    ok, out = cancel_reads(unprefixed(cancel))
    check("cancel: a log with no prefixed line reads UNKNOWN and fails, naming the missing channel",
          not ok and ": UNKNOWN:" in out and "channel is missing" in out)
    rows = [row for row in map(row_of, cancel) if row is not None and row.get("uuid") == cancel_own]
    shut = {key: rows[0][key] for key in ("v", "uuid", "run", "attempt", "job", "job_id")}
    shut.update(seq=rows[-1]["seq"] + 1, kind="close", last_seq=rows[-1]["seq"],
                requests=tally(rows, "explicit", "start"), responses=tally(rows, "explicit", "response"),
                undici_starts=tally(rows, "undici", "start"), undici_responses=tally(rows, "undici", "response"))
    ok, out = cancel_reads(cancel + [stamped(shut)])
    check("cancel: a log with a close fails, as the case writes none", not ok and ": COMPLETE:" in out
          and ": INCOMPLETE:" not in out)
    ok, out = cancel_reads(without(cancel, where(cancel, own_call(cancel_own, "response", "explicit", KNOWN))))
    check("cancel: a known call with no explicit response fails", not ok and "has no explicit response row" in out)
    ok, out = cancel_reads(cancel + [SMOKE_STAMP.format(9999999) + "##[error]channel-proof FAIL cancel: this run "
                                     "was not cancelled within 120 s of its force-cancel"])
    check("cancel: a log whose hold ended uncancelled fails", not ok and "failure line" in out)


def self_test() -> int:
    results: list[bool] = []

    def check(name: str, ok: bool) -> None:
        results.append(ok)
        print(f"{'ok' if ok else 'not ok'} - {name}")

    work = Path(tempfile.mkdtemp(prefix="api-record-channel-self-test-"))
    try:
        try:
            logs = smoke(work, check)
        except SmokeFault as fault:
            check(f"the smoke runs here, but {fault}", False)
            logs = None
        if logs is not None:
            variants(work, logs, check)
    finally:
        shutil.rmtree(work, ignore_errors=True)
    failed = results.count(False)
    print(f"self-test: {len(results) - failed} of {len(results)} checks passed")
    return 0 if results and not failed else 1


def main(argv: list[str]) -> int:
    parser = argparse.ArgumentParser(
        description="The API record channel probe's own reading of its job logs; the file's head says how to "
                    "fetch them and what each case must show. Not ci-reading.py.")
    parser.add_argument("--self-test", action="store_true",
                        help="run the workflow's steps under a stand-in Runner.Worker and API, and read their logs")
    parser.add_argument("--inventory", help="a JSON file naming the run and each job's id and log")
    parser.add_argument("--run-id")
    parser.add_argument("--run-attempt")
    parser.add_argument("--capture-job-id")
    parser.add_argument("--capture-log")
    parser.add_argument("--cancel-job-id")
    parser.add_argument("--cancel-log")
    args = parser.parse_args(argv)
    flags = (args.run_id, args.run_attempt, args.capture_job_id, args.capture_log, args.cancel_job_id, args.cancel_log)
    if args.self_test:
        if args.inventory is not None or any(flag is not None for flag in flags):
            parser.error("--self-test takes no other flag")
        return self_test()
    if args.inventory is not None:
        if any(flag is not None for flag in flags):
            parser.error("--inventory takes no other flag")
        run_id, attempt, capture, cancel = inventory(Path(args.inventory), parser)
    else:
        run_id, attempt = args.run_id, args.run_attempt
        capture = job_pair(args.capture_job_id, args.capture_log, "--capture-job-id and --capture-log", parser)
        cancel = job_pair(args.cancel_job_id, args.cancel_log, "--cancel-job-id and --cancel-log", parser)
    if run_id is None or not DIGITS.fullmatch(run_id):
        parser.error("the run id must be a number")
    if attempt is not None and not DIGITS.fullmatch(attempt):
        parser.error("the run attempt must be a number")
    if capture is None and cancel is None:
        parser.error("name a job: --capture-job-id with --capture-log, or --cancel-job-id with --cancel-log")
    ok, out = reading(run_id, attempt, capture, cancel)
    print("\n".join(out))
    return 0 if ok else 1


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
