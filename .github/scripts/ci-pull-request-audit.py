#!/usr/bin/env python3
"""The read-only audit of a window of pull_request runs of ci.yaml: the cancel of a pull request's
older heads and the same-head skip, judged by the pair, attempt and head-history rules of
INFRA-7843's check c-7844-production (plan task dispatch://INFRA-7843/artifact/plan-md#b-same-head;
.github/ci-notes/ci.md#the-cancel-of-a-pull-requests-older-heads and
.github/ci-notes/ci.md#the-same-head-read-and-the-skip-run say what the two steps do).

Modes, one a run:
  --repo OWNER/REPO --start TIME --end TIME --out DIR
      reads GitHub through `gh api`, GET alone; counts each filtered run window before listing
      every page, subdividing windows with 1,000 or more runs; keeps the answers and population
      inventory under DIR/raw, including refused routes in refused.json; then recounts DIR/raw.
  --recount RAW --out DIR
      judges the answers kept under RAW and writes DIR/report.json and DIR/report.md. No API call.
  --self-test
      judges the built-in cases (CASES below), one or more for each production negative that plan
      task lists, each against its expected outcome. No API call.
Exit status: 0 when acquisition is complete and every comparison passed; 1 when a comparison or
acquisition is failed or unresolved (or, for --self-test, a case missed its expected outcome);
2 on a usage error.

The raw layout (testdata/ci-pull-request-audit/README.md holds the capture commands):
  meta.json                {repo, start, end}: the window, RFC 3339 UTC
  population.json          {v: 1, captured_until, runs, pulls_by_run, windows}: unique initial
                           runs, run-ID keys mapped to PR-number lists (null when resolution was
                           refused), and the acquisition windows described below
  pulls/<n>.json           the pull request: number, state, created_at, closed_at, merged_at, head
                           (ref, sha, repo.full_name); head.sha is its head when it merged or
                           closed, or its current head when it is open
  runs/<n>.json            every pull_request run of ci.yaml of its head branch, from the PR's
                           created_at to population.json's captured_until: id, event, head_sha,
                           head_branch, head_repository.full_name, run_attempt, status, conclusion,
                           created_at, run_started_at, updated_at, pull_requests
  attempts/<run>-<k>.json  GET .../actions/runs/<run>/attempts/<k>
  jobs/<run>-<k>.json      every page of .../attempts/<k>/jobs, as one list, each job's steps
                           kept where the job is changes or changelog-fragments
  job-logs/<job>.txt       .../actions/jobs/<job>/logs: each changelog-fragments job whose cancel
                           step ran, and each changes job of a later run at one head (not `logs/`,
                           which the repository's .gitignore holds)
  activity/<n>.json        every page of the head repository's .../activity?ref=refs/heads/<branch>:
                           id, ref, before, after, timestamp, activity_type
A file that is not there is a read not made or refused: what needs it is unresolved, never passed.
Each inventory window records start and end (half-open UTC bounds), parent (the split parent's
zero-based windows index, or null), total_count, listed_count (distinct IDs), run_ids and complete.
Branch windows also record branch and pull. The API's inclusive upper bound is end minus one
second. Split parents are not complete leaves. Recount checks contiguous root and child coverage,
every leaf's distinct IDs against its total_count below 1,000, and the saved runs against those IDs.
The inventory is saved before PR reads, including known runs and incomplete windows, and updated
after PR resolution and branch acquisition. Each known initial run must belong to its mapped PR
by the same event, repository, branch and lifetime rule used to select runs for judging.
Missing PRs, run files, required reads, ownership and refused routes remain unresolved.
Legacy captures without source-supplied population.json still yield partial findings, but cannot
claim completeness or pass; recount never invents their inventory.

What it judges, each comparison on its own, so no later success or cancel erases a failure:
  - each cancel step S (run, attempt, job, step number) of a run created in the window: success,
    or cancelled or skipped while its own job and attempt both ended cancelled (exempt from the
    comparisons below); and, where it ran on a pull request of the repository's own branch, the
    runner's GITHUB_TOKEN Permissions block of its job's Set up job lists `Actions: write`;
  - each pair (S, A), A an attempt of another head's run of the same pull request, created before
    S's run, begun by S's start (created_at for attempt 1, run_started_at for later ones), whose
    jobs E did not all end before S began: it passes when S's log asked GitHub to cancel A's run and
    GitHub accepted, and A's own attempt ended cancelled; when E, the latest completed_at of A's
    jobs that did not end skipped (a job cancelled while queued for a runner among them), is no
    later than S's completed_at; or when S's log spares A's run for a permitted reason. A same-second
    begin or creation that changes the answer is unresolved;
  - each accepted cancel request of S's log: the run it names is not at the pull request's head at
    the request's time, the head read from the activity records backwards from the final head. A
    head change in the request's second that changes the answer, or a history that does not reach
    the request, is unresolved;
  - each later run Y at a head whose earlier run X of the same pull request started a work job: an
    attempt of Y that started one passes only when X's latest attempt begun at Y's changes read (its
    same-head step's start) ended cancelled, or Y's changes log holds the warning of a refused
    same-head read. A re-run of X begun later does not count;
and it lists each cancelled pull_request attempt no recorded request names (unattributed), and
counts the spared reasons, the pairs by how they passed, the opportunities (eligible pairs whose A
outlived its S or whose E is unknown) and the same-head events.

Run from anywhere: .github/scripts/ci-pull-request-audit.py --self-test
Its harness, ci-pull-request-audit.test.sh, runs the self-test, the recount of the captures, and
broken copies of this file the self-test must fail.
"""

import argparse
import json
import re
import subprocess
import sys
from datetime import datetime, timedelta, timezone
from pathlib import Path
from urllib.parse import quote

CANCEL_STEP = "Cancel the runs of this pull request's older heads"
SAME_HEAD_STEP = "Read whether another run at this head does or did its work"
# The jobs a skip run still starts; every other job of ci.yaml is a work job (INFRA-7843's check
# c-same-head).
SKIP_RUN_JOBS = {"changes", "ci-ok", "pr-title", "changelog-fragments"}
REFUSED_WARNING = "::warning title=same-head read refused::"
ZERO = "0" * 40
# The spared reasons of ci-pull-request-runs.sh that c-7844-production permits: a fork, head reads
# that did not all name S's head (a late event or a stale read among them), and a later-created run.
PERMITTED = (
    "this run's own read was refused",
    "a head read was refused",
    "the head reads disagree",
    "the head reads give ",
    "created after this run",
)
FORK_ANSWER = "refused, a fork's read-only token"


def parse_time(text):
    if not text:
        return None
    return datetime.fromisoformat(text.replace("Z", "+00:00")).astimezone(timezone.utc)


def second(moment):
    return int(moment.timestamp()) if moment else None


def utc(moment):
    return moment.strftime("%Y-%m-%dT%H:%M:%SZ")


def top(name):
    return re.sub(r" \(.*\)$", "", (name or "").split(" / ")[0])


def started_work(jobs):
    return any(top(job.get("name")) not in SKIP_RUN_JOBS and job.get("conclusion") != "skipped" for job in jobs)


# ---------------------------------------------------------------------------------------------------
# The answers, from a directory or from a dictionary of the same layout (the self-test's).


