#!/usr/bin/env python3
"""envoy_test_tags.py [--root DIR] [--controls | --base REV]: fails on each go test or go vet of
the Envoy module whose tags lack testhooks.

The Envoy module (packages/envoy, not packages/envoy/infra and not packages/daemon, which are
modules of their own and keep their own tags) builds its test hooks only under the Go build tag
testhooks, and Bazel builds every test of the module with it. So each invocation of the go tool's
test or vet (test -c included) whose working module is packages/envoy passes testhooks beside
each tag of its own, and a command run by hand, by a script or by CI tests the build Bazel tests.

Run from the repository root. With no option it checks the tree. --root DIR reads that tree
instead; --controls holds the check to naming each of its controls; --base REV runs the comparison
below. CI runs the check alone (//.github/scripts:envoy_test_tags, in the checkout, since it asks
git for the tracked files); the controls run in its harness over fixture copies of their files.

The files are the tracked files (git ls-files, or a walk where the root is no git checkout), less
CHANGELOG.md, .changes/, docs/plans/, docs/solutions/, docs/superpowers/, pinned/, node_modules/
and *.md and *.txt (prose, which a separate sweep reads). It reads:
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
            command) read as argv, and each string, + concatenation included, that a list holds or
            an = assigns, read as a shell line ($$ is Bazel's $).

Shell is tokenized as bash does for this purpose: quotes (a quoted string is one word), backslash
escapes and backslash-newline, # comments at a word start, $(...), backticks and <(...) read as
nested commands, name=(...) arrays, and ; && || | & ( ) { } and case's ;; and ) splitting
commands. A heredoc body is skipped, but where a bash or sh with no script operand reads it as its
script, and `bash -c '<text>'` and `sh -c` read <text>, as shell. An invocation is a simple command
whose words hold go (or a path ending in /go), then an optional -C <dir>, then test or vet,
anywhere in its words, so `env GOWORK=off go test` and `timeout 600 go vet` count; a word that
expands a variable whose assignment ends in the go binary ("${go_cmd[@]}" of go_cmd=(env GOWORK=off
go)) counts as that assignment's words.

Its tags are what its -tags X, -tags=X (and --tags) and a GOFLAGS=...-tags=X... word on the same
command name, read up to -args or --, whose words are the test binary's; for argv forms, the
"-tags", X pair and "-tags=X", where testcheckout.Tags, which is testhooks in the tagged build,
holds testhooks. A -tags value that names a variable holds testhooks where an assignment of the
variable shows it (tags=odatrace,testhooks; -tags "$tags"). A word that is a variable holds it where
an assignment of the variable passes a -tags flag that holds it: in its words (flags=(-tags "$tags"
-race)), through a shell function of the file whose commands pass one (mapfile -t line_tags <
<(module_tags "$dir")), or through another such variable; a word that merely holds the text
testhooks (bin=$work/testhooks.test) passes no tag. An append (+=) under a guard (an if, while or
case condition, or the command before && or ||) that does not name the Envoy module may not run,
so what it appends does not count; a plain assignment under a guard counts. A name=(go test ...)
array also takes the tags of its other assignments. A go command in a shell function that takes
its tags from its calls ("$@") and lacks testhooks itself is read once for each call, at the
call's line with the call's tags, where some call passes the function a -tags flag; where none
does, at its own line.

Its working module, from the literal paths the command names:
  1. go -C <dir>;
  2. for a name=(go test ...) array, the cd of the commands that run "${name[@]}";
  3. a cd or pushd earlier in the same command list, subshell or brace group, a workflow step's
     working-directory, package.json's own directory, a with_tools_test's --in <dir>;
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
name (./packages/envoy/..., github.com/sjawhar/envoy/...), else unknown.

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
other argv built at run time, shell lines in JS, Go or Python string data that no bash -c argv
holds, Dockerfiles, .bazelrc, JSON other than package.json and the models manifest, a GOFLAGS
exported by an earlier command or a job's env, and prose (*.md, *.txt, comments).

--base REV compares the tree with REV, a revision of the root's git history, in place of the check.
CI does not run it: a later change that drops a tag on purpose would fail it, and a CI checkout's
depth decides which REV it can read. It reads the same files as they stand at REV (in one git
cat-file batch; a file REV does not hold, or that does not parse, has no command there) with the
same parser and the module rules of REV's go.mod directories, and pairs each envoy command of the
tree with the same command at REV. A command's key is its path and its words with its tags taken
out (-tags X and --tags X, a -tags=X word, a GOFLAGS -tags=X part, the argv "-tags", X pair and a
"-tags=X" element), its whitespace collapsed. Where a key occurs more than once in a file, its
commands pair in order of their lines, the first in the tree with the first at REV, and a command
left over has no pair. A pair fails where its tags at REV, less testhooks, are not all among its
tags in the tree: FAIL <path>:<line>: <the command>: lost <tag,...> (at <REV short>: <its tags at
REV>). Tags read as their -tags values, split at commas, with testcheckout.Tags as testhooks and a
variable read where the file assigns it exactly one literal value; a pair whose tags at REV, or in
the tree, it cannot read is counted, not failed. A command with no pair passes. Its summary line
counts the pairs compared, those whose tags at REV it could not read, those whose tags in the tree
it could not read, and the failures. Exit 1 on a failure, 2 on a usage error or a REV git cannot
read.

Output: one line per failure, FAIL <path>:<line>: <the command, cut to 160 characters>: tags
<found or none>: <lacks testhooks | module unknown>, and a summary line of the commands read, the
envoy commands, the exceptions used and the failures. The controls revert, in memory, five fixes
of the tree, and read the tree as the check does with its exceptions; each must fail naming its
file at the reverted text. Exit 1 on any failure, 2 on a usage error.
"""

import argparse
import ast
import io
import json
import os
import re
import subprocess
import sys
import tokenize
from collections import defaultdict, deque
from pathlib import Path

import yaml
from workflow_paths import mapping_get, scalar, walk

ENVOY = "packages/envoy"
ENVOY_IMPORT = "github.com/sjawhar/envoy"
FIXED_MODULES = ("packages/envoy", "packages/envoy/infra", "packages/daemon")
NO_MODULE = ""
EXCEPTIONS_PATH = ".github/scripts/envoy-test-tags-exceptions.txt"
MODELS_MANIFEST = "tests/models/manifest.json"

