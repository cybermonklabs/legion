from collections import Counter
from functools import lru_cache
import copy
import fnmatch
import hashlib
import io
import json
import os
from pathlib import Path
import re
import shlex
import shutil
import subprocess
import tarfile
import tempfile
import unittest
from unittest import mock

import yaml


SCRIPTS = Path(__file__).resolve().parent
WORKFLOWS = SCRIPTS.parent / "workflows"
FAMILIES = {
    "legion": ("legion-v", "11.2.3", "10.1.2", True, False),
    "legion_envoy": ("legion-envoy-v", "22.3.4", "21.2.3", True, False),
    "pi_envoy": ("pi-envoy-v", "33.4.5", "32.3.4", True, True),
    "pi_legion": ("pi-legion-v", "44.5.6", "43.4.5", True, True),
    "pi_dispatch": ("pi-dispatch-v", "77.8.9", "76.7.8", True, True),
    "claude_envoy": ("claude-envoy-v", "55.6.7", "54.5.6", True, True),
    "codex_envoy": ("codex-envoy-v", "56.7.8", "55.6.7", True, True),
    "pi_cipher": ("pi-cipher-v", "88.9.0", "87.8.9", True, True),
    "claude_code_cipher": ("claude-code-cipher-v", "89.0.1", "88.9.0", True, True),
    "codex_cipher": ("codex-cipher-v", "90.1.2", "89.0.1", True, True),
    "claude_code_dispatch": ("claude-code-dispatch-v", "91.2.3", "90.1.2", True, True),
    "codex_dispatch": ("codex-dispatch-v", "92.3.4", "91.2.3", True, True),
    "envoy_infra": ("envoy-infra-v", "66.7.8", "65.6.7", False, False),
}
CLI_FAMILY = ("legion-cli-v", "88.9.10", "87.8.9", True, True)
# The checked-in list: each simulated checkout holds it, with only `binaries` set for the case.
CLI_LIST = SCRIPTS.parent / "legion-cli.json"
CLI_TARGETS = json.loads(CLI_LIST.read_text())["targets"]
# The host programs a simulated step finds on PATH after the seed's fakes and the directories the
# job's own steps add: the shell and the general tools that the workflows, the production scripts
# and the fakes call. No tool that a release job installs (Bun, changie, Pulumi, the Legion CLI
# release tool) is one of them, so a job has such a tool only where one of its own steps puts it
# on PATH, whatever the test host holds.
HOST_TOOLS = (
    "awk", "base64", "basename", "bash", "cat", "chmod", "cmp", "comm", "cp", "cut", "date", "diff", "dirname",
    "env", "expr", "find", "git", "grep", "gzip", "head", "id", "jq", "ln", "ls", "mkdir", "mktemp", "mv", "od",
    "paste", "python3", "readlink", "realpath", "rm", "rmdir", "sed", "seq", "sh", "sha256sum", "sleep", "sort",
    "stat", "tail", "tar", "tee", "touch", "tr", "uname", "uniq", "wc", "xargs",
)
# The answers the fakes give where a production script asks a program the simulation does not run:
# the daemon API contract scripts/daemon-contract.sh prints, and the Bun version in the checkout's
# .bun-version, which the fake oven-sh/setup-bun installs.
DAEMON_CONTRACT = 7
BUN_VERSION = "1.2.3"
CLI_PUBLISHED_SUMS = "".join(f"{'a' * 64}  legion-cli-{target.replace('/', '-')}.tar.gz\n" for target in CLI_TARGETS)
ENVOY_PLUGINS = ("pi-envoy", "claude-envoy", "codex-envoy")
IMAGE_DIGEST = "sha256:" + "9" * 64
POSTGRES_INDEX = '{"schemaVersion":2,"manifests":[]}'
POSTGRES_DIGEST = "sha256:" + hashlib.sha256(POSTGRES_INDEX.encode()).hexdigest()
PROVIDER_VERSION = "7.36.0-infra8591.1"
PROVIDER_IDENTITY = "f" * 64
PROVIDER_TAG = f"envoy-infra-aws-v{PROVIDER_VERSION}"
GITHUB_SERVER = "https://github.example.invalid"
GITHUB_REPOSITORY = "example/project"
WORKER_IMAGE = "ghcr.io/example/project-worker"
DIST_IMAGE = "ghcr.io/example/project-dist"
LISTENER_IMAGE = "example.invalid/listener"
CLAUDE_GROUPS = ("claude_npm", "claude_release")
CODEX_GROUPS = ("codex_npm", "codex_release")
PLUGIN_GROUPS = ("pi_envoy", "pi_legion", "pi_dispatch", "pi_cipher", "claude_code_cipher", "codex_cipher", "claude_code_dispatch", "codex_dispatch", *CLAUDE_GROUPS, *CODEX_GROUPS)
LEGION_GROUPS = ("worker_version", "legion_release", "dist")
ENVOY_GROUPS = ("listener", "listener_version")
# The repository's secrets, as the top-level workflow sees them.
FIXTURE_SECRETS = {"DEPLOY_KEY": "fixture-key"}


@lru_cache(maxsize=None)
def load_workflow(name):
    return yaml.safe_load((WORKFLOWS / name).read_text())


WORKFLOW_KEYS = {"name", "run-name", True, "on", "permissions", "cache-mode", "concurrency", "env", "jobs"}
JOB_KEYS = {"name", "if", "needs", "uses", "with", "secrets", "permissions", "cache-mode", "concurrency", "environment",
            "runs-on", "timeout-minutes", "strategy", "outputs", "env", "defaults", "steps", "continue-on-error"}
STEP_KEYS = {"id", "name", "if", "uses", "with", "run", "env", "shell", "working-directory", "continue-on-error"}


def _exactly(*values):
    return lambda value, ctx: value in values


def _integer(low, high):
    return lambda value, ctx: isinstance(value, int) and not isinstance(value, bool) and low <= value <= high


# The `with:` inputs of each action a step may use, other than a local composite action, whose own
# action.yml declares its inputs and whose steps the simulator runs (WorkflowRun.run_composite). An
# input maps to None when the action's model below (WorkflowRun.run_step) reads it, or to a check of
# the one value (or form) the simulator accepts for an input whose effect lies outside one simulated
# run. A step that gives an action an input outside its set, or a value its check refuses, or that
# uses an action outside this table, fails the run and names itself: the simulator does not know
# what that input or action does.
ACTION_INPUTS = {
    "actions/checkout": dict.fromkeys(
        ("ref", "path", "fetch-depth", "filter", "persist-credentials", "sparse-checkout", "sparse-checkout-cone-mode")),
    "actions/upload-artifact": {
        "name": None, "path": None,
        # The model fails the run on an upload with no file, as "error" does.
        "if-no-files-found": _exactly("error"),
        # How long GitHub keeps the artifact and how hard it compresses it: no job of one run sees either.
        "retention-days": _integer(1, 90), "compression-level": _integer(0, 9),
    },
    # Artifacts of this run only, by name or pattern: `run-id`, `github-token` and `repository` would
    # read another run's or repository's artifacts, which the simulator does not hold.
    "actions/download-artifact": dict.fromkeys(("name", "pattern", "path", "merge-multiple")),
    "actions/attest-build-provenance": dict.fromkeys(("subject-name", "subject-digest", "subject-path")),
    "actions/setup-go": {
        "go-version-file": None, "go-version": None,
        # A module and build cache lives between runs, and the files that key it are read by nothing
        # one run does. No token and Go's own download site.
        "cache": _exactly(False, "false", True, "true"), "cache-dependency-path": lambda value, ctx: isinstance(value, str),
        "token": _exactly(""), "go-download-base-url": _exactly("https://go.dev/dl"),
    },
    # Bun at the version the named file pins, installed in ~/.bun/bin; whether it comes from the
    # Actions cache lives between runs.
    "oven-sh/setup-bun": {"bun-version-file": None, "no-cache": _exactly(False, True, "false", "true")},
    "docker/build-push-action": {
        **dict.fromkeys(("context", "file", "build-args", "labels", "tags", "build-contexts", "load", "outputs", "target")),
        # One Linux platform per build, and provenance the registry stores beside the image, not in it.
        "platforms": _exactly("linux/amd64", "linux/arm64"), "provenance": _exactly(False, "false", "mode=min"),
    },
    # Builds run on the builder the runner starts; keeping it (cleanup false) and its driver options
    # change no byte the simulated build writes, and no later step reads the builder.
    "docker/setup-buildx-action": {
        "cleanup": _exactly(False, "false"),
        "driver-opts": lambda value, ctx: all(re.fullmatch(r"[a-z-]+=\S+", line) for line in value.splitlines()),
    },
    # The job's own token for ghcr.io. No simulated push authenticates, so no later step reads the login.
    "docker/login-action": {
        "registry": _exactly("ghcr.io"),
        "username": lambda value, ctx: value == ctx["github"]["actor"],
        "password": lambda value, ctx: value == ctx["github"]["token"],
    },
    # Node for npm, and an .npmrc for the registry the simulated npm stands for. The npm fakes read neither.
    "actions/setup-node": {
        "node-version": lambda value, ctx: re.fullmatch(r"[1-9][0-9]*", str(value)) is not None,
        "package-manager-cache": _exactly(False, "false"), "registry-url": _exactly("https://registry.npmjs.org"),
    },
    # A local composite action the simulator models and does not run: its steps build with Bazel over
    # the real sources. check_worker_notice_recipes and check_worker_notice_bazel run them.
    "./.github/actions/worker-notice-sources": {
        "source-directory": None,
        # The repository cache lives between runs.
        "save-repository-cache": _exactly(False, "false"),
    },
}
# Local composite actions the simulator runs as no step at all. Each stays a stub only because a
# real check runs it on every pull request that changes it: the named workflow fails when it breaks.
# Every other local composite action, outside ACTION_INPUTS, runs its own steps.
LOCAL_STUBS = {
    "./.github/actions/setup-bazel": ({"restore-repository-cache": _exactly(False, "false")}, "ci.yaml (every pull request)"),
}
# The run steps the simulator does not run, by (workflow, job, step), each with the first 16 hex
# digits of the sha256 of its exact `run:` text, the effect the simulation assumes in its place and
# why it cannot run. Each returns success and no output, and writes nothing: no later step reads
# what it would write, and no test compares it. A step whose text changed fails the run until its
# row is re-checked; every other run step runs.
_GO_MODULE = "it compiles and runs the real Go module with the real toolchain; the simulated checkout holds neither"
UNRUNNABLE = {
    **{("aws-provider.yaml", job, "Free disk space"): (
        "709e83b3a73631bf", "none: the runner's disk is not simulated",
        "it runs `sudo rm -rf` over the host's /usr/local/lib/android, /usr/share/dotnet, /opt/ghc and "
        "/opt/hostedtoolcache/CodeQL") for job in ("prepare", "build")},
    ("release.yaml", "infra_check", "Vet envoy-infra, its live-test tags included"): (
        "ed2e87decdd4660b", "none: a check that writes nothing", _GO_MODULE),
    ("release.yaml", "infra_check", "Unit test envoy-infra"): ("b3a16153371bc253", "none: a check that writes nothing", _GO_MODULE),
    ("release.yaml", "claude_envoy_build", "Build, check and pack the plugin"): (
        "b41b979c57e832a8", "none: the fixture plugin has no build, so the pack step packs its manifest and bin/ only",
        "it builds the plugin with its real sources, dependencies and Bun, and checks the build"),
    ("release.yaml", "claude_envoy_build", "Put the checked build into the checkout"): (
        "e51dc3b1e6e180b1", "none: see the build step above, whose archive it unpacks",
        "it unpacks the archive the build step above writes, which does not run"),
    ("release-envoy-image.yaml", "image", "Generate Go contracts"): (
        "756a39205473025f", "none: the simulated image build reads no generated file",
        "it runs the repository's contract generators with Bun over the real sources"),
    ("release-envoy-image.yaml", "image", "Container smoke test (testcontainers)"): (
        "7b8d5f528e138a13", "none: a check that writes nothing",
        "it runs the real Go smoke tests against a Docker daemon and the image the step before it loads"),
}


def step_where(workflow, job_id, key):
    return f"{workflow} job {job_id} step {key}"


def refuse_unread_inputs(where, action, options, ctx):
    """Fails the run when a step uses a remote action the simulator does not model, or gives an
    action an input (or a value) the simulator does not read. A local composite action that is
    neither stubbed nor modelled runs its own steps, and WorkflowRun.run_composite checks its inputs
    against its own action.yml."""
    if action in LOCAL_STUBS:
        inputs = LOCAL_STUBS[action][0]
    elif action in ACTION_INPUTS:
        inputs = ACTION_INPUTS[action]
    elif action.startswith("./.github/actions/"):
        return
    else:
        raise AssertionError(f"{where}: uses {action}, which the simulator does not model")
    unread = sorted(set(options) - set(inputs))
    if unread:
        raise AssertionError(f"{where}: gives {action} the inputs {unread}, which the simulator does not read")
    for name, value in options.items():
        if inputs[name] is not None and not inputs[name](value, ctx):
            raise AssertionError(f"{where}: gives {action} {name}={value!r}, a value the simulator does not model")


def refuse_unmodeled(workflow, document):
    """The simulator reads only these keys, and runs a run step as a Linux runner does: `bash -e`, or
    `bash --noprofile --norc -eo pipefail` for `shell: bash`, in the job's default working directory.
    Any other key, shell or default fails the test instead of running some other way."""
    problems = [f"workflow key {key}" for key in document if key not in WORKFLOW_KEYS]
    for job_id, job in document["jobs"].items():
        problems += [f"job {job_id} key {key}" for key in job if key not in JOB_KEYS]
        defaults = job.get("defaults") or {}
        if set(defaults) - {"run"} or set(defaults.get("run") or {}) - {"working-directory"}:
            problems.append(f"job {job_id} defaults {defaults}")
        for index, step in enumerate(job.get("steps") or ()):
            where = f"job {job_id} step {step.get('id', step.get('name', index))}"
            problems += [f"{where} key {key}" for key in step if key not in STEP_KEYS]
            if step.get("shell", "bash") != "bash":
                problems.append(f"{where} shell {step['shell']}")
    if problems:
        raise AssertionError(f"{workflow}: the release workflow simulator does not model {problems}")


@lru_cache(maxsize=None)
def load_version_args():
    return json.loads((WORKFLOWS.parent / "release-version-args.json").read_text())


def cli_packages():
    """The platform packages the simulator's legion-cli-release build packs: one for each target in CLI_TARGETS."""
    return tuple(f"@sjawhar/legion-cli-{target.replace('/', '-').replace('amd64', 'x64')}" for target in CLI_TARGETS)


def version_args(family):
    entry = load_version_args()[family]
    if entry.get("content_decision"):
        args = [item for name in entry["npm"] for item in ("--npm", name)]
        if entry.get("pre_build"):
            args.extend(["--pre-build", entry["pre_build"]])
        return args
    return [
        *(item for name in entry["npm"] for item in ("--npm", name)),
        *(item for path in entry["patch_paths"] for item in ("--patch-path", path)),
        "--",
        *entry["paths"],
    ]


def matrix_legs(where, strategy, ctx):
    """The matrix of each leg of a job, as GitHub expands the two forms the simulator models: one
    non-empty `target` axis (a leg for each value), or `include` alone (a leg for each entry, which
    is then the leg's whole matrix). [None] for a job with no matrix. Any other strategy key, any
    other or second axis, `exclude`, or `include` beside an axis fails the run and names the job:
    the simulator does not expand it."""
    strategy = strategy or {}
    unmodelled = sorted(set(strategy) - {"matrix", "fail-fast"})
    if unmodelled:
        raise AssertionError(f"{where}: strategy keys {unmodelled}, which the simulator does not model")
    if "matrix" not in strategy:
        return [None]
    matrix = rendered(strategy["matrix"], ctx)
    if not isinstance(matrix, dict):
        raise AssertionError(f"{where}: a matrix that is no mapping: {matrix!r}")
    matrix = {key: rendered(value, ctx) for key, value in matrix.items()}
    if set(matrix) == {"target"} and isinstance(matrix["target"], list) and matrix["target"]:
        return [{"target": target} for target in matrix["target"]]
    include = matrix.get("include")
    if set(matrix) == {"include"} and isinstance(include, list) and include and all(isinstance(entry, dict) for entry in include):
        return [dict(entry) for entry in include]
    raise AssertionError(f"{where}: a matrix of {sorted(matrix)} that is neither one non-empty target axis nor "
                         f"include alone, which the simulator does not expand: {matrix!r}")


def workflow_on(document):
    return document.get("on", document.get(True, {}))


def run_job(workflow, job_id, load=None):
    """The job that runs for job_id: the job itself, or, for a caller of a local workflow, the one
    job of the workflow it calls (followed through further calls). `load` reads a workflow by file
    name, by default from the checkout's .github/workflows."""
    load = load or load_workflow
    job = load(workflow)["jobs"][job_id]
    while "uses" in job:
        [job] = load(Path(job["uses"]).name)["jobs"].values()
    return job


LEVELS = {"none": 0, "read": 1, "write": 2}


def permission_level(permissions, scope):
    """A scope's level under a `permissions:` value: a mapping, `read-all` or `write-all`."""
    if permissions in ("read-all", "write-all"):
        return LEVELS[permissions.removesuffix("-all")]
    return LEVELS[(permissions or {}).get(scope, "none")]


def called_permissions(own, granted, where):
    """The token a called job gets, as GitHub gives it: its own `permissions` (the job's, else its
    workflow's) when declared, else its caller's. A request beyond what the caller holds makes GitHub
    refuse the run. `granted` None is the repository default, which the harness cannot read."""
    if own is None or granted is None:
        return granted if own is None else own
    scopes = {"*"} | (set(own) if isinstance(own, dict) else set()) | (set(granted) if isinstance(granted, dict) else set())
    over = sorted(scope for scope in scopes if permission_level(own, scope) > permission_level(granted, scope))
    if over:
        raise AssertionError(f"{where}: requests {over} beyond its caller's permissions {granted!r}; GitHub refuses the run")
    return own


CACHE_ACCESS = {"none": set(), "read": {"restore"}, "write": {"restore", "save"}, "write-only": {"save"}}


def called_cache_mode(own, granted, where):
    """The cache-mode a called job gets: its own (the job's, else its workflow's) when declared, else
    its caller's. A caller's mode limits it: a wider request makes GitHub refuse the run."""
    if own is None or granted is None:
        return granted if own is None else own
    if not CACHE_ACCESS[own] <= CACHE_ACCESS[granted]:
        raise AssertionError(f"{where}: cache-mode {own!r} exceeds its caller's {granted!r}; GitHub refuses the run")
    return own


@lru_cache(maxsize=None)
def cli_signer():
    """The workflow whose job attests the Legion CLI release files: the signer gh attestation verify sees."""
    signers = {path.name for path in WORKFLOWS.glob("*.y*ml")
               for job in (load_workflow(path.name).get("jobs") or {}).values()
               for step in job.get("steps") or ()
               if step.get("uses", "").startswith("actions/attest-build-provenance@")
               and "/legion-cli-assets/" in (step.get("with") or {}).get("subject-path", "")}
    assert len(signers) == 1, f"one workflow must attest the Legion CLI files, found {sorted(signers)}"
    return signers.pop()


def cli_verify_options():
    """The options of the gh attestation verify call that each Legion CLI release file must get: the
    signer is the workflow that attests the files, and the ref the branch release.yaml publishes
    from. The gh fake records the call and returns the answer the case declares; it does not judge
    an attestation against these options, as gh does."""
    [branch] = workflow_on(load_workflow("release.yaml"))["push"]["branches"]
    ref = f"refs/heads/{branch}"
    return ("--repo", GITHUB_REPOSITORY,
            "--cert-identity", f"{GITHUB_SERVER}/{GITHUB_REPOSITORY}/.github/workflows/{cli_signer()}@{ref}",
            "--cert-oidc-issuer", "https://token.actions.githubusercontent.com", "--source-ref", ref,
            "--deny-self-hosted-runners")


def truthy(value):
    return value is not None and value is not False and value != "" and value != 0


def string(value):
    if isinstance(value, bool):
        return str(value).lower()
    return "" if value is None else str(value)


TOKENS = re.compile(r"\s*(?:('(?:[^']|'')*')|(&&|\|\||==|!=|!|\(|\)|,|\.)|([0-9]+)|([A-Za-z_][A-Za-z0-9_-]*))")


class Expression:
    def __init__(self, text):
        self.tokens = []
        pos = 0
        while pos < len(text):
            match = TOKENS.match(text, pos)
            if not match:
                raise ValueError(f"Unsupported workflow expression: {text[pos:]}")
            self.tokens.append(next(value for value in match.groups() if value is not None))
            pos = match.end()
        self.pos = 0

    def peek(self):
        return self.tokens[self.pos] if self.pos < len(self.tokens) else ""

    def take(self, expected=None):
        token = self.peek()
        if not token or (expected is not None and token != expected):
            raise ValueError(f"Expected {expected}, found {token!r}")
        self.pos += 1
        return token

    def parse(self, minimum=0):
        token = self.take()
        if token == "!":
            node = ("not", self.parse(4))
        elif token == "(":
            node = self.parse()
            self.take(")")
        elif token.startswith("'"):
            node = ("literal", token[1:-1].replace("''", "'"))
        elif token.isdigit():
            node = ("literal", int(token))
        elif token in ("true", "false"):
            node = ("literal", token == "true")
        elif self.peek() == "(":
            self.take("(")
            args = []
            if self.peek() != ")":
                args.append(self.parse())
                while self.peek() == ",":
                    self.take(",")
                    args.append(self.parse())
            self.take(")")
            node = ("call", token.lower(), args)
        else:
            node = ("context", token)
        while self.peek() == ".":
            self.take(".")
            node = ("property", node, self.take())
        priorities = {"||": 1, "&&": 2, "==": 3, "!=": 3}
        while self.peek() in priorities and priorities[self.peek()] >= minimum:
            op = self.take()
            node = (op, node, self.parse(priorities[op] + 1))
        return node


class TemplateError(ValueError):
    """An expression that GitHub also refuses to evaluate, and reports as "The template is not valid"."""


def evaluate(node, context, successful, cancelled):
    op = node[0]
    if op == "literal":
        return node[1]
    if op == "context":
        return context.get(node[1], "")
    if op == "property":
        obj = evaluate(node[1], context, successful, cancelled)
        return obj.get(node[2], "") if isinstance(obj, dict) else ""
    if op == "not":
        return not truthy(evaluate(node[1], context, successful, cancelled))
    if op in ("&&", "||"):
        left = evaluate(node[1], context, successful, cancelled)
        if truthy(left) == (op == "||"):
            return left
        return evaluate(node[2], context, successful, cancelled)
    if op in ("==", "!="):
        left, right = (evaluate(part, context, successful, cancelled) for part in node[1:])
        if isinstance(left, str) and isinstance(right, str):
            same = left.lower() == right.lower()
        elif isinstance(left, bool) != isinstance(right, bool):
            same = False
        else:
            same = left == right
        return same if op == "==" else not same
    name = node[1]
    if name in ("always", "success", "cancelled"):
        return {"always": True, "success": successful, "cancelled": cancelled}[name]
    args = [evaluate(arg, context, successful, cancelled) for arg in node[2]]
    if name == "fromjson":
        try:
            return json.loads(args[0])
        except (TypeError, ValueError) as error:
            raise TemplateError(f"fromJSON({args[0]!r}): {error}") from error
    if name == "tojson":
        return json.dumps(args[0])
    if name == "format":
        return re.sub(r"\{(\d+)\}", lambda match: string(args[int(match[1]) + 1]), args[0])
    if name == "contains":
        haystack, needle = args
        if isinstance(haystack, list):
            return any(string(item).lower() == string(needle).lower() for item in haystack)
        return string(needle).lower() in string(haystack).lower()
    if name == "endswith":
        return string(args[0]).lower().endswith(string(args[1]).lower())
    raise ValueError(f"Unsupported workflow function: {name}")


@lru_cache(maxsize=None)
def parsed_expression(text):
    parser = Expression(text)
    node = parser.parse()
    if parser.peek():
        raise ValueError(f"Trailing workflow tokens: {text}")
    return node


def expression_text(value):
    text = str(value).strip()
    return text[3:-2].strip() if text.startswith("${{") and text.endswith("}}") else text


def eval_expr(condition, context, successful=True, cancelled=False):
    text = expression_text(condition)
    return bool(re.search(r"\b(always|success|cancelled)\s*\(", text)), evaluate(parsed_expression(text), context, successful, cancelled)


def read_values(node, context):
    if node[0] == "literal":
        return []
    if node[0] in ("context", "property") or node[:2] in (("call", "fromjson"), ("call", "tojson")):
        try:
            return [["value", evaluate(node, context, True, False)]]
        except TemplateError as error:
            return [["template error", str(error)]]
        except (TypeError, ValueError):
            return [None]
    children = node[2] if node[0] == "call" else node[1:]
    return [value for child in children for value in read_values(child, context)]


def expression_values(item, context, name=""):
    if isinstance(item, dict):
        return [expression_values(value, context, key) for key, value in item.items()]
    if isinstance(item, list):
        return [expression_values(value, context) for value in item]
    texts = [item] if name == "if" else re.findall(r"\$\{\{(?:(?!\}\}).)*\}\}", item, re.S) if isinstance(item, str) else []
    return [read_values(parsed_expression(expression_text(text)), context) for text in texts]


def rendered(value, context):
    if not isinstance(value, str):
        return value
    if re.fullmatch(r"\$\{\{(?:(?!\}\}).)*\}\}", value.strip(), re.S):
        return eval_expr(value, context)[1]
    return re.sub(r"\$\{\{(?:(?!\}\}).)*\}\}", lambda match: string(eval_expr(match[0], context)[1]), value, flags=re.S)


def env_value(value):
    return string(value) if isinstance(value, (bool, int, float)) else value


def env_template_error(step, ctx):
    """The runner evaluates a step's env before its if, and a template error there fails the step even
    when its if is false; its continue-on-error is not applied (actions/runner 55f52e57,
    src/Runner.Worker/StepsRunner.cs:120-141, and :353, which is reached only by a step that runs)."""
    for name, value in (step.get("env") or {}).items():
        try:
            rendered(value, ctx)
        except TemplateError as error:
            return f"{name}: {error}"
    return ""


def packed(name, content):
    buffer = io.BytesIO()
    with tarfile.open(fileobj=buffer, mode="w:gz" if name.startswith("package/") else "w") as archive:
        member = tarfile.TarInfo(name)
        data = json.dumps(content).encode()
        member.size = len(data)
        archive.addfile(member, io.BytesIO(data))
    return buffer.getvalue()


def oci_bytes(digest):
    return packed("index.json", {"manifests": [{"digest": digest}]})


def single_platform_oci_archive():
    files = {"oci-layout": b'{"imageLayoutVersion":"1.0.0"}'}

    def blob(media_type, payload):
        data = json.dumps(payload).encode()
        digest = hashlib.sha256(data).hexdigest()
        files[f"blobs/sha256/{digest}"] = data
        return {"mediaType": media_type, "digest": f"sha256:{digest}", "size": len(data)}

    config = blob("application/vnd.oci.image.config.v1+json", {
        "architecture": "amd64", "os": "linux", "rootfs": {"type": "layers", "diff_ids": []},
    })
    manifest_type = "application/vnd.oci.image.manifest.v1+json"
    manifest = blob(manifest_type, {
        "schemaVersion": 2, "mediaType": manifest_type, "config": config, "layers": [],
    })
    files["index.json"] = json.dumps({
        "schemaVersion": 2, "mediaType": "application/vnd.oci.image.index.v1+json", "manifests": [manifest],
    }).encode()
    buffer = io.BytesIO()
    with tarfile.open(fileobj=buffer, mode="w") as archive:
        for name, data in files.items():
            member = tarfile.TarInfo(f"./{name}")
            member.size = len(data)
            archive.addfile(member, io.BytesIO(data))
    return buffer.getvalue(), manifest["digest"]


def sparse_match(path, patterns, cone):
    if not patterns or (cone and "/" not in path):
        return True
    return any(("/" + path) == root or ("/" + path).startswith(root + "/")
               for root in ("/" + pattern.strip("/") for pattern in patterns))


