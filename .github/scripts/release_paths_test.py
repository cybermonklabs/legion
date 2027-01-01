"""Each family's paths in release-version-args.json cover the code that the family ships.

A commit outside those paths releases nothing. envoy_infra has no list: release-plan-envoy-infra.sh
asks go for its paths.
"""

import ast
from collections import namedtuple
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
    """The family's own workspace and each local package it is built from, through the others too: each
    dependency of every kind that Bun's lock (bun_lock) resolves to a workspace (`<name>@workspace:<directory>`)
    or to a local path (`file:`, `link:`), under any name and from any specifier."""
    lock = bun_lock()
    workspaces = lock["workspaces"]
    start = next(directory for directory, record in workspaces.items() if record.get("name") == "@sjawhar/" + family.replace("_", "-"))
    found, waiting = set(), [(workspaces[start]["name"], start, workspaces[start])]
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


# The build-input test reads the steps that build and check the CLI packages: each step of the two composite
# actions and of the build and ship_check jobs of release-legion-cli.yaml. It names the files each `with:` and
# `env:` value and each word of each `run:` names, and it refuses, as a step it does not read, a word in a
# path position that it cannot resolve to a tracked file, a directory or a place outside the checkout.
CLI_ACTIONS = (".github/actions/legion-cli-release", ".github/actions/setup-bun")
CLI_JOBS = ("build", "ship_check")
# The two files those steps name that no CLI release is built from, each with the reason: a change to one
# releases nothing. The test fails when no step names one of them any more.
NOT_RELEASE_INPUTS = {
    ".github/scripts/release-push.sh": "the no-credential tripwire, which reads no build input and writes no file",
    ".github/scripts/ci-tools.sh": "setup-bun's digest check of the Bun that .bun-version pins, which installs "
                                   "that Bun or fails: the Bun is the same whatever this script says",
}

# A `run:` as the test reads it. A word is a tuple of parts:
#   Lit(text, glob): a literal character or string; glob is true for an unquoted *, ? or [,
#   Var(name, values): a parameter expansion, with the words it can put in place of the parameter
#     (${name:-word} and the like), Sub(commands): a command substitution, $(...) or `...`,
#   Expr(text): a GitHub expression ${{ ... }}, which GitHub replaces before the shell runs.
Lit = namedtuple("Lit", "text glob")
Var = namedtuple("Var", "name values")
Sub = namedtuple("Sub", "commands")
Expr = namedtuple("Expr", "text")
# A simple command: its words, and its redirections as (operator, word).
Command = namedtuple("Command", "words redirections")

OPERATORS = ("<<<", "&&", "||", ";;", ">>", ">&", "<&", "&>", ">|", "<<", ";", "&", "|", "(", ")", "<", ">", "\n")
REDIRECTIONS = {"<<<", ">>", ">&", "<&", "&>", ">|", "<<", "<", ">"}
KEYWORDS = {"if", "then", "elif", "else", "fi", "do", "done", "while", "until", "!", "{", "}"}
OUTSIDE, TEXT = "outside the checkout", "text"
# The commands the test reads. Every word after a command's name is placed as a path the command may open; jq
# and `go -C` have their own rules in command_reads. Any other command fails the test, because the test cannot
# tell which of its words it opens: an interpreter's program text, a revision path such as HEAD:package.json,
# or a subcommand's own rules. A command named by a path outside the checkout ($HOME/.bun/bin/bun) is matched on
# its last part, and a tracked script only when NOT_RELEASE_INPUTS holds it.
KNOWN_COMMANDS = {
    # Shell builtins and keywords that open no file but their operands.
    ".", "source", "[", "case", "command", "continue", "echo", "exit", "for", "hash", "printf", "read", "set", "true",
    # File tools whose operands are every file they open.
    "chmod", "dirname", "grep", "ln", "mkdir", "rm", "tee", "tr", "uname",
    "go", "jq",
    # The release tool: test_cli_release_build_opens_no_file_outside_its_lists checks the files it opens.
    "legion-cli-release",
    # setup-bun's functions from .github/scripts/ci-tools.sh, which NOT_RELEASE_INPUTS holds.
    "ci_tools_fetch_fallback", "ci_tools_source_name", "ci_tools_verify",
}
# Known commands the test reads only with these arguments.
KNOWN_ARGUMENTS = {"bun": (("--revision",),)}
# Programs that run a program given as an argument; the test refuses that argument whatever the command.
INTERPRETERS = {"bash", "sh", "dash", "zsh", "ksh", "python", "python3", "node", "bun", "deno", "perl", "ruby", "php"}
# Variables the runner sets to places outside the checkout.
OUTSIDE_VARIABLES = {"RUNNER_TEMP", "HOME", "GITHUB_OUTPUT", "GITHUB_PATH", "GITHUB_STEP_SUMMARY"}


