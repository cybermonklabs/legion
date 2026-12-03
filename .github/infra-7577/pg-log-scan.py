#!/usr/bin/env python3
"""pg-log-scan.py: read a CI PostgreSQL server's log for the crash of job 139182217230 (INFRA-7577).

Three forms:

  pg-log-scan.py --job-log <file> [--job-id <id>] [--check-job]
      One GitHub job log, read after the job ended. The scanner finds each PostgreSQL server the
      job started: each service (a `Starting <name> service container` group, with the container
      id of its `docker start`) and each `docker run ... ghcr.io/cybermonklabs/legion/ci@sha256:...`
      with its `--name`. A server's block runs from a line `##[command]/usr/bin/docker logs
      --details <container id>` (or `docker logs <name>`) to the next line that starts `##[` or
      holds `Stop and remove container`. `--check-job` adds the check-job test: the job started a
      server and its log names the package (a result line `ok`, `FAIL`, `pass` or `fail` then
      github.com/sjawhar/envoy/internal/dispatch/api, or the path ./internal/dispatch/api/);
      a job that fails it gets ` flag=not-a-check-job` on its job line.

  pg-log-scan.py --server-log <file> [--job-id <id>] [--server-name <name>]
      One server's log as `docker logs --details <id> > <file> 2>&1` writes it (each line starts
      with a space), or the harness's /work/pg.log (the same lines with no space).

  pg-log-scan.py --ci --start <RFC 3339> --end <RFC 3339> [--names <file>] --state-dir <dir>
      The job reader. It lists the ci.yaml runs of pull_request and merge_group created in the
      window, hour by hour (each hour's listed ids must equal its total_count), reads every
      attempt's jobs, and reads and scans (with --check-job) the log of each job whose name is a
      line of --names (default: the seven job names below). It prints each job's lines, the
      totals of each verdict, then each other job name of the window with its number of jobs.
      It reads `gh api rate_limit` before each hour and every 100 calls, and sleeps until the
      reset while fewer than 3,000 calls remain. It keeps each hour's run list, each run's job
      list and each job's verdict under --state-dir, so a stopped read resumes where it stopped;
      it keeps a job's log there only when its verdict is `hit`. One reader holds a state
      directory at a time: a second reader of the same directory waits until the first ends.

Without --job-id the job id is the longest run of digits in the file's base name, else `-`.

The scanner reads the server's message lines `<yyyy-mm-dd hh:mm:ss.mmm> UTC [<pid>] <LEVEL>:  `,
with an optional SQLSTATE and `: ` before the text (log_error_verbosity = verbose). LOCATION,
STATEMENT, DETAIL, CONTEXT, BACKTRACE, HINT and QUERY lines, and tab-indented lines, belong to the
message before them. A byte-order mark at a line's start and ANSI colour codes are dropped.

Counts: panics (messages of level PANIC), enlarge (text starts `ResourceOwnerEnlarge called after
release started`), signal (text holds `was terminated by signal`), reinit (text starts `all server
processes terminated; reinitializing`), cancels (text starts `canceling statement due to user
request`) and horizon_cancels (a cancel whose STATEMENT, before that pid's next message, holds
`pg_current_xact_id()::text`).

A server's verdict is `hit` when panics, enlarge, signal or reinit is above 0; `clean` when none
is and its block holds a server line; `missing` when it has no block, its block holds no server
line, or the file is empty or unreadable. A hit's signature is `g1` when one pid logs
`ResourceOwnerEnlarge called after release started`, then a PANIC `ERRORDATA_STACK_SIZE
exceeded`, and the postmaster then logs that pid `terminated by signal 6`; `enlarge` for another
hit with an enlarge message; `other` for any other hit. A job's verdict is `hit` if a server's is,
else `missing` if a server's is, else `clean`; `no-service` when it started no server.

Output, one line per server and then one job line (server=job, the strongest signature of its
servers, the sums of the counts):

  pg-log-scan: job=<id> server=<name> verdict=<hit|clean|missing> signature=<g1|enlarge|other|none>
      panics=<n> enlarge=<n> signal=<n> reinit=<n> cancels=<n> horizon_cancels=<n>

Exit status: 0 when the scan ran, whatever the verdict; 2 on a usage error or an unreadable
argument file (an unreadable --job-log or --server-log still prints its `missing` lines); 1 when
the --ci reader stops on an error it names (a listing that does not match its total_count, or a
GitHub call that keeps failing). GitHub is read with `gh api` alone.
"""

