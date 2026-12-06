#!/usr/bin/env python3
"""Inventory, limit checking, fetch mapping, bun-install audit, retry audit, and the Actions API reading for CI
workflows.

The inventories:
  list [--json]            Every step of every file under .github/workflows with one disposition
                           (`in:<rule>`, `out:<rule>`, or `work`), its own limit (or command bound),
                           and its job's limit across matrix legs (360 where none; `unresolved` where
                           an expression cannot be resolved).
  check [--limits <tsv>]   Refuses any `in` step with no timeout-minutes of its own (a command's bound
                           is none), an `unresolved` limit, a limit not at least 1 minute below the
                           smallest applicable job limit, or a bounded step whose limit is below
                           `max(2, ceil(bound_seconds / 60))`. With `--limits`, also refuses any `in`
                           step missing from `<tsv>` or whose limit differs from `<tsv>`'s computed
                           value.
  fetches                  Every line matching NETWORK_CLIENTS in workflow steps, actions, and reached
                           scripts, mapped to one disposition (`read:*`, `write:*`, `no-network:*`,
                           `no-fetch:*`). Fails on any unmapped line.
  bun-installs             Every `bun install` in .github and in scripts (`scripts/`,
                           `packages/*/scripts/`), classed as `wrapped-frozen`, `lockfile-only`,
                           `not-hosted`, or `unwrapped-frozen` (fails).
  retries                  Every retry construct in .github/workflows, .github/actions (their action
                           files and scripts), .github/scripts and every script a step reaches, with
                           the command it repeats. Fails when that command runs a test (`bun test`,
                           `go test`, `playwright test`, `*.test.sh`, `vitest` outside a path or a
                           package name, the `harness-pool.sh` script, or `gotestsum` where a command starts,
                           also after `timeout`, `env`, `nice`, `xargs` or `time`, through `bunx` or
                           `npx` or not). A loop of any counter, or none (a shell `for`, `while` or
                           `until` where a command can start: at its line's start or after `&&`,
                           `||`, `;`, `|`, `&`, `(`, `{`, `then`, `do` or `else` on it, and in a
                           `bash -c` or `sh -c` script, never in another quoted string or a comment;
                           a Python `for` or `while`), repeats a test when its condition runs one, or
                           its body runs one and then breaks or continues; a `for attempt` loop is
                           listed whatever it repeats.

The reading:
  read --end <T0> --days <n> --cache <dir> [--files <file>...] [--runs <file>]
      Reads GitHub's Actions API for the runs created in [T0 - n days, T0): `gh api -i` for REST and
      `gh api -i graphql` for GraphQL, never more than 4 calls at once. It keeps each answer verbatim
      in <dir>, so a second run with the same arguments makes no call.
    Files: each file under .github/workflows of the working tree that holds an `in` step by `list`,
      or each file `--files` names (the 30-day read of a few files), and each workflow that calls
      one of them, through every level. A file whose only event is workflow_call has no runs of its
      own: its jobs run in its callers' runs, and only the files with an event of their own are listed.
    Runs: `actions/workflows/<file>/runs?created=<a>..<b>&per_page=100&page=<n>`, every event and
      every page, the window cut into slices halved until each slice's total_count is below 1,000
      (a list pages no further than 1,000 runs, and total_count stops at 2,500). A run is kept when
      its created_at is in the window and its conclusion is not skipped, and, with --runs, its id
      is one of the ids that file names, one a line: the runs whose revision holds a step that a
      later merge added, so that a reading of them needs no read of every run of their callers.
    Steps: GraphQL `nodes(ids:)` over the kept runs' node ids, the runs of every file together, in
      two queries a run. First each run's check-run count, `checkRuns(first: 1, filterBy:
      {checkType: ALL}) { totalCount }`, 100 runs a query (1 point). Then its check runs,
      `checkRuns(first: <count>, filterBy: {checkType: ALL})`, each with `steps(first: 100)`, the
      runs batched by count: at most 15 runs and 50 check runs a query, or one run of more in pages
      of up to 100, since GitHub answers a query that runs past 10 s with a 502 (about 0.2 s a run
      and 0.06 s a check run). A query costs about runs x (1 + count) / 100 points,
      at least 1, and stays far below GitHub's 500,000 nodes. Each further page of a run's check
      runs, in pages of its first page's size, and of a check run's steps is read, 15 pages a query.
      Each run is read once.
    Definitions: the `.github/workflows` tree entries at each kept run's revision, 50 revisions a
      query, then each distinct blob once by its oid, 25 blobs a query (1 point each): the run's file
      and each file it calls, through every level, and .github/e2e-scripts.json at each revision of
      an e2e.yaml run. A run's revision is the commit whose files it ran: the one sha its run
      object's `referenced_workflows` name, a pull_request run's merge commit (refs/pull/<n>/merge),
      else its head_sha (run_revision). A revision GitHub no longer serves is gone, never replaced.
    Budgets: the REST core budget and the GraphQL budget are shared with every Legion implementer
      and merger. Before each call, while that budget is below half of its limit (both read from the
      answers' X-RateLimit headers or the query's rateLimit, never a constant), `read` waits until it
      resets, logs the wait with the reset time, and goes on; it never exits for a budget. A
      secondary rate limit waits for its Retry-After (60 s when it names none).
    Failures: a call refused with a 5xx, a timeout (300 s) or a dropped connection is tried 6
      times, after waits of 10, 20, 40, 80 and 160 s, each logged. Before that, a GraphQL query of
      several runs, pages, heads or blobs is tried once and then read again as two halves, and a run
      read alone in pages halved down to 25 check runs. A call refused with a 4xx that is no rate
      limit is recorded and not tried again in that run. A page left unread marks its file unread in
      state.json, never as zero runs; `read` exits 1 while any file is unread, and a later run with
      the same arguments asks only for what the cache does not hold.
    Output: one line per file and per hundred runs read, each with the calls made, the calls
      answered from the cache, the GraphQL points spent and the budgets left; then a summary of the
      same counts, the runs, check runs and steps read, and per file the runs listed, skipped, kept,
      read and gone.

  The cache, `read --cache <dir>` (under $TMPDIR, as $TMPDIR/step-limits-<T0>; never committed):
    answers/<sha256>.json  One answer's body, verbatim as GitHub gave it, named by the SHA-256 of its
                           request: "rest\\n<path>" for REST, "graphql\\n<query>\\n<variables as JSON
                           with sorted keys>" for GraphQL. A refused or unanswered call keeps none.
    answers/<sha256>.log   A job's log, which `limits` reads for a continue-on-error step (below),
                           named by the SHA-256 of "rest\\n<its path>" (journal kind log).
    journal.jsonl          One line per answer kept: {"answer": "answers/<sha256>.json", "kind": runs,
                           count, steps, steps-more, tree, blob or log, "request": the path, or the
                           query and its variables, and the subject: "file", "created" and "page" of
                           a runs page; "runs", the run ids in the order of the query's node ids
                           (of a steps-more query, the runs its pages belong to); "heads"; "blobs";
                           "job"}. What a batch holds depends on what was read before it, so
                           `read` finds a run's count and steps answers, a head's tree answer, a
                           blob's answer, and a further page (by its node id and cursor, aliased
                           c<n> with variables n<n> and a<n>) through the journal; a runs page is
                           found by its hash.
    state.json             {"readings": {"end=<T0> days=<n> files=<names or in-step>": ...}}, one
                           reading per argument set, rewritten at the end of each run: "start",
                           "end", "days", "status" (read or unread); "files": each file's "role"
                           (top-level or called), "calls", "called_by", "runs_through", "status"
                           and its "unread" reasons, and the runs "listed", "skipped", "kept",
                           "read", "gone", with their "check_runs" and "steps"; "runs": each kept
                           run by id, its listing fields (node_id, file, event, status,
                           conclusion, created_at, run_attempt, head_sha, revision) and "steps"
                           (read, gone or unread); "heads": per revision the "workflows" its runs
                           reach (name to blob oid), "e2e_scripts", "missing" (named but not in
                           the tree), "gone"; "blobs": each blob oid to the answer file that
                           holds its text, at data.repository.b<oid>.text.

What a reading's cache gives, read from the cache alone (but for job logs):
  The join: each run of a reading whose steps were read, each of its check runs resolved by name
      to its leaf job in the files of the run's revision: one " / " for each workflow call, followed
      through the calling job of each file; the leg is the matrix entry whose rendering of the
      job's name (its `name:`, or the job id and the leg's values in brackets) is the name's last
      part. A re-run's copies of a job (one name, started_at and completed_at) count once. The
      runner's own steps (Set up job, Initialize containers, Pre …, Post …, Stop containers,
      Complete job) are left out, and the others are paired in order with the leaf job's steps,
      each pair agreeing by display name (each ${{ … }} as any text); a pair that disagrees is an
      unmatched record, printed and counted, and never read as "no successful run". A step's key
      at a revision is its key at the head where the head has that key, else the ALIASES row's,
      found by its identity or, for a named step whose commands changed, by its display name;
      a frozen install whose key the head lacks then is the head's step whose key differs from
      it in the B of `install-frozen-bun.sh <B>` alone, so a new B makes no new step.
      A successful run is a step whose conclusion is success, in a job of any conclusion; for a
      step that continues on error at that revision, its job's log decides: its samples are read
      longest first until one is kept, and one is kept when the log holds no ##[error] line from
      the step's started_at to a second past its completed_at; a log GitHub does not give makes the
      sample unknown and unused.
  limits --end <T0> --cache <dir> [--days 7] [--cache-30 <dir>] [--files <file>...] [--runs <file>]
      Each `in` step's limit at the head (the working tree), as `check --limits` reads it (below),
      from the reading `read --end <T0> --days <n>` kept in <dir>: min(job - 1, max(2, ceil(1.5 x
      longest / 60))) minutes over every leg it ran on, the job's limit its smallest applicable.
      A step with no successful run takes, in order: its file's 30-day reading (any reading in
      --cache-30, by default --cache, that `read --end <T0> --days 30 --files …` kept), its
      kind's longest in STEP_KINDS, the longest run of its action or command in any file of those
      readings, or 5 minutes. A step that bounds its own attempts (BOUNDS) takes ceil(bound / 60),
      or ceil((bound + 1.5 x longest) / 60) where it does other work too, at least 2; where that
      does not fit below the job's limit less 1, smaller bounds down to the least of its BOUNDS row,
      since no job's limit rises; below that least the step is named for the architect. A step
      that runs its window once per item takes one window per item: pull-test-images 120 s for
      each image its consts and images inputs name, a registry read 120 s for each read its
      script or its loop makes. A step that runs install-frozen-bun.sh takes the bound
      2 x (B + 5) + 10 s of its site's B, the
      larger of 90 s and 1.5 times the nearest-rank 99th percentile of the site's successful
      installs in the 7-day reading (each through ALIASES), rounded up to 5 s, or 90 s where it
      has none; FROZEN_BUN_KEPT's two sites keep a fixed B. A continue-on-error install's sample
      counts when its log keeps it, those logs read longest first down to the 99th percentile.
      Three kinds of step with no successful run in the 7 days read no 30 days, which could give
      them none: a second path (its `if:` a guard's `cut == 'true'`), which runs only after a cut;
      a step of a file the reading's revisions hold that none of them holds (new); and one whose
      log showed a failure in each run the API called a success. Each takes ceil(bound / 60) where
      it bounds its attempts (its bounds alone: the other work needs a run), else the step-kind
      rule, and is named by its kind.
      After the rows, `#` lines: the B of each frozen install's site (`# frozen-bun B`), with its
      99th percentile, its installs and how many of them took longer than B; the named steps
      (clamped, 30-day, step-kind, same-command, 5-minute, after-a-cut, new-step, dropped-by-logs,
      bounded), each log sample dropped or unknown, each identity with runs but no head step in a
      job whose steps have none (the rows ALIASES may lack), each unread file, the 30-day read each
      file needs, the unmatched records, unresolved jobs and refused runs of each reading, and the
      counts. A row is `unread`, `pending` (its 30-day read) or `unmatched` (a step with no
      successful run that unmatched records of any reading name, a frozen install's included, but
      for those three kinds) until it can be computed, and limits exits 1 while any is, or while
      any file of the reading is unread; 2 where the cache holds no such reading.
      With --files, from the reading `read --end <T0> --days <n> --files <file>...` kept in <dir>,
      and a row for each `in` step of those files alone, each by its path's file name as read takes
      it: a step a later merge adds after the tree a reading sized takes its row from a reading of
      its files in the same window, and rebound --add puts that row into the TSV. Every other part
      is as above for those rows: the `#` lines of steps and the counts cover the rows written, and
      the join's (unmatched records, unresolved jobs, refused runs) the runs of that reading.
      With --runs, from the reading `read --runs` kept with the same file of run ids.
  rebound --limits <tsv> [--add <tsv>]
      The TSV `limits` wrote, again under the BOUNDS of the head: each row of an `in` step keeps
      what the reading gave it (its samples and longest run, its fallback and kind of no
      successful run, the B of its frozen install's site), takes its job's limit from the head as
      `limits` resolves it (the smallest of the legs the step runs on), not the TSV's job_limit,
      and takes its bound and its limit anew by the functions `limits` sizes it with, so a change
      of a bound or of a job's limit needs no new reading. The `#` lines of the reading are kept,
      and the named steps and the counts are written anew. It exits 2, naming the step, where
      neither the TSV nor --add holds a row of an `in` step, where the head leaves the step's job
      limit unresolved (no ceiling then sizes it), where a frozen install's B would move (the
      count of its installs over B is the reading's), or where a row with no successful run that
      does not run its bounded command alone has a fallback that names no other work to size it
      by; 1 while a row is `unread`, `pending` or `unmatched`, or a shared mapping does not fit.
      With --add, an `in` step the TSV holds no row of, by its key or as a renamed row, takes the
      row of its key in the --add TSV (as `limits --files` writes one) and is sized as every other
      row, the B of a frozen install's site read from that TSV's `# frozen-bun B` line. A row of
      --add whose key the TSV holds is not used, and no other `#` line of --add is written.
  audit --start <t> --end <t> --cache <dir>
      The reader of c-setup-production: reads the runs of [start, end) as `read --files ci.yaml`
      does (or takes that reading from the cache), and prints each `in` step at the head of the
      files ci.yaml reaches that ran in its merge_group runs, with its runs, its longest and how
      many ran past its limit, then a `#` line for each run past it and for each such step that
      ran in none. It exits 1 where any ran past its limit or a file is unread.

The second paths:
  pairs
      Each step that continues on error and reads a source a second read can read again (this
      repository's checkout, or an artifact of the run by name, through actions/download-artifact or
      dispatch-browser-fetch-artifact.sh), with the next step of its job that reads the same source:
      a line with the first step's display name and limit, the guard between them (the step whose
      `cut` output the second path runs on) with the display name and the minutes it looks for in
      the runner's trace (first-try-cut.sh's two arguments, or its env's FIRST_STEP and
      FIRST_STEP_MINUTES), and the second path's limit. Then each install step of
      ci-job-tool-fallback.yaml and ci-job-tool-fallback-arm.yaml (each `install-*` action or
      setup-bun, from either checkout) with its limit and the later steps that read its outcome.
      It exits 1 on a second path, or a step before it, that runs on the first step's outcome
      rather than on a guard's `cut == 'true'`; on a guard that does not run on the first step's
      `outcome != 'success'`, or whose display name or minutes are not its first step's; on a
      guarded first step whose display name another step of its job has; on a guard in a job with
      a `container:` that does not mount the runner's home read-only at the same path; on a
      first step or second path with no limit of its own, which prints `none`; and on a step that
      holds a timed install to the bound of a limit not the install's own `timeout-minutes`:
      `ci-tools-proof.sh report`'s --limit-minutes, or the env entry <NAME>_LIMIT_MINUTES beside
      the <NAME> that reads the install's outcome in tool-fallback-nowhere-controls.sh's step.

TSV format for `check --limits <tsv>` (written by `limits`):
  Tab-separated, no quoting, with a header row naming at least `key` and `limit_minutes`; a line
  that starts with `#` is a note. `limits` writes LIMITS_COLUMNS: the key, the final limit, the
  step, its identity, its successful runs and the longest one's run, job, step number, seconds
  and leg, the rule and the fallback used, the raw minutes, the rounding, the floor, the clamp,
  the job's limit, a frozen install's B, the arithmetic and a note; `check` reads the first two.
  Each row's `key` is the step's stable identity key from `list`:
    `<workflow_path>::<job_id>::<identity>::<ordinal>`
  where `<identity>` is `id:<step_id>`, else `uses:<uses_without_ref>[|with=<canonical_json>]`,
  else `run:<whitespace_folded_run>`, and `<ordinal>` is 1-based among steps of that job with the
  same identity.
"""

from __future__ import annotations

import argparse
import csv
import functools
import hashlib
import itertools
import json
import math
import os
import re
import shlex
import signal
import subprocess
import sys
import threading
import time
from concurrent.futures import ThreadPoolExecutor
from dataclasses import dataclass, field
from datetime import datetime, timedelta, timezone
from pathlib import Path
from typing import Any, Callable, Iterator, NamedTuple

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parent))

import yaml  # noqa: E402
from workflow_paths import (  # noqa: E402
    HEREDOC_START,
    LANGUAGE_SUFFIXES,
    LOCAL_ACTION,
    YAML_LOADER,
    events,
    expand_reached_scripts,
    find_reached_scripts,
    is_test_script,
    local_action_dir,
    mapping_get,
    one_line,
    repository_scripts,
    shell_lines,
    shell_parts,
)
from ci_images import BUILT, UPSTREAM, row_kind, upstream_go  # noqa: E402

# ---------------------------------------------------------------------------
# The dispositions' rules and the bounded-attempt table (BOUNDS)
# ---------------------------------------------------------------------------

IN_USES: dict[str, str] = {
    "actions/checkout": "actions/checkout",
    "actions/cache": "actions/cache",
    "actions/cache/restore": "actions/cache/restore",
    "actions/download-artifact": "actions/download-artifact",
    "actions/setup-go": "actions/setup-go",
    "actions/setup-node": "actions/setup-node",
    "docker/setup-buildx-action": "docker/setup-buildx-action",
    "github/codeql-action/init": "github/codeql-action/init",
    "oven-sh/setup-bun": "oven-sh/setup-bun",
}

OUT_USES: dict[str, str] = {
    "actions/cache/save": "actions/cache/save",
    "actions/upload-artifact": "actions/upload-artifact",
    "docker/login-action": "docker/login-action",
    "docker/build-push-action": "docker/build-push-action",
}

# Acquisition commands outside comments in shell text (step run:, local action run:, reached scripts).
# Note: `bun install --lockfile-only` is excluded here and classified as `out:run:bun-lockfile-only`.
ACQUISITION_COMMANDS: tuple[tuple[str, re.Pattern[str]], ...] = (
    ("apt-get", re.compile(r"\bapt-get\s+(?:-[^\s]+\s+)*(?:update|install)\b")),
    ("dpkg", re.compile(r"\bdpkg\s+(?:-[^\s]+\s+)*(?:-i|--install)\b")),
    ("bun-install", re.compile(r"\bbun\s+install\b(?!.*--lockfile-only\b)")),
    ("bun-add", re.compile(r"\bbun\s+add\b")),
    ("playwright-install", re.compile(r"\bbunx\s+(?:--[^\s]+\s+)*playwright\s+install\b")),
    ("npm-install", re.compile(r"\bnpm\s+(?:install|ci)\b")),
    ("pip-install", re.compile(r"\b(?:pip3?|python3?\s+-m\s+pip)\s+install\b")),
    ("uv-install", re.compile(r"\buv\s+(?:pip\s+install|sync|tool\s+install)\b")),
    ("go-install", re.compile(r"\bgo\s+install\b")),
    ("go-mod-download", re.compile(r"\bgo\s+mod\s+download\b")),
    ("mise-install", re.compile(r"\bmise\s+install\b")),
)

BUN_LOCKFILE_ONLY_RE = re.compile(r"\bbun\s+install\b[^\n]*--lockfile-only\b")


@dataclass(frozen=True)
class BoundSpec:
    name: str
    bound_seconds: int
    case: str  # "alone" or "other work"
    note: str
    min_seconds: int  # the least bound that keeps a second attempt, which `limits` makes the bound no smaller than
    attempt_bound: int | None = None  # install-frozen-bun.sh's B, the bound `limits` makes smaller when it must
    one_fetch: int | None = None  # the bound of one fetch's attempts, its longest ladder: a step's least

    @property
    def min_minutes(self) -> int:
        return max(2, math.ceil(self.bound_seconds / 60))

    def least_minutes(self, job_minutes: int) -> int:
        """The least limit the step is held to: its bound's minutes; or, where neither its bound nor the least that
        keeps a second attempt fits below its job's limit less 1, one fetch's, at most the job's limit less 1.
        `check` reads no runs, so it reserves room for the other work of a step that does any beside its bounds.
        Its minimum must leave some of the job's remaining time for that work, as bounded_limit requires."""
        room = 60 * (job_minutes - 1)
        fits = self.min_seconds <= room if self.case == "alone" else self.min_seconds < room
        if self.one_fetch is None or fits:
            return self.min_minutes
        return min(job_minutes - 1, max(2, math.ceil(self.one_fetch / 60)))


# ci_tools_curl's ladder: curl 8.14.1 under `--retry 7 --retry-all-errors --retry-max-time 120` started its last
# attempt at about 127 s against a local server that refused at once, so a ladder's new
# attempts take 130 s, then that last attempt runs to the call's `--max-time`.
LADDER_NEW_ATTEMPTS = 130
# ci_tools_curl's window when the step sets no CI_TOOLS_RETRY_WINDOW, and the bounds that variable takes.
RETRY_WINDOW, RETRY_WINDOW_LEAST = 120, 30
# ci_tools_ghcr_token's per-attempt bound where its caller names none, the `--max-time` of the token ladder
# mirror-ci-tools.sh and tool-fallback-package-blobs.sh mint (`.github/scripts/ci-tools.sh#ci_tools_ghcr_token`).
GHCR_TOKEN_MAX_TIME = 60
# The ci_tools_curl ladders one source of a row of .github/ci-tools.yaml takes, each under the row's max_time, by the
# source's word: a ghcr-mirror source three, one after another (`.github/scripts/ci-tools.sh#ci_tools__fetch_ghcr`:
# the pull token ci_tools_ghcr_token mints, the blob request ci_tools__curl_held makes, and the store request that
# blob's redirect names, each a ladder of its own), and every other source one. A primary and a ghcr-mirror second
# source took 508.6 s in a probe of that chain, past the 380 s two ladders would give them, and below the 760 s four
# ladders do.
SOURCE_LADDERS = {"ghcr-mirror": 3}


def ladder(max_time: int, window: int = RETRY_WINDOW) -> int:
    """The seconds of one ci_tools_curl ladder: new attempts for the window (CI_TOOLS_RETRY_WINDOW, 120 s by
    default) and the 10 s past it in which curl still starts the last one, then that attempt's `--max-time`."""
    return window + LADDER_NEW_ATTEMPTS - RETRY_WINDOW + max_time


def _ladders(*max_times: int, window: int = RETRY_WINDOW) -> int:
    """The seconds of ci_tools_curl ladders, one for each `--max-time` given, each under `window`."""
    return sum(ladder(t, window) for t in max_times)


def _second_attempts(*max_times: int) -> int:
    """The least of those ladders that keeps a second attempt: each one attempt of its max-time, and a second."""
    return sum(2 * t for t in max_times)


def step_window(env: Any) -> int | None:
    """The CI_TOOLS_RETRY_WINDOW a step's `env:` sets, where it is a whole number of seconds ci_tools_curl takes;
    None for a step that sets none, or one ci_tools_curl would refuse."""
    value = env.get("CI_TOOLS_RETRY_WINDOW") if isinstance(env, dict) else None
    window = _parse_int(value) if value is not None and not str(value).startswith("0") else None
    return window if window is not None and RETRY_WINDOW_LEAST <= window <= RETRY_WINDOW else None


@functools.cache
def _tool_rows(root: Path) -> dict[str, dict[str, Any]]:
    """The rows of root's .github/ci-tools.yaml, by name."""
    doc = _load_yaml_file(root / ".github/ci-tools.yaml")
    tools = doc.get("tools") if isinstance(doc, dict) else None
    return {str(row["name"]): row for row in tools or [] if isinstance(row, dict) and row.get("name")}


def row_ladders(root: Path, row: str, how: str = "fetch") -> tuple[int, ...]:
    """The `--max-time` of each ci_tools_curl ladder a fetch of a row of root's .github/ci-tools.yaml can take, each
    its row's max_time: ci_tools_fetch (`fetch`) tries the row's primary, one ladder, where the row names one, then its
    second source's SOURCE_LADDERS; ci_tools_fetch_fallback (`fallback`) the second source alone;
    ci_tools_fetch_primary (`primary`) the primary alone. ValueError where that file holds no such row."""
    tool = _tool_rows(root).get(row)
    if tool is None:
        raise ValueError(f"it fetches the row {row} of .github/ci-tools.yaml, whose max_time and sources size its "
                         f"ladders, and that file of the tree holds no such row")
    max_time = int(tool["max_time"])
    primary = (max_time,) if tool.get("primary") and how != "fallback" else ()
    if how == "primary":
        return primary
    return primary + (max_time,) * SOURCE_LADDERS.get(str(tool.get("second_source")), 1)


def fetch_ladders(root: Path, *fetches: tuple[tuple[str, ...], str], window: int = RETRY_WINDOW) -> tuple[int, ...]:
    """The ladders of a step's fetches, each the rows it may fetch (an action picks one by the runner's architecture)
    and how (row_ladders): of each fetch, its row's whose ladders take longest under `window` (_ladders), so a row of
    more ladders is not passed over for one whose max_times sum to more."""
    def longest(rows: tuple[str, ...], how: str) -> tuple[int, ...]:
        return max((row_ladders(root, row, how) for row in rows), key=lambda times: _ladders(*times, window=window))

    return tuple(t for rows, how in fetches for t in longest(rows, how))


def _arch(row: str) -> tuple[str, str]:
    """A row of .github/ci-tools.yaml and its `-aarch64` twin, which an action fetches on an arm64 runner."""
    return row, f"{row}-aarch64"


def _fetch_action(what: str, *fetches: tuple[tuple[str, ...], str]) -> dict[str, Any]:
    """The row of an action that fetches rows of .github/ci-tools.yaml through ci_tools_fetch alone."""
    return {"kind": "action", "fetches": fetches, "case": "other work",
            "note": f"{what}: its ci_tools_fetch ladders + the unpack"}


