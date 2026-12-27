#!/usr/bin/env bash
# The release workflows keep every credential away from the code the releases are built from. Each
# release is built by a build job, which runs the dependencies' code (install, pack, build, test,
# smoke) and holds no write scope and no secret, and published by a publish job, which holds the
# credentials and runs no dependency code: only release-push.sh, git, gh, jq, sha256sum, skopeo,
# npm view and npm publish and a handful of pinned actions, with no cache restored and the deploy
# key only in the env of the steps that push it.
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
# 4. Versioned publishers share the production queue. GitHub validates skipped jobs
#    in reusable workflows, so every call to the shared workflow needs the same permission and
#    cache ceiling. Each call forwards only its family's secrets, and each signer keeps its own scope.
#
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
#    without one the step exits 127 and the job carries on: that is what left every legion
#    release's "## Worker image" section unwritten until release.yaml's worker_image_release,
#    a job that checked nothing out, got its checkout.
# 8. A step that starts publishing a build job's output waits for that output's private-name check.
#    A names job maps secrets.PRIVATE_NAME_TERMS and checks the output of each job it needs.
#    In any other job, a step whose `if:` tests `needs.<build>.result ==
#    'success'` for such a build, as a conjunction (no `||`), is the first step of that package's
#    chain, since every later step of it reads the step before it: that `if:` also tests
#    `needs.<names job>.result == 'success'`. Else a finding of the names job publishes anyway.
#    An `if:` that joins packages with `||`, such as the setup-node step that serves every npm
#    publish, is no step of one package and is not read. A names job also brings in, through its
#    steps and the local composite actions they use at any depth (read as the paragraph below
#    says), only the remote actions on CREDENTIALED_USES, so no third-party action runs beside the
#    term list; a local action this check cannot read is refused.
# 9. The test image publisher only consumes the archives of a successful manual release build
#    from another ref in this repository. It cannot check out code or read release secrets.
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
# `"$GITHUB_WORKSPACE/out/x"`), other than a repository shell script in
# NOT_DEPENDENCY_SCRIPTS run from the checkout. The release planner is dependency code because it
# runs Changie. A command runs one of the exempt scripts from the checkout only when its word
# is the script's path behind
# `$GITHUB_WORKSPACE/` (or `${GITHUB_WORKSPACE}/`): a bare or `./` path, a `../` in front, or a
# path from another directory names whatever file sits there once a working-directory or a `cd`
# earlier in the `run:` has moved the shell, which this check cannot follow, so it is dependency
# code. check-private-names.sh is not dependency code: it sources nothing, and runs bash builtins
# and dirname, mktemp, rm, git (ls-files), grep, find, sort, xargs, env, sh, tr, cat and wc, all
# the runner's own. Publishers run it through .github/actions/private-names-packed-plugin
# or .github/actions/private-names-release-notes.
# dispatch-ci-input-scan.sh unpacks archives as data and runs the same private-name check.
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
# Scope: release.yaml, release-ordered.yaml, their publishers, the Dispatch grant backfill and
# the Dispatch CI inputs.
#
# Run from anywhere: .github/scripts/check-release-credentials.sh
# CI runs it as //.github/scripts:check_release_credentials, and its tests as
# //.github/scripts:check_release_credentials_test, each in a test leg of ci.yaml.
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

import yaml

