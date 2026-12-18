#!/usr/bin/env bash
# Every remote action this repository calls is pinned to the commit a tag resolves to, not to the
# tag itself (a `v5` can move to a commit nobody reviewed; a 40-hex SHA cannot). This check is the
# enforcement half of that convention: nothing else in CI refuses a `uses:` that names a floating
# tag.
#
# A `uses:` is in scope when it names a remote action (`owner/repo[/path]@ref`); a local path
# (`./...`) or a Docker reference (`docker://...`) is not pinned by a commit and is out of scope.
# A scoped `uses:` passes only when its ref, the text after the last `@`, is exactly 40 lowercase
# hex characters — a tag, a branch, a short SHA, or an upper-case SHA all fail, so a pin cannot
# half-drift back toward a moving ref. .github/dependabot.yml is what keeps a passing pin current;
# this script only refuses a pin that has already drifted or was never made.
#
# It holds three more rules, each about one action's inputs. Every step that uses actions/setup-go
# carries `go-download-base-url: https://go.dev/dl` and `token: ''` under `with:`. Without them,
# setup-go reads its list of Go versions through the GitHub REST API (a tree and a blob of
# actions/go-versions, two calls) with the job's GITHUB_TOKEN. Every workflow run of this
# repository draws on that token's one budget of 15,000 calls an hour. On 2026-11-21 CI spent all
# of it between 16:24:15Z and 17:19:51Z, 1,712 setup-go runs made 3,424 of those calls, and the
# steps that read the API after that, CodeQL's upload and pr-title's read of the pull request
# among them, failed until the budget reset at 17:24:15Z (dispatch://INFRA-3904). With the base
# URL, setup-go lists the versions and downloads Go from go.dev and makes no GitHub API call. The
# empty token is needed too: setup-go sends its token with every download, so with the base URL
# alone the job's GITHUB_TOKEN would go to go.dev.
#
# Every actions/setup-go step reads Go's version from go.work at the repository root, the one file
# that names Go for this repository: MODULE.bazel's go_sdk reads it too, so CI and Bazel build with
# one Go, and each module's go.mod keeps its go line as that module's language version. A
# workflow's step sets `go-version-file: go.work`. A composite action's sets
# `${{ github.action_path }}/` and the path from its own directory to that file: a relative path in
# a composite action reads the caller's checkout, which is another repository's when another
# repository calls the action. The step sets no `go-version`, which setup-go reads in place of the
# file. Any other expression is refused, since the check cannot tell which file it names.
#
# Every docker/setup-buildx-action step carries `cleanup: false` under `with:`.
# The check accepts YAML 1.2 false literals and the strings 'false', 'False' and 'FALSE',
# with surrounding whitespace trimmed, matching core.getBooleanInput's false values.
# Missing cleanup, true and other values, including no and off, are refused.
# A refusal names the workflow job. An aliased step is checked in every job that runs it.
# A pass counts the buildx steps checked and adds no buildx clause when there are none.
# why: .github/ci-notes/ci-job-lint.md#why-every-buildx-step-skips-the-builders-teardown
#
# Scope: every workflow (.github/workflows/*.yml, *.yaml) and every composite action
# (**/action.yml, **/action.yaml), read as YAML, every step's `uses:` and every job's `uses:`
# (a reusable-workflow call), and the `with:` of every step that uses actions/setup-go or
# docker/setup-buildx-action, an alias read as the step it names. Files are
# discovered by walking the tree, not by asking git, so an unsnapshotted change cannot read green
# locally. The walk skips only what holds no workflow or action of this repository: the version
# control metadata (.git, .jj) and node_modules, which .gitignore keeps out of every checkout, so
# GitHub can run no action from it. A `vendor` or `.venv` directory is read like any other, since a
# composite action committed there is one a workflow can call.
#
# Run from anywhere: .github/scripts/check-action-pins.sh
# CI runs it as //.github/scripts:check_action_pins, and its tests as
# //.github/scripts:check_action_pins_test, each in a test leg of ci.yaml.
set -euo pipefail

cd "$(dirname "$0")/../.."

python3 <<'PY'
import posixpath
import re
import sys
from pathlib import Path

import yaml


class LineLoader(yaml.SafeLoader):
    """SafeLoader that records mapping lines and resolves booleans using YAML 1.2 literals."""


# YAML 1.1 would collapse no/off to False before cleanup validation could reject them.
# Give this loader its own YAML 1.2 boolean resolver without changing yaml.SafeLoader.
BOOL_TAG = "tag:yaml.org,2002:bool"
LineLoader.yaml_implicit_resolvers = {
    first: [(tag, regexp) for tag, regexp in resolvers if tag != BOOL_TAG]
    for first, resolvers in yaml.SafeLoader.yaml_implicit_resolvers.items()
}
LineLoader.add_implicit_resolver(
    BOOL_TAG, re.compile(r"^(?:true|True|TRUE|false|False|FALSE)$"), list("tTfF")
)


class Mapping(dict):
    """A YAML mapping that remembers where each key was written."""

    lines: dict[str, int]