# (path, fixed text, reverted text): five fixes of the tree, one of each form a text search
# misses: a TypeScript spawn, a TypeScript argv Biome wraps across lines, a tag array a helper
# fills, a wrapper function whose body passes the tag, and a call that passes a wrapper its tags.
CONTROLS = (
    (
        "packages/proof-editor/scripts/parity-fuzz.ts",
        '["go", "test", "-c", "-tags", "testhooks", "-o", binary, "."]',
        '["go", "test", "-c", "-o", binary, "."]',
    ),
    (
        "scripts/dispatch/display-read-census.ts",
        '"go",\n          "test",\n          "-tags",\n          "testhooks",\n          GO_PACKAGE,\n'
        '          "-run",\n          "^TestDifferentialDump$",',
        '"go",\n          "test",\n          GO_PACKAGE,\n          "-run",\n          "^TestDifferentialDump$",',
    ),
    (
        "scripts/red-at-base.sh",
        'run_in "$wt" env GOWORK=off GOPROXY=off go -C "${wt}/${dir}" test -json -count=1 '
        '"${line_tags[@]}" -run "$test" .',
        'run_in "$wt" env GOWORK=off GOPROXY=off go -C "${wt}/${dir}" test -json -count=1 '
        '-run "$test" .',
    ),
    (
        "scripts/e2e/dispatch-github-verified.sh",
        'go test -tags testhooks "$@"',
        'go test "$@"',
    ),
    (
        "scripts/red-at-base.sh",
        'check_base_package "$dir" "${line_tags[@]}"',
        'check_base_package "$dir"',
    ),
)

SKIP = re.compile(
    r"(?:^|/)(?:\.changes|pinned|node_modules)/|^docs/(?:plans|solutions|superpowers)/|\.(?:md|txt)$"
)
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
ASSIGN_RAW = re.compile(r"[A-Za-z_][A-Za-z0-9_]*(?:\[[^\]]*\])?\+?=")
TAGS_EQ = re.compile(r"--?tags=(.*)", re.S)
GOFLAGS_TAGS = re.compile(r"--?tags[= ](\S+)")
GOFLAGS_PART = re.compile(r"\s*--?tags[= ][^\s\"']+")
CODE_LIT = re.compile(r'"((?:[^"\\\n]|\\.)*)"|\'((?:[^\'\\\n]|\\.)*)\'|`([^`]*)`')
CODE_NAME = re.compile(r"(?<![\w$.])([A-Za-z_$][\w$]*)(?![\w$])(?!\s*\()")
# A word that is one variable's expansion, as a command word: $name, ${name}, ${name[@]}.
WHOLE_VAR = re.compile(r"\$\{?([A-Za-z_][A-Za-z0-9_]*)(?:\[[@*]\])?\}?")
# The words after which go's arguments are the test binary's, not go's.
ARGS_END = ("-args", "--")
KEYWORDS = {"if", "then", "else", "elif", "fi", "do", "done", "while", "until", "!", "time", "coproc"}
NOT_CALLS = {"export", "declare", "typeset", "unset", "readonly", "local", "type", "which", "hash", "command"}
REDIRECTS = {"<", ">", ">>", "<<", "<<-", "<<<", "<&", ">&", "<>", ">|", "&>", "&>>"}
OPS = ("<<<", "<<-", ";;&", "&>>", "&&", "||", ";;", ";&", "|&", "<<", ">>", "<&", ">&", "<>", ">|",
       "&>", ";", "&", "|", "<", ">")


class Unreadable(Exception):
    pass


def collapse(text):
    return re.sub(r"\s+", " ", text.replace("\\\n", "")).strip()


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


class Word:
    __slots__ = ("raw", "value", "line", "quoted", "subs", "array", "fd", "heredoc")

    def __init__(self, raw, value, line, quoted, subs, array=None):
        self.raw, self.value, self.line, self.quoted = raw, value, line, quoted
        self.subs, self.array, self.fd, self.heredoc = subs, array, False, None


SH_PLAIN = re.compile(r"[^\s;&|()<>\\'\"`$]+")
DQ_PLAIN = re.compile(r'[^"\\$`]+')