import argparse
import collections
import datetime
import fcntl
import json
import os
import re
import subprocess
import sys
import time

REPO = "cybermonklabs/legion"
WORKFLOW = "ci.yaml"
EVENTS = ("pull_request", "merge_group")
DEFAULT_NAMES = (
    "envoy-go-race-api / envoy-go-race-api (leg 1)",
    "envoy-go-race-api / envoy-go-race-api (leg 2)",
    "envoy-go-race-api / envoy-go-race-api (leg 3)",
    "envoy-go / envoy-go (alone)",
    "envoy-go / envoy-go (race-impossible)",
    "envoy-go / envoy-go (skip counter)",
    "envoy-go-claim-model / envoy-go-claim-model",
)
RATE_FLOOR = 3000
RATE_RECHECK_CALLS = 100
RETRY_SLEEPS = (10, 30, 60, 120, 300)
# An hour's run list is kept on disk only once the hour ended this long ago.
SETTLED = datetime.timedelta(minutes=15)
# A list call tries pages of 100 items; GitHub answers some large runs' job pages with 502 again
# and again (run 45615033208, 176 jobs over two attempts), so it then lists them in smaller pages.
PAGE_SIZES = (100, 50, 25)

COUNTS = ("panics", "enlarge", "signal", "reinit", "cancels", "horizon_cancels")
HIT_COUNTS = ("panics", "enlarge", "signal", "reinit")
SIGNATURE_RANK = {"none": 0, "other": 1, "enlarge": 2, "g1": 3}

ENLARGE = "ResourceOwnerEnlarge called after release started"
STACK_FULL = "ERRORDATA_STACK_SIZE exceeded"
SIGNALLED = "was terminated by signal"
REINIT = "all server processes terminated; reinitializing"
CANCEL = "canceling statement due to user request"
HORIZON = "pg_current_xact_id()::text"

BOM = "\ufeff"
ANSI = re.compile(r"\x1b\[[0-9;]*[A-Za-z]")
TIME_COLUMN = re.compile(r"^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?Z(?: |$)")
SERVER_LINE = re.compile(
    r"^ ?\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}(?:\.\d+)? \S+ \[(\d+)\] ([A-Z]+[0-9]?):(?: +(.*))?$"
)
CONTINUATION = re.compile(r"^ ?\t")
SQLSTATE = re.compile(r"^[0-9A-Z]{5}: ")
FIELDS = frozenset({"LOCATION", "STATEMENT", "DETAIL", "CONTEXT", "BACKTRACE", "HINT", "QUERY"})
SIGNAL_6 = re.compile(r"\(PID (\d+)\) was terminated by signal 6\b")

SERVICE_GROUP = re.compile(r"^##\[group\]Starting (\S+) service container\s*$")
DOCKER_START = re.compile(r"^##\[command\]\S*docker\s+start\s+([0-9a-f]{12,64})\s*$")
DOCKER_CREATE_NAME = re.compile(r"^##\[command\]\S*docker\s+create\s.*?--name[ =](\S+)")
DOCKER_RUN = re.compile(r"\bdocker\s+run\b")
RUN_NAME = re.compile(r"--name(?:=|\s+)(['\"]?)([^\s'\"]+)\1")
CI_IMAGE = "ghcr.io/cybermonklabs/legion/ci@sha256:"
DOCKER_LOGS = re.compile(r"\bdocker\s+logs\b(.*)$")
RESULT_LINE = re.compile(
    r"^(?:ok|FAIL|pass|fail)\s+github\.com/sjawhar/envoy/internal/dispatch/api(?:\s|$)"
)
PACKAGE_PATH = "./internal/dispatch/api/"
# `gh: Not Found (HTTP 404)` for an API answer, `gh: HTTP 404` for a log whose download fails.
HTTP_STATUS = re.compile(r"\bHTTP (\d{3})\b")


