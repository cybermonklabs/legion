#!/usr/bin/env python3
"""envoy_test_tags.py [--root DIR] [--base REV]: fails on each go test or go vet of
the Envoy module whose tags lack testhooks.

The Envoy module (packages/envoy, not packages/envoy/infra and not packages/daemon, which are
modules of their own and keep their own tags) builds its test hooks only under the Go build tag
testhooks, and Bazel builds every test of the module with it. So each invocation of the go tool's
test or vet (test -c included) whose working module is packages/envoy passes testhooks beside
each tag of its own, and a command run by hand, by a script or by CI tests the build Bazel tests.

Run from the repository root. With no option it checks the tree. --root DIR reads that tree
instead; --base REV runs the comparison below in place of the check. CI runs the check alone
(//.github/scripts:envoy_test_tags, in the checkout, since it asks git for the tracked files).

The files are the tracked files (git ls-files, or a walk where the root is no git checkout), less
CHANGELOG.md, .changes/, docs/plans/, docs/solutions/, docs/superpowers/, pinned/, node_modules/,
testdata/ (fixtures and scratch modules, which go's ./... skips too) and *.md and *.txt (prose,
which a separate sweep reads). It reads:
  shell     *.sh, *.bash and a file whose first line is a bash or sh shebang;
  workflows .github/workflows/*.y*ml and .github/actions/**/action.y*ml: each step's run, in its
            working-directory, else its job's or its workflow's defaults.run.working-directory,
            with the env of the workflow, the job and the step as variables;
  package   package.json: each scripts value, run in that package's directory;
  models    tests/models/manifest.json: each go_tests entry, the go test -trimpath -count=1 that
            tools/models' runner runs with the entry's tags in the entry's module;
  JS and TS *.ts, *.tsx, *.js, *.mjs, *.cjs: argv arrays and argument lists that hold "go" then
            "test" or "vet" (Bun.spawn(["go", "test", ...], {cwd}), spawnSync("go", ["test", ...]),
            execFile, run([...], dir)), a "bash", "-c", "<text>" argv, and Bun's $`...` shell
            templates (with .cwd(dir));
  Go        *.go: any call or composite literal whose arguments hold "go", "test" or "go", "vet"
            (exec.Command, exec.CommandContext, []string{...}), with cmd.Dir or Dir: where set;
  Python    *.py: list and tuple literals that hold "go", "test" or "go", "vet", with cwd=;
  Bazel     BUILD.bazel and *.bzl: each list of strings (with_tools_test's args, step_test's
            command, run in its directory =) read as argv, and each string, + concatenation
            included, that a list holds or an = assigns, read as a shell line ($$ is Bazel's $),
            but a doc = string, which is prose;
  coverage  BUILD.bazel: each go_coverage_test_binary call (bazel/go/coverage_binary.bzl), whose
            action runs go test -c in the file's package with -tags of its gotags list: read as a
            go test of the file's module whose -tags value is that list, at the gotags line, or
            at the call's line where it has none, its text the call's target and its gotags;
  vet       BUILD.bazel: each go_vet call (bazel/go/vet.bzl), whose test reads nogo's findings for
            its packages under each tag set of its variants: read as one go vet of the file's
            module for each set, whose -tags value is the set (an empty set passes none), at the
            set's line, its text go vet, the call's target, the platform and the set. A platform's
            sets are a list of strings or a name the file assigns one; any other variants value
            reads as one vet whose tags the check cannot read.
Judging the vets that are there cannot see a target that is gone, so where a BUILD.bazel target of
the Envoy module runs a go vet, one of those targets must be go_vet_linux_testhooks, the vet of the
build each test of the module makes, on the legs' own platform; where none is, the check fails,
naming it ("missing").

Shell is tokenized (source_tokens.py) as bash does for this purpose: quotes (a quoted string is one
word), backslash escapes and backslash-newline, # comments at a word start, $(...), backticks and
<(...) read as nested commands, name=(...) arrays, and ; && || | & ( ) { } and case's ;; and )
splitting commands. A heredoc body is skipped, but where a bash or sh with no script operand reads
it as its script, and `bash -c '<text>'` and `sh -c` read <text>, as shell; a shell's options read
as bash reads them, so in `bash -euo pipefail -c '<text>'` o takes pipefail and -c still applies.
An invocation is a simple command whose words hold go (or a path ending in /go), then an optional
-C <dir>, then test or vet, anywhere in its words, so `env GOWORK=off go test` and `timeout 600 go
vet` count; a word that expands a variable whose assignment ends in the go binary ("${go_cmd[@]}"
of go_cmd=(env GOWORK=off go)) counts as that assignment's words.

Its tags are the -tags value go applies: go keeps a flag's last value and reads the command line
after GOFLAGS, so the last of the command's -tags X, -tags=X and --tags, read up to -args or --,
whose words are the test binary's, else the last -tags=X of its last GOFLAGS=... word; for argv
forms, the last "-tags", X pair or "-tags=X", where testcheckout.Tags, which is testhooks in the
tagged build, holds testhooks. A value holds testhooks where testhooks is one of its tags, not part
of a path or of a command substitution (-tags "$(cat x/testhooks.tags)" holds none), or where it
names a variable one of whose assignments shows it (tags=odatrace,testhooks; -tags "$tags"):
through its words, another such variable, or a shell function of the file it runs whose words name
testhooks; an append under a guard earns no credit, since it may not run. A guard is an if, elif,
while or until condition, a case branch, or the command before && or ||, which guards what follows
it across line breaks (blank and comment lines among them) and through a brace group or subshell
it opens. One assignment is enough, not each: a script that runs in more than one module assigns
such a variable by the module (red-at-base.sh's module_tags, forced-order.sh's tags), testhooks on
the way that runs the Envoy module, and the check cannot tell that way from the module's test.

A word that expands a variable ("${flags[@]}", $flags) passes, in its place among the command's
values, the -tags value of its assignments' words, read by ways. Each plain assignment is a way the
variable may stand (the unset variable, where it has none); a way is its words, then the appends
(+=) after it in their order, those after a later plain assignment not under a guard optional, since
that assignment may replace the array or change it in place; go applies the way's last -tags. A
guarded append may not run, so the value it adds may not be passed, and after it both that value and
the one before it must hold testhooks. The variable holds testhooks where it does in each way that
passes a -tags, so flags="-tags testhooks"; [ -n "$E2E" ] && flags="-tags e2e" fails as $flags: a
flag variable carries a whole -tags word, and a way whose word lacks testhooks runs the command
without it (value variables are judged apart, for the module reason above). A way that passes no
-tags of its own decides nothing, so flags="-race"; [ -n "$X" ] && flags="-tags testhooks"; go test
-tags e2e $flags passes: red-at-base.sh's module_tags assigns the name tags a comma list, which
passes no -tags, and its callers assign the same name the -tags words module_tags prints. An
optional append still decides such a way, since it may pass its -tags or not: cmd=(go test ./...);
cmd=(go test ./x/); cmd+=(-tags testhooks) fails the first array as tags testhooks: lacks
testhooks. Its words read as a command's (a=(-tags testhooks "${b[@]}") applies b's), and a
variable a command fills (mapfile -t line_tags < <(module_tags "$dir")) reads through the shell
functions it runs, whose value holds testhooks where one of their commands' does. A name=(go test
...) array takes the -tags values of the appends after its own assignment, read the same way; an
array whose words start with another such array's expansion or a go binary array's
(go_test=("${go_cmd[@]}" test ...)) holds a go test too. A command that expands an array holding a
go test or vet ("${go_test[@]}" -tags e2e ./e2e/..., and an array whose words start with that
expansion) is read as a call of it where some such command passes a -tags value after the
expansion, itself or through the calls of the function whose arguments it passes on (run() {
"${go_test[@]}" "$@"; }; run -tags e2e ./e2e/...): the array's words and appends, then the call's
words, so the call's -tags applies last. The assignment its calls spread, its first plain one that
holds a go test or vet, is then read only through them, and each other assignment of the array
where it is made, since it may stand in its place at a call; where no call passes a -tags value,
the array is read where it is assigned. Variables and functions that read one another in a cycle
are solved together, once. A word that merely holds the text testhooks (bin=$work/testhooks.test)
passes no tag.

A go command in a shell function that passes on the function's arguments ("$@") is read once for
each call, at the call's line, with the call's -tags values in the place of the arguments (run() {
go test -tags testhooks "$@"; }; run -tags e2e ./... applies e2e), where some call passes the
function a -tags value; a call in another function that passes that function's arguments on is
followed to its calls, as deep as the file has functions; where no call passes one, at its own
line.

Its working module, from the literal paths the command names:
  1. go -C <dir>;
  2. for a name=(go test ...) array, the cd of the commands that run "${name[@]}";
  3. a cd or pushd earlier in the same command list, subshell or brace group (a brace group's cd
     holds after it), a workflow step's working-directory, package.json's own directory, a
     with_tools_test's --in <dir>, a step_test's directory =;
  4. for argv forms, the cwd or Dir expression, else another argument of the same call whose
     literals name a directory (run([...], join(root, "packages/envoy")));
  5. the file's own location: the module whose go.mod directory holds the file.
A directory resolves by its literal path (packages/envoy/infra is infra, packages/envoy is envoy,
any other go.mod directory is that module; a relative path counts against a known directory, an
absolute one outside the tree is in no module), or by a script's own directory ($(dirname "$0"),
$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)) as its path in the tree; a code expression, by
the path its string literals spell joined at "/" (join(root, "packages", "envoy")). A directory a
step names that does not resolve so (a variable, an expression) leaves the module unknown: the
check reads no variable's value and no name for a module. From a directory of the tree in no
module (the root, whose go.work binds the modules), the module is the one its package arguments
name (./packages/envoy/...), else unknown. An import path of the Envoy module among the package
arguments (github.com/sjawhar/envoy/..., .../infra/... its infra module) adds that module to the
directory's, and decides alone where it names the Envoy module itself or where every package
argument is such a path. In a Go or Python file of another module than the Envoy module
(packages/daemon, packages/envoy/infra, tools/...) that does not name packages/envoy, a command
whose directory the check cannot read runs in the file's module, since such a file's spawns serve
its own module's tests; in an Envoy module file, a script, a workflow or a package.json, the module
stays unknown.

A command fails when its module is envoy and its tags lack testhooks ("lacks testhooks"), or when
its module is unknown and its tags lack testhooks ("module unknown"), so that it is fixed or
listed. The exceptions file (.github/scripts/envoy-test-tags-exceptions.txt under the root; none
where it is absent) holds one exception a line, # comments and blank lines skipped:
<path><TAB><command><TAB><count><TAB><reason>. It excuses each failing command at that exact path
whose text is the command exactly, as the check prints it before the cut; in a BUILD.bazel or
.bzl file, whose target (the name = "..." of the call that holds it), else the macro (the def it
is written in), is the command field. One that excuses no command is stale and one that excuses
another number than its count fails, as does a line that is no such exception.

It does not read: a go command a variable it does not see assigned or another file names ("$GO"
test; a script whose callers in other files give its directory), exec.Command("go", args...) and
other argv built at run time, a go command a Starlark function builds by % formatting (the
generated Darwin vet of bazel/go/defs.bzl's _vet_each_tag_set, one go vet for each tag set that
.github/scripts/go_build_tags.py prints), shell lines in JS, Go or Python string data that no bash -c argv
holds, a cd in a shell function's body (which holds after each call of the function), Dockerfiles,
.bazelrc, JSON other than package.json and the models manifest, a GOFLAGS exported by an earlier
command or a job's env, a reassignment or guarded assignment of a flag variable whose words pass no
-tags (flags=(-tags testhooks), then a guarded flags=(-short), passes), and prose (*.md, *.txt,
comments). It credits an append in a subshell, in a function body no call reaches, or in a for
body over a list that may be empty, and does not read an append that a shell function written
above the array makes (a function's body is read where it is written), an in-place change of one
element (cmd[2]=e2e, which it reads as a plain assignment of the whole array), the appends of an
array whose expansion starts the words of an array read at its calls (it reads the calls of
e2e=("${go_test[@]}" ./e2e/...) with go_test's assigned words, without go_test+=(-tags e2e)), or
a reassignment that expands the array itself (go_test=("${go_test[@]}" -tags e2e)). An expansion
of an array read at its calls that is not a whole word (a slice "${go_test[@]:0}", a word joined to
other text) is no call of it, and the assignment its calls spread is not read for that command; a
go command held in a plain string (go_test="go test -count=1"; $go_test ./...) is not read either.
It reads a command that only lists the words of an array read at its calls (printf '%q '
"${go_test[@]}", for w in "${go_test[@]}") as a call of it, which fails closed. It judges an
array that no call passes a -tags where the array is defined, so a definition that a later plain
assignment of the same name replaces before any read fails on its own words: a false failure,
which fails closed (cmd=(go test ./...), then cmd=(go test -tags testhooks ./...)). It judges each
assignment of an array read at its calls other than the one the calls spread on its own words, so
such an assignment fails even where every call passes testhooks (go_test=(go test -tags e2e), then
go_test=(go test -count=1) and a call that passes testhooks: the second assignment fails). Arrays
that expand one another in a cycle are solved in rounds that need not settle on one answer, so
their verdict can turn on the order of the file; a long chain of arrays, each expanding the next,
raises a RecursionError, which fails closed.

--base REV compares the tree with REV, a revision of the root's git history, in place of the check.
CI does not run it: a later change that drops a tag on purpose would fail it, and a CI checkout's
depth decides which REV it can read. It reads the same files as they stand at REV (in one git
cat-file batch; a file REV does not hold, or that does not parse, has no command there) with the
same parser and the module rules of REV's go.mod directories, and pairs each command of the tree
that the check holds to testhooks, its module envoy or unknown, with the same command at REV: an
unknown module may be the Envoy module, and the other modules' tags are their own. A command's key
is its path and its words with its tags taken out (-tags X and --tags X, a -tags=X word, a GOFLAGS
-tags=X part, the argv "-tags", X pair and a "-tags=X" element), its whitespace collapsed. Where a
key occurs more than once in a file, its commands pair so that as many as can keep all their tags
at REV do (a maximum bipartite matching, by augmenting paths), and those left then pair in order of
their lines; a command left over has no pair. A pair fails where its tags at REV, less testhooks,
are not all among its tags in the tree: FAIL <path>:<line>: <the command>: lost
<tag,...> (at <REV short>: <its tags at REV>). Tags read as the -tags value go applies, split at
commas, with testcheckout.Tags as testhooks and a variable read where the file assigns it exactly
one literal value; a pair whose tags at REV, or in the tree, it cannot read is counted, not failed.
A command with no pair passes. Its summary line counts the pairs compared, those whose tags at REV
it could not read, those whose tags in the tree it could not read, and the failures. Exit 1 on a
failure, 2 on a usage error or a REV git cannot read.

Output: one line per failure, FAIL <path>:<line>: <the command, cut to 160 characters>: tags <the
-tags value go applies, or none>: <lacks testhooks | module unknown>, a missing
go_vet_linux_testhooks as FAIL <path>:0: go vet go_vet_linux_testhooks: missing: ..., at the first
BUILD.bazel file that holds one of the module's vet targets, and a summary line of the commands
read, the envoy commands, the exceptions used and the failures. Exit 1 on any failure, 2
on a usage error.
"""