class Unread(AssertionError):
    """A step the model does not read: the test refuses it rather than guess what it reads."""


def lex(text, i=0, close=None):
    """bash's tokens of text from i, to close (the `)` or backtick that ends a command substitution) or the
    end: ("word", parts) and ("op", operator). Returns the tokens and the index after close."""
    tokens, parts, quoted, depth = [], [], False, 0

    def end_word():
        if parts:
            tokens.append(("word", tuple(part for part in parts if part != Lit("", False)) or (Lit("", False),)))
            parts.clear()

    while i < len(text):
        char = text[i]
        if not quoted:
            if close == "`" and char == "`" or close == ")" and char == ")" and depth == 0:
                end_word()
                return tokens, i + 1
            if char in " \t":
                end_word()
                i += 1
                continue
            if char == "#" and not parts:
                i = text.find("\n", i) if "\n" in text[i:] else len(text)
                continue
            if char == "\\":
                if text[i + 1:i + 2] != "\n":
                    parts.append(Lit(text[i + 1:i + 2], False))
                i += 2
                continue
            if char == "'":
                end = text.find("'", i + 1)
                if end < 0:
                    raise Unread("an unclosed single quote")
                parts.append(Lit(text[i + 1:end], False))
                i = end + 1
                continue
            if char == '"':
                quoted = True
                parts.append(Lit("", False))
                i += 1
                continue
            redirection = None if parts else re.match(r"[0-9]*(<<<|<<|>>|>&|<&|&>|>\||<|>)", text[i:])
            if redirection:
                tokens.append(("op", redirection[1]))
                i += redirection.end()
                continue
            operator = next((operator for operator in OPERATORS if text.startswith(operator, i)), None)
            if operator:
                end_word()
                depth += operator == "("
                depth -= operator == ")"
                tokens.append(("op", operator))
                i += len(operator)
                continue
            if char == "~" and not parts:
                parts.append(Var("HOME", ()))
                i += 1
                continue
        else:
            if char == '"':
                quoted = False
                i += 1
                continue
            if char == "\\" and text[i + 1:i + 2] in ("$", "`", '"', "\\", "\n"):
                if text[i + 1] != "\n":
                    parts.append(Lit(text[i + 1], False))
                i += 2
                continue
        if text.startswith("${{", i):
            end = text.find("}}", i)
            if end < 0:
                raise Unread("an unclosed ${{")
            parts.append(Expr(text[i + 3:end].strip()))
            i = end + 2
        elif text.startswith("$((", i) or text.startswith("$'", i) or text.startswith('$"', i):
            raise Unread(f"the expansion {text[i:i + 3]}")
        elif text.startswith("$(", i):
            inner, i = lex(text, i + 2, ")")
            parts.append(Sub(commands(inner)))
        elif text.startswith("${", i):
            level, end = 0, i + 1
            while True:
                if end >= len(text):
                    raise Unread("an unclosed ${")
                level += {"{": 1, "}": -1}.get(text[end], 0)
                if level == 0:
                    break
                end += 1
            parts.append(parameter(text[i + 2:end]))
            i = end + 1
        elif char == "$" and (name := re.match(r"\$([A-Za-z_][A-Za-z0-9_]*|[0-9]|[@*#?$!-])", text[i:])):
            parts.append(Var(name[1], ()))
            i += name.end()
        elif char == "`":
            inner, i = lex(text, i + 1, "`")
            parts.append(Sub(commands(inner)))
        else:
            parts.append(Lit(char, not quoted and char in "*?["))
            i += 1
    if quoted or close:
        raise Unread("an unclosed quote or command substitution")
    end_word()
    return tokens, i


