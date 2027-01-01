#!/usr/bin/env bash
# The release workflows keep every credential away from the code the releases are built from. Each
# release is built by a build job, which runs the dependencies' code (install, pack, build, test,
# smoke) and holds no write scope and no secret, and published by a publish job, which holds the
# credentials and runs no dependency code: only release-push.sh, git, gh, jq, sha256sum, skopeo,
# npm view and npm publish and a handful of pinned actions, with no cache restored and the deploy
# key only in the env of the steps that push. (release.yaml's one publish job publishes the
# packages of its build jobs, one after another.)
# This check pins that shape, so a later edit cannot undo it quietly:
#
# 1. A credentialed job — one whose `permissions` grants contents, id-token, attestations,
#    actions or packages: write (the workflow's `permissions` when the job declares none, as GitHub
#    gives it; actions: write can start, re-run and cancel runs, and packages: write pushes to
#    every package the repository may write), or whose text anywhere, the workflow's
#    `env:` included, names the deploy key, `secrets.DEPLOY_KEY` or by index
#    `secrets['DEPLOY_KEY']`, in any casing (GitHub resolves `secrets.deploy_key` too) —
#    (a) runs no dependency code, (b) uses only the actions on CREDENTIALED_USES below, (c) sets
#    `cache-mode: none`, and (d) names the deploy key only as `DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}`
#    in the step-level `env:` of a step that runs only the checkout's `release-push.sh push-pin`.
#    A workflow or job `env:` would expose the key to other steps.
# 2. A build job — one that runs dependency code — holds none of those five write scopes and no
#    `secrets` reference but `secrets.GITHUB_TOKEN`, in its own text or the workflow's `env:` (so
#    no deploy key, by dot or by index, no other secret and no `toJSON(secrets)`), declares
#    `permissions` of its own when the workflow declares none (a job with neither runs under
#    whatever the repository grants, which this check cannot read), carries no
#    `continue-on-error:` (GitHub reports such a job as a success to the jobs that need it, failed
#    tripwire and all), and its last step is exactly `run: .github/scripts/release-push.sh
#    no-credential`, with no `if:` and no `continue-on-error:`, under bash or sh (its `shell:`,
#    else the job's `defaults.run.shell`, else the workflow's; a `cat {0}` there would print the
#    tripwire instead of running it): no condition or error tolerance, on the step or on the job,
#    can gate the tripwire away or let its failure pass, and a shell is what runs it. (A build
#    that fails before it reaches the tripwire publishes nothing anyway: its publish job needs it.)
# 3. Every `actions/checkout` (its owner and repository compared lower-cased, as GitHub resolves
#    them) sets `persist-credentials: false` (the boolean), so no token is left in the checkout for
#    a later step.
# 4. release.yaml's planning call and the AWS provider's reservation job share
#    release-production with queue: max and cancel-in-progress: false; pending releases keep their
#    slots. Each signer's job 'publish' holds a queue of its own with the same settings
#    (release-publish-worker, release-publish-listener, release-publish-infra) for its exact-tag
#    guard and the writes that move a shared name: npm's latest, the release pin and the Listener's
#    latest image. The worker's publish_worker holds release-publish-legion with the same
#    settings, because two release runs can publish at once (see the two push groups below): its
#    second exact-tag guard and the Legion version tag and release after it are separate steps, so
#    without that queue a run could publish a lower version from a newer commit between them. The
#    Listener's publish_indexes holds no queue. Both move no shared name, run their own exact-tag
#    guard before each public write, require any later read of that guard in each write after it,
#    and come after (worker) or before (Listener) the job 'publish'. The worker's runs even when a
#    plugin publication failed; the Listener's job 'publish' runs only on the digest its indexes
#    job pushed. No other job holds a signer's queue or release-publish-legion.
#    release.yaml's own group covers a whole run. A push run whose commit message ends with the
#    line `Release-Lane: urgent` (then nothing, LF, CR or CRLF) is in one fixed group and every
#    other push run in a second. Neither cancels its running run and, without queue: max, each
#    keeps only its newest waiting one, so a run that has started always finishes. Each manual
#    run is in a group of its own, by run id, and holds no other queue. No other workflow and no
#    job holds that group: a job would wait for its own run. The publisher of manual builds reads
#    archives without checking out their source.
# 5. A job's `if:` that calls `always()` tests `needs.<X>.result` for every X whose
#    `needs.<X>.outputs` it reads; one that calls no `always()` belongs to a job with no skippable
#    ancestor — no job upstream of it through `needs`, at any distance, carrying an `if:` of its
#    own. GitHub gives an `if:` that calls no status function an implicit `success()`, false
#    whenever any job upstream through `needs`, at any distance, was skipped (actions/runner#491),
#    so with a skippable ancestor that implicit `success()` decides, whatever the condition says
#    (an explicit `success()` is the implicit one); `always()` turns that gating off, and then a
#    failed or skipped X is read through its empty outputs (`'' != 'true'` is true) unless its
#    result is tested. A job with no `if:` is not checked: skipped with its upstream is then
#    GitHub's plain, visible behaviour. The job-level `if:` only: a step's implicit `success()` is
#    over the job's own earlier steps, not over `needs`. A string literal is text (`'always()'`
#    calls nothing), the context and functions are case-insensitive, and `needs['x'].outputs` is
#    `needs.x.outputs`.
# 6. A job with a step whose `run:` calls `release-push.sh`, at any path or none, has an
#    `actions/checkout` before that step. The script is in the checkout and nowhere else, so
#    without one the step exits 127 and the job carries on.
# 9. The test image publisher only consumes archives of a successful manual release build
#    from main in this repository. It cannot check out code or read release secrets.
#    The job that signs Dispatch's two test images holds the signing scopes alone. GitHub's
#    certificate names the commit of main that the run started from, so the job signs a statement
#    that names the commit the image was built from. The statement has a type of its own, so
#    `gh attestation verify` never takes a test image for a build of main.
# 10. A job of the workflows above that calls a local workflow this check does not read on its own
#    (`uses: ./.github/workflows/<file>`, a file not on WORKFLOWS) is read through that call: each
#    job of the called workflow is checked by rules 1 to 3 and 6, named `<caller> / <job>` as
#    GitHub names it. It holds the write scopes GitHub gives it: its own `permissions`, else its
#    workflow's, or the caller's when neither declares any. GitHub refuses the run when a called
#    job asks for a scope beyond what its caller holds, so the check counts a scope the called job
#    asks for only when the caller holds it too.
#    Its text includes what the caller hands it, the caller's `with:` and `secrets:`; `secrets:
#    inherit` hands it every secret the caller holds, the deploy key among them. A call inside a
#    called workflow is read the same way, and rule 5 reads the called workflow's jobs. A
#    credential-free build of release.yaml may be such a call: then the caller grants contents:
#    read only, passes no secret, and each called job is a release build.
#    The called workflow runs only through those callers and keeps their guards: its `on:` is
#    workflow_call alone; neither it nor any of its jobs holds a concurrency slot, and no job of
#    it sets an environment; a job of it calls only a workflow this check reads through the call
#    (no remote workflow and no file on WORKFLOWS, which this check reads on its own); and no
#    workflow calls it but the workflows above and those they call.
#    A job's `uses:` in any file of .github/workflows names a workflow in one of two spellings:
#    this repository's as `./.github/workflows/<file>.yaml` (or `.yml`), with no `.`, `..` or
#    empty segment and no `@ref`, which GitHub runs at the caller's commit; or another
#    repository's as `<owner>/<repo>/.github/workflows/<file>@<ref>`. Any other spelling (`$/`, a
#    dot segment, a doubled slash, `.github/...` with no `./`, this repository named by its owner
#    and name) is refused, not resolved, so the check finds each called file and each caller of
#    it by the one path; a call into another repository is never taken for a file of this one.
#
# "Runs dependency code" is a tripwire over named patterns, not a proof that no other code runs: a
# step runs dependency code when its `uses:` starts with one of DEPENDENCY_USES, when the shell its
# `run:` runs under — its `shell:`, else the job's `defaults.run.shell`, else the workflow's, else
# bash — is not bash or sh (a body under python, pwsh, node or cmd is a program this check cannot
# read), or when a word in command position of its `run:` is one of DEPENDENCY_COMMANDS, is `npm`
# with any subcommand but those on NPM_ALLOWED (view, and publish of a `.tgz` named right after
# it), is `docker` with one of DOCKER_DEPENDENCY (build, run, compose, exec) or a long form on
# DOCKER_DEPENDENCY_LONG (`docker container run`, `docker image build`, `docker buildx build`, …),
# past docker's global options (`--config /tmp/c`, `-H tcp://x`, `-D`), is a path with a
# `scripts/` or `out/` component (`./scripts/x`, `../../scripts/x`, `out/x`,
# `"$GITHUB_WORKSPACE/out/x"`), or is a relative path, one with a `/` and no `$` that starts with
# no `/`, `~` or `-` (`packages/envoy/infra/aws-provider/build.sh`, the repository's own code, which
# may run what it builds), other than a repository shell script in
# NOT_DEPENDENCY_SCRIPTS run from the checkout. The release planner is dependency code because it
# runs Changie. A command runs one of the exempt scripts from the checkout only when its word
# is the script's path behind
# `$GITHUB_WORKSPACE/` (or `${GITHUB_WORKSPACE}/`): a bare or `./` path, a `../` in front, or a
# path from another directory names whatever file sits there once a working-directory or a `cd`
# earlier in the `run:` has moved the shell, which this check cannot follow, so it is dependency
# code.
# release-registry-image.sh reads registry metadata and verifies an attestation. It
# sources nothing and uses the runner's own tools, without running any image it reads.
# The classification is of a command a step runs, never of a word a comment or another command's
# argument holds: a script named only that way is no exemption. A step whose `uses:` is a local
# action and no DEPENDENCY_USES entry is read through that action's action.yml: a composite action's
# steps are read as a job's steps are (each `run:` under its own `shell:`), and any other kind of
# action, or one this check cannot read, runs dependency code. Each step's walk reads each local
# action folder once, so a cycle ends and nesting costs one read per action; a folder or an action
# file outside the checkout, resolved as the runner resolves it (`..` removed as text, then every
# symbolic link followed), is one this check cannot read and never reads. Command position is found
# by `.github/scripts/shell_commands.py#commands_of`, whose docstring gives the rules it reads a
# `run:` by, as bash does: comments, quotes, line joins, substitutions, redirections, the
# assignments and keywords before a command, and an interpreter, `-c` or `eval` looked through. A
# variable in command position (`"$tool" build`), a command behind `xargs` or `nohup`, or a program
# not on the list passes here; the job-level tripwire (`release-push.sh no-credential`) and review
# hold the rest.
#
# What this check is for, so it is held to the right bar: it pins the release workflows' shape
# against drift — a later well-meant edit that puts dependency code, a cache or a credential in the
# wrong job, or loosens a checkout — not against someone editing a workflow file to hide a command
# from it, who could as well remove this check from ci.yaml. The build/publish split is
# the boundary; this check is a tripwire on that boundary, and the pass-through class above (a
# variable in command position, `xargs`, `nohup`, an unlisted program, a `bun` behind `docker -Dl
# debug run`) is accepted on that ground.
set -euo pipefail

