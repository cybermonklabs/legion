"""Each family's paths in release-version-args.json cover the code that the family ships.

A commit outside those paths releases nothing. envoy_infra has no list: release-plan-envoy-infra.sh
asks go for its paths.
"""

import ast
import fnmatch
from functools import lru_cache
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import unittest

import yaml


SCRIPTS = Path(__file__).resolve().parent
ROOT = SCRIPTS.parent.parent
FAMILIES = json.loads((SCRIPTS.parent / "release-version-args.json").read_text())
UNSHIPPED = {"@legion/dispatch-e2e", "@legion/test-fixtures"}


def pathspec_matches(spec, path):
    """git's default pathspec match: the path itself, a directory above it, or a wildcard pattern whose * crosses /."""
    spec, path = spec.rstrip("/"), path.rstrip("/")
    return path == spec or path.startswith(spec + "/") or any(c in spec for c in "*?[") and fnmatch.fnmatchcase(path, spec)


def covered(path, paths):
    """Whether `git log -- <paths>` sees a change to path (a file, or a directory written with a trailing /)."""
    excluded = [entry.removeprefix(":(exclude)") for entry in paths if entry.startswith(":(exclude)")]
    included = [entry for entry in paths if not entry.startswith(":(exclude)")]
    return any(pathspec_matches(entry, path) for entry in included) and not any(
        pathspec_matches(entry, path) for entry in excluded
    )


def runfile(variable, default):
    """A program the Bazel target names by its runfiles path (rlocationpath); a direct run may name any path."""
    value = os.environ.get(variable)
    if not value:
        return default
    runfiles = os.environ.get("TEST_SRCDIR")
    return str(Path(runfiles) / value if runfiles else Path(value).resolve())


def go_packages(family):
    labels = (ROOT / f"{family}_release_packages").read_text().split()
    return {label[2:].split(":")[0] for label in labels if label.startswith("//")}


def go_sources(family):
    """The repository files the family's programs are built from: the source files of their build graph."""
    labels = (ROOT / f"{family}_release_sources").read_text().split()
    return {label[2:].lstrip(":").replace(":", "/", 1) for label in labels if label.startswith("//")}


def missed_by_git(files, paths):
    """The files that `git log -- <paths>` would not see, asked of git over a scratch index that holds them."""
    return missed_by_git_each(files, [paths])[0]


def missed_by_git_each(files, lists):
    """missed_by_git for each of several lists of paths, over one scratch index."""
    with tempfile.TemporaryDirectory() as scratch:
        for path in files:
            (Path(scratch) / path).parent.mkdir(parents=True, exist_ok=True)
            (Path(scratch) / path).touch()
        env = dict(os.environ, GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull)
        subprocess.run(["git", "init", "-q"], cwd=scratch, env=env, check=True)
        subprocess.run(["git", "add", "-A"], cwd=scratch, env=env, check=True)
        listed = [subprocess.run(["git", "ls-files", "-z", "--", *paths], cwd=scratch, env=env, check=True,
                                 stdout=subprocess.PIPE, text=True).stdout.split("\0") for paths in lists]
    return [sorted(set(files) - set(seen)) for seen in listed]


@lru_cache(maxsize=None)
def tracked_paths():
    """The checkout's files: `git ls-files`. Under Bazel, where the test runs in a copy of its runfiles and no
    git repository, the same list, which the packages repository writes from the checkout's git index
    (LEGION_TRACKED_FILES). The release lists are git pathspecs and the trigger filters git's changed files,
    so the tests read git's list and not Bazel's tree, which leaves out tracked files (a package whose
    all_files is empty, an ignored directory) and lists the files below a tracked symlink to a directory."""
    tracked = runfile("LEGION_TRACKED_FILES", None)
    if tracked:
        text = Path(tracked).read_bytes()
        paths = frozenset(path for path in text.decode().split("\0") if path)
        print(f"{tracked}: {len(paths)} paths, sha256 {hashlib.sha256(text).hexdigest()}", file=sys.stderr)
        if not paths:
            raise AssertionError(f"no file listed in {tracked}: the packages repository found no git checkout")
        # The list answers for the files the test reads from its checkout, so it must hold them all: each
        # file under .github and the root package.json and BUILD.bazel.
        read = [path.relative_to(ROOT).as_posix() for path in (ROOT / ".github").rglob("*")
                if path.is_file() and "__pycache__" not in path.parts]
        read += [name for name in ("package.json", "BUILD.bazel") if (ROOT / name).is_file()]
        if not read or set(read) - paths:
            raise AssertionError(f"{tracked} lacks files the test reads from the checkout: {sorted(set(read) - paths) or 'none read'}")
        hold_against_tree(paths, tracked)
    elif "TEST_SRCDIR" in os.environ:
        raise AssertionError("LEGION_TRACKED_FILES is unset: under Bazel the test has no list of the checkout's files")
    else:
        listed = subprocess.run(["git", "ls-files", "-z"], cwd=ROOT, check=True, stdout=subprocess.PIPE, text=True).stdout
        paths = frozenset(path for path in listed.split("\0") if path)
    if not paths:
        raise AssertionError("no file listed in git ls-files: the test would read an empty checkout")
    return paths


def hold_against_tree(paths, tracked):
    """Hold git's list against Bazel's, the //:tree_paths listing (LEGION_TREE_PATHS), which Bazel builds from
    the files on disk: a path that a release list or the CLI trigger covers and that one list holds must be in
    the other. Bazel's glob lists the files below a tracked symlink to a directory and not the symlink, so a
    tree path below a tracked path stands for that tracked path."""
    listing = runfile("LEGION_TREE_PATHS", None)
    if not listing:
        raise AssertionError("LEGION_TREE_PATHS is unset: git's list cannot be held against Bazel's tree")
    text = Path(listing).read_bytes()
    tree = frozenset(path for path in text.decode().split("\n") if path)
    print(f"{listing}: {len(tree)} paths, sha256 {hashlib.sha256(text).hexdigest()}", file=sys.stderr)

    def linked(path):
        return next((up for i in range(1, path.count("/") + 1) if (up := path.rsplit("/", i)[0]) in paths), None)

    expanded = {linked(path) for path in tree - paths} - {None}
    untracked = sorted(path for path in tree - paths if not linked(path))
    absent = sorted(paths - tree - expanded)
    print(f"tracked and not in the tree, {len(absent)}: {absent}; in the tree below a tracked path, "
          f"{len(expanded)}: {sorted(expanded)}; in the tree and not tracked, {len(untracked)}: {untracked}", file=sys.stderr)
    differ = [path for path in [*absent, *untracked] if release_covered(path)]
    if differ:
        raise AssertionError(f"{tracked} and {listing} differ in paths that a release list or the CLI trigger "
                             f"covers: {differ}")