# BOUNDS: each action or command that bounds its own attempts, and its case: "alone" where the step runs it and
# nothing else, "other work" where the step does more. Each entry gives its bound in seconds and the least bound
# that keeps a second attempt in one of three ways: explicitly, as bound_seconds and min_seconds; as "fetches", the
# rows of .github/ci-tools.yaml its step may fetch, from whose sources and max_time fetch_ladders derives its
# ladders; or by neither, where its _READ_LADDERS reader reads its ladders from a file of the tree it sizes. An
# explicit entry may also name the `--max-time` of each ci_tools_curl ladder it takes as "ladders". match_bound sizes
# a derived entry from its ladders, takes any entry's ladders under the CI_TOOLS_RETRY_WINDOW its step sets, and the
# longest of them as one fetch's bound. install-frozen-bun.sh gives a formula of its B instead, and
# ci-ok-hold.sh's bound is read from its step's env (hold_bound). A row of "window" gives one item's window instead,
# which match_bound takes once for each item its step runs it for (pull_images, _STEP_READ_COUNTS,
# _SCRIPT_READ_COUNTS).
BOUNDS: dict[str, dict[str, Any]] = {
    "install-frozen-bun.sh": {
        "kind": "command",
        "case": "alone",
        "formula": lambda b: 2 * (b + 5) + 10,
        # 90 s is the B throttled controls proved: an install of 88.5 s passed in one attempt, and a stalled
        # first attempt was cut and the second passed.
        "min_attempt_bound": 90,
        "note": "#6900's install-frozen-bun.sh <B>: 2 attempts * (B + 5 s kill grace) + 10 s wrapper",
    },
    # install-noble-packages.sh zsh: two packages for the runner's architecture (zsh-common, zsh), each from up to two
    # sources (the cloud mirror of Ubuntu's pool, then Ubuntu's own), each source on ci_tools_curl's whole ladder with
    # 10 s per attempt. A package that one source stalls on is asked of the other, and the source that served it is
    # asked first for the next, so a source that serves one package and stalls on the next costs every package both
    # ladders: 2 packages x 2 sources.
    "install-zsh": {
        "kind": "action",
        "bound_seconds": _ladders(10, 10, 10, 10),
        "ladders": (10, 10, 10, 10),
        "min_seconds": _second_attempts(10, 10, 10, 10),
        "case": "other work",
        "note": ("install-noble-packages.sh zsh (ci_tools_curl): 2 packages x 2 sources x (130 s of new attempts + "
                 "10 s last attempt) + dpkg"),
    },
    "install-omp": {
        "kind": "action",
        "bound_seconds": _ladders(60),
        "ladders": (60,),
        "min_seconds": _second_attempts(60),
        "case": "other work",
        "note": "install-omp.sh (ci_tools_curl): 130 s of new attempts + 60 s last attempt + sha256/tar unpack",
    },
    # install-noble-packages.sh tmux: three packages for the runner's architecture (libevent-core, libutempter0, tmux),
    # each from up to two sources as install-zsh's, each source on ci_tools_curl's whole ladder with 10 s per attempt:
    # 3 packages x 2 sources.
    "install-tmux": {
        "kind": "action",
        "bound_seconds": _ladders(10, 10, 10, 10, 10, 10),
        "ladders": (10, 10, 10, 10, 10, 10),
        "min_seconds": _second_attempts(10, 10, 10, 10, 10, 10),
        "case": "other work",
        "note": ("install-noble-packages.sh tmux (ci_tools_curl): 3 packages x 2 sources x (130 s of new attempts + "
                 "10 s last attempt) + dpkg"),
    },
    "install-pgdg-key.sh": {
        "kind": "command",
        "bound_seconds": _ladders(30),
        "ladders": (30,),
        "min_seconds": _second_attempts(30),
        "case": "other work",
        "note": "install-pgdg-key.sh (ci_tools_curl): 130 s of new attempts + 30 s last attempt + sha256/apt",
    },
    "go-install-archive.sh": {
        "kind": "command",
        "bound_seconds": _ladders(15, 45),
        "ladders": (15, 45),
        "min_seconds": _second_attempts(15, 45),
        "case": "other work",
        "note": "go-install-archive.sh (ci_tools_curl): listing (130 + 15 s) + archive (130 + 45 s) + sha256/tar unpack",
    },
    # A registry read and an image's pulls each start new attempts until their 120-s window ends, so a step takes that
    # window for each: its least is its whole bound, one window for each read it makes (_STEP_READ_COUNTS,
    # _SCRIPT_READ_COUNTS) or each image it pulls (pull_images), and where that does not fit, one item's window is one
    # fetch's bound.
    "registry-read": {
        "kind": "command",
        "window": 120,
        "case": "other work",
        "note": "registry read (120 s ladder window) + surrounding step work",
    },
    # pull-test-images.sh pulls an image again after waits of 5, 10, 20, 40, then 40 s while a wait still ends within
    # 120 s of that image's first pull, so its last pull starts before 120 s; it starts that window anew for each image.
    "pull-test-images": {
        "kind": "action",
        "window": 120,
        "case": "other work",
    },
    # build-dispatch-build.sh runs install-frozen-bun.sh 90 in the archive of the commit it builds, beside the
    # build itself; its --resolve builds and installs nothing. 90 s is the proved B, so its least is its bound.
    "build-dispatch-build.sh": {
        "kind": "command",
        "bound_seconds": 2 * (90 + 5) + 10,
        "min_seconds": 2 * (90 + 5) + 10,
        "case": "other work",
        "note": ("build-dispatch-build.sh: install-frozen-bun.sh 90 in the commit's archive, 2 attempts * (90 + 5 s "
                 "kill grace) + 10 s, + the build"),
    },
    # The steps that fetch through ci_tools_fetch (.github/scripts/ci-tools.sh): the ladders of each source a fetch
    # can try (row_ladders), a row's primary and then its second source, or its second source alone where the row
    # names no primary or the step fetches through ci_tools_fetch_fallback, each by the row's own second_source and
    # max_time in .github/ci-tools.yaml (match_bound reads them).
    "install-changie": _fetch_action("install-changie", (_arch("changie"), "fetch")),
    "install-crane": _fetch_action("install-crane", (_arch("crane"), "fetch")),
    "install-docker-plugin": _fetch_action("install-docker-plugin", (("pulumi-docker",), "fetch")),
    "install-elan": _fetch_action("install-elan", (_arch("elan"), "fetch")),
    "install-gotestsum": _fetch_action("install-gotestsum", (_arch("gotestsum"), "fetch")),
    "install-helm": _fetch_action("install-helm", (("helm",), "fetch")),
    "install-pulumi": _fetch_action("install-pulumi", (("pulumi-cli",), "fetch")),
    "install-uv": _fetch_action("install-uv", (("uv",), "fetch")),
    "install-jj": {
        "kind": "action",
        "fetches": ((_arch("mise"), "fetch"), (_arch("jj"), "fallback")),
        "case": "other work",
        "note": ("install-jj: ci_tools_fetch of the mise row + ci_tools_fetch_fallback of the jj row where mise did "
                 "not install it, + mise's own install of jj"),
    },
    "install-model-tools": {
        "kind": "action",
        "fetches": ((_arch("quint"), "fetch"), (_arch("quint-evaluator"), "fetch")),
        "case": "other work",
        "note": "install-model-tools/install.sh: ci_tools_fetch of quint and quint-evaluator, + the unpack",
    },
    "install-model-tools java": {
        "kind": "action",
        "fetches": ((_arch("quint"), "fetch"), (_arch("quint-evaluator"), "fetch"), (_arch("temurin-jre"), "fetch"),
                    (("apalache",), "fetch")),
        "case": "other work",
        "note": ("install-model-tools/install.sh with java: ci_tools_fetch of quint, quint-evaluator, temurin-jre and "
                 "apalache, + the unpack"),
    },
    # setup-bun's first source is oven-sh/setup-bun, an action whose own retry this change leaves as it is: its time
    # is the step's other work, which the reading sizes, and no bound of this repository's.
    "setup-bun": {
        "kind": "action",
        "fetches": ((("bun-linux-x64", "bun-linux-x64-baseline", "bun-linux-aarch64"), "fallback"),),
        "case": "other work",
        "note": ("setup-bun: ci_tools_fetch_fallback of its bun row, + oven-sh/setup-bun's download with its own "
                 "retry and the checks, the other work"),
    },
    # ci-tools-proof.sh stage fetches each row of its STAGED_ROWS (stage_ladders).
    "ci-tools-proof.sh stage": {
        "kind": "command",
        "case": "other work",
        "note": "ci-tools-proof.sh stage: the ladders of each of its STAGED_ROWS, + the packing",
    },
    # The steps below bound their own run by a time of their own, which the 1.5 rule cut: each takes that bound.
    # ci-filters-generate.sh, which ci.yaml's changes job runs alone, stops this tree's generation and the base
    # tree's install and generation within one budget of 300 s, each run killed 15 s after its share ends, and
    # bounds the base's fetch before them at 175 s, killed 5 s later.
    "ci-filters-generate.sh": {
        "kind": "command",
        "bound_seconds": 300 + 15 + 175 + 5,
        "min_seconds": 300 + 15 + 175 + 5,
        "case": "alone",
        "note": ("ci-filters-generate.sh: both trees' work within `.github/scripts/ci-filters-generate.sh#LIMIT`, "
                 "300 s, killed 15 s later, + the base's fetch before it, 175 s, killed 5 s later"),
    },
    # ci-ok-hold.sh, which ci.yaml's ci-ok job runs alone, holds until its group is CI_OK_HOLD_AGE_SECONDS old
    # (its step's env), then pauses once more and reads once more: its bound is that age, its pause and its last
    # read's ladder, and the margin gh-read.sh keeps before the step's limit, inside which that read must end whole
    # (hold_bound reads the age and the pause from the step's env).
    "ci-ok-hold.sh": {
        "kind": "command",
        "case": "alone",
        "note": ("ci-ok-hold.sh: `.github/workflows/ci.yaml#CI_OK_HOLD_AGE_SECONDS` from the run's creation, + "
                 "the last pause, `.github/scripts/ci-ok-hold.sh#CI_OK_HOLD_POLL_SECONDS`, + the last read, "
                 "`.github/scripts/gh-read.sh#GH_READ_WINDOW` of new attempts and one under `timeout 30`, + "
                 "`.github/scripts/gh-read.sh#GH_WAIT_MARGIN`, which its deadline keeps before the step's limit"),
    },
    # forced-order.sh runs go test -timeout 10m, at whose end the test binary prints its goroutine dump and exits; go
    # test signals a binary still running a minute later and kills it a minute after that (cmd/go's testKillTimeout
    # and testWaitDelay, which a 10-minute timeout makes a minute each). The module download and the compiles before
    # it are the step's other work.
    "forced-order.sh": {
        "kind": "command",
        "bound_seconds": 600 + 60 + 60,
        "min_seconds": 600 + 60 + 60,
        "case": "other work",
        "note": ("forced-order.sh: `packages/envoy/scripts/forced-order.sh#GO_TEST_TIMEOUT`, go test's 10-minute "
                 "-timeout, + go test's minute before it signals the test binary and its minute before it kills it, "
                 "+ the module download and the compiles"),
    },
    # dispatch-browser-fetch-artifact.sh reads the run's artifact list through url-fetch.sh's ci_tools__curl_held, a
    # ladder with a last attempt of 30 s, before its reads of the archive, whose attempts a speed limit and not a time
    # ends.
    "dispatch-browser-fetch-artifact.sh": {
        "kind": "command",
        "bound_seconds": ladder(30),
        "min_seconds": _second_attempts(30),
        "case": "other work",
        "note": ("dispatch-browser-fetch-artifact.sh: "
                 "`.github/scripts/dispatch-browser-fetch-artifact.sh#fetch_list`, 130 s of new attempts + 30 s "
                 "last attempt, + the archive's reads and the unzip"),
    },
    # release-push.sh's release, release-section and push-tag run its leak guard, whose first run in a job fetches
    # the scanner through url-fetch.sh's ci_tools_curl, a ladder with a last attempt of 120 s.
    "release-push.sh leak guard": {
        "kind": "command",
        "bound_seconds": ladder(120),
        "min_seconds": _second_attempts(120),
        "case": "other work",
        "note": ("release-push.sh leak guard: `.github/scripts/release-push.sh#leak_engine_fetch`, 130 s of new "
                 "attempts + 120 s last attempt, + the scan and the write"),
    },
    # tool-fallback-package-blobs.sh mints the package's pull token (ci_tools_ghcr_token, one ladder of its own
    # bound) before its reads of each mirrored row's blob, HEADs that are no ladder.
    "tool-fallback-package-blobs.sh": {
        "kind": "command",
        "bound_seconds": _ladders(GHCR_TOKEN_MAX_TIME),
        "ladders": (GHCR_TOKEN_MAX_TIME,),
        "min_seconds": _second_attempts(GHCR_TOKEN_MAX_TIME),
        "case": "other work",
        "note": ("tool-fallback-package-blobs.sh: `.github/scripts/ci-tools.sh#ci_tools_ghcr_token`, + the blob "
                 "reads"),
    },
    # mirror-ci-tools.sh mints its pull,push token, then fetches the primary of each ghcr-mirror row of
    # .github/ci-tools.yaml the package lacks, one ladder each (mirror_ladders).
    "mirror-ci-tools.sh": {
        "kind": "command",
        "case": "other work",
        "note": ("mirror-ci-tools.sh: `.github/scripts/ci-tools.sh#ci_tools_ghcr_token` and "
                 "`.github/scripts/mirror-ci-tools.sh#ci_tools_curl` of each ghcr-mirror row, + the registry reads "
                 "and pushes"),
    },
}

# The B of each frozen install's attempt, which `limits` reads from each site's own installs (frozen_bun_b), but at
# these two sites, whose B stays whatever the reading gives: 90 s at claude-envoy, the B its throttled controls
# proved, and 105 s at the dashboard build (.github/ci-notes/step-limits.md#the-steps-that-run-their-bounded-command-alone).
FROZEN_BUN_KEPT: dict[tuple[str, str], int] = {
    ("ci-job-claude-envoy.yaml", "claude-envoy"): 90,
    ("dispatch-browser.yaml", "dashboard"): 105,
}
# The B in a frozen install's run text, which makes no new step: an install whose B changed is its site's step at the
# head (HeadSteps).
_FROZEN_B_RE = re.compile(r"(\binstall-frozen-bun\.sh[\"']?\s+)\d+\b")

_INSTALL_FROZEN_BUN_CMD_RE = re.compile(
    r"^\s*(?:\./)?(?:\$\{\{[^}]*\}\}/|\$GITHUB_WORKSPACE/)?\.github/scripts/install-frozen-bun\.sh\s+(\d+)(?:\s.*)?$"
)
_INSTALL_FROZEN_BUN_ANY_RE = re.compile(r"\binstall-frozen-bun\.sh\s+(\d+)\b")
# A call of the wrapper by any path, quoted or not, its seconds a number or a variable
# (ci-filters-generate.sh's base-tree install, build-dispatch-build.sh, scripts/e2e/lib/live-rig.sh).
_INSTALL_FROZEN_BUN_CALL_RE = re.compile(r"\binstall-frozen-bun\.sh[\"']?\s+\S")
# The reads a step's own loop attempts, each attempt writing the error file that loop reads before it tries again.
_ATTEMPT_READS = (r"\bskopeo\s+inspect\s+--raw\b[^\n]*inspect\.err"
                  r"|\bdocker\s+buildx\s+imagetools\s+inspect\b[^\n]*inspect\.err")
_ATTEMPT_READ_RE = re.compile(_ATTEMPT_READS)
_REGISTRY_READ_CMD_RE = re.compile(
    r"\bregistry_read\b"
    r"|release-push\.sh[\"']?\s+registry-read\b"
    rf"|{_ATTEMPT_READS}"
    r"|\bmirror-ci-images\.sh\b"
    r"|\bcheck-ci-images\.sh\s+package\b"
)
# The BOUNDS rows of commands a step's run: text names, in the order they are tried.
_BOUND_COMMANDS: tuple[tuple[str, re.Pattern[str]], ...] = (
    ("install-omp", re.compile(r"\binstall-omp\.sh\b")),
    ("install-pgdg-key.sh", re.compile(r"\binstall-pgdg-key\.sh\b")),
    ("go-install-archive.sh", re.compile(r"\bgo-install-archive\.sh\b")),
    ("registry-read", _REGISTRY_READ_CMD_RE),
    ("build-dispatch-build.sh", re.compile(r"\bbuild-dispatch-build\.sh\b[^\n]*\s--out\b")),
    ("ci-tools-proof.sh stage", re.compile(r"\bci-tools-proof\.sh\s+stage\b")),
    ("ci-filters-generate.sh", re.compile(r"\bci-filters-generate\.sh\b")),
    ("ci-ok-hold.sh", re.compile(r"\bci-ok-hold\.sh\b")),
    ("forced-order.sh", re.compile(r"\bforced-order\.sh\b")),
    ("dispatch-browser-fetch-artifact.sh", re.compile(r"\bdispatch-browser-fetch-artifact\.sh\b")),
    ("release-push.sh leak guard", re.compile(r"\brelease-push\.sh[\"']?\s+(?:release|release-section|push-tag)\b")),
    ("tool-fallback-package-blobs.sh", re.compile(r"\btool-fallback-package-blobs\.sh\b")),
    ("mirror-ci-tools.sh", re.compile(r"\bmirror-ci-tools\.sh\b")),
)
# ci-ok-hold.sh's pause between reads where its step's env sets no CI_OK_HOLD_POLL_SECONDS, and its last read:
# gh_read's window of new attempts and the last one, which `timeout 30` bounds.
HOLD_POLL, HOLD_READ = 30, RETRY_WINDOW + 30
# gh-read.sh's GH_WAIT_MARGIN: gh_read starts no second attempt, and cuts any, past the step's limit less this; a
# call whose first attempt starts past it makes that one attempt alone, bounded at this many seconds.
GH_WAIT_MARGIN = 30


def hold_bound(env: Any) -> BoundSpec | None:
    """ci-ok-hold.sh's bound: the CI_OK_HOLD_AGE_SECONDS its step's `env` sets, its pause (CI_OK_HOLD_POLL_SECONDS,
    HOLD_POLL where the env sets none), its last read (HOLD_READ), and GH_WAIT_MARGIN, so that read ends whole before
    gh_read's deadline. None where the env sets no whole age: the script refuses such a step before it waits."""
    env = env if isinstance(env, dict) else {}
    age = _parse_int(env.get("CI_OK_HOLD_AGE_SECONDS"))
    poll = _parse_int(env.get("CI_OK_HOLD_POLL_SECONDS", HOLD_POLL))
    if age is None or poll is None:
        return None
    bound = age + poll + HOLD_READ + GH_WAIT_MARGIN
    entry = BOUNDS["ci-ok-hold.sh"]
    return BoundSpec(name="ci-ok-hold.sh", bound_seconds=bound, case=entry["case"], min_seconds=bound,
                     note=f"{entry['note']}: {age} + {poll} + {HOLD_READ} + {GH_WAIT_MARGIN} s")


def mirror_ladders(root: Path) -> tuple[int, ...]:
    """mirror-ci-tools.sh's ladders: its token's, of ci_tools_ghcr_token's own bound, then one for each row of root's
    .github/ci-tools.yaml whose second source is ghcr-mirror, of its max_time: a row it fetches where the package lacks
    its copy."""
    return (GHCR_TOKEN_MAX_TIME,) + tuple(int(row["max_time"]) for row in _tool_rows(root).values()
                                          if row.get("second_source") == "ghcr-mirror")


@functools.cache
def stage_ladders(root: Path) -> tuple[int, ...]:
    """`ci-tools-proof.sh stage`'s ladders: each row of the STAGED_ROWS of root's .github/scripts/ci-tools-proof.sh
    through ci_tools_fetch, or through ci_tools_fetch_primary alone where the row names a primary_member, whose
    archive the stage takes that member out of (`.github/scripts/ci-tools-proof.sh#STAGED_ROWS`)."""
    try:
        text = (root / ".github/scripts/ci-tools-proof.sh").read_text(encoding="utf-8")
    except OSError as exc:
        raise ValueError("its stage's ladders are the rows of ci-tools-proof.sh's STAGED_ROWS, and the tree holds no "
                         ".github/scripts/ci-tools-proof.sh") from exc
    staged = re.search(r'^STAGED_ROWS="([^"]*)"$', text, re.MULTILINE)
    if staged is None:
        raise ValueError("ci-tools-proof.sh sets no STAGED_ROWS for its stage's ladders to be read from")
    return fetch_ladders(root, *(((row,), "primary" if _tool_rows(root).get(row, {}).get("primary_member") else "fetch")
                                 for row in staged.group(1).split()))


# The BOUNDS rows whose ladders a file of the tree they size decides: read when a step names them.
_READ_LADDERS: dict[str, Callable[[Path], tuple[int, ...]]] = {
    "mirror-ci-tools.sh": mirror_ladders,
    "ci-tools-proof.sh stage": stage_ladders,
}


class StepPlace(NamedTuple):
    """A step by where it is: its workflow file under the root, its job's id, and its display name."""
    workflow: str
    job: str
    name: str


# The `images:` lines of pull-test-images that are an expression their step resolves only when it runs, by the
# workflow file and the job of the step that names it and that expression, each with the file whose FROM lines it
# stands for at the head. A `steps.` expression names an output of a step of its own job, so the same expression in
# another job stands for whatever that job's step writes. ci-job-envoy-smoke.yaml's step "Read the smoke image's base
# images" writes one line for each line of that Dockerfile whose first word is FROM (dockerfile_froms).
PULL_IMAGES_FROM: dict[tuple[str, str, str], str] = {
    (".github/workflows/ci-job-envoy-smoke.yaml", "envoy-smoke", "steps.base-images.outputs.images"):
        "packages/envoy/docker/Dockerfile",
}


@functools.cache
def dockerfile_froms(root: Path, path: str) -> tuple[str, ...]:
    """The images the step that writes a PULL_IMAGES_FROM expression prints from root's file at `path`, as its awk
    reads that file: the second word of each line whose first word is FROM, each repeat kept, and none for a FROM line
    with no second word, whose empty line pull-test-images.sh skips. Its awk also puts in each ARG's default, which
    changes no count."""
    try:
        text = (root / path).read_text(encoding="utf-8")
    except OSError as exc:
        raise ValueError(f"its images are the FROM lines of {path}, and the tree holds no such file") from exc
    return tuple(words[1] for words in map(str.split, text.splitlines()) if len(words) > 1 and words[0] == "FROM")


def pull_images(root: Path, step: StepPlace | None, inputs: dict[str, Any] | None, each: int) -> tuple[int, str]:
    """The images pull-test-images.sh pulls for a step's `with:` map, each in a window of `each` seconds of its own,
    and the note that names them, counted as the script counts them: each line of its `consts:` that names a file and
    each line of its `images:` that is not blank, a repeat pulled again, and for an `images:` line that is a
    PULL_IMAGES_FROM expression of the step's job, the FROM lines of its file in the tree at `root`
    (dockerfile_froms). ValueError for a line of either that holds any other expression, whose images are known only
    when the step runs."""
    counts = {"consts": 0, "images": 0}
    resolved: list[str] = []
    for key in counts:
        for line in str((inputs or {}).get(key) or "").splitlines():
            if "${{" not in line:
                if line.split():
                    counts[key] += 1
                continue
            expr = _EXPR_RE.match(line.strip())
            path = (PULL_IMAGES_FROM.get((step.workflow, step.job, expr.group(1)))
                    if expr and key == "images" and step is not None else None)
            if path is None:
                raise ValueError(f"pull-test-images: the line {line.strip()!r} of its {key} input holds an expression "
                                 f"no row of PULL_IMAGES_FROM resolves in its job, so how many images it pulls, each "
                                 f"in a {each}-s window of its own, is known only when it runs: add the row of what "
                                 f"it stands for")
            froms = dockerfile_froms(root, path)
            counts[key] += len(froms)
            resolved.append(f"{expr.group(1)} is the {len(froms)} FROM lines of {path}")
    total = sum(counts.values())
    named = f"{counts['consts']} of its consts and {counts['images']} of its images" + (
        f" ({'; '.join(resolved)})" if resolved else "")
    return total, (f"pull-test-images.sh: {total} image{'' if total == 1 else 's'} x {each} s, {named}, each pulled "
                   f"again after waits of 5, 10, 20, 40 s within {each} s of its first pull, + the pulls")


@functools.cache
def _ci_image_rows(root: Path) -> tuple[tuple[str, str], ...]:
    """The kind and the source of each row of root's .github/ci-images.yaml that ci_images.row_kind reads, the one
    reader of a row's kind that mirror-ci-images.sh and check-ci-images.sh share; neither reads the registry for any
    other row. ValueError where that file holds no `images:` list."""
    doc = _load_yaml_file(root / ".github/ci-images.yaml")
    rows = doc.get("images") if isinstance(doc, dict) else None
    if not isinstance(rows, list):
        raise ValueError("its registry reads are counted by the rows of .github/ci-images.yaml, and the tree holds no "
                         "such file with an `images:` list")
    return tuple(kind for kind in map(row_kind, rows) if kind is not None)


def mirror_image_reads(root: Path, each: int) -> tuple[int, str]:
    """mirror-ci-images.sh's registry reads, each in a window of its own (gh-read.sh's registry_read), for the rows of
    root's .github/ci-images.yaml, and the note that counts them: for each row it copies (upstream), the read of its
    tag's digest and the same read again after the copy (--after-write), and for each row whose upstream claims a Go
    (ci_images.upstream_go, the script's claimed_go), the read of its config too (check_go); none for a row this
    repository builds."""
    copied = [source for kind, source in _ci_image_rows(root) if kind == UPSTREAM]
    golang = sum(1 for source in copied if upstream_go(source))
    reads = 2 * len(copied) + golang
    return reads, (f"mirror-ci-images.sh: {reads} registry reads x {each} s, the digest of each of the {len(copied)} "
                   f"rows of .github/ci-images.yaml it copies and that digest again after the copy, and the config of "
                   f"its {golang} library/golang row(s), + the copies")


def package_check_reads(root: Path, each: int) -> tuple[int, str]:
    """`check-ci-images.sh package`'s registry reads, each in a window of its own (its registry_read_py), for the rows
    of root's .github/ci-images.yaml, and the note that counts them: the pull token, the manifest HEAD of each row, and
    the config of each row this repository builds (built), whose label it reads."""
    rows = _ci_image_rows(root)
    built = sum(1 for kind, _ in rows if kind == BUILT)
    reads = 1 + len(rows) + built
    return reads, (f"check-ci-images.sh package: {reads} registry reads x {each} s, the pull token, the manifest HEAD "
                   f"of each of the {len(rows)} rows of .github/ci-images.yaml, and the config of its {built} built "
                   f"row(s)")


def candidate_reads(legs: list[dict[str, Any]] | None, each: int) -> tuple[int, str]:
    """The archives image-candidate.yaml's "Push the candidate" reads back, each in a window of its own, and the note
    that counts them: it refuses unless it holds as many as its job's env LEGS, the `legs` of its matrix row, so the
    largest `legs` of the rows it runs on. ValueError where none of them names a whole number."""
    counts = [n for n in (_parse_int(leg.get("legs")) for leg in legs or []) if n is not None]
    if not counts:
        raise ValueError(f"its run reads back as many archives as its matrix row's legs, each in a {each}-s window of "
                         f"its own, and no row it runs on names a whole number of legs")
    return max(counts), (f"Push the candidate: {max(counts)} archive{'' if max(counts) == 1 else 's'} x {each} s, the "
                         f"largest legs of its job's matrix rows, each read back within {each} s, + the pushes")


# The registry-read steps whose run reads once per item, each read in a window of its own, by the step, each with the
# count of its reads and the note that counts them, from the matrix legs the step runs on and one read's window. The
# count is what the step does, so no rewrite of its shell may change which entry it takes.
_STEP_READ_COUNTS: dict[StepPlace, Callable[[list[dict[str, Any]] | None, int], tuple[int, str]]] = {
    StepPlace(".github/workflows/image-candidate.yaml", "listener", "Push the candidate"): candidate_reads,
}
# The scripts that read once per row of the .github/ci-images.yaml of the tree a step runs them in, by the script,
# whichever step runs it, each with the count of its reads and the note that counts them, from that tree and one
# read's window.
_SCRIPT_READ_COUNTS: tuple[tuple[re.Pattern[str], Callable[[Path, int], tuple[int, str]]], ...] = (
    (re.compile(r"\bmirror-ci-images\.sh\b"), mirror_image_reads),
    (re.compile(r"\bcheck-ci-images\.sh\s+package\b"), package_check_reads),
)


def _shell_commands(text: str) -> list[str]:
    """The commands of shell text, split at each line end, `;`, `&`, `|`, `(` and `)` outside quotes, with no comment:
    a backslash keeps the character after it, a line end too, and a redirection's `>&`, `<&` and `&>` stay whole."""
    commands: list[str] = []
    buf: list[str] = []
    quote: str | None = None
    i = 0
    while i < len(text):
        ch = text[i]
        if quote == "'":
            quote = None if ch == "'" else quote
        elif ch == "\\":
            buf.append(text[i:i + 2])
            i += 2
            continue
        elif quote == '"':
            quote = None if ch == '"' else quote
        elif ch in "'\"":
            quote = ch
        elif ch == "#" and (not buf or buf[-1][-1:].isspace()):
            end = text.find("\n", i)
            i = len(text) if end < 0 else end
            continue
        elif ch in "\n;|()" or (ch == "&" and text[i - 1:i] not in ("<", ">") and text[i + 1:i + 2] != ">"):
            commands.append("".join(buf))
            buf = []
            i += 1
            continue
        buf.append(ch)
        i += 1
    commands.append("".join(buf))
    return [command.strip() for command in commands if command.strip()]


# The words that may come before a command without being it.
_COMMAND_LEADS = frozenset({"do", "done", "then", "else", "elif", "if", "!", "time", "{", "}"})


def _read_loop(text: str) -> str | None:
    """The first loop of a registry-read step's shell text that reads the registry once for each of its items, as the
    text writes its first line: a `for`, `select`, `while` or `until` loop that holds a registry read
    (_REGISTRY_READ_CMD_RE) in its condition or its body, or an `xargs` that runs one. None where it reads in no such
    loop. A `while :` or `while true` loop around a read it attempts itself (_ATTEMPT_READ_RE) is that read's
    attempts, which end within the read's window, so it is no loop of items."""
    loops: list[tuple[str, bool]] = []  # each loop open at a command: its first line, and whether it is attempts
    for command in _shell_commands(text):
        words = command.split()
        while words and words[0] in _COMMAND_LEADS:
            if words.pop(0) == "done" and loops:
                loops.pop()
        if not words:
            continue
        if words[0] in ("for", "select"):
            loops.append((command, False))
            continue
        if words[0] in ("while", "until"):
            loops.append((command, words[0] == "while" and words[1:] in ([":"], ["true"])))
        xargs = re.search(r"\bxargs\b(.*)", command)
        if xargs and _REGISTRY_READ_CMD_RE.search(xargs.group(1)):
            return command
        if _REGISTRY_READ_CMD_RE.search(command):
            attempt = bool(_ATTEMPT_READ_RE.search(command))
            outer = next((first for first, attempts in loops if not (attempts and attempt)), None)
            if outer is not None:
                return outer
    return None


def _frozen_bun_bound(b: int, case: str, note: str = "") -> BoundSpec:
    entry = BOUNDS["install-frozen-bun.sh"]
    return BoundSpec(name=f"install-frozen-bun.sh {b}", bound_seconds=entry["formula"](b), case=case,
                     note=entry["note"] + note, min_seconds=entry["formula"](entry["min_attempt_bound"]),
                     attempt_bound=b)