cd "$(dirname "$0")/../.."

# The caller's PYTHONPATH stays after this directory: a Bazel target's declared PyYAML is there
# (bazel/tools/defs.bzl).
PYTHONDONTWRITEBYTECODE=1 PYTHONPATH=.github/scripts${PYTHONPATH:+:$PYTHONPATH} python3 <<'PY'
import json
import os
import re
import sys
from pathlib import Path
from typing import NamedTuple

import yaml

from shell_commands import commands_of
from workflow_conditions import ConditionError, condition_text, operands, top_level_conjuncts


class LineLoader(yaml.SafeLoader):
    """SafeLoader that records each mapping's line, so a problem names where to edit."""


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

RELEASE = Path(".github/workflows/release.yaml")
CLI = Path(".github/workflows/release-legion-cli.yaml")
LISTENER = Path(".github/workflows/release-envoy-listener.yaml")
INFRA = Path(".github/workflows/release-envoy-infra.yaml")
WORKER = Path(".github/workflows/worker-image.yaml")
PROVIDER = Path(".github/workflows/aws-provider.yaml")
TEST_IMAGES = "publish_test_images"
SIGN_TEST_IMAGES = "sign_test_images"
TEST_IMAGE_STATEMENT = "https://github.com/${{ github.repository }}/test-image/v1"
PRODUCTION = "github.event_name == 'push'"
MANUAL_BACKFILL = "github.event_name == 'workflow_dispatch'"
PRODUCTION_QUEUE = {"group": "release-production", "cancel-in-progress": False, "queue": "max"}
PRODUCTION_RESERVERS = {(RELEASE, "plan_and_reserve"), (PROVIDER, "reserve")}
BACKFILL_QUEUE = {
    "group": "${{ github.event_name == 'workflow_dispatch' && 'dispatch-grant-backfill' || "
             "format('dispatch-grant-backfill-release-{0}', github.run_id) }}",
    "cancel-in-progress": False,
}
RELEASE_GROUP = "release-packages-"
URGENT_TRAILER = "Release-Lane: urgent"
URGENT_LINE_ENDS = ("", "\\n", "\\r", "\\r\\n")
RELEASE_QUEUE = {
    "group": RELEASE_GROUP + "${{ github.event_name == 'push' && ((" + " || ".join(
        "endsWith(github.event.head_commit.message, fromJSON('\"\\n" + URGENT_TRAILER + end + "\"'))"
        for end in URGENT_LINE_ENDS) + ") && 'main-urgent' || 'main') || github.run_id }}",
    "cancel-in-progress": False,
}
# Each signer's job 'publish' holds its own queue; the signers never wait for each other or for
# planning.
SIGNER_QUEUES = {
    WORKER: "release-publish-worker",
    LISTENER: "release-publish-listener",
    INFRA: "release-publish-infra",
}
BACKFILL = Path(".github/workflows/dispatch-grant-backfill.yaml")
DISPATCH_INPUTS = Path(".github/workflows/dispatch-ci-inputs.yaml")
CHECKOUT = Path.cwd().resolve()

# What makes a job credentialed: one of these scopes, or the deploy key's name anywhere in it, by
# dot or by index (`secrets.DEPLOY_KEY`, `secrets['DEPLOY_KEY']`, `secrets["DEPLOY_KEY"]`), in any
# casing, as GitHub resolves it. The env key `DEPLOY_KEY` the allowed site carries stays exact:
# release-push.sh reads `$DEPLOY_KEY`.
WRITE_SCOPES = ("contents", "id-token", "attestations", "actions", "packages")
DEPLOY_KEY_REF = re.compile(
    r"secrets\s*(\.\s*DEPLOY_KEY\b|\[\s*['\"]DEPLOY_KEY['\"]\s*\])", re.IGNORECASE
)
DEPLOY_KEY_VALUE = re.compile(r"\$\{\{\s*secrets\.DEPLOY_KEY\s*\}\}", re.IGNORECASE)
RELEASE_PUSH = ".github/scripts/release-push.sh"
NOT_DEPENDENCY_SCRIPTS = (
    RELEASE_PUSH,
    ".github/scripts/dispatch-ci-input-inventory.py",
    ".github/scripts/release-create.sh",
    ".github/scripts/release-current-source.sh",
    ".github/scripts/release-publish-npm.sh",
    ".github/scripts/release-npm-package-exists.sh",
    ".github/scripts/release-publish-index.sh",
    ".github/scripts/release-registry-image.sh",
    ".github/scripts/repo-paths.sh",
    "scripts/daemon-contract-order.sh",
)
WORKSPACE_ANCHORS = ("$GITHUB_WORKSPACE/", "${GITHUB_WORKSPACE}/")
TRIPWIRE = f"{RELEASE_PUSH} no-credential"
KEY_STEP = "only the checkout's release-push.sh push-pin"
WORKFLOWS = [RELEASE, CLI, LISTENER, INFRA, WORKER, PROVIDER, BACKFILL, DISPATCH_INPUTS]
# A secret other than GITHUB_TOKEN, which a build job must not hold: `secrets.X` or `secrets['X']`
# for any X but GITHUB_TOKEN, `toJSON(secrets)` (the context and functions are case-insensitive,
# as are secret names), or a bare `secrets` inside a `${{ … }}` expression (`${{ secrets }}`,
# `${{ fromJSON(secrets) }}`), matched whole. A `secrets` right after a word character, `.`, `/` or
# `-` is part of another name (`agent-secrets/bin`), not the context.
OTHER_SECRET = re.compile(
    r"(?<![\w./-])secrets\s*(?:\.\s*(?!GITHUB_TOKEN\b)\w+|\[\s*(?!['\"]GITHUB_TOKEN['\"]\s*\])[^\]]*\])"
    r"|\btojson\s*\(\s*secrets\s*\)"
    r"|\$\{\{(?:(?!\}\}).)*?(?<![\w./-])secrets\b(?!\s*[.\[])(?:(?!\}\}).)*\}\}",
    re.IGNORECASE,
)

DEPENDENCY_COMMANDS = {
    "bun", "bunx", "go", "node", "npx", "pulumi", "mise", "make",
    "python", "python3", "pip", "uv", "cargo", "sudo", "changie",
}
# npm runs a package's scripts under every subcommand (install, ci, exec, run, test, …) but these
# two: view reads the registry, and publish of a tarball (the word right after `publish` ending in
# `.tgz`, where the release jobs put it) uploads the tarball it is handed and runs no package
# script. A publish of a directory runs the package's prepack, so it is dependency code, and a
# `.tgz` behind a flag is one (`npm publish --tag x.tgz` publishes the directory under the tag
# x.tgz): NO_TARBALL says why.
NPM_ALLOWED = {"view", "publish"}
NO_TARBALL = "without a tarball right after it (the tarball must be the word after `publish`; a directory publish runs the package's prepack)"
# docker runs a container's code under these, and under the long forms of the same on
# DOCKER_DEPENDENCY_LONG; `docker login`, `docker buildx imagetools`, `docker image ls` and
# `docker container ls` move only credentials, manifests and listings. The subcommand is the first
# word past docker's global options: every leading `-` word, and the value after one on
# DOCKER_GLOBAL_VALUES (`--config /tmp/c`, `-H tcp://x`; `--config=/tmp/c` is one word already).
DOCKER_DEPENDENCY = {"build", "run", "compose", "exec"}
DOCKER_DEPENDENCY_LONG = {
    ("container", "run"), ("container", "exec"), ("image", "build"), ("buildx", "build"),
    ("buildx", "bake"),
}
DOCKER_GLOBAL_VALUES = {
    "--config", "-c", "--context", "-H", "--host", "-l", "--log-level", "--tlscacert",
    "--tlscert", "--tlskey",
}
# The shells whose `run:` the tokeniser below reads, by the first word of the shell the step runs
# under: its `shell:`, else the job's `defaults.run.shell`, else the workflow's, else bash
# (GitHub's `bash`, `sh` or a template such as `bash -e {0}`); any other is an interpreter whose
# body it cannot read.
SHELLS = {"bash", "sh"}
DEPENDENCY_USES = (
    "actions/setup-go",
    "./.github/actions/setup-bun",
    "oven-sh/setup-bun",
    "./.github/actions/install-",
    "docker/build-push-action",
    "docker/setup-qemu-action",
)
DEPENDENCY_PATH = re.compile(r"(^|/)(scripts|out)/")
PATH_PREFIX = re.compile(r"^(\$\{?GITHUB_WORKSPACE\}?/)?(\.\.?/)*")

# The only actions a credentialed job may use, compared before the `@` and lower-cased (GitHub
# resolves `Actions/Checkout@…` too).
CREDENTIALED_USES = {
    "actions/checkout",
    "actions/download-artifact",
    "actions/setup-node",
    "actions/attest",
    "actions/attest-build-provenance",
    "docker/login-action",
}


def is_release_push(command: str) -> bool:
    """Whether the command word names release-push.sh, at any path: what it is left with after a
    path relative to the checkout sheds its prefix, so a bare `release-push.sh`, the relative
    `./release-push.sh` and `.github/scripts/release-push.sh` all read as the one script.
    Rule 6 uses this to require a checkout before a release support step."""
    return PATH_PREFIX.sub("", command).rsplit("/", 1)[-1] == "release-push.sh"


def from_checkout(command: str) -> bool:
    """Whether the command word runs one of NOT_DEPENDENCY_SCRIPTS from the checkout: its path
    behind a WORKSPACE_ANCHORS prefix. A bare or `./` path, a `../` or any other prefix anchors
    nothing, since a working-directory or a `cd` may have moved the shell."""
    for anchor in WORKSPACE_ANCHORS:
        if command.startswith(anchor):
            return command[len(anchor):] in NOT_DEPENDENCY_SCRIPTS
    return False


