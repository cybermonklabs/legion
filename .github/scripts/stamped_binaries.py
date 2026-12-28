#!/usr/bin/env python3
"""stamped_binaries.py RECORDS...: every build of a Go program that reaches
github.com/sjawhar/envoy/nativeclient carries the commit it is built from as
-X github.com/sjawhar/envoy/internal/buildversion.commit=<commit>.

nativeclient names each NATS connection it opens with buildversion.ConnectionBuild(), which reads
that stamp. A binary without it names no build, which holds gate 2 of the legacy-subjects census
shut wherever it runs (check go-v-stamped-binaries).
It reads the tree it is in, a checkout or a copy; //:stamped_binaries runs it on a copy of every
file of the repository:

1. It makes a git directory of its own whose work tree is the tree's root, with HEAD an empty
   commit and refs/remotes/origin/main at HEAD, which the status command's script reads. There it
   runs bazel/go/contract-order-status.sh, the repository's one workspace status command, from the
   root, and takes each key that the command prints with HEAD's commit as its value. It fails when
   the command fails or prints no such key.
2. It lists every Go main package of the modules go.work uses (`go list ./...` in each, under the
   default build, so no test package), and keeps each whose dependencies include nativeclient. The
   list reads no module source (GOPROXY=off, an empty module cache): nativeclient is a package of
   this repository, so a package reaches it only through packages of this repository, which go
   lists without one, and no module is unpacked for the list.
3. It reads every go_binary of the rule records that RECORDS name: each package's go_binary and
   go_library rules as Bazel evaluated them, one a line in the form
   `bazel query --output=streamed_jsonproto` prints it (bazel/go/go_rule_records.bzl,
   bazel_patterns.RuleGraph). A go_binary is a build of the main package whose go_library it
   embeds, else of the package of its own directory. Each go_binary of a package of step 2 must
   give buildversion.commit, in its x_defs, exactly one key of step 1, written {KEY}. It reads the
   rules, not a built binary, since the build information of a rules_go binary need not record the
   -X settings that go version -m shows.
4. It reads every other build of such a package that a file of the tree holds, each file that git
   does not ignore: each `go build`, `go install` or `go run` command, go named as `go` or by a
   path that ends in /go, of a shell script, of a Dockerfile's RUN instruction in shell or exec
   form, or of a step of a workflow or an action (quality-class shell, dockerfile, or yaml under
   .github/workflows or .github/actions), test harnesses and testdata left out. A command names a
   package by its import path, or by a relative path read from the command's -C directory where
   it gives one by a literal path, before the verb or as the verb's first flag, written -C dir,
   -C=dir, --C dir or --C=dir, as go takes it; else from the Go module directory that holds the
   file (every module's, for a file in none) and from the repository's root. A build or install
   with no package argument names `.` in those same directories. It builds the package with the
   command's own flags and the modules the go on PATH reads, giving the stamp HEAD's commit where
   the command takes its value from a variable, a command substitution or a workflow expression,
   and reads go version -m on the result: the build information must hold
   -X buildversion.commit=<HEAD's commit>. It reads the stamp from the command's own -ldflags: a
   command that passes them through a variable of its file reads as unstamped. A go build that
   keeps no binary, one written to /dev/null or one of several packages with no -o, builds no
   program that runs, and the check reads none.
It fails, naming it, a main package for which it finds no build.

It prints each package it found and each build of it, or that it found none, and one ::error::
line for each fault, and exits 1 when it found one, 2 on a usage error.
.github/scripts/stamped-binaries.test.sh tests it.
"""

import json
import os
import re
import shlex
import subprocess
import sys
import tempfile
from pathlib import Path
from typing import NamedTuple

REPO_ROOT = Path(__file__).resolve().parents[2]
sys.path[:0] = [str(REPO_ROOT / "bazel")]
import bazel_patterns  # noqa: E402

NATIVE = "github.com/sjawhar/envoy/nativeclient"
STAMP = "github.com/sjawhar/envoy/internal/buildversion.commit"
STATUS = "bazel/go/contract-order-status.sh"
NAME = "stamped_binaries"

