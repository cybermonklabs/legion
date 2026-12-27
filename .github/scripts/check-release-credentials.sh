#!/usr/bin/env bash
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
from workflow_conditions import ConditionError, expression_of, top_level_conjuncts


class PolicyInputError(yaml.YAMLError):
    def __init__(self, category, mark):
        self.category = category
        self.problem_mark = mark


ALLOWED_YAML_TAGS = {
    "tag:yaml.org,2002:str",
    "tag:yaml.org,2002:int",
    "tag:yaml.org,2002:float",
    "tag:yaml.org,2002:bool",
    "tag:yaml.org,2002:null",
    "tag:yaml.org,2002:timestamp",
    "tag:yaml.org,2002:map",
    "tag:yaml.org,2002:seq",
}


class LineLoader(yaml.SafeLoader):
    def construct_object(self, node, deep=False):
        active = getattr(self, "_active_nodes", None)
        if active is None:
            active = self._active_nodes = set()
        if node in active:
            raise PolicyInputError("recursive YAML alias", node.start_mark)
        if node.tag not in ALLOWED_YAML_TAGS:
            raise PolicyInputError("unsupported YAML tag", node.start_mark)
        active.add(node)
        try:
            return super().construct_object(node, deep=True)
        except (KeyError, ValueError, TypeError, AttributeError) as error:
            raise PolicyInputError("invalid YAML input", node.start_mark) from error
        finally:
            active.remove(node)


class Mapping(dict):
    lines: dict[str, int]


def _mapping_with_line(loader, node):
    if not isinstance(node, yaml.MappingNode):
        raise PolicyInputError("invalid YAML input", node.start_mark)
    mapping = Mapping()
    mapping.lines = {}
    for key, value in node.value:
        if key.tag == "tag:yaml.org,2002:merge":
            raise PolicyInputError("unsupported YAML merge key", key.start_mark)
        if not isinstance(key, yaml.ScalarNode) or key.tag != "tag:yaml.org,2002:str":
            raise PolicyInputError("unsupported YAML mapping key", key.start_mark)
        name = loader.construct_object(key)
        if name in mapping:
            raise PolicyInputError("duplicate YAML mapping key", key.start_mark)
        mapping.lines[name] = key.start_mark.line + 1
        mapping[name] = loader.construct_object(value)
    return mapping


LineLoader.yaml_implicit_resolvers = {
    char: [(tag, pattern) for tag, pattern in resolvers if tag != "tag:yaml.org,2002:bool"]
    for char, resolvers in yaml.SafeLoader.yaml_implicit_resolvers.items()
}
LineLoader.add_implicit_resolver(
    "tag:yaml.org,2002:bool", re.compile(r"^(?:true|True|TRUE|false|False|FALSE)$"), list("tTfF")
)
LineLoader.add_constructor(yaml.resolver.BaseResolver.DEFAULT_MAPPING_TAG, _mapping_with_line)