def note(text):
    print(f"pg-log-scan: {text}", file=sys.stderr, flush=True)


def clean(raw):
    """A log line without its newline, a byte-order mark at its start, or ANSI colour codes."""
    line = raw.rstrip("\r\n")
    if line.startswith(BOM):
        line = line.lstrip(BOM)
    if "\x1b" in line:
        line = ANSI.sub("", line)
    return line


class Result:
    __slots__ = ("verdict", "signature", "counts")

    def __init__(self, verdict, signature="none", counts=None):
        self.verdict = verdict
        self.signature = signature
        self.counts = counts if counts is not None else dict.fromkeys(COUNTS, 0)


def missing():
    return Result("missing")


class _Message:
    __slots__ = ("cancel", "horizon")

    def __init__(self, cancel):
        self.cancel = cancel
        self.horizon = False


class ServerScan:
    """One server's block, fed one line at a time with the runner's time column already removed."""

    def __init__(self):
        self.server_lines = 0
        self.counts = dict.fromkeys(COUNTS, 0)
        self._latest = {}  # pid -> that pid's latest message
        self._target = None  # (message, field) that a continuation line extends
        self._enlarged = set()  # pids that logged ENLARGE
        self._panicked = set()  # pids that logged ENLARGE and then a PANIC STACK_FULL
        self._g1 = False

    def feed(self, line):
        m = SERVER_LINE.match(line)
        if m:
            self.server_lines += 1
            pid, level, text = m.group(1), m.group(2), m.group(3) or ""
            if level in FIELDS:
                message = self._latest.get(pid)
                self._target = (message, level) if message is not None else None
                if message is not None:
                    self._field_text(message, level, text)
                return
            text = SQLSTATE.sub("", text, count=1)
            message = _Message(text.startswith(CANCEL))
            self._latest[pid] = message
            self._target = (message, None)
            self._count(pid, level, text)
            return
        if CONTINUATION.match(line):
            if self._target is not None:
                self._field_text(self._target[0], self._target[1], line)
            return
        if line.strip():
            self._target = None

    def _field_text(self, message, field, text):
        if field == "STATEMENT" and message.cancel and not message.horizon and HORIZON in text:
            message.horizon = True
            self.counts["horizon_cancels"] += 1

    def _count(self, pid, level, text):
        counts = self.counts
        if level == "PANIC":
            counts["panics"] += 1
            if text.startswith(STACK_FULL) and pid in self._enlarged:
                self._panicked.add(pid)
        if text.startswith(ENLARGE):
            counts["enlarge"] += 1
            self._enlarged.add(pid)
        if SIGNALLED in text:
            counts["signal"] += 1
            m = SIGNAL_6.search(text)
            if m and m.group(1) in self._panicked:
                self._g1 = True
        if text.startswith(REINIT):
            counts["reinit"] += 1
        if text.startswith(CANCEL):
            counts["cancels"] += 1

    def result(self):
        counts = dict(self.counts)
        if any(counts[k] for k in HIT_COUNTS):
            signature = "g1" if self._g1 else "enlarge" if counts["enlarge"] else "other"
            return Result("hit", signature, counts)
        if self.server_lines:
            return Result("clean", "none", counts)
        return Result("missing", "none", counts)


class _Server:
    __slots__ = ("name", "keys", "best")

    def __init__(self, name):
        self.name = name
        self.keys = set()  # container ids and names a `docker logs` line can name
        self.best = None  # the ServerScan of its block with the most server lines