def dependency_command(words: list[str]) -> str | None:
    """How the message names the command when it is dependency code (`'bun'`, `'npm ci'`, `'docker
    container run'`, `'npm publish' without a tarball right after it (…)`), else None."""
    command = words[0]
    if command in DEPENDENCY_COMMANDS:
        return f"'{command}'"
    if command == "npm":
        if len(words) < 2 or words[1].startswith("-"):
            return f"'{command}'"
        if words[1] not in NPM_ALLOWED:
            return f"'npm {words[1]}'"
        if words[1] == "publish":
            tarball = words[2] if len(words) > 2 else ""
            if tarball.startswith("-") or not tarball.endswith(".tgz"):
                return f"'npm publish' {NO_TARBALL}"
        return None
    if command == "docker":
        rest = words[1:]
        while rest and rest[0].startswith("-"):
            if rest.pop(0) in DOCKER_GLOBAL_VALUES and rest:
                rest.pop(0)
        if rest and rest[0] in DOCKER_DEPENDENCY:
            return f"'docker {rest[0]}'"
        if tuple(rest[:2]) in DOCKER_DEPENDENCY_LONG:
            return f"'docker {rest[0]} {rest[1]}'"
        return None
    path = PATH_PREFIX.sub("", command)
    name = path.rsplit("/", 1)[-1]
    if name == "legion-cli-release":
        return f"'{command}'"
    if name == "release-plan.sh":
        return f"'{command}' (it runs changie)"
    # The exemptions are the checkout's own scripts, run from the checkout (from_checkout), not a
    # name counted at any path or under any directory: release-push.sh's other commands are no
    # dependency code, and a script elsewhere is not one of them,
    # whatever it is called.
    relative = "/" in path and "$" not in path and not path.startswith(("/", "~", "-"))
    if (DEPENDENCY_PATH.search(path) or relative) and not from_checkout(command):
        return f"'{command}'"
    return None


def shell_of(step: Mapping, job: Mapping, workflow: Mapping) -> tuple[str, int | None]:
    """The first word of the shell the step's `run:` runs under, and the line of the `shell:` that
    sets it: the step's own, else the job's `defaults.run.shell`, else the workflow's, else bash,
    GitHub's default on Linux, set nowhere."""
    scopes = [step]
    for scope in (job, workflow):
        defaults = scope.get("defaults")
        run = defaults.get("run") if isinstance(defaults, Mapping) else None
        if isinstance(run, Mapping):
            scopes.append(run)
    for scope in scopes:
        shell = scope.get("shell")
        if isinstance(shell, str):
            return (shell.split() or [""])[0], scope.lines.get("shell")
    return "bash", None


# The job and the workflow a composite action's step is read under: none of either's defaults
# reaches it.
NO_SCOPE = Mapping()
NO_SCOPE.lines = {}


def resolved(path: Path) -> Path | None:
    """path as GitHub's runner opens it: `..` removed as text first, as .NET's Path.GetFullPath
    does, then every symbolic link followed; None where that fails (a loop, a missing path, a NUL
    byte, or a chain of links too long for Python 3.12's recursive realpath)."""
    try:
        return Path(os.path.realpath(os.path.normpath(path), strict=True))
    except (OSError, ValueError, RecursionError):
        return None


def local_action_code(uses: str, seen: set[Path]) -> str | None:
    """How a local action runs dependency code, read off its action.yml in the checkout: each step
    of a composite action as dependency_code reads a job's step, under no job or workflow default;
    any other kind of action, or one this check cannot read, as dependency code itself."""
    steps, unread = composite_steps(uses, seen)
    if unread:
        return unread
    found = []
    for index, step in enumerate(steps):
        if isinstance(step, Mapping):
            if what := dependency_code(step, NO_SCOPE, NO_SCOPE, seen):
                found.append(f"{describe(step, index)} {what}")
    return "; ".join(found) or None


def composite_steps(uses: str, seen: set[Path]) -> tuple[list, str | None]:
    """A local action's steps, read off its action.yml in the checkout, or none and why it cannot
    be read as a composite action's (a folder that does not resolve; a folder or an action file
    outside the checkout (resolved), which it never opens; no action.yml; YAML that does not parse;
    another kind of action)."""
    directory = resolved(CHECKOUT / uses)
    if directory is None:
        return [], "has no action.yml in the checkout for this check to read"
    if not directory.is_relative_to(CHECKOUT):
        return [], "is outside the repository's checkout"
    if directory in seen:
        return [], None
    seen.add(directory)
    files = [directory / name for name in ("action.yml", "action.yaml") if (directory / name).is_file()]
    if not files:
        return [], "has no action.yml in the checkout for this check to read"
    action_file = resolved(files[0])
    if action_file is None:
        return [], "has no action.yml in the checkout for this check to read"
    if not action_file.is_relative_to(CHECKOUT):
        return [], f"has an {files[0].name} outside the repository's checkout"
    try:
        action = yaml.load(action_file.read_text(), Loader=LineLoader)
    except yaml.YAMLError:
        return [], f"has a {files[0].name} that is not valid YAML"
    runs = action.get("runs") if isinstance(action, Mapping) else None
    using = runs.get("using") if isinstance(runs, Mapping) else None
    if using != "composite":
        return [], f"runs '{using}', a program this check cannot read"
    return list(runs.get("steps") or []), None


def dependency_code(step: Mapping, job: Mapping, workflow: Mapping, seen: set[Path]) -> str | None:
    """How the step runs dependency code (`runs 'bun'`, `uses 'actions/setup-go@…'`, `runs its body
    under shell 'python', not bash or sh`, `uses './.github/actions/x', whose step …`), or None."""
    found = []
    uses = step.get("uses")
    if isinstance(uses, str) and uses.lower().startswith(DEPENDENCY_USES):
        found.append(f"uses '{uses}'")
    elif isinstance(uses, str) and uses.startswith("./"):
        if what := local_action_code(uses, seen):
            joined = "whose" if what.startswith("step") else "which"
            found.append(f"uses '{uses}', {joined} {what}")
    run = step.get("run")
    if isinstance(run, str):
        interpreter, _ = shell_of(step, job, workflow)
        if interpreter not in SHELLS:
            found.append(f"runs its body under shell '{interpreter}', not bash or sh")
        else:
            commands = []
            for words in commands_of(run):
                what = dependency_command(words)
                if what and what not in commands:
                    commands.append(what)
            if commands:
                found.append("runs " + ", ".join(commands))
    return " and ".join(found) or None


def write_scopes(job: Mapping, workflow: Mapping) -> list[str]:
    """The write scopes the job holds: its own `permissions`, or, when it declares none, the
    workflow's, which GitHub gives a job that has no block of its own."""
    permissions = job["permissions"] if "permissions" in job else workflow.get("permissions")
    if permissions == "write-all":
        return list(WRITE_SCOPES)
    if not isinstance(permissions, Mapping):
        return []
    return [scope for scope in WRITE_SCOPES if permissions.get(scope) == "write"]


class Caller(NamedTuple):
    """A job that calls a local workflow, as rule 10 reads the called jobs through it: its file,
    the name GitHub puts before theirs, the write scopes it holds and the `permissions` they come
    from, whether any `permissions` is declared on the way (it or its workflow, or a caller before
    it), the texts it and each caller before it hand over (`with:`, `secrets:`), the `secrets:
    inherit` that hands over every secret of the top-level workflow when each call on the way
    inherits, and the files of the calls on the way."""

    path: Path
    label: str
    scopes: tuple[str, ...]
    permissions_site: tuple[Path, int]
    declared: bool
    texts: tuple
    inherits: tuple[Path, int] | None
    chain: tuple[Path, ...]


def held_scopes(job: Mapping, workflow: Mapping, caller: Caller | None) -> list[str]:
    """The write scopes a job holds. In a called workflow GitHub gives the job its own
    `permissions`, else its workflow's, or the caller's when neither declares any, and refuses the
    run when the job asks for a scope beyond what the caller holds: a refused run holds nothing, so
    a scope the job asks for counts only when the caller holds it too."""
    own = write_scopes(job, workflow)
    if caller is None:
        return own
    if "permissions" in job or "permissions" in workflow:
        return [scope for scope in own if scope in caller.scopes]
    return list(caller.scopes)


def needs_of(job: Mapping) -> list:
    """The jobs a job needs, as GitHub reads `needs:`: one name, or a list of them."""
    needs = job.get("needs")
    return [needs] if isinstance(needs, str) else needs if isinstance(needs, list) else []


# The path of the workflow-level `env:` texts, which every job's scan takes in with its own: GitHub
# gives those variables to every step of every job.
WORKFLOW_ENV = ("workflow", "env")
# The first part of the path of a text a caller hands a called job (rule 10), before the caller's
# file: (CALLER, path, "with", "commit").
CALLER = "caller"
INHERIT = "secrets: inherit"


def texts_of(node, path=(), line=0) -> list[tuple[tuple, int, str]]:
    """Every key and every string value under node, with where it is: (path, line, text)."""
    texts = []
    if isinstance(node, Mapping):
        for key, value in node.items():
            key_line = node.lines.get(key, line)
            texts.append((path + (key,), key_line, str(key)))
            texts += texts_of(value, path + (key,), key_line)
    elif isinstance(node, list):
        for index, item in enumerate(node):
            texts += texts_of(item, path + (index,), line)
    elif isinstance(node, str):
        texts.append((path, line, node))
    return texts


def deploy_key_step(run: str) -> bool:
    commands = commands_of(run)
    if len(commands) != 1:
        return False
    command, *args = commands[0]
    return (
        any(command == anchor + RELEASE_PUSH for anchor in WORKSPACE_ANCHORS)
        and args[:1] == ["push-pin"]
    )


def deploy_key_allowed(steps: list, path: tuple, text: str) -> bool:
    """Allow the key only in the env of the step that advances the release pin."""
    if len(path) != 4 or path[0] != "steps" or path[2:] != ("env", "DEPLOY_KEY"):
        return False
    if not DEPLOY_KEY_VALUE.fullmatch(text.strip()):
        return False
    run = steps[path[1]].get("run")
    return isinstance(run, str) and deploy_key_step(run)


def describe(step: Mapping, index: int) -> str:
    if isinstance(step.get("name"), str):
        return f"step '{step['name']}'"
    if isinstance(step.get("uses"), str):
        return f"step '{step['uses']}'"
    return f"step {index + 1}"


def describe_site(steps: list, path: tuple) -> str:
    """Where a text sits: `step 'Push tag' env.OTHER_KEY`, `env.DEPLOY_KEY` of the job, or `the
    workflow's env.DEPLOY_KEY` (WORKFLOW_ENV's texts, which every job inherits)."""
    if len(path) >= 2 and path[0] == "steps" and isinstance(path[1], int):
        rest = ".".join(str(part) for part in path[2:])
        return f"{describe(steps[path[1]], path[1])} {rest}".rstrip()
    if path[:2] == WORKFLOW_ENV:
        return "the workflow's " + ".".join(str(part) for part in path[1:])
    if path[:1] == (CALLER,):
        return "its caller's " + ".".join(str(part) for part in path[2:])
    return ".".join(str(part) for part in path)


def site_file(site: tuple, path: Path) -> Path:
    """The file a text sits in: its caller's for a text the caller hands over, else the job's."""
    return site[1] if site[:1] == (CALLER,) else path


def line_of(step: Mapping, fallback: int) -> int:
    return min(step.lines.values(), default=fallback)


def is_checkout(step: Mapping) -> bool:
    """Whether the step checks the repository out: its `uses:` names actions/checkout, owner and
    repository compared lower-cased, as GitHub resolves them. Rules 3 and 6 ask it."""
    uses = step.get("uses")
    return isinstance(uses, str) and uses.lower().startswith("actions/checkout@")