class Raw:
    def __init__(self, files):
        self.files = files

    @classmethod
    def directory(cls, root):
        root = Path(root)
        files = {}
        for path in root.rglob("*"):
            if path.is_file():
                key = str(path.relative_to(root))
                text = path.read_text(encoding="utf-8-sig")
                files[key] = json.loads(text) if path.suffix == ".json" else text
        return cls(files)

    def get(self, key):
        return self.files.get(key)

    def pulls(self):
        return sorted(
            (value for key, value in self.files.items() if key.startswith("pulls/")), key=lambda pull: pull["number"]
        )

    def coverage(self, start, end, runs, branch=None, pull=None):
        """Verify the recorded query tree against its saved rows, not just its complete flags."""
        windows = self.get("population.json")["windows"]
        selected = {i: window for i, window in enumerate(windows)
                    if window.get("branch") == branch and window.get("pull") == pull}
        label = f"branch {branch!r} of pull request {pull}" if branch is not None else "initial population"
        errors, bounds, children = [], {}, {}
        if start is None or end is None or start >= end:
            return [f"{label}: the required acquisition bounds are absent or empty"]
        for i, window in selected.items():
            try:
                lower, upper = parse_time(window.get("start")), parse_time(window.get("end"))
                if lower is None or upper is None or lower >= upper or lower.microsecond or upper.microsecond:
                    raise ValueError("bounds must be nonempty whole-second UTC intervals")
                bounds[i] = lower, upper
            except (TypeError, ValueError) as error:
                errors.append(f"{label}, window {i}: invalid bounds: {error}")
            parent = window.get("parent")
            if parent is not None and (type(parent) is not int or parent not in selected or parent >= i):
                errors.append(f"{label}, window {i}: its split parent is missing or not earlier in the inventory")
                continue
            children.setdefault(parent, []).append(i)

        def contiguous(indices, lower, upper):
            cursor = lower
            for i in sorted(indices, key=lambda index: bounds[index]):
                left, right = bounds[i]
                if left != cursor or right > upper:
                    return False
                cursor = right
            return cursor == upper

        if len(bounds) != len(selected):
            return errors
        if not contiguous(children.get(None, []), start, end):
            errors.append(f"{label}: root windows do not cover the required bounds contiguously")
        for i, window in selected.items():
            lower, upper = bounds[i]
            total, listed = window.get("total_count"), window.get("listed_count")
            ids = window.get("run_ids")
            if children.get(i):
                if (type(total) is not int or total < 1000 or window.get("complete") is not False
                        or not contiguous(children[i], lower, upper)):
                    errors.append(f"{label}, window {i}: a split parent lacks its capped count, is marked complete, or has a gap or overlap")
                continue
            expected = {run["id"] for run in runs
                        if run.get("event") == "pull_request" and lower <= parse_time(run["created_at"]) < upper
                        and (branch is None or run.get("head_branch") == branch)}
            if (window.get("complete") is not True or type(total) is not int or not 0 <= total < 1000
                    or type(listed) is not int or not isinstance(ids, list)
                    or listed != total or len(ids) != len(set(ids)) or set(ids) != expected or len(expected) != total):
                errors.append(f"{label}, window {i}: its leaf is incomplete, capped, or disagrees with the distinct saved run count")
        return errors


# ---------------------------------------------------------------------------------------------------
# Logs.

LOG_LINE = re.compile(r"^(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?Z) ?(.*)$")


def log_bodies(text):
    for line in (text or "").lstrip("\ufeff").splitlines():
        match = LOG_LINE.match(line)
        yield match[2] if match else line


def permissions(text):
    """The scopes of the GITHUB_TOKEN Permissions block of a job's Set up job, or None."""
    scopes, inside = None, False
    for body in log_bodies(text):
        if body == "##[group]GITHUB_TOKEN Permissions":
            scopes, inside = [], True
        elif inside and body == "##[endgroup]":
            return scopes
        elif inside:
            scopes.append(body.strip())
    return scopes


def cancel_log(text):
    """What the cancel step logged: its decision for each run, its requests and their answers."""
    section, inside = [], False
    for body in log_bodies(text):
        if re.match(r"^##\[group\]Run .*ci-pull-request-runs\.sh cancel$", body):
            inside = True
        elif inside and body.startswith("##[group]Run "):
            break
        elif inside:
            section.append(body)
    if not inside:
        return None
    decided, requests, answers = {}, [], {}
    for body in section:
        if match := re.match(r"^run (\d+) attempt (\d+) head ([0-9a-f]{40}) created (\S+): (.*)$", body):
            decided[int(match[1])] = match[5]
        elif match := re.match(r"^cancel request: run (\d+) attempt (\d+) at (\S+)$", body):
            requests.append({"run": int(match[1]), "attempt": int(match[2]), "at": match[3]})
        elif match := re.match(r"^cancel answer: run (\d+): (\S+) (.*)$", body):
            answers.setdefault(int(match[1]), []).append({"code": match[2], "outcome": match[3]})
    for request in requests:
        queue = answers.get(request["run"]) or []
        answer = queue.pop(0) if queue else {}
        request["code"], request["outcome"] = answer.get("code"), answer.get("outcome", "")
        request["accepted"] = bool(request["code"]) and request["code"].startswith("2") and "cancelled" in request["outcome"]
    return {"decided": decided, "requests": requests}


def refused_warning(text):
    return any(body.startswith(REFUSED_WARNING) for body in log_bodies(text))


# ---------------------------------------------------------------------------------------------------
# The head of a pull request's branch over time, from its activity records.


def head_intervals(final, records):
    """(intervals, complete): each interval (start, end, sha), start inclusive and end exclusive,
    read backwards from the final head; complete when the walk reached the branch's creation."""
    intervals, current, end = [], final, None
    for record in sorted(records, key=lambda r: (r["timestamp"], r.get("id", 0)), reverse=True):
        start = parse_time(record["timestamp"])
        if record["after"] == ZERO and record["before"] == current:
            intervals.append((start, end, None))
            end = start
            continue
        if record["after"] != current:
            return intervals, False
        intervals.append((start, end, current))
        end, current = start, record["before"]
        if current == ZERO:
            return intervals, True
    return intervals, False


def head_at(intervals, complete, moment):
    for start, end, sha in intervals:
        if start <= moment and (end is None or moment < end):
            return sha, None
    if not complete:
        return None, "the branch's activity records do not reach it"
    return None, "it precedes the branch's creation"


# ---------------------------------------------------------------------------------------------------
# The judgement.