def scan_server_log(lines):
    scan = ServerScan()
    for raw in lines:
        scan.feed(clean(raw))
    return scan.result()


def scan_job_log(lines):
    """The servers of one GitHub job log, as [(name, Result)], whether the log names the package,
    and whether the log held any line."""
    servers = {}
    names_package = False
    any_line = False
    block = None
    block_server = None
    in_header = False
    service = None
    pending = None
    run_text = None

    def close_block():
        server = servers[block_server]
        if server.best is None or block.server_lines >= server.best.server_lines:
            server.best = block

    for raw in lines:
        body = TIME_COLUMN.sub("", clean(raw), count=1)
        if body.strip():
            any_line = True
        if not names_package and (PACKAGE_PATH in body or RESULT_LINE.match(body)):
            names_package = True
        if block is not None:
            if body.startswith("##[") or "Stop and remove container" in body:
                close_block()
                block = block_server = None
            else:
                block.feed(body)
                continue
        if body.startswith("##[group]"):
            in_header = True
            m = SERVICE_GROUP.match(body)
            service = m.group(1) if m else None
            if service is not None:
                servers.setdefault(service, _Server(service))
        elif body.startswith("##[endgroup]"):
            in_header = False
            service = None
            if pending is not None:
                block, block_server, pending = ServerScan(), pending, None
            continue
        if service is not None:
            m = DOCKER_START.match(body) or DOCKER_CREATE_NAME.match(body)
            if m:
                servers[service].keys.add(m.group(1))
        text = body[len("##[group]Run "):] if body.startswith("##[group]Run ") else body
        if run_text is not None:
            run_text += " " + text
        elif DOCKER_RUN.search(text):
            run_text = text
        if run_text is not None:
            if run_text.endswith("\\"):
                run_text = run_text[:-1]
            else:
                _register_docker_run(servers, run_text)
                run_text = None
        target = _logs_target(body, servers)
        if target is not None:
            if body.startswith("##[command]") or not in_header:
                block, block_server = ServerScan(), target
            else:
                pending = target
    if block is not None:
        close_block()
    found = [(s.name, s.best.result() if s.best is not None else missing()) for s in servers.values()]
    return found, names_package, any_line


def _register_docker_run(servers, text):
    m = DOCKER_RUN.search(text)
    rest = text[m.end():]
    if CI_IMAGE not in rest:
        return
    name = RUN_NAME.search(rest)
    if name is None:
        return
    server = servers.setdefault(name.group(2), _Server(name.group(2)))
    server.keys.add(name.group(2))


def _logs_target(body, servers):
    m = DOCKER_LOGS.search(body)
    if m is None or not servers:
        return None
    for token in m.group(1).split():
        if token[0] in ";|&>" or token.startswith("2>"):
            break
        token = token.strip("'\"()`")
        for server in servers.values():
            if token in server.keys:
                return server.name
    return None


def fmt(job_id, server, result, flag=False):
    c = result.counts
    line = (
        f"pg-log-scan: job={job_id} server={server} verdict={result.verdict}"
        f" signature={result.signature} panics={c['panics']} enlarge={c['enlarge']}"
        f" signal={c['signal']} reinit={c['reinit']} cancels={c['cancels']}"
        f" horizon_cancels={c['horizon_cancels']}"
    )
    return line + " flag=not-a-check-job" if flag else line


def job_result(results):
    if not results:
        return Result("no-service")
    verdicts = {r.verdict for r in results}
    verdict = "hit" if "hit" in verdicts else "missing" if "missing" in verdicts else "clean"
    signature = max((r.signature for r in results), key=SIGNATURE_RANK.__getitem__)
    counts = {k: sum(r.counts[k] for r in results) for k in COUNTS}
    return Result(verdict, signature, counts)


def job_lines(job_id, lines, check_job):
    """The output lines of one job log, and the job's verdict."""
    found, names_package, any_line = scan_job_log(lines)
    if not any_line:
        return [fmt(job_id, "job", missing())], "missing"
    out = [fmt(job_id, name, result) for name, result in found]
    job = job_result([result for _, result in found])
    flag = check_job and not (found and names_package)
    out.append(fmt(job_id, "job", job, flag))
    return out, job.verdict