class ShellLexer:
    """Words and operators of a shell text; nested command texts are lexed into the word."""

    def __init__(self, text, pos=0, line=1):
        self.t, self.i, self.line = text, pos, line
        self.heredocs = []
        self.want_delim = None

    def run(self, close=False):
        t, n, out, depth, at_start = self.t, len(self.t), [], 0, True
        while self.i < n:
            c = t[self.i]
            if c in " \t\r\f\v":
                self.i += 1
                continue
            if c == "\\" and t.startswith("\\\n", self.i):
                self.i += 2
                self.line += 1
                continue
            if c == "\n":
                out.append(("nl", None, self.line))
                self.i += 1
                self.line += 1
                if self.heredocs:
                    self.skip_heredocs()
                at_start = True
                continue
            if c == "#":
                j = t.find("\n", self.i)
                self.i = n if j < 0 else j
                continue
            if c == ")":
                self.i += 1
                if close and depth == 0:
                    return out
                depth = max(depth - 1, 0)
                out.append(("op", ")", self.line))
                at_start = False
                continue
            if c == "(":
                if at_start and t.startswith("((", self.i):
                    j = self.match_parens(self.i)
                    self.line += t.count("\n", self.i, j)
                    self.i = j
                    continue
                depth += 1
                self.i += 1
                out.append(("op", "(", self.line))
                at_start = True
                continue
            if c in "<>" and t.startswith("(", self.i + 1):
                start, line = self.i, self.line
                sub = ShellLexer(t, self.i + 2, self.line)
                toks = sub.run(close=True)
                self.i, self.line = sub.i, sub.line
                self.word_done(Word(t[start:self.i], t[start:self.i], line, False, [toks]), out)
                at_start = False
                continue
            if c in ";&|<>":
                op = next(o for o in OPS if t.startswith(o, self.i))
                out.append(("op", op, self.line))
                self.i += len(op)
                if op in ("<<", "<<-"):
                    self.want_delim = op == "<<-"
                at_start = op not in REDIRECTS
                continue
            w = self.read_word()
            self.word_done(w, out)
            at_start = not w.quoted and w.value in ("if", "then", "else", "elif", "do", "while", "until", "!", "{")
        return out

    def word_done(self, w, out):
        if self.want_delim is not None:
            self.heredocs.append((w, self.want_delim))
            self.want_delim = None
        if not w.fd:
            out.append(("w", w, w.line))

    def skip_heredocs(self):
        """Steps past each pending heredoc's body, and keeps the body and its first line on its
        delimiter word, for a command that hands the body to a shell."""
        t, n = self.t, len(self.t)
        for word, strip in self.heredocs:
            start, start_line = self.i, self.line
            i, line = start, start_line
            while i < n:
                j = t.find("\n", i)
                end = n if j < 0 else j
                body = t[i:end]
                if strip:
                    body = body.lstrip("\t")
                if body.rstrip("\r") == word.value:
                    word.heredoc = (t[start:i], start_line)
                    self.i, self.line = (n if j < 0 else end + 1), line + 1
                    break
                if j < 0:
                    break
                i, line = j + 1, line + 1
        self.heredocs = []

    def match_parens(self, i):
        t, depth = self.t, 0
        for j in range(i, len(t)):
            if t[j] == "(":
                depth += 1
            elif t[j] == ")":
                depth -= 1
                if depth == 0:
                    return j + 1
        return len(t)

    def match_brace(self, i):
        t, n, depth, j = self.t, len(self.t), 0, i
        while j < n:
            ch = t[j]
            if ch == "\\":
                j += 2
                continue
            if ch in "'\"":
                k = j + 1
                while k < n and t[k] != ch:
                    k += 2 if t[k] == "\\" and ch == '"' else 1
                j = k + 1
                continue
            if ch == "{":
                depth += 1
            elif ch == "}":
                depth -= 1
                if depth == 0:
                    return j + 1
            j += 1
        return n

    def read_word(self):
        t, n = self.t, len(self.t)
        start, line = self.i, self.line
        parts, subs, quoted, array = [], [], False, None
        while self.i < n:
            c = t[self.i]
            if c in " \t\r\f\v\n;&|<>)":
                break
            if c == "(":
                if not quoted and ASSIGN_RAW.fullmatch(t, start, self.i):
                    array = self.read_array()
                break
            if c == "\\":
                if t.startswith("\\\n", self.i):
                    self.i += 2
                    self.line += 1
                    continue
                parts.append(t[self.i + 1 : self.i + 2])
                self.i += 2
                quoted = True
                continue
            if c == "'":
                j = t.find("'", self.i + 1)
                j = n if j < 0 else j
                seg = t[self.i + 1 : j]
                parts.append(seg)
                self.line += seg.count("\n")
                self.i = j + 1
                quoted = True
                continue
            if c == '"':
                self.read_dquote(parts, subs)
                quoted = True
                continue
            if c == "`":
                self.read_backtick(parts, subs)
                continue
            if c == "$":
                quoted |= self.read_dollar(parts, subs)
                continue
            m = SH_PLAIN.match(t, self.i)
            parts.append(m.group())
            self.i = m.end()
        w = Word(t[start : self.i], "".join(parts), line, quoted, subs, array)
        if not quoted and w.value.isdigit() and self.i < n and t[self.i] in "<>":
            w.fd = True
        return w

    def read_array(self):
        t, n = self.t, len(self.t)
        self.i += 1
        words = []
        while self.i < n:
            c = t[self.i]
            if c in " \t\r\f\v":
                self.i += 1
            elif c == "\n":
                self.i += 1
                self.line += 1
            elif c == "\\" and t.startswith("\\\n", self.i):
                self.i += 2
                self.line += 1
            elif c == "#":
                j = t.find("\n", self.i)
                self.i = n if j < 0 else j
            elif c == ")":
                self.i += 1
                return words
            elif c in ";&|<>(":
                self.i += 1
            else:
                words.append(self.read_word())
        return words

    def read_dollar(self, parts, subs):
        t, n, i = self.t, len(self.t), self.i
        nxt = t[i + 1 : i + 2]
        if nxt == "'":
            j = i + 2
            while j < n and t[j] != "'":
                j += 2 if t[j] == "\\" else 1
            seg = t[i + 2 : j]
            parts.append(seg)
            self.line += seg.count("\n")
            self.i = j + 1
            return True
        if nxt == '"':
            self.i += 1
            self.read_dquote(parts, subs)
            return True
        if nxt == "(":
            if t.startswith("$((", i):
                j = self.match_parens(i + 1)
            else:
                sub = ShellLexer(t, i + 2, self.line)
                subs.append(sub.run(close=True))
                j = sub.i
            seg = t[i:j]
            parts.append(seg)
            self.line += seg.count("\n")
            self.i = j
            return False
        if nxt == "{":
            j = self.match_brace(i + 1)
            seg = t[i:j]
            parts.append(seg)
            self.line += seg.count("\n")
            self.i = j
            return False
        parts.append("$")
        self.i += 1
        return False

    def read_dquote(self, parts, subs):
        t, n = self.t, len(self.t)
        self.i += 1
        while self.i < n:
            c = t[self.i]
            if c == '"':
                self.i += 1
                return
            if c == "\\":
                nx = t[self.i + 1 : self.i + 2]
                if nx == "\n":
                    self.i += 2
                    self.line += 1
                elif nx and nx in '$`"\\':
                    parts.append(nx)
                    self.i += 2
                else:
                    parts.append("\\")
                    self.i += 1
                continue
            if c == "$":
                if t.startswith("$'", self.i) or t.startswith('$"', self.i):
                    parts.append("$")
                    self.i += 1
                else:
                    self.read_dollar(parts, subs)
                continue
            if c == "`":
                self.read_backtick(parts, subs)
                continue
            m = DQ_PLAIN.match(t, self.i)
            seg = m.group()
            parts.append(seg)
            self.line += seg.count("\n")
            self.i = m.end()

    def read_backtick(self, parts, subs):
        t, n = self.t, len(self.t)
        j = self.i + 1
        while j < n and t[j] != "`":
            j += 2 if t[j] == "\\" else 1
        raw = t[self.i + 1 : j]
        subs.append(ShellLexer(re.sub(r"\\([\\`$])", r"\1", raw), 0, self.line).run())
        parts.append(t[self.i : j + 1])
        self.line += raw.count("\n")
        self.i = j + 1


def lex_shell(text, line=1):
    return ShellLexer(text, 0, line).run()


class Scope:
    __slots__ = ("cd", "func", "kind")

    def __init__(self, cd, func, kind):
        self.cd, self.func, self.kind = cd, func, kind


class Cmd:
    __slots__ = ("words", "line", "func", "cd", "redirs", "guard", "array_of")

    def __init__(self, words, line, func, cd, redirs, guard, array_of=None):
        self.words, self.line, self.func, self.cd = words, line, func, cd
        self.redirs, self.guard, self.array_of = redirs, guard, array_of


class Assign:
    """One assignment of a shell variable: its words (None where a command such as mapfile or
    read fills it), its text, whether it appends (+=), and the guard it runs under (the text of
    the if, while or case condition or the && or || command before it), None where it has none."""

    __slots__ = ("values", "raw", "append", "guard")

    def __init__(self, values, raw, append, guard):
        self.values, self.raw, self.append, self.guard = values, raw, append, guard

    def counts(self):
        """An append under a guard that does not name the Envoy module may not run, so what it
        adds is not read as reaching the command."""
        return not (self.append and self.guard and not names_envoy(self.guard))


def names_envoy(text):
    return "envoy" in text.lower() and "envoy/infra" not in text


def command_index(words):
    i = 0
    while i < len(words) and ASSIGN_RAW.match(words[i].raw):
        i += 1
    return i


def reads_stdin(values):
    """Whether a shell given these words after its name reads its script from standard input:
    options alone, no script operand and no -c."""
    j = 0
    while j < len(values):
        v = values[j]
        if v in ("-o", "+o"):
            j += 2
        elif v.startswith("-") and len(v) > 1 and (v.startswith("--") or "c" not in v[1:]):
            j += 1
        else:
            return False
    return True


