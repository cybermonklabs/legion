"""Actions API reading, bounded request concurrency, and the on-disk answer cache."""
from __future__ import annotations

import argparse
import functools
import hashlib
import json
import os
import re
import subprocess
import sys
import threading
import time
from concurrent.futures import ThreadPoolExecutor
from dataclasses import dataclass, field
from datetime import datetime, timedelta, timezone
from pathlib import Path
from typing import Any, Callable

import yaml
from workflow_paths import YAML_LOADER, events
from step_limits_inventory import inventory_steps
from step_limits_yaml import _load_yaml_file, _workflow_files


# ---------------------------------------------------------------------------
# Subcommand: read, the Actions API reading
# ---------------------------------------------------------------------------

REPO_OWNER = "cybermonklabs"
REPO_NAME = "legion"
ACTIONS_API = f"repos/{REPO_OWNER}/{REPO_NAME}/actions"
MAX_CALLS = 4  # never more than 4 calls at once
LIST_SLICE_MAX = 1000  # a run list pages no further than 1,000 runs, and its total_count stops at 2,500
CALL_TIMEOUT = 300  # seconds a call may take before it counts as timed out
ATTEMPTS = 6  # tries of a call refused with a 5xx, a timeout or a dropped connection
RETRY_WAIT = 10  # seconds before the second try, doubled before each later one: 10, 20, 40, 80, 160
SECONDARY_WAIT = 60  # seconds to wait on a secondary rate limit that names no Retry-After
NODES_MAX = 100  # ids one nodes(ids:) query takes; a count query of 100 runs answered in 1.7 s
# A query GitHub does not answer within 10 s fails with a 502. A steps query took about 0.2 s a run and 0.06 s a
# check run (10 runs of one check run: 2.2 s; 25: 4.8 s; one run of 81 check runs and 697 steps: 4.8 s; two runs of
# 113: a 502 after 11 s), so a query of several runs or pages holds at most the sizes below. In a smoke read a query
# of 15 runs failed 5 times in 44, and a run read alone in one page of 59 to 100 check runs 25 times in 138 (each of
# 71 to 100); each such query is read again in halves (see Reading._steps_batch).
RUNS_PER_QUERY = 15  # runs, or further pages, in one query: about 3 s
CHECK_RUNS_PER_QUERY = 50  # check runs in one query of several runs: about 3 s; a run of more is read alone
PAGE_MIN = 25  # a run read alone whose query fails shrinks its checkRuns(first:) page by halves down to this
CHECK_RUN_TIERS = (1, 2, 4, 8, 16, 32, 64, 100)  # runs are batched with others of the same tier of count
HEADS_PER_QUERY = 50  # heads one tree query reads
BLOBS_PER_QUERY = 25  # blobs one query reads: a workflow file stays below 64,000 bytes, so an answer below 1.6 MB
GQL_RATE = "rateLimit { cost remaining resetAt limit }"
STEP_FIELDS = "number name status conclusion startedAt completedAt"
_LOCAL_WORKFLOW_RE = re.compile(r"^\./\.github/workflows/([^/@\s]+)$")
_SHA_RE = re.compile(r"^[0-9a-f]{40}$")
_TIMEOUT_TEXT_RE = re.compile(r"time ?out|timed out|something went wrong", re.I)


def _utc(text: str) -> datetime:
    """An RFC 3339 time that names its zone (2026-12-04T15:00:00Z) as a UTC datetime."""
    t = datetime.fromisoformat(text.strip().replace("Z", "+00:00"))
    if t.tzinfo is None:
        raise ValueError(f"{text} names no time zone")
    return t.astimezone(timezone.utc)


def _iso(t: datetime | float) -> str:
    if not isinstance(t, datetime):
        t = datetime.fromtimestamp(t, timezone.utc)
    return t.strftime("%Y-%m-%dT%H:%M:%SZ")


def _gql_cost(requests: int) -> int:
    """GitHub's points for a query that makes `requests` connection requests: requests / 100, at least 1."""
    return max(1, round(requests / 100))


def _said(body: bytes, err: str) -> str:
    text = body.decode(errors="replace").strip() or err
    return " ".join(text.split())[:200]


def _local_calls(doc: Any) -> list[str]:
    """The files under .github/workflows that a workflow's jobs call (`uses: ./.github/workflows/<file>`)."""
    jobs = doc.get("jobs") if isinstance(doc, dict) else None
    calls: list[str] = []
    if isinstance(jobs, dict):
        for job in jobs.values():
            if isinstance(job, dict):
                m = _LOCAL_WORKFLOW_RE.match(str(job.get("uses", "")).strip())
                if m and m.group(1) not in calls:
                    calls.append(m.group(1))
    return calls


def _calls_in_text(text: str | None) -> list[str] | None:
    """`_local_calls` of a workflow file's text; None when the text is no YAML mapping."""
    if text is None:
        return None
    try:
        doc = yaml.load(text, Loader=YAML_LOADER)
    except yaml.YAMLError:
        return None
    return _local_calls(doc) if isinstance(doc, dict) else None


def run_revision(run: dict[str, Any]) -> str | None:
    """The commit whose workflow files a run ran: the one sha every entry of its `referenced_workflows` in this
    repository names, else its head_sha; None where those entries name more than one. A pull_request run (and a
    pull_request_review one) runs the files of its merge commit, `refs/pull/<n>/merge`, not those at its head_sha:
    run 46801611985 of ci.yaml, head f96db88a3e, ran ci-job-*.yaml at 959b95fd7f. The entries name it where the run
    calls a reusable workflow; a run that calls none names nothing, and its head_sha is all the run object gives."""
    local = f"{REPO_OWNER}/{REPO_NAME}/"
    shas = {str(e.get("sha") or "") for e in run.get("referenced_workflows") or []
            if isinstance(e, dict) and str(e.get("path") or "").startswith(local)}
    if len(shas) > 1:
        return None
    return shas.pop() if shas else run.get("head_sha")


def _run_files(run: dict[str, Any]) -> str | None:
    """The commit whose files a run of a reading ran: the `revision` its listing kept (run_revision), else, in a
    reading kept before a run carried one, its head_sha. None for a run whose referenced workflows name two."""
    return run["revision"] if "revision" in run else run.get("head_sha")


class Unread(Exception):
    """A call left unanswered after its tries (transient), or refused with a 4xx that is no rate limit."""

    def __init__(self, reason: str, transient: bool) -> None:
        super().__init__(reason)
        self.transient = transient


class _Log:
    """One timestamped line at a time, flushed, so that a background run's log shows where it stands."""

    def __init__(self, stream: Any = None) -> None:
        self.lock = threading.Lock()
        self.stream = stream  # None: stdout; audit logs its read to stderr, beside its report

    def __call__(self, message: str) -> None:
        with self.lock:
            print(f"{_iso(time.time())} {message}", file=self.stream or sys.stdout, flush=True)


