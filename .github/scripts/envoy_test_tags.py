#!/usr/bin/env python3
"""envoy_test_tags.py [--root DIR] [--controls]: fails on each go test or go vet of the Envoy
module whose tags lack testhooks.

The Envoy module (packages/envoy, not packages/envoy/infra and not packages/daemon, which are
modules of their own and keep their own tags) builds its test hooks only under the Go build tag
testhooks, and Bazel builds every test of the module with it. So each invocation of the go tool's
test or vet (test -c included) whose working module is packages/envoy passes testhooks beside
each tag of its own, and a command run by hand, by a script or by CI tests the build Bazel tests.

Run from the repository root. With no option it checks the tree, then runs its controls. --root
DIR checks that tree alone; --controls runs the controls alone, over the root.

The files are the tracked files (git ls-files, or a walk where the root is no git checkout), less
CHANGELOG.md, .changes/, docs/plans/, docs/solutions/, docs/superpowers/, pinned/, node_modules/
and *.md and *.txt (prose, which a separate sweep reads). It reads:
  shell     *.sh, *.bash and a file whose first line is a bash or sh shebang;
  workflows .github/workflows/*.y*ml and .github/actions/**/action.y*ml: each step's run, in its
            working-directory, else its job's or its workflow's defaults.run.working-directory,
            with the env of the workflow, the job and the step as variables;
  package   package.json: each scripts value, run in that package's directory;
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
escapes and backslash-newline, # comments at a word start, heredoc bodies skipped, $(...),
backticks and <(...) read as nested commands, name=(...) arrays, and ; && || | & ( ) { } and
case's ;; and ) splitting commands. An invocation is a simple command whose words hold go (or a
path ending in /go), then an optional -C <dir>, then test or vet, anywhere in its words, so
`env GOWORK=off go test`, `timeout 600 go vet` and `run_logged "$wt" env go -C "$dir" test` all
count. `bash -c '<text>'` and `sh -c` read <text> as shell too.

Its tags are what its -tags X, -tags=X (and --tags) and a GOFLAGS=...-tags=X... word on the same
command name, and for argv forms the "-tags", X pair and "-tags=X"; testcheckout.Tags, which is
testhooks in the tagged build, holds testhooks. A word that names a variable is read as holding
testhooks where an assignment of that variable in the same file shows testhooks: in its text
(tags=odatrace,testhooks, -tags "$tag,testhooks"), through a shell function of the file whose body
names testhooks (mapfile -t line_tags < <(module_tags "$dir")), or through another such variable.
"$@" (and $*, $1...) in a shell function holds testhooks where every call of the function in the
file passes words that do. A name=(go test ...) array also takes the tags of its name+=(...).

Its working module, the first of these that names a directory it can read:
  1. go -C <dir>;
  2. a cd or pushd earlier in the same command list, subshell or brace group (and a workflow
     step's working-directory, or package.json's own directory);
  3. an earlier word of the same simple command that is a directory
     (dispatch_driver_in_dir "$root/packages/envoy" go test);
  4. for a name=(go test ...) array, each command that runs "${name[@]}", read as a call in 5;
  5. for a go command inside a shell function, each call of that function in the same file: an
     earlier word of the call that is a directory (step NAME CHECK "$envoy" go_tests ...), the
     call's cd, a later argument that is a directory, then the calls of the function it is in;
  6. for argv forms, the cwd or Dir expression, then another argument of the same call that is a
     directory (run([...], GO_MODULE, ...));
  7. the file's own location: the module whose go.mod directory holds the file.
A directory text resolves by its literal path (packages/envoy/infra is infra, packages/envoy is
envoy, any other go.mod directory is that module; a relative path counts against a known
directory, an absolute one outside the tree is in no module), by a script's own directory
($(dirname "$0"), $(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)) as its path in the tree, by a
variable the same file assigns to such a path (envoy=$root/packages/envoy, const pmdoc =
join(..., "packages", "envoy", ...)), and else by a variable name that holds envoy (and the text
not infra) or daemon.

A command fails when its module is envoy and its tags lack testhooks ("lacks testhooks"), or when
no step names its module and its tags lack testhooks ("module unknown"), so that it is fixed or
listed. The exceptions file (.github/scripts/envoy-test-tags-exceptions.txt under the root; none
where it is absent) holds one exception a line, # comments and blank lines skipped:
<path glob><TAB><text the command holds, or *><TAB><reason>. An exception excuses each failing
command at a path its glob matches whose text holds its text; one that excuses none fails as
stale, and a line that is no such exception fails as malformed.

It does not read: a go command a variable or another file names (cmd=go; "$GO" test; a script
whose callers in other files give its directory), exec.Command("go", args...) and other argv
built at run time, shell lines in JS, Go or Python string data that no bash -c argv holds,
Dockerfiles, .bazelrc, JSON other than package.json, workflow working-directory expressions,
a GOFLAGS exported by an earlier command or a job's env, and prose (*.md, *.txt, comments).

Output: one line per failure, FAIL <path>:<line>: <the command, cut to 160 characters>: tags
<found or none>: <lacks testhooks | module unknown>, and a summary line of the commands read, the
envoy commands, the exceptions used and the failures. The controls revert, in memory, four fixes
of the tree and hold the check to naming each. Exit 1 on any failure, 2 on a usage error.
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
from collections import defaultdict

import yaml

ENVOY = "packages/envoy"
FIXED_MODULES = ("packages/envoy", "packages/envoy/infra", "packages/daemon")
NO_MODULE = ""
EXCEPTIONS_PATH = ".github/scripts/envoy-test-tags-exceptions.txt"

# (path, fixed text, reverted text): four fixes the tree holds, one of each form a text search
# misses: a TypeScript spawn, a TypeScript argv Biome wraps across lines, a tag array a helper
# fills, and a wrapper function whose callers name its directory.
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
CODE_LIT = re.compile(r'"((?:[^"\\\n]|\\.)*)"|\'((?:[^\'\\\n]|\\.)*)\'|`([^`]*)`')
CODE_NAME = re.compile(r"(?<![\w$.])([A-Za-z_$][\w$]*)(?![\w$])(?!\s*\()")
CODE_DOTTED = re.compile(r"[A-Za-z_$][\w$]*(?:\.[A-Za-z_$][\w$]*)*")
CODE_KEYWORDS = {"true", "false", "null", "nil", "undefined", "None", "True", "False", "new", "await"}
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


def cd_state(text, prev, kind="sh"):
    base = prev.known if prev is not None and prev.known is not None else None
    if kind == "sh":
        text = text.replace('"', "").replace("'", "")
        return CdState(kind, text, literal_dir(text, base))
    return CdState(kind, text, None)


# ---------------------------------------------------------------------------------------------
# Shell


class Word:
    __slots__ = ("raw", "value", "line", "quoted", "subs", "array", "fd")

    def __init__(self, raw, value, line, quoted, subs, array=None):
        self.raw, self.value, self.line, self.quoted = raw, value, line, quoted
        self.subs, self.array, self.fd = subs, array, False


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
            self.heredocs.append((w.value, self.want_delim))
            self.want_delim = None
        if not w.fd:
            out.append(("w", w, w.line))

    def skip_heredocs(self):
        t, n = self.t, len(self.t)
        for delim, strip in self.heredocs:
            i, line = self.i, self.line
            while i < n:
                j = t.find("\n", i)
                end = n if j < 0 else j
                body = t[i:end]
                if strip:
                    body = body.lstrip("\t")
                if body.rstrip("\r") == delim:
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
    __slots__ = ("words", "line", "func", "cd", "redirs", "array_of")

    def __init__(self, words, line, func, cd, redirs, array_of=None):
        self.words, self.line, self.func, self.cd = words, line, func, cd
        self.redirs, self.array_of = redirs, array_of


def command_index(words):
    i = 0
    while i < len(words) and ASSIGN_RAW.match(words[i].raw):
        i += 1
    return i


class ShellUnit:
    """One shell text (a file, a workflow step, a script value, a string) with what the
    reading of it needs: its commands, its variables, its functions; and, for shell inside code,
    the code file whose names its ${...} reads."""

    def __init__(self, path, modules, code=None, self_dir=None):
        self.path, self.modules, self.code, self.self_dir = path, modules, code, self_dir
        self.cmds = []
        self.vars = defaultdict(list)
        self.assigns = defaultdict(list)
        self.func_words = defaultdict(list)
        self._th_funcs = None
        self._var_th = {}
        self._callers = {}
        self._resolved = {}

    # parsing

    def parse(self, tokens, scope):
        stack = [scope]
        words, redirs = [], []
        expect_target = False
        pending_func = None
        cases = []
        k, n = 0, len(tokens)

        def flush():
            nonlocal words, redirs
            if words or redirs:
                self.emit(words, redirs, stack[-1])
            words, redirs = [], []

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
                        stack.append(Scope(None if pending_func else stack[-1].cd, pending_func or stack[-1].func, "brace"))
                        pending_func = None
                        continue
                    if v == "}":
                        if len(stack) > 1 and stack[-1].kind == "brace":
                            stack.pop()
                        continue
                    if v == "esac" and cases:
                        cases.pop()
                        continue
                    if v in KEYWORDS:
                        continue
                if len(words) == 2 and words[0].value == "function" and w.value == "{" and not w.quoted:
                    stack.append(Scope(None, words[1].value, "brace"))
                    words = []
                    continue
                words.append(w)
                if len(words) == 3 and words[0].value == "case" and w.value == "in" and not w.quoted:
                    words = []
                    cases.append("pattern")
                continue
            if kind == "nl":
                if not (cases and cases[-1] == "pattern"):
                    flush()
                continue
            op = val
            if cases and cases[-1] == "pattern":
                if op == ")":
                    cases[-1] = "body"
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
            flush()
            if op in (";;", ";&", ";;&") and cases:
                cases[-1] = "pattern"
        flush()

    def emit(self, words, redirs, scope):
        line = (words or redirs)[0].line
        self.cmds.append(Cmd(words, line, scope.func, scope.cd, redirs))
        if scope.func:
            self.func_words[scope.func].extend(w.value for w in words + redirs)
        for w in words + redirs:
            for sub in w.subs:
                self.parse(sub, Scope(scope.cd, scope.func, "sub"))
            if w.array is not None:
                for a in w.array:
                    for sub in a.subs:
                        self.parse(sub, Scope(scope.cd, scope.func, "sub"))
                if w.array:
                    name = ASSIGN.fullmatch(w.value).group(1)
                    self.cmds.append(Cmd(w.array, w.array[0].line, scope.func, scope.cd, [], array_of=name))
                    if scope.func:
                        self.func_words[scope.func].extend(a.value for a in w.array)
        i0 = command_index(words)
        for w in words[:i0]:
            self.assign(w)
        if i0 >= len(words):
            return
        head = words[i0].value
        args = words[i0 + 1 :]
        whole = " ".join(w.raw for w in words + redirs)
        if head in ("local", "export", "declare", "readonly", "typeset"):
            for w in args:
                if not w.value.startswith("-"):
                    self.assign(w)
        elif head in ("mapfile", "readarray"):
            names = self.option_operands(args, "dnOsuCc")
            self.assigns[names[-1] if names else "MAPFILE"].append(whole)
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
                self.assigns[name].append(whole)
        elif head == "printf" and len(args) > 1 and args[0].value == "-v":
            self.assigns[args[1].value].append(whole)
        elif head in ("for", "select") and args:
            name = args[0].value
            values = [w.value for w in args[2:]] if len(args) > 1 and args[1].value == "in" else []
            self.vars[name].extend(values)
            self.assigns[name].append(whole)
        elif head in ("cd", "pushd"):
            targets = [w.value for w in args if w.value not in ("-L", "-P", "-e", "-@", "--")]
            if targets:
                scope.cd = cd_state(self.expand_self(targets[0]), scope.cd)
            else:
                scope.cd = CdState("sh", "", None, explicit=False)
        elif head == "popd":
            scope.cd = CdState("sh", "", None, explicit=False)
        for j, w in enumerate(words):
            if w.value in ("bash", "sh") or w.value.endswith(("/bash", "/sh")):
                text = shell_c_operand([x.value for x in words[j + 1 :]])
                if text is not None:
                    self.parse(lex_shell(words[j + 1 + text].value, words[j + 1 + text].line), Scope(scope.cd, scope.func, "sub"))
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

    def assign(self, w):
        m = ASSIGN.fullmatch(w.value)
        if not m:
            return
        name = m.group(1)
        if w.array is not None:
            self.vars[name].extend(a.value for a in w.array)
            self.assigns[name].append(" ".join(a.raw for a in w.array))
        else:
            self.vars[name].append(m.group(2))
            self.assigns[name].append(w.raw)

    # directories

    def expand_self(self, text):
        """The text with the script's own directory ($(dirname "$0"), $(cd "$(dirname
        "${BASH_SOURCE[0]}")/.." && pwd)) written as a path from the tree's root."""
        if self.self_dir is None or "$" not in text:
            return text
        t = text.replace('"', "").replace("'", "")
        t = SELF_CD.sub(lambda m: TREE + self.self_dir + (m.group(1) or ""), t)
        return SELF_DIRNAME.sub(lambda m: TREE + self.self_dir, t)

    def resolve_sh(self, text, literal_ok=True, depth=0):
        key = (text, literal_ok)
        if key not in self._resolved:
            self._resolved[key] = set()
            self._resolved[key] = self._resolve_sh(text, literal_ok, depth)
        return set(self._resolved[key])

    def _resolve_sh(self, text, literal_ok, depth):
        t = self.expand_self(text).replace('"', "").replace("'", "")
        if t.startswith(TREE):
            known = literal_dir(t, None)
            if known is not None:
                module = self.modules.of_path(known)
                return {module} if module or literal_ok else set()
        found = self.modules.segment(t)
        if found:
            return found
        if "$" not in t and "`" not in t:
            if literal_ok and t.startswith("/"):
                return {NO_MODULE}
            return set()
        names = SH_VAR.findall(t)
        out = set()
        if depth < 3:
            for name in names[:4]:
                values = self.vars.get(name)
                if values:
                    for value in values[:8]:
                        sub = re.sub(
                            r"\$\{" + re.escape(name) + r"(?:[^A-Za-z0-9_}][^}]*)?\}|\$" + re.escape(name) + r"(?![A-Za-z0-9_])",
                            lambda _m, v=value: v,
                            t,
                        )
                        if sub != t:
                            out |= self.resolve_sh(sub, literal_ok, depth + 1)
                elif self.code is not None:
                    for value in self.code.lookup(name)[:8]:
                        out |= self.resolve_code(value, depth + 1)
        if out:
            return out
        return name_modules(names, t)

    def resolve_code(self, expr, depth=0):
        if self.code is None:
            return self._resolve_code(expr, depth)
        memo = self.code.resolved
        if expr not in memo:
            memo[expr] = set()
            memo[expr] = self._resolve_code(expr, depth)
        return set(memo[expr])

    def _resolve_code(self, expr, depth):
        lits = [a or b or c for a, b, c in CODE_LIT.findall(expr)]
        if lits:
            found = self.modules.segment("/".join(lits))
            if found:
                return found
        bare = CODE_LIT.sub(" ", expr)
        out = set()
        if depth < 4 and self.code is not None:
            for name in CODE_NAME.findall(bare):
                if name in CODE_KEYWORDS:
                    continue
                for value in self.code.lookup(name)[:6]:
                    out |= self.resolve_code(value, depth + 1)
        if out:
            return out
        return name_modules(CODE_DOTTED.findall(bare), bare)

    def resolve_cd(self, cd):
        if cd is None or not cd.explicit:
            return set()
        if cd.known is not None:
            if cd.known.startswith("/"):
                return self.modules.segment(cd.known) or {NO_MODULE}
            return {self.modules.of_path(cd.known)}
        if cd.kind == "code":
            return self.resolve_code(cd.text)
        return self.resolve_sh(cd.text)

    def dirword(self, w):
        if ASSIGN_RAW.match(w.raw) or w.value.startswith("-"):
            return set()
        return self.resolve_sh(w.value, literal_ok=False)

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

    def call_modules(self, cmd, idx, depth, seen):
        out = set()
        for w in cmd.words[:idx]:
            out |= self.dirword(w)
        if out:
            return out
        out = self.resolve_cd(cmd.cd)
        if out:
            return out
        for w in cmd.words[idx + 1 :]:
            out |= self.dirword(w)
        if out:
            return out
        if cmd.func and cmd.func not in seen and depth < 3:
            return self.func_modules(cmd.func, depth + 1, seen | {cmd.func})
        return set()

    def func_modules(self, func, depth, seen):
        out = set()
        for cmd, idx in self.callers(func):
            out |= self.call_modules(cmd, idx, depth, seen)
        return out

    def run_site_modules(self, name):
        pattern = re.compile(r"\$\{" + re.escape(name) + r"\[[@*]\]\}")
        out = set()
        for cmd in self.cmds:
            for idx, w in enumerate(cmd.words):
                if pattern.search(w.value):
                    out |= self.call_modules(cmd, idx, 0, set())
                    break
        return out

    def command_modules(self, cmd, go_index, cdir):
        if cdir is not None:
            out = self.resolve_cd(cd_state(self.expand_self(cdir), cmd.cd))
            if out:
                return out
        if cmd.array_of:
            out = self.run_site_modules(cmd.array_of)
            if out:
                return out
        out = self.resolve_cd(cmd.cd)
        if out:
            return out
        for w in cmd.words[:go_index]:
            out |= self.dirword(w)
        if out:
            return out
        if cmd.func:
            out = self.func_modules(cmd.func, 0, {cmd.func})
            if out:
                return out
        return self.modules.location(self.path)

    # tags

    def th_funcs(self):
        if self._th_funcs is None:
            self._th_funcs = [f for f, values in self.func_words.items() if any(TH.search(v) for v in values)]
        return self._th_funcs

    def var_th(self, name, depth=0):
        if name in self._var_th:
            return self._var_th[name]
        self._var_th[name] = False
        held = False
        for text in self.assigns.get(name, ()):
            if TH.search(text) or any(re.search(r"(?<![\w-])" + re.escape(f) + r"(?![\w-])", text) for f in self.th_funcs()):
                held = True
                break
            if depth < 3 and any(self.var_th(n, depth + 1) for n in SH_VAR.findall(text) if n != name):
                held = True
                break
        if not held and name not in self.assigns and self.code is not None:
            held = self.code.name_th(name)
        self._var_th[name] = held
        return held

    def text_th(self, text, depth=0):
        return bool(TH.search(text)) or any(self.var_th(n, depth) for n in SH_VAR.findall(text))

    def tags(self, before, after, func, depth=0):
        """(the tag texts the words name, whether they hold testhooks)."""
        texts, holds = [], False
        for v in before:
            if v.startswith("GOFLAGS="):
                for m in GOFLAGS_TAGS.finditer(v):
                    texts.append(m.group(1))
                    holds |= self.text_th(m.group(1), depth)
        i = 0
        while i < len(after):
            v = after[i]
            if v in ("-tags", "--tags") and i + 1 < len(after):
                texts.append(after[i + 1])
                holds |= self.text_th(after[i + 1], depth)
                i += 2
                continue
            m = TAGS_EQ.match(v)
            if m:
                texts.append(m.group(1))
                holds |= self.text_th(m.group(1), depth)
            elif v.startswith("GOFLAGS="):
                for g in GOFLAGS_TAGS.finditer(v):
                    texts.append(g.group(1))
                    holds |= self.text_th(g.group(1), depth)
            elif "$" in v:
                if any(self.var_th(n, depth) for n in SH_VAR.findall(v)):
                    texts.append(v)
                    holds = True
                elif func and depth < 2 and POSITIONAL.search(v) and self.calls_carry_th(func, depth + 1):
                    texts.append(f"{v} from the calls of {func}")
                    holds = True
            i += 1
        return texts, holds

    def calls_carry_th(self, func, depth):
        calls = self.callers(func)
        if not calls:
            return False
        for cmd, idx in calls:
            if not self.tags([], [w.value for w in cmd.words[idx + 1 :]], cmd.func, depth)[1]:
                return False
        return True

    def invocations(self):
        """(line, text, tag texts, holds testhooks, modules) of each go test or vet."""
        for cmd in self.cmds:
            values = [w.value for w in cmd.words]
            found = go_invocation(values)
            if found is None:
                continue
            gi, cdir = found
            texts, holds = self.tags(values[:gi], values[gi:], cmd.func)
            if cmd.array_of and not holds:
                extra = [t for t in self.assigns.get(cmd.array_of, ()) if self.text_th(t)]
                texts += extra
                holds = bool(extra)
            text = collapse(" ".join(w.raw for w in cmd.words))
            yield cmd.words[gi].line, text, texts, holds, self.command_modules(cmd, gi, cdir)