# The flags of go build, go install and go run that take their value as the next word.
VALUE_FLAGS = {
    "-asmflags", "-buildmode", "-compiler", "-covermode", "-coverpkg", "-exec", "-gccgoflags",
    "-gcflags", "-installsuffix", "-ldflags", "-mod", "-modfile", "-o", "-overlay", "-p", "-pgo",
    "-pkgdir", "-tags", "-toolexec",
}
# Flags the check's own build leaves out: -o, as it writes its own file; -trimpath, under which Go
# leaves -ldflags out of the build information that go version -m reads.
DROPPED_FLAGS = {"-o", "-trimpath"}
# Words a simple command can start with before the program it runs.
PREFIX_WORDS = {"!", "{", "}", "builtin", "command", "do", "elif", "else", "exec", "if", "nohup", "then",
                "time", "until", "while"}
ASSIGNMENT = re.compile(r"^[A-Za-z_][A-Za-z0-9_]*=")
OPERATOR = re.compile(r"^[();<>|&]+$")
GO_WORD = re.compile(r"""(?<![\w./$-])(?:[^\s"'/]*/)*go[\s"']""")
DOCKER_RUN = re.compile(r"^\s*RUN\s+(?:--\S+\s+)*", re.IGNORECASE)
DOCKER_HEREDOC = re.compile(r"<<-?\s*['\"]?([A-Za-z_][A-Za-z0-9_]*)['\"]?")
YAML_RUN = re.compile(r"^\s*(?:-\s+)?run:\s*(?:[|>][-+0-9]*\s*$)?")
EXPRESSION = re.compile(r"\$\{\{.*?\}\}")
SUBSTITUTION = r"\$\([^)]*\)|`[^`]*`"
VARIABLE = r"\$\{[A-Za-z_][A-Za-z0-9_]*\}|\$[A-Za-z_][A-Za-z0-9_]*"
INPUT = re.compile(f"{SUBSTITUTION}|{VARIABLE}")
STAMP_VALUE = re.compile(re.escape(STAMP) + r"=((?:\$\([^)]*\)|`[^`]*`|[^\s'\"])*)")
BUILD_INFO_STAMP = re.compile(r"-X[ =]" + re.escape(STAMP) + r"=([^\s\"']*)")
KEY = re.compile(r"^\{([A-Za-z0-9_]+)\}$")


class Package(NamedTuple):
    import_path: str
    directory: str
    module: str

    def __str__(self):
        return f"{self.import_path} ({self.directory})"


class Command(NamedTuple):
    file: str
    line: int
    kind: str
    directory: str | None
    flags: tuple
    arguments: tuple


problems: list = []


def say(text):
    print(f"{NAME}: {text}")


def output(argv, cwd=REPO_ROOT, stdin=None, env=None):
    """What the command prints, run in cwd; RuntimeError naming its last error line where it fails."""
    try:
        run = subprocess.run(argv, cwd=cwd, input=stdin, capture_output=True, env=env)
    except OSError as error:
        raise RuntimeError(f"`{' '.join(argv[:4])}` does not run: {error}") from error
    if run.returncode != 0:
        lines = [line for line in run.stderr.decode(errors="replace").splitlines() if line.strip()]
        raise RuntimeError(f"`{' '.join(argv[:4])}` in {relative(cwd) or '.'} failed (exit {run.returncode}): "
                           f"{lines[-1] if lines else 'it printed no error'}")
    return run.stdout


def relative(path):
    """The path from the repository's root, "" for the root itself."""
    text = os.path.relpath(os.path.realpath(path), os.path.realpath(REPO_ROOT))
    return "" if text == "." else text


def scratch_checkout(scratch):
    """The environment in which git reads the checkout of step 1, a git directory under scratch
    whose work tree is the root, and HEAD's commit there."""
    env = {**os.environ, "GIT_DIR": os.path.join(scratch, "git"), "GIT_WORK_TREE": str(REPO_ROOT),
           "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.devnull,
           "GIT_AUTHOR_NAME": NAME, "GIT_AUTHOR_EMAIL": f"{NAME}@example.invalid",
           "GIT_COMMITTER_NAME": NAME, "GIT_COMMITTER_EMAIL": f"{NAME}@example.invalid"}
    output(["git", "init", "-q"], env=env)
    output(["git", "commit", "-q", "--allow-empty", "-m", "HEAD"], env=env)
    head = output(["git", "rev-parse", "--verify", "HEAD^{commit}"], env=env).decode().strip()
    output(["git", "update-ref", "refs/remotes/origin/main", head], env=env)
    return env, head