def default_job_id(path):
    runs = re.findall(r"\d+", os.path.basename(path))
    return max(runs, key=len) if runs else "-"


# ---- the --ci reader ----


class StopRead(RuntimeError):
    """An error that stops the --ci reader; what it read so far stays on disk."""


class ServerFailure(StopRead):
    """A call GitHub kept answering with a server or network error."""


class GitHub:
    """`gh api` calls under the shared token's rule: never below RATE_FLOOR calls left."""

    def __init__(self):
        self._left = None
        self._since = 0

    def rate_check(self):
        while True:
            proc = self._run(["rate_limit", "--jq", ".resources.core"], subprocess.PIPE)
            core = json.loads(proc.stdout)
            remaining, reset = int(core["remaining"]), int(core["reset"])
            if remaining >= RATE_FLOOR:
                self._left, self._since = remaining, 0
                return
            wait = max(0.0, reset - time.time()) + 5
            note(
                f"rate limit remaining={remaining} is under {RATE_FLOOR}; sleeping {int(wait)} s"
                f" until its reset at {stamp_iso(datetime.datetime.fromtimestamp(reset, datetime.UTC))}"
            )
            time.sleep(wait)

    def _budget(self):
        if (
            self._left is None
            or self._since >= RATE_RECHECK_CALLS
            or self._left - self._since <= RATE_FLOOR
        ):
            self.rate_check()
        self._since += 1

    def _run(self, args, stdout, counted=False, missing_ok=False):
        failures = 0
        label = next(arg for arg in args if not arg.startswith("-"))
        while True:
            if counted:
                self._budget()
            if hasattr(stdout, "truncate"):
                stdout.seek(0)
                stdout.truncate()
            proc = subprocess.run(["gh", "api", *args], stdout=stdout, stderr=subprocess.PIPE)
            if proc.returncode == 0:
                return proc
            err = proc.stderr.decode("utf-8", "replace").strip()
            m = HTTP_STATUS.search(err)
            status = int(m.group(1)) if m else None
            if missing_ok and status in (404, 410):
                return None
            if status in (403, 429) and "rate limit" in err.lower():
                note(f"gh api {label}: {err.splitlines()[-1] if err else 'rate limited'}; waiting")
                time.sleep(60 if "secondary" in err.lower() else 5)
                if counted:
                    self.rate_check()
                continue
            if (status is None or status >= 500) and failures < len(RETRY_SLEEPS):
                note(f"gh api {label}: {err or 'failed'}; retrying in {RETRY_SLEEPS[failures]} s")
                time.sleep(RETRY_SLEEPS[failures])
                failures += 1
                continue
            if status is None or status >= 500:
                raise ServerFailure(f"gh api {label} failed {failures + 1} times: {err or 'exit ' + str(proc.returncode)}")
            raise StopRead(f"gh api {label} failed: {err or 'exit ' + str(proc.returncode)}")

    def json(self, path):
        proc = self._run([path], subprocess.PIPE, counted=True)
        try:
            return json.loads(proc.stdout)
        except ValueError as e:
            raise StopRead(f"gh api {path} answered with no JSON: {e}") from None

    def log(self, job_id, out):
        """Write job_id's log to the binary file out; False when GitHub gives no log."""
        path = f"repos/{REPO}/actions/jobs/{job_id}/logs"
        proc = self._run(["--allow-escape-sequences", path], out, counted=True, missing_ok=True)
        return proc is not None


def stamp_iso(t):
    return t.strftime("%Y-%m-%dT%H:%M:%SZ")


def stamp_file(t):
    return t.strftime("%Y%m%dT%H%M%SZ")


def parse_time(text):
    t = datetime.datetime.fromisoformat(text)
    if t.tzinfo is None:
        raise ValueError(f"{text} names no time zone")
    return t.astimezone(datetime.UTC)