FIXTURE_PROGRAM = r'''#!/usr/bin/env bash
set -euo pipefail
event() { printf '%s' "$1" >> "$EVENTS"; shift; printf '\t%s' "$@" >> "$EVENTS"; printf '\n' >> "$EVENTS"; }
program=${0##*/}
if [ -n "${DEPLOY_KEY+x}" ]; then event exposed "$program"; exit 1; fi
case $program in
  release-plan.sh)
    command -v changie > /dev/null || { echo 'release-plan.sh: changie is not on PATH' >&2; exit 1; }
    printf '%q ' "$@" >> "$EVENTS.plans"; printf '\n' >> "$EVENTS.plans"
    if [ "${REAL_PLAN:-false}" = true ] && [ "$1" = pi-envoy-v ]; then
      cp "$REAL_SCRIPTS/release-plan.sh" "$(dirname "$0")/release-plan-real.sh"
      exec "$(dirname "$0")/release-plan-real.sh" "$@"
    fi
    while IFS='|' read -r prefix version previous skip superseded resolved unnoted; do
      [ "$prefix" = "$1" ] || continue
      if [[ $* == *' --force-patch '* && $superseded = false ]]; then
        if [ "$skip" = true ]; then
          case "$prefix" in pi-envoy-v) version=33.4.5 ;; claude-envoy-v) version=55.6.7 ;; *) exit 2 ;; esac
          skip=false resolved=$version unnoted=true
        fi
      fi
      notes=false
      if [ "$skip$unnoted" = falsefalse ]; then notes=true; printf 'Frozen %s notes: %s\n' "$prefix" "$version" > "$3"; fi
      printf 'skip=%s\nsuperseded=%s\nversion=%s\nprevious=%s\nnotes=%s\n' "$skip" "$superseded" "$version" "$previous" "$notes"
      [ -z "$version" ] || printf 'tag=%s%s\n' "$prefix" "$version"
      case " $* " in *' --npm '*|*' --resolve-public-only '*) printf 'resolved_version=%s\n' "$resolved" ;; esac
      exit 0
    done <<< "$FIXTURE_PLANS"
    exit 1 ;;
  release-rollback-target.sh)
    event rollback-target "$1" "$(<.fixture-revision)" "$(<"$2/.fixture-revision")" "${3:-}"
    while IFS='|' read -r prefix version previous rest; do
      [ "$prefix" = "$1" ] || continue
      target=${3#"$1"}
      printf 'version=%s\n' "${target:-$previous}" >> "$GITHUB_OUTPUT"
      exit 0
    done <<< "$FIXTURE_PLANS"
    exit 1 ;;
  release-check-daemon-rollback.sh)
    [ "$(<.fixture-revision)" = "$2" ]
    event daemon-rollback "$1" "$2" "$3"
    [ "$FIXTURE_ROLLBACK_REFUSED" = false ] ;;
  release-create.sh)
    if [ "$1" = --reserve ]; then
      event reserve "$2"
      while IFS='|' read -r tag status answer; do
        [ "$tag" = "$2" ] || continue
        printf '%b' "$answer"; exit "$status"
      done <<< "$FIXTURE_ANSWERS"
      if [ "${REAL_PLAN:-false}" = true ]; then exec "$REAL_SCRIPTS/release-create.sh" "$@"; fi
      ref="$ORIGIN_GIT/refs/tags/$2"
      if [ -f "$ref" ]; then [ "$(<"$ref")" = "$GITHUB_SHA" ]; else printf '%s\n' "$GITHUB_SHA" > "$ref"; fi
      echo state=reserved; exit 0
    fi
    [[ $1 != -* && $# -gt 2 ]]
    [ "$(<"$ORIGIN_GIT/refs/tags/$1")" = "$GITHUB_SHA" ]
    for asset in "${@:3}"; do [ -f "$asset" ]; done
    printf '%s\n' "$(<"$2")" > "$EVENTS.$1.md"
    : > "$RELEASES/$1"
    event assets "$1" "${@:3}"
    event release "$1" ;;
  release-publish-npm.sh) event npm "$1" "$2" "$(tar -xOf "$3" package/package.json | jq -c .)" ;;
  release-npm-package-exists.sh)
    event npm-check "$1"
    if [[ $1 == "${FIXTURE_MISSING_NPM:-}" ]]; then echo false; else echo true; fi ;;
  legion-cli-release)
    args=("$@")
    repo=.
    if [[ $1 = --repo ]]; then repo=$2; shift 2; fi
    subcommand=$1; shift
    case $subcommand in
      build)
        [[ $# = 4 && $1 = --version && $3 = --out ]]
        event cli-build "$2"
        mkdir -p "$4/assets"
        for target in $(jq -er '.targets | keys[]' "$repo/.github/legion-cli.json"); do
          os=${target%/*} cpu=${target#*/}
          name=legion-cli-$os-${cpu/amd64/x64}
          package=$(mktemp -d "$RUNNER_TEMP/cli-fixture.XXXXXXXX")
          mkdir -p "$package/package" "$package/legion-cli/bin"
          printf '{"name":"@sjawhar/%s","version":"%s"}\n' "$name" "$2" > "$package/package/package.json"
          tar -czf "$4/assets/sjawhar-$name-$2.tgz" -C "$package" package
          printf 'notices\n' > "$package/legion-cli/THIRD_PARTY_NOTICES"
          for binary in $(jq -r '.binaries | keys[]' "$repo/.github/legion-cli.json"); do
            printf '%s\n' "$binary" > "$package/legion-cli/bin/$binary"
            chmod 755 "$package/legion-cli/bin/$binary"
          done
          tar -czf "$4/assets/legion-cli-$os-$cpu.tar.gz" -C "$package" legion-cli
        done
        (cd "$4/assets" && sha256sum -- *.tgz *.tar.gz > SHA256SUMS) ;;
      notes)
        [[ $# = 1 && -s $1/SHA256SUMS && -f $repo/.github/legion-cli.json ]]
        event cli-notes "${1##*/}"
        exec "$REAL_LEGION_CLI_RELEASE" "${args[@]}" ;;
      ship-check)
        # The call, with the target the tool was built for: what ship.go checks on the runner, and
        # which runner label runs which platform, are not simulated.
        [[ $# = 4 && $1 = --target && -s $3/SHA256SUMS ]]
        event cli-ship "$FIXTURE_RUNNER" "$2" "${FIXTURE_TOOL_TARGET:-}" "$4" ;;
      release-carry)
        "$REAL_LEGION_CLI_RELEASE" "${args[@]}"
        if [[ -s $2/bin/legion-cli.json ]]; then
          expect=$RUNNER_TEMP/legion-cli-carry/$1
          sums=$(<"$expect/SHA256SUMS")
          event cli-carry "$1" "$(<"$expect/version")" "${sums//$'\n'/ }"
        fi ;;
      check-packed | image-assets)
        exec "$REAL_LEGION_CLI_RELEASE" "${args[@]}" ;;
      *) exit 2 ;;
    esac ;;
  bun)
    # bun pm pack: the manifest, bin/ and host plugin manifests of the package in the working
    # directory, in a tarball named as Bun names it, in $1 (or the working directory). A build
    # writes nothing the fixture reads; verify-build writes an empty build.
    pack() {
      local name version stage
      name=$(jq -er .name package.json) version=$(jq -er .version package.json)
      stage=$(mktemp -d "$RUNNER_TEMP/bun-pack.XXXXXXXX")
      mkdir "$stage/package"
      cp package.json "$stage/package/"
      for part in bin .claude-plugin .codex-plugin .omp-plugin; do [ ! -d "$part" ] || cp -R "$part" "$stage/package/"; done
      name=${name#@}
      tar -czf "$1/${name//\//-}-$version.tgz" -C "$stage" package
    }
    case $* in
      --revision) printf '%s\n' "$FIXTURE_BUN_REVISION" ;;
      'install --frozen-lockfile --ignore-scripts') [ -f package.json ]; [ -f bun.lock ] ;;
      'pm pack') pack . ;;
      'pm pack --destination '*) [ "$#" = 4 ]; pack "$4" ;;
      'scripts/build.ts --codex-out '*' --dist dist')
        [ "$#" = 5 ]
        mkdir -p "$3"
        jq -e '{name: .name, version: .version}' codex/package.json > "$3/package.json" ;;
      'scripts/build.ts' | 'run build') [ -f package.json ] ;;
      'run verify-build '*) [ "$#" = 3 ]; tar -cf "$3" -T /dev/null ;;
      *) echo "bun fake: unmodelled bun $*" >&2; exit 2 ;;
    esac ;;
  release-push.sh)
    case $1 in
      aws-provider-decision) printf 'action=%s\n' "$FIXTURE_ACTION" ;;
      legion-targets) jq -er '.legion[]' "$(dirname "$0")/../go-release-targets.json" ;;
      infra-targets) jq -er '.["envoy-infra"][]' "$(dirname "$0")/../envoy-infra-targets.json" ;;
      gather-assets) exec "$REAL_SCRIPTS/release-push.sh" "$@" ;;
      handed) "$REAL_SCRIPTS/release-push.sh" "$@" > /dev/null ;;
      no-credential) ;;
      extract-built) [[ $# = 2 && -f $2 ]] ;;
      *) exit 2 ;;
    esac ;;
  release-build-legion.sh)
    [ "$1" = build ]
    event consume legion "$2" "$VERSION" "$PI_ENVOY_VERSION" "$PI_LEGION_VERSION"
    event stamp legion "$2" "${LEGION_CONTRACT_ORDER:-}"
    mkdir -p assets out; echo "$2" > out/target; echo "legion $2" > "assets/legion-${2/\//-}.tar.gz" ;;
  release-smoke-legion.sh)
    event consume legion-smoke "$(<out/target)" "$VERSION" "$PI_ENVOY_VERSION" "$PI_LEGION_VERSION"
    event stamp legion-smoke "$(<out/target)" "${LEGION_CONTRACT_ORDER:-}" ;;
  release-codex-envoy-version.sh)
    event consume "$program" "$VERSION" ;;
  release-claude-envoy-check-packed.sh | release-codex-envoy-check-packed.sh)
    # The packed plugin's own checks, which read a build the fixture plugin does not have:
    # packages/legion-cli/packed.test.ts runs both scripts on real tarballs.
    [ "$#" = 0 ]
    event consume "$program" "$VERSION" ;;
  daemon-contract.sh)
    [ "$#" = 0 ]
    printf '%s\n' "$FIXTURE_DAEMON_CONTRACT" ;;
  release-pack-decision.sh)
    echo "${FIXTURE_PACK_DECISION:-changed}" ;;
  release-build-agent-secrets.sh)
    event consume agent-secrets "$TAG"
    mkdir -p agent-secrets-assets; echo agent-secrets > agent-secrets-assets/agent-secrets-amd64.tar.gz ;;
  release-build-envoy-infra.sh)
    event consume envoy-infra "$VERSION" "$1"
    mkdir -p assets out; echo "$1" > out/target; echo "plugin $1" > "assets/pulumi-resource-envoy-infra-v$VERSION-${1/\//-}.tar.gz"
    echo "cli $1" > "assets/envoy-infra-${1/\//-}.tar.gz" ;;
  release-smoke-envoy-infra.sh)
    command -v pulumi > /dev/null || { echo 'release-smoke-envoy-infra.sh: pulumi is not on PATH' >&2; exit 1; }
    event consume envoy-infra-smoke "$(<out/target)" "$VERSION" ;;
  go-third-party-notices.sh)
    [ "$#" -ge 2 ]
    printf 'notices of %s\n' "${*:2}" > "$1" ;;
  daemon-contract-order.sh)
    [[ $# = 2 && $1 = --stamp ]]
    git rev-parse --verify --quiet "$2^{commit}" > /dev/null
    event contract-stamp "$FIXTURE_JOB"
    echo v1:fixture ;;
  worker-image-check.sh)
    test -f packages/daemon/docker/tool-namespace-check.py
    test "$(<.fixture-revision)" = "$GITHUB_SHA"
    [[ $# == 1 && $1 == "$RUNNER_TEMP/worker.oci.tar" && -s $1 ]]
    event worker-probe "$1" ;;
  check-loadtest-image.sh)
    grep -Fxq -- "$1" "$RUNNER_TEMP/loaded-images"
    root=$(cd "$(dirname "$0")/../.." && pwd)
    event judge loadtest "$(<"$root/.fixture-revision")" "$1"
    [ "${FIXTURE_JUDGE_FAILURE:-}" != loadtest ] ;;
  archive.sh)
    [ -d "$1" ]
    event dist-archive "$(git rev-parse HEAD)" "$GITHUB_SHA" "$3"
    fixture=$(mktemp -d "$2/dist-layout.XXXXXXXX")
    printf '{"manifests":[{"digest":"%s"}]}\n' "$FIXTURE_DIGEST" > "$fixture/index.json"
    tar -C "$fixture" -cf "$2/dist.oci.tar" ./index.json
    printf '/opt/legion/bin/legion\n' > "$2/dist-files.txt" ;;
  repo-paths.sh)
    case $1 in
      worker_image) echo ghcr.io/example/project-worker ;;
      dist_image) echo ghcr.io/example/project-dist ;;
      envoy_image) echo example.invalid/listener ;;
      repository_url) echo "$GITHUB_SERVER_URL/$GITHUB_REPOSITORY" ;;
      *) exit 2 ;;
    esac ;;
  release-registry-image.sh)
    if [[ $1 == ghcr.io/example/project-dist:* ]]; then
      [[ -n $2 && $3 == "$FIXTURE_DIGEST" && $# -eq 3 ]]
      event dist-check "$1" "$2" "$GITHUB_SHA"
      if grep -Fxq "$(printf 'image\t%s' "$1")" "$EVENTS"; then
        printf 'digest=%s\nsigned=true\n' "$3"
      fi
    elif [[ ${FIXTURE_NATS_ATTESTED:-} == true && $1 == "ghcr.io/cybermonklabs/legion/ci:nats-hub-sha-$GITHUB_SHA" ]]; then
      [ "$2 $3 $4" = "release-envoy-infra.yaml $FIXTURE_DIGEST --allow-unsigned" ]
      event nats-check "$1"
      if grep -Fxq "$(printf 'image\t%s' "$1")" "$EVENTS"; then
        printf 'digest=%s\nsigned=false\n' "$3"
      fi
    fi ;;
  release-publish-index.sh)
    image=$1; shift
    archives=()
    for archive in "$@"; do
      if [[ $FIXTURE_REQUIRE_RECEIVER_ARCHIVES == true && $image == *-intake-receiver ]]; then
        tar -xOf "$archive" index.json > /dev/null
      fi
      archives+=("${archive##*/}")
    done
    event index-archives "$image" "${archives[@]}"
    event index "$image"
    printf 'digest=%s\nsigned=false\n' "$FIXTURE_DIGEST" ;;
  skopeo)
    if [ "$1 $2" = 'inspect --raw' ]; then
      case $3 in
        oci-archive:*) archive=${3#oci-archive:} ;;
        docker://*) archive=$RUNNER_TEMP/postgres-registry.tar; event inspect "$3" ;;
        *) exit 2 ;;
      esac
      digest=$(tar -xOf "$archive" ./index.json | jq -er '.manifests[0].digest')
      tar -xOf "$archive" "./blobs/sha256/${digest#sha256:}"
      exit
    fi
    if [[ $1 == copy && ${*: -1} == docker://*:nats-hub-sha-* ]]; then
      event nats-push-attempt "${*: -1}" "${@: -2:1}"
    fi
    [ "$1 $2 $3" = 'copy --all --preserve-digests' ]
    if [[ $4 == --dest-oci-accept-uncompressed-layers && $5 == --digestfile &&
      ${7:-} == "oci-archive:$RUNNER_TEMP/nats-hub-oci/nats-hub.oci.tar" && ${8:-} == oci:* ]]; then
      layout=${8#oci:}
      mkdir -p "$layout"
      tar -xf "${7#oci-archive:}" -C "$layout"
      jq -er '.manifests[0].digest' "$layout/index.json" > "$6"
      event nats-stage "$layout" "$(<"$6")"
      exit
    fi
    if [ "$4" = --digestfile ]; then
      tar -xOf "${6#oci-archive:}" --wildcards '*index.json' | jq -er '.manifests[0].digest' > "$5"
    else
      [[ $5 == docker://* ]]
      if [[ $5 == docker://*:postgres-fixture-sha-* ]]; then
        cp "${4#oci-archive:}" "$RUNNER_TEMP/postgres-registry.tar"
      elif [[ $4 == oci:* && $5 == docker://*:nats-hub-sha-* ]]; then
        jq -er '.manifests[0].digest' "${4#oci:}/index.json" > "$EVENTS.pushed"
      elif [[ $4 == oci-archive:* ]]; then
        tar -xOf "${4#oci-archive:}" --wildcards '*index.json' | jq -er '.manifests[0].digest' > "$EVENTS.pushed"
      fi
      event image "${5#docker://}"
    fi ;;
  docker)
    case "$1 $2 $3 $4" in
      'buildx imagetools create --tag') event image "$5" ;;
      'image save --output '*)
        grep -Fxq -- "$5" "$RUNNER_TEMP/loaded-images"
        printf receiver > "$4" ;;
      'run --rm '*)
        grep -Fxq -- "$3" "$RUNNER_TEMP/loaded-images"
        event judge receiver "$3" ;;
      'buildx imagetools inspect --raw') printf '{"annotations":{"org.opencontainers.image.revision":"%s"}}\n' "$GITHUB_SHA" ;;
      'buildx imagetools inspect --format')
        if [[ ${6:-} == *:nats-hub-sha-* && -n ${FIXTURE_NATS_READBACK_DIGEST:-} ]]; then
          printf '%s\n' "$FIXTURE_NATS_READBACK_DIGEST"
        else
          cat "$EVENTS.pushed"
        fi ;;
      *) exit 2 ;;
    esac ;;
  gh)
    case "$1 $2" in
      'release download')
        [[ $# = 7 && $3 == legion-cli-v* && $4 = --pattern && $6 = --dir ]]
        [ -f "$RELEASES/$3" ]
        mkdir -p "$7"
        if [ "$5" = SHA256SUMS ]; then
          printf '%s' "$FIXTURE_CLI_PUBLISHED_SUMS" > "$7/SHA256SUMS"
          event cli-sums "$3"
        else
          [ "$5" = "sjawhar-legion-cli-linux-*-${3#legion-cli-v}.tgz" ]
          for cpu in x64 arm64; do printf '%s\n' "$cpu" > "$7/sjawhar-legion-cli-linux-$cpu-${3#legion-cli-v}.tgz"; done
          event cli-image "$3"
        fi ;;
      "api repos/$GITHUB_REPOSITORY/git/refs")
        ref='' sha=''
        shift 2
        while [ "$#" -gt 0 ]; do
          case $1 in
            --method) [ "$2" = POST ]; shift 2 ;;
            -f)
              case $2 in ref=*) ref=${2#ref=} ;; sha=*) sha=${2#sha=} ;; *) exit 2 ;; esac
              shift 2 ;;
            *) exit 2 ;;
          esac
        done
        [[ $ref == refs/tags/* && $sha =~ ^[0-9a-f]{40}$ ]]
        if [ -e "$ORIGIN_GIT/$ref" ]; then echo 'gh: Reference already exists (HTTP 422)' >&2; exit 1; fi
        printf '%s\n' "$sha" > "$ORIGIN_GIT/$ref"
        printf '{"ref":"%s","object":{"type":"commit","sha":"%s"}}\n' "$ref" "$sha" ;;
      "api repos/$GITHUB_REPOSITORY/releases/tags/"*)
        tag=${2##*/}
        if [ ! -f "$RELEASES/$tag" ]; then echo 'gh: Not Found (HTTP 404)' >&2; exit 1; fi
        draft=false prerelease=false
        [ ! -e "$RELEASES/$tag.draft" ] || draft=true
        [ ! -e "$RELEASES/$tag.prerelease" ] || prerelease=true
        release=$(jq -nc --argjson draft "$draft" --argjson prerelease "$prerelease" \
          '{draft: $draft, prerelease: $prerelease, published_at: (now | todateiso8601), assets: []}')
        if [ "${3:-}" = --jq ]; then
          jq -r "$4" <<< "$release"
        else
          echo "$release"
        fi ;;
      'api graphql')
        query=''
        shift 2
        while [ "$#" -gt 0 ]; do
          [ "$1" = -f ] || exit 2
          case $2 in
            owner=*) [ "${2#owner=}" = "${GITHUB_REPOSITORY%%/*}" ] ;;
            name=*) [ "${2#name=}" = "${GITHUB_REPOSITORY#*/}" ] ;;
            query=*) query=${2#query=} ;;
            *) exit 2 ;;
          esac
          shift 2
        done
        lookup='(r[0-9]+): release\(tagName: "([^"]+)"\) \{ isDraft isPrerelease publishedAt \}'
        answer=''
        while [[ $query =~ $lookup ]]; do
          tag=${BASH_REMATCH[2]} release=null
          if [ -f "$RELEASES/$tag" ]; then
            draft=false prerelease=false
            [ ! -e "$RELEASES/$tag.draft" ] || draft=true
            [ ! -e "$RELEASES/$tag.prerelease" ] || prerelease=true
            release=$(jq -nc --argjson draft "$draft" --argjson prerelease "$prerelease" \
              '{isDraft: $draft, isPrerelease: $prerelease, publishedAt: (now | todateiso8601)}')
          fi
          answer+="${answer:+,}\"${BASH_REMATCH[1]}\":$release"
          query=${query#*"${BASH_REMATCH[0]}"}
        done
        [ -n "$answer" ] || exit 2
        printf '{"data":{"repository":{%s}}}\n' "$answer" ;;
      'attestation verify')
        if [[ $3 == oci://* ]]; then
          [[ ${FIXTURE_NATS_ATTESTED:-} == true && $3 == "oci://ghcr.io/cybermonklabs/legion/ci@$FIXTURE_DIGEST" ]]
        else
          # The call as given: the file's name and every option after it. The answer is the one the
          # case declares for that file (FIXTURE_CLI_VERIFIED, "*" for any other file); what gh does
          # with the options is not simulated.
          [ -f "$3" ]
          name=${3##*/}
          if [ "$name" = SHA256SUMS ]; then event cli-sums-attest "$name" "${@:4}"; else event cli-attest "$name" "${@:4}"; fi
          if ! jq -e --arg name "$name" 'if has($name) then .[$name] else .["*"] end' <<< "$FIXTURE_CLI_VERIFIED" > /dev/null; then
            echo "gh fake: the case declares no verified attestation of $name" >&2
            exit 1
          fi
        fi ;;
      *) event unanswered "${*//$'\n'/ }"; exit 2 ;;
    esac ;;
  bazel)
    name=${*: -1}
    name=${name#//bazel/images/}
    name=${name%%:*}
    case $1 in
      test | build) ;;
      info) printf '%s/bazel-out\n' "$PWD" ;;
      cquery)
        mkdir -p "bazel-out/$name"
        digest=$FIXTURE_DIGEST
        if [[ $name == postgres ]]; then
          digest=$FIXTURE_POSTGRES_DIGEST
          mkdir -p "bazel-out/$name/blobs/sha256"
          printf '%s' "$FIXTURE_POSTGRES_INDEX" > "bazel-out/$name/blobs/sha256/${digest#sha256:}"
        fi
        printf '{"manifests":[{"digest":"%s"}]}\n' "$digest" > "bazel-out/$name/index.json"
        printf '%s\n' "$name" ;;
      *) exit 2 ;;
    esac ;;
  npm)
    [[ "$*" == 'view --json --prefer-online '* ]]
    event npm-view "${4:-}"
    echo '"1.0.0"' ;;
  go)
    if [[ $* == '-C tools build '* ]]; then
      # The release tool, built for the GOOS and GOARCH the step sets (the runner's own where it
      # sets neither), which its ship check records.
      [[ $# = 8 && $4 = -trimpath && $5 = -buildvcs=false && $6 = -o && -f tools/go.mod &&
        $8 = ./legion-cli-release/cmd/legion-cli-release && $CGO_ENABLED = 0 && $GOWORK = off ]]
      printf '#!/usr/bin/env bash\nexport FIXTURE_TOOL_TARGET=%q\nexec %q "$@"\n' \
        "${GOOS:+$GOOS/${GOARCH:-}}" "${0%/*}/../programs/legion-cli-release" > "$7"
      chmod +x "$7"
      exit
    fi
    if [[ $* == *' ./cmd/dispatch-grant '* ]]; then
      if [[ $* == *' -listeners '* ]]; then printf listeners; else printf dispatch; fi > "${*: -1}"
      exit
    fi
    if [[ $1 = build && $* == *' -o '* && ${*: -1} == ./cmd/* ]]; then
      # A main package: an executable that answers every command, holding its link flags, which
      # `go version -m` prints back as go does.
      out='' flags=''
      while [ "$#" -gt 1 ]; do
        case $1 in -o) out=$2; shift ;; -ldflags) flags=$2; shift ;; esac
        shift
      done
      printf '#!/bin/sh\n# build -ldflags=%s\nexit 0\n' "$flags" > "$out"
      chmod +x "$out"
      exit
    fi
    if [[ $# = 3 && $1 = version && $2 = -m ]]; then
      printf '%s: go-fixture\n' "$3"; sed -n 's/^# /\t/p' "$3"
      exit
    fi
    if [[ $* == *TestIntakeImageInventory* ]]; then
      for path in go.mod go.sum intake_inventory_test.go internal/testimage; do [ -e "$2/$path" ]; done
      [ -s "${*: -1}" ]
      event judge intake "$(<.fixture-revision)"
      [ "${FIXTURE_JUDGE_FAILURE:-}" != intake ]
      exit
    fi
    case " $* " in
      *' -deps '*) printf '%s/fixture-dependency/%s-%s\n' "$PWD" "$GOOS" "$GOARCH" ;;
      *' -m '*) printf '%s/packages/envoy/infra/go.mod\n' "$PWD" ;;
      *' env GOWORK '*) printf '%s/go.work\n' "$PWD" ;;
      *) exit 2 ;;
    esac ;;
  build.sh)
    action=$1 name=pulumi-resource-$FIXTURE_PROVIDER_NAME; shift
    if [ "$action" = identity ]; then printf 'version=%s\nidentity=%s\n' "${FIXTURE_PROVIDER_NAME#aws-v}" "$FIXTURE_IDENTITY"; exit 0; fi
    event provider "$action"
    declare -A option=()
    while [ "$#" -gt 0 ]; do option[$1]=$2; shift 2; done
    [ "$action" = prepare ] || [ -s "${option[--source-archive]}" ]
    [ "$action" = verify ] || mkdir -p "${option[--output-dir]}"
    case $action in
      prepare) echo source > "${option[--output-dir]}/$name-source.tar.gz" ;;
      build)
        target=${option[--target]/\//-}; mkdir -p "${option[--work-dir]}/records"
        echo binary > "${option[--output-dir]}/$name-$target.tar.gz"
        printf '{"target":"%s"}\n' "$target" > "${option[--work-dir]}/records/$target.json" ;;
      verify) [ -s "${option[--archive]}" ]; [ "$FIXTURE_SCHEMA" = same ] ;;
      record)
        [ -s "${option[--records]}/linux-amd64.json" ]
        printf '{"identity":"%s"}\n' "$FIXTURE_RECORDED" > "${option[--output-dir]}/$name-build.json" ;;
      *) exit 2 ;;
    esac ;;
  *) exit 2 ;;
esac
'''


