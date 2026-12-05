#!/usr/bin/env python3
"""The stand-in GitHub of `.github/scripts/ci-ok-merge-group.test.sh`, and the as-of transform it
serves captured job listings through.

    python3 .github/scripts/ci-ok-merge-group-stand-in.py as-of <jobs json> <iso-or-epoch>
    python3 .github/scripts/ci-ok-merge-group-stand-in.py serve <state dir> <port file>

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
through http_proxy, as gh-read.test.sh reaches gh-read-stand-in.py. It listens on a free local port,
writes that port to <port file>, and answers every request from the files a case writes to
<state dir>, read at each request.

The fake clock: <state dir>/clock holds one epoch with nine decimals (`1764751757.000000000`), the
time every request is answered as of. The test's stand-ins for `date`, `sleep` and `timeout` read
and move the same file; each writer moves it under an flock of <state dir>/clock.lock and replaces
it with a rename, so a reader never sees half a time and two writers never lose an update.

The data, by run id <id>, artifact id <a> and check-run id <c>:
  run-<id>.json        the run object `actions/runs/<id>` answers (its head_sha and check_suite_id
                       place its jobs' check runs on the commit routes).
  jobs-<id>.json       the run's whole listing, every job with its own times: the jobs route
                       answers it as of the clock (the as-of transform), `per_page` (default 30, at
                       most 100) jobs a page with GitHub's `Link` header, `{total_count, jobs}`.
  artifacts-<id>.json  a JSON array of the run's artifact objects: the artifacts route lists those
                       named by its `name` and created at or before the clock, `per_page` a page
                       (default 30), or `artifacts-page-size` a page where that file holds less,
                       with GitHub's `Link` header.
  zip-<a>.zip          the bytes `actions/artifacts/<a>/zip` answers (404 where it is absent).
  check-runs-extra.json  a JSON array of check-run objects the commit routes list beside those of
                       the runs' jobs, each listed while the clock is at or after its `listed_from`
                       and before its `listed_until` (epochs or ISO times, each optional; both are
                       taken off the object served).
  annotations-<c>.json the annotations of a check run (an empty array where it is absent).
`commits/<sha>/check-runs` lists the check run of each job of each run whose head_sha is <sha>, as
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
  rules.json   a JSON array of rules; a request takes the first rule whose `route`, a Python
               regular expression, matches `<METHOD> <path>?<query>` and whose `attempts`, where
               it names them, hold the number of requests that rule's route has matched in this
               generation, this one included (1 for the first). A rule's fields:
                 latency   fake seconds the request takes: the server moves the clock that far
                           before it answers (fractions allowed).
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
                                             held first for <latency>/15 real seconds, the scale of
                                             the test's stand-in timeout, so a timeout shorter
                                             than the latency cuts it: a request whose client
                                             goes away first is answered nothing and moves no
                                             clock;
                             redirect        a 301 to <location>.
A request whose rule names no answer gets the route's own answer after its latency.

The logs:
  log       one line a request as it arrives: `<clock>\t<METHOD>\t<path>?<query>\t<If-None-Match
            or ->`.
  answers   one line a request as it is answered: `<clock>\t<status or ->\t<METHOD>\t<path>?<query>
            \t<latency>`, `-` for a request answered nothing (closed, or held until its client
            went away).
  patches   `<clock>\t<check run id>\t<body>` for each PATCH.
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
import select
import socket
import socketserver
import sys
import threading
import time
import urllib.parse
import uuid
from typing import Any

API = "http://api.github.localhost"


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
    """The clock file every stand-in of the test reads and moves (the docstring above)."""

    def __init__(self, state: str) -> None:
        self.path = os.path.join(state, "clock")
        self.lock = self.path + ".lock"

    def read_ns(self) -> int:
        with open(self.path, encoding="utf-8") as handle:
            whole, _, fraction = handle.read().strip().partition(".")
        return int(whole) * 1_000_000_000 + int((fraction + "000000000")[:9])

    def read(self) -> float:
        return self.read_ns() / 1e9

    def advance(self, seconds: float) -> None:
        if seconds <= 0:
            return
        with open(self.lock, "a", encoding="utf-8") as lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            now = self.read_ns() + round(seconds * 1e9)
            temporary = f"{self.path}.{os.getpid()}.{threading.get_ident()}"
            with open(temporary, "w", encoding="utf-8") as handle:
                handle.write(f"{now // 1_000_000_000}.{now % 1_000_000_000:09d}\n")
            os.replace(temporary, self.path)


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

    def rule(self, request: str) -> dict[str, Any]:
        """The first rule that holds for this request, counted in this generation."""
        generation = self.text("generation")
        chosen: dict[str, Any] = {}
        with self.lock:
            for index, rule in enumerate(self.json("rules.json", [])):
                if not re.search(rule["route"], request):
                    continue
                key = (generation, index)
                self.counts[key] = self.counts.get(key, 0) + 1
                if not chosen and ("attempts" not in rule or self.counts[key] in rule["attempts"]):
                    chosen = rule
        return chosen

    def check_runs(self, sha: str, now: float) -> list[dict[str, Any]]:
        runs = []
        for name in sorted(glob.glob(self.file("run-*.json"))):
            with open(name, encoding="utf-8") as handle:
                run = json.load(handle)
            if run.get("head_sha") != sha:
                continue
            listing = self.json(f"jobs-{run['id']}.json", [])
            for job in listing_as_of(listing, now):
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
        for extra in self.json("check-runs-extra.json", []):
            if "listed_from" in extra and parse_time(extra["listed_from"]) > now:
                continue
            if "listed_until" in extra and parse_time(extra["listed_until"]) <= now:
                continue
            runs.append({k: v for k, v in extra.items() if k not in ("listed_from", "listed_until")})
        return runs


STAND: Stand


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
        length = int(self.headers.get("Content-Length") or 0)
        data = self.rfile.read(length) if length else b""
        target = urllib.parse.urlsplit(self.path)
        path_q = target.path + (f"?{target.query}" if target.query else "")
        request = f"{self.command} {path_q}"
        if_none_match = self.headers.get("If-None-Match")
        arrival = STAND.clock.read()
        STAND.append("log", f"{arrival:.3f}\t{self.command}\t{path_q}\t{if_none_match or '-'}")
        rule = STAND.rule(request)
        latency = float(rule.get("latency", 0))
        answer = str(rule.get("answer", ""))
        if answer == "slow":
            held_until = time.monotonic() + latency / 15
            while not self.client_gone():
                if time.monotonic() >= held_until:
                    break
            else:
                STAND.append("answers", f"{STAND.clock.read():.3f}\t-\t{self.command}\t{path_q}\t0")
                self.close_connection = True
                return
            answer = ""
        STAND.clock.advance(latency)
        status: int | str = "-"
        if answer == "hold":
            until = rule.get("until")
            while not self.client_gone():
                if until is not None and STAND.clock.read() >= parse_time(until):
                    break
            else:
                STAND.append("answers", f"{STAND.clock.read():.3f}\t-\t{self.command}\t{path_q}\t{latency}")
                self.close_connection = True
                return
            answer = ""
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
            status = self.route(target.path, dict(urllib.parse.parse_qsl(target.query)), if_none_match, data, now)
        STAND.append("answers", f"{STAND.clock.read():.3f}\t{status}\t{self.command}\t{path_q}\t{latency}")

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
        if m := re.fullmatch(r"actions/runs/(\d+)", rest):
            run = STAND.json(f"run-{m.group(1)}.json")
            return self.json_answer(200, run) if run is not None else self.json_answer(404, {"message": "Not Found"})
        if m := re.fullmatch(r"actions/runs/(\d+)/jobs", rest):
            listing = STAND.json(f"jobs-{m.group(1)}.json")
            if listing is None:
                return self.json_answer(404, {"message": "Not Found"})
            jobs = listing_as_of(listing, now)
            page, number, last = paged(jobs, params, 30, 100)
            kept = {k: v for k, v in params.items() if k != "page"}
            link = link_header(path, kept, number, last)
            return self.json_answer(200, {"total_count": len(jobs), "jobs": page}, [("Link", link)] if link else [])
        if m := re.fullmatch(r"actions/runs/(\d+)/artifacts", rest):
            listed = [a for a in STAND.json(f"artifacts-{m.group(1)}.json", [])
                      if ("name" not in params or a.get("name") == params["name"]) and parse_time(a["created_at"]) <= now]
            page, number, last = paged(listed, params, 30, int(STAND.text("artifacts-page-size", "100")))
            kept = {k: v for k, v in params.items() if k != "page"}
            link = link_header(path, kept, number, last)
            return self.json_answer(200, {"total_count": len(listed), "artifacts": page}, [("Link", link)] if link else [])
        if m := re.fullmatch(r"actions/artifacts/(\d+)/zip", rest):
            name = STAND.file(f"zip-{m.group(1)}.zip")
            if not os.path.exists(name):
                return self.json_answer(404, {"message": "Not Found"})
            with open(name, "rb") as handle:
                self.send(200, handle.read(), "application/zip", [])
            return 200
        if m := re.fullmatch(r"check-runs/(\d+)/annotations", rest):
            return self.json_answer(200, STAND.json(f"annotations-{m.group(1)}.json", []))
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
            link = link_header(path, {k: v for k, v in params.items() if k != "page"}, number, last)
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

    # A client the test's timeout cut goes away mid-answer; the write into its closed socket is no
    # fault. Any other error is the stand-in's own: its traceback goes to stderr, the test's log.
    def handle_error(self, request: Any, client_address: Any) -> None:
        if not isinstance(sys.exc_info()[1], ConnectionError):
            super().handle_error(request, client_address)


def serve(state: str, portfile: str) -> int:
    global STAND
    STAND = Stand(state)
    with Server(("127.0.0.1", 0), Handler) as httpd:
        with open(portfile, "w", encoding="utf-8") as handle:
            handle.write(str(httpd.server_address[1]))
        httpd.serve_forever()
    return 0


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
    sys.stderr.write(
        "usage: ci-ok-merge-group-stand-in.py as-of <jobs json> <iso-or-epoch>\n"
        "       ci-ok-merge-group-stand-in.py serve <state dir> <port file>\n"
    )
    return 2


if __name__ == "__main__":
    raise SystemExit(main(sys.argv))