def parameter(body):
    """${body}: its name, and the words it can put in the parameter's place: the word of ${name:-word},
    ${name=word} and the like, and the replacement of ${name/pattern/replacement}. A pattern (#, %, /) is no
    value, and a form the model does not read is refused."""
    name = re.match(r"[#!]?([A-Za-z_][A-Za-z0-9_]*|[0-9]+|[@*#?$!-])", body)
    if not name:
        raise Unread(f"the parameter expansion ${{{body}}}")
    rest = body[name.end():]
    if not rest:
        return Var(name[1], ())
    if value := re.match(r":?[-=+?]", rest):
        rest = rest[value.end():]
    elif rest.startswith("/"):
        pattern = re.match(r"/?/?((?:\\.|[^/\\])*)/?", rest)
        rest = rest[pattern.end():]
    elif re.match(r"(##?|%%?)", rest):
        return Var(name[1], ())
    else:
        raise Unread(f"the parameter expansion ${{{body}}}")
    return Var(name[1], tuple(value for kind, value in lex(rest)[0] if kind == "word"))


def commands(tokens):
    """The simple commands of tokens, with `case` patterns and the keywords before a command dropped, and a
    `for` loop's word list kept as the loop's `for NAME in` command."""
    result, words, redirections, pending, cases = [], [], [], None, []

    def flush():
        if words or redirections:
            result.append(Command(tuple(words), tuple(redirections)))
        words.clear()
        redirections.clear()

    for kind, value in tokens:
        if cases and cases[-1] == "pattern":
            if kind == "op" and value == ")":
                cases[-1] = "body"
            elif kind == "word" and joined(value) == "esac":
                cases.pop()
            continue
        if kind == "op" and value in REDIRECTIONS:
            if pending:
                raise Unread(f"a {pending} redirection with no target")
            pending = value
        elif kind == "word" and pending:
            redirections.append((pending, value))
            pending = None
        elif kind == "op":
            if pending:
                raise Unread(f"a {pending} redirection with no target")
            flush()
            if value == ";;" and cases:
                cases[-1] = "pattern"
        elif not words and joined(value) in KEYWORDS:
            continue
        elif not words and joined(value) == "esac" and cases:
            cases.pop()
        else:
            words.append(value)
            if joined(words[0]) == "case" and len(words) == 3 and joined(value) == "in":
                flush()
                cases.append("pattern")
    if pending:
        raise Unread(f"a {pending} redirection with no target")
    flush()
    return result


def joined(word):
    """A word's text, when every part of it is literal; None otherwise."""
    return "".join(part.text for part in word) if all(isinstance(part, Lit) for part in word) else None


def shown(word):
    return "".join(part.text if isinstance(part, Lit) else f"${part.name}" if isinstance(part, Var)
                   else f"${{{{ {part.text} }}}}" if isinstance(part, Expr) else "$(...)" for part in word)


def value_words(value):
    """A with: or env: value's words: split at whitespace outside ${{ }}, no shell quoting, and an unquoted
    *, ? or [ a glob, as the actions that take patterns read it."""
    words, parts, i, text = [], [], 0, str(value).lower() if isinstance(value, bool) else str(value)
    while i < len(text):
        if text.startswith("${{", i):
            end = text.find("}}", i)
            if end < 0:
                raise Unread(f"an unclosed ${{{{ in {text}")
            parts.append(Expr(text[i + 3:end].strip()))
            i = end + 2
        elif text[i].isspace():
            if parts:
                words.append(tuple(parts))
                parts = []
            i += 1
        else:
            parts.append(Lit(text[i], text[i] in "*?["))
            i += 1
    if parts:
        words.append(tuple(parts))
    return words


def split_assignment(word):
    """(name, value word) of an assignment word NAME=value; None for any other word."""
    name = ""
    for index, part in enumerate(word):
        if not isinstance(part, Lit) or part.glob:
            return None
        if part.text == "=" and re.fullmatch(r"[A-Za-z_][A-Za-z0-9_]*", name):
            return name, word[index + 1:]
        name += part.text
        if not re.fullmatch(r"[A-Za-z_][A-Za-z0-9_]*", name):
            return None
    return None


