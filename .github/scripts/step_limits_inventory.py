"""Static step inventories and the list, check, fetches, bun-installs, retries, and pairs commands."""
from __future__ import annotations

import argparse
import csv
import itertools
import json
import re
import shlex
import sys
from dataclasses import dataclass
from pathlib import Path
from typing import Any, Iterator

import yaml
from workflow_paths import (
    HEREDOC_START,
    LANGUAGE_SUFFIXES,
    LOCAL_ACTION,
    YAML_LOADER,
    expand_reached_scripts,
    find_reached_scripts,
    is_test_script,
    local_action_dir,
    repository_scripts,
    shell_lines,
    shell_parts,
)
from step_limits_bounds import BoundSpec, StepPlace, _INSTALL_FROZEN_BUN_CALL_RE, match_bound
from step_limits_yaml import (
    _CUT_IF_RE,
    _YamlText,
    _condition,
    _continues_on_error,
    _expand_matrix_legs,
    _filter_legs_by_if,
    _load_yaml_file,
    _parse_int,
    _read_yaml,
    _resolve_timeout,
    _workflow_files,
    step_display_name,
    step_identity,
)


# ---------------------------------------------------------------------------
# The dispositions' rules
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
    own_files = {p.resolve() for p in Path(__file__).parent.glob("step_limits_*.py")}
    own_files.add(Path(__file__).with_name("step-limits.py").resolve())
    for sp in sorted(scripts):
        if sp.resolve() not in own_files and not is_test_script(sp.relative_to(root)):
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
_FETCH_ARTIFACT_RE = re.compile(r"\bdispatch-browser-fetch-artifact\.sh\b")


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