def go_invocation(values):
    """(index of go, -C directory or None) where the words hold go [-C dir] test|vet."""
    for gi, v in enumerate(values):
        if v != "go" and not v.endswith("/go"):
            continue
        j, cdir = gi + 1, None
        if j + 1 < len(values) and values[j] == "-C":
            cdir, j = values[j + 1], j + 2
        elif j < len(values) and values[j].startswith("-C="):
            cdir, j = values[j][3:], j + 1
        if j < len(values) and values[j] in ("test", "vet"):
            return gi, cdir
    return None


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


def name_modules(names, text):
    out = set()
    low = text.lower()
    for name in names:
        n = name.lower()
        if "envoy" in n and "infra" not in n and "infra" not in low:
            out.add(ENVOY)
        elif "daemon" in n:
            out.add("packages/daemon")
    return out


# ---------------------------------------------------------------------------------------------
# Code: JS and TS, Go, Python and Starlark


class CodeFile:
    """The assignments of a code file, read by name: `const x = ...`, `x := ...`, `x = ...`."""

    def __init__(self, text):
        self.text = text
        self._lookup = {}
        self.resolved = {}

    def lookup(self, name):
        if name not in self._lookup:
            pattern = re.compile(r"(?<![\w$.])" + re.escape(name) + r"\s*(?::[^=\n;,)]*)?:?=(?![=>])[ \t]*")
            values = []
            for m in pattern.finditer(self.text):
                values.append(self.expression_at(m.end()))
                if len(values) >= 8:
                    break
            self._lookup[name] = values
        return self._lookup[name]

    def expression_at(self, start):
        text, depth, i, lines = self.text, 0, start, 0
        while i < len(text):
            ch = text[i]
            if ch in "([{":
                depth += 1
            elif ch in ")]}":
                depth -= 1
                if depth < 0:
                    break
            elif ch == "\n":
                lines += 1
                if depth <= 0 or lines > 30:
                    break
            elif ch == ";" and depth <= 0:
                break
            i += 1
        return text[start:i].strip().rstrip(",")

    def name_th(self, name):
        return any(TH.search(v) or "testcheckout.Tags" in v for v in self.lookup(name))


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


