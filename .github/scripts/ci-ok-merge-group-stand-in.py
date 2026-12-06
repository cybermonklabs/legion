#!/usr/bin/env python3
"""The stand-in GitHub of `.github/scripts/ci-ok-merge-group.test.sh`, the as-of transform it
serves captured job listings through, and the stand-in of the replacement script's `verdict` call.

    python3 .github/scripts/ci-ok-merge-group-stand-in.py as-of <jobs json> <iso-or-epoch>
    python3 .github/scripts/ci-ok-merge-group-stand-in.py serve <state dir> <ready file>
    python3 .github/scripts/ci-ok-merge-group-stand-in.py replace <state dir> <call> <jobs file>

The as-of transform shapes a captured listing (a JSON array of job objects, or a jobs-route page
`{jobs: [...]}`) as GitHub listed it at a time `t`:
- A job is listed once `created_at <= t`.
- At and after `completed_at` (`completed_at <= t`): the captured job object whole.
- Before `started_at` (or with no runner assigned yet): `status: "queued"`,
  `started_at == created_at`, `completed_at`/`conclusion`/`runner_*` null, and `steps: []`,
  matching the live capture `testdata/ci-ok-merge-group/jobsroute-47373433991.json`.
- From `started_at` to before `completed_at` (with a runner): `status: "in_progress"`,
  `conclusion: null`, `completed_at: null`, runner fields preserved, and each step
  `completed`, `in_progress`, or `pending` as of `t`, matching
  `testdata/ci-ok-merge-group/jobsroute-47370278761.json`.
`as-of` prints that listing, one JSON array, on stdout.

`serve` is a local HTTP server that answers the real gh, and gh_read_conditional's curl, as GitHub's
REST API does, for the reads of `.github/scripts/ci-ok-merge-group.sh wait` and of the steps after
it. gh reaches it as GitHub's local host (GH_HOST=github.localhost, which gh calls over plain http
at api.github.localhost) through HTTP_PROXY, and curl as GITHUB_API_URL=http://api.github.localhost
through http_proxy, as gh-read.test.sh reaches gh-read-stand-in.py. It binds that server and the
clock channel below each to a loopback port the kernel gives it, holds both sockets until it exits,
writes `<http port> <clock port>`, one line, to <ready file> (the test's FIFO), and answers every
request from the files a case writes to <state dir>, read at each request.

The fake clock: <state dir>/clock holds one epoch with nine decimals (`1764751757.000000000`), the
time every request is answered as of. `date` reads it; request latencies and the shell stand-ins
move it through one FakeClock, under clock.lock and with a rename. The shell stand-ins reach that
FakeClock over the clock channel, outside the per-case state directory: one operation a
connection, a line `<op> [<arg>...]` in, and `ok`, `ok <result>` or `error <why>` out.
  register <token> <parent|-> <group> <seconds|-> <yes|no> <command>
                 sent by a command's own shell, the leader of its process group <group>, before
                 it execs the command: a deadline <seconds> from now (none for -), the token of the
                 command it runs under (CI_OK_FAKE_SCOPE, - for none), whether `timeouts` logs it
  finish <token> the command has ended: kills what is left of its group and every nested group,
                 waits for their requests, logs it in `timeouts` where registered with yes, and
                 answers whether a deadline cut it (yes or no)
  cancel <token> the same for a command the test gave up on, never logged; nothing for a token
                 no command holds (one its shell never registered, or one an outer cut ended)
  move <ns|+ns>  once no request is in flight, the clock to <ns> or on by <ns>, never back
  drain          once no request is in flight, an error where a command is still registered
  facts          the clock, each registered command and each request in flight, on one line
A move stops at the earliest active deadline, outermost first on a tie, and kills that command's
process group and every nested command's group. A wait of the server's is bounded by 600 real
seconds, whose expiry is an error the channel answers, never a simulated timeout. On SIGTERM it
logs on stderr each command and request still in flight, and kills every group still registered.

The server registers an accepted request before starting its thread, and counts it finished only
after that thread has finished its response and closed the socket. A command's finish waits for
its requests before it answers, and the next case drains the server before replacing its files.
Client disconnects and cancelled requests therefore cannot write into the next case's clock or
logs. Real gh and curl still make every REST request.

The data, by run id <id>, artifact id <a> and check-run id <c>:
  run-<id>.json        the run object `actions/runs/<id>` answers (its head_sha and check_suite_id
                       place its jobs' check runs on the commit routes), and
                       `actions/runs/<id>/attempts/1` too, with run_attempt 1. A run the stand-in
                       of the replacement script dispatched (below) carries `stand_in_completed_at`
                       (an epoch, or null for never) and `stand_in_conclusion`: both routes answer
                       it `in_progress`, conclusion null, before that time, and `completed` with
                       that conclusion from it on, with `updated_at` the time it changed, and take
                       the two fields off.
  jobs-<id>-attempt1.json  the listing of the run's attempt 1, as jobs-<id>.json is written:
                       `actions/runs/<id>/attempts/1/jobs` answers it, or jobs-<id>.json where it
                       is absent, as the jobs route answers its listing.
  workflow-runs.json   a JSON array of run objects: `actions/workflows/ci.yaml/runs`, and the same
                       route by ci.yaml's workflow id (CI_WORKFLOW, which `actions/workflows/ci.yaml`
                       answers, as `gh run list --workflow ci.yaml` reads it before it lists the
                       runs by that id), lists those whose `event`, `head_branch` and `head_sha` are
                       its `event`, `branch` and `head_sha` (each where it names one), listed while
                       the clock is at or after their `listed_from` (taken off), each as the run
                       route answers a run, newest `created_at` first as GitHub lists them,
                       `per_page` (default 30, at most 100) a page with GitHub's `Link` header,
                       `{total_count, workflow_runs}`.
  jobs-<id>.json       the run's whole listing, every job with its own times: the jobs route
                       answers it as of the clock (the as-of transform), `per_page` (default 30, at
                       most 100) jobs a page with GitHub's `Link` header, `{total_count, jobs}`.
  artifacts-<id>.json  a JSON array of the run's artifact objects: the artifacts route lists those
                       named by its `name` and created at or before the clock, `per_page` a page
                       (default 30), or `artifacts-page-size` a page where that file holds less,
                       with GitHub's `Link` header.
  zip-<a>.zip          the bytes `actions/artifacts/<a>/zip` answers (404 where it is absent).
  check-runs-extra.json  a JSON array of check-run objects the commit routes list beside those of
                       the runs' jobs.
  annotations-<c>.json the annotations of a check run (an empty array where it is absent).
`commits/<sha>/check-runs` lists the check run of each job of each run whose head_sha is <sha> (in
jobs-<id>.json and, for a run with one, jobs-<id>-attempt1.json, each job once), as
of the clock (its id the job's id, its check_suite.id the run's check_suite_id, its status and
conclusion the job's, and its external_id a UUID made from the job's id, as GitHub gives a job's
own check run one), and the extra ones, filtered by `status` and `check_name` as GitHub filters
them, `per_page` (default 30, at most 100) a page with GitHub's `Link` header. Its 200 carries the
weak ETag `W/"<hash>"` of its body, and a request whose If-None-Match carries that hash is answered
304 Not Modified with no body and the strong ETag `"<hash>"`, as GitHub answered the captures.
`PATCH check-runs/<c>` is answered 200 and its body logged to `patches`. `rate_limit` reports the
core budget at 0 until the latest reset a `spent` answer named, and whole otherwise. Any other
route is answered 404.

The knobs, read at each request:
  generation   a token the case writes for each run it drives: the counts of the rules below
               start again at each new token.
  rules.json   a JSON array of rules; a request takes the first rule that holds for it: its
               `route`, a Python regular expression, matches `<METHOD> <path>?<query>`; its
               `agent`, where it names one, a regular expression, matches the request's
               User-Agent (gh sends `GitHub CLI <version>`, curl `curl/<version>`, and the
               stand-in of the replacement script `ci-ok-replace-stand-in`); the clock is at or
               after its `from` (an epoch or ISO time), where it names one; and its `attempts`,
               where it names them, hold the number of requests that rule has held for in this
               generation, this one included (1 for the first). A rule's fields:
                 latency   fake seconds the request takes: the server moves the clock that far
                           before it answers (fractions allowed).
                 lag       fake seconds the route's own answer lags the clock: it is the answer
                           GitHub would have given that long before (fractions allowed), as one of
                           GitHub's answers can trail another's.
                 answer    what it answers in place of the route's own answer:
                             502             a 502 Bad Gateway;
                             spent           a 403 with x-ratelimit-remaining: 0 and
                                             x-ratelimit-reset: <reset>, GitHub's spent budget;
                             spent-no-reset  the same 403 with no x-ratelimit-reset header;
                             close           the connection closed with no status line and no
                                             header;
                             hold            the route's own answer, held until the clock reaches
                                             <until> (never, where it is null): a request whose
                                             client goes away first is answered nothing;
                             slow            the route's own answer after <latency> fake seconds,
                                             cut at an earlier registered subprocess deadline,
                                             as every request latency is: a cut request answers
                                             nothing and cannot move the clock past that deadline;
                             redirect        a 301 to <location>.
A request whose rule names no answer gets the route's own answer after its latency.

The logs:
  log       one line a request as it arrives: `<clock>\t<METHOD>\t<path>?<query>\t<If-None-Match
            or ->\t<User-Agent>`.
  answers   one line a request as it is answered: `<clock>\t<status or ->\t<METHOD>\t<path>?<query>
            \t<latency>`, `-` for a request answered nothing (closed, or held until its client
            went away).
  patches   `<clock>\t<check run id>\t<body>` for each PATCH.

`replace` is the stand-in of `.github/scripts/ci-ok-replace.sh verdict <jobs file>`, in the form
agreed for that script, which belongs to the work that runs a cancelled job again; the test's own
ci-ok-replace.sh runs it where a row writes <state dir>/replace-plan.json. It reads the env of that
call (CI_OK_REPLACE_STATE, MERGE_GROUP_WORK_UPLOAD, BASE_SHA, HEAD_SHA, HEAD_REF,
GITHUB_REPOSITORY, GITHUB_RUN_ID, GH_TOKEN), and the declared set the wait keeps in
CI_OK_REPLACE_STATE/declared.json in place of the workflow files the real script reads. It prints
one line for each job whose state is not its own listed conclusion, `<job>\tupload\t<dir>`,
`<job>\treplacing\t<run id|pending>`, `<job>\treplaced\t<conclusion>\t<run id>` or
`<job>\tno-replacement\t<cause>`, and a class line on stderr for each ended job of the jobs file.
It reads GitHub as the real script does, through the stand-in GitHub over http_proxy (its own run
list, `attempts/1` and `attempts/1/jobs` of each replacement run it knows, and a failed or
cancelled job's annotations), so its answers and the wait's can differ as GitHub's two answers
can, writes each read and its status to <state dir>/replace-reads-<call>.json (with the status of
the run an `attempts/1` read answered, and of each replacement run of this run a page of its run
list gave), and exits 1 when GitHub refuses one, as the real script does for a read refused at
every attempt. A read that 600 real seconds do not answer is the harness's own failure: it exits
125, which the test's ci-ok-replace.sh reports as one, never as the script's status.

It follows the rules of the replacement work's plan (its rows WK and CL, named below), over the
classes of a job it reads off the job and its annotations: `success` and `skipped` as listed
(CL2, CL3); a cancelled job is cancelled from outside (CL7) unless an annotation starts "The job
has exceeded the maximum execution time of" (its own limit, CL5); a failed job whose annotations
hold one marker `cancelled from outside, upstream: <producer>` was cancelled from outside upstream
(CL9), and any other failed job failed on its own (CL10); the plan's `classes` (by job id)
overrides a class, for one the stand-in does not read, such as CL9b. The work of a job cancelled
from outside is `changes` when changes is (WK20), else its producer's for a CL9 job whose producer
was cancelled from outside, else the job of ci.yaml it is under. Each call:
  - a failure of the entry (CL5, CL6, CL6b, CL6c, CL10) of a judged job of the jobs file fails the
    group: every work gets `no-replacement`, "the group fails already: <job> failed", with no
    dispatch and no read of a replacement (WK2, WK22); one of an owed job of a replacement, or of
    its own changes, gives its work `no-replacement`, "the group fails already: <job> of
    replacement run <id> ended <conclusion>" (WK14b); and a work's `no-replacement` gives every
    other work `no-replacement` too (WK22). Each such line is for a job of the work the jobs file
    lists completed, and a job still running gets none;
  - a work with no replacement yet, before the record of merge-group-work is uploaded and with
    MERGE_GROUP_WORK_UPLOAD empty, has the record (the base, the head and changes' result; no
    outputs, which nothing these rows read takes) written into CI_OK_REPLACE_STATE/
    merge-group-work and `upload` for each of its jobs (WK5); with MERGE_GROUP_WORK_UPLOAD
    `failure`, `no-replacement`, "the upload of merge-group-work failed" (WK6); else it is
    dispatched (WK7), and read from the next call on;
  - a dispatch logs `<clock>\t<work>\t<attempt>\t<run id>\t<id|pending>` to <state dir>/
    replace-dispatches and makes the run the plan gives that work and attempt: its run object, its
    listings and its entry in workflow-runs.json, each time of its template moved to the clock of
    the dispatch; a dispatch the plan refuses gives `no-replacement`, "GitHub refused the
    dispatch: <the plan's status and message>" (WK9);
  - a dispatch that returned no run id stays `replacing pending` until its run list shows a run of
    github-actions[bot] at HEAD_SHA whose title is the replacement title of this run, work and
    attempt (WK8);
  - while the newest replacement runs, `replacing <its id>` for each job of the work in the jobs
    file and in that replacement (WK11); an owed job of it, or its changes, cancelled from outside
    dispatches attempt 2 (WK14), or, in attempt 2, gives `no-replacement`, "the third cancel from
    outside of <work> in this group" (WK15);
  - once its attempt 1 has completed: `no-replacement`, "replacement run <id> was cancelled", where
    that attempt's conclusion is cancelled (WK12d); "replacement run <id>: changes ended <c>" or
    "replacement run <id> has no changes job" where its changes did not succeed (WK12c);
    `replacing` while a job of the work in the jobs file has not ended, or is a job its caller's
    file declares that the jobs file does not list yet, or another replacement of the work runs,
    or a dispatch of it is pending (WK12b); "replacement run <id> did not run <job>" for a job
    cancelled from outside that it does not list, or lists skipped (WK13); else `replaced
    <conclusion> <id>` for each job of the work it lists (WK12).
Its state is CI_OK_REPLACE_STATE/stand-in-replace.json; the plan's `initial` starts it, a record
already uploaded and dispatches already made. The plan:
  {"run_shape": "<a workflow_runs list whose first run each dispatched run is made from>",
   "artifact_shape": "<an artifact list whose first artifact each artifact of a dispatched run is made from>",
   "initial": {"uploaded": true, "dispatched": [{"work": "<w>", "attempt": <n>, "at": <epoch>}]},
   "classes": {"<job id>": "<class>"},
   "works": {"<w>": [<attempt 1>, <attempt 2>]}}
each attempt `{"run": <id>, "returns_id": true, "listed_after": <s>, "jobs": "<template file>",
"latest": "<template file>", "suite": <check suite id>, "complete_after": <s>, "conclusion": "<c>",
"refuse": "<status and message>", "artifacts": [{"id": <a>, "created_after": <s>}]}`, all but `run`
and `jobs` optional: a template is a JSON array of job objects whose times (and their steps') are
seconds after the dispatch; `latest` is the listing of a re-run attempt 2, which jobs-<id>.json and
the commit routes serve; the run completes `complete_after` seconds after its dispatch, or 2
seconds after the last of its attempt 1's jobs ends, as GitHub completed run 47327695112 (last job
13:35:56Z, attempt 1 `updated_at` 13:35:58Z); `artifacts` are its `changes-outputs` artifacts, in
the order its artifact list gives them, each created `created_after` seconds after the dispatch
(the case writes each one's zip-<a>.zip), each the plan's artifact shape with its id, name, URLs,
times and run.
Read by `.github/scripts/ci-ok-merge-group.test.sh`.
"""