import argparse
import json
import os
import re
import subprocess
import sys
from collections import defaultdict
from pathlib import Path

import yaml
from source_tokens import ASSIGN_RAW, REDIRECTS, Tokens, Unreadable, collapse, lex_code, lex_python, lex_shell
from workflow_paths import mapping_get, scalar, walk

ENVOY = "packages/envoy"
ENVOY_IMPORT = "github.com/sjawhar/envoy"
# The rule whose action runs go test -c with its gotags (bazel/go/coverage_binary.bzl).
COVERAGE_RULE = "go_coverage_test_binary"
# The macro whose test vets its packages under each tag set of its variants (bazel/go/vet.bzl).
VET_RULE = "go_vet"
# The vet of the build each test of the Envoy module makes, on the legs' own platform.
TESTHOOKS_VET = "go_vet_linux_testhooks"
FIXED_MODULES = ("packages/envoy", "packages/envoy/infra", "packages/daemon")
NO_MODULE = ""
EXCEPTIONS_PATH = ".github/scripts/envoy-test-tags-exceptions.txt"
MODELS_MANIFEST = "tests/models/manifest.json"

SKIP = re.compile(
    r"(?:^|/)(?:\.changes|pinned|node_modules|testdata)/|^docs/(?:plans|solutions|superpowers)/|\.(?:md|txt)$"
)
# A text that names the Envoy module's directory: packages/envoy (not its infra module), or its
# parts as literals a join puts together ("packages", "envoy"; "packages" / "envoy").
NAMES_ENVOY = re.compile(r"""packages/envoy(?![\w-]|/infra)|["'`]packages["'`]\s*[,/]\s*["'`]envoy["'`]""")
SHEBANG = re.compile(rb"#![ \t]*\S*/(?:env[ \t]+(?:-\S+[ \t]+)*)?(?:ba|da|k)?sh(?:[ \t]|\r?$)")
GO_WORD = re.compile(r"(?<![\w.-])go(?![\w.-])")
SUB_WORD = re.compile(r"(?<![\w-])(?:test|vet)(?![\w-])")
# A code file can hold an argv go command, a bash -c argv or a Bun shell template only where it
# holds one of these.
CODE_SITE = re.compile(r"""["'`](?:go|bash|sh)["'`]\s*,|\$`""")
TH = re.compile(r"(?<![\w-])testhooks(?![\w-])")
SH_VAR = re.compile(r"\$\{?[#!]?([A-Za-z_][A-Za-z0-9_]*)")
POSITIONAL = re.compile(r"\$(?:[@*1-9]|\{[@*1-9]\})")
ASSIGN = re.compile(r"([A-Za-z_][A-Za-z0-9_]*)(?:\[[^\]]*\])?\+?=(.*)", re.S)
TAGS_EQ = re.compile(r"--?tags=(.*)", re.S)
GOFLAGS_TAGS = re.compile(r"--?tags[= ](\S+)")
GOFLAGS_PART = re.compile(r"\s*--?tags[= ][^\s\"']+")
# A command or process substitution, whose output is no tag text the check can read, and a
# parameter expansion, which ends a literal tag beside it (testhooks${extra:+,$extra}).
SUBSTITUTION = re.compile(r"\$\((?:[^()]|\([^()]*\))*\)|`[^`]*`|<\((?:[^()]|\([^()]*\))*\)")
EXPANSION = re.compile(r"\$\{[^}]*\}|\$(?:[A-Za-z_][A-Za-z0-9_]*|[@*#?$!0-9-])")
CODE_LIT = re.compile(r'"((?:[^"\\\n]|\\.)*)"|\'((?:[^\'\\\n]|\\.)*)\'|`([^`]*)`')
CODE_NAME = re.compile(r"(?<![\w$.])([A-Za-z_$][\w$]*)(?![\w$])(?!\s*\()")
# A word that is one variable's expansion, as a command word: $name, ${name}, ${name[@]}.
WHOLE_VAR = re.compile(r"\$\{?([A-Za-z_][A-Za-z0-9_]*)(?:\[[@*]\])?\}?")
# The words after which go's arguments are the test binary's, not go's.
ARGS_END = ("-args", "--")
KEYWORDS = {"if", "then", "else", "elif", "fi", "do", "done", "while", "until", "!", "time", "coproc"}
NOT_CALLS = {"export", "declare", "typeset", "unset", "readonly", "local", "type", "which", "hash", "command"}


def cut(text, limit=160):
    return text if len(text) <= limit else text[: limit - 3] + "..."


class Modules:
    """The Go modules of the tree, by the directory that holds each go.mod."""

    def __init__(self, dirs):
        self.dirs = sorted(set(dirs) | set(FIXED_MODULES), key=len, reverse=True)
        multi = [d for d in self.dirs if "/" in d]
        self.multi = re.compile(
            r"(?:^|(?<=[/\s=:'\"]))(" + "|".join(map(re.escape, multi)) + r")(?=$|[/\s'\"])"
        )
        self.single = [
            re.compile(r"(?:^|(?<=[\s=:'\"/]))" + re.escape(d) + r"(?=$|[/\s'\"])")
            for d in self.dirs
            if "/" not in d
        ]
        self.single_names = [d for d in self.dirs if "/" not in d]

    def segment(self, text):
        """The module whose directory the text names as a path, longest first; None if none."""
        best = None
        for m in self.multi.finditer(text):
            if best is None or len(m.group(1)) > len(best):
                best = m.group(1)
        if best is not None:
            return {best}
        for name, pattern in zip(self.single_names, self.single):
            for m in pattern.finditer(text):
                # A one-segment module counts only at the path's start, so bazel/tools is not tools.
                if re.search(r"(?:^|[\s=:'\"])(?:\./|\$\w+/|\$\{\w+\}/)?$", text[: m.start()]):
                    return {name}
        return None

    def of_path(self, path):
        for d in self.dirs:
            if path == d or path.startswith(d + "/"):
                return d
        return NO_MODULE

    def location(self, path):
        module = self.of_path(os.path.dirname(path))
        return {module} if module else set()


class CdState:
    """A working directory as a command list knows it: the text that named it, and the
    directory it is in the tree where that is known."""

    __slots__ = ("kind", "text", "known", "explicit")

    def __init__(self, kind, text, known, explicit=True):
        self.kind, self.text, self.known, self.explicit = kind, text, known, explicit


# A path from the tree's root, which a script's own directory ($(dirname "$0")) expands to.
TREE = "\x00/"
SELF_CD = re.compile(
    r"\$\(\s*cd\s+(?:--\s+)?\$\(\s*dirname\s+(?:--\s+)?\$(?:0|\{BASH_SOURCE(?:\[0\])?\}|BASH_SOURCE)\s*\)"
    r"(/[^&)\s]*)?\s*&&\s*pwd(?:\s+-P)?\s*\)"
)
SELF_DIRNAME = re.compile(
    r"\$\(\s*dirname\s+(?:--\s+)?\$(?:0|\{BASH_SOURCE(?:\[0\])?\}|BASH_SOURCE)\s*\)|\$\{(?:BASH_SOURCE(?:\[0\])?|0)%/\*\}"
)


def literal_dir(text, base):
    """The tree path a literal directory text names against the known base, else None."""
    if text.startswith(TREE):
        rest = text[len(TREE) :].lstrip("/")
        if "$" in rest or "`" in rest:
            return None
        joined = os.path.normpath(rest) if rest else "."
        return "" if joined == "." else None if joined.startswith("..") else joined
    if not text or "$" in text or "`" in text or "\x00" in text or text in ("-", "~") or text.startswith("~"):
        return None
    if text.startswith("/"):
        return text
    if base is None or base.startswith("/"):
        return None
    joined = os.path.normpath(os.path.join(base, text)) if base else os.path.normpath(text)
    if joined == ".":
        return ""
    if joined.startswith(".."):
        return None
    return joined


def cd_state(text, prev):
    base = prev.known if prev is not None and prev.known is not None else None
    text = text.replace('"', "").replace("'", "")
    return CdState("sh", text, literal_dir(text, base))


# ---------------------------------------------------------------------------------------------
# Shell


class Scope:
    __slots__ = ("cd", "func", "kind", "guard")

    def __init__(self, cd, func, kind, guard=False):
        self.cd, self.func, self.kind, self.guard = cd, func, kind, guard


class Cmd:
    __slots__ = ("words", "line", "func", "cd", "array_of", "array_at")

    def __init__(self, words, line, func, cd, array_of=None, array_at=None):
        self.words, self.line, self.func, self.cd = words, line, func, cd
        self.array_of, self.array_at = array_of, array_at


class Assign:
    """One assignment of a shell variable: its words (None where a command such as mapfile or
    read fills it), its text, whether it appends (+=), and whether it runs under a guard (the
    module docstring says what guards)."""

    __slots__ = ("values", "raw", "append", "guarded")

    def __init__(self, values, raw, append, guarded):
        self.values, self.raw, self.append, self.guarded = values, raw, append, guarded


def command_index(words):
    i = 0
    while i < len(words) and ASSIGN_RAW.match(words[i].raw):
        i += 1
    return i


def shell_options(values):
    """(whether -c is given, whether -s is, the index of the first operand or None) of the words
    after bash or sh, read as bash reads them: long options first (--rcfile and --init-file take
    the next word), then clusters of single-letter options led by - or +, up to - or --, in which
    each o or O takes the next word not yet taken (in -euo pipefail, o takes pipefail)."""
    c = s = False
    j = 0
    while j < len(values) and values[j].startswith("--") and values[j] != "--":
        j += 2 if values[j] in ("--rcfile", "--init-file") else 1
    while j < len(values):
        v = values[j]
        if v in ("-", "--"):
            j += 1
            break
        if len(v) < 2 or v[0] not in "-+":
            break
        j += 1
        for ch in v[1:]:
            if ch in "oO":
                j += 1
            c |= ch == "c"
            s |= ch == "s"
    return c, s, j if j < len(values) else None