class ReleaseFixtures:
    def __init__(self, root):
        self.root = root
        self.root.mkdir()
        self.history = root / "history"
        subprocess.run(["git", "init", "-q", "-b", "main", str(self.history)], check=True)
        self.git("config", "user.name", "Release Fixture")
        self.git("config", "user.email", "fixture@example.invalid")
        self.git("config", "commit.gpgsign", "false")
        self.git("config", "gc.auto", "0")
        source = self.history / "packages/pi-envoy/source"
        source.parent.mkdir(parents=True)
        self.shas = []
        for index in range(8):
            source.write_text(f"source {index}\n")
            self.git("add", ".")
            self.git("commit", "-qm", f"fix: source {index}")
            self.shas.append(self.git("rev-parse", "HEAD"))
        self.seed = root / "seed"
        scripts = self.seed / "repo/.github/scripts"
        provider = self.seed / "repo/packages/envoy/infra/aws-provider"
        for directory in (scripts, provider, self.seed / "bin", self.seed / "programs", self.seed / "host"):
            directory.mkdir(parents=True)
        dist_archive = self.seed / "repo/bazel/images/legion-dist/archive.sh"
        dist_archive.parent.mkdir(parents=True)
        (self.seed / "repo/scripts").mkdir()
        # The fakes: scripts of the checkout a simulated step calls, programs every step finds on
        # PATH, and programs a step finds only where an earlier step of its job installs them (Bun
        # through oven-sh/setup-bun, the release tool through its `go build`).
        for path in [scripts / f"release-{name}.sh" for name in (
            "plan", "create", "publish-npm", "push", "build-legion", "smoke-legion", "codex-envoy-version", "claude-envoy-check-packed",
            "codex-envoy-check-packed", "build-agent-secrets", "build-envoy-infra", "smoke-envoy-infra", "publish-index",
            "registry-image", "npm-package-exists", "pack-decision", "check-daemon-rollback", "rollback-target",
        )] + [scripts / "repo-paths.sh", scripts / "check-loadtest-image.sh", scripts / "worker-image-check.sh", provider / "build.sh",
              dist_archive, *(self.seed / "repo/scripts" / name for name in (
                  "daemon-contract-order.sh", "daemon-contract.sh", "go-third-party-notices.sh"))] + [
            self.seed / "bin" / name for name in ("go", "docker", "skopeo", "gh", "npm", "bazel")
        ] + [self.seed / "programs" / name for name in ("bun", "legion-cli-release")]:
            path.write_text(FIXTURE_PROGRAM)
            path.chmod(0o755)
        for name in HOST_TOOLS:
            if found := shutil.which(name):
                (self.seed / "host" / name).symlink_to(found)
        for name in ("release-bump.sh", "release-current-source.sh", "release-plan-envoy-infra.sh", "release-resolve-version.sh",
                     "release-version-args.jq",
                     "release-pi-envoy-version.sh", "release-pi-legion-version.sh", "release-claude-envoy-version.sh",
                     "release-pi-dispatch-manifest.sh", "release-cipher-manifest.sh", "release-dispatch-host-manifest.sh",
                     "release-pi-envoy-extensions.sh", "release-pi-envoy-manifest-repository.sh",
                     "release-pi-legion-extensions.sh", "release-pi-legion-manifest-repository.sh",
                     "release-claude-envoy-manifest-repository.sh", "release-check-packed-repository.sh"):
            shutil.copy(SCRIPTS / name, scripts)
        for name in ("envoy-infra-targets.json", "go-release-targets.json", "release-version-args.json"):
            shutil.copy(SCRIPTS.parent / name, scripts.parent)
        cli_package = self.seed / "repo/packages/legion-cli"
        cli_package.mkdir()
        shutil.copy(SCRIPTS.parent.parent / "packages/legion-cli/launcher.js", cli_package)
        (provider / "pins.json").write_text(json.dumps({"version": PROVIDER_VERSION, "goVersion": "1.25.5"}))
        (provider.parent / "go.mod").touch()
        (self.seed / "repo/go.work").touch()
        (self.seed / "repo/.omp-pin").write_text("omp@1.2.3\n")
        # Each plugin's committed manifest holds no release version: the job's version step writes it.
        for path, package in (
            ("packages/pi-envoy", "pi-envoy"), ("packages/pi-legion", "pi-legion"), ("plugins/pi-dispatch", "pi-dispatch"),
            ("packages/claude-envoy", "claude-envoy"), ("packages/claude-envoy/codex", "codex-envoy"),
            ("packages/claude-envoy/.claude-plugin", "claude-envoy"), ("packages/claude-envoy/.omp-plugin", "claude-envoy"),
            ("packages/claude-envoy/codex/.codex-plugin", "codex-envoy"),
            ("plugins/pi-cipher", "pi-cipher"), ("plugins/claude-code-cipher", "claude-code-cipher"),
            ("plugins/claude-code-cipher/.claude-plugin", "claude-code-cipher"), ("plugins/codex-cipher", "codex-cipher"),
            ("plugins/codex-cipher/.codex-plugin", "codex-cipher"), ("packages/claude-code-dispatch", "claude-code-dispatch"),
            ("packages/claude-code-dispatch/.claude-plugin", "claude-code-dispatch"), ("plugins/codex-dispatch", "codex-dispatch"),
            ("plugins/codex-dispatch/.codex-plugin", "codex-dispatch"),
        ):
            manifest = "plugin.json" if Path(path).name.startswith(".") else "package.json"
            (self.seed / "repo" / path).mkdir(parents=True, exist_ok=True)
            (self.seed / "repo" / path / manifest).write_text(json.dumps({"name": f"@sjawhar/{package}", "version": "0.0.0"}))
        (self.seed / "repo/.bun-version").write_text(BUN_VERSION + "\n")
        (self.seed / "repo/package.json").write_text(json.dumps({"name": "legion", "private": True}))
        (self.seed / "repo/bun.lock").write_text("{}\n")
        repo = self.seed / "repo"
        for path in (
            ".bazelversion", ".github/ci-tools.yaml", "bazel/images/postgres/BUILD.bazel", "packages/pi-envoy/source",
            "bazel/images/legion-dist/BUILD.bazel", "tools/go.mod", "tools/go.sum",
            "packages/daemon/go.mod", "packages/daemon/docker/worker.Dockerfile", "packages/envoy/go.mod",
            "packages/envoy/go.sum", "packages/envoy/intake_inventory_test.go", "packages/envoy/internal/testimage/fixture.go",
            "packages/envoy/docker/Dockerfile", "packages/envoy/docker/merge-window.Dockerfile",
            "packages/envoy/docker/merge-proofs.Dockerfile",
            "packages/envoy/docker/intake-receiver.Dockerfile",
            "packages/envoy/docker/loadtest.Dockerfile",
        ):
            target = repo / path
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_text("fixture\n")
        # The functions of .github/scripts/ci-tools.sh that simulated steps call, with no network and
        # no digest: a fetch writes a tarball of the row's tool, a stand-in that answers nothing, and
        # a verification takes the bytes as the pinned ones.
        (scripts / "ci-tools.sh").write_text('''ci_tools_field() {
  [ "$2" = primary ] || return 2
  printf 'https://fixture.invalid/%s.tar.gz\\n' "$1"
}
ci_tools_source_name() { printf '%s-of-%s\\n' "$2" "$1"; }
ci_tools_fetch() {
  local root member stage
  root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
  [ -s "$root/.github/ci-tools.yaml" ]
  case $1 in
    crane | crane-aarch64) member=crane ;;
    changie | changie-aarch64) member=changie ;;
    pulumi-cli) member=pulumi/pulumi ;;
    *) return 2 ;;
  esac
  stage=$(mktemp -d "$RUNNER_TEMP/ci-tools.XXXXXXXX")
  mkdir -p "$stage/$(dirname "$member")"
  printf '#!/bin/sh\\nexit 2\\n' > "$stage/$member"
  chmod +x "$stage/$member"
  tar -czf "$2" -C "$stage" "${member%%/*}"
  rm -r -- "$stage"
}
ci_tools_fetch_fallback() { return 2; }
ci_tools_verify() { [ "$#" = 3 ] && [ -x "$2" ]; }
''')
        # Each local action a workflow uses, as committed.
        for workflow in WORKFLOWS.glob("*.yaml"):
            for name in re.findall(r"\./\.github/actions/([a-z0-9-]+)", workflow.read_text()):
                action = repo / ".github/actions" / name
                action.mkdir(parents=True, exist_ok=True)
                shutil.copy(SCRIPTS.parent / "actions" / name / "action.yml", action)
        probe = repo / "packages/daemon/docker/tool-namespace-check.py"
        probe.parent.mkdir(parents=True, exist_ok=True)
        probe.touch()
        self.files = tuple(sorted(str(path.relative_to(repo)) for path in repo.rglob("*") if path.is_file()))
        self.jobs = {}
        self.guards = {}

    def git(self, *args):
        return subprocess.check_output(["git", "-C", str(self.history), *args], text=True).strip()

    def checkout(self, target, origin, sha):
        git_dir = target / ".git"
        shutil.copytree(self.history / ".git", git_dir, ignore=shutil.ignore_patterns("objects", "logs", "hooks", "COMMIT_EDITMSG"))
        (git_dir / "objects/info").mkdir(parents=True)
        (git_dir / "objects/info/alternates").write_text(str(self.history / ".git/objects") + "\n")
        (git_dir / "HEAD").write_text(sha + "\n")
        (git_dir / "refs/remotes/origin").mkdir(parents=True, exist_ok=True)
        (git_dir / "refs/remotes/origin/main").write_text((origin / "refs/heads/main").read_text())
        with (git_dir / "config").open("a") as config:
            config.write(f'\n[remote "origin"]\n\turl = {origin}\n\tfetch = +refs/heads/*:refs/remotes/origin/*\n')


class ReleaseWorld:
    def __init__(self, root, fixtures):
        self.root = root.resolve()
        self.root.mkdir(parents=True)
        self.fixtures = fixtures
        self.seed = fixtures.seed
        self.origin = self.root / "origin.git"
        shutil.copytree(fixtures.history / ".git", self.origin, ignore=shutil.ignore_patterns("objects", "logs", "hooks", "index", "COMMIT_EDITMSG"))
        (self.origin / "objects/info").mkdir(parents=True)
        (self.origin / "objects/info/alternates").write_text(str(fixtures.history / ".git/objects") + "\n")
        with (self.origin / "config").open("a") as config:
            config.write("\n[core]\n\tbare = true\n")
        (self.origin / "refs/tags").mkdir(exist_ok=True)
        self.releases = self.root / "releases"
        self.releases.mkdir()
        self.base_sha = fixtures.shas[0]
        self.index = 1
        self.source_sha = fixtures.shas[self.index]
        self.main(self.source_sha)
        self.tag(PROVIDER_TAG, self.base_sha)
        self.set_release(PROVIDER_TAG)
        self.missing = {}
        self.cli = None
        self.cli_platform_npm = cli_packages()

    def state(self):
        return {str(path.relative_to(self.root)): path.read_text()
                for base in (self.origin / "refs", self.releases) for path in base.rglob("*") if path.is_file()}

    def relevant_state(self, text):
        prefixes = tuple(prefix for prefix in (*(row[0] for row in FAMILIES.values()), "envoy-infra-aws-v") if prefix in text)
        return {path: value for path, value in self.state().items()
                if path.endswith("refs/heads/main") or Path(path).name.startswith(prefixes)}

    def replay_state(self, changed, removed):
        for path, value in changed.items():
            target = self.root / path
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_text(value)
        for path in removed:
            (self.root / path).unlink(missing_ok=True)

    def main(self, sha):
        (self.origin / "refs/heads/main").write_text(sha + "\n")

    def commit(self, subject="", branch="main"):
        self.index += 1
        sha = self.fixtures.shas[self.index]
        (self.origin / f"refs/heads/{branch}").write_text(sha + "\n")
        return sha

    def tag(self, name, sha):
        path = self.origin / "refs/tags" / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(sha + "\n")

    def delete_tag(self, name):
        (self.origin / "refs/tags" / name).unlink(missing_ok=True)

    def tag_commit(self, name):
        path = self.origin / "refs/tags" / name
        return path.read_text().strip() if path.exists() else None

    def set_release(self, tag, *, draft=False, prerelease=False):
        (self.releases / tag).touch()
        for suffix, enabled in (("draft", draft), ("prerelease", prerelease)):
            path = self.releases / f"{tag}.{suffix}"
            if enabled:
                path.touch()
            else:
                path.unlink(missing_ok=True)


def expected_effects(sha):
    return {
        "legion_cli": [*(("npm", package, CLI_FAMILY[1]) for package in cli_packages()),
                       ("release", "legion-cli-v88.9.10")],
        "pi_envoy": [("npm", "@sjawhar/pi-envoy", "33.4.5"), ("release", "pi-envoy-v33.4.5")],
        "pi_legion": [("npm", "@sjawhar/pi-legion", "44.5.6"), ("release", "pi-legion-v44.5.6")],
        "pi_dispatch": [("npm", "@sjawhar/pi-dispatch", "77.8.9"), ("release", "pi-dispatch-v77.8.9")],
        "pi_cipher": [("npm", "@sjawhar/pi-cipher", "88.9.0"), ("release", "pi-cipher-v88.9.0")],
        "claude_code_cipher": [("npm", "@sjawhar/claude-code-cipher", "89.0.1"), ("release", "claude-code-cipher-v89.0.1")],
        "codex_cipher": [("npm", "@sjawhar/codex-cipher", "90.1.2"), ("release", "codex-cipher-v90.1.2")],
        "claude_code_dispatch": [("npm", "@sjawhar/claude-code-dispatch", "91.2.3"), ("release", "claude-code-dispatch-v91.2.3")],
        "codex_dispatch": [("npm", "@sjawhar/codex-dispatch", "92.3.4"), ("release", "codex-dispatch-v92.3.4")],
        "claude_npm": [("npm", "@sjawhar/claude-envoy", "55.6.7")],
        "codex_npm": [("npm", "@sjawhar/codex-envoy", "56.7.8")],
        "claude_release": [("release", "claude-envoy-v55.6.7")],
        "codex_release": [("release", "codex-envoy-v56.7.8")],
        "worker": [("image", f"{WORKER_IMAGE}:sha-{sha[:12]}")],
        "worker_version": [("image", f"{WORKER_IMAGE}:11.2.3")],
        "legion_release": [("release", "legion-v11.2.3")],
        "dist": [("image", f"{DIST_IMAGE}:11.2.3")],
        "listener": [(kind, f"{LISTENER_IMAGE}{part}{commit}") for part in ("", "-merge-window", "-intake-receiver", "-merge-proofs")
                     for kind, commit in (("index", ""), ("image", f":{sha}"))],
        "listener_version": [("image", f"{LISTENER_IMAGE}:22.3.4"), ("release", "legion-envoy-v22.3.4")],
        "infra": [("release", "envoy-infra-v66.7.8")],
        "nats": [("image", f"ghcr.io/cybermonklabs/legion/ci:nats-hub-sha-{sha}")],
        "postgres": [("image", f"ghcr.io/cybermonklabs/legion/ci:postgres-fixture-sha-{sha}")],
        "provider": [("release", PROVIDER_TAG)],
    }


class WorkflowRun:
    require_receiver_archives = False

    def __init__(self, name, world, workflow_name="release.yaml", *, sha="", skipped=(), deferred=(), superseded=(),
                 unplanned=(), answers=None, failures=(), event="push", ref="refs/heads/main", cancel_after=None,
                 plant=None, action="", schema="same", recorded=PROVIDER_IDENTITY, real_plan=False,
                 on_before_job=None, on_after_job=None, on_before_step=None, versions=None, source_commit="",
                 judge_failure="", unnoted=(), pack_decision="changed", workflow_ref="", rollback_refused=False,
                 rollback_target="", images="all", missing_npm="", cli_previous=None, draft=False, cli_verified=None,
                 call_inputs=None, seed_artifacts=None):
        self.name, self.world = name, world
        self.sha = sha or world.source_sha
        self.failures = set(failures)
        self.plant = plant or {}
        self.event, self.ref, self.cancel_after, self.cancelled = event, ref, cancel_after, False
        self.draft = draft
        self.on_before_job, self.on_after_job = on_before_job or {}, on_after_job or {}
        self.on_before_step = on_before_step or {}
        self.inputs = {"source_commit": source_commit, "request_id": "", "rollback_target": rollback_target, "images": images} if event == "workflow_dispatch" else {}
        self.inputs.update(call_inputs or {})
        self.root = world.root / f"run-{name}"
        self.root.mkdir()
        self.events, self.planned = self.root / "events", self.root / "events.plans"
        self.events.touch()
        self.planned.touch()
        self.artifacts, self.saved_calls, self.job_results = dict(seed_artifacts or {}), {}, {}
        rows = []
        families = FAMILIES | {"legion_cli": CLI_FAMILY}
        for family, (prefix, version, previous, _, has_npm) in families.items():
            if family in unplanned:
                continue
            version = (versions or {}).get(family, version)
            is_sup = family in superseded
            is_skip = is_sup or family in skipped
            resolved = "" if is_sup else previous if is_skip else version if has_npm else ""
            if family == "legion_cli" and cli_previous is not None:
                resolved = cli_previous
            rows.append("|".join((prefix, "" if is_skip else version, previous, string(is_skip), string(is_sup),
                                  resolved, string(family in unnoted))))
        replies = {families[family][0] + families[family][1]: (0, "state=deferred") for family in deferred} | (answers or {})
        self.base = {key: value for key, value in os.environ.items()
                     if not re.match(r"(GIT|GH|GITHUB|OMP|PI|JJ|LEGION|SSH|ACTIONS|DEPLOY)_", key)} | {
            # Steps find the fakes, then the host's tools by name (HOST_TOOLS), then what earlier steps
            # of their job put on GITHUB_PATH: nothing else the host holds.
            "PATH": f"{world.seed / 'bin'}:{world.seed / 'host'}", "EVENTS": str(self.events),
            "ORIGIN_GIT": str(world.origin), "RELEASES": str(world.releases), "FIXTURE_PLANS": "\n".join(rows),
            "FIXTURE_ANSWERS": "\n".join(f"{tag}|{status}|{answer}" for tag, (status, answer) in replies.items()),
            "FIXTURE_DIGEST": IMAGE_DIGEST, "FIXTURE_ACTION": action, "FIXTURE_SCHEMA": schema,
            "FIXTURE_POSTGRES_INDEX": POSTGRES_INDEX, "FIXTURE_POSTGRES_DIGEST": POSTGRES_DIGEST,
            "FIXTURE_RECORDED": recorded, "FIXTURE_IDENTITY": PROVIDER_IDENTITY,
            "FIXTURE_PROVIDER_NAME": f"aws-v{PROVIDER_VERSION}", "REAL_PLAN": string(real_plan), "REAL_SCRIPTS": str(SCRIPTS),
            "FIXTURE_ROLLBACK_REFUSED": string(rollback_refused),
            "FIXTURE_MISSING_NPM": missing_npm,
            "FIXTURE_CLI_PUBLISHED_SUMS": CLI_PUBLISHED_SUMS,
            "FIXTURE_CLI_VERIFIED": json.dumps(cli_verified or {"*": True}),
            "FIXTURE_DAEMON_CONTRACT": str(DAEMON_CONTRACT),
            "FIXTURE_JUDGE_FAILURE": judge_failure, "FIXTURE_PACK_DECISION": pack_decision,
            "FIXTURE_REQUIRE_RECEIVER_ARCHIVES": string(self.require_receiver_archives),
            "GITHUB_SHA": self.sha, "GITHUB_EVENT_NAME": event, "GITHUB_REF": ref,
            "GITHUB_REPOSITORY": GITHUB_REPOSITORY, "GITHUB_SERVER_URL": GITHUB_SERVER,
            "GITHUB_WORKFLOW_REF": workflow_ref or f"example/project/.github/workflows/{workflow_name}@{ref}",
            "GITHUB_WORKFLOW_SHA": self.sha,
            "GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_NOSYSTEM": "1",
        }
        if binary := os.environ.get("LEGION_CLI_RELEASE_TEST_BINARY"):
            # Bazel gives a runfiles path (rlocationpath); a direct run may give any path.
            runfiles = os.environ.get("TEST_SRCDIR")
            self.base["REAL_LEGION_CLI_RELEASE"] = str((Path(runfiles) / binary) if runfiles else Path(binary).resolve())
        self.results = self.run_document(workflow_name, self.inputs, "")

    def ledger(self, *kinds):
        rows = [tuple(line.split("\t")) for line in self.events.read_text().splitlines()]
        return [row for row in rows if not kinds or row[0] in kinds]

    def record(self, *row):
        with self.events.open("a") as stream:
            stream.write("\t".join(row) + "\n")

    def context(self, scoped, document, job, results, inputs, secrets):
        needs = job.get("needs", [])
        ctx = {"needs": {name: results[name] for name in ([needs] if isinstance(needs, str) else needs)},
               "steps": {}, "inputs": inputs, "env": {}, "runner": {"temp": str(self.root / scoped.replace("/", "__") / "temp")},
               "github": {"event_name": self.event, "ref": self.ref, "sha": self.sha, "token": "fixture-token",
                          "repository": "example/project", "actor": "fixture", "event": {"pull_request": {"draft": self.draft}},
                          "workflow_ref": self.base["GITHUB_WORKFLOW_REF"], "workflow_sha": self.sha},
               "matrix": {},
               "secrets": dict(secrets)}
        for key, value in document.get("env", {}).items():
            ctx["env"][key] = env_value(rendered(value, ctx))
        return ctx

    @staticmethod
    def ancestors_succeeded(document, results, name):
        needs = document["jobs"][name].get("needs", [])
        return all(results[need]["result"] == "success" and WorkflowRun.ancestors_succeeded(document, results, need)
                   for need in ([needs] if isinstance(needs, str) else needs))

    def met(self, item, ctx, successful):
        successful = successful and not self.cancelled
        status, value = eval_expr(item.get("if", "success()"), ctx, successful, self.cancelled)
        return truthy(value) and (status or successful)

    def run_document(self, workflow, inputs, prefix, caller=None):
        """Runs the workflow's jobs. A called workflow gets its caller's grant: the secrets the call
        passes, and the permissions and cache-mode its jobs may hold at most (GitHub's rules for a
        reusable workflow, in called_permissions and called_cache_mode)."""
        document = load_workflow(workflow)
        refuse_unmodeled(workflow, document)
        secrets = FIXTURE_SECRETS if caller is None else caller["secrets"]
        results = {}
        for job_id, job in document["jobs"].items():
            scoped = prefix + job_id
            ctx = self.context(scoped, document, job, results, inputs, secrets)
            ctx["workflow_file"] = workflow
            permissions = job.get("permissions", document.get("permissions"))
            cache_mode = job.get("cache-mode", document.get("cache-mode"))
            if caller is not None:
                permissions = called_permissions(permissions, caller["permissions"], f"{workflow} job {job_id}")
                cache_mode = called_cache_mode(cache_mode, caller["cache-mode"], f"{workflow} job {job_id}")
            if not self.met(job, ctx, self.ancestors_succeeded(document, results, job_id)):
                result = {"result": "skipped", "outputs": {}}
            elif scoped in self.failures or job_id in self.failures:
                result = {"result": "failure", "outputs": {}}
            else:
                for key, value in job.get("env", {}).items():
                    ctx["env"][key] = env_value(rendered(value, ctx))
                if scoped in self.on_before_job:
                    self.on_before_job[scoped](self)
                if "uses" in job:
                    called_name = Path(job["uses"]).name
                    called = load_workflow(called_name)
                    definition = workflow_on(called).get("workflow_call") or {}
                    call_inputs = {key: value.get("default", "") for key, value in (definition.get("inputs") or {}).items()}
                    call_inputs |= {key: rendered(value, ctx) for key, value in (job.get("with") or {}).items()}
                    passed = job.get("secrets") or {}
                    if passed == "inherit":
                        call_secrets = dict(ctx["secrets"])
                    else:
                        call_secrets = {key: rendered(value, ctx) for key, value in passed.items()}
                        declared = definition.get("secrets") or {}
                        undeclared = set(call_secrets) - set(declared)
                        if undeclared:
                            raise AssertionError(f"{scoped}: passes secrets {sorted(undeclared)} that {called_name} does not declare; GitHub refuses the run")
                        omitted = sorted(name for name, spec in declared.items() if (spec or {}).get("required") and name not in call_secrets)
                        if omitted:
                            raise AssertionError(f"{scoped}: omits the secrets {omitted} that {called_name} requires; GitHub refuses the run")
                    call = {"secrets": call_secrets, "permissions": permissions, "cache-mode": cache_mode}
                    self.saved_calls[scoped] = (called_name, copy.deepcopy(call_inputs), call)
                    sub_results = self.run_document(called_name, call_inputs, scoped + "/", call)
                    outputs = {key: string(rendered(value["value"], {"jobs": sub_results}))
                               for key, value in (definition.get("outputs") or {}).items()}
                    statuses = {value["result"] for value in sub_results.values()}
                    result = {"result": "failure" if "failure" in statuses else "success", "outputs": outputs}
                else:
                    writes = permissions is None or permissions == "write-all" or (
                        isinstance(permissions, dict) and "write" in permissions.values())
                    if self.event == "workflow_dispatch" and writes:
                        self.record("exposed", scoped, "write token")
                    if self.event == "workflow_dispatch" and cache_mode not in ("read", "none"):
                        self.record("exposed", scoped, "writable cache")
                    kind = "publisher" if writes else "control" if job_id in ("plan_releases", "targets", "image_source", "ref") else "build"
                    legs = matrix_legs(f"{workflow} job {job_id}", job.get("strategy"), ctx)
                    outcomes = []
                    for index, matrix in enumerate(legs):
                        leg = f"{scoped}.{index}" if index else scoped
                        if matrix is not None:
                            env, ctx = ctx["env"], self.context(leg, document, job, results, inputs, secrets)
                            ctx |= {"env": env, "matrix": matrix, "strategy": {"job-index": index},
                                    "workflow_file": workflow}
                        outcomes.append(self.run_steps(leg, job_id, job, ctx, kind))
                    result = {"result": "failure" if "failure" in outcomes else "success",
                              "outputs": {key: string(rendered(value, ctx)) for key, value in (job.get("outputs") or {}).items()}}
                if scoped in self.on_after_job:
                    self.on_after_job[scoped](self)
            results[job_id] = result
            self.job_results[scoped] = result
            if scoped == self.cancel_after or job_id == self.cancel_after:
                self.cancelled = True
        return results

    def rerun_call(self, scoped):
        self.failures.clear()
        name, inputs, call = self.saved_calls[scoped]
        return self.run_document(name, inputs, scoped + "_rerun/", call)

    def normalized(self, value):
        text = json.dumps(value, sort_keys=True)
        for path, marker in ((self.root, "<run>"), (self.world.root, "<world>"), (self.world.seed, "<seed>")):
            text = text.replace(str(path), marker)
        return text

    def restore(self, value):
        return json.loads(value.replace("<run>", str(self.root)).replace("<world>", str(self.world.root)).replace("<seed>", str(self.world.seed)))

    def output_files(self, safe):
        paths = [*self.root.glob("events.*.md"), self.root / f"{safe}.summary"]
        return {path.name: path.read_text() for path in paths if path.is_file()}

    def run_steps(self, scoped, job_id, job, ctx, kind):
        safe = scoped.replace("/", "__")
        job_text = json.dumps(job)
        readers = {"FIXTURE_PLANS": ("release-plan", "release-rollback-target"), "FIXTURE_ANSWERS": ("--reserve",),
                   "FIXTURE_ACTION": ("aws-provider-decision",), "FIXTURE_SCHEMA": ("build.sh verify",),
                   "FIXTURE_RECORDED": ("build.sh record",), "FIXTURE_PACK_DECISION": ("release-pack-decision",),
                   "FIXTURE_CLI_VERIFIED": ("attestation verify", "legion-cli-release image-assets"),
                   "FIXTURE_JUDGE_FAILURE": ("TestIntakeImageInventory", "check-loadtest-image"),
                   "FIXTURE_REQUIRE_RECEIVER_ARCHIVES": ("release-publish-index.sh",)}
        fixture_values = {key: value for key, value in self.base.items() if key.startswith("FIXTURE_")
                          and (key not in readers or any(reader in job_text for reader in readers[key]))}
        visible = {key: value for key, value in ctx.items() if key not in ("needs", "inputs")}
        read = expression_values({key: value for key, value in job.items() if key not in ("if", "env", "outputs")}, ctx)
        downloads = {}
        for step in job["steps"]:
            uses = step.get("uses", "")
            if uses.startswith("actions/download-artifact@"):
                options = {key: rendered(value, ctx) for key, value in (step.get("with") or {}).items()}
                pattern = options.get("name", options.get("pattern", options.get("artifact")))
                for name, files in self.artifacts.items():
                    if fnmatch.fnmatchcase(name, pattern):
                        downloads[name] = self.plant.get(name, dict)(files)
        state = self.world.relevant_state(job_text + json.dumps(ctx)) if kind == "publisher" else {}
        stateful_plan = self.base["REAL_PLAN"] == "true" and job_id in ("plan_releases", "reserve_releases")
        step_keys = [step.get("id", step.get("name", f"#{index}")) for index, step in enumerate(job["steps"])]
        targeted_failure = any(f"{name}:{key}" in self.failures for name in (scoped, job_id) for key in step_keys)
        step_hook = any(f"{scoped}:{key}" in self.on_before_step for key in step_keys)
        cacheable = not stateful_plan and not targeted_failure and not step_hook
        cache_key = self.normalized((scoped, job, visible, read, self.cancelled, fixture_values, state,
                                     self.world.missing, self.world.cli, self.world.cli_platform_npm, {
            name: {path: hashlib.sha256(data).hexdigest() for path, data in files.items()} for name, files in downloads.items()
        }))
        if cacheable and cache_key in self.world.fixtures.jobs:
            outcome, steps, artifacts, events, planned, outputs, changed, removed = self.world.fixtures.jobs[cache_key]
            ctx["steps"] = self.restore(steps)
            self.artifacts.update(copy.deepcopy(artifacts))
            for row in self.restore(events):
                self.record(*row)
            with self.planned.open("a") as stream:
                stream.write(self.restore(planned))
            for name, value in self.restore(outputs).items():
                (self.root / name).write_text(value)
            self.world.replay_state(changed, removed)
            return outcome
        previous_artifacts = self.artifacts.copy()
        previous_events = len(self.ledger())
        previous_planned = len(self.planned.read_text())
        previous_outputs = self.output_files(safe)
        previous_state = self.world.state() if kind == "publisher" else {}
        repo, temp = self.root / safe / "repo", Path(ctx["runner"]["temp"])
        repo.mkdir(parents=True)
        temp.mkdir(parents=True)
        failed = False
        self.job_path = []
        for index, step in enumerate(job["steps"]):
            key = step.get("id", step.get("name", f"#{index}"))
            if f"{scoped}:{key}" in self.on_before_step:
                self.on_before_step[f"{scoped}:{key}"](self)
            outcome, outputs = "skipped", {}
            template_error = env_template_error(step, ctx)
            if template_error:
                self.record("template-error", scoped, key, template_error)
                outcome, failed = "failure", True
            elif self.met(step, ctx, not failed):
                done = f"{scoped}:{key}" not in self.failures and f"{job_id}:{key}" not in self.failures
                if done:
                    done, outputs = self.run_step(scoped, job_id, key, step, job, ctx, kind, repo, temp)
                outcome = "success" if done else "failure"
                failed |= not done and not truthy(rendered(step.get("continue-on-error", False), ctx))
            ctx["steps"][key] = {"outcome": outcome, "outputs": outputs}
        outcome = "failure" if failed and not truthy(rendered(job.get("continue-on-error", False), ctx)) else "success"
        if cacheable and not failed:
            outputs = {name: value for name, value in self.output_files(safe).items() if previous_outputs.get(name) != value}
            current_state = self.world.state() if kind == "publisher" else {}
            self.world.fixtures.jobs[cache_key] = (
                outcome, self.normalized(ctx["steps"]),
                {name: files for name, files in self.artifacts.items() if previous_artifacts.get(name) != files},
                self.normalized(self.ledger()[previous_events:]), self.normalized(self.planned.read_text()[previous_planned:]),
                self.normalized(outputs),
                {path: value for path, value in current_state.items() if previous_state.get(path) != value},
                tuple(previous_state.keys() - current_state.keys()),
            )
        return outcome

    @staticmethod
    def revision(path):
        for directory in (path, *path.parents):
            marker = directory / ".fixture-revision"
            if marker.is_file():
                return marker.read_text()
        raise AssertionError(f"No checkout owns {path}")

    def checkout(self, repo, options, ctx, kind):
        revision = options.get("ref") or ctx["github"]["sha"]
        target = repo / options.get("path", ".")
        target.mkdir(parents=True, exist_ok=True)
        if options.get("persist-credentials", True) is not False:
            self.record("exposed", options.get("path", "."), "persisted checkout credential")
        self.world.fixtures.checkout(target, self.world.origin, revision)
        patterns = str(options.get("sparse-checkout", "")).split()
        cone = options.get("sparse-checkout-cone-mode", True)
        for path in self.world.fixtures.files:
            if revision != ctx["github"]["workflow_sha"] and path in (
                ".github/scripts/worker-image-check.sh", "packages/daemon/docker/tool-namespace-check.py"
            ):
                continue
            if path not in self.world.missing.get(revision, ()) and sparse_match(path, patterns, cone):
                destination = target / path
                destination.parent.mkdir(parents=True, exist_ok=True)
                shutil.copy(self.world.seed / "repo" / path, destination)
        if sparse_match(".github/legion-cli.json", patterns, cone) and ".github/legion-cli.json" not in self.world.missing.get(revision, ()):
            config = json.loads(CLI_LIST.read_text()) | {"binaries": {}}
            if self.world.cli is not None:
                config["binaries"]["envoy"] = {"package": "packages/envoy/cmd/cipher", "stamp": "main.version",
                                               "plugins": self.world.cli, "image": True, "floating": False}
            (target / ".github").mkdir(exist_ok=True)
            (target / ".github/legion-cli.json").write_text(json.dumps(config))
        version_args = target / ".github/release-version-args.json"
        if version_args.is_file() and self.world.cli is not None:
            config = json.loads(version_args.read_text())
            config["legion_cli"]["npm"] = self.world.cli_platform_npm
            version_args.write_text(json.dumps(config))
        (target / ".fixture-revision").write_text(revision)
        if options.get("fetch-depth", 1) == 1:
            (target / ".git/shallow").write_text(revision + "\n")

    def run_step(self, scoped, job_id, key, step, job, ctx, kind, repo, temp):
        options = {name: rendered(value, ctx) for name, value in (step.get("with") or {}).items()}
        where = step_where(ctx["workflow_file"], job_id, key)
        action = step.get("uses", "").split("@")[0]
        if action:
            refuse_unread_inputs(where, action, options, ctx)
        if action.startswith("./.github/actions/") and not (repo / action / "action.yml").is_file():
            self.record("failure", scoped, key, f"missing local action {action}")
            return False, {}
        if action in LOCAL_STUBS:
            return True, {}
        if action.startswith("./.github/actions/") and action not in ACTION_INPUTS:
            return self.run_composite(scoped, job_id, key, step, options, job, ctx, kind, repo, temp)
        if action == "actions/checkout":
            self.record("checkout", job_id, string(options.get("fetch-depth", 1)), string(options.get("filter", "")))
            self.checkout(repo, options, ctx, kind)
        elif action == "actions/upload-artifact":
            path = Path(options["path"])
            if not path.is_absolute():
                path = repo / path
            parent = path if path.is_dir() else path.parent
            files = {str(file.relative_to(parent)): file.read_bytes()
                     for file in parent.glob("**/*" if path.is_dir() else path.name) if file.is_file()}
            if not files:
                raise AssertionError((self.name, scoped, "uploads no file", options))
            self.artifacts[options["name"]] = files
            self.record("upload", scoped, options["name"], str(path))
        elif action == "actions/download-artifact":
            pattern = options.get("name", options.get("pattern"))
            found = [name for name in self.artifacts if fnmatch.fnmatchcase(name, pattern)]
            destination = Path(options.get("path", "."))
            if not destination.is_absolute():
                destination = repo / destination
            for name in found:
                base = destination if "name" in options or options.get("merge-multiple") or len(found) == 1 else destination / name
                for relative, content in self.plant.get(name, dict)(self.artifacts[name]).items():
                    target = base / relative
                    target.parent.mkdir(parents=True, exist_ok=True)
                    target.write_bytes(content)
            return bool(found), {}
        elif action == "./.github/actions/worker-notice-sources":
            self.record("notices", self.revision(repo), self.revision(repo / options["source-directory"]))
            return True, {"build-contexts": f"worker-notice-sources={temp}/worker-notice-sources"}
        elif action == "actions/attest-build-provenance":
            if options.get("subject-name") == DIST_IMAGE:
                if options.get("subject-digest") != IMAGE_DIGEST:
                    raise AssertionError(("distribution attestation subject", options))
                self.record("dist-signer", ctx["workflow_file"])
            self.record("attest", options.get("subject-name", options.get("subject-path")))
            if "subject-digest" in options:
                self.record("attest-image", options["subject-name"], options["subject-digest"])
        elif action == "actions/setup-go":
            if ("go-version-file" in options) == ("go-version" in options):
                raise AssertionError(f"{where}: gives actions/setup-go {sorted(options)}; the simulator models one of go-version-file and go-version")
            if "go-version" in options:
                # The version an earlier step read; the simulated go takes any.
                if not re.fullmatch(r"[0-9]+\.[0-9]+(\.[0-9]+)?", string(options["go-version"])):
                    self.record("failure", scoped, key, f"no Go version given: {options['go-version']!r}")
                    return False, {}
                return True, {}
            version = repo / options["go-version-file"]
            if not version.is_file():
                self.record("failure", scoped, key, f"missing Go version file {version}")
                return False, {}
            self.record("toolchain", job_id, self.revision(version))
        elif action == "oven-sh/setup-bun":
            # The install the action makes: Bun, of the version the named file pins, at
            # ~/.bun/bin/bun with bunx beside it, and that directory on the job's PATH. Every
            # install is a download (no cache hit): the Actions cache lives between runs.
            version = repo / options["bun-version-file"]
            if not version.is_file():
                self.record("failure", scoped, key, f"missing Bun version file {version}")
                return False, {}
            installed = repo.parent / "home/.bun/bin"
            installed.mkdir(parents=True, exist_ok=True)
            (installed / "bun").write_text("#!/usr/bin/env bash\nexport FIXTURE_BUN_REVISION=%s\nexec %s \"$@\"\n" % (
                shlex.quote(version.read_text().strip() + "+fixture"), shlex.quote(str(self.world.seed / "programs/bun"))))
            (installed / "bun").chmod(0o755)
            (installed / "bunx").unlink(missing_ok=True)
            (installed / "bunx").symlink_to(installed / "bun")
            self.job_path.append(str(installed))
            return True, {"cache-hit": "false"}
        elif action == "docker/build-push-action":
            context, dockerfile = repo / options["context"], repo / options["file"]
            if not context.is_dir() or not dockerfile.is_file():
                self.record("failure", scoped, key, f"missing image source {dockerfile}")
                return False, {}
            revision = self.revision(context)
            build_args, labels = options.get("build-args", "").splitlines(), options.get("labels", "").splitlines()
            tags = options.get("tags", "").splitlines()
            contexts = " ".join(line for line in options.get("build-contexts", "").splitlines() if line)
            if job_id in ("worker_image", "worker_image_test"):
                self.record("worker-input", revision, contexts, *build_args, *labels)
            elif options.get("target") != "dist-input":
                self.record("image-input", job_id, revision, self.revision(dockerfile), string(options.get("load", False)),
                            *tags, *build_args, options.get("platforms", ""), string(options.get("provenance", "")))
            if options.get("load"):
                with (temp / "loaded-images").open("a") as stream:
                    stream.writelines(tag + "\n" for tag in tags)
            if options.get("outputs"):
                destination = dict(part.split("=", 1) for part in options["outputs"].split(","))["dest"]
                if options.get("target") == "dist-input":
                    self.record("dist-input", revision, self.revision(dockerfile), contexts, *build_args)
                    Path(destination).mkdir()
                else:
                    Path(destination).write_bytes(oci_bytes(IMAGE_DIGEST))
        elif "run" in step:
            unrunnable = UNRUNNABLE.get((ctx["workflow_file"], job_id, key))
            if unrunnable is not None:
                if hashlib.sha256(step["run"].encode()).hexdigest()[:16] != unrunnable[0]:
                    raise AssertionError(f"{where}: its run text is no longer the one its UNRUNNABLE row was checked against")
                return True, {}
            values = {name: string(value) for name, value in (ctx["env"] | {
                name: rendered(value, ctx) for name, value in (step.get("env") or {}).items()
            }).items()}
            guard_key = None
            if "release-current-source.sh" in step["run"]:
                state = self.world.relevant_state(step["run"] + json.dumps(values))
                guard_key = self.normalized((step["run"], values, self.sha, self.event, self.ref, state))
                if guard_key in self.world.fixtures.guards:
                    return self.world.fixtures.guards[guard_key]
            output = temp / "github-output"
            output.write_text("")
            defaults = (job.get("defaults") or {}).get("run") or {}
            directory = rendered(step.get("working-directory", defaults.get("working-directory", ".")), ctx)
            if not (repo / directory).is_dir():
                self.record("failure", scoped, key, f"no working directory {directory}")
                return False, {}
            shell = ["bash", "--noprofile", "--norc", "-e", "-o", "pipefail"] if step.get("shell") == "bash" else ["bash", "-e"]
            github_path = temp / "github-path"
            github_path.write_text("")
            path = ":".join([*reversed(self.job_path), self.base["PATH"]])
            # Each job's own home, as each job has its own runner: an install there (Bun's, in
            # ~/.bun/bin) is seen by the later steps of its job alone.
            home = repo.parent / "home"
            home.mkdir(exist_ok=True)
            proc = subprocess.run([*shell, "-c", step["run"]],
                                  cwd=repo / directory, capture_output=True, text=True,
                                  env=self.base | {"GITHUB_WORKSPACE": str(repo), "RUNNER_TEMP": str(temp), "GITHUB_OUTPUT": str(output),
                                                   "GITHUB_PATH": str(github_path), "PATH": path, "FIXTURE_JOB": job_id, "HOME": str(home),
                                                   "GITHUB_STEP_SUMMARY": str(self.root / f"{scoped.replace('/', '__')}.summary"),
                                                   "FIXTURE_RUNNER": string(rendered(job.get("runs-on"), ctx))} | values)
            self.job_path += [line for line in github_path.read_text().splitlines() if line]
            if proc.returncode:
                # What the failed step reports: the ::error:: workflow commands it printed, which GitHub reads
                # from standard output, and its standard error.
                errors = "".join(line + "\n" for line in proc.stdout.splitlines() if line.startswith("::error"))
                self.record("failure", scoped, key, repr(errors + proc.stderr))
            result = proc.returncode == 0, dict(line.split("=", 1) for line in output.read_text().splitlines() if "=" in line)
            if guard_key is not None and result[0]:
                self.world.fixtures.guards[guard_key] = result
            return result
        elif not action:
            raise AssertionError(f"{where}: is neither a modelled action nor a run step")
        return True, {}

    def run_composite(self, scoped, job_id, key, step, options, job, ctx, kind, repo, temp):
        """A local composite action, run as the runner runs one: the action.yml of the job's checkout,
        its declared inputs (each default, under the step's `with:`), and its steps in order, with the
        action's own `steps` context, the calling step's env, and the workspace as the default working
        directory (the job's `defaults.run` does not reach them). Its outputs are the ones its
        action.yml declares. Each inner step is keyed `<step>/<inner step>` in the ledger."""
        where = step_where(ctx["workflow_file"], job_id, key)
        action = step["uses"]
        directory = repo / action
        definition = yaml.safe_load((directory / "action.yml").read_text())
        if (definition.get("runs") or {}).get("using") != "composite":
            raise AssertionError(f"{where}: uses {action}, which is no composite action")
        declared = definition.get("inputs") or {}
        unread = sorted(set(options) - set(declared))
        if unread:
            raise AssertionError(f"{where}: gives {action} the inputs {unread}, which its action.yml does not declare")
        inner = ctx | {
            "inputs": {name: string(rendered((spec or {}).get("default", ""), ctx)) for name, spec in declared.items()}
            | {name: string(value) for name, value in options.items()},
            "env": ctx["env"] | {name: rendered(value, ctx) for name, value in (step.get("env") or {}).items()},
            "steps": {},
        }
        inner_job = {name: value for name, value in job.items() if name != "defaults"}
        failed = False
        for index, inner_step in enumerate(definition["runs"]["steps"]):
            inner_key = inner_step.get("id", inner_step.get("name", f"#{index}"))
            unmodelled = sorted(set(inner_step) - STEP_KEYS)
            if unmodelled or ("run" in inner_step and inner_step.get("shell") != "bash"):
                raise AssertionError(f"{where}: step {inner_key} of {action} has keys {unmodelled} or shell "
                                     f"{inner_step.get('shell')!r}, which the simulator does not model")
            outcome, outputs = "skipped", {}
            template_error = env_template_error(inner_step, inner)
            if template_error:
                self.record("template-error", scoped, f"{key}/{inner_key}", template_error)
                outcome, failed = "failure", True
            elif self.met(inner_step, inner, not failed):
                # The runner substitutes expressions in a composite's run text, and gives its steps the
                # action's own directory.
                runnable = inner_step | {"env": (inner_step.get("env") or {}) | {"GITHUB_ACTION_PATH": str(directory)}}
                if "run" in inner_step:
                    runnable["run"] = rendered(inner_step["run"], inner)
                done, outputs = self.run_step(scoped, job_id, f"{key}/{inner_key}", runnable, inner_job, inner, kind, repo, temp)
                outcome = "success" if done else "failure"
                failed |= not done and not truthy(rendered(inner_step.get("continue-on-error", False), inner))
            inner["steps"][inner_key] = {"outcome": outcome, "outputs": outputs}
        return not failed, {name: string(rendered(spec["value"], inner)) for name, spec in (definition.get("outputs") or {}).items()}

    def assert_published(self, *groups):
        if self.ledger("template-error"):
            raise AssertionError(f"{self.name}: template error: {self.ledger('template-error')}")
        if self.ledger("unanswered"):
            raise AssertionError(f"{self.name}: a release asks GitHub for more than tags and releases: {self.ledger('unanswered')}")
        wanted = Counter(effect for group in groups for effect in expected_effects(self.sha)[group])
        seen = Counter(row[:3] if row[0] == "npm" else row for row in self.ledger("npm", "release", "image", "index"))
        if seen != wanted:
            raise AssertionError(f"{self.name}: missing={wanted - seen} unexpected={seen - wanted} failures={self.ledger('failure')}")
        if self.ledger("exposed"):
            raise AssertionError(f"{self.name}: credential exposed: {self.ledger('exposed')}")
        # Each published manifest names its package and version, as the job's version step wrote
        # them; the two the daemon reads also name the daemon API contract of the tree.
        for _, package, version, manifest in self.ledger("npm"):
            actual = json.loads(manifest)
            if (actual.get("name"), actual.get("version")) != (package, version):
                raise AssertionError((package, version, actual))
            if package in ("@sjawhar/pi-legion", "@sjawhar/claude-envoy"):
                if (actual.get("legion") or {}).get("daemonApiVersion") != DAEMON_CONTRACT:
                    raise AssertionError((package, "daemonApiVersion", actual))