class Audit:
    def __init__(self, raw):
        self.raw = raw
        meta = raw.get("meta.json") or {}
        self.repo = meta.get("repo", "")
        self.start, self.end = parse_time(meta.get("start")), parse_time(meta.get("end"))
        self.failures, self.unresolved = [], []
        self.cancel_steps, self.pairs, self.requests, self.duplicates, self.unattributed = [], [], [], [], []
        self.spared, self.events = {}, []

    def in_window(self, moment):
        return (self.start is None or moment >= self.start) and (self.end is None or moment < self.end)

    def finding(self, kind, verdict, **fields):
        entry = {"check": kind, "verdict": verdict, **fields}
        if verdict == "fail":
            self.failures.append(entry)
        elif verdict == "unresolved":
            self.unresolved.append(entry)
        return entry

    def attempts(self, run):
        found = []
        for k in range(1, int(run.get("run_attempt") or 1) + 1):
            found.append((k, self.raw.get(f"attempts/{run['id']}-{k}.json"), self.raw.get(f"jobs/{run['id']}-{k}.json")))
        return found

    @staticmethod
    def begun(run, k, attempt):
        if k == 1:
            return parse_time(run["created_at"])
        return parse_time((attempt or {}).get("run_started_at"))

    @staticmethod
    def jobs_end(jobs):
        """E: the latest completed_at of the jobs that did not end skipped, every one terminal, or
        None where a job is not terminal or lacks its completed_at."""
        if jobs is None or any(job.get("status") != "completed" for job in jobs):
            return None
        times = [parse_time(job.get("completed_at")) for job in jobs if job.get("conclusion") != "skipped"]
        if any(moment is None for moment in times):
            return None
        return max(times) if times else None

    def run(self):
        self.judge_population()
        for pull in self.raw.pulls():
            self.judge_pull(pull)
        self.judge_unattributed()
        return self.report()

    def judge_population(self):
        for refused in self.raw.get("refused.json") or []:
            self.finding("acquisition", "unresolved", route=refused["route"],
                         why=refused.get("stderr") or "GitHub refused this required read")
        pulls = {pull["number"]: pull for pull in self.raw.pulls()}
        listed_ids = {}
        for number in pulls:
            branch_runs = self.raw.get(f"runs/{number}.json")
            listed_ids[number] = {run["id"] for run in branch_runs or []}
            if branch_runs is None:
                self.finding("population", "unresolved", pull=number, why="the pull request's runs file was not read")
        population = self.raw.get("population.json")
        if population is None:
            self.finding("population", "unresolved",
                         why="population.json is absent: legacy captures retain partial findings, but completeness needs source-supplied inventory")
            return
        if (population.get("v") != 1 or not isinstance(population.get("runs"), list)
                or not isinstance(population.get("pulls_by_run"), dict) or not isinstance(population.get("windows"), list)):
            self.finding("population", "unresolved", why="population.json does not contain the version-1 acquisition inventory")
            return
        runs, mapping = population["runs"], population["pulls_by_run"]
        if len({run["id"] for run in runs}) != len(runs):
            self.finding("population", "unresolved", why="the initial population repeats a run ID")
        if set(mapping) != {str(run["id"]) for run in runs}:
            self.finding("population", "unresolved", why="pulls_by_run does not account for exactly the known initial runs")
        for why in self.raw.coverage(self.start, self.end, runs):
            self.finding("population", "unresolved", why=why)
        try:
            captured = parse_time(population.get("captured_until"))
        except (TypeError, ValueError):
            captured = None
        if captured is None or self.end is None or captured < self.end:
            self.finding("population", "unresolved", why="the recorded capture upper bound does not reach the measurement window's end")
        mapped = set()
        for run in runs:
            numbers = mapping.get(str(run["id"]))
            if not numbers:
                self.finding("population", "unresolved", run=run["id"],
                             why="the known initial run has no resolved pull request")
                continue
            if not self.in_window(parse_time(run["created_at"])):
                self.finding("population", "unresolved", run=run["id"], why="the initial run lies outside the measurement window")
            mapped.update(numbers)
            for number in numbers:
                if number not in pulls:
                    self.finding("population", "unresolved", pull=number, run=run["id"],
                                 why="the mapped pull request was not read")
                elif not self.owns_run(pulls[number], run):
                    self.finding("population", "unresolved", pull=number, run=run["id"],
                                 why="the known initial run does not belong to its mapped pull request by event, head repository, branch and lifetime")
                elif run["id"] not in listed_ids[number]:
                    self.finding("population", "unresolved", pull=number, run=run["id"],
                                 why="the known initial run is absent from its pull request's branch listing")
        for window in population["windows"]:
            if window.get("branch") is not None and window.get("pull") not in mapped:
                self.finding("population", "unresolved", why="a recorded branch window has no mapped pull request")
        for number in sorted(mapped & pulls.keys()):
            pull = pulls[number]
            branch_runs = self.raw.get(f"runs/{number}.json")
            if branch_runs is not None:
                for why in self.raw.coverage(parse_time(pull["created_at"]), captured, branch_runs,
                                             pull["head"]["ref"], number):
                    self.finding("population", "unresolved", pull=number, why=why)
            if self.raw.get(f"activity/{number}.json") is None:
                self.finding("acquisition", "unresolved", pull=number, why="the branch's activity records were not read")
            own_runs = self.pull_runs(pull)
            window_heads = {run["head_sha"] for run in own_runs if self.in_window(parse_time(run["created_at"]))}
            seen = set()
            for run in own_runs:
                later = run["head_sha"] in seen
                seen.add(run["head_sha"])
                if self.start and parse_time(run["updated_at"]) < self.start and run["head_sha"] not in window_heads:
                    continue
                for k, attempt, jobs in self.attempts(run):
                    for key, value in ((f"attempts/{run['id']}-{k}.json", attempt), (f"jobs/{run['id']}-{k}.json", jobs)):
                        if value is None:
                            self.finding("acquisition", "unresolved", pull=number, run=run["id"], attempt=k,
                                         why=f"the required {key} was not read")
                    for job in jobs or []:
                        cancel = any(step["name"] == CANCEL_STEP and step["conclusion"] != "skipped" for step in job.get("steps") or [])
                        if ((top(job["name"]) == "changelog-fragments" and cancel) or (later and job["name"] == "changes")) and self.raw.get(f"job-logs/{job['id']}.txt") is None:
                            self.finding("acquisition", "unresolved", pull=number, run=run["id"], attempt=k,
                                         why=f"the required job-logs/{job['id']}.txt was not read")

    @staticmethod
    def owns_run(pull, run):
        """The ownership rule shared by population accounting and attempt selection."""
        created, closed = parse_time(pull["created_at"]), parse_time(pull.get("closed_at"))
        moment = parse_time(run["created_at"])
        return (
            run.get("event") == "pull_request"
            and moment >= created
            and (closed is None or moment <= closed)
            and run.get("head_branch") == pull["head"]["ref"]
            and (run.get("head_repository") or {}).get("full_name") == pull["head"]["repo"]["full_name"]
        )

    def pull_runs(self, pull):
        """The pull request's own pull_request runs of ci.yaml (ci-pull-request-runs.sh's rule):
        created at or after it, before it closed, of its head repository and branch."""
        population = self.raw.get("population.json") or {}
        mapping = population.get("pulls_by_run") or {}
        known = [run for run in population.get("runs") or [] if pull["number"] in (mapping.get(str(run["id"])) or [])]
        runs = {}
        for run in known + (self.raw.get(f"runs/{pull['number']}.json") or []):
            if self.owns_run(pull, run):
                runs[run["id"]] = run
        return sorted(runs.values(), key=lambda run: (run["created_at"], run["id"]))

    def judge_pull(self, pull):
        number = pull["number"]
        runs = self.pull_runs(pull)
        fork = pull["head"]["repo"]["full_name"] != self.repo
        activity = self.raw.get(f"activity/{number}.json")
        history = head_intervals(pull["head"]["sha"], activity) if activity is not None else None
        for run in runs:
            if not self.in_window(parse_time(run["created_at"])):
                continue
            for k, attempt, jobs in self.attempts(run):
                if jobs is None:
                    self.finding("cancel step", "unresolved", pull=number, run=run["id"], attempt=k,
                                 why="the attempt's jobs were not read")
                    continue
                for job in jobs:
                    step = next((s for s in job.get("steps") or [] if s.get("name") == CANCEL_STEP), None)
                    if top(job.get("name")) == "changelog-fragments" and step:
                        self.judge_cancel_step(pull, fork, runs, run, k, attempt, job, step, history)
        self.judge_duplicates(pull, runs)

    def judge_cancel_step(self, pull, fork, runs, run, k, attempt, job, step, history):
        number = pull["number"]
        ident = {"pull": number, "run": run["id"], "attempt": k, "job": job["id"], "step": step.get("number")}
        attempt_end = (attempt or {}).get("conclusion")
        exempt = step.get("conclusion") in ("cancelled", "skipped") and job.get("conclusion") == "cancelled" and attempt_end == "cancelled"
        entry = {**ident, "conclusion": step.get("conclusion"), "exempt": exempt}
        self.cancel_steps.append(entry)
        if exempt:
            return
        if step.get("conclusion") == "skipped":
            self.finding("cancel step", "fail", **ident, why=f"the cancel step skipped in an attempt that ended {attempt_end}")
            return
        if step.get("conclusion") != "success":
            self.finding("cancel step", "fail", **ident,
                         why=f"the cancel step ended {step.get('conclusion')} in a job that ended {job.get('conclusion')} and an attempt that ended {attempt_end}")
        text = self.raw.get(f"job-logs/{job['id']}.txt")
        if not fork:
            scopes = permissions(text) if text is not None else None
            if scopes is None:
                self.finding("permissions", "unresolved", **ident, why="the job's Set up job log was not read")
            elif "Actions: write" not in scopes:
                self.finding("permissions", "fail", **ident,
                             why=f"the job's GITHUB_TOKEN Permissions block lists {', '.join(scopes) or 'nothing'}, not Actions: write")
        log = cancel_log(text) if text is not None else None
        if log:
            for decision in log["decided"].values():
                reason = re.sub(r"[0-9a-f]{40}", "<sha>", decision)
                self.spared[reason] = self.spared.get(reason, 0) + 1
        s_start, s_end = parse_time(step.get("started_at")), parse_time(step.get("completed_at"))
        if s_start is None:
            self.finding("cancel step", "unresolved", **ident, why="the cancel step has no started_at")
            return
        for other in runs:
            if other["id"] == run["id"] or other["head_sha"] == run["head_sha"]:
                continue
            o_created, created = parse_time(other["created_at"]), parse_time(run["created_at"])
            if second(o_created) > second(created):
                continue
            same_created = second(o_created) == second(created)
            for ka, a_attempt, a_jobs in self.attempts(other):
                self.judge_pair(ident, log, s_start, s_end, other, ka, a_attempt, a_jobs, same_created)
        if log:
            for request in log["requests"]:
                self.judge_request(ident, pull, runs, request, history)

    def judge_pair(self, ident, log, s_start, s_end, other, ka, a_attempt, a_jobs, same_created):
        # A run last updated before S began ended before it, in every attempt.
        if second(parse_time(other["updated_at"])) < second(s_start):
            return
        begun = self.begun(other, ka, a_attempt)
        if begun is None:
            self.finding("pair", "unresolved", **ident, target=other["id"], target_attempt=ka,
                         why="the older attempt's run_started_at was not read")
            return
        if second(begun) > second(s_start):
            return
        end = self.jobs_end(a_jobs)
        if end is not None and second(end) < second(s_start):
            return
        pair = {**ident, "target": other["id"], "target_attempt": ka, "E": end and end.isoformat(), "overlap": end is not None and second(end) == second(s_start)}
        conclusion = (a_attempt or {}).get("conclusion")
        accepted = bool(log) and any(r["run"] == other["id"] and r["accepted"] for r in log["requests"])
        decision = (log or {}).get("decided", {}).get(other["id"], "")
        fork_refused = bool(log) and any(r["run"] == other["id"] and r["outcome"] == FORK_ANSWER for r in log["requests"])
        permitted = decision.startswith("spared: ") and any(reason in decision for reason in PERMITTED)
        if accepted and conclusion == "cancelled":
            how = "accepted request, attempt cancelled"
        elif end is not None and s_end is not None and second(end) <= second(s_end):
            how = "jobs completed during the cancel step"
        elif permitted or fork_refused:
            how = f"permitted reason: {decision or FORK_ANSWER}"
        else:
            how = None
        pair["outlived"] = end is None or s_end is None or second(end) > second(s_end)
        if how:
            pair.update(verdict="pass", how=how)
        elif log is None:
            pair.update(self.finding("pair", "unresolved", **pair, why="the cancel step's log was not read"))
        elif second(begun) == second(s_start) or same_created:
            pair.update(self.finding("pair", "unresolved", **pair,
                                     why="the older attempt began or its run was created in the same second as the cancel step's start or run, and as eligible it fails"))
        else:
            why = f"its log {'says ' + repr(decision) if decision else 'names no decision for run ' + str(other['id'])}"
            if accepted:
                why += f", and the attempt it asked to cancel ended {conclusion}"
            pair.update(self.finding("pair", "fail", **pair, why=f"attempt {ka} of run {other['id']} outlived the cancel step: {why}"))
        self.pairs.append(pair)

    def judge_request(self, ident, pull, runs, request, history):
        if not request["accepted"]:
            return
        entry = {**ident, "target": request["run"], "at": request["at"]}
        self.requests.append(entry)
        target = next((run for run in runs if run["id"] == request["run"]), None)
        if target is None:
            entry.update(self.finding("request", "unresolved", **entry, why="it names no pull_request run of the pull request that was read"))
            return
        if history is None:
            entry.update(self.finding("request", "unresolved", **entry, why="the branch's activity records were not read"))
            return
        intervals, complete = history
        moment = parse_time(request["at"])
        head, why = head_at(intervals, complete, moment)
        if why:
            entry.update(self.finding("request", "unresolved", **entry, why=f"the head at {request['at']} is unknown: {why}"))
            return
        # A head change in the request's own second leaves the two unordered.
        heads = {head}
        for start, end, sha in intervals:
            if second(start) == second(moment) or (end is not None and second(end) == second(moment)):
                heads.add(sha)
        verdicts = {target["head_sha"] == sha for sha in heads}
        if verdicts == {True}:
            entry.update(self.finding("request", "fail", **entry, why=f"run {target['id']} is at {target['head_sha']}, the pull request's head at {request['at']}"))
        elif len(verdicts) > 1:
            entry.update(self.finding("request", "unresolved", **entry, why="the head changed in the request's second, and the order decides it"))
        else:
            entry.update(verdict="pass", head=head)

    def judge_duplicates(self, pull, runs):
        for y in runs:
            if not self.in_window(parse_time(y["created_at"])):
                continue
            y_created = parse_time(y["created_at"])
            for x in runs:
                x_created = parse_time(x["created_at"])
                if x["id"] == y["id"] or x["head_sha"] != y["head_sha"] or second(x_created) > second(y_created):
                    continue
                x_attempts = self.attempts(x)
                live = any(
                    (b := self.begun(x, k, a)) is not None and b <= y_created and ((e := self.jobs_end(j)) is None or e > y_created)
                    for k, a, j in x_attempts
                )
                self.events.append({"pull": pull["number"], "head": y["head_sha"], "earlier": x["id"], "later": y["id"], "earlier_live": live})
                if not any(j is not None and started_work(j) for _, _, j in x_attempts):
                    continue
                for ky, _, y_jobs in self.attempts(y):
                    self.judge_duplicate(pull, x, x_attempts, y, ky, y_jobs, second(x_created) == second(y_created))

    def judge_duplicate(self, pull, x, x_attempts, y, ky, y_jobs, same_created):
        ident = {"pull": pull["number"], "head": y["head_sha"], "earlier": x["id"], "later": y["id"], "later_attempt": ky}
        if y_jobs is None:
            self.duplicates.append(self.finding("duplicate work", "unresolved", **ident, why="the later attempt's jobs were not read"))
            return
        if not started_work(y_jobs):
            return
        changes = next((job for job in y_jobs if job.get("name") == "changes"), None)
        read = None
        if changes:
            step = next((s for s in changes.get("steps") or [] if s.get("name") == SAME_HEAD_STEP), None)
            read = parse_time((step or changes).get("started_at"))
        if read is None:
            self.duplicates.append(self.finding("duplicate work", "unresolved", **ident, why="the later attempt's changes read has no time"))
            return
        text = self.raw.get(f"job-logs/{changes['id']}.txt")
        warned = refused_warning(text) if text is not None else None

        def outcome(strict):
            begun = [(k, a) for k, a, _ in x_attempts if (b := self.begun(x, k, a)) is not None and (second(b) < second(read) if strict else second(b) <= second(read))]
            if not begun:
                return "pass", "no attempt of the earlier run had begun"
            k, attempt = begun[-1]
            conclusion = (attempt or {}).get("conclusion")
            if conclusion == "cancelled":
                return "pass", f"attempt {k} of the earlier run ended cancelled"
            if warned:
                return "pass", "the later changes log holds the warning of a refused same-head read"
            if conclusion is None:
                return "unresolved", f"attempt {k} of the earlier run has no conclusion read"
            if warned is None:
                return "unresolved", f"attempt {k} of the earlier run ended {conclusion}, and the later changes log was not read"
            return "fail", f"attempt {k} of the earlier run, begun by the later changes read, ended {conclusion}, and both started a work job"

        loose, strict = outcome(False), outcome(True)
        verdict, why = loose
        if loose[0] != strict[0]:
            verdict, why = "unresolved", f"an attempt of the earlier run began in the second of the later changes read, and the choice decides it ({loose[1]}; {strict[1]})"
        elif verdict == "fail" and same_created:
            verdict, why = "unresolved", "the two runs were created in the same second"
        entry = {**ident, "read": read.isoformat()}
        self.duplicates.append(self.finding("duplicate work", verdict, **entry, why=why) if verdict != "pass" else {**entry, "verdict": "pass", "why": why})

    def judge_unattributed(self):
        named = {request["target"] for request in self.requests}
        for pull in self.raw.pulls():
            for run in self.pull_runs(pull):
                if not self.in_window(parse_time(run["created_at"])):
                    continue
                for k, attempt, _ in self.attempts(run):
                    if (attempt or {}).get("conclusion") == "cancelled" and run["id"] not in named:
                        self.unattributed.append({"pull": pull["number"], "run": run["id"], "attempt": k})

    def report(self):
        verdict = "fail" if self.failures else "unresolved" if self.unresolved else "pass"
        passed = [pair for pair in self.pairs if pair.get("verdict") == "pass"]
        counts = {
            "cancel steps": len(self.cancel_steps),
            "cancel steps exempt": sum(1 for step in self.cancel_steps if step["exempt"]),
            "pairs": len(self.pairs),
            "pairs passed by an accepted request": sum(1 for pair in passed if pair["how"].startswith("accepted")),
            "pairs passed as jobs completed during the cancel step": sum(1 for pair in passed if pair["how"].startswith("jobs completed")),
            "of those, timestamp overlaps": sum(1 for pair in passed if pair["how"].startswith("jobs completed") and pair["overlap"]),
            "pairs passed by a permitted reason": sum(1 for pair in passed if pair["how"].startswith("permitted")),
            "opportunities": sum(1 for pair in self.pairs if pair.get("outlived")),
            "accepted requests": len(self.requests),
            "same-head events": len(self.events),
            "same-head events that met a live earlier attempt": sum(1 for event in self.events if event["earlier_live"]),
            "unattributed cancelled attempts": len(self.unattributed),
            "failures": len(self.failures),
            "unresolved": len(self.unresolved),
        }
        return {
            "repo": self.repo,
            "window": [self.start and self.start.isoformat(), self.end and self.end.isoformat()],
            "verdict": verdict,
            "no opportunity": counts["opportunities"] == 0,
            "counts": counts,
            "spared": dict(sorted(self.spared.items())),
            "failures": self.failures,
            "unresolved": self.unresolved,
            "cancel steps": self.cancel_steps,
            "pairs": self.pairs,
            "requests": self.requests,
            "duplicate work": self.duplicates,
            "same-head events": self.events,
            "unattributed": self.unattributed,
        }