def shell_c_operand(values):
    """The index, among the words after bash or sh, of the text its -c reads; None if none."""
    c, _, operand = shell_options(values)
    return operand if c else None


def reads_stdin(values):
    """Whether a shell given these words after its name reads its script from standard input:
    with -s, or with no -c and no script operand."""
    c, s, operand = shell_options(values)
    return not c and (s or operand is None)


class ShellUnit:
    """One shell text (a file, a workflow step, a script value, a string) with what the reading
    of it needs: its commands, its assignments, its functions' commands; and, for shell inside
    code, the code file whose names its ${...} reads."""

    def __init__(self, path, modules, code=None, self_dir=None):
        self.path, self.modules, self.code, self.self_dir = path, modules, code, self_dir
        self.cmds = []
        self.assigns = defaultdict(list)
        self.func_cmds = defaultdict(list)
        self.solver = Solver()
        self._callers = {}
        self._arrays_read_at_calls = {}

    # parsing

    def parse(self, tokens, scope):
        """Reads the tokens into commands, each with its scope's directory and function and whether
        it runs under a guard (the module docstring says what guards)."""
        stack = [scope]
        words, redirs = [], []
        expect_target = False
        pending_func = None
        cases = []
        guards = []
        conditions = []
        andor = False
        k, n = 0, len(tokens)

        def flush():
            nonlocal words, redirs
            if words or redirs:
                self.emit(words, redirs, stack[-1], any(guards) or andor or stack[-1].guard)
            words, redirs = [], []

        def open_scope(kind, func=None):
            """A brace group or subshell runs in the directory of the commands around it and under
            their guard, the && or || before it among them; a function body runs under the guard
            of where it is defined, its calls being read apart (call_chains)."""
            top = stack[-1]
            if func is None:
                stack.append(Scope(top.cd, top.func, kind, top.guard or andor))
            else:
                stack.append(Scope(None, func, kind, top.guard))

        while k < n:
            kind, val, _ = tokens[k]
            k += 1
            if kind == "w":
                w = val
                if expect_target:
                    redirs.append(w)
                    expect_target = False
                    continue
                if cases and cases[-1] == "pattern":
                    if w.value == "esac" and not w.quoted:
                        cases.pop()
                    continue
                if not words and not w.quoted:
                    v = w.value
                    if v == "{":
                        open_scope("func" if pending_func else "brace", pending_func)
                        pending_func = None
                        continue
                    if v == "}":
                        if len(stack) > 1 and stack[-1].kind in ("brace", "func"):
                            closed = stack.pop()
                            # A brace group runs in the shell itself, so its cd holds after it; a
                            # function body's runs only where the function is called.
                            if closed.kind == "brace":
                                stack[-1].cd = closed.cd
                        continue
                    if v == "esac" and cases:
                        if cases.pop() == "body" and guards:
                            guards.pop()
                        continue
                    if v in ("if", "elif", "while", "until"):
                        if v == "elif" and guards:
                            guards.pop()
                        conditions.append(v)
                        continue
                    if v == "then":
                        if conditions:
                            conditions.pop()
                        guards.append(True)
                        continue
                    if v == "do":
                        loop = bool(conditions) and conditions[-1] in ("while", "until")
                        if loop:
                            conditions.pop()
                        guards.append(loop)
                        continue
                    if v in ("fi", "done"):
                        if guards:
                            guards.pop()
                        continue
                    if v in KEYWORDS:
                        continue
                if len(words) == 2 and words[0].value == "function" and w.value == "{" and not w.quoted:
                    open_scope("func", words[1].value)
                    words = []
                    continue
                words.append(w)
                if len(words) == 3 and words[0].value == "case" and w.value == "in" and not w.quoted:
                    cases.append("pattern")
                    words = []
                continue
            if kind == "nl":
                if not (cases and cases[-1] == "pattern"):
                    flush()
                    # A list that ends in && or || goes on past line breaks, blank and comment
                    # lines among them.
                    j = k - 2
                    while j >= 0 and tokens[j][0] == "nl":
                        j -= 1
                    if not (j >= 0 and tokens[j][0] == "op" and tokens[j][1] in ("&&", "||")):
                        andor = False
                continue
            op = val
            if cases and cases[-1] == "pattern":
                if op == ")":
                    cases[-1] = "body"
                    guards.append(True)
                continue
            if op in REDIRECTS:
                expect_target = True
                continue
            if op == "(":
                if (
                    words
                    and (len(words) == 1 or (len(words) == 2 and words[0].value == "function"))
                    and k < n
                    and tokens[k][0] == "op"
                    and tokens[k][1] == ")"
                ):
                    pending_func = words[-1].value
                    words = []
                    k += 1
                    continue
                flush()
                open_scope("sub", pending_func)
                pending_func = None
                continue
            if op == ")":
                flush()
                if len(stack) > 1 and stack[-1].kind == "sub":
                    stack.pop()
                continue
            if op in ("&&", "||"):
                flush()
                andor = True
                continue
            flush()
            if op in ("|", "|&"):
                continue
            andor = False
            if op in (";;", ";&", ";;&") and cases:
                cases[-1] = "pattern"
                if guards:
                    guards.pop()
        flush()

    def emit(self, words, redirs, scope, guarded):
        line = (words or redirs)[0].line
        self.cmds.append(Cmd(words, line, scope.func, scope.cd))
        if scope.func:
            self.func_cmds[scope.func].append([w.value for w in words + redirs])
        for w in words + redirs:
            for sub in w.subs:
                self.parse(sub, Scope(scope.cd, scope.func, "sub", guarded))
            if w.array is not None:
                for a in w.array:
                    for sub in a.subs:
                        self.parse(sub, Scope(scope.cd, scope.func, "sub", guarded))
                if w.array:
                    name = ASSIGN.fullmatch(w.value).group(1)
                    # The array's own assignment is recorded after this command, at this index.
                    at = len(self.assigns[name])
                    self.cmds.append(Cmd(w.array, w.array[0].line, scope.func, scope.cd, name, at))
                    if scope.func:
                        self.func_cmds[scope.func].append([a.value for a in w.array])
        i0 = command_index(words)
        for w in words[:i0]:
            self.assign(w, guarded)
        if i0 >= len(words):
            return
        head = words[i0].value
        args = words[i0 + 1 :]
        whole = " ".join(w.raw for w in words + redirs)
        if head in ("local", "export", "declare", "readonly", "typeset"):
            for w in args:
                if not w.value.startswith("-"):
                    self.assign(w, guarded)
        elif head in ("mapfile", "readarray"):
            names = self.option_operands(args, "dnOsuCc")
            self.assigns[names[-1] if names else "MAPFILE"].append(Assign(None, whole, False, guarded))
        elif head == "read":
            names, j = [], 0
            while j < len(args):
                v = args[j].value
                if v == "-a" and j + 1 < len(args):
                    names.append(args[j + 1].value)
                    j += 2
                    continue
                if v.startswith("-"):
                    j += 2 if v in ("-d", "-n", "-N", "-p", "-t", "-u") else 1
                    continue
                names.append(v)
                j += 1
            for name in names:
                self.assigns[name].append(Assign(None, whole, False, guarded))
        elif head == "printf" and len(args) > 1 and args[0].value == "-v":
            self.assigns[args[1].value].append(Assign(None, whole, False, guarded))
        elif head in ("for", "select") and args:
            values = [w.value for w in args[2:]] if len(args) > 1 and args[1].value == "in" else None
            self.assigns[args[0].value].append(Assign(values, whole, False, guarded))
        elif head in ("cd", "pushd"):
            targets = [w.value for w in args if w.value not in ("-L", "-P", "-e", "-@", "--")]
            if targets:
                scope.cd = cd_state(self.expand_self(targets[0]), scope.cd)
            else:
                scope.cd = CdState("sh", "", None, explicit=False)
        elif head == "popd":
            scope.cd = CdState("sh", "", None, explicit=False)
        self.read_shells(words, redirs, scope, guarded)

    def read_shells(self, words, redirs, scope, guarded):
        """Reads as shell the text a bash or sh of the command runs: its -c operand, or the body
        of a heredoc it reads as its script."""
        for j, w in enumerate(words):
            if w.value in ("bash", "sh") or w.value.endswith(("/bash", "/sh")):
                rest = [x.value for x in words[j + 1 :]]
                inner = Scope(scope.cd, scope.func, "sub", guarded)
                operand = shell_c_operand(rest)
                if operand is not None:
                    text = words[j + 1 + operand]
                    self.parse(lex_shell(text.value, text.line), inner)
                elif reads_stdin(rest):
                    for r in redirs:
                        if r.heredoc is not None:
                            self.parse(lex_shell(*r.heredoc), inner)
                break

    @staticmethod
    def option_operands(args, with_value):
        names, j = [], 0
        while j < len(args):
            v = args[j].value
            if v.startswith("-") and len(v) > 1:
                j += 2 if len(v) == 2 and v[1] in with_value else 1
                continue
            names.append(v)
            j += 1
        return names

    def assign(self, w, guarded):
        m = ASSIGN.fullmatch(w.value)
        if not m:
            return
        append = w.value[m.end(1) : m.start(2)].endswith("+=")
        if w.array is not None:
            values, raw = [a.value for a in w.array], " ".join(a.raw for a in w.array)
        else:
            values, raw = [m.group(2)], w.raw
        self.assigns[m.group(1)].append(Assign(values, raw, append, guarded))

    # directories

    def expand_self(self, text):
        """The text with the script's own directory ($(dirname "$0"), $(cd "$(dirname
        "${BASH_SOURCE[0]}")/.." && pwd)) written as a path from the tree's root."""
        if self.self_dir is None or "$" not in text:
            return text
        t = text.replace('"', "").replace("'", "")
        t = SELF_CD.sub(lambda m: TREE + self.self_dir + (m.group(1) or ""), t)
        return SELF_DIRNAME.sub(lambda m: TREE + self.self_dir, t)

    def resolve_sh(self, text):
        """The module a shell directory text names by its literal path: the script's own
        directory, a module's directory in it, or an absolute path outside the tree (no module);
        empty where it names none."""
        t = self.expand_self(text).replace('"', "").replace("'", "")
        if t.startswith(TREE):
            known = literal_dir(t, None)
            if known is not None:
                return {self.modules.of_path(known)}
        found = self.modules.segment(t)
        if found:
            return found
        if t.startswith("/") and "$" not in t and "`" not in t:
            return {NO_MODULE}
        return set()

    def resolve_code(self, expr):
        """The module a code expression names by the path its string literals spell, joined at
        "/" (join(root, "packages", "envoy")); empty where they name none."""
        lits = [a or b or c for a, b, c in CODE_LIT.findall(expr)]
        return (self.modules.segment("/".join(lits)) or set()) if lits else set()

    def resolve_cd(self, cd):
        if cd.known is not None:
            if cd.known.startswith("/"):
                return self.modules.segment(cd.known) or {NO_MODULE}
            return {self.modules.of_path(cd.known)}
        if cd.kind == "code":
            return self.resolve_code(cd.text)
        return self.resolve_sh(cd.text)

    def dir_modules(self, cd, args):
        """The modules of a command run in an explicit directory: the directory's module, or, for a
        directory of the tree in no module (the root, whose go.work binds the modules), the modules
        its package arguments name; empty, module unknown, where it cannot read them."""
        found = self.resolve_cd(cd)
        if found == {NO_MODULE} and cd.known is not None and not cd.known.startswith("/"):
            return package_modules(self.modules, cd.known, args)
        return found

    def callers(self, func):
        if func not in self._callers:
            calls = []
            for cmd in self.cmds:
                i0 = command_index(cmd.words)
                if i0 < len(cmd.words) and cmd.words[i0].value in NOT_CALLS:
                    continue
                for idx, w in enumerate(cmd.words):
                    if w.value == func:
                        calls.append((cmd, idx))
                        break
            self._callers[func] = calls
        return self._callers[func]

    def directory_modules(self, cmd, args, cdir):
        """The modules of a go command's directory, args the words after its subcommand: its -C
        directory's, the explicit directory's of the commands that run its array, its cd's, else
        the file's location's. A directory it names but cannot read leaves the module unknown."""
        if cdir is not None:
            return self.dir_modules(cd_state(self.expand_self(cdir), cmd.cd), args)
        if cmd.array_of:
            pattern = re.compile(r"\$\{" + re.escape(cmd.array_of) + r"\[[@*]\]\}")
            sites = set()
            for site in self.cmds:
                if site.cd is not None and site.cd.explicit and any(pattern.search(w.value) for w in site.words):
                    sites |= self.dir_modules(site.cd, args)
            if sites:
                return sites
        if cmd.cd is not None and cmd.cd.explicit:
            return self.dir_modules(cmd.cd, args)
        return self.modules.location(self.path)

    # tags

    def value_th(self, text):
        """Whether a -tags value holds testhooks (the module docstring says when)."""
        if names_testhooks(text):
            return True
        return any(self.var_shows(n) for n in SH_VAR.findall(SUBSTITUTION.sub(",", text)))

    def var_shows(self, name):
        """Whether an assignment of the variable that is no guarded append shows testhooks as a
        -tags value; for shell inside code, a name the shell does not assign is read from the code's
        assignment of it."""
        if name not in self.assigns and self.code is not None:
            return self.code.holds("value", name)
        assigns = [a for a in self.assigns.get(name, ()) if not (a.append and a.guarded)]
        return self.solver.get(("value", name), lambda: any(map(self.assign_shows, assigns)), False)

    def assign_shows(self, a):
        runs = functions_run(a.raw, self.func_cmds)
        if any(names_testhooks(v) for f in runs for c in self.func_cmds[f] for v in c):
            return True
        return any(self.value_th(v) for v in (a.values if a.values is not None else [a.raw]))

    def flags_value(self, values):
        """The -tags value go applies from words, None where they pass none: -tags X, -tags=X, a
        GOFLAGS -tags part, or a variable whose assignment passes one, read up to -args or --."""
        tokens = [t for v in values for t in (v.split() or [v])]
        return applied(self.tag_values(tokens, read=False), self.goflags_values(tokens, read=False))

    def name_tag(self, name):
        """var_tag; for shell inside code, a name the shell does not assign is read from the code's
        assignment of it."""
        if name not in self.assigns and self.code is not None:
            return TagValue(name, self.code.holds("flag", name), None) if self.code.holds("anyflag", name) else None
        return self.var_tag(name)

    def var_tag(self, name):
        """The -tags value a word that expands the variable passes go, None where no way of it
        passes one: it holds testhooks where the value go applies holds it in each way that passes
        one, and is optional where such a way may not pass it."""
        return self.solver.get(("flags", name), lambda: self.read_var_tag(name))

    def read_var_tag(self, name):
        found = []
        for base, appends in ways(self.assigns.get(name, ())):
            found.append(applied(self.with_appends(self.assign_values(base) if base is not None else [], appends), []))
        passing = [w for w in found if w is not None]
        if not passing:
            return None
        return TagValue(name, all(w.holds for w in passing), None, any(w.optional for w in passing))

    def with_appends(self, values, appends, read=False):
        """The values, then the -tags values the appends add in their order; the values of an append
        appends_after marks optional are optional, since it may not add to these values."""
        out = list(values)
        for a, maybe in appends:
            added = self.assign_values(a, read)
            out += [optional(v) for v in added] if maybe else added
        return out

    def assign_values(self, a, read=False):
        """The -tags values an assignment's words pass go; for one a command fills (mapfile -t x <
        <(f)), the value of the shell functions it runs."""
        if a.values is not None:
            return self.tag_values([t for v in a.values for t in (v.split() or [v])], read)
        tags = [t for t in map(self.func_tag, functions_run(a.raw, self.func_cmds)) if t is not None]
        return [TagValue(a.raw, any(t.holds for t in tags), None)] if tags else []

    def func_tag(self, func):
        """The -tags value a shell function's output passes go, None where none of its commands
        passes one; it holds testhooks where one of its commands' values does."""
        return self.solver.get(("function", func), lambda: self.read_func_tag(func))

    def read_func_tag(self, func):
        tags = [t for t in map(self.flags_value, self.func_cmds[func]) if t is not None]
        return TagValue(func, any(t.holds for t in tags), None) if tags else None

    def tag_value(self, text, read=True):
        return TagValue(text, self.value_th(text), self.read_tags(text) if read else None)

    def tag_values(self, words, read=True):
        """The -tags values the words pass go, in their order, read up to -args or --: each -tags X,
        --tags X and -tags=X, each word that expands a variable whose assignment passes a -tags flag
        (its tags unread), and ARGUMENTS for a word that passes on its function's arguments. read:
        whether to read the tags each value names."""
        out, i = [], 0
        while i < len(words):
            v = words[i]
            if v in ARGS_END:
                break
            if v in ("-tags", "--tags"):
                if i + 1 < len(words):
                    out.append(self.tag_value(words[i + 1], read))
                i += 2
                continue
            m = TAGS_EQ.match(v)
            if m:
                out.append(self.tag_value(m.group(1), read))
            elif POSITIONAL.search(v):
                out.append(ARGUMENTS)
            elif "$" in v:
                for n in SH_VAR.findall(v):
                    tag = self.name_tag(n)
                    if tag is not None:
                        out.append(TagValue(v, tag.holds, None, tag.optional))
            i += 1
        return out

    def goflags_values(self, words, read=True):
        """The -tags values of the last GOFLAGS=... among the words."""
        out = []
        for v in words:
            if v.startswith("GOFLAGS="):
                out = [self.tag_value(m.group(1), read) for m in GOFLAGS_TAGS.finditer(v)]
        return out

    def read_tags(self, text):
        """The tags a -tags value names, each variable in it read where the file assigns it
        exactly one literal value; None where it cannot read them."""
        t = text
        for name in set(SH_VAR.findall(t)):
            assigns = self.assigns.get(name, ())
            values = {tuple(a.values) for a in assigns if a.values is not None}
            if len(values) != 1 or any(a.values is None for a in assigns):
                return None
            (only,) = values
            if len(only) != 1 or "$" in only[0] or "`" in only[0]:
                return None
            t = sub_var(t, name, only[0])
        if "$" in t or "`" in t:
            return None
        return split_tags(t)

    def expanded(self, cmd):
        """The command's words, a word that expands a variable whose assignment ends in the go
        binary ("${go_cmd[@]}" of go_cmd=(env GOWORK=off go), "$go") spread into the first such
        assignment's words, and the first that expands an array its calls read (read_by_calls)
        spread into that array's words; the word each came from; and (the array, the index of its
        assignment, where its words start and end) for that spread, None where there is none."""
        values, sources, array_spread = [], [], None
        for w in cmd.words:
            m = WHOLE_VAR.fullmatch(w.value)
            spread = self.go_words(m.group(1)) if m else None
            if spread is None and m and array_spread is None and self.read_by_calls(m.group(1)):
                at, spread = self.command_array(m.group(1))
                array_spread = (m.group(1), at, len(values), len(values) + len(spread))
            if spread:
                values += spread
                sources += [w] * len(spread)
            else:
                values.append(w.value)
                sources.append(w)
        return values, sources, array_spread

    def go_words(self, name):
        for a in self.assigns.get(name, ()):
            if a.values is None:
                continue
            words = a.values[0].split() if len(a.values) == 1 else a.values
            if words and (words[-1] == "go" or words[-1].endswith("/go")):
                return words
        return None

    def command_array(self, name, seen=frozenset()):
        """(the index of the first plain assignment of the array whose words hold a go test or vet,
        those words, a leading expansion of another such array or of a go binary array spread into
        its words), None where none does."""
        if name in seen:
            return None
        for i, a in enumerate(self.assigns.get(name, ())):
            if a.append or not a.values:
                continue
            words = a.values[0].split() if len(a.values) == 1 else list(a.values)
            m = WHOLE_VAR.fullmatch(words[0]) if words else None
            inner = self.command_array(m.group(1), seen | {name}) if m else None
            if inner is not None:
                words = inner[1] + words[1:]
            elif m and (gw := self.go_words(m.group(1))):
                words = gw + words[1:]
            if go_invocation(words) is not None:
                return i, words
        return None

    def read_by_calls(self, name):
        """Whether the array holds a go test or vet and some command expands it with a -tags value
        among the words after the expansion or, where those words pass on its function's arguments
        ("$@"), among a call's of that function (call_chains): then each command that expands it
        is read as a call of it, and the assignment they spread (command_array) only through those
        calls."""
        if name not in self._arrays_read_at_calls:
            self._arrays_read_at_calls[name] = False
            if self.command_array(name) is not None:
                for cmd in self.cmds:
                    if cmd.array_of == name:
                        continue
                    for i, w in enumerate(cmd.words):
                        m = WHOLE_VAR.fullmatch(w.value)
                        if m and m.group(1) == name:
                            after = self.tag_values([x.value for x in cmd.words[i + 1 :]])
                            passed_on = cmd.func and ARGUMENTS in after
                            if any(t is not ARGUMENTS for t in after) or (
                                passed_on and self.call_chains(cmd.func, after, [], len(self.func_cmds))[1]
                            ):
                                self._arrays_read_at_calls[name] = True
        return self._arrays_read_at_calls[name]

    def invocations(self):
        """The Found of each go test or vet: one for the command, or, for a command in a shell
        function that passes on the function's arguments ("$@"), where a call passes the function
        a -tags value, one for each call (call_chains), at the call's line. An array its calls
        read (read_by_calls) is read at each of them, not at the assignment they spread."""
        for cmd in self.cmds:
            if cmd.array_of and self.read_by_calls(cmd.array_of) and cmd.array_at == self.command_array(cmd.array_of)[0]:
                continue
            values, sources, array_spread = self.expanded(cmd)
            found = go_invocation(values)
            if found is None:
                continue
            gi, cdir, si = found
            goflags = self.goflags_values(values[:gi])
            own = self.tag_values(values[gi:])
            if array_spread is not None:
                name, at, start, end = array_spread
                if start <= gi < end:
                    array = self.with_appends(self.tag_values(values[gi:end]), appends_after(self.assigns[name], at), read=True)
                    own = array + self.tag_values(values[end:])
            if cmd.array_of:
                own = self.with_appends(own, appends_after(self.assigns[cmd.array_of], cmd.array_at), read=True)
            modules = with_imports(values[si + 1 :], self.directory_modules(cmd, values[si + 1 :], cdir))
            if cmd.func and ARGUMENTS in own:
                chains, passes = self.call_chains(cmd.func, own, goflags, len(self.func_cmds))
                if passes:
                    for call, idx, spliced, flags in chains:
                        call_values = [w.value for w in call.words]
                        text = collapse(" ".join(w.raw for w in call.words))
                        yield Found(call.line, text, applied(spliced, flags), modules, untagged(call_values, idx))
                    continue
            text = collapse(" ".join(w.raw for w in cmd.words))
            yield Found(sources[gi].line, text, applied(own, goflags), modules, untagged(values, gi))

    def call_chains(self, func, values, goflags, depth):
        """([(call, index of the function among its words, values, GOFLAGS values)] of each call of
        the function, and whether a call passes a -tags value): the values with the call's -tags
        values in the place of the arguments, and the call's GOFLAGS=... where none is set. A call
        in a function that passes that function's arguments on is followed to that function's
        calls, up to depth functions deep."""
        out, passes = [], False
        for call, idx in self.callers(func):
            words = [w.value for w in call.words]
            passed = self.tag_values(words[idx + 1 :])
            passes |= any(t is not ARGUMENTS for t in passed)
            spliced = [v for t in values for v in (passed if t is ARGUMENTS else [t])]
            flags = goflags or self.goflags_values(words[:idx])
            outer = []
            if call.func and depth > 1 and ARGUMENTS in passed:
                outer, outer_passes = self.call_chains(call.func, spliced, flags, depth - 1)
                passes |= outer_passes
            out += outer or [(call, idx, spliced, flags)]
        return out, passes