from __future__ import annotations

import copy
import datetime as dt
import fcntl
import glob
import hashlib
import http.server
import json
import os
import re
import signal
import select
import socket
import socketserver
import sys
import threading
import urllib.error
import urllib.parse
import urllib.request
import uuid
from typing import Any

API = "http://api.github.localhost"
# Real time only guards a broken harness; it never supplies a simulated timeout's result.
HARNESS_GUARD = 600


class HarnessError(Exception):
    """The harness could not complete its handshake, rather than a read reaching its deadline."""


def iso(epoch: float) -> str:
    """An epoch as GitHub writes a time, whole seconds in UTC."""
    return dt.datetime.fromtimestamp(int(epoch), dt.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def parse_time(value: Any) -> float:
    """Parse an ISO-8601 UTC timestamp string or numeric epoch seconds into a float epoch."""
    if isinstance(value, (int, float)):
        return float(value)
    if not isinstance(value, str):
        raise ValueError(f"unsupported timestamp value: {value!r}")
    text = value.strip()
    try:
        return float(text)
    except ValueError:
        pass
    if text.endswith("Z"):
        text = text[:-1] + "+00:00"
    parsed = dt.datetime.fromisoformat(text)
    if parsed.tzinfo is None:
        parsed = parsed.replace(tzinfo=dt.timezone.utc)
    return parsed.timestamp()


def has_runner(job: dict[str, Any]) -> bool:
    """Return True when the captured job object has an assigned runner."""
    runner_name = job.get("runner_name")
    return isinstance(runner_name, str) and len(runner_name) > 0


def step_as_of(step: dict[str, Any], as_of: float) -> dict[str, Any]:
    """Return a single job step object shaped as of `as_of` (UTC epoch seconds)."""
    completed_at = step.get("completed_at")
    if completed_at is not None and parse_time(completed_at) <= as_of:
        return copy.deepcopy(step)
    started_at = step.get("started_at")
    out = copy.deepcopy(step)
    if started_at is not None and parse_time(started_at) <= as_of:
        out["status"] = "in_progress"
        out["conclusion"] = None
        out["completed_at"] = None
        return out
    out["status"] = "pending"
    out["conclusion"] = None
    out["started_at"] = None
    out["completed_at"] = None
    return out


def job_as_of(job: dict[str, Any], as_of: float) -> dict[str, Any] | None:
    """Return a job object shaped as of `as_of`, or None if not created yet."""
    created_at = job.get("created_at")
    if created_at is not None and parse_time(created_at) > as_of:
        return None

    completed_at = job.get("completed_at")
    if completed_at is not None and parse_time(completed_at) <= as_of:
        return copy.deepcopy(job)

    started_at = job.get("started_at")
    out = copy.deepcopy(job)
    if started_at is None or parse_time(started_at) > as_of or not has_runner(job):
        out["status"] = "queued"
        out["conclusion"] = None
        out["started_at"] = created_at
        out["completed_at"] = None
        out["steps"] = []
        out["runner_id"] = None
        out["runner_name"] = None
        out["runner_group_id"] = None
        out["runner_group_name"] = None
        return out

    out["status"] = "in_progress"
    out["conclusion"] = None
    out["completed_at"] = None
    out["steps"] = [step_as_of(s, as_of) for s in (job.get("steps") or [])]
    return out


def listing_as_of(data: Any, as_of: Any) -> list[dict[str, Any]]:
    """Return the jobs listing from `data` (array or `{jobs: [...]}`) as of `as_of`."""
    t = parse_time(as_of)
    jobs = data["jobs"] if isinstance(data, dict) and "jobs" in data else data
    if not isinstance(jobs, list):
        raise ValueError("jobs input must be a JSON array or an object with a jobs array")
    result: list[dict[str, Any]] = []
    for job in jobs:
        shaped = job_as_of(job, t)
        if shaped is not None:
            result.append(shaped)
    return result


class FakeClock:
    """One timeline for request latencies, shell delays and nested subprocess deadlines."""

    def __init__(self, state: str) -> None:
        self.path = os.path.join(state, "clock")
        self.lock = self.path + ".lock"
        self.changed = threading.Condition()
        self.scopes: dict[str, dict[str, Any]] = {}
        self.requests: dict[int, str] = {}
        self.request_lines: dict[int, str] = {}
        self.next_request = 0

    def read_ns(self) -> int:
        with open(self.path, encoding="utf-8") as handle:
            whole, _, fraction = handle.read().strip().partition(".")
        return int(whole) * 1_000_000_000 + int((fraction + "000000000")[:9])

    def read(self) -> float:
        return self.read_ns() / 1e9

    def family(self, token: str) -> set[str]:
        found = {token}
        while True:
            more = {key for key, scope in self.scopes.items() if scope["parent"] in found} - found
            if not more:
                return found
            found |= more

    def kill(self, tokens: set[str]) -> None:
        for token in reversed(list(self.scopes)):
            if token in tokens:
                try:
                    os.killpg(self.scopes[token]["pid"], signal.SIGKILL)
                except ProcessLookupError:
                    pass

    def move_ns(self, target: int) -> bool:
        with self.changed, open(self.lock, "a", encoding="utf-8") as lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            now = self.read_ns()
            due = [(scope["deadline"], token) for token, scope in self.scopes.items()
                   if not scope["cut"] and scope["deadline"] is not None and scope["deadline"] <= target]
            expired = min(due, key=lambda item: item[0], default=None)
            end = max(now, expired[0] if expired else target)
            temporary = f"{self.path}.{os.getpid()}.{threading.get_ident()}"
            with open(temporary, "w", encoding="utf-8") as handle:
                handle.write(f"{end // 1_000_000_000}.{end % 1_000_000_000:09d}\n")
            os.replace(temporary, self.path)
            if expired:
                # Kill the command before its blocked read or delay can continue. Descendant
                # timeout commands have process groups of their own and must be killed too.
                for token in self.family(expired[1]):
                    self.scopes[token]["cut"] = True
                self.kill(self.family(expired[1]))
            self.changed.notify_all()
            return expired is None

    def advance(self, seconds: float) -> bool:
        return self.move_ns(self.read_ns() + round(seconds * 1e9))

    def begin_request(self) -> int:
        with self.changed:
            self.next_request += 1
            # The harness runs commands sequentially; the latest registered scope owns the
            # request. Registration is acknowledged before that scope's command can exec.
            active = [key for key, scope in self.scopes.items() if not scope["cut"]]
            self.requests[self.next_request] = active[-1] if active else ""
            return self.next_request

    def request_turn(self, ticket: int) -> None:
        with self.changed:
            if not self.changed.wait_for(lambda: next(iter(self.requests)) == ticket, HARNESS_GUARD):
                raise HarnessError("an earlier HTTP request never acknowledged its completion")

    def describe(self, ticket: int, request: str) -> None:
        with self.changed:
            self.request_lines[ticket] = request

    def end_request(self, ticket: int) -> None:
        with self.changed:
            del self.requests[ticket]
            self.request_lines.pop(ticket, None)
            self.changed.notify_all()

    def held(self, until: Any, client_gone: Any) -> bool:
        while not client_gone():
            with self.changed:
                targets = [scope["deadline"] for scope in self.scopes.values()
                           if not scope["cut"] and scope["deadline"] is not None]
                if until is not None:
                    targets.append(round(parse_time(until) * 1e9))
                if targets:
                    return self.move_ns(min(targets))
                # No simulated deadline: only cancellation or the harness guard can end the
                # hang. This real wait watches a fact; it advances no simulated time.
                self.changed.wait(0.02)
        return False

    def facts(self) -> str:
        """The clock, each registered command and each request in flight, on one line: what a
        harness failure names."""
        with self.changed:
            try:
                now = f"{self.read_ns() / 1e9:.3f}"
            except (OSError, ValueError):
                now = "unread"
            commands = [f"command {token} ({scope['command'].strip()}): group {scope['pid']}, parent "
                        f"{scope['parent'] or '-'}, from {scope['entry'] / 1e9:.3f}, deadline "
                        f"{'-' if scope['deadline'] is None else format(scope['deadline'] / 1e9, '.3f')}"
                        f"{', cut' if scope['cut'] else ''}" for token, scope in self.scopes.items()]
            requests = [f"request {ticket} ({self.request_lines.get(ticket, 'not yet read')}) of command "
                        f"{owner or '-'}" for ticket, owner in self.requests.items()]
            return "; ".join([f"clock {now}", *commands, *requests])

    def control(self, line: str) -> str | None:
        """One operation of the clock channel (ClockHandler): its result, or None for none."""
        op, _, rest = line.partition(" ")
        with self.changed:
            if op == "register":
                fields = rest.split(" ", 5)
                token, parent, pid, seconds, record = fields[:5]
                parent = "" if parent == "-" else parent
                if parent and (parent not in self.scopes or self.scopes[parent]["cut"]):
                    raise HarnessError("a subprocess started after its parent timeout ended")
                entry = self.read_ns()
                self.scopes[token] = dict(parent=parent, pid=int(pid), entry=entry, duration=seconds, cut=False,
                                          record=record == "yes", command=fields[5] if len(fields) > 5 else "",
                                          deadline=None if seconds == "-" else entry + round(float(seconds) * 1e9))
                return None
            if op == "cancel" and rest not in self.scopes:
                # A command given up on before its shell registered it, or one an outer cut ended.
                return None
            if op in ("finish", "cancel"):
                if rest not in self.scopes:
                    raise HarnessError(f"no command is registered as {rest}")
                family = self.family(rest)
                scope = self.scopes[rest]
                self.kill(family)
                if not self.changed.wait_for(lambda: not any(owner in family for owner in self.requests.values()),
                                             HARNESS_GUARD):
                    raise HarnessError(f"a subprocess ended but its HTTP request never finished: {self.facts()}")
                if op == "finish" and scope["record"]:
                    with open(os.path.join(os.path.dirname(self.path), "timeouts"), "a", encoding="utf-8") as log:
                        log.write(f'{scope["entry"] / 1e9:.9f}\t{scope["duration"]}\t'
                                  f'{"yes" if scope["cut"] else "no"}\t{self.read_ns() / 1e9:.9f}\n')
                for key in family:
                    self.scopes.pop(key, None)
                self.changed.notify_all()
                return ("yes" if scope["cut"] else "no") if op == "finish" else None
            if op == "facts":
                return self.facts()
            if op in ("drain", "move"):
                if not self.changed.wait_for(lambda: not self.requests, HARNESS_GUARD):
                    raise HarnessError(f"the HTTP server never drained its requests: {self.facts()}")
                if op == "move":
                    self.move_ns(self.read_ns() + int(rest[1:]) if rest.startswith("+") else int(rest))
                elif self.scopes:
                    raise HarnessError(f"a timeout scope survived the step that started it: {self.facts()}")
                return None
            raise HarnessError(f"unknown clock operation: {op}")


class ClockHandler(socketserver.StreamRequestHandler):
    """The clock channel, one operation a connection: a line `<op> [<arg>...]` in, and `ok` or
    `ok <result>`, else `error <why>`, out."""

    def handle(self) -> None:
        try:
            result = STAND.clock.control(self.rfile.readline().decode().rstrip("\n"))
            reply = "ok" if result is None else f"ok {result}"
        except Exception as error:
            reply = f"error {error}"
        try:
            self.wfile.write(" ".join(reply.splitlines()).encode() + b"\n")
        except ConnectionError:
            # A move that fired a deadline also killed the client making that move.
            pass


class ClockServer(socketserver.ThreadingTCPServer):
    daemon_threads = True


def link_header(path: str, params: dict[str, str], page: int, last: int) -> str:
    """GitHub's Link header for page `page` of `last`, its URLs on the repositories/<id> form."""
    base = re.sub(r"^/repos/[^/]+/[^/]+/", "/repositories/1/", path)

    def url(n: int) -> str:
        return f"<{API}{base}?{urllib.parse.urlencode({**params, 'page': str(n)})}>"

    links = []
    if page < last:
        links += [f'{url(page + 1)}; rel="next"', f'{url(last)}; rel="last"']
    if page > 1:
        links += [f'{url(page - 1)}; rel="prev"', f'{url(1)}; rel="first"']
    return ", ".join(links)


def paged(items: list[Any], params: dict[str, str], default: int, cap: int) -> tuple[list[Any], int, int]:
    size = min(int(params.get("per_page", default)), cap)
    page = max(int(params.get("page", "1")), 1)
    last = max((len(items) + size - 1) // size, 1)
    return items[(page - 1) * size:page * size], page, last


def run_as_of(run: dict[str, Any], now: float) -> dict[str, Any]:
    """A run object as of `now`: a run the replacement stand-in dispatched (`stand_in_completed_at`)
    is `in_progress` until that time and `completed` with `stand_in_conclusion` from it on; the
    stand-in's own fields are taken off, and any other run is served as it is."""
    out = {k: v for k, v in run.items() if not k.startswith("stand_in_") and k != "listed_from"}
    if "stand_in_completed_at" in run:
        done = run["stand_in_completed_at"]
        if done is not None and now >= float(done):
            out.update(status="completed", conclusion=run.get("stand_in_conclusion"), updated_at=iso(done))
        else:
            out.update(status="in_progress", conclusion=None, updated_at=iso(now))
    return out


class Stand:
    """The state the threads share: the files of the state dir, and each generation's counts."""

    def __init__(self, state: str) -> None:
        self.state = state
        self.clock = FakeClock(state)
        self.lock = threading.Lock()
        self.counts: dict[tuple[str, int], int] = {}
        self.spent_until: dict[str, float] = {}

    def file(self, name: str) -> str:
        return os.path.join(self.state, name)

    def text(self, name: str, default: str = "") -> str:
        try:
            with open(self.file(name), encoding="utf-8") as handle:
                return handle.read().strip()
        except FileNotFoundError:
            return default

    def json(self, name: str, default: Any = None) -> Any:
        try:
            with open(self.file(name), encoding="utf-8") as handle:
                return json.load(handle)
        except FileNotFoundError:
            return default

    def append(self, name: str, line: str) -> None:
        with self.lock, open(self.file(name), "a", encoding="utf-8") as handle:
            handle.write(line + "\n")

    def rule(self, request: str, agent: str, now: float) -> dict[str, Any]:
        """The first rule that holds for this request, counted in this generation."""
        generation = self.text("generation")
        chosen: dict[str, Any] = {}
        with self.lock:
            for index, rule in enumerate(self.json("rules.json", [])):
                if not re.search(rule["route"], request):
                    continue
                if "agent" in rule and not re.search(rule["agent"], agent):
                    continue
                if "from" in rule and now < parse_time(rule["from"]):
                    continue
                key = (generation, index)
                self.counts[key] = self.counts.get(key, 0) + 1
                if not chosen and ("attempts" not in rule or self.counts[key] in rule["attempts"]):
                    chosen = rule
        return chosen

    def check_runs(self, sha: str, now: float) -> list[dict[str, Any]]:
        runs = []
        for name in sorted(glob.glob(self.file("run-*.json"))):
            run = self.json(os.path.basename(name))
            if run.get("head_sha") != sha:
                continue
            listing = listing_as_of(self.json(f"jobs-{run['id']}.json", []), now)
            seen = {job["id"] for job in listing}
            listing += [job for job in listing_as_of(self.json(f"jobs-{run['id']}-attempt1.json", []), now)
                        if job["id"] not in seen]
            for job in listing:
                runs.append({
                    "id": job["id"], "name": job["name"], "node_id": job.get("node_id"),
                    "head_sha": sha, "external_id": str(uuid.uuid5(uuid.NAMESPACE_OID, str(job["id"]))),
                    "url": f"{API}/repos/cybermonklabs/legion/check-runs/{job['id']}",
                    "html_url": f"https://github.com/cybermonklabs/legion/runs/{job['id']}",
                    "details_url": f"https://github.com/cybermonklabs/legion/actions/runs/{run['id']}/job/{job['id']}",
                    "status": job["status"], "conclusion": job["conclusion"],
                    "started_at": job["started_at"], "completed_at": job["completed_at"],
                    "output": {"title": None, "summary": None, "text": None, "annotations_count": 0,
                               "annotations_url": f"{API}/repos/cybermonklabs/legion/check-runs/{job['id']}/annotations"},
                    "check_suite": {"id": run["check_suite_id"]},
                    "app": {"id": 15368, "slug": "github-actions", "name": "GitHub Actions"},
                    "pull_requests": [],
                })
        runs += self.json("check-runs-extra.json", [])
        return runs


STAND: Stand

# ci.yaml's workflow, as `actions/workflows/ci.yaml` answers it: `gh run list --workflow ci.yaml`
# reads its id there and lists the runs of `actions/workflows/<id>/runs`. The id is ci.yaml's own,
# the workflow_id of the run of testdata/ci-ok-merge-group/wfruns-dispatch-completed.json.
CI_WORKFLOW = {"id": 397779729, "name": "CI", "path": ".github/workflows/ci.yaml", "state": "active",
               "url": f"{API}/repos/cybermonklabs/legion/actions/workflows/397779729"}


class Handler(http.server.BaseHTTPRequestHandler):
    def send(self, status: int, body: bytes, content_type: str, headers: list[tuple[str, str]]) -> None:
        self.send_response(status)
        self.send_header("Content-Type", content_type)
        for name, value in headers:
            self.send_header(name, value)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def json_answer(self, status: int, body: Any, headers: list[tuple[str, str]] | None = None) -> int:
        self.send(status, json.dumps(body, separators=(",", ":")).encode(), "application/json; charset=utf-8",
                  headers or [])
        return status

    def client_gone(self) -> bool:
        readable, _, _ = select.select([self.connection], [], [], 0.02)
        if not readable:
            return False
        try:
            return self.connection.recv(1, socket.MSG_PEEK) == b""
        except OSError:
            return True

    def handle_any(self) -> None:
        ticket = self.server.tickets[self.connection]
        STAND.clock.request_turn(ticket)
        length = int(self.headers.get("Content-Length") or 0)
        data = self.rfile.read(length) if length else b""
        target = urllib.parse.urlsplit(self.path)
        path_q = target.path + (f"?{target.query}" if target.query else "")
        request = f"{self.command} {path_q}"
        STAND.clock.describe(ticket, request)
        if_none_match = self.headers.get("If-None-Match")
        arrival = STAND.clock.read()
        agent = self.headers.get("User-Agent") or "-"
        STAND.append("log", f"{arrival:.3f}\t{self.command}\t{path_q}\t{if_none_match or '-'}\t{agent}")
        rule = STAND.rule(request, agent, arrival)
        latency = float(rule.get("latency", 0))
        answer = str(rule.get("answer", ""))
        status: int | str = "-"
        spent = 0.0
        try:
            if not STAND.clock.advance(latency):
                self.close_connection = True
                return
            spent = latency
            if answer == "hold" and not STAND.clock.held(rule.get("until"), self.client_gone):
                self.close_connection = True
                return
            now = STAND.clock.read()
            if answer == "close":
                self.close_connection = True
            elif answer == "502":
                status = self.json_answer(502, {"message": "Server Error"})
            elif answer in ("spent", "spent-no-reset"):
                headers = [("x-ratelimit-limit", "15000"), ("x-ratelimit-remaining", "0"),
                           ("x-ratelimit-used", "15000"), ("x-ratelimit-resource", "core")]
                if answer == "spent":
                    reset = parse_time(rule["reset"])
                    headers.append(("x-ratelimit-reset", str(int(reset))))
                    generation = STAND.text("generation")
                    with STAND.lock:
                        STAND.spent_until[generation] = max(STAND.spent_until.get(generation, 0), reset)
                status = self.json_answer(403, {
                    "message": "API rate limit exceeded for installation ID 1.",
                    "documentation_url": "https://docs.github.com/rest/overview/rate-limits-for-the-rest-api",
                    "status": "403"}, headers)
            elif answer == "redirect":
                status = 301
                self.send(301, b"moved", "text/plain; charset=utf-8", [("Location", rule["location"])])
            else:
                status = self.route(target.path, dict(urllib.parse.parse_qsl(target.query)), if_none_match, data,
                                    now - float(rule.get("lag", 0)))
        finally:
            STAND.append("answers", f"{STAND.clock.read():.3f}\t{status}\t{self.command}\t{path_q}\t{spent}")

    def route(self, path: str, params: dict[str, str], if_none_match: str | None, data: bytes, now: float) -> int:
        if path == "/rate_limit":
            spent = now < STAND.spent_until.get(STAND.text("generation"), 0)
            reset = STAND.spent_until.get(STAND.text("generation"), 0) if spent else int(now) + 3600
            core = {"limit": 15000, "used": 15000 if spent else 0, "remaining": 0 if spent else 15000,
                    "reset": int(reset)}
            graphql = {"limit": 5000, "used": 0, "remaining": 5000, "reset": int(now) + 3600}
            return self.json_answer(200, {"resources": {"core": core, "graphql": graphql}, "rate": core})
        # A Link header's next page names the repository by id, as GitHub's does (link_header).
        match = re.fullmatch(r"/(?:repos/[^/]+/[^/]+|repositories/\d+)/(.*)", path)
        rest = match.group(1) if match else ""
        if self.command == "PATCH" and (m := re.fullmatch(r"check-runs/(\d+)", rest)):
            STAND.append("patches", f"{now:.3f}\t{m.group(1)}\t{data.decode(errors='replace')}")
            return self.json_answer(200, {"id": int(m.group(1))})
        if self.command != "GET":
            return self.json_answer(404, {"message": "Not Found"})
        if m := re.fullmatch(r"actions/runs/(\d+)(/attempts/1)?", rest):
            run = STAND.json(f"run-{int(m.group(1))}.json")
            if run is None:
                return self.json_answer(404, {"message": "Not Found"})
            run = run_as_of(run, now)
            if m.group(2):
                run["run_attempt"] = 1
            return self.json_answer(200, run)
        if m := re.fullmatch(r"actions/runs/(\d+)/(attempts/1/)?jobs", rest):
            run_id = int(m.group(1))
            listing = STAND.json(f"jobs-{run_id}.json")
            if m.group(2):
                listing = STAND.json(f"jobs-{run_id}-attempt1.json", listing)
            if listing is None:
                return self.json_answer(404, {"message": "Not Found"})
            jobs = listing_as_of(listing, now)
            page, number, last = paged(jobs, params, 30, 100)
            link = link_header(path, params, number, last)
            return self.json_answer(200, {"total_count": len(jobs), "jobs": page}, [("Link", link)] if link else [])
        if rest == "actions/workflows/ci.yaml":
            return self.json_answer(200, CI_WORKFLOW)
        if rest in ("actions/workflows/ci.yaml/runs", f"actions/workflows/{CI_WORKFLOW['id']}/runs"):
            listed = sorted((run_as_of(r, now) for r in STAND.json("workflow-runs.json", [])
                             if ("listed_from" not in r or parse_time(r["listed_from"]) <= now)
                             and ("event" not in params or r.get("event") == params["event"])
                             and ("branch" not in params or r.get("head_branch") == params["branch"])
                             and ("head_sha" not in params or r.get("head_sha") == params["head_sha"])),
                            key=lambda r: (parse_time(r["created_at"]), r["id"]), reverse=True)
            page, number, last = paged(listed, params, 30, 100)
            link = link_header(path, params, number, last)
            return self.json_answer(200, {"total_count": len(listed), "workflow_runs": page},
                                    [("Link", link)] if link else [])
        if m := re.fullmatch(r"actions/runs/(\d+)/artifacts", rest):
            listed = [a for a in STAND.json(f"artifacts-{int(m.group(1))}.json", [])
                      if ("name" not in params or a.get("name") == params["name"]) and parse_time(a["created_at"]) <= now]
            page, number, last = paged(listed, params, 30, int(STAND.text("artifacts-page-size", "100")))
            link = link_header(path, params, number, last)
            return self.json_answer(200, {"total_count": len(listed), "artifacts": page}, [("Link", link)] if link else [])
        if m := re.fullmatch(r"actions/artifacts/(\d+)/zip", rest):
            name = STAND.file(f"zip-{int(m.group(1))}.zip")
            if not os.path.exists(name):
                return self.json_answer(404, {"message": "Not Found"})
            with open(name, "rb") as handle:
                self.send(200, handle.read(), "application/zip", [])
            return 200
        if m := re.fullmatch(r"check-runs/(\d+)/annotations", rest):
            return self.json_answer(200, STAND.json(f"annotations-{int(m.group(1))}.json", []))
        if m := re.fullmatch(r"commits/([0-9a-f]+)/check-runs", rest):
            runs = [r for r in STAND.check_runs(m.group(1), now)
                    if ("status" not in params or r["status"] == params["status"])
                    and ("check_name" not in params or r["name"] == params["check_name"])]
            page, number, last = paged(runs, params, 30, 100)
            body = json.dumps({"total_count": len(runs), "check_runs": page}, separators=(",", ":")).encode()
            digest = hashlib.sha256(body).hexdigest()
            if if_none_match is not None and if_none_match.removeprefix("W/").strip('"') == digest:
                self.send_response(304)
                self.send_header("ETag", f'"{digest}"')
                self.end_headers()
                return 304
            link = link_header(path, params, number, last)
            self.send(200, body, "application/json; charset=utf-8",
                      [("ETag", f'W/"{digest}"')] + ([("Link", link)] if link else []))
            return 200
        return self.json_answer(404, {"message": "Not Found"})

    do_GET = do_POST = do_PATCH = handle_any

    def log_message(self, *args: Any) -> None:
        pass


class Server(socketserver.ThreadingTCPServer):
    allow_reuse_address = True
    daemon_threads = True

    def __init__(self, *args: Any) -> None:
        self.tickets: dict[socket.socket, int] = {}
        super().__init__(*args)

    def process_request(self, request: socket.socket, client_address: Any) -> None:
        # Register before the thread is scheduled: a child that exits cannot outrun a handler
        # that has accepted its request but has not started running yet.
        self.tickets[request] = STAND.clock.begin_request()
        super().process_request(request, client_address)

    def process_request_thread(self, request: socket.socket, client_address: Any) -> None:
        try:
            super().process_request_thread(request, client_address)
        finally:
            STAND.clock.end_request(self.tickets.pop(request))

    # A client the test's timeout cut goes away mid-answer; the write into its closed socket is no
    # fault. Any other error is the stand-in's own: its traceback goes to stderr, the test's log.
    def handle_error(self, request: Any, client_address: Any) -> None:
        if not isinstance(sys.exc_info()[1], ConnectionError):
            super().handle_error(request, client_address)


def interrupted(signum: int, frame: Any) -> None:
    raise SystemExit(128 + signum)


def serve(state: str, ready: str) -> int:
    global STAND
    STAND = Stand(state)

    def stop(signum: int, frame: Any) -> None:
        with STAND.clock.changed:
            if STAND.clock.scopes or STAND.clock.requests:
                print(f"stopped by signal {signum} with commands or requests in flight: {STAND.clock.facts()}",
                      file=sys.stderr)
            STAND.clock.kill(set(STAND.clock.scopes))
        interrupted(signum, frame)

    signal.signal(signal.SIGTERM, stop)
    signal.signal(signal.SIGINT, stop)
    with ClockServer(("127.0.0.1", 0), ClockHandler) as control, Server(("127.0.0.1", 0), Handler) as httpd:
        threading.Thread(target=control.serve_forever, daemon=True).start()
        # Each socket stays bound, on the port the kernel gave it, until this process exits.
        with open(ready, "w", encoding="utf-8") as handle:
            handle.write(f"{httpd.server_address[1]} {control.server_address[1]}\n")
        httpd.serve_forever()
    return 0


MARKER = re.compile(r"^cancelled from outside, upstream: (.+)$")
OWN_LIMIT = "The job has exceeded the maximum execution time of"
OUTSIDE = ("CL7", "CL8", "CL9", "CL9b")


class Refused(Exception):
    """A read of the replacement stand-in that GitHub refused."""


def write_json(path: str, value: Any) -> None:
    """Writes the file whole, through a rename, so the stand-in GitHub never reads half of it."""
    temporary = f"{path}.{os.getpid()}"
    with open(temporary, "w", encoding="utf-8") as handle:
        json.dump(value, handle)
    os.replace(temporary, path)


class Replace:
    """The stand-in of `ci-ok-replace.sh verdict <jobs file>` (the docstring above)."""

    def __init__(self, srv: str, call: str, jobs_file: str) -> None:
        env = os.environ
        self.srv, self.call = srv, call
        self.state_dir = env["CI_OK_REPLACE_STATE"]
        self.upload = env.get("MERGE_GROUP_WORK_UPLOAD", "")
        self.repo, self.run = env["GITHUB_REPOSITORY"], env["GITHUB_RUN_ID"]
        self.base_sha, self.head_sha = env.get("BASE_SHA", ""), env["HEAD_SHA"]
        self.branch = env["HEAD_REF"].removeprefix("refs/heads/")
        self.token = env.get("GH_TOKEN", "")
        self.now = FakeClock(srv).read()
        self.reads: list[dict[str, Any]] = []
        self.run_list: list[dict[str, Any]] | None = None
        self.dispatched_now: set[str] = set()
        with open(jobs_file, encoding="utf-8") as handle:
            self.before: list[dict[str, Any]] = json.load(handle)
        with open(os.path.join(srv, "replace-plan.json"), encoding="utf-8") as handle:
            self.plan: dict[str, Any] = json.load(handle)
        with open(os.path.join(self.state_dir, "declared.json"), encoding="utf-8") as handle:
            declared = json.load(handle)
        # entry_of: the job of ci.yaml each name the declared set holds is under; legs_of: the legs
        # of a matrix job by its whole names; callers: each caller's name and its called jobs.
        self.entry_of: dict[str, str] = {}
        self.legs_of: dict[str, list[str]] = {}
        self.callers: dict[str, tuple[str, list[dict[str, Any]]]] = {}
        for entry in declared:
            for name in entry["whole"]:
                self.entry_of[name] = entry["id"]
            for job in entry.get("jobs", [entry]):
                for name in job.get("legs", []) + job["whole"]:
                    self.entry_of[name] = entry["id"]
                for name in job["whole"]:
                    self.legs_of[name] = job.get("legs", [])
            if "jobs" in entry:
                self.callers[entry["id"]] = (entry["whole"][0], entry["jobs"])
        self.path = os.path.join(self.state_dir, "stand-in-replace.json")
        try:
            with open(self.path, encoding="utf-8") as handle:
                self.state: dict[str, Any] = json.load(handle)
        except FileNotFoundError:
            initial = self.plan.get("initial", {})
            self.state = {"uploaded": bool(initial.get("uploaded")), "record": bool(initial.get("uploaded")),
                          "works": {}, "classes": {}}
            for made in initial.get("dispatched", []):
                work = self.state["works"].setdefault(made["work"], {"attempts": [], "status": None, "lost": []})
                self.dispatch(made["work"], work, made["attempt"], float(made["at"]), logged=False)

    def get(self, route: str) -> tuple[Any, str]:
        request = urllib.request.Request(f"{API}/repos/{self.repo}/{route}", headers={
            "User-Agent": "ci-ok-replace-stand-in", "Accept": "application/vnd.github+json",
            "Authorization": f"Bearer {self.token}"})
        try:
            with urllib.request.urlopen(request, timeout=HARNESS_GUARD) as answer:
                status, link, body = answer.status, answer.headers.get("Link") or "", json.load(answer)
        except urllib.error.HTTPError as error:
            self.reads.append({"route": route, "status": error.code})
            raise Refused(f"{route} answered {error.code}") from error
        except (OSError, ValueError) as error:
            if isinstance(error, TimeoutError) or (isinstance(error, urllib.error.URLError)
                                                 and isinstance(error.reason, TimeoutError)):
                raise HarnessError(f"the replacement stand-in's request never completed: {route}") from error
            self.reads.append({"route": route, "status": None})
            raise Refused(f"{route}: {error}") from error
        self.reads.append({"route": route, "status": status})
        return body, link

    def pages(self, route: str, key: str) -> list[Any]:
        items: list[Any] = []
        page = 1
        while True:
            body, link = self.get(f"{route}&page={page}")
            items += body[key]
            if key == "workflow_runs":
                # The status the list gave each replacement run of this run: a case reads off it the
                # read on which the stand-in first saw a run completed.
                self.reads[-1]["runs"] = [{"id": r["id"], "status": r.get("status")} for r in body[key]
                                          if str(r.get("display_title", "")).startswith(f"CI replacement: run {self.run}, ")]
            found = re.search(r'[?&]page=(\d+)[^>]*>; rel="next"', link)
            if not found:
                return items
            page = int(found.group(1))

    def read_run(self, run_id: int) -> tuple[dict[str, Any], list[dict[str, Any]]]:
        run, _ = self.get(f"actions/runs/{run_id}/attempts/1")
        self.reads[-1].update(run_status=run.get("status"))
        return run, self.pages(f"actions/runs/{run_id}/attempts/1/jobs?per_page=100", "jobs")

    def classify(self, job: dict[str, Any]) -> tuple[str, str, str | None]:
        """The class of an ended job (CL2 to CL10), its kind (success, skipped, outside or failure)
        and, for CL9, the producer its marker names; kept for each job id, which never changes."""
        key = str(job["id"])
        if key in self.state["classes"]:
            code, kind, producer = self.state["classes"][key]
            return code, kind, producer
        conclusion, producer = job.get("conclusion"), None
        if key in self.plan.get("classes", {}):
            code = self.plan["classes"][key]
        elif conclusion in ("success", "skipped"):
            code = "CL2" if conclusion == "success" else "CL3"
        elif conclusion == "cancelled":
            notes, _ = self.get(f"check-runs/{job['id']}/annotations")
            code = "CL5" if any(str(n.get("message", "")).startswith(OWN_LIMIT) for n in notes) else "CL7"
        elif conclusion == "failure":
            notes, _ = self.get(f"check-runs/{job['id']}/annotations")
            markers = [m.group(1) for n in notes if (m := MARKER.match(str(n.get("message", ""))))]
            code, producer = ("CL9", markers[0]) if len(markers) == 1 else ("CL10", None)
        else:
            code = "CL10"
        kind = {"CL2": "success", "CL3": "skipped"}.get(code, "outside" if code in OUTSIDE else "failure")
        self.state["classes"][key] = [code, kind, producer]
        return code, kind, producer

    def of_work(self, name: str, work: str) -> bool:
        return name in self.entry_of and (work == "changes" or self.entry_of[name] == work)

    def work_of(self, name: str, lost: set[str], klass: dict[str, tuple[str, str, str | None]]) -> str:
        if "changes" in lost:
            return "changes"
        for _ in range(len(lost)):
            code, _, producer = klass[name]
            if code != "CL9" or producer not in lost or producer == name:
                break
            name = producer
        return self.entry_of[name]

    def fail(self, work: dict[str, Any], cause: str) -> None:
        work["status"], work["cause"] = "failed", cause

    def record(self) -> None:
        """The record of merge-group-work: the base, the head and changes' result (no outputs:
        nothing these rows read takes them)."""
        directory = os.path.join(self.state_dir, "merge-group-work")
        os.makedirs(directory, exist_ok=True)
        changes = next((j for j in self.before if j["name"] == "changes"), {})
        write_json(os.path.join(directory, "merge-group-work.json"),
                   {"base_sha": self.base_sha, "head_sha": self.head_sha, "changes": {"result": changes.get("conclusion")}})
        self.state["record"] = True

    def dispatch(self, name: str, work: dict[str, Any], attempt: int, at: float, logged: bool = True) -> None:
        spec = self.plan["works"][name][attempt - 1]
        returns = spec.get("returns_id", True)
        if logged:
            with open(os.path.join(self.srv, "replace-dispatches"), "a", encoding="utf-8") as handle:
                handle.write(f"{at:.3f}\t{name}\t{attempt}\t{spec.get('run', '-')}\t{'id' if returns else 'pending'}\n")
            self.dispatched_now.add(name)
        if "refuse" in spec:
            self.fail(work, f"GitHub refused the dispatch: {spec['refuse']}")
            return
        self.materialize(spec, name, attempt, at)
        work["attempts"].append({"n": attempt, "run": spec["run"] if returns else None})
        work["status"] = "replacing"

    def materialize(self, spec: dict[str, Any], work: str, attempt: int, at: float) -> None:
        """The run of a dispatch, in the stand-in GitHub's files, each time of its templates moved to
        the time of the dispatch."""
        run_id = int(spec["run"])

        def template(name: str, run_attempt: int) -> list[dict[str, Any]]:
            with open(os.path.join(self.srv, name), encoding="utf-8") as handle:
                jobs = json.load(handle)
            for job in jobs:
                for step in [job, *(job.get("steps") or [])]:
                    for field in ("created_at", "started_at", "completed_at"):
                        if isinstance(step.get(field), (int, float)):
                            step[field] = iso(at + step[field])
                job.update(run_id=run_id, head_sha=self.head_sha, head_branch=self.branch, run_attempt=run_attempt,
                           run_url=f"{API}/repos/{self.repo}/actions/runs/{run_id}")
            return jobs

        first = template(spec["jobs"], 1)
        latest = template(spec["latest"], 2) if spec.get("latest") else None
        ends = [parse_time(j["completed_at"]) for j in first if j.get("completed_at")]
        if "complete_after" in spec:
            completed: float | None = at + float(spec["complete_after"])
        else:
            completed = max(ends) + 2 if ends and len(ends) == len(first) else None
        shape: dict[str, Any] = {}
        if "run_shape" in self.plan:
            with open(self.plan["run_shape"], encoding="utf-8") as handle:
                shape = json.load(handle)["workflow_runs"][0]
        bot = {**shape.get("actor", {}), "login": "github-actions[bot]", "type": "Bot"}
        run = {k: v for k, v in shape.items() if k not in ("status", "conclusion", "updated_at")}
        run.update(
            id=run_id, name="CI", event="workflow_dispatch", head_branch=self.branch, head_sha=self.head_sha,
            display_title=f"CI replacement: run {self.run}, work {work}, attempt {attempt}, head {self.head_sha}",
            run_attempt=2 if latest else 1, check_suite_id=int(spec.get("suite", run_id + 1)),
            created_at=iso(at), run_started_at=iso(at), actor=bot, triggering_actor=bot,
            stand_in_completed_at=completed,
            stand_in_conclusion=spec.get("conclusion")
            or ("failure" if any(j.get("conclusion") == "failure" for j in first) else "success"))
        write_json(os.path.join(self.srv, f"jobs-{run_id}-attempt1.json"), first)
        write_json(os.path.join(self.srv, f"jobs-{run_id}.json"), latest or first)
        write_json(os.path.join(self.srv, f"run-{run_id}.json"), run)
        if "artifacts" in spec:
            artifact: dict[str, Any] = {}
            if "artifact_shape" in self.plan:
                with open(self.plan["artifact_shape"], encoding="utf-8") as handle:
                    artifact = {k: v for k, v in json.load(handle)["artifacts"][0].items() if k not in ("node_id", "digest")}
            made = []
            for a in spec["artifacts"]:
                created, url = iso(at + float(a["created_after"])), f"{API}/repos/{self.repo}/actions/artifacts/{a['id']}"
                made.append({**artifact, "id": a["id"], "name": "changes-outputs", "url": url, "archive_download_url": f"{url}/zip",
                             "created_at": created, "updated_at": created,
                             "workflow_run": {**artifact.get("workflow_run", {}), "id": run_id, "head_branch": self.branch,
                                              "head_sha": self.head_sha}})
            write_json(os.path.join(self.srv, f"artifacts-{run_id}.json"), made)
        listed = os.path.join(self.srv, "workflow-runs.json")
        with open(listed + ".lock", "a", encoding="utf-8") as lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            try:
                with open(listed, encoding="utf-8") as handle:
                    runs = json.load(handle)
            except FileNotFoundError:
                runs = []
            write_json(listed, runs + [{**run, "listed_from": at + float(spec.get("listed_after", 0))}])

    def find(self, work: str, attempt: int) -> int | None:
        """WK8: the run of a dispatch that returned no run id, once its run list shows it."""
        if self.run_list is None:
            self.run_list = self.pages(
                f"actions/workflows/ci.yaml/runs?event=workflow_dispatch&branch={self.branch}&per_page=100",
                "workflow_runs")
        title = f"CI replacement: run {self.run}, work {work}, attempt {attempt}, head {self.head_sha}"
        return next((r["id"] for r in self.run_list if (r.get("actor") or {}).get("login") == "github-actions[bot]"
                     and r.get("head_sha") == self.head_sha and r.get("display_title") == title), None)

    def unlisted(self, work: str, judged: dict[str, dict[str, Any]]) -> bool:
        """WK12b: a job the work's caller's file declares that the jobs file does not list yet, the
        caller listed by at least one job of it."""
        if work not in self.callers:
            return False
        caller, jobs = self.callers[work]
        if not any(self.entry_of.get(n) == work and n != caller for n in judged):
            return False
        return any(not any(w in judged for w in job["whole"]) and any(leg not in judged for leg in job["legs"])
                   for job in jobs)

    def decide(self, name: str, work: dict[str, Any], judged: dict[str, dict[str, Any]]) -> None:
        if not work["attempts"]:
            if not self.state["uploaded"]:
                if self.upload == "failure":
                    self.fail(work, "the upload of merge-group-work failed")
                    return
                if self.upload != "success":
                    if not self.state["record"]:
                        self.record()
                    work["status"] = "upload"
                    return
                self.state["uploaded"] = True
            self.dispatch(name, work, 1, self.now)
        if name not in self.dispatched_now and work["status"] == "replacing":
            self.follow(name, work, judged)

    def follow(self, name: str, work: dict[str, Any], judged: dict[str, dict[str, Any]]) -> None:
        for attempt in work["attempts"]:
            if attempt["run"] is None:
                attempt["run"] = self.find(name, attempt["n"])
        known = {a["n"]: self.read_run(a["run"]) for a in work["attempts"] if a["run"] is not None}
        owed = [(run, job) for run, jobs in known.values() for job in jobs
                if job.get("status") == "completed" and (job["name"] == "changes" or self.of_work(job["name"], name))]
        for run, job in owed:
            if self.classify(job)[1] == "failure":
                self.fail(work, f"the group fails already: {job['name']} of replacement run {run['id']} ended "
                                f"{job.get('conclusion')}")
                return
        newest = work["attempts"][-1]
        if newest["run"] is None:
            return
        run, jobs = known[newest["n"]]
        work["listed"] = {j["name"]: j.get("conclusion") for j in jobs if self.of_work(j["name"], name)}
        if any(r is run and self.classify(j)[1] == "outside" for r, j in owed):
            if newest["n"] == 1:
                self.dispatch(name, work, 2, self.now)
            else:
                self.fail(work, f"the third cancel from outside of {name} in this group")
            return
        if run.get("status") != "completed":
            return
        if run.get("conclusion") == "cancelled":
            self.fail(work, f"replacement run {run['id']} was cancelled")
            return
        changes = next((j for j in jobs if j["name"] == "changes"), None)
        if changes is None:
            self.fail(work, f"replacement run {run['id']} has no changes job")
            return
        if changes.get("conclusion") != "success":
            self.fail(work, f"replacement run {run['id']}: changes ended {changes.get('conclusion')}")
            return
        if (any(j.get("status") != "completed" for n, j in judged.items() if self.of_work(n, name))
                or self.unlisted(name, judged)
                or any(r.get("status") != "completed" for n, (r, _) in known.items() if n != newest["n"])
                or any(a["run"] is None for a in work["attempts"])):
            return
        listed = {j["name"]: j for j in jobs}
        for lost in work["lost"]:
            if any(leg not in listed or listed[leg].get("conclusion") == "skipped" for leg in self.legs_of.get(lost) or [lost]):
                self.fail(work, f"replacement run {run['id']} did not run {lost}")
                return
        work["status"], work["replaced"] = "replaced", newest["run"]

    def lines(self) -> list[str]:
        judged = {j["name"]: j for j in self.before if j["name"] in self.entry_of}
        klass: dict[str, tuple[str, str, str | None]] = {}
        for job in self.before:
            if job.get("status") != "completed":
                continue
            klass_of = self.classify(job)
            sys.stderr.write(f"ci-ok-replace: {job['name']}: {klass_of[0]} ({klass_of[1]})\n")
            if job["name"] in judged:
                klass[job["name"]] = klass_of
        works: dict[str, dict[str, Any]] = self.state["works"]
        lost = {n for n, (_, kind, _) in klass.items() if kind == "outside"}
        for job in sorted(lost):
            work = works.setdefault(self.work_of(job, lost, klass), {"attempts": [], "status": None, "lost": []})
            if job not in work["lost"]:
                work["lost"].append(job)
        failure = next((n for n in judged if n in klass and klass[n][1] == "failure"), None)
        if failure is not None:
            for work in works.values():
                if work["status"] != "failed":
                    self.fail(work, f"the group fails already: {failure} failed")
        else:
            for name, work in works.items():
                if work["status"] not in ("failed", "replaced"):
                    self.decide(name, work, judged)
            failed = next(((n, w["cause"]) for n, w in works.items() if w["status"] == "failed"), None)
            for name, work in works.items():
                if failed and work["status"] != "failed":
                    self.fail(work, f"the group fails already: {failed[0]} has no replacement: {failed[1]}")
        out: list[str] = []
        for name, work in works.items():
            owed = [n for n in judged if self.of_work(n, name)]
            listed = work.get("listed", {})
            owed += [n for n in listed if n not in judged]
            if work["status"] == "upload":
                out += [f"{n}\tupload\t{os.path.join(self.state_dir, 'merge-group-work')}" for n in owed]
            elif work["status"] == "failed":
                out += [f"{n}\tno-replacement\t{work['cause']}" for n in owed
                        if n in judged and judged[n].get("status") == "completed"]
            elif work["status"] == "replaced":
                out += [f"{n}\treplaced\t{listed[n]}\t{work['replaced']}" for n in owed if n in listed]
            else:
                newest = work["attempts"][-1]["run"] if work["attempts"] else None
                out += [f"{n}\treplacing\t{'pending' if newest is None else newest}" for n in owed]
        return out

    def save(self) -> None:
        write_json(self.path, self.state)
        write_json(os.path.join(self.srv, f"replace-reads-{self.call}.json"), self.reads)


def replace(srv: str, call: str, jobs_file: str) -> int:
    stand = Replace(srv, call, jobs_file)
    status = 0
    try:
        lines = stand.lines()
    except Refused as error:
        sys.stderr.write(f"ci-ok-replace: GitHub refused a read: {error}\n")
        lines, status = [], 1
    stand.save()
    for line in lines:
        print(line)
    return status


def main(argv: list[str]) -> int:
    if len(argv) == 4 and argv[1] == "as-of":
        with open(argv[2], "r", encoding="utf-8") as fh:
            data = json.load(fh)
        shaped = listing_as_of(data, argv[3])
        json.dump(shaped, sys.stdout, separators=(",", ":"))
        sys.stdout.write("\n")
        return 0
    if len(argv) == 4 and argv[1] == "serve":
        return serve(argv[2], argv[3])
    if len(argv) == 5 and argv[1] == "replace":
        try:
            return replace(argv[2], argv[3], argv[4])
        except HarnessError as error:
            # 125, the harness's own failure, which the test's stand-in of the script reports as one.
            print(f"the stand-in of the replacement script could not finish: {error}", file=sys.stderr)
            return 125
    sys.stderr.write(
        "usage: ci-ok-merge-group-stand-in.py as-of <jobs json> <iso-or-epoch>\n"
        "       ci-ok-merge-group-stand-in.py serve <state dir> <ready file>\n"
        "       ci-ok-merge-group-stand-in.py replace <state dir> <call> <jobs file>\n"
    )
    return 2


if __name__ == "__main__":
    raise SystemExit(main(sys.argv))