@lru_cache(maxsize=None)
def release_lists():
    """Each release list (a family's paths or patch_paths), and the CLI workflow's pull_request paths."""
    lists = tuple(tuple(entries) for family in FAMILIES.values() for key in ("paths", "patch_paths") if (entries := family.get(key)))
    document = yaml.safe_load((SCRIPTS.parent / "workflows/release-legion-cli.yaml").read_text())
    return lists, tuple(document.get("on", document.get(True))["pull_request"]["paths"])


def release_covered(path):
    """Whether a release list or the CLI workflow's pull_request trigger covers path."""
    lists, trigger = release_lists()
    return any(covered(path, entries) for entries in lists) or trigger_matches(trigger, path)


@lru_cache(maxsize=None)
def tracked_directories():
    """Each directory that holds a tracked file, at any depth, as a path from the repository's root."""
    return frozenset(path.rsplit("/", i)[0] for path in tracked_paths() for i in range(1, path.count("/") + 1))


@lru_cache(maxsize=None)
def bun_lock():
    """Bun's resolution of the committed manifests: the lock that real Bun, the one .bun-version pins (LEGION_BUN),
    writes (`bun install --lockfile-only`) from copies of the root package.json, bun.lock, each workspace's
    package.json and each patch the root applies, as Bun parses it. Bun writes the lock from the manifests, so a
    dependency a manifest adds is in it whether or not the committed bun.lock holds it: `bun install
    --frozen-lockfile` passes a bun.lock that lacks an added `workspace:*` dependency. A manifest Bun cannot
    resolve fails it, and so does one Bun resolves only through the registry (a folder dependency), which a Bazel
    test cannot reach."""
    bun = runfile("LEGION_BUN", shutil.which("bun") or "bun")
    root = json.loads((ROOT / "package.json").read_text())
    patterns = [directory for directory in root["workspaces"] if any(character in directory for character in "*?[{!")]
    if patterns:
        raise AssertionError(f"the root package.json's workspaces hold the patterns {patterns}, which this test does not copy for Bun")
    inputs = ["package.json", "bun.lock", *(f"{directory}/package.json" for directory in root["workspaces"]),
              *root.get("patchedDependencies", {}).values()]
    with tempfile.TemporaryDirectory() as name:
        scratch = Path(name)
        for path in inputs:
            (scratch / "tree" / path).parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(ROOT / path, scratch / "tree" / path)
        env = {"PATH": os.environ.get("PATH", ""), "HOME": str(scratch), "TMPDIR": str(scratch), "DO_NOT_TRACK": "1",
               "BUN_INSTALL_CACHE_DIR": str(scratch / "cache"), "XDG_CACHE_HOME": str(scratch / "cache")}
        install = subprocess.run([bun, "install", "--lockfile-only", "--ignore-scripts"], cwd=scratch / "tree", env=env,
                                 capture_output=True, text=True)
        if install.returncode:
            raise AssertionError(f"{bun} install --lockfile-only could not resolve the committed manifests: "
                                 f"{install.stdout}{install.stderr}")
        parsed = subprocess.run([bun, "-e", 'process.stdout.write(JSON.stringify(require("./bun.lock")))'],
                                cwd=scratch / "tree", env=env, capture_output=True, text=True)
        if parsed.returncode:
            raise AssertionError(f"{bun} could not read the lock it wrote: {parsed.stderr}")
        return json.loads(parsed.stdout)


def lock_keys(key, dependency):
    """The keys under which Bun's lock may hold `dependency` of the package at `key`, nearest first: below `key`,
    below each package `key` is nested in, then at the top."""
    segments = re.findall(r"@[^/]+/[^/]+|[^/]+", key)
    return [*("/".join([*segments[:depth], dependency]) for depth in range(len(segments), 0, -1)), dependency]


def plugin_packages(family):
    """The family's own package and each local package it is built from, through the others too: each
    dependency of every kind that Bun's lock (bun_lock) resolves to a workspace (`<name>@workspace:<directory>`)
    or to a local path (`file:`, `link:`), under any name and from any specifier. A family package that no
    workspace holds (codex-envoy, built into packages/claude-envoy/codex) starts from its own manifest."""
    lock = bun_lock()
    workspaces = lock["workspaces"]
    name = "@sjawhar/" + family.replace("_", "-")
    start = next((directory for directory, record in workspaces.items() if record.get("name") == name), None)
    if start is None:
        manifests = [(file.parent.relative_to(ROOT).as_posix(), manifest)
                     for pattern in ("packages/*/package.json", "packages/*/*/package.json", "plugins/*/package.json")
                     for file in ROOT.glob(pattern) if (manifest := json.loads(file.read_text())).get("name") == name]
        if len(manifests) != 1:
            raise AssertionError(f"no workspace of Bun's lock is {name}, and {len(manifests)} manifests name it")
        start, record = manifests[0]
    else:
        record = workspaces[start]
    found, waiting = set(), [(name, start, record)]
    while waiting:
        key, directory, record = waiting.pop()
        if directory in found:
            continue
        found.add(directory)
        for kind in ("dependencies", "devDependencies", "optionalDependencies", "peerDependencies"):
            for dependency in record.get(kind, {}):
                entry_key = next((candidate for candidate in lock_keys(key, dependency) if candidate in lock["packages"]), None)
                if entry_key is None:
                    raise AssertionError(f"Bun's lock holds no package for {kind} {dependency} of {key}")
                entry = lock["packages"][entry_key]
                name, resolution = re.fullmatch(r"(@?[^@]+)@(.*)", entry[0]).groups()
                local = re.fullmatch(r"(?:workspace|file|link):(.*)", resolution)
                if not local or name in UNSHIPPED:
                    continue
                path = os.path.normpath(local[1])
                if path in workspaces:
                    waiting.append((workspaces[path]["name"], path, workspaces[path]))
                else:
                    waiting.append((entry_key, path, entry[1] if len(entry) > 1 and isinstance(entry[1], dict) else {}))
    return found


def with_called(workflow, seen=None):
    """The workflow's text and the text of each local workflow it calls, through further calls:
    a called workflow's jobs build in the caller's run."""
    seen = set() if seen is None else seen
    if workflow in seen:
        return []
    seen.add(workflow)
    text = (SCRIPTS.parent / "workflows" / workflow).read_text()
    calls = [job["uses"] for job in (yaml.safe_load(text).get("jobs") or {}).values() if "uses" in job]
    local = [call for call in calls if call.startswith("./")]
    if [call for call in local if not re.fullmatch(r"\./\.github/workflows/[\w.-]+", call)]:
        raise AssertionError(f"{workflow} calls a local workflow this walk does not read: {local}")
    return [text, *(part for call in local for part in with_called(call.rsplit("/", 1)[1], seen))]


