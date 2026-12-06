#!/usr/bin/env python3
"""One composite action of .github/actions, run as GitHub's runner runs it, for the tool fallback
proofs (.github/ci/jobs/tool-fallback.test.sh and tool-fallback-arm.test.sh): each runs an install
action's steps outside GitHub Actions, in a Bazel test. It is the harnesses' code and no test of
its own, and its name holds `.test.` as theirs do: .github/scripts/check-ci-tools.sh reads the
release address its stand-in of oven-sh/setup-bun fetches (setup_bun_release) as a test's (rule
3 b), since that stand-in fetches what the action it stands in for fetches.

Usage: composite-action.test.py <action directory> [<input>=<value>...]

It reads <action directory>/action.yml and runs its steps in order, as the runner runs the steps of
a composite action:
- a step's `if:` is read first: a step with none runs where no step before it failed
  (`success()`), one whose `if:` calls no status function runs where that holds and no step
  failed (`success() && (<its if>)`), and a step it holds false is skipped;
- a `run:` step, whose shell must be bash, runs as `bash --noprofile --norc -eo pipefail <its
  body>`, after each `${{ <expression> }}` of its body and of its `env:` is replaced by that
  expression's value, with its `env:` over the environment, GITHUB_ACTION_PATH the action's
  directory, and a GITHUB_ENV, GITHUB_PATH and GITHUB_OUTPUT file of its own;
- after a step, each variable it wrote to GITHUB_ENV is set for every later step and each
  directory it wrote to GITHUB_PATH goes first on PATH, and both are written on to the caller's
  own GITHUB_ENV and GITHUB_PATH, so the step of the harness that ran this action sets them for
  the harness's later steps, as a composite action's steps set them for the job's; what it wrote
  to GITHUB_OUTPUT is what `steps.<its id>.outputs.<name>` reads;
- a step that fails fails the action, and every later step whose `if:` calls neither `always()`
  nor `failure()` is skipped, but where the step carries `continue-on-error: true`, which leaves
  its outcome `failure` and the action going;
- the action's own `outputs:` are written to the caller's GITHUB_OUTPUT.

The one `uses:` step of the actions those proofs run is oven-sh/setup-bun, the Node action
.github/actions/setup-bun pins, and no Node action runs here, so a stand-in of it runs in its place
(setup_bun_release below says what it does of that action, and what it leaves out). Any other
`uses:` step that its `if:` does not skip is refused.

An expression holds string literals in single quotes, true, false, null, the contexts inputs,
steps, github, runner and env, the operators ! == != && || and parentheses, and the functions
success(), failure(), always(), cancelled() and startsWith(). github holds job (GITHUB_JOB), ref
(GITHUB_REF), repository (GITHUB_REPOSITORY), event (empty) and token, which is empty: a Bazel test
holds no token, so a step that hands one on (install-jj's MISE_GITHUB_TOKEN) hands on none, and
mise reads GitHub's API without one. runner holds os, arch and temp. An input the action does not
declare, and any other name or function, is refused, so an action that comes to read one fails
here by its name rather than running on a wrong value.

Exit 0 where the action succeeded, 1 where it failed, 2 where it holds what this program does not
run.
"""

import os
import platform
import re
import shutil
import stat
import subprocess
import sys
import tempfile
import time
import zipfile
from pathlib import Path

import yaml


class Refused(Exception):
    """What this program does not run, named."""


# ---------------------------------------------------------------- expressions

TOKEN = re.compile(
    r"\s*(?:(?P<string>'(?:[^']|'')*')"
    r"|(?P<op>==|!=|&&|\|\||!|\(|\)|,)"
    r"|(?P<name>[A-Za-z_][A-Za-z0-9_-]*(?:\.[A-Za-z_][A-Za-z0-9_-]*)*))"
)


def tokens(text):
    position, found = 0, []
    while position < len(text):
        if text[position:].strip() == "":
            break
        match = TOKEN.match(text, position)
        if not match:
            raise Refused(f"the expression {text!r} holds {text[position:]!r}, which this program does not read")
        position = match.end()
        kind = match.lastgroup
        found.append((kind, match.group(kind)))
    return found