def commit_keys(head, env):
    """The keys the status command prints with HEAD's commit as their value."""
    try:
        printed = output(["bash", STATUS], env=env).decode()
    except RuntimeError as error:
        problems.append(f"{STATUS}, the repository's one workspace status command, gives no key for a go_binary "
                        f"to carry: {error}")
        return set()
    keys = {key for key, _, value in (line.partition(" ") for line in printed.splitlines()) if value == head}
    if keys:
        say(f"{STATUS} prints HEAD's commit {head} as {', '.join(sorted(keys))}")
    else:
        problems.append(f"{STATUS}, the repository's one workspace status command, prints no key whose value is "
                        f"HEAD's commit {head}, so no go_binary can carry the commit it is built from: print one")
    return keys


def modules():
    """The directories of the modules go.work uses, from the repository's root."""
    work = json.loads(output(["go", "work", "edit", "-json"]))
    return sorted({relative(REPO_ROOT / use["DiskPath"]) for use in work.get("Use") or []})


def module_of(path, module_dirs):
    """The deepest of the module directories that holds the path, None where none does."""
    holding = [module for module in module_dirs if module == "" or path == module or path.startswith(module + "/")]
    return max(holding, key=len) if holding else None


def reaching_packages(module_dirs, scratch):
    """Each main package of the modules whose dependencies include nativeclient, by import path."""
    template = '{{if eq .Name "main"}}{{.ImportPath}}\t{{.Dir}}\t{{join .Deps " "}}{{end}}'
    env = {**os.environ, "GOPROXY": "off", "GOMODCACHE": os.path.join(scratch, "no-modules")}
    found = {}
    for module in module_dirs:
        listed = output(["go", "list", "-e", "-f", template, "./..."], cwd=REPO_ROOT / module, env=env).decode()
        for line in listed.splitlines():
            if not line.strip():
                continue
            import_path, directory, deps = line.split("\t")
            if NATIVE in deps.split():
                directory = relative(directory)
                found[import_path] = Package(import_path, directory, module_of(directory, module_dirs))
    return found


def rule_graph(paths):
    """The rules of the records files, None where one cannot be read."""
    lines = []
    for path in paths:
        try:
            with open(path) as records:
                lines.extend(line for line in records if line.strip())
        except OSError as error:
            problems.append(f"the build graph cannot be read, so no go_binary is: {path}: {error.strerror}")
            return None
    try:
        return bazel_patterns.RuleGraph(lines)
    except (ValueError, KeyError, TypeError) as error:
        problems.append(f"the build graph cannot be read, so no go_binary is: a record does not parse: {error!r}")
        return None


def string_dict(rule, attribute):
    entries = rule.attrs.get(attribute, {}).get("stringDictValue", [])
    return {entry.get("key"): entry.get("value", "") for entry in entries}


def go_binaries(graph):
    """Each go_binary of the records."""
    return sorted(label for label, rule in graph.rules.items() if rule.kind == "go_binary")


def binary_package(graph, label, packages):
    """The main package the go_binary builds: the one whose go_library it embeds, else the one of its
    own directory. A main package is no dependency of another, so a go_library among the binary's
    direct inputs whose import path is a main package's is its embed."""
    by_import = {package.import_path: package for package in packages.values()}
    for dependency in graph.dependencies.get(label, ()):
        rule = graph.rules.get(dependency)
        if rule is not None and rule.kind == "go_library":
            for import_path in graph.values(dependency, "importpath"):
                if import_path in by_import:
                    return by_import[import_path]
    directory = label[2:].partition(":")[0]
    return next((package for package in packages.values() if package.directory == directory), None)