problems: list[str] = []
credentialed_jobs = 0
build_jobs = 0


def problem(path: Path, line: int, message: str) -> None:
    problems.append(f"{path}:{line}: {message}")


def check_job(
    path: Path, name: str, job: Mapping, job_line: int, steps: list, workflow: Mapping,
    release_build: bool = False, caller: Caller | None = None,
) -> None:
    global credentialed_jobs, build_jobs
    if not all(isinstance(step, Mapping) for step in steps):
        problem(
            path, job.lines.get("steps", job_line), f"job '{name}' has a step that is not a mapping"
        )
        return
    scopes = held_scopes(job, workflow, caller)
    texts = texts_of(job, line=job_line) + texts_of(
        workflow.get("env"), WORKFLOW_ENV, workflow.lines.get("env", 1)
    ) + list(caller.texts if caller else ())
    key_sites = [(site, line, text) for site, line, text in texts if DEPLOY_KEY_REF.search(text)]
    if caller and caller.inherits:
        key_sites.append(((CALLER, caller.inherits[0], "secrets"), caller.inherits[1], INHERIT))
    dependency = [
        (index, step, found)
        for index, step in enumerate(steps)
        if (found := dependency_code(step, job, workflow, set()))
    ]
    if release_build and not dependency:
        dependency = [(0, steps[0], "is a release build")] if steps else []
        if not steps:
            problem(path, job_line, f"job '{name}' is a release build, so its last step must be the tripwire 'run: {TRIPWIRE}'")

    for index, step in enumerate(steps):
        if not is_checkout(step):
            continue
        with_ = step.get("with")
        if isinstance(with_, Mapping) and "persist-credentials" in with_:
            value = with_["persist-credentials"]
            if value is False:
                continue
            line = with_.lines.get("persist-credentials", line_of(step, job_line))
            found = f"found {json.dumps(value)}"
            if isinstance(value, str):
                found += ", a string"
        else:
            line = line_of(step, job_line)
            found = "it is not set"
        problem(
            path, line,
            f"job '{name}' {describe(step, index)} must set 'persist-credentials: false', the "
            f"boolean, so no token is left in the checkout ({found})",
        )

    # 6. release-push.sh is in the checkout, so a checkout comes before the step that runs it:
    # the steps before the job's first checkout are the ones that would run it without one. Of
    # those, only the steps the tokeniser reads: another shell's body is not its to parse.
    for index, step in enumerate(steps):
        if is_checkout(step):
            break
        run = step.get("run")
        if not isinstance(run, str):
            continue
        if shell_of(step, job, workflow)[0] not in SHELLS:
            continue
        if any(is_release_push(words[0]) for words in commands_of(run)):
            problem(
                path, line_of(step, job_line),
                f"job '{name}' {describe(step, index)} runs {RELEASE_PUSH}, but no "
                f"actions/checkout before it puts the script in the workspace, so the step would "
                f"exit 127 and the job would carry on",
            )

    if scopes or key_sites:
        credentialed_jobs += 1
        for index, step, found in dependency:
            problem(
                path, line_of(step, job_line),
                f"job '{name}' holds a credential, but {describe(step, index)} {found}; "
                f"dependency code runs only in a job that holds none",
            )
        for index, step in enumerate(steps):
            uses = step.get("uses")
            if isinstance(uses, str) and uses.split("@", 1)[0].lower() not in CREDENTIALED_USES:
                problem(
                    path, step.lines.get("uses", line_of(step, job_line)),
                    f"job '{name}' holds a credential, but {describe(step, index)} uses '{uses}', "
                    f"which is not on the checker's allow-list for a job that holds a credential; "
                    f"add it there deliberately",
                )
        if job.get("cache-mode") != "none":
            found = (
                f"found {json.dumps(job['cache-mode'])}" if "cache-mode" in job else "it is not set"
            )
            problem(
                path, job.lines.get("cache-mode", job_line),
                f"job '{name}' holds a credential, so it must set 'cache-mode: none' to restore "
                f"no cache ({found})",
            )
        for key_path, line, text in key_sites:
            if text == INHERIT:
                problem(
                    site_file(key_path, path), line,
                    f"job '{name}' is handed every secret, secrets.DEPLOY_KEY among them, by its "
                    f"caller's '{INHERIT}'; the deploy key may appear only as 'DEPLOY_KEY: "
                    f"${{{{ secrets.DEPLOY_KEY }}}}' in the env of a step whose run calls {KEY_STEP}",
                )
            elif not deploy_key_allowed(steps, key_path, text):
                problem(
                    site_file(key_path, path), line,
                    f"job '{name}' names secrets.DEPLOY_KEY at {describe_site(steps, key_path)}; "
                    f"the deploy key may appear only as 'DEPLOY_KEY: ${{{{ secrets.DEPLOY_KEY }}}}' "
                    f"in the env of a step whose run calls {KEY_STEP}",
                )

    if dependency:
        build_jobs += 1
        index, step, found = dependency[0]
        what = f"{describe(step, index)} {found}"
        if "permissions" not in job and "permissions" not in workflow and not (caller and caller.declared):
            problem(
                path, job_line,
                f"job '{name}' runs dependency code ({what}), but declares no permissions and the "
                f"workflow declares none{', nor does any caller' if caller else ''}, so its token is "
                f"whatever the repository grants a job that declares no permissions, which this "
                f"check cannot read; set 'permissions: contents: read' on the job",
            )
        for scope in scopes:
            where, line = path, job.lines.get("permissions") or workflow.lines.get("permissions", job_line)
            held = f"holds '{scope}: write'"
            if "permissions" in job or "permissions" in workflow or caller is None:
                if "permissions" not in job:
                    held += " through the workflow's permissions, having none of its own"
            else:
                where, line = caller.permissions_site
                held += " through its caller's permissions, its job and workflow declaring none"
            problem(where, line, f"job '{name}' runs dependency code ({what}), but {held}")
        for site, line, text in texts:
            if secret := OTHER_SECRET.search(text):
                named = describe_site(steps, site) if site[:1] == (CALLER,) else "its text"
                problem(
                    site_file(site, path), line,
                    f"job '{name}' runs dependency code ({what}), but {named} names "
                    f"{secret.group(0)}; a build job holds no secret but GITHUB_TOKEN",
                )
        if caller and caller.inherits:
            problem(
                caller.inherits[0], caller.inherits[1],
                f"job '{name}' runs dependency code ({what}), but its caller's '{INHERIT}' hands it "
                f"every secret; a build job holds no secret but GITHUB_TOKEN",
            )
        if "continue-on-error" in job:
            problem(
                path, job.lines.get("continue-on-error", job_line),
                f"job '{name}' runs dependency code ({what}), so it must carry no "
                f"'continue-on-error:' (a true or an expression there reports a failed tripwire "
                f"as success to the jobs that need it)",
            )
        last = steps[-1]
        run = last.get("run")
        if not (isinstance(run, str) and run.strip() == TRIPWIRE and "uses" not in last):
            problem(
                path, line_of(last, job_line),
                f"job '{name}' runs dependency code ({what}), so its last step must be the "
                f"tripwire 'run: {TRIPWIRE}'",
            )
        else:
            for key in ("if", "continue-on-error"):
                if key in last:
                    problem(
                        path, last.lines.get(key, line_of(last, job_line)),
                        f"job '{name}' runs dependency code ({what}), so its tripwire step must "
                        f"carry no '{key}:'",
                    )
            shell, shell_line = shell_of(last, job, workflow)
            if shell not in SHELLS:
                problem(
                    path, shell_line or line_of(last, job_line),
                    f"job '{name}' runs dependency code ({what}), so its tripwire step must run "
                    f"under bash or sh (found '{shell}'), which is what runs {TRIPWIRE}",
                )


# A job-level `if:`, read as GitHub does. A string literal is text, not a call or a context read
# (GitHub quotes with `'…'`, escaping a quote as `''`), so the strip removes each one first — but
# for the quoted job id of an index (`needs['x']`), STRING_LITERAL's first alternative, which the
# strip keeps for NEEDS_OUTPUTS and NEEDS_RESULT to read. Those take a job by dot
# (`needs.x.outputs`) or by index (`needs['x'].result`), a job id being letters, digits, `_` and
# `-`; the context and functions are case-insensitive, and whitespace may sit around `.`, `(`,
# `)`, `[` and `]`.
STRING_LITERAL = re.compile(r"(\bneeds\s*\[\s*'[\w-]+'\s*\])|'(?:[^']|'')*'", re.IGNORECASE)
ALWAYS = re.compile(r"\balways\s*\(\s*\)", re.IGNORECASE)
NEEDS_REF = r"\bneeds\s*(?:\.\s*([\w-]+)|\[\s*['\"]([\w-]+)['\"]\s*\])\s*\.\s*"
NEEDS_OUTPUTS = re.compile(NEEDS_REF + r"outputs\b", re.IGNORECASE)
NEEDS_RESULT = re.compile(NEEDS_REF + r"result\b", re.IGNORECASE)


def ancestors(jobs: Mapping, name: str) -> list[str]:
    """Every job upstream of the named one through `needs`, at any distance, in the file's job
    order. A visited set keeps a cycle from looping the walk; a `needs` entry that names no job of
    the file is ignored (GitHub refuses such a workflow at parse)."""
    seen = {name}
    pending = [name]
    while pending:
        for need in needs_of(jobs[pending.pop()]):
            if need not in seen and isinstance(jobs.get(need), Mapping):
                seen.add(need)
                pending.append(need)
    return [job for job in jobs if job != name and job in seen]


def check_conditions(path: Path, jobs: Mapping) -> None:
    """5. Each job-level `if:`, steps or not (a step's `if:` is never read: its implicit success()
    is over the job's own earlier steps, not over `needs`). A non-string `if:` (`if: true`) calls
    no always() and reads nothing."""
    for name, job in jobs.items():
        if not isinstance(job, Mapping) or "if" not in job:
            continue
        cond = job["if"]
        cond = STRING_LITERAL.sub(r"\1", cond) if isinstance(cond, str) else ""
        line = job.lines.get("if", jobs.lines.get(name, 1))
        if ALWAYS.search(cond):
            # 5a. always() turns GitHub's gating off, so every job whose outputs the condition
            # reads must have its result tested, else a failed or skipped one is read through its
            # empty outputs (`'' != 'true'` is true).
            tested = {
                (match.group(1) or match.group(2)).lower()
                for match in NEEDS_RESULT.finditer(cond)
            }
            missing: list[str] = []
            for match in NEEDS_OUTPUTS.finditer(cond):
                read = match.group(1) or match.group(2)
                if read not in missing and read.lower() not in tested:
                    missing.append(read)
            if missing:
                reads = ", ".join(f"needs.{read}.outputs" for read in missing)
                tests = ", ".join(f"needs.{read}.result" for read in missing)
                problem(
                    path, line,
                    f"job '{name}' calls always() in its if: and reads {reads}, but does not test "
                    f"{tests}; always() turns GitHub's own gating off, so a failed or skipped job "
                    f"is read through its empty outputs",
                )
            continue
        # 5b. Without always(), GitHub's implicit success() decides first (an explicit success()
        # is the implicit one), and it is false whenever any job upstream through `needs`, at any
        # distance, was skipped (actions/runner#491): a job upstream with an `if:` of its own can
        # be, so the condition never decides anything.
        skippable = [ancestor for ancestor in ancestors(jobs, name) if "if" in jobs[ancestor]]
        if skippable:
            upstream = ", ".join(f"'{ancestor}'" for ancestor in skippable)
            carry = (
                f"job {upstream} upstream of it through needs carries an if: of its own"
                if len(skippable) == 1
                else f"jobs {upstream} upstream of it through needs carry an if: of their own"
            )
            problem(
                path, line,
                f"job '{name}' has an if: that calls no always(), but {carry}; GitHub's implicit "
                f"success() is then false whenever any job upstream was skipped, whatever this "
                f"if: says, so the if: must call always() and test needs.<job>.result for each "
                f"job it reads",
            )