def simulate_queue(config, arrivals):
    active, waiting, cancelled = None, [], []
    for run in arrivals:
        if active is None:
            active = run
        elif truthy(config.get("cancel-in-progress")):
            cancelled.extend([active, *waiting])
            active, waiting = run, []
        elif config.get("queue", "single") == "max":
            waiting.append(run)
        else:
            cancelled.extend(waiting)
            waiting = [run]
    return [active, *waiting], cancelled


def release_runs(arrivals):
    """For each concurrency group of release.yaml, the runs GitHub keeps, the running one first, and
    those it cancels, when every (run id, event[, head commit message]) arrives before the first run
    of its group ends. A push with no message given has a one-line message."""
    config = load_workflow("release.yaml")["concurrency"]
    groups = {}
    for run_id, event, *message in arrivals:
        github = {"event_name": event, "run_id": run_id}
        if event == "push":
            github["event"] = {"head_commit": {"message": message[0] if message else f"fix: change {run_id}"}}
        group = rendered(config["group"], {"github": github})
        groups.setdefault(group, []).append(run_id)
    return {group: simulate_queue(config, runs) for group, runs in groups.items()}


def inner_queues():
    """The concurrency group of planning, of the provider's reservation and of each signer, by the
    workflow or job that holds it; release.yaml's own group, which a whole run holds, is not one."""
    return {
        scope: item["concurrency"]
        for filename in ("release.yaml", "dispatch-grant-backfill.yaml", "worker-image.yaml", "release-envoy-listener.yaml",
                         "release-envoy-infra.yaml", "aws-provider.yaml")
        for scope, item in [(filename, load_workflow(filename)),
                            *((f"{filename}/{name}", job) for name, job in load_workflow(filename)["jobs"].items())]
        if scope != "release.yaml" and str((item.get("concurrency") or {}).get("group", "")).startswith("release-")
    }