class ActionsReader:
    """`gh api` for `read`: never more than MAX_CALLS calls at once; each answer kept verbatim in the cache under
    the SHA-256 of its request and named in the journal; each budget kept at or above half of its limit."""

    def __init__(self, cache: Path, log: Callable[[str], None]) -> None:
        self.cache = cache
        (cache / "answers").mkdir(parents=True, exist_ok=True)
        self.journal = cache / "journal.jsonl"
        self.log = log
        self.sem = threading.Semaphore(MAX_CALLS)
        self.lock = threading.Lock()
        self.budget_locks = {"core": threading.Lock(), "graphql": threading.Lock()}
        self.budgets: dict[str, dict[str, Any]] = {
            kind: {"limit": None, "remaining": None, "reset": None} for kind in ("core", "graphql")
        }
        self.rest_calls = self.rest_cached = self.gql_calls = self.gql_cached = self.gql_points = 0
        self.index = self._load_index()

    # -- the cache ---------------------------------------------------------------------------------------------

    @staticmethod
    def answer_name(key: str) -> str:
        return f"answers/{hashlib.sha256(key.encode()).hexdigest()}.json"

    @staticmethod
    def graphql_key(query: str, variables: dict[str, Any]) -> str:
        return "graphql\n" + query + "\n" + json.dumps(variables, sort_keys=True)

    @staticmethod
    def log_name(job_id: int) -> str:
        """Where a job's log is kept: answers/<sha256 of "rest\\n<its path>">.log."""
        return ActionsReader.answer_name(f"rest\n{ACTIONS_API}/jobs/{job_id}/logs").removesuffix(".json") + ".log"

    def _load_index(self) -> dict[tuple[Any, ...], tuple[str, int]]:
        """From the journal: (count|steps, run id), (tree, head) and (blob, oid) -> (answer file, the member's place in
        its query), and (more, node id, cursor) -> (answer file, the page's alias number). What a query holds depends
        on what was read before it, so a later run finds these answers here, not by their request."""
        index: dict[tuple[Any, ...], tuple[str, int]] = {}
        if not self.journal.is_file():
            return index
        kept: dict[str, bool] = {}
        with self.journal.open(encoding="utf-8") as fh:
            for line in fh:
                try:
                    entry = json.loads(line)
                except ValueError:
                    continue  # a line a stopped run cut short
                name, kind = entry.get("answer"), entry.get("kind")
                if not isinstance(name, str):
                    continue
                if name not in kept:
                    kept[name] = (self.cache / name).is_file()
                if not kept[name]:
                    continue
                if kind == "steps-more":
                    variables = (entry.get("request") or {}).get("variables") or {}
                    for key, node in variables.items():
                        if key.startswith("n") and key[1:].isdigit():
                            index[("more", node, variables.get(f"a{key[1:]}"))] = (name, int(key[1:]))
                    continue
                subject = {"count": "runs", "steps": "runs", "tree": "heads", "blob": "blobs"}.get(kind)
                for pos, member in enumerate((entry.get(subject) if subject else None) or []):
                    index[(kind, member)] = (name, pos)
        return index

    def _load(self, name: str) -> Any:
        try:
            body = (self.cache / name).read_bytes()
        except FileNotFoundError:
            return None
        return json.loads(body) if body else None

    def cached(self, name: str) -> Any:
        """A GraphQL answer the journal names, from the cache; None when its file is gone."""
        answer = self._load(name)
        if answer is not None:
            with self.lock:
                self.gql_cached += 1
        return answer

    def _keep(self, name: str, body: bytes, entry: dict[str, Any]) -> None:
        path = self.cache / name
        tmp = path.with_name(f"{path.name}.tmp.{os.getpid()}.{threading.get_ident()}")
        tmp.write_bytes(body)
        os.replace(tmp, path)
        line = json.dumps({"answer": name, **entry}, sort_keys=True) + "\n"
        with self.lock, self.journal.open("a", encoding="utf-8") as fh:
            fh.write(line)

    # -- the budgets -------------------------------------------------------------------------------------------

    def status(self) -> str:
        with self.lock:
            rest, gql, cached, points = self.rest_calls, self.gql_calls, self.rest_cached + self.gql_cached, self.gql_points
            left = []
            for kind, label in (("core", "REST core"), ("graphql", "GraphQL")):
                b = self.budgets[kind]
                remaining = "?" if b["remaining"] is None else f"{max(0, b['remaining']):,}"
                limit = "?" if b["limit"] is None else f"{b['limit']:,}"
                left.append(f"{label} {remaining}/{limit}")
        return (f"calls made {rest + gql:,} (REST {rest:,}, GraphQL {gql:,}), answered from the cache {cached:,}, "
                f"GraphQL points spent {points:,}, budgets left: {', '.join(left)}")

    def _note_budget(self, kind: str, headers: dict[str, str], rate: dict[str, Any] | None = None) -> None:
        """The budget an answer reports: its X-RateLimit headers, else the query's rateLimit."""
        values: dict[str, Any] = {}
        if headers.get("x-ratelimit-resource", kind) == kind:
            try:
                values = {"limit": int(headers["x-ratelimit-limit"]), "remaining": int(headers["x-ratelimit-remaining"]),
                          "reset": float(headers["x-ratelimit-reset"])}
            except (KeyError, ValueError):
                values = {}
        if not values and rate and isinstance(rate.get("limit"), int) and isinstance(rate.get("remaining"), int):
            reset = _utc(rate["resetAt"]).timestamp() if isinstance(rate.get("resetAt"), str) else None
            values = {"limit": rate["limit"], "remaining": rate["remaining"], "reset": reset}
        if values:
            with self.lock:
                self.budgets[kind].update(values)

    def _before_call(self, kind: str, cost: int) -> None:
        """Wait, while the budget is below half of its limit, until it resets; then count the call against it.
        An unknown budget (none read yet, or reset since the last answer) lets the call go: its answer reads it."""
        with self.budget_locks[kind]:
            with self.lock:
                b = dict(self.budgets[kind])
            if b["limit"] and b["remaining"] is not None and b["remaining"] < b["limit"] / 2:
                wait = (b["reset"] or 0) - time.time()
                if wait > 0:
                    label = "REST core" if kind == "core" else "GraphQL"
                    self.log(f"waiting for the {label} budget: {max(0, b['remaining']):,} of {b['limit']:,} left, "
                             f"below half of it; it resets at {_iso(b['reset'])}")
                    time.sleep(wait + 2)
                with self.lock:
                    self.budgets[kind]["remaining"] = None
            with self.lock:
                if self.budgets[kind]["remaining"] is not None:
                    self.budgets[kind]["remaining"] -= cost

    def _rate_limited(self, status: int | None, headers: dict[str, str], body: bytes, what: str) -> bool:
        """True for a rate-limit refusal, after the wait it asks for: a spent budget waits in _before_call."""
        if status not in (403, 429):
            return False
        if headers.get("x-ratelimit-remaining") == "0":
            return True
        retry_after = headers.get("retry-after", "")
        if retry_after or "rate limit" in body[:4000].decode(errors="replace").lower():
            self._secondary_wait(retry_after, what)
            return True
        return False

    def _secondary_wait(self, retry_after: str, what: str) -> None:
        wait = int(retry_after) if retry_after.isdigit() else SECONDARY_WAIT
        self.log(f"secondary rate limit on {what}: waiting {wait} s, until {_iso(time.time() + wait)}")
        time.sleep(wait)

    # -- calls -------------------------------------------------------------------------------------------------

    def _gh(self, args: list[str], payload: bytes | None = None) -> tuple[int | None, dict[str, str], bytes, str]:
        """One `gh api -i` call: its HTTP status (None for a timeout or a dropped connection), its headers in lower
        case, its body, and gh's own message."""
        feed: dict[str, Any] = {"input": payload} if payload is not None else {"stdin": subprocess.DEVNULL}
        try:
            with self.sem:
                p = subprocess.run(args, capture_output=True, timeout=CALL_TIMEOUT, **feed)
        except subprocess.TimeoutExpired:
            return None, {}, b"", f"no answer within {CALL_TIMEOUT} s"
        err = p.stderr.decode(errors="replace").strip()
        m = re.match(rb"HTTP/[\d.]+ (\d{3})", p.stdout)
        if not m:
            return None, {}, b"", err or f"gh exited {p.returncode} with no answer"
        parts = re.split(rb"\r?\n\r?\n", p.stdout, maxsplit=1)
        headers = {}
        for line in parts[0].decode("latin-1").splitlines()[1:]:
            name, _, value = line.partition(":")
            headers[name.strip().lower()] = value.strip()
        return int(m.group(1)), headers, parts[1] if len(parts) > 1 else b"", err

    def rest(self, path: str, kind: str, subject: dict[str, Any]) -> Any:
        name = self.answer_name("rest\n" + path)
        answer = self._load(name)
        if answer is not None:
            with self.lock:
                self.rest_cached += 1
            return answer
        tries = 0
        while True:
            self._before_call("core", 1)
            status, headers, body, err = self._gh(["gh", "api", "-i", path])
            with self.lock:
                self.rest_calls += 1
            self._note_budget("core", headers)
            if status == 200:
                try:
                    answer = json.loads(body)
                except ValueError:
                    answer = None
                if answer is not None:
                    self._keep(name, body, {"kind": kind, "request": path, **subject})
                    return answer
                reason = "HTTP 200 and an answer that is no JSON"
            elif self._rate_limited(status, headers, body, path):
                continue
            elif status is not None and status < 500:
                raise Unread(f"HTTP {status} on {path}: {_said(body, err)}", transient=False)
            else:
                reason = f"HTTP {status}" if status else err
            tries += 1
            if tries >= ATTEMPTS:
                raise Unread(f"{reason} on {path}, {ATTEMPTS} tries", transient=True)
            self._retry_wait(tries, f"{reason} on {path}")

    def _retry_wait(self, tries: int, what: str) -> None:
        wait = RETRY_WAIT * 2 ** (tries - 1)
        self.log(f"{what}: trying again in {wait} s")
        time.sleep(wait)

    def graphql(self, query: str, variables: dict[str, Any], kind: str, subject: dict[str, Any], cost: int,
                attempts: int = ATTEMPTS) -> Any:
        """A GraphQL answer, from the cache or one call. `attempts` is 1 for a query of several members, which its
        caller reads again in halves when GitHub does not answer it in time."""
        name = self.answer_name(self.graphql_key(query, variables))
        answer = self._load(name)
        if answer is not None:
            with self.lock:
                self.gql_cached += 1
            return answer
        payload = json.dumps({"query": query, "variables": variables}).encode()
        tries = 0
        while True:
            self._before_call("graphql", cost)
            status, headers, body, err = self._gh(["gh", "api", "-i", "graphql", "--input", "-"], payload)
            with self.lock:
                self.gql_calls += 1
            try:
                answer = json.loads(body) if body else None
            except ValueError:
                answer = None
            data = answer.get("data") if isinstance(answer, dict) else None
            rate = data.get("rateLimit") if isinstance(data, dict) else None
            self._note_budget("graphql", headers, rate if isinstance(rate, dict) else None)
            if isinstance(rate, dict) and isinstance(rate.get("cost"), int):
                with self.lock:
                    self.gql_points += rate["cost"]
            errors = [e for e in (answer.get("errors") or []) if isinstance(e, dict)] if isinstance(answer, dict) else []
            types = {str(e.get("type") or "") for e in errors}
            said = ("; ".join(" ".join(str(e.get("message", "")).split())[:200] for e in errors[:3])
                    or (_said(body, err) if answer is not None else err or "an answer that is no JSON"))
            # NOT_FOUND names a node GitHub no longer holds (a deleted run): a final answer.
            if status == 200 and isinstance(data, dict) and types <= {"NOT_FOUND"}:
                self._keep(name, body, {"kind": kind, "request": {"query": query, "variables": variables}, **subject})
                return answer
            if "RATE_LIMITED" in types:
                if headers.get("x-ratelimit-remaining") != "0":
                    self._secondary_wait(headers.get("retry-after", ""), f"a {kind} query")
                continue
            if self._rate_limited(status, headers, body, f"a {kind} query"):
                continue
            timed_out = any(_TIMEOUT_TEXT_RE.search(str(e.get("message", ""))) for e in errors)
            if status is not None and status < 500 and answer is not None and not timed_out:
                raise Unread(f"HTTP {status} on a {kind} query: {said}", transient=False)
            tries += 1
            reason = f"HTTP {status}" if status else err
            if tries >= attempts:
                raise Unread(f"{reason} on a {kind} query, {tries} {'try' if tries == 1 else 'tries'}: {said}",
                             transient=True)
            self._retry_wait(tries, f"{reason} on a {kind} query ({said})")

    def job_log(self, job_id: int) -> tuple[str | None, str]:
        """A job's log, from the cache or one `gh api -i --allow-escape-sequences` call (a log holds the escapes of
        the tools it ran, which gh refuses without the flag), kept verbatim under log_name and named in the journal
        (kind log). None, with the reason, where GitHub gives none: a 404 or 410 once the log has expired, any other
        refusal, or no answer after ATTEMPTS tries. Nothing is kept for such a log."""
        path = f"{ACTIONS_API}/jobs/{job_id}/logs"
        name = self.log_name(job_id)
        try:
            body = (self.cache / name).read_bytes()
        except FileNotFoundError:
            pass
        else:
            with self.lock:
                self.rest_cached += 1
            return body.decode(errors="replace"), "from the cache"
        tries = 0
        while True:
            self._before_call("core", 1)
            status, headers, body, err = self._gh(["gh", "api", "-i", "--allow-escape-sequences", path])
            with self.lock:
                self.rest_calls += 1
            self._note_budget("core", headers)
            if status == 200:
                self._keep(name, body, {"kind": "log", "request": path, "job": job_id})
                return body.decode(errors="replace"), "read"
            if self._rate_limited(status, headers, body, path):
                continue
            if status is not None and status < 500:
                return None, f"HTTP {status} on {path}: {_said(body, err)}"
            tries += 1
            reason = f"HTTP {status}" if status else err
            if tries >= ATTEMPTS:
                return None, f"{reason} on {path}, {ATTEMPTS} tries"
            self._retry_wait(tries, f"{reason} on {path}")