def match_bound(root: Path, uses: str, run: str, inputs: dict[str, Any] | None = None, env: Any = None,
                legs: list[dict[str, Any]] | None = None, step: StepPlace | None = None) -> BoundSpec | None:
    """The BoundSpec of a step that uses a BOUNDS action (with `inputs`, its `with:` map) or runs a BOUNDS command, in
    the tree at `root`, whose files size it; None for any other step. A row of ladders alone takes them under the
    CI_TOOLS_RETRY_WINDOW `env`, its `env:` map, sets (step_window). A row of a "window" takes it once for each item
    the step runs it for: each image it pulls (pull_images, by `step`, where it is), or each registry read it makes
    (_STEP_READ_COUNTS by `step` and `legs`, the matrix legs it runs on, or _SCRIPT_READ_COUNTS by the script it runs).
    ValueError where those items are known only when the step runs, or where its run reads the registry in a loop
    (_read_loop) and no entry of either counts its reads."""
    m_local = LOCAL_ACTION.match(uses.strip())
    name: str | None = None
    joined = ""
    if m_local:
        name = m_local.group(1)
        if name == "install-model-tools" and str((inputs or {}).get("java", "")).strip().lower() == "true":
            name = "install-model-tools java"
        if BOUNDS.get(name, {}).get("kind") != "action":
            name = None
    elif run:
        lines = shell_lines(run)
        if len(lines) == 1:
            m = _INSTALL_FROZEN_BUN_CMD_RE.match(lines[0])
            if m:
                return _frozen_bun_bound(int(m.group(1)), "alone")
        for line in lines:
            m = _INSTALL_FROZEN_BUN_ANY_RE.search(line)
            if m:
                return _frozen_bun_bound(int(m.group(1)), "other work", " (with other commands in step)")
        joined = "\n".join(lines)
        name = next((n for n, pattern in _BOUND_COMMANDS if pattern.search(joined)), None)
    if name is None:
        return None
    if name == "ci-ok-hold.sh":
        return hold_bound(env)
    entry = BOUNDS[name]
    window = step_window(env) or RETRY_WINDOW
    if name in _READ_LADDERS or "fetches" in entry:
        rows = (_READ_LADDERS[name](root) if name in _READ_LADDERS
                else fetch_ladders(root, *entry["fetches"], window=window))
        entry = {**entry, "ladders": rows, "bound_seconds": _ladders(*rows), "min_seconds": _second_attempts(*rows),
                 "note": f"{entry['note']}: {len(rows)} ci_tools_curl ladders, each 130 s of new attempts and a last "
                         f"attempt of its row's max_time"}
    fetches = entry.get("ladders")
    # One fetch's attempts: the longest of the step's ladders, under its window.
    one_fetch = ladder(max(fetches), window) if fetches else None
    if fetches and window != RETRY_WINDOW:
        return BoundSpec(name=name, bound_seconds=_ladders(*fetches, window=window), case=entry["case"],
                         note=f"{entry['note']}, each ladder's new attempts in a CI_TOOLS_RETRY_WINDOW of {window} s",
                         min_seconds=int(entry["min_seconds"]), one_fetch=one_fetch)
    counted = None
    if name == "registry-read":
        each = int(entry["window"])
        counted = (_STEP_READ_COUNTS[step](legs, each) if step in _STEP_READ_COUNTS
                   else next((count(root, each) for pattern, count in _SCRIPT_READ_COUNTS if pattern.search(joined)),
                             None))
        loop = _read_loop(joined) if counted is None else None
        if loop is not None:
            raise ValueError(f"its run reads the registry once for each item of the loop {one_line(loop)!r}, each read "
                             f"in a {each}-s window of its own, and no row of _STEP_READ_COUNTS counts its items: add "
                             f"the row of this step")
    reads = registry_reads(run) if name == "registry-read" and counted is None else None
    if reads:
        # Reads that name their own window take that, and each attempt its own --bound, so the least of them is
        # the bound itself.
        return BoundSpec(name=name, bound_seconds=sum(reads), case=entry["case"], min_seconds=sum(reads),
                         note=f"{len(reads)} registry read(s), each started within its window "
                              f"({' + '.join(f'{w} s' for w in reads)}) + surrounding step work")
    if "window" in entry:
        each = int(entry["window"])
        if name == "pull-test-images":
            items, note = pull_images(root, step, inputs, each)
        else:
            items, note = counted or (1, entry["note"])
        # Each item keeps a second attempt only in the whole window of its own, so the least bound is all of them;
        # where that does not fit, one item's window is one fetch's bound.
        return BoundSpec(name=name, bound_seconds=items * each, case=entry["case"], note=note,
                         min_seconds=items * each, one_fetch=each)
    return BoundSpec(name=name, bound_seconds=int(entry["bound_seconds"]), case=entry["case"], note=entry["note"],
                     min_seconds=int(entry["min_seconds"]), one_fetch=one_fetch)


_REGISTRY_CALL_RE = re.compile(r"\bregistry_read\b(.*)")
_WINDOW_ARG_RE = re.compile(r"--window\s+(\d+)\b")


def registry_reads(run: str) -> list[int] | None:
    """The window of each registry_read call of a step's run text, where any names one with --window (gh-read.sh's
    gh_read starts no new attempt past it); a call that names none, GH_READ_WINDOW's 120 s. None where no call
    names a window: the row's own bound stands."""
    windows: list[int] = []
    named = False
    for line in shell_lines(run):
        for m in _REGISTRY_CALL_RE.finditer(line):
            w = _WINDOW_ARG_RE.search(m.group(1))
            named = named or w is not None
            windows.append(int(w.group(1)) if w else RETRY_WINDOW)
    return windows if named else None


# ---------------------------------------------------------------------------
# NETWORK_CLIENTS and the fetch classification tables
# ---------------------------------------------------------------------------

NETWORK_CLIENTS: tuple[tuple[str, str], ...] = (
    ("cli-client", r"\b(curl|wget|skopeo|crane|oras|regctl)\b"),
    ("docker-registry", r"\bdocker +(pull|image +pull|buildx +imagetools|manifest)\b"),
    # A run or a create pulls its image where the daemon does not hold it.
    ("docker-run", r"\bdocker +(?:container +)?(?:run|create)\b"),
    ("gh-download", r"\bgh +(release|run) +download\b"),
    ("ci-tools", r"ci_tools_(fetch|curl)"),
    ("git-network", r"\bgit( +(-C|-c) +[^ ]+| +--[a-z-]+(=[^ ]+)?)* +(fetch|clone|ls-remote)\b"),
    ("python-http", r"urlopen|http\.client|\brequests\.(get|post|head|put|request|Session)\b"),
    ("js-fetch", r"\bfetch\("),
    ("action-fetch", r"uses: +actions/(checkout|cache|download-artifact)"),
)

# The clients of NETWORK_CLIENTS as one regex (JS `fetch(` counts in a .ts/.mts/.js/.mjs/.cjs file alone).
NETWORK_CLIENTS_RE = re.compile("|".join(pattern for _, pattern in NETWORK_CLIENTS))

JS_EXTENSIONS = {".ts", ".mts", ".js", ".mjs", ".cjs"}

# Actions that make their own fetches, with the retry each action makes itself.
ACTION_SELF_RETRIES: dict[str, str] = {
    "actions/checkout": "actions/checkout retry-helper.ts: 3 attempts, 10-20 s apart",
    "actions/cache": "actions/cache internal HTTP retry on transient errors",
    "actions/cache/restore": "actions/cache/restore internal HTTP retry on transient errors",
    "actions/download-artifact": "actions/download-artifact @actions/artifact retry on transient errors",
}

# Explicit table of lines in reached files that name a client in a non-fetch context
# (messages, error strings, docstrings, tool-existence checks, stand-in definitions, etc.).
# Each row is (file_path_suffix, regex_on_line, disposition, reason).
# A message naming a client passes ONLY because its row is in this table.
FETCH_EXPLICIT_TABLE: tuple[tuple[str, str, str, str], ...] = (
    # --- The fetch implementations ---
    (".github/scripts/url-fetch.sh", r"^\s*answer=\$\(curl\s+-sSL\s+--retry\b", "read:impl:ci_tools_curl",
     "ci_tools_curl implementation"),
    (".github/scripts/url-fetch.sh", r"^\s*answer=\$\(curl\s+-q\s+-sS\s+--retry\b", "read:impl:ci_tools__curl_held",
     "ci_tools__curl_held implementation"),
    (".github/scripts/ci-tools.sh", r"^\s*curl\s+-q\s+-sS\s+-o\s+/dev/null\s+-D\b", "read:impl:ci_tools_registry_head",
     "ci_tools_registry_head HEAD probe in ci-tools.sh"),
    (".github/scripts/ci-tools.sh", r"^\s*status=\$\(curl\s+-sS\s+--proto\b", "read:impl:ci_tools_registry_head",
     "ci_tools_registry_head redirected HEAD probe in ci-tools.sh"),
    (".github/scripts/pull-test-images.sh", r"^\s*docker\s+pull\b", "read:impl:pull-test-images",
     "pull-test-images.sh retry loop"),
    (".github/scripts/dispatch-browser-fetch-artifact.sh", r"^\s*curl\s+-sS\s+--location\b",
     "read:impl:dispatch-browser-fetch-artifact",
     "dispatch-browser-fetch-artifact.sh archive download curl"),
    (".github/workflows/image-candidate.yaml",
     r'^\s*if\s+skopeo\s+inspect\s+--raw\s+"docker://\$IMAGE@\$digest"\s+>\s+"\$RUNNER_TEMP/pushed-manifest\.json"\s+2>\s+"\$RUNNER_TEMP/inspect\.err";\s*then',
     "read:impl:skopeo-inspect",
     "image-candidate.yaml skopeo inspect --raw retry loop"),
    (".github/workflows/release-envoy-listener.yaml",
     r'^\s*if\s+skopeo\s+inspect\s+--raw\s+"docker://\$IMAGE@sha256:\$hex"\s+>\s+"\$RUNNER_TEMP/pushed-manifest\.json"\s+2>\s+"\$RUNNER_TEMP/inspect\.err";\s*then',
     "read:impl:skopeo-inspect",
     "release-envoy-listener.yaml skopeo inspect --raw retry loop"),
    (".github/workflows/release-envoy-listener.yaml",
     r'^\s*if\s+docker\s+buildx\s+imagetools\s+inspect\s+"\$IMAGE@\$digest"\s+2>\s+"\$RUNNER_TEMP/inspect\.err";\s*then',
     "read:impl:buildx-inspect",
     "release-envoy-listener.yaml buildx imagetools inspect retry loop"),
    (".github/scripts/check-ci-images.sh",
     r'^\s*(?:CRANE_CONFIG\s*=\s*\("crane",\s*"config"|with\s+urllib\.request\.urlopen\()',
     "read:impl:registry_read_py",
     "check-ci-images.sh registry_read_py implementation"),
    (".github/scripts/cancel-started-act.sh", r"^\s*timeout\s+30\s+git\s+ls-remote\b", "read:call:gh_read",
     "continuation line of report_read (which invokes gh_read) in cancel-started-act.sh"),
    (".github/scripts/fetch-main-history.sh", r"^\s*exec\s+git\s+fetch\s", "read:call:gh_read",
     "fetch-main-history.sh's --attempt mode, the command its own gh_read call runs for each attempt"),
    # --- Registry writes (pushes) ---
    (".github/scripts/mirror-ci-tools.sh", r"^\s*curl\s+-sS\s+-X\s+(?:POST|PUT)\b", "write:ghcr-upload",
     "mirror-ci-tools.sh OCI blob/manifest upload (write)"),
    # --- No-network local servers, local proxies, version/tool checks ---
    (".github/workflows/ci-job-proof-sdk-offline.yaml",
     r"curl\s+-sS\s+-o\s+/dev/null\s+--max-time\s+(?:30|60)\s+https://(?:api\.github\.com/meta|registry\.npmjs\.org/)",
     "no-network:fault-proxy-probe",
     "ci-job-proof-sdk-offline.yaml probes local ci-fault-proxy.py before frozen installs"),
    (".github/scripts/ci-tools-proof.sh", r"^\s*no_proxy=\"\"\s+NO_PROXY=\"\"\s+curl\b",
     "no-network:fault-proxy-probe",
     "ci-tools-proof.sh probes local fault proxy"),
    (".github/scripts/dispatch-browser-wait-for-store.sh", r"^\s*curl\s+-q\s+-g\s+--proto\s+=http\b",
     "no-network:local-server",
     "dispatch-browser-wait-for-store.sh polls local S3-compatible store on loopback"),
    ("packages/envoy/scripts/callout-check.sh", r"\bcurl\b.*DEV_STACK_NATS_MONITOR_URL",
     "no-network:local-server",
     "callout-check.sh reads local dev-stack NATS monitor on loopback"),
    ("packages/envoy/scripts/dev-stack.sh", r"\bcurl\b", "no-network:local-server",
     "dev-stack.sh probes/calls local loopback stack services"),
    ("packages/envoy/scripts/dev-stack.sh", r"urllib\.request\.urlopen", "no-network:local-server",
     "dev-stack.sh local metadata stand-in posts to local loopback dev-oidc-issuer"),
    ("packages/envoy/scripts/e2e-local.sh", r"\bcurl\b", "no-network:local-server",
     "e2e-local.sh talks to local loopback listener and NATS started by the script"),
    ("packages/envoy/scripts/e2e-refill.sh", r"\bcurl\b", "no-network:local-server",
     "e2e-refill.sh talks to local loopback listener and NATS started by the script"),
    ("scripts/e2e/stage1-skeleton.sh", r"\bcurl\b", "no-network:local-server",
     "stage1-skeleton.sh polls local loopback daemon healthz/readyz"),
    ("scripts/e2e/stage1-skeleton.sh", r'^\s*docker\s+run\s+-d\s+--name\s+"\$container"\s', "no-fetch:devbox-branch",
     "stage1-skeleton.sh starts its own Postgres only under `if [ -z \"${LEGION_E2E_PG_DSN:-}\" ]`, the devbox's "
     "branch: both jobs that run the script set LEGION_E2E_PG_DSN, ci-job-daemon-go.yaml's daemon-go-legs and "
     "e2e.yaml's proof"),
    # --- No-network: a run of an image the job holds already ---
    (".github/workflows/ci-job-envoy-smoke.yaml", r'^\s*docker\s+run\s+--rm\s+--entrypoint\s+ls\s+"\$ENVOY_SMOKE_IMAGE"',
     "no-network:loaded-image",
     "ci-job-envoy-smoke.yaml runs the listener image its own build step loaded as ENVOY_SMOKE_IMAGE"),
    (".github/workflows/ci-job-envoy-go.yaml",
     r"^\s*docker\s+run\s+-d\s+--name\s+pg-stat-statements\s.*\sghcr\.io/cybermonklabs/legion/ci@sha256:"
     r"2358fcba361ed2233a5ed81b5fe4ca779ccb304120ce531a3bf51c0ed7e2bc11\s",
     "no-network:service-image",
     "ci-job-envoy-go.yaml's envoy-go-race-impossible runs its postgres service's image, which the runner pulled "
     "before the job's first step"),
    # --- No-fetch: messages, error strings, docstrings, function defs, variable names, tool checks ---
    (".github/actions/install-crane/action.yml", r"^\s*(?:x86_64|aarch64|echo\s+\"::error::|mkdir\s+-p|tar\s+-xzf|echo\s+\"\$RUNNER_TEMP/crane\")",
     "no-fetch:action-install-path",
     "install-crane row name, error message, and unpack directory (not a crane invocation)"),
    (".github/actions/install-elan/install.sh", r"^\s*for\s+command_name\s+in\b", "no-fetch:tool-check",
     "install-elan/install.sh prerequisite check for curl on PATH"),
    (".github/actions/install-model-tools/install.sh", r"^\s*for\s+command_name\s+in\b", "no-fetch:tool-check",
     "install-model-tools/install.sh prerequisite check for curl on PATH"),
    (".github/scripts/pull-test-images.sh", r"^\s*sed\s+-e\b.*docker pull:", "no-fetch:message",
     "pull-test-images.sh prefixes stderr lines with 'docker pull: '"),
    (".github/workflows/ci-job-tool-fallback.yaml", r"\.github/scripts/ci-tools-proof\.sh\s+(?:corrupt|report)\b",
     "no-fetch:proof-arg",
     "ci-job-tool-fallback.yaml passes row name 'crane' to ci-tools-proof.sh"),
    (".github/workflows/ci-job-tool-fallback-arm.yaml", r"echo\s+\"::error::the crane the copy served",
     "no-fetch:message",
     "ci-job-tool-fallback-arm.yaml error message naming crane"),
    (".github/scripts/check-ci-images.sh", r"^\s*CRANE_ACTION\s*=", "no-fetch:constant",
     "check-ci-images.sh constant naming .github/actions/install-crane"),
    (".github/scripts/check-ci-images.sh", r"Read it with `crane digest", "no-fetch:message",
     "check-ci-images.sh diagnostic hint telling operator how to read digest"),
    (".github/scripts/check-ci-images.sh", r"that says why\. An image's labels|answers one: the read MIRROR_SCRIPT",
     "no-fetch:docstring",
     "check-ci-images.sh Python docstring mentioning crane config"),
    (".github/scripts/check-ci-images.sh",
     r"Run one registry read \(`urlopen` or `crane config`\)|non-permanent crane failure; permanent 4xx and crane permanent answers",
     "no-fetch:docstring",
     "check-ci-images.sh registry_read_py docstring"),
    (".github/scripts/check-ci-images.sh", r"is what puts crane on PATH", "no-fetch:message",
     "check-ci-images.sh diagnostic message naming install-crane"),
    (".github/scripts/check-image-trigger-paths.sh",
     r"'source \.github/scripts/gh-read\.sh && gh_read --bound 50 git fetch --filter=blob:none --unshallow origin",
     "no-fetch:pinned-text",
     "check-image-trigger-paths.sh pinned tuple of worker-image.yaml contract_order step text (its fetch through gh_read)"),
    (".github/scripts/check-image-trigger-paths.sh",
     r'^\s*"<command>`, or run the image docker/build-push-action built, `docker run --rm "$', "no-fetch:message",
     "check-image-trigger-paths.sh remedy message naming docker run"),
    (".github/scripts/ci-fault-proxy.py", r"tool reaches a proxy as either one: curl", "no-fetch:docstring",
     "ci-fault-proxy.py module docstring mentioning curl"),
    (".github/scripts/ci-tools-proof.sh",
     r"^\s*(?:curl_log=|stand_in=|STAGED_ROWS=|real_curl=|die\s+\"|note\s+\"|echo\s+\"|printf\s+')",
     "no-fetch:proof-rig",
     "ci-tools-proof.sh stand-in curl rig variables, messages, and row list"),
    (".github/scripts/ci-tools.sh",
     r"^\s*(?:ci_tools_(?:fetch|fetch_primary|fetch_fallback)\(\)\s*\{|ci_tools__error\b|ci_tools__curl_report\b|printf\s+'|\"the \$scope token|\"the blob request|\"the package tarball)",
     "no-fetch:helper-def-or-message",
     "ci-tools.sh function definitions and error-reporting messages"),
    (".github/scripts/url-fetch.sh", r"^\s*printf\s+'curl: \(22\) The requested URL returned error: ",
     "no-fetch:message",
     "url-fetch.sh ci_tools_curl's curl 22 line, printed as curl -f did"),
    (".github/scripts/dispatch-browser-fetch-artifact.sh", r"^\s*echo\s+\"attempt \$attempt: curl exit",
     "no-fetch:message",
     "dispatch-browser-fetch-artifact.sh progress log message"),
    (".github/scripts/mirror-ci-images.sh", r"echo\s+\"::error file=.github/scripts/mirror-ci-images\.sh::crane is not on PATH",
     "no-fetch:message",
     "mirror-ci-images.sh error message when crane is missing from PATH"),
    (".github/scripts/mirror-ci-tools.sh", r"^\s*printf\s+'cold .*curl exit", "no-fetch:message",
     "mirror-ci-tools.sh error message logging curl exit code"),
    (".github/scripts/tool-fallback-nowhere-controls.sh", r"^\s*(?:echo\s+\"a merge base|for\s+pair\s+in\b)",
     "no-fetch:message",
     "tool-fallback-nowhere-controls.sh report message and row-name loop"),
    ("scripts/daemon-contract-order.sh", r"^\s*die\s+\"", "no-fetch:message",
     "daemon-contract-order.sh error message telling operator to run git fetch"),
    ("scripts/e2e/lib/held-port.py", r"example `curl --max-time 2`", "no-fetch:docstring",
     "held-port.py module docstring mentioning curl"),
    ("packages/envoy/scripts/dev-stack.sh", r"^\s*required_tools=", "no-fetch:tool-check",
     "dev-stack.sh prerequisite tool list"),
    ("packages/envoy/scripts/e2e-local.sh", r"^\s*for\s+command\s+in\b", "no-fetch:tool-check",
     "e2e-local.sh prerequisite tool list"),
    ("packages/envoy/scripts/e2e-refill.sh", r"^\s*for\s+command\s+in\b", "no-fetch:tool-check",
     "e2e-refill.sh prerequisite tool list"),
)

# General pattern rules for `fetches` (apply to any tree, including fixture trees in tests).
_WRITE_PATTERNS: tuple[tuple[re.Pattern[str], str], ...] = (
    (re.compile(r"\bskopeo\s+copy\b"), "write:skopeo-copy"),
    (re.compile(r"\bcrane\s+(?:copy|tag|push|append|mutate)\b"), "write:crane-write"),
    (re.compile(r"\bdocker\s+buildx\s+imagetools\s+create\b"), "write:buildx-imagetools-create"),
)

_NO_NETWORK_PATTERNS: tuple[tuple[re.Pattern[str], str], ...] = (
    (re.compile(r"\bcrane\s+version\b"), "no-network:crane-version"),
    (re.compile(r"\bcommand\s+-v\s+(?:curl|wget|skopeo|crane|oras|regctl)\b"), "no-network:command-check"),
    (re.compile(r"\bjj\b[^\n]*\bgit\s+(?:fetch|clone|ls-remote)\b"), "no-network:jj-git"),
    # Docker pulls no image for a run or a create under `--pull never`: one whose image the daemon lacks fails.
    (re.compile(r"\bdocker\s+(?:container\s+)?(?:run|create)\b[^\n]*\s--pull(?:=|\s+)never\b"),
     "no-network:pull-never"),
)

_READ_CALL_PATTERNS: tuple[tuple[re.Pattern[str], str], ...] = (
    (re.compile(r"\bci_tools_fetch(?:_primary|_fallback)?\b"), "read:call:ci_tools_fetch"),
    (re.compile(r"\bci_tools_curl\b"), "read:call:ci_tools_curl"),
    (re.compile(r"\bgh_read\b"), "read:call:gh_read"),
    (re.compile(r"\bregistry_read_py\b"), "read:call:registry_read_py"),
    (re.compile(r"\bregistry_read\b"), "read:call:registry_read"),
    (re.compile(r"release-push\.sh[\"']?\s+registry-read\b"), "read:call:registry_read"),
    (re.compile(r"\bpull-test-images(?:\.sh)?\b"), "read:call:pull-test-images"),
)

_IMPORT_LINE_RE = re.compile(r"^\s*(?:import|from)\s+")
# git clone's options that take their value as the next word, and the sources that are a path of this machine.
_CLONE_VALUE_OPTIONS = frozenset({
    "-b", "--branch", "-o", "--origin", "-c", "--config", "-u", "--upload-pack", "-j", "--jobs", "--depth",
    "--reference", "--reference-if-able", "--template", "--separate-git-dir", "--shallow-since", "--shallow-exclude",
    "--filter", "--server-option", "--bundle-uri", "--ref-format",
})
_LOCAL_SOURCE_RE = re.compile(r"^(?:/|\./|\.\./|file://)")


def _clone_source(line: str) -> str | None:
    """The source of a `git clone` on a line: the first operand after `clone`, each option's value skipped; None
    where the line names none."""
    try:
        words = shlex.split(line)
    except ValueError:
        words = line.split()
    if "clone" not in words:
        return None
    rest = words[words.index("clone") + 1:]
    k = 0
    while k < len(rest):
        if rest[k] == "--":
            return rest[k + 1] if k + 1 < len(rest) else None
        if not rest[k].startswith("-"):
            return rest[k]
        k += 2 if rest[k] in _CLONE_VALUE_OPTIONS else 1
    return None


def classify_fetch_line(rel_path: str, line: str) -> tuple[str, str]:
    """Classify one line matching NETWORK_CLIENTS into (disposition, reason).

    Dispositions:
      read:*       -> mapped read (makes a step `in` for `list`; passes `fetches`)
      write:*      -> write (not a read; passes `fetches`)
      no-network:* -> local/offline command (not a read; passes `fetches`)
      no-fetch:*   -> comment, import, or explicitly tabled non-fetch (passes `fetches`)
      unmapped     -> fails `fetches`; counts as a read for `list`
    """
    stripped = line.lstrip()
    if stripped.startswith("#") or stripped.startswith("//"):
        return "no-fetch:comment", "comment line"
    if _IMPORT_LINE_RE.match(stripped) and rel_path.endswith(".py"):
        return "no-fetch:import", "Python import line"

    # Explicit table (checked first so specific implementations and tabled messages match cleanly).
    for path_suffix, pattern, disp, reason in FETCH_EXPLICIT_TABLE:
        if rel_path.endswith(path_suffix) and re.search(pattern, line):
            return disp, reason

    # Local action uses whose name contains a client name (e.g. install-crane):
    # the action's own action.yml is scanned directly.
    if re.search(r"uses:\s+\./(?:[^/\s]+/)*\.github/actions/install-(?:crane|curl|wget|skopeo|oras|regctl)\b", line):
        return "no-fetch:local-action-uses", "local install action (its action.yml is scanned directly)"

    # Action uses:
    m_uses = re.search(r"uses:\s+(actions/(?:checkout|cache(?:/restore|/save)?|download-artifact))\b", line)
    if m_uses:
        action = m_uses.group(1)
        if action == "actions/cache/save":
            return "write:actions-cache-save", "actions/cache/save writes cache"
        return f"read:action:{action}", ACTION_SELF_RETRIES[action]

    # Calls to a fetch implementation (gh_read, ci_tools_fetch, ci_tools_curl, registry_read, etc.).
    for pat, disp in _READ_CALL_PATTERNS:
        if pat.search(line):
            # Ignore shell function definitions like `registry_read() {` or `ci_tools_fetch() {`
            if re.match(r"^\s*[A-Za-z_]\w*\(\)\s*\{", line):
                return "no-fetch:function-def", "shell function definition"
            return disp, f"call through {disp.split(':', 2)[-1]}"

    # Writes of listed clients.
    for pat, disp in _WRITE_PATTERNS:
        if pat.search(line):
            return disp, f"write command ({disp.split(':', 1)[1]})"

    # Offline / no-network commands.
    for pat, disp in _NO_NETWORK_PATTERNS:
        if pat.search(line):
            return disp, f"no-network command ({disp.split(':', 1)[1]})"

    # A clone whose source is a path of this machine (`git clone /path <dir>`, `./dir`, `../dir`, `file://`); a
    # clone of `"$remote"` into `/tmp/dir` is a network read.
    if re.search(r"\bgit\b.*\bclone\b", line):
        source = _clone_source(line)
        if source is not None and _LOCAL_SOURCE_RE.match(source):
            return "no-network:local-clone", "git clone of a local path"

    return "unmapped", "unmapped network client line"


# ---------------------------------------------------------------------------
# YAML step reading, matrix resolution, and identity keys
# ---------------------------------------------------------------------------

def _load_yaml_file(path: Path) -> Any:
    try:
        return yaml.load(path.read_text(errors="replace"), Loader=YAML_LOADER)
    except (OSError, yaml.YAMLError):
        return None


@dataclass
class _YamlText:
    """A workflow or action file read once: its lines, its document as yaml.load gives it, and the 1-based numbers
    of the lines of every step's `uses:` and `run:`."""
    lines: list[str]
    data: Any
    step_lines: frozenset[int]


def _read_yaml(path: Path) -> _YamlText:
    try:
        text = path.read_text(errors="replace")
    except OSError:
        return _YamlText([], None, frozenset())
    try:
        node = yaml.compose(text, Loader=YAML_LOADER)
        data = YAML_LOADER("").construct_document(node) if node is not None else None
    except yaml.YAMLError:
        node = data = None
    return _YamlText(text.splitlines(), data, _step_lines(node))


def _workflow_files(root: Path) -> list[Path]:
    """The workflow files under root's .github/workflows, by name."""
    wf_dir = root / ".github/workflows"
    return sorted(p for p in wf_dir.iterdir() if p.is_file() and p.suffix in {".yaml", ".yml"}) if wf_dir.is_dir() else []


def _parse_int(val: Any) -> int | None:
    """A whole number above 0 written as an int or a string of digits; None for anything else."""
    if isinstance(val, bool):
        return None
    if isinstance(val, int):
        return val if val > 0 else None
    if isinstance(val, str):
        s = val.strip()
        if re.fullmatch(r"\d+", s) and int(s) > 0:
            return int(s)
    return None


def _e2e_legs(text: str) -> list[dict[str, Any]] | None:
    """The legs of e2e.yaml's proof job from the text of .github/e2e-scripts.json: each hosted row as
    select-e2e-proofs.sh writes it into the matrix, its `apt` list joined with spaces and `proof` the name of its
    script without `.sh`. None for a text that holds no hosted rows."""
    try:
        data = json.loads(text)
    except json.JSONDecodeError:
        return None
    hosted = data.get("hosted") if isinstance(data, dict) else None
    legs = []
    for row in hosted if isinstance(hosted, list) else []:
        if not isinstance(row, dict):
            continue
        leg = dict(row)
        if isinstance(leg.get("apt"), list):
            leg["apt"] = " ".join(str(package) for package in leg["apt"])
        if isinstance(leg.get("script"), str):
            leg["proof"] = leg["script"].removesuffix(".sh")
        legs.append(leg)
    return legs or None