def check_test_image_tags(workflows, work):
    (work / "bin").mkdir()
    listener = yaml.safe_load((workflows / "release-envoy-listener.yaml").read_text())
    steps = listener["jobs"]["publish_test_images"]["steps"]
    [source_step] = [s for s in steps if s.get("id") == "source"]
    source = source_step["run"]
    [recipe_step] = [s for s in steps if s.get("id") == "recipes"]
    [publish_step] = [s for s in steps if s.get("name") == "Publish only commit-tagged test images"]
    publish = publish_step["run"]
    repo = "example/project"
    sha = "1f3c11ddba500baf7e6fb54fa53c941ff1936b91"
    old = "a1e28d8b4f2ccc2dbd8b499c16e89eaff108e5e7"
    current = "b20773220d2e17ffa9ad8a0d576d1c478bf95008"
    digest = "sha256:" + "8" * 64
    postgres_digest = "sha256:" + "6" * 64
    dist_digest = "sha256:" + "7" * 64
    root = work / "test-images"
    inputs = work / "test-image-inputs"
    downloaded = root / "oci"
    archives = {
        "worker": [("worker-oci/worker.oci.tar", "index.json")],
        "ci": [("nats-hub-oci/nats-hub.oci.tar", "./index.json")],
        "postgres-fixture": [("postgres-fixture-oci/postgres-fixture.oci.tar", "./index.json")],
        "dist": [("legion-dist-oci/dist.oci.tar", "./index.json")],
        **{
            image: [(f"{artifact}-{arch}/{archive}-{arch}.oci.tar", "index.json") for arch in ("amd64", "arm64")]
            for image, artifact, archive in (
                ("envoy", "envoy-image-oci", "envoy"),
                ("loadtest", "loadtest-oci", "loadtest"),
                ("envoy-merge-window", "merge-window-image-oci", "envoy-merge-window"),
                ("envoy-intake-receiver", "intake-receiver-image-oci", "envoy-intake-receiver"),
            )
        },
    }
    def index_digest(image):
        return "sha256:" + hashlib.sha256(f"fixture index {image}".encode()).hexdigest()

    def index_json(entry_digest):
        return json.dumps({"manifests": [{"digest": entry_digest}]}).encode()

    def write_archive(path, entries):
        with tarfile.open(path, "w") as image_archive:
            for member, data in entries:
                info = tarfile.TarInfo(member)
                info.size = len(data)
                image_archive.addfile(info, io.BytesIO(data))

    for image, entries in archives.items():
        for archive, member in entries:
            path = inputs / archive
            path.parent.mkdir(parents=True)
            entry_digest = {"dist": dist_digest, "postgres-fixture": postgres_digest}.get(image, digest)
            write_archive(path, [(member, index_json(entry_digest))])
    root.mkdir()
    bazel, images, old_images, postgres_tree, blob = [digit * 40 for digit in "12345"]
    old_bazel = "6" * 40
    packages, envoy, docker, old_docker, loadtest = [digit * 40 for digit in "789ab"]
    dist_tree = "fa" * 20
    postgres_only_bazel, postgres_only_images = "af" * 20, "be" * 20
    git_trees = {
        sha: [("bazel", "tree", bazel), ("packages", "tree", packages)],
        old: [("bazel", "tree", old_bazel), ("packages", "tree", "c" * 40)],
        current: [("bazel", "tree", postgres_only_bazel), ("packages", "tree", packages)],
        bazel: [("images", "tree", images)],
        old_bazel: [("images", "tree", old_images)],
        images: [("postgres", "tree", postgres_tree), ("legion-dist", "tree", dist_tree)],
        postgres_only_bazel: [("images", "tree", postgres_only_images)],
        postgres_only_images: [("postgres", "tree", postgres_tree)],
        old_images: [("nats-hub", "tree", "0" * 40)],
        postgres_tree: [("BUILD.bazel", "blob", blob)],
        dist_tree: [("BUILD.bazel", "blob", blob)],
        packages: [("envoy", "tree", envoy)],
        envoy: [("docker", "tree", docker)],
        docker: [("loadtest.Dockerfile", "blob", loadtest), ("intake-backlog.Dockerfile", "blob", blob)],
        "c" * 40: [("envoy", "tree", "d" * 40)],
        "d" * 40: [("docker", "tree", old_docker)],
        old_docker: [("envoy.Dockerfile", "blob", "e" * 40)],
    }
    curl = work / "bin" / "curl"
    curl.write_text(f"""#!/usr/bin/env python3
import json
import os
import sys

trees = {git_trees!r}
base = os.environ["GITHUB_API_URL"] + "/repos/" + os.environ["GITHUB_REPOSITORY"] + "/git/trees/"
url = sys.argv[-1]
assert url.startswith(base), url
sha = url.removeprefix(base)
if sha not in trees or os.environ.get("UNAVAILABLE_TREE") == sha:
    sys.exit(22)
if os.environ.get("OVERRIDE_TREE") == sha:
    print(os.environ["TREE_RESPONSE"])
    sys.exit(0)
print(json.dumps({{"sha": sha, "truncated": os.environ.get("TRUNCATED_TREE") == sha,
                  "tree": [{{"path": path, "type": kind, "sha": digest}} for path, kind, digest in trees[sha]]}}))
""")
    curl.chmod(0o755)
    for command in ("docker", "skopeo"):
        binary = work / "bin" / command
        binary.write_text("""#!/bin/bash
if [ "${0##*/}" = skopeo ]; then
  if [ "$1 $2" = 'inspect --config' ]; then
    [[ $3 == "oci:$RUNNER_TEMP/checked-images."*/legion-dist-oci/dist/image:verified ]] || exit 94
    printf '{"os":"linux","architecture":"amd64","config":{"Labels":{"org.opencontainers.image.revision":"%s"}}}\\n' "${DIST_CONFIG_SHA:-$DIST_FIXTURE_SHA}"
    exit 0
  fi
  if [ "$1" = inspect ]; then
    [[ $2 = --raw && $3 == "oci:$RUNNER_TEMP/checked-images."*/postgres-fixture-oci/postgres-fixture/image:verified ]] || exit 90
    printf '%s\\n' '{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[{"platform":{"os":"linux","architecture":"amd64"}},{"platform":{"os":"linux","architecture":"arm64"}}]}'
    exit 0
  fi
  if [ "$1" = --override-os ]; then
    [[ $2 = linux && $3 = --override-arch && $5 = inspect && $6 = --config &&
       $7 == "oci:$RUNNER_TEMP/checked-images."*/postgres-fixture-oci/postgres-fixture/image:verified ]] || exit 92
    arch=$4
    if [[ $arch = "${WRONG_CONFIG_FOR:-}" ]]; then arch=amd64; fi
    printf '{"os":"linux","architecture":"%s"}\\n' "$arch"
    exit 0
  fi
  if [[ ${*: -1} == "oci:$RUNNER_TEMP/checked-images."*/image:verified ]]; then
    [[ "$1 $2 $3" = 'copy --all --preserve-digests' && ! -e $CALLS ]] || exit 91
    source=${*: -2:1}
    [[ $source == "oci-archive:$RUNNER_TEMP/oci/"* && -f ${source#oci-archive:} ]] || exit 96
    case ${source#oci-archive:"$RUNNER_TEMP/oci/"} in
      legion-dist-oci/dist.oci.tar)
        [[ $# = 7 && $4 = --digestfile ]] || exit 95
        copied=${LOCAL_DIST_DIGEST:-$DIST_DIGEST}
        rc=${LOCAL_DIST_COPY_RC:-0}
        ;;
      postgres-fixture-oci/postgres-fixture.oci.tar)
        copied=${LOCAL_FIXTURE_DIGEST:-$POSTGRES_DIGEST}
        rc=${LOCAL_FIXTURE_COPY_RC:-0}
        ;;
      intake-receiver-image-oci-arm64/envoy-intake-receiver-arm64.oci.tar)
        copied=${LOCAL_LAST_DIGEST:-${LOCAL_TEST_IMAGE_DIGEST:-$DIGEST}}
        rc=${LOCAL_LAST_COPY_RC:-0}
        if [[ $rc != 0 ]]; then printf 'The last archive cannot be staged.\\n' >&2; fi
        ;;
      *)
        copied=${LOCAL_TEST_IMAGE_DIGEST:-$DIGEST}
        rc=0
        ;;
    esac
    if [[ $source != */legion-dist-oci/dist.oci.tar ]]; then
      [[ $# = 8 && $4 = --dest-oci-accept-uncompressed-layers && $5 = --digestfile ]] || exit 96
    fi
    if [[ $rc != 0 ]]; then exit "$rc"; fi
    printf '%s %s\\n' "$source" "${*: -1}" >> "$LAYOUTS"
    printf '%s\\n' "$copied" > "${*: -3:1}"
    exit 0
  fi
fi
printf '%s %s\\n' "${0##*/}" "$*" >> "$CALLS"
if [ "${0##*/}" = skopeo ]; then
  source=${*: -2:1}
  [[ $source == oci:*:verified ]] || exit 97
  layout=${source#oci:}
  [[ -d ${layout%/*} ]] || exit 98
fi
if [ "${0##*/}" = docker ]; then
  last=${*: -1}
  if [[ -n ${FAILED_READ:-} && "$* " == *"$FAILED_READ "* ]] && (($(grep -cxF -- "docker $*" "$CALLS") <= FAILED_TRIES)); then
    printf '%s\\n' "$REGISTRY_ERROR" >&2
    exit 1
  fi
  case "$*" in
    'buildx imagetools create --dry-run '*) printf 'fixture index %s\\n' "${last%@*}" ;;
    *'inspect '*'ghcr.io/example/project-worker:test-'*) printf '%s\\n' "$WORKER_DIGEST" ;;
    *'inspect '*'ghcr.io/example/project/ci:test-'*) printf '%s\\n' "$DIGEST" ;;
    *'inspect '*'ghcr.io/example/project-dist:test-'*) printf '%s\\n' "$DIST_DIGEST" ;;
    *'inspect '*'ghcr.io/example/project/postgres-fixture:test-'*) printf '%s\\n' "$POSTGRES_DIGEST" ;;
    'buildx imagetools inspect '*) printf 'sha256:%s\\n' "$(printf 'fixture index %s' "${last%:*}" | sha256sum | cut -d' ' -f1)" ;;
  esac
fi
""")
        binary.chmod(0o755)
    pause = work / "bin" / "sleep"
    pause.write_text('#!/bin/bash\nprintf \'%s\\n\' "$*" >> "$WAITS"\n')
    pause.chmod(0o755)
    calls, layouts, summary, output, waits = (root / name for name in ("calls", "layouts", "summary", "output", "waits"))
    env = dict(os.environ, PATH=f"{work / 'bin'}:{os.environ['PATH']}", CALLS=str(calls),
               LAYOUTS=str(layouts), WAITS=str(waits),
               DIGEST=digest, WORKER_DIGEST=digest, RUNNER_TEMP=str(root),
               POSTGRES_DIGEST=postgres_digest,
               DIST_DIGEST=dist_digest, DIST_FIXTURE_SHA=sha,
               GITHUB_STEP_SUMMARY=str(summary), GITHUB_OUTPUT=str(output), GITHUB_REPOSITORY=repo,
               GITHUB_API_URL="https://api.example.com", BUILD_URL="https://example.com/build/123")

    def run(script, **overrides):
        return subprocess.run(["bash", "-e", "-o", "pipefail", "-c", script], cwd=root,
                              env=dict(env, **overrides), capture_output=True, text=True)

    for branch, title in (("Main", f"Test images · {sha}"), ("main", "Test images · latest")):
        assert run(source, BUILD_BRANCH=branch, BUILD_TITLE=title).returncode != 0
        assert not output.exists() and not calls.exists()
    run_name = yaml.safe_load((workflows / "release.yaml").read_text())["run-name"]
    for images_input, request, target, named in (
        ("all", "request", "", ""), ("all", "", "legion-v1.2.3", "legion-v1.2.3"),
        ("all", "request", "legion-v1.2.3", "legion-v1.2.3"), ("all", "", "legion-v1.2.3`", ""),
        ("all", f"Dispatch images · {old}", "", ""), ("dispatch", "", "", ""), ("dispatch", f"Test images · {old}", "", ""),
        ("dispatch", "", "legion-v1.2.3", ""),
    ):
        output.unlink(missing_ok=True)
        summary.unlink(missing_ok=True)
        title = rendered(run_name, {"github": {"event_name": "workflow_dispatch"}, "inputs": {
            "source_commit": sha, "request_id": request, "rollback_target": target, "images": images_input}})
        assert request in title and target in title, title
        result = run(source, BUILD_BRANCH="main", BUILD_TITLE=title)
        assert result.returncode == 0, result
        assert output.read_text() == f"commit={sha}\nimages={images_input}\n", (title, output.read_text())
        assert re.findall(r"rollback check ran against `([^`]+)`", summary.read_text()) == [named][:bool(named)], summary.read_text()

    selected = sha

    def recipe_requirements(commit, images="all", **overrides):
        output.unlink(missing_ok=True)
        calls.unlink(missing_ok=True)
        result = run(recipe_step["run"], RELEASE_SHA=commit, IMAGES=images, **overrides)
        if result.returncode != 0:
            assert not output.exists() and not calls.exists(), result
            return None
        results = dict(line.split("=", 1) for line in output.read_text().splitlines())
        step_outputs = {"source": {"commit": commit, "images": images}, recipe_step["id"]: results}
        inputs = {}
        for name, expression in publish_step["env"].items():
            step, key = re.fullmatch(r"\$\{\{\s*steps\.(\w+)\.outputs\.(\w+)\s*\}\}", expression).groups()
            inputs[name] = step_outputs[step][key]
        return inputs

    required = recipe_requirements(selected)
    current_required = recipe_requirements(current)
    old_required = recipe_requirements(old)
    assert required == {"RELEASE_SHA": selected, "IMAGES": "all", "POSTGRES_REQUIRED": "true",
                        "LOADTEST_REQUIRED": "true", "DIST_REQUIRED": "true"}
    assert current_required == {"RELEASE_SHA": current, "IMAGES": "all", "POSTGRES_REQUIRED": "true",
                                "LOADTEST_REQUIRED": "true", "DIST_REQUIRED": "false"}
    assert old_required == {"RELEASE_SHA": old, "IMAGES": "all", "POSTGRES_REQUIRED": "false",
                            "LOADTEST_REQUIRED": "false", "DIST_REQUIRED": "false"}
    dispatch_required = recipe_requirements(selected, "dispatch", UNAVAILABLE_TREE=selected)
    assert dispatch_required == {"RELEASE_SHA": selected, "IMAGES": "dispatch", "POSTGRES_REQUIRED": "false",
                                 "LOADTEST_REQUIRED": "false", "DIST_REQUIRED": "false"}
    assert recipe_requirements("f" * 40) is None
    assert recipe_requirements(selected, TRUNCATED_TREE=images) is None
    assert recipe_requirements(selected, TRUNCATED_TREE=docker) is None
    assert recipe_requirements(selected, UNAVAILABLE_TREE=docker) is None
    valid_postgres = {"path": "postgres", "type": "tree", "sha": postgres_tree}
    for tree, entries in (
        (selected, [{}]),
        (images, [valid_postgres, {}]),
        (images, [valid_postgres, {"path": "other", "type": "invalid", "sha": blob}]),
        (images, [valid_postgres, {"path": "other", "type": "blob", "sha": blob + "\n"}]),
    ):
        response = json.dumps({"sha": tree, "truncated": False, "tree": entries})
        actual = recipe_requirements(selected, OVERRIDE_TREE=tree, TREE_RESPONSE=response)
        assert actual is None, (response, actual)
    valid_dist = {"path": "legion-dist", "type": "tree", "sha": dist_tree}
    response = json.dumps({"sha": images, "truncated": False, "tree": [valid_postgres, valid_dist]})
    assert recipe_requirements(selected, OVERRIDE_TREE=images, TREE_RESPONSE=response) == required
    actual = recipe_requirements(selected, OVERRIDE_TREE=images, TREE_RESPONSE=f"{response}\n{response}")
    assert actual is None, actual

    def run_publisher(**requirements):
        if downloaded.exists():
            shutil.rmtree(downloaded)
        shutil.copytree(inputs, downloaded)
        calls.unlink(missing_ok=True)
        layouts.unlink(missing_ok=True)
        summary.unlink(missing_ok=True)
        output.unlink(missing_ok=True)
        waits.unlink(missing_ok=True)
        result = run(publish, **requirements)
        assert not list(root.glob("checked-images.*")), "staged layouts survived"
        return result

    def assert_published(images, commit=selected, requirements=required):
        result = run_publisher(**requirements)
        assert result.returncode == 0, result.stderr
        log = calls.read_text().splitlines()
        verified_layouts = dict(line.split() for line in layouts.read_text().splitlines())
        expected_archives = {archive for name in images for archive, _ in archives[name]}
        expected_layouts = {f"oci-archive:{downloaded / archive}" for archive in expected_archives}
        assert verified_layouts.keys() == expected_layouts, (
            f"unexpected archives={sorted(verified_layouts.keys() - expected_layouts)}, "
            f"missing archives={sorted(expected_layouts - verified_layouts.keys())}"
        )
        remaining = {path.relative_to(downloaded).as_posix() for path in downloaded.rglob("*.oci.tar")}
        assert remaining == {path.relative_to(inputs).as_posix() for path in inputs.rglob("*.oci.tar")} - expected_archives
        copies = [line for line in log if line.startswith("skopeo ")]
        assert len(copies) == sum(len(archives[name]) for name in images), copies
        tags = set()
        for name in images:
            entries = archives[name]
            image = f"ghcr.io/{repo}{'-' if name in ('worker', 'dist') else '/'}{name}"
            tag = f"{image}:test-{commit}"
            archived = {"dist": dist_digest, "postgres-fixture": postgres_digest}.get(name, digest)
            stored = index_digest(image) if len(entries) > 1 else archived
            if len(entries) > 1:
                tags.add(tag)
            for archive, _ in entries:
                dest = f"{image}@{digest}" if len(entries) > 1 else tag
                source_ref = verified_layouts[f"oci-archive:{downloaded / archive}"]
                assert any(line.endswith(f"{source_ref} docker://{dest}") for line in copies), copies
            assert f"`{tag}` → `{image}@{stored}`" in summary.read_text()
        writes = [line.split() for line in log if line.startswith("docker buildx imagetools create --tag ")]
        assert len(writes) == len(tags) and {words[5] for words in writes} == tags, writes

    def assert_signed(commit=selected):
        published = dict(line.split("=", 1) for line in output.read_text().splitlines())
        build = f"https://github.example.invalid/{repo}/actions/runs/123"
        context = {"github": {"repository": repo, "sha": current, "event": {"workflow_run": {"html_url": build, "run_attempt": 2}}},
                   "steps": {source_step["id"]: {"outputs": {"commit": commit}}, publish_step["id"]: {"outputs": published}}}
        outputs = {name: rendered(value, context) for name, value in listener["jobs"]["publish_test_images"]["outputs"].items()}
        signer = listener["jobs"]["sign_test_images"]
        context["needs"] = {"publish_test_images": {"result": "success", "outputs": outputs}}
        context["env"] = {name: rendered(value, context) for name, value in signer["env"].items()}
        signed = {}
        for step in signer["steps"]:
            given = {name: rendered(value, context) for name, value in step["with"].items()}
            assert given["predicate-type"] == f"https://github.com/{repo}/test-image/v1", given
            assert json.loads(given["predicate"]) == {"source": {"repository": repo, "commit": commit}, "build": build}, given
            signed[given["subject-name"]] = given["subject-digest"]
        assert signed == {image: index_digest(image) for image in (f"ghcr.io/{repo}/envoy", f"ghcr.io/{repo}/envoy-merge-window")}, signed

    def check_reads_after_a_push():
        def publish_with(requirements=dispatch_required, **faults):
            result = run_publisher(**requirements, **faults)
            waited = [int(line) for line in waits.read_text().splitlines()] if waits.exists() else []
            return result, re.sub(r"checked-images\.\w+", "checked-images", calls.read_text()).splitlines(), waited

        envoy, worker_image = f"ghcr.io/{repo}/envoy", f"ghcr.io/{repo}-worker"
        tag = f"{envoy}:test-{selected}"
        inspect = "inspect --format {{.Manifest.Digest}}"
        by_tag = f"ERROR: {tag}: not found"
        by_digest = f"ERROR: {envoy}@{digest}: not found"
        missing_child = (f"httpReadSeeker: failed open: content at https://ghcr.io/v2/{repo}/envoy/manifests/{digest}"
                         " not found: not found")
        reads = (
            (f"{inspect} {tag}", by_tag),
            (f"{inspect} {tag}", f"ERROR: failed to copy: {missing_child}"),
            (f"create --dry-run --annotation index:org.opencontainers.image.revision={selected} {envoy}@{digest}", by_digest),
            (f"create --tag {tag}", f"ERROR: {missing_child}"),
        )
        clean, clean_log, waited = publish_with()
        assert clean.returncode == 0 and waited == [], (clean, waited)
        published = summary.read_text(), output.read_text()
        for read, error in reads:
            result, log, waited = publish_with(FAILED_READ=read, FAILED_TRIES="2", REGISTRY_ERROR=error)
            assert result.returncode == 0, (read, error, result.stderr)
            assert len(waited) == 2, (read, waited)
            [call] = [line for line in clean_log if f"{read} " in f"{line} "]
            assert log == [line for entry in clean_log for line in [entry] * (3 if entry == call else 1)], (read, log)
            assert (summary.read_text(), output.read_text()) == published, read

        for read, error in reads[1:]:
            result, log, waited = publish_with(FAILED_READ=read, FAILED_TRIES="99", REGISTRY_ERROR=error)
            assert result.returncode != 0 and result.stderr.endswith(f"{error}\n"), (read, result)
            assert len(log) > 6 and len(set(log[-6:])) == 1 and f"{read} " in f"{log[-1]} " and log[-7] != log[-1], (read, log)
            assert len(waited) == 5 and 45 <= sum(waited) <= 75, (read, waited)
            assert not output.exists(), read

        manifest_url = f"https://ghcr.io/v2/{repo}/envoy/manifests/{digest}"
        for read, error in (
            (reads[0][0], f"ERROR: unexpected status from HEAD request to {manifest_url}: 403 Forbidden"),
            (reads[0][0], f"ERROR: failed to copy: httpReadSeeker: failed open: content at https://ghcr.io/v2/{repo}/envoy/blobs/{digest} not found: not found"),
            (reads[0][0], f"{by_tag}\nERROR: failed to do request: Head \"{manifest_url}\": EOF"),
            (reads[2][0], f"ERROR: {envoy}-merge-window@{digest}: not found"),
            (reads[3][0], "ERROR: docker buildx: not found"),
        ):
            result, log, waited = publish_with(FAILED_READ=read, FAILED_TRIES="1", REGISTRY_ERROR=error)
            assert result.returncode != 0 and result.stderr.endswith(f"{error}\n"), (read, result)
            assert f"{read} " in f"{log[-1]} " and log.count(log[-1]) == 1 and waited == [], (read, log, waited)

        other = "sha256:" + "9" * 64
        result, log, waited = publish_with(old_required | {"RELEASE_SHA": selected}, WORKER_DIGEST=other)
        assert result.returncode != 0, result
        assert result.stderr.endswith(f"{worker_image}:test-{selected} holds digest {other}; expected {digest}.\n"), result.stderr
        assert len(log) == 2 and waited == [], (log, waited)

    for arch in ("amd64", "arm64"):
        retired = inputs / f"intake-backlog-image-oci-{arch}" / f"envoy-intake-backlog-{arch}.oci.tar"
        retired.parent.mkdir()
        write_archive(retired, [("index.json", index_json(digest))])
    assert_published(archives)
    assert_signed()
    assert_published(("envoy", "envoy-merge-window"), requirements=dispatch_required)
    assert_signed()
    assert_published(archives.keys() - {"dist"}, current, current_required)
    old_images = archives.keys() - {"dist", "loadtest", "postgres-fixture"}
    assert_published(old_images, old, old_required)
    check_reads_after_a_push()
    amd64, arm64 = [(inputs / archive).parent for archive, _ in archives["loadtest"]]
    for missing in ((amd64, arm64), (amd64,), (arm64,)):
        for artifact in missing:
            artifact.rename(work / artifact.name)
        rejected = run_publisher(**current_required)
        assert rejected.returncode != 0, ("required loadtest archives missing", missing, rejected)
        assert missing[0].name in rejected.stderr and not calls.exists(), rejected
        for artifact in missing:
            (work / artifact.name).rename(artifact)
    postgres = inputs / archives["postgres-fixture"][0][0]

    def assert_no_writes(**overrides):
        rejected = run_publisher(**dict(required, **overrides))
        assert rejected.returncode != 0 and not calls.exists(), rejected
        return rejected

    worker_path, worker_index = archives["worker"][0]
    worker = inputs / worker_path
    first = index_json(digest)
    wrong_digest = "sha256:" + "9" * 64
    second = index_json(wrong_digest)
    ambiguous = f"Expected one {worker_index} member"
    invalid = "Invalid OCI index"
    for entries, message in (
        ([(worker_index, first), (worker_index, second)], ambiguous),
        ([(worker_index, first), (f"./{worker_index}", second)], ambiguous),
        ([(worker_index, first + b"\n" + second)], invalid),
    ):
        write_archive(worker, entries)
        rejected = assert_no_writes(**old_required)
        assert message in rejected.stderr and worker.name in rejected.stderr, rejected

    link = tarfile.TarInfo(worker_index)
    link.type = tarfile.SYMTYPE
    link.linkname = "other.json"
    with tarfile.open(worker, "w") as archive:
        archive.addfile(link)
    rejected = assert_no_writes(**old_required)
    assert invalid in rejected.stderr and worker.name in rejected.stderr, rejected
    write_archive(worker, [(worker_index, first)])

    late_arm64, late_index = archives["envoy-intake-receiver"][-1]
    nats_path, nats_index = archives["ci"][0]
    late = inputs / late_arm64
    conflicting_root = json.dumps({"manifests": json.loads(first)["manifests"],
                                   "Manifests": json.loads(second)["manifests"]}).encode()
    conflicting_digest = json.dumps({"manifests": [{"digest": digest, "Digest": wrong_digest}]}).encode()
    for path, member, index in (
        (worker, worker_index, conflicting_root),
        (inputs / nats_path, nats_index, conflicting_root),
        (late, late_index, conflicting_root),
        (late, late_index, conflicting_digest),
    ):
        write_archive(path, [(member, index)])
        rejected = assert_no_writes(**old_required)
        assert invalid in rejected.stderr and path.name in rejected.stderr, rejected
        write_archive(path, [(member, first)])

    write_archive(late, [(f"{late_index}/decoy", first), (late_index, b"")])
    rejected = assert_no_writes(**old_required)
    assert invalid in rejected.stderr and late.name in rejected.stderr, rejected
    write_archive(late, [(late_index, first)])
    rejected = assert_no_writes(**dict(old_required, LOCAL_LAST_COPY_RC="46"))
    assert "The last archive cannot be staged." in rejected.stderr, rejected

    rejected = assert_no_writes(**dict(old_required, LOCAL_LAST_DIGEST=wrong_digest))
    assert f"{late_arm64} copied digest {wrong_digest}; expected {digest}." in rejected.stderr, rejected
    assert (downloaded / late_arm64).is_file(), "the rejected archive was removed"

    rejected = assert_no_writes(**dict(old_required, LOCAL_TEST_IMAGE_DIGEST=wrong_digest))
    assert f"{worker_path} copied digest {wrong_digest}; expected {digest}." in rejected.stderr, rejected

    assert_no_writes(LOADTEST_REQUIRED="")
    assert_no_writes(IMAGES="")
    assert_no_writes(LOCAL_FIXTURE_COPY_RC="45")
    assert_no_writes(LOCAL_FIXTURE_DIGEST=digest)
    assert_no_writes(WRONG_CONFIG_FOR="arm64")
    assert_no_writes(DIST_REQUIRED="")
    assert_no_writes(LOCAL_DIST_COPY_RC="44")
    assert_no_writes(LOCAL_DIST_DIGEST=digest)
    assert_no_writes(DIST_CONFIG_SHA=old)
    dist = inputs / archives["dist"][0][0]
    dist.write_bytes(b"not a tar archive")
    assert_no_writes()
    dist.unlink()
    assert dist.name in assert_no_writes().stderr
    postgres.write_bytes(b"not a tar archive")
    assert_no_writes()
    postgres.unlink()
    assert postgres.name in assert_no_writes().stderr
    postgres.parent.rmdir()
    assert postgres.name in assert_no_writes().stderr
    for artifact, _ in archives["loadtest"]:
        shutil.rmtree((inputs / artifact).parent)
    assert_published(old_images, old, old_required)
    wrong = run_publisher(**old_required, WORKER_DIGEST=wrong_digest)
    assert wrong.returncode != 0 and f"test-{old} holds digest" in wrong.stderr, wrong


def check_worker_notice_recipes(workflows, work):
    action = yaml.safe_load((workflows.parent / "actions/worker-notice-sources/action.yml").read_text())
    [probe] = [s for s in action["runs"]["steps"] if s.get("id") == "recipe"]
    [stage] = [s for s in action["runs"]["steps"] if s.get("id") == "stage"]
    fixture = work / "worker-source"
    directory = rendered(probe["working-directory"], {"inputs": {"source-directory": str(fixture)}})
    dockerfile = fixture / "packages/daemon/docker/worker.Dockerfile"
    dockerfile.parent.mkdir(parents=True)
    notices_copy = "COPY --from=notices /out/THIRD_PARTY_NOTICES /usr/share/doc/legion/THIRD_PARTY_NOTICES\n"
    for name, recipe, want in (
        ("inline", "FROM scratch AS notices\nRUN assemble-third-party-notices.sh /out/THIRD_PARTY_NOTICES\n", "inline"),
        ("staged", "FROM scratch AS notices\nCOPY --from=worker-notice-sources / /in/\n", "staged"),
        ("missing-notices", "", None),
    ):
        dockerfile.write_text(recipe + (notices_copy if want else "FROM scratch\n"))
        output = work / f"worker-recipe-{name}"
        result = subprocess.run(["bash", "-eo", "pipefail", "-c", probe["run"]], cwd=directory,
                                env=dict(os.environ, GITHUB_OUTPUT=str(output)), capture_output=True, text=True)
        if want:
            assert result.returncode == 0 and output.read_text() == f"mode={want}\n", result
            admitted = eval_expr(stage["if"], {"steps": {"recipe": {"outputs": {"mode": want}}}})[1]
            assert admitted == (want == "staged"), stage["if"]
        else:
            assert result.returncode != 0 and not output.exists(), result


def check_worker_notice_bazel(workflows, work):
    actions = workflows.parent / "actions"
    setup_dir = actions / "setup-bazel"
    install = next(s["run"] for s in yaml.safe_load((setup_dir / "action.yml").read_text())["runs"]["steps"]
                   if "BAZELISK_VERIFY_SHA256" in s.get("run", ""))
    notices = yaml.safe_load((actions / "worker-notice-sources/action.yml").read_text())
    setup = next(s for s in notices["runs"]["steps"] if s.get("uses") == "./.github/actions/setup-bazel")
    stage_step = next(s for s in notices["runs"]["steps"] if s.get("id") == "stage")
    stage = stage_step["run"]
    fixture = work / "notice-bazel"
    commands = fixture / "commands"
    commands.mkdir(parents=True)
    fetch = commands / "curl"
    fetch.write_text("""#!/usr/bin/env python3
import os
import pathlib
import sys

url = sys.argv[-1]
with open(os.environ["FETCH_LOG"], "a") as log:
    print(url, file=log)
source = pathlib.Path(os.environ["ASSETS"]) / url.rsplit("/", 1)[-1]
if not source.is_file():
    sys.exit(22)
if "-o" in sys.argv:
    pathlib.Path(sys.argv[sys.argv.index("-o") + 1]).write_bytes(source.read_bytes())
else:
    sys.stdout.buffer.write(source.read_bytes())
""")
    fetch.chmod(0o755)
    assets = fixture / "assets"
    assets.mkdir()
    launcher = assets / "bazelisk"
    launcher.write_text('''#!/usr/bin/env bash
printf 'wrapper\\n' >> "$BUILDS"
exec "$BAZELISK_HOME/downloads/sha256/$BAZELISK_VERIFY_SHA256/bin/bazel" "$@"
''')
    digests = {}
    for version in ("8.9.0", "8.8.0"):
        asset = assets / f"bazel-{version}"
        asset.write_text(f'''#!/usr/bin/env bash
set -euo pipefail
printf '%s %s\\n' '{version}' "$PWD" >> "$BUILDS"
[[ $1 == build && ${{*: -1}} == //bazel/images:worker_notice_sources ]]
prefix=${{2#--symlink_prefix=}}
mkdir -p "${{prefix}}bin/bazel/images"
tar -cf "${{prefix}}bin/bazel/images/worker-notice-sources.tar" notice
''')
        digests[version] = hashlib.sha256(asset.read_bytes()).hexdigest()
    alternate = assets / "bazel-8.8.0-linux-x86_64"
    machine = commands / "uname"
    machine.write_text("#!/bin/sh\nprintf '%s\\n' x86_64\n")
    machine.chmod(0o755)

    def manifest(directory, version, digest, origin, *, extra=None, binary=None):
        rows = [
            {"name": name, "version": pinned, "digest": digest, "max_time": 30,
             "primary_source": "github-release", "primary": f"https://{origin}/{asset}",
             "primary_member": "", "primary_digest": ""}
            for name, pinned, digest, asset in (
                ("bazelisk", "1.31.0", hashlib.sha256(launcher.read_bytes()).hexdigest(), "bazelisk"),
                ("bazel", version, digest, binary or f"bazel-{version}"),
            )
        ]
        rows[-1] = {**(extra or {}), **rows[-1]}
        (directory / ".github/ci-tools.yaml").write_text(yaml.safe_dump({"tools": rows}, sort_keys=False))

    root = fixture / "workflow"
    selected = root / ".release-source"
    trusted_setup = root / ".github/actions/setup-bazel"
    trusted_setup.mkdir(parents=True)
    (root / ".github/scripts").mkdir()
    (selected / ".github/scripts").mkdir(parents=True)
    for name in ("ci-tools.sh", "release-resolve-version.sh", "release-version-args.jq"):
        shutil.copy(workflows.parent / "scripts" / name, root / ".github/scripts")
    shutil.copyfile(workflows.parent / "release-version-args.json", root / ".github/release-version-args.json")
    for helper in ("home-rc.sh", "downloader.cfg"):
        shutil.copyfile(setup_dir / helper, trusted_setup / helper)
    manifest(root, "8.9.0", digests["8.9.0"], "github.com/example/tools")
    (root / ".bazelversion").write_text("8.9.0\n")
    (selected / "notice").write_text("selected notice\n")
    (selected / "yaml.py").write_text("raise RuntimeError('imported selected code')\n")
    rogue = assets / "rogue-bazel"
    rogue.write_text('#!/bin/sh\ntouch "$GITHUB_WORKSPACE/rogue-ran"\nexit 91\n')
    manifest(selected, "8.9.0", hashlib.sha256(rogue.read_bytes()).hexdigest(), "github.com/other", binary=rogue.name)
    plan = selected / ".github/scripts/release-plan.sh"
    plan.write_text('''#!/bin/sh
printf 'CI_TOOLS_MANIFEST=%s/.github/ci-tools.yaml\\n' "$PWD" >> "$GITHUB_ENV"
''')
    plan.chmod(0o755)
    job_env, job_path, fetch_log = (root / filename for filename in ("env", "path", "fetches"))
    env = dict(os.environ, HOME=str(root), RUNNER_TEMP=str(root), GITHUB_ACTION_PATH=str(trusted_setup),
               GITHUB_WORKSPACE=str(root), GITHUB_ENV=str(job_env), GITHUB_PATH=str(job_path),
               WITH_BAZEL_DIFF="false", PATH=f"{commands}:{os.environ['PATH']}", ASSETS=str(assets),
               FETCH_LOG=str(fetch_log), CI_TOOLS_MANIFEST=str(selected / ".github/ci-tools.yaml"),
               CI_TOOLS_AR_GHCR="", CI_TOOLS_AR_NPM="")
    env.pop("PYTHONSAFEPATH", None)
    job = yaml.safe_load((workflows / "release.yaml").read_text())["jobs"]["worker_image_test"]
    for step in job["steps"]:
        if step.get("id") == "worker_notices":
            break
        if step.get("id") == "version":
            subprocess.run(["bash", "-eo", "pipefail", "-c", step["run"]], cwd=selected, check=True,
                           env=dict(env, GITHUB_OUTPUT=str(root / "plan-output")))
    if job_env.exists():
        env.update(line.split("=", 1) for line in job_env.read_text().splitlines())
    install_env = {k: v.replace("${{ github.workspace }}", str(root)) for k, v in setup.get("env", {}).items()}
    subprocess.run(["bash", "-eo", "pipefail", "-c", install], cwd=root, env=dict(env, **install_env), check=True)
    env.update(line.split("=", 1) for line in job_env.read_text().splitlines())
    env["PATH"] = job_path.read_text().strip() + ":" + env["PATH"]
    env["GITHUB_ACTION_PATH"] = str(actions / "worker-notice-sources")
    cache = Path(env["BAZELISK_HOME"])
    assert not (root / "plan-output").exists(), "selected release plan ran before trusted setup"
    assert not any("github.com/other/" in url for url in fetch_log.read_text().splitlines())

    for name, event, version, defect in (
        ("push", "push", "8.9.0", ""),
        ("same", "workflow_dispatch", "8.9.0", ""),
        ("same-pin-other-manifest", "workflow_dispatch", "8.9.0", ""),
        ("different", "workflow_dispatch", "8.8.0", ""),
        ("bad-pin", "workflow_dispatch", "8.8.0", "pin"),
        ("bad-digest-only", "workflow_dispatch", "8.9.0", "digest"),
        ("shadowed-digest", "workflow_dispatch", "8.9.0", "shadow"),
        ("multiline-digest", "workflow_dispatch", "8.9.0", "multiline"),
        ("bad-checksum", "workflow_dispatch", "8.8.0", "checksum"),
        ("bad-binary", "workflow_dispatch", "8.8.0", "binary"),
    ):
        temp = fixture / name
        temp.mkdir()
        (temp / cache.relative_to(root)).symlink_to(cache, target_is_directory=True)
        output, builds = temp / "out", temp / "builds"
        fetch_log.unlink(missing_ok=True)
        (selected / ".bazelversion").write_text(f"{version}\n")
        if name == "same":
            shutil.copyfile(root / ".github/ci-tools.yaml", selected / ".github/ci-tools.yaml")
        else:
            pinned = "8.9.0" if defect == "pin" else version
            digest = "0" * 64 if defect in ("digest", "shadow") or event == "push" else digests[pinned]
            if defect == "multiline":
                digest += "\ntrailing data"
            extra = {"digest_of": f"description\ndigest\t{digests[pinned]}"} if defect == "shadow" else None
            manifest(selected, pinned, digest, "selected.invalid", extra=extra)
        asset = f"bazel-{version}-linux-x86_64"
        checksum = "0" * 64 if defect == "checksum" else digests[version]
        (assets / f"{asset}.sha256").write_text(f"{checksum}  {asset}\n")
        alternate.write_bytes((assets / ("bazel-8.9.0" if defect == "binary" else "bazel-8.8.0")).read_bytes())
        directory = rendered(stage_step["working-directory"], {"inputs": {"source-directory": str(selected)}})
        result = subprocess.run(["bash", "-eo", "pipefail", "-c", stage], cwd=directory,
                                env=dict(env, GITHUB_EVENT_NAME=event, RUNNER_TEMP=str(temp),
                                         GITHUB_OUTPUT=str(output), BUILDS=str(builds)),
                                capture_output=True, text=True)
        fetches = fetch_log.read_text().splitlines() if fetch_log.exists() else []
        release = f"https://releases.bazel.build/{version}/release/{asset}"
        if defect:
            assert result.returncode == 1 and "::error::" in result.stderr, result
            assert not output.exists() and not builds.exists(), result
            expected = [] if defect in ("pin", "multiline") else [release + ".sha256"]
            if defect == "binary":
                expected.append(release)
            assert fetches == expected, fetches
            continue
        assert result.returncode == 0, result.stderr
        assert fetches == ([release + ".sha256", release] if version == "8.8.0" else []), fetches
        expected_build = [f"{version} {selected}"]
        if event == "push":
            expected_build.insert(0, "wrapper")
        assert builds.read_text().splitlines() == expected_build
        outputs = dict(line.split("=", 1) for line in output.read_text().splitlines())
        contexts = rendered(notices["outputs"]["build-contexts"]["value"], {"steps": {"stage": {"outputs": outputs}}})
        context = contexts.partition("worker-notice-sources=")[2]
        assert context and (Path(context) / "notice").read_text() == "selected notice\n"
    assert not (root / "rogue-ran").exists()