def text_of(value):
    """A value as GitHub writes it into a script: null as nothing, a boolean as true or false."""
    if value is None:
        return ""
    if isinstance(value, bool):
        return "true" if value else "false"
    return str(value)


def truthy(value):
    if isinstance(value, bool):
        return value
    return value is not None and value != ""


class Expression:
    """One expression, read by recursive descent: || over && over == and != over ! over a term."""

    def __init__(self, text, context):
        self.text = text
        self.items = tokens(text)
        self.at = 0
        self.context = context

    def peek(self):
        return self.items[self.at] if self.at < len(self.items) else (None, None)

    def take(self, op=None):
        kind, value = self.peek()
        if op is not None and value != op:
            raise Refused(f"the expression {self.text!r} wants {op!r} where it has {value!r}")
        self.at += 1
        return kind, value

    def value(self):
        result = self.either()
        if self.at != len(self.items):
            raise Refused(f"the expression {self.text!r} goes on past what this program reads of it")
        return result

    def either(self):
        left = self.both()
        while self.peek() == ("op", "||"):
            self.take()
            right = self.both()
            left = left if truthy(left) else right
        return left

    def both(self):
        left = self.compare()
        while self.peek() == ("op", "&&"):
            self.take()
            right = self.compare()
            left = right if truthy(left) else left
        return left

    def compare(self):
        left = self.negation()
        while self.peek()[1] in ("==", "!="):
            _, op = self.take()
            right = self.negation()
            # GitHub compares two strings without regard to case.
            same = text_of(left).casefold() == text_of(right).casefold()
            left = same if op == "==" else not same
        return left

    def negation(self):
        if self.peek() == ("op", "!"):
            self.take()
            return not truthy(self.negation())
        return self.term()

    def term(self):
        kind, value = self.take()
        if kind == "string":
            return value[1:-1].replace("''", "'")
        if kind == "op" and value == "(":
            inner = self.either()
            self.take(")")
            return inner
        if kind == "name":
            if self.peek() == ("op", "("):
                self.take()
                arguments = []
                if self.peek() != ("op", ")"):
                    arguments.append(self.either())
                    while self.peek() == ("op", ","):
                        self.take()
                        arguments.append(self.either())
                self.take(")")
                return self.context.call(value, arguments)
            if value in ("true", "false"):
                return value == "true"
            if value == "null":
                return None
            return self.context.lookup(value)
        raise Refused(f"the expression {self.text!r} holds {value!r} where a value goes")


class Context:
    """What an expression of one step of the action reads."""

    def __init__(self, inputs, steps, env):
        self.inputs = inputs
        self.steps = steps
        self.env = env
        self.failed = False

    def lookup(self, dotted):
        root, *path = dotted.split(".")
        if root == "inputs":
            if len(path) != 1 or path[0] not in self.inputs:
                raise Refused(f"{dotted} is no input this action declares")
            return self.inputs[path[0]]
        machine = platform.machine()
        contexts = {
            "steps": self.steps,
            "github": {
                "job": self.env.get("GITHUB_JOB", ""),
                "ref": self.env.get("GITHUB_REF", ""),
                "repository": self.env.get("GITHUB_REPOSITORY", ""),
                "event": {},
                "token": "",
            },
            "runner": {
                "os": "Linux",
                "arch": {"x86_64": "X64", "aarch64": "ARM64", "arm64": "ARM64"}.get(machine, machine),
                "temp": self.env.get("RUNNER_TEMP", ""),
            },
            "env": self.env,
        }
        if root not in contexts:
            raise Refused(f"{dotted} reads the context {root}, which this program does not hold")
        value = contexts[root]
        for name in path:
            # A property a context does not hold is null, as GitHub reads it.
            value = value.get(name) if isinstance(value, dict) else None
        return value

    def call(self, name, arguments):
        if name == "success" and not arguments:
            return not self.failed
        if name == "failure" and not arguments:
            return self.failed
        if name == "always" and not arguments:
            return True
        if name == "cancelled" and not arguments:
            return False
        if name == "startsWith" and len(arguments) == 2:
            return text_of(arguments[0]).casefold().startswith(text_of(arguments[1]).casefold())
        raise Refused(f"{name}() with {len(arguments)} arguments is no function this program runs")


