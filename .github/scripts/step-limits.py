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
import signal
import sys
from pathlib import Path

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parent))

import step_limits_inventory
import step_limits_read
import step_limits_sizing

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
    p_list.set_defaults(func=step_limits_inventory.cmd_list)

    p_check = sub.add_parser("check", parents=[root_parent], help="Verify step limits against rules and optional TSV")
    p_check.add_argument("--limits", default=None, help="Path to computed limits TSV (columns: key, limit_minutes)")
    p_check.set_defaults(func=step_limits_inventory.cmd_check)

    p_fetches = sub.add_parser("fetches", parents=[root_parent], help="Check every network client line is mapped")
    p_fetches.set_defaults(func=step_limits_inventory.cmd_fetches)

    p_bun = sub.add_parser("bun-installs", parents=[root_parent], help="Check every hosted frozen bun install uses the wrapper")
    p_bun.set_defaults(func=step_limits_inventory.cmd_bun_installs)

    p_retries = sub.add_parser("retries", parents=[root_parent], help="Check no retry construct wraps a test")
    p_retries.set_defaults(func=step_limits_inventory.cmd_retries)

    p_pairs = sub.add_parser("pairs", parents=[root_parent],
                             help="List each first step and the second path to its source, with their limits and the "
                                  "guard between them, and each tool-fallback install with what reads its outcome")
    p_pairs.set_defaults(func=step_limits_inventory.cmd_pairs)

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
    p_read.set_defaults(func=step_limits_read.cmd_read)

    p_limits = sub.add_parser("limits", parents=[root_parent],
                              help="Each in step's limit at the head, from the runs a read kept, as a TSV")
    p_limits.add_argument("--end", required=True, help="T0, the end of the reading's window")
    p_limits.add_argument("--days", type=float, default=7, help="The reading's length in days (default 7)")
    p_limits.add_argument("--cache", required=True, help="The cache that read kept the reading in")
    p_limits.add_argument("--cache-30", default=None, metavar="DIR",
                          help=f"The cache of the {step_limits_sizing.LONG_DAYS}-day readings, where it is not --cache")
    p_limits.add_argument("--files", nargs="+", default=None, metavar="FILE",
                          help="Take the reading `read --files` kept of these files under .github/workflows, and write "
                               "the rows of their in steps alone")
    p_limits.add_argument("--runs", default=None, metavar="FILE",
                          help="Take the reading `read --runs` kept with this file of run ids")
    p_limits.set_defaults(func=step_limits_sizing.cmd_limits)

    p_rebound = sub.add_parser("rebound", parents=[root_parent],
                               help="A limits TSV again, each row sized under the current BOUNDS and its job's limit "
                                    "at the head from the reading an earlier TSV holds")
    p_rebound.add_argument("--limits", required=True, help="The limits TSV the reading gave")
    p_rebound.add_argument("--add", default=None, metavar="TSV",
                           help="A limits TSV, such as limits --files wrote, whose row of an in step --limits holds no "
                                "row of is sized with the others")
    p_rebound.set_defaults(func=step_limits_sizing.cmd_rebound)

    p_audit = sub.add_parser("audit", parents=[root_parent],
                             help=f"Each listed step's runs in the {step_limits_sizing.AUDIT_EVENT} runs of "
                                  f"{step_limits_sizing.AUDIT_FILE} of an interval, against its limit")
    p_audit.add_argument("--start", required=True, help="The interval's start, as 2026-12-04T15:00:00Z")
    p_audit.add_argument("--end", required=True, help="The interval's end")
    p_audit.add_argument("--cache", required=True, help="The directory that keeps each answer, under $TMPDIR")
    p_audit.set_defaults(func=step_limits_sizing.cmd_audit)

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