def window_hours(start, end):
    hour = datetime.timedelta(hours=1)
    t = start
    while t < end:
        u = min(t + hour, end)
        yield t, u
        t = u


def hour_runs_from_answers(answers, label):
    """The runs of one hour's runs-list answers (one per page), sorted by creation; raises
    StopRead unless the listed ids equal the hour's total_count."""
    totals = {answer.get("total_count") for answer in answers}
    if len(totals) != 1:
        raise StopRead(f"{label}: the pages give different total_count values {sorted(map(str, totals))}")
    total = totals.pop()
    runs = {}
    for answer in answers:
        for run in answer.get("workflow_runs", []):
            runs[run["id"]] = {
                "id": run["id"],
                "event": run.get("event"),
                "created_at": run.get("created_at"),
                "run_attempt": run.get("run_attempt"),
                "status": run.get("status"),
                "conclusion": run.get("conclusion"),
                "head_sha": run.get("head_sha"),
            }
    if len(runs) != total:
        raise StopRead(f"{label}: listed {len(runs)} run ids, but its total_count is {total}")
    return sorted(runs.values(), key=lambda r: (r["created_at"] or "", r["id"]))


def read_runs_answer(path):
    with open(path, encoding="utf-8") as f:
        return hour_runs_from_answers([json.load(f)], path)


def jobs_from_answers(answers, label):
    """The jobs of one run's jobs-API answers (one per page, `filter=all`); raises StopRead
    unless the listed ids equal its total_count."""
    totals = {answer.get("total_count") for answer in answers}
    if len(totals) != 1:
        raise StopRead(f"{label}: the pages give different total_count values {sorted(map(str, totals))}")
    total = totals.pop()
    jobs = {}
    for answer in answers:
        for job in answer.get("jobs", []):
            jobs[job["id"]] = {
                "id": job["id"],
                "run_id": job.get("run_id"),
                "run_attempt": job.get("run_attempt"),
                "name": job.get("name"),
                "status": job.get("status"),
                "conclusion": job.get("conclusion"),
                "started_at": job.get("started_at"),
                "completed_at": job.get("completed_at"),
            }
    if len(jobs) != total:
        raise StopRead(f"{label}: listed {len(jobs)} job ids, but its total_count is {total}")
    return sorted(jobs.values(), key=lambda j: j["id"])


def read_jobs_answer(path):
    """The jobs of one jobs-API answer read from a file (one page, as `gh api` printed it)."""
    with open(path, encoding="utf-8") as f:
        return jobs_from_answers([json.load(f)], path)


def split_jobs(jobs, names, others):
    """The jobs whose name is a line of names; adds each other job's name to the Counter others."""
    named = []
    for job in jobs:
        if job["name"] in names:
            named.append(job)
        else:
            others[job["name"]] += 1
    return named


def other_name_lines(others):
    return [f"pg-log-scan: other-name jobs={n} name={name}" for name, n in sorted(others.items())]