RELEASE = Path(".github/workflows/release.yaml")
ORDERED = Path(".github/workflows/release-ordered.yaml")
LISTENER = Path(".github/workflows/release-envoy-listener.yaml")
INFRA = Path(".github/workflows/release-envoy-infra.yaml")
WORKER = Path(".github/workflows/worker-image.yaml")
AWS = Path(".github/workflows/aws-provider.yaml")
TEST_IMAGES = "publish_test_images"
PRODUCTION = "github.event_name == 'push'"
RELEASE_CONCURRENCY = (
    "${{ " + PRODUCTION + " && format('release-production-{0}', inputs.family) || "
    "format('release-test-{0}-{1}', github.run_id, inputs.family) }}"
)
NATS_PUBLISH = "nats_publish"
ENVOY_IMAGE_BUILDS = ("envoy_image_build", "merge_window_docker", "intake_receiver_docker")
RELEASE_BUILD_JOBS = (*ENVOY_IMAGE_BUILDS, "nats_hub_build", "loadtest_image_build")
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
PROVIDER_INVOCATION = (
    '"$GITHUB_WORKSPACE/.github/scripts/verify-aws-provider.sh" --work-dir "$RUNNER_TEMP/work" '
    '--source-archive "$RUNNER_TEMP/source/pulumi-resource-aws-v$VERSION-source.tar.gz" '
    '--archive "$RUNNER_TEMP/target/pulumi-resource-aws-v$VERSION-$NAME.tar.gz"'
)
PROVIDER_DATA_ENV = {"GOPROXY", "NAME", "VERSION"}
KEY_STEP = "only the checkout's release-push.sh push-pin or reserve-tag"
KEY_TAG_NAMES = ("VERSION", "AWS_VERSION", "PI_ENVOY", "PI_LEGION", "CLAUDE", "LEGION", "TAG")
KEY_TAG_NAME = "(?:" + "|".join(KEY_TAG_NAMES) + ")"
KEY_TAG = rf"(?:[A-Za-z0-9_.-]|\$(?:{KEY_TAG_NAME}(?![A-Za-z0-9_])|\{{{KEY_TAG_NAME}\}}))+"
KEYED_INVOCATION = re.compile(
    r'[ \t\n]*"(?:'
    + "|".join(re.escape(anchor + RELEASE_PUSH) for anchor in WORKSPACE_ANCHORS)
    + r')"[ \t]+(?:push-pin|reserve-tag)[ \t]+'
    + f"(?:\"{KEY_TAG}\"|'[A-Za-z0-9_.-]+'|[A-Za-z0-9_.-]+)[ \t\n]*"
)
KEYED_DATA_ENV = {
    "TAG", "VERSION", "DIGEST", "IMAGE", "RELEASE_SHA", "PI_ENVOY", "PI_LEGION", "CLAUDE",
    "LEGION", "PREVIOUS", "WORKER_IMAGE", "WORKER_DIGEST", "ACCEPTED_PI_ENVOY",
    "ACCEPTED_PI_LEGION", "AWS_VERSION", "AWS_IDENTITY", "NATS_IMAGE", "NATS_DIGEST", "GOPROXY",
    "PI_ENVOY_VERSION_ARGS", "PI_LEGION_VERSION_ARGS", "CLAUDE_ENVOY_VERSION_ARGS",
    "LEGION_VERSION_ARGS", "LEGION_ENVOY_VERSION_ARGS",
}
# The workflows this check reads, in this order: a workflow joins the check here.
WORKFLOWS = [RELEASE, ORDERED, LISTENER, INFRA, WORKER, AWS, BACKFILL, DISPATCH_INPUTS]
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
    The caller requires a checkout before a release support step."""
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
    if path.rsplit("/", 1)[-1] == "verify-aws-provider.sh":
        return f"'{command}'"
    if path == "packages/envoy/infra/aws-provider/build.sh":
        return f"'{command}'"
    if path.rsplit("/", 1)[-1] == "release-plan.sh":
        return f"'{command}' (it runs changie)"
    # The exemptions are the checkout's own scripts, run from the checkout (from_checkout), not a
    # name counted at any path or under any directory: release-push.sh's other commands and
    # check-private-names.sh are no dependency code, and a script elsewhere is not one of them,
    # whatever it is called.
    if DEPENDENCY_PATH.search(path) and not from_checkout(command):
        return f"'{command}'"
    return None


def full_shell_of(step: Mapping, job: Mapping, workflow: Mapping):
    scopes = [step]
    for scope in (job, workflow):
        defaults = scope.get("defaults")
        run = defaults.get("run") if isinstance(defaults, Mapping) else None
        if isinstance(run, Mapping):
            scopes.append(run)
    for scope in scopes:
        if "shell" in scope:
            return scope["shell"]
    runner = job.get("runs-on")
    if isinstance(runner, str) and re.fullmatch(r"ubuntu-(?:latest|22\.04|24\.04)(?:-arm)?", runner):
        return "bash"
    return None


def keyed_execution(step: Mapping, job: Mapping, workflow: Mapping) -> bool:
    shell = full_shell_of(step, job, workflow)
    if shell != "bash":
        return False
    if "working-directory" in step or "container" in job:
        return False
    for scope in (workflow, job, step):
        defaults = scope.get("defaults")
        run_defaults = defaults.get("run") if isinstance(defaults, Mapping) else None
        if isinstance(run_defaults, Mapping) and "working-directory" in run_defaults:
            return False
        if "env" not in scope:
            continue
        authored = scope["env"]
        if not isinstance(authored, Mapping):
            return False
        for name, value in authored.items():
            if not isinstance(name, str):
                return False
            if name in KEYED_DATA_ENV:
                if any_credential_read(value):
                    return False
            elif not (
                name == "DEPLOY_KEY" and isinstance(value, str)
                and DEPLOY_KEY_VALUE.fullmatch(value.strip()) is not None
            ):
                return False
    return True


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


def provider_execution(step: Mapping, job: Mapping, workflow: Mapping) -> bool:
    run = step.get("run")
    if ("uses" in step or not isinstance(run, str)
            or re.sub(r"[ \t\n]+", " ", run.replace("\\\n", "")).strip() != PROVIDER_INVOCATION
            or "working-directory" in step or "container" in job):
        return False
    shell_scopes = [step]
    for scope in (step, job, workflow):
        defaults = scope.get("defaults")
        run_defaults = defaults.get("run") if isinstance(defaults, Mapping) else None
        if isinstance(run_defaults, Mapping) and "working-directory" in run_defaults:
            return False
        if isinstance(run_defaults, Mapping):
            shell_scopes.append(run_defaults)
    shell = full_shell_of(step, job, workflow)
    if shell is None:
        if job.get("runs-on") not in ("${{ matrix.runner }}", "macos-15", "macos-15-intel"):
            return False
        if any("shell" in scope for scope in shell_scopes):
            return False
    elif shell != "bash":
        return False
    for scope in (workflow, job, step):
        if "env" not in scope:
            continue
        env = scope["env"]
        if not isinstance(env, Mapping) or any(name not in PROVIDER_DATA_ENV for name in env):
            return False
    return True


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
    policy_path = action_file.relative_to(CHECKOUT)
    action = read_policy(policy_path)
    if action is None:
        return [], "has an invalid action policy"
    if not isinstance(action, Mapping) or not isinstance(action.get("runs"), Mapping):
        problem(policy_path, 1, "invalid action runs mapping")
        return [], "has an invalid action policy"
    runs = action["runs"]
    using = runs.get("using") if isinstance(runs, Mapping) else None
    if using != "composite":
        return [], "runs a program this check cannot read"
    steps = runs.get("steps")
    if not valid_steps(policy_path, runs, 1):
        return [], "has an invalid composite step structure"
    return steps, None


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


def secret_expressions(text: str, condition: bool = False) -> list[str]:
    expressions = []
    position = 0
    while (start := text.find("${{", position)) >= 0:
        end, quote = start + 3, None
        while end < len(text):
            char = text[end]
            if quote:
                if char == quote:
                    if text[end:end + 2] == quote * 2:
                        end += 2
                        continue
                    quote = None
            elif char in "'\"":
                quote = char
            elif text[end:end + 2] == "}}":
                break
            end += 1
        try:
            expressions.append(expression_of(text[start:end + 2]))
        except ConditionError:
            expressions.append(text[start + 3:end])
        position = end + 2
    if condition and not expressions:
        expressions.append(text)
    return expressions


def unresolved_secrets(text: str, condition: bool = False) -> bool:
    expressions = secret_expressions(text, condition)
    for expression in expressions:
        tokens = re.findall(r"""'(?:[^']|'')*'|"[^"]*"|[A-Za-z_][A-Za-z0-9_-]*|[^\s]""", expression)
        for index, token in enumerate(tokens):
            if token.lower() != "secrets" or (index and tokens[index - 1] == "."):
                continue
            rest = tokens[index + 1:]
            if len(rest) >= 2 and rest[0] == "." and re.fullmatch(r"[A-Za-z_][A-Za-z0-9_]*", rest[1]):
                consumed = 2
            elif (len(rest) >= 3 and rest[0] == "[" and rest[2] == "]"
                  and rest[1][:1] in ("'", '"') and rest[1][-1:] == rest[1][:1]
                  and re.fullmatch(r"[\w-]+", rest[1][1:-1])):
                consumed = 3
            else:
                return True
            if len(rest) > consumed and rest[consumed] in (".", "[", "("):
                return True
    return False