def until_args_end(words):
    for i, w in enumerate(words):
        if w in ARGS_END:
            return words[:i]
    return words


def go_invocation(values):
    """(index of go, -C directory or None, index of test or vet) where the words hold go [-C dir]
    test|vet."""
    for gi, v in enumerate(values):
        if v != "go" and not v.endswith("/go"):
            continue
        j, cdir = gi + 1, None
        if j + 1 < len(values) and values[j] == "-C":
            cdir, j = values[j + 1], j + 2
        elif j < len(values) and values[j].startswith("-C="):
            cdir, j = values[j][3:], j + 1
        if j < len(values) and values[j] in ("test", "vet"):
            return gi, cdir, j
    return None


# The flags of go test and go vet that take their value as the next word.
GO_VALUE_FLAGS = {
    "-run", "-skip", "-bench", "-benchtime", "-count", "-cpu", "-timeout", "-o", "-tags", "--tags", "-p",
    "-parallel", "-exec", "-coverpkg", "-covermode", "-coverprofile", "-overlay", "-modfile", "-mod",
    "-gcflags", "-ldflags", "-asmflags", "-vettool", "-fuzz", "-fuzztime", "-fuzzminimizetime", "-list",
    "-outputdir", "-cpuprofile", "-memprofile", "-memprofilerate", "-blockprofile", "-blockprofilerate",
    "-mutexprofile", "-mutexprofilefraction", "-trace", "-pkgdir", "-toolexec", "-installsuffix",
    "-buildmode", "-compiler", "-shuffle", "-vet",
}