def _mapping_with_line(loader, node):
    mapping = Mapping(loader.construct_mapping(node, deep=False))
    mapping.lines = {
        key.value: key.start_mark.line + 1 for key, _ in node.value if hasattr(key, "value")
    }
    return mapping


LineLoader.add_constructor(yaml.resolver.BaseResolver.DEFAULT_MAPPING_TAG, _mapping_with_line)

SKIP_DIRS = {".git", ".jj", "node_modules"}
SHA = re.compile(r"^[0-9a-f]{40}$")


def walk() -> list[Path]:
    found = []
    stack = [Path(".")]
    while stack:
        for entry in sorted(stack.pop().iterdir()):
            if entry.is_symlink() and entry.is_dir():
                continue
            if entry.is_dir():
                if entry.name not in SKIP_DIRS:
                    stack.append(entry)
            else:
                found.append(entry)
    return found


files = walk()
targets = [
    path
    for path in files
    if (path.parent == Path(".github/workflows") and path.suffix in {".yml", ".yaml"})
    or path.name in {"action.yml", "action.yaml"}
]

problems: list[str] = []
# The setup-go rules' refusals, apart from the pin refusals so the summary counts each kind, and
# the number of setup-go steps read, so a pass says how many it held to the rules.
setup_go_problems: list[str] = []
go_work_problems: list[str] = []
setup_go_steps = 0
# The action the second and third rules are about, the two inputs the second requires, and the
# file the third requires, with the one expression it resolves, as the header says.
SETUP_GO = "actions/setup-go"
GO_DEV = "https://go.dev/dl"
GO_WORK = "go.work"
ACTION_PATH = re.compile(r"\$\{\{\s*github\.action_path\s*\}\}/(.*)", re.IGNORECASE | re.DOTALL)
# The buildx rule's refusals and the number of buildx steps read, kept apart the same way, and the
# action that fourth rule is about, which must carry cleanup: false, as the header says.
buildx_problems: list[str] = []
buildx_steps = 0
BUILDX = "docker/setup-buildx-action"
# The strings core.getBooleanInput reads as false, once getInput has trimmed them: YAML 1.2's false
# reaches the action as 'false', and a quoted one as the string it quotes.
FALSE_INPUTS = {"false", "False", "FALSE"}


def is_remote(uses: str) -> bool:
    """A local path or a Docker reference names no commit a tag could move; everything else
    (owner/repo[/path]@ref) is a pin this check covers."""
    return not (uses.startswith("./") or uses.startswith("../") or uses.startswith("docker://"))


def check_uses(path: Path, line: int, uses: str) -> None:
    if not is_remote(uses):
        return
    if "@" not in uses:
        problems.append(f"{path}:{line}: '{uses}' names no ref (no @) to pin")
        return
    ref = uses.rsplit("@", 1)[1]
    if not SHA.fullmatch(ref):
        problems.append(
            f"{path}:{line}: '{uses}' is pinned to '{ref}', not a 40-character commit SHA"
        )


def uses_action(uses: object, action: str) -> bool:
    """Whether a step's `uses:` names <action>, at any ref. The owner and name are compared without
    regard to case, as GitHub resolves them (`Actions/Setup-Go@<sha>` runs the same action) and as
    check-release-credentials.sh and check-bun-version.sh compare theirs."""
    return isinstance(uses, str) and uses.split("@", 1)[0].strip().lower() == action


def go_work_problem(path: Path, inputs: dict, composite: bool) -> tuple[str | None, str] | None:
    """What keeps a setup-go step from reading Go's version from the root go.work, with the input
    whose line the refusal names (None where the input is missing), or None. <composite> is whether
    <path> is a composite action, whose ${{ github.action_path }} is <path>'s directory."""
    if inputs.get("go-version") not in (None, ""):
        return "go-version", "sets go-version, which setup-go reads in place of go-version-file"
    value = inputs.get("go-version-file")
    if value in (None, ""):
        return None, "sets no go-version-file under with:"
    value = str(value)
    if composite:
        match = ACTION_PATH.fullmatch(value)
        if match is not None:
            value = posixpath.join(path.parent.as_posix(), match.group(1))
        elif "${{" not in value:
            return (
                "go-version-file",
                "sets go-version-file to a path that does not start with ${{ github.action_path }}",
            )
    if "${{" in value:
        return "go-version-file", "sets go-version-file to an expression this check cannot resolve"
    if posixpath.normpath(value) != GO_WORK:
        return "go-version-file", "sets go-version-file to a file other than the root go.work"
    return None