def trigger_matches(patterns, path):
    """Whether GitHub's on.<event>.paths filter matches a changed file, for the two forms pull_request_paths
    admits: a literal path, which matches that file alone, and "<directory>/**", which matches every file
    below the directory (`**` matches any characters, `/` among them: GitHub's filter pattern cheat sheet)."""
    return any(path == pattern or pattern.endswith("/**") and path.startswith(pattern[:-2]) for pattern in patterns)


def pull_request_paths(test):
    """The CLI workflow's pull_request paths, refusing every key and pattern form trigger_matches does not read:
    no branch filter (every base branch, main among them), no negation, no wildcard but a final /**."""
    document = yaml.safe_load((SCRIPTS.parent / "workflows/release-legion-cli.yaml").read_text())
    trigger = document.get("on", document.get(True))["pull_request"]
    test.assertEqual(sorted(set(trigger) - {"types", "paths"}), [])
    test.assertLessEqual({"opened", "synchronize", "ready_for_review"}, set(trigger["types"]))
    patterns = trigger["paths"]
    test.assertGreater(len(patterns), 0)
    literal = re.compile(r"[\w.-]+(?:/[\w.-]+)*")
    test.assertEqual([pattern for pattern in patterns if not literal.fullmatch(pattern.removesuffix("/**"))], [])
    return patterns


# The build-input test runs the steps that build and check the CLI packages: each step of the build and
# ship_check jobs of release-legion-cli.yaml and of the local actions they use (ActionsRun).
CLI_WORKFLOW = ".github/workflows/release-legion-cli.yaml"
CLI_JOBS = ("build", "ship_check")
# The files those steps open that no CLI release is built from, each with the reason: a change to one
# releases nothing. The test fails when no step opens one of them any more.
NOT_RELEASE_INPUTS = {
    ".github/scripts/release-push.sh": "the no-credential tripwire, which reads no build input and writes no file",
    ".github/scripts/ci-tools.sh": "setup-bun's digest check of the Bun that .bun-version pins, which installs "
                                   "that Bun or fails: the Bun is the same whatever this script says",
    ".github/ci-tools.yaml": "the digest row that script checks the Bun that .bun-version pins against: the Bun is "
                             "the same whatever this file says",
}
# The actions those steps use that the test has no copy of, by their pinned reference: the with: keys whose
# values name files of the checkout that the action reads, and its other with: keys. ActionsRun.unrun stands
# in for each; any other action, or another key, fails the run.
UNRUN_ACTIONS = {
    "actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1": ((), ("persist-credentials",)),
    "actions/setup-go@d8cbb8045d7f43706b9177cceb36c1f91a6644d5": (("go-version-file", "cache-dependency-path"),
                                                                 ("go-download-base-url", "token", "cache")),
    "oven-sh/setup-bun@0c5077e51419868618aeaa5fe8019c62421857d6": (("bun-version-file",), ("no-cache",)),
    "actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9": ((), ("name", "path", "if-no-files-found")),
    "actions/download-artifact@9000827ccba6bdab643e8b6fd33ac0654aef8333": ((), ("name", "path")),
}
# The value of each expression in those steps that no step's output gives: a release run on main, of the
# version the stand-in go stamps into the program it builds.
DECLARED_EXPRESSIONS = {"inputs.version || '0.0.0-ci'": "1.2.3", "github.ref != 'refs/heads/main'": "false"}
# The one step condition the jobs hold: the run lists a binary (the test's list names one).
LISTED_CONDITION = "steps.config.outputs.targets != '[]'"
# The programs a setup step puts on PATH. Until one does, each name refuses to run.
SETUP_PROGRAMS = ("go", "gofmt", "bun", "bunx", "legion-cli-release")

TRACE_CONTROL_STEP = "the trace's control step"
TRACE_CONTROL = {"package.json": "cat package.json >/dev/null 2>&1 || true", "bun.lock": "[ -f bun.lock ] || true"}
STRACE_EVENTS = "trace=%file,fchdir,clone,clone3,fork,vfork"

# The stand-in for go that actions/setup-go puts on PATH: it logs each call and answers the calls the steps
# and the release tool make. `go -C tools build` of the release tool gives the Bazel-built tool; a `go build`
# of a listed program gives a program that prints its name and the version stamped with -X; `go -C <module>
# build` of go-licenses needs the module's go.mod and go.sum and gives a program that exits 0.
STAND_IN_GO = """
import os, pathlib, shutil, sys
arguments = sys.argv[1:]
with open(os.environ["RELEASE_PATHS_CALLS"], "a") as log:
    print("go", *arguments, file=log)
if arguments == ["env", "GOROOT"]:
    print(os.environ["RELEASE_PATHS_GOROOT"])
elif arguments == ["env", "GOVERSION", "GOHOSTOS", "GOHOSTARCH"]:
    print("go1.0", "linux", "amd64", sep="\\n")
elif arguments[:1] == ["-C"] and arguments[2:6] == ["build", "-trimpath", "-buildvcs=false", "-o"] \\
        and arguments[7:] == ["./legion-cli-release/cmd/legion-cli-release"]:
    shutil.copyfile(os.environ["RELEASE_PATHS_TOOL"], arguments[6])
    pathlib.Path(arguments[6]).chmod(0o755)
elif arguments[:1] == ["-C"] and arguments[2:4] == ["build", "-o"] and arguments[5:] == ["github.com/google/go-licenses/v2"]:
    for name in ("go.mod", "go.sum"):
        if not (pathlib.Path(arguments[1]) / name).is_file():
            sys.exit(f"stand-in go: {arguments[1]} holds no {name}")
    pathlib.Path(arguments[4]).write_text("#!/bin/sh\\nexit 0\\n")
    pathlib.Path(arguments[4]).chmod(0o755)
elif arguments[:4] == ["build", "-trimpath", "-buildvcs=false", "-ldflags"] and len(arguments) == 8 and arguments[5] == "-o":
    if not list(pathlib.Path(arguments[7]).glob("*.go")):
        sys.exit(f"stand-in go: no Go file in {arguments[7]}")
    version = arguments[4].split("=", 1)[1]
    pathlib.Path(arguments[6]).write_text(
        f"#!{sys.executable}\\nimport os, sys\\nif sys.argv[1:] == ['--version']: print(os.path.basename(sys.argv[0]), {version!r})\\n"
        "elif sys.argv[1:] != ['--help']: sys.exit(2)\\n")
elif arguments[:2] not in (["list", "-m"], ["list", "-deps"]):
    sys.exit(f"stand-in go: unexpected arguments {arguments}")
"""