class Shell:
    """One step's shell: where its words resolve (the step's directory and the action it is a step of), and
    the local variables every assignment of which puts outside the checkout."""

    def __init__(self, base, action, outside=frozenset()):
        self.base, self.action, self.outside = base, action, outside

    def entries(self, directory):
        prefix = "" if directory == "." else directory + "/"
        return {path[len(prefix):].split("/", 1)[0] for path in tracked_paths() if path.startswith(prefix)}

    def checkout(self, base, relative):
        path = os.path.normpath(os.path.join(base, relative))
        if path in (".", "..") or path.startswith("../") or path.startswith("/"):
            raise Unread(f"{relative} from {base} is the checkout's root or outside it")
        if path not in tracked_paths() and path not in tracked_directories():
            raise Unread(f"{path} is no tracked file or directory")
        return path

    def root(self, part):
        """Where a word that starts with part starts: OUTSIDE, a checkout directory, or None."""
        if isinstance(part, Var):
            if part.name in OUTSIDE_VARIABLES or part.name in self.outside:
                return OUTSIDE if all(self.place(value) == OUTSIDE for value in part.values) else None
            if part.name == "GITHUB_WORKSPACE" and not part.values:
                return "."
            if part.name == "GITHUB_ACTION_PATH" and self.action and not part.values:
                return self.action
        if isinstance(part, Expr):
            if part.text == "runner.temp":
                return OUTSIDE
            if part.text == "inputs.source-directory" and self.action:
                return "."
        if isinstance(part, Sub) and len(part.commands) == 1 and not part.commands[0].redirections:
            words = [joined(word) for word in part.commands[0].words]
            if len(words) == 3 and words[:2] == ["command", "-v"] and words[2]:
                return OUTSIDE
            if len(words) == 3 and words[:2] == ["dirname", "--"] and self.place(part.commands[0].words[2]) == OUTSIDE:
                return OUTSIDE
        return None

    def place(self, word, target=False, base=None):
        """Where a word points: OUTSIDE, TEXT (no path), or the tracked path it names."""
        base = self.base if base is None else base
        literal = "".join(part.text for part in word if isinstance(part, Lit))
        if any(character.isspace() for character in literal):
            return TEXT
        text = joined(word)
        if text is not None:
            if re.match(r"[A-Za-z][A-Za-z0-9+.-]*://", text) or text.startswith("/"):
                return OUTSIDE
            if any(part.glob for part in word):
                if "/" in text or any(fnmatch.fnmatchcase(entry, text) for entry in self.entries(base)):
                    raise Unread(f"the glob {text}")
                return TEXT
            if text in (".", ".."):
                raise Unread(f"the word {text}, the checkout or a directory above it")
            if target or "/" in text:
                return self.checkout(base, text)
            path = os.path.normpath(os.path.join(base, text))
            return path if path in tracked_paths() or path in tracked_directories() else TEXT
        start = self.root(word[0])
        tail = joined(word[1:])
        if start == OUTSIDE:
            return OUTSIDE
        if start is not None and tail is not None and tail.startswith("/"):
            return self.checkout(start, tail[1:])
        if target or "/" in literal or start is not None:
            raise Unread(f"the path {shown(word)}")
        return TEXT


def every_command(program):
    """Each command of program and of the command substitutions in its words, at any depth."""
    for command in program:
        yield command
        for word in [*command.words, *(target for _, target in command.redirections)]:
            for part in word:
                for inner in [part] + ([] if not isinstance(part, Var) else [value for value in part.values]):
                    if isinstance(inner, Sub):
                        yield from every_command(inner.commands)
                    elif isinstance(inner, tuple) and not isinstance(inner, (Lit, Var, Sub, Expr)):
                        for nested in inner:
                            if isinstance(nested, Sub):
                                yield from every_command(nested.commands)