def package_args(args):
    """The package arguments among a go command's words after its subcommand, up to -args or --:
    each word that is neither a flag nor a flag's value."""
    out, i = [], 0
    words = until_args_end(args)
    while i < len(words):
        a = words[i]
        i += 2 if a in GO_VALUE_FLAGS else 1
        if not a.startswith("-"):
            out.append(a)
    return out


def with_imports(args, found):
    """The modules found, the modules of a go command's directory, with those its package
    arguments name as import paths of the Envoy module (github.com/sjawhar/envoy/... the Envoy
    module, .../infra/... its infra module) added; those decide alone where they name the Envoy
    module itself or where no other package argument remains. A directory the check cannot read
    leaves the module unknown."""
    named, rest = set(), False
    for a in package_args(args):
        if a == ENVOY_IMPORT or a.startswith(ENVOY_IMPORT + "/"):
            tail = a[len(ENVOY_IMPORT) :]
            named.add("packages/envoy/infra" if tail == "/infra" or tail.startswith("/infra/") else ENVOY)
        else:
            rest = True
    if ENVOY in named or (named and not rest):
        return named
    return found | named if found else found


def package_modules(modules, base, args):
    """The modules the package arguments of a go command run in the tree directory base name, ./x
    and x/... read from base; empty where none names a module."""
    out = set()
    for a in package_args(args):
        if "$" in a or "`" in a:
            continue
        recursive = a == "..." or a.endswith("/...")
        path = a[:-3].rstrip("/") if recursive else a
        joined = os.path.normpath(os.path.join(base, path)) if path else (base or ".")
        joined = "" if joined == "." else joined
        if joined.startswith(".."):
            continue
        if recursive:
            out |= {d for d in modules.dirs if not joined or d == joined or d.startswith(joined + "/")}
        out.add(modules.of_path(joined))
    out.discard(NO_MODULE)
    return out


def sub_var(text, name, value):
    """The text with each expansion of the shell variable ($name, ${name...}) replaced by value."""
    return re.sub(
        r"\$\{" + re.escape(name) + r"(?:[^A-Za-z0-9_}][^}]*)?\}|\$" + re.escape(name) + r"(?![A-Za-z0-9_])",
        lambda _m: value,
        text,
    )


def split_tags(text):
    return frozenset(t for t in re.split(r"[,\s]+", text.replace('"', "").replace("'", "")) if t)


def names_testhooks(text):
    """Whether a -tags text names testhooks as one of its own tags: not as part of a path or of a
    command substitution's text, beside which a parameter expansion ends a tag."""
    return "testhooks" in split_tags(EXPANSION.sub(",", SUBSTITUTION.sub(",", text)))


def untagged(values, gi):
    """A command's words less its tags (-tags X, --tags X, -tags=X and a GOFLAGS -tags part), as
    one text: its key in --base."""
    out, i = [], 0
    while i < len(values):
        v = values[i]
        if i > gi and v in ("-tags", "--tags"):
            i += 2
            continue
        if not (i > gi and TAGS_EQ.match(v)):
            out.append(GOFLAGS_PART.sub("", v) if v.startswith("GOFLAGS=") else v)
        i += 1
    return collapse(" ".join(out))


def argv_key(args):
    """An argv command less its "-tags", X pairs and "-tags=X" elements, as one text."""
    out, i = ["go"], 0
    while i < len(args):
        a = args[i]
        if a.lit in ("-tags", "--tags"):
            i += 2
            continue
        if not ((a.lit is not None and TAGS_EQ.match(a.lit)) or (a.lit is None and "-tags" in a.text)):
            out.append(a.text)
        i += 1
    return collapse(" ".join(out))


class TagValue:
    """A -tags value a command passes go: its text, whether it holds testhooks, the tags it names
    (None where the check cannot read them), and whether it is optional: it may not be passed."""

    __slots__ = ("text", "holds", "tags", "optional")

    def __init__(self, text, holds, tags, optional=False):
        self.text, self.holds, self.tags, self.optional = text, holds, tags, optional

    def __eq__(self, other):
        if not isinstance(other, TagValue):
            return NotImplemented
        return all(getattr(self, f) == getattr(other, f) for f in self.__slots__)


# Among a command's -tags values, the place of a word that passes on its function's arguments
# ($@, $1), which a call's -tags values take.
ARGUMENTS = object()


def optional(value):
    """The value as one that may not be passed."""
    return value if value is ARGUMENTS else TagValue(value.text, value.holds, value.tags, True)


def functions_run(text, functions):
    """The names among the functions that the text runs, each a word of its own."""
    return [f for f in functions if re.search(r"(?<![\w-])" + re.escape(f) + r"(?![\w-])", text)]


def ways(assigns):
    """(the plain assignment, its appends as appends_after gives them) of each way a variable may
    stand: each plain assignment, or the unset variable (None) where it has none."""
    starts = [i for i, a in enumerate(assigns) if not a.append] or [-1]
    return [(assigns[i] if i >= 0 else None, appends_after(assigns, i)) for i in starts]


def appends_after(assigns, i):
    """[(append, whether it is optional)] of the appends after assignment i, in their order. A
    guarded append is optional, since it may not run; so is one that follows a later plain
    assignment of the name not under a guard, since that assignment may replace the array
    (cmd=(...)) or change it in place (cmd[0]=x, or an assignment in a function body or a
    subshell), which the check does not tell apart, so the append may not add to it."""
    out, replaced = [], False
    for a in assigns[i + 1 :]:
        if a.append:
            out.append((a, a.guarded or replaced))
        elif not a.guarded:
            replaced = True
    return out


class Solver:
    """Values computed once each, by key. Keys that read one another in a cycle are solved
    together, as Tarjan's strongly connected components: a key read while its cycle is unfinished
    reads as its latest value (bottom at first), and once the cycle is closed each of its keys is
    computed again, for at most one round more than the cycle has keys, until none changes; so
    each cycle is solved once, not once for each path into it. A value cycle's values only grow,
    so its rounds settle; arrays that expand one another in a cycle need not, and their answer can
    turn on the order of their keys."""

    def __init__(self):
        self.done, self.latest, self.computes = {}, {}, {}
        self.order, self.low = {}, {}
        self.stack, self.active = [], []
        self.solving, self.looped = set(), set()

    def get(self, key, compute, bottom=None):
        if key in self.done:
            return self.done[key]
        if key in self.latest:
            if key not in self.solving:
                self.looped.add(key)
                self.low[self.active[-1]] = min(self.low[self.active[-1]], self.order[key])
            return self.latest[key]
        self.order[key] = self.low[key] = len(self.order)
        self.stack.append(key)
        self.computes[key], self.latest[key] = compute, bottom
        self.latest[key] = self.run(key)
        if self.active:
            self.low[self.active[-1]] = min(self.low[self.active[-1]], self.low[key])
        if self.low[key] == self.order[key]:
            at = self.stack.index(key)
            cycle, self.stack[at:] = self.stack[at:], []
            if self.looped.intersection(cycle):
                self.solving.update(cycle)
                for _ in range(len(cycle) + 1):
                    changed = False
                    for k in cycle:
                        value = self.run(k)
                        if value != self.latest[k]:
                            self.latest[k], changed = value, True
                    if not changed:
                        break
                self.solving.difference_update(cycle)
                self.looped.difference_update(cycle)
            for k in cycle:
                self.done[k] = self.latest.pop(k)
                del self.computes[k]
        return self.done[key] if key in self.done else self.latest[key]

    def run(self, key):
        self.active.append(key)
        value = self.computes[key]()
        self.active.pop()
        return value


def applied(cmdline, goflags):
    """The -tags value go applies, None where it is passed none: the command line's last, else
    GOFLAGS's last, since go keeps the last value of a flag and applies the command line's flags
    after GOFLAGS's. An optional value leaves the value before it possible, so the result holds
    testhooks where both do, and stays optional where no value precedes it."""
    current = goflags[-1] if goflags else None
    for v in cmdline:
        if v is ARGUMENTS:
            continue
        if not v.optional or current is None:
            current = v
        else:
            tags = v.tags if v.tags == current.tags else None
            current = TagValue(v.text, v.holds and current.holds, tags, current.optional)
    return current


class Found:
    """A go test or vet the check read: its line, its text, the -tags value go applies to it (None
    where it passes none), its modules, its key in --base, and, in a Bazel file, the target or
    macro that holds it."""

    __slots__ = ("line", "text", "value", "modules", "key", "target")

    def __init__(self, line, text, value, modules, key, target=None):
        self.line, self.text, self.value, self.modules, self.key, self.target = line, text, value, modules, key, target

    @property
    def tags(self):
        return [self.value.text] if self.value is not None else []

    @property
    def holds(self):
        """Whether go applies testhooks: a value that may not be passed leaves it without."""
        return self.value is not None and self.value.holds and not self.value.optional

    @property
    def tagset(self):
        """The tags go applies, None where the check cannot read them."""
        if self.value is None:
            return frozenset()
        return None if self.value.optional else self.value.tags


# ---------------------------------------------------------------------------------------------
# Code: JS and TS, Go, Python and Starlark


# A "-tags", X pair or a "-tags=X" element of code, its value in group 1 or 2.
CODE_FLAG = re.compile(r"""["'`]--?tags(?:["'`]\s*,\s*([^,\])}\n]+)|=([^"'`\n]*)["'`])""")


class CodeFile:
    """The assignments of a code file, read by name: `const x = ...`, `x := ...`, `x = ...`."""

    def __init__(self, text):
        self.text = text
        self._lookup = {}

    def lookup(self, name):
        if name not in self._lookup:
            pattern = re.compile(r"(?<![\w$.])" + re.escape(name) + r"\s*(?::[^=\n;,)]*)?:?=(?![=>])[ \t]*")
            self._lookup[name] = [self.expression_at(m.end()) for m in pattern.finditer(self.text)]
        return self._lookup[name]

    def expression_at(self, start):
        """The expression from start to the end of its statement: a newline or a ; outside
        brackets, or the close of the bracket it is in."""
        text, depth, i = self.text, 0, start
        while i < len(text):
            ch = text[i]
            if ch in "([{":
                depth += 1
            elif ch in ")]}":
                depth -= 1
                if depth < 0:
                    break
            elif ch in "\n;" and depth <= 0:
                break
            i += 1
        return text[start:i].strip().rstrip(",")

    def holds(self, kind, name):
        """Whether an assignment of the name shows testhooks as a -tags value (value: testhooks or
        testcheckout.Tags in it), or passes a "-tags" flag (anyflag: any; flag: one whose last
        value, the one go applies, holds testhooks)."""
        for v in self.lookup(name):
            if kind == "value":
                if TH.search(v) or "testcheckout.Tags" in v:
                    return True
                continue
            flags = list(CODE_FLAG.finditer(v))
            if not flags:
                continue
            value = flags[-1].group(1) or flags[-1].group(2) or ""
            if kind == "anyflag" or TH.search(value) or "testcheckout.Tags" in value:
                return True
        return False


class Arg:
    __slots__ = ("lit", "text", "line")

    def __init__(self, lit, text, line):
        self.lit, self.text, self.line = lit, text, line


def element_arg(tk, a, b):
    toks = tk.toks
    if b - a == 1 and toks[a][0] == "str" and toks[a][1] is not None:
        return Arg(toks[a][1], toks[a][1], toks[a][2])
    if b - a == 1 and toks[a][0] == "tmpl" and not toks[a][1][1]:
        lit = toks[a][1][0][0]
        return Arg(lit, lit, toks[a][2])
    return Arg(None, tk.source(a, b), toks[a][2])


def template_shell(parts, exprs):
    out, e = [], iter(exprs)
    for p in parts:
        out.append("${" + next(e) + "}" if p is None else re.sub(r"\\([\\`$])", r"\1", p))
    return "".join(out)


def call_levels(tk, c):
    """The bracket at c and those around it, out to the call that holds it: where a call's cwd or
    Dir argument sits beside its argv (Bun.spawn([...], {cwd}), Go's Cmd{Args: []string{...}, Dir:
    ...})."""
    levels, level = [], c
    while level >= 0:
        levels.append(level)
        if tk.is_op(level, "("):
            break
        level = tk.parent[level]
    return levels