def check_setup_go(path: Path, step: Mapping, composite: bool) -> None:
    """A step of actions/setup-go reads Go from go.dev, sends no token and reads Go's version from
    the root go.work. The input values are not printed: a YAML value can hold a newline, which
    would start a workflow command of its own."""
    global setup_go_steps
    uses = step["uses"]
    if not uses_action(uses, SETUP_GO):
        return
    setup_go_steps += 1
    inputs = step.get("with")
    if not isinstance(inputs, Mapping):
        inputs = Mapping()
        inputs.lines = {}
    missing = []
    if inputs.get("go-download-base-url") != GO_DEV:
        missing.append(f"go-download-base-url: {GO_DEV}")
    if inputs.get("token") != "":
        missing.append("token: ''")
    if missing:
        setup_go_problems.append(
            f"{path}:{step.lines.get('uses', 0)}: '{uses}' lacks {' and '.join(missing)} under "
            f"with:, so it reads Go's version list through the GitHub API with the job's "
            f"GITHUB_TOKEN, from the one budget of 15,000 calls an hour every workflow run of this "
            f"repository draws on. With go-download-base-url: {GO_DEV} and token: '' it lists and "
            f"downloads Go from go.dev, makes no GitHub API call and sends no token there"
        )
    problem = go_work_problem(path, inputs, composite)
    if problem is not None:
        key, what = problem
        line = inputs.lines.get(key) if key is not None else step.lines.get("uses", 0)
        go_work_problems.append(
            f"{path}:{line}: '{uses}' {what}, so it can install a Go other than the one the root "
            f"go.work names, which Bazel's go_sdk builds with too. A workflow's step sets "
            f"go-version-file: go.work, and a composite action's sets "
            f"${{{{ github.action_path }}}}/ and the path from its directory to the root go.work, "
            f"since a relative path there reads the caller's checkout"
        )


def check_buildx(path: Path, job: str | None, step: Mapping) -> None:
    """A step of docker/setup-buildx-action carries cleanup: false, as YAML 1.2's false, the one
    false LineLoader reads (a plain no or off stays a string), or as one of FALSE_INPUTS, so its
    Post step leaves the builder to go with the runner. <job> is the workflow's job that runs the
    step, None for a composite action's step. The input's value is not printed, as setup-go's are
    not."""
    global buildx_steps
    uses = step["uses"]
    if not uses_action(uses, BUILDX):
        return
    buildx_steps += 1
    inputs = step.get("with")
    cleanup = inputs.get("cleanup") if isinstance(inputs, Mapping) else None
    if cleanup is False or (isinstance(cleanup, str) and cleanup.strip() in FALSE_INPUTS):
        return
    in_job = f" in job {job}" if job is not None else ""
    buildx_problems.append(
        f"{path}:{step.lines.get('uses', 0)}: '{uses}'{in_job} lacks cleanup: false under with: "
        f"(required for discarded runners). Set it to false to omit the Post step's builder teardown."
    )


def walk_steps(path: Path, steps: object, job: str | None = None) -> None:
    """Reads the steps of one job, or of a composite action where <job> is None. A step written as
    a YAML alias is the anchored step itself, so it is read again in each job that runs it."""
    if not isinstance(steps, list):
        return
    for step in steps:
        if isinstance(step, Mapping) and "uses" in step:
            check_uses(path, step.lines.get("uses", 0), step["uses"])
            check_setup_go(path, step, job is None)
            check_buildx(path, job, step)


for path in targets:
    try:
        doc = yaml.load(path.read_text(), Loader=LineLoader)
    except yaml.YAMLError as error:
        problems.append(f"{path} is not valid YAML: {error}")
        continue
    if not isinstance(doc, Mapping):
        continue

    if path.name in {"action.yml", "action.yaml"}:
        runs = doc.get("runs")
        if isinstance(runs, Mapping):
            walk_steps(path, runs.get("steps"))
        continue

    jobs = doc.get("jobs")
    if not isinstance(jobs, Mapping):
        continue
    for job_id, job in jobs.items():
        if not isinstance(job, Mapping):
            continue
        if "uses" in job:
            check_uses(path, job.lines.get("uses", 0), job["uses"])
        walk_steps(path, job.get("steps"), str(job_id))

if problems or setup_go_problems or go_work_problems or buildx_problems:
    for problem in problems + setup_go_problems + go_work_problems + buildx_problems:
        print(f"::error::{problem}")
    print(
        f"{len(problems)} remote action(s) not pinned to a commit SHA, "
        f"{len(setup_go_problems)} of {setup_go_steps} {SETUP_GO} step(s) not reading Go from "
        f"go.dev, {len(go_work_problems)} of {setup_go_steps} {SETUP_GO} step(s) not reading Go's "
        f"version from go.work, and {len(buildx_problems)} of {buildx_steps} {BUILDX} step(s) not "
        f"setting cleanup: false",
        file=sys.stderr,
    )
    sys.exit(1)

setup_go_summary = (
    f"all {setup_go_steps} {SETUP_GO} steps read Go from go.dev and its version from go.work"
    if setup_go_steps
    else f"no step uses {SETUP_GO}"
)
clauses = [f"every remote action across {len(targets)} files is pinned to a commit SHA", setup_go_summary]
# The buildx rule's clause only where the tree holds a buildx step, as the header says.
if buildx_steps:
    clauses.append(f"all {buildx_steps} {BUILDX} steps set cleanup: false")
print(", ".join(clauses[:-1]) + ", and " + clauses[-1])
PY