def c_string(text):
    """The string strace prints in C's quoted form, without its quotes, as a path."""
    return ast.literal_eval(f'"{text}"').encode("latin-1").decode("utf-8", "surrogateescape")


def syscall_arguments(text):
    """The top-level arguments of a syscall strace prints, split at the commas outside quotes and brackets."""
    arguments, depth, quoted, start, index = [], 0, False, 0, 0
    while index < len(text):
        character = text[index]
        if quoted:
            if character == "\\":
                index += 1
            elif character == '"':
                quoted = False
        elif character == '"':
            quoted = True
        elif character in "[{(<":
            depth += 1
        elif character in "]})>":
            depth -= 1
        elif character == "," and depth == 0:
            arguments.append(text[start:index].strip())
            start = index + 1
        index += 1
    return arguments + [text[start:].strip()] if text.strip() else arguments


def traced_paths(log, directory):
    """Each path a syscall names in an `strace -f -y` log, made absolute, with the syscall's line. strace writes
    the directory of a relative path's directory argument (AT_FDCWD</dir>, 3</dir>). A syscall that takes none
    (open, stat, chdir, execve) resolves against its process's directory: the last one strace wrote for that
    process or one chdir or fchdir set, else its parent's, and `directory` for the first process."""
    records, pending = [], {}
    for line in Path(log).read_text(errors="surrogateescape").splitlines():
        match = re.match(r"(\d+) +(.*)", line)
        if not match:
            continue
        pid, text = int(match[1]), match[2]
        if text.endswith(" <unfinished ...>"):
            pending[pid] = text[: -len(" <unfinished ...>")]
            continue
        resumed = re.match(r"<\.\.\. \w+ resumed>(.*)", text)
        if resumed:
            text = pending.pop(pid, "") + resumed[1]
        call = re.fullmatch(r"(\w+)\((.*)\)\s+=\s+(.*)", text)
        if call:
            records.append((pid, call[1], syscall_arguments(call[2]), call[3], text))
    parents = {int(result.split()[0]): pid for pid, name, _, result, _ in records
               if name in ("clone", "clone3", "fork", "vfork") and re.match(r"\d+\b", result)}
    directories = {records[0][0]: str(directory)} if records else {}

    def here(pid):
        if pid not in directories:
            directories[pid] = here(parents[pid]) if pid in parents else str(directory)
        return directories[pid]

    found = []
    for pid, name, arguments, result, text in records:
        for argument in arguments:
            if at := re.fullmatch(r"AT_FDCWD<(/.*)>", argument):
                directories[pid] = c_string(at[1])
        base = here(pid)
        for index, argument in enumerate(arguments):
            if argument.startswith('"') and argument.endswith('"'):
                parent = re.fullmatch(r"(?:AT_FDCWD|\d+)<(/.*)>", arguments[index - 1]) if index else None
                found.append((os.path.normpath(os.path.join(c_string(parent[1]) if parent else base, c_string(argument[1:-1]))), text))
        if name == "chdir" and result.startswith("0") and found:
            directories[pid] = found[-1][0]
        elif name == "fchdir" and result.startswith("0") and (held := re.fullmatch(r"\d+<(/.*)>", arguments[0])):
            directories[pid] = c_string(held[1])
    return found


def command_file(path):
    """The values a step wrote to a runner command file (GITHUB_OUTPUT, GITHUB_ENV): `name=value` lines and
    `name<<delimiter` blocks that end at a line holding the delimiter alone."""
    values, lines, index = {}, Path(path).read_text().splitlines(), 0
    while index < len(lines):
        line = lines[index]
        block = re.fullmatch(r"([^=]+)<<(.+)", line)
        if block:
            if block[2] not in lines[index + 1:]:
                raise AssertionError(f"{path}: {line} has no closing line")
            end = lines.index(block[2], index + 1)
            values[block[1]] = "\n".join(lines[index + 1:end])
            index = end + 1
        elif "=" in line:
            name, value = line.split("=", 1)
            values[name] = value
            index += 1
        elif line:
            raise AssertionError(f"{path}: {line!r} is no name=value line")
        else:
            index += 1
    return values


def copy_listed(paths, tree):
    """A copy in tree of the checkout's files at paths, made by Python alone, with no program from the host: each
    file's bytes and mode where this test has the file, and an empty file elsewhere."""
    tree.mkdir(parents=True)
    for directory in sorted({os.path.dirname(path) for path in paths} - {""}):
        (tree / directory).mkdir(parents=True, exist_ok=True)
    for path in paths:
        if (ROOT / path).is_file():
            shutil.copy(ROOT / path, tree / path)
        else:
            (tree / path).touch()


def link_listed(source, paths, tree):
    """A hardlink farm in tree of the files at paths in source."""
    tree.mkdir(parents=True)
    for directory in sorted({os.path.dirname(path) for path in paths} - {""}):
        (tree / directory).mkdir(parents=True, exist_ok=True)
    for path in paths:
        os.link(source / path, tree / path)


class ActionsSetup:
    """What the traced runs of the CLI jobs (ActionsRun) share: the workflow; for each legion_cli list, the files its
    tree holds; one copy of the files that any of those trees holds, of which each run's tree is a hardlink farm;
    and the stand-in programs."""

    def __init__(self, test, scratch, patterns, keys):
        self.scratch = scratch
        self.workflow = yaml.safe_load((ROOT / CLI_WORKFLOW).read_text())
        test.assertNotIn("defaults", self.workflow)
        runner_files = {CLI_WORKFLOW} | {f"{step['uses'][2:]}/action.yml" for job in CLI_JOBS for step in self.workflow["jobs"][job]["steps"]
                                         if step.get("uses", "").startswith("./")}
        test.assertEqual(sorted(path for path in runner_files if not trigger_matches(patterns, path)), [],
                         "files the runner reads for these jobs that the pull request trigger does not match")
        matched = [path for path in tracked_paths() if path in NOT_RELEASE_INPUTS or trigger_matches(patterns, path)]
        self.files = {key: runner_files | {path for path in matched if path in NOT_RELEASE_INPUTS or covered(path, FAMILIES["legion_cli"][key])}
                      for key in keys}
        self.copy = scratch / "copy"
        copy_listed(sorted(set().union(*self.files.values())), self.copy)
        self.copied = self.states()
        for directory, program, text in [(scratch / "setup-go", "go", STAND_IN_GO), (scratch / "goroot/bin", "go", STAND_IN_GO),
                                         *((scratch / "unset", name, f"import sys\nsys.exit('{name}: no setup step of this job put "
                                            f"{name} on PATH')\n") for name in SETUP_PROGRAMS)]:
            directory.mkdir(parents=True, exist_ok=True)
            (directory / program).write_text(f"#!{sys.executable}\n{text}")
            (directory / program).chmod(0o755)

    def states(self):
        """Each copied file's size, modification time and mode."""
        return {path: (state.st_size, state.st_mtime_ns, state.st_mode)
                for path in set().union(*self.files.values()) for state in [(self.copy / path).stat()]}

    def changed(self):
        """The files of the copy whose size, modification time or mode differ from what the setup made: a step that
        writes a file of its tree in place writes the copy too."""
        now = self.states()
        return sorted(path for path, state in self.copied.items() if now[path] != state)


