#!/usr/bin/env python3
"""Test stand-in helpers for `.github/scripts/ci-ok-merge-group.test.sh`.

Currently implements the as-of jobs-listing transform used to serve captured GitHub
Actions run listings as of a fake clock time `t`:
- A job is listed once `created_at <= t`.
- At and after `completed_at` (`completed_at <= t`): the captured job object whole.
- Before `started_at` (or with no runner assigned yet): `status: "queued"`,
  `started_at == created_at`, `completed_at`/`conclusion`/`runner_*` null, and `steps: []`,
  matching the live capture `testdata/ci-ok-merge-group/jobsroute-47373433991.json`.
- From `started_at` to before `completed_at` (with a runner): `status: "in_progress"`,
  `conclusion: null`, `completed_at: null`, runner fields preserved, and each step
  `completed`, `in_progress`, or `pending` as of `t`, matching
  `testdata/ci-ok-merge-group/jobsroute-47370278761.json`.

A later task adds the local HTTP stand-in GitHub server to this file, using `listing_as_of`
to answer the jobs route as of the test's fake clock. The replacement script
(`ci-ok-replace.sh`) is owned by the merge-group replacement work and is not yet on main.

CLI:
  python3 .github/scripts/ci-ok-merge-group-stand-in.py as-of <jobs json> <iso-or-epoch>

Reads: a captured jobs JSON array (or `{jobs: [...]}` jobs-route page).
Writes: the filtered/transformed JSON array of jobs as of `<iso-or-epoch>` to stdout.
Read by `.github/scripts/ci-ok-merge-group.test.sh`.
"""

from __future__ import annotations

import copy
import datetime as dt
import json
import sys
from typing import Any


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


def main(argv: list[str]) -> int:
    if len(argv) == 4 and argv[1] == "as-of":
        with open(argv[2], "r", encoding="utf-8") as fh:
            data = json.load(fh)
        shaped = listing_as_of(data, argv[3])
        json.dump(shaped, sys.stdout, separators=(",", ":"))
        sys.stdout.write("\n")
        return 0
    sys.stderr.write(
        "usage: ci-ok-merge-group-stand-in.py as-of <jobs json> <iso-or-epoch>\n"
    )
    return 2


if __name__ == "__main__":
    raise SystemExit(main(sys.argv))