class State:
    """The reader's directory. One reader holds it at a time: a second one waits for the lock."""

    def __init__(self, root):
        self.root = root
        for part in ("runs", "jobs", "verdicts", "logs", "tmp"):
            os.makedirs(os.path.join(root, part), exist_ok=True)
        self._lock = open(os.path.join(root, "lock"), "w")
        try:
            fcntl.flock(self._lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            note(f"another reader holds {root}; waiting for it to end")
            fcntl.flock(self._lock, fcntl.LOCK_EX)

    def path(self, *parts):
        return os.path.join(self.root, *parts)

    @staticmethod
    def load(path):
        try:
            with open(path, encoding="utf-8") as f:
                return f.read()
        except FileNotFoundError:
            return None

    @staticmethod
    def save(path, text):
        part = path + ".part"
        with open(part, "w", encoding="utf-8") as f:
            f.write(text)
        os.replace(part, path)


def paged(gh, path):
    """Every page of a list call, until a short page or the pages hold total_count items."""
    for size in PAGE_SIZES:
        answers, page, listed = [], 1, 0
        try:
            while True:
                answer = gh.json(f"{path}&per_page={size}&page={page}")
                answers.append(answer)
                items = len(answer.get("workflow_runs", answer.get("jobs", [])))
                listed += items
                if items < size or listed >= answer.get("total_count", 0):
                    return answers
                page += 1
        except ServerFailure as e:
            if size == PAGE_SIZES[-1]:
                raise
            note(f"{e}; listing {path} again in pages of {PAGE_SIZES[PAGE_SIZES.index(size) + 1]}")


def hour_runs(gh, state, event, start, end, now):
    path = state.path("runs", f"{event}-{stamp_file(start)}-{stamp_file(end)}.json")
    kept = state.load(path)
    if kept is not None:
        return json.loads(kept)
    created = f"{stamp_iso(start)}..{stamp_iso(end)}"
    answers = paged(gh, f"repos/{REPO}/actions/workflows/{WORKFLOW}/runs?event={event}&created={created}")
    runs = hour_runs_from_answers(answers, f"{event} runs created {created}")
    if end + SETTLED <= now:
        state.save(path, json.dumps(runs))
    return runs


def run_jobs(gh, state, run_id):
    path = state.path("jobs", f"{run_id}.json")
    kept = state.load(path)
    if kept is not None:
        return json.loads(kept)
    answers = paged(gh, f"repos/{REPO}/actions/runs/{run_id}/jobs?filter=all")
    jobs = jobs_from_answers(answers, f"run {run_id}'s jobs")
    if all(job["status"] == "completed" for job in jobs):
        state.save(path, json.dumps(jobs))
    return jobs


def job_verdict_lines(gh, state, job):
    job_id = job["id"]
    path = state.path("verdicts", f"{job_id}.txt")
    kept = state.load(path)
    if kept is not None:
        return kept.splitlines()
    if job["status"] != "completed":
        # No log yet: missing now, and read again by a later run of the reader.
        return [fmt(job_id, "job", missing())]
    tmp = state.path("tmp", f"{job_id}.log")
    with open(tmp, "wb") as out:
        given = gh.log(job_id, out)
    if not given:
        os.remove(tmp)
        lines = [fmt(job_id, "job", missing())]
    else:
        with open(tmp, encoding="utf-8", errors="replace") as f:
            lines, verdict = job_lines(job_id, f, check_job=True)
        if verdict == "hit":
            os.replace(tmp, state.path("logs", f"{job_id}.log"))
        else:
            os.remove(tmp)
    state.save(path, "\n".join(lines) + "\n")
    return lines


def run_ci(start, end, names, state_dir):
    gh = GitHub()
    state = State(state_dir)
    others = collections.Counter()
    totals = collections.Counter()
    seen_runs = set()
    jobs_total = 0
    for hour_start, hour_end in window_hours(start, end):
        gh.rate_check()
        now = datetime.datetime.now(datetime.UTC)
        for event in EVENTS:
            for run in hour_runs(gh, state, event, hour_start, hour_end, now):
                if run["id"] in seen_runs:
                    continue
                seen_runs.add(run["id"])
                jobs = run_jobs(gh, state, run["id"])
                jobs_total += len(jobs)
                for job in split_jobs(jobs, names, others):
                    print(
                        f"pg-log-scan: read job={job['id']} run={job['run_id']}"
                        f" attempt={job['run_attempt']} event={event}"
                        f" conclusion={job['conclusion']} name={job['name']}",
                        flush=True,
                    )
                    lines = job_verdict_lines(gh, state, job)
                    for line in lines:
                        print(line, flush=True)
                    last = lines[-1]
                    totals[re.search(r" verdict=(\S+)", last).group(1)] += 1
                    totals["read"] += 1
                    if last.endswith(" flag=not-a-check-job"):
                        totals["not-a-check-job"] += 1
    print(
        f"pg-log-scan: totals runs={len(seen_runs)} jobs={jobs_total} read={totals['read']}"
        f" hit={totals['hit']} missing={totals['missing']} clean={totals['clean']}"
        f" no-service={totals['no-service']} not-a-check-job={totals['not-a-check-job']}"
    )
    for line in other_name_lines(others):
        print(line)
    return 0


def read_names(path):
    with open(path, encoding="utf-8") as f:
        names = [line.rstrip("\r\n").strip() for line in f]
    return frozenset(name for name in names if name)


def main(argv=None):
    parser = argparse.ArgumentParser(
        prog="pg-log-scan.py",
        description=__doc__,
        formatter_class=argparse.RawDescriptionHelpFormatter,
    )
    form = parser.add_mutually_exclusive_group(required=True)
    form.add_argument("--job-log", metavar="FILE", help="one GitHub job log")
    form.add_argument("--server-log", metavar="FILE", help="one server's log (docker logs --details, or /work/pg.log)")
    form.add_argument("--ci", action="store_true", help="read ci.yaml's jobs from GitHub")
    parser.add_argument("--job-id", help="the job id the lines carry (default: from the file's base name)")
    parser.add_argument("--check-job", action="store_true", help="with --job-log: add the check-job test")
    parser.add_argument("--server-name", help="with --server-log: the server's name (default: server)")
    parser.add_argument("--start", help="with --ci: the window's start, RFC 3339")
    parser.add_argument("--end", help="with --ci: the window's end, RFC 3339")
    parser.add_argument("--names", metavar="FILE", help="with --ci: the job names to read, one per line (default: the seven)")
    parser.add_argument("--state-dir", metavar="DIR", help="with --ci: where the read keeps what it read")
    args = parser.parse_args(argv)

    if args.ci:
        if args.job_id is not None or args.server_name is not None or args.check_job:
            parser.error("--job-id, --server-name and --check-job are not --ci options"
                         " (the reader runs the check-job test on every job it reads)")
        if not (args.start and args.end and args.state_dir):
            parser.error("--ci needs --start, --end and --state-dir")
        try:
            start, end = parse_time(args.start), parse_time(args.end)
        except ValueError as e:
            parser.error(f"--start and --end take RFC 3339 times: {e}")
        if not start < end:
            parser.error("--start must be before --end")
        names = DEFAULT_NAMES
        if args.names is not None:
            try:
                names = read_names(args.names)
            except OSError as e:
                parser.error(f"--names {args.names}: {e.strerror or e}")
            if not names:
                parser.error(f"--names {args.names} holds no job name")
        try:
            return run_ci(start, end, frozenset(names), args.state_dir)
        except StopRead as e:
            note(f"stopped: {e}")
            return 1

    if args.start or args.end or args.names or args.state_dir:
        parser.error("--start, --end, --names and --state-dir are --ci options")
    path = args.job_log if args.job_log is not None else args.server_log
    job_id = args.job_id if args.job_id is not None else default_job_id(path)
    if args.server_log is not None and args.check_job:
        parser.error("--check-job is a --job-log option")
    if args.job_log is not None and args.server_name is not None:
        parser.error("--server-name is a --server-log option")
    server_name = args.server_name or "server"
    try:
        with open(path, encoding="utf-8", errors="replace") as f:
            if args.job_log is not None:
                lines, _ = job_lines(job_id, f, args.check_job)
            else:
                result = scan_server_log(f)
                lines = [fmt(job_id, server_name, result), fmt(job_id, "job", job_result([result]))]
    except OSError as e:
        if args.job_log is not None:
            lines = [fmt(job_id, "job", missing())]
        else:
            lines = [fmt(job_id, server_name, missing()), fmt(job_id, "job", missing())]
        print("\n".join(lines))
        note(f"{path}: {e.strerror or e}")
        return 2
    print("\n".join(lines))
    return 0


if __name__ == "__main__":
    sys.exit(main())