class ActionsRun:
    """The CLI build and check jobs' real steps, run as GitHub's runner runs them, each under strace, in a tree
    of only the files a legion_cli list covers and the pull request trigger matches.

    The tree holds the tracked files that the legion_cli list `key` covers and the trigger matches,
    NOT_RELEASE_INPUTS, and the workflow and the local actions the jobs use, which the runner reads; a file's
    bytes are the checkout's where this test has the file, and empty elsewhere. It is a hardlink farm of the
    setup's copy (ActionsSetup), but for its CLI list, which names one program, built by the stand-in go. Each
    `run:` step is its script with its expressions replaced, run by bash with the runner's options; a local
    action's steps run in its place. Each step's GITHUB_OUTPUT, GITHUB_ENV and GITHUB_PATH reach the steps after
    it. An action the test has no copy of (UNRUN_ACTIONS) has a stand-in, and the files its with: values name must
    be in the tree. Any other step form, action, condition or expression fails the run. Each job has its own runner
    temporary directory and home; artifacts pass between jobs. strace records the syscalls that name a file, and the
    process and directory changes that place a relative name (STRACE_EVENTS)."""

    STEP_KEYS = {"id", "name", "if", "uses", "with", "env", "run", "shell", "working-directory", "continue-on-error",
                 "timeout-minutes"}
    JOB_KEYS = {"if", "needs", "name", "runs-on", "timeout-minutes", "cache-mode", "permissions", "outputs", "strategy",
                "env", "steps"}

    def __init__(self, test, setup, key, strace):
        self.test, self.setup, self.strace = test, setup, strace
        self.scratch = setup.scratch / key
        self.tree, self.traced, self.outputs, self.count = self.scratch / "tree", [], {}, 0
        self.workflow, self.files = setup.workflow, setup.files[key]
        link_listed(setup.copy, sorted(self.files), self.tree)
        self.directories = {"."} | {path.rsplit("/", i)[0] for path in self.files for i in range(1, path.count("/") + 1)}
        listed = self.tree / ".github/legion-cli.json"
        config = json.loads(listed.read_text())
        config["binaries"] = {"fixture": {"package": "release-paths-fixture/cmd/fixture", "stamp": "main.version",
                                          "plugins": [], "image": False, "floating": False}}
        listed.unlink()
        listed.write_text(json.dumps(config))
        (self.tree / "release-paths-fixture/cmd/fixture").mkdir(parents=True)
        (self.tree / "release-paths-fixture/go.mod").write_text("module example.com/fixture\n\ngo 1.22\n")
        (self.tree / "release-paths-fixture/cmd/fixture/main.go").write_text("package main\n\nfunc main() {}\n")
        self.calls = self.scratch / "calls"
        self.calls.touch()
        machine = {"x86_64": "amd64", "aarch64": "arm64", "arm64": "arm64"}[os.uname().machine]
        self.target = f"{os.uname().sysname.lower()}/{machine}"

    def job(self, name):
        definition = self.workflow["jobs"][name]
        self.test.assertEqual(sorted(set(definition) - self.JOB_KEYS), [], name)
        base = self.scratch / name
        self.home, self.temp = base / "home", base / "temp"
        for directory in (self.home, self.temp):
            directory.mkdir(parents=True)
        self.path, self.set_env = [], {}
        values = {"runner.temp": str(self.temp)}
        if "strategy" in definition:
            self.test.assertEqual(definition["strategy"], {"fail-fast": False, "matrix": {"target": "${{ fromJSON(needs.build.outputs.targets) }}"}})
            targets = json.loads(self.outputs["build"]["config"]["targets"])
            matched = [entry for entry in targets if entry["platform"] == self.target]
            self.test.assertEqual(len(matched), 1, f"the build lists no target of this host, {self.target}: {targets}")
            values.update({"matrix.target.platform": matched[0]["platform"], "matrix.target.runner": matched[0]["runner"]})
        scope = {"values": values, "outputs": {}}
        env = {key: self.substitute(str(value), scope) for key, value in {**self.workflow.get("env", {}), **definition.get("env", {})}.items()}
        self.steps(name, definition["steps"], scope, env, None)
        self.outputs[name] = scope["outputs"]

    def steps(self, where, steps, scope, env, action):
        for index, step in enumerate(steps, 1):
            label = f"{where} step {index}"
            self.test.assertEqual(sorted(set(step) - self.STEP_KEYS), [], label)
            if "if" in step:
                self.test.assertEqual(step["if"], LISTED_CONDITION, f"{label}: a condition the test does not read")
                self.test.assertNotEqual(self.substitute("${{ steps.config.outputs.targets }}", scope), "[]", label)
            step_env = {**env, **{key: self.substitute(str(value), scope) for key, value in step.get("env", {}).items()}}
            inputs = {key: self.substitute(str(value).lower() if isinstance(value, bool) else str(value), scope)
                      for key, value in step.get("with", {}).items()}
            if step.get("uses", "").startswith("./"):
                produced = self.composite(label, step["uses"][2:], inputs, step_env)
            elif "uses" in step:
                produced = self.unrun(label, step["uses"], inputs)
            else:
                self.test.assertIn(step.get("shell"), (None, "bash"), f"{label} runs a shell the test does not run")
                directory = self.tree / self.substitute(step.get("working-directory", "."), scope)
                produced = self.run(label, self.substitute(step["run"], scope), step.get("shell"), directory, step_env, action)
            if "id" in step:
                scope["outputs"][step["id"]] = produced

    def substitute(self, text, scope):
        def value(match):
            expression = match[1].strip()
            output = re.fullmatch(r"steps\.([\w-]+)\.outputs\.([\w-]+)", expression)
            if expression in scope["values"]:
                return scope["values"][expression]
            if expression in DECLARED_EXPRESSIONS:
                return DECLARED_EXPRESSIONS[expression]
            if output and output[2] in scope["outputs"].get(output[1], {}):
                return scope["outputs"][output[1]][output[2]]
            raise AssertionError(f"the expression ${{{{ {expression} }}}}, to which the test gives no value")
        return re.sub(r"\$\{\{(.*?)\}\}", value, text)

    def composite(self, label, action, inputs, env):
        self.test.assertIn(f"{action}/action.yml", self.files, f"{label} uses {action}, which the tree does not hold")
        document = yaml.safe_load((self.tree / action / "action.yml").read_text())
        self.test.assertEqual(document["runs"].get("using"), "composite", label)
        declared = document.get("inputs") or {}
        self.test.assertEqual(sorted(set(inputs) - set(declared)), [], f"{label} gives {action} inputs it does not declare")
        values = {f"inputs.{name}": inputs.get(name, str(spec.get("default", ""))) for name, spec in declared.items()}
        values["runner.temp"] = str(self.temp)
        self.steps(f"{label} ({action})", document["runs"]["steps"], {"values": values, "outputs": {}}, env, action)
        return {}

    def unrun(self, label, uses, inputs):
        self.test.assertIn(uses, UNRUN_ACTIONS, f"{label} uses an action the test cannot run")
        files, others = UNRUN_ACTIONS[uses]
        self.test.assertEqual(sorted(set(inputs) - set(files) - set(others)), [], f"{label} gives {uses} inputs the test does not read")
        for key in files:
            for path in filter(None, (line.strip() for line in inputs.get(key, "").splitlines())):
                self.traced.append((os.path.normpath(self.tree / path), label, f"{uses} with.{key}: {path}"))
                self.test.assertTrue((self.tree / path).is_file(), f"{label} reads {path}, which the tree does not hold")
        action = uses.split("@")[0]
        if action == "actions/setup-go":
            self.path.insert(0, str(self.setup.scratch / "setup-go"))
        elif action == "oven-sh/setup-bun":
            installed = self.home / ".bun/bin"
            installed.mkdir(parents=True)
            (installed / "bun").symlink_to(runfile("LEGION_BUN", shutil.which("bun") or "bun"))
            (installed / "bunx").symlink_to("bun")
            self.path.insert(0, str(installed))
            return {"cache-hit": "false"}
        elif action == "actions/upload-artifact":
            self.test.assertTrue(any(Path(inputs["path"]).rglob("*")), f"{label}: no file at {inputs['path']}")
            shutil.copytree(inputs["path"], self.scratch / "artifacts" / inputs["name"])
        elif action == "actions/download-artifact":
            shutil.copytree(self.scratch / "artifacts" / inputs["name"], inputs["path"], dirs_exist_ok=True)
        return {}

    def run(self, label, script, shell, directory, env, action):
        self.count += 1
        files = {name: self.scratch / f"{self.count}.{name}" for name in ("GITHUB_OUTPUT", "GITHUB_ENV", "GITHUB_PATH", "GITHUB_STEP_SUMMARY")}
        for path in files.values():
            path.touch()
        program = self.scratch / f"{self.count}.sh"
        program.write_text(script)
        environment = {"PATH": os.pathsep.join([*self.path, str(self.setup.scratch / "unset"), os.environ["PATH"]]), "HOME": str(self.home),
                       "RUNNER_TEMP": str(self.temp), "GITHUB_WORKSPACE": str(self.tree), "CI": "true", "GITHUB_ACTIONS": "true",
                       "GIT_CONFIG_NOSYSTEM": "1", "LANG": "C.UTF-8", "RELEASE_PATHS_CALLS": str(self.calls),
                       "RELEASE_PATHS_GOROOT": str(self.setup.scratch / "goroot"),
                       "RELEASE_PATHS_TOOL": runfile("LEGION_CLI_RELEASE_TEST_BINARY", "legion-cli-release"),
                       **self.set_env, **env, **{name: str(path) for name, path in files.items()}}
        if action:
            environment["GITHUB_ACTION_PATH"] = str(self.tree / action)
        options = ["-e"] if shell is None else ["--noprofile", "--norc", "-eo", "pipefail"]
        log = self.scratch / f"{self.count}.trace"
        step = subprocess.run([self.strace, "-f", "--seccomp-bpf", "-qq", "-y", "-s", "4096", "-e", STRACE_EVENTS, "-e", "signal=none",
                               "-o", str(log), "bash", *options, str(program)],
                              cwd=directory, env=environment, capture_output=True, text=True)
        self.test.assertEqual(step.returncode, 0, f"{label} failed: {step.stdout}{step.stderr}")
        found = traced_paths(log, directory)
        self.test.assertIn(str(program), {path for path, _ in found},
                           f"{label}: the trace {log} ({log.stat().st_size} bytes) shows no open of the step's script: an empty or blind trace")
        self.traced += [(path, label, line) for path, line in found]
        self.set_env.update(command_file(files["GITHUB_ENV"]))
        for line in files["GITHUB_PATH"].read_text().splitlines():
            if line:
                self.path.insert(0, line)
        return command_file(files["GITHUB_OUTPUT"])

    def unseen_control_reads(self):
        """Run TRACE_CONTROL's reads of files the tree does not hold as a step, and return the files its trace does
        not name. Its names do not stay in the run's trace."""
        start = len(self.traced)
        self.run(TRACE_CONTROL_STEP, "".join(f"{line}\n" for line in TRACE_CONTROL.values()), None, self.tree, {}, None)
        seen = {os.path.relpath(path, self.tree) for path, _, _ in self.traced[start:] if path.startswith(f"{self.tree}/")}
        del self.traced[start:]
        return sorted(set(TRACE_CONTROL) - seen)

    def opened(self):
        """Each path in the tree that a traced process or an unrun action's file input names."""
        return {os.path.relpath(path, self.tree) for path, _, _ in self.traced if path.startswith(f"{self.tree}/")}

    def outside(self):
        """(path, step, syscall) for each tracked file or directory that a step names and the tree does not
        hold, and each one of the test's own checkout that a step names."""
        found = []
        for path, label, line in self.traced:
            for root, files, directories in ((self.tree, self.files, self.directories), (ROOT, frozenset(), frozenset())):
                if path.startswith(f"{root}/"):
                    relative = os.path.relpath(path, root)
                    if relative in tracked_paths() and relative not in files or relative in tracked_directories() and relative not in directories:
                        found.append((relative, label, line[:300]))
        return found