class CodeReader:
    """The go commands of one JS, TS, Go or Python file."""

    def __init__(self, path, text, lang, modules):
        self.path, self.text, self.lang, self.modules = path, text, lang, modules
        self.code = CodeFile(text)
        self.unit = ShellUnit(path, modules, self.code)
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
        texts, holds = self.argv_tags(args)
        modules = set()
        if cdir is not None:
            modules = self.unit.resolve_sh(cdir.lit) if cdir.lit is not None else self.unit.resolve_code(cdir.text)
        if not modules:
            modules = self.cwd_modules(k, c, argv_c, pos)
        if not modules:
            modules = self.modules.location(self.path)
        return tk.toks[k][2], text, texts, holds, modules

    def argv_tags(self, args):
        texts, holds, i = [], False, 0
        while i < len(args):
            a = args[i]
            if a.lit in ("-tags", "--tags") and i + 1 < len(args):
                b = args[i + 1]
                texts.append(b.text)
                holds |= self.arg_th(b)
                i += 2
                continue
            if a.lit is not None:
                m = TAGS_EQ.match(a.lit)
                if m:
                    texts.append(m.group(1))
                    holds |= bool(TH.search(m.group(1)))
            elif "testcheckout.Tags" in a.text or "-tags" in a.text:
                texts.append(a.text)
                holds |= self.arg_th(a)
            elif any(self.code.name_th(n) for n in CODE_NAME.findall(CODE_LIT.sub(" ", a.text))):
                texts.append(a.text)
                holds = True
            i += 1
        return texts, holds

    def arg_th(self, a):
        if a.lit is not None:
            return bool(TH.search(a.lit))
        if "testcheckout.Tags" in a.text or TH.search(a.text):
            return True
        return any(self.code.name_th(n) for n in CODE_NAME.findall(CODE_LIT.sub(" ", a.text)))

    def cwd_modules(self, k, c, argv_c, pos):
        """The module the call's cwd or Dir names, else another argument of the call that is a
        directory."""
        tk = self.tk
        keys = ("Dir",) if self.lang == "go" else ("cwd",)
        levels, level = [], c
        while level >= 0 and len(levels) < 3:
            levels.append(level)
            if tk.is_op(level, "("):
                break
            level = tk.parent[level]
        for level in levels:
            expr = self.key_value(level, keys, argv_c)
            if expr is not None:
                found = self.unit.resolve_code(expr)
                if found:
                    return found
        if self.lang == "go" and tk.is_op(c, "("):
            expr = self.go_dir(c)
            if expr is not None:
                found = self.unit.resolve_code(expr)
                if found:
                    return found
        call = next((lv for lv in levels if tk.is_op(lv, "(")), None)
        if call is None:
            return set()
        out = set()
        for i, (a, b) in enumerate(tk.elements(call)):
            if call == c and i >= pos:
                break
            if a <= argv_c < b or a <= k < b:
                continue
            out |= self.unit.resolve_code(tk.source(a, b))
        return out

    def key_value(self, c, keys, skip):
        tk = self.tk
        end = tk.match[c] if tk.match[c] >= 0 else len(tk.toks)
        skip_end = tk.match[skip] if skip != c and tk.match[skip] >= 0 else skip
        k = c + 1
        while k < end:
            if skip != c and skip <= k <= skip_end:
                k = skip_end + 1
                continue
            tok = tk.toks[k]
            if tok[0] == "name" and tok[1] in keys:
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
        cwd = None
        levels, level = [], c
        while level >= 0 and len(levels) < 3:
            levels.append(level)
            if self.tk.is_op(level, "("):
                break
            level = self.tk.parent[level]
        for level in levels:
            cwd = self.key_value(level, ("Dir",) if self.lang == "go" else ("cwd",), c)
            if cwd is not None:
                break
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

    for c, tok in enumerate(tk.toks):
        if not tk.is_op(c, "["):
            continue
        args = list_args(c)
        values = [a.lit if a.lit is not None else a.text for a in args]
        found = go_invocation([a.lit or "" for a in args])
        if found is not None:
            gi, cdir = found
            texts, holds = unit.tags(values[:gi], values[gi:], None)
            modules_found = set()
            if cdir is not None:
                modules_found = unit.resolve_sh(cdir)
            if not modules_found:
                for a in args[:gi]:
                    if a.lit is not None and not a.lit.startswith("-"):
                        modules_found |= unit.resolve_sh(a.lit, literal_ok=False)
            if not modules_found:
                modules_found = modules.location(path)
            yield args[gi].line, " ".join(values[gi:]), texts, holds, modules_found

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
            for a, b in tk.elements(p):
                if a >= first:
                    break
                s = strings.get(a)
                if s is None or s[0] != b:
                    continue
                word = s[1].replace("$$", "$")
                if not word.startswith("-") and unit.resolve_sh(word, literal_ok=False):
                    cd = cd_state(word, None)
        sub = ShellUnit(path, modules)
        sub.parse(lex_shell(shell, line), Scope(cd, None, "top"))
        yield from sub.invocations()