def markdown(report):
    lines = [f"# Same-head and older-head cancel audit of {report['repo']}", "",
             f"Window: {report['window'][0]} to {report['window'][1]}. Verdict: **{report['verdict']}**.", "",
             "| Count | Value |", "| --- | --- |"]
    lines += [f"| {name} | {value} |" for name, value in report["counts"].items()]
    if report["no opportunity"]:
        lines += ["", "No eligible older attempt among the recorded runs outlived its cancel step: these comparisons hold no opportunity, and prove no cancellation's effect."]
    for title, key in (("Failures", "failures"), ("Unresolved", "unresolved"), ("Unattributed cancelled attempts", "unattributed")):
        lines += ["", f"## {title}", ""] + ([f"- `{json.dumps(entry, sort_keys=True)}`" for entry in report[key]] or ["None."])
    lines += ["", "## Spared reasons", ""] + ([f"- {count}: {reason}" for reason, count in report["spared"].items()] or ["None."])
    return "\n".join(lines) + "\n"


def write_report(report, out):
    out = Path(out)
    out.mkdir(parents=True, exist_ok=True)
    (out / "report.json").write_text(json.dumps(report, indent=2, sort_keys=True) + "\n", encoding="utf-8")
    (out / "report.md").write_text(markdown(report), encoding="utf-8")
    print(markdown(report), end="")
    return 0 if report["verdict"] == "pass" else 1