def binary_fault(graph, label, keys):
    """Why the go_binary's x_defs do not carry a key of the status command's for HEAD's commit, or
    None where they do."""
    if graph.rules[label].attrs.get("x_defs", {}).get("configurable"):
        return f"a select() gives its x_defs, which the check does not read: give {STAMP} outside any select()"
    value = string_dict(graph.rules[label], "x_defs").get(STAMP)
    if value is None:
        return f"its x_defs hold no entry for {STAMP}"
    key = KEY.match(value)
    if key is None:
        return (f"its x_defs give {STAMP} the value {value!r}, where the value must be exactly one key of {STATUS}, "
                "written {KEY}")
    if key.group(1) not in keys:
        return (f"its x_defs give {STAMP} the key {key.group(1)}, which {STATUS} does not print as HEAD's commit"
                + (f" ({', '.join(sorted(keys))} it does)" if keys else ""))
    return None


def build_files(env):
    """Each file of the tree that git does not ignore and a build of the kinds the check reads can
    be in, with that kind, test harnesses and testdata left out."""
    listing = output(["git", "ls-files", "-z", "--cached", "--others", "--exclude-standard"], env=env)
    answer = output(["git", "check-attr", "-z", "--stdin", "quality-class"], stdin=listing, env=env).split(b"\0")
    files = []
    for index in range(0, len(answer) - 2, 3):
        path, quality = answer[index].decode(errors="replace"), answer[index + 2].decode()
        name = path.rsplit("/", 1)[-1]
        if "/testdata/" in f"/{path}/" or ".test." in name or name.endswith("_test.sh"):
            continue
        if quality == "shell":
            files.append((path, "script"))
        elif quality == "dockerfile":
            files.append((path, "Dockerfile"))
        elif quality == "yaml" and path.startswith((".github/workflows/", ".github/actions/")):
            files.append((path, "workflow"))
    return files


def logical_lines(text, kind):
    """Each shell command line of the file, a backslash's continuation joined to it, comment lines
    left out, with its first line's number: a Dockerfile's RUN instructions alone, with the lines of
    a RUN's heredoc, and a workflow's lines with a `run:` key taken off and each ${{ }} expression
    read as a variable."""
    pending, start, heredoc = [], 0, None
    for number, raw in enumerate(text.splitlines(), 1):
        if heredoc is not None and not pending and raw.strip() == heredoc:
            heredoc = None
            continue
        if kind == "workflow":
            raw = EXPRESSION.sub("${GITHUB_EXPRESSION}", YAML_RUN.sub("", raw, count=1))
        if raw.strip().startswith("#"):
            continue
        if not pending:
            start = number
        if raw.rstrip().endswith("\\"):
            pending.append(raw.rstrip()[:-1])
            continue
        pending.append(raw)
        line = " ".join(pending)
        pending = []
        if kind == "Dockerfile" and heredoc is None:
            run = DOCKER_RUN.match(line)
            if run is None:
                continue
            line = line[run.end():]
            opened = DOCKER_HEREDOC.search(line)
            if opened is not None:
                heredoc = opened.group(1)
        yield start, line
    if pending:
        yield start, " ".join(pending)


def words_of(line):
    """The line's words as a shell splits them, each operator a word of its own."""
    if line.lstrip().startswith("["):
        try:
            words = json.loads(line)
            if isinstance(words, list) and all(isinstance(word, str) for word in words):
                return words
        except ValueError:
            pass
    lexer = shlex.shlex(line, posix=True, punctuation_chars=True)
    lexer.whitespace_split = True
    try:
        return list(lexer)
    except ValueError:
        # An unclosed quote: the line is read from its go command on, by whitespace.
        found = GO_WORD.search(line)
        return [word.strip("'\"") for word in line[found.start() if found else 0:].split()]


def go_commands(path, kind, text):
    """Each go build, go install or go run command of the file that builds a program."""
    commands = []
    for number, line in logical_lines(text, kind):
        if GO_WORD.search(line) is None:
            continue
        simple = []
        for word in [*words_of(line), ";"]:
            if not OPERATOR.match(word):
                simple.append(word)
                continue
            command = parse_go(path, number, kind, simple)
            if command is not None:
                commands.append(command)
            simple = []
    return commands