# ---------------------------------------------------------------------------------------------
# Workflows and package.json


def mget(node, key):
    if isinstance(node, yaml.MappingNode):
        for k, v in node.value:
            if isinstance(k, yaml.ScalarNode) and k.value == key:
                return v
    return None


def scalar(node):
    return node.value if isinstance(node, yaml.ScalarNode) else None


def env_of(node):
    env = mget(node, "env")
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
        return scalar(mget(mget(mget(node, "defaults"), "run"), key))

    if action:
        jobs = [(None, mget(mget(root, "runs"), "steps"))]
    else:
        jobs_node = mget(root, "jobs")
        jobs = [(job, mget(job, "steps")) for _, job in jobs_node.value] if isinstance(jobs_node, yaml.MappingNode) else []
    for job, steps in jobs:
        if not isinstance(steps, yaml.SequenceNode):
            continue
        for step in steps.value:
            run = mget(step, "run")
            if not isinstance(run, yaml.ScalarNode):
                continue
            shell = scalar(mget(step, "shell")) or (job is not None and defaults(job, "shell")) or defaults(root, "shell")
            if shell and not re.match(r"(?:ba|da)?sh\b", shell):
                continue
            wd = scalar(mget(step, "working-directory")) or (job is not None and defaults(job, "working-directory")) or defaults(root, "working-directory")
            unit = ShellUnit(path, modules)
            for node in (root, job, step):
                for name, value in env_of(node) if node is not None else ():
                    unit.vars[name].append(value)
                    unit.assigns[name].append(value)
            if wd:
                cd = CdState("sh", wd, literal_dir(wd, ""))
            else:
                cd = CdState("sh", "", "", explicit=False)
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