PLACEHOLDER = re.compile(r"\$\{\{(.*?)\}\}", re.S)


def expand(text, context):
    """Each ${{ }} of the text replaced by its expression's value."""
    return PLACEHOLDER.sub(lambda match: text_of(Expression(match.group(1), context).value()), str(text))


STATUS = re.compile(r"\b(success|failure|always|cancelled)\s*\(")


def runs(step, context):
    """Whether the step's `if:` holds, as the runner reads it."""
    condition = step.get("if")
    if condition is None:
        return not context.failed
    if isinstance(condition, bool):
        return condition and not context.failed
    condition = str(condition).strip()
    whole = PLACEHOLDER.fullmatch(condition)
    if whole:
        condition = whole.group(1)
    held = truthy(Expression(condition, context).value())
    if not STATUS.search(condition):
        held = held and not context.failed
    return held


# ---------------------------------------------------------------- the files a step writes


def read_pairs(path):
    """The NAME=value and NAME<<DELIMITER lines of a GITHUB_ENV or GITHUB_OUTPUT file, in order."""
    pairs = []
    if not path.exists():
        return pairs
    lines = path.read_text().split("\n")
    index = 0
    while index < len(lines):
        line = lines[index]
        index += 1
        if line == "":
            continue
        if "<<" in line and ("=" not in line or line.index("<<") < line.index("=")):
            name, delimiter = line.split("<<", 1)
            body = []
            while index < len(lines) and lines[index] != delimiter:
                body.append(lines[index])
                index += 1
            if index == len(lines):
                raise Refused(f"{path}: the value of {name} opened with <<{delimiter} never ends")
            index += 1
            pairs.append((name, "\n".join(body)))
        elif "=" in line:
            name, value = line.split("=", 1)
            pairs.append((name, value))
        else:
            raise Refused(f"{path}: the line {line!r} is neither NAME=value nor NAME<<DELIMITER")
    return pairs


def write_pairs(path_name, pairs):
    """Those pairs appended to the caller's file, each as one NAME<<DELIMITER block."""
    if not path_name or not pairs:
        return
    with open(path_name, "a") as handle:
        for name, value in pairs:
            delimiter = f"ghadelimiter_{os.getpid()}_{time.monotonic_ns()}"
            handle.write(f"{name}<<{delimiter}\n{value}\n{delimiter}\n")


def append_lines(path_name, lines):
    if path_name and lines:
        with open(path_name, "a") as handle:
            for line in lines:
                handle.write(f"{line}\n")


# ---------------------------------------------------------------- the stand-in of oven-sh/setup-bun