def _expand_matrix_legs(job: dict[str, Any], wf_path: str, root: Path | None,
                        e2e_text: str | None = None) -> list[dict[str, Any]] | None:
    """Return list of matrix leg dicts for `job`, or None if dynamic and unresolvable. e2e.yaml's legs come from
    `e2e_text` where it is given (the file at a run's head), else from root's .github/e2e-scripts.json."""
    strategy = job.get("strategy")
    if not isinstance(strategy, dict):
        return [{}]
    matrix = strategy.get("matrix")
    if not isinstance(matrix, dict):
        return [{}]

    # Special case: e2e.yaml's dynamic matrix from .github/e2e-scripts.json
    include = matrix.get("include")
    if isinstance(include, str) and "fromJSON" in include:
        if wf_path.endswith("/e2e.yaml") or wf_path == "e2e.yaml":
            if e2e_text is None and root is not None and (root / ".github/e2e-scripts.json").is_file():
                try:
                    e2e_text = (root / ".github/e2e-scripts.json").read_text()
                except OSError:
                    return None
            if e2e_text is not None:
                return _e2e_legs(e2e_text)
        return None

    # Base cartesian product of list-valued axes (excluding include/exclude).
    axes: dict[str, list[Any]] = {}
    for k, v in matrix.items():
        if k in ("include", "exclude"):
            continue
        if isinstance(v, list):
            axes[k] = v
        else:
            # Dynamic axis expression we cannot expand
            return None

    if axes:
        keys = list(axes.keys())
        legs: list[dict[str, Any]] = [
            dict(zip(keys, vals)) for vals in itertools.product(*(axes[k] for k in keys))
        ]
    else:
        legs = []

    # Apply exclude
    exclude = matrix.get("exclude")
    if isinstance(exclude, list):
        filtered = []
        for leg in legs:
            excluded = False
            for rule in exclude:
                if isinstance(rule, dict) and all(leg.get(k) == v for k, v in rule.items()):
                    excluded = True
                    break
            if not excluded:
                filtered.append(leg)
        legs = filtered

    # Apply include (GitHub semantics): an entry is added to each combination of the axes whose values it does not
    # overwrite, and is a combination of its own where it is added to none, as each entry of a matrix of `include`
    # alone is. Entries are added to the axes' combinations only, never to another entry's.
    if isinstance(include, list):
        combinations = list(legs)
        for entry in include:
            if not isinstance(entry, dict):
                continue
            matched_any = False
            for leg in combinations:
                if all(leg.get(k) == v for k, v in entry.items() if k in axes):
                    leg.update(entry)
                    matched_any = True
            if not matched_any:
                legs.append(dict(entry))

    return legs if legs else [{}]


_EXPR_RE = re.compile(r"^\$\{\{\s*(.*?)\s*\}\}$", re.S)
_MATRIX_REF_RE = re.compile(r"^\s*matrix\.([A-Za-z_][A-Za-z0-9_-]*)\s*$")
_LEG_TERM_RE = re.compile(
    r"^(?P<not>!\s*)?matrix\.(?P<key>[A-Za-z_][\w-]*)$"
    r"|^matrix\.(?P<ckey>[A-Za-z_][\w-]*)\s*(?P<op>==|!=)\s*(?:'(?P<sq>(?:[^']|'')*)'|\"(?P<dq>[^\"]*)\"|(?P<num>\d+))$"
    r"|^contains\(\s*matrix\.(?P<hkey>[A-Za-z_][\w-]*)\s*,\s*'(?P<needle>(?:[^']|'')*)'\s*\)$"
)


def _expression_text(value: Any) -> str:
    """A matrix value as an expression compares it: null as '', a boolean as true or false, in lower case, since
    GitHub compares strings with no regard to case."""
    if value is None:
        return ""
    if isinstance(value, bool):
        return "true" if value else "false"
    return str(value).lower()


def _leg_term(term: str) -> tuple[str, Callable[[dict[str, Any]], bool]] | None:
    """One term of a step's `if:` over a matrix key: `matrix.k`, `!matrix.k`, `matrix.k == 'v'`, `matrix.k != 'v'`
    or `contains(matrix.k, 's')`, as the key and a test of a leg; None for any other term."""
    m = _LEG_TERM_RE.match(term.strip())
    if m is None:
        return None
    if m.group("key"):
        key, negated = m.group("key"), bool(m.group("not"))
        return key, lambda leg: (leg.get(key) not in (None, False, 0, "")) != negated
    if m.group("ckey"):
        key, op = m.group("ckey"), m.group("op")
        literal = m.group("num") or (m.group("sq").replace("''", "'") if m.group("sq") is not None else m.group("dq"))
        want = literal.lower()
        return key, lambda leg: (_expression_text(leg.get(key)) == want) == (op == "==")
    key, needle = m.group("hkey"), m.group("needle").replace("''", "'").lower()

    def holds(leg: dict[str, Any]) -> bool:
        value = leg.get(key)
        if isinstance(value, list):
            return any(_expression_text(item) == needle for item in value)
        return needle in _expression_text(value)

    return key, holds


def _filter_legs_by_if(legs: list[dict[str, Any]], step_if: Any) -> list[dict[str, Any]]:
    """The legs a step's `if:` runs on, where it is a conjunction (`&&`) of terms _leg_term reads, each over a key the
    legs hold; every leg for any other condition, or where it runs on none."""
    if not step_if or not legs or legs == [{}]:
        return legs
    expr = str(step_if).strip()
    m_wrap = _EXPR_RE.match(expr)
    if m_wrap:
        expr = m_wrap.group(1)
    if "||" in expr:
        return legs
    tests = []
    for term in expr.split("&&"):
        read = _leg_term(term)
        if read is None or not any(read[0] in leg for leg in legs):
            return legs
        tests.append(read[1])
    matched = [leg for leg in legs if all(test(leg) for test in tests)]
    return matched or legs


def _resolve_timeout(raw: Any, legs: list[dict[str, Any]] | None) -> tuple[list[int] | None, str]:
    """Resolve a job or step `timeout-minutes` across `legs`.

    Returns (list_of_int_limits_or_None, status) where status is:
      "default"    -> raw was None
      "resolved"   -> every leg resolved to a positive int
      "unresolved" -> expression or non-int could not be resolved
    """
    if raw is None:
        return None, "default"
    n = _parse_int(raw)
    if n is not None:
        return [n], "resolved"
    if isinstance(raw, str):
        m_expr = _EXPR_RE.match(raw.strip())
        if m_expr:
            inner = m_expr.group(1).strip()
            m_mat = _MATRIX_REF_RE.match(inner)
            if m_mat and legs is not None:
                field_name = m_mat.group(1)
                vals: list[int] = []
                for leg in legs:
                    v = _parse_int(leg.get(field_name))
                    if v is None:
                        return None, "unresolved"
                    vals.append(v)
                if vals:
                    return sorted(set(vals)), "resolved"
    return None, "unresolved"


def step_display_name(step: dict[str, Any]) -> str:
    """GitHub Actions display name for a step."""
    name = step.get("name")
    if name is not None and str(name).strip():
        return str(name).strip()
    uses = step.get("uses")
    if uses is not None and str(uses).strip():
        return f"Run {str(uses).strip()}"
    run = step.get("run")
    if run is not None:
        for line in str(run).splitlines():
            if line.strip():
                return f"Run {line.strip()}"
    return "Run"


def step_identity(step: dict[str, Any]) -> str:
    """Stable step identity within a job (shared with the reading's join):
    `id` where it has one, else `uses` without `@ref` plus canonical `with` map,
    else `run` text with whitespace folded."""
    step_id = step.get("id")
    if step_id is not None and str(step_id).strip():
        return f"id:{str(step_id).strip()}"
    uses = step.get("uses")
    if uses is not None and str(uses).strip():
        base = str(uses).strip().split("@", 1)[0]
        with_map = step.get("with")
        if isinstance(with_map, dict) and with_map:
            canon = json.dumps(with_map, sort_keys=True, separators=(",", ":"), default=str)
            return f"uses:{base}|with={canon}"
        return f"uses:{base}"
    run = str(step.get("run", ""))
    folded = " ".join(run.split())
    return f"run:{folded}"


# ---------------------------------------------------------------------------
# Step classification & inventory builder
# ---------------------------------------------------------------------------

@dataclass
class StepRecord:
    workflow: str
    job_id: str
    step_index: int  # 1-based within job
    key: str
    identity: str
    ordinal: int
    display_name: str
    disposition: str  # "in:...", "out:...", or "work"
    own_limit: int | None  # resolved step timeout-minutes (or alone bound)
    own_limit_status: str  # "timeout", "bound", "none", "unresolved"
    job_limits: list[int] | None  # distinct sorted int limits across applicable legs
    job_limit_status: str  # "default", "resolved", "unresolved"
    bound: BoundSpec | None = None
    uses: str = ""  # the step's `uses`, for the reading's step kind and same-command rules
    run: str = ""  # the step's `run` text, for the same
    after_cut: bool = False  # a second path: it runs only on a guard's `cut == 'true'` (pairs), after a cut
    shares: str | None = None  # the mapping it is in its file: a YAML anchor's steps of several jobs share one


_JS_FETCH_RE = re.compile(r"\bfetch\(")


def _names_network_client(line: str, js: bool) -> bool:
    """Whether a line names a client of NETWORK_CLIENTS, JS `fetch(` counted only in JavaScript or TypeScript."""
    if not NETWORK_CLIENTS_RE.search(line):
        return False
    return js or bool(NETWORK_CLIENTS_RE.search(_JS_FETCH_RE.sub("", line)))


def _matches_network_client_for_file(rel_path: str, line: str) -> bool:
    """True when `line` in `rel_path` matches NETWORK_CLIENTS with JS `fetch(` scoped to JS/TS files."""
    return _names_network_client(line, Path(rel_path).suffix in JS_EXTENSIONS)


def _acquisition_in(rel_path: str, lines: list[str], shell: bool, js: bool) -> str | None:
    """The first acquisition rule a line of `lines` holds: an install command in shell, or a read of a network client
    (a mapped read or an unmapped line); None where none does."""
    for line in lines:
        if shell:
            for rule_name, rx in ACQUISITION_COMMANDS:
                if rx.search(line):
                    return f"run:{rule_name}"
        if _names_network_client(line, js):
            disp, _ = classify_fetch_line(rel_path, line)
            if disp.startswith("read:") or disp == "unmapped":
                return f"fetch:{disp}"
    return None


def _scan_text_for_acquisition(rel_path: str, text: str, is_shell: bool = True) -> str | None:
    """The first acquisition rule in `text`, or None. Shell text is read outside comments and data heredocs
    (`cat <<EOF`), and the program of each heredoc an interpreter runs (`python3 - <<'PY'`) after it, in that
    interpreter's language."""
    js = Path(rel_path).suffix in JS_EXTENSIONS
    if not is_shell:
        return _acquisition_in(rel_path, [line for line in text.splitlines() if line.strip()], False, js)
    lines, programs = shell_parts(text)
    found = _acquisition_in(rel_path, lines, True, js)
    for interpreter, body in programs:
        if found is not None:
            break
        if interpreter in ("bash", "sh"):
            found = _scan_text_for_acquisition(rel_path, "\n".join(body))
        else:
            found = _acquisition_in(rel_path, [line for line in body if line.strip()], False,
                                    interpreter in ("bun", "node"))
    return found


def _action_file(action_dir: Path) -> Path | None:
    """An action directory's action.yml, else its action.yaml; None where it holds neither."""
    return next((f for f in (action_dir / "action.yml", action_dir / "action.yaml") if f.is_file()), None)


class _Reach:
    """The scripts a tree's steps reach, and the acquisition each reached script and each local action holds, each
    read once."""

    def __init__(self, root: Path) -> None:
        self.root = root
        self.candidates = repository_scripts(root)
        self.edges: dict[str, set[str]] = {}
        self.scripts: dict[str, str | None] = {}
        self.actions: dict[str, tuple[str | None, str | None]] = {}

    def reached(self, text: str, current_dir: Path | None, working_dir: str | None) -> set[str]:
        """Every script a run: text runs or sources, and those they run or source in turn."""
        direct = find_reached_scripts(text, self.candidates, self.root, current_dir=current_dir, working_dir=working_dir)
        return expand_reached_scripts(direct, self.candidates, self.root, edges_cache=self.edges)

    def script_acquisition(self, scripts: set[str]) -> str | None:
        """`script:<path>:<rule>` of the first of `scripts`, by path, that holds an acquisition; None for none."""
        for script in sorted(scripts):
            if script not in self.scripts:
                path = self.root / script
                try:
                    text = path.read_text(errors="replace")
                except OSError:
                    self.scripts[script] = None
                else:
                    self.scripts[script] = _scan_text_for_acquisition(script, text,
                                                                      is_shell=not script.endswith(LANGUAGE_SUFFIXES))
            if self.scripts[script]:
                return f"script:{script}:{self.scripts[script]}"
        return None

    def action(self, uses: str, visited: frozenset[Path] = frozenset()) -> tuple[str | None, str | None]:
        """A local action's (in_reason, out_reason), through its nested local actions and the scripts its steps
        reach."""
        if not visited and uses in self.actions:
            return self.actions[uses]
        act_dir = local_action_dir(uses, self.root)
        act_file = _action_file(act_dir) if act_dir is not None else None
        if act_dir is None or act_file is None or act_dir.resolve() in visited:
            return None, None
        visited = visited | {act_dir.resolve()}
        result = self._action(act_dir, act_file, visited)
        if len(visited) == 1:
            self.actions[uses] = result
        return result

    def _action(self, act_dir: Path, act_file: Path, visited: frozenset[Path]) -> tuple[str | None, str | None]:
        rel_act = act_file.relative_to(self.root).as_posix()
        doc = _load_yaml_file(act_file)
        runs = doc.get("runs") if isinstance(doc, dict) else None
        steps = runs.get("steps") if isinstance(runs, dict) else None
        out_reason: str | None = None
        for sub in steps if isinstance(steps, list) else []:
            if not isinstance(sub, dict):
                continue
            sub_uses = str(sub.get("uses", "")).strip()
            if sub_uses:
                base = sub_uses.split("@", 1)[0]
                if base in IN_USES:
                    return f"action:{act_dir.name}:uses:{IN_USES[base]}", None
                if base in OUT_USES and out_reason is None:
                    out_reason = f"action:{act_dir.name}:uses:{OUT_USES[base]}"
                if LOCAL_ACTION.match(sub_uses):
                    sub_in, sub_out = self.action(sub_uses, visited)
                    if sub_in:
                        return f"action:{act_dir.name}:{sub_in}", None
                    if sub_out and out_reason is None:
                        out_reason = f"action:{act_dir.name}:{sub_out}"
            sub_run = str(sub.get("run", ""))
            if sub_run:
                acq = _scan_text_for_acquisition(rel_act, sub_run) or self.script_acquisition(
                    self.reached(sub_run, act_dir, sub.get("working-directory")))
                if acq:
                    return f"action:{act_dir.name}:{acq}", None
                if BUN_LOCKFILE_ONLY_RE.search(sub_run) and out_reason is None:
                    out_reason = f"action:{act_dir.name}:run:bun-lockfile-only"
        return None, out_reason


def inventory_steps(root: Path) -> list[StepRecord]:
    """Build the full step inventory for all workflow files under `root/.github/workflows`."""
    reach = _Reach(root)
    records: list[StepRecord] = []
    for wf in _workflow_files(root):
        rel_wf = wf.relative_to(root).as_posix()
        doc = _load_yaml_file(wf)
        if not isinstance(doc, dict):
            continue
        jobs = doc.get("jobs")
        if not isinstance(jobs, dict):
            continue
        for job_id_raw, job in jobs.items():
            if not isinstance(job, dict):
                continue
            job_id = str(job_id_raw)
            steps = job.get("steps")
            if not isinstance(steps, list):
                continue
            all_legs = _expand_matrix_legs(job, rel_wf, root)
            job_wd = None
            defaults = job.get("defaults")
            if isinstance(defaults, dict) and isinstance(defaults.get("run"), dict):
                job_wd = defaults["run"].get("working-directory")

            identity_counts: dict[str, int] = {}
            for idx, step in enumerate(steps, start=1):
                if not isinstance(step, dict):
                    continue
                ident = step_identity(step)
                ordinal = identity_counts.get(ident, 0) + 1
                identity_counts[ident] = ordinal
                key = f"{rel_wf}::{job_id}::{ident}::{ordinal}"
                dname = step_display_name(step)

                uses = str(step.get("uses", "")).strip()
                run = str(step.get("run", ""))
                wd = step.get("working-directory") or job_wd

                disposition = "work"
                if uses:
                    base = uses.split("@", 1)[0]
                    if base in IN_USES:
                        disposition = f"in:uses:{IN_USES[base]}"
                    elif base in OUT_USES:
                        disposition = f"out:uses:{OUT_USES[base]}"
                    elif LOCAL_ACTION.match(uses):
                        in_reason, out_reason = reach.action(uses)
                        if in_reason:
                            disposition = f"in:{in_reason}"
                        elif out_reason:
                            disposition = f"out:{out_reason}"
                elif run:
                    acq = _scan_text_for_acquisition(rel_wf, run) or reach.script_acquisition(
                        reach.reached(run, None, wd))
                    if acq:
                        disposition = f"in:{acq}"
                    elif BUN_LOCKFILE_ONLY_RE.search(run):
                        disposition = "out:run:bun-lockfile-only"

                # Resolve job limit & step limit for applicable legs
                app_legs = _filter_legs_by_if(all_legs, step.get("if")) if all_legs is not None else None
                raw_job_timeout = job.get("timeout-minutes")
                job_lims, job_status = _resolve_timeout(raw_job_timeout, app_legs)
                if job_status == "default":
                    job_lims = [360]

                with_map = step.get("with")
                try:
                    bound = match_bound(root, uses, run, with_map if isinstance(with_map, dict) else None,
                                        step.get("env"), app_legs, StepPlace(rel_wf, job_id, dname))
                except ValueError as exc:
                    raise ValueError(f"{rel_wf}#{job_id} step {idx} ({dname}): {exc}") from exc
                raw_step_timeout = step.get("timeout-minutes")
                step_lims, step_status = _resolve_timeout(raw_step_timeout, app_legs)
                if step_status == "resolved" and step_lims:
                    own_limit: int | None = max(step_lims)
                    own_status = "timeout"
                elif step_status == "unresolved":
                    own_limit = None
                    own_status = "unresolved"
                elif bound is not None and bound.case == "alone":
                    own_limit = bound.min_minutes
                    own_status = "bound"
                else:
                    own_limit = None
                    own_status = "none"

                records.append(
                    StepRecord(
                        workflow=rel_wf,
                        job_id=job_id,
                        step_index=idx,
                        key=key,
                        identity=ident,
                        ordinal=ordinal,
                        display_name=dname,
                        disposition=disposition,
                        own_limit=own_limit,
                        own_limit_status=own_status,
                        job_limits=job_lims,
                        job_limit_status=job_status,
                        bound=bound,
                        uses=uses,
                        run=run,
                        after_cut=bool(_CUT_IF_RE.match(_condition(step))),
                        shares=f"{rel_wf}#{id(step)}",
                    )
                )
    return records


# ---------------------------------------------------------------------------
# Subcommand: list
# ---------------------------------------------------------------------------

def cmd_list(args: argparse.Namespace) -> int:
    root = Path(args.root).resolve()
    records = inventory_steps(root)
    if args.json:
        payload = []
        for r in records:
            payload.append({
                "workflow": r.workflow,
                "job_id": r.job_id,
                "step_index": r.step_index,
                "key": r.key,
                "display_name": r.display_name,
                "disposition": r.disposition,
                "own_limit": r.own_limit,
                "own_limit_status": r.own_limit_status,
                "job_limits": r.job_limits,
                "job_limit_status": r.job_limit_status,
                "bound": {
                    "name": r.bound.name,
                    "bound_seconds": r.bound.bound_seconds,
                    "min_minutes": r.bound.min_minutes,
                    "case": r.bound.case,
                } if r.bound else None,
            })
        print(json.dumps(payload, indent=2))
        return 0

    counts = {"in": 0, "out": 0, "work": 0}
    for r in records:
        kind = r.disposition.split(":", 1)[0]
        counts[kind] = counts.get(kind, 0) + 1
        if r.disposition.startswith("in:"):
            if r.own_limit_status == "timeout":
                own_str = f"{r.own_limit}m"
            elif r.own_limit_status == "bound":
                own_str = f"bound:{r.own_limit}m({r.bound.bound_seconds}s)" if r.bound else f"bound:{r.own_limit}m"
            elif r.own_limit_status == "unresolved":
                own_str = "unresolved"
            else:
                own_str = "none"
            if r.job_limit_status == "unresolved" or r.job_limits is None:
                job_str = "unresolved"
            else:
                job_str = ",".join(f"{x}m" for x in r.job_limits)
                if r.job_limit_status == "default":
                    job_str += "(default)"
            print(f"{r.disposition}\t{r.key}\t{r.display_name}\tlimit={own_str}\tjob={job_str}")
        else:
            print(f"{r.disposition}\t{r.key}\t{r.display_name}")

    print(f"# total={len(records)} in={counts['in']} out={counts['out']} work={counts['work']}")
    return 0


# ---------------------------------------------------------------------------
# Subcommand: check
# ---------------------------------------------------------------------------

def _load_limits_tsv(path: Path) -> dict[str, int]:
    """`limits`' TSV: a header naming at least `key` and `limit_minutes`, then one row a step. A line that starts with
    `#` is a note, and a quote is read as itself (the `with` map of a key holds them)."""
    with path.open(newline="", encoding="utf-8") as fh:
        numbered = [(n, line) for n, line in enumerate(fh, start=1) if not line.startswith("#")]
    reader = csv.DictReader((line for _, line in numbered), delimiter="\t", quoting=csv.QUOTE_NONE)
    if not reader.fieldnames or "key" not in reader.fieldnames or "limit_minutes" not in reader.fieldnames:
        raise ValueError(f"{path}: header must contain 'key' and 'limit_minutes' columns")
    limits: dict[str, int] = {}
    for row in reader:
        line_no = numbered[reader.line_num - 1][0]
        key = (row.get("key") or "").strip()
        val_raw = (row.get("limit_minutes") or "").strip()
        if not key:
            continue
        val = _parse_int(val_raw)
        if val is None:
            raise ValueError(f"{path}:{line_no}: limit_minutes {val_raw!r} is not an integer")
        limits[key] = val
    return limits


def cmd_check(args: argparse.Namespace) -> int:
    root = Path(args.root).resolve()
    records = inventory_steps(root)
    in_steps = [r for r in records if r.disposition.startswith("in:")]

    expected: dict[str, int] | None = None
    if args.limits:
        try:
            expected = _load_limits_tsv(Path(args.limits))
        except (OSError, ValueError) as exc:
            print(f"error: {exc}", file=sys.stderr)
            return 2

    failures: list[str] = []
    for r in in_steps:
        where = f"{r.workflow}#{r.job_id} step {r.step_index} ({r.display_name}) [{r.key}]"
        if r.own_limit_status == "unresolved":
            failures.append(f"{where}: step timeout-minutes is unresolved")
            continue
        if r.job_limit_status == "unresolved" or r.job_limits is None:
            failures.append(f"{where}: job timeout-minutes is unresolved")
            continue
        if r.own_limit_status != "timeout" or r.own_limit is None:
            bound = f"; its command's bound ({r.bound.name}) is none of its own" if r.own_limit_status == "bound" else ""
            failures.append(f"{where}: no limit (job limit {min(r.job_limits)}m){bound}")
            continue
        min_job = min(r.job_limits)
        if r.own_limit > min_job - 1:
            failures.append(
                f"{where}: limit {r.own_limit}m is not at least 1 minute below smallest applicable job limit {min_job}m"
            )
        least = r.bound.least_minutes(min_job) if r.bound is not None else 0
        if r.bound is not None and r.own_limit < least:
            failures.append(
                f"{where}: limit {r.own_limit}m is below bound {r.bound.name} "
                f"({r.bound.bound_seconds}s -> min {least}m)"
            )
        if expected is not None:
            if r.key not in expected:
                failures.append(f"{where}: key is not present in {args.limits}")
            elif r.own_limit != expected[r.key]:
                failures.append(
                    f"{where}: limit {r.own_limit}m differs from computed {expected[r.key]}m in {args.limits}"
                )

    for line in failures:
        print(f"FAIL: {line}")
    if failures:
        print(f"# {len(failures)} failure(s) across {len(in_steps)} in-step(s)", file=sys.stderr)
        return 1
    print(f"PASS: all {len(in_steps)} in-step(s) satisfy step-limit rules")
    return 0


# ---------------------------------------------------------------------------
# Subcommand: fetches
# ---------------------------------------------------------------------------

def _step_lines(node: Any) -> frozenset[int]:
    """The 1-based numbers of the lines of every step's `uses:` and `run:` in a composed workflow or composite action."""
    if not isinstance(node, yaml.MappingNode):
        return frozenset()
    covered: set[int] = set()

    def add_steps(steps_node: Any) -> None:
        if not isinstance(steps_node, yaml.SequenceNode):
            return
        for step_node in steps_node.value:
            if not isinstance(step_node, yaml.MappingNode):
                continue
            for k_node, v_node in step_node.value:
                if isinstance(k_node, yaml.ScalarNode) and k_node.value in ("uses", "run"):
                    covered.update(_value_lines(k_node, v_node))

    jobs = mapping_get(node, "jobs")
    if isinstance(jobs, yaml.MappingNode):
        for _, job_node in jobs.value:
            add_steps(mapping_get(job_node, "steps"))
    runs = mapping_get(node, "runs")
    if isinstance(runs, yaml.MappingNode):
        add_steps(mapping_get(runs, "steps"))
    return frozenset(covered)


def _value_lines(k_node: Any, v_node: Any) -> range:
    """The 1-based numbers of the lines of a key and its value."""
    start = k_node.start_mark.line + 1
    # end_mark.line is 0-based; if end_mark.column == 0 it sits on the line after
    end = v_node.end_mark.line + (0 if v_node.end_mark.column == 0 else 1)
    return range(start, max(start, end) + 1)


@dataclass
class _Reached:
    """What the workflows of a tree reach: each workflow and each local action file they use, each read once, and
    every repository script they run or source, with the reach's candidates and edges for a further closure."""
    workflows: list[Path]
    action_files: list[Path]
    yamls: dict[Path, _YamlText]
    scripts: set[str]
    candidates: set[str]
    edges: dict[str, set[str]]


def _collect_all_reached(root: Path) -> _Reached:
    workflows = _workflow_files(root)
    candidates = repository_scripts(root)
    yamls = {wf: _read_yaml(wf) for wf in workflows}
    reached_action_files: dict[Path, Path] = {}
    direct_scripts: set[str] = set()

    def walk_action(uses: str) -> None:
        ad = local_action_dir(uses, root)
        af = _action_file(ad) if ad is not None else None
        if ad is None or ad.resolve() in reached_action_files or af is None:
            return
        reached_action_files[ad.resolve()] = af
        yamls[af] = _read_yaml(af)
        runs = yamls[af].data.get("runs") if isinstance(yamls[af].data, dict) else None
        steps = runs.get("steps") if isinstance(runs, dict) else None
        for sub in steps if isinstance(steps, list) else []:
            if not isinstance(sub, dict):
                continue
            su = str(sub.get("uses", "")).strip()
            if LOCAL_ACTION.match(su):
                walk_action(su)
            sr = str(sub.get("run", ""))
            if sr:
                direct_scripts.update(
                    find_reached_scripts(sr, candidates, root, current_dir=ad, working_dir=sub.get("working-directory"))
                )

    for wf in workflows:
        doc = yamls[wf].data
        jobs = doc.get("jobs") if isinstance(doc, dict) else None
        if not isinstance(jobs, dict):
            continue
        for job in jobs.values():
            if not isinstance(job, dict):
                continue
            job_wd = None
            defaults = job.get("defaults")
            if isinstance(defaults, dict) and isinstance(defaults.get("run"), dict):
                job_wd = defaults["run"].get("working-directory")
            for step in job.get("steps") or []:
                if not isinstance(step, dict):
                    continue
                u = str(step.get("uses", "")).strip()
                if LOCAL_ACTION.match(u):
                    walk_action(u)
                r = str(step.get("run", ""))
                if r:
                    wd = step.get("working-directory") or job_wd
                    direct_scripts.update(find_reached_scripts(r, candidates, root, current_dir=None, working_dir=wd))

    edges: dict[str, set[str]] = {}
    scripts = expand_reached_scripts(direct_scripts, candidates, root, edges_cache=edges)
    action_files = sorted(reached_action_files.values(), key=lambda p: p.parent.as_posix())
    return _Reached(workflows, action_files, yamls, scripts, candidates, edges)