def _check_runs_selection(first: int, after: str | None = None) -> str:
    after_arg = f", after: {after}" if after else ""
    return (f"checkRuns(first: {first}{after_arg}, filterBy: {{checkType: ALL}}) {{ totalCount "
            f"pageInfo {{ hasNextPage endCursor }} nodes {{ id name databaseId startedAt completedAt conclusion "
            f"steps(first: 100) {{ pageInfo {{ hasNextPage endCursor }} nodes {{ {STEP_FIELDS} }} }} }} }}")


COUNT_QUERY = ("query($ids: [ID!]!) { nodes(ids: $ids) { ... on WorkflowRun { databaseId checkSuite { "
               "checkRuns(first: 1, filterBy: {checkType: ALL}) { totalCount } } } } " + GQL_RATE + " }")


def _steps_query(first: int) -> str:
    return (f"query($ids: [ID!]!) {{ nodes(ids: $ids) {{ ... on WorkflowRun {{ databaseId checkSuite {{ "
            f"{_check_runs_selection(first)} }} }} }} {GQL_RATE} }}")


def _continuation_query(items: list[tuple[str, Any, Any, str, int]]) -> tuple[str, dict[str, Any], int]:
    """One query for further pages: a run's next check runs, or a check run's next steps, each under its alias."""
    decl, parts, variables, requests = [], [], {}, 0
    for i, (kind, state, check, after, first) in enumerate(items):
        decl.append(f"$n{i}: ID!, $a{i}: String!")
        variables[f"a{i}"] = after
        if kind == "checks":
            variables[f"n{i}"] = state.run["node_id"]
            parts.append(f"c{i}: node(id: $n{i}) {{ ... on WorkflowRun {{ databaseId checkSuite {{ "
                         f"{_check_runs_selection(first, f'$a{i}')} }} }} }}")
            requests += 1 + first
        else:
            variables[f"n{i}"] = check["id"]
            parts.append(f"c{i}: node(id: $n{i}) {{ ... on CheckRun {{ databaseId steps(first: 100, after: $a{i}) {{ "
                         f"pageInfo {{ hasNextPage endCursor }} nodes {{ {STEP_FIELDS} }} }} }} }}")
            requests += 1
    return f"query({', '.join(decl)}) {{ {' '.join(parts)} {GQL_RATE} }}", variables, _gql_cost(requests)