def setup_bun_release(arguments, env, files):
    """The steps of oven-sh/setup-bun v2.2.0 that these proofs read, run in its place.

    As that action does (its src/action.ts): it reads the version from `bun-version-file`, puts
    ~/.bun/bin on PATH before it fetches anything, links ~/.bun/bin/bunx to the bun beside it,
    keeps a bun already at ~/.bun/bin/bun whose `--revision` is that version (a cache hit, which
    it logs as `Using existing Bun installation`), and otherwise downloads
    https://github.com/oven-sh/bun/releases/download/bun-v<version>/bun-linux-<arch>.zip (the
    -baseline build on an x86_64 machine with no avx2), takes the bun out of it into ~/.bun/bin,
    and writes its outputs bun-version, bun-revision, bun-path and cache-hit.
    What it leaves out: the Actions cache, which no Bazel test can reach (`no-cache` is read and
    changes nothing, since nothing is restored here whatever it says), and the registries input,
    which no caller passes. Its download is one curl through the step's proxy variables, three
    attempts, in place of @actions/tool-cache's own three; a refused download fails the step, as
    that action's does, and .github/actions/setup-bun's next step reads the second source.
    """
    for name in arguments:
        if name not in ("bun-version-file", "no-cache"):
            raise Refused(f"oven-sh/setup-bun's input {name} is none this stand-in reads")
    version_file = arguments.get("bun-version-file")
    if not version_file:
        raise Refused("oven-sh/setup-bun is called with no bun-version-file, the one version input this stand-in reads")
    version = Path(env.get("GITHUB_WORKSPACE", "."), version_file).read_text().strip()
    home = Path(env["HOME"])
    bin_dir = home / ".bun" / "bin"
    bin_dir.mkdir(parents=True, exist_ok=True)
    with open(files["GITHUB_PATH"], "a") as handle:
        handle.write(f"{bin_dir}\n")
    bun = bin_dir / "bun"
    bunx = bin_dir / "bunx"
    if not bunx.exists() and not bunx.is_symlink():
        bunx.symlink_to(bun)

    def revision():
        try:
            answer = subprocess.run([str(bun), "--revision"], capture_output=True, text=True, env=env, check=True)
        except (OSError, subprocess.CalledProcessError):
            return ""
        return answer.stdout.strip()

    cache_hit = False
    found = revision() if os.access(bun, os.X_OK) else ""
    if found and found.split("+", 1)[0] == version:
        cache_hit = True
        print("Using existing Bun installation", flush=True)
    else:
        machine = platform.machine()
        if machine == "x86_64":
            avx2 = False
            try:
                avx2 = "avx2" in Path("/proc/cpuinfo").read_text()
            except OSError:
                pass
            asset = "bun-linux-x64" if avx2 else "bun-linux-x64-baseline"
        elif machine in ("aarch64", "arm64"):
            asset = "bun-linux-aarch64"
        else:
            raise Refused(f"oven-sh/setup-bun has no build for a {machine} machine")
        url = f"https://github.com/oven-sh/bun/releases/download/bun-v{version}/{asset}.zip"
        print(f"Downloading a new version of Bun: {url}", flush=True)
        with tempfile.TemporaryDirectory(dir=env.get("RUNNER_TEMP")) as scratch:
            archive = Path(scratch, f"{asset}.zip")
            fetched = subprocess.run(
                ["curl", "-fsSL", "--retry", "2", "--retry-delay", "5", "-o", str(archive), url], env=env
            )
            if fetched.returncode != 0:
                print(f"::error::Failed to download Bun from {url}: curl exited {fetched.returncode}", flush=True)
                return 1
            with zipfile.ZipFile(archive) as held:
                data = held.read(f"{asset}/bun")
            staged = Path(scratch, "bun")
            staged.write_bytes(data)
            staged.chmod(staged.stat().st_mode | stat.S_IXUSR | stat.S_IXGRP | stat.S_IXOTH)
            os.replace(staged, bun)
        found = revision()
    with open(files["GITHUB_OUTPUT"], "a") as handle:
        handle.write(f"bun-version={found.split('+', 1)[0]}\n")
        handle.write(f"bun-revision={found}\n")
        handle.write(f"bun-path={bun}\n")
        handle.write(f"cache-hit={'true' if cache_hit else 'false'}\n")
    return 0


STAND_INS = {"oven-sh/setup-bun@": setup_bun_release}


# ---------------------------------------------------------------- the action


def main(argv):
    """The action argv names, run with the inputs argv gives."""
    if len(argv) < 2:
        raise Refused("usage: composite-action.test.py <action directory> [<input>=<value>...]")
    directory = Path(argv[1]).resolve()
    action = yaml.safe_load((directory / "action.yml").read_text())
    if (action.get("runs") or {}).get("using") != "composite":
        raise Refused(f"{directory}/action.yml is no composite action")
    declared = action.get("inputs") or {}
    inputs = {name: text_of((spec or {}).get("default", "")) for name, spec in declared.items()}
    for given in argv[2:]:
        name, equals, value = given.partition("=")
        if not equals or name not in declared:
            raise Refused(f"{given!r} gives no input {directory.name} declares ({', '.join(declared) or 'none'})")
        inputs[name] = value

    caller = {name: os.environ.get(name, "") for name in ("GITHUB_ENV", "GITHUB_PATH", "GITHUB_OUTPUT")}
    env = dict(os.environ)
    steps = {}
    context = Context(inputs, steps, env)
    scratch = Path(tempfile.mkdtemp(prefix="composite-action.", dir=env.get("RUNNER_TEMP")))
    try:
        return run_steps(directory, action, env, context, steps, caller, scratch)
    finally:
        shutil.rmtree(scratch, ignore_errors=True)