from shell_commands import commands_of
from workflow_conditions import ConditionError, top_level_conjuncts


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
ORDERED = Path(".github/workflows/release-ordered.yaml")
LISTENER = Path(".github/workflows/release-envoy-listener.yaml")
INFRA = Path(".github/workflows/release-envoy-infra.yaml")
WORKER = Path(".github/workflows/worker-image.yaml")
AWS_PROVIDER = Path(".github/workflows/aws-provider.yaml")
TEST_IMAGES = "publish_test_images"
PRODUCTION = "github.event_name == 'push'"
RELEASE_CONCURRENCY = (
    "${{ " + PRODUCTION + " && format('release-production-{0}-{1}', inputs.family, inputs.worker_source) || "
    "format('release-test-{0}-{1}', github.run_id, inputs.family) }}"
)
NATS_PUBLISH = "nats_publish"
ENVOY_IMAGE_BUILDS = ("envoy_image_build", "merge_window_docker", "intake_receiver_docker")
RELEASE_BUILD_JOBS = (*ENVOY_IMAGE_BUILDS, "nats_hub_build", "loadtest_image_build", "worker_source")
WORKER_IMAGE_BUILD = "worker_image"
ORDERED_CALLS = {"release": "worker", "envoy_release": "listener", "infra_release": "infra"}
BACKFILL = Path(".github/workflows/dispatch-grant-backfill.yaml")
DISPATCH_INPUTS = Path(".github/workflows/dispatch-ci-inputs.yaml")
# The repository's checkout, where the script cds before Python runs.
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
PRIVATE_NAMES_CHECK = ".github/scripts/check-private-names.sh"
# The repository shell scripts under a scripts/ directory that are no dependency code, each at
# this exact path (the header says what each runs).
NOT_DEPENDENCY_SCRIPTS = (
    RELEASE_PUSH,
    PRIVATE_NAMES_CHECK,
    ".github/scripts/dispatch-ci-input-inventory.py",
    ".github/scripts/dispatch-ci-input-scan.sh",
    ".github/scripts/release-current-source.sh",
    ".github/scripts/release-create.sh",
    ".github/scripts/release-publish-npm.sh",
    ".github/scripts/release-publish-index.sh",
    ".github/scripts/release-registry-image.sh",
    ".github/scripts/repo-paths.sh",
    "scripts/daemon-contract-order.sh",
)
# The workspace-root prefixes a command word must carry to run one of NOT_DEPENDENCY_SCRIPTS from
# the checkout, wherever its step runs.
WORKSPACE_ANCHORS = ("$GITHUB_WORKSPACE/", "${GITHUB_WORKSPACE}/")
TRIPWIRE = f"{RELEASE_PUSH} no-credential"
KEY_STEP = "only the checkout's release-push.sh push-pin"
# The workflows this check reads, in this order: a workflow joins the check here.
WORKFLOWS = [RELEASE, ORDERED, LISTENER, INFRA, WORKER, BACKFILL, DISPATCH_INPUTS]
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

# Commands that run dependency code, including the third-party Changie binary.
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
# What a word sheds to become a path relative to the checkout: $GITHUB_WORKSPACE/, ./ and ../.
PATH_PREFIX = re.compile(r"^(\$\{?GITHUB_WORKSPACE\}?/)?(\.\.?/)*")

# The only actions a credentialed job may use, compared before the `@` and lower-cased (GitHub
# resolves `Actions/Checkout@…` too).
CREDENTIALED_USES = {
    "actions/checkout",
    "actions/download-artifact",
    "actions/setup-node",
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
    if path.rsplit("/", 1)[-1] == "release-plan.sh":
        return f"'{command}' (it runs changie)"
    # The exemptions are the checkout's own scripts, run from the checkout (from_checkout), not a
    # name counted at any path or under any directory: release-push.sh's other commands and
    # check-private-names.sh are no dependency code, and a script elsewhere is not one of them,
    # whatever it is called.
    if DEPENDENCY_PATH.search(path) and not from_checkout(command):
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
    another kind of action). The one reader local_action_code and action_uses share: seen holds the
    folders the step's walk has visited, and one visited before gives no steps and no reason."""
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


def action_uses(uses: str, seen: set[Path]) -> list[str]:
    """The remote actions a step's `uses:` brings into its job: itself, or, for a local composite
    action, every remote `uses:` of its steps at any depth. A local action this check cannot read
    brings one entry that names it and why, which no allow-list holds."""
    if not uses.startswith("./"):
        return [uses]
    steps, unread = composite_steps(uses, seen)
    if unread:
        return [f"{uses} ({unread})"]
    found = []
    for step in steps:
        if isinstance(step, Mapping) and isinstance(step.get("uses"), str):
            found += action_uses(step["uses"], seen)
    return found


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


def needs_of(job: Mapping) -> list:
    """The jobs a job needs, as GitHub reads `needs:`: one name, or a list of them."""
    needs = job.get("needs")
    return [needs] if isinstance(needs, str) else needs if isinstance(needs, list) else []


