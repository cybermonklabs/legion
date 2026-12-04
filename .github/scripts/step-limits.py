#!/usr/bin/env python3
"""Inventory, limit checking, fetch mapping, bun-install audit, retry audit, and the Actions API reading for CI
workflows.

Subcommands (W1):
  list [--json]            Every step of every file under .github/workflows with one disposition
                           (`in:<rule>`, `out:<rule>`, or `work`), its own limit (or command bound),
                           and its job's limit across matrix legs (360 where none; `unresolved` where
                           an expression cannot be resolved).
  check [--limits <tsv>]   Refuses any `in` step with no limit, an `unresolved` limit, a limit not at
                           least 1 minute below the smallest applicable job limit, or a bounded step
                           whose limit is below `max(2, ceil(bound_seconds / 60))`. With `--limits`,
                           also refuses any `in` step missing from `<tsv>` or whose limit differs from
                           `<tsv>`'s computed value.
  fetches                  Every line matching NETWORK_CLIENTS in workflow steps, actions, and reached
                           scripts, mapped to one disposition (`read:*`, `write:*`, `no-network:*`,
                           `no-fetch:*`). Fails on any unmapped line.
  bun-installs             Every `bun install` in .github and in scripts (`scripts/`,
                           `packages/*/scripts/`), classed as `wrapped-frozen`, `lockfile-only`,
                           `not-hosted`, or `unwrapped-frozen` (fails).
  retries                  Every retry construct in .github/workflows, .github/actions and
                           .github/scripts with the command it repeats. Fails when that command runs
                           a test (`bun test`, `go test`, `*.test.sh`, `harness-pool.sh`).

Subcommand (W2), the reading:
  read --end <T0> --days <n> --cache <dir> [--files <file>...]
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
      its created_at is in the window and its conclusion is not skipped.
    Steps: GraphQL `nodes(ids:)` over the kept runs' node ids, the runs of every file together, in
      two queries a run. First each run's check-run count, `checkRuns(first: 1, filterBy:
      {checkType: ALL}) { totalCount }`, 100 runs a query (1 point). Then its check runs,
      `checkRuns(first: <count>, filterBy: {checkType: ALL})`, each with `steps(first: 100)`, the
      runs batched by count: at most 15 runs and 50 check runs a query, or one run of more in pages
      of up to 100, since GitHub answers a query that runs past 10 s with a 502 (about 0.2 s a run
      and 0.06 s a check run on 2026-12-04). A query costs about runs x (1 + count) / 100 points,
      at least 1, and stays far below GitHub's 500,000 nodes. Each further page of a run's check
      runs, in pages of its first page's size, and of a check run's steps is read, 15 pages a query.
      Each run is read once.
    Definitions: the `.github/workflows` tree entries at each kept run's head_sha, 50 heads a query,
      then each distinct blob once by its oid, 25 blobs a query (1 point each): the run's file and
      each file it calls, through every level, and .github/e2e-scripts.json at each head of an
      e2e.yaml run.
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
    journal.jsonl          One line per answer kept: {"answer": "answers/<sha256>.json", "kind": runs,
                           count, steps, steps-more, tree or blob, "request": the path, or the query
                           and its variables, and the subject: "file", "created" and "page" of a
                           runs page; "runs", the run ids in the order of the query's node ids
                           (of a steps-more query, the runs its pages belong to); "heads";
                           "blobs"}. What a batch holds depends on what was read before it, so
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
                           conclusion, created_at, run_attempt, head_sha) and "steps" (read, gone
                           or unread); "heads": per head_sha the "workflows" its runs reach (name
                           to blob oid), "e2e_scripts", "missing" (named but not in the tree),
                           "gone"; "blobs": each blob oid to the answer file that holds its text,
                           at data.repository.b<oid>.text.

Extension points for later work items:
  W2's next items add `limits` and `audit`, which read the cache `read` keeps; W8a adds `pairs`.

TSV format for `check --limits <tsv>` (written by W2's `limits`):
  Tab-separated with a header row naming at least `key` and `limit_minutes`.
  Additional columns (e.g. `samples`, `longest_seconds`, `longest_source`, `rule`, `fallback`,
  `raw`, `rounded`, `floor`, `clamp`) are allowed and ignored by `check`.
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
import signal
import subprocess
import sys
import threading
import time
from concurrent.futures import ThreadPoolExecutor
from dataclasses import dataclass, field
from datetime import datetime, timedelta, timezone
from pathlib import Path
from typing import Any, Callable

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parent))

import yaml  # noqa: E402
from workflow_paths import (  # noqa: E402
    LOCAL_ACTION,
    YAML_LOADER,
    events,
    expand_reached_scripts,
    find_reached_scripts,
    is_test_script,
    local_action_dir,
    mapping_get,
    repository_scripts,
    scalar,
    shell_lines,
)

# ---------------------------------------------------------------------------
# R2 classification rules and bounded-attempt table (BOUNDS)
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
    attempt_bound: int | None = None  # install-frozen-bun.sh's B, the bound `limits` makes smaller when it must (D11)

    @property
    def min_minutes(self) -> int:
        return max(2, math.ceil(self.bound_seconds / 60))


# BOUNDS: each bounded action or command at the base, with its bound in seconds and case
# ("alone" or "other work"), per W2 "A step that bounds its own attempts".
# Later work items (W5-W8) add rows as paths gain bounds.
BOUNDS: dict[str, dict[str, Any]] = {
    "install-frozen-bun.sh": {
        "kind": "command",
        "case": "alone",
        "formula": lambda b: 2 * (b + 5) + 10,
        "note": "#6900's install-frozen-bun.sh <B>: 2 attempts * (B + 5 s kill grace) + 10 s wrapper",
    },
    "install-zsh": {
        "kind": "action",
        "bound_seconds": 2 * 22,
        "case": "other work",
        "note": "#6900's install-zsh: two 22-s capped package fetches + dpkg",
    },
    "install-omp": {
        "kind": "action",
        "bound_seconds": 75 + 5,
        "case": "other work",
        "note": "install-omp at base: timeout -k 5s 75s curl (80 s max) + sha256/tar unpack",
    },
}

_INSTALL_FROZEN_BUN_CMD_RE = re.compile(
    r"^\s*(?:\./)?(?:\$\{\{[^}]*\}\}/|\$GITHUB_WORKSPACE/)?\.github/scripts/install-frozen-bun\.sh\s+(\d+)(?:\s.*)?$"
)
_INSTALL_FROZEN_BUN_ANY_RE = re.compile(r"\binstall-frozen-bun\.sh\s+(\d+)\b")


def match_bound(uses: str, run: str) -> BoundSpec | None:
    """Return the BoundSpec for a step if it matches BOUNDS, else None."""
    uses_clean = uses.strip()
    m_local = LOCAL_ACTION.match(uses_clean)
    if m_local:
        action_name = m_local.group(1)
        if action_name in BOUNDS and BOUNDS[action_name]["kind"] == "action":
            entry = BOUNDS[action_name]
            return BoundSpec(
                name=action_name,
                bound_seconds=int(entry["bound_seconds"]),
                case=entry["case"],
                note=entry["note"],
            )
    if run:
        lines = [line for line in shell_lines(run)]
        if len(lines) == 1:
            m = _INSTALL_FROZEN_BUN_CMD_RE.match(lines[0])
            if m:
                b = int(m.group(1))
                entry = BOUNDS["install-frozen-bun.sh"]
                return BoundSpec(
                    name=f"install-frozen-bun.sh {b}",
                    bound_seconds=entry["formula"](b),
                    case=entry["case"],
                    note=entry["note"],
                    attempt_bound=b,
                )
        for line in lines:
            m = _INSTALL_FROZEN_BUN_ANY_RE.search(line)
            if m:
                b = int(m.group(1))
                entry = BOUNDS["install-frozen-bun.sh"]
                return BoundSpec(
                    name=f"install-frozen-bun.sh {b}",
                    bound_seconds=entry["formula"](b),
                    case="other work",
                    note=entry["note"] + " (with other commands in step)",
                    attempt_bound=b,
                )
    return None


# ---------------------------------------------------------------------------
# NETWORK_CLIENTS and fetch classification tables (W1, D8, D9)
# ---------------------------------------------------------------------------

NETWORK_CLIENTS: tuple[tuple[str, str], ...] = (
    ("cli-client", r"\b(curl|wget|skopeo|crane|oras|regctl)\b"),
    ("docker-registry", r"\bdocker +(pull|image +pull|buildx +imagetools|manifest)\b"),
    ("gh-download", r"\bgh +(release|run) +download\b"),
    ("ci-tools", r"ci_tools_(fetch|curl)"),
    ("git-network", r"\bgit( +(-C|-c) +[^ ]+| +--[a-z-]+(=[^ ]+)?)* +(fetch|clone|ls-remote)\b"),
    ("python-http", r"urlopen|http\.client|\brequests\.(get|post|head|put|request|Session)\b"),
    ("js-fetch", r"\bfetch\("),
    ("action-fetch", r"uses: +actions/(checkout|cache|download-artifact)"),
)

# Combined regex matching W1's exact git-grep pattern (plus JS fetch restricted to .ts/.mts/.js/.mjs/.cjs).
NETWORK_CLIENTS_RE = re.compile(
    r"\b(curl|wget|skopeo|crane|oras|regctl)\b"
    r"|\bdocker +(pull|image +pull|buildx +imagetools|manifest)\b"
    r"|\bgh +(release|run) +download\b"
    r"|ci_tools_(fetch|curl)"
    r"|\bgit( +(-C|-c) +[^ ]+| +--[a-z-]+(=[^ ]+)?)* +(fetch|clone|ls-remote)\b"
    r"|urlopen|http\.client"
    r"|\brequests\.(get|post|head|put|request|Session)\b"
    r"|\bfetch\("
    r"|uses: +actions/(checkout|cache|download-artifact)"
)

JS_EXTENSIONS = {".ts", ".mts", ".js", ".mjs", ".cjs"}

# Actions that make their own fetches, with the retry each action makes itself (section 4.2).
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
    # --- Section 4.2 fetch implementations ---
    (".github/scripts/ci-tools.sh", r"^\s*curl\s+-fsSL\s+--retry\b", "read:impl:ci_tools_curl",
     "ci_tools_curl implementation (section 4.2)"),
    (".github/scripts/ci-tools.sh", r"^\s*curl\s+-q\s+-fsS\s+--retry\b", "read:impl:ci_tools__curl_held",
     "ci_tools__curl_held implementation (section 4.2)"),
    (".github/scripts/ci-tools.sh", r"^\s*curl\s+-q\s+-sS\s+-o\s+/dev/null\s+-D\b", "read:impl:ci_tools_registry_head",
     "ci_tools_registry_head HEAD probe in ci-tools.sh"),
    (".github/scripts/ci-tools.sh", r"^\s*status=\$\(curl\s+-sS\s+--proto\b", "read:impl:ci_tools_registry_head",
     "ci_tools_registry_head redirected HEAD probe in ci-tools.sh"),
    (".github/actions/install-omp/action.yml", r"timeout\s+-k\s+5s\s+75s\s+curl\b", "read:impl:install-omp",
     "install-omp release archive download (section 4.2; W5 migrates to ci_tools_curl)"),
    (".github/actions/pull-test-images/action.yml", r"^\s*docker\s+pull\s+\"\$image\"", "read:impl:pull-test-images",
     "pull-test-images action retry loop (section 4.2)"),
    (".github/scripts/pull-test-images.sh", r"^\s*docker\s+pull\b", "read:impl:pull-test-images",
     "pull-test-images.sh retry loop (section 4.2)"),
    (".github/scripts/go-install-archive.sh", r"^\s*fetch\(\)\s*\{\s*curl\b", "read:impl:go-install-archive",
     "go-install-archive.sh fetch helper (section 4.2; W5 migrates to ci_tools_curl)"),
    (".github/scripts/release-push.sh", r"^\s*curl\s+--fail\s+--silent\s+--show-error\s+--location\s+--retry\b",
     "read:impl:release-push-leak-engine",
     "release-push.sh leak-engine download (section 4.2)"),
    (".github/scripts/dispatch-browser-fetch-artifact.sh", r"^\s*curl\s+-sS\s+--fail\b",
     "read:impl:dispatch-browser-fetch-artifact",
     "dispatch-browser-fetch-artifact.sh download/list curl (section 4.2)"),
    # --- Calls through gh_read / report_read ---
    (".github/scripts/cancel-started-act.sh", r"^\s*timeout\s+30\s+git\s+ls-remote\b", "read:call:gh_read",
     "continuation line of report_read (which invokes gh_read) in cancel-started-act.sh"),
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
    # --- No-fetch: messages, error strings, docstrings, function defs, variable names, tool checks ---
    (".github/actions/install-crane/action.yml", r"^\s*(?:x86_64|aarch64|echo\s+\"::error::|mkdir\s+-p|tar\s+-xzf|echo\s+\"\$RUNNER_TEMP/crane\")",
     "no-fetch:action-install-path",
     "install-crane row name, error message, and unpack directory (not a crane invocation)"),
    (".github/actions/install-elan/install.sh", r"^\s*for\s+command_name\s+in\b", "no-fetch:tool-check",
     "install-elan/install.sh prerequisite check for curl on PATH"),
    (".github/actions/install-model-tools/install.sh", r"^\s*for\s+command_name\s+in\b", "no-fetch:tool-check",
     "install-model-tools/install.sh prerequisite check for curl on PATH"),
    (".github/actions/install-zsh/action.yml", r"^\s*export\s+-f\s+ci_tools_curl\b", "no-fetch:shell-export",
     "install-zsh exports ci_tools_curl function to bash -c subshell"),
    (".github/actions/pull-test-images/action.yml", r"^\s*sed\s+-e\b.*docker pull:", "no-fetch:message",
     "pull-test-images prefixes stderr lines with 'docker pull: '"),
    (".github/workflows/ci-job-tool-fallback.yaml", r"^\s*CI_TOOLS_PROOF_FULL_LADDER:", "no-fetch:env-value",
     "ci-job-tool-fallback.yaml names crane-head case"),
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
    (".github/scripts/check-ci-images.sh", r"is what puts crane on PATH", "no-fetch:message",
     "check-ci-images.sh diagnostic message naming install-crane"),
    (".github/scripts/check-image-trigger-paths.sh", r"'git fetch --filter=blob:none --unshallow origin",
     "no-fetch:pinned-text",
     "check-image-trigger-paths.sh pinned tuple of worker-image.yaml contract_order step text"),
    (".github/scripts/ci-fault-proxy.py", r"tool reaches a proxy as either one: curl", "no-fetch:docstring",
     "ci-fault-proxy.py module docstring mentioning curl"),
    (".github/scripts/ci-tools-proof.sh",
     r"^\s*(?:curl_log=|stand_in=|STAGED_ROWS=|real_curl=|die\s+\"|note\s+\"|echo\s+\"|printf\s+')",
     "no-fetch:proof-rig",
     "ci-tools-proof.sh stand-in curl rig variables, messages, and row list"),
    (".github/scripts/ci-tools.sh",
     r"^\s*(?:ci_tools_(?:curl|fetch|fetch_primary|fetch_fallback)\(\)\s*\{|ci_tools__error\b|ci_tools__curl_report\b|printf\s+'|\"the \$scope token|\"the blob request|\"the package tarball)",
     "no-fetch:helper-def-or-message",
     "ci-tools.sh function definitions and error-reporting messages"),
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
    (re.compile(r"uses:\s+actions/cache/save\b"), "write:actions-cache-save"),
)

_NO_NETWORK_PATTERNS: tuple[tuple[re.Pattern[str], str], ...] = (
    (re.compile(r"\bcrane\s+version\b"), "no-network:crane-version"),
    (re.compile(r"\bcommand\s+-v\s+(?:curl|wget|skopeo|crane|oras|regctl)\b"), "no-network:command-check"),
    (re.compile(r"\bjj\b[^\n]*\bgit\s+(?:fetch|clone|ls-remote)\b"), "no-network:jj-git"),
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
        if action in ACTION_SELF_RETRIES:
            return f"read:action:{action}", ACTION_SELF_RETRIES[action]

    # Calls to an R1 fetch implementation (gh_read, ci_tools_fetch, ci_tools_curl, registry_read, etc.).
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

    # Clone of a local filesystem path (e.g. `git clone /path` or `git clone ./dir` or `git clone file://`).
    if re.search(r"\bgit\b.*\bclone\b", line):
        if re.search(r"\bclone\b[^\n]*\s(?:/|\./|\.\./|file://)", line) and not re.search(r"https?://|git@|ssh://", line):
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


def _compose_yaml_file(path: Path) -> Any:
    try:
        return yaml.compose(path.read_text(errors="replace"), Loader=YAML_LOADER)
    except (OSError, yaml.YAMLError):
        return None


def _parse_int(val: Any) -> int | None:
    if isinstance(val, bool):
        return None
    if isinstance(val, int):
        return val
    if isinstance(val, str):
        s = val.strip()
        if re.fullmatch(r"\d+", s):
            return int(s)
    return None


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
                try:
                    data = json.loads(e2e_text)
                except json.JSONDecodeError:
                    return None
                hosted = data.get("hosted") if isinstance(data, dict) else None
                if isinstance(hosted, list) and hosted:
                    return [row for row in hosted if isinstance(row, dict)]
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

    # Apply include (GitHub semantics: merge into matching legs, or append as new leg if none matched)
    if isinstance(include, list):
        for entry in include:
            if not isinstance(entry, dict):
                continue
            matched_any = False
            for leg in legs:
                if all(leg.get(k) == v for k, v in entry.items() if k in axes):
                    leg.update(entry)
                    matched_any = True
            if not matched_any:
                legs.append(dict(entry))

    return legs if legs else [{}]


_EXPR_RE = re.compile(r"^\$\{\{\s*(.*?)\s*\}\}$", re.S)
_MATRIX_FIELD_RE = re.compile(r"^matrix\.([A-Za-z_][A-Za-z0-9_-]*)$")


def _filter_legs_by_if(legs: list[dict[str, Any]], step_if: Any) -> list[dict[str, Any]]:
    """Narrow matrix legs for simple `matrix.<key>` step `if:` conditions."""
    if not step_if or not legs or legs == [{}]:
        return legs
    expr = str(step_if).strip()
    m_wrap = _EXPR_RE.match(expr)
    if m_wrap:
        expr = m_wrap.group(1).strip()

    # Simple `matrix.k`
    m = _MATRIX_FIELD_RE.match(expr)
    if m:
        key = m.group(1)
        if any(key in leg for leg in legs):
            matched = [leg for leg in legs if bool(leg.get(key))]
            return matched if matched else legs

    # Simple `matrix.k != ''` or `matrix.k == '...'` or `matrix.k == <int>`
    m_cmp = re.match(r"^matrix\.([A-Za-z_][A-Za-z0-9_-]*)\s*(==|!=)\s*(?:'([^']*)'|\"([^\"]*)\"|(\d+))$", expr)
    if m_cmp:
        key, op, sq, dq, num = m_cmp.groups()
        val: Any = int(num) if num is not None else (sq if sq is not None else dq)
        if any(key in leg for leg in legs):
            if op == "==":
                matched = [leg for leg in legs if leg.get(key) == val or str(leg.get(key, "")) == str(val)]
            else:
                matched = [leg for leg in legs if str(leg.get(key, "")) != str(val)]
            return matched if matched else legs

    return legs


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
            m_mat = _MATRIX_FIELD_RE.match(inner)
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
    """Stable step identity within a job (shared with W2's reading):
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
    reached_scripts: list[str] = field(default_factory=list)
    uses: str = ""  # the step's `uses`, for the reading's step kind and same-command rules
    run: str = ""  # the step's `run` text, for the same


def _scan_text_for_acquisition(rel_path: str, text: str, is_shell: bool = True) -> str | None:
    """Return the first acquisition rule matched in `text`, or None."""
    if is_shell:
        lines = shell_lines(text)
    else:
        lines = [line for line in text.splitlines() if line.strip()]
    for line in lines:
        if is_shell:
            for rule_name, rx in ACQUISITION_COMMANDS:
                if rx.search(line):
                    return f"run:{rule_name}"
        # Check NETWORK_CLIENTS reads (both mapped reads and unmapped lines count as reads)
        if NETWORK_CLIENTS_RE.search(line):
            # Restrict JS `fetch(` matches to JS/TS files so Python `def fetch(` isn't misread
            if not _matches_network_client_for_file(rel_path, line):
                continue
            disp, _ = classify_fetch_line(rel_path, line)
            if disp.startswith("read:") or disp == "unmapped":
                return f"fetch:{disp}"
    return None


def _matches_network_client_for_file(rel_path: str, line: str) -> bool:
    """True when `line` in `rel_path` matches NETWORK_CLIENTS with JS `fetch(` scoped to JS/TS files."""
    if not NETWORK_CLIENTS_RE.search(line):
        return False
    # Check if the ONLY match was `\bfetch\(` in a non-JS/TS file
    ext = Path(rel_path).suffix
    if ext not in JS_EXTENSIONS:
        without_fetch = re.sub(r"\bfetch\(", "", line)
        if not NETWORK_CLIENTS_RE.search(without_fetch):
            return False
    return True


def _classify_local_action(
    uses: str,
    root: Path,
    candidates: set[str],
    visited: set[Path],
    edges_cache: dict[str, set[str]],
    action_cache: dict[str, tuple[str | None, str | None, set[str]]],
) -> tuple[str | None, str | None, set[str]]:
    """Inspect a local action recursively.
    Returns (in_reason, out_reason, reached_scripts)."""
    if not visited and uses in action_cache:
        return action_cache[uses]
    act_dir = local_action_dir(uses, root)
    if act_dir is None:
        return None, None, set()
    resolved_dir = act_dir.resolve()
    if resolved_dir in visited:
        return None, None, set()
    visited = visited | {resolved_dir}

    act_file = act_dir / "action.yml"
    if not act_file.is_file():
        act_file = act_dir / "action.yaml"
    if not act_file.is_file():
        return None, None, set()
    rel_act = act_file.resolve().relative_to(root.resolve()).as_posix()
    doc = _load_yaml_file(act_file)
    runs = doc.get("runs") if isinstance(doc, dict) else None
    steps = runs.get("steps") if isinstance(runs, dict) else None
    if not isinstance(steps, list):
        return None, None, set()

    out_reason: str | None = None
    all_scripts: set[str] = set()
    for sub in steps:
        if not isinstance(sub, dict):
            continue
        sub_uses = str(sub.get("uses", "")).strip()
        if sub_uses:
            base = sub_uses.split("@", 1)[0]
            if base in IN_USES:
                res = (f"action:{act_dir.name}:uses:{IN_USES[base]}", None, all_scripts)
                if len(visited) == 1:
                    action_cache[uses] = res
                return res
            if base in OUT_USES and out_reason is None:
                out_reason = f"action:{act_dir.name}:uses:{OUT_USES[base]}"
            if LOCAL_ACTION.match(sub_uses):
                sub_in, sub_out, sub_scripts = _classify_local_action(
                    sub_uses, root, candidates, visited, edges_cache, action_cache
                )
                all_scripts |= sub_scripts
                if sub_in:
                    res = (f"action:{act_dir.name}:{sub_in}", None, all_scripts)
                    if len(visited) == 1:
                        action_cache[uses] = res
                    return res
                if sub_out and out_reason is None:
                    out_reason = f"action:{act_dir.name}:{sub_out}"

        sub_run = str(sub.get("run", ""))
        if sub_run:
            acq = _scan_text_for_acquisition(rel_act, sub_run, is_shell=True)
            if acq:
                res = (f"action:{act_dir.name}:{acq}", None, all_scripts)
                if len(visited) == 1:
                    action_cache[uses] = res
                return res
            wd = sub.get("working-directory")
            direct = find_reached_scripts(sub_run, candidates, root, current_dir=act_dir, working_dir=wd)
            reached = expand_reached_scripts(direct, candidates, root, edges_cache=edges_cache)
            all_scripts |= reached
            for script in sorted(reached):
                sp = root / script
                stext = sp.read_text(errors="replace")
                is_sh = sp.suffix not in (".py", ".ts", ".mts", ".js", ".mjs", ".cjs")
                sacq = _scan_text_for_acquisition(script, stext, is_shell=is_sh)
                if sacq:
                    res = (f"action:{act_dir.name}:script:{script}:{sacq}", None, all_scripts)
                    if len(visited) == 1:
                        action_cache[uses] = res
                    return res
            if BUN_LOCKFILE_ONLY_RE.search(sub_run) and out_reason is None:
                out_reason = f"action:{act_dir.name}:run:bun-lockfile-only"

    res = (None, out_reason, all_scripts)
    if len(visited) == 1:
        action_cache[uses] = res
    return res


def inventory_steps(root: Path) -> list[StepRecord]:
    """Build the full step inventory for all workflow files under `root/.github/workflows`."""
    wf_dir = root / ".github/workflows"
    if not wf_dir.is_dir():
        return []
    candidates = repository_scripts(root)
    edges_cache: dict[str, set[str]] = {}
    action_cache: dict[str, tuple[str | None, str | None, set[str]]] = {}
    script_acq_cache: dict[str, str | None] = {}
    def script_acq(script_rel: str) -> str | None:
        if script_rel not in script_acq_cache:
            sp = root / script_rel
            try:
                stext = sp.read_text(errors="replace")
            except OSError:
                script_acq_cache[script_rel] = None
            else:
                is_sh = sp.suffix not in (".py", ".ts", ".mts", ".js", ".mjs", ".cjs")
                script_acq_cache[script_rel] = _scan_text_for_acquisition(script_rel, stext, is_shell=is_sh)
        return script_acq_cache[script_rel]

    records: list[StepRecord] = []
    wf_files = sorted(p for p in wf_dir.iterdir() if p.is_file() and p.suffix in {".yaml", ".yml"})
    for wf in wf_files:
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
                reached: set[str] = set()
                if uses:
                    base = uses.split("@", 1)[0]
                    if base in IN_USES:
                        disposition = f"in:uses:{IN_USES[base]}"
                    elif base in OUT_USES:
                        disposition = f"out:uses:{OUT_USES[base]}"
                    elif LOCAL_ACTION.match(uses):
                        in_reason, out_reason, act_scripts = _classify_local_action(
                            uses, root, candidates, set(), edges_cache, action_cache
                        )
                        reached |= act_scripts
                        if in_reason:
                            disposition = f"in:{in_reason}"
                        elif out_reason:
                            disposition = f"out:{out_reason}"
                elif run:
                    acq = _scan_text_for_acquisition(rel_wf, run, is_shell=True)
                    direct = find_reached_scripts(run, candidates, root, current_dir=None, working_dir=wd)
                    reached = expand_reached_scripts(direct, candidates, root, edges_cache=edges_cache)
                    if acq:
                        disposition = f"in:{acq}"
                    else:
                        found_script_acq = None
                        for sc in sorted(reached):
                            sacq = script_acq(sc)
                            if sacq:
                                found_script_acq = f"in:script:{sc}:{sacq}"
                                break
                        if found_script_acq:
                            disposition = found_script_acq
                        elif BUN_LOCKFILE_ONLY_RE.search(run):
                            disposition = "out:run:bun-lockfile-only"

                # Resolve job limit & step limit for applicable legs
                app_legs = _filter_legs_by_if(all_legs, step.get("if")) if all_legs is not None else None
                raw_job_timeout = job.get("timeout-minutes")
                job_lims, job_status = _resolve_timeout(raw_job_timeout, app_legs)
                if job_status == "default":
                    job_lims = [360]

                bound = match_bound(uses, run)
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
                        reached_scripts=sorted(reached),
                        uses=uses,
                        run=run,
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
    limits: dict[str, int] = {}
    with path.open(newline="", encoding="utf-8") as fh:
        reader = csv.DictReader(fh, delimiter="\t")
        if not reader.fieldnames or "key" not in reader.fieldnames or "limit_minutes" not in reader.fieldnames:
            raise ValueError(f"{path}: header must contain 'key' and 'limit_minutes' columns")
        for line_no, row in enumerate(reader, start=2):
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
        if r.own_limit_status == "none" or r.own_limit is None:
            failures.append(f"{where}: no limit (job limit {min(r.job_limits)}m)")
            continue
        min_job = min(r.job_limits)
        if r.own_limit > min_job - 1:
            failures.append(
                f"{where}: limit {r.own_limit}m is not at least 1 minute below smallest applicable job limit {min_job}m"
            )
        if r.bound is not None and r.own_limit < r.bound.min_minutes:
            failures.append(
                f"{where}: limit {r.own_limit}m is below bound {r.bound.name} "
                f"({r.bound.bound_seconds}s -> min {r.bound.min_minutes}m)"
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

def _step_line_ranges(yaml_path: Path) -> list[tuple[int, int]]:
    """Return 1-based inclusive (start_line, end_line) spans of every step's `uses:` and `run:`
    in a workflow or composite action YAML file."""
    node = _compose_yaml_file(yaml_path)
    if not isinstance(node, yaml.MappingNode):
        return []
    spans: list[tuple[int, int]] = []

    def add_steps(steps_node: Any) -> None:
        if not isinstance(steps_node, yaml.SequenceNode):
            return
        for step_node in steps_node.value:
            if not isinstance(step_node, yaml.MappingNode):
                continue
            for k_node, v_node in step_node.value:
                if isinstance(k_node, yaml.ScalarNode) and k_node.value in ("uses", "run"):
                    start = k_node.start_mark.line + 1
                    # end_mark.line is 0-based; if end_mark.column == 0 it sits on the line after
                    end = v_node.end_mark.line + (0 if v_node.end_mark.column == 0 else 1)
                    spans.append((start, max(start, end)))

    jobs = mapping_get(node, "jobs")
    if isinstance(jobs, yaml.MappingNode):
        for _, job_node in jobs.value:
            add_steps(mapping_get(job_node, "steps"))
    runs = mapping_get(node, "runs")
    if isinstance(runs, yaml.MappingNode):
        add_steps(mapping_get(runs, "steps"))
    return spans


def _in_spans(line_no: int, spans: list[tuple[int, int]]) -> bool:
    return any(start <= line_no <= end for start, end in spans)


def _collect_all_reached(root: Path) -> tuple[list[Path], list[Path], list[Path]]:
    """Return (workflows, reached_action_files, reached_script_files) under `root`."""
    wf_dir = root / ".github/workflows"
    workflows = sorted(p for p in wf_dir.iterdir() if p.is_file() and p.suffix in {".yaml", ".yml"}) if wf_dir.is_dir() else []
    candidates = repository_scripts(root)

    reached_action_dirs: dict[Path, Path] = {}
    direct_scripts: set[str] = set()

    def walk_action(uses: str) -> None:
        ad = local_action_dir(uses, root)
        if ad is None:
            return
        res = ad.resolve()
        if res in reached_action_dirs:
            return
        reached_action_dirs[res] = ad
        af = ad / "action.yml"
        if not af.is_file():
            af = ad / "action.yaml"
        if not af.is_file():
            return
        doc = _load_yaml_file(af)
        runs = doc.get("runs") if isinstance(doc, dict) else None
        steps = runs.get("steps") if isinstance(runs, dict) else None
        if not isinstance(steps, list):
            return
        for sub in steps:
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
        doc = _load_yaml_file(wf)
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

    all_scripts = expand_reached_scripts(direct_scripts, candidates, root)
    action_files: list[Path] = []
    for ad in sorted(reached_action_dirs.values(), key=lambda p: p.as_posix()):
        af = ad / "action.yml"
        if not af.is_file():
            af = ad / "action.yaml"
        if af.is_file():
            action_files.append(af)
    script_files = [root / s for s in sorted(all_scripts)]
    return workflows, action_files, script_files


def cmd_fetches(args: argparse.Namespace) -> int:
    root = Path(args.root).resolve()
    workflows, action_files, script_files = _collect_all_reached(root)

    mapped: list[tuple[str, int, str, str, str]] = []
    failing: list[tuple[str, int, str, str]] = []

    def scan_yaml(path: Path) -> None:
        rel = path.relative_to(root).as_posix()
        spans = _step_line_ranges(path)
        for line_no, line in enumerate(path.read_text(errors="replace").splitlines(), start=1):
            if not _in_spans(line_no, spans):
                continue
            if not _matches_network_client_for_file(rel, line):
                continue
            disp, reason = classify_fetch_line(rel, line)
            if disp == "unmapped":
                failing.append((rel, line_no, line.strip(), reason))
            else:
                mapped.append((rel, line_no, disp, reason, line.strip()))

    def scan_script(path: Path) -> None:
        rel = path.relative_to(root).as_posix()
        for line_no, line in enumerate(path.read_text(errors="replace").splitlines(), start=1):
            if not _matches_network_client_for_file(rel, line):
                continue
            disp, reason = classify_fetch_line(rel, line)
            if disp == "unmapped":
                failing.append((rel, line_no, line.strip(), reason))
            else:
                mapped.append((rel, line_no, disp, reason, line.strip()))

    for wf in workflows:
        scan_yaml(wf)
    for af in action_files:
        scan_yaml(af)
    for sf in script_files:
        scan_script(sf)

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


def _hosted_e2e_scripts(root: Path, candidates: set[str]) -> set[str]:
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
            if rel in candidates:
                hosted_initial.add(rel)
    return expand_reached_scripts(hosted_initial, candidates, root)


def cmd_bun_installs(args: argparse.Namespace) -> int:
    root = Path(args.root).resolve()
    workflows, action_files, script_files = _collect_all_reached(root)
    candidates = repository_scripts(root)
    reached_set = {p.relative_to(root).as_posix() for p in script_files}
    hosted_e2e = _hosted_e2e_scripts(root, candidates)
    hosted_scripts = reached_set | hosted_e2e

    rows: list[tuple[str, str, int, str]] = []
    failing: list[tuple[str, int, str]] = []

    # 1. Workflow steps (run: spans)
    for wf in workflows:
        rel = wf.relative_to(root).as_posix()
        spans = _step_line_ranges(wf)
        for line_no, line in enumerate(wf.read_text(errors="replace").splitlines(), start=1):
            if not _in_spans(line_no, spans):
                continue
            stripped = line.lstrip()
            if stripped.startswith("#"):
                continue
            if _INSTALL_FROZEN_BUN_ANY_RE.search(line):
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
    for af in action_files:
        rel = af.relative_to(root).as_posix()
        spans = _step_line_ranges(af)
        for line_no, line in enumerate(af.read_text(errors="replace").splitlines(), start=1):
            if not _in_spans(line_no, spans):
                continue
            stripped = line.lstrip()
            if stripped.startswith("#") or _BUN_MESSAGE_RE.match(stripped):
                continue
            if _INSTALL_FROZEN_BUN_ANY_RE.search(line):
                rows.append(("wrapped-frozen", rel, line_no, stripped))
            elif _BUN_INSTALL_CMD_RE.search(line):
                if "--lockfile-only" in line:
                    rows.append(("lockfile-only", rel, line_no, stripped))
                elif "--frozen-lockfile" in line:
                    rows.append(("FAIL:unwrapped-frozen", rel, line_no, stripped))
                    failing.append((rel, line_no, stripped))

    # 3. All candidate repository scripts under .github/scripts, .github/actions, scripts/, packages/*/scripts/
    for rel in sorted(candidates):
        sp = root / rel
        if sp.suffix in (".py", ".ts", ".mts", ".js", ".mjs", ".cjs"):
            continue
        in_heredoc: str | None = None
        for line_no, line in enumerate(sp.read_text(errors="replace").splitlines(), start=1):
            if in_heredoc is not None:
                if line.strip() == in_heredoc:
                    in_heredoc = None
                continue
            stripped = line.lstrip()
            if stripped.startswith("#"):
                continue
            m_hd = re.search(r"<<-?\s*['\"]?([A-Za-z_][A-Za-z0-9_]*)['\"]?", line)
            if m_hd:
                in_heredoc = m_hd.group(1)
            if _BUN_MESSAGE_RE.match(stripped) or "|| fail " in line and not re.search(r"(?:&&|\|\||^|\()\s*(?:timeout\b[^&|;]*\s+)?bun\s+install\b", line):
                continue
            if rel == ".github/scripts/install-frozen-bun.sh" and _BUN_INSTALL_CMD_RE.search(line):
                rows.append(("wrapped-frozen", rel, line_no, stripped))
                continue
            if _INSTALL_FROZEN_BUN_ANY_RE.search(line):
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

TEST_COMMAND_RE = re.compile(r"\bbun\s+test\b|\bgo\s+test\b|[^\s\"']*\.test\.sh\b|\bharness-pool\.sh\b")

_CURL_RETRY_RE = re.compile(r"\bcurl\b[^\n]*--retry\b")
_FOR_ATTEMPT_SH_RE = re.compile(r"^\s*for\s+attempt\s+in\b")
_FOR_ATTEMPT_PY_RE = re.compile(r"^\s*for\s+attempt\s+in\s+range\b")
_GH_READ_CALL_RE = re.compile(r"\bgh_read\s+(.+)$")
_PULL_IMAGES_USES_RE = re.compile(r"uses:\s+\./(?:[^/]+/)*\.github/actions/pull-test-images\b")


def _extract_sh_loop_body(lines: list[str], start_idx: int) -> str:
    depth = 0
    body: list[str] = []
    for offset, line in enumerate(lines[start_idx:]):
        stripped = line.lstrip()
        if stripped.startswith("#"):
            continue
        opens = len(re.findall(r"(?:^|[;&|]\s*)(?:for|while|until)\b", stripped))
        closes = len(re.findall(r"(?:^|[;&|]\s*)done\b", stripped))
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
    targets: list[tuple[Path, bool]] = []  # (path, is_yaml_steps)

    wf_dir = root / ".github/workflows"
    if wf_dir.is_dir():
        for wf in sorted(p for p in wf_dir.iterdir() if p.is_file() and p.suffix in {".yaml", ".yml"}):
            targets.append((wf, True))
    act_dir = root / ".github/actions"
    if act_dir.is_dir():
        for af in sorted(act_dir.rglob("action.y*ml")):
            if af.is_file():
                targets.append((af, True))
    self_path = Path(__file__).resolve()
    scripts_dir = root / ".github/scripts"
    if scripts_dir.is_dir():
        for sp in sorted(scripts_dir.rglob("*")):
            if not sp.is_file() or sp.resolve() == self_path:
                continue
            rel_sp = sp.relative_to(root)
            if is_test_script(rel_sp):
                continue
            if sp.suffix in {".sh", ".bash", ".py"}:
                targets.append((sp, False))
    found: list[tuple[str, str, int, str, bool]] = []  # (kind, rel, line_no, cmd_text, is_test)

    for path, is_yaml in targets:
        rel = path.relative_to(root).as_posix()
        lines = path.read_text(errors="replace").splitlines()
        spans = _step_line_ranges(path) if is_yaml else None

        for idx, line in enumerate(lines):
            line_no = idx + 1
            if spans is not None and not _in_spans(line_no, spans):
                continue
            stripped = line.lstrip()
            if not stripped or stripped.startswith("#"):
                continue

            if _PULL_IMAGES_USES_RE.search(line):
                cmd = "docker pull (pull-test-images)"
                found.append(("pull-test-images", rel, line_no, cmd, bool(TEST_COMMAND_RE.search(cmd))))
                continue

            if _INSTALL_FROZEN_BUN_ANY_RE.search(line) and not re.match(r"^\s*(?:echo|printf)\b", stripped):
                cmd = stripped
                found.append(("install-frozen-bun", rel, line_no, cmd, bool(TEST_COMMAND_RE.search(cmd))))
                continue

            if _CURL_RETRY_RE.search(line) and not re.match(r"^\s*(?:echo|printf|die|note)\b", stripped):
                cmd = stripped
                found.append(("curl-retry", rel, line_no, cmd, bool(TEST_COMMAND_RE.search(cmd))))
                continue

            m_gh = _GH_READ_CALL_RE.search(line)
            if m_gh and not re.match(r"^\s*(?:echo|printf|die|note|gh_read\(\))\b", stripped):
                cmd = m_gh.group(1).strip()
                found.append(("gh_read", rel, line_no, cmd, bool(TEST_COMMAND_RE.search(cmd))))
                continue

            if path.suffix != ".py" and _FOR_ATTEMPT_SH_RE.match(line):
                body = _extract_sh_loop_body(lines, idx)
                found.append(("attempt-loop", rel, line_no, body[:200], bool(TEST_COMMAND_RE.search(body))))
                continue

            if path.suffix == ".py" and _FOR_ATTEMPT_PY_RE.match(line):
                body = _extract_py_loop_body(lines, idx)
                found.append(("attempt-loop", rel, line_no, body[:200], bool(TEST_COMMAND_RE.search(body))))
                continue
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
# Subcommand: read (W2), the Actions API reading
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
NODES_MAX = 100  # ids one nodes(ids:) query takes; a count query of 100 runs answered in 1.7 s on 2026-12-04
# A query GitHub does not answer within 10 s fails with a 502. On 2026-12-04 a steps query took about 0.2 s a run and
# 0.06 s a check run (10 runs of one check run: 2.2 s; 25: 4.8 s; one run of 81 check runs and 697 steps: 4.8 s;
# two runs of 113: a 502 after 11 s), so a query of several runs or pages holds at most the sizes below. In the smoke
# read of 2026-12-04 a query of 15 runs failed 5 times in 44, and a run read alone in one page of 59 to 100 check runs
# 25 times in 138 (each of 71 to 100); each such query is read again in halves (see Reading._steps_batch).
RUNS_PER_QUERY = 15  # runs, or further pages, in one query: about 3 s
CHECK_RUNS_PER_QUERY = 50  # check runs in one query of several runs: about 3 s; a run of more is read alone
PAGE_MIN = 25  # a run read alone whose query fails shrinks its checkRuns(first:) page by halves down to this
CHECK_RUN_TIERS = (1, 2, 4, 8, 16, 32, 64, 100)  # runs are batched with others of the same tier of count
HEADS_PER_QUERY = 50  # heads one tree query reads, as the INFRA-6469 reading's workflow_graphs reads them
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
                    answer, err = None, "an answer that is no JSON"
                if answer is not None:
                    self._keep(name, body, {"kind": kind, "request": path, **subject})
                    return answer
            elif self._rate_limited(status, headers, body, path):
                continue
            elif status is not None and status < 500:
                raise Unread(f"HTTP {status} on {path}: {_said(body, err)}", transient=False)
            tries += 1
            reason = f"HTTP {status}" if status else err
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
        the tools it ran, which gh refuses without the flag), kept verbatim as answers/<sha256 of "rest\\n<path>">.log
        and named in the journal (kind log). None, with the reason, where GitHub gives none: a 404 or 410 once the
        log has expired, any other refusal, or no answer after ATTEMPTS tries. Nothing is kept for such a log."""
        path = f"{ACTIONS_API}/jobs/{job_id}/logs"
        name = self.answer_name("rest\n" + path).removesuffix(".json") + ".log"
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
    wf_dir = root / ".github/workflows"
    docs: dict[str, dict[Any, Any]] = {}
    if wf_dir.is_dir():
        for p in sorted(wf_dir.iterdir()):
            if p.is_file() and p.suffix in (".yaml", ".yml"):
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
                 log: Callable[[str], None]) -> None:
        self.gh, self.files, self.start, self.end, self.log = gh, files, start, end, log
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
            f.runs.append(run_id)
            with self.lock:
                self.runs[run_id] = {
                    "id": run_id, "node_id": r.get("node_id"), "file": f.name, "path": r.get("path"),
                    "event": r.get("event"), "status": r.get("status"), "conclusion": r.get("conclusion"),
                    "created_at": r.get("created_at"), "run_attempt": r.get("run_attempt"),
                    "head_sha": r.get("head_sha"), "head_branch": r.get("head_branch"),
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
        """The workflow files at each kept run's head: the run's file and each file it calls, through every level,
        and .github/e2e-scripts.json at each head of an e2e.yaml run, each blob read once by its oid."""
        runs = [self.runs[i] for f in self.tops() for i in f.runs]
        heads = sorted({r["head_sha"] for r in runs if _SHA_RE.match(r.get("head_sha") or "")})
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

        level = {(r["head_sha"], r["file"], r["file"]) for r in runs if r.get("head_sha") in trees}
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
        e2e_heads = sorted({r["head_sha"] for r in runs if r["file"] == "e2e.yaml" and r.get("head_sha") in trees})
        for head in e2e_heads:
            self.heads[head]["e2e_scripts"] = trees[head]["e2e"]
        blobs({trees[head]["e2e"] for head in e2e_heads if trees[head]["e2e"]})
        for head in e2e_heads:
            oid = trees[head]["e2e"]
            if oid in failed_blobs:
                self._unread(self.files["e2e.yaml"], f".github/e2e-scripts.json at {head}: {failed_blobs[oid]}")
        for f in self.tops():
            lost = sorted({self.runs[i]["head_sha"] for i in f.runs} & failed_heads.keys())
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
        reading = run_reading(root, end, args.days, Path(args.cache), args.files, _Log())
    except ValueError as exc:
        print(f"read: {exc}", file=sys.stderr)
        return 2
    return reading.summary(Path(args.cache))


def run_reading(root: Path, end: datetime, days: float, cache: Path, names: list[str] | None,
                log: Callable[[str], None]) -> Reading:
    """One `read` of [end - days, end) into `cache`, kept in its state.json under the reading's key. ValueError for a
    file name that is no workflow file."""
    files = reading_files(root, names)
    gh = ActionsReader(cache, log)
    reading = Reading(gh, files, end - timedelta(days=days), end, log)
    names = sorted(Path(n).name for n in names) if names else None
    key = f"end={_iso(end)} days={days:g} files={','.join(names) if names else 'in-step'}"
    log(f"read {key}: {len(files)} files, {len(reading.tops())} with runs of their own; cache {cache}")
    reading.list_runs()
    reading.read_steps()
    reading.read_definitions()
    reading.save(cache / "state.json", key, days, names)
    return reading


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

    p_read = sub.add_parser("read", parents=[root_parent],
                            help="Read the runs, steps and workflow files of a window from the Actions API into a cache")
    p_read.add_argument("--end", required=True, help="T0, the window's end, as 2026-12-04T15:00:00Z")
    p_read.add_argument("--days", required=True, type=float, help="The window's length in days: [T0 - days, T0)")
    p_read.add_argument("--cache", required=True, help="The directory that keeps each answer, under $TMPDIR")
    p_read.add_argument("--files", nargs="+", default=None, metavar="FILE",
                        help="Read these files under .github/workflows (and the workflows that call them) instead of "
                             "each file with an in step")
    p_read.set_defaults(func=cmd_read)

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