def triggers_of(doc: Mapping) -> list[str]:
    """The events a workflow's `on:` names, as a word, a list or a mapping. YAML 1.1, which this
    loader reads, takes the key `on` for the boolean true."""
    on = doc.get("on", doc.get(True))
    if isinstance(on, str):
        return [on]
    if isinstance(on, (list, dict)):
        return [str(event) for event in on]
    return []


def holds_only(job: Mapping, scopes: dict[str, str]) -> bool:
    return job.get("permissions") == scopes and "environment" not in job and not any(
        OTHER_SECRET.search(text) for _, _, text in texts_of(job)
    )


def check_test_publisher(doc: Mapping, jobs: Mapping) -> None:
    on = doc.get("on", doc.get(True))
    trigger = on.get("workflow_run") if isinstance(on, Mapping) else None
    if trigger != {"workflows": ["Release Packages"], "types": ["completed"], "branches": ["main"]}:
        problem(LISTENER, doc.lines.get("on", 1), "the test image publisher must receive completed Release Packages runs on main")
    required = (
        "github.event_name == 'workflow_run'",
        f"github.event.workflow_run.path == '{RELEASE}'",
        "github.event.workflow_run.conclusion == 'success'",
        "github.event.workflow_run.head_repository.full_name == github.repository",
        "github.event.workflow_run.head_branch == 'main'",
        "github.event.workflow_run.event == 'workflow_dispatch'",
    )
    target = required_job(LISTENER, TEST_IMAGES, "publishes archives from manual release builds")
    if target is None:
        return
    job, line = target
    if not holds_only(job, {"actions": "read", "packages": "write"}):
        problem(LISTENER, line, f"job '{TEST_IMAGES}' must hold registry write and artifact read only, with no release environment or secret")
    for step in job.get("steps") or []:
        if isinstance(step, Mapping) and is_checkout(step):
            problem(LISTENER, line_of(step, line), f"job '{TEST_IMAGES}' may not check out a tree")
    check_job_guard(LISTENER, TEST_IMAGES, job, line, required)
    signer = required_job(LISTENER, SIGN_TEST_IMAGES, "signs the Dispatch images of manual release builds")
    if signer is not None:
        job, line = signer
        if not holds_only(job, {"attestations": "write", "id-token": "write"}):
            problem(LISTENER, line, f"job '{SIGN_TEST_IMAGES}' must hold the signing scopes only, with no release environment or secret")
        steps = [step for step in job.get("steps") or [] if isinstance(step, Mapping)]
        if not steps or any(
            str(step.get("uses")).split("@")[0] != "actions/attest"
            or (step.get("with") or {}).get("predicate-type") != TEST_IMAGE_STATEMENT
            for step in steps
        ):
            problem(LISTENER, line, f"job '{SIGN_TEST_IMAGES}' may only sign a statement of the type {TEST_IMAGE_STATEMENT}")
        check_job_guard(LISTENER, SIGN_TEST_IMAGES, job, line, required)
    for name, other in jobs.items():
        if name not in (TEST_IMAGES, SIGN_TEST_IMAGES) and isinstance(other, Mapping) and write_scopes(other, doc):
            check_job_guard(LISTENER, name, other, jobs.lines.get(name, 1), (PRODUCTION,))


def check_job_guard(path: Path, name: str, job: Mapping, line: int, required: tuple[str, ...]) -> None:
    line = job.lines.get("if", line)
    try:
        conjuncts = top_level_conjuncts(job.get("if"))
    except ConditionError as error:
        problem(path, line, f"job '{name}' has an invalid event condition: {error}")
        return
    if conjuncts is None:
        problem(path, line, f"job '{name}' must use a conjunction for its event condition")
        return
    for term in required:
        if term not in conjuncts:
            problem(path, line, f"job '{name}' top-level condition lacks {term}")


CREDENTIAL_FREE_BUILDS = {
    "legion_build", "pi_envoy_build", "pi_legion_build", "pi_dispatch_build", "claude_envoy_build",
    "worker_image", "worker_image_test", "dist_build", "envoy_image_build", "envoy_image_test",
    "merge_window_docker", "intake_receiver_docker", "envoy_archive_build",
    "infra_check", "infra_build", "nats_hub_build", "postgres_fixture_build", "postgres_fixture_test", "loadtest_image_build",
}


loaded: dict[Path, tuple[Mapping, Mapping]] = {}
for path in WORKFLOWS:
    try:
        text = path.read_text()
    except FileNotFoundError:
        problems.append(f"{path} is missing")
        continue
    try:
        doc = yaml.load(text, Loader=LineLoader)
    except yaml.YAMLError as error:
        problems.append(f"{path} is not valid YAML: {error}")
        continue
    jobs = doc.get("jobs") if isinstance(doc, Mapping) else None
    if not isinstance(jobs, Mapping):
        problems.append(f"{path}:1: has no jobs mapping")
        continue
    loaded[path] = (doc, jobs)
    for name, job in jobs.items():
        if not isinstance(job, Mapping):
            continue
        if not isinstance(job.get("steps"), list):
            continue
        check_job(
            path, str(name), job, jobs.lines.get(name, 1), job["steps"], doc,
            (path == RELEASE and name in CREDENTIAL_FREE_BUILDS) or path == CLI,
        )


# 10. The workflows read through a call, by file; those missing, and those that are not valid
# YAML or hold no jobs (reported once, as a file of WORKFLOWS is).
called: dict[Path, tuple[Mapping, Mapping]] = {}
unreadable: set[Path] = set()
broken: set[Path] = set()
# GitHub runs the top-level workflow and at most nine levels of called ones.
CALL_LEVELS = 10
LOCAL_CALL = re.compile(r"\./(\.github/workflows/[^/@]+\.ya?ml)")
REMOTE_CALL = re.compile(r"([A-Za-z0-9-]+/(?!\.\.?/)[A-Za-z0-9_.-]+)/\.github/workflows/[^/@]+\.ya?ml@[^\s@]+")
REPOSITORY = "cybermonklabs/legion"


def called_workflow(uses) -> Path | None:
    """The local workflow a job's `uses:` calls when rule 10 reads it through the call: a file of
    .github/workflows that is not on WORKFLOWS, whose files are checked on their own."""
    match = LOCAL_CALL.fullmatch(uses) if isinstance(uses, str) else None
    if match is None:
        return None
    target = Path(match.group(1))
    return None if target in WORKFLOWS else target


def spelled_as_read(uses) -> bool:
    """Whether a job's `uses:` is in a spelling rule 10 reads: this repository's workflow as
    ./.github/workflows/<file>, or another repository's as <owner>/<repo>/.github/workflows/<file>@<ref>,
    owner and repository compared lower-cased, as GitHub compares them."""
    if not isinstance(uses, str):
        return False
    if LOCAL_CALL.fullmatch(uses):
        return True
    remote = REMOTE_CALL.fullmatch(uses)
    return remote is not None and remote.group(1).lower() != REPOSITORY


def spelling_of(uses) -> str:
    """The spelling a refused `uses:` names for a workflow of this repository: its last segment,
    without a ref, when that is a YAML file name."""
    name = str(uses).rsplit("/", 1)[-1].split("@", 1)[0]
    return f"./.github/workflows/{name if re.fullmatch(r'.+\.ya?ml', name) else '<file>.yaml'}"


def load_called(target: Path) -> tuple[Mapping, Mapping] | None:
    """The called workflow and its jobs, read once, or None."""
    if target in called:
        return called[target]
    if target in unreadable or target in broken:
        return None
    try:
        text = target.read_text()
    except OSError:
        unreadable.add(target)
        return None
    broken.add(target)
    try:
        doc = yaml.load(text, Loader=LineLoader)
    except yaml.YAMLError as error:
        problems.append(f"{target} is not valid YAML: {error}")
        return None
    jobs = doc.get("jobs") if isinstance(doc, Mapping) else None
    if not isinstance(jobs, Mapping):
        problems.append(f"{target}:1: has no jobs mapping")
        return None
    broken.discard(target)
    called[target] = (doc, jobs)
    return called[target]


def check_call(
    path: Path, label: str, job: Mapping, line: int, workflow: Mapping, parent: Caller | None,
    release_build: bool,
) -> None:
    """Rule 10: each job of the workflow the job calls, read as GitHub runs it under this caller,
    and the guards that keep the called workflow to its callers: its triggers, its concurrency, and
    each job's environment, concurrency and calls."""
    target = called_workflow(job.get("uses"))
    if target is None:
        return
    uses_line = job.lines.get("uses", line)
    chain = (parent.chain if parent else ()) + (path,)
    if target in chain or len(chain) >= CALL_LEVELS:
        problem(path, uses_line, f"job '{label}' calls {target} in a loop or past GitHub's {CALL_LEVELS} levels of workflows")
        return
    loaded_call = load_called(target)
    if loaded_call is None:
        if target in unreadable:
            problem(path, uses_line, f"job '{label}' calls {target}, which this check cannot read")
        return
    doc, jobs = loaded_call
    triggers = triggers_of(doc)
    if set(triggers) != {"workflow_call"}:
        problem(
            target, doc.lines.get("on", 1),
            f"a workflow called by job '{label}' may only declare the trigger workflow_call, so it "
            f"runs only through its callers (found: {', '.join(triggers) or 'no on:'})",
        )
    if "concurrency" in doc:
        problem(target, doc.lines["concurrency"], f"a workflow called by job '{label}' must not hold a concurrency slot")
    if "permissions" in job:
        site = (path, job.lines["permissions"])
    elif "permissions" in workflow:
        site = (path, workflow.lines["permissions"])
    else:
        site = parent.permissions_site if parent else (path, line)
    secrets = job.get("secrets")
    caller = Caller(
        path=path, label=label, scopes=tuple(held_scopes(job, workflow, parent)), permissions_site=site,
        declared="permissions" in job or "permissions" in workflow or bool(parent and parent.declared),
        texts=(parent.texts if parent else ()) + tuple(
            texts_of(job.get("with"), (CALLER, path, "with"), job.lines.get("with", line))
            + texts_of(secrets if isinstance(secrets, Mapping) else None, (CALLER, path, "secrets"),
                       job.lines.get("secrets", line))
        ),
        inherits=(path, job.lines.get("secrets", line))
        if secrets == "inherit" and (parent is None or parent.inherits) else None,
        chain=chain,
    )
    for name, called_job in jobs.items():
        if not isinstance(called_job, Mapping):
            continue
        called_label, called_line = f"{label} / {name}", jobs.lines.get(name, 1)
        if "environment" in called_job:
            problem(target, called_job.lines["environment"], f"job '{called_label}' must not set environment")
        if "concurrency" in called_job:
            problem(target, called_job.lines["concurrency"], f"job '{called_label}' must not hold a concurrency slot")
        if isinstance(called_job.get("steps"), list):
            check_job(target, called_label, called_job, called_line, called_job["steps"], doc, release_build, caller)
        elif "uses" in called_job and called_workflow(called_job["uses"]) is None:
            problem(
                target, called_job.lines["uses"],
                f"job '{called_label}' may call only a local workflow that this check reads through "
                f"the call, not {called_job['uses']}",
            )
        else:
            check_call(target, called_label, called_job, called_line, doc, caller, release_build)