def parse_go(path, number, kind, words):
    """The go build, go install or go run command the simple command runs, None for any other, and
    for a go build that keeps no binary, so builds no program that runs: one written to /dev/null,
    as a cache fill writes it, or one of several packages with no -o, whose objects go discards. A
    go run's words after its package, or after the .go files it names, are the program's own."""
    at = 0
    while at < len(words) and (words[at] in PREFIX_WORDS or ASSIGNMENT.match(words[at])):
        at += 1
    if at < len(words) and words[at] == "env":
        at += 1
        while at < len(words) and ASSIGNMENT.match(words[at]):
            at += 1
    if at >= len(words) or not (words[at] == "go" or words[at].endswith("/go")):
        return None
    directory, at = chdir_flag(words, at + 1)
    verb = words[at] if at < len(words) else None
    if verb not in ("build", "install", "run"):
        return None
    at += 1
    # Go reads one -C, before the verb or else as the verb's first flag (cmd/go's handleChdirFlag).
    if directory is None:
        directory, at = chdir_flag(words, at)
    flags, arguments = [], []
    rest = words[at:]
    index = 0
    while index < len(rest):
        word = rest[index]
        if verb == "run" and arguments and not (word.endswith(".go") and arguments[-1].endswith(".go")):
            break
        if word in ("-", "--"):
            pass
        elif word.startswith("-"):
            flag = "-" + word.lstrip("-")
            if "=" not in flag and flag in VALUE_FLAGS:
                flag = f"{flag}={rest[index + 1] if index + 1 < len(rest) else ''}"
                index += 1
            flags.append(flag)
        else:
            arguments.append(word)
        index += 1
    if verb == "run":
        if not arguments:
            return None
        arguments = arguments[:1]
    if verb == "build":
        written = [flag.split("=", 1)[1] for flag in flags if flag.split("=", 1)[0] == "-o"]
        if written[-1:] == ["/dev/null"] or not written and (
                len(arguments) > 1 or any("..." in argument for argument in arguments)):
            return None
    return Command(path, number, kind, directory, tuple(flags), tuple(arguments))


def chdir_flag(words, at):
    """The directory of the -C flag that is words[at], in any form go takes (-C dir, -C=dir, --C dir,
    --C=dir), and the index of the word after the flag; None and at where words[at] is no -C flag."""
    word = words[at] if at < len(words) else ""
    if word in ("-C", "--C") and at + 1 < len(words):
        return words[at + 1], at + 2
    if word.startswith(("-C=", "--C=")):
        return word.split("=", 1)[1], at + 1
    return None, at


def bases(command, module_dirs):
    """The directories, from the repository's root, that the command's relative paths are read from."""
    if command.directory is not None and "$" not in command.directory and "`" not in command.directory:
        if command.directory.startswith("/"):
            parts = [part for part in command.directory.split("/") if part]
            for index in range(len(parts)):
                candidate = "/".join(parts[index:])
                if (REPO_ROOT / candidate).is_dir():
                    return [candidate]
        else:
            return sorted({os.path.normpath(os.path.join(base, command.directory))
                           for base in default_bases(command.file, module_dirs)})
    return default_bases(command.file, module_dirs)


def default_bases(path, module_dirs):
    module = module_of(path, [module for module in module_dirs if module])
    return sorted({*([module] if module is not None else module_dirs), ""})


def pattern_matches(pattern, value):
    """Whether the go package pattern names the value, `...` matching any text, and a pattern that
    ends in /... its prefix too, as go's own patterns do."""
    expression = re.escape(pattern).replace(re.escape("..."), ".*")
    if pattern.endswith("/..."):
        expression = expression[: -len("/.*")] + "(/.*)?"
    return re.fullmatch(expression, value) is not None


def named_packages(command, packages, module_dirs):
    """The packages that the command's arguments name."""
    named = set()
    for argument in command.arguments or (".",):
        if "$" in argument or "`" in argument or "@" in argument:
            continue
        if argument.endswith(".go"):
            argument = os.path.dirname(argument) or "."
        if argument == "." or argument.startswith(("./", "../")):
            for base in bases(command, module_dirs):
                target = os.path.normpath(os.path.join(base, argument))
                target = "" if target == "." else target
                named |= {path for path, package in packages.items() if pattern_matches(target, package.directory)}
        else:
            named |= {path for path, package in packages.items() if pattern_matches(argument, path)}
    return named