class CodeReader:
    """The go commands of one JS, TS, Go or Python file."""

    def __init__(self, path, text, lang, modules):
        self.path, self.text, self.lang, self.modules = path, text, lang, modules
        self.code = CodeFile(text)
        self.unit = ShellUnit(path, modules, self.code)
        self.cwd_keys = ("Dir",) if lang == "go" else ("cwd",)
        toks = lex_python(text) if lang == "py" else lex_code(text, lang)
        self.tk = Tokens(toks, text)

    def invocations(self):
        """The commands of the file. In a Go or Python file of another module than the Envoy
        module that does not name packages/envoy, a command whose directory the check cannot read
        runs in the file's module, since such a file's spawns serve its own module's tests."""
        other = None
        if self.lang in ("go", "py") and not NAMES_ENVOY.search(self.text):
            location = self.modules.location(self.path)
            if location and ENVOY not in location:
                other = location
        for found in self.commands():
            if other is not None and not found.modules:
                found.modules = other
            yield found

    def commands(self):
        toks = self.tk.toks
        for k, tok in enumerate(toks):
            if tok[0] == "str" and tok[1] == "go":
                found = self.argv_at(k)
                if found:
                    yield found
            elif tok[0] == "str" and tok[1] in ("bash", "sh"):
                yield from self.shell_c_at(k)
            elif (
                tok[0] == "tmpl"
                and self.lang == "js"
                and k > 0
                and toks[k - 1][0] == "name"
                and toks[k - 1][1] == "$"
            ):
                yield from self.template_at(k)

    def call_parts(self, k):
        """(container of token k, its element index, the elements)."""
        c = self.tk.parent[k]
        if c < 0:
            return None
        elems = self.tk.elements(c)
        for i, (a, b) in enumerate(elems):
            if a <= k < b:
                return c, i, elems
        return None

    def argv_at(self, k):
        tk = self.tk
        found = self.call_parts(k)
        if found is None:
            return None
        c, pos, elems = found
        if elems[pos] != (k, k + 1):
            return None
        rest = elems[pos + 1 :]
        argv_c = c
        if rest:
            inner = tk.array_in(*rest[0])
            if inner is not None:
                argv_c, rest = inner, tk.elements(inner)
        args = [element_arg(tk, a, b) for a, b in rest]
        found = go_invocation(["go"] + [a.lit or "" for a in args])
        if found is None or found[0] != 0:
            return None
        cdir = None
        if found[1] is not None:
            cdir = args[1] if args[0].lit == "-C" else Arg(found[1], found[1], args[0].line)
        text = "go " + " ".join(a.text for a in args)
        packages = [a.lit or "" for a in args[found[2] :]]
        modules = with_imports(packages, self.argv_modules(k, c, argv_c, pos, cdir))
        return Found(tk.toks[k][2], text, self.argv_value(args), modules, argv_key(args))

    def argv_value(self, args):
        """The -tags value go applies to an argv command, None where it passes none: the last, read
        up to -args or --, of its "-tags", X pairs, "-tags=X" elements, elements that build a -tags
        flag, and names whose assignment passes one."""
        values, i = [], 0
        while i < len(args):
            a = args[i]
            if a.lit in ARGS_END:
                break
            if a.lit in ("-tags", "--tags") and i + 1 < len(args):
                b = args[i + 1]
                if b.lit is not None:
                    tags = split_tags(b.lit)
                    values.append(TagValue(b.text, "testhooks" in tags, tags))
                else:
                    tags = frozenset({"testhooks"}) if b.text == "testcheckout.Tags" else None
                    values.append(TagValue(b.text, self.arg_holds(b, "value"), tags))
                i += 2
                continue
            if a.lit is not None:
                m = TAGS_EQ.match(a.lit)
                if m:
                    tags = split_tags(m.group(1))
                    values.append(TagValue(m.group(1), "testhooks" in tags, tags))
            elif "-tags" in a.text:
                values.append(TagValue(a.text, self.arg_holds(a, "value"), None))
            elif self.arg_holds(a, "anyflag"):
                values.append(TagValue(a.text, self.arg_holds(a, "flag"), None))
            i += 1
        return applied(values, [])

    def arg_holds(self, a, kind):
        """Whether an argument shows testhooks as a -tags value (value: in its text, as
        testcheckout.Tags, or through a name whose assignment shows it), or is a name whose
        assignment passes a "-tags" flag (flag: one that holds testhooks; anyflag: any)."""
        if a.lit is not None:
            return kind == "value" and "testhooks" in split_tags(a.lit)
        if kind == "value" and (TH.search(a.text) or "testcheckout.Tags" in a.text):
            return True
        return any(self.code.holds(kind, n) for n in CODE_NAME.findall(CODE_LIT.sub(" ", a.text)))

    def argv_modules(self, k, c, argv_c, pos, cdir):
        """The modules of an argv command: its -C directory, else its call's cwd or Dir, else
        another argument of the call whose literals name a directory, else the file's location. A
        directory it names but cannot read leaves the module unknown."""
        if cdir is not None:
            return self.unit.resolve_sh(cdir.lit) if cdir.lit is not None else self.unit.resolve_code(cdir.text)
        tk = self.tk
        levels = call_levels(tk, c)
        for level in levels:
            expr = self.key_value(level, argv_c)
            if expr is not None:
                return self.unit.resolve_code(expr)
        if self.lang == "go" and tk.is_op(c, "("):
            expr = self.go_dir(c)
            if expr is not None:
                return self.unit.resolve_code(expr)
        out = set()
        if tk.is_op(levels[-1], "("):
            call = levels[-1]
            for i, (a, b) in enumerate(tk.elements(call)):
                if call == c and i >= pos:
                    break
                if not (a <= argv_c < b or a <= k < b):
                    out |= self.unit.resolve_code(tk.source(a, b))
        return out or self.modules.location(self.path)

    def key_value(self, c, skip):
        """The expression of a cwd (Dir in Go) key in the bracket at c, outside the bracket at
        skip; None where it holds none."""
        tk = self.tk
        end = tk.match[c] if tk.match[c] >= 0 else len(tk.toks)
        skip_end = tk.match[skip] if skip != c and tk.match[skip] >= 0 else skip
        k = c + 1
        while k < end:
            if skip != c and skip <= k <= skip_end:
                k = skip_end + 1
                continue
            tok = tk.toks[k]
            if tok[0] == "name" and tok[1] in self.cwd_keys:
                nxt = k + 1
                if tk.is_op(nxt, ":=") and not tk.is_op(nxt + 1, "=") and tk.toks[nxt][1] in (":", "="):
                    p = tk.parent[k]
                    stop = tk.match[p] if p >= 0 and tk.match[p] >= 0 else end
                    j = nxt + 1
                    while j < stop and not (tk.is_op(j, ",") and tk.parent[j] == p):
                        j += 1
                    if j > nxt + 1:
                        return tk.source(nxt + 1, j)
                if tk.is_op(nxt, ",}") and self.lang == "js":
                    return tok[1]
            k += 1
        return None

    def go_dir(self, c):
        """cmd.Dir's expression where `cmd := exec.Command(...)` names the command."""
        tk = self.tk
        s = c - 1
        while s >= 0 and (tk.toks[s][0] == "name" or tk.is_op(s, ".")):
            s -= 1
        if not tk.is_op(s, "="):
            return None
        s -= 1
        if tk.is_op(s, ":"):
            s -= 1
        if s < 0 or tk.toks[s][0] != "name":
            return None
        name = tk.toks[s][1]
        after = tk.toks[tk.match[c]][4] if tk.match[c] >= 0 else len(self.text)
        m = re.search(r"\b" + re.escape(name) + r"\.Dir\s*=\s*([^\n;]+)", self.text[after:])
        return m.group(1).strip() if m else None

    def shell_c_at(self, k):
        found = self.call_parts(k)
        if found is None:
            return
        c, pos, elems = found
        if elems[pos] != (k, k + 1):
            return
        args = [element_arg(self.tk, a, b) for a, b in elems[pos + 1 :]]
        j = shell_c_operand([a.lit if a.lit is not None else "" for a in args])
        if j is None or args[j].lit is None:
            return
        cwd = next((e for e in (self.key_value(level, c) for level in call_levels(self.tk, c)) if e is not None), None)
        yield from self.shell_text(args[j].lit, args[j].line, cwd)

    def template_at(self, k):
        tk = self.tk
        parts, exprs = tk.toks[k][1]
        text = template_shell(parts, exprs)
        if not (GO_WORD.search(text) and SUB_WORD.search(text)):
            return
        cwd = None
        j = k + 1
        if tk.is_op(j, ".") and j + 2 < len(tk.toks) and tk.toks[j + 1][1] == "cwd" and tk.is_op(j + 2, "("):
            close = tk.match[j + 2]
            if close > j + 3:
                cwd = tk.source(j + 3, close)
        yield from self.shell_text(text, tk.toks[k][2], cwd)

    def shell_text(self, text, line, cwd):
        unit = ShellUnit(self.path, self.modules, self.code)
        cd = CdState("code", cwd, None) if cwd is not None else None
        unit.parse(lex_shell(text, line), Scope(cd, None, "top"))
        yield from unit.invocations()


# ---------------------------------------------------------------------------------------------
# Bazel


def string_expressions(tk):
    """(first token, end token, text, line) of each string, + concatenation and implicit
    concatenation included; a name it adds reads as ${name}, and an operand on a later line than
    the last is joined by a backslash-newline, so each command keeps its own line."""
    toks, out, k, n = tk.toks, [], 0, len(tk.toks)
    while k < n:
        if toks[k][0] != "str" or (k > 0 and (tk.is_op(k - 1, "+") or toks[k - 1][0] == "str")):
            k += 1
            continue
        first, parts, j, last = k, [], k, toks[k][2]
        while j < n:
            tok = toks[j]
            if tok[0] == "str":
                piece = tok[1] or ""
            elif tok[0] == "name":
                piece = "${" + tok[1] + "}"
                while tk.is_op(j + 1, ".") and j + 2 < n and toks[j + 2][0] == "name":
                    j += 2
                if tk.is_op(j + 1, "(") and tk.match[j + 1] >= 0:
                    j = tk.match[j + 1]
            else:
                break
            if parts and tok[2] > last:
                parts.append("\\\n")
            parts.append(piece)
            last = tok[2] + tk.text.count("\n", tok[3], tok[4])
            j += 1
            if tk.is_op(j, "+") and j + 1 < n and toks[j + 1][0] in ("str", "name"):
                j += 1
            elif j < n and toks[j][0] == "str":
                pass
            else:
                break
        out.append((first, j, "".join(parts), toks[first][2]))
        k = j
    return out


# The working directory of a repository-root-relative path: checkout.sh's --in, a workflow step's
# working-directory.
ROOT_CD = CdState("sh", "", "", explicit=False)


def bazel_target(tk, k):
    """The name of the Bazel target whose call holds token k (its name = "..." argument), else of
    the macro (def) it is written in; None where it has neither."""
    p = tk.parent[k]
    while p >= 0:
        if tk.is_op(p, "(") and p > 0 and tk.toks[p - 1][0] == "name":
            for a, b in tk.elements(p):
                toks = tk.toks[a:b]
                if len(toks) == 3 and toks[0][:2] == ("name", "name") and tk.is_op(a + 1, "=") and toks[2][0] == "str" and toks[2][1]:
                    return toks[2][1]
        p = tk.parent[p]
    for j in range(k, 0, -1):
        if tk.toks[j - 1][:2] == ("name", "def") and tk.toks[j][0] == "name":
            return tk.toks[j][1]
    return None