def assignments(command):
    """(name, value word) for each variable the command sets: NAME=value words before its name, `for NAME in
    words`, and None as the value of each variable `read` sets."""
    words = list(command.words)
    while words and (assignment := split_assignment(words[0])):
        yield assignment
        words.pop(0)
    name = joined(words[0]) if words else None
    if name == "for" and len(words) >= 3 and joined(words[2]) == "in":
        for value in words[3:]:
            yield joined(words[1]), value
    elif name == "read":
        for word in words[1:]:
            if not (joined(word) or "-").startswith("-"):
                yield joined(word), None


def shell_reads(run, base, action):
    """The tracked paths a `run:` names, each word of it placed; Unread for a word the model cannot place."""
    program = commands(lex(run)[0])
    values = {}
    for command in every_command(program):
        for name, value in assignments(command):
            values.setdefault(name, []).append(value)
    outside = frozenset()
    while True:
        shell = Shell(base, action, outside)

        def outside_value(value):
            try:
                return value is not None and (value == () or shell.place(value) == OUTSIDE)
            except Unread:
                return False

        grown = frozenset(name for name, assigned in values.items() if all(outside_value(value) for value in assigned))
        if grown == outside:
            break
        outside = grown
    reads = []
    for command in every_command(program):
        reads += command_reads(command, shell)
    return reads


def command_reads(command, shell):
    """The tracked paths one command names."""
    reads, words, base = [], list(command.words), shell.base

    def read(word, target=False):
        for part in word:
            for value in part.values if isinstance(part, Var) else ():
                read(value)
        text = joined(word) or ""
        for index in (index for index, character in enumerate(text) if character == ":"):
            try:
                after = shell.place((Lit(text[index + 1:], False),), False, base) if text[index + 1:] else TEXT
            except Unread:
                continue
            if after not in (OUTSIDE, TEXT):
                raise Unread(f"the word {text}, which names the tracked path {after} after a colon")
        where = shell.place(word, target, base)
        if where not in (OUTSIDE, TEXT):
            reads.append(where)
        return where

    while words and (assignment := split_assignment(words[0])):
        read(assignment[1])
        words.pop(0)
    name = joined(words[0]) if words else None
    if words:
        place = None
        if name is None or "/" in name:
            place = shell.place(words[0], base=base)
            if place == OUTSIDE:
                name = shown(words[0]).rsplit("/", 1)[-1]
            elif place not in NOT_RELEASE_INPUTS:
                raise Unread(f"the command {shown(words[0])}: no program outside the checkout, and no script "
                             f"that NOT_RELEASE_INPUTS holds")
        arguments = tuple(joined(word) for word in words[1:])
        if name in INTERPRETERS:
            for option in arguments:
                if option and re.fullmatch(r"-[A-Za-z]*[ce][A-Za-z]*|--(eval|command|print)", option):
                    raise Unread(f"{name} {option}: a program given as an argument")
        if place in NOT_RELEASE_INPUTS:
            pass
        elif name in KNOWN_ARGUMENTS:
            if arguments not in KNOWN_ARGUMENTS[name]:
                raise Unread(f"{name} with {[shown(word) for word in words[1:]]}")
        elif name not in KNOWN_COMMANDS:
            raise Unread(f"the command {name}, which the test does not read")
    if name in (".", "source"):
        if len(words) < 2 or read(words[1]) == TEXT:
            raise Unread(f"{name} of {shown(words[1]) if len(words) > 1 else 'nothing'}")
        words = words[2:]
    elif name == "for" and len(words) >= 3 and joined(words[2]) == "in":
        words = words[3:]
    elif name == "jq":
        arguments, words, program = words[1:], [], None
        while arguments:
            option = joined(arguments[0]) or ""
            if option in ("--arg", "--argjson"):
                words += arguments[2:3]
                arguments = arguments[3:]
            elif option.startswith("-") and option != "-" and program is None:
                if option in ("-f", "--from-file", "-L", "--args", "--jsonargs", "--slurpfile", "--rawfile") or \
                        re.fullmatch(r"-[a-zA-Z]*[fL][a-zA-Z]*", option):
                    raise Unread(f"jq {option}")
                arguments = arguments[1:]
            elif program is None:
                program, arguments = arguments[0], arguments[1:]
            else:
                words.append(arguments[0])
                arguments = arguments[1:]
    elif name == "go" and len(words) >= 3 and joined(words[1]) == "-C":
        base = shell.place(words[2], target=True)
        if base in (OUTSIDE, TEXT):
            raise Unread(f"go -C {shown(words[2])}, no directory of the checkout")
        words = words[3:]
    elif name == "command" and len(words) == 3 and joined(words[1]) == "-v":
        words = []
    for word in words:
        read(word)
    github_path = False
    for operator, target in command.redirections:
        if operator == "<<":
            raise Unread("a here-document")
        if operator == "<<<" or operator in (">&", "<&") and joined(target) and re.fullmatch(r"[0-9]+|-", joined(target)):
            continue
        if target == (Var("GITHUB_ENV", ()),):
            raise Unread("a write to $GITHUB_ENV, which sets later steps' variables")
        github_path |= target == (Var("GITHUB_PATH", ()),)
        where = read(target, target=True)
        if operator != "<" and where not in (OUTSIDE,):
            raise Unread(f"a write into the checkout: {shown(target)}")
    if github_path:
        added = [shown(word) for word in command.words[1:]
                 if shell.place(word) != OUTSIDE and not (joined(word) and "/" not in joined(word))]
        if added:
            raise Unread(f"$GITHUB_PATH takes {added}, not a directory outside the checkout")
    return reads


