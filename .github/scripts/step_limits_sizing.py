"""Join cached run timings to step definitions and size limits, rebound TSVs, and audit runs."""
from __future__ import annotations

import argparse
import json
import math
import re
import sys
from dataclasses import dataclass
from datetime import datetime, timedelta
from pathlib import Path
from typing import Any, Callable

import yaml
from workflow_paths import LOCAL_ACTION, YAML_LOADER, events, one_line
from step_limits_bounds import BOUNDS, FROZEN_BUN_KEPT, _FROZEN_B_RE
from step_limits_inventory import StepRecord, inventory_steps
from step_limits_read import (
    ActionsReader,
    Reading,
    _LOCAL_WORKFLOW_RE,
    _Log,
    _RunChecks,
    _iso,
    _local_calls,
    _run_files,
    _utc,
    read_run_ids,
    reading_key,
    run_reading,
)
from step_limits_yaml import (
    _MATRIX_REF_RE,
    _continues_on_error,
    _expand_matrix_legs,
    _load_yaml_file,
    step_display_name,
    step_identity,
)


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