def check_listener_smoke_source(workflows, work):
    job = run_job("release.yaml", "envoy_image_test", lambda name: yaml.safe_load((workflows / name).read_text()))
    [test] = [s for s in job["steps"] if s.get("name") == "Container smoke test (testcontainers)"]
    commands = work / "listener-bin"
    commands.mkdir()
    go = commands / "go"
    go.write_text('#!/bin/sh\nprintf "%s\\n" "$GITHUB_SHA" "$*"\n')
    go.chmod(0o755)
    source = work / "listener-source" / test["working-directory"]
    (source / "scripts").mkdir(parents=True)
    stamp = source / "scripts/nats-server-stamp.sh"
    stamp.write_text("#!/bin/sh\necho -stamp-of-the-selected-tree\n")
    stamp.chmod(0o755)
    selected, event = "7" * 40, "8" * 40
    result = subprocess.run(["bash", "-e", "-c", test["run"]], cwd=source, capture_output=True, text=True, check=True,
                            env=dict(os.environ, RELEASE_SHA=selected, GITHUB_SHA=event,
                                     PATH=f"{commands}:{os.environ['PATH']}"))
    assert result.stdout.splitlines() == [
        selected, "test -stamp-of-the-selected-tree -tags smoke,testhooks -v -timeout 5m ./internal/smoke/"], result


WORKER_PROBE_CHANGES = {
    "disabled": (lambda steps, probe: [*steps[:probe], steps[probe] | {"if": "${{ false }}"}, *steps[probe + 1:]],
                 "passed the tool-shutdown probe 0 times"),
    "after upload": (lambda steps, probe: [*steps[:probe], *steps[probe + 1:], steps[probe]],
                     "uploaded the worker archive before it passed the tool-shutdown probe"),
}