def cmd_fetches(args: argparse.Namespace) -> int:
    root = Path(args.root).resolve()
    reached = _collect_all_reached(root)

    mapped: list[tuple[str, int, str, str, str]] = []
    failing: list[tuple[str, int, str, str]] = []

    def scan(rel: str, lines: list[str], covered: frozenset[int] | None) -> None:
        for line_no, line in enumerate(lines, start=1):
            if covered is not None and line_no not in covered:
                continue
            if not _matches_network_client_for_file(rel, line):
                continue
            disp, reason = classify_fetch_line(rel, line)
            if disp == "unmapped":
                failing.append((rel, line_no, line.strip(), reason))
            else:
                mapped.append((rel, line_no, disp, reason, line.strip()))

    for path in reached.workflows + reached.action_files:
        scan(path.relative_to(root).as_posix(), reached.yamls[path].lines, reached.yamls[path].step_lines)
    for script in sorted(reached.scripts):
        scan(script, (root / script).read_text(errors="replace").splitlines(), None)

    for rel, line_no, disp, reason, text in mapped:
        print(f"{disp}\t{rel}:{line_no}\t{reason}\t{text}")
    for rel, line_no, text, reason in failing:
        print(f"FAIL:unmapped\t{rel}:{line_no}\t{reason}\t{text}")

    if failing:
        print(f"# {len(failing)} unmapped fetch line(s) ({len(mapped)} mapped)", file=sys.stderr)
        return 1
    print(f"# 0 unmapped fetch lines ({len(mapped)} mapped)")
    return 0


# ---------------------------------------------------------------------------
# Subcommand: bun-installs
# ---------------------------------------------------------------------------

_BUN_INSTALL_CMD_RE = re.compile(r"\bbun\s+install\b")
_BUN_MESSAGE_RE = re.compile(r"^\s*(?:echo|printf|fail|refuse|die|note|say)\b")

# Scripts that have a `bun install --frozen-lockfile` line only inside a local-only branch
# never run by a hosted workflow step (e.g. --base-commit negative control).
BUN_INSTALL_NOT_HOSTED_LINES: tuple[tuple[str, str, str], ...] = (
    ("scripts/e2e/left-session-claims.sh", r'cd "\$base_work" && bun install --frozen-lockfile',
     "only runs under --base-commit (local negative control, never passed by e2e.yaml)"),
)


def _hosted_e2e_scripts(root: Path, reached: _Reached) -> set[str]:
    """Hosted scripts declared in .github/e2e-scripts.json (run by e2e.yaml) plus their transitive reach."""
    e2e_json = root / ".github/e2e-scripts.json"
    if not e2e_json.is_file():
        return set()
    try:
        data = json.loads(e2e_json.read_text())
    except (OSError, json.JSONDecodeError):
        return set()
    hosted_initial: set[str] = set()
    for row in data.get("hosted") or []:
        if isinstance(row, dict) and isinstance(row.get("script"), str):
            rel = f"scripts/e2e/{row['script']}"
            if rel in reached.candidates:
                hosted_initial.add(rel)
    return expand_reached_scripts(hosted_initial, reached.candidates, root, edges_cache=reached.edges)


def cmd_bun_installs(args: argparse.Namespace) -> int:
    root = Path(args.root).resolve()
    reached = _collect_all_reached(root)
    hosted_scripts = reached.scripts | _hosted_e2e_scripts(root, reached)

    rows: list[tuple[str, str, int, str]] = []
    failing: list[tuple[str, int, str]] = []

    def step_lines(path: Path) -> Iterator[tuple[int, str]]:
        y = reached.yamls[path]
        return ((n, line) for n, line in enumerate(y.lines, start=1) if n in y.step_lines)

    # 1. Workflow steps (run: spans)
    for wf in reached.workflows:
        rel = wf.relative_to(root).as_posix()
        for line_no, line in step_lines(wf):
            stripped = line.lstrip()
            if stripped.startswith("#"):
                continue
            if _INSTALL_FROZEN_BUN_CALL_RE.search(line):
                rows.append(("wrapped-frozen", rel, line_no, stripped))
                continue
            if not _BUN_INSTALL_CMD_RE.search(line):
                continue
            if _BUN_MESSAGE_RE.match(stripped):
                continue
            if "--lockfile-only" in line:
                rows.append(("lockfile-only", rel, line_no, stripped))
            elif "--frozen-lockfile" in line:
                rows.append(("FAIL:unwrapped-frozen", rel, line_no, stripped))
                failing.append((rel, line_no, stripped))
            else:
                rows.append(("non-frozen", rel, line_no, stripped))

    # 2. Actions
    for af in reached.action_files:
        rel = af.relative_to(root).as_posix()
        for line_no, line in step_lines(af):
            stripped = line.lstrip()
            if stripped.startswith("#") or _BUN_MESSAGE_RE.match(stripped):
                continue
            if _INSTALL_FROZEN_BUN_CALL_RE.search(line):
                rows.append(("wrapped-frozen", rel, line_no, stripped))
            elif _BUN_INSTALL_CMD_RE.search(line):
                if "--lockfile-only" in line:
                    rows.append(("lockfile-only", rel, line_no, stripped))
                elif "--frozen-lockfile" in line:
                    rows.append(("FAIL:unwrapped-frozen", rel, line_no, stripped))
                    failing.append((rel, line_no, stripped))

    # 3. All candidate repository scripts under .github/scripts, .github/actions, scripts/, packages/*/scripts/
    for rel in sorted(reached.candidates):
        if rel.endswith(LANGUAGE_SUFFIXES):
            continue
        in_heredoc: str | None = None
        for line_no, line in enumerate((root / rel).read_text(errors="replace").splitlines(), start=1):
            if in_heredoc is not None:
                if line.strip() == in_heredoc:
                    in_heredoc = None
                continue
            stripped = line.lstrip()
            if stripped.startswith("#"):
                continue
            m_hd = HEREDOC_START.match(line)
            if m_hd:
                in_heredoc = m_hd.group("end")
            if _BUN_MESSAGE_RE.match(stripped) or "|| fail " in line and not re.search(r"(?:&&|\|\||^|\()\s*(?:timeout\b[^&|;]*\s+)?bun\s+install\b", line):
                continue
            if rel == ".github/scripts/install-frozen-bun.sh" and _BUN_INSTALL_CMD_RE.search(line):
                rows.append(("wrapped-frozen", rel, line_no, stripped))
                continue
            if _INSTALL_FROZEN_BUN_CALL_RE.search(line):
                rows.append(("wrapped-frozen", rel, line_no, stripped))
                continue
            if not _BUN_INSTALL_CMD_RE.search(line):
                continue
            # Ignore shell error/help strings that only mention `bun install` inside quotes
            if re.search(r"\b(?:echo|printf|fail|refuse|die)\b[^\n]*bun\s+install", line) and not re.search(
                r"(?:^|[;&|(])\s*(?:timeout\b[^;&|]*\s+)?bun\s+install\b", line
            ):
                continue
            if "--lockfile-only" in line:
                rows.append(("lockfile-only", rel, line_no, stripped))
                continue
            is_explicit_not_hosted = any(
                rel.endswith(p) and re.search(rx, line) for p, rx, _ in BUN_INSTALL_NOT_HOSTED_LINES
            )
            if rel not in hosted_scripts or is_explicit_not_hosted:
                rows.append(("not-hosted", rel, line_no, stripped))
                continue
            if "--frozen-lockfile" in line:
                rows.append(("FAIL:unwrapped-frozen", rel, line_no, stripped))
                failing.append((rel, line_no, stripped))
            else:
                rows.append(("non-frozen", rel, line_no, stripped))

    for disp, rel, line_no, text in rows:
        print(f"{disp}\t{rel}:{line_no}\t{text}")
    if failing:
        print(f"# {len(failing)} unwrapped frozen bun install(s) ({len(rows)} total)", file=sys.stderr)
        return 1
    print(f"# 0 unwrapped frozen bun installs ({len(rows)} total)")
    return 0


# ---------------------------------------------------------------------------
# Subcommand: retries
# ---------------------------------------------------------------------------

_CURL_RETRY_RE = re.compile(r"\bcurl\b[^\n]*--retry\b")
_FOR_ATTEMPT_SH_RE = re.compile(r"^\s*for\s+attempt\s+in\b")
_FOR_ATTEMPT_PY_RE = re.compile(r"^\s*for\s+attempt\s+in\s+range\b")
# What a line of shell holds that starts no command of its own, blanked by _sh_parts: a quoted string, an escaped
# character, a comment (a `#` that starts a word), and a `bash -c` or `sh -c` with its script, whose commands
# _sh_parts reads apart: `script`, its argument as one word, or `open`, the rest of the line after a quote left open.
_SH_HIDDEN_RE = re.compile(
    r"""(?<![\w.-])(?:ba)?sh(?:\s+[-+]\w*o\s+\w+|\s+[-+][-\w]+)*?\s+-\w*c\s+"""
    r"""(?:(?P<script>(?:'[^']*'|"(?:[^"\\]|\\.)*"|\\.|[^\s'"\\;&|()<>])+)(?=[\s;&|()<>]|$)|['"](?P<open>.*))"""
    r"""|'[^']*'?|"(?:[^"\\]|\\.)*"?|\\.|(?<![^\s;&|()])#.*""")
# Where a command can start on a line of shell as _sh_parts shows it: the line's start, after `&&`, `||`, `;`, `|`,
# `&`, `(` or a `{` that opens no `${`, or after the word `then`, `do` or `else`.
_SH_COMMAND_START = r"(?:^|[;&|(]|(?<!\$)\{|(?<![^\s;&|(])(?:then|do|else)\b)\s*"
# A command that runs the command after its own options and arguments: `timeout` after its duration, `env` after its
# variables, `nice`, `xargs` and `time`. An option that takes its value as the next word is named, as
# workflow_paths._extract_clause_scripts names `env`'s and `timeout`'s.
_TEST_WRAPPER = (r"(?:timeout(?:\s+(?:-[ks]|--kill-after|--signal)\s+[^\s-]\S*|\s+-\S+)*\s+[^\s-]\S*"
                 r"|env(?:\s+-[uC]\s+[^\s-]\S*|\s+-\S+|\s+[A-Za-z_]\w*=\S*)*"
                 r"|nice(?:\s+-n\s+[^\s-]\S*|\s+-\S+)*"
                 r"|xargs(?:\s+-[adEILnPs]\s+[^\s-]\S*|\s+-\S+)*"
                 r"|time(?:\s+-[fo]\s+[^\s-]\S*|\s+-\S+)*)\s+")
# A command that runs a test: `bun test`, `go test`, `playwright test`, a `*.test.sh`, `vitest` outside a path or a
# package name (`@vitest/…`), the `harness-pool.sh` script, and `gotestsum` where it starts a command: after any variable
# assignments and any of _TEST_WRAPPER's commands, through `bunx` or `npx` or not. A command starts where
# _SH_COMMAND_START reads one, after `!`, a backquote or a quote that opens a script, and after `if`, `elif`, `while`,
# `until`, `exec` or `sudo`. A `gotestsum` in a word (`install-gotestsum`, `gotestsum-aarch64`), in a path, among a
# list's words or as another command's argument names a tool, and runs none.
TEST_COMMAND_RE = re.compile(
    r"\bbun\s+test\b|\bgo\s+test\b|[^\s\"']*\.test\.sh\b|\bharness-pool\.sh\b|\bplaywright\s+test\b"
    r"|(?<![\w@/.-])vitest(?![\w/.-])"
    r"|(?:" + _SH_COMMAND_START + r"|[!`]\s*|(?<![^\s;&|(!])(?:if|elif|while|until|exec|sudo)\b\s*|[\"'])"
    r"(?:[A-Za-z_]\w*=\S*\s+)*(?:" + _TEST_WRAPPER + r")*(?:(?:bunx|npx)\s+)?gotestsum(?![\w.:/\"'-])")
# A loop's first line, whatever its counter: a shell `for`, `while` or `until` where a command can start (its `do` on
# that line or the next, which a Python loop inside a heredoc has not), and a Python `for` or `while`. A shell loop
# ends at a `done` where a command can start.
_LOOP_SH_RE = re.compile(_SH_COMMAND_START + r"((?:for|while|until)\b)")
_LOOP_DONE_RE = re.compile(_SH_COMMAND_START + r"done\b")
_LOOP_DO_RE = re.compile(r"(?:^|[;\s])do(?:\s|$)")
_LOOP_PY_RE = re.compile(r"^\s*(?:for|while)\b.*:\s*(?:#.*)?$")
# The condition of a shell `while` or `until`, up to its `do`, and of a Python `while`, up to its colon.
_LOOP_CONDITION_RE = re.compile(r"^\s*(?:while|until)\b(.*?)(?:;\s*do\b|:\s*(?:#.*)?$|$)")
# A `break` or `continue` that ends an attempt on what ran before it: after `&&`, `||`, `;`, `then`, `else`, `do`, a
# Python `:` (an `if` of one line) or the start of a line (the body's lines are joined with " ; ").
_LOOP_LEAVE_RE = re.compile(r"(?:^|[;&|({:]\s*|\b(?:then|else|do)\s+)(?:break|continue)\b")
# Where Python runs a command: a call of subprocess's or os's that starts a process. A test among its arguments is
# TEST_COMMAND_RE's text, or the words of one as a list's items: ("go", "test"), ("playwright", "test"), or a list
# whose first item is "gotestsum", or whose "bunx" or "npx" item it follows.
_PY_PROCESS_RE = re.compile(
    r"\b(?:subprocess\.(?:run|call|check_call|check_output|Popen)|os\.(?:system|popen|exec\w*|spawn\w*))\s*\(")
_PY_TEST_WORDS_RE = re.compile(r"""["'](?:go|bun|playwright)["']\s*,\s*["']test["']"""
                               r"""|(?:[\[(]\s*|["'](?:bunx|npx)["']\s*,\s*)["']gotestsum["']""")
_GH_READ_CALL_RE = re.compile(r"\bgh_read\s+(.+)$")
_PULL_IMAGES_USES_RE = re.compile(r"uses:\s+\./(?:[^/]+/)*\.github/actions/pull-test-images\b")


def _sh_parts(line: str, closed: bool = False) -> Iterator[tuple[str, str, bool]]:
    """A line of shell, then each `bash -c` or `sh -c` script on it, through every level: its text, that text as
    _SH_COMMAND_START reads it (what _SH_HIDDEN_RE matches blanked to dots at the same offsets), and whether it ends
    before the line does."""
    yield line, _SH_HIDDEN_RE.sub(lambda hidden: "." * len(hidden[0]), line), closed
    for hidden in _SH_HIDDEN_RE.finditer(line):
        if hidden["script"]:
            for script in shlex.split(hidden["script"]):
                yield from _sh_parts(script, True)
        elif hidden["open"]:
            yield from _sh_parts(hidden["open"], closed)


def _sh_loops(lines: list[str], idx: int) -> Iterator[list[str]]:
    """Each shell loop that starts on line `idx` of `lines`, as the lines _sh_loop_starts and _extract_sh_loop_body
    read: its first line, from its `for`, `while` or `until` where a command can start to the end of the line, or of
    the `bash -c` or `sh -c` script it is in, then the lines after it unless that script ends on the line. A keyword
    in a word, in any other quoted string or in a comment starts no loop."""
    for text, shown, closed in _sh_parts(lines[idx]):
        for loop in _LOOP_SH_RE.finditer(shown):
            first = text[loop.start(1):]
            yield [first] if closed else [first, *lines[idx + 1:]]


def _extract_sh_loop_body(loop: list[str]) -> str:
    depth = 0
    body: list[str] = []
    for offset, line in enumerate(loop):
        stripped = line.lstrip()
        if stripped.startswith("#"):
            continue
        # A line's depth counts the loops that start and end on it, and in each of its `bash -c` scripts.
        shown = [part for _, part, _ in _sh_parts(stripped)]
        opens = sum(len(_LOOP_SH_RE.findall(part)) for part in shown)
        closes = sum(len(_LOOP_DONE_RE.findall(part)) for part in shown)
        if offset == 0:
            depth = max(1, opens) - closes
            if depth <= 0:
                body.append(stripped)
                break
            continue
        if depth >= 1 and not (opens == 0 and closes > 0 and stripped == "done"):
            body.append(stripped)
        depth += opens - closes
        if depth <= 0:
            break
    return " ; ".join(body)


def _sh_loop_starts(loop: list[str]) -> bool:
    """Whether a loop's lines (_sh_loops) start a shell loop: its `do` is on its first line, or the next line that is
    no comment starts with it."""
    if _LOOP_DO_RE.search(loop[0]):
        return True
    following = next((ln.strip() for ln in itertools.islice(loop, 1, None)
                      if ln.strip() and not ln.lstrip().startswith("#")), "")
    return bool(re.match(r"do(?:\s|$)", following))


def _test_run_at(text: str, python: bool) -> int | None:
    """Where a loop's text first runs a test, or None: a shell command TEST_COMMAND_RE names, or a Python call that
    starts a process (_PY_PROCESS_RE) with a test among its arguments, read to the call's closing parenthesis. Python's
    text that only names a test (a message, a file name it compares) runs none."""
    if not python:
        test = TEST_COMMAND_RE.search(text)
        return test.start() if test else None
    for call in _PY_PROCESS_RE.finditer(text):
        depth, end = 1, call.end()
        while end < len(text) and depth:
            depth += {"(": 1, ")": -1}.get(text[end], 0)
            end += 1
        arguments = text[call.end():end]
        if TEST_COMMAND_RE.search(arguments) or _PY_TEST_WORDS_RE.search(arguments):
            return call.start()
    return None


def _loop_repeats_test(header: str, body: str, python: bool) -> bool:
    """Whether a loop runs a test again on that test's status: its condition runs a test (a `while` or `until` that
    repeats it until it passes or fails), or its body runs one and, at or after it, breaks or continues. A shell loop
    of one line has its body after its `do`: the words a `for` goes over run nothing."""
    condition = _LOOP_CONDITION_RE.match(header)
    if condition and _test_run_at(condition.group(1), python) is not None:
        return True
    do = None if python or not body.startswith(header) else _LOOP_DO_RE.search(body)
    if do:
        body = body[do.end():]
    at = _test_run_at(body, python)
    return at is not None and bool(_LOOP_LEAVE_RE.search(body[at:]))


def _extract_py_loop_body(lines: list[str], start_idx: int) -> str:
    header = lines[start_idx]
    indent = len(header) - len(header.lstrip())
    body: list[str] = []
    for line in lines[start_idx + 1:]:
        if not line.strip() or line.lstrip().startswith("#"):
            continue
        cur_indent = len(line) - len(line.lstrip())
        if cur_indent <= indent:
            break
        body.append(line.strip())
    return " ; ".join(body)


def cmd_retries(args: argparse.Namespace) -> int:
    root = Path(args.root).resolve()
    reached = _collect_all_reached(root)
    # (path, its lines, the lines of its steps' uses: and run: where it is a workflow or an action file)
    targets: list[tuple[Path, list[str], frozenset[int] | None]] = []
    act_dir = root / ".github/actions"
    yaml_files = reached.workflows + (sorted(af for af in act_dir.rglob("action.y*ml") if af.is_file())
                                      if act_dir.is_dir() else [])
    for path in yaml_files:
        y = reached.yamls.get(path) or _read_yaml(path)
        targets.append((path, y.lines, y.step_lines))
    # Each shell and Python script under .github/actions and .github/scripts, and each script a step reaches, once.
    scripts = {sp for scripts_dir in (act_dir, root / ".github/scripts") if scripts_dir.is_dir()
               for sp in scripts_dir.rglob("*") if sp.is_file() and sp.suffix in {".sh", ".bash", ".py"}}
    scripts.update(root / rel for rel in reached.scripts)
    self_path = Path(__file__).resolve()
    for sp in sorted(scripts):
        if sp.resolve() != self_path and not is_test_script(sp.relative_to(root)):
            targets.append((sp, sp.read_text(errors="replace").splitlines(), None))
    found: list[tuple[str, str, int, str, bool]] = []  # (kind, rel, line_no, cmd_text, is_test)

    for path, lines, covered in targets:
        rel = path.relative_to(root).as_posix()
        for idx, line in enumerate(lines):
            line_no = idx + 1
            if covered is not None and line_no not in covered:
                continue
            stripped = line.lstrip()
            if not stripped or stripped.startswith("#"):
                continue

            if _PULL_IMAGES_USES_RE.search(line):
                found.append(("pull-test-images", rel, line_no, "docker pull (pull-test-images)", False))
                continue

            if _INSTALL_FROZEN_BUN_CALL_RE.search(line) and not re.match(r"^\s*(?:echo|printf)\b", stripped):
                cmd = stripped
                found.append(("install-frozen-bun", rel, line_no, cmd, bool(TEST_COMMAND_RE.search(cmd))))
                continue

            if _CURL_RETRY_RE.search(line) and not re.match(r"^\s*(?:echo|printf|die|note)\b", stripped):
                cmd = stripped
                found.append(("curl-retry", rel, line_no, cmd, bool(TEST_COMMAND_RE.search(cmd))))
                continue

            m_gh = _GH_READ_CALL_RE.search(line)
            if m_gh and not re.match(r"^\s*(?:echo|printf|die|note)\b", stripped):
                cmd = m_gh.group(1).strip()
                found.append(("gh_read", rel, line_no, cmd, bool(TEST_COMMAND_RE.search(cmd))))
                continue

            # A step's `run:` written on its key's line, not as a block scalar (`|`, `>`), is one line of shell: its
            # loop is read from the value as YAML reads it (a quoted one unquoted), and listed at the key's line.
            shell, at = lines, idx
            inline = re.match(r"\s*(?:-\s+)?run:\s+([^\s|>].*)$", line) if covered is not None else None
            if inline:
                try:
                    value = yaml.load(inline.group(1), Loader=YAML_LOADER)
                except yaml.YAMLError:
                    continue
                if not isinstance(value, str):
                    continue
                stripped = value.strip()
                shell, at = [stripped], 0
            python = path.suffix == ".py"
            if python:
                loops = [(stripped, _extract_py_loop_body(lines, idx))] if _LOOP_PY_RE.match(line) else []
            else:
                loops = [(loop[0], _extract_sh_loop_body(loop)) for loop in _sh_loops(shell, at)
                         if _sh_loop_starts(loop)]
            for header, body in loops:
                text = body if body.startswith(header) else f"{header.rstrip()} ; {body}"
                # A `for attempt` loop is listed, and fails on any test it runs; any other loop only where it
                # repeats one.
                if (_FOR_ATTEMPT_PY_RE if python else _FOR_ATTEMPT_SH_RE).match(header):
                    found.append(("attempt-loop", rel, line_no, text[:200], bool(TEST_COMMAND_RE.search(body))))
                elif _loop_repeats_test(header, body, python):
                    found.append(("attempt-loop", rel, line_no, text[:200], True))
    failures = [row for row in found if row[4]]
    for kind, rel, line_no, cmd, is_test in found:
        tag = "FAIL:test-retry" if is_test else "ok"
        print(f"{tag}\t{kind}\t{rel}:{line_no}\t{cmd}")
    if failures:
        print(f"# {len(failures)} retry construct(s) repeat a test ({len(found)} total)", file=sys.stderr)
        return 1
    print(f"# 0 retries around tests ({len(found)} retry construct(s) checked)")
    return 0


# ---------------------------------------------------------------------------
# Subcommand: pairs, the second paths
# ---------------------------------------------------------------------------

# A guard reads the runner's trace of its own job (.github/scripts/first-try-cut.sh), which a job in a container
# reaches only through this directory, mounted read-only at the same path.
RUNNER_HOME = "/home/runner/actions-runner"
GUARD_SCRIPT = "first-try-cut.sh"
# The env of a guard written in its own step, in a job where no checkout has run yet (ci-job-dispatch-two-builds.yaml).
GUARD_ENV = ("FIRST_STEP", "FIRST_STEP_MINUTES")
TOOL_FALLBACK_FILES = ("ci-job-tool-fallback.yaml", "ci-job-tool-fallback-arm.yaml")
_GUARD_IF_RE = re.compile(r"^steps\.([A-Za-z0-9_-]+)\.outcome != 'success'$")
_CUT_IF_RE = re.compile(r"^steps\.([A-Za-z0-9_-]+)\.outputs\.cut == 'true'$")
_FETCH_ARTIFACT_RE = re.compile(r"\bdispatch-browser-fetch-artifact\.sh\b")


def _condition(step: dict[str, Any]) -> str:
    """A step's `if:`, with any ${{ }} around it taken off and its white space folded; "" for none."""
    raw = step.get("if")
    if raw is None:
        return ""
    text = str(raw).strip()
    m = _EXPR_RE.match(text)
    return one_line(m.group(1) if m else text)


def _continues_on_error(step: dict[str, Any]) -> bool:
    coe = step.get("continue-on-error")
    return coe is not None and coe is not False and str(coe).strip().lower() != "false"


def _step_source(step: dict[str, Any]) -> str | None:
    """What a step reads where a second read can read the same: this repository's checkout at a repository, ref and
    path, or an artifact of this run by its name, through actions/download-artifact or dispatch-browser-fetch-artifact.sh
    <out-dir> <artifact-name>. None for any other step."""
    uses = str(step.get("uses") or "").strip().split("@", 1)[0]
    with_map = step.get("with") if isinstance(step.get("with"), dict) else {}
    if uses == "actions/checkout":
        return "checkout " + json.dumps([str(with_map.get(k) or "") for k in ("repository", "ref", "path")])
    if uses == "actions/download-artifact":
        return f"artifact {with_map['name']}" if with_map.get("name") else None
    for line in shell_lines(str(step.get("run") or "")):
        if not _FETCH_ARTIFACT_RE.search(line):
            continue
        try:
            words = shlex.split(line)
        except ValueError:
            return None
        for k, word in enumerate(words):
            if Path(word).name == "dispatch-browser-fetch-artifact.sh" and len(words) > k + 2:
                return f"artifact {words[k + 2]}"
    return None


def _guard_target(step: dict[str, Any]) -> tuple[str, str] | None:
    """The display name and the minutes a guard looks for in the runner's trace: the two arguments of first-try-cut.sh
    in its `run:`, or its env's FIRST_STEP and FIRST_STEP_MINUTES where it makes the read in its own text."""
    for line in shell_lines(str(step.get("run") or "")):
        try:
            words = shlex.split(line)
        except ValueError:
            continue
        for k, word in enumerate(words):
            if Path(word).name == GUARD_SCRIPT:
                given = words[k + 1:k + 3]
                return (given[0], given[1]) if len(given) == 2 else None
    env = step.get("env") if isinstance(step.get("env"), dict) else {}
    if all(name in env for name in GUARD_ENV):
        return str(env[GUARD_ENV[0]]), str(env[GUARD_ENV[1]])
    return None


def _mounts_runner_home(job: dict[str, Any]) -> bool:
    """Whether a job's container mounts the runner's home read-only at the same path."""
    container = job.get("container")
    volumes = container.get("volumes") if isinstance(container, dict) else None
    for volume in volumes if isinstance(volumes, list) else []:
        parts = str(volume).strip().split(":")
        if len(parts) == 3 and parts[0] == RUNNER_HOME and parts[1] == RUNNER_HOME and "ro" in parts[2].split(","):
            return True
    return False


def _minutes(limit: int | None) -> str:
    return f"{limit}m" if limit is not None else "none"