def _tree_query(heads: list[str]) -> str:
    parts = " ".join(
        f'h{h}: object(oid: "{h}") {{ ... on Commit {{ wf: file(path: ".github/workflows") {{ object {{ ... on Tree '
        f'{{ entries {{ name oid }} }} }} }} e2e: file(path: ".github/e2e-scripts.json") {{ oid }} }} }}' for h in heads)
    return f'query {{ repository(owner: "{REPO_OWNER}", name: "{REPO_NAME}") {{ {parts} }} {GQL_RATE} }}'


def _blobs_query(oids: list[str]) -> str:
    parts = " ".join(f'b{oid}: object(oid: "{oid}") {{ ... on Blob {{ text isTruncated }} }}' for oid in oids)
    return f'query {{ repository(owner: "{REPO_OWNER}", name: "{REPO_NAME}") {{ {parts} }} {GQL_RATE} }}'


@dataclass
class ReadFile:
    """One file of the reading: its place among the workflow calls of the working tree, and what was read of it."""
    name: str
    top_level: bool  # an event of its own besides workflow_call, so runs of its own
    calls: list[str]
    called_by: list[str]
    runs_through: list[str]  # the top-level files whose runs hold its jobs (itself among them when top-level)
    unread: list[str] = field(default_factory=list)
    listed: int = 0
    skipped: int = 0
    runs: list[int] = field(default_factory=list)
    read: int = 0
    gone: int = 0
    check_runs: int = 0
    steps: int = 0


def reading_files(root: Path, names: list[str] | None) -> dict[str, ReadFile]:
    """The files `read` reads: each named file (by default each file with an `in` step), and each workflow that
    calls one of them, through every level, with the files that call each."""
    docs: dict[str, dict[Any, Any]] = {}
    for p in _workflow_files(root):
        doc = _load_yaml_file(p)
        docs[p.name] = doc if isinstance(doc, dict) else {}
    calls = {name: _local_calls(doc) for name, doc in docs.items()}
    called_by = {name: sorted(c for c, called in calls.items() if name in called) for name in docs}
    if names:
        seeds = []
        for raw in names:
            name = Path(raw).name
            if name not in docs:
                raise ValueError(f"{raw} is no workflow file under .github/workflows")
            seeds.append(name)
    else:
        seeds = sorted({Path(r.workflow).name for r in inventory_steps(root) if r.disposition.startswith("in:")})

    def top_level(name: str) -> bool:
        return any(str(event) != "workflow_call" for event in events(docs.get(name) or {}))

    def closure(name: str) -> list[str]:
        seen, todo = set(), [name]
        while todo:
            n = todo.pop()
            if n not in seen:
                seen.add(n)
                todo.extend(called_by.get(n, []))
        return sorted(seen)

    chosen = sorted({n for seed in seeds for n in closure(seed)})
    return {n: ReadFile(n, top_level(n), calls[n], called_by[n], [c for c in closure(n) if top_level(c)])
            for n in chosen}


class _RunChecks:
    """One run's check runs and their steps, gathered over the pages of each connection."""

    def __init__(self, run: dict[str, Any]) -> None:
        self.run = run
        self.checks: dict[Any, dict[str, Any]] = {}
        self.total = 0
        self.page = 0  # the most check runs a page of this run held: the size of each further page
        self.next_checks: str | None = None
        self.failed: str | None = None

    def take_checks(self, conn: Any) -> None:
        conn = conn if isinstance(conn, dict) else {}
        self.total = max(self.total, conn.get("totalCount") or 0)
        self.page = max(self.page, len(conn.get("nodes") or []))
        for node in conn.get("nodes") or []:
            if not isinstance(node, dict) or node.get("databaseId") in self.checks:
                continue
            check = {k: node.get(k) for k in ("id", "name", "databaseId", "startedAt", "completedAt", "conclusion")}
            check.update(steps=[], next_steps=None)
            self.checks[node.get("databaseId")] = check
            self.take_steps(check, node.get("steps"))
        page = conn.get("pageInfo") or {}
        self.next_checks = page.get("endCursor") if page.get("hasNextPage") else None

    @staticmethod
    def take_steps(check: dict[str, Any], conn: Any) -> None:
        conn = conn if isinstance(conn, dict) else {}
        check["steps"].extend(s for s in conn.get("nodes") or [] if isinstance(s, dict))
        page = conn.get("pageInfo") or {}
        check["next_steps"] = page.get("endCursor") if page.get("hasNextPage") else None