def cli_step_reads(test):
    """(where, path) for each tracked path the CLI build and check steps name; the steps the model refuses
    fail the test. Also the with: keys of the file-valued inputs (*-file, *-path) that named no path."""
    found, silent = [], []

    def step_reads(where, step, action, env_base):
        test.assertEqual(sorted(set(step) - {"id", "name", "if", "uses", "with", "env", "run", "shell",
                                             "working-directory", "continue-on-error", "timeout-minutes"}), [], where)
        shell = Shell(".", action)
        uses = step.get("uses", "")
        if uses.startswith("./"):
            test.assertIn(uses[2:], CLI_ACTIONS, f"{where} uses a local action the test does not read")
        else:
            test.assertFalse(uses.startswith("docker://"), where)
        for key, value in {**env_base, **step.get("env", {})}.items():
            for word in value_words(value):
                found.extend((where, path) for path in [shell.place(word)] if path not in (OUTSIDE, TEXT))
        for key, value in step.get("with", {}).items():
            named = [path for word in value_words(value) for path in [shell.place(word)] if path not in (OUTSIDE, TEXT)]
            found.extend((where, path) for path in named)
            if re.search(r"-(file|path)$", key) and not named and value_words(value):
                silent.append(f"{where} with.{key}")
        if "run" in step:
            test.assertEqual(step.get("shell", "bash"), "bash", f"{where} runs a shell the test does not read")
            directory = step.get("working-directory")
            test.assertIn(directory, (None, "${{ inputs.source-directory }}" if action else None), where)
            found.extend((where, path) for path in shell_reads(step["run"], ".", action))

    for action in CLI_ACTIONS:
        document = yaml.safe_load((ROOT / action / "action.yml").read_text())
        test.assertEqual(document["runs"]["using"], "composite")
        for index, step in enumerate(document["runs"]["steps"], 1):
            step_reads(f"{action} step {index}", step, action, {})
    workflow = yaml.safe_load((SCRIPTS.parent / "workflows/release-legion-cli.yaml").read_text())
    test.assertNotIn("defaults", workflow)
    for job in CLI_JOBS:
        definition = workflow["jobs"][job]
        test.assertEqual([key for key in ("defaults", "container", "services", "uses") if key in definition], [], job)
        for index, step in enumerate(definition["steps"], 1):
            step_reads(f"release-legion-cli.yaml {job} step {index}", step, None,
                       {**workflow.get("env", {}), **definition.get("env", {})})
    return found, silent