for path, (doc, jobs) in list(loaded.items()):
    for name, job in jobs.items():
        if isinstance(job, Mapping) and not isinstance(job.get("steps"), list):
            check_call(path, str(name), job, jobs.lines.get(name, 1), doc, None,
                       path == RELEASE and name in CREDENTIAL_FREE_BUILDS)


def required_job(path: Path, name: str, must: str) -> tuple[Mapping, int] | None:
    """The named job and its line, or None after reporting that the workflow lacks it."""
    doc, jobs = loaded[path]
    job = jobs.get(name)
    if isinstance(job, Mapping):
        return job, jobs.lines.get(name, 1)
    problem(path, doc.lines.get("jobs", 1), f"no job '{name}', which {must}")
    return None


def check_backfill() -> None:
    if BACKFILL not in loaded:
        return
    doc, jobs = loaded[BACKFILL]
    on = doc.get("on", doc.get(True))
    call = on.get("workflow_call") if isinstance(on, Mapping) else None
    if not isinstance(call, Mapping) or set(call) != {"outputs"}:
        problem(BACKFILL, doc.lines.get("on", 1), "job 'plan_releases' planning may declare only workflow_call outputs, no inputs or secrets")
    if doc.get("permissions") != {}:
        problem(BACKFILL, doc.lines.get("permissions", 1), "planning and backfill jobs must declare their own permissions")
    if doc.get("concurrency") != BACKFILL_QUEUE:
        problem(BACKFILL, doc.lines.get("concurrency", 1), "backfill must keep a single pending dispatch and a distinct group per release run")
    ref_guards = ("needs.ref.result == 'success'", "needs.ref.outputs.main == 'true'")
    manual = {
        "ref": ({}, [], ()),
        "render": ({"contents": "read"}, ["ref"], ("!cancelled()", *ref_guards)),
        "upload": ({"contents": "write"}, ["ref", "render"],
                   (*ref_guards, "needs.render.result == 'success'", "needs.render.outputs.count != '0'")),
    }
    for name in jobs:
        if name not in manual and name not in {"plan_releases", "reserve_releases"}:
            problem(BACKFILL, jobs.lines.get(name, 1), f"job '{name}' is not part of manual backfill or read-only planning followed by reservation")
    for name, (permissions, needs, guards) in manual.items():
        target = required_job(BACKFILL, name, "belongs to the direct backfill")
        if target is None:
            continue
        job, line = target
        if job.get("permissions") != permissions or needs_of(job) != needs:
            problem(BACKFILL, line, f"job '{name}' must retain its backfill permissions and dependencies")
        check_job_guard(BACKFILL, name, job, line, (MANUAL_BACKFILL, *guards))
    for name, permissions in (
        ("plan_releases", {"contents": "read"}),
        ("reserve_releases", {"contents": "write"}),
    ):
        target = required_job(BACKFILL, name, "plans read-only before reserving exact tags")
        if target is None:
            continue
        job, line = target
        forbidden = ("environment", "secrets", "concurrency", "continue-on-error")
        texts = texts_of(job) + texts_of(doc.get("env"))
        if job.get("permissions") != permissions or any(key in job for key in forbidden) or any(
            OTHER_SECRET.search(text) for _, _, text in texts
        ):
            problem(BACKFILL, line, f"job '{name}' must retain its exact planning scope with no environment, secret or extra concurrency")
        expected_needs = ["plan_releases"] if name == "reserve_releases" else []
        if needs_of(job) != expected_needs:
            problem(BACKFILL, job.lines.get("needs", line), f"job '{name}' must need {', '.join(expected_needs) or 'no other job'} only")
        steps = job.get("steps") or []
        if name == "reserve_releases":
            check_job_guard(BACKFILL, name, job, line, ("!cancelled()", "needs.plan_releases.result == 'success'"))
            if job.get("cache-mode") != "none":
                problem(BACKFILL, job.lines.get("cache-mode", line), f"job '{name}' must reserve without restoring a cache")
            checkouts = [step.get("with") for step in steps if isinstance(step, Mapping) and is_checkout(step)]
            if len(checkouts) != 1 or not isinstance(checkouts[0], Mapping) or checkouts[0].get("sparse-checkout") != ".github":
                problem(BACKFILL, line, f"job '{name}' must use a single checkout scoped to .github")
        else:
            check_job_guard(BACKFILL, name, job, line, (PRODUCTION, "github.ref == 'refs/heads/main'"))
            if job.get("cache-mode") != "read":
                problem(BACKFILL, line, f"job '{name}' must use read-only cache access")
            if not steps or not isinstance(steps[-1], Mapping) or steps[-1].get("run", "").strip() != TRIPWIRE:
                problem(BACKFILL, line, f"job '{name}' must end in the no-credential tripwire")


def public_write(step: Mapping) -> bool:
    uses = str(step.get("uses", "")).split("@", 1)[0].lower()
    if uses == "actions/attest-build-provenance":
        return True
    for words in commands_of(str(step.get("run", ""))):
        command = words[0].rsplit("/", 1)[-1]
        if command in {"release-create.sh", "release-publish-npm.sh", "release-publish-index.sh"}:
            return True
        if command == "release-push.sh" and len(words) > 1 and words[1] in {"release", "push-pin", "add-asset"}:
            return True
        if words[:2] == ["npm", "publish"] or words[:3] == ["gh", "release", "create"]:
            return True
        if words[:2] == ["skopeo", "copy"] and any(word.startswith("docker://") for word in words):
            return True
        if words[:5] == ["docker", "buildx", "imagetools", "create", "--tag"]:
            return True
    return False


def commit_image_write(job: Mapping, step: Mapping, *, postgres: bool = False) -> bool:
    try:
        terms = top_level_conjuncts(step.get("if"))
    except ConditionError:
        return False
    if terms is None:
        return False
    if postgres:
        env = job.get("env") or {}
        if ("inputs.postgres_digest != ''" not in terms
                or env.get("POSTGRES_IMAGE") != "ghcr.io/cybermonklabs/legion/ci"
                or env.get("POSTGRES_DIGEST") != "${{ inputs.postgres_digest }}"
                or step.get("env") or "steps.postgres.outcome == 'success'" not in terms):
            return False
    elif "inputs.nats_digest != ''" not in terms:
        return False
    uses = str(step.get("uses", "")).split("@", 1)[0].lower()
    if uses == "actions/attest-build-provenance":
        with_ = step.get("with") or {}
        if postgres:
            return "steps.postgres.outputs.signed != 'true'" in terms and with_ == {
                "subject-name": "${{ env.POSTGRES_IMAGE }}",
                "subject-digest": "${{ inputs.postgres_digest }}",
            }
        return with_.get("subject-name") == "${{ env.NATS_IMAGE }}" and with_.get("subject-digest") == "${{ inputs.nats_digest }}"
    writes = []
    for words in commands_of(str(step.get("run", ""))):
        if words[:2] == ["skopeo", "copy"] and any(word.startswith("docker://") for word in words):
            if postgres:
                writes.append("steps.postgres.outputs.held != 'true'" in terms and words == [
                    "skopeo", "copy", "--all", "--preserve-digests", "$archive",
                    "docker://$POSTGRES_IMAGE:postgres-fixture-sha-$GITHUB_SHA",
                ])
                continue
            destinations = [word for word in words if word.startswith("docker://")]
            writes.append(destinations == ["docker://$ref"] or all(
                word.startswith("docker://$NATS_IMAGE:nats-hub-sha-") for word in destinations
            ))
        elif public_write(Mapping(run=" ".join(words))):
            return False
    return bool(writes) and all(writes)


def requires_source(raw, output: str, *, commit_only: bool = False) -> bool:
    try:
        terms = top_level_conjuncts(raw)
    except ConditionError:
        return False
    wanted = f"steps.source.outputs.{output} == 'true'"
    if terms is not None and {"steps.source.outcome == 'success'", wanted}.issubset(terms):
        return True
    if commit_only and isinstance(raw, str):
        try:
            groups = top_level_conjuncts(condition_text(raw))
            candidates = groups if groups is not None else [condition_text(raw)]
            for term in candidates:
                alternatives = operands(term, "||")
                if len(alternatives) != 2 or "inputs.version == ''" not in alternatives:
                    continue
                guarded = next(part for part in alternatives if part != "inputs.version == ''")
                conjuncts = top_level_conjuncts(guarded)
                if conjuncts is not None and {"steps.source.outcome == 'success'", wanted}.issubset(conjuncts):
                    return True
        except ConditionError:
            pass
    return False


def check_postgres_signer() -> None:
    name = "publish_postgres"
    target = required_job(INFRA, name, "publishes the PostgreSQL fixture independently")
    if target is None:
        return
    job, line = target
    check_job_guard(INFRA, name, job, line, (PRODUCTION, "github.ref == 'refs/heads/main'", "inputs.postgres_digest != ''"))
    if "concurrency" in job:
        problem(INFRA, job.lines.get("concurrency", line), f"job '{name}' must hold no queue: it writes only its commit's fixture tag")
    scopes = {"contents": "read", "packages": "write", "attestations": "write", "id-token": "write"}
    if (job.get("permissions") != scopes or job.get("cache-mode") != "none"
            or job.get("environment") != {"name": "release", "deployment": False}):
        problem(INFRA, line, f"job '{name}' must retain the release environment, image signing scopes and no cache")
    steps = job.get("steps") or []
    if (needs_of(job) or "continue-on-error" in job
            or any(isinstance(step, Mapping) and "continue-on-error" in step for step in steps)):
        problem(INFRA, line, f"job '{name}' must fail independently of the other publications")
    for index, step in enumerate(steps):
        if isinstance(step, Mapping) and public_write(step) and not commit_image_write(job, step, postgres=True):
            problem(INFRA, line_of(step, line), f"job '{name}' {describe(step, index)} must only publish or attest the checked PostgreSQL fixture")