# ---------------------------------------------------------------------------------------------
# The check


def kind_of(path):
    base = path.rsplit("/", 1)[-1]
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
    """(line, text, tag texts, holds testhooks, modules) of each go test or vet of one file."""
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
    files = []
    for dirpath, dirnames, filenames in os.walk(root):
        dirnames[:] = sorted(d for d in dirnames if d != ".git")
        rel = os.path.relpath(dirpath, root)
        for name in filenames:
            files.append(name if rel == "." else f"{rel}/{name}")
    return sorted(files)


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

    __slots__ = ("path", "line", "text", "tags", "reason", "note")

    def __init__(self, path, line, text="", tags=(), reason="", note=None):
        self.path, self.line, self.text, self.tags, self.reason, self.note = path, line, text, tags, reason, note

    def __str__(self):
        if self.note is not None:
            return f"FAIL {self.path}:{self.line}: {self.note}"
        tags = collapse(" ".join(self.tags)) if self.tags else "none"
        return f"FAIL {self.path}:{self.line}: {cut(self.text)}: tags {tags}: {self.reason}"


def judge(path, found):
    """The failures among one file's invocations, and (commands, envoy commands)."""
    failures, envoy = [], 0
    for line, text, tags, holds, modules in found:
        if ENVOY in modules:
            envoy += 1
            if not holds:
                failures.append(Failure(path, line, text, tags, "lacks testhooks"))
        elif not modules and not holds:
            failures.append(Failure(path, line, text, tags, "module unknown"))
    return failures, len(found), envoy