# Stand-ins for go and bun in the build-input run: each does what the build asks of it with the files the
# real tool would open (go build: the package's Go files; go -C <module> build: its go.mod and go.sum), logs
# its call, and refuses any call it does not know.
STAND_IN_GO = """
import os, pathlib, sys
arguments = sys.argv[1:]
with open(os.environ["RELEASE_PATHS_CALLS"], "a") as log:
    print("go", *arguments, file=log)
if arguments == ["env", "GOROOT"]:
    print(os.environ["RELEASE_PATHS_GOROOT"])
elif arguments == ["env", "GOVERSION", "GOHOSTOS", "GOHOSTARCH"]:
    print("go1.0", "linux", "amd64", sep="\\n")
elif arguments[:1] == ["-C"] and arguments[2:4] == ["build", "-o"] and arguments[5:] == ["github.com/google/go-licenses/v2"]:
    for name in ("go.mod", "go.sum"):
        if not (pathlib.Path(arguments[1]) / name).is_file():
            sys.exit(f"stand-in go: {arguments[1]} holds no {name}")
    pathlib.Path(arguments[4]).write_text("#!/bin/sh\\nexit 0\\n")
    pathlib.Path(arguments[4]).chmod(0o755)
elif arguments[:3] == ["build", "-trimpath", "-buildvcs=false"] and len(arguments) >= 6 and arguments[-3] == "-o":
    if not list(pathlib.Path(arguments[-1]).glob("*.go")):
        sys.exit(f"stand-in go: no Go file in {arguments[-1]}")
    pathlib.Path(arguments[-2]).write_text("stand-in binary\\n")
elif arguments[:2] not in (["list", "-m"], ["list", "-deps"]):
    sys.exit(f"stand-in go: unexpected arguments {arguments}")
"""
STAND_IN_BUN = """
import json, os, pathlib, sys, tarfile
arguments = sys.argv[1:]
with open(os.environ["RELEASE_PATHS_CALLS"], "a") as log:
    print("bun", *arguments, file=log)
if arguments == ["--version"]:
    print(os.environ["RELEASE_PATHS_BUN_VERSION"])
elif arguments[:5] == ["pm", "pack", "--ignore-scripts", "--quiet", "--destination"] and len(arguments) == 6:
    manifest = json.loads(pathlib.Path("package.json").read_text())
    name = manifest["name"].lstrip("@").replace("/", "-") + "-" + manifest["version"] + ".tgz"
    with tarfile.open(pathlib.Path(arguments[5]) / name, "w:gz") as archive:
        archive.add("package.json", "package/package.json")
else:
    sys.exit(f"stand-in bun: unexpected arguments {arguments}")
"""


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

    def test_cli_paths_cover_the_files_the_release_build_reads(self):
        # Each tracked file the CLI build and check steps name (in a with: or env: value or a run: word; a
        # directory names each tracked file below it) must be one the pull request trigger matches, and, but
        # for NOT_RELEASE_INPUTS, one git sees through each legion_cli list: a change to it starts the check
        # and releases the CLI. A word the model cannot place fails the test (cli_step_reads).
        self.assertEqual([path for path in tracked_paths() if any(character.isspace() for character in path)], [])
        found, silent = cli_step_reads(self)
        self.assertEqual(silent, [], "file inputs that named no tracked file")
        where = {}
        for step, path in found:
            below = [path] if path in tracked_paths() else sorted(file for file in tracked_paths() if file.startswith(path + "/"))
            self.assertNotEqual(below, [], path)
            for file in below:
                where.setdefault(file, step)
        self.assertEqual(sorted(set(NOT_RELEASE_INPUTS) - set(where)), [], "NOT_RELEASE_INPUTS that no step names")
        patterns = pull_request_paths(self)
        self.assertEqual([(file, step) for file, step in sorted(where.items()) if not trigger_matches(patterns, file)], [])
        inputs = sorted(set(where) - set(NOT_RELEASE_INPUTS))
        keys = ("paths", "patch_paths")
        for key, missed in zip(keys, missed_by_git_each(inputs, [FAMILIES["legion_cli"][key] for key in keys])):
            self.assertEqual([(file, where[file]) for file in missed], [], f"files the build reads outside legion_cli {key}")

    def test_cli_release_build_opens_no_file_outside_its_lists(self):
        # The real legion-cli-release build, as the build job runs it, in a tree that holds only the tracked
        # files that the legion_cli list covers and the pull request trigger matches (and NOT_RELEASE_INPUTS):
        # a file that the tool, or a program it runs, opens outside them fails the run. A file's bytes are the
        # checkout's where this test has the file and empty elsewhere. The programs it builds are one stand-in
        # (the listed programs' sources are held by the go_sources tests), with stand-ins for go and bun; the
        # release's real notices script runs. One target: each target's build opens the same files.
        producer = runfile("LEGION_CLI_RELEASE_TEST_BINARY", "legion-cli-release")
        patterns = pull_request_paths(self)
        for key in ("paths", "patch_paths"):
            with self.subTest(key=key), tempfile.TemporaryDirectory() as name:
                scratch = Path(name)
                tree, tools, goroot = scratch / "tree", scratch / "bin", scratch / "goroot"
                made = set()
                for path in sorted(tracked_paths()):
                    if path in NOT_RELEASE_INPUTS or trigger_matches(patterns, path) and covered(path, FAMILIES["legion_cli"][key]):
                        if (tree / path).parent not in made:
                            (tree / path).parent.mkdir(parents=True, exist_ok=True)
                            made.add((tree / path).parent)
                        try:
                            os.link(ROOT / path, tree / path)
                        except FileNotFoundError:
                            (tree / path).touch()
                        except OSError:
                            shutil.copy2(ROOT / path, tree / path)
                listed = tree / ".github/legion-cli.json"
                target = None
                if listed.is_file():
                    config = json.loads(listed.read_text())
                    target = min(config["targets"])
                    listed.unlink()
                    config["binaries"] = {"fixture": {"package": "release-paths-fixture/cmd/fixture", "stamp": "main.version",
                                                      "plugins": [], "image": False, "floating": False}}
                    listed.write_text(json.dumps(config))
                (tree / "release-paths-fixture/cmd/fixture").mkdir(parents=True)
                (tree / "release-paths-fixture/go.mod").write_text("module example.com/fixture\n\ngo 1.22\n")
                (tree / "release-paths-fixture/cmd/fixture/main.go").write_text("package main\n\nfunc main() {}\n")
                for directory, program, text in ((tools, "go", STAND_IN_GO), (goroot / "bin", "go", STAND_IN_GO), (tools, "bun", STAND_IN_BUN)):
                    directory.mkdir(parents=True, exist_ok=True)
                    (directory / program).write_text(f"#!{sys.executable}\n{text}")
                    (directory / program).chmod(0o755)
                calls = scratch / "calls"
                env = {key: value for key, value in os.environ.items() if not key.startswith(("GO", "GITHUB_"))}
                env.update(PATH=f"{tools}{os.pathsep}{os.environ['PATH']}", HOME=str(scratch), XDG_CACHE_HOME=str(scratch / "cache"),
                           RELEASE_PATHS_CALLS=str(calls), RELEASE_PATHS_GOROOT=str(goroot),
                           RELEASE_PATHS_BUN_VERSION=(ROOT / ".bun-version").read_text().strip())
                arguments = ["build", "--version", "1.2.3", "--out", str(scratch / "out")] + (["--target", target] if target else [])
                run = subprocess.run([producer, *arguments], cwd=tree, env=env, capture_output=True, text=True)
                self.assertEqual(run.returncode, 0, f"the build in the tree of legion_cli {key}: {run.stderr}")
                # The run did each step whose files it is asked about: Bun's version check and pack, the notices
                # script's build of go-licenses from its pinned module, and the notices themselves.
                log = calls.read_text().splitlines()
                for call in ("bun --version", "bun pm pack", "go -C", "go list -deps"):
                    self.assertTrue(any(line.startswith(call) for line in log), f"no {call} in {log}")
                self.assertTrue((scratch / "out/assets/SHA256SUMS").is_file())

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
            ("legion_envoy", "packages/envoy", ("scripts/release-build-agent-secrets.sh", "workflows/release.yaml")),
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
        for family in ("pi_envoy", "pi_legion", "claude_envoy"):
            with self.subTest(family=family):
                packages = plugin_packages(family)
                self.assertIn("packages/pi-shared", packages)
                for key in ("paths", "patch_paths"):
                    self.assertEqual([entry for entry in FAMILIES[family][key] if entry.startswith(":")], [])
                self.assertEqual(sorted(package for package in packages if not covered(package + "/", FAMILIES[family]["paths"])), [])