class ShellUnit:
    """One shell text (a file, a workflow step, a script value, a string) with what the reading
    of it needs: its commands, its assignments, its functions' commands; and, for shell inside
    code, the code file whose names its ${...} reads."""

    def __init__(self, path, modules, code=None, self_dir=None):
        self.path, self.modules, self.code, self.self_dir = path, modules, code, self_dir
        self.cmds = []
        self.assigns = defaultdict(list)
        self.func_cmds = defaultdict(list)
        self._evidence = None
        self._callers = {}

    # parsing

    def parse(self, tokens, scope, guard=None):
        """Reads the tokens into commands, each with its scope's directory and function and the
        guards it runs under: an if, elif, while or until condition over its body, a case's subject
        and pattern over its branch, and the commands before a && or || over what follows."""
        stack = [scope]
        words, redirs = [], []
        expect_target = False
        pending_func = None
        cases = []
        guards = []
        conditions = []
        andor = []
        k, n = 0, len(tokens)

        def flush():
            nonlocal words, redirs
            if words or redirs:
                active = ([guard] if guard else []) + [g for g in guards if g] + andor
                self.emit(words, redirs, stack[-1], " && ".join(active) or None)
            words, redirs = [], []

        def condition_text(start):
            return collapse(" ; ".join(" ".join(w.raw for w in c.words) for c in self.cmds[start:])) or "condition"

        while k < n:
            kind, val, _ = tokens[k]
            k += 1
            if kind == "w":
                w = val
                if expect_target:
                    redirs.append(w)
                    expect_target = False
                    continue
                if cases and cases[-1][0] == "pattern":
                    if w.value == "esac" and not w.quoted:
                        cases.pop()
                    else:
                        cases[-1][2].append(w.value)
                    continue
                if not words and not w.quoted:
                    v = w.value
                    if v == "{":
                        stack.append(Scope(None if pending_func else stack[-1].cd, pending_func or stack[-1].func, "brace"))
                        pending_func = None
                        continue
                    if v == "}":
                        if len(stack) > 1 and stack[-1].kind == "brace":
                            stack.pop()
                        continue
                    if v == "esac" and cases:
                        if cases.pop()[0] == "body" and guards:
                            guards.pop()
                        continue
                    if v in ("if", "elif", "while", "until"):
                        if v == "elif" and guards:
                            guards.pop()
                        conditions.append((v, len(self.cmds)))
                        continue
                    if v == "then":
                        guards.append(condition_text(conditions.pop()[1]) if conditions else "condition")
                        continue
                    if v == "do":
                        loop = conditions and conditions[-1][0] in ("while", "until")
                        guards.append(condition_text(conditions.pop()[1]) if loop else None)
                        continue
                    if v in ("fi", "done"):
                        if guards:
                            guards.pop()
                        continue
                    if v in KEYWORDS:
                        continue
                if len(words) == 2 and words[0].value == "function" and w.value == "{" and not w.quoted:
                    stack.append(Scope(None, words[1].value, "brace"))
                    words = []
                    continue
                words.append(w)
                if len(words) == 3 and words[0].value == "case" and w.value == "in" and not w.quoted:
                    cases.append(["pattern", words[1].value, []])
                    words = []
                continue
            if kind == "nl":
                if not (cases and cases[-1][0] == "pattern"):
                    flush()
                    andor = []
                continue
            op = val
            if cases and cases[-1][0] == "pattern":
                if op == ")":
                    cases[-1][0] = "body"
                    guards.append(f"case {cases[-1][1]} {' '.join(cases[-1][2])}")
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
                stack.append(Scope(None if pending_func else stack[-1].cd, pending_func or stack[-1].func, "sub"))
                pending_func = None
                continue
            if op == ")":
                flush()
                if len(stack) > 1 and stack[-1].kind == "sub":
                    stack.pop()
                continue
            if op in ("&&", "||"):
                first = len(self.cmds)
                flush()
                if len(self.cmds) > first:
                    andor.append(collapse(" ".join(w.raw for w in self.cmds[first].words)))
                continue
            flush()
            if op in ("|", "|&"):
                continue
            andor = []
            if op in (";;", ";&", ";;&") and cases:
                cases[-1][0], cases[-1][2] = "pattern", []
                if guards:
                    guards.pop()
        flush()

    def emit(self, words, redirs, scope, guard):
        line = (words or redirs)[0].line
        self.cmds.append(Cmd(words, line, scope.func, scope.cd, redirs, guard))
        if scope.func:
            self.func_cmds[scope.func].append([w.value for w in words + redirs])
        for w in words + redirs:
            for sub in w.subs:
                self.parse(sub, Scope(scope.cd, scope.func, "sub"), guard)
            if w.array is not None:
                for a in w.array:
                    for sub in a.subs:
                        self.parse(sub, Scope(scope.cd, scope.func, "sub"), guard)
                if w.array:
                    name = ASSIGN.fullmatch(w.value).group(1)
                    self.cmds.append(Cmd(w.array, w.array[0].line, scope.func, scope.cd, [], guard, array_of=name))
                    if scope.func:
                        self.func_cmds[scope.func].append([a.value for a in w.array])
        i0 = command_index(words)
        for w in words[:i0]:
            self.assign(w, guard)
        if i0 >= len(words):
            return
        head = words[i0].value
        args = words[i0 + 1 :]
        whole = " ".join(w.raw for w in words + redirs)
        if head in ("local", "export", "declare", "readonly", "typeset"):
            for w in args:
                if not w.value.startswith("-"):
                    self.assign(w, guard)
        elif head in ("mapfile", "readarray"):
            names = self.option_operands(args, "dnOsuCc")
            self.assigns[names[-1] if names else "MAPFILE"].append(Assign(None, whole, False, guard))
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
                self.assigns[name].append(Assign(None, whole, False, guard))
        elif head == "printf" and len(args) > 1 and args[0].value == "-v":
            self.assigns[args[1].value].append(Assign(None, whole, False, guard))
        elif head in ("for", "select") and args:
            values = [w.value for w in args[2:]] if len(args) > 1 and args[1].value == "in" else None
            self.assigns[args[0].value].append(Assign(values, whole, False, guard))
        elif head in ("cd", "pushd"):
            targets = [w.value for w in args if w.value not in ("-L", "-P", "-e", "-@", "--")]
            if targets:
                scope.cd = cd_state(self.expand_self(targets[0]), scope.cd)
            else:
                scope.cd = CdState("sh", "", None, explicit=False)
        elif head == "popd":
            scope.cd = CdState("sh", "", None, explicit=False)
        self.read_shells(words, redirs, scope, guard)

    def read_shells(self, words, redirs, scope, guard):
        """Reads as shell the text a bash or sh of the command runs: its -c operand, or the body
        of a heredoc it reads as its script."""
        for j, w in enumerate(words):
            if w.value in ("bash", "sh") or w.value.endswith(("/bash", "/sh")):
                rest = [x.value for x in words[j + 1 :]]
                inner = Scope(scope.cd, scope.func, "sub")
                operand = shell_c_operand(rest)
                if operand is not None:
                    text = words[j + 1 + operand]
                    self.parse(lex_shell(text.value, text.line), inner, guard)
                elif reads_stdin(rest):
                    for r in redirs:
                        if r.heredoc is not None:
                            self.parse(lex_shell(*r.heredoc), inner, guard)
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

    def assign(self, w, guard):
        m = ASSIGN.fullmatch(w.value)
        if not m:
            return
        append = w.value[m.end(1) : m.start(2)].endswith("+=")
        if w.array is not None:
            values, raw = [a.value for a in w.array], " ".join(a.raw for a in w.array)
        else:
            values, raw = [m.group(2)], w.raw
        self.assigns[m.group(1)].append(Assign(values, raw, append, guard))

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

    def command_modules(self, cmd, args, cdir):
        """The modules of a go command, args the words after its subcommand: its -C directory, the
        explicit directory of the commands that run its array, its cd, else the file's location.
        A directory it names but cannot read leaves the module unknown."""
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
        """Whether a -tags value holds testhooks: in its text, or in a variable it names whose
        assignment shows it."""
        return bool(TH.search(text)) or any(self.var_holds("value", n) for n in SH_VAR.findall(text))

    def flags_hold(self, values, th):
        """Whether words pass go a -tags flag, one that holds testhooks where th: -tags X, -tags=X,
        a GOFLAGS -tags part, or a variable whose assignment passes one. A word that holds
        testhooks but is no -tags value, and every word after -args or --, passes none."""
        tokens = [t for v in values for t in (v.split() or [v])]
        i = 0
        while i < len(tokens):
            t = tokens[i]
            if t in ARGS_END:
                break
            if t in ("-tags", "--tags"):
                if i + 1 < len(tokens) and (not th or self.value_th(tokens[i + 1])):
                    return True
                i += 2
                continue
            m = TAGS_EQ.match(t) or (GOFLAGS_TAGS.search(t) if t.startswith("GOFLAGS=") else None)
            if m and (not th or self.value_th(m.group(1))):
                return True
            if "$" in t and any(self.var_holds("flag" if th else "anyflag", n) for n in SH_VAR.findall(t)):
                return True
            i += 1
        return False

    def var_holds(self, kind, name):
        """Whether the variable shows testhooks as a -tags value (value), passes a -tags flag that
        holds it (flag) or passes any -tags flag (anyflag); for shell inside code, a name the shell
        does not assign is read from the code's assignment of it."""
        if name in self.evidence()[0][kind]:
            return True
        return name not in self.assigns and self.code is not None and self.code.holds(kind, name)

    def runs(self, text, kind):
        return any(re.search(r"(?<![\w-])" + re.escape(f) + r"(?![\w-])", text) for f in self.evidence()[1][kind])

    def evidence(self):
        """({kind: variables}, {kind: shell functions}) that show testhooks as a -tags value (value),
        pass a -tags flag that holds it (flag) or pass any -tags flag (anyflag). A variable joins
        through an assignment that counts (Assign.counts): its words, a variable it names, or a
        function it runs; a function, through one of its commands. One can show another, so both
        grow together until neither grows."""
        if self._evidence is None:
            variables = {"value": set(), "flag": set(), "anyflag": set()}
            functions = {"value": set(), "flag": set(), "anyflag": set()}
            self._evidence = (variables, functions)
            grew = True
            while grew:
                grew = False
                for kind in variables:
                    for name, assigns in self.assigns.items():
                        if name not in variables[kind] and any(self.assign_holds(a, kind, name) for a in assigns if a.counts()):
                            variables[kind].add(name)
                            grew = True
                    for func, cmds in self.func_cmds.items():
                        if func not in functions[kind] and any(self.words_hold(c, kind) for c in cmds):
                            functions[kind].add(func)
                            grew = True
        return self._evidence

    def assign_holds(self, a, kind, name):
        if self.runs(a.raw, kind):
            return True
        if kind == "value":
            return bool(TH.search(a.raw)) or any(self.var_holds("value", n) for n in SH_VAR.findall(a.raw) if n != name)
        return a.values is not None and self.flags_hold(a.values, kind == "flag")

    def words_hold(self, values, kind):
        if kind == "value":
            return any(TH.search(v) for v in values)
        return self.flags_hold(values, kind == "flag")

    def tags(self, before, after):
        """(the tag texts the words name, whether they hold testhooks, and the tags each names,
        None where it cannot read them). before: the words before go, whose GOFLAGS=... it reads;
        after: the words from go on, read up to -args or --."""
        texts, holds, parts = [], False, []

        def named(text):
            nonlocal holds
            texts.append(text)
            holds |= self.value_th(text)
            parts.append(self.read_tags(text))

        for v in before:
            if v.startswith("GOFLAGS="):
                for m in GOFLAGS_TAGS.finditer(v):
                    named(m.group(1))
        i = 0
        while i < len(after):
            v = after[i]
            if v in ARGS_END:
                break
            if v in ("-tags", "--tags") and i + 1 < len(after):
                named(after[i + 1])
                i += 2
                continue
            m = TAGS_EQ.match(v)
            if m:
                named(m.group(1))
            elif "$" in v and not POSITIONAL.search(v):
                names = SH_VAR.findall(v)
                if any(self.var_holds("flag", n) for n in names):
                    texts.append(v)
                    holds = True
                    parts.append(None)
                elif any(self.var_holds("anyflag", n) for n in names):
                    texts.append(v)
                    parts.append(None)
            i += 1
        return texts, holds, parts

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
        """The command's words, with a word that expands a variable whose assignment ends in the go
        binary ("${go_cmd[@]}" of go_cmd=(env GOWORK=off go), "$go") spread into the first such
        assignment's words; and the word each came from."""
        values, sources = [], []
        for w in cmd.words:
            m = WHOLE_VAR.fullmatch(w.value)
            spread = self.go_words(m.group(1)) if m else None
            if spread:
                values += spread
                sources += [w] * len(spread)
            else:
                values.append(w.value)
                sources.append(w)
        return values, sources

    def go_words(self, name):
        for a in self.assigns.get(name, ()):
            if a.values is None:
                continue
            words = a.values[0].split() if len(a.values) == 1 else a.values
            if words and (words[-1] == "go" or words[-1].endswith("/go")):
                return words
        return None

    def invocations(self):
        """The Found of each go test or vet: one for the command, or, for a command in a shell
        function that takes its tags from its calls ("$@") and lacks testhooks itself, where some
        call passes the function a -tags flag, one for each call, at the call's line."""
        for cmd in self.cmds:
            values, sources = self.expanded(cmd)
            found = go_invocation(values)
            if found is None:
                continue
            gi, cdir, si = found
            texts, holds, parts = self.tags(values[:gi], values[gi:])
            if cmd.array_of and not holds:
                extra = [
                    a.raw
                    for a in self.assigns.get(cmd.array_of, ())
                    if a.counts() and a.values is not None and self.flags_hold(a.values, True)
                ]
                texts += extra
                parts += [None] * len(extra)
                holds = bool(extra)
            args = values[si + 1 :]
            modules = self.command_modules(cmd, args, cdir)
            if cmd.func and not holds and any(POSITIONAL.search(v) for v in until_args_end(args)):
                calls = self.callers(cmd.func)
                if any(self.flags_hold([w.value for w in c.words[i + 1 :]], False) for c, i in calls):
                    for call, idx in calls:
                        call_values = [w.value for w in call.words]
                        call_texts, call_holds, call_parts = self.tags([], call_values[idx:])
                        text = collapse(" ".join(w.raw for w in call.words))
                        key = untagged(call_values, idx)
                        yield Found(call.line, text, texts + call_texts, call_holds, modules, key, parts + call_parts)
                    continue
            text = collapse(" ".join(w.raw for w in cmd.words))
            yield Found(sources[gi].line, text, texts, holds, modules, untagged(values, gi), parts)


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