def glob_pattern(glob):
    out, i = [], 0
    while i < len(glob):
        if glob.startswith("**/", i):
            out.append("(?:.*/)?")
            i += 3
        elif glob.startswith("**", i):
            out.append(".*")
            i += 2
        elif glob[i] == "*":
            out.append("[^/]*")
            i += 1
        elif glob[i] == "?":
            out.append("[^/]")
            i += 1
        else:
            out.append(re.escape(glob[i]))
            i += 1
    return re.compile("".join(out) + r"\Z")


class ExceptionEntry:
    __slots__ = ("line", "glob", "text", "reason", "pattern", "used")

    def __init__(self, line, glob, text, reason):
        self.line, self.glob, self.text, self.reason = line, glob, text, reason
        self.pattern = glob_pattern(glob)
        self.used = 0

    def excuses(self, failure):
        return bool(self.pattern.match(failure.path)) and (self.text == "*" or self.text in failure.text)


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
            if len(parts) != 3 or not all(p.strip() for p in parts):
                malformed.append(
                    Failure(EXCEPTIONS_PATH, n, note="malformed exception: wants <path glob><TAB><text or *><TAB><reason>")
                )
                continue
            entries.append(ExceptionEntry(n, parts[0], parts[1], parts[2]))
    return entries, malformed