def any_credential_read(value) -> bool:
    for _, _, text in texts_of(value):
        for expression in secret_expressions(text):
            tokens = re.findall(r"""'(?:[^']|'')*'|"[^"]*"|[A-Za-z_][A-Za-z0-9_-]*|[^\s]""", expression)
            for index, token in enumerate(tokens):
                if index and tokens[index - 1] == ".":
                    continue
                if token.lower() == "secrets":
                    return True
                if token.lower() != "github":
                    continue
                cursor = index + 1
                first = None
                while cursor < len(tokens) and tokens[cursor] in (".", "["):
                    if (tokens[cursor] == "." and cursor + 1 < len(tokens)
                            and re.fullmatch(r"[A-Za-z_][A-Za-z0-9_-]*", tokens[cursor + 1])):
                        field = tokens[cursor + 1]
                        cursor += 2
                    elif (tokens[cursor] == "[" and cursor + 2 < len(tokens)
                          and tokens[cursor + 2] == "]"
                          and tokens[cursor + 1][:1] in ("'", '"')
                          and tokens[cursor + 1][-1:] == tokens[cursor + 1][:1]
                          and re.fullmatch(r"[\w-]+", tokens[cursor + 1][1:-1])):
                        field = tokens[cursor + 1][1:-1]
                        cursor += 3
                    else:
                        return True
                    if first is None:
                        first = field.lower()
                if first is None or first == "token" or (
                        cursor < len(tokens) and tokens[cursor] == "("):
                    return True
    return False