class ReleasePathsTest(unittest.TestCase):
    def test_covered_reads_paths_as_git_does(self):
        # release-bump.sh hands a family's paths to `git log --`, so covered() must answer as git does:
        # for every family's lists, and for an exact file excluded.
        lists = [entries for family in FAMILIES.values() if isinstance(family, dict)
                 for key in ("paths", "patch_paths") if (entries := family.get(key))]
        lists.append(["tools/", ":(exclude)tools/go.mod"])
        files = set()
        for entries in lists:
            for entry in entries:
                spec = entry.removeprefix(":(exclude)")
                stem = re.split(r"[*?\[]", spec, maxsplit=1)[0].rstrip("/")
                files |= {stem + "x/f"}
                if spec == stem:
                    files |= {stem, stem + ".x"}
                else:
                    files |= {f"{stem}/a.go", f"{stem}/x/a_test.go", f"{stem}/x/testdata/f", f"{stem}/x/y/testdata/z/b.go"}
        files = {path for path in files if not any(other.startswith(path + "/") for other in files)}
        self.assertIn("tools/go.mod", files)
        with tempfile.TemporaryDirectory() as scratch:
            for path in files:
                (Path(scratch) / path).parent.mkdir(parents=True, exist_ok=True)
                (Path(scratch) / path).touch()
            env = dict(os.environ, GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull)
            subprocess.run(["git", "init", "-q"], cwd=scratch, env=env, check=True)
            subprocess.run(["git", "add", "-A"], cwd=scratch, env=env, check=True)
            for entries in lists:
                with self.subTest(paths=entries):
                    listed = subprocess.run(["git", "ls-files", "-z", "--", *entries], cwd=scratch, env=env, check=True,
                                            stdout=subprocess.PIPE, text=True).stdout.split("\0")
                    seen = {path for path in listed if path}
                    self.assertNotEqual(seen, set())
                    self.assertEqual(sorted(path for path in files if covered(path, entries)), sorted(seen))

    def test_go_families_cover_every_file_their_programs_are_built_from(self):
        for family in ("legion", "legion_envoy"):
            with self.subTest(family=family):
                sources = go_sources(family)
                self.assertGreater(len(sources), 100)
                self.assertEqual(missed_by_git(sources, FAMILIES[family]["paths"]), [])

    def test_cli_paths_cover_the_programs_declared_for_release(self):
        programs = ast.literal_eval((ROOT / "BUILD.bazel").read_text().split("_RELEASE_PROGRAMS = ", 1)[1].split("\n}", 1)[0] + "\n}")
        cli_programs = programs.get("legion_cli")
        self.assertIsNotNone(cli_programs, "the CLI family needs its own program list")
        binaries = json.loads((SCRIPTS.parent / "legion-cli.json").read_text())["binaries"]
        self.assertEqual(set(cli_programs), {"//" + entry["package"] for entry in binaries.values()})
        query = ROOT / "legion_cli_release_sources"
        if not binaries:
            self.assertFalse(query.exists())
            return
        sources = go_sources("legion_cli")
        for entry in binaries.values():
            self.assertTrue(any(path.startswith(entry["package"] + "/") for path in sources), entry["package"])
        self.assertEqual(missed_by_git(sources, FAMILIES["legion_cli"]["paths"]), [])

    def test_cli_paths_cover_the_release_tool_files(self):
        sources = go_sources("legion_cli_tool")
        self.assertTrue(any(path.startswith("tools/legion-cli-release/cmd/legion-cli-release/") for path in sources), sources)
        self.assertEqual(missed_by_git(sources, FAMILIES["legion_cli"]["paths"]), [])

    def test_cli_npm_packages_are_the_ones_the_release_builds(self):
        # The names come from legion-cli-release build itself, over the listed targets, with a stand-in
        # go; the release planner and the publisher read the names from release-version-args.json.
        producer = runfile("LEGION_CLI_RELEASE_TEST_BINARY", "legion-cli-release")
        fake_go = runfile("LEGION_CLI_GO_TEST_BINARY", None)
        targets = json.loads((SCRIPTS.parent / "legion-cli.json").read_text())["targets"]
        fixture = {"package": "packages/fixture/cmd/fixture", "stamp": "main.version", "plugins": [], "image": False, "floating": False}
        with tempfile.TemporaryDirectory() as scratch:
            repo = Path(scratch)
            (repo / ".github").mkdir()
            (repo / ".github/legion-cli.json").write_text(json.dumps({"binaries": {"fixture": fixture}, "targets": targets}))
            (repo / "packages/fixture/cmd/fixture").mkdir(parents=True)
            (repo / "packages/fixture/go.mod").write_text("module example.com/fixture\n\ngo 1.22\n")
            (repo / "packages/fixture/cmd/fixture/main.go").write_text("package main\n\nfunc main() {}\n")
            (repo / "LICENSE").write_text("fixture licence\n")
            env = os.environ | ({"PATH": f"{Path(fake_go).parent}{os.pathsep}{os.environ['PATH']}"} if fake_go else {})
            build = subprocess.run([producer, "build", "--version", "", "--out", "out", "--no-notices", "--no-pack"],
                                   cwd=repo, env=env, capture_output=True, text=True)
            self.assertEqual(build.returncode, 0, build.stderr)
            built = [json.loads(manifest.read_text())["name"] for manifest in (repo / "out/npm").glob("*/package.json")]
        self.assertNotEqual(built, [], "the build made no platform package")
        self.assertCountEqual(FAMILIES["legion_cli"]["npm"], built)

    def test_cli_pull_requests_check_every_release_path(self):
        # GitHub starts the workflow for a pull request event of a listed type that changes a file an
        # on.pull_request.paths pattern matches. Each file that either legion_cli list covers, and each
        # source file of the release tool and of the CLI programs, is checked against the trigger as the
        # file it is, whatever way the lists spell its directory.
        patterns = pull_request_paths(self)
        lists = [FAMILIES["legion_cli"][key] for key in ("paths", "patch_paths")]
        release = sorted(path for path in tracked_paths() if any(covered(path, entries) for entries in lists))
        self.assertGreater(len(release), 0)
        built = go_sources("legion_cli_tool") | (go_sources("legion_cli") if (ROOT / "legion_cli_release_sources").exists() else set())
        self.assertGreater(len(built), 0)
        for paths in (release, sorted(built)):
            unmatched = [path for path in paths if not trigger_matches(patterns, path)]
            self.assertEqual(unmatched[:20], [], f"{len(unmatched)} files no pull_request.paths pattern matches")

    def test_cli_release_build_opens_no_file_outside_its_lists(self):
        """The build and ship_check jobs' real steps (ActionsRun), in a tree of the tracked files that a legion_cli
        list covers and the pull request trigger matches, each step under strace: a tracked path outside that tree
        that a step's processes open, stat or run fails the test, a read that tolerates a missing file too. The
        trace must see each step's shell open its script, the release tool read the CLI list, each of
        NOT_RELEASE_INPUTS opened, and each read of TRACE_CONTROL, which a step makes after the jobs and whose
        files the tree does not hold: a trace blind to any of those fails the test. The two lists' runs share one
        setup (ActionsSetup), which no step may change."""
        strace = runfile("LEGION_STRACE", None if "TEST_SRCDIR" in os.environ else shutil.which("strace"))
        self.assertTrue(strace, "no strace: under Bazel LEGION_STRACE names the pinned one; a direct run takes strace from PATH")
        patterns = pull_request_paths(self)
        self.assertEqual(sorted(path for path in NOT_RELEASE_INPUTS if not trigger_matches(patterns, path)), [])
        keys = ("paths", "patch_paths")
        with tempfile.TemporaryDirectory() as name:
            setup = ActionsSetup(self, Path(name).resolve(), patterns, keys)
            for key in keys:
                with self.subTest(key=key):
                    run = ActionsRun(self, setup, key, strace)
                    for job in CLI_JOBS:
                        run.job(job)
                    self.assertEqual(sorted(path for path in TRACE_CONTROL if path not in tracked_paths() or path in run.files), [],
                                     "TRACE_CONTROL reads tracked files that the tree does not hold")
                    self.assertEqual(run.unseen_control_reads(), [], f"reads of {TRACE_CONTROL_STEP} that the trace does not show")
                    outside = run.outside()
                    self.assertEqual(outside[:20], [], f"{len(outside)} names of tracked paths outside the tree of legion_cli {key}")
                    opened = run.opened()
                    self.assertIn(".github/legion-cli.json", opened, "the trace saw no step read the CLI list")
                    self.assertEqual(sorted(set(NOT_RELEASE_INPUTS) - opened), [], "NOT_RELEASE_INPUTS that no step opens")
                    log = run.calls.read_text().splitlines()
                    for call in (r"go -C tools build .* \./legion-cli-release/cmd/legion-cli-release",
                                 r"go -C \S+/tools/pinned/go-licenses build .* github\.com/google/go-licenses/v2", r"go list -deps .*"):
                        self.assertTrue(any(re.fullmatch(call, line) for line in log), f"no call {call} in {log}")
                    self.assertEqual(setup.changed(), [], "files of the shared copy that a step changed")
                    print(f"legion_cli {key}: {strace} traced {run.count} steps, {len(run.traced)} names", file=sys.stderr)

    def test_no_exclude_cancels_a_path_its_list_names(self):
        # release-bump.sh hands each list to `git log --`, so git answers, over a scratch index, whether a
        # file that each named entry stands for survives the whole list, the exclusions included, in every
        # spelling git reads (exact, a wildcard, a parent directory, :! and :^, magic words): the named file
        # itself, or a file directly in a named directory (a tracked directory, or an entry ending in /).
        directories = tracked_directories()
        lists = {(family, key): entry.get(key, []) for family, entry in FAMILIES.items() if isinstance(entry, dict)
                 for key in ("paths", "patch_paths")}
        probes = {}
        for where, entries in lists.items():
            for path in entries:
                if not path.startswith(":"):
                    named = path.rstrip("/")
                    probe = f"{named}/release-paths-probe" if path.endswith("/") or named in directories else named
                    probes.setdefault(where, {})[probe] = path
        every = {probe for own in probes.values() for probe in own}
        for (where, entries), missed in zip(lists.items(), missed_by_git_each(every, list(lists.values()))):
            with self.subTest(family=where[0], key=where[1]):
                self.assertGreater(len(probes.get(where, {})), 0)
                self.assertEqual([probes[where][probe] for probe in missed if probe in probes[where]], [])

    def test_the_go_programs_are_the_ones_the_release_builds(self):
        for family, module, sources in (
            ("legion", "packages/daemon", ("scripts/release-build-legion.sh",)),
            ("legion_envoy", "packages/envoy", ("scripts/release-build-agent-secrets.sh", "scripts/release-build-envoy-follow.sh", "workflows/release.yaml")),
        ):
            with self.subTest(family=family):
                text = "\n".join(
                    part for source in sources
                    for part in (with_called(source.removeprefix("workflows/")) if source.startswith("workflows/")
                                 else [(SCRIPTS.parent / source).read_text()])
                )
                built = {f"{module}/cmd/{program}" for program in re.findall(r"(?:\./cmd/|\bagent-secrets[\w-]*=)([\w-]+)", text)}
                self.assertEqual({package for package in go_packages(family) if package.rpartition("/")[0] == f"{module}/cmd"}, built)

    def test_plugin_families_cover_every_workspace_package_they_are_built_from(self):
        for family in ("pi_envoy", "pi_legion", "pi_dispatch", "claude_envoy", "codex_envoy"):
            with self.subTest(family=family):
                packages = plugin_packages(family)
                if family != "codex_envoy":
                    self.assertIn("packages/pi-shared", packages)
                for key in ("paths", "patch_paths"):
                    self.assertEqual([entry for entry in FAMILIES[family][key] if entry.startswith(":")], [])
                self.assertEqual(sorted(package for package in packages if not covered(package + "/", FAMILIES[family]["paths"])), [])

    def test_every_dispatch_skill_is_in_the_host_dispatch_families(self):
        """skills/asd-ste100/ and skills/plain-words/ name claude-code-dispatch and
        codex-dispatch in their front matter, so a change to either skill must
        trigger a release of both host Dispatch families.  This test reads the
        front matter to discover which skills claim each family, then asserts
        that every claimed skill directory appears in the family's patch_paths
        and paths lists in release-version-args.json."""
        front_matter_pat = re.compile(r'^---\n([\s\S]*?)\n---\n')
        skills_root = ROOT / "skills"
        # Map plugin name -> set of skill directory names that claim it.
        plugin_skills = {}
        for skill_dir in sorted(skills_root.iterdir()):
            skill_md = skill_dir / "SKILL.md"
            if not skill_dir.is_dir() or not skill_md.exists():
                continue
            match = front_matter_pat.match(skill_md.read_text())
            if match is None:
                continue
            for line in match.group(1).split("\n"):
                if line.strip().startswith("plugins:"):
                    for name in line.split(":", 1)[1].strip().split():
                        plugin_skills.setdefault(name, set()).add(skill_dir.name)
        for family, plugin in (
            ("claude_code_dispatch", "claude-code-dispatch"),
            ("codex_dispatch", "codex-dispatch"),
            ("pi_dispatch", "pi-dispatch"),
        ):
            with self.subTest(family=family):
                expected_skills = plugin_skills.get(plugin, set())
                self.assertGreater(len(expected_skills), 0, f"no skills claim {plugin}")
                entry = FAMILIES[family]
                for skill_name in sorted(expected_skills):
                    skill_path = f"skills/{skill_name}/"
                    self.assertIn(skill_path, entry["patch_paths"],
                                  f"{skill_path} missing from {family} patch_paths")
                    self.assertIn(skill_path, entry["paths"],
                                  f"{skill_path} missing from {family} paths")