def run_steps(directory, action, env, context, steps, caller, scratch):
    """The action's steps, then its outputs; 0 where it succeeded, 1 where it failed."""
    print(f"composite-action: {directory.name}", flush=True)
    for number, step in enumerate(action["runs"].get("steps") or [], 1):
        label = step.get("name") or step.get("id") or step.get("uses") or f"step {number}"
        record = {"outputs": {}, "outcome": "skipped", "conclusion": "skipped"}
        if step.get("id"):
            steps[step["id"]] = record
        if not runs(step, context):
            print(f"composite-action: {directory.name}: skipped: {label}", flush=True)
            continue
        print(f"composite-action: {directory.name}: {label}", flush=True)
        files = {name: scratch / f"{name.lower()}-{number}" for name in ("GITHUB_ENV", "GITHUB_PATH", "GITHUB_OUTPUT")}
        for path in files.values():
            path.write_text("")
        step_env = dict(env)
        step_env.update({name: expand(value, context) for name, value in (step.get("env") or {}).items()})
        step_env.update({name: str(path) for name, path in files.items()})
        step_env["GITHUB_ACTION_PATH"] = str(directory)
        if "uses" in step:
            uses = str(step["uses"])
            stand_in = next((run for prefix, run in STAND_INS.items() if uses.startswith(prefix)), None)
            if stand_in is None:
                raise Refused(f"{directory.name} uses {uses}, which this program does not run")
            arguments = {name: expand(value, context) for name, value in (step.get("with") or {}).items()}
            status = stand_in(arguments, step_env, files)
        elif "run" in step:
            if step.get("shell") != "bash":
                raise Refused(f"{directory.name}'s step {label!r} runs in {step.get('shell')!r}, and this program runs bash alone")
            script = scratch / f"step-{number}.sh"
            script.write_text(expand(step["run"], context))
            status = subprocess.run(["bash", "--noprofile", "--norc", "-eo", "pipefail", str(script)], env=step_env).returncode
        else:
            raise Refused(f"{directory.name}'s step {label!r} has neither run nor uses")

        set_env = read_pairs(files["GITHUB_ENV"])
        for name, value in set_env:
            env[name] = value
        write_pairs(caller["GITHUB_ENV"], set_env)
        added = [line for line in files["GITHUB_PATH"].read_text().split("\n") if line]
        for line in added:
            env["PATH"] = f"{line}:{env.get('PATH', '')}"
        append_lines(caller["GITHUB_PATH"], added)
        record["outputs"] = dict(read_pairs(files["GITHUB_OUTPUT"]))
        record["outcome"] = "success" if status == 0 else "failure"
        record["conclusion"] = record["outcome"]
        if status != 0:
            print(f"composite-action: {directory.name}: {label} exited {status}", flush=True)
            if step.get("continue-on-error") is True:
                record["conclusion"] = "success"
            else:
                context.failed = True

    outputs = [(name, expand((spec or {}).get("value", ""), context)) for name, spec in (action.get("outputs") or {}).items()]
    write_pairs(caller["GITHUB_OUTPUT"], outputs)
    print(f"composite-action: {directory.name}: {'failure' if context.failed else 'success'}", flush=True)
    return 1 if context.failed else 0


if __name__ == "__main__":
    try:
        sys.exit(main(sys.argv))
    except Refused as refused:
        print(f"::error::composite-action: {refused}", file=sys.stderr, flush=True)
        sys.exit(2)