class ReleaseWorkflowTestCase(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls._shared = tempfile.TemporaryDirectory()
        cls.fixtures = ReleaseFixtures(Path(cls._shared.name) / "fixtures")

    @classmethod
    def tearDownClass(cls):
        cls._shared.cleanup()

    def setUp(self):
        self._tmp = tempfile.TemporaryDirectory()
        self.work = Path(self._tmp.name)

    def tearDown(self):
        self._tmp.cleanup()

    def world(self, name):
        return ReleaseWorld(self.work / name, self.fixtures)

    def assert_infra_notes(self, run, planned):
        notes = (run.root / "events.envoy-infra-v66.7.8.md").read_text()
        self.assertRegex(notes, "".join((
            r"\A## Before you apply\n\n[^#]*\n\n",
            re.escape(planned), rf"## AWS provider\n\n[^#]*{re.escape(PROVIDER_TAG)}\)\.\n\Z",
        )))
        self.assertEqual(notes.count("Frozen"), planned.count("Frozen"))

    def assert_probed_before_upload(self, run, job):
        archive = str(run.root / job / "temp" / "worker.oci.tar")
        rows = run.ledger()
        probes = [index for index, row in enumerate(rows) if row == ("worker-probe", archive)]
        uploads = [index for index, row in enumerate(rows) if row[:3] == ("upload", job, "worker-oci")]
        self.assertEqual((len(probes), len(uploads)), (1, 1), f"{run.name}: {job} passed the tool-shutdown probe {len(probes)} times "
                         f"and uploaded the worker archive {len(uploads)} times, want once each")
        self.assertLess(probes[0], uploads[0], f"{run.name}: {job} uploaded the worker archive before it passed the tool-shutdown probe")

    def run_changing_worker_probe(self, name, job, change, **options):
        original = load_workflow

        def load(filename):
            document = copy.deepcopy(original(filename))
            if filename == "release.yaml":
                steps = list(document["jobs"][job]["steps"])
                [probe] = [index for index, step in enumerate(steps) if "worker-image-check.sh" in step.get("run", "")]
                document["jobs"][job]["steps"] = change(steps, probe)
            return document
        with mock.patch(f"{__name__}.load_workflow", load):
            return WorkflowRun(name, self.world(name), **options)

    def assert_probe_changes_refused(self, job, changes, **options):
        for change in changes:
            with self.subTest(probe=change):
                alter, refusal = WORKER_PROBE_CHANGES[change]
                run = self.run_changing_worker_probe(f"{job}-probe-{change.replace(' ', '-')}", job, alter, **options)
                with self.assertRaisesRegex(AssertionError, refusal):
                    self.assert_probed_before_upload(run, job)


class ReleaseWorkflowsTest(ReleaseWorkflowTestCase):
    def test_legion_cli_distribution_resolves_public_version(self):
        for name, packages, prior_is_head, version in (
            ("assets-release", (), False, "0.4.3"),
            ("assets-reuse", (), True, "0.4.2"),
            ("npm-release", cli_packages(), False, "1.0.1"),
        ):
            with self.subTest(name=name):
                world = self.world(name)
                world.tag("legion-cli-v0.4.2", world.source_sha if prior_is_head else world.base_sha)
                world.set_release("legion-cli-v0.4.2")
                checkout = world.root / "checkout"
                checkout.mkdir()
                self.fixtures.checkout(checkout, world.origin, world.source_sha)
                events = world.root / "events"
                events.touch()
                env = os.environ | {
                    "PATH": f"{world.seed / 'bin'}:{world.seed / 'host'}",
                    "GITHUB_REPOSITORY": GITHUB_REPOSITORY, "RELEASES": str(world.releases), "EVENTS": str(events),
                }
                args = [arg for package in packages for arg in ("--npm", package)]
                result = subprocess.run([
                    str(SCRIPTS / "release-plan.sh"), "legion-cli-v", "packages/pi-envoy", str(world.root / "notes"),
                    "--resolve-public-only", *args, "--patch-path", "packages/pi-envoy/source", "--", "packages/pi-envoy/source",
                ], cwd=checkout, env=env, capture_output=True, text=True)
                self.assertEqual(result.returncode, 0, result.stderr)
                plan = dict(line.split("=", 1) for line in result.stdout.splitlines())
                self.assertEqual(plan.get("resolved_version"), version, plan)
                self.assertEqual(plan["skip"], "true" if prior_is_head else "false")
                self.assertCountEqual(events.read_text().splitlines(), [f"npm-view\t{package}" for package in packages])

    def test_frozen_plan_order_and_artifact_isolation(self):
        world = self.world("frozen")
        replaced = b'#!/bin/sh\nprintf "replaced\\t%s\\n" "$1" >> "$EVENTS"\n'
        plant = {name: lambda files: files | {".github/scripts/release-create.sh": replaced} for name in ("nats-hub-oci", "postgres-fixture-oci")}
        run = WorkflowRun("all-reserved", world, plant=plant)
        run.assert_published(*PLUGIN_GROUPS, "worker", *LEGION_GROUPS, *ENVOY_GROUPS, "infra", "nats", "postgres")
        self.assert_probed_before_upload(run, "worker_image")
        image = "ghcr.io/cybermonklabs/legion/ci"
        self.assertEqual(run.ledger("inspect"), [("inspect", f"docker://{image}:postgres-fixture-sha-{run.sha}"),
                                                  ("inspect", f"docker://{image}@{POSTGRES_DIGEST}")])
        self.assertIn(("attest-image", image, IMAGE_DIGEST), run.ledger("attest-image"))
        self.assertIn(("attest-image", image, POSTGRES_DIGEST), run.ledger("attest-image"))
        self.assertEqual(run.ledger("replaced"), [])
        for job in ("ref", "render", "upload"):
            self.assertEqual(run.job_results[f"plan_and_reserve/{job}"]["result"], "skipped")
        self.assertNotIn("dispatch-grants", run.artifacts)
        self.assertTrue({"legion-envoy-amd64", "legion-envoy-merge-bot-check-amd64"} <= set(run.artifacts))
        self.assertEqual(run.ledger("reserve"), [("reserve", prefix + version) for prefix, version, *_ in FAMILIES.values()])
        self.assertEqual(world.tag_commit(PROVIDER_TAG), world.base_sha)
        self.assertNotEqual(world.base_sha, run.sha)
        calls = [shlex.split(line) for line in run.planned.read_text().splitlines()]
        self.assertEqual(Counter(call[0] for call in calls), Counter(row[0] for row in FAMILIES.values()))
        inputs = {call[0]: call[3:] for call in calls}
        for workflow_name in ("release.yaml", "dispatch-grant-backfill.yaml"):
            self.assertEqual([key for key in (load_workflow(workflow_name).get("env") or {}) if key.endswith("_VERSION_ARGS")], [])
        for family, (prefix, _, _, uses_args, _) in FAMILIES.items():
            if uses_args:
                entry = load_version_args()[family]
                self.assertTrue(set(entry["patch_paths"]) <= set(entry["paths"]), family)
                pre_build = entry.get("pre_build")
                if pre_build:
                    self.assertTrue(
                        (SCRIPTS.parents[1] / pre_build).is_file(),
                        f"{family}: pre_build script does not exist: {pre_build}",
                    )
                self.assertEqual(inputs[prefix], version_args(family))
        self.assertTrue({f"fixture-dependency/{target}/" for target in ("linux-amd64", "linux-arm64", "darwin-amd64", "darwin-arm64")} <= set(inputs["envoy-infra-v"]))
        targets = json.loads((WORKFLOWS.parent / "go-release-targets.json").read_text())["legion"]
        [assets] = [row[2:] for row in run.ledger("assets") if row[1] == "legion-v11.2.3"]
        self.assertEqual(set(assets), {"assets/SHA256SUMS", *(f"assets/legion-{target.replace('/', '-')}.tar.gz" for target in targets)})
        infra_targets = json.loads((WORKFLOWS.parent / "envoy-infra-targets.json").read_text())["envoy-infra"]
        [infra_assets] = [row[2:] for row in run.ledger("assets") if row[1] == "envoy-infra-v66.7.8"]
        self.assertEqual(set(infra_assets), {"infra-assets/SHA256SUMS", *(
            name for target in infra_targets for name in (
                f"infra-assets/pulumi-resource-envoy-infra-v66.7.8-{target.replace('/', '-')}.tar.gz",
                f"infra-assets/envoy-infra-{target.replace('/', '-')}.tar.gz"))})
        self.assertEqual(len(infra_assets), 1 + 2 * len(infra_targets))
        [assets] = [row[2:] for row in run.ledger("assets") if row[1] == "legion-envoy-v22.3.4"]
        self.assertTrue({"assets/SHA256SUMS", "assets/dispatch-grant.json", "assets/listener-grant.json"} <= set(assets), assets)
        self.assertEqual({name: content for files in run.artifacts.values() for name, content in files.items() if name.endswith("-grant.json")},
                         {"dispatch-grant.json": b"dispatch", "listener-grant.json": b"listeners"})
        self.assertEqual(Counter(row[1:] for row in run.ledger("consume")), Counter([
            *(("legion", target, "11.2.3", "33.4.5", "44.5.6") for target in targets), ("legion-smoke", "linux/amd64", "11.2.3", "33.4.5", "44.5.6"),
            ("release-claude-envoy-check-packed.sh", "55.6.7"), ("release-codex-envoy-check-packed.sh", "56.7.8"),
            ("agent-secrets", "legion-envoy-v22.3.4"),
            *(("envoy-infra", "66.7.8", target) for target in infra_targets), ("envoy-infra-smoke", "linux/amd64", "66.7.8"),
        ]))
        self.assertEqual(json.loads(run.results["plan_and_reserve"]["outputs"]["plan"]).get("contract_order"), "v1:fixture")
        self.assertEqual(run.ledger("contract-stamp"), [("contract-stamp", "plan_releases")])
        checkouts = run.ledger("checkout")
        self.assertEqual({row[2] for row in checkouts if row[1] != "daemon_rollback"}, {"1"}, checkouts)
        self.assertEqual([row[2:] for row in checkouts if row[1] == "daemon_rollback"], [("0", "blob:none")] * 2, checkouts)
        self.assertEqual(Counter(row[1:] for row in run.ledger("stamp")), Counter([
            *(("legion", target, "v1:fixture") for target in targets), ("legion-smoke", "linux/amd64", "v1:fixture"),
        ]))
        [worker] = run.ledger("worker-input")
        self.assertTrue({"PI_ENVOY_VERSION=33.4.5", "PI_LEGION_VERSION=44.5.6",
                          "PI_DISPATCH_VERSION=77.8.9",
                          "org.opencontainers.image.version=11.2.3"} <= set(worker))
        self.assertIn("LEGION_CONTRACT_ORDER=v1:fixture", worker)
        [dist] = run.ledger("dist-input")
        self.assertEqual(dist[1:3], (run.sha, run.sha))
        self.assertTrue(dist[3].startswith("worker-notice-sources="))
        self.assertIn(f"LEGION_REVISION={run.sha}", dist)
        self.assertIn("LEGION_CONTRACT_ORDER=v1:fixture", dist)
        self.assertTrue({"PI_ENVOY_VERSION=33.4.5", "PI_LEGION_VERSION=44.5.6", "PI_DISPATCH_VERSION=77.8.9"} <= set(dist))
        self.assertEqual(run.ledger("dist-archive"), [("dist-archive", run.sha, run.sha, "11.2.3")])
        rows = run.ledger()
        dist_tag = f"{DIST_IMAGE}:11.2.3"
        [(_, signer)] = run.ledger("dist-signer")
        guide = (SCRIPTS.parents[1] / "docs/kubernetes/worker-image.md").read_text().split("## Distribution image\n", 1)[1]
        [documented_signer] = re.findall(
            r"--cert-identity 'https://github\.com/cybermonklabs/legion/\.github/workflows/([^']+)@refs/heads/main'", guide
        )
        self.assertEqual(signer, documented_signer)
        dist_read = ("dist-check", dist_tag, signer, run.sha)
        reserve_end = max(map(rows.index, run.ledger("reserve")))
        self.assertLess(reserve_end, min(map(rows.index, run.ledger("consume"))))
        self.assertLess(reserve_end, min(map(rows.index, run.ledger("index"))))
        order = [max(map(rows.index, run.ledger("npm")))] + [rows.index(row) for row in (
            ("attest", WORKER_IMAGE), *expected_effects(run.sha)["worker"], *expected_effects(run.sha)["worker_version"],
            ("attest", "assets/*.tar.gz"), *expected_effects(run.sha)["legion_release"],
            dist_read, ("attest", DIST_IMAGE), ("image", dist_tag),
        )]
        self.assertEqual(order, sorted(order))
        self.assertEqual(run.ledger("dist-check"), [dist_read, dist_read])
        self.assertIn(dist_read, rows[order[-1] + 1:])
        for family, (prefix, version, *_) in FAMILIES.items():
            if family != "envoy_infra":
                self.assertTrue((run.root / f"events.{prefix}{version}.md").read_text().startswith(f"Frozen {prefix} notes: {version}\n"))
        self.assert_infra_notes(run, "Frozen envoy-infra-v notes: 66.7.8\n\n")
        self.assertIn(IMAGE_DIGEST, (run.root / "events.legion-v11.2.3.md").read_text())
        before = len(run.ledger())
        run.rerun_call("publish")
        retried = run.ledger()[before:]
        self.assertIn(dist_read, retried)
        self.assertNotIn(("attest", DIST_IMAGE), retried)
        self.assertNotIn(("image", dist_tag), retried)
        self.assert_probe_changes_refused("worker_image", WORKER_PROBE_CHANGES, plant=plant)

    def test_nats_attestation_does_not_hide_a_missing_source_tag(self):
        def already_attested(run):
            run.base["FIXTURE_NATS_ATTESTED"] = "true"

        run = WorkflowRun("nats-attested", self.world("nats-attested"),
                          on_before_job={"infra_publish/publish": already_attested})
        image = "ghcr.io/cybermonklabs/legion/ci"
        tag = f"{image}:nats-hub-sha-{run.sha}"
        [(_, layout, staged_digest)] = run.ledger("nats-stage")
        self.assertEqual(staged_digest, IMAGE_DIGEST)
        self.assertFalse(Path(layout).parent.exists())
        self.assertEqual(run.ledger("nats-check"), [("nats-check", tag)])
        self.assertEqual(run.ledger("image").count(("image", tag)), 1)
        self.assertNotIn(("attest-image", image, IMAGE_DIGEST), run.ledger("attest-image"))
        run.rerun_call("infra_publish")
        self.assertEqual(run.ledger("nats-check"), [("nats-check", tag), ("nats-check", tag)])
        self.assertEqual(run.ledger("image").count(("image", tag)), 1)
        self.assertNotIn(("attest-image", image, IMAGE_DIGEST), run.ledger("attest-image"))
        self.assertEqual(run.ledger("nats-push-attempt"),
                         [("nats-push-attempt", f"docker://{tag}", f"oci:{layout}")])

    def test_wrong_nats_archive_never_attempts_registry_copy(self):
        archive, digest = single_platform_oci_archive()
        self.assertNotEqual(digest, IMAGE_DIGEST)
        run = WorkflowRun("nats-wrong-archive", self.world("nats-wrong-archive"),
                          plant={"nats-hub-oci": lambda _: {"nats-hub.oci.tar": archive}})
        job = "infra_publish/publish"
        self.assertEqual(run.job_results[job]["result"], "failure")
        self.assertEqual(run.ledger("nats-push-attempt"), [])
        image = "ghcr.io/cybermonklabs/legion/ci"
        self.assertNotIn(("image", f"{image}:nats-hub-sha-{run.sha}"), run.ledger("image"))
        [(_, layout, staged_digest)] = run.ledger("nats-stage")
        self.assertEqual(staged_digest, digest)
        self.assertFalse(Path(layout).parent.exists())
        [(_, _, step, error)] = [row for row in run.ledger("failure") if row[1] == job]
        self.assertEqual(step, "Push the NATS image")
        self.assertIn(f"NATS archive has digest {digest}; expected {IMAGE_DIGEST}.", error)
        self.assertNotIn(("attest-image", image, IMAGE_DIGEST), run.ledger("attest-image"))

    def test_stopped_batches_publish_nothing(self):
        tag = "pi-envoy-v33.4.5"
        for name, options in (
            ("plan-failed", dict(unplanned=["claude_envoy"])),
            ("reserve-refused", dict(answers={tag: (1, "")})),
            ("reserve-failed-after-state", dict(answers={tag: (1, "state=reserved\\n")})),
            ("reserve-silent", dict(answers={tag: (0, "")})),
            ("reserve-unknown", dict(answers={tag: (0, "state=skipped\\n")})),
            ("reserve-repeated", dict(answers={tag: (0, "state=reserved\\nstate=reserved\\n")})),
            ("cancelled-before-reservation", dict(cancel_after="plan_and_reserve/plan_releases")),
            ("cancelled-after-reservation", dict(cancel_after="plan_and_reserve")),
            ("wrong-ref", dict(ref="refs/heads/MAIN")),
            ("other-workflow", dict(on_before_job={"plan_and_reserve": lambda run: run.base.update(
                GITHUB_WORKFLOW_REF="example/project/.github/workflows/ci.yaml@refs/heads/main")})),
        ):
            with self.subTest(name=name):
                run = WorkflowRun(name, self.world(name), **options)
                run.assert_published()
                self.assertEqual(run.ledger("consume", "worker-input"), [])
                self.assertNotIn("postgres-fixture-oci", run.artifacts)
        world = self.world("targets-unread")
        world.missing = {world.source_sha: (".github/go-release-targets.json",)}
        run = WorkflowRun("targets-unread", world)
        run.assert_published()
        self.assertEqual(run.ledger("reserve", "consume", "worker-input"), [])

    def test_only_the_newest_push_waits_and_a_manual_run_shares_no_group(self):
        self.assertEqual(release_runs([
            ("100", "push"), ("101", "push"), ("102", "workflow_dispatch"), ("103", "push"),
            ("104", "workflow_dispatch"), ("105", "push"),
        ]), {
            "release-packages-main": (["100", "105"], ["101", "103"]),
            "release-packages-102": (["102"], []),
            "release-packages-104": (["104"], []),
        })

    def test_an_urgent_push_starts_beside_the_push_under_way_and_only_the_newest_urgent_one_waits(self):
        urgent = "fix(daemon): repair production (#7)\n\nTrain-Run: 41\nTrain-Member: #7 " + "a" * 40 + "\nRelease-Lane: urgent"
        self.assertEqual(release_runs([
            ("100", "push"), ("101", "push", urgent), ("102", "push"),
            ("103", "push", "fix: a (#8)\r\n\r\nTrain-Member: #8 " + "b" * 40 + "\r\nRelease-Lane: urgent\r\n"),
            ("104", "workflow_dispatch"), ("105", "push", "docs: name Release-Lane: urgent in a sentence (#9)"),
            ("106", "push", "docs: copy a description (#12)\n\n```\nRelease-Lane: urgent\n```"),
            ("107", "push", "fix: b (#10)\n\nrelease-lane: URGENT"),
            ("108", "push", "fix: c (#11)\n\nRelease-Lane: urgent\nCo-authored-by: A <a@example.invalid>"),
        ]), {
            "release-packages-main": (["100", "108"], ["102", "105", "106"]),
            "release-packages-main-urgent": (["101", "107"], ["103"]),
            "release-packages-104": (["104"], []),
        })

    def test_a_release_finishes_while_pushes_arrive_and_the_next_one_carries_them_all(self):
        world = self.world("arrivals")
        world.tag("pi-envoy-v1.0.0", world.base_sha)
        world.set_release("pi-envoy-v1.0.0")
        skip = [family for family in FAMILIES if family != "pi_envoy"]
        stages = ("plan_and_reserve/plan_releases", "plan_and_reserve/reserve_releases", "publish")
        shas = self.fixtures.shas
        waiting = [shas[1]]
        for version, previous, arrivals, released in (
            ("1.0.1", "1.0.0", 3, shas[1:2]),
            ("1.0.2", "1.0.1", 3, shas[2:5]),
            ("1.0.3", "1.0.2", 0, shas[5:8]),
        ):
            source, pushed = waiting[0], []
            run = WorkflowRun(version, world, sha=source, real_plan=True, skipped=skip, on_before_job={
                stage: lambda _run: pushed.append(world.commit()) for stage in stages[:arrivals]})
            self.assertEqual(run.ledger("unanswered"), [], version)
            self.assertEqual(run.ledger("release"), [("release", f"pi-envoy-v{version}")], run.ledger("failure"))
            self.assertEqual(json.loads(run.results["plan_and_reserve"]["outputs"]["plan"])["pi_envoy"]["previous"], previous)
            before, after = (world.tag_commit(f"pi-envoy-v{name}") for name in (previous, version))
            self.assertEqual(self.fixtures.git("rev-list", "--reverse", f"{before}..{after}").split(), released, version)
            (running, *waiting), _ = release_runs([(sha, "push") for sha in (source, *pushed)])["release-packages-main"]
            self.assertEqual(running, source, version)
        self.assertEqual(waiting, [])


class ReleaseWorkflowReservationTest(ReleaseWorkflowTestCase):
    def test_locks_hold_only_reservation_and_shared_pointer_writes(self):
        # Planning and reservation share one queue. Each signer queues its own versioned writes
        # (npm latest, Listener latest, the exact-tag guard before a release) in a queue of its own,
        # and pushes content-addressed images outside those queues.
        queued = {"cancel-in-progress": False, "queue": "max"}
        self.assertEqual(inner_queues(), {
            "release.yaml/plan_and_reserve": {"group": "release-production", **queued},
            "aws-provider.yaml/reserve": {"group": "release-production", **queued},
            "worker-image.yaml/publish": {"group": "release-publish-worker", **queued},
            "worker-image.yaml/publish_worker": {"group": "release-publish-legion", **queued},
            "release-envoy-listener.yaml/publish": {"group": "release-publish-listener", **queued},
            "release-envoy-infra.yaml/publish": {"group": "release-publish-infra", **queued},
        })
        placed = {
            "worker-image.yaml": {
                "Publish Pi Envoy": "publish", "Publish Pi Legion": "publish", "Publish Pi Dispatch": "publish",
                "Publish Claude Envoy to npm": "publish", "Publish Codex Envoy to npm": "publish",
                "Publish the Claude Envoy release": "publish", "Publish the Codex Envoy release": "publish",
                "Publish Pi Cipher": "publish", "Publish Claude Code Cipher": "publish", "Publish Codex Cipher": "publish",
                "Publish Claude Code Dispatch": "publish", "Publish Codex Dispatch": "publish",
                "Publish the attested worker commit tag": "publish_worker",
                "Tag the verified worker image with the Legion version": "publish_worker", "Publish Legion": "publish_worker",
            },
            "release-envoy-listener.yaml": {
                "Tag the attested commit indexes": "publish_indexes",
                "Tag the verified Listener image": "publish",
                "Publish the Listener archives and grants": "publish", "Advance the latest Listener image": "publish",
            },
        }
        for filename, steps in placed.items():
            jobs = load_workflow(filename)["jobs"]
            found = {step["name"]: name for name, job in jobs.items() for step in job.get("steps", []) if step.get("name") in steps}
            self.assertEqual(found, steps, filename)
        self.assertEqual(load_workflow("worker-image.yaml")["jobs"]["publish_worker"]["needs"], "publish")
        listener = load_workflow("release-envoy-listener.yaml")["jobs"]["publish"]
        self.assertEqual(listener["needs"], "publish_indexes")
        self.assertIn("needs.publish_indexes.outputs.digest != ''", listener["if"])
        worker = load_workflow("worker-image.yaml")["jobs"]["publish_worker"]["steps"]
        order = [step.get("id") for step in worker]
        self.assertLess(order.index("worker"), order.index("legion_source"))
        self.assertLess(order.index("legion_source"), order.index("worker_version"))
        for step in worker[order.index("worker_version"):]:
            if step.get("id") in ("worker_version", "legion_attest") or step.get("name") == "Publish Legion":
                self.assertIn("steps.legion_source.outputs.current == 'true'", step["if"], step)

    def test_listener_index_publishers_run_after_reservation_without_a_signer_queue(self):
        filename = "release-envoy-listener.yaml"
        listener = load_workflow(filename)
        publishers = {
            name: job for name, job in listener["jobs"].items()
            if any("release-publish-index.sh" in step.get("run", "") for step in job.get("steps", []))
        }
        self.assertTrue(publishers, f"{filename} has no index publisher")
        self.assertNotIn("concurrency", listener, filename)
        for name, job in publishers.items():
            self.assertNotIn("concurrency", job, f"{filename}/{name}")

        callers = {
            name: job for name, job in load_workflow("release.yaml")["jobs"].items()
            if job.get("uses") == f"./.github/workflows/{filename}"
        }
        self.assertTrue(callers, f"release.yaml does not call {filename}")
        for name, job in callers.items():
            with self.subTest(caller=name):
                self.assertNotIn("concurrency", job)
                needs = job.get("needs", [])
                self.assertIn("plan_and_reserve", [needs] if isinstance(needs, str) else needs)

    def test_backfill_dispatch_is_separate_from_each_release_run(self):
        config = load_workflow("dispatch-grant-backfill.yaml")["concurrency"]
        self.assertEqual(set(config), {"group", "cancel-in-progress"})
        self.assertIs(config["cancel-in-progress"], False)
        event_groups = [
            rendered(config["group"], {"github": {"event_name": event, "run_id": run_id}})
            for event, run_id in (("workflow_dispatch", 1), ("push", 2), ("workflow_dispatch", 3), ("push", 4))
        ]
        self.assertEqual(event_groups, ["dispatch-grant-backfill", "dispatch-grant-backfill-release-2",
                                        "dispatch-grant-backfill", "dispatch-grant-backfill-release-4"])
        self.assertEqual(simulate_queue(config, ["active", "older", "newer"]), (["active", "newer"], ["older"]))

    def test_direct_backfill_checks_main_with_exact_case_and_cannot_reserve_tags(self):
        dispatch_inputs = workflow_on(load_workflow("dispatch-grant-backfill.yaml"))["workflow_dispatch"]["inputs"]
        self.assertEqual({name: (spec["type"], spec["required"], spec.get("default"))
                          for name, spec in dispatch_inputs.items()},
                         {"first": ("string", True, None), "request_id": ("string", False, "")})
        for name, ref, caller, render_result in (
            ("direct-main", "refs/heads/main", "dispatch-grant-backfill.yaml", "failure"),
            ("wrong-case", "refs/heads/MAIN", "dispatch-grant-backfill.yaml", "skipped"),
            ("wrong-caller", "refs/heads/main", "other.yaml", "skipped"),
        ):
            with self.subTest(name=name):
                run = WorkflowRun(name, self.world(name), "dispatch-grant-backfill.yaml",
                                  event="workflow_dispatch", ref=ref, failures=["render"],
                                  workflow_ref=f"example/project/.github/workflows/{caller}@{ref}")
                self.assertEqual(run.results["ref"]["outputs"]["main"], "true" if name == "direct-main" else "false")
                self.assertEqual(run.results["render"]["result"], render_result)
                for job in ("upload", "plan_releases", "reserve_releases"):
                    self.assertEqual(run.results[job]["result"], "skipped")
                self.assertEqual(run.ledger("reserve"), [])
                self.assertFalse(any(row[-1] == "write token" for row in run.ledger("exposed")))

    def test_backfill_renders_a_release_older_than_the_renderer_with_the_first_one(self):
        [render] = [step["run"] for step in load_workflow("dispatch-grant-backfill.yaml")["jobs"]["render"]["steps"]
                    if step.get("name") == "Render each release's document at its own commit"]
        repo, temp = self.work / "repo", self.work / "temp"
        renderer = repo / "packages/envoy/cmd/dispatch-grant/main.go"
        renderer.parent.mkdir(parents=True)
        temp.mkdir()
        env = {key: value for key, value in os.environ.items() if not re.match(r"(GIT|GH|GITHUB|LEGION)_", key)} | {
            "GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_NOSYSTEM": "1", "RUNNER_TEMP": str(temp), "PATH": f"{temp}:{os.environ['PATH']}"}
        def git(*args):
            subprocess.run(["git", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", *args], cwd=repo, env=env, check=True)
        git("init", "-q", "-b", "main")
        (repo / "packages/envoy/go.mod").write_text("module fixture\n")
        for tag, source in (("legion-envoy-v1.0.0", None), ("legion-envoy-v1.1.0", "first"), ("legion-envoy-v1.2.0", "later")):
            if source:
                renderer.write_text(source)
            git("add", ".")
            git("commit", "-qm", tag)
            git("tag", tag)
        (temp / "releases").write_text("legion-envoy-v1.0.0\nlegion-envoy-v1.2.0\n")
        go = temp / "go"
        go.write_text('#!/bin/sh\ncat "$3/main.go" > "$4"\n')
        go.chmod(0o755)
        subprocess.run(["bash", "-e", "-o", "pipefail", "-c", render], cwd=repo, env=env, check=True, capture_output=True)
        self.assertEqual({path.parent.name: path.read_text() for path in (temp / "grants").glob("*/dispatch-grant.json")},
                         {"legion-envoy-v1.0.0": "first", "legion-envoy-v1.2.0": "later"})

    def test_a_release_made_public_after_the_locked_worker_job_stops_the_worker_and_legion(self):
        world = self.world("worker-after-lock")
        newer = world.commit()
        def cover(_run):
            prefix, version, *_ = FAMILIES["legion"]
            tag = prefix + version.rsplit(".", 1)[0] + ".99"
            world.tag(tag, newer)
            world.set_release(tag)
        run = WorkflowRun("worker-after-lock", world, on_before_job={"publish/publish_worker": cover})
        run.assert_published(*PLUGIN_GROUPS, *ENVOY_GROUPS, "infra", "nats", "postgres")
        self.assertEqual(run.job_results["publish/publish_worker"]["result"], "success")

    def test_a_release_made_public_after_the_listener_indexes_stops_the_listener_version(self):
        world = self.world("listener-after-indexes")
        newer = world.commit()
        def cover(_run):
            prefix, version, *_ = FAMILIES["legion_envoy"]
            tag = prefix + version.rsplit(".", 1)[0] + ".99"
            world.tag(tag, newer)
            world.set_release(tag)
        run = WorkflowRun("listener-after-indexes", world, on_before_job={"envoy_publish/publish": cover})
        run.assert_published(*PLUGIN_GROUPS, "worker", *LEGION_GROUPS, "listener", "infra", "nats", "postgres")
        self.assertEqual(run.job_results["envoy_publish/publish_indexes"]["result"], "success")
        self.assertEqual(run.job_results["envoy_publish/publish"]["result"], "success")

    def test_exact_tag_failure_and_guard_failure_precede_all_dependent_writes(self):
        for kind in ("missing", "moved", "guard-failed"):
            with self.subTest(kind=kind):
                world = self.world(kind)
                def tamper(_run):
                    for family in FAMILIES:
                        tag = FAMILIES[family][0] + FAMILIES[family][1]
                        if kind == "missing":
                            world.delete_tag(tag)
                        elif kind == "moved":
                            world.tag(tag, world.base_sha)
                run = WorkflowRun(kind, world, on_before_job={"envoy_publish": tamper},
                                  failures=["publish/publish:source"] if kind == "guard-failed" else [])
                if kind == "guard-failed":
                    run.assert_published(*ENVOY_GROUPS, "infra", "nats", "postgres")
                else:
                    run.assert_published("nats", "postgres")
                    self.assertEqual(run.job_results["publish/publish"]["result"], "failure")
                    self.assertEqual(run.job_results["publish/publish_worker"]["result"], "skipped")
                    self.assertEqual(run.job_results["envoy_publish/publish_indexes"]["result"], "failure")
                    self.assertEqual(run.job_results["envoy_publish/publish"]["result"], "skipped")
                    self.assertEqual(run.job_results["infra_publish/publish"]["result"], "failure")
                self.assertNotIn(("attest", WORKER_IMAGE), run.ledger("attest"))

    def test_atomic_queue_distinct_versions_newer_finishes_first_and_failed_reservation_recovery(self):
        arrivals = ["active", "wait-1", "wait-2", "wait-3"]
        queues = inner_queues()
        for scope, config in queues.items():
            self.assertEqual(simulate_queue(config, arrivals), (arrivals, []), scope)
            for control in ({"group": config["group"]}, config | {"queue": "single"}):
                self.assertEqual(simulate_queue(control, arrivals), (["active", "wait-3"], ["wait-1", "wait-2"]), scope)
        shared = queues["release.yaml/plan_and_reserve"]
        self.assertEqual(shared, queues["aws-provider.yaml/reserve"])
        entries = ["release:plan", "aws:reserve", "release:next-plan"]
        self.assertEqual(simulate_queue(shared, entries), (entries, []))
        world = self.world("race")
        world.tag("pi-envoy-v1.0.0", world.base_sha)
        world.set_release("pi-envoy-v1.0.0")
        skip = [family for family in FAMILIES if family != "pi_envoy"]
        failed = WorkflowRun("failed-build", world, real_plan=True, skipped=skip, failures=["pi_envoy_build"])
        self.assertEqual(world.tag_commit("pi-envoy-v1.0.1"), failed.sha)
        self.assertEqual(failed.ledger("npm", "release"), [])
        old_sha, new_sha = world.commit(), world.commit()
        finished = {}
        def newer_first(_older):
            finished["newer"] = WorkflowRun("newer", world, sha=new_sha, real_plan=True, skipped=skip)
        older = WorkflowRun("older", world, sha=old_sha, real_plan=True, skipped=skip, on_before_job={"publish": newer_first})
        self.assertEqual(world.tag_commit("pi-envoy-v1.0.2"), old_sha)
        self.assertEqual(world.tag_commit("pi-envoy-v1.0.3"), new_sha)
        self.assertIn(("release", "pi-envoy-v1.0.3"), finished["newer"].ledger("release"))
        self.assertEqual(older.ledger("npm", "release"), [])
        before = len(older.ledger("npm", "release"))
        older.rerun_call("publish")
        self.assertEqual(older.ledger("npm", "release")[before:], [])
        split_world = self.world("split")
        split_world.tag("pi-envoy-v1.0.0", split_world.base_sha)
        split_world.set_release("pi-envoy-v1.0.0")
        other = split_world.commit()
        split = WorkflowRun("collision", split_world, real_plan=True, skipped=skip,
                            on_before_job={"plan_and_reserve/reserve_releases": lambda _run: split_world.tag("pi-envoy-v1.0.1", other)})
        self.assertEqual(split.results["plan_and_reserve"]["result"], "failure")
        self.assertEqual(split.ledger("npm", "release"), [])

    def test_an_urgent_build_beside_a_normal_one_publishes_versions_in_commit_order(self):
        skip = [family for family in FAMILIES if family != "pi_envoy"]
        for order in ("normal-first", "urgent-first"):
            with self.subTest(order=order):
                world = self.world("lanes-" + order)
                world.tag("pi-envoy-v1.0.0", world.base_sha)
                world.set_release("pi-envoy-v1.0.0")
                normal_sha, urgent_sha = world.commit(), world.commit()
                runs = {}

                def urgent_beside(_normal, order=order, runs=runs, world=world, urgent_sha=urgent_sha):
                    failures = ["publish/publish:source"] if order == "normal-first" else []
                    runs["urgent"] = WorkflowRun("urgent-" + order, world, sha=urgent_sha, real_plan=True,
                                                 skipped=skip, failures=failures)

                normal = WorkflowRun("normal-" + order, world, sha=normal_sha, real_plan=True, skipped=skip,
                                     on_after_job={"plan_and_reserve": urgent_beside})
                urgent = runs["urgent"]
                self.assertEqual(world.tag_commit("pi-envoy-v1.0.1"), normal_sha)
                self.assertEqual(world.tag_commit("pi-envoy-v1.0.2"), urgent_sha)
                if order == "normal-first":
                    self.assertEqual(normal.ledger("release"), [("release", "pi-envoy-v1.0.1")], normal.ledger("failure"))
                    self.assertEqual(urgent.ledger("release"), [])
                    urgent.rerun_call("publish")
                    self.assertEqual(urgent.ledger("release"), [("release", "pi-envoy-v1.0.2")], urgent.ledger("failure"))
                else:
                    self.assertEqual(urgent.ledger("release"), [("release", "pi-envoy-v1.0.2")], urgent.ledger("failure"))
                    self.assertEqual(normal.ledger("npm", "release"), [])

    def test_two_lanes_publish_legion_in_commit_order_at_every_point_the_queue_allows(self):
        queue = load_workflow("worker-image.yaml")["jobs"]["publish_worker"].get("concurrency") or {}
        one_at_a_time = (queue.get("queue") == "max" and queue.get("cancel-in-progress") is False
                         and "${{" not in str(queue.get("group", "")))
        points = ["before", "after"] + ([] if one_at_a_time else ["between-guard-and-release"])
        skip = [family for family in FAMILIES if family != "legion"]
        for point in points:
            with self.subTest(point=point):
                world = self.world("legion-" + point)
                older_sha, newer_sha = world.commit(), world.commit()
                newer = WorkflowRun("newer-" + point, world, sha=newer_sha, skipped=skip,
                                    versions={"legion": "11.2.2"}, failures=["publish/publish_worker"])
                self.assertEqual(newer.ledger("release"), [])

                def newer_publishes(_older, newer=newer):
                    newer.rerun_call("publish")

                hooks = {
                    "before": {"on_before_job": {"publish/publish_worker": newer_publishes}},
                    "after": {"on_after_job": {"publish/publish_worker": newer_publishes}},
                    "between-guard-and-release": {"on_before_step": {"publish/publish_worker:legion_release": newer_publishes}},
                }[point]
                older = WorkflowRun("older-" + point, world, sha=older_sha, skipped=skip, **hooks)
                self.assertEqual(world.tag_commit("legion-v11.2.2"), newer_sha)
                self.assertEqual(world.tag_commit("legion-v11.2.3"), older_sha)
                public = sorted((tuple(int(part) for part in tag.removeprefix("legion-v").split(".")), world.tag_commit(tag))
                                for _, tag in newer.ledger("release") + older.ledger("release"))
                order = [self.fixtures.shas.index(sha) for _, sha in public]
                self.assertEqual(order, sorted(order), f"{point}: a higher Legion version is public at an older commit: {public}")
                first = {"before": [("release", "legion-v11.2.2")], "after": [("release", "legion-v11.2.3")]}.get(point)
                if first:
                    self.assertEqual(newer.ledger("release") + older.ledger("release"), first,
                                     newer.ledger("failure") + older.ledger("failure"))

    def test_aws_provider_build_finish_refusal_schema_cancellation_and_identity(self):
        stages = ["prepare", "build", "verify", "record"]
        # build and verify run once for each target that the targets job reads.
        legs = len(json.loads((SCRIPTS.parent / "envoy-infra-targets.json").read_text())["envoy-infra"])
        legs = {"build": legs, "verify": legs}
        for name, options, reserved, reached, groups in (
            ("build", dict(action="build"), True, 4, ("provider",)),
            ("finish", dict(action="finish"), False, 4, ("provider",)),
            ("none", dict(action="none"), False, 0, ()),
            ("decision", dict(action="build", failures=["targets:release"]), False, 0, ()),
            ("refused", dict(action="build", answers={PROVIDER_TAG: (1, "")}), True, 0, ()),
            ("deferred", dict(action="build", answers={PROVIDER_TAG: (0, "state=deferred\\n")}), True, 0, ()),
            ("silent", dict(action="build", answers={PROVIDER_TAG: (0, "")}), True, 0, ()),
            ("build-failed", dict(action="finish", failures=["build"]), False, 1, ()),
            ("schema", dict(action="build", schema="changed"), True, 3, ()),
            ("finish-schema", dict(action="finish", schema="changed"), False, 3, ()),
            ("cancelled", dict(action="finish", cancel_after="verify"), False, 3, ()),
            ("identity", dict(action="build", recorded="0" * 64), True, 4, ()),
        ):
            with self.subTest(name=name):
                world = self.world("provider-" + name)
                world.delete_tag(PROVIDER_TAG)
                if options.get("action") == "finish":
                    world.tag(PROVIDER_TAG, world.source_sha)
                run = WorkflowRun(name, world, "aws-provider.yaml", **options)
                run.assert_published(*groups)
                if "publish/publish_postgres" in run.job_results:
                    self.assertEqual(run.job_results["publish/publish_postgres"]["result"], "skipped")
                self.assertEqual(run.ledger("reserve"), [("reserve", PROVIDER_TAG)] * reserved)
                self.assertEqual([stage for _, stage in run.ledger("provider")],
                                 [stage for stage in stages[:reached] for _ in range(legs.get(stage, 1))])
        for kind in ("missing", "moved"):
            world = self.world("provider-tag-" + kind)
            world.delete_tag(PROVIDER_TAG)
            def tamper(_run):
                if kind == "missing":
                    world.delete_tag(PROVIDER_TAG)
                else:
                    world.tag(PROVIDER_TAG, world.base_sha)
            run = WorkflowRun(kind, world, "aws-provider.yaml", action="build", on_before_job={"publish": tamper})
            run.assert_published()
            self.assertEqual(run.job_results["publish/publish"]["result"], "failure")

    def test_pi_dispatch_first_version_publishes_nothing_until_npm_has_the_package(self):
        [step] = [step for step in load_workflow("worker-image.yaml")["jobs"]["publish"]["steps"]
                  if step.get("name") == "Publish Pi Dispatch"]
        workspace = self.work / "workspace"
        scripts = workspace / ".github/scripts"
        scripts.mkdir(parents=True)
        shutil.copy(SCRIPTS / "release-npm-package-exists.sh", scripts)
        calls, bin_dir = self.work / "calls", self.work / "bin"
        bin_dir.mkdir()
        for name in ("release-publish-npm.sh", "release-create.sh"):
            (scripts / name).write_text(f'#!/usr/bin/env bash\nprintf \'%s\\n\' "{name} $*" >> "$CALLS"\n')
            (scripts / name).chmod(0o755)
        (bin_dir / "npm").write_text("""#!/usr/bin/env bash
printf '%s\\n' "$*" >> "$CALLS"
[ "$*" = 'view --json --prefer-online @sjawhar/pi-dispatch name' ] || exit 2
case $STATE in
  missing) echo '{"error":{"code":"E404"}}'; exit 1 ;;
  published) echo '"@sjawhar/pi-dispatch"' ;;
  *) echo '{"error":{"code":"E503"}}'; exit 1 ;;
esac
""")
        (bin_dir / "npm").chmod(0o755)
        temp = self.work / "temp"
        tarball = temp / "packages/pi-dispatch-tarball/sjawhar-pi-dispatch-1.2.3.tgz"
        tarball.parent.mkdir(parents=True)
        tarball.write_text("packed")
        notes = temp / "notes/pi-dispatch-notes/release-notes.md"
        view = "view --json --prefer-online @sjawhar/pi-dispatch name"
        for state in ("missing", "published", "offline"):
            with self.subTest(state=state):
                calls.write_text("")
                env = dict(os.environ, PATH=f"{bin_dir}:{os.environ['PATH']}", GITHUB_WORKSPACE=str(workspace),
                           RUNNER_TEMP=str(temp), PI_DISPATCH="1.2.3", STATE=state, CALLS=str(calls))
                result = subprocess.run(["bash", "-e", "-o", "pipefail", "-c", step["run"]], env=env,
                                        capture_output=True, text=True)
                written = calls.read_text().splitlines()
                if state == "missing":
                    self.assertEqual((result.returncode, written), (0, [view]), result)
                    self.assertIn("::notice::", result.stdout)
                    self.assertIn("published by hand", result.stdout)
                    self.assertIn("1.2.3", result.stdout)
                elif state == "published":
                    self.assertEqual(result.returncode, 0, result)
                    self.assertEqual(written, [view, f"release-publish-npm.sh @sjawhar/pi-dispatch 1.2.3 {tarball}",
                                               f"release-create.sh pi-dispatch-v1.2.3 {notes} {tarball}"])
                else:
                    self.assertNotEqual(result.returncode, 0, result)
                    self.assertEqual(written, [view])

    def test_unchanged_pack_decision_skips_release_and_mutation_outside_pack_stays_unchanged(self):
        """An unchanged content decision produces skip=true through production planning.
        A changed content decision with no changie fragments bumps the patch version."""
        workspace = self.work / "plan-workspace"
        workspace.mkdir()
        origin = workspace / "origin.git"
        repo = workspace / "repo"
        git_env = dict(os.environ, GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL="/dev/null")
        subprocess.run(["git", "init", "--bare", "--initial-branch=main", str(origin)],
                        capture_output=True, check=True, env=git_env)
        subprocess.run(["git", "clone", str(origin), str(repo)],
                        capture_output=True, check=True, env=git_env)
        pkg = repo / "packages" / "claude-envoy"
        pkg.mkdir(parents=True)
        shutil.copy(SCRIPTS.parent.parent / "packages" / "claude-envoy" / "package.json", pkg / "package.json")
        changie_dir = pkg / ".changes" / "unreleased"
        changie_dir.mkdir(parents=True)
        shutil.copy(SCRIPTS.parent.parent / "packages" / "claude-envoy" / ".changie.yaml", pkg / ".changie.yaml")
        subprocess.run(["git", "-C", str(repo), "add", "."], capture_output=True, check=True, env=git_env)
        subprocess.run(["git", "-C", str(repo), "-c", "user.name=test", "-c", "user.email=test@test",
                         "commit", "-m", "init"], capture_output=True, check=True, env=git_env)
        subprocess.run(["git", "-C", str(repo), "push"], capture_output=True, check=True, env=git_env)
        notes = workspace / "notes.md"
        bin_dir = workspace / "bin"
        bin_dir.mkdir()
        (bin_dir / "gh").write_text("#!/usr/bin/env bash\nexit 1\n")
        (bin_dir / "gh").chmod(0o755)
        npm_calls = workspace / "npm-calls.log"
        for decision in ("unchanged", "changed"):
            with self.subTest(decision=decision):
                npm_calls.unlink(missing_ok=True)
                notes.unlink(missing_ok=True)
                if decision == "unchanged":
                    (bin_dir / "npm").write_text(
                        '#!/usr/bin/env bash\n'
                        'printf \'{"error":{"code":"E404"}}\\n\'\n'
                        'exit 1\n')
                else:
                    (bin_dir / "npm").write_text(
                        '#!/usr/bin/env bash\n'
                        'printf "%s\\n" "$*" >> "' + str(npm_calls) + '"\n'
                        'printf \'"0.0.1"\\n\'\n')
                (bin_dir / "npm").chmod(0o755)
                result = subprocess.run(
                    ["bash", str(SCRIPTS / "release-plan.sh"),
                     "claude-envoy-v", "packages/claude-envoy", str(notes),
                     "--npm", "@sjawhar/claude-envoy",
                     "--content-decision", decision],
                    capture_output=True, text=True, cwd=str(repo),
                    env=git_env | {"GITHUB_REPOSITORY": "example/project",
                                   "PATH": f"{bin_dir}:{os.environ['PATH']}"})
                output = dict(line.split("=", 1) for line in result.stdout.splitlines() if "=" in line)
                if decision == "unchanged":
                    self.assertEqual(result.returncode, 0, result.stderr)
                    self.assertEqual(output.get("skip"), "true", f"expected skip=true, got: {result.stdout}")
                    self.assertFalse(npm_calls.exists(), "npm must not be called for an unchanged decision")
                else:
                    self.assertEqual(result.returncode, 0, result.stderr)
                    self.assertNotEqual(output.get("skip"), "true", f"expected release, got: {result.stdout}")
                    self.assertRegex(output.get("version", ""), r'^\d+\.\d+\.\d+$',
                                     f"expected semver version, got: {result.stdout}")
                    logged = npm_calls.read_text().strip().splitlines()
                    self.assertEqual(logged, ["view --json --prefer-online @sjawhar/claude-envoy versions"],
                                     f"npm stub called with wrong args: {logged}")

    def test_untagged_cipher_package_plans_from_its_tracked_layout(self):
        """An untagged plugin with npm E404 and no prior release skips the automatic plan."""
        workspace = self.work / "cipher-plan"
        workspace.mkdir()
        origin = workspace / "origin.git"
        repo = workspace / "repo"
        git_env = dict(os.environ, GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL="/dev/null")
        subprocess.run(["git", "init", "--bare", "--initial-branch=main", str(origin)],
                        capture_output=True, check=True, env=git_env)
        subprocess.run(["git", "clone", str(origin), str(repo)],
                        capture_output=True, check=True, env=git_env)
        shutil.copytree(SCRIPTS.parent.parent / "plugins" / "pi-cipher", repo / "plugins" / "pi-cipher",
                         symlinks=True, ignore=shutil.ignore_patterns("BUILD.bazel", "test", "node_modules"))
        subprocess.run(["git", "-C", str(repo), "add", "."], capture_output=True, check=True, env=git_env)
        subprocess.run(["git", "-C", str(repo), "-c", "user.name=test", "-c", "user.email=test@test",
                         "commit", "-m", "init"], capture_output=True, check=True, env=git_env)
        subprocess.run(["git", "-C", str(repo), "push"], capture_output=True, check=True, env=git_env)
        notes = workspace / "notes.md"
        bin_dir = workspace / "bin"
        bin_dir.mkdir()
        (bin_dir / "gh").write_text("#!/usr/bin/env bash\nexit 1\n")
        (bin_dir / "gh").chmod(0o755)
        (bin_dir / "npm").write_text(
            '#!/usr/bin/env bash\n'
            'printf \'{"error":{"code":"E404"}}\\n\'\n'
            'exit 1\n')
        (bin_dir / "npm").chmod(0o755)
        result = subprocess.run(
            ["bash", str(SCRIPTS / "release-plan.sh"),
             "pi-cipher-v", "plugins/pi-cipher", str(notes),
             "--npm", "@sjawhar/pi-cipher"],
            capture_output=True, text=True, cwd=str(repo),
            env=git_env | {"GITHUB_REPOSITORY": "example/project",
                           "PATH": f"{bin_dir}:{os.environ['PATH']}"})
        self.assertEqual(result.returncode, 0, result.stderr)
        output = dict(line.split("=", 1) for line in result.stdout.splitlines() if "=" in line)
        self.assertEqual(output.get("skip"), "true",
                          f"automatic plan must skip for unregistered package, got: {result.stdout}")
        self.assertEqual(output.get("resolved_version"), "0.0.0",
                          f"expected previous as resolved_version on skip, got: {result.stdout}")

    def test_manual_npm_publication_without_tag_compares_against_registry(self):
        """When npm has a version but no GitHub release tag exists (manual first
        publication), the automatic planner compares packed content against the
        registry archive.  Identical bytes skip with resolved_version set to the
        npm version.  Changed bytes allocate a version past npm's.
        A failed registry lookup or comparison must refuse the plan."""
        workspace = self.work / "npm-no-tag"
        workspace.mkdir()
        origin = workspace / "origin.git"
        repo = workspace / "repo"
        git_env = dict(os.environ, GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL="/dev/null")
        subprocess.run(["git", "init", "--bare", "--initial-branch=main", str(origin)],
                        capture_output=True, check=True, env=git_env)
        subprocess.run(["git", "clone", str(origin), str(repo)],
                        capture_output=True, check=True, env=git_env)
        shutil.copytree(SCRIPTS.parent.parent / "plugins" / "pi-cipher", repo / "plugins" / "pi-cipher",
                         symlinks=True, ignore=shutil.ignore_patterns("BUILD.bazel", "test", "node_modules"))
        subprocess.run(["git", "-C", str(repo), "add", "."], capture_output=True, check=True, env=git_env)
        subprocess.run(["git", "-C", str(repo), "-c", "user.name=test", "-c", "user.email=test@test",
                         "commit", "-m", "init"], capture_output=True, check=True, env=git_env)
        subprocess.run(["git", "-C", str(repo), "push"], capture_output=True, check=True, env=git_env)
        notes = workspace / "notes.md"
        bin_dir = workspace / "bin"
        bin_dir.mkdir()
        (bin_dir / "gh").write_text("#!/usr/bin/env bash\nexit 1\n")
        (bin_dir / "gh").chmod(0o755)
        # Copy release-plan.sh so we can place a controlled pack-decision alongside.
        plan_scripts = workspace / "scripts"
        plan_scripts.mkdir()
        shutil.copy(SCRIPTS / "release-plan.sh", plan_scripts / "release-plan.sh")
        common_env = git_env | {"GITHUB_REPOSITORY": "example/project",
                                "PATH": f"{bin_dir}:{os.environ['PATH']}"}

        def run_plan():
            return subprocess.run(
                ["bash", str(plan_scripts / "release-plan.sh"),
                 "pi-cipher-v", "plugins/pi-cipher", str(notes),
                 "--npm", "@sjawhar/pi-cipher"],
                capture_output=True, text=True, cwd=str(repo), env=common_env)

        # --- Fault 1: npm lookup failure (ETIMEDOUT) must refuse ---
        with self.subTest("npm_lookup_failure"):
            (bin_dir / "npm").write_text(
                '#!/usr/bin/env bash\n'
                'printf \'{"error":{"code":"ETIMEDOUT"}}\\n\'\n'
                'exit 1\n')
            (bin_dir / "npm").chmod(0o755)
            result = run_plan()
            self.assertNotEqual(result.returncode, 0,
                                 f"ETIMEDOUT must refuse: {result.stdout}")
            self.assertIn("refusing to plan", result.stderr)

        # --- Fault 2: npm view OK but comparison fails must refuse ---
        with self.subTest("comparison_failure"):
            (bin_dir / "npm").write_text(
                '#!/usr/bin/env bash\n'
                'printf \'"1.0.0"\\n\'\n')
            (bin_dir / "npm").chmod(0o755)
            (plan_scripts / "release-pack-decision.sh").write_text(
                '#!/usr/bin/env bash\n'
                'printf "download failed\\n" >&2\n'
                'exit 1\n')
            (plan_scripts / "release-pack-decision.sh").chmod(0o755)
            result = run_plan()
            self.assertNotEqual(result.returncode, 0,
                                 f"comparison failure must refuse: {result.stdout}")
            self.assertIn("pack comparison", result.stderr)

        # --- Unchanged: identical bytes skip with npm version ---
        with self.subTest("unchanged"):
            notes.unlink(missing_ok=True)
            (bin_dir / "npm").write_text(
                '#!/usr/bin/env bash\n'
                'printf \'"0.0.1"\\n\'\n')
            (bin_dir / "npm").chmod(0o755)
            (plan_scripts / "release-pack-decision.sh").write_text(
                '#!/usr/bin/env bash\nprintf "unchanged\\n"\n')
            (plan_scripts / "release-pack-decision.sh").chmod(0o755)
            result = run_plan()
            output = dict(line.split("=", 1) for line in result.stdout.splitlines() if "=" in line)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(output.get("skip"), "true",
                             f"identical bytes must skip, got: {result.stdout}")
            self.assertEqual(output.get("previous"), "0.0.1",
                             f"previous must be the npm version, got: {result.stdout}")
            self.assertEqual(output.get("resolved_version"), "0.0.1",
                             f"resolved_version must be the npm version, got: {result.stdout}")

        # --- Changed: different bytes plan past npm version ---
        with self.subTest("changed"):
            notes.unlink(missing_ok=True)
            (bin_dir / "npm").write_text(
                '#!/usr/bin/env bash\n'
                'printf \'"0.0.1"\\n\'\n')
            (bin_dir / "npm").chmod(0o755)
            (plan_scripts / "release-pack-decision.sh").write_text(
                '#!/usr/bin/env bash\nprintf "changed\\n"\n')
            (plan_scripts / "release-pack-decision.sh").chmod(0o755)
            result = run_plan()
            output = dict(line.split("=", 1) for line in result.stdout.splitlines() if "=" in line)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(output.get("skip"), "false",
                             f"changed bytes must plan, got: {result.stdout}")
            self.assertEqual(output.get("version"), "0.0.2",
                             f"version must be past npm, got: {result.stdout}")
            self.assertEqual(output.get("previous"), "0.0.0",
                             f"previous must stay 0.0.0, got: {result.stdout}")
            self.assertEqual(output.get("resolved_version"), "0.0.2",
                             f"resolved_version must match version, got: {result.stdout}")

    def test_noisy_prebuild_does_not_alter_decision(self):
        """Prebuild stdout must not appear in the captured decision."""
        workspace = self.work / "noisy-prebuild"
        workspace.mkdir()
        pkg = workspace / "pkg"
        pkg.mkdir()
        (pkg / "package.json").write_text('{"name":"@test/noisy","version":"1.0.0","files":["index.js"]}')
        (pkg / "index.js").write_text("module.exports = 1;\n")
        prebuild = workspace / "prebuild.sh"
        prebuild.write_text(
            '#!/usr/bin/env bash\n'
            'echo "built the noisy plugin into dist"\n'
            'echo "another line of output"\n')
        prebuild.chmod(0o755)
        prev = workspace / "prev.tgz"
        result = subprocess.run(
            ["bash", str(SCRIPTS / "release-pack-decision.sh"),
             "--previous-tarball", str(prev),
             "--pre-build", str(prebuild),
             str(pkg), "@test/noisy"],
            capture_output=True, text=True)
        self.assertNotIn("built", result.stdout,
                          f"prebuild output leaked to stdout: {result.stdout!r}")

    def test_damaged_archive_rejects_decision(self):
        """A corrupted tarball must cause a non-zero exit."""
        workspace = self.work / "damaged-archive"
        workspace.mkdir()
        pkg = workspace / "pkg"
        pkg.mkdir()
        (pkg / "package.json").write_text('{"name":"@test/damaged","version":"1.0.0","files":["index.js"]}')
        (pkg / "index.js").write_text("module.exports = 1;\n")
        damaged = workspace / "damaged.tgz"
        damaged.write_bytes(b"this is not a valid tarball\x00\x01\x02")
        result = subprocess.run(
            ["bash", str(SCRIPTS / "release-pack-decision.sh"),
             "--previous-tarball", str(damaged),
             str(pkg), "@test/damaged"],
            capture_output=True, text=True)
        self.assertNotEqual(result.returncode, 0,
                             f"damaged archive accepted: {result.stdout}")
        self.assertIn("cannot extract", result.stderr)

    def test_unchanged_changed_failed_prebuild(self):
        """Exercise all three prebuild outcomes through the same package:
        unchanged (identical content), changed (different content), and
        failed (non-zero prebuild exit that writes in-place before failing).
        Uses an absolute package path (test mode) and verifies the original
        directory is untouched."""
        workspace = self.work / "prebuild-outcomes"
        workspace.mkdir()
        pkg = workspace / "pkg"
        pkg.mkdir()
        manifest = '{"name":"@test/outcomes","version":"1.0.0","files":["out.js"]}'
        (pkg / "package.json").write_text(manifest)
        (pkg / "out.js").write_text("module.exports = 1;\n")

        prev_pkg = workspace / "prev"
        prev_pkg.mkdir()
        (prev_pkg / "out.js").write_text("module.exports = 1;\n")
        stamped = subprocess.run(
            ["jq", "--arg", "v", "1.0.0", ".version = $v"],
            input=manifest, capture_output=True, text=True, check=True)
        (prev_pkg / "package.json").write_text(stamped.stdout)
        pack_dest = workspace / "prev-pack"
        pack_dest.mkdir()
        pack_result = subprocess.run(
            ["bun", "pm", "pack", "--destination", str(pack_dest)],
            capture_output=True, text=True, cwd=str(prev_pkg))
        self.assertEqual(pack_result.returncode, 0,
                         f"bun pm pack for prev failed: {pack_result.stderr}")
        packed = list(pack_dest.glob("*.tgz"))
        self.assertTrue(packed, "bun pm pack produced no tarball")
        prev_tarball = packed[0]

        for case in ("unchanged", "changed", "failed"):
            with self.subTest(case=case):
                prebuild = workspace / f"prebuild-{case}.sh"

                if case == "unchanged":
                    prebuild.write_text(
                        '#!/usr/bin/env bash\n'
                        'set -euo pipefail\n'
                        '# no-op: content unchanged\n')
                elif case == "changed":
                    prebuild.write_text(
                        '#!/usr/bin/env bash\n'
                        'set -euo pipefail\n'
                        'echo "module.exports = 2;" > "$1/$2/out.js"\n')
                else:
                    prebuild.write_text(
                        '#!/usr/bin/env bash\n'
                        'printf "in-place\\n" > "$1/$2/out.js"\n'
                        'exit 1\n')

                prebuild.chmod(0o755)
                result = subprocess.run(
                    ["bash", str(SCRIPTS / "release-pack-decision.sh"),
                     "--previous-tarball", str(prev_tarball),
                     "--pre-build", str(prebuild),
                     str(pkg), "@test/outcomes"],
                    capture_output=True, text=True)

                if case == "unchanged":
                    self.assertEqual(result.returncode, 0, result.stderr)
                    self.assertEqual(result.stdout.strip(), "unchanged",
                                     f"identical content must be unchanged: {result.stdout}")
                elif case == "changed":
                    self.assertEqual(result.returncode, 0, result.stderr)
                    self.assertEqual(result.stdout.strip(), "changed",
                                     f"different content must be changed: {result.stdout}")
                else:
                    self.assertNotEqual(result.returncode, 0,
                                         f"failed prebuild must fail: {result.stdout}")
                    self.assertIn("pre-build script failed", result.stderr)

        self.assertEqual((pkg / "package.json").read_text(), manifest,
                          "package.json mutated by prebuild")
        self.assertEqual((pkg / "out.js").read_text(), "module.exports = 1;\n",
                          "out.js mutated by failing in-place prebuild")

    def test_bundled_dependency_does_not_shadow_root_version(self):
        """The previous-tarball version must come from the archive root
        manifest, not from a bundled dependency's package.json."""
        workspace = self.work / "bundled-version"
        workspace.mkdir()
        pkg = workspace / "pkg"
        pkg.mkdir()
        manifest = '{"name":"@test/bundled-ver","version":"1.0.0","files":["index.js"],"dependencies":{"fake-bundled":"9.9.9"},"bundledDependencies":["fake-bundled"]}'
        stamped = subprocess.run(
            ["jq", "--arg", "v", "1.0.0", ".version = $v"],
            input=manifest, capture_output=True, text=True, check=True)
        (pkg / "package.json").write_text(stamped.stdout)
        (pkg / "index.js").write_text("module.exports = 1;\n")
        bundled = pkg / "node_modules" / "fake-bundled"
        bundled.mkdir(parents=True)
        (bundled / "package.json").write_text(json.dumps({
            "name": "fake-bundled", "version": "9.9.9"}))
        (bundled / "index.js").write_text("module.exports = 'bundled';\n")

        pack_dest = workspace / "prev-pack"
        pack_dest.mkdir()
        pack_result = subprocess.run(
            ["bun", "pm", "pack", "--destination", str(pack_dest)],
            capture_output=True, text=True, cwd=str(pkg))
        self.assertEqual(pack_result.returncode, 0,
                         f"bun pm pack failed: {pack_result.stderr}")
        prev_tarball = list(pack_dest.glob("*.tgz"))
        self.assertTrue(prev_tarball, "bun pm pack produced no tarball")

        with tarfile.open(prev_tarball[0]) as tf:
            root_ver = json.loads(
                tf.extractfile("package/package.json").read()
            )["version"]
            bundled_ver = json.loads(
                tf.extractfile(
                    "package/node_modules/fake-bundled/package.json"
                ).read()
            )["version"]
        self.assertEqual(root_ver, "1.0.0")
        self.assertEqual(bundled_ver, "9.9.9")

        restamp = subprocess.run(
            ["jq", "--arg", "v", "2.0.0", ".version = $v"],
            input=manifest, capture_output=True, text=True, check=True)
        (pkg / "package.json").write_text(restamp.stdout)

        result = subprocess.run(
            ["bash", str(SCRIPTS / "release-pack-decision.sh"),
             "--previous-tarball", str(prev_tarball[0]),
             str(pkg), "@test/bundled-ver"],
            capture_output=True, text=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        decision = result.stdout.strip().split("\n")[-1]
        self.assertEqual(decision, "unchanged",
                         "version stamp read from a bundled dependency")


    def test_already_published_e404_fails_plan(self):
        """When npm returns E404 for a package that has a prior release
        (previous != 0.0.0), release-plan.sh must fail instead of
        reserving a tag."""
        workspace = self.work / "e404-prior"
        workspace.mkdir()
        origin = workspace / "origin.git"
        repo = workspace / "repo"
        git_env = dict(os.environ, GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL="/dev/null")
        subprocess.run(["git", "init", "--bare", "--initial-branch=main", str(origin)],
                        capture_output=True, check=True, env=git_env)
        subprocess.run(["git", "clone", str(origin), str(repo)],
                        capture_output=True, check=True, env=git_env)
        pkg = repo / "packages" / "pi-envoy"
        pkg.mkdir(parents=True)
        shutil.copy(SCRIPTS.parent.parent / "packages" / "pi-envoy" / "package.json",
                     pkg / "package.json")
        changie_dir = pkg / ".changes" / "unreleased"
        changie_dir.mkdir(parents=True)
        shutil.copy(SCRIPTS.parent.parent / "packages" / "pi-envoy" / ".changie.yaml",
                     pkg / ".changie.yaml")
        subprocess.run(["git", "-C", str(repo), "add", "."],
                        capture_output=True, check=True, env=git_env)
        subprocess.run(["git", "-C", str(repo), "-c", "user.name=test", "-c", "user.email=test@test",
                         "commit", "-m", "init"],
                        capture_output=True, check=True, env=git_env)
        subprocess.run(["git", "-C", str(repo), "push"],
                        capture_output=True, check=True, env=git_env)
        subprocess.run(["git", "-C", str(repo), "tag", "pi-envoy-v1.0.0"],
                        capture_output=True, check=True, env=git_env)
        subprocess.run(["git", "-C", str(repo), "push", "origin", "pi-envoy-v1.0.0"],
                        capture_output=True, check=True, env=git_env)
        notes = workspace / "notes.md"
        bin_dir = workspace / "bin"
        bin_dir.mkdir()
        (bin_dir / "gh").write_text(
            '#!/usr/bin/env bash\n'
            'printf \'{"data":{"repository":{"r0":{"isDraft":false,"isPrerelease":false}}}}\\n\'\n')
        (bin_dir / "gh").chmod(0o755)
        npm_calls = workspace / "npm-calls.log"
        (bin_dir / "npm").write_text(
            '#!/usr/bin/env bash\n'
            'printf "%s\\n" "$*" >> "' + str(npm_calls) + '"\n'
            'printf \'{"error":{"code":"E404"}}\\n\'\n'
            'exit 1\n')
        (bin_dir / "npm").chmod(0o755)
        for decision in ("changed", "unchanged"):
            with self.subTest(decision=decision):
                npm_calls.unlink(missing_ok=True)
                notes.unlink(missing_ok=True)
                result = subprocess.run(
                    ["bash", str(SCRIPTS / "release-plan.sh"),
                     "pi-envoy-v", "packages/pi-envoy", str(notes),
                     "--npm", "@sjawhar/pi-envoy",
                     "--content-decision", decision],
                    capture_output=True, text=True, cwd=str(repo),
                    env=git_env | {"GITHUB_REPOSITORY": "example/project",
                                   "PATH": f"{bin_dir}:{os.environ['PATH']}"})
                self.assertNotEqual(result.returncode, 0,
                                     f"expected failure for E404 with prior release ({decision}): {result.stdout}")
                self.assertEqual(result.stdout, "",
                                  f"expected no plan output ({decision})")
                self.assertIn("E404", result.stderr)
                self.assertIn("prior release", result.stderr)
                self.assertTrue(npm_calls.exists(),
                                 "npm view must be reached before the E404 failure")
                logged = npm_calls.read_text().strip().splitlines()
                self.assertEqual(
                    logged,
                    ["view --json --prefer-online @sjawhar/pi-envoy versions"],
                    f"npm stub called with wrong args: {logged}")

    def test_erroneous_pack_decision_rejected(self):
        """A content decision that is not exactly 'changed' or 'unchanged'
        must cause release-plan.sh to fail."""
        workspace = self.work / "bad-decision"
        workspace.mkdir()
        origin = workspace / "origin.git"
        repo = workspace / "repo"
        git_env = dict(os.environ, GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL="/dev/null")
        subprocess.run(["git", "init", "--bare", "--initial-branch=main", str(origin)],
                        capture_output=True, check=True, env=git_env)
        subprocess.run(["git", "clone", str(origin), str(repo)],
                        capture_output=True, check=True, env=git_env)
        pkg = repo / "packages" / "pi-envoy"
        pkg.mkdir(parents=True)
        shutil.copy(SCRIPTS.parent.parent / "packages" / "pi-envoy" / "package.json",
                     pkg / "package.json")
        changie_dir = pkg / ".changes" / "unreleased"
        changie_dir.mkdir(parents=True)
        shutil.copy(SCRIPTS.parent.parent / "packages" / "pi-envoy" / ".changie.yaml",
                     pkg / ".changie.yaml")
        subprocess.run(["git", "-C", str(repo), "add", "."],
                        capture_output=True, check=True, env=git_env)
        subprocess.run(["git", "-C", str(repo), "-c", "user.name=test", "-c", "user.email=test@test",
                         "commit", "-m", "init"],
                        capture_output=True, check=True, env=git_env)
        subprocess.run(["git", "-C", str(repo), "push"],
                        capture_output=True, check=True, env=git_env)
        notes = workspace / "notes.md"
        for bad in ("CHANGED", "Changed", "yes", "true", "changed\nchanged", ""):
            with self.subTest(decision=bad):
                result = subprocess.run(
                    ["bash", str(SCRIPTS / "release-plan.sh"),
                     "pi-envoy-v", "packages/pi-envoy", str(notes),
                     "--npm", "@sjawhar/pi-envoy",
                     "--content-decision", bad],
                    capture_output=True, text=True, cwd=str(repo),
                    env=git_env | {"GITHUB_REPOSITORY": "example/project",
                                   "PATH": f"/usr/bin:{os.environ['PATH']}"})
                if bad == "":
                    continue
                self.assertNotEqual(result.returncode, 0,
                                     f"bad decision {bad!r} accepted: {result.stdout}")

    def test_hash_tarball_propagates_errors_and_accepts_valid_archive(self):
        """hash_tarball must propagate failures from sha256sum, stat and
        readlink and distinguish targets that differ only by a trailing
        newline."""
        workspace = self.work / "hash-tarball"
        workspace.mkdir()
        pkg = workspace / "pkg"
        pkg.mkdir()
        (pkg / "package.json").write_text(
            '{"name":"@test/hash-err","version":"1.0.0","files":["index.js","run.sh"]}')
        (pkg / "index.js").write_text("module.exports = 1;\n")
        (pkg / "run.sh").write_text("#!/bin/sh\nexit 0\n")
        (pkg / "run.sh").chmod(0o755)

        def make_prev_tgz(name, link_target):
            tgz = workspace / name
            tree = workspace / (name + ".d")
            tree.mkdir(exist_ok=True)
            p = tree / "package"
            if p.exists():
                shutil.rmtree(p)
            p.mkdir()
            (p / "package.json").write_text(
                '{"name":"@test/hash-err","version":"1.0.0"}')
            (p / "index.js").write_text("module.exports = 1;\n")
            (p / "run.sh").write_text("#!/bin/sh\nexit 0\n")
            (p / "run.sh").chmod(0o755)
            os.symlink(link_target, str(p / "link.js"))
            with tarfile.open(str(tgz), "w:gz") as tf:
                tf.add(str(p), arcname="package")
            return tgz

        tgz = make_prev_tgz("prev.tgz", "index.js")

        with self.subTest("valid_archive"):
            result = subprocess.run(
                ["bash", str(SCRIPTS / "release-pack-decision.sh"),
                 "--previous-tarball", str(tgz),
                 str(pkg), "@test/hash-err"],
                capture_output=True, text=True)
            self.assertEqual(result.returncode, 0, result.stderr)
            decision = result.stdout.strip().split("\n")[-1]
            self.assertIn(decision, ("unchanged", "changed"),
                          f"expected a decision, got: {result.stdout!r}")

        hash_script = (
            'set -euo pipefail\n'
            'work=$(TMPDIR=/tmp mktemp -d)\n'
            'trap \'rm -rf -- "$work"\' EXIT\n'
            f'source <(sed -n "/^hash_tarball/,/^}}/p" {shlex.quote(str(SCRIPTS / "release-pack-decision.sh"))})\n'
            'hash_tarball "$1"\n'
        )
        with self.subTest("trailing_newline_in_target"):
            tgz_a = make_prev_tgz("link-no-nl.tgz", "file")
            tgz_b = make_prev_tgz("link-with-nl.tgz", "file\n")
            run_a = subprocess.run(
                ["bash", "-c", hash_script, "_", str(tgz_a)],
                capture_output=True, text=True)
            run_b = subprocess.run(
                ["bash", "-c", hash_script, "_", str(tgz_b)],
                capture_output=True, text=True)
            self.assertEqual(run_a.returncode, 0, run_a.stderr)
            self.assertEqual(run_b.returncode, 0, run_b.stderr)
            hash_a = run_a.stdout.strip()
            hash_b = run_b.stdout.strip()
            self.assertEqual(len(hash_a), 64,
                             f"expected 64-char hex digest, got: {hash_a!r}")
            self.assertNotEqual(hash_a, hash_b,
                                "targets 'file' and 'file\\n' must hash differently")

        hex_digest = re.compile(r'[0-9a-f]{64}')
        shims = workspace / "shims"
        shims.mkdir(exist_ok=True)
        for tool, msg, body in (
            ("sha256sum", "sha256sum failed",
             '#!/usr/bin/env bash\n'
             'for a in "$@"; do\n'
             '  [ -f "$a" ] && { printf "injected sha256sum failure\\n" >&2; exit 1; }\n'
             'done\n'
             f'exec {shlex.quote(shutil.which("sha256sum"))} "$@"\n'),
            ("stat", "stat failed",
             '#!/usr/bin/env bash\n'
             'printf "injected stat failure\\n" >&2\n'
             'exit 1\n'),
        ):
            with self.subTest(f"forced_{tool}_failure"):
                shim = shims / tool
                shim.write_text(body)
                shim.chmod(0o755)
                try:
                    env = dict(os.environ, PATH=f"{shims}:{os.environ['PATH']}")
                    result = subprocess.run(
                        ["bash", "-c", hash_script, "_", str(tgz)],
                        capture_output=True, text=True, env=env)
                    self.assertNotEqual(result.returncode, 0,
                                         f"{tool} failure not propagated: {result.stdout!r}")
                    self.assertIn(msg, result.stderr,
                                  f"expected '{msg}' in stderr, got: {result.stderr!r}")
                    self.assertIsNone(hex_digest.search(result.stdout),
                                      f"digest leaked to stdout despite {tool} failure: {result.stdout!r}")
                finally:
                    shim.unlink()
        with self.subTest("forced_readlink_failure"):
            shim = shims / "readlink-fail"
            shim.write_text('#!/usr/bin/env bash\nprintf "injected readlink failure\\n" >&2\nexit 1\n')
            shim.chmod(0o755)
            readlink_script = (
                f'readlink() {{ {shlex.quote(str(shim))} "$@"; }}\n'
                + hash_script)
            try:
                result = subprocess.run(
                    ["bash", "-c", readlink_script, "_", str(tgz)],
                    capture_output=True, text=True)
                self.assertNotEqual(result.returncode, 0,
                                     f"readlink failure not propagated: {result.stdout!r}")
                self.assertIn("readlink failed", result.stderr,
                              f"expected 'readlink failed' in stderr, got: {result.stderr!r}")
                self.assertIsNone(hex_digest.search(result.stdout),
                                  f"digest leaked to stdout despite readlink failure: {result.stdout!r}")
            finally:
                shim.unlink()


class DispatchHostManifestTest(unittest.TestCase):
    """The real release-dispatch-host-manifest.sh stamps host descriptors and
    the production packed-archive check in release.yaml rejects a missing,
    stale or malformed one."""

    HOSTS = {
        "claude_code_dispatch_build": ("packages/claude-code-dispatch", ".claude-plugin"),
        "codex_dispatch_build": ("plugins/codex-dispatch", ".codex-plugin"),
    }

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.work = Path(self.tmp.name)
        scripts = self.work / ".github" / "scripts"
        scripts.mkdir(parents=True)
        (scripts / "repo-paths.sh").write_text(
            '#!/usr/bin/env bash\necho "https://github.com/example/project"\n')
        (scripts / "repo-paths.sh").chmod(0o755)
        shutil.copy(SCRIPTS / "release-check-packed-repository.sh",
                     scripts / "release-check-packed-repository.sh")
        (scripts / "release-check-packed-repository.sh").chmod(0o755)

    def tearDown(self):
        self.tmp.cleanup()

    def _run_stamp(self, pkg_dir, version):
        return subprocess.run(
            ["bash", str(SCRIPTS / "release-dispatch-host-manifest.sh")],
            cwd=str(self.work),
            capture_output=True, text=True,
            env=dict(os.environ, PACKAGE=str(pkg_dir), VERSION=version,
                     GITHUB_REPOSITORY="example/project"))

    @staticmethod
    def _check_step(job_id):
        """Return the production check step's run text from release.yaml."""
        job = load_workflow("release.yaml")["jobs"][job_id]
        for step in job["steps"]:
            if isinstance(step.get("name"), str) and "host descriptor" in step["name"]:
                return step["run"]
        raise LookupError(f"no host-descriptor check step in {job_id}")

    def _make_tarball(self, tgz_path, host_plugin_path, host_content,
                      repository_url="https://github.com/example/project"):
        """Create a gzipped tarball with package/package.json and an optional host descriptor."""
        with tarfile.open(str(tgz_path), "w:gz") as tar:
            pkg_data = json.dumps({"name": "test", "version": "1.0.0",
                                   "repository": {"url": repository_url}}).encode()
            pkg_info = tarfile.TarInfo("package/package.json")
            pkg_info.size = len(pkg_data)
            tar.addfile(pkg_info, io.BytesIO(pkg_data))
            if host_content is not None:
                host_data = (host_content if isinstance(host_content, bytes)
                             else json.dumps(host_content).encode())
                host_info = tarfile.TarInfo(host_plugin_path)
                host_info.size = len(host_data)
                tar.addfile(host_info, io.BytesIO(host_data))

    def _run_check(self, job_id, version):
        """Run the production check step from release.yaml."""
        return subprocess.run(
            ["bash", "-eo", "pipefail", "-c", self._check_step(job_id)],
            cwd=str(self.work),
            capture_output=True, text=True,
            env=dict(os.environ, VERSION=version,
                     GITHUB_REPOSITORY="example/project"))

    def _layout(self, job_id, host_content, version="5.6.7"):
        """Create the tarball at the real package path and return the check result."""
        pkg_dir, host_dir_name = self.HOSTS[job_id]
        pkg_path = self.work / pkg_dir
        pkg_path.mkdir(parents=True, exist_ok=True)
        tgz = pkg_path / "test.tgz"
        host_path = f"package/{host_dir_name}/plugin.json"
        self._make_tarball(tgz, host_path, host_content)
        return self._run_check(job_id, version)

    def test_stamps_host_descriptor(self):
        """The publisher stamps each host descriptor with the release version."""
        for job_id, (_, host_dir_name) in self.HOSTS.items():
            with self.subTest(job=job_id):
                pkg = self.work / f"pkg-{job_id}"
                pkg.mkdir(parents=True)
                (pkg / "package.json").write_text(
                    json.dumps({"name": "test", "version": "0.0.0"}))
                host_dir = pkg / host_dir_name
                host_dir.mkdir()
                (host_dir / "plugin.json").write_text(
                    json.dumps({"name": "test", "version": "0.0.0"}))
                result = self._run_stamp(pkg, "5.6.7")
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(json.loads((host_dir / "plugin.json").read_text())["version"], "5.6.7")
                self.assertEqual(json.loads((pkg / "package.json").read_text())["version"], "5.6.7")

    def test_absent_host_descriptor_is_not_an_error(self):
        """When no host descriptor exists the publisher succeeds on package.json alone."""
        pkg = self.work / "pkg-bare"
        pkg.mkdir(parents=True)
        (pkg / "package.json").write_text(
            json.dumps({"name": "test", "version": "0.0.0"}))
        result = self._run_stamp(pkg, "1.2.3")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(json.loads((pkg / "package.json").read_text())["version"], "1.2.3")

    def test_missing_package_json_fails(self):
        """The publisher fails when package.json is absent."""
        pkg = self.work / "pkg-empty"
        pkg.mkdir(parents=True)
        result = self._run_stamp(pkg, "1.0.0")
        self.assertNotEqual(result.returncode, 0)

    def test_stamp_preserves_mode_and_caller_files(self):
        """The publisher preserves file modes and does not remove caller .tmp files."""
        pkg = self.work / "pkg-mode"
        pkg.mkdir(parents=True)
        manifest = pkg / "package.json"
        manifest.write_text(json.dumps({"name": "test", "version": "0.0.0"}))
        manifest.chmod(0o640)
        caller_manifest_tmp = pkg / "package.json.tmp"
        caller_manifest_tmp.write_text("caller data")
        host_dir = pkg / ".claude-plugin"
        host_dir.mkdir()
        host_manifest = host_dir / "plugin.json"
        host_manifest.write_text(json.dumps({"name": "test", "version": "0.0.0"}))
        host_manifest.chmod(0o640)
        caller_host_tmp = host_dir / "plugin.json.tmp"
        caller_host_tmp.write_text("caller host data")
        result = self._run_stamp(pkg, "2.0.0")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(json.loads(manifest.read_text())["version"], "2.0.0")
        self.assertEqual(json.loads(host_manifest.read_text())["version"], "2.0.0")
        self.assertEqual(manifest.stat().st_mode & 0o777, 0o640,
                         "package.json mode changed")
        self.assertEqual(host_manifest.stat().st_mode & 0o777, 0o640,
                         "host descriptor mode changed")
        self.assertTrue(caller_manifest_tmp.exists(),
                        "caller package.json.tmp removed")
        self.assertEqual(caller_manifest_tmp.read_text(), "caller data")
        self.assertTrue(caller_host_tmp.exists(),
                        "caller plugin.json.tmp removed")
        self.assertEqual(caller_host_tmp.read_text(), "caller host data")

    def test_stamp_cleans_up_on_malformed_host(self):
        """When jq fails on a malformed host descriptor the script fails,
        leaves the original file unchanged and does not leak a temp file."""
        pkg = self.work / "pkg-bad"
        pkg.mkdir(parents=True)
        (pkg / "package.json").write_text(
            json.dumps({"name": "test", "version": "0.0.0"}))
        host_dir = pkg / ".claude-plugin"
        host_dir.mkdir()
        host_manifest = host_dir / "plugin.json"
        host_manifest.write_text("not valid json")
        before = set(host_dir.iterdir())
        result = self._run_stamp(pkg, "3.0.0")
        self.assertNotEqual(result.returncode, 0,
                            "expected failure on malformed host descriptor")
        self.assertEqual(host_manifest.read_text(), "not valid json",
                         "malformed host file was modified")
        after = set(host_dir.iterdir())
        self.assertEqual(before, after,
                         f"temp file leaked: {after - before}")

    def test_valid_descriptor_accepted(self):
        """The production check accepts a tarball with the right version."""
        for job_id in self.HOSTS:
            with self.subTest(job=job_id):
                result = self._layout(job_id, {"name": "test", "version": "5.6.7"})
                self.assertEqual(result.returncode, 0,
                                 f"valid descriptor rejected for {job_id}: {result.stderr}")

    def test_non_version_change_accepted(self):
        """The check accepts a descriptor whose non-version fields differ."""
        for job_id in self.HOSTS:
            with self.subTest(job=job_id):
                result = self._layout(job_id, {"name": "changed", "version": "5.6.7",
                                               "description": "new"})
                self.assertEqual(result.returncode, 0,
                                 f"non-version change rejected for {job_id}: {result.stderr}")

    def test_stale_version_rejected(self):
        """The check rejects a tarball whose host descriptor has the wrong version."""
        for job_id in self.HOSTS:
            with self.subTest(job=job_id):
                result = self._layout(job_id, {"name": "test", "version": "0.0.0"})
                self.assertNotEqual(result.returncode, 0,
                                    f"stale version not rejected for {job_id}")

    def test_missing_descriptor_rejected(self):
        """The check rejects a tarball that has no host descriptor at all."""
        for job_id in self.HOSTS:
            with self.subTest(job=job_id):
                result = self._layout(job_id, None)
                self.assertNotEqual(result.returncode, 0,
                                    f"missing descriptor not rejected for {job_id}")

    def test_malformed_descriptor_rejected(self):
        """The check rejects a tarball whose host descriptor is not valid JSON."""
        for job_id in self.HOSTS:
            with self.subTest(job=job_id):
                result = self._layout(job_id, b"not json")
                self.assertNotEqual(result.returncode, 0,
                                    f"malformed descriptor not rejected for {job_id}")

if __name__ == "__main__":
    unittest.main()