SIGNER_PREFIXES = {
    WORKER: ("pi-envoy-v", "pi-legion-v", "pi-dispatch-v", "claude-envoy-v", "legion-v", "legion-cli-v"),
    LISTENER: ("legion-envoy-v",), INFRA: ("envoy-infra-v", "envoy-infra-aws-v"),
}
LEGION_QUEUE = "release-publish-legion"
# A signer's job that publishes outside its queue: its name, the release families its own guard
# reads, its exact scopes, and the queue it holds, if any. It writes only names its commit or
# version fixes, so two runs never write one name with different bytes. The worker's holds
# LEGION_QUEUE, so no other run publishes Legion between its second guard and its release.
SECOND_SIGNER_JOBS = {
    WORKER: ("publish_worker", ("legion-v",),
             {"contents": "write", "packages": "write", "attestations": "write", "id-token": "write"}, LEGION_QUEUE),
    LISTENER: ("publish_indexes", ("legion-envoy-v",),
               {"contents": "read", "packages": "write", "attestations": "write", "id-token": "write"}, None),
}
QUEUE_HOLDERS = {(path, "publish") for path in SIGNER_QUEUES} | {
    (path, name) for path, (name, _, _, group) in SECOND_SIGNER_JOBS.items() if group}


def signer_queue(path: Path) -> dict:
    return {"group": SIGNER_QUEUES[path], "cancel-in-progress": False, "queue": "max"}


def in_group(item: Mapping, name: str) -> bool:
    """Whether a workflow or a job names this concurrency group, in any capitals: GitHub ignores
    them, so two spellings are one group."""
    return name in str(item.get("concurrency", "")).lower()


def shared_write(step: Mapping) -> bool:
    """A write that moves a name every run shares: npm's latest (an npm publish), the release pin
    (release-push.sh push-pin), the files of a release that is already public (release-push.sh
    add-asset), or an image's latest tag, in a command or in an action's inputs."""
    run = str(step.get("run", ""))
    for words in commands_of(run):
        command = words[0].rsplit("/", 1)[-1]
        if command == "release-publish-npm.sh" or words[:2] == ["npm", "publish"]:
            return True
        if command == "release-push.sh" and len(words) > 1 and words[1] in {"push-pin", "add-asset"}:
            return True
    inputs = step.get("with") if isinstance(step.get("with"), Mapping) else {}
    return ":latest" in run or any(":latest" in str(value) for value in inputs.values())


def requires_term(raw, term: str) -> bool:
    try:
        conjuncts = top_level_conjuncts(raw)
    except ConditionError:
        return False
    return conjuncts is not None and term in conjuncts


def condition_has(job: Mapping, term: str) -> bool:
    return requires_term(job.get("if"), term)


def check_signer(path: Path) -> None:
    target = required_job(path, "publish", "holds the signer's queue for its versioned publication")
    if target is not None:
        job, line = target
        queue = signer_queue(path)
        if job.get("concurrency") != queue:
            problem(path, job.lines.get("concurrency", line), f"job 'publish' must hold {queue['group']} with cancel-in-progress: false and queue: max")
        check_guarded_writes(path, "publish", job, line, SIGNER_PREFIXES[path])
    if path not in SECOND_SIGNER_JOBS:
        return
    name, prefixes, scopes, group = SECOND_SIGNER_JOBS[path]
    target = required_job(path, name, "publishes what its commit or version fixes outside the signer's queue")
    if target is None:
        return
    job, line = target
    if group is None and "concurrency" in job:
        problem(path, job.lines["concurrency"], f"job '{name}' must hold no queue: it writes only names its commit or version fixes")
    if group is not None and job.get("concurrency") != {"group": group, "cancel-in-progress": False, "queue": "max"}:
        problem(path, job.lines.get("concurrency", line), f"job '{name}' must hold {group} with cancel-in-progress: false and queue: max, so no other run publishes between its source guard and its release")
    if (job.get("permissions") != scopes or job.get("cache-mode") != "none"
            or job.get("environment") != {"name": "release", "deployment": False}):
        problem(path, line, f"job '{name}' must retain the release environment, its exact scopes and no cache")
    for index, step in enumerate(job.get("steps") or []):
        if isinstance(step, Mapping) and shared_write(step):
            problem(path, line_of(step, line), f"job '{name}' {describe(step, index)} moves a shared name, which only the queued job 'publish' may write")
    check_guarded_writes(path, name, job, line, prefixes)
    jobs = loaded[path][1]
    if path == WORKER and (needs_of(job) != ["publish"] or not all(
            condition_has(job, term) for term in ("!cancelled()", "needs.publish.outputs.worker == 'true'"))):
        problem(path, job.lines.get("needs", line),
                f"job '{name}' must need job 'publish', run after its failed steps (!cancelled()) and require its output worker == 'true'")
    publish = jobs.get("publish")
    if path == LISTENER and isinstance(publish, Mapping) and (
            name not in needs_of(publish) or not all(
                condition_has(publish, term) for term in (f"needs.{name}.result == 'success'", f"needs.{name}.outputs.digest != ''"))):
        problem(path, publish.lines.get("needs", jobs.lines.get("publish", 1)),
                f"job 'publish' must need job '{name}' and require its success and its digest")


def check_guarded_writes(path: Path, name: str, job: Mapping, line: int, prefixes: tuple[str, ...]) -> None:
    steps = job.get("steps") or []
    guards = [(index, step) for index, step in enumerate(steps) if isinstance(step, Mapping) and step.get("id") == "source"]
    if len(guards) != 1:
        problem(path, line, f"job '{name}' must have exactly one read-only source guard before versioned public writes")
        return
    guard_index, guard = guards[0]
    guard_run = str(guard.get("run", ""))
    commands = commands_of(guard_run)
    calls = [words for words in commands if words[0].endswith("/release-current-source.sh")]
    checked = {words[1] for words in calls if len(words) > 1}
    checked.update(words[2] for words in commands if len(words) == 4 and words[0] == "check")
    if (not calls or any(not from_checkout(words[0]) or "--tag" not in words for words in calls)
            or any(prefix not in checked for prefix in prefixes)
            or "continue-on-error" in guard or "uses" in guard or public_write(guard)
            or dependency_code(guard, job, loaded[path][0], set())
            or any(OTHER_SECRET.search(text) for _, _, text in texts_of(guard))):
        problem(path, line_of(guard, line), f"job '{name}' step 'source' must run the checkout's read-only exact-tag guard for its version families without dependency code or release secrets")
    if not any(isinstance(step, Mapping) and is_checkout(step) for step in steps[:guard_index]):
        problem(path, line_of(guard, line), f"job '{name}' step 'source' needs a credential-free checkout before its exact-tag guard")
    # A later read of the same guard (the worker's check before the Legion version tag) binds
    # every public write after it.
    rechecks = [(index, step) for index, step in enumerate(steps)
                if index > guard_index and isinstance(step, Mapping) and not public_write(step)
                and any(words[0].endswith("/release-current-source.sh") for words in commands_of(str(step.get("run", ""))))]
    for index, step in rechecks:
        if not step.get("id"):
            problem(path, line_of(step, line), f"job '{name}' {describe(step, index)} reads the source guard again and needs an id its later writes require")
    for index, step in enumerate(steps):
        if not isinstance(step, Mapping) or not public_write(step):
            continue
        cond = str(step.get("if", ""))
        if path == INFRA and index < guard_index and commit_image_write(job, step):
            continue
        output = "current"
        if path == WORKER:
            run = str(step.get("run", ""))
            uses = str(step.get("uses", "")).split("@", 1)[0].lower()
            subject = str((step.get("with") or {}).get("subject-path", ""))
            if uses == "actions/attest-build-provenance" and re.search(r"(?:^|/)legion-cli-assets/", subject, re.M):
                output = "legion_cli"
            for markers, family in (
                (("@sjawhar/legion-cli-", "legion-cli-v"), "legion_cli"),
                (("@sjawhar/pi-envoy", "pi-envoy-v"), "pi_envoy"),
                (("@sjawhar/pi-legion", "pi-legion-v"), "pi_legion"),
                (("@sjawhar/pi-dispatch", "pi-dispatch-v"), "pi_dispatch"),
                (("@sjawhar/claude-envoy", "@sjawhar/codex-envoy", "claude-envoy-v"), "claude"),
            ):
                if any(marker in run for marker in markers):
                    output = family
                    break
        if index <= guard_index or not requires_source(cond, output, commit_only=path == LISTENER):
            problem(
                path, step.lines.get("if", line_of(step, line)),
                f"job '{name}' {describe(step, index)} must follow the source guard and require its successful outcome and {output}=true before a public write",
            )
        for recheck_index, recheck in rechecks:
            term = f"steps.{recheck.get('id')}.outputs.current == 'true'"
            if recheck_index < index and recheck.get("id") and not requires_term(step.get("if"), term):
                problem(path, step.lines.get("if", line_of(step, line)),
                        f"job '{name}' {describe(step, index)} must require {term}: the source guard read again before it")


def check_release_calls() -> None:
    shapes = {
        "publish": (WORKER, ["legion_cli_build", "legion_build", "pi_envoy_build", "pi_legion_build", "pi_dispatch_build", "claude_envoy_build", "worker_image"]),
        "envoy_publish": (LISTENER, ["envoy_image_build", "merge_window_docker", "intake_receiver_docker", "envoy_archive_build"]),
        "infra_publish": (INFRA, ["infra_check", "infra_build", "nats_hub_build", "postgres_fixture_build"]),
    }
    for name, (signer, builds) in shapes.items():
        target = required_job(RELEASE, name, "preserves the main signer graph after planning")
        if target is None:
            continue
        job, line = target
        if job.get("uses") != f"./{signer}" or not {"plan_and_reserve", *builds}.issubset(needs_of(job)):
            problem(RELEASE, job.lines.get("needs", line), f"job '{name}' must call its local signer after plan_and_reserve and its applicable builds")
        required = (PRODUCTION, "needs.plan_and_reserve.result == 'success'")
        if signer == INFRA:
            required += ("!cancelled()",)
            digest = "${{ needs.postgres_fixture_build.result == 'success' && needs.postgres_fixture_build.outputs.digest || '' }}"
            if (job.get("with") or {}).get("postgres_digest") != digest:
                problem(RELEASE, job.lines.get("with", line), f"job '{name}' must forward the PostgreSQL digest only from a successful fixture build")
        check_job_guard(RELEASE, name, job, line, required)
        if signer == WORKER and (job.get("with") or {}).get("builds") != "${{ toJSON(needs) }}":
            problem(RELEASE, job.lines.get("with", line), f"job '{name}' must forward its actual build results and frozen plan as toJSON(needs)")