def cmd_pairs(args: argparse.Namespace) -> int:
    root = Path(args.root).resolve()
    failures: list[str] = []
    pairs = installs = 0
    for wf in _workflow_files(root):
        rel = wf.relative_to(root).as_posix()
        doc = _load_yaml_file(wf)
        jobs = doc.get("jobs") if isinstance(doc, dict) else None
        for job_id_raw, job in jobs.items() if isinstance(jobs, dict) else []:
            steps = job.get("steps") if isinstance(job, dict) else None
            if not isinstance(steps, list):
                continue
            steps = [s if isinstance(s, dict) else {} for s in steps]
            where = f"{rel}::{job_id_raw}"

            def label(k: int) -> str:
                return f"{where} step {k + 1} ({step_display_name(steps[k])})"

            for i, first in enumerate(steps):
                source = _step_source(first) if _continues_on_error(first) else None
                j = next((j for j in range(i + 1, len(steps)) if source and _step_source(steps[j]) == source), None)
                if j is None:
                    continue
                pairs += 1
                second = steps[j]
                name = step_display_name(first)
                first_id = str(first.get("id") or "").strip()
                limit = _parse_int(first.get("timeout-minutes"))
                second_limit = _parse_int(second.get("timeout-minutes"))
                outcome = re.compile(rf"\bsteps\.{re.escape(first_id)}\.(?:outcome|conclusion)\b") if first_id else None
                cut = _CUT_IF_RE.match(_condition(second))
                guard = next((k for k in range(i + 1, j) if cut and str(steps[k].get("id") or "").strip() == cut.group(1)),
                             None)
                target = _guard_target(steps[guard]) if guard is not None else None
                if cut is None:
                    failures.append(f"{label(j)}: a second path to the source of {label(i)}, run on "
                                    f"{_condition(second) or 'no condition'!r}: the first step's outcome alone, not a "
                                    "guard's cut")
                elif guard is None:
                    failures.append(f"{label(j)}: runs on the cut of {cut.group(1)}, which is no step between it and "
                                    f"{label(i)}")
                else:
                    guard_if = _GUARD_IF_RE.match(_condition(steps[guard]))
                    if guard_if is None or guard_if.group(1) != first_id:
                        failures.append(f"{label(guard)}: the guard runs on "
                                        f"{_condition(steps[guard]) or 'no condition'!r}, not on "
                                        f"steps.{first_id}.outcome != 'success'")
                    if target is None:
                        failures.append(f"{label(guard)}: the guard names no display name and limit to look for "
                                        f"({GUARD_SCRIPT} <name> <minutes>, or env {' and '.join(GUARD_ENV)})")
                    elif target[0] != name or _parse_int(target[1]) is None or _parse_int(target[1]) != limit:
                        failures.append(f"{label(guard)}: the guard looks for {target[0]!r} after {target[1]} minutes, "
                                        f"and its first step is {name!r} with a limit of {_minutes(limit)}")
                    same_name = [k for k, s in enumerate(steps) if k != i and step_display_name(s) == name]
                    if same_name:
                        failures.append(f"{label(i)}: a guarded first step whose display name is also that of step(s) "
                                        f"{', '.join(str(k + 1) for k in same_name)} of its job, whose timeout its "
                                        "guard cannot tell from its own")
                    if job.get("container") is not None and not _mounts_runner_home(job):
                        failures.append(f"{label(guard)}: a guard in a job with a container: that does not mount the "
                                        f"runner's home ({RUNNER_HOME}:{RUNNER_HOME}:ro), so it finds no trace")
                for k in range(i + 1, j):
                    if k != guard and outcome is not None and outcome.search(_condition(steps[k])):
                        failures.append(f"{label(k)}: a step of the second path to the source of {label(i)}, run on "
                                        f"{_condition(steps[k])!r}: the first step's outcome alone, not a guard's cut")
                for k, what in ((i, "first step"), (j, "second path")):
                    if _parse_int(steps[k].get("timeout-minutes")) is None:
                        failures.append(f"{label(k)}: the {what} of a pair has no limit of its own")
                looks = f"looks for {target[0]!r} after {target[1]}m" if target else "looks for nothing"
                guard_text = f"step {guard + 1} ({step_display_name(steps[guard])}) {looks}" if guard is not None else "none"
                print(f"pair\t{where}\tfirst=step {i + 1} ({name}) limit={_minutes(limit)}\tguard={guard_text}\t"
                      f"second=step {j + 1} ({step_display_name(second)}) limit={_minutes(second_limit)}")

            if wf.name not in TOOL_FALLBACK_FILES:
                continue
            for k, step in enumerate(steps):
                action = LOCAL_ACTION.match(str(step.get("uses") or "").strip())
                if action is None or not (action.group(1).startswith("install-") or action.group(1) == "setup-bun"):
                    continue
                installs += 1
                step_id = str(step.get("id") or "").strip()
                own = _parse_int(step.get("timeout-minutes"))
                readers = []
                if step_id:
                    read = re.compile(rf"\bsteps\.{re.escape(step_id)}\.(?:outcome|conclusion)\b")
                    readers = [f"step {n + 1} ({step_display_name(s)})" for n, s in enumerate(steps)
                               if n > k and read.search(json.dumps(s, default=str))]
                    for n in range(k + 1, len(steps)):
                        given = _given_limit(steps[n], read)
                        if given is not None and (_parse_int(given[1]) is None or _parse_int(given[1]) != own):
                            failures.append(f"{label(n)}: holds {label(k)} to the bound of a limit of {given[1]} "
                                            f"minutes ({given[0]}), and that install's own limit is {_minutes(own)}: "
                                            f"the bound a timed install is read against follows its own limit")
                if readers:
                    read_by = "; ".join(readers)
                elif _continues_on_error(step):
                    read_by = "nothing, and it continues on error"
                else:
                    read_by = "nothing: it does not continue on error, so the job fails when it fails"
                print(f"install\t{where}\tstep {k + 1} ({step_display_name(step)}){f' id={step_id}' if step_id else ''}\t"
                      f"limit={_minutes(_parse_int(step.get('timeout-minutes')))}\tread by: {read_by}")

    for line in failures:
        print(f"FAIL: {line}")
    print(f"# {pairs} pair(s) of a first step and a second path to its source, {installs} tool-fallback install(s), "
          f"{len(failures)} failure(s)")
    return 1 if failures else 0


# The two readers of a timed install of ci-job-tool-fallback.yaml that hold it to a bound derived from its own limit
# (`.github/scripts/ci-tools-proof.sh#install_bound`): `report`, given the limit as --limit-minutes, and the control
# over the installs with nowhere to go, given it as the env entry <NAME>_LIMIT_MINUTES beside the <NAME> that reads
# the install's outcome.
_REPORT_RE = re.compile(r"\bci-tools-proof\.sh\s+report\b")
_NOWHERE_RE = re.compile(r"\btool-fallback-nowhere-controls\.sh\b")
_LIMIT_ARG_RE = re.compile(r"--limit-minutes[= ](\S+)")


def _given_limit(step: dict[str, Any], read: re.Pattern[str]) -> tuple[str, str] | None:
    """Where a step that holds an install to the bound of its limit names that limit, and the limit it names: `report`'s
    --limit-minutes, or the control's env entry <NAME>_LIMIT_MINUTES beside the <NAME> that reads the install's outcome
    (`missing` where it names none); None for any other step."""
    run = str(step.get("run") or "")
    if _REPORT_RE.search(run) and read.search(run):
        m = _LIMIT_ARG_RE.search(run)
        return "its --limit-minutes", m.group(1) if m else "missing"
    env = step.get("env") if isinstance(step.get("env"), dict) else {}
    if _NOWHERE_RE.search(run):
        for name, value in env.items():
            if read.search(str(value)):
                return f"its env's {name}_LIMIT_MINUTES", str(env.get(f"{name}_LIMIT_MINUTES", "missing"))
    return None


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


# ---------------------------------------------------------------------------
# The join: each run's steps, paired with the steps of its leaf job in the files at the run's head
# ---------------------------------------------------------------------------

LONG_DAYS = 30  # the second reading, of the files whose steps have no successful run in the first
# The steps the runner adds to a job's own, which pair with no step of the file: these by name, and each step whose
# name starts with "Pre " or "Post " where it does not agree with the file's next step.
RUNNER_STEPS = frozenset({"Set up job", "Initialize containers", "Stop containers", "Complete job"})
_RUNNER_PREFIXES = ("Pre ", "Post ")
_EXPRESSION_RE = re.compile(r"\$\{\{(.*?)\}\}", re.S)
_QUOTED_RE = re.compile(r"'((?:[^']|'')*)'")
_LOG_TIME_RE = re.compile(r"^\ufeff?(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(\.\d+)?Z ")

_TMUX_APT = "run:sudo apt-get update && sudo apt-get install -y --no-install-recommends tmux"
_ZSH_APT = "run:sudo apt-get update && sudo apt-get install -y --no-install-recommends zsh"
_NATS_IMAGE = "ghcr.io/cybermonklabs/legion/ci@sha256:5498ba57b9471840be3d15b033a4eec554d1c02fa6c2cc0ca2d888637f6c6e2f"
_STACK_PG_IMAGE = "ghcr.io/cybermonklabs/legion/ci@sha256:2358fcba361ed2233a5ed81b5fe4ca779ccb304120ce531a3bf51c0ed7e2bc11"
_PLAYWRIGHT_IMAGE = "ghcr.io/cybermonklabs/legion/ci@sha256:2f05f8a734509a7b3f26a912639488ee08f58a7b292d14d62271bcff9038768f"


def _pull(image: str) -> str:
    """The identity of a step that pulls one image through pull-test-images."""
    return "uses:./.github/actions/pull-test-images|with=" + json.dumps({"images": image}, separators=(",", ":"))


_NATS_PULL = _pull(_NATS_IMAGE)
_PULL_AGAIN = "the pull went behind pull-test-images, which pulls again within 120 s"
_E2E_APT_OLD = ("run:sudo apt-get update # Each word is one package name of .github/e2e-scripts.json. "
                "# shellcheck disable=SC2086 sudo apt-get install -y --no-install-recommends $PACKAGES")
_E2E_APT_NEW = ('run:packages=() # Each word is one package name of .github/e2e-scripts.json. for package in '
                '$PACKAGES; do [ "$package" = tmux ] || packages+=("$package") done sudo apt-get update '
                'sudo apt-get install -y --no-install-recommends "${packages[@]}"')

# The jobs whose frozen install went behind install-frozen-bun.sh 90 (by its leaf file), each keeping its display
# name; the two of ci-job-proof-sdk-offline.yaml are known by their `id`, which did not change.
_FROZEN_INSTALL_JOBS: tuple[tuple[str, str], ...] = (
    ("ci-caches-changes.yaml", "fill"), ("ci-job-broker-client.yaml", "broker-client"),
    ("ci-job-conflicts-script.yaml", "conflicts-script"), ("ci-job-contracts.yaml", "contracts"),
    ("ci-job-dispatch-two-builds.yaml", "dispatch-two-builds"),
    ("ci-job-dispatch-two-builds.yaml", "dispatch-two-builds-same"),
    ("ci-job-dispatch-ui.yaml", "dispatch-ui"), ("ci-job-dispatch-ui.yaml", "dispatch-ui-harness"),
    ("ci-job-envoy-client.yaml", "envoy-client"), ("ci-job-envoy-e2e-local.yaml", "envoy-e2e-local"),
    ("ci-job-envoy-go-build.yaml", "envoy-go-build"), ("ci-job-envoy-go-checks.yaml", "envoy-go-checks"),
    ("ci-job-envoy-session-stall.yaml", "envoy-session-stall"), ("ci-job-lint.yaml", "lint"),
    ("ci-job-pi-envoy.yaml", "pi-envoy"), ("ci-job-pi-legion.yaml", "pi-legion"),
    ("ci-job-pi-legion.yaml", "pi-legion-build"), ("ci-job-pi-shared.yaml", "pi-shared"),
    ("ci-job-plugin-pack.yaml", "plugin-pack"), ("ci-job-plugin-pack.yaml", "step-models-chain"),
    ("ci-job-test-fixtures.yaml", "test-fixtures"), ("ci-job-test.yaml", "test"), ("ci-job-test.yaml", "tooling-checks"),
    ("ci.yaml", "changes"), ("dispatch-browser-nightly.yaml", "re-record"),
    ("dispatch-browser.yaml", "shard"), ("dispatch-browser.yaml", "alone"), ("dispatch-browser.yaml", "multiprocess"),
    ("dispatch-browser.yaml", "embedder"), ("dispatch-browser.yaml", "visual"), ("dispatch-browser.yaml", "merge"),
    ("dispatch-unit-repeat.yaml", "repeat"), ("docs-site.yaml", "build"), ("e2e.yaml", "proof"),
    ("release-envoy-listener.yaml", "build"), ("release-envoy-listener.yaml", "docker"),
    ("release.yaml", "pi_envoy_build"), ("release.yaml", "pi_legion_build"), ("release.yaml", "claude_envoy_build"),
)

# ALIASES: an identity a step had in the window, mapped to the head's identity of the same step, with the reason it
# changed: (leaf file, job id, the identity in the window, the identity at the head, the reason). The ordinal stays.
# A step's samples under its old identity count as the head step's. A row whose two identities are `name:` and the
# step's display name (_by_name) maps the step of that name in its job, at any revision whose key the head lacks, to
# the head's step of that name: a named step whose commands changed, in as many versions as the window holds. For
# each head step with no successful run, `limits` prints the identities of its job that have samples but no step at
# the head: the rows this table may lack.
_NAMED = "name:"


def _by_name(file: str, job: str, display: str, why: str) -> tuple[str, str, str, str, str]:
    """An ALIASES row for a step that kept its display name while its commands changed."""
    return (file, job, _NAMED + display, _NAMED + display, why)


_PUSH_READ = ("be299c5aa made the read of the pushed manifest stop at once on a permanent answer, and 0dceb4f2e read "
              "it again on manifest unknown after the push")

ALIASES: tuple[tuple[str, str, str, str, str], ...] = (
    ("ci-job-claude-envoy.yaml", "claude-envoy", "run:bun install --frozen-lockfile",
     "run:.github/scripts/install-frozen-bun.sh 90", "#6900 put the frozen install behind install-frozen-bun.sh 90"),
    ("dispatch-browser.yaml", "dashboard", "run:bun install --frozen-lockfile",
     "run:.github/scripts/install-frozen-bun.sh 105", "#6900 put the frozen install behind install-frozen-bun.sh 105"),
    ("ci-job-daemon-go.yaml", "daemon-go-legs", _TMUX_APT, "uses:./.github/actions/install-tmux",
     "#6900 moved the apt install of tmux into install-tmux"),
    ("ci-job-daemon-go.yaml", "daemon-go-race-legs", _TMUX_APT, "uses:./.github/actions/install-tmux",
     "#6900 moved the apt install of tmux into install-tmux"),
    ("ci-job-pi-envoy.yaml", "pi-envoy", _TMUX_APT, "uses:./.github/actions/install-tmux",
     "#6900 moved the apt install of tmux into install-tmux"),
    ("ci-job-claude-envoy.yaml", "claude-envoy", _ZSH_APT, "uses:./.github/actions/install-zsh",
     "#6900 moved the apt install of zsh into install-zsh"),
    ("ci-job-dispatch-ui.yaml", "dispatch-ui-harness", _ZSH_APT, "uses:./.github/actions/install-zsh",
     "#6900 moved the apt install of zsh into install-zsh"),
    ("ci-job-claude-envoy.yaml", "claude-envoy", f"run:docker pull {_NATS_IMAGE}", _NATS_PULL,
     "#6900 put the pull behind pull-test-images, which pulls again"),
    ("ci-job-envoy-client.yaml", "envoy-client", f"run:docker pull {_NATS_IMAGE}", _NATS_PULL,
     "#6900 put the pull behind pull-test-images, which pulls again"),
    ("dispatch-browser.yaml", "multiprocess", f"run:docker pull {_STACK_PG_IMAGE}", _pull(_STACK_PG_IMAGE),
     f"f8294810e: {_PULL_AGAIN}"),
    ("dispatch-browser.yaml", "embedder", f"run:docker pull {_STACK_PG_IMAGE}", _pull(_STACK_PG_IMAGE),
     f"f8294810e: {_PULL_AGAIN}"),
    ("dispatch-browser.yaml", "visual", f"run:docker pull {_PLAYWRIGHT_IMAGE}", _pull(_PLAYWRIGHT_IMAGE),
     f"f8294810e: {_PULL_AGAIN}"),
    ("dispatch-browser.yaml", "visual", f"run:docker pull {_STACK_PG_IMAGE}", _pull(_STACK_PG_IMAGE),
     f"f8294810e: {_PULL_AGAIN}"),
    ("dispatch-unit-repeat.yaml", "repeat", _ZSH_APT, "uses:./.github/actions/install-zsh",
     "f8294810e moved the apt install of zsh into install-zsh"),
    ("e2e.yaml", "proof", _E2E_APT_OLD, _E2E_APT_NEW,
     "f8294810e moved tmux out of the apt step into install-tmux"),
    *((file, job, "run:bun install --frozen-lockfile", "run:.github/scripts/install-frozen-bun.sh 90",
       "d62ba6b64 put the frozen install behind install-frozen-bun.sh") for file, job in _FROZEN_INSTALL_JOBS),
    ("ci-job-envoy-go-race-api.yaml", "envoy-go-race-api-legs", "run:bun install --frozen-lockfile",
     "run:.github/scripts/install-frozen-bun.sh 90",
     "#7157 put the frozen install #4173 added behind install-frozen-bun.sh 90"),
    _by_name("ci-job-daemon-go.yaml", "daemon-go-race-legs",
             "Install PostgreSQL 18 and pgvector (the launcher's TestPGDisk tests)",
             "be299c5aa put the signing key's fetch behind install-pgdg-key.sh"),
    *(_by_name("ci-job-dispatch-two-builds.yaml", job,
               "Fetch main's history and the release tags, without their files",
               "8255c2c14 put the history's fetch behind gh_read, and 0dceb4f2e asks for --unshallow in each attempt")
      for job in ("dispatch-two-builds", "dispatch-two-builds-same")),
    _by_name("dispatch-browser.yaml", "multiprocess", "Fetch main's history and the release tags, without their files",
             "#7053 copied the two-builds job's history fetch before 8255c2c14 put it behind gh_read, and #7157 "
             "puts the copy behind gh_read too"),
    _by_name("ci-job-lint.yaml", "lint",
             "Check every shell file the change adds or edits with ShellCheck at error severity",
             "8255c2c14 put the base commit's fetch behind gh_read"),
    _by_name("image-candidate.yaml", "listener", "Push the candidate", _PUSH_READ),
    ("image-candidate.yaml", "listener",
     'uses:actions/download-artifact|with={"github-token":"${{ github.token }}","path":"${{ runner.temp }}/oci",'
     '"pattern":"${{ matrix.artifact }}-*","run-id":"${{ github.event.workflow_run.id }}"}',
     'uses:actions/download-artifact|with={"github-token":"${{ github.token }}","merge-multiple":true,'
     '"path":"${{ runner.temp }}/oci","pattern":"${{ matrix.artifact }}-*","run-id":"${{ github.event.workflow_run.id }}"}',
     "#7157 sets merge-multiple, so a leg's lone archive lands where the push counts it"),
    *(_by_name("release-envoy-listener.yaml", job, "Push the archive by its digest", _PUSH_READ)
      for job in ("docker_push", "merge_window_push")),
    _by_name("release.yaml", "worker_image_release", "Tag the worker image with the legion version",
             "be299c5aa put the tag's read-back behind release-push.sh registry-read, and 0dceb4f2e reads it again on "
             "manifest unknown after the write"),
    # Each report step passes its install's own limit as --limit-minutes, so its case's bound follows that limit.
    *(_by_name("ci-job-tool-fallback.yaml", "tool-fallback", f"Read the {case} case",
               "#7157 passes the install's own limit to ci-tools-proof.sh report as --limit-minutes")
      for case in (f"{tool}-{source}" for tool in ("jj", "crane", "changie", "bun", "elan", "uv", "pulumi-docker",
                                                   "pulumi-cli", "helm", "gotestsum")
                   for source in ("primary", "second-source"))),
)
_ALIAS_MAP = {(f".github/workflows/{file}", job, old): (new, why) for file, job, old, new, why in ALIASES}

# The longest successful run of each step kind in the merge-group jobs of the spec's window (its Design, "Step
# limits"), in seconds: the value of a step with no successful run in 30 days.
STEP_KINDS: dict[str, int] = {
    "Install tmux": 38,
    "Install zsh": 34,
    "Pull … image(s)": 214,
    "actions/cache/restore": 405,
    "actions/checkout": 58,
    "actions/setup-go": 111,
    "setup-bun": 112,
    "install-omp": 31,
    "the other install-* actions": 65,
    "bun install --frozen-lockfile": 870,
}
_PULL_IMAGES_NAME_RE = re.compile(r"\bpull\b.*\bimages?\b", re.I)
_FROZEN_INSTALL_RE = re.compile(r"\bbun\s+install\b[^\n]*--frozen-lockfile\b|\binstall-frozen-bun\.sh\b")


def step_kind(r: StepRecord) -> str | None:
    """The kind of the spec's table a step is of, by its action, its name or its command; None for another."""
    base = r.uses.split("@", 1)[0]
    m = LOCAL_ACTION.match(r.uses)
    action = m.group(1) if m else None
    if action == "install-tmux" or r.display_name == "Install tmux":
        return "Install tmux"
    if action == "install-zsh" or r.display_name == "Install zsh":
        return "Install zsh"
    if action == "pull-test-images" or _PULL_IMAGES_NAME_RE.search(r.display_name):
        return "Pull … image(s)"
    if base in ("actions/cache/restore", "actions/checkout", "actions/setup-go"):
        return base
    if action == "setup-bun" or base == "oven-sh/setup-bun":
        return "setup-bun"
    if action == "install-omp":
        return "install-omp"
    if action and action.startswith("install-"):
        return "the other install-* actions"
    if not r.uses and _FROZEN_INSTALL_RE.search(r.run):
        return "bun install --frozen-lockfile"
    return None


def step_command(uses: str, run: str) -> str:
    """The same-command rule's key: a step's action without its @ref, else its run text with the white space folded."""
    if uses.strip():
        return "uses:" + uses.strip().split("@", 1)[0]
    return "run:" + one_line(run)


def _scalar_text(value: Any) -> str | None:
    """A matrix value as GitHub writes it into a name; None for a mapping or a list."""
    if isinstance(value, bool):
        return "true" if value else "false"
    if value is None:
        return ""
    if isinstance(value, (int, float, str)):
        return str(value)
    return None


def _name_pattern(template: str, leg: dict[str, Any] | None, quoted: bool = False) -> str:
    """A regex for GitHub's rendering of a name: each ${{ matrix.<key> }} as the leg's value where the leg is known,
    each other ${{ … }} as any text, the white space folded. With `quoted`, an expression that holds quoted strings
    is one of them, as `${{ cond && 'a' || 'b' }}` is: the job names of ci.yaml's pr-title and ci-ok are such."""
    template = one_line(template)
    parts, pos = [], 0
    for m in _EXPRESSION_RE.finditer(template):
        parts.append(re.escape(template[pos:m.start()]))
        ref = _MATRIX_REF_RE.match(m.group(1))
        value = _scalar_text(leg[ref.group(1)]) if leg is not None and ref and ref.group(1) in leg else None
        strings = [s.replace("''", "'") for s in _QUOTED_RE.findall(m.group(1))] if quoted and not ref else []
        if value is not None:
            parts.append(re.escape(value))
        elif strings:
            parts.append(f"(?:{'|'.join(re.escape(s) for s in strings)})")
        else:
            parts.append(".*")
        pos = m.end()
    parts.append(re.escape(template[pos:]))
    return "".join(parts)


@dataclass
class _DefStep:
    """One step of a job, as a file at some revision writes it."""
    identity: str
    ordinal: int
    pattern: re.Pattern[str]  # its display name, each ${{ … }} as any text
    display: str
    coe: bool  # it continues on error
    command: str


@dataclass
class _DefJob:
    """One job of a file at some revision: the file it calls, or its steps; and the names GitHub gives it."""
    job_id: str
    calls: str | None
    names: list[tuple[re.Pattern[str], str, bool]]  # its name on each leg, the leg's label, whether it holds no `.*`
    loose: re.Pattern[str]  # its name with each expression, and the matrix's suffix, as any text
    steps: list[_DefStep]


def _compile_jobs(name: str, text: str | None, e2e_text: str | None) -> dict[str, _DefJob] | None:
    """The jobs of a workflow file's text as the join reads them; None for a text that holds no jobs. A job's name on
    a leg is its `name:` with the leg's values (an expression of quoted strings one of them), or GitHub's default:
    the job id, then the leg's values in brackets (also after a `name:` that names no matrix value)."""
    if text is None:
        return None
    try:
        doc = yaml.load(text, Loader=YAML_LOADER)
    except yaml.YAMLError:
        return None
    jobs = doc.get("jobs") if isinstance(doc, dict) else None
    if not isinstance(jobs, dict):
        return None
    path = f".github/workflows/{name}"
    out: dict[str, _DefJob] = {}
    for job_id_raw, job in jobs.items():
        if not isinstance(job, dict):
            continue
        job_id = str(job_id_raw)
        m = _LOCAL_WORKFLOW_RE.match(str(job.get("uses", "")).strip())
        steps_raw = job.get("steps")
        if m is None and not isinstance(steps_raw, list):
            continue
        strategy = job.get("strategy")
        has_matrix = isinstance(strategy, dict) and strategy.get("matrix") is not None
        legs = _expand_matrix_legs(job, path, None, e2e_text) if has_matrix else [{}]
        template = str(job.get("name") or job_id)
        refs = [r.group(1) for r in (_MATRIX_REF_RE.match(e.group(1)) for e in _EXPRESSION_RE.finditer(template)) if r]
        names: list[tuple[re.Pattern[str], str, bool]] = []
        for leg in legs or []:
            pattern = _name_pattern(template, leg, quoted=True)
            values = [_scalar_text(v) for v in leg.values()]
            if leg and not refs:
                if all(v is not None for v in values):
                    pattern += re.escape(f" ({', '.join(v for v in values if v is not None)})")
                else:
                    pattern += r" \(.*\)"
            label = ", ".join(f"{k}={_scalar_text(leg[k])}" for k in (refs or list(leg))
                              if k in leg and _scalar_text(leg[k]) is not None)
            names.append((re.compile(pattern), label, ".*" not in pattern))
        loose = re.compile(_name_pattern(template, None) + (r"(?: \(.*\))?" if has_matrix and not refs else ""))
        steps: list[_DefStep] = []
        counts: dict[str, int] = {}
        for step in steps_raw if isinstance(steps_raw, list) else []:
            if not isinstance(step, dict):
                continue
            ident = step_identity(step)
            counts[ident] = counts.get(ident, 0) + 1
            display = step_display_name(step)
            steps.append(_DefStep(ident, counts[ident], re.compile(_name_pattern(display, None)), display,
                                  _continues_on_error(step),
                                  step_command(str(step.get("uses") or ""), str(step.get("run") or ""))))
        out[job_id] = _DefJob(job_id, m.group(1) if m else None, names, loose, steps)
    return out


class _Answers:
    """Answer files of a cache, parsed, the last few kept: a run's next pages and the blobs of one head are mostly in
    the answer read just before."""

    def __init__(self, cache: Path, size: int) -> None:
        self.cache, self.size = cache, size
        self.kept: dict[str, Any] = {}

    def get(self, name: str) -> Any:
        if name in self.kept:
            answer = self.kept.pop(name)
        else:
            try:
                body = (self.cache / name).read_bytes()
                answer = json.loads(body) if body else None
            except (FileNotFoundError, ValueError):
                answer = None
            if len(self.kept) >= self.size:
                del self.kept[next(iter(self.kept))]
        self.kept[name] = answer
        return answer


class _Definitions:
    """The workflow files at each head of a reading, each blob compiled once while it is among the COMPILED_KEPT
    used last: the runs come in the order of their steps answers, close in time, so their heads share most blobs."""
    COMPILED_KEPT = 256
    RESOLVED_KEPT = 100_000

    def __init__(self, reading: dict[str, Any], answers: _Answers) -> None:
        self.heads = reading.get("heads") or {}
        self.blobs = reading.get("blobs") or {}
        self.answers = answers
        self.compiled: dict[tuple[str, str | None], dict[str, _DefJob] | None] = {}
        self._files: dict[tuple[Any, ...], int] = {}  # the blobs of a head's files -> their number
        self.signatures: dict[str, int] = {}  # a head -> the number of its files' blobs
        self.resolved: dict[tuple[int, str, str], tuple[str, _DefJob, str] | None] = {}

    def _text(self, oid: str | None) -> str | None:
        name = self.blobs.get(oid) if oid else None
        answer = self.answers.get(name) if name else None
        node = (((answer or {}).get("data") or {}).get("repository") or {}).get(f"b{oid}")
        return node.get("text") if isinstance(node, dict) and not node.get("isTruncated") else None

    def jobs(self, head: str, name: str) -> dict[str, _DefJob] | None:
        h = self.heads.get(head) or {}
        oid = (h.get("workflows") or {}).get(name)
        if oid is None:
            return None
        e2e = h.get("e2e_scripts") if name == "e2e.yaml" else None
        key = (oid, e2e)
        if key in self.compiled:
            jobs = self.compiled.pop(key)
        else:
            jobs = _compile_jobs(name, self._text(oid), self._text(e2e) if e2e else None)
            if len(self.compiled) >= self.COMPILED_KEPT:
                del self.compiled[next(iter(self.compiled))]
        self.compiled[key] = jobs
        return jobs

    def resolve(self, head: str, top: str, name: str) -> tuple[str, _DefJob, str] | None:
        """The leaf job a check run's name names, followed through each workflow call of the files at the run's head
        (one " / " for each), with its leg's label ("" where no one leg renders the name); None where no job, or more
        than one, does. A name that holds no `.*` outranks one that does, which outranks the loose form. Heads whose
        files are the same blobs resolve a name alike, so each answer is kept for the next run of such a head."""
        if head not in self.signatures:
            h = self.heads.get(head) or {}
            files = (tuple(sorted((h.get("workflows") or {}).items())), h.get("e2e_scripts"))
            self.signatures[head] = self._files.setdefault(files, len(self._files))
        key = (self.signatures[head], top, name)
        if key in self.resolved:
            return self.resolved[key]
        tiers: list[dict[tuple[str, str], tuple[str, _DefJob, str]]] = [{}, {}, {}]

        def walk(file: str, rest: str, depth: int) -> None:
            jobs = self.jobs(head, file)
            if not jobs or depth > 10:
                return
            for job in jobs.values():
                if job.calls:
                    for m in re.finditer(" / ", rest):
                        if job.loose.fullmatch(rest[:m.start()]):
                            walk(job.calls, rest[m.end():], depth + 1)
                    continue
                hits = [(label, literal) for pattern, label, literal in job.names if pattern.fullmatch(rest)]
                if hits:
                    tier = 0 if any(literal for _, literal in hits) else 1
                    tiers[tier].setdefault((file, job.job_id), (file, job, hits[0][0] if len(hits) == 1 else ""))
                elif job.loose.fullmatch(rest):
                    tiers[2].setdefault((file, job.job_id), (file, job, ""))

        walk(top, name, 0)
        found = next((tier for tier in tiers if tier), {})
        if len(self.resolved) >= self.RESOLVED_KEPT:
            self.resolved.clear()  # what it holds keeps compiled files alive
        self.resolved[key] = next(iter(found.values())) if len(found) == 1 else None
        return self.resolved[key]