class Reading:
    """One `read`: the runs of a window, their check runs and steps, and the workflow files at their heads."""

    def __init__(self, gh: ActionsReader, files: dict[str, ReadFile], start: datetime, end: datetime,
                 log: Callable[[str], None], only_runs: frozenset[int] | None = None) -> None:
        self.gh, self.files, self.start, self.end, self.log = gh, files, start, end, log
        # With `read --runs`, the runs of the listings kept are the ones that file names alone.
        self.only_runs = only_runs
        self.lock = threading.Lock()
        self.runs: dict[int, dict[str, Any]] = {}
        self.results: dict[int, dict[str, Any]] = {}
        self.heads: dict[str, dict[str, Any]] = {}
        self.blobs: dict[str, str] = {}
        self.finished = 0
        self.kept = 0

    def tops(self) -> list[ReadFile]:
        return [f for f in self.files.values() if f.top_level]

    @staticmethod
    def _pool(tasks: list[Callable[[], None]]) -> None:
        with ThreadPoolExecutor(MAX_CALLS) as ex:
            for future in [ex.submit(task) for task in tasks]:
                future.result()

    def _unread(self, f: ReadFile, reason: str) -> None:
        with self.lock:
            if reason not in f.unread:
                f.unread.append(reason)

    # -- runs --------------------------------------------------------------------------------------------------

    def list_runs(self) -> None:
        def one(f: ReadFile) -> None:
            self._list_file(f)
            self.log(f"listed {f.name}: {f.listed:,} runs in the window, {f.skipped:,} skipped, {len(f.runs):,} kept"
                     f"{', UNREAD' if f.unread else ''}: {self.gh.status()}")
        self._pool([functools.partial(one, f) for f in self.tops()])
        self.kept = len(self.runs)

    def _list_file(self, f: ReadFile) -> None:
        found: dict[int, dict[str, Any]] = {}

        def page(s: datetime, e: datetime, n: int) -> Any:
            path = f"{ACTIONS_API}/workflows/{f.name}/runs?created={_iso(s)}..{_iso(e)}&per_page=100&page={n}"
            return self.gh.rest(path, "runs", {"file": f.name, "created": [_iso(s), _iso(e)], "page": n})

        def walk(s: datetime, e: datetime) -> None:
            try:
                d = page(s, e, 1)
            except Unread as exc:
                self._unread(f, str(exc))
                return
            total = int(d.get("total_count") or 0)
            if total >= LIST_SLICE_MAX:
                if e - s >= timedelta(seconds=2):
                    mid = s + timedelta(seconds=int((e - s).total_seconds()) // 2)
                    walk(s, mid)
                    walk(mid, e)
                    return
                self._unread(f, f"{_iso(s)}..{_iso(e)} holds {total:,} runs, more than a list pages")
            n = 1
            while True:
                got = [r for r in d.get("workflow_runs") or [] if isinstance(r, dict)]
                for r in got:
                    found[r["id"]] = r
                if not got or n * 100 >= min(total, LIST_SLICE_MAX):
                    return
                n += 1
                try:
                    d = page(s, e, n)
                except Unread as exc:
                    self._unread(f, str(exc))
                    return

        walk(self.start, self.end)
        for run_id in sorted(found):
            r = found[run_id]
            if not self.start <= _utc(r["created_at"]) < self.end:
                continue
            f.listed += 1
            if r.get("conclusion") == "skipped":
                f.skipped += 1
                continue
            if self.only_runs is not None and run_id not in self.only_runs:
                continue
            f.runs.append(run_id)
            with self.lock:
                self.runs[run_id] = {
                    "id": run_id, "node_id": r.get("node_id"), "file": f.name, "path": r.get("path"),
                    "event": r.get("event"), "status": r.get("status"), "conclusion": r.get("conclusion"),
                    "created_at": r.get("created_at"), "run_attempt": r.get("run_attempt"),
                    "head_sha": r.get("head_sha"), "head_branch": r.get("head_branch"), "revision": run_revision(r),
                }

    # -- steps -------------------------------------------------------------------------------------------------

    def _finish(self, run: dict[str, Any], status: str, checks: int = 0, steps: int = 0,
                reason: str | None = None) -> None:
        f = self.files[run["file"]]
        with self.lock:
            result: dict[str, Any] = {"steps": status}
            if status == "read":
                result.update(check_runs=checks, step_count=steps)
                f.read += 1
                f.check_runs += checks
                f.steps += steps
            elif status == "gone":
                f.gone += 1
            if reason:
                result["reason"] = reason
                if reason not in f.unread:
                    f.unread.append(reason)
            self.results[run["id"]] = result
            self.finished += 1
            hundred = self.finished % 100 == 0
        if hundred:
            self.log(f"runs read {self.finished:,} of {self.kept:,}: {self.gh.status()}")

    def read_steps(self) -> None:
        """Each kept run's check runs and steps. The queries take runs of every file alike, so that a file of few
        runs costs no query of its own; a line per file follows once all are read."""
        from_cache: dict[str, dict[int, dict[str, Any]]] = {}
        fresh = []
        for f in self.tops():
            for run_id in f.runs:
                run = self.runs[run_id]
                hit = self.gh.index.get(("steps", run_id))
                if hit:
                    from_cache.setdefault(hit[0], {})[hit[1]] = run
                else:
                    fresh.append(run)
        counts = self._counts(fresh)
        tiers: dict[int, list[tuple[dict[str, Any], int]]] = {}
        for run in fresh:
            count = counts.get(run["id"])
            if count is None:
                continue  # gone, or left unread
            if count == 0:
                self._finish(run, "read")
                continue
            tier = next((t for t in CHECK_RUN_TIERS if count <= t), CHECK_RUN_TIERS[-1])
            tiers.setdefault(tier, []).append((run, count))
        tasks: list[Callable[[], None]] = [functools.partial(self._steps_cached, name, places)
                                           for name, places in from_cache.items()]
        for tier, members in sorted(tiers.items()):
            members.sort(key=lambda member: member[0]["id"])
            size = max(1, min(RUNS_PER_QUERY, CHECK_RUNS_PER_QUERY // tier))
            for i in range(0, len(members), size):
                chunk = members[i:i + size]
                first = min(CHECK_RUN_TIERS[-1], max(count for _, count in chunk))
                tasks.append(functools.partial(self._steps_batch, [run for run, _ in chunk], first))
        self._pool(tasks)
        for f in self.tops():
            left = len(f.runs) - f.read - f.gone
            self.log(f"read the steps of {f.name}: {f.read:,} of {len(f.runs):,} runs, {f.check_runs:,} check runs, "
                     f"{f.steps:,} steps" + (f", {f.gone:,} runs gone" if f.gone else "")
                     + (f", {left:,} runs UNREAD" if left else "") + f": {self.gh.status()}")

    def _counts(self, runs: list[dict[str, Any]]) -> dict[int, int]:
        """Each run's check-run count, through `checkRuns(first: 1) { totalCount }`, 100 runs a query."""
        counts: dict[int, int] = {}

        def take(run: dict[str, Any], node: Any) -> None:
            if not isinstance(node, dict):
                self._finish(run, "gone")
                return
            conn = (node.get("checkSuite") or {}).get("checkRuns") or {}
            with self.lock:
                counts[run["id"]] = int(conn.get("totalCount") or 0)

        need = []
        from_cache: dict[str, dict[int, dict[str, Any]]] = {}
        for run in runs:
            hit = self.gh.index.get(("count", run["id"]))
            if hit:
                from_cache.setdefault(hit[0], {})[hit[1]] = run
            else:
                need.append(run)
        for name, places in from_cache.items():
            answer = self.gh.cached(name)
            if answer is None:
                need.extend(places.values())
                continue
            nodes = (answer.get("data") or {}).get("nodes") or []
            for pos, run in places.items():
                take(run, nodes[pos] if pos < len(nodes) else None)

        def one(chunk: list[dict[str, Any]]) -> None:
            try:
                answer = self.gh.graphql(COUNT_QUERY, {"ids": [r["node_id"] for r in chunk]}, "count",
                                         {"runs": [r["id"] for r in chunk]}, _gql_cost(len(chunk)),
                                         attempts=ATTEMPTS if len(chunk) == 1 else 1)
            except Unread as exc:
                if exc.transient and len(chunk) > 1:
                    self.log(f"a count query of {len(chunk)} runs stayed unanswered ({exc}); reading it in two halves")
                    one(chunk[:len(chunk) // 2])
                    one(chunk[len(chunk) // 2:])
                    return
                for run in chunk:
                    self._finish(run, "unread", reason=f"check runs not counted: {exc}")
                return
            nodes = (answer.get("data") or {}).get("nodes") or []
            for pos, run in enumerate(chunk):
                take(run, nodes[pos] if pos < len(nodes) else None)

        need.sort(key=lambda r: r["id"])
        self._pool([functools.partial(one, need[i:i + NODES_MAX]) for i in range(0, len(need), NODES_MAX)])
        return counts

    def _steps_batch(self, runs: list[dict[str, Any]], first: int) -> None:
        """One steps query. GitHub answers a query that runs past 10 s with a 502, so a query of several runs that
        fails is read again as two halves at once, and a run read alone in pages halved down to PAGE_MIN; only a
        query of one run in pages of PAGE_MIN is tried ATTEMPTS times. A 502 reports no cost, and an answered page
        costs 1 point whether it holds 50 check runs or 100, so each run starts again at the largest page."""
        alone = len(runs) == 1
        try:
            answer = self.gh.graphql(_steps_query(first), {"ids": [r["node_id"] for r in runs]}, "steps",
                                     {"runs": [r["id"] for r in runs]}, _gql_cost(len(runs) * (1 + first)),
                                     attempts=ATTEMPTS if alone and first <= PAGE_MIN else 1)
        except Unread as exc:
            if exc.transient and not alone:
                self.log(f"a steps query of {len(runs)} runs stayed unanswered ({exc}); reading it in two halves")
                half = len(runs) // 2
                self._steps_batch(runs[:half], first)
                self._steps_batch(runs[half:], first)
                return
            if exc.transient and first > PAGE_MIN:
                smaller = max(PAGE_MIN, first // 2)
                self.log(f"the steps query of run {runs[0]['id']} in pages of {first} check runs stayed unanswered "
                         f"({exc}); reading it in pages of {smaller}")
                self._steps_batch(runs, smaller)
                return
            for run in runs:
                self._finish(run, "unread", reason=f"steps not read: {exc}")
            return
        self._take_steps(dict(enumerate(runs)), answer)

    def _steps_cached(self, name: str, places: dict[int, dict[str, Any]]) -> None:
        answer = self.gh.cached(name)
        if answer is None:
            self._steps_batch(sorted(places.values(), key=lambda r: r["id"]), CHECK_RUN_TIERS[-1])
            return
        self._take_steps(places, answer)

    def _take_steps(self, places: dict[int, dict[str, Any]], answer: Any) -> None:
        nodes = (answer.get("data") or {}).get("nodes") or []
        states = []
        for pos, run in sorted(places.items()):
            node = nodes[pos] if pos < len(nodes) else None
            if not isinstance(node, dict):
                self._finish(run, "gone")
                continue
            state = _RunChecks(run)
            state.take_checks((node.get("checkSuite") or {}).get("checkRuns"))
            states.append(state)
        self._follow(states)
        for state in states:
            if state.failed:
                self._finish(state.run, "unread", reason=state.failed)
            else:
                self._finish(state.run, "read", len(state.checks),
                             sum(len(check["steps"]) for check in state.checks.values()))

    def _follow(self, states: list[_RunChecks]) -> None:
        """Read every further page: a run's check runs past its first page, in pages of that page's size, and a
        check run's steps past 100. A page already read is found through the journal by its node and cursor."""
        while True:
            items: list[tuple[str, Any, Any, str, int]] = []
            for state in states:
                if state.failed:
                    continue
                if state.next_checks:
                    first = max(1, min(state.page, state.total - len(state.checks)))
                    items.append(("checks", state, None, state.next_checks, first))
                    state.next_checks = None
                for check in state.checks.values():
                    if check["next_steps"]:
                        items.append(("steps", state, check, check["next_steps"], 10))
                        check["next_steps"] = None
            if not items:
                return
            fresh = []
            from_cache: dict[str, list[tuple[int, tuple[str, Any, Any, str, int]]]] = {}
            for item in items:
                kind, state, check, after, _ = item
                hit = self.gh.index.get(("more", state.run["node_id"] if kind == "checks" else check["id"], after))
                if hit:
                    from_cache.setdefault(hit[0], []).append((hit[1], item))
                else:
                    fresh.append(item)
            for name, members in from_cache.items():
                answer = self.gh.cached(name)
                if answer is None:
                    fresh.extend(item for _, item in members)
                    continue
                data = answer.get("data") or {}
                for pos, item in members:
                    self._take_more(item, data.get(f"c{pos}"))
            chunk: list[tuple[str, Any, Any, str, int]] = []
            weight = 0
            for item in fresh:
                if chunk and (len(chunk) >= RUNS_PER_QUERY or weight + item[4] > CHECK_RUNS_PER_QUERY):
                    self._more_batch(chunk)
                    chunk, weight = [], 0
                chunk.append(item)
                weight += item[4]
            if chunk:
                self._more_batch(chunk)

    def _more_batch(self, chunk: list[tuple[str, Any, Any, str, int]]) -> None:
        """One query of further pages, each under its alias; one that fails is read again as two halves."""
        query, variables, cost = _continuation_query(chunk)
        try:
            answer = self.gh.graphql(query, variables, "steps-more", {"runs": sorted({item[1].run["id"] for item in chunk})},
                                     cost, attempts=ATTEMPTS if len(chunk) == 1 else 1)
        except Unread as exc:
            if exc.transient and len(chunk) > 1:
                self.log(f"a query of {len(chunk)} further pages stayed unanswered ({exc}); reading it in two halves")
                self._more_batch(chunk[:len(chunk) // 2])
                self._more_batch(chunk[len(chunk) // 2:])
                return
            for item in chunk:
                item[1].failed = f"further pages not read: {exc}"
            return
        data = answer.get("data") or {}
        for i, item in enumerate(chunk):
            self._take_more(item, data.get(f"c{i}"))

    @staticmethod
    def _take_more(item: tuple[str, Any, Any, str, int], node: Any) -> None:
        kind, state, check, _, _ = item
        if not isinstance(node, dict):
            state.failed = "a further page of its check runs answered nothing"
        elif kind == "checks":
            state.take_checks((node.get("checkSuite") or {}).get("checkRuns"))
        else:
            state.take_steps(check, node.get("steps"))

    # -- definitions -------------------------------------------------------------------------------------------

    def _objects(self, kind: str, subject: str, members: list[str], per_query: int,
                 make_query: Callable[[list[str]], str], alias: str) -> tuple[dict[str, Any], dict[str, str], dict[str, str]]:
        """Each member's object under its alias (<alias><member>) in a repository query of `per_query` members, found
        in the cache through the journal or read; with the answer file that holds each, and the reason for each
        member left unread."""
        nodes: dict[str, Any] = {}
        names: dict[str, str] = {}
        failed: dict[str, str] = {}
        need: list[str] = []
        from_cache: dict[str, list[str]] = {}
        for member in members:
            hit = self.gh.index.get((kind, member))
            if hit:
                from_cache.setdefault(hit[0], []).append(member)
            else:
                need.append(member)

        def take(name: str, answer: Any, chunk: list[str]) -> None:
            repo = (answer.get("data") or {}).get("repository") or {}
            with self.lock:
                for member in chunk:
                    nodes[member] = repo.get(f"{alias}{member}")
                    names[member] = name

        for name, chunk in from_cache.items():
            answer = self.gh.cached(name)
            if answer is None:
                need.extend(chunk)
            else:
                take(name, answer, chunk)

        def one(chunk: list[str]) -> None:
            query = make_query(chunk)
            try:
                answer = self.gh.graphql(query, {}, kind, {subject: chunk}, 1,
                                         attempts=ATTEMPTS if len(chunk) == 1 else 1)
            except Unread as exc:
                if exc.transient and len(chunk) > 1:
                    self.log(f"a {kind} query of {len(chunk)} stayed unanswered ({exc}); reading it in two halves")
                    one(chunk[:len(chunk) // 2])
                    one(chunk[len(chunk) // 2:])
                    return
                with self.lock:
                    failed.update((member, str(exc)) for member in chunk)
                return
            take(self.gh.answer_name(self.gh.graphql_key(query, {})), answer, chunk)

        need.sort()
        self._pool([functools.partial(one, need[i:i + per_query]) for i in range(0, len(need), per_query)])
        return nodes, names, failed

    def read_definitions(self) -> None:
        """The workflow files at each kept run's revision (_run_files: a pull_request run's merge commit, else its
        head): the run's file and each file it calls, through every level, and .github/e2e-scripts.json at each
        revision of an e2e.yaml run, each blob read once by its oid. A revision GitHub no longer serves is gone, and the
        runs of it stay unresolved, never read at another commit."""
        runs = [self.runs[i] for f in self.tops() for i in f.runs]
        heads = sorted({_run_files(r) for r in runs if _SHA_RE.match(_run_files(r) or "")})
        nodes, _, failed_heads = self._objects("tree", "heads", heads, HEADS_PER_QUERY, _tree_query, "h")
        trees: dict[str, dict[str, Any]] = {}
        for head in heads:
            node = nodes.get(head)
            self.heads[head] = {"workflows": {}, "missing": [], "gone": head not in failed_heads and not isinstance(node, dict)}
            if head in failed_heads:
                self.heads[head]["unread"] = failed_heads[head]
            elif isinstance(node, dict):
                entries = (((node.get("wf") or {}).get("object") or {}).get("entries")) or []
                trees[head] = {"workflows": {e["name"]: e["oid"] for e in entries if isinstance(e, dict)},
                               "e2e": (node.get("e2e") or {}).get("oid")}

        calls_of: dict[str, list[str] | None] = {}
        failed_blobs: dict[str, str] = {}

        def blobs(oids: set[str]) -> None:
            todo = sorted(oid for oid in oids if _SHA_RE.match(oid) and oid not in calls_of and oid not in failed_blobs)
            got, names, failed = self._objects("blob", "blobs", todo, BLOBS_PER_QUERY, _blobs_query, "b")
            failed_blobs.update(failed)
            for oid, node in got.items():
                calls_of[oid] = _calls_in_text((node or {}).get("text"))
                self.blobs[oid] = names[oid]

        level = {(_run_files(r), r["file"], r["file"]) for r in runs if _run_files(r) in trees}
        seen: set[tuple[str, str, str]] = set()
        while level:
            level -= seen
            seen |= level
            for head, _, name in level:
                oid = trees[head]["workflows"].get(name)
                if oid is None:
                    if name not in self.heads[head]["missing"]:
                        self.heads[head]["missing"].append(name)
                else:
                    self.heads[head]["workflows"][name] = oid
            blobs({self.heads[head]["workflows"][name] for head, _, name in level if name in self.heads[head]["workflows"]})
            after: set[tuple[str, str, str]] = set()
            for head, top, name in level:
                oid = self.heads[head]["workflows"].get(name)
                if oid in failed_blobs:
                    self._unread(self.files[top], f"{name} at {head}: {failed_blobs[oid]}")
                for called in calls_of.get(oid) or []:
                    after.add((head, top, called))
            level = after
        e2e_heads = sorted({_run_files(r) for r in runs if r["file"] == "e2e.yaml" and _run_files(r) in trees})
        for head in e2e_heads:
            self.heads[head]["e2e_scripts"] = trees[head]["e2e"]
        blobs({trees[head]["e2e"] for head in e2e_heads if trees[head]["e2e"]})
        for head in e2e_heads:
            oid = trees[head]["e2e"]
            if oid in failed_blobs:
                self._unread(self.files["e2e.yaml"], f".github/e2e-scripts.json at {head}: {failed_blobs[oid]}")
        for f in self.tops():
            lost = sorted({_run_files(self.runs[i]) for i in f.runs} & failed_heads.keys())
            if lost:
                self._unread(f, f"the workflow files at {len(lost):,} heads: {failed_heads[lost[0]]}")
        reached = sum(len(h["workflows"]) for h in self.heads.values())
        unread = f", {len(failed_heads):,} heads and {len(failed_blobs):,} blobs UNREAD" if failed_heads or failed_blobs else ""
        self.log(f"read the workflow files at {len(heads):,} heads: {reached:,} files reached, {len(self.blobs):,} "
                 f"distinct blobs{unread}: {self.gh.status()}")

    # -- the record --------------------------------------------------------------------------------------------

    def file_status(self, f: ReadFile) -> tuple[str, list[str]]:
        """read or unread, with the reasons; a called file is unread while a file whose runs hold it is."""
        reasons = list(f.unread)
        if not f.top_level:
            reasons += [f"its runs are those of {c}, which is unread" for c in f.runs_through if self.files[c].unread]
        return ("unread" if reasons else "read"), reasons

    def save(self, path: Path, key: str, days: float, names: list[str] | None) -> None:
        state: dict[str, Any] = {"readings": {}}
        if path.is_file():
            try:
                state = json.loads(path.read_text(encoding="utf-8"))
            except ValueError:
                pass
        files = {}
        for f in self.files.values():
            status, reasons = self.file_status(f)
            files[f.name] = {
                "role": "top-level" if f.top_level else "called", "calls": f.calls, "called_by": f.called_by,
                "runs_through": f.runs_through, "status": status, "unread": reasons, "listed": f.listed,
                "skipped": f.skipped, "kept": len(f.runs), "read": f.read, "gone": f.gone,
                "check_runs": f.check_runs, "steps": f.steps,
            }
        state.setdefault("readings", {})[key] = {
            "start": _iso(self.start), "end": _iso(self.end), "days": days, "files_arg": names,
            "status": "unread" if any(v["status"] == "unread" for v in files.values()) else "read",
            "read_at": _iso(time.time()), "files": files,
            "runs": {str(i): {**self.runs[i], **self.results.get(i, {"steps": "unread"})} for i in sorted(self.runs)},
            "heads": self.heads, "blobs": self.blobs,
        }
        tmp = path.with_name(f"{path.name}.tmp.{os.getpid()}")
        tmp.write_text(json.dumps(state, indent=1, sort_keys=True) + "\n", encoding="utf-8")
        os.replace(tmp, path)

    def summary(self, cache: Path) -> int:
        """Print the summary; 1 while any file is unread."""
        tops = self.tops()
        listed = sum(f.listed for f in tops)
        skipped = sum(f.skipped for f in tops)
        read = sum(f.read for f in tops)
        gone = sum(f.gone for f in tops)
        running = sum(1 for r in self.runs.values() if r.get("status") != "completed")
        print(f"== read [{_iso(self.start)}, {_iso(self.end)}), cache {cache}")
        print(self.gh.status())
        print(f"runs: {listed:,} listed in the window, {skipped:,} skipped, {self.kept:,} kept, {read:,} read, "
              f"{gone:,} gone, {self.kept - read - gone:,} unread; {running:,} of the kept had not completed when listed")
        print(f"check runs read {sum(f.check_runs for f in tops):,}, steps read {sum(f.steps for f in tops):,}")
        missing = sum(len(h["missing"]) for h in self.heads.values())
        print(f"definitions: {len(self.heads):,} heads ({sum(1 for h in self.heads.values() if h['gone']):,} gone), "
              f"{sum(len(h['workflows']) for h in self.heads.values()):,} workflow files reached ({missing:,} named "
              f"but not in their head's tree), {len(self.blobs):,} distinct blobs")
        print("file\trole\tlisted\tskipped\tkept\tread\tgone\tcheck_runs\tsteps\tstatus")
        bad = 0
        for f in self.files.values():
            status, reasons = self.file_status(f)
            bad += status == "unread"
            if f.top_level:
                print(f"{f.name}\ttop-level\t{f.listed}\t{f.skipped}\t{len(f.runs)}\t{f.read}\t{f.gone}\t"
                      f"{f.check_runs}\t{f.steps}\t{status}")
            else:
                print(f"{f.name}\tcalled\t-\t-\t-\t-\t-\t-\t-\t{status}, its runs are those of "
                      f"{', '.join(f.runs_through) or 'no file'}")
        for f in self.files.values():
            for reason in self.file_status(f)[1]:
                print(f"UNREAD {f.name}: {reason}")
        return 1 if bad else 0


def cmd_read(args: argparse.Namespace) -> int:
    root = Path(args.root).resolve()
    try:
        end = _utc(args.end)
    except ValueError as exc:
        print(f"read: --end {args.end}: {exc}", file=sys.stderr)
        return 2
    if not args.days > 0:
        print(f"read: --days {args.days} is not above 0", file=sys.stderr)
        return 2
    try:
        runs = read_run_ids(Path(args.runs)) if args.runs else None
        reading = run_reading(root, end, args.days, Path(args.cache), args.files, _Log(), runs)
    except ValueError as exc:
        print(f"read: {exc}", file=sys.stderr)
        return 2
    return reading.summary(Path(args.cache))


def read_run_ids(path: Path) -> frozenset[int]:
    """The run ids a `--runs` file names, one a line; ValueError for a line that is no run id, or for none."""
    ids = []
    for n, line in enumerate(path.read_text().splitlines(), 1):
        if line.strip():
            if not line.strip().isdigit():
                raise ValueError(f"{path}:{n}: {line.strip()!r} is no run id")
            ids.append(int(line))
    if not ids:
        raise ValueError(f"{path} names no run")
    return frozenset(ids)


def reading_key(end: datetime, days: float, names: list[str] | None, runs: frozenset[int] | None = None) -> str:
    """A reading's key in state.json: one reading per argument set, a `--runs` list by its count and the SHA-256 of
    its sorted ids."""
    chosen = sorted(Path(n).name for n in names) if names else None
    key = f"end={_iso(end)} days={days:g} files={','.join(chosen) if chosen else 'in-step'}"
    if runs is not None:
        digest = hashlib.sha256("\n".join(str(i) for i in sorted(runs)).encode()).hexdigest()[:16]
        key += f" runs={len(runs)}:{digest}"
    return key


def run_reading(root: Path, end: datetime, days: float, cache: Path, names: list[str] | None,
                log: Callable[[str], None], runs: frozenset[int] | None = None) -> Reading:
    """One `read` of [end - days, end) into `cache`, kept in its state.json under the reading's key, of the listed
    runs `runs` names alone where it is given. ValueError for a file name that is no workflow file."""
    files = reading_files(root, names)
    gh = ActionsReader(cache, log)
    reading = Reading(gh, files, end - timedelta(days=days), end, log, runs)
    key = reading_key(end, days, names, runs)
    names = sorted(Path(n).name for n in names) if names else None
    log(f"read {key}: {len(files)} files, {len(reading.tops())} with runs of their own; cache {cache}")
    reading.list_runs()
    reading.read_steps()
    reading.read_definitions()
    reading.save(cache / "state.json", key, days, names)
    return reading