def deploy_key_step(step: Mapping, job: Mapping, workflow: Mapping) -> bool:
    run = step.get("run")
    return (
        "uses" not in step and isinstance(run, str)
        and KEYED_INVOCATION.fullmatch(run) is not None
        and keyed_execution(step, job, workflow)
    )


def deploy_key_allowed(steps: list, path: tuple, text: str, job: Mapping, workflow: Mapping) -> bool:
    if len(path) != 4 or path[0] != "steps" or path[2:] != ("env", "DEPLOY_KEY"):
        return False
    if not DEPLOY_KEY_VALUE.fullmatch(text.strip()):
        return False
    return deploy_key_step(steps[path[1]], job, workflow)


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
    repository compared lower-cased, as GitHub resolves them."""
    uses = step.get("uses")
    return isinstance(uses, str) and uses.lower().startswith("actions/checkout@")


problems: list[str] = []
credentialed_jobs = 0
build_jobs = 0


def problem(path: Path, line: int, message: str) -> None:
    problems.append(f"{path}:{line}: {message}")


def read_policy(path: Path):
    try:
        doc = yaml.load(path.read_text(), Loader=LineLoader)
        if doc is None:
            problem(path, 1, "invalid YAML document")
        return doc
    except (OSError, UnicodeError):
        problem(path, 1, "YAML input could not be read")
    except yaml.YAMLError as error:
        mark = getattr(error, "problem_mark", None)
        category = error.category if isinstance(error, PolicyInputError) else "invalid YAML input"
        problem(path, mark.line + 1 if mark is not None else 1, category)
    return None


def valid_environment(path: Path, scope: Mapping, line: int) -> bool:
    if "env" not in scope:
        return True
    env = scope["env"]
    if not isinstance(env, Mapping) or any(
            not isinstance(value, (str, int, float, bool)) for value in env.values()):
        problem(path, scope.lines.get("env", line), "invalid environment mapping")
        return False
    return True


def valid_steps(path: Path, scope: Mapping, line: int) -> bool:
    steps = scope.get("steps")
    if not isinstance(steps, list):
        problem(path, scope.lines.get("steps", line), "invalid steps sequence")
        return False
    valid = True
    for step in steps:
        if not isinstance(step, Mapping):
            problem(path, scope.lines.get("steps", line), "invalid step mapping")
            valid = False
        elif not valid_environment(path, step, line_of(step, line)):
            valid = False
        elif ("run" in step and not isinstance(step["run"], str)) or (
                "uses" in step and not isinstance(step["uses"], str)):
            problem(path, line_of(step, line), "invalid step command")
            valid = False
    return valid


def workflow_policy(path: Path):
    doc = read_policy(path)
    if doc is None:
        return None
    if not isinstance(doc, Mapping) or not isinstance(doc.get("jobs"), Mapping):
        problem(path, 1, "invalid workflow jobs mapping")
        return None
    jobs = doc["jobs"]
    valid = valid_environment(path, doc, 1)
    for name, job in jobs.items():
        line = jobs.lines.get(name, 1)
        if not isinstance(job, Mapping):
            problem(path, line, "invalid job mapping")
            valid = False
            continue
        if not valid_environment(path, job, line):
            valid = False
        if "steps" in job and not valid_steps(path, job, line):
            valid = False
        if ("steps" not in job and "uses" not in job) or (
                "uses" in job and not isinstance(job["uses"], str)):
            problem(path, line, "invalid job execution structure")
            valid = False
    return (doc, jobs) if valid else None


def check_secret_contexts(path: Path, name: str, texts: list, steps: list) -> None:
    for site, line, text in texts:
        if unresolved_secrets(text, bool(site and site[-1] == "if")):
            problem(
                path, line,
                f"job '{name}' has an unresolved secrets context at {describe_site(steps, site)}; "
                "only literal named secret references are supported",
            )


def check_job(
    path: Path, name: str, job: Mapping, job_line: int, steps: list, workflow: Mapping
) -> None:
    global credentialed_jobs, build_jobs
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
    check_secret_contexts(path, name, texts, steps)
    provider_job = path == AWS and name == "verify"
    if provider_job and (
        not steps or not provider_execution(steps[-1], job, workflow)
        or any(key in steps[-1] for key in ("if", "continue-on-error"))
    ):
        problem(
            path, line_of(steps[-1], job_line) if steps else job_line,
            "job 'verify' must end with the exact mandatory AWS provider wrapper under ordinary "
            "Bash, with only provider data environment names and no condition or error tolerance",
        )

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
            if not deploy_key_allowed(steps, key_path, text, job, workflow):
                problem(
                    path, line,
                    f"job '{name}' names secrets.DEPLOY_KEY at {describe_site(steps, key_path)}; "
                    f"the deploy key may appear only as 'DEPLOY_KEY: ${{{{ secrets.DEPLOY_KEY }}}}' "
                    f"in the env of a step whose run calls {KEY_STEP}, with a supported literal "
                    "Bash shell, no authored working directory and only the closed release-data environment",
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
        terminal_provider = provider_job and provider_execution(last, job, workflow)
        if not (terminal_provider or (
            not provider_job and isinstance(run, str) and run.strip() == TRIPWIRE and "uses" not in last
        )):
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
    on = doc.get("on")
    if isinstance(on, str):
        return [on]
    if isinstance(on, (list, dict)):
        return [str(event) for event in on]
    return []


def check_test_publisher(doc: Mapping, jobs: Mapping) -> None:
    on = doc.get("on")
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
    check_job_guard(LISTENER, TEST_IMAGES, job, line, required)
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
    if not isinstance(on, Mapping) or on.get("workflow_dispatch") != {"inputs": {"request_id": {"type": "string"}}}:
        problem(RELEASE, doc.lines.get("on", 1), "workflow_dispatch must accept only the string request_id input")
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
        "release": ((), uncancelled),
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
        if job.get("with") != {"family": family}:
            problem(RELEASE, job.lines.get("with", line),
                    f"job '{name}' must pass family: {family} as its only input")


loaded: dict[Path, tuple[Mapping, Mapping]] = {}
for path in WORKFLOWS:
    policy = workflow_policy(path)
    if policy is None:
        continue
    doc, jobs = loaded[path] = policy
    for name, job in jobs.items():
        if not isinstance(job.get("steps"), list):
            texts = texts_of(job, line=jobs.lines.get(name, 1)) + texts_of(
                doc.get("env"), WORKFLOW_ENV, doc.lines.get("env", 1)
            )
            check_secret_contexts(path, str(name), texts, [])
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
        WORKER: release_secrets,
        LISTENER: release_secrets,
        INFRA: ("DEPLOY_KEY",),
    }
    family_secrets = {
        "worker": call_secrets[WORKER],
        "listener": call_secrets[LISTENER],
        "infra": call_secrets[INFRA],
    }
    NAMED_SECRET = re.compile(
        r"""\$\{\{\s*secrets\s*(?:\.\s*([A-Za-z_][A-Za-z0-9_]*)|\[\s*'([A-Za-z_][A-Za-z0-9_]*)'\s*\]|\[\s*"([A-Za-z_][A-Za-z0-9_]*)"\s*\])\s*\}\}""",
        re.IGNORECASE,
    )
    publishing_scopes = {"contents": "write", "packages": "write", "attestations": "write", "id-token": "write"}
    labels = {ORDERED: "ordered", LISTENER: "Listener", INFRA: "infrastructure", WORKER: "worker"}
    allowed_calls = {
        ORDERED: {(RELEASE, name) for name in ORDERED_CALLS},
        LISTENER: {(ORDERED, "envoy_publish")},
        INFRA: {(ORDERED, "infra_publish"), (AWS, "publish"), (RELEASE, NATS_PUBLISH)},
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
        doc, _ = loaded[path]
        if set(triggers_of(doc)) != events:
            problem(path, doc.lines.get("on", 1),
                    f"producer may only declare these triggers: {', '.join(sorted(events))}")
        if path in (LISTENER, INFRA, WORKER) and "concurrency" in doc:
            problem(path, doc.lines["concurrency"], "a signer must not take another workflow slot")
        if path in call_secrets:
            on = doc.get("on")
            call = on.get("workflow_call") if isinstance(on, Mapping) else None
            declared = call.get("secrets") if isinstance(call, Mapping) else None
            if declared != {name: {"required": True} for name in call_secrets[path]}:
                label = labels[path]
                problem(path, doc.lines.get("on", 1),
                        f"the {label} must require its named release secrets")

    if AWS in loaded:
        target = required_job(AWS, "verify", "prepares and verifies each native provider")
        if target is not None and not isinstance(target[0].get("steps"), list):
            problem(AWS, target[1], "job 'verify' must execute the fixed provider wrapper, not a reusable workflow")
    if RELEASE in loaded:
        check_release_caller(*loaded[RELEASE])
    if ORDERED in loaded:
        doc, _ = loaded[ORDERED]
        build = required_job(ORDERED, WORKER_IMAGE_BUILD, "builds the worker image inside the release queue")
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
        if inputs != {"family": {"required": True, "type": "string"}} or inputs["family"]["required"] is not True:
            problem(ORDERED, doc.lines.get("on", 1),
                    "the ordered workflow must accept only its required string family input")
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
            continue
        policy = loaded[path] if path in loaded else workflow_policy(path)
        if policy is None:
            continue
        doc, jobs = policy
        for name, job in jobs.items():
            if "uses" not in job:
                continue
            uses = job.get("uses")
            if not isinstance(uses, str):
                continue
            call = uses.split("@", 1)[0].lower()
            target = next((callee for callee in allowed_calls if call.endswith(f"/{callee}")), None)
            authorized = (
                target is not None and uses == f"./{target}" and (path, name) in allowed_calls[target]
            )
            forwarded = job.get("secrets")
            if "secrets" in job:
                if not isinstance(forwarded, Mapping):
                    problem(path, job.lines.get("secrets", 1),
                            f"job '{name}' must forward literal named secrets in a mapping")
                else:
                    for secret_name, value in forwarded.items():
                        match = NAMED_SECRET.fullmatch(value.strip()) if isinstance(value, str) else None
                        if match is None:
                            problem(path, forwarded.lines.get(secret_name, job.lines.get("secrets", 1)),
                                    f"job '{name}' must forward one literal named secret per value")
                            continue
                        source_name = next(group for group in match.groups() if group is not None)
                        if source_name.upper() == "DEPLOY_KEY" and (
                                secret_name != "DEPLOY_KEY" or not authorized):
                            problem(path, forwarded.lines.get(secret_name, 1),
                                    f"job '{name}' may forward the deploy key only under its own name "
                                    "on an authorized signer edge")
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
            if uses != f"./{target}" or "concurrency" in job or job.get("permissions") != scopes:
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