def _pair(api_steps: list[dict[str, Any]], defs: list[_DefStep]) -> tuple[list[tuple[dict[str, Any], _DefStep]],
                                                                       list[tuple[dict[str, Any], _DefStep | None]]]:
    """A job's steps from the API paired in order with the steps of its leaf job, the runner's own steps left out,
    each pair agreeing by display name. A pair that disagrees, or an API step past the file's last, is unmatched."""
    pairs: list[tuple[dict[str, Any], _DefStep]] = []
    unmatched: list[tuple[dict[str, Any], _DefStep | None]] = []
    k = 0
    for s in sorted((s for s in api_steps if isinstance(s.get("number"), int)), key=lambda s: s["number"]):
        name = one_line(s.get("name") or "")
        if name in RUNNER_STEPS:
            continue
        if k < len(defs) and defs[k].pattern.fullmatch(name):
            pairs.append((s, defs[k]))
            k += 1
        elif name.startswith(_RUNNER_PREFIXES):
            continue
        else:
            unmatched.append((s, defs[k] if k < len(defs) else None))
            k += 1
    return pairs, unmatched


def _frozen_site(key: str) -> str:
    """A key with the B of its install-frozen-bun.sh call written as <B>: its frozen install's site, whatever its B."""
    return _FROZEN_B_RE.sub(r"\1<B>", key)


@dataclass(frozen=True)
class HeadSteps:
    """The steps of the head (the working tree), as the join maps a step of a revision to one of them: the key of each;
    the key of each frozen install by its site, its key with the B of its install-frozen-bun.sh written as <B>; and
    the key of each step by its file, its job and its display name. A site or a display name that two steps of one job
    share maps to neither."""
    keys: frozenset[str]
    frozen: dict[str, str]
    named: dict[tuple[str, str, str], str]

    @classmethod
    def of(cls, records: list[StepRecord]) -> HeadSteps:
        sites: dict[str, str | None] = {}
        names: dict[tuple[str, str, str], str | None] = {}
        for r in records:
            site = _frozen_site(r.key)
            if site != r.key:
                sites[site] = None if site in sites else r.key
            name = (r.workflow, r.job_id, r.display_name)
            names[name] = None if name in names else r.key
        return cls(frozenset(r.key for r in records), {site: key for site, key in sites.items() if key},
                   {name: key for name, key in names.items() if key})

    def key(self, path: str, job_id: str, d: _DefStep) -> tuple[str, str]:
        """A step's key at the head: its own where the head has a step of that key, else the alias table's, by its
        identity or by its display name (_NAMED), with the alias row's reason ("" where none applies). A frozen install
        whose key the head does not hold is the head's step of its site, whatever B either runs: a new B makes no new
        step."""
        key = f"{path}::{job_id}::{d.identity}::{d.ordinal}"
        if key in self.keys:
            return key, ""
        alias = _ALIAS_MAP.get((path, job_id, d.identity)) or _ALIAS_MAP.get((path, job_id, _NAMED + d.display))
        why = ""
        if alias is not None:
            target, why = alias
            if target.startswith(_NAMED):
                key = self.named.get((path, job_id, target[len(_NAMED):]), key)
            else:
                key = f"{path}::{job_id}::{target}::{d.ordinal}"
        return (key if key in self.keys else self.frozen.get(_frozen_site(key), key)), why


@dataclass(frozen=True)
class Sample:
    """One step of one job of a run, paired with its step in the files at the run's head."""
    key: str  # the head's key of the step, through the alias table
    leaf: str  # <file path>::<job id>
    seconds: int
    conclusion: str  # GitHub's, in upper case: SUCCESS, FAILURE, CANCELLED, SKIPPED…
    coe: bool  # the step continues on error at the run's head
    run: int
    job: int
    number: int
    leg: str
    started: datetime
    completed: datetime
    command: str
    alias: str  # the reason of the alias row its key came through; "" for none


def _readings(cache: Path) -> dict[str, Any]:
    """The readings a cache's state.json holds, by key; none where it holds no state."""
    try:
        state = json.loads((cache / "state.json").read_text(encoding="utf-8"))
    except (FileNotFoundError, ValueError):
        return {}
    return state.get("readings") or {} if isinstance(state, dict) else {}


class Join:
    """The runs of one reading whose steps were read, from its cache alone: each job resolved to its leaf job in the
    files of the run's revision (_run_files) and its steps paired with that job's, each pair given to `visit`. The
    jobs of a run that agree by name, started_at and completed_at are one job a re-run copied, counted once (the
    lowest id). A run whose referenced workflows name two commits is refused: which files it ran is unknown."""

    def __init__(self, cache: Path, reading: dict[str, Any], head: HeadSteps, log: Callable[[str], None]) -> None:
        self.gh = ActionsReader(cache, log)
        self.reading = reading
        self.head = head  # each step at the head, of any disposition
        # A steps answer holds up to RUNS_PER_QUERY runs, several MB once parsed: keep few; a blobs answer is small.
        self.answers = _Answers(cache, 3)
        self.defs = _Definitions(reading, _Answers(cache, 8))
        self.runs = self.missing = self.jobs = self.copies = self.refused = 0
        self.unresolved: dict[tuple[str, str], list[int]] = {}  # (file, job name) -> [jobs, a run, a job]
        # (leaf, API name, file's name) -> [records, a run, a job, a step]
        self.unmatched: dict[tuple[str, str, str], list[int]] = {}
        self.unmatched_keys: dict[str, int] = {}  # a head key -> the unmatched records paired with its step

    def run(self, visit: Callable[[Sample], None], keep: Callable[[dict[str, Any]], bool] = lambda run: True) -> None:
        runs = [r for r in (self.reading.get("runs") or {}).values() if r.get("steps") == "read" and keep(r)]
        runs.sort(key=lambda r: (*(self.gh.index.get(("steps", r["id"])) or ("", 0)), r["id"]))
        for run in runs:
            if _run_files(run) is None:
                self.refused += 1
                continue
            state = self._checks(run)
            if state is None:
                self.missing += 1
                continue
            self.runs += 1
            seen: set[tuple[Any, Any, Any]] = set()
            for check in sorted(state.checks.values(), key=lambda c: c.get("databaseId") or 0):
                if not check["steps"]:
                    continue
                copy = (check.get("name"), check.get("startedAt"), check.get("completedAt"))
                if copy[1] and copy[2]:
                    if copy in seen:
                        self.copies += 1
                        continue
                    seen.add(copy)
                self.jobs += 1
                self._job(run, check, visit)

    def _checks(self, run: dict[str, Any]) -> _RunChecks | None:
        """A run's check runs and steps as `read` kept them, every further page found through the journal; None where
        the cache lacks a page."""
        hit = self.gh.index.get(("steps", run["id"]))
        if hit is None:
            return _RunChecks(run) if run.get("check_runs") == 0 else None
        nodes = ((self.answers.get(hit[0]) or {}).get("data") or {}).get("nodes") or []
        node = nodes[hit[1]] if hit[1] < len(nodes) else None
        if not isinstance(node, dict):
            return None
        state = _RunChecks(run)
        state.take_checks((node.get("checkSuite") or {}).get("checkRuns"))
        while True:
            items: list[tuple[str, Any, Any, str, int]] = []
            if state.next_checks:
                items.append(("checks", state, None, state.next_checks, 0))
                state.next_checks = None
            for check in state.checks.values():
                if check["next_steps"]:
                    items.append(("steps", state, check, check["next_steps"], 0))
                    check["next_steps"] = None
            if not items:
                return state
            for item in items:
                kind, _, check, after, _ = item
                more = self.gh.index.get(("more", run["node_id"] if kind == "checks" else check["id"], after))
                answer = self.answers.get(more[0]) if more else None
                if answer is None:
                    return None
                Reading._take_more(item, (answer.get("data") or {}).get(f"c{more[1]}"))
                if state.failed:
                    return None

    def _job(self, run: dict[str, Any], check: dict[str, Any], visit: Callable[[Sample], None]) -> None:
        name = one_line(check.get("name") or "")
        found = self.defs.resolve(_run_files(run) or "", run["file"], name)
        if found is None:
            record = self.unresolved.setdefault((run["file"], name), [0, run["id"], check.get("databaseId") or 0])
            record[0] += 1
            return
        file, job, leg = found
        path = f".github/workflows/{file}"
        pairs, unmatched = _pair(check["steps"], job.steps)
        for s, d in unmatched:
            leaf = f"{path}#{job.job_id}"
            record = self.unmatched.setdefault((leaf, one_line(s.get("name") or ""), d.display if d else ""),
                                               [0, run["id"], check.get("databaseId") or 0, s["number"]])
            record[0] += 1
            if d is not None:
                key = self.head.key(path, job.job_id, d)[0]
                self.unmatched_keys[key] = self.unmatched_keys.get(key, 0) + 1
        for s, d in pairs:
            if not s.get("startedAt") or not s.get("completedAt"):
                continue
            key, alias = self.head.key(path, job.job_id, d)
            started, completed = _utc(s["startedAt"]), _utc(s["completedAt"])
            visit(Sample(key, f"{path}::{job.job_id}", int((completed - started).total_seconds()),
                         str(s.get("conclusion") or "").upper(), d.coe, run["id"], check.get("databaseId") or 0,
                         s["number"], leg, started, completed, d.command, alias))

    def defined(self) -> tuple[set[str], set[str]]:
        """The head's key of each step the files of any revision of the reading hold, whether or not its job ran in
        the reading, and the paths of those files: a step of such a file that none of them holds, through ALIASES
        and the frozen sites too, is new. Of a file no revision holds, the reading cannot tell."""
        keys: set[str] = set()
        files = {(name, oid) for h in self.defs.heads.values() for name, oid in (h.get("workflows") or {}).items()}
        for name, oid in sorted(files):
            for job in (_compile_jobs(name, self.defs._text(oid), None) or {}).values():
                keys.update(self.head.key(f".github/workflows/{name}", job.job_id, d)[0] for d in job.steps)
        return keys, {f".github/workflows/{name}" for name, _ in files}

    def notes(self) -> list[str]:
        """The `#` lines that say what the join could not pair: each unmatched record, each unresolved job, and the
        runs refused for naming two revisions."""
        lines = [f"# unmatched records: {sum(r[0] for r in self.unmatched.values())}"]
        for (leaf, api, expected), (n, run, job, step) in sorted(self.unmatched.items()):
            against = f"its file's step {expected!r}" if expected else "no step of its file"
            lines.append(f"# unmatched: {leaf}: run {run} job {job} step {step} {api!r} against {against} "
                         f"({n} records)")
        lines.append(f"# unresolved jobs: {sum(r[0] for r in self.unresolved.values())}")
        for (file, name), (n, run, job) in sorted(self.unresolved.items()):
            lines.append(f"# unresolved: {file}: run {run} job {job} {name!r}: no one job of the files of the run's "
                         f"revision renders this name ({n} jobs)")
        lines.append(f"# runs refused, their referenced workflows naming two commits: {self.refused}")
        return lines


class _LogCheck:
    """Whether a continue-on-error sample failed, by its job's log: an ##[error] line timed from the step's
    started_at to one second past its completed_at (the API gives whole seconds and the log fractions) drops it, and
    a log GitHub does not give makes it unknown. Each job's log is read once, through the reading's cache."""

    def __init__(self, gh: ActionsReader) -> None:
        self.gh = gh
        self.errors: dict[int, list[datetime] | str] = {}

    def _errors(self, job: int) -> list[datetime] | str:
        if job not in self.errors:
            text, how = self.gh.job_log(job)
            if text is None:
                self.errors[job] = how
            else:
                times = []
                for line in text.splitlines():
                    m = _LOG_TIME_RE.match(line) if "##[error]" in line else None
                    if m:
                        times.append(datetime.fromisoformat(f"{m.group(1)}{(m.group(2) or '')[:7]}+00:00"))
                self.errors[job] = times
        return self.errors[job]

    def verdict(self, s: Sample) -> tuple[str, str]:
        """kept, dropped or unknown, with the reason."""
        got = self._errors(s.job)
        if isinstance(got, str):
            return "unknown", got
        last = s.completed + timedelta(seconds=1)
        hit = next((t for t in got if s.started <= t <= last), None)
        if hit is not None:
            return "dropped", f"its log holds ##[error] at {hit.strftime('%Y-%m-%dT%H:%M:%S.%f')}Z"
        return "kept", ""


class _Samples:
    """The successful samples of one step, or of one command: how many, the longest that continues on no error, and
    each that continues on error, which their logs decide, longest first."""
    __slots__ = ("count", "best", "coe", "found")

    def __init__(self) -> None:
        self.count = 0
        self.best: Sample | None = None
        self.coe: list[Sample] = []
        self.found: tuple[Sample | None] | None = None

    def add(self, s: Sample) -> None:
        if s.conclusion != "SUCCESS":
            return
        self.count += 1
        if not s.coe:
            if self.best is None or s.seconds > self.best.seconds:
                self.best = s
            return
        self.coe.append(s)

    def longest(self, check: _LogCheck, events: list[tuple[str, Sample, str]]) -> Sample | None:
        """The longest successful run: the longest sample that continues on no error, unless a longer one that
        continues on error has a log with no error in its time. Their logs are read longest first (the later of two
        of one length first), up to the first one kept. Each sample dropped or unknown goes to `events`, the first
        time it is asked."""
        if self.found is None:
            self.found = (self.best,)
            for s in sorted(reversed(self.coe), key=lambda s: s.seconds, reverse=True):
                if self.best is not None and self.best.seconds >= s.seconds:
                    break
                verdict, why = check.verdict(s)
                if verdict == "kept":
                    self.found = (s,)
                    break
                events.append((verdict, s, why))
        return self.found[0]

    def top(self) -> Sample | None:
        """The longest successful run by the API, logs unread."""
        return max(self.coe + ([self.best] if self.best else []), key=lambda s: s.seconds, default=None)


def _samples_of(table: dict[str, _Samples], key: str) -> _Samples:
    """The samples of `key` in `table`, made on its first sample."""
    got = table.get(key)
    if got is None:
        got = table[key] = _Samples()
    return got


# ---------------------------------------------------------------------------
# Subcommand: limits, each in step's limit at the head
# ---------------------------------------------------------------------------

@dataclass
class LimitCalc:
    """One limit's arithmetic: the raw minutes, rounded up, the 2-minute floor, the clamp to the job's limit less 1
    (None where it did not cut) and the final limit."""
    raw: float
    rounded: int
    floor: int
    clamp: int | None
    final: int
    arithmetic: str
    note: str = ""
    attempt_bound: int | None = None  # the B of install-frozen-bun.sh the step takes, where it runs it


def _limit(seconds: float, job_minutes: int | None, arithmetic: str) -> LimitCalc:
    raw = seconds / 60
    rounded = math.ceil(raw - 1e-9)
    floor = max(2, rounded)
    if job_minutes is not None and floor > job_minutes - 1:
        return LimitCalc(raw, rounded, floor, job_minutes - 1, job_minutes - 1, arithmetic)
    return LimitCalc(raw, rounded, floor, None, floor, arithmetic)


def rule_limit(longest: float, job_minutes: int | None) -> LimitCalc:
    """The Design's rule: min(job - 1, max(2, ceil(1.5 x longest / 60))) minutes."""
    return _limit(1.5 * longest, job_minutes, f"1.5 × {longest:g} s")


def bounded_limit(bound: int, case: str, longest: float | None, job_minutes: int | None,
                  attempt_bound: int | None = None, other: float | None = None,
                  minimum: int | None = None, one_fetch: int | None = None) -> LimitCalc:
    """A step that bounds its own attempts: ceil(bound / 60) minutes where it runs its bounded command alone, and
    ceil((bound + 1.5 x longest) / 60) where it does other work too (`other` seconds in place of 1.5 x longest where
    the step has no successful run); both at least 2. Where that does not fit below the job's limit less 1, the job's
    limit stays, since no job's limit rises: the step takes smaller bounds that fit, named with its bounds before and
    after (a smaller B for install-frozen-bun.sh <B>, whose bound is 2 x (B + 5) + 10 s), down to `minimum`, the
    least bound that keeps a second attempt (by default 2 x (90 + 5) + 10 s for install-frozen-bun.sh, 90 s being the
    B its controls proved, and the bound itself for any other). Where only a bound below that least fits, a step whose
    fetches name `one_fetch`, the bound of one fetch's attempts, takes ceil((one_fetch + 1.5 x longest) / 60), at
    least 2 and at most the job's limit less 1, its fetches trying again only within that limit; any other goes to
    the architect. The calc's attempt_bound is the B the step takes: `attempt_bound`, or the smaller one that fits."""
    frozen = BOUNDS["install-frozen-bun.sh"]
    if minimum is None:
        minimum = frozen["formula"](frozen["min_attempt_bound"]) if attempt_bound is not None else bound
    bound_text = f"2 × ({attempt_bound} + 5) + 10 s" if attempt_bound is not None else f"{bound} s"
    if case == "alone":
        second, text = 0.0, bound_text
    elif other is not None:
        second, text = other, f"{bound_text} + {other:g} s"
    else:
        second, text = 1.5 * (longest or 0), f"{bound_text} + 1.5 × {longest or 0:g} s"
    calc = _limit(bound + second, job_minutes, text)
    calc.attempt_bound = attempt_bound
    if calc.clamp is None or job_minutes is None:
        return calc
    fit = 60 * (job_minutes - 1) - second
    if attempt_bound is not None:
        smaller = math.floor((fit - 10) / 2 - 5)
        new = frozen["formula"](smaller)
        before = f"install-frozen-bun.sh {attempt_bound} ({bound} s)"
        after = f"install-frozen-bun.sh {smaller} ({new} s)"
        least = f"install-frozen-bun.sh {frozen['min_attempt_bound']} ({minimum} s)"
    else:
        new = math.floor(fit)
        before, after, least = f"bounds of {bound} s", f"bounds of at most {new} s", f"{minimum} s"
    where = f"does not fit below the job's limit less 1 ({job_minutes - 1} min)"
    stays = f"the job's limit stays {job_minutes}, since no job's limit rises"
    if new < minimum and one_fetch is not None:
        one = _limit(one_fetch + second, job_minutes, f"{one_fetch} s (one fetch) + " + (
            f"{other:g} s" if other is not None else f"1.5 × {longest or 0:g} s"))
        one.note = (f"{before} {where}, and a bound below {least} keeps no second attempt: it takes the bound of one "
                    f"fetch's attempts, {one_fetch} s, and its fetches try again only within its limit (D15); {stays}")
        return one
    if new < minimum:
        calc.note = (f"{before} {where}, and a bound below {least} keeps no second attempt: it goes to the "
                     f"architect before it changes; {stays}")
        return calc
    calc.final = min(job_minutes - 1, max(2, math.ceil((new + second) / 60 - 1e-9)))
    calc.note = f"{before} {where}: it takes {after}; {stays}"
    if attempt_bound is not None:
        calc.attempt_bound = smaller
    return calc