def given(flag, head):
    """The flag as the check's build takes it: the stamp's value read from a variable, a command
    substitution or an expression is HEAD's commit, and every other variable or substitution an
    unset one, empty."""
    flag = STAMP_VALUE.sub(lambda value: f"{STAMP}={INPUT.sub(head, value.group(1))}", flag)
    return INPUT.sub("", flag)


def build_fault(command, package, head, scratch, number):
    """Why the build the command makes of the package carries no stamp of HEAD's commit, or None
    where it does."""
    binary = os.path.join(scratch, f"build-{number}")
    flags = [given(flag, head) for flag in command.flags if flag.split("=", 1)[0] not in DROPPED_FLAGS]
    # The check reads the ldflags alone, so it asks Go for no VCS status: Go fails a build whose
    # checkout git refuses to read, such as one another user owns.
    try:
        output(["go", "build", *flags, "-buildvcs=false", "-o", binary, package.import_path],
               cwd=REPO_ROOT / package.module)
        info = output(["go", "version", "-m", binary]).decode()
    except RuntimeError as error:
        return f"the check's build of it with that command's flags gave no binary to read: {error}"
    stamps = [found for line in info.splitlines() if "\tbuild\t-ldflags=" in line
              for found in BUILD_INFO_STAMP.findall(line)]
    if not stamps:
        return f"go version -m shows no -X {STAMP} in its build information"
    if stamps[-1] != head:
        return f"go version -m shows {STAMP}={stamps[-1]}, not HEAD's commit {head}"
    return None


def main(argv):
    if not argv or any(argument.startswith("-") for argument in argv):
        print("usage: stamped_binaries.py RECORDS...", file=sys.stderr)
        return 2
    records = [os.path.abspath(path) for path in argv]
    os.chdir(REPO_ROOT)
    with tempfile.TemporaryDirectory(prefix="stamped-binaries.") as scratch:
        try:
            git, head = scratch_checkout(scratch)
        except RuntimeError as error:
            problems.append(f"the checkout the status command runs in cannot be made: {error}")
            return report()
        keys = commit_keys(head, git)
        graph = rule_graph(records)
        try:
            module_dirs = modules()
            packages = reaching_packages(module_dirs, scratch)
            files = build_files(git)
        except RuntimeError as error:
            problems.append(f"the Go main packages and their builds cannot be listed: {error}")
            return report()

        builds = {path: [] for path in packages}
        for label in go_binaries(graph) if graph is not None else ():
            package = binary_package(graph, label, packages)
            if package is not None:
                builds[package.import_path].append((f"go_binary {label}", binary_fault(graph, label, keys)))

        number = 0
        for path, kind in files:
            try:
                text = (REPO_ROOT / path).read_text(errors="replace")
            except OSError:
                continue
            if GO_WORD.search(text) is None:
                continue
            for command in go_commands(path, kind, text):
                for import_path in sorted(named_packages(command, packages, module_dirs)):
                    number += 1
                    where = f"{kind} build at {command.file}:{command.line}"
                    builds[import_path].append((where, build_fault(command, packages[import_path], head, scratch,
                                                                   number)))

    for path in sorted(packages):
        package = packages[path]
        say(f"{package} reaches {NATIVE}; its builds:")
        if not builds[path]:
            problems.append(f"{package} reaches {NATIVE}, and the check finds no build of it: no go_binary, and no "
                            "go build, go install or go run in a script, Dockerfile or workflow, names it")
        for where, fault in builds[path]:
            say(f"  {where}: " + (fault or f"carries {STAMP}"))
            if fault:
                problems.append(f"{package} reaches {NATIVE}, and its {where} is unstamped: {fault}")
    if packages:
        say(f"{len(packages)} Go main package(s) reach {NATIVE}; the check read "
            f"{sum(len(found) for found in builds.values())} build(s) of them")
    else:
        say(f"no Go main package of the modules go.work uses ({', '.join(module_dirs)}) reaches {NATIVE}, so there "
            "is no build of one to read")
    return report()


def report():
    for problem in problems:
        print(f"::error::{problem}")
    return 1 if problems else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