def bazel_invocations(path, text, modules):
    tk = Tokens(lex_python(text), text)
    unit = ShellUnit(path, modules)
    strings = {first: (end, value, line) for first, end, value, line in string_expressions(tk)}

    def list_args(c):
        args = []
        for a, b in tk.elements(c):
            s = strings.get(a)
            if s is not None and s[0] == b:
                args.append(Arg(s[1].replace("\\\n", "").replace("$$", "$"), s[1], s[2]))
            else:
                args.append(Arg(None, tk.source(a, b), tk.toks[a][2]))
        return args

    def in_dir(args):
        """The directory a with_tools_test's --in <dir> (checkout.sh) names, from the root."""
        for a, b in zip(args, args[1:]):
            if a.lit == "--in" and b.lit is not None:
                return cd_state(b.lit, ROOT_CD)
        return None

    def step_dir(c):
        """The directory, from the root, a step_test's directory = "<dir>" names, where the bracket
        at c is an argument of that step_test."""
        p = tk.parent[c]
        if not (tk.is_op(p, "(") and p > 0 and tk.toks[p - 1][:2] == ("name", "step_test")):
            return None
        for a, b in tk.elements(p):
            toks = tk.toks[a:b]
            if len(toks) == 3 and toks[0][:2] == ("name", "directory") and tk.is_op(a + 1, "=") and toks[2][0] == "str":
                return cd_state(toks[2][1], ROOT_CD) if toks[2][1] is not None else None
        return None

    for c in range(len(tk.toks)):
        if not tk.is_op(c, "["):
            continue
        args = list_args(c)
        values = [a.lit if a.lit is not None else a.text for a in args]
        found = go_invocation([a.lit or "" for a in args])
        if found is None:
            continue
        gi, cdir, si = found
        value = applied(unit.tag_values(values[gi:]), unit.goflags_values(values[:gi]))
        cd = in_dir(args[:gi])
        if cd is None:
            cd = step_dir(c)
        if cdir is not None:
            modules_found = unit.dir_modules(cd_state(cdir, cd), values[si + 1 :])
        elif cd is not None:
            modules_found = unit.dir_modules(cd, values[si + 1 :])
        else:
            modules_found = modules.location(path)
        modules_found = with_imports(values[si + 1 :], modules_found)
        key = untagged(values, gi)
        yield Found(args[gi].line, " ".join(values[gi:]), value, modules_found, key, bazel_target(tk, c))

    if os.path.basename(path) == "BUILD.bazel":
        yield from coverage_binaries(tk, path, modules)
        yield from vet_variants(tk, path, modules)

    for first, (end, value, line) in strings.items():
        shell = value.replace("$$", "$")
        if not (GO_WORD.search(shell) and SUB_WORD.search(shell)) or tk.toks[first][5]:
            continue
        p = tk.parent[first]
        in_list = tk.is_op(p, "[") and (tk.is_op(first - 1, "[,")) and (end == tk.match[p] or tk.is_op(end, ","))
        assigned = tk.is_op(first - 1, "=")
        if not (in_list or assigned):
            continue
        if assigned and first > 1 and tk.toks[first - 2][:2] == ("name", "doc"):
            continue
        cd = None
        if in_list:
            cd = in_dir([arg for (a, _), arg in zip(tk.elements(p), list_args(p)) if a < first])
            if cd is None:
                cd = step_dir(p)
        sub = ShellUnit(path, modules)
        sub.parse(lex_shell(shell, line), Scope(cd, None, "top"))
        target = bazel_target(tk, first)
        for f in sub.invocations():
            f.target = target
            yield f


def coverage_binaries(tk, path, modules):
    """The Found of each go_coverage_test_binary call of a BUILD.bazel file (bazel/go/coverage_binary.bzl),
    whose action runs go test -c in the file's package with -tags of its gotags list: a go test of
    the file's module whose -tags value is that list joined at commas, at the call's line, its text
    the call's target and its gotags. A call with no gotags passes no tags; a gotags value that is
    no literal list of strings reads as tags the check cannot read."""
    found = modules.location(path)
    for c in range(1, len(tk.toks)):
        if not (tk.is_op(c, "(") and tk.toks[c - 1][:2] == ("name", COVERAGE_RULE)):
            continue
        target = bazel_target(tk, c + 1) if c + 1 < len(tk.toks) else None
        call = f"{COVERAGE_RULE} {target}"
        line = tk.toks[c - 1][2]
        value, text = None, f"{call} gotags none"
        for a, b in tk.elements(c):
            if not (b - a > 2 and tk.toks[a][:2] == ("name", "gotags") and tk.is_op(a + 1, "=")):
                continue
            v = a + 2
            text = f"{call} gotags {tk.source(v, b)}"
            line = tk.toks[a][2]
            tags = []
            if tk.is_op(v, "[") and tk.match[v] == b - 1:
                for x, y in tk.elements(v):
                    arg = element_arg(tk, x, y)
                    if arg.lit is None:
                        tags = None
                        break
                    tags.append(arg.lit)
            else:
                tags = None
            if tags is None:
                value = TagValue(tk.source(v, b), False, None)
            elif tags:
                value = TagValue(",".join(tags), "testhooks" in tags, frozenset(tags))
        yield Found(line, text, value, found, (call, None), target)


def literal_strings(tk, v, b):
    """[(string, line)] of the list literal that spans tokens v to b, None where it is no list or
    an element is no single string literal."""
    if not (tk.is_op(v, "[") and tk.match[v] == b - 1):
        return None
    out = []
    for x, y in tk.elements(v):
        arg = element_arg(tk, x, y)
        if arg.lit is None:
            return None
        out.append((arg.lit, arg.line))
    return out


def assigned_list(tk, name):
    """[(string, line)] of the list literal a top-level `name = [...]` of the file assigns, None
    where it assigns no such list, or assigns the name more than once."""
    lists = []
    for k in range(len(tk.toks) - 2):
        if tk.toks[k][:2] == ("name", name) and tk.parent[k] < 0 and tk.toks[k + 1][:2] == ("op", "="):
            end = tk.match[k + 2] + 1 if tk.is_op(k + 2, "[") and tk.match[k + 2] >= 0 else k + 3
            lists.append(literal_strings(tk, k + 2, end))
    return lists[0] if len(lists) == 1 else None


def vet_variants(tk, path, modules):
    """The Found of each tag set of each go_vet call of a BUILD.bazel file (bazel/go/vet.bzl), whose
    test reads nogo's findings for its packages under each platform's tag sets: one go vet of the
    file's module for each set, whose -tags value is the set (an empty set passes none), at the
    set's line, its text go vet, the call's target, the platform and the set. A platform's sets are
    a list literal of strings, or a name the file assigns one such list; any other variants value
    reads as one vet whose tags the check cannot read."""
    found = modules.location(path)
    for c in range(1, len(tk.toks)):
        if not (tk.is_op(c, "(") and tk.toks[c - 1][:2] == ("name", VET_RULE)):
            continue
        if c > 1 and tk.toks[c - 2][:2] == ("name", "def"):
            continue
        target = bazel_target(tk, c + 1) if c + 1 < len(tk.toks) else None
        call = f"go vet {target}"
        for a, b in tk.elements(c):
            if not (b - a > 2 and tk.toks[a][:2] == ("name", "variants") and tk.is_op(a + 1, "=")):
                continue
            v = a + 2
            platforms = None
            if tk.is_op(v, "{") and tk.match[v] == b - 1:
                platforms = []
                for x, y in tk.elements(v):
                    sets = None
                    if y - x > 2 and tk.toks[x][0] == "str" and tk.toks[x][1] and tk.toks[x + 1][:2] == ("op", ":"):
                        sets = literal_strings(tk, x + 2, y)
                        if sets is None and y - x == 3 and tk.toks[x + 2][0] == "name":
                            sets = assigned_list(tk, tk.toks[x + 2][1])
                    if sets is None:
                        platforms = None
                        break
                    platforms.append((tk.toks[x][1], sets))
            if platforms is None:
                source = tk.source(v, b)
                yield Found(tk.toks[a][2], f"{call} variants {source}", TagValue(source, False, None), found, (call, None), target)
                continue
            for platform, sets in platforms:
                for tags, line in sets:
                    names = split_tags(tags)
                    value = TagValue(tags, "testhooks" in names, names) if names else None
                    yield Found(line, f'{call} {platform} "{tags}"', value, found, (f"{call} {platform}", None), target)


def missing_vet(found):
    """[the failure of a missing TESTHOOKS_VET] where a BUILD.bazel file holds a go vet of the Envoy
    module that a target runs and none of those targets is TESTHOOKS_VET, named at the first file
    that holds one; else []. Judging the vets that are there cannot see a target that is gone."""
    vets = [
        (path, f)
        for path, commands in found
        if os.path.basename(path) == "BUILD.bazel"
        for f in commands
        if f.target and ENVOY in f.modules and re.search(r"(?<![\w-])vet(?![\w-])", f.text)
    ]
    if not vets or any(f.target == TESTHOOKS_VET for _, f in vets):
        return []
    note = (
        f"go vet {TESTHOOKS_VET}: missing: no target of the Envoy module's go vet commands is it, "
        "and it vets the build each test of the module makes"
    )
    return [Failure(vets[0][0], 0, note=note)]


# ---------------------------------------------------------------------------------------------
# Workflows, package.json and the models manifest


def env_of(node):
    env = mapping_get(node, "env")
    if not isinstance(env, yaml.MappingNode):
        return []
    return [(k.value, v.value) for k, v in env.value if isinstance(k, yaml.ScalarNode) and isinstance(v, yaml.ScalarNode)]


def workflow_invocations(path, text, modules, action):
    loader = getattr(yaml, "CSafeLoader", yaml.SafeLoader)
    try:
        root = yaml.compose(text, Loader=loader)
    except yaml.YAMLError as e:
        raise Unreadable(f"it does not read as YAML ({str(e).splitlines()[0]})") from e

    def defaults(node, key):
        return scalar(mapping_get(mapping_get(mapping_get(node, "defaults"), "run"), key))

    if action:
        jobs = [(None, mapping_get(mapping_get(root, "runs"), "steps"))]
    else:
        jobs_node = mapping_get(root, "jobs")
        jobs = [(job, mapping_get(job, "steps")) for _, job in jobs_node.value] if isinstance(jobs_node, yaml.MappingNode) else []
    for job, steps in jobs:
        if not isinstance(steps, yaml.SequenceNode):
            continue
        for step in steps.value:
            run = mapping_get(step, "run")
            if not isinstance(run, yaml.ScalarNode):
                continue
            shell = scalar(mapping_get(step, "shell")) or (job is not None and defaults(job, "shell")) or defaults(root, "shell")
            if shell and not re.match(r"(?:ba|da)?sh\b", shell):
                continue
            wd = (
                scalar(mapping_get(step, "working-directory"))
                or (job is not None and defaults(job, "working-directory"))
                or defaults(root, "working-directory")
            )
            unit = ShellUnit(path, modules)
            for node in (root, job, step):
                for name, value in env_of(node) if node is not None else ():
                    unit.assigns[name].append(Assign([value], value, False, False))
            cd = cd_state(wd, ROOT_CD) if wd else ROOT_CD
            line = run.start_mark.line + (2 if run.style in ("|", ">") else 1)
            unit.parse(lex_shell(run.value, line), Scope(cd, None, "top"))
            yield from unit.invocations()


def package_invocations(path, text, modules):
    try:
        data = json.loads(text)
    except ValueError as e:
        raise Unreadable(f"it does not read as JSON ({e})") from e
    scripts = data.get("scripts") if isinstance(data, dict) else None
    if not isinstance(scripts, dict):
        return
    base = os.path.dirname(path)
    at = max(text.find('"scripts"'), 0)
    for name, value in scripts.items():
        if not isinstance(value, str):
            continue
        m = re.compile(re.escape(json.dumps(name)) + r"\s*:").search(text, at)
        line = text.count("\n", 0, m.start()) + 1 if m else 1
        unit = ShellUnit(path, modules)
        unit.parse(lex_shell(value, line), Scope(CdState("sh", base, base), None, "top"))
        yield from unit.invocations()


def models_invocations(path, text, modules):
    """The go_tests entries of the models manifest, each read as the command tools/models' runner
    runs it (runner/go.go's goTestCommand): go test -trimpath -count=1 with the entry's tags, of its
    package in its module; each at the line of the entry's name."""
    try:
        data = json.loads(text)
    except ValueError as e:
        raise Unreadable(f"it does not read as JSON ({e})") from e
    found, cursor = [], 0
    for model in data.get("models", []) if isinstance(data, dict) else []:
        entries = model.get("go_tests") if isinstance(model, dict) else None
        if not entries:
            continue
        start = re.compile(r'"go_tests"\s*:\s*\[').search(text, cursor)
        cursor = start.end() if start else cursor
        for entry in entries:
            m = re.compile(r'"name"\s*:\s*' + re.escape(json.dumps(entry.get("name", "")))).search(text, cursor)
            line = text.count("\n", 0, m.start()) + 1 if m else 1
            cursor = m.end() if m else cursor
            tags = [t for t in entry.get("tags") or [] if isinstance(t, str)]
            words = "go test -trimpath -count=1".split() + (["-tags", ",".join(tags)] if tags else [])
            words += [entry.get("package", "")] + (["-run", entry["run"]] if entry.get("run") else [])
            module = modules.of_path(entry.get("module", ""))
            value = TagValue(",".join(tags), "testhooks" in tags, frozenset(tags)) if tags else None
            found.append(Found(line, " ".join(words), value, {module} if module else set(), untagged(words, 0)))
    return found


# ---------------------------------------------------------------------------------------------
# The check


def kind_of(path):
    base = path.rsplit("/", 1)[-1]
    if path == MODELS_MANIFEST:
        return "models"
    if base.endswith((".sh", ".bash")):
        return "sh"
    if re.fullmatch(r"\.github/workflows/[^/]+\.ya?ml", path):
        return "workflow"
    if re.fullmatch(r"\.github/actions/.+/action\.ya?ml", path):
        return "action"
    if base == "package.json":
        return "package"
    if base.endswith((".ts", ".tsx", ".js", ".mjs", ".cjs")):
        return "js"
    if base.endswith(".go"):
        return "go"
    if base.endswith(".py"):
        return "py"
    if base == "BUILD.bazel" or base.endswith(".bzl"):
        return "bazel"
    return None