def percentile_99(ordered: list[int]) -> int | None:
    """The nearest-rank 99th percentile of values in ascending order: the least one that at least 99 in 100 of them do
    not exceed; None for no value."""
    return ordered[(99 * len(ordered) + 99) // 100 - 1] if ordered else None


def frozen_bun_b(p99: int | None) -> int:
    """The B of a frozen install's attempt at a site whose successful installs have this 99th percentile: the larger
    of 90 s, the B throttled controls proved, and 1.5 times it, rounded up to 5 s; 90 s where the site has none."""
    least = BOUNDS["install-frozen-bun.sh"]["min_attempt_bound"]
    return least if p99 is None else max(least, 5 * ((3 * p99 + 9) // 10))


def successful_installs(seconds: list[int], coe: list[Sample], check: _LogCheck,
                        events: list[tuple[str, Sample, str]]) -> list[int]:
    """A frozen install's successful installs, in seconds, ascending: `seconds`, those of its samples that continue on
    no error, and each of `coe`, its samples that continue on error, that its job's log keeps (_LogCheck). Their logs
    are read longest first while one is at or above the 99th percentile of what is kept: a sample below it counts
    unread, since a failed one there moves that percentile by one rank at most. Each sample dropped or unknown goes
    to `events`, once."""
    pending = sorted(coe, key=lambda s: s.seconds, reverse=True)
    values = sorted(seconds + [s.seconds for s in pending])
    while pending and pending[0].seconds >= (percentile_99(values) or 0):
        top = pending.pop(0)
        verdict, why = check.verdict(top)
        if verdict != "kept":
            values.remove(top.seconds)
            if not any(e[1] is top for e in events):
                events.append((verdict, top, why))
    return values


@dataclass
class FrozenB:
    """The B of one frozen install's site: the B it takes before the job's limit is read, the B its installs give,
    their 99th percentile and the installs, and the site's fixed B where it has one (FROZEN_BUN_KEPT)."""
    b: int
    computed: int
    p99: int | None
    installs: list[int]
    kept: int | None

    def said(self, taken: int) -> str:
        """The site's `# frozen-bun B` line, past its step's name, for the B it takes after the job's limit."""
        least = BOUNDS["install-frozen-bun.sh"]["min_attempt_bound"]
        if self.p99 is None:
            gives = f"no successful install in the reading, so the least, {least} s"
        else:
            gives = (f"the larger of {least} s and 1.5 × {self.p99} s, the 99th percentile of its "
                     f"{len(self.installs)} successful installs, rounded up to 5 s: {self.computed} s")
        if self.kept is not None:
            said = f"B {self.b} s, #6900's, which stays; the reading gives {gives}"
        else:
            said = f"B {self.b} s, {gives}"
        if taken != self.b:
            said += f"; it takes B {taken} s, to fit below its job's limit less 1"
        over = sum(1 for s in self.installs if s > taken)
        return f"{said}; {over} of its installs took longer than {taken} s, each to be cut once and tried again"


LIMITS_COLUMNS = ("key", "limit_minutes", "workflow", "job", "step", "display_name", "identity", "samples",
                  "longest_seconds", "longest_run", "longest_job", "longest_step", "longest_leg", "rule", "fallback",
                  "raw", "rounded", "floor", "clamp", "job_limit", "frozen_bun_b", "arithmetic", "note")


def _cell(value: Any) -> str:
    """A TSV cell: no tab and no line break, `-` for nothing."""
    text = "-" if value is None or value == "" else str(value)
    return text.replace("\t", " ").replace("\r", " ").replace("\n", " ")


def _where(s: Sample) -> str:
    return f"run {s.run} job {s.job} step {s.number} ({s.seconds} s)"


def _step_name(r: StepRecord) -> str:
    return f"{r.workflow}#{r.job_id} step {r.step_index} ({r.display_name})"


# The reason of each kind of step with no successful run that no 30-day read could give one, as its note and
# its `# named` line give it; a dropped-by-logs reason goes on with its counts.
NO_SAMPLE_REASONS = {
    "after-a-cut": "a second path that runs only after its first step's limit cut it, so no successful run by design",
    "new-step": "no revision of the reading's runs holds it, through ALIASES either: new in this change",
    "dropped-by-logs": "its log shows a failure in each run of it the API called a success",
}


def fallback_work(fallback: str) -> tuple[float | None, str]:
    """The seconds of other work a step with no successful run is sized by, and their arithmetic, from its fallback
    past any kind of no successful run, as `limits` writes it and `rebound` reads it back: none for `bounds`, the step
    taking its bounds alone; 1.5 times its kind's in the spec's table for `step-kind <kind>`; 5 minutes for
    `5-minute`. (None, "") for any other fallback, which names no such work."""
    if fallback == "bounds":
        return 0.0, ""
    if fallback == "5-minute":
        return 300.0, "5 minutes"
    kind = fallback[len("step-kind "):] if fallback.startswith("step-kind ") else None
    if kind in STEP_KINDS:
        return 1.5 * STEP_KINDS[kind], f"1.5 × {STEP_KINDS[kind]} s ({kind}, the spec's table)"
    return None, ""


def step_limit(r: StepRecord, seconds: float | None, other: float | None, arithmetic: str, alone: bool,
               b: int | None, job_limit: int | None, fallback: str) -> tuple[str, LimitCalc]:
    """A step's rule and limit at the head from what its reading gives, as `limits` and `rebound` both compute it: the
    seconds of its longest successful run (None for none), else the seconds `other` work stands for, with their
    arithmetic; whether it takes its bounds alone, its runs giving no other work; the B of its frozen install's
    site (None for none); its job's limit; and its fallback."""
    if r.bound is not None:
        bound = BOUNDS["install-frozen-bun.sh"]["formula"](b) if b is not None else r.bound.bound_seconds
        return f"bounded {r.bound.case}", bounded_limit(
            bound, "alone" if alone else r.bound.case, seconds, job_limit,
            b if b is not None else r.bound.attempt_bound, None if seconds is not None else other,
            r.bound.min_seconds, r.bound.one_fetch)
    if seconds is not None:
        return "1.5x", rule_limit(seconds, job_limit)
    if other is None:
        raise ValueError(f"{_step_name(r)}: fallback {fallback} gives no time for its other work")
    rule = "5-minute" if fallback.rsplit(" ", 1)[-1] == "5-minute" else "1.5x"
    return rule, _limit(other, job_limit, arithmetic)


def settle_row(row: dict[str, Any], r: StepRecord, rule: str, calc: LimitCalc, fallback: str, frozen: bool,
               ns: tuple[str, str] | None, note: list[str], named: list[tuple[str, str]],
               job_limit: int | None) -> None:
    """Writes a step's limit into its row, its note the parts its reading gave (`note`) and then those its bounds
    give, and names the step where `limits` names one: clamped to its job's limit less 1, by its kind of no
    successful run (`ns`, the kind and its reason) or its fallback, and bounded."""
    if calc.note:
        note.append(calc.note)
    if frozen and r.bound is not None:
        row["frozen_bun_b"] = calc.attempt_bound
        if calc.attempt_bound != r.bound.attempt_bound:
            note.append(f"it runs install-frozen-bun.sh {r.bound.attempt_bound}, and its B is {calc.attempt_bound}")
    row.update(limit_minutes=calc.final, rule=rule, fallback=fallback, raw=f"{calc.raw:.2f}", rounded=calc.rounded,
               floor=calc.floor, clamp=calc.clamp, arithmetic=calc.arithmetic, note="; ".join(note))
    said = f"{_step_name(r)}: {calc.arithmetic} = {calc.raw:.2f} min, limit {calc.final} min"
    if calc.clamp is not None:
        named.append(("clamped to the job's limit less 1", f"{said} (job {job_limit} min)"))
    if ns is not None:
        named.append((ns[0], f"{said}; {ns[1]}"))
    elif fallback != "none":
        named.append((fallback.split(" ", 1)[0], said))
    if r.bound is not None:
        named.append(("bounded", said + (f"; {calc.note}" if calc.note else "")))


# The start of the note each row of a mapping one YAML anchor shares between jobs ends with (share_limits).
_SHARED_NOTE = "one mapping, through a YAML anchor, with "


def share_limits(records: list[StepRecord], rows: list[dict[str, Any]], named: list[tuple[str, str]]) -> bool:
    """A step a YAML anchor shares between jobs (release-envoy-listener.yaml's twin jobs) is one mapping in the file,
    so it carries one limit: the largest of its jobs', where that fits below each of their limits less 1. Writes it
    into the rows of those steps (each row the record's of the same index) and names each mapping; True where a
    mapping's largest limit does not fit below one of its jobs' limits less 1."""
    shared: dict[str, list[int]] = {}
    unfit = False
    for n, r in enumerate(records):
        if r.shares is not None and str(rows[n].get("limit_minutes")).isdigit():
            shared.setdefault(r.shares, []).append(n)
    for members in shared.values():
        if len(members) < 2:
            continue
        top = max(members, key=lambda n: rows[n]["limit_minutes"])
        names = ", ".join(_step_name(records[n]) for n in members)
        for n in members:
            row, job_limit = rows[n], rows[n]["job_limit"]
            if isinstance(job_limit, int) and rows[top]["limit_minutes"] > job_limit - 1:
                row["note"] = "; ".join(x for x in (row.get("note"), f"{_SHARED_NOTE}{names}, whose largest limit does "
                                                                     f"not fit below this job's less 1") if x)
                unfit = True
                continue
            if n != top:
                row.update(limit_minutes=rows[top]["limit_minutes"], arithmetic=rows[top]["arithmetic"])
            row["note"] = "; ".join(x for x in (row.get("note"), f"{_SHARED_NOTE}{names}: it carries the largest of "
                                                                 f"their limits, {rows[top]['limit_minutes']} min") if x)
        named.append(("shared", f"{names}: one mapping through a YAML anchor, limit {rows[top]['limit_minutes']} min "
                                f"({rows[top]['arithmetic']})"))
    return unfit


class _Pool:
    """The samples of one reading's steps by key and by command, and, with `orphans`, of the identities with no step
    at the head; of each key of `installs`, the frozen installs, the seconds of each successful sample that continues
    on no error too."""

    def __init__(self, cache: Path, reading: dict[str, Any], keys: set[str], head: HeadSteps,
                 log: Callable[[str], None], orphans: bool = False, installs: frozenset[str] = frozenset()) -> None:
        self.join = Join(cache, reading, head, log)
        self.check = _LogCheck(self.join.gh)
        self.steps: dict[str, _Samples] = {}
        self.commands: dict[str, _Samples] = {}
        self.orphans: dict[str, dict[str, _Samples]] = {}
        self.installs: dict[str, list[int]] = {}

        def visit(s: Sample) -> None:
            if s.key in keys:
                _samples_of(self.steps, s.key).add(s)
                if s.key in installs and s.conclusion == "SUCCESS" and not s.coe:
                    self.installs.setdefault(s.key, []).append(s.seconds)
            _samples_of(self.commands, s.command).add(s)
            if orphans and s.key not in head.keys:
                leaf = self.orphans.get(s.leaf)
                if leaf is None:
                    leaf = self.orphans[s.leaf] = {}
                _samples_of(leaf, s.key).add(s)

        self.join.run(visit)


def cmd_limits(args: argparse.Namespace) -> int:
    root = Path(args.root).resolve()
    try:
        end = _utc(args.end)
    except ValueError as exc:
        print(f"limits: --end {args.end}: {exc}", file=sys.stderr)
        return 2
    if not args.days > 0:
        print(f"limits: --days {args.days} is not above 0", file=sys.stderr)
        return 2
    cache = Path(args.cache)
    cache30 = Path(args.cache_30) if args.cache_30 else cache
    log = _Log(sys.stderr)
    try:
        runs = read_run_ids(Path(args.runs)) if args.runs else None
    except ValueError as exc:
        print(f"limits: {exc}", file=sys.stderr)
        return 2
    key = reading_key(end, args.days, args.files, runs)
    reading = _readings(cache).get(key)
    if reading is None:
        print(f"limits: {cache / 'state.json'} holds no reading {key}: run read first", file=sys.stderr)
        return 2
    everything = inventory_steps(root)
    # With --files, the rows of the in steps of the files it names alone, by file name as `read --files` takes them.
    only = {Path(n).name for n in args.files} if args.files else None
    records = [r for r in everything
               if r.disposition.startswith("in:") and (only is None or Path(r.workflow).name in only)]
    head = HeadSteps.of(everything)
    in_keys = {r.key for r in records}

    def unread_reasons(rd: dict[str, Any], name: str) -> list[str] | None:
        f = (rd.get("files") or {}).get(name)
        if f is None:
            return [f"not among the files of the reading {key}"]
        return None if f.get("status") == "read" else list(f.get("unread") or ["unread"])

    unread = {Path(r.workflow).name: unread_reasons(reading, Path(r.workflow).name) for r in records}
    frozen = frozenset(r.key for r in records if r.bound is not None and r.bound.attempt_bound is not None)
    pool7 = _Pool(cache, reading, in_keys, head, log, orphans=True, installs=frozen)
    events: list[tuple[str, Sample, str]] = []
    longest: dict[str, tuple[Sample | None, int, str]] = {}  # key -> (longest, samples, the reading it came from)
    for r in records:
        if unread[Path(r.workflow).name] is None:
            samples = pool7.steps.get(r.key)
            longest[r.key] = (samples.longest(pool7.check, events) if samples else None,
                              samples.count if samples else 0, "7-day")
    # The B of each frozen install's site in a file the reading read, from the 7-day reading's installs alone.
    bees: dict[str, FrozenB] = {}
    for r in records:
        if r.key in frozen and unread[Path(r.workflow).name] is None:
            samples = pool7.steps.get(r.key)
            installs = successful_installs(pool7.installs.get(r.key, []), samples.coe if samples else [],
                                           pool7.check, events)
            p99 = percentile_99(installs)
            kept = FROZEN_BUN_KEPT.get((Path(r.workflow).name, r.job_id))
            computed = frozen_bun_b(p99)
            bees[r.key] = FrozenB(computed if kept is None else kept, computed, p99, installs, kept)

    # A step with no successful run in the 7 days that no 30-day read could give one: a second path, which runs only
    # after its first step's limit cut it; a step no revision of the reading holds, through ALIASES either, new in
    # this change; and a step whose log showed a failure in each run of it the API called a success, as the installs
    # of ci-job-tool-fallback.yaml under their planted faults. It reads no 30 days: it takes the limit of its bounds
    # alone, the other work they would add needing a run, and a step that bounds no attempt its kind's.
    no_sample: dict[str, tuple[str, str]] = {}  # key -> (its kind, the reason)
    defined: tuple[set[str], set[str]] | None = None
    for r in records:
        if longest.get(r.key, (True,))[0] is not None or (r.bound is not None and r.bound.case == "alone"):
            continue
        if r.after_cut:
            no_sample[r.key] = ("after-a-cut", NO_SAMPLE_REASONS["after-a-cut"])
            continue
        if defined is None:
            defined = pool7.join.defined()
        if r.workflow in defined[1] and r.key not in defined[0]:
            no_sample[r.key] = ("new-step", NO_SAMPLE_REASONS["new-step"])
            continue
        verdicts = [verdict for verdict, s, _ in events if s.key == r.key]
        if "dropped" in verdicts:
            no_sample[r.key] = ("dropped-by-logs", f"{NO_SAMPLE_REASONS['dropped-by-logs']} "
                                                   f"({verdicts.count('dropped')} dropped, {verdicts.count('unknown')} "
                                                   f"whose log is gone)")

    def needs_run(r: StepRecord) -> bool:
        return (r.key in longest and longest[r.key][0] is None and not (r.bound and r.bound.case == "alone")
                and not pool7.join.unmatched_keys.get(r.key) and r.key not in no_sample)

    need30 = [r for r in records if needs_run(r)]
    readings30 = {key30: rd for key30, rd in _readings(cache30).items()
                  if rd.get("end") == _iso(end) and rd.get("days") == LONG_DAYS}
    covered = {name for rd in readings30.values() for name, f in (rd.get("files") or {}).items()
               if f.get("status") == "read"}
    pending = sorted({Path(r.workflow).name for r in need30} - covered)
    pools30: dict[str, _Pool] = {}
    for key30, rd in readings30.items():
        if any(unread_reasons(rd, Path(r.workflow).name) is None for r in need30):
            pools30[key30] = _Pool(cache30, rd, {r.key for r in need30}, head, log)
    for r in need30:
        if Path(r.workflow).name not in covered:
            continue
        best: tuple[Sample | None, int, str] = (None, 0, "30-day")
        for p in pools30.values():
            samples = p.steps.get(r.key)
            got = samples.longest(p.check, events) if samples else None
            if got is not None and (best[0] is None or got.seconds > best[0].seconds):
                best = (got, samples.count if samples else 0, "30-day")
        longest[r.key] = best

    def same_command(r: StepRecord) -> tuple[Sample | None, int]:
        command = step_command(r.uses, r.run)
        best: tuple[Sample | None, int] = (None, 0)
        for p in [pool7, *pools30.values()]:
            samples = p.commands.get(command)
            got = samples.longest(p.check, events) if samples else None
            if got is not None and (best[0] is None or got.seconds > best[0].seconds):
                best = (got, samples.count if samples else 0)
        return best

    rows: list[dict[str, Any]] = []
    named: list[tuple[str, str]] = []
    frozen_said: list[str] = []
    status = 0
    for r in records:
        job_limit = min(r.job_limits) if r.job_limits and r.job_limit_status != "unresolved" else None
        row: dict[str, Any] = {"key": r.key, "workflow": r.workflow, "job": r.job_id, "step": r.step_index,
                               "display_name": r.display_name, "identity": f"{r.identity}::{r.ordinal}",
                               "job_limit": job_limit if job_limit is not None else "unresolved"}
        rows.append(row)
        reasons = unread[Path(r.workflow).name]
        if reasons is not None:
            row.update(limit_minutes="unread", fallback="unread", note="; ".join(reasons))
            status = 1
            continue
        sample, count, source = longest[r.key]
        row["samples"] = count
        fallback = "none" if source == "7-day" else source
        other: float | None = None
        arithmetic = ""
        note = []
        logs = [verdict for verdict, s, _ in events if s.key == r.key]
        if logs:
            note.append(f"of its longest successful runs by the API, {logs.count('dropped')} dropped by their logs "
                        f"and {logs.count('unknown')} unknown")
        if sample is not None and sample.alias:
            note.append(f"its longest run came through the alias table: {sample.alias}")
        bounded_alone = r.bound is not None and r.bound.case == "alone"
        ns = no_sample.get(r.key)
        if ns is not None:
            note.append(ns[1])
            unmatched = pool7.join.unmatched_keys.get(r.key, 0)
            if unmatched:
                note.append(f"{unmatched} unmatched records name it too")
        # A step that runs its bounded command alone has a limit whatever its runs, but for the B of a frozen
        # install, which its runs give: such a step whose runs are unknown is unmatched too.
        elif sample is None and (not bounded_alone or r.key in bees):
            unmatched = sum(p.join.unmatched_keys.get(r.key, 0) for p in [pool7, *pools30.values()])
            if unmatched:
                note.append(f"{unmatched} unmatched records name this step, so its runs are unknown, not none")
                row.update(limit_minutes="unmatched", fallback="unmatched", note="; ".join(note))
                status = 1
                continue
        if sample is None and not bounded_alone:
            if ns is None and Path(r.workflow).name in pending:
                row.update(limit_minutes="pending", fallback="30-day read needed", note="; ".join(note))
                status = 1
                continue
            kind = step_kind(r)
            if ns is not None and r.bound is not None:
                fallback = "bounds"
            elif kind is not None:
                fallback = f"step-kind {kind}"
            else:
                sample, count = same_command(r)
                row["samples"] = count
                if sample is not None:
                    fallback = "same-command"
                    note.append(f"the same command's longest, in {sample.key}")
                else:
                    fallback = "5-minute"
            other, arithmetic = fallback_work(fallback)
            if ns is not None:
                fallback = f"{ns[0]} {fallback}"
        fb = bees.get(r.key)
        # A step whose runs give no other work (no_sample) takes its bounds alone.
        rule, calc = step_limit(r, sample.seconds if sample else None, other, arithmetic, ns is not None,
                                fb.b if fb else None, job_limit, fallback)
        if fb is not None:
            frozen_said.append(f"{_step_name(r)}: {fb.said(calc.attempt_bound)}")
        if sample is not None:
            row.update(longest_seconds=sample.seconds, longest_run=sample.run, longest_job=sample.job,
                       longest_step=sample.number, longest_leg=sample.leg)
        settle_row(row, r, rule, calc, fallback, fb is not None, ns, note, named, job_limit)

    if share_limits(records, rows, named):
        status = 1

    print("\t".join(LIMITS_COLUMNS))
    for row in rows:
        print("\t".join(_cell(row.get(c)) for c in LIMITS_COLUMNS))
    for said in frozen_said:
        print(f"# frozen-bun B: {said}")
    for what, said in named:
        print(f"# named {what}: {said}")
    for verdict, s, why in events:
        print(f"# log {verdict}: {s.key}: {_where(s)}: {why}")
    no_runs: dict[str, list[str]] = {}
    for r in records:
        if r.key in longest and longest[r.key][0] is None:
            no_runs.setdefault(f"{r.workflow}::{r.job_id}", []).append(r.display_name)
    for leaf, names in no_runs.items():
        for old, samples in sorted((pool7.orphans.get(leaf) or {}).items()):
            top = samples.top()
            if top is not None:
                print(f"# no head step: {old}: {samples.count} successful runs, the longest {_where(top)}; its job's "
                      f"steps with none: {', '.join(names)}")
    unread_files = {name: f.get("unread") or ["unread"] for name, f in (reading.get("files") or {}).items()
                    if f.get("status") != "read"}
    unread_files.update((name, reasons) for name, reasons in unread.items() if reasons and name not in unread_files)
    for name, reasons in sorted(unread_files.items()):
        status = 1
        for reason in reasons:
            print(f"# unread {name}: {reason}")
    if pending:
        print(f"# 30-day read needed for {' '.join(pending)}: python3 .github/scripts/step-limits.py read "
              f"--end {_iso(end)} --days {LONG_DAYS} --cache {cache30} --files {' '.join(pending)}")
    for line in pool7.join.notes():
        print(line)
    for key30, p in pools30.items():
        print(f"# the reading {key30}:")
        for line in p.join.notes():
            print(line)
    print(_rows_line(rows))
    j = pool7.join
    print(f"# joined {j.runs} runs of the reading ({j.missing} whose steps the cache lacks), {j.jobs} jobs "
          f"({j.copies} re-run copies counted once); {j.gh.status()}")
    return status


def _rows_line(rows: list[dict[str, Any]]) -> str:
    """The `# rows:` line of a limits TSV: how many rows, by rule and fallback."""
    by_rule: dict[str, int] = {}
    for row in rows:
        label = f"{row.get('rule') or '-'} / {row.get('fallback') or '-'}"
        by_rule[label] = by_rule.get(label, 0) + 1
    return f"# rows: {len(rows)}; by rule and fallback: " + ", ".join(f"{label} {n}" for label, n in sorted(by_rule.items()))


# ---------------------------------------------------------------------------
# Subcommand: rebound, a limits TSV sized again under the current BOUNDS
# ---------------------------------------------------------------------------

# The parts of a limits row's note its bounds wrote, which rebound writes anew: bounded_limit's, the B a frozen
# install takes (settle_row) and a shared mapping's (share_limits). Every other part is the reading's.
_BOUND_NOTES = (
    re.compile(r"(?:install-frozen-bun\.sh \d+ \(\d+ s\)|bounds of \d+ s) does not fit below the job's limit less 1 "
               r"\(\d+ min\)[^;]*; the job's limit stays \d+, since no job's limit rises"),
    re.compile(r"it runs install-frozen-bun\.sh \d+, and its B is \d+"),
    re.compile(re.escape(_SHARED_NOTE) + r".*$"),
)
# A frozen install site's line: its step's name and the B its installs gave (FrozenB.said).
_FROZEN_LINE_RE = re.compile(r"^# frozen-bun B: (.*?): B (\d+) s, ")


def _reading_note(note: str) -> list[str]:
    """The parts of a limits row's note that its reading gave, in their order (_BOUND_NOTES)."""
    text = "" if note == "-" else note
    for pattern in _BOUND_NOTES:
        text = pattern.sub("\0", text)
    return [part for part in text.split("; ") if part and part != "\0"]


def _limits_rows(path: Path) -> tuple[dict[str, dict[str, str]], list[str], dict[str, tuple[int, str]]]:
    """A limits TSV as rebound reads it: each row by its key, the `#` lines, and each frozen install site's line by its
    step's name: the B its installs gave, and the line past that name. ValueError where the file cannot be read or its
    first line is not limits' header."""
    try:
        lines = path.read_text(encoding="utf-8").splitlines()
    except OSError as exc:
        raise ValueError(f"{path}: {exc}") from exc
    if not lines or tuple(lines[0].split("\t")) != LIMITS_COLUMNS:
        raise ValueError(f"{path} is no limits TSV: its first line is not limits' header")
    rows: dict[str, dict[str, str]] = {}
    notes: list[str] = []
    for line in lines[1:]:
        if line.startswith("#"):
            notes.append(line)
        else:
            cells = line.split("\t")
            rows[cells[0]] = dict(zip(LIMITS_COLUMNS, cells))
    sites = {m.group(1): (int(m.group(2)), line[m.end(1) + 2:]) for line in notes if (m := _FROZEN_LINE_RE.match(line))}
    return rows, notes, sites


def cmd_rebound(args: argparse.Namespace) -> int:
    """A limits TSV again, each row sized under the current BOUNDS from what the reading gave it, as the earlier TSV
    holds it: its samples and longest run, its fallback and kind of no successful run, and the B of its frozen install's
    site. So a change of a bound needs no new reading. Each row is sized against its job's limit at the head, as limits
    reads it (the smallest of the legs the step runs on), not the job_limit the earlier TSV recorded: a job's limit
    that changed since the reading moves its steps' limits and clamps as a changed bound does, and a step whose job's
    limit the head leaves unresolved is refused, since no ceiling sizes it. With --add, an in step the TSV holds no row
    of takes its key's row from that second TSV, such as `limits --files` writes for a step a later merge added."""
    root = Path(args.root).resolve()
    path = Path(args.limits)
    add = Path(args.add) if args.add else None
    try:
        old, notes, sites = _limits_rows(path)
        # Of --add, the rows by key and the B of each frozen install's site; its other `#` lines are not written.
        added, _, added_sites = _limits_rows(add) if add else ({}, [], {})
    except ValueError as exc:
        print(f"rebound: {exc}", file=sys.stderr)
        return 2
    records = [r for r in inventory_steps(root) if r.disposition.startswith("in:")]
    # A step whose key the head changed (its command's words, a --limit-minutes say) is the row of the same display
    # name in its job that no head step's key names, where only one row is: the reading joins a named step whose
    # commands changed by its name too.
    head_keys = {r.key for r in records}
    gone: dict[tuple[str, str, str], list[dict[str, str]]] = {}
    for was in old.values():
        if was["key"] not in head_keys:
            gone.setdefault((was["workflow"], was["job"], was["display_name"]), []).append(was)
    rows: list[dict[str, Any]] = []
    named: list[tuple[str, str]] = []
    frozen_said: list[str] = []
    status = 0

    def refuse(r: StepRecord, why: str) -> int:
        print(f"rebound: {_step_name(r)} [{r.key}]: {why}: run limits over a reading", file=sys.stderr)
        return 2

    for r in records:
        was, source, source_sites = old.get(r.key), path, sites
        if was is None:
            renamed = gone.get((r.workflow, r.job_id, r.display_name), [])
            if len(renamed) == 1:
                was = renamed[0]
            elif r.key in added:
                was, source, source_sites = added[r.key], add, added_sites
            else:
                return refuse(r, f"{path} holds no row of it, and {len(renamed)} of its name whose key the head lacks"
                                 + (f"; {add} holds no row of its key either" if add else ""))
        # Each row's job limit is the head's, as cmd_limits writes it: a job whose limit changed since the reading sizes
        # its steps by its new one, and one the head leaves unresolved sizes nothing.
        if r.job_limit_status == "unresolved" or not r.job_limits:
            return refuse(r, "its job's timeout-minutes is unresolved at the head, so no job limit sizes it")
        job_limit = min(r.job_limits)
        row: dict[str, Any] = {**was, "key": r.key, "workflow": r.workflow, "job": r.job_id, "step": r.step_index,
                               "display_name": r.display_name, "identity": f"{r.identity}::{r.ordinal}",
                               "job_limit": job_limit}
        rows.append(row)
        if not was["limit_minutes"].isdigit():
            status = 1
            continue
        seconds = None if was["longest_seconds"] == "-" else int(was["longest_seconds"])
        if seconds is None and (r.bound is None) == was["rule"].startswith("bounded"):
            return refuse(r, "it bounds its attempts at the head and did not in the reading's TSV, or the other way "
                             "round, and has no successful run to size its other work from")
        fallback, note = was["fallback"], _reading_note(was["note"])
        kind = fallback.split(" ", 1)[0]
        ns = None
        if kind in NO_SAMPLE_REASONS:
            reason = next((part for part in note if part.startswith(NO_SAMPLE_REASONS[kind])), None)
            if reason is None:
                return refuse(r, f"its fallback is {fallback} and its note gives no reason for it")
            ns = (kind, reason)
        rest = fallback[len(kind) + 1:] if ns else fallback
        other, arithmetic = None, ""
        if seconds is None:
            other, arithmetic = fallback_work(rest)
            if other is None and not (r.bound is not None and r.bound.case == "alone"):
                return refuse(r, f"it has no successful run, and its fallback {fallback} names no other work to size "
                                 "its limit by")
        b = said = None
        if was["frozen_bun_b"] != "-":
            site = source_sites.get(f"{was['workflow']}#{was['job']} step {was['step']} ({was['display_name']})")
            if site is None:
                return refuse(r, f"it takes B {was['frozen_bun_b']} s and {source} names no B of its site")
            b, said = site
        rule, calc = step_limit(r, seconds, other, arithmetic, ns is not None, b, job_limit, fallback)
        if said is not None:
            if str(calc.attempt_bound) != was["frozen_bun_b"]:
                return refuse(r, f"its B moves from {was['frozen_bun_b']} s to {calc.attempt_bound} s, and the count "
                                 f"of its site's installs over it is the reading's")
            frozen_said.append(f"# frozen-bun B: {_step_name(r)}: {said}")
        settle_row(row, r, rule, calc, fallback, b is not None, ns, note, named, job_limit)

    if share_limits(records, rows, named):
        status = 1
    print("\t".join(LIMITS_COLUMNS))
    for row in rows:
        print("\t".join(_cell(row.get(c)) for c in LIMITS_COLUMNS))
    for line in frozen_said:
        print(line)
    for what, line in named:
        print(f"# named {what}: {line}")
    for line in notes:
        if line.startswith("# rows: "):
            print(_rows_line(rows))
        elif not line.startswith(("# frozen-bun B: ", "# named ")):
            print(line)
    return status


# ---------------------------------------------------------------------------
# Subcommand: audit, the reader of c-setup-production
# ---------------------------------------------------------------------------

AUDIT_FILE = "ci.yaml"
AUDIT_EVENT = "merge_group"


def cmd_audit(args: argparse.Namespace) -> int:
    root = Path(args.root).resolve()
    try:
        start, end = _utc(args.start), _utc(args.end)
    except ValueError as exc:
        print(f"audit: {exc}", file=sys.stderr)
        return 2
    if end <= start:
        print(f"audit: --end {args.end} is not after --start {args.start}", file=sys.stderr)
        return 2
    cache = Path(args.cache)
    log = _Log(sys.stderr)
    days = (end - start).total_seconds() / 86400
    key = reading_key(end, days, [AUDIT_FILE])
    reading = _readings(cache).get(key)
    if reading is None or reading.get("status") != "read":
        try:
            run_reading(root, end, days, cache, [AUDIT_FILE], log)
        except ValueError as exc:
            print(f"audit: {exc}", file=sys.stderr)
            return 2
        reading = _readings(cache).get(key) or {}
    docs = {p.name: _load_yaml_file(p) for p in sorted((root / ".github/workflows").glob("*.y*ml"))}
    reached, todo = set(), [AUDIT_FILE]
    while todo:
        name = todo.pop()
        if name not in reached and name in docs:
            reached.add(name)
            todo.extend(_local_calls(docs[name]))
    everything = inventory_steps(root)
    listed = {r.key: r for r in everything if r.disposition.startswith("in:") and Path(r.workflow).name in reached}
    ran: dict[str, list[Sample]] = {}

    def visit(s: Sample) -> None:
        if s.key in listed and s.conclusion not in ("", "SKIPPED"):
            ran.setdefault(s.key, []).append(s)

    join = Join(cache, reading, HeadSteps.of(everything), log)
    join.run(visit, keep=lambda run: run.get("file") == AUDIT_FILE and run.get("event") == AUDIT_EVENT)
    groups = sum(1 for run in (reading.get("runs") or {}).values()
                 if run.get("file") == AUDIT_FILE and run.get("event") == AUDIT_EVENT)
    print(f"# audit [{_iso(start)}, {_iso(end)}): {groups} {AUDIT_EVENT} runs of {AUDIT_FILE} in the reading, "
          f"{join.runs} joined; {len(listed)} listed steps of {', '.join(sorted(reached))} at {root}")
    print("key\tlimit_minutes\truns\tlongest_seconds\tlongest_run\tlongest_job\tlongest_step\tpast_limit")
    past: list[tuple[StepRecord, Sample]] = []
    for k, r in listed.items():
        samples = ran.get(k)
        if not samples:
            continue
        top = max(samples, key=lambda s: s.seconds)
        over = [s for s in samples if r.own_limit is not None and s.seconds > 60 * r.own_limit]
        past.extend((r, s) for s in over)
        print("\t".join(_cell(v) for v in (k, r.own_limit if r.own_limit is not None else "none", len(samples),
                                             top.seconds, top.run, top.job, top.number, len(over))))
    for r, s in past:
        print(f"# past its limit: {_step_name(r)}: {_where(s)} ran past its limit of {r.own_limit} min "
              f"({s.conclusion.lower()})")
    for k, r in listed.items():
        if k not in ran:
            print(f"# ran in none: {_step_name(r)}")
    for line in join.notes():
        print(line)
    unread = [f"# unread {name}: {reason}" for name, f in sorted((reading.get("files") or {}).items())
              if f.get("status") != "read" for reason in f.get("unread") or ["unread"]]
    for line in unread:
        print(line)
    return 1 if past or unread or not reading else 0


# ---------------------------------------------------------------------------
# CLI entrypoint
# ---------------------------------------------------------------------------

def build_parser() -> argparse.ArgumentParser:
    root_parent = argparse.ArgumentParser(add_help=False)
    root_parent.add_argument(
        "--root",
        default=None,
        help="Repository root directory (default: current working directory)",
    )

    parser = argparse.ArgumentParser(
        prog="step-limits.py",
        description="Step inventory, step-limit check, fetch mapping, bun-install audit, retry audit, and the "
                    "Actions API reading.",
        parents=[root_parent],
    )
    sub = parser.add_subparsers(dest="subcommand", required=True)

    p_list = sub.add_parser("list", parents=[root_parent], help="List every workflow step with disposition and limits")
    p_list.add_argument("--json", action="store_true", help="Print JSON output")
    p_list.set_defaults(func=cmd_list)

    p_check = sub.add_parser("check", parents=[root_parent], help="Verify step limits against rules and optional TSV")
    p_check.add_argument("--limits", default=None, help="Path to computed limits TSV (columns: key, limit_minutes)")
    p_check.set_defaults(func=cmd_check)

    p_fetches = sub.add_parser("fetches", parents=[root_parent], help="Check every network client line is mapped")
    p_fetches.set_defaults(func=cmd_fetches)

    p_bun = sub.add_parser("bun-installs", parents=[root_parent], help="Check every hosted frozen bun install uses the wrapper")
    p_bun.set_defaults(func=cmd_bun_installs)

    p_retries = sub.add_parser("retries", parents=[root_parent], help="Check no retry construct wraps a test")
    p_retries.set_defaults(func=cmd_retries)

    p_pairs = sub.add_parser("pairs", parents=[root_parent],
                             help="List each first step and the second path to its source, with their limits and the "
                                  "guard between them, and each tool-fallback install with what reads its outcome")
    p_pairs.set_defaults(func=cmd_pairs)

    p_read = sub.add_parser("read", parents=[root_parent],
                            help="Read the runs, steps and workflow files of a window from the Actions API into a cache")
    p_read.add_argument("--end", required=True, help="T0, the window's end, as 2026-12-04T15:00:00Z")
    p_read.add_argument("--days", required=True, type=float, help="The window's length in days: [T0 - days, T0)")
    p_read.add_argument("--cache", required=True, help="The directory that keeps each answer, under $TMPDIR")
    p_read.add_argument("--files", nargs="+", default=None, metavar="FILE",
                        help="Read these files under .github/workflows (and the workflows that call them) instead of "
                             "each file with an in step")
    p_read.add_argument("--runs", default=None, metavar="FILE",
                        help="Keep only the listed runs whose ids this file names, one a line")
    p_read.set_defaults(func=cmd_read)

    p_limits = sub.add_parser("limits", parents=[root_parent],
                              help="Each in step's limit at the head, from the runs a read kept, as a TSV")
    p_limits.add_argument("--end", required=True, help="T0, the end of the reading's window")
    p_limits.add_argument("--days", type=float, default=7, help="The reading's length in days (default 7)")
    p_limits.add_argument("--cache", required=True, help="The cache that read kept the reading in")
    p_limits.add_argument("--cache-30", default=None, metavar="DIR",
                          help=f"The cache of the {LONG_DAYS}-day readings, where it is not --cache")
    p_limits.add_argument("--files", nargs="+", default=None, metavar="FILE",
                          help="Take the reading `read --files` kept of these files under .github/workflows, and write "
                               "the rows of their in steps alone")
    p_limits.add_argument("--runs", default=None, metavar="FILE",
                          help="Take the reading `read --runs` kept with this file of run ids")
    p_limits.set_defaults(func=cmd_limits)

    p_rebound = sub.add_parser("rebound", parents=[root_parent],
                               help="A limits TSV again, each row sized under the current BOUNDS and its job's limit "
                                    "at the head from the reading an earlier TSV holds")
    p_rebound.add_argument("--limits", required=True, help="The limits TSV the reading gave")
    p_rebound.add_argument("--add", default=None, metavar="TSV",
                           help="A limits TSV, such as limits --files wrote, whose row of an in step --limits holds no "
                                "row of is sized with the others")
    p_rebound.set_defaults(func=cmd_rebound)

    p_audit = sub.add_parser("audit", parents=[root_parent],
                             help=f"Each listed step's runs in the {AUDIT_EVENT} runs of {AUDIT_FILE} of an interval, "
                                  "against its limit")
    p_audit.add_argument("--start", required=True, help="The interval's start, as 2026-12-04T15:00:00Z")
    p_audit.add_argument("--end", required=True, help="The interval's end")
    p_audit.add_argument("--cache", required=True, help="The directory that keeps each answer, under $TMPDIR")
    p_audit.set_defaults(func=cmd_audit)

    return parser


def main(argv: list[str] | None = None) -> int:
    if hasattr(signal, "SIGPIPE"):
        signal.signal(signal.SIGPIPE, signal.SIG_DFL)
    parser = build_parser()
    # Allow `--root` either before or after the subcommand without one overwriting the other with None.
    raw = list(sys.argv[1:] if argv is None else argv)
    root_val: str | None = None
    cleaned: list[str] = []
    i = 0
    while i < len(raw):
        if raw[i] == "--root" and i + 1 < len(raw):
            root_val = raw[i + 1]
            i += 2
        elif raw[i].startswith("--root="):
            root_val = raw[i].split("=", 1)[1]
            i += 1
        else:
            cleaned.append(raw[i])
            i += 1
    args = parser.parse_args(cleaned)
    args.root = root_val or "."
    return args.func(args)


if __name__ == "__main__":
    raise SystemExit(main())