def check_production() -> None:
    signer_secrets = {
        LISTENER: ("DEPLOY_KEY",),
        INFRA: (),
        WORKER: (),
    }
    publishing_scopes = {"contents": "write", "packages": "write", "attestations": "write", "id-token": "write"}
    for path, events in {
        CLI: {"workflow_call", "pull_request"},
        RELEASE: {"push", "workflow_dispatch"},
        LISTENER: {"workflow_call", "workflow_run"},
        INFRA: {"workflow_call"},
        WORKER: {"workflow_call"},
        PROVIDER: {"push"},
        BACKFILL: {"workflow_call", "workflow_dispatch"},
    }.items():
        if path not in loaded:
            continue
        doc, _ = loaded[path]
        if set(triggers_of(doc)) != events:
            problem(path, doc.lines.get("on", 1),
                    f"producer may only declare these triggers: {', '.join(sorted(events))}")
        if path in signer_secrets and "concurrency" in doc:
            problem(path, doc.lines["concurrency"], "a signer must not take another workflow slot")
        if path in (LISTENER, WORKER):
            on = doc.get("on", doc.get(True))
            call = on.get("workflow_call") if isinstance(on, Mapping) else None
            declared = call.get("secrets") if isinstance(call, Mapping) else None
            expected = {name: {"required": True} for name in signer_secrets[path]} or None
            if declared != expected:
                message = (
                    "the Listener must require its named release secrets" if path == LISTENER
                    else "the worker must not declare release secrets"
                )
                problem(path, doc.lines.get("on", 1), message)
        if path in signer_secrets:
            check_signer(path)
        if path == INFRA:
            check_postgres_signer()

    if RELEASE in loaded:
        doc, jobs = loaded[RELEASE]
        on = doc.get("on", doc.get(True))
        if not isinstance(on, Mapping) or on.get("push") != {"branches": ["main"]}:
            problem(RELEASE, doc.lines.get("on", 1), "production must start with a native push filter for main alone")
        if doc.get("concurrency") != RELEASE_QUEUE:
            problem(RELEASE, doc.lines.get("concurrency", 1), "release.yaml must hold one fixed group for push runs, a second fixed group for push runs whose commit message ends with the line " + URGENT_TRAILER + ", neither of which cancels the running one and each keeping only the newest waiting one (cancel-in-progress: false, no queue), and a group by run id for each manual run")
        for name in ("plan_releases", "reserve_releases"):
            if name in jobs:
                problem(RELEASE, jobs.lines.get(name, 1), f"job '{name}' must move into the single reusable planning workflow")
        for name in CREDENTIAL_FREE_BUILDS:
            job = jobs.get(name)
            if not isinstance(job, Mapping):
                continue
            line = jobs.lines.get(name, 1)
            if job.get("permissions") != {"contents": "read"}:
                problem(RELEASE, job.lines.get("permissions", line), f"job '{name}' must grant contents: read only")
            if "concurrency" in job:
                problem(RELEASE, job.lines["concurrency"], f"job '{name}' must not hold a concurrency slot")
            for key in ("environment", "secrets"):
                if key in job:
                    problem(RELEASE, job.lines[key], f"job '{name}' must not set {key}")
            if "uses" in job:
                # Rule 10 reads the called jobs as release builds, under this caller's scopes.
                if called_workflow(job["uses"]) is None:
                    problem(RELEASE, job.lines["uses"], f"job '{name}' may call only a local workflow that this check reads through the call, not {job['uses']}")
            elif not isinstance(job.get("steps"), list):
                problem(RELEASE, line, f"job '{name}' must retain its credential-free build steps and final tripwire")
        check_release_calls()
    if PROVIDER in loaded:
        doc, jobs = loaded[PROVIDER]
        on = doc.get("on", doc.get(True))
        push = on.get("push") if isinstance(on, Mapping) else None
        if not isinstance(push, Mapping) or set(push) != {"branches", "paths"} or push["branches"] != ["main"] or not push["paths"]:
            problem(PROVIDER, doc.lines.get("on", 1), "the provider must start with a native push filter for main and its own paths")
        if doc.get("concurrency") != {"group": "aws-provider-release", "cancel-in-progress": False}:
            problem(PROVIDER, doc.lines.get("concurrency", 1), "the provider must retain aws-provider-release concurrency without cancellation")
        reserve = jobs.get("reserve")
        if not isinstance(reserve, Mapping) or reserve.get("permissions") != {"contents": "write"} or reserve.get("cache-mode") != "none" or any(
            key in reserve for key in ("secrets", "environment")
        ) or any(OTHER_SECRET.search(text) for _, _, text in texts_of(reserve)):
            problem(PROVIDER, jobs.lines.get("reserve", 1), "job 'reserve' must hold contents: write only, with no cache, environment or secret")
        elif reserve.get("concurrency") != PRODUCTION_QUEUE:
            problem(PROVIDER, reserve.lines.get("concurrency", jobs.lines.get("reserve", 1)), "job 'reserve' must reserve under release-production with cancel-in-progress: false and queue: max")

    check_backfill()
    if RELEASE in loaded:
        target = required_job(RELEASE, "plan_and_reserve", "is the single local planning caller")
        if target:
            job, line = target
            if job.get("uses") != f"./{BACKFILL}":
                problem(RELEASE, job.lines.get("uses", line), "job 'plan_and_reserve' must call the local planning workflow directly")
            if (job.get("permissions") != {"contents": "write"} or job.get("cache-mode", loaded[RELEASE][0].get("cache-mode")) not in {"read", "write"}
                    or any(key in job for key in ("secrets", "needs", "with", "strategy"))
                    or any(OTHER_SECRET.search(text) for _, _, text in texts_of(job))):
                problem(RELEASE, line, "job 'plan_and_reserve' must call planning with contents: write only, a planning-compatible cache ceiling, no secrets, dependencies, inputs or matrix")
            if job.get("concurrency") != PRODUCTION_QUEUE:
                problem(RELEASE, job.lines.get("concurrency", line), "job 'plan_and_reserve' must hold release-production with cancel-in-progress: false and queue: max")
            check_job_guard(RELEASE, "plan_and_reserve", job, line, (PRODUCTION, "github.ref == 'refs/heads/main'"))

    for path in Path(".github/workflows").glob("*.y*ml"):
        if path in WORKFLOWS and path not in loaded:
            continue
        try:
            doc = loaded[path][0] if path in loaded else yaml.load(path.read_text(), Loader=LineLoader)
        except yaml.YAMLError as error:
            problems.append(f"{path} is not valid YAML: {error}")
            continue
        if not isinstance(doc, Mapping):
            continue
        jobs = doc.get("jobs")
        if not isinstance(jobs, Mapping):
            continue
        if in_group(doc, "release-production"):
            problem(path, doc.lines.get("concurrency", 1), "release-production may only be held by the release call and AWS provider reservation jobs")
        if in_group(doc, "release-publish-"):
            problem(path, doc.lines.get("concurrency", 1), "a signer's queue is held by its job 'publish' alone, never by a whole workflow")
        if in_group(doc, RELEASE_GROUP) and path != RELEASE:
            problem(path, doc.lines.get("concurrency", 1), "only release.yaml may hold the group of its runs")
        for name, job in jobs.items():
            if not isinstance(job, Mapping):
                continue
            uses = str(job.get("uses", "")).split("@", 1)[0]
            if uses.lower().endswith(f"/{BACKFILL}"):
                if path != RELEASE or name != "plan_and_reserve" or uses != f"./{BACKFILL}":
                    problem(path, job.lines.get("uses", 1), f"job '{name}' must call the planning workflow only from release.yaml's local plan_and_reserve")
            if "uses" in job and not spelled_as_read(job["uses"]):
                problem(
                    path, job.lines.get("uses", 1),
                    f"job '{name}' must call a workflow of this repository as {spelling_of(job['uses'])}, "
                    f"with no '.', '..' or empty segment and no @ref, or one of another repository as "
                    f"<owner>/<repo>/.github/workflows/<file>@<ref>, not {job['uses']}",
                )
            local = called_workflow(job.get("uses"))
            if local in called and path not in WORKFLOWS and path not in called:
                problem(
                    path, job.lines.get("uses", 1),
                    f"job '{name}' must not call {local}: only the release workflows this check "
                    f"reads, and the workflows they call, may call it, as ./{local}, so it runs "
                    f"under their guards",
                )
            if in_group(job, "release-production") and (path, name) not in PRODUCTION_RESERVERS:
                problem(path, job.lines.get("concurrency", 1), f"job '{name}' must run outside the shared production lock")
            if in_group(job, "release-publish-") and (path, name) not in QUEUE_HOLDERS:
                problem(path, job.lines.get("concurrency", 1), f"job '{name}' must not hold a signer's queue; each signer's job 'publish' alone holds its own, and the worker's publish_worker alone holds {LEGION_QUEUE}")
            if in_group(job, RELEASE_GROUP):
                problem(path, job.lines.get("concurrency", 1), f"job '{name}' must not hold the group of release.yaml's runs, which only a whole run holds")
            for signer, names in signer_secrets.items():
                if not uses.lower().endswith(f"/{signer}"):
                    continue
                callers = {RELEASE}
                if signer == INFRA:
                    callers.add(PROVIDER)
                expected = {name: f"${{{{ secrets.{name} }}}}" for name in names}
                if names and job.get("secrets") != expected:
                    problem(path, job.lines.get("secrets", job.lines.get("uses", 1)),
                            f"job '{name}' must pass exactly the Listener release secrets by name")
                if not names and "secrets" in job:
                    problem(path, job.lines.get("secrets", job.lines.get("uses", 1)),
                            f"job '{name}' must pass no release secrets to this signer")
                # The Listener call includes artifact read because GitHub validates the skipped
                # workflow_run job's permissions too; the production job's own scope does not include it.
                scopes = publishing_scopes | ({"actions": "read"} if signer == LISTENER else {})
                if (path not in callers or uses != f"./{signer}"
                        or "concurrency" in job or job.get("permissions") != scopes):
                    problem(path, job.lines.get("uses", 1),
                            f"job '{name}' must call the signer from its production workflow with only its allowed scopes")
                if path == RELEASE:
                    check_job_guard(RELEASE, name, job, job.lines.get("uses", 1), (PRODUCTION,))


check_production()

for path, (_, jobs) in (loaded | called).items():
    check_conditions(path, jobs)

if LISTENER in loaded:
    check_test_publisher(*loaded[LISTENER])

if problems:
    for entry in problems:
        print(f"::error::{entry}")
    print(f"{len(problems)} release credential problem(s)", file=sys.stderr)
    sys.exit(1)

print(
    f"check-release-credentials: {credentialed_jobs} credentialed job(s) and {build_jobs} build "
    f"job(s) across {len(WORKFLOWS)} workflows and {len(called)} called through them keep "
    f"credentials out of jobs that run dependency code"
)
PY