# The path of the workflow-level `env:` texts, which every job's scan takes in with its own: GitHub
# gives those variables to every step of every job.
WORKFLOW_ENV = ("workflow", "env")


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
    return ".".join(str(part) for part in path)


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
    path: Path, name: str, job: Mapping, job_line: int, steps: list, workflow: Mapping
) -> None:
    global credentialed_jobs, build_jobs
    if not all(isinstance(step, Mapping) for step in steps):
        problem(
            path, job.lines.get("steps", job_line), f"job '{name}' has a step that is not a mapping"
        )
        return
    scopes = write_scopes(job, workflow)
    texts = texts_of(job, line=job_line) + texts_of(
        workflow.get("env"), WORKFLOW_ENV, workflow.lines.get("env", 1)
    )
    key_sites = [(site, line, text) for site, line, text in texts if DEPLOY_KEY_REF.search(text)]
    dependency = [
        (index, step, found)
        for index, step in enumerate(steps)
        if (found := dependency_code(step, job, workflow, set()))
    ]

    # 3. Every checkout leaves no token behind, whatever the job holds.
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
        # 1a. No dependency code.
        for index, step, found in dependency:
            problem(
                path, line_of(step, job_line),
                f"job '{name}' holds a credential, but {describe(step, index)} {found}; "
                f"dependency code runs only in a job that holds none",
            )
        # 1b. Only the allow-listed actions.
        for index, step in enumerate(steps):
            uses = step.get("uses")
            if not isinstance(uses, str):
                continue
            scan_actions = {
                "./.github/actions/private-names-packed-plugin",
                "./.github/actions/private-names-release-notes",
            }
            for remote in action_uses(uses, set()) if uses in scan_actions else [uses]:
                if remote.split("@", 1)[0].lower() in CREDENTIALED_USES:
                    continue
                brought = "" if remote == uses else f", which brings in '{remote}'"
                problem(
                    path, step.lines.get("uses", line_of(step, job_line)),
                    f"job '{name}' holds a credential, but {describe(step, index)} uses '{uses}'{brought}, "
                    f"which is not on the checker's allow-list for a job that holds a credential; "
                    f"add it there deliberately",
                )
        # 1c. No cache restored.
        if job.get("cache-mode") != "none":
            found = (
                f"found {json.dumps(job['cache-mode'])}" if "cache-mode" in job else "it is not set"
            )
            problem(
                path, job.lines.get("cache-mode", job_line),
                f"job '{name}' holds a credential, so it must set 'cache-mode: none' to restore "
                f"no cache ({found})",
            )
        # 1d. The deploy key reaches only the steps that run a push command and nothing else.
        for key_path, line, text in key_sites:
            if not deploy_key_allowed(steps, key_path, text):
                problem(
                    path, line,
                    f"job '{name}' names secrets.DEPLOY_KEY at {describe_site(steps, key_path)}; "
                    f"the deploy key may appear only as 'DEPLOY_KEY: ${{{{ secrets.DEPLOY_KEY }}}}' "
                    f"in the env of a step whose run calls {KEY_STEP}",
                )

    # A names job holds the deployment's term list: only the allow-listed actions run beside it, so
    # no third-party code reads the list from its step's environment or the runner's memory. A
    # local composite action is read through, at any depth (action_uses).
    if not (scopes or key_sites) and any(NAMES_SECRET.search(text) for _, _, text in texts):
        for index, step in enumerate(steps):
            uses = step.get("uses")
            if not isinstance(uses, str):
                continue
            for remote in action_uses(uses, set()):
                if remote.split("@", 1)[0].lower() in CREDENTIALED_USES:
                    continue
                brought = "" if remote == uses else f", which brings in '{remote}',"
                problem(
                    path, step.lines.get("uses", line_of(step, job_line)),
                    f"job '{name}' holds the deployment's term list (secrets.PRIVATE_NAME_TERMS), "
                    f"but {describe(step, index)} uses '{uses}'{brought} which is not on the "
                    f"checker's allow-list for a job that holds a secret; add it there deliberately",
                )
    release_build = (path == RELEASE and name in RELEASE_BUILD_JOBS) or (path == ORDERED and name == WORKER_IMAGE_BUILD)
    if dependency or release_build:
        build_jobs += 1
        why = "is a release build"
        if dependency:
            index, step, found = dependency[0]
            why = f"runs dependency code ({describe(step, index)} {found})"
        # 2. No credential, a known token, no error tolerance on the job, and the tripwire last,
        # under a shell, with nothing that could gate it away (`if:`) or let its failure pass
        # (`continue-on-error:`).
        if "permissions" not in job and "permissions" not in workflow:
            problem(
                path, job_line,
                f"job '{name}' {why}, but declares no permissions and the "
                f"workflow declares none, so its token is whatever the repository grants a job "
                f"that declares no permissions, which this check cannot read; set 'permissions: "
                f"contents: read' on the job",
            )
        for scope in scopes:
            line = job.lines.get("permissions") or workflow.lines.get("permissions", job_line)
            held = f"holds '{scope}: write'"
            if "permissions" not in job:
                held += " through the workflow's permissions, having none of its own"
            problem(path, line, f"job '{name}' {why}, but {held}")
        for _, line, text in texts:
            if secret := OTHER_SECRET.search(text):
                problem(
                    path, line,
                    f"job '{name}' {why}, but its text names "
                    f"{secret.group(0)}; a build job holds no secret but GITHUB_TOKEN",
                )
        if "continue-on-error" in job:
            problem(
                path, job.lines.get("continue-on-error", job_line),
                f"job '{name}' {why}, so it must carry no "
                f"'continue-on-error:' (a true or an expression there reports a failed tripwire "
                f"as success to the jobs that need it)",
            )
        last = steps[-1] if steps else NO_SCOPE
        run = last.get("run")
        if not (isinstance(run, str) and run.strip() == TRIPWIRE and "uses" not in last):
            problem(
                path, line_of(last, job_line),
                f"job '{name}' {why}, so its last step must be the "
                f"tripwire 'run: {TRIPWIRE}'",
            )
        else:
            for key in ("if", "continue-on-error"):
                if key in last:
                    problem(
                        path, last.lines.get(key, line_of(last, job_line)),
                        f"job '{name}' {why}, so its tripwire step must "
                        f"carry no '{key}:'",
                    )
            shell, shell_line = shell_of(last, job, workflow)
            if shell not in SHELLS:
                problem(
                    path, shell_line or line_of(last, job_line),
                    f"job '{name}' {why}, so its tripwire step must run "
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


# 8. A step that starts publishing a build's output waits for the names job that checks it.
NAMES_SECRET = re.compile(
    r"(?<![\w./-])secrets\s*(?:\.\s*PRIVATE_NAME_TERMS\b|\[\s*['\"]PRIVATE_NAME_TERMS['\"]\s*\])",
    re.IGNORECASE,
)
SUCCESS_TEST = re.compile(NEEDS_REF + r"result\s*==\s*'success'", re.IGNORECASE)


def check_names_gates(path: Path, jobs: Mapping) -> None:
    names_of: dict[str, list[str]] = {}
    for name, job in jobs.items():
        if isinstance(job, Mapping) and any(NAMES_SECRET.search(text) for _, _, text in texts_of(job)):
            for build in needs_of(job):
                names_of.setdefault(str(build).lower(), []).append(str(name))
    for name, job in jobs.items():
        if not isinstance(job, Mapping) or not isinstance(job.get("steps"), list):
            continue
        for index, step in enumerate(job["steps"]):
            cond = step.get("if") if isinstance(step, Mapping) else None
            if not isinstance(cond, str) or "||" in cond:
                continue
            tested = {
                (match.group(1) or match.group(2)).lower() for match in SUCCESS_TEST.finditer(cond)
            }
            for build, names in names_of.items():
                if build not in tested or str(name) in names:
                    continue
                for names_job in names:
                    if names_job.lower() in tested:
                        continue
                    problem(
                        path, step.lines.get("if", line_of(step, jobs.lines.get(name, 1))),
                        f"job '{name}' {describe(step, index)} tests needs.{build}.result == "
                        f"'success' but not needs.{names_job}.result == 'success'; {names_job} "
                        f"checks {build}'s output for the deployment's private names, so the step "
                        f"that starts publishing it waits for that check, else a finding there "
                        f"publishes anyway",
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


def check_test_publisher(doc: Mapping, jobs: Mapping) -> None:
    on = doc.get("on", doc.get(True))
    trigger = on.get("workflow_run") if isinstance(on, Mapping) else None
    if trigger != {"workflows": ["Release Packages"], "types": ["completed"], "branches-ignore": ["main"]}:
        problem(LISTENER, doc.lines.get("on", 1), "the test image publisher must receive completed Release Packages runs outside main")
    required = (
        f"github.event.workflow_run.path == '{RELEASE}'",
        "github.event.workflow_run.conclusion == 'success'",
        "github.event.workflow_run.head_repository.full_name == github.repository",
        "github.event.workflow_run.head_branch != github.event.repository.default_branch",
        "github.event.workflow_run.event == 'workflow_dispatch'",
    )
    intent = required_job(LISTENER, "test_intent", "checks the manual release request")
    if intent is not None:
        reader, line = intent
        check_job_guard(LISTENER, "test_intent", reader, line, required)
        if reader.get("permissions") != {"actions": "read"} or "environment" in reader or any(
            OTHER_SECRET.search(text) for _, _, text in texts_of(reader)
        ):
            problem(LISTENER, line, "test_intent may only read the run artifacts")
    target = required_job(LISTENER, TEST_IMAGES, "publishes archives from manual release builds")
    if target is None:
        return
    job, line = target
    if job.get("permissions") != {"actions": "read", "packages": "write"} or "environment" in job or any(
        OTHER_SECRET.search(text) for _, _, text in texts_of(job)
    ):
        problem(LISTENER, line, f"job '{TEST_IMAGES}' must hold registry write and artifact read only, with no release environment or secret")
    for step in job.get("steps") or []:
        if isinstance(step, Mapping) and is_checkout(step):
            problem(LISTENER, line_of(step, line), f"job '{TEST_IMAGES}' may not check out a tree")
    if needs_of(job) != ["test_intent"]:
        problem(LISTENER, line, "test image publication must wait for the requested image selection")
    check_job_guard(LISTENER, TEST_IMAGES, job, line, (
        "needs.test_intent.result == 'success'",
        "needs.test_intent.outputs.selection == 'worker' || needs.test_intent.outputs.selection == 'listener' || "
        "needs.test_intent.outputs.selection == 'all'",
    ))
    for name, other in jobs.items():
        if name != TEST_IMAGES and isinstance(other, Mapping) and write_scopes(other, doc):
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


def check_release_build(path: Path, doc: Mapping, name: str, job: Mapping, line: int) -> None:
    if job.get("permissions") != {"contents": "read"}:
        problem(path, job.lines.get("permissions", line), f"job '{name}' must grant contents: read only")
    if "concurrency" in job:
        problem(path, job.lines["concurrency"], f"job '{name}' must not hold a concurrency slot of its own")
    if not isinstance(job.get("steps"), list) or any(key in job for key in ("uses", "environment", "secrets")):
        problem(path, line, f"job '{name}' must run steps without a reusable call, environment or secret mapping")
    if any(OTHER_SECRET.search(text) for _, _, text in texts_of(job) + texts_of(doc.get("env"))):
        problem(path, line, f"job '{name}' may hold no secret but GITHUB_TOKEN")


def check_release_caller(doc: Mapping, jobs: Mapping) -> None:
    on = doc.get("on", doc.get(True))
    if not isinstance(on, Mapping) or on.get("push") != {"branches": ["main"]}:
        problem(RELEASE, doc.lines.get("on", 1), "production must start with a native push filter for main alone")
    manual = {"request_id": {"type": "string"}, "publish_test_images": {
        "type": "choice", "options": ["none", "worker", "listener", "all"], "default": "none",
    }}
    if not isinstance(on, Mapping) or on.get("workflow_dispatch") != {"inputs": manual}:
        problem(RELEASE, doc.lines.get("on", 1), "workflow_dispatch must accept the string request_id and opt-in test image selection")
    if doc.get("name") != "Release Packages":
        problem(RELEASE, doc.lines.get("name", 1), "the test image publisher expects the workflow name Release Packages")
    if "concurrency" in doc:
        problem(RELEASE, doc.lines["concurrency"], "only release-ordered.yaml may hold the release queue")
    if doc.get("permissions") != {}:
        problem(RELEASE, doc.lines.get("permissions", 1), "grant release caller permissions only on its jobs")
    for name in sorted(set(jobs) - set(RELEASE_BUILD_JOBS) - ORDERED_CALLS.keys() - {NATS_PUBLISH}):
        problem(RELEASE, jobs.lines.get(name, 1), f"job '{name}' is not an independent build or an allowed release call")

    for name in RELEASE_BUILD_JOBS:
        target = required_job(RELEASE, name, "builds outside the release queue")
        if target is None:
            continue
        job, line = target
        check_release_build(RELEASE, doc, name, job, line)
        if "needs" in job:
            problem(RELEASE, job.lines["needs"], f"job '{name}' must run independently with no needs")

    uncancelled = ("always()", "!cancelled()")
    envoy_success = tuple(f"needs.{build}.result == 'success'" for build in ENVOY_IMAGE_BUILDS)
    caller_guards = {
        "release": (("worker_source",), (*uncancelled, "needs.worker_source.result == 'success'",
                                         "needs.worker_source.outputs.source != ''")),
        "envoy_release": (ENVOY_IMAGE_BUILDS, (*uncancelled, PRODUCTION, *envoy_success)),
        "infra_release": ((), (PRODUCTION,)),
        NATS_PUBLISH: (("nats_hub_build",), (*uncancelled, PRODUCTION, "needs.nats_hub_build.result == 'success'")),
    }
    for name, (expected_needs, required) in caller_guards.items():
        job = jobs.get(name)
        if not isinstance(job, Mapping):
            continue
        line = jobs.lines.get(name, 1)
        needs = needs_of(job)
        needs_line = job.lines.get("needs", line)
        if not expected_needs and "needs" in job:
            problem(RELEASE, needs_line, f"job '{name}' must have no needs")
        elif len(needs) != len(expected_needs) or any(build not in needs for build in expected_needs):
            problem(RELEASE, needs_line, f"job '{name}' must need {', '.join(expected_needs)} only")
        try:
            terms = top_level_conjuncts(job.get("if"))
        except ConditionError:
            terms = None
        if terms is None or set(terms) != set(required):
            problem(RELEASE, job.lines.get("if", line),
                    f"job '{name}' must use only these conditions: {' and '.join(required)}")
        if set(job) - {"name", "needs", "if", "uses", "cache-mode", "permissions", "secrets", "with"}:
            problem(RELEASE, line, f"job '{name}' may only configure the reusable call")
        if name == NATS_PUBLISH:
            if job.get("with") != {"nats_digest": "${{ needs.nats_hub_build.outputs.digest }}"}:
                problem(RELEASE, job.lines.get("with", line),
                        f"job '{name}' must pass only the nats_hub_build digest")
            continue
        if job.get("cache-mode") != "write":
            problem(RELEASE, job.lines.get("cache-mode", line),
                    f"job '{name}' must call the ordered workflow with cache-mode: write")
        family = ORDERED_CALLS[name]
        expected = {"family": family}
        if family == "worker":
            expected["worker_source"] = "${{ needs.worker_source.outputs.source }}"
        if job.get("with") != expected:
            problem(RELEASE, job.lines.get("with", line),
                    f"job '{name}' must pass family: {family} and only its required inputs")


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
        check_job(path, str(name), job, jobs.lines.get(name, 1), job["steps"], doc)


def required_job(path: Path, name: str, must: str) -> tuple[Mapping, int] | None:
    """The named job and its line, or None after reporting that the workflow lacks it."""
    doc, jobs = loaded[path]
    job = jobs.get(name)
    if isinstance(job, Mapping):
        return job, jobs.lines.get(name, 1)
    problem(path, doc.lines.get("jobs", 1), f"no job '{name}', which {must}")
    return None


def check_production() -> None:
    release_secrets = ("PRIVATE_NAME_TERMS", "DEPLOY_KEY")
    call_secrets = {
        WORKER: ("PRIVATE_NAME_TERMS",),
        LISTENER: release_secrets,
        INFRA: (),
    }
    family_secrets = {
        "worker": call_secrets[WORKER],
        "listener": call_secrets[LISTENER],
        "infra": call_secrets[INFRA],
    }
    publishing_scopes = {"contents": "write", "packages": "write", "attestations": "write", "id-token": "write"}
    labels = {ORDERED: "ordered", LISTENER: "Listener", WORKER: "worker"}
    allowed_calls = {
        ORDERED: {(RELEASE, name) for name in ORDERED_CALLS},
        LISTENER: {(ORDERED, "envoy_publish")},
        INFRA: {(ORDERED, "infra_publish"), (AWS_PROVIDER, "publish"), (RELEASE, NATS_PUBLISH)},
        WORKER: {(ORDERED, "publish")},
    }
    signer_families = {WORKER: "worker", LISTENER: "listener", INFRA: "infra"}
    for path, events in {
        RELEASE: {"push", "workflow_dispatch"},
        ORDERED: {"workflow_call"},
        LISTENER: {"workflow_call", "workflow_run"},
        INFRA: {"workflow_call"},
        WORKER: {"workflow_call"},
    }.items():
        if path not in loaded:
            continue
        doc, jobs = loaded[path]
        if set(triggers_of(doc)) != events:
            problem(path, doc.lines.get("on", 1),
                    f"producer may only declare these triggers: {', '.join(sorted(events))}")
        if path in signer_families:
            if "concurrency" in doc:
                problem(path, doc.lines["concurrency"], "a signer must not take another workflow slot")
            for name, job in jobs.items():
                if isinstance(job, Mapping) and "concurrency" in job and name != TEST_IMAGES:
                    problem(path, job.lines["concurrency"], f"signer job '{name}' must not take another queue slot")
        if call_secrets.get(path):
            on = doc.get("on", doc.get(True))
            call = on.get("workflow_call") if isinstance(on, Mapping) else None
            declared = call.get("secrets") if isinstance(call, Mapping) else None
            if declared != {name: {"required": True} for name in call_secrets[path]}:
                label = labels[path]
                problem(path, doc.lines.get("on", 1),
                        f"the {label} must require its named release secrets")

    if RELEASE in loaded:
        check_release_caller(*loaded[RELEASE])
    if ORDERED in loaded:
        doc, _ = loaded[ORDERED]
        build = required_job(ORDERED, WORKER_IMAGE_BUILD, "builds the worker outside the publication queue")
        if build is not None:
            job, line = build
            check_release_build(ORDERED, doc, WORKER_IMAGE_BUILD, job, line)
        on = doc.get("on", doc.get(True))
        call = on.get("workflow_call") if isinstance(on, Mapping) else None
        declared = call.get("secrets") if isinstance(call, Mapping) else None
        if declared != {name: {"required": False} for name in release_secrets}:
            problem(ORDERED, doc.lines.get("on", 1),
                    "the ordered workflow must declare exactly its named release secrets as optional")
        inputs = call.get("inputs") if isinstance(call, Mapping) else None
        if inputs != {"family": {"required": True, "type": "string"}, "worker_source": {"type": "string"}} or inputs["family"]["required"] is not True:
            problem(ORDERED, doc.lines.get("on", 1),
                    "the ordered workflow must accept only its required family and worker source key")
        planner = required_job(ORDERED, "plan_legion", "assigns worker versions")
        if planner is not None:
            job, line = planner
            group = "${{ github.event_name == 'push' && 'release-production' || format('release-plan-{0}', github.run_id) }}"
            if job.get("concurrency") != {"group": group, "cancel-in-progress": False, "queue": "max"}:
                problem(ORDERED, job.lines.get("concurrency", line), "worker planning must share the production queue")
        if doc.get("concurrency") != {"group": RELEASE_CONCURRENCY, "cancel-in-progress": False, "queue": "max"}:
            problem(ORDERED, doc.lines.get("concurrency", 1),
                    "concurrency must use the family key for production and manual releases with cancel-in-progress: false and queue: max")

    for callee, callers in allowed_calls.items():
        for path, name in sorted(callers):
            if path not in loaded:
                continue
            target = required_job(path, name, f"calls {callee.name}")
            if target is not None:
                job, line = target
                if job.get("uses") != f"./{callee}":
                    problem(path, job.lines.get("uses", line), f"job '{name}' must call ./{callee} directly")

    for path in Path(".github/workflows").glob("*.y*ml"):
        if path in WORKFLOWS and path not in loaded:
            continue  # The first pass already reported the refusal.
        try:
            doc = loaded[path][0] if path in loaded else yaml.load(path.read_text(), Loader=LineLoader)
        except yaml.YAMLError as error:
            problems.append(f"{path} is not valid YAML: {error}")
            continue
        jobs = doc.get("jobs") if isinstance(doc, Mapping) else None
        if not isinstance(jobs, Mapping):
            continue
        for name, job in jobs.items():
            if not isinstance(job, Mapping):
                continue
            uses = job.get("uses")
            if not isinstance(uses, str):
                continue
            call = uses.split("@", 1)[0].lower()
            target = next((callee for callee in allowed_calls if call.endswith(f"/{callee}")), None)
            if target is None:
                if path in (RELEASE, ORDERED):
                    problem(path, job.lines.get("uses", 1),
                            f"job '{name}' is not an allowed reusable call in {path.name}")
                continue
            if (path, name) not in allowed_calls[target]:
                rule = ("call the ordered workflow only from release.yaml's release family jobs"
                        if target == ORDERED else "call the signer from its production workflow")
                problem(path, job.lines.get("uses", 1), f"job '{name}' must {rule}")
                continue

            names = family_secrets[ORDERED_CALLS[name]] if target == ORDERED else call_secrets[target]
            expected = {name: f"${{{{ secrets.{name} }}}}" for name in names}
            if names and job.get("secrets") != expected:
                problem(path, job.lines.get("secrets", job.lines.get("uses", 1)),
                        f"job '{name}' must pass exactly the {labels[target]} release secrets by name")
            if not names and "secrets" in job:
                problem(path, job.lines["secrets"], f"job '{name}' must pass no release secrets")
            scopes = publishing_scopes | ({"actions": "read"} if target in (ORDERED, LISTENER) else {})
            if path == ORDERED:
                if job.get("concurrency") != {"group": "release-production", "cancel-in-progress": False, "queue": "max"}:
                    problem(path, job.lines.get("concurrency", job.lines["uses"]),
                            f"job '{name}' must enter the production queue before publishing and retain pending releases")
            elif "concurrency" in job:
                problem(path, job.lines["concurrency"], f"job '{name}' must not take another queue slot")
            if uses != f"./{target}" or job.get("permissions") != scopes:
                rule = ("call the ordered workflow" if target == ORDERED
                        else "call the signer from its production workflow")
                problem(path, job.lines.get("uses", 1),
                        f"job '{name}' must {rule} with only its allowed scopes")
            for site, line, text in texts_of(job):
                if site[0] != "secrets" and OTHER_SECRET.search(text):
                    problem(path, line, f"job '{name}' may only forward release secrets via its secrets mapping")
            if path == ORDERED:
                family = signer_families[target]
                check_job_guard(path, name, job, job.lines.get("uses", 1),
                                (PRODUCTION, f"inputs.family == '{family}'"))


check_production()

# 5. Every job-level `if:` either calls always() and tests the result of each job it reads, or
# belongs to a job with no skippable ancestor, where GitHub's implicit success() can decide.
for path, (_, jobs) in loaded.items():
    check_conditions(path, jobs)

# 8. A step that starts publishing a build's output waits for the names job that checks it.
for path, (_, jobs) in loaded.items():
    check_names_gates(path, jobs)

# 9. GitHub loads the test image publisher from the default branch and it reads no branch code.
if LISTENER in loaded:
    check_test_publisher(*loaded[LISTENER])

if problems:
    for entry in problems:
        print(f"::error::{entry}")
    print(f"{len(problems)} release credential problem(s)", file=sys.stderr)
    sys.exit(1)

print(
    f"check-release-credentials: {credentialed_jobs} credentialed job(s) and {build_jobs} build "
    f"job(s) across {len(WORKFLOWS)} workflows keep credentials out of jobs that run "
    f"dependency code"
)
PY