def package_modules(modules, base, args):
    """The modules the package arguments of a go command run in the tree directory base name:
    ./x and x/... read from base, and import paths under the Envoy module's path; empty where none
    names a module."""
    out, i = set(), 0
    words = until_args_end(args)
    while i < len(words):
        a = words[i]
        i += 2 if a in GO_VALUE_FLAGS else 1
        if a.startswith("-") or "$" in a or "`" in a:
            continue
        if a == ENVOY_IMPORT or a.startswith(ENVOY_IMPORT + "/"):
            infra = a[len(ENVOY_IMPORT) :] == "/infra" or a.startswith(ENVOY_IMPORT + "/infra/")
            out.add("packages/envoy/infra" if infra else ENVOY)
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


class Found:
    """A go test or vet the check read: its line, its text, its tag texts, whether they hold
    testhooks, its modules, its key in --base, the tags it names (None where it cannot read one of
    them), and, in a Bazel file, the target or macro that holds it."""

    __slots__ = ("line", "text", "tags", "holds", "modules", "key", "tagset", "target")

    def __init__(self, line, text, tags, holds, modules, key, parts, target=None):
        self.line, self.text, self.tags, self.holds, self.modules, self.key = line, text, tags, holds, modules, key
        self.tagset = None if any(p is None for p in parts) else frozenset().union(*parts)
        self.target = target