def invocations_of(path, kind, text, modules):
    """The Found of each go test or vet of one file."""
    if kind == "models":
        return models_invocations(path, text, modules)
    bazel_rule = kind == "bazel" and (COVERAGE_RULE in text or VET_RULE + "(" in text)
    if not (GO_WORD.search(text) and SUB_WORD.search(text)) and not bazel_rule:
        return []
    if kind == "sh":
        unit = ShellUnit(path, modules, self_dir=os.path.dirname(path))
        unit.parse(lex_shell(text), Scope(None, None, "top"))
        return list(unit.invocations())
    if kind in ("workflow", "action"):
        return list(workflow_invocations(path, text, modules, kind == "action"))
    if kind == "package":
        return list(package_invocations(path, text, modules))
    if kind == "bazel":
        return list(bazel_invocations(path, text, modules))
    if not CODE_SITE.search(text):
        return []
    return list(CodeReader(path, text, kind, modules).invocations())


def tracked_files(root):
    try:
        top = subprocess.run(
            ["git", "-C", root, "rev-parse", "--show-toplevel"], capture_output=True, text=True, check=True
        ).stdout.strip()
    except (OSError, subprocess.CalledProcessError):
        top = None
    if top and os.path.realpath(top) == os.path.realpath(root):
        out = subprocess.run(["git", "-C", root, "ls-files", "-z"], capture_output=True, check=True).stdout
        return sorted(p for p in out.decode("utf-8", "surrogateescape").split("\0") if p)
    return sorted(os.path.relpath(p, root) for p in walk(Path(root)))


def file_kind(path, first_line):
    """The kind of a file, by its path, else sh where its first line, which first_line() reads
    only then, opens with a bash or sh shebang."""
    kind = kind_of(path)
    if kind is not None:
        return kind
    return "sh" if SHEBANG.match(first_line()[:256]) else None


def disk_first_line(root, path):
    try:
        with open(os.path.join(root, path), "rb") as f:
            return f.readline(256)
    except OSError:
        return b""


def read_text(root, path):
    with open(os.path.join(root, path), encoding="utf-8", errors="replace") as f:
        return f.read()


class Failure:
    """A failing command, or, where note is set, a file or an exception the check cannot accept."""

    __slots__ = ("path", "line", "text", "tags", "reason", "note", "target")

    def __init__(self, path, line, text="", tags=(), reason="", note=None, target=None):
        self.path, self.line, self.text, self.tags, self.reason, self.note = path, line, text, tags, reason, note
        self.target = target

    def __str__(self):
        if self.note is not None:
            return f"FAIL {self.path}:{self.line}: {self.note}"
        tags = collapse(" ".join(self.tags)) if self.tags else "none"
        return f"FAIL {self.path}:{self.line}: {cut(self.text)}: tags {tags}: {self.reason}"


def judge(path, found):
    """The failures among one file's invocations, and (commands, envoy commands)."""
    failures, envoy = [], 0
    for f in found:
        if ENVOY in f.modules:
            envoy += 1
            if not f.holds:
                failures.append(Failure(path, f.line, f.text, f.tags, "lacks testhooks", target=f.target))
        elif not f.modules and not f.holds:
            failures.append(Failure(path, f.line, f.text, f.tags, "module unknown", target=f.target))
    return failures, len(found), envoy


class ExceptionEntry:
    """One line of the exceptions file: the path, the command it excuses (its text exactly as the
    check prints it before the cut; in a BUILD.bazel or .bzl file, the name of the target or macro
    that holds it) and the count of failing commands it excuses. Its reason column, which must not
    be empty, is for the reader."""

    __slots__ = ("line", "path", "match", "count", "used")

    def __init__(self, line, path, match, count):
        self.line, self.path, self.match, self.count = line, path, match, count
        self.used = 0

    def excuses(self, failure):
        if failure.path != self.path:
            return False
        return (failure.target if failure.target is not None else failure.text) == self.match


def load_exceptions(root):
    """(exceptions, failures of malformed lines) of the root's exceptions file."""
    path = os.path.join(root, EXCEPTIONS_PATH)
    if not os.path.exists(path):
        return [], []
    entries, malformed = [], []
    with open(path, encoding="utf-8") as f:
        for n, raw in enumerate(f, 1):
            line = raw.rstrip("\n")
            if not line.strip() or line.startswith("#"):
                continue
            parts = line.split("\t")
            if len(parts) != 4 or not all(p.strip() for p in parts) or not parts[2].isdigit() or int(parts[2]) < 1:
                note = "malformed exception: wants <path><TAB><command, or Bazel target><TAB><count><TAB><reason>"
                malformed.append(Failure(EXCEPTIONS_PATH, n, note=note))
                continue
            entries.append(ExceptionEntry(n, parts[0], parts[1], int(parts[2])))
    return entries, malformed


def read_tree(root, files, modules):
    """[(path, its commands)] of each file of the tree that holds a command, and the failures of
    the files it cannot read."""
    found, failures = [], []
    for path in files:
        if SKIP.search(path):
            continue
        kind = file_kind(path, lambda: disk_first_line(root, path))
        if kind is None:
            continue
        try:
            text = read_text(root, path)
        except (IsADirectoryError, FileNotFoundError):
            continue
        try:
            commands = invocations_of(path, kind, text, modules)
        except Unreadable as e:
            failures.append(Failure(path, 0, note=f"unreadable: {e}"))
            continue
        if commands:
            found.append((path, commands))
    return found, failures


def evaluate(found, exceptions):
    """(the failures, the commands read, the envoy commands) of the commands read_tree found, the
    exceptions applied: each failure the first exception that excuses it excuses, an exception
    that excuses none is stale, and one that excuses another number than its count fails."""
    failures, commands, envoy = [], 0, 0
    for path, file_found in found:
        file_failures, n, e = judge(path, file_found)
        commands += n
        envoy += e
        for failure in file_failures:
            excuse = next((x for x in exceptions if x.excuses(failure)), None)
            if excuse is not None:
                excuse.used += 1
            else:
                failures.append(failure)
    for x in exceptions:
        if not x.used:
            failures.append(Failure(EXCEPTIONS_PATH, x.line, note=f"stale exception: {x.path} {x.match}: it excuses no failing command"))
        elif x.used != x.count:
            note = f"exception {x.path} {x.match} excuses {x.used} failing commands, and its count is {x.count}"
            failures.append(Failure(EXCEPTIONS_PATH, x.line, note=note))
    return failures, commands, envoy


def check(root, files, modules):
    exceptions, malformed = load_exceptions(root)
    found, unreadable = read_tree(root, files, modules)
    failures, commands, envoy = evaluate(found, exceptions)
    failures = malformed + unreadable + failures + missing_vet(found)
    used = sum(1 for x in exceptions if x.used)
    for failure in failures:
        print(failure)
    print(
        f"envoy_test_tags: {commands} commands read, {envoy} envoy commands, "
        f"{used} of {len(exceptions)} exceptions used, {len(failures)} failures"
    )
    return not failures


def git_out(root, *args, stdin=None):
    return subprocess.run(["git", "-C", root, *args], input=stdin, capture_output=True, check=True).stdout


def base_texts(root, commit, paths):
    """{path: its text at the commit, None where the commit holds no such file}, in one batch."""
    data = git_out(root, "cat-file", "--batch", stdin="".join(f"{commit}:{p}\n" for p in paths).encode())
    texts, i = {}, 0
    for path in paths:
        j = data.index(b"\n", i)
        header = data[i:j].decode("utf-8", "replace")
        i = j + 1
        if header.endswith((" missing", " ambiguous")):
            texts[path] = None
            continue
        _, kind, size = header.rsplit(" ", 2)
        texts[path] = data[i : i + int(size)].decode("utf-8", "replace") if kind == "blob" else None
        i += int(size) + 1
    return texts


def keeps(base, head):
    """Whether a command in the tree holds every tag the same command at REV has, testhooks aside."""
    return base.tagset is not None and head.tagset is not None and not base.tagset - {"testhooks"} - head.tagset


def pair_commands(bases, heads):
    """[(command at REV, command in the tree)] of the commands of one key, each list in line order:
    as many pairs as can keep all their tags (a maximum bipartite matching, found by augmenting
    paths), then those left in order of their lines."""
    match = {}

    def augment(b, seen):
        for h, head in enumerate(heads):
            if h not in seen and keeps(bases[b], head):
                seen.add(h)
                if h not in match or augment(match[h], seen):
                    match[h] = b
                    return True
        return False

    for b in range(len(bases)):
        augment(b, set())
    rest = [base for b, base in enumerate(bases) if b not in match.values()]
    free = [head for h, head in enumerate(heads) if h not in match]
    return [(bases[b], heads[h]) for h, b in match.items()] + list(zip(rest, free))


def compare(root, rev, files, modules):
    """--base: each command the check holds to testhooks (its module envoy or unknown) paired with
    the same command at rev, failing where it lost a tag it had there."""
    try:
        top = git_out(root, "rev-parse", "--show-toplevel").decode().strip()
        commit = git_out(root, "rev-parse", "--verify", "--end-of-options", rev + "^{commit}").decode().strip()
        short = git_out(root, "rev-parse", "--short", commit).decode().strip()
        listing = git_out(root, "ls-tree", "-r", "-z", "--name-only", "--full-tree", commit)
    except (OSError, subprocess.CalledProcessError):
        print(f"envoy_test_tags.py: git cannot read --base {rev} in {root}", file=sys.stderr)
        return 2
    if os.path.realpath(top) != os.path.realpath(root):
        print(f"envoy_test_tags.py: --base reads the history of a git checkout's root, and {root} is not one", file=sys.stderr)
        return 2
    base_files = listing.decode("utf-8", "surrogateescape").split("\0")
    base_modules = Modules(os.path.dirname(p) for p in base_files if p.endswith("/go.mod"))
    found, failures = read_tree(root, files, modules)
    heads = {}
    for path, commands in found:
        held = [f for f in commands if ENVOY in f.modules or not f.modules]
        if held:
            heads[path] = held
    texts = base_texts(root, commit, sorted(heads)) if heads else {}
    pairs = base_unread = head_unread = 0
    for path, head in sorted(heads.items()):
        text = texts.get(path)
        kind = file_kind(path, lambda: text.split("\n", 1)[0].encode()) if text is not None else None
        base = []
        if kind is not None:
            try:
                base = invocations_of(path, kind, text, base_modules)
            except Unreadable:
                base = []
        bases, by_key = defaultdict(list), defaultdict(list)
        for b in sorted(base, key=lambda f: f.line):
            bases[b.key].append(b)
        for h in sorted(head, key=lambda f: f.line):
            by_key[h.key].append(h)
        matched = [pair for key, hs in by_key.items() for pair in pair_commands(bases.get(key, []), hs)]
        for b, h in sorted(matched, key=lambda pair: pair[1].line):
            pairs += 1
            if b.tagset is None:
                base_unread += 1
            elif h.tagset is None:
                head_unread += 1
            else:
                lost = sorted(b.tagset - {"testhooks"} - h.tagset)
                if lost:
                    was = ",".join(sorted(b.tagset)) or "none"
                    failures.append(Failure(path, h.line, note=f"{cut(h.text)}: lost {','.join(lost)} (at {short}: {was})"))
    for failure in failures:
        print(failure)
    print(
        f"envoy_test_tags --base {short}: {pairs} pairs compared, {base_unread} whose tags at {short} it could "
        f"not read, {head_unread} whose tags in the tree it could not read, {len(failures)} failures"
    )
    return 1 if failures else 0


def main(argv):
    parser = argparse.ArgumentParser(
        prog="envoy_test_tags.py",
        description="Fails on each go test or go vet of the Envoy module whose tags lack testhooks.",
    )
    parser.add_argument("--root", help="the tree to read (default: the working directory)")
    parser.add_argument("--base", metavar="REV", help="compare each envoy command's tags with the same command at REV")
    args = parser.parse_args(argv)
    root = args.root if args.root is not None else os.getcwd()
    if not os.path.isdir(root):
        print(f"envoy_test_tags.py: --root {root} is no directory", file=sys.stderr)
        return 2
    files = tracked_files(root)
    modules = Modules(os.path.dirname(p) for p in files if p.endswith("/go.mod"))
    if args.base is not None:
        return compare(root, args.base, files, modules)
    return 0 if check(root, files, modules) else 1


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