def check(root, files, modules):
    exceptions, failures = load_exceptions(root)
    commands = envoy = 0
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
            found = invocations_of(path, kind, text, modules)
        except Unreadable as e:
            failures.append(Failure(path, 0, note=f"unreadable: {e}"))
            continue
        file_failures, n, e = judge(path, found)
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
            failures.append(
                Failure(EXCEPTIONS_PATH, x.line, note=f"stale exception: {x.glob} {x.text}: it excuses no failing command")
            )
    used = sum(1 for x in exceptions if x.used)
    for failure in failures:
        print(failure)
    print(
        f"envoy_test_tags: {commands} commands read, {envoy} envoy commands, "
        f"{used} of {len(exceptions)} exceptions used, {len(failures)} failures"
    )
    return not failures


def controls(root, modules):
    ok = True
    for path, fixed, reverted in CONTROLS:
        full = os.path.join(root, path)
        text = read_text(root, path) if os.path.isfile(full) else ""
        count = text.count(fixed)
        if count != 1:
            print(f"FAIL control {path}: control stale: the fixed text is in it {count} times, not once: {cut(collapse(fixed))}")
            ok = False
            continue
        start = text.index(fixed)
        first = text.count("\n", 0, start) + 1
        last = first + reverted.count("\n")
        changed = text[:start] + reverted + text[start + len(fixed) :]
        try:
            found = invocations_of(path, file_kind(root, path) or "sh", changed, modules)
        except Unreadable as e:
            print(f"FAIL control {path}: with the fix reverted it is unreadable: {e}")
            ok = False
            continue
        failures, _, _ = judge(path, found)
        named = [f for f in failures if f.path == path and first <= f.line <= last]
        if named:
            print(f"control {path}:{named[0].line}: named with the fix reverted: {named[0]}")
        else:
            print(f"FAIL control {path}: with the fix reverted at lines {first}-{last}, the check names no failure there")
            ok = False
    return ok


def main(argv):
    parser = argparse.ArgumentParser(
        prog="envoy_test_tags.py",
        description="Fails on each go test or go vet of the Envoy module whose tags lack testhooks.",
    )
    parser.add_argument("--root", help="the tree to check, alone (default: the working directory, then the controls)")
    parser.add_argument("--controls", action="store_true", help="run the controls alone")
    args = parser.parse_args(argv)
    root = args.root if args.root is not None else os.getcwd()
    if not os.path.isdir(root):
        print(f"envoy_test_tags.py: --root {root} is no directory", file=sys.stderr)
        return 2
    files = tracked_files(root)
    modules = Modules(os.path.dirname(p) for p in files if p.endswith("/go.mod"))
    if args.controls:
        return 0 if controls(root, modules) else 1
    ok = check(root, files, modules)
    if args.root is None:
        ok = controls(root, modules) and ok
    return 0 if ok else 1


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