def shell_c_operand(values):
    """The index, among the words after bash or sh, of the text its -c reads; None if none."""
    j = 0
    while j < len(values):
        v = values[j]
        if v in ("-o", "+o"):
            j += 2
            continue
        if v.startswith("--"):
            j += 1
            continue
        if v.startswith("-") and len(v) > 1:
            if "c" in v[1:]:
                return j + 1 if j + 1 < len(values) else None
            j += 1
            continue
        return None
    return None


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
        testcheckout.Tags in it), or passes a "-tags" flag (flag: one whose value holds testhooks;
        anyflag: any)."""
        for v in self.lookup(name):
            if kind == "value":
                if TH.search(v) or "testcheckout.Tags" in v:
                    return True
                continue
            for m in CODE_FLAG.finditer(v):
                value = m.group(1) or m.group(2) or ""
                if kind == "anyflag" or TH.search(value) or "testcheckout.Tags" in value:
                    return True
        return False


def read_c_string(text, i, quote):
    j, n, buf = i + 1, len(text), []
    while j < n:
        ch = text[j]
        if ch == "\\":
            nx = text[j + 1 : j + 2]
            buf.append({"n": "\n", "t": "\t"}.get(nx, nx))
            j += 2
            continue
        if ch == quote:
            return j + 1, "".join(buf)
        if ch == "\n":
            return j, None
        buf.append(ch)
        j += 1
    return n, None


def read_template(text, i):
    """(end, literal parts, expression texts) of the JS template literal at text[i] == '`'."""
    j, n, parts, exprs, start = i + 1, len(text), [], [], i + 1
    while j < n:
        ch = text[j]
        if ch == "\\":
            j += 2
            continue
        if ch == "`":
            parts.append(text[start:j])
            return j + 1, parts, exprs
        if ch == "$" and text.startswith("${", j):
            parts.append(text[start:j])
            k = j + 2
            depth = 1
            while k < n:
                c = text[k]
                if c in "\"'":
                    k, _ = read_c_string(text, k, c)
                    continue
                if c == "`":
                    k = read_template(text, k)[0]
                    continue
                if c == "{":
                    depth += 1
                elif c == "}":
                    depth -= 1
                    if depth == 0:
                        break
                k += 1
            exprs.append(text[j + 2 : k])
            parts.append(None)
            j = k + 1
            start = j
            continue
        j += 1
    parts.append(text[start:n])
    return n, parts, exprs


REGEX_BEFORE_OPS = set("(,=:[!&|?{};+-*%<>~^")
REGEX_BEFORE_NAMES = {"return", "typeof", "case", "in", "of", "new", "delete", "void", "throw", "yield", "await"}
IDENT = re.compile(r"[A-Za-z_$][\w$]*")
NUMBER = re.compile(r"[\w.]+")


def skip_regex(text, i):
    j, n, in_class = i + 1, len(text), False
    while j < n:
        ch = text[j]
        if ch == "\\":
            j += 2
            continue
        if ch == "\n":
            return None
        if in_class:
            in_class = ch != "]"
        elif ch == "[":
            in_class = True
        elif ch == "/":
            j += 1
            while j < n and text[j].isalpha():
                j += 1
            return j
        j += 1
    return None


def lex_code(text, lang):
    """Tokens (kind, value, line, start, end, statement start) of JS, TS or Go: str, tmpl,
    name, op and x (any other atom)."""
    toks, i, n, line, prev = [], 0, len(text), 1, None
    while i < n:
        c = text[i]
        if c == "\n":
            line += 1
            i += 1
            continue
        if c in " \t\r\f\v":
            i += 1
            continue
        if c == "/" and text.startswith("//", i):
            j = text.find("\n", i)
            i = n if j < 0 else j
            continue
        if c == "/" and text.startswith("/*", i):
            j = text.find("*/", i + 2)
            j = n if j < 0 else j + 2
            line += text.count("\n", i, j)
            i = j
            continue
        if c == "/" and lang == "js" and (
            prev is None
            or (prev[0] == "op" and prev[1] in REGEX_BEFORE_OPS)
            or (prev[0] == "name" and prev[1] in REGEX_BEFORE_NAMES)
        ):
            j = skip_regex(text, i)
            if j is not None:
                tok = ("x", None, line, i, j, False)
                i = j
                toks.append(tok)
                prev = tok
                continue
        if c in "\"'":
            j, val = read_c_string(text, i, c)
            tok = ("x" if lang == "go" and c == "'" else "str", val, line, i, j, False)
            i = j
        elif c == "`":
            if lang == "go":
                j = text.find("`", i + 1)
                j = n if j < 0 else j + 1
                tok = ("str", text[i + 1 : j - 1], line, i, j, False)
            else:
                j, parts, exprs = read_template(text, i)
                tok = ("tmpl", (parts, exprs), line, i, j, False)
            line += text.count("\n", i, j)
            i = j
        elif c.isalpha() or c in "_$":
            m = IDENT.match(text, i)
            tok = ("name", m.group(), line, i, m.end(), False)
            i = m.end()
        elif c.isdigit():
            m = NUMBER.match(text, i)
            tok = ("x", None, line, i, m.end(), False)
            i = m.end()
        else:
            tok = ("op", c, line, i, i + 1, False)
            i += 1
        toks.append(tok)
        prev = tok
    return toks


def lex_python(text):
    """The same tokens for Python and Starlark, from the tokenize module; a string that starts a
    statement (a docstring) is marked so."""
    offsets = [0]
    for m in re.finditer("\n", text):
        offsets.append(m.end())

    def off(pos):
        return offsets[pos[0] - 1] + pos[1]

    toks, stmt, fdepth, fstart = [], True, 0, None
    fs_start = getattr(tokenize, "FSTRING_START", None)
    fs_end = getattr(tokenize, "FSTRING_END", None)
    try:
        for tk in tokenize.generate_tokens(io.StringIO(text).readline):
            typ = tk.type
            if fdepth:
                if typ == fs_start:
                    fdepth += 1
                elif typ == fs_end:
                    fdepth -= 1
                    if fdepth == 0:
                        toks.append(("x", None, fstart[2], fstart[0], off(tk.end), False))
                        stmt = False
                continue
            if typ in (tokenize.NEWLINE, tokenize.INDENT, tokenize.DEDENT):
                stmt = True
                continue
            if typ in (tokenize.COMMENT, tokenize.NL, tokenize.ENCODING, tokenize.ENDMARKER):
                continue
            if typ == fs_start:
                fdepth, fstart = 1, (off(tk.start), None, tk.start[0])
                continue
            start, end = off(tk.start), off(tk.end)
            if typ == tokenize.STRING:
                try:
                    val = ast.literal_eval(tk.string)
                except (ValueError, SyntaxError):
                    val = None
                toks.append(("str", val if isinstance(val, str) else None, tk.start[0], start, end, stmt))
            elif typ == tokenize.NAME:
                toks.append(("name", tk.string, tk.start[0], start, end, False))
            elif typ == tokenize.OP:
                toks.append(("op", tk.string, tk.start[0], start, end, False))
            else:
                toks.append(("x", None, tk.start[0], start, end, False))
            stmt = False
    except (tokenize.TokenError, SyntaxError) as e:
        raise Unreadable(f"its tokens do not read as Python or Starlark ({e})") from e
    return toks


class Tokens:
    """Tokens with their brackets matched: match[open] is its close, parent[k] the open bracket
    that holds token k (a bracket's parent is the one that holds it)."""

    def __init__(self, toks, text):
        self.toks, self.text = toks, text
        self.match = [-1] * len(toks)
        self.parent = [-1] * len(toks)
        stack = []
        for k, tk in enumerate(toks):
            self.parent[k] = stack[-1] if stack else -1
            if tk[0] == "op" and tk[1] in "([{" and len(tk[1]) == 1:
                stack.append(k)
            elif tk[0] == "op" and tk[1] in ")]}" and len(tk[1]) == 1 and stack:
                o = stack.pop()
                self.match[o] = k
                self.parent[k] = self.parent[o]

    def is_op(self, k, chars):
        return 0 <= k < len(self.toks) and self.toks[k][0] == "op" and self.toks[k][1] in chars

    def elements(self, c):
        """The (start, end) token ranges of the elements of the bracket that opens at c."""
        end = self.match[c] if self.match[c] >= 0 else len(self.toks)
        out, start = [], c + 1
        for k in range(c + 1, end):
            if self.parent[k] == c and self.toks[k][0] == "op" and self.toks[k][1] == ",":
                if k > start:
                    out.append((start, k))
                start = k + 1
        if end > start:
            out.append((start, end))
        return out

    def source(self, a, b):
        return collapse(self.text[self.toks[a][3] : self.toks[b - 1][4]])

    def array_in(self, a, b):
        """The bracket that holds an array literal's elements where the range is one: [...] or
        Go's []T{...}."""
        if not self.is_op(a, "[") or self.match[a] < 0:
            return None
        if self.match[a] == b - 1:
            return a
        if self.match[a] == a + 1 and self.is_op(b - 1, "}"):
            for k in range(a + 2, b):
                if self.is_op(k, "{"):
                    return k if self.match[k] == b - 1 else None
        return None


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
        j, cdir = 0, None
        if j + 1 < len(args) and args[j].lit == "-C":
            cdir, j = args[j + 1], j + 2
        if not (j < len(args) and args[j].lit in ("test", "vet")):
            return None
        text = "go " + " ".join(a.text for a in args)
        texts, holds, parts = self.argv_tags(args)
        modules = self.argv_modules(k, c, argv_c, pos, cdir)
        return Found(tk.toks[k][2], text, texts, holds, modules, argv_key(args), parts)

    def argv_tags(self, args):
        """(the tag texts, whether they hold testhooks, and the tags each names, None where it
        cannot read them), read up to -args or --."""
        texts, holds, parts, i = [], False, [], 0
        while i < len(args):
            a = args[i]
            if a.lit in ARGS_END:
                break
            if a.lit in ("-tags", "--tags") and i + 1 < len(args):
                b = args[i + 1]
                texts.append(b.text)
                holds |= self.arg_holds(b, "value")
                if b.lit is not None:
                    parts.append(split_tags(b.lit))
                else:
                    parts.append(frozenset({"testhooks"}) if b.text == "testcheckout.Tags" else None)
                i += 2
                continue
            if a.lit is not None:
                m = TAGS_EQ.match(a.lit)
                if m:
                    texts.append(m.group(1))
                    holds |= bool(TH.search(m.group(1)))
                    parts.append(split_tags(m.group(1)))
            elif "-tags" in a.text:
                texts.append(a.text)
                holds |= self.arg_holds(a, "value")
                parts.append(None)
            elif self.arg_holds(a, "anyflag"):
                texts.append(a.text)
                holds |= self.arg_holds(a, "flag")
                parts.append(None)
            i += 1
        return texts, holds, parts

    def arg_holds(self, a, kind):
        """Whether an argument shows testhooks as a -tags value (value: in its text, as
        testcheckout.Tags, or through a name whose assignment shows it), or is a name whose
        assignment passes a "-tags" flag (flag: one that holds testhooks; anyflag: any)."""
        if a.lit is not None:
            return kind == "value" and bool(TH.search(a.lit))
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

    for c in range(len(tk.toks)):
        if not tk.is_op(c, "["):
            continue
        args = list_args(c)
        values = [a.lit if a.lit is not None else a.text for a in args]
        found = go_invocation([a.lit or "" for a in args])
        if found is None:
            continue
        gi, cdir, si = found
        texts, holds, parts = unit.tags(values[:gi], values[gi:])
        cd = in_dir(args[:gi])
        if cdir is not None:
            modules_found = unit.dir_modules(cd_state(cdir, cd), values[si + 1 :])
        elif cd is not None:
            modules_found = unit.dir_modules(cd, values[si + 1 :])
        else:
            modules_found = modules.location(path)
        key = untagged(values, gi)
        yield Found(args[gi].line, " ".join(values[gi:]), texts, holds, modules_found, key, parts, bazel_target(tk, c))

    for first, (end, value, line) in strings.items():
        shell = value.replace("$$", "$")
        if not (GO_WORD.search(shell) and SUB_WORD.search(shell)) or tk.toks[first][5]:
            continue
        p = tk.parent[first]
        in_list = tk.is_op(p, "[") and (tk.is_op(first - 1, "[,")) and (end == tk.match[p] or tk.is_op(end, ","))
        assigned = tk.is_op(first - 1, "=")
        if not (in_list or assigned):
            continue
        cd = None
        if in_list:
            cd = in_dir([arg for (a, _), arg in zip(tk.elements(p), list_args(p)) if a < first])
        sub = ShellUnit(path, modules)
        sub.parse(lex_shell(shell, line), Scope(cd, None, "top"))
        target = bazel_target(tk, first)
        for f in sub.invocations():
            f.target = target
            yield f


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
                    unit.assigns[name].append(Assign([value], value, False, None))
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
            texts = [",".join(tags)] if tags else []
            found.append(Found(line, " ".join(words), texts, "testhooks" in tags, {module} if module else set(), untagged(words, 0), [frozenset(tags)]))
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
    if not (GO_WORD.search(text) and SUB_WORD.search(text)):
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


def file_kind(root, path):
    kind = kind_of(path)
    if kind is not None:
        return kind
    try:
        with open(os.path.join(root, path), "rb") as f:
            head = f.readline(256)
    except OSError:
        return None
    return "sh" if SHEBANG.match(head) else None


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
    that holds it), the count of failing commands it excuses, and why."""

    __slots__ = ("line", "path", "match", "count", "reason", "used")

    def __init__(self, line, path, match, count, reason):
        self.line, self.path, self.match, self.count, self.reason = line, path, match, count, reason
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
            entries.append(ExceptionEntry(n, parts[0], parts[1], int(parts[2]), parts[3]))
    return entries, malformed


def read_tree(root, files, modules):
    """[(path, its commands)] of each file of the tree that holds a command, and the failures of
    the files it cannot read."""
    found, failures = [], []
    for path in files:
        if SKIP.search(path):
            continue
        kind = file_kind(root, path)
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
    for x in exceptions:
        x.used = 0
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
    failures = malformed + unreadable + failures
    used = sum(1 for x in exceptions if x.used)
    for failure in failures:
        print(failure)
    print(
        f"envoy_test_tags: {commands} commands read, {envoy} envoy commands, "
        f"{used} of {len(exceptions)} exceptions used, {len(failures)} failures"
    )
    return not failures


def controls(root, files, modules):
    """Each control: the tree read as the check reads it, its exceptions applied, with the control's
    file holding its fix reverted in memory, must fail naming that file at the reverted text."""
    found, _ = read_tree(root, files, modules)
    tree = dict(found)
    tracked = set(files)
    exceptions, _ = load_exceptions(root)
    ok = True
    for path, fixed, reverted in CONTROLS:
        text = read_text(root, path) if path in tracked and os.path.isfile(os.path.join(root, path)) else ""
        count = text.count(fixed)
        kind = None if SKIP.search(path) else file_kind(root, path)
        if count != 1 or kind is None:
            why = f"the fixed text is in it {count} times, not once" if count != 1 else "the check does not read it"
            print(f"FAIL control {path}: control stale: {why}: {cut(collapse(fixed))}")
            ok = False
            continue
        start = text.index(fixed)
        first = text.count("\n", 0, start) + 1
        last = first + reverted.count("\n")
        changed = text[:start] + reverted + text[start + len(fixed) :]
        try:
            changed_found = invocations_of(path, kind, changed, modules)
        except Unreadable as e:
            print(f"FAIL control {path}: with the fix reverted it is unreadable: {e}")
            ok = False
            continue
        failures = evaluate(list({**tree, path: changed_found}.items()), exceptions)[0]
        named = [f for f in failures if f.note is None and f.path == path and first <= f.line <= last]
        if named:
            print(f"control {path}:{named[0].line}: named with the fix reverted: {named[0]}")
        else:
            print(f"FAIL control {path}: with the fix reverted at lines {first}-{last}, the check names no failure there")
            ok = False
    return ok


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


def text_kind(path, text):
    kind = kind_of(path)
    if kind is not None:
        return kind
    return "sh" if SHEBANG.match(text.split("\n", 1)[0].encode()[:256]) else None


def compare(root, rev, files, modules):
    """--base: each envoy command of the tree paired with the same command at rev, failing where
    it lost a tag it had there."""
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
        envoy = sorted((f for f in commands if ENVOY in f.modules), key=lambda f: f.line)
        if envoy:
            heads[path] = envoy
    texts = base_texts(root, commit, sorted(heads)) if heads else {}
    pairs = base_unread = head_unread = 0
    for path, head in sorted(heads.items()):
        text = texts.get(path)
        kind = text_kind(path, text) if text is not None else None
        base = []
        if kind is not None:
            try:
                base = invocations_of(path, kind, text, base_modules)
            except Unreadable:
                base = []
        queues = defaultdict(deque)
        for b in sorted(base, key=lambda f: f.line):
            queues[b.key].append(b)
        for h in head:
            queue = queues.get(h.key)
            if not queue:
                continue
            b = queue.popleft()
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
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--controls", action="store_true", help="hold the check to naming each control, over the tree")
    mode.add_argument("--base", metavar="REV", help="compare each envoy command's tags with the same command at REV")
    args = parser.parse_args(argv)
    root = args.root if args.root is not None else os.getcwd()
    if not os.path.isdir(root):
        print(f"envoy_test_tags.py: --root {root} is no directory", file=sys.stderr)
        return 2
    files = tracked_files(root)
    modules = Modules(os.path.dirname(p) for p in files if p.endswith("/go.mod"))
    if args.base is not None:
        return compare(root, args.base, files, modules)
    if args.controls:
        return 0 if controls(root, files, modules) else 1
    return 0 if check(root, files, modules) else 1


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
