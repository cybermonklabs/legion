#!/usr/bin/env python3
"""Inventory, limit checking, fetch mapping, bun-install audit, and retry audit for CI workflows.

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

Extension points for later work items:
  W2 adds `read`, `limits`, `audit`; W8a adds `pairs`.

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
import itertools
import json
import math
import re
import signal
import sys
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parent))

import yaml  # noqa: E402
from workflow_paths import (  # noqa: E402
    LOCAL_ACTION,
    YAML_LOADER,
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


def _expand_matrix_legs(job: dict[str, Any], wf_path: str, root: Path) -> list[dict[str, Any]] | None:
    """Return list of matrix leg dicts for `job`, or None if dynamic and unresolvable."""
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
            e2e_file = root / ".github/e2e-scripts.json"
            if e2e_file.is_file():
                try:
                    data = json.loads(e2e_file.read_text())
                    hosted = data.get("hosted")
                    if isinstance(hosted, list) and hosted:
                        return [row for row in hosted if isinstance(row, dict)]
                except (OSError, json.JSONDecodeError):
                    return None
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
        description="Step inventory, step-limit check, fetch mapping, bun-install audit, and retry audit.",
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