# ---------------------------------------------------------------------------------------------------
# The live read: GET alone, through gh.

RUN_FIELDS = (
    "{id, event, head_sha, head_branch, head_repository: {full_name: .head_repository.full_name}, run_attempt, "
    "status, conclusion, created_at, run_started_at, updated_at, pull_requests: [.pull_requests[] | {number}]}"
)
JOB_FIELDS = (
    "{id, run_id, run_attempt, name, status, conclusion, created_at, started_at, completed_at, runner_id, "
    'steps: (if .name == "changes" or .name == "changelog-fragments" then [.steps[]? | {name, number, status, '
    "conclusion, started_at, completed_at}] else [] end)}"
)


class Reader:
    def __init__(self, out):
        self.out = Path(out) / "raw"
        self.out.mkdir(parents=True, exist_ok=True)
        self.refused = []

    def api(self, route, jq=None, paginate=False, text=False):
        command = ["gh", "api", "-X", "GET"] + (["--paginate"] if paginate else []) + (["--allow-escape-sequences"] if text else [])
        command += [route] + (["--jq", jq] if jq else [])
        done = subprocess.run(command, capture_output=True, text=True)
        if done.returncode != 0:
            self.refused.append({"route": route, "stderr": done.stderr.strip()})
            return None
        if text:
            return done.stdout
        rows = [json.loads(line) for line in done.stdout.splitlines() if line.strip()]
        return rows if paginate or jq else rows[0]

    def keep(self, key, value):
        if value is None:
            return
        path = self.out / key
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(value if isinstance(value, str) else json.dumps(value, indent=2) + "\n", encoding="utf-8")

    def runs(self, repo, start, end, windows, branch=None, pull=None):
        """Read one half-open query tree, retaining known rows even when a leaf is incomplete."""
        def window(lower, upper, parent=None):
            index = len(windows)
            entry = {"start": utc(lower), "end": utc(upper), "parent": parent, "total_count": None,
                     "listed_count": 0, "run_ids": [], "complete": False}
            if branch is not None:
                entry.update(branch=branch, pull=pull)
            windows.append(entry)

            def route(size):
                query = f"event=pull_request&created={utc(lower)}..{utc(upper - timedelta(seconds=1))}&per_page={size}"
                if branch is not None:
                    query += f"&branch={quote(branch, safe='')}"
                return f"repos/{repo}/actions/workflows/ci.yaml/runs?{query}"

            counted = self.api(route(1), jq=".total_count")
            total = counted[0] if counted and len(counted) == 1 else None
            entry["total_count"] = total
            if type(total) is not int or total < 0:
                return []
            if total >= 1000 and upper - lower > timedelta(seconds=1):
                middle = lower + timedelta(seconds=int((upper - lower).total_seconds()) // 2)
                return window(lower, middle, index) + window(middle, upper, index)
            listed = self.api(route(100), jq=f".workflow_runs[] | {RUN_FIELDS}", paginate=True) if total else []
            if listed is None:
                return []
            unique = {run["id"]: run for run in listed}
            entry.update(listed_count=len(unique), run_ids=list(unique),
                         complete=total < 1000 and len(unique) == total)
            return list(unique.values())

        return list({run["id"]: run for run in window(start, end)}.values())


def read_live(repo, start, end, out):
    reader = Reader(out)
    reader.keep("meta.json", {"repo": repo, "start": start, "end": end})
    begin, finish = parse_time(start), parse_time(end)
    captured = datetime.now(timezone.utc).replace(microsecond=0) + timedelta(seconds=1)
    population = {"v": 1, "captured_until": utc(captured), "runs": [], "pulls_by_run": {}, "windows": []}
    reader.keep("population.json", population)
    runs, day = {}, begin
    while day < finish:
        until = min(finish, day + timedelta(days=1))
        runs.update((run["id"], run) for run in reader.runs(repo, day, until, population["windows"]))
        day = until
    population["runs"] = list(runs.values())
    population["pulls_by_run"] = {str(run["id"]): [pull["number"] for pull in run["pull_requests"]] or None
                                for run in runs.values()}
    reader.keep("population.json", population)
    pulls = set()
    # The pull requests of each `owner:branch` whose runs name none (a fork's, or a closed one's),
    # listed once for all those runs; a list GitHub refused is asked again for the next run.
    branch_pulls = {}
    for run in runs.values():
        numbers = [pull["number"] for pull in run["pull_requests"]]
        if not numbers:
            owner = run["head_repository"]["full_name"].split("/")[0]
            head = owner + ':' + run['head_branch']
            listed = branch_pulls.get(head)
            if listed is None:
                listed = reader.api(f"repos/{repo}/pulls?state=all&head={quote(head, safe='')}&per_page=100",
                                    jq=".[] | {number, created_at, closed_at}", paginate=True)
                if listed is not None:
                    branch_pulls[head] = listed
            numbers = [pull["number"] for pull in listed or [] if pull["created_at"] <= run["created_at"]
                       and (pull["closed_at"] is None or run["created_at"] <= pull["closed_at"])]
            population["pulls_by_run"][str(run["id"])] = numbers if listed is not None else None
        pulls.update(numbers)
    # Persist successful resolution before any direct PR or branch read can fail.
    reader.keep("population.json", population)
    for number in sorted(pulls):
        pull = reader.api(f"repos/{repo}/pulls/{number}",
                          jq="{number, state, created_at, closed_at, merged_at, head: {ref: .head.ref, sha: .head.sha, "
                             "repo: {full_name: .head.repo.full_name}}, base: {ref: .base.ref}}")
        if not pull:
            continue
        pull = pull[0]
        reader.keep(f"pulls/{number}.json", pull)
        branch, head_repo = pull["head"]["ref"], pull["head"]["repo"]["full_name"]
        pull_runs = reader.runs(repo, parse_time(pull["created_at"]), captured, population["windows"], branch, number)
        reader.keep(f"runs/{number}.json", pull_runs)
        reader.keep("population.json", population)
        reader.keep(f"activity/{number}.json", reader.api(
            f"repos/{head_repo}/activity?ref={quote('refs/heads/' + branch, safe='')}&per_page=100",
            jq=".[] | {id, ref, before, after, timestamp, activity_type}", paginate=True))
        # A run last updated before the window began ended before every step of it, so it forms no
        # pair (the judge passes over it by its updated_at); it is read only when it is at the head
        # of a run of the window, for the same-head rule.
        window_heads = {run["head_sha"] for run in pull_runs or [] if begin <= parse_time(run["created_at"]) < finish}
        seen = set()
        for run in sorted(pull_runs or [], key=lambda r: (r["created_at"], r["id"])):
            later = run["head_sha"] in seen
            seen.add(run["head_sha"])
            if parse_time(run["updated_at"]) < begin and run["head_sha"] not in window_heads:
                continue
            for k in range(1, int(run["run_attempt"]) + 1):
                attempt = reader.api(f"repos/{repo}/actions/runs/{run['id']}/attempts/{k}",
                                     jq="{id, run_attempt, head_sha, status, conclusion, created_at, run_started_at, updated_at}")
                reader.keep(f"attempts/{run['id']}-{k}.json", attempt and attempt[0])
                jobs = reader.api(f"repos/{repo}/actions/runs/{run['id']}/attempts/{k}/jobs?per_page=100",
                                  jq=f".jobs[] | {JOB_FIELDS}", paginate=True)
                reader.keep(f"jobs/{run['id']}-{k}.json", jobs)
                for job in jobs or []:
                    cancel = any(s["name"] == CANCEL_STEP and s["conclusion"] != "skipped" for s in job["steps"])
                    if (top(job["name"]) == "changelog-fragments" and cancel) or (later and job["name"] == "changes"):
                        reader.keep(f"job-logs/{job['id']}.txt", reader.api(f"repos/{repo}/actions/jobs/{job['id']}/logs", text=True))
    reader.keep("refused.json", reader.refused)
    return write_report(Audit(Raw.directory(reader.out)).run(), out)


# ---------------------------------------------------------------------------------------------------
# The self-test: one case for each production negative the module docstring's plan task lists,
# each built from the shapes of the captures, and judged with no API call.

T0 = 1_796_083_200  # 2026-12-01T00:00:00Z
REPO = "cybermonklabs/legion"
H0, H1, H2 = ("a" * 40, "b" * 40, "c" * 40)


def at(offset):
    return datetime.fromtimestamp(T0 + offset, timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


class Case:
    """A pull request #1 of REPO's branch `topic`, its runs, attempts, jobs, logs and activity."""

    def __init__(self, fork=False):
        self.fork = fork
        self.files = {"meta.json": {"repo": REPO, "start": at(-3600), "end": at(86400)}}
        self.runs = []
        self.files["pulls/1.json"] = {
            "number": 1, "state": "closed", "created_at": at(-3600), "closed_at": at(80000), "merged_at": None,
            "head": {"ref": "topic", "sha": H0, "repo": {"full_name": "someone/legion" if fork else REPO}},
        }
        self.files["runs/1.json"] = self.runs
        self.files["activity/1.json"] = [{"id": 1, "ref": "refs/heads/topic", "before": ZERO, "after": H0, "timestamp": at(-3700), "activity_type": "branch_creation"}]
        self.next_job = 1000

    def head(self, sha):
        self.files["pulls/1.json"]["head"]["sha"] = sha

    def push(self, offset, before, after, kind="push"):
        activity = self.files["activity/1.json"]
        activity.append({"id": len(activity) + 1, "ref": "refs/heads/topic", "before": before, "after": after, "timestamp": at(offset), "activity_type": kind})
        self.head(after)

    def run(self, run_id, head, created, event="pull_request"):
        self.runs.append({"id": run_id, "event": event, "head_sha": head, "head_branch": "topic",
                          "head_repository": {"full_name": self.files["pulls/1.json"]["head"]["repo"]["full_name"]},
                          "run_attempt": 0, "status": "completed", "conclusion": None, "created_at": at(created),
                          "run_started_at": at(created), "updated_at": at(created), "pull_requests": [{"number": 1}]})
        return run_id

    def attempt(self, run_id, begun, ended, conclusion, work="success", cancel=None, changes_read=None, queued=False, log=None, scopes=("Actions: write", "Contents: read", "Metadata: read"), warned=False):
        """Attempt k (the next) of run_id, begun and ended at those offsets: changes, one work job
        (`shard (x86-64-1)`, ending `work`, or queued for a runner and cancelled at `ended` when
        queued), changelog-fragments with the cancel step `cancel` ((conclusion, start, end) or
        None), and ci-ok. `log` is the cancel step's lines."""
        run = next(run for run in self.runs if run["id"] == run_id)
        run["run_attempt"] += 1
        k = run["run_attempt"]
        run["conclusion"], run["updated_at"] = conclusion, at(ended)
        if k > 1:
            run["run_started_at"] = at(begun)
        self.files[f"attempts/{run_id}-{k}.json"] = {"id": run_id, "run_attempt": k, "head_sha": run["head_sha"], "status": "completed",
                                                    "conclusion": conclusion, "created_at": run["created_at"], "run_started_at": at(begun), "updated_at": at(ended)}

        def job(name, conclusion, start, end, steps=(), runner=True):
            self.next_job += 1
            return {"id": self.next_job, "run_id": run_id, "run_attempt": k, "name": name, "status": "completed", "conclusion": conclusion,
                    "created_at": at(begun), "started_at": at(start), "completed_at": at(end), "runner_id": 7 if runner else None, "steps": list(steps)}

        read = begun + 2 if changes_read is None else changes_read
        changes = job("changes", "success", begun + 1, begun + 20, [{"name": SAME_HEAD_STEP, "number": 3, "status": "completed", "conclusion": "success", "started_at": at(read), "completed_at": at(read + 1)}])
        if queued:
            shard = job("shard (x86-64-1)", "cancelled", begun, ended, runner=False)
        else:
            shard = job("shard (x86-64-1)", work, begun + 21, ended - 5 if work != "skipped" else begun + 21)
        steps = []
        if cancel:
            step_end, step_start = cancel[2], cancel[1]
            steps = [{"name": CANCEL_STEP, "number": 3, "status": "completed", "conclusion": cancel[0], "started_at": at(step_start), "completed_at": at(step_end)}]
        fragments = job("changelog-fragments", (cancel[3] if cancel and len(cancel) > 3 else "success"), begun + 1, (cancel[2] if cancel else begun) + 5, steps)
        verdict = job("ci-ok", conclusion, ended - 4, ended)
        self.files[f"jobs/{run_id}-{k}.json"] = [changes, shard, fragments, verdict]
        if cancel and log is not None:
            text = ["2026-12-01T00:00:00.0000000Z ##[group]GITHUB_TOKEN Permissions", *[f"2026-12-01T00:00:00.0000000Z {scope}" for scope in scopes],
                    "2026-12-01T00:00:00.0000000Z ##[endgroup]", "2026-12-01T00:00:01.0000000Z ##[group]Run .github/scripts/ci-pull-request-runs.sh cancel",
                    "2026-12-01T00:00:01.0000000Z ##[endgroup]",
                    f"2026-12-01T00:00:01.0000000Z this run: run {run_id} attempt {k} head {run['head_sha']} before none",
                    *[f"2026-12-01T00:00:02.0000000Z {line}" for line in log], "2026-12-01T00:00:03.0000000Z ##[group]Run base=x"]
            self.files[f"job-logs/{fragments['id']}.txt"] = "\n".join(text) + "\n"
        changes_log = ["2026-12-01T00:00:00.0000000Z ##[group]Run .github/scripts/ci-pull-request-runs.sh same-head"]
        if warned:
            changes_log.append(f"2026-12-01T00:00:00.0000000Z {REFUSED_WARNING}GitHub refused the read of this pull request's runs at {run['head_sha']}, so this run does its work")
        self.files[f"job-logs/{changes['id']}.txt"] = "\n".join(changes_log) + "\n"
        return k

    def raw(self):
        """Supply complete synthetic acquisition evidence only for the built-in judge cases."""
        meta, pull = self.files["meta.json"], self.files["pulls/1.json"]
        initial = [run for run in self.runs if run["event"] == "pull_request"
                   and meta["start"] <= run["created_at"] < meta["end"]]
        branch = [run for run in self.runs if run["event"] == "pull_request"
                  and pull["created_at"] <= run["created_at"] < meta["end"]]

        def window(start, end, runs, **scope):
            ids = [run["id"] for run in runs]
            return {"start": start, "end": end, "parent": None, "total_count": len(ids),
                    "listed_count": len(ids), "run_ids": ids, "complete": True, **scope}

        population = {"v": 1, "captured_until": meta["end"], "runs": initial,
                      "pulls_by_run": {str(run["id"]): [1] for run in initial},
                      "windows": [window(meta["start"], meta["end"], initial),
                                  window(pull["created_at"], meta["end"], branch, branch=pull["head"]["ref"], pull=1)]}
        return Raw({**self.files, "population.json": population})


def request(run_id, k, offset, code="202", outcome="cancelled"):
    return [f"cancel request: run {run_id} attempt {k} at {at(offset)}", f"cancel answer: run {run_id}: {code} {outcome}"]


def decided(run_id, k, head, created, decision):
    return f"run {run_id} attempt {k} head {head} created {at(created)}: {decision}"


def case_clean_cancel():
    c = Case()
    c.push(100, H0, H1)
    c.run(11, H0, 0)
    c.attempt(11, 0, 125, "cancelled")
    c.run(12, H1, 101)
    c.attempt(12, 101, 900, "success", cancel=("success", 110, 130),
              log=[decided(11, 1, H0, 0, "cancel"), *request(11, 1, 120)])
    return c


def case_later_success_erases():
    c = Case()
    c.push(100, H0, H1)
    c.push(200, H1, H2)
    c.run(11, H0, 0)
    c.attempt(11, 0, 232, "cancelled")
    c.run(12, H1, 101)
    c.attempt(12, 101, 190, "success", cancel=("success", 110, 130), log=[])
    c.run(13, H2, 201)
    c.attempt(13, 201, 900, "success", cancel=("success", 210, 230), log=[decided(11, 1, H0, 0, "cancel"), *request(11, 1, 220)])
    c.attempt(12, 300, 400, "success", cancel=("success", 310, 330), log=[decided(11, 1, H0, 0, "ended before the cancel")])
    return c


def case_attempt_two_success():
    c = case_clean_cancel()
    c.attempt(11, 400, 800, "success")
    return c


def case_queued_no_runner():
    c = Case()
    c.push(100, H0, H1)
    c.run(11, H0, 0)
    c.attempt(11, 0, 500, "cancelled", queued=True)
    # Every job but the queued one ended before the cancel step: its completed_at alone is E.
    verdict = c.files["jobs/11-1.json"][3]
    verdict["started_at"], verdict["completed_at"] = at(55), at(60)
    c.run(12, H1, 101)
    c.attempt(12, 101, 900, "success", cancel=("success", 110, 130), log=[])
    return c


def case_interrupted_step():
    c = Case()
    c.push(100, H0, H1)
    c.run(11, H0, 0)
    c.attempt(11, 0, 800, "success")
    c.run(12, H1, 101)
    c.attempt(12, 101, 140, "cancelled", cancel=("cancelled", 110, 130, "cancelled"), log=[])
    return c


def case_skipped_step():
    c = Case()
    c.push(100, H0, H1)
    c.run(12, H1, 101)
    c.attempt(12, 101, 900, "success", cancel=("skipped", 110, 110), log=[])
    return c


def case_failed_step_green_job():
    c = case_clean_cancel()
    steps = c.files["jobs/12-1.json"][2]["steps"]
    steps[0]["conclusion"] = "failure"
    return c


def case_cancelled_step_green_attempt():
    c = case_clean_cancel()
    c.files["jobs/12-1.json"][2]["steps"][0]["conclusion"] = "cancelled"
    return c


def case_no_actions_write(fork=False):
    c = Case(fork=fork)
    c.push(100, H0, H1)
    c.run(11, H0, 0)
    c.attempt(11, 0, 125, "cancelled")
    c.run(12, H1, 101)
    c.attempt(12, 101, 900, "success", cancel=("success", 110, 130), scopes=("Actions: read", "Contents: read", "Metadata: read"),
              log=[decided(11, 1, H0, 0, "cancel"), *request(11, 1, 120)])
    return c


def case_same_second_pair():
    c = Case()
    c.push(100, H0, H1)
    c.run(11, H0, 0)
    c.attempt(11, 0, 50, "success")
    c.run(12, H1, 101)
    c.attempt(12, 101, 900, "success", cancel=("success", 110, 130), log=[])
    c.attempt(11, 110, 800, "success")
    return c


def case_same_second_duplicate():
    c = Case()
    c.run(11, H0, 0)
    c.attempt(11, 0, 100, "cancelled")
    c.attempt(11, 200, 900, "success")
    c.run(12, H0, 150)
    c.attempt(12, 150, 950, "success", changes_read=200)
    return c


def case_force_push_back(current=False):
    c = Case()
    c.run(10, H0, 0)
    c.attempt(10, 0, 125, "cancelled")
    c.push(100, H0, H1, "force_push")
    c.run(11, H1, 101)
    c.attempt(11, 101, 325, "cancelled", cancel=("success", 110, 130),
              log=[decided(10, 1, H0, 0, "cancel"), *request(10, 1, 120)])
    c.push(300, H1, H0, "force_push")
    c.run(12, H0, 301)
    log = [decided(11, 1, H1, 101, "cancel"), *request(11, 1, 320)]
    if current:
        log += [decided(10, 1, H0, 0, "cancel"), *request(10, 1, 321)]
    c.attempt(12, 301, 900, "success", cancel=("success", 310, 330), log=log)
    return c


def case_incomplete_activity():
    c = case_clean_cancel()
    c.files["activity/1.json"] = [record for record in c.files["activity/1.json"] if record["after"] != H1]
    return c


def case_cancelled_dispatch():
    c = case_clean_cancel()
    c.run(20, H1, 500, event="workflow_dispatch")
    c.attempt(20, 500, 520, "cancelled")
    return c


def case_reopen_after_close():
    c = Case()
    c.run(11, H0, 0)
    c.attempt(11, 0, 100, "cancelled")
    c.run(12, H0, 200)
    c.attempt(12, 200, 900, "success")
    return c


def case_second_run_after_success(warned=False):
    c = Case()
    c.run(11, H0, 0)
    c.attempt(11, 0, 100, "success")
    c.run(12, H0, 200)
    c.attempt(12, 200, 900, "success", warned=warned)
    return c


def case_rerun_cannot_replace():
    c = case_second_run_after_success()
    c.attempt(11, 300, 400, "cancelled")
    return c


def case_refused_request_outlived():
    c = Case()
    c.push(100, H0, H1)
    c.run(11, H0, 0)
    c.attempt(11, 0, 500, "cancelled")
    c.run(12, H1, 101)
    c.attempt(12, 101, 900, "success", cancel=("success", 110, 130),
              log=[decided(11, 1, H0, 0, "cancel"), *request(11, 1, 120, "409", "ended before the cancel (409)")])
    return c


def finding(report, check, verdict, **fields):
    return any(entry["check"] == check and entry["verdict"] == verdict and all(entry.get(k) == v for k, v in fields.items())
               for entry in report["failures"] + report["unresolved"])


# Each case: (name, the production negative of the module docstring's plan task it holds, its
# fixture, what its report must show).
CASES = [
    ("a cancel of a live older run that GitHub accepted and that ended cancelled passes", "baseline",
     case_clean_cancel, lambda r: r["verdict"] == "pass" and r["counts"]["pairs passed by an accepted request"] == 1 and r["requests"][0]["verdict"] == "pass"),
    ("a later head's successful cancel step cannot erase an earlier cancel step's failure", "later success cannot erase earlier failure",
     case_later_success_erases, lambda r: r["verdict"] == "fail" and finding(r, "pair", "fail", run=12, attempt=1, target=11, target_attempt=1)
     and not finding(r, "pair", "fail", run=13)),
    ("a correct cancel of target attempt 1 passes when attempt 2 later succeeds", "target attempt 1 cancelled, attempt 2 success",
     case_attempt_two_success, lambda r: r["verdict"] == "pass" and r["counts"]["pairs passed by an accepted request"] == 1),
    ("a broken list that omits an older attempt whose queued jobs another actor cancels later fails", "queued jobs with no runner",
     case_queued_no_runner, lambda r: r["verdict"] == "fail" and finding(r, "pair", "fail", run=12, target=11)),
    ("a cancel step cancelled with its own job and attempt is exempt", "interrupted cancel step",
     case_interrupted_step, lambda r: r["verdict"] == "pass" and r["counts"]["cancel steps exempt"] == 1 and not r["pairs"]),
    ("a cancel step skipped in an attempt that did not end cancelled fails", "skipped cancel step",
     case_skipped_step, lambda r: finding(r, "cancel step", "fail", run=12)),
    ("a failed cancel step inside a successful job fails", "failed step, green job",
     case_failed_step_green_job, lambda r: finding(r, "cancel step", "fail", run=12)),
    ("a cancel step concluded cancelled in an attempt that ended success fails", "cancelled step, green attempt",
     case_cancelled_step_green_attempt, lambda r: finding(r, "cancel step", "fail", run=12)),
    ("a cancel step of a branch pull request whose token lacks Actions: write fails", "absent actions:write",
     case_no_actions_write, lambda r: finding(r, "permissions", "fail", run=12)),
    ("a fork's cancel step is held to no Actions: write", "absent actions:write, fork",
     lambda: case_no_actions_write(fork=True), lambda r: not finding(r, "permissions", "fail")),
    ("an older attempt begun in the cancel step's second that outlived it is unresolved", "same-second ambiguity, pair",
     case_same_second_pair, lambda r: r["verdict"] == "unresolved" and finding(r, "pair", "unresolved", target=11, target_attempt=2)),
    ("an earlier attempt begun in the later changes read's second, whose choice decides it, is unresolved", "same-second ambiguity, duplicate work",
     case_same_second_duplicate, lambda r: r["verdict"] == "unresolved" and finding(r, "duplicate work", "unresolved", earlier=11, later=12)),
    ("an older-head cancel passes when a later force-push returns to that head", "force-push away and back",
     case_force_push_back, lambda r: r["verdict"] == "pass" and len(r["requests"]) == 2 and all(q["verdict"] == "pass" for q in r["requests"])),
    ("an accepted request that names a run at the then-current head fails", "force-push away and back, current head",
     lambda: case_force_push_back(current=True), lambda r: finding(r, "request", "fail", target=10, at=at(321)) and not finding(r, "request", "fail", at=at(120))),
    ("a request the activity records do not reach is unresolved", "incomplete activity",
     case_incomplete_activity, lambda r: r["verdict"] == "unresolved" and finding(r, "request", "unresolved", target=11)),
    ("a cancelled workflow_dispatch run is neither a safety failure nor an unattributed cancel", "unrelated cancelled dispatch",
     case_cancelled_dispatch, lambda r: r["verdict"] == "pass" and all(entry["run"] != 20 for entry in r["unattributed"])),
    ("a second run's work after a close cancelled the earlier attempt passes", "reopen after close",
     case_reopen_after_close, lambda r: r["verdict"] == "pass" and r["duplicate work"][0]["verdict"] == "pass"),
    ("a second run's work after the earlier attempt ended success fails", "duplicate work",
     case_second_run_after_success, lambda r: finding(r, "duplicate work", "fail", earlier=11, later=12)),
    ("a later re-run of the earlier run cannot replace the attempt begun at the later changes read", "duplicate work, re-run",
     case_rerun_cannot_replace, lambda r: finding(r, "duplicate work", "fail", earlier=11, later=12)),
    ("a second run's work beside the warning of a refused same-head read passes", "duplicate work, refused read",
     lambda: case_second_run_after_success(warned=True), lambda r: r["verdict"] == "pass"),
    ("a request answered already ended whose target outlived the step fails", "refused request, outlived",
     case_refused_request_outlived, lambda r: finding(r, "pair", "fail", run=12, target=11)),
]


def self_test():
    failed = 0
    for name, negative, build, holds in CASES:
        report = Audit(build().raw()).run()
        try:
            ok = bool(holds(report))
        except (KeyError, IndexError, TypeError) as error:
            ok = False
            report["error"] = repr(error)
        print(f"  {'PASS' if ok else 'FAIL'}: {name} ({negative})")
        if not ok:
            failed += 1
            print("    its report: " + json.dumps({k: report.get(k) for k in ("verdict", "failures", "unresolved", "error")}, sort_keys=True))
    print(f"Results: {len(CASES) - failed} passed, {failed} failed")
    return 1 if failed else 0


def main(argv):
    parser = argparse.ArgumentParser(description=__doc__.split("\n\n")[0], formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--repo")
    parser.add_argument("--start")
    parser.add_argument("--end")
    parser.add_argument("--out")
    parser.add_argument("--recount", metavar="RAW")
    parser.add_argument("--self-test", action="store_true")
    args = parser.parse_args(argv)
    if args.self_test:
        if any((args.repo, args.start, args.end, args.out, args.recount)):
            parser.error("--self-test takes no other argument")
        return self_test()
    if args.recount:
        if not args.out or any((args.repo, args.start, args.end)):
            parser.error("--recount takes RAW and --out alone")
        return write_report(Audit(Raw.directory(args.recount)).run(), args.out)
    if not all((args.repo, args.start, args.end, args.out)):
        parser.error("the live read takes --repo, --start, --end and --out")
    for value in (args.start, args.end):
        if not re.fullmatch(r"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ", value):
            parser.error(f"{value} is no RFC 3339 UTC time")
    return read_live(args.repo, args.start, args.end, args.out)


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
