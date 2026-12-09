#!/usr/bin/env bash
# Every network client a workflow step or a composite action runs at a command position, itself or
# in a script it runs, goes through .github/scripts/ci-log-guard.sh, or is on
# .github/log-guard-allow.tsv with the reason it needs nothing.
#
# A client that copies a server's reply into the job log lets the server write workflow commands
# there (`\r::warning::…`, `\t::error::…`, `… ##[warning]…`), and only a stop-commands block around
# that output stops them (ci-log-guard.sh says how the runner reads the log). So a new step or a new
# script line that runs go, gh, curl, git fetch, docker pull or another client of NETWORK below,
# unguarded, fails here by name, rather than reading green until a server's text acts in a log.
#
# What it reads: each `run:` of every file of .github/workflows and of each composite action under
# .github/actions, and each shell script of this repository such a step runs, split into simple
# commands by .github/scripts/shell_commands.py's scanner (quote aware, a `$(…)` its own command,
# `${{ … }}` read as a word). A here-document's body is commands where a shell of its line reads it
# as its script (`bash <<'EOT'`, `cat <<'EOT' | bash`, `setsid bash <<'EOT'`, `bash /dev/stdin
# <<'EOT'`), and text elsewhere, but with an unquoted delimiter its `$(…)` and backtick
# substitutions are commands, as are those inside arithmetic (`$(( $(cmd) ))`) and an array's
# values (`files=(<(cmd))`). A command
# is routed when its first word, past `VAR=value` assignments and keywords, is one of WRAPPERS or of
# GH_READ (gh-read.sh's gh_wait_reset and gh_read, which print every run's stderr inside a block of
# their own) but `gh_wait_reset --stderr <file>`, whose file holds the words bare, or when its line
# is the guarded pipeline group `{ …; } 2>&1 | ci_log_guard cat`, with at most a plain assignment
# after an `||` (`|| status=1`). A command that is not routed is a finding when its command word
# (or, through a runner of RUNNERS or FUNCTION_RUNNERS, `sh -c`, `bash -c` and `eval`, the word it
# runs) is a client of NETWORK running a subcommand that reaches a
# server (`git remote` only in the forms that fetch or ask the remote: GIT_REMOTE_LOCAL). A guard
# reached through a runner that runs a program (`xargs ci_log_guard …`, `env … ci_log_guard …`) is
# refused too: the guards are shell functions, so such a step cannot run (guard_behind_runner).
# The guarantee is local to each helper call and its immediate consumer. Assignment values and
# files retain stdout, and so do the null command `:`'s arguments and a case command's word and
# patterns, which bash only discards or matches, unless the value stands in a `${…}`, arithmetic or
# text a shell runs as code. A capture printed by echo/printf, or read through <<< or an expanding
# here-document (its writer's input, inside a substitution too), is judged by its consumer's
# output; an unknown command word, argument or redirect target is refused, and so is arithmetic,
# which evaluates the value as an expression and echoes it in its error. Declarations with
# evaluated values (-i/-n) and printf -v's name/format are not retaining values. Locally defined
# functions/aliases named read, mapfile, readarray, cat, echo, printf or `:` are not the trusted
# consumers; explicit `builtin` still selects the builtin.
# Process substitutions run concurrently: read in every form and mapfile/readarray with -n are
# refused. To-EOF mapfile/readarray retain input only on the producer's own descriptor, with no
# later redirection of it or -C callback. A concurrent guard around a consumer is refused too:
# the two stop states can interleave. Command substitution and here-document/string expansion
# finish before their consumer runs.
# A shell string inherits its enclosing command's stdout retention. Fresh shells need a possible
# helper binding: sources, definitions, exported functions and unknown dynamic bindings keep it
# possible. Workflow/job/step environments and GITHUB_ENV startup writes for later steps of the
# same job supply bindings; the checker's own environment supplies none. Each script is read in
# every (resolved script, working directory, composite action) context, with binding propagation.
# Literal xtrace settings in shell text, YAML shell flags or SHELLOPTS are refused with stderr-only
# calls. Protected helper definitions are allowed only in their libraries or the verified inline
# template, wherever a workflow or composite action defines a copy.
#
# A script a step runs is the command word of a command it does not route (through a runner, an
# interpreter such as `bash x.sh` or `. x.sh`, or eval) that names a file of this repository ending
# in .sh. `$GITHUB_WORKSPACE/` (or `${{ github.workspace }}/`) at its start names the repository
# root and `$GITHUB_ACTION_PATH/` (or `${{ github.action_path }}/`) the composite action's own
# directory. Any other relative path is read from the directory the text runs in (the step's
# working directory, which a script inherits from what runs it), else from each directory a literal
# `cd` of the same text moves to, else from the script's own directory. A path after a variable or
# a substitution, the way this repository's scripts name the scripts beside them
# (`"$script_dir/x.sh"`, `"$(dirname "$0")/x.sh"`, `"$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/x.sh"`),
# is read from the script's own directory, else from each directory above it to the repository root,
# with a variable the script sets to a directory under another (`d="${script_dir}/sub"`) read through
# it. The script is read as a step is, and so is each script it runs. A script's finding is the
# script's own: a row names it as (the script, `-`, `-`, command), whichever steps run it.
#
# A row's command is the finding's command words with where its output goes, as `list` writes it
# (shell_commands.Context.render): each redirection of its own, in order (`npm view x name
# >/dev/null 2>&1`), its pipeline's consumers (`curl x | cat >/dev/null`), each compound command whose
# closer redirects or pipes (`{ curl x; } >/dev/null`), and the command around a substitution, a
# string or a text a shell reads that holds it (`curl x (in $( of 'v=$')`). Words and targets are
# shell-quoted; backslashes, tabs and line endings are escaped for one TSV field. A row for a quiet
# call allows no call of the same words whose reply reaches the log. A descriptor (`2>/dev/null`) is no
# word of the command.
#
# It refuses, naming the file, the job, the step and the command (for a script, the script and the
# first step that runs it):
#   1. a finding no row of the allow list names (file, job, step, command);
#   2. a row naming no such command, or giving no reason: one client's allowed read cannot allow
#      a different command of that client, or the same words sent elsewhere, in the same step;
#   3. a word naming a `.sh` that no file of this repository answers (a script a harness writes at
#      run time, such as `"$work/x.sh"`, or a copy of one in a fixture tree) that no row of
#      .github/log-guard-unread.tsv names (file, word) with the reason it needs no reading, so a
#      script the walk stops finding fails rather than passes unread;
#   4. a row of that list whose word is read now, or gone;
#   5. a row of either list that names what an earlier row names, naming both lines; and
#   6. a workflow or action file that is not YAML it can read, one whose mapping repeats a key
#      among them (workflow_paths.UniqueKeyLoader, as GitHub's parser refuses one), so no step of
#      it goes unread behind the copy of a key that a plain load keeps.
# Its last line counts the steps under a shell other than bash or sh, which it does not read, and
# the unread words, which `unresolved` lists.
#
# Limits and audit evidence: docs/research/ci-log-guard-audit.md#limits-and-measurements.
# run_commands reads harness-pool start's queued command and gotestsum --raw-command --'s command.
#
#   .github/scripts/check-log-guard.sh             check
#   .github/scripts/check-log-guard.sh list        print every finding as an allow-list row with no reason
#   .github/scripts/check-log-guard.sh scripts     print every script it reads, one path a line
#   .github/scripts/check-log-guard.sh unresolved  print each file and script name it found no file for
#
# CI runs this check in ci-filters and workflow-files.
set -euo pipefail

scripts=$(dirname "$(readlink -f "$0")")
cd "$(dirname "$0")/../.."

PYTHONDONTWRITEBYTECODE=1 PYTHONPATH="$scripts" python3 - "${1:-check}" <<'PY'
import functools
import os
import re
import shlex
import sys
from collections import Counter, deque
from pathlib import Path

import yaml
from shell_commands import (ASSIGNMENT, EXPRESSION, INTERPRETERS, RUNNERS, SKIP_WORDS, STDIN_SHELLS, WRAPPERS, FdWord,
                            Scanner, command_of, named_program, printed_text, shed_prefix, strip_runner)
from shell_pairs import arithmetic_end, is_arithmetic, nonarithmetic_substitution, substitutions
from workflow_paths import UniqueKeyLoader

MODE = sys.argv[1]
ALLOW = Path(".github/log-guard-allow.tsv")
# The script names no file answers, each with the reason the check need not read it (an absent file
# lists none).
UNREAD = Path(".github/log-guard-unread.tsv")
# gh-read.sh's two: each prints the stderr of every run it makes inside a stop-commands block, and
# stdout inside one only where the caller sent it to stderr, so each is read as ci_log_guard_stderr
# is, stdout and all. `--stderr <file>` writes the stderr of the run it ends on to that file bare,
# so a call with it is read as calling the client.
GH_READ = ("gh_wait_reset", "gh_read")
# The shell functions of this repository's scripts that run the command after their plain words,
# each with how many it takes: for_target in .github/scripts/release-build-legion.sh runs the
# command after one target with that target's environment. The command is read as if it stood in
# the function's place, so a guard there routes it.
FUNCTION_RUNNERS = {"for_target": 1}


# env, exec and time are runners here (RUNNERS), read with their options, not keywords shed before
# the command.
KEYWORDS = SKIP_WORDS - set(WRAPPERS) - set(RUNNERS)
# The guarded pipeline group on a line of its own, and at most an `||` with one plain assignment
# after it, which runs no command.
GROUP = re.compile(r"\{[ \t]*([^{}]*);[ \t]*\}[ \t]*2>&1[ \t]*\|[ \t]*ci_log_guard[ \t]+cat"
                   r"(?:[ \t]*\|\|[ \t]*[A-Za-z_][A-Za-z0-9_]*=[^\s;&|<>()$`'\"]*)?")
# A call of ci_log_guard_stderr or of one of GH_READ. Its stdout stays out of the log when its
# command redirects it (stdout_safe), or a capture retains it. A capture printed by echo/printf,
# or read through <(…), <<< or an expanding here-document, is judged by the enclosing command's
# output, not by the presence of the capture alone (capture_safe).
STDERR_CALL = re.compile(r"(?<![\w-])(?:" + "|".join(map(re.escape, (*WRAPPERS[1:], *GH_READ))) + r")[ \t]+")
SHELLS = {None, "bash", "sh"}
# The two expressions a step names the repository root and a composite action's own directory
# with, read as the variables they equal before every other expression is elided.
DIRECTORY_EXPRESSIONS = ((re.compile(r"\$\{\{\s*github\.workspace\s*\}\}"), "$GITHUB_WORKSPACE"),
                         (re.compile(r"\$\{\{\s*github\.action_path\s*\}\}"), "$GITHUB_ACTION_PATH"))

# client -> the subcommands that reach a server, or None for every use of the client. bun and bunx
# are not here: the audit's probe of bun 1.4.4 (`bun install`, `bunx`) against a server answering
# 504 with a planted body printed the status code and never the body. A bunx that runs Playwright's
# own installer is read as the client `playwright` (client_of), whose downloader nobody probed.
# bazel is here for its fetch of external repositories (a go_repository's failure prints go's own
# `server response:` lines) and for the test logs it prints; skopeo prints a registry's error reply.
NETWORK = {
    "curl": None, "wget": None, "gh": None, "npx": None,
    "playwright": {"install"},
    "go": {"build", "test", "vet", "run", "list", "mod", "install", "get", "generate", "work", "tool"},
    "git": {"fetch", "pull", "push", "clone", "ls-remote", "submodule", "remote"},
    "docker": {"pull", "push", "run", "build", "buildx", "compose", "login", "manifest", "image", "create"},
    "npm": {"install", "i", "ci", "view", "info", "show", "publish", "update", "exec", "dist-tag", "unpublish", "add"},
    "crane": {"copy", "cp", "pull", "push", "digest", "manifest", "ls", "catalog", "config", "export", "tag",
              "delete", "append", "mutate", "auth", "index", "flatten", "rebase", "blob", "validate", "edit"},
    "apt-get": {"install", "update", "upgrade", "dist-upgrade", "download", "source", "build-dep"},
    "apt": {"install", "update", "upgrade", "full-upgrade", "download", "source"},
    "pip": {"install", "download", "index"}, "pip3": {"install", "download", "index"},
    "uv": {"pip", "sync", "add", "tool", "run", "lock", "python", "venv", "self"},
    "mise": {"install", "i", "use", "u", "exec", "x", "upgrade", "up", "plugins", "p", "self-update", "run", "r",
             "latest", "ls-remote"},
    "elan": {"toolchain", "default", "self", "override", "run", "update"},
    "lake": {"build", "update", "exe", "test", "run", "upload", "unpack"},
    "bazel": {"build", "test", "run", "fetch", "query", "cquery", "aquery", "coverage", "sync", "mod", "vendor"},
    "skopeo": {"copy", "inspect", "sync", "delete", "login", "list-tags"},
}
# The options before a subcommand that take a value: `go -C dir`, `git -C dir`, `git -c k=v`,
# `docker --config d`.
VALUED = {"go": {"-C"}, "git": {"-C", "-c", "--git-dir", "--work-tree"},
          "docker": {"--config", "-c", "--context", "-H", "--host", "-l", "--log-level"},
          "skopeo": {"--command-timeout", "--policy", "--registries.d", "--tmpdir", "--override-arch",
                     "--override-os", "--override-variant"}}
# `git remote`'s own subcommands that write or read only the repository's config and contact no
# server. `add -f`/`--fetch` fetches the new remote at once, and `update`, `show`, `prune`,
# `set-head -a` and a bare listing are left as they were: every form this set does not name, and
# `add` with a fetch flag, stays a network command.
GIT_REMOTE_LOCAL = {"add", "remove", "rm", "rename", "set-url", "get-url", "set-branches"}


class Words(list):
    """A command's words, with the Context its output goes through (shell_commands.Context)."""

    def __init__(self, words: list, context) -> None:
        super().__init__(words)
        self.context = context

    def identity(self) -> str:
        """The command an allow row names: its words and where its output goes, on one line."""
        text = self.context.render(shlex.join(self))
        return text.replace("\\", "\\\\").replace("\t", "\\t").replace("\r", "\\r").replace("\n", "\\n")


class RawScanner(Scanner):
    """shell_commands' scanner, keeping each simple command as (routed, words): past the
    assignments and keywords before it, routed when its first word is one of WRAPPERS, kept whole
    when it is one of RUNNERS (run_commands reads through those), and otherwise read as the
    command, or the commands of the string it hands a shell (`bash -c`, eval, a trap), that
    command_of names. That string is read by a RawScanner too (string_scanner builds this
    scanner's type), with the text's arrays and aliases, so each command in it is read the same
    way: `bash -c 'FOO=1 curl …'` and `eval 'if curl …; then :; fi'` run curl, and
    `bash -c 'ci_log_guard curl …'` runs it routed. Each command's words are Words, holding the
    Context of the command they are read from (a string's, through the command handing it), and
    leave out a descriptor before a redirection: `2>/dev/null curl …` runs curl."""

    def record(self, words: list) -> None:
        words = [word for word in words if not isinstance(word, FdWord)]
        shed_prefix(words, KEYWORDS, runners=())
        if not words:
            return
        if words[0] in WRAPPERS or (words[0] in GH_READ and words[1:2] != ["--stderr"]):
            self.commands.append((True, Words(words[1:], self.context)))
        elif words[0] in FUNCTION_RUNNERS and len(words) > FUNCTION_RUNNERS[words[0]] + 1:
            self.record(words[FUNCTION_RUNNERS[words[0]] + 1:])
        elif named_program(words[0], RUNNERS):
            self.commands.append((False, Words(words, self.context)))
        else:
            for found in command_of(words, self):
                self.commands.append(found if isinstance(found, tuple) else (False, Words(found, self.context)))


def commands(run: str, scanner_type=RawScanner) -> list:
    """(routed, words) for each simple command of a run: script, using `scanner_type` for its words."""
    out, rest = [], []
    for line in EXPRESSION.sub("EXPR", run).split("\n"):
        group = GROUP.fullmatch(line.strip(" \t"))
        if group:
            out += [(True, words) for words in Scanner().scan(group.group(1))]
            rest.append("")
        else:
            rest.append(line)
    return out + scanner_type().scan("\n".join(rest))


def _word_start(line: str, i: int) -> bool:
    """Whether the character at `i` of the line starts a word (_word_starts)."""
    return i in _word_starts(line)


@functools.lru_cache(maxsize=4096)
def _word_starts(line: str) -> frozenset:
    """The indexes of the line at which a word starts, as bash reads the constructs this reader
    tracks: the line's start, and the character after a blank or an unquoted operator (`;`, `&`,
    `|`, a subshell's `(` or `)`, a group's `{` or `}`, the `(` that opens a substitution). Not
    the character after a quoted string, `${…}`, or the `)` that closes a `$(…)`, `<(…)` or
    `>(…)`: the word goes on past it, so `$(echo a)}` is one word that ends in a brace and
    `$(echo a)#b` one word that holds a hash, not a brace or a comment."""
    starts, opens, quote, i, at_start = set(), [], None, 0, True
    while i < len(line):
        if at_start:
            starts.add(i)
        ch, nxt = line[i], line[i + 1:i + 2]
        after = False  # whether the character after this one starts a word
        if quote == "'":
            quote = None if ch == "'" else quote
        elif quote == "$'":
            if ch == "\\":
                i += 1
            elif ch == "'":
                quote = None
        elif quote is None and ch == "$" and nxt == "'":
            quote = "$'"
            i += 1
        elif ch == "\\":
            i += 1
        elif quote is None and ch == "#" and at_start:
            end = line.find("\n", i)
            i = len(line) if end < 0 else end
            at_start = True
            continue
        elif ch == "$" and nxt == "(":
            arithmetic = line[i + 2:i + 3] == "(" and not nonarithmetic_substitution(line, i)
            end = arithmetic_end(line, i + 1, commands=not arithmetic)
            left, right = i + (3 if arithmetic else 2), end - (2 if arithmetic else 1)
            starts.update(left + pos for pos in _word_starts(line[left:right]))
            i, at_start = end, False
            continue
        elif ch == "$" and nxt == "{":
            opens.append(("parameter", quote))
            quote = None
            i += 1
        elif quote == '"':
            quote = None if ch == '"' else quote
        elif ch in "'\"":
            quote = ch
        elif ch in "<>" and nxt == "(":
            end = arithmetic_end(line, i + 1, commands=True)
            starts.update(i + 2 + pos for pos in _word_starts(line[i + 2:end - 1]))
            i, at_start = end, False
            continue
        elif ch == "(":
            if nxt == "(" and is_arithmetic(line, i):
                end = arithmetic_end(line, i)
                starts.update(i + 2 + pos for pos in _word_starts(line[i + 2:end - 2]))
                i, at_start = end, True
                continue
            opens.append(("subshell", None))
            after = True
        elif ch == "}" and opens and opens[-1][0] == "parameter":
            _, quote = opens.pop()
        elif ch == ")" and opens:
            kind, quote = opens.pop()
            after = kind == "subshell"
        elif ch in " \t\n;&|(){}":
            after = True
        at_start = after
        i += 1
    if at_start:
        starts.add(i)
    return frozenset(starts)


def _scan(line: str, upto: int):
    """The state of the line at `upto`: the frames still open, outermost first, each (kind, the
    index it opened at, the quote it opened inside), the quote open in the innermost frame, and
    whether the character at `upto` is escaped or inside a comment. A frame is a `capture`
    (`$(…)`, `<(…)`), a backtick pair, a `procout` (`>(…)`), a `subshell` (`(…)`), an `arithmetic`
    expression, a `brace` group (`{ …; }`) or a `parameter` expansion (`${…}`), whose text is a
    word's, so a `>` in `${v:-a>b}` redirects nothing. Each frame starts unquoted and keeps the
    quote it opened inside: a `$(` inside double quotes opens a capture, and the outer quote
    resumes past its close, so `v="$(date)"; …` closes its capture before the `;`. A `$(…)`,
    `<(…)`, `>(…)` or `(…)` closes at the `)` shell_pairs.arithmetic_end matches, so a case
    pattern's `)` inside it (`"$(case x in x) …;; esac)"`) closes nothing: a frame whose close
    lies before `upto` is stepped over whole, and one still open at `upto` stays open."""
    stack, quote, i = [], None, 0
    while i < upto:
        ch, nxt = line[i], line[i + 1:i + 2]
        if quote == "'":
            if ch == "'":
                quote = None
        elif quote == "$'":
            # An ANSI-C string: a backslash escapes the character after it (`$'it\'s'`).
            if ch == "\\":
                i += 1
            elif ch == "'":
                quote = None
        elif quote is None and ch == "$" and nxt == "'":
            quote = "$'"
            i += 1
        elif ch == "\\":
            i += 1
        elif quote is None and ch == "#" and _word_start(line, i):
            end = line.find("\n", i)
            i = len(line) if end < 0 else end
            if i >= upto:
                return stack, quote, True
            continue
        elif ch == "`":
            if stack and stack[-1][0] == "`":
                quote = stack.pop()[2]
            else:
                stack.append(("`", i, quote))
                quote = None
        elif ch == "$" and nxt == "(":
            arithmetic = line[i + 2:i + 3] == "(" and not nonarithmetic_substitution(line, i)
            end = arithmetic_end(line, i + 1, commands=not arithmetic)
            if end <= upto:
                i = end
                continue
            stack.append(("arithmetic" if arithmetic else "capture", i, quote))
            quote = None
            i += 2 if arithmetic else 1
        elif ch == "$" and nxt == "{":
            stack.append(("parameter", i, quote))
            quote = None
            i += 1
        elif quote == '"':
            if ch == '"':
                quote = None
        elif ch in "'\"":
            quote = ch
        elif ch in "<>" and nxt == "(":
            end = arithmetic_end(line, i + 1, commands=True)
            if end <= upto:
                i = end
                continue
            stack.append(("capture" if ch == "<" else "procout", i, None))
            i += 1
        elif ch == "(":
            arithmetic = nxt == "(" and is_arithmetic(line, i)
            end = arithmetic_end(line, i, commands=not arithmetic)
            if end <= upto:
                i = end
                continue
            stack.append(("arithmetic" if arithmetic else "subshell", i, None))
            i += arithmetic
        elif ch == "}" and stack and stack[-1][0] == "parameter":
            quote = stack.pop()[2]
        elif ch == "{" and _word_start(line, i) and nxt in (" ", "\t", ""):
            stack.append(("brace", i, None))
        elif ch == "}" and _word_start(line, i) and stack and stack[-1][0] == "brace":
            stack.pop()
        i += 1
    return stack, quote, i > upto


def frames_at(line: str, upto: int) -> list:
    """The frames still open at `upto` (_scan), each as (kind, the index it opened at)."""
    return [(kind, pos) for kind, pos, _ in _scan(line, upto)[0]]


def _close_of(line: str, frame: tuple) -> int:
    """The index just past the character that closes `frame`, or -1 when the line leaves it open."""
    for j in range(frame[1] + 1, len(line) + 1):
        if frame not in frames_at(line, j):
            return j
    return -1


# Where a redirection sends stdout that is still the log after a pipe: the stage writes it after
# the guard's block has closed.
LOG_TARGETS = ("/dev/stdout", "/dev/stderr", "/dev/fd/1", "/dev/fd/2", "/proc/self/fd/1", "/proc/self/fd/2")


def _target(line: str, i: int) -> str:
    """The target of the redirection whose `>` (or `&>`'s `>`) is at `i`: `&<fd>` for a dup, `(`
    for a `>(…)`, else the target word; a word, a dup's among them (`>& 1`), may follow blanks, and
    ends at a blank or an operator (`>&1;`), with its quotes taken off."""
    rest = line[i + 1:].lstrip(">|")
    if rest.startswith("&"):
        return "&" + re.match(r"&[ \t]*([^\s;&|<>()]*)", rest).group(1).strip("'\"")
    rest = rest.lstrip(" \t")
    if rest.startswith("(") or rest.startswith(">("):
        return "("
    word = re.match(r"""[^\s;&|<>()]*""", rest).group(0)
    return word.strip("'\"") or "("


def stdout_safe(line: str, start: int, frames: list, after_guard: bool = False,
                outer_safe: bool = False, shadows=frozenset(), expanded: bool = False) -> bool:
    """Whether this command retains stdout. Apply its fd 1 and fd 2 redirections in order:
    stdout duplicated to stderr is protected only while both still name the same destination.
    A dup to fd 3+ is not proof of retention, including one saved by an earlier exec. A later
    pipeline stage or capture consumer runs after the block closes, so only a file retains its
    output there. Keep the surrounding capture/group and inherited-stdout rules where this
    command has no output redirection of its own."""
    piped = False
    fds = {1: ("stdout",), 2: ("stderr",)}
    # Include redirections before the helper, but not the commands inside a completed group
    # whose trailing redirections this recursive call is reading.
    scan_start = start if start and line[start - 1:start] in ("}", ")") else _command_start(line, start, frames)
    for i in range(scan_start, len(line)):
        stack, quote, escaped = _scan(line, i)
        if len(stack) < len(frames):
            break
        if escaped or len(stack) > len(frames):
            continue
        if piped and _word_start(line, i) and any(line.startswith(t, i + (line[i] in "'\"")) for t in LOG_TARGETS):
            return False
        if quote:
            continue
        ch, nxt = line[i], line[i + 1:i + 2]
        if ch == "#" and _word_start(line, i):
            break
        if ch in ";\n)" or (ch == "`" and frames and frames[-1][0] == "`") or (ch == "}" and _word_start(line, i)):
            break
        if ch == "|":
            if nxt == "|" or line[i - 1:i] == "|":
                break
            if line[i - 1:i] == ">":
                continue
            if line[i + 1:].lstrip(" \t").startswith("ci_log_guard"):
                return False
            piped = True
            fds = {1: ("stdout",), 2: ("stderr",)}
        elif ch == "&":
            if nxt == ">" or line[i - 1:i] in (">", "<", "&"):
                continue
            break
        elif ch == ">" and line[i - 1:i] not in (">", "<"):
            prefix = re.search(r"(?<!\S)([0-9]+)$", line[scan_start:i])
            fd = int(prefix.group(1)) if prefix else 1
            both = line[i - 1:i] == "&"
            target = _target(line, i)
            if target.startswith("&"):
                number = target[1:]
                if number.isdigit():
                    # A final self-dup of stdout is deliberately no evidence of retention.
                    destination = (("stdout",) if fd == 1 and number == "1" else
                                   fds.get(int(number), ("unknown",)))
                    if int(number) >= 3:
                        destination = ("unknown",)
                elif number == "-":
                    destination = ("file", i)
                elif fd == 1 and prefix is None:
                    destination, both = ("file", i), True  # `>& file` redirects both streams
                else:
                    destination = ("unknown",)
            else:
                descriptor = re.fullmatch(r"/(?:dev/(?:fd/)?|proc/self/fd/)([0-9]+)", target)
                if target in ("/dev/stdout", "/dev/stderr"):
                    destination = fds[1 if target == "/dev/stdout" else 2]
                elif descriptor:
                    destination = fds.get(int(descriptor.group(1)), ("unknown",))
                elif target == "(":
                    destination = ("unknown",)
                else:
                    destination = ("file", i)
            fds[fd] = destination
            if both:
                fds[1] = fds[2] = destination
    destination = fds[1]
    if destination[0] == "file":
        return True
    if destination[0] == "unknown":
        return False
    if destination == fds[2] and not (piped or after_guard):
        return True
    if destination != ("stdout",):
        return False
    if frames and frames[-1][0] in ("capture", "`"):
        return capture_safe(line, frames[-1], frames[:-1], outer_safe, shadows, expanded)
    if piped or not frames or frames[-1][0] not in ("brace", "subshell"):
        return outer_safe
    end = _close_of(line, frames[-1])
    return end > 0 and stdout_safe(line, end, frames[:-1], after_guard, outer_safe, shadows, expanded)


def _command_start(line: str, upto: int, frames: list) -> int:
    """The start of the simple command containing `upto`, at `frames`' depth (_scan).
    This includes redirections before a capture, not just those after its close."""
    start = frames[-1][1] + (2 if frames[-1][0] in ("capture", "parameter") else 1) if frames else 0
    for i in range(start, upto):
        stack, quote, escaped = _scan(line, i)
        if quote or escaped or [(kind, pos) for kind, pos, _ in stack] != frames:
            continue
        ch, nxt, before = line[i], line[i + 1:i + 2], line[i - 1:i]
        if ch in ";\n":
            start = i + 1
        elif ch == "|" and before != ">":
            start = i + 1 + (nxt in ("|", "&"))
        elif ch == "&" and before not in (">", "&", "|") and nxt != ">":
            start = i + 1 + (nxt == "&")
    return start


def process_input_owned(line: str, frame: tuple, frames: list, end: int, selected: str) -> bool:
    """Whether a process substitution is bound to the descriptor mapfile actually reads, with
    no later redirection of that descriptor before the command ends."""
    start = _command_start(line, frame[1], frames)
    binding = re.search(r"(?:(?<!\S)([0-9]+))?<\s*$", line[start:frame[1]])
    if not binding:
        return False
    descriptor = binding.group(1) or "0"
    if selected != descriptor:
        return False
    for i in range(end, len(line)):
        stack, quote, escaped = _scan(line, i)
        if len(stack) < len(frames):
            break
        if quote or escaped or [(kind, pos) for kind, pos, _ in stack] != frames:
            continue
        ch = line[i]
        if ch in ";\n|)" or ch == "&" and line[i - 1:i] not in ("<", ">"):
            break
        if ch in "<>" and line[i - 1:i] not in "<>":
            prefix = re.search(r"(?<!\S)([0-9]+)$", line[start:i])
            fd = prefix.group(1) if prefix else ("0" if ch == "<" else "1")
            if fd == descriptor:
                return False
    return True


def in_shell_text(context) -> bool:
    """Whether a command the scanner read stands in text a shell runs as code: a string it hands
    a shell (`bash -c`, eval, a trap, an alias's text), a here-document or here-string a shell
    reads, or text piped to one (shell_commands.Context's kinds), where a capture's value is code."""
    while context is not None and context.around:
        kind, context = context.around
        if kind in ("string", "<<", "<<<", "|"):
            return True
    return False


def bare(word: str, marker: str) -> bool:
    """Whether `marker` stands in `word` outside every frame _scan reads (a `${…}`, whose `:?`
    prints it and whose offset is arithmetic, a substitution, arithmetic or a subshell), so the
    text it marks is only matched or discarded as it is."""
    return not frames_at(word, word.index(marker))


def capture_safe(line: str, frame: tuple, frames: list, outer_safe: bool = False,
                 shadows=frozenset(), expanded: bool = False) -> bool:
    """Judge a capture's immediate consumer, not its later uses. Only assignment values,
    unevaluated declarations, printf -v's value arguments, retaining builtin input, routed
    consumers, the null command `:`'s arguments, a case command's word and patterns, which bash
    only matches, and the consumers judged by stdout_safe retain it; a capture in a text
    here-document's body bash expands is its writer's input. Unknown command words, arguments and
    redirection targets are not evidence of retention, nor is arithmetic, which evaluates the
    value as an expression and echoes it in its error, nor a value the outer shell expands into
    code a shell then reads (`expanded`: an unquoted here-document fed to a shell)."""
    end = _close_of(line, frame)
    if end < 0:
        return True
    marker = "__ci_log_guard_capture__"
    while marker in line:
        marker += "_"
    process = line[frame[1]] == "<"
    input_marker = marker + "_input"
    matched = []  # a case word or pattern of the text's own commands holds the capture
    readers = {}  # id of each command's words whose unquoted text here-document holds it -> delimiter

    class CaptureScanner(RawScanner):
        pending = ()  # (delimiter, Context of the command that wrote it) of each body skip_heredocs reads

        def end_word(self) -> None:
            if marker in self.word and (self.redirect_target == "herestring" or (process and self.redirect_target)):
                self.word = self.word.replace(marker, input_marker)
                self.redirect_target = False
            words, cases = self.words, self.cases
            super().end_word()
            if (self.cases > cases and marker in words[-2] and bare(words[-2], marker)
                    and not expanded and not in_shell_text(self.context)):
                matched.append(True)

        def read_pattern(self, text: str, i: int) -> int:
            resume = super().read_pattern(text, i)
            if (self.pattern is not None and marker in self.pattern_text and bare(self.pattern_text, marker)
                    and not expanded and not in_shell_text(self.context)):
                matched.append(True)
            return resume

        def skip_heredocs(self, text: str, i: int, closer: str = "", runs_output: bool = False) -> int:
            self.pending = [(delimiter, self.heredoc_contexts[n] if n < len(self.heredoc_contexts) else self.context)
                            for n, (delimiter, _, _) in enumerate(self.heredocs)]
            return super().skip_heredocs(text, i, closer, runs_output)

        def scan_substitutions(self, text: str, around: tuple | None = None) -> None:
            # A text here-document's body that bash expands and that holds the capture is input to
            # the command that wrote it (skip_heredocs), read as a here-string's word is.
            if around and around[0] == "<<" and marker in text:
                delimiter = next((found for found, writer in self.pending if writer is around[1]), None)
                for _, command in self.commands:
                    if delimiter is not None and getattr(command, "context", None) is around[1]:
                        command.append(input_marker)
                        readers[id(command)] = delimiter
            super().scan_substitutions(text, around)

        def record(self, words: list) -> None:
            inputs = [word for word in words if input_marker in word]
            words = [word for word in words if input_marker not in word]
            # RawScanner sheds assignment prefixes. Keep their marked values as a separate
            # observation, including a command that consists only of assignments.
            assignments = []
            for word in words:
                if word in KEYWORDS:
                    continue
                if not ASSIGNMENT.match(word):
                    break
                if marker in word:
                    assignments.append(word)
            if assignments:
                self.commands.append((False, ["__assignment__", *assignments]))
            start = len(self.commands)
            super().record(words)
            for _, command in self.commands[start:]:
                command.extend(inputs)

    marked = line[:frame[1]] + marker + line[end:]
    observed = False
    for routed, words in commands(marked, CaptureScanner):
        if not any(marker in word for word in words):
            continue
        observed = True
        if routed:
            if process:
                return False  # concurrent guards can end each other's stop state
            continue
        input_read = any(input_marker in word for word in words)
        delimiter = readers.get(id(words))
        literal = not expanded and not in_shell_text(getattr(words, "context", None))
        for routed, command in run_commands(words):
            if not any(marker in word for word in command):
                continue
            if routed:
                if process:
                    return False
                continue
            explicit_builtin = False
            while command[:1] == ["builtin"]:
                explicit_builtin = True
                command = command[1:]
                if command[:1] == ["--"]:
                    command = command[1:]
            if not command:
                return False
            name = command[0]
            if not explicit_builtin and name in shadows:
                return False
            if name == "__assignment__":
                if any(not re.match(r"^[A-Za-z_][A-Za-z0-9_]*(?:\[[^]]*\])?\+?=", word)
                       or marker in word.split("=", 1)[0] for word in command[1:]):
                    return False
                continue
            if name == ":" and literal and not (input_read or process) and all(
                    word in words and bare(word, marker) for word in command if marker in word):
                continue  # the null command expands its arguments and prints nothing
            if name in ("declare", "local", "typeset", "export", "readonly"):
                flags = "".join(word[1:] for word in command[1:] if word.startswith(("-", "+")))
                if any(flag in flags for flag in "inpflFu"):
                    return False
                values = [word for word in command[1:] if marker in word]
                if not values or any(not ASSIGNMENT.match(word) or marker in word.split("=", 1)[0] for word in values):
                    return False
                continue
            if input_read and name in ("read", "mapfile", "readarray"):
                retaining, selected = True, "0"
                options = iter(command[1:])
                for option in options:
                    if input_marker in option:
                        continue
                    if option in ("-", "--") or not option.startswith("-"):
                        break
                    for at, flag in enumerate(option[1:], 1):
                        if flag == "C" or process and (name == "read" or flag == "n"):
                            retaining = False
                        if flag in ("adnNptu" if name == "read" else "dnOsuCc"):
                            value = option[at + 1:] or next(options, "")
                            if flag == "u":
                                selected = value
                            break
                if process:
                    retaining &= name != "read" and process_input_owned(line, frame, frames, end, selected)
                if retaining:
                    continue
                return False
            if named_program(name, {"echo", "printf"}):
                command = [name.rsplit("/", 1)[-1]] + command[1:]
                if command[0] == "printf" and command[1:2] == ["--"]:
                    command = command[:1] + command[2:]
                if command[:2] == ["printf", "-v"]:
                    if len(command) < 4 or any(marker in word for word in command[2:4]):
                        return False
                    continue
            if marker in printed_text(command) or input_read or process:
                start, at = (_command_start(line, frame[1], frames), frames) if delimiter is None else \
                    heredoc_writer(line, frame[1], delimiter)
                if start < 0 or not stdout_safe(line, start, at, after_guard=True, outer_safe=outer_safe,
                                                shadows=shadows, expanded=expanded):
                    return False
                continue
            return False
    return observed or bool(matched)


def heredoc_writer(line: str, upto: int, delimiter: str) -> tuple:
    """(start, frames) of the command whose unquoted `<<delimiter` (or `<<-`) is the last one
    outside quotes before `upto`, the command a here-document body there is the input of; or
    (-1, []) when the line holds none."""
    found = None
    for match in re.finditer(r"(?<!<)<<-?[ \t]*" + re.escape(delimiter) + r"(?=$|[\s;&|<>()])", line[:upto]):
        _, quote, escaped = _scan(line, match.start())
        if not quote and not escaped:
            found = match.start()
    if found is None:
        return -1, []
    at = frames_at(line, found)
    return _command_start(line, found, at), at


# The assignment word just before an array's `(`: `a=`, `a+=`, `a[1]=`, at a word's start.
ARRAY_VALUES_OPEN = re.compile(r"(?:^|[\s;&|(])[A-Za-z_][A-Za-z0-9_]*(?:\[[^]]*\])?\+?=$")

# Names trusted only when this text has not given them another meaning. A definition in another
# file is outside this local guarantee; explicit `builtin read` still selects the builtin. Bash
# also lets a function or an alias take the null command's name (`:() { …; }`).
CONSUMERS = {"read", "mapfile", "readarray", "cat", "echo", "printf", ":"}
FUNCTION_DEFINITION = re.compile(r"(?<![\w-])(?:(function)[ \t]+)?([A-Za-z_][A-Za-z0-9_]*|:)"
                                 r"[ \t]*(\([ \t]*\))?[ \t]*(?=\{)")


def function_definitions(text: str) -> list:
    """The literal function definitions of this text, excluding comments and quoted text."""
    found = []
    for match in FUNCTION_DEFINITION.finditer(text):
        if not (match[1] or match[3]) or not _word_start(text, match.start()):
            continue
        _, quote, escaped = _scan(text, match.start())
        if not quote and not escaped:
            found.append(match)
    return found


@functools.lru_cache(maxsize=256)
def shadowed_commands(text: str) -> frozenset:
    found = {match[2] for match in function_definitions(text)}
    # Let the shared scanner read alias quoting and multiple definitions on an alias command.
    if "alias" in text:
        scanner = Scanner()
        scanner.scan(text)
        found.update(scanner.aliases)
    return frozenset(CONSUMERS.intersection(found))


PROTECTED = {*WRAPPERS, "ci_log_token", "ci_log_block_open", "ci_log_block_close", *GH_READ}
INLINE_STDERR = r'''ci_log_guard_stderr() {
local t s=0
t=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')
[ "${#t}" -eq 32 ] || return 1
printf '\n::stop-commands::%s\n' "$t" >&2
"$@" || s=$?
printf '\n::%s::\n' "$t" >&2
return "$s"
}'''
INLINE_GUARD = 'ci_log_guard() { ci_log_guard_stderr "$@" >&2; }'


def invalid_guard_definitions(text: str) -> list:
    """Protected definitions outside the libraries must be exact copies of the inline template.
    Read every literal shell string too, through the same scanner, not a second shell parser."""
    invalid = []

    class Definitions(Scanner):
        def scan(self, source):
            for match in function_definitions(source):
                name = match[2]
                if name not in PROTECTED:
                    continue
                lines = [line.strip() for line in source[match.start():].splitlines()]
                template = INLINE_STDERR.splitlines() if name == "ci_log_guard_stderr" else [INLINE_GUARD]
                if name not in WRAPPERS or lines[:len(template)] != template:
                    if name not in invalid:
                        invalid.append(name)
            return super().scan(source)

    Definitions().scan(text)
    return invalid


def xtrace_flags(words: list) -> bool:
    """Literal short flags enabling xtrace, or `-o xtrace`, before a shell's script."""
    options = iter(words)
    for word in options:
        if word == "--" or not word.startswith(("-", "+")):
            break
        if word.startswith("--"):
            continue
        if word.startswith("-") and "x" in word[1:]:
            return True
        if word[-1:] in ("o", "O"):
            value = next(options, "")
            if word.startswith("-") and word.endswith("o") and value == "xtrace":
                return True
    return False


def literal_xtrace(text: str) -> bool:
    found = []

    class Tracing(Scanner):
        def record(self, words):
            probe = list(words)
            if any(word.startswith("SHELLOPTS=") and "xtrace" in word.split("=", 1)[1].split(":") for word in probe):
                found.append(True)
            shed_prefix(probe, KEYWORDS, runners=())
            while probe and named_program(probe[0], RUNNERS):
                strip_runner(probe)
            if probe and (probe[0] == "set" or named_program(probe[0], STDIN_SHELLS)) and xtrace_flags(probe[1:]):
                found.append(True)
            super().record(words)

    Tracing().scan(text)
    return bool(found)


def loose_stderr_guards(run: str, bindings=None, source_exports=None) -> list:
    """Each call of STDERR_CALL whose stdout reaches the log outside its block, as (helper, line).
    The shared scanner reads shell strings and shell-fed here-documents as runs of their own.
    Each substitution in an expanding text here-document is input to its original consumer, read
    as a here-string so capture_safe applies that consumer's retention and stdout rules.
    Literal here-document bodies and quoted strings no shell runs stay unread. Fresh shells
    inherit exported bindings only; any source, definition or unknown code keeps bindings possible.
    Origin markers keep each script's enclosing stdout consumer visible across quote removal.
    A supplied `bindings` state seeds possible inherited exports and receives those this run sets.
    `source_exports` supplies a sourced file's boolean summary to the current shell's bindings."""
    if bindings is None and source_exports is None and not any(helper in run for helper in ("ci_log_guard_stderr", *GH_READ)):
        return []
    loose = []
    origin_prefix = "__ci_log_guard_origin_"
    while origin_prefix in run:
        origin_prefix += "_"
    origins = []

    def mark(call):
        if run[call.end():].startswith(("(", "{")):
            return call.group(0)
        marker = f"{origin_prefix}{len(origins)}__"
        origins.append(marker)
        return call.group(0) + marker + " "

    marked = STDERR_CALL.sub(mark, run)

    class StderrScanner(RawScanner):
        def __init__(self) -> None:
            super().__init__()
            # Judge whole runs, not substitutions alone, and emit nothing during collecting passes.
            self.read_run = False
            self.report = True
            self.body_ranges = []
            self.heredoc_targets = []
            self.heredoc_context = None
            self.fresh_shell = False
            self.bindings = {"local": True, "exported": False}
            self.shadows = set()
            # Whether the outer shell expands this run's substitutions before a shell reads it as
            # code (an unquoted here-document fed to a shell, or text inside one): a capture's
            # value is then code, not what the consumer it stands before reads.
            self.expanded = False
            self.quoted_bodies = []  # whether each here-document body pending has a quoted delimiter
            self.parent = None
            self.parent_at = None
            self.text = ""

        def child(self):
            part = super().child()
            part.parent = self
            if self.heredoc_context is not None:
                part.parent_at = self.heredoc_context[3][0][0]
            part.bindings = self.bindings
            part.shadows = self.shadows
            part.expanded = self.expanded
            part.report = self.report and not self.collecting
            part.read_run = self.heredoc_context is not None
            return part

        def part(self, kind: str, context):
            part = super().part(kind, context)
            if kind == "<<" and self.heredoc_context is not None:
                # A body read as a shell's script (skip_heredocs), in the pending bodies' order; a
                # body whose delimiter's quoting is unknown reads as unquoted.
                part.expanded = part.expanded or not (self.quoted_bodies.pop(0) if self.quoted_bodies else False)
            return part

        def string_scanner(self):
            part = super().string_scanner()
            part.parent = self
            part.bindings = ({"local": self.bindings["exported"], "exported": self.bindings["exported"]}
                             if self.fresh_shell else self.bindings)
            part.shadows = self.shadows
            part.expanded = self.expanded
            part.report = self.report and not self.collecting
            part.read_run = True
            return part

        def retained_stdout(self, marker: str) -> bool:
            if self.parent is None or not marker:
                return False
            parent = self.parent
            at = self.parent_at if self.parent_at is not None else parent.text.find(marker)
            inherited = parent.retained_stdout(marker)
            if at < 0:
                return inherited
            text = parent.text
            for left, right in reversed(parent.body_ranges):
                text = text[:left] + "".join("\n" if ch == "\n" else " " for ch in text[left:right]) + text[right:]
            read, start, _, frames = command_context(text, at, at, parent.line_quotes)
            executable = False
            for routed, words in commands(read):
                if routed and any(marker in word and marker != word for word in words):
                    return True
                runs = [(routed, words)] if routed else run_commands(words)
                executable = executable or any(routed and marker in words for routed, words in runs)
            if not executable:
                return inherited
            return stdout_safe(read, _command_start(read, start, frames), frames, after_guard=True,
                               outer_safe=inherited, shadows=self.shadows, expanded=parent.expanded)

        def is_function_name(self) -> bool:
            found = super().is_function_name()
            if found:
                self.bindings["local"] = True
            return found

        def record(self, words: list) -> None:
            probe = list(words)
            shed_prefix(probe, KEYWORDS, runners=())
            same_shell = True
            while probe:
                if probe[0] == "builtin":
                    probe.pop(0)
                    if probe[:1] == ["--"]:
                        probe.pop(0)
                elif named_program(probe[0], RUNNERS):
                    if probe[0] not in ("command", "time") or (
                            probe[0] == "command" and probe[1:2] and probe[1] in ("-v", "-V")):
                        same_shell = False
                    strip_runner(probe)
                else:
                    break
            if any(word.startswith(("BASH_ENV", "BASH_FUNC_")) for word in words):
                self.bindings["local"] = self.bindings["exported"] = True
            if probe and (probe[0] in (".", "source", "eval") or "$" in probe[0] or "`" in probe[0]
                          or "function" in words):
                self.bindings["local"] = True
            if probe and probe[0] in ("export", "declare", "typeset"):
                flags = "".join(word[1:] for word in probe[1:] if word.startswith("-") and not word.startswith("--"))
                if "f" in flags and (probe[0] == "export" or "x" in flags):
                    self.bindings["exported"] = True
            self.fresh_shell = bool(probe and named_program(probe[0], STDIN_SHELLS))
            # source reads a file, not a -c string; its unresolved bindings stay possible.
            if probe and (probe[0] == "." or named_program(probe[0], {"source"})):
                self.bindings["local"] = True
                if same_shell and source_exports is not None:
                    arguments = probe[1:]
                    if arguments[:1] == ["--"]:
                        arguments = arguments[1:]
                    self.bindings["exported"] |= source_exports(
                        arguments[0] if arguments else "", self.bindings["exported"])
                return
            start = len(self.commands)
            super().record(words)
            found = self.commands[start:]
            del self.commands[start:]
            for routed, command in found:
                if routed:
                    self.commands.append((True, command))
                else:
                    self.commands += run_commands(command, self)

        def read_heredoc(self, text: str, i: int) -> int:
            before = len(self.heredocs)
            end = super().read_heredoc(text, i)
            if len(self.heredocs) > before:
                self.heredoc_targets.append((i - 2, end))
            return end

        def skip_heredocs(self, text: str, i: int, closer: str = "", runs_output: bool = False) -> int:
            start = text.rfind("\n", 0, i - 1) + 1
            self.heredoc_context = (text, start, i - 1, self.heredoc_targets, len(self.bodies))
            self.heredoc_targets = []
            self.quoted_bodies = [quoted for _, _, quoted in self.heredocs]
            end = super().skip_heredocs(text, i, closer, runs_output)
            self.body_ranges.append((i, end))
            self.heredoc_context = None
            return end

        def scan_substitutions(self, text: str, around: tuple | None = None) -> None:
            if self.heredoc_context is None:
                super().scan_substitutions(text, around)
                return
            if not self.report or self.collecting:
                return
            source, start, end, targets, before = self.heredoc_context
            left, right = targets[len(self.bodies) - before - 1]
            # A writer inside a substitution of this text writes into that substitution, whose
            # consumer retained_stdout reads from the writer's `<<`; one outside writes where this
            # text's own consumer reads.
            nested = any(kind in ("capture", "`") for kind, _ in frames_at(source, left))
            for inner in substitutions(text):
                # Replace only this input redirection, keeping its command, pipes and stdout.
                part = self.child()
                part.parent, part.parent_at = (self, left) if nested else (self.parent, self.parent_at)
                part.scan(source[start:left] + '<<< "$(' + inner + ')"' + source[right:end])

        def scan(self, text: str) -> list:
            self.text = text
            self.shadows.update(shadowed_commands(text))
            found = super().scan(text)
            if self.read_run and self.report and self.bindings["local"] and not self.collecting:
                for start, end in reversed(self.body_ranges):
                    text = text[:start] + "\n" * text.count("\n", start, end) + text[end:]
                marker = next((marker for marker in origins if marker in text), "")
                loose.extend(loose_stderr_lines(text, self.line_quotes, self.retained_stdout(marker), self.shadows,
                                                self.expanded))
            return found

    scanner = StderrScanner()
    if bindings is not None:
        bindings["exported"] = bindings["exported"] or scanner.bindings["exported"]
        scanner.bindings = bindings
    scanner.read_run = True
    scanner.scan(EXPRESSION.sub("EXPR", marked).replace("\\\n", " "))
    for marker in origins:
        loose = [(helper, line.replace(marker + " ", "").replace(marker, "").strip(" \t")) for helper, line in loose]
    return loose


def command_context(text: str, at: int, after: int, starts: dict) -> tuple:
    """The source span, local indexes and frames of a command, keeping multiline captures and
    quoted script arguments whole so their consumers' redirections remain visible."""
    stack = _scan(text, at)[0]
    capture = next(((kind, pos) for kind, pos, _ in stack if kind in ("capture", "`")), None)
    left = text.rfind("\n", 0, capture[1] if capture else at) + 1
    number = text.count("\n", 0, left)
    while left and starts.get(number):
        left = text.rfind("\n", 0, left - 1) + 1
        number -= 1
    opened = starts.get(number, "")
    read = opened + text[left:]
    start, end = at - left + len(opened), after - left + len(opened)
    frames = frames_at(read, start)
    outer = next((frame for frame in frames if frame[0] in ("capture", "`")), None)
    close = _close_of(read, outer) if outer else end
    last = read.find("\n", max(end, close))
    while last >= 0 and starts.get(number + read.count("\n", 0, last) + 1):
        last = read.find("\n", last + 1)
    return (read[:last] if last >= 0 else read), start, end, frames


def loose_stderr_lines(text: str, starts: dict, outer_safe: bool = False, shadows=frozenset(),
                       expanded: bool = False) -> list:
    """The loose calls in a run whose here-document bodies are blanked and whose starting quotes
    the shared scanner supplies. Backslash continuations are joined before scanning.
    Each call is judged by its own command; quoted or escaped text runs no call.
    A call among an array's values (`a=(ci_log_guard_stderr curl …)`) is loose wherever it stands:
    it runs where `"${a[@]}"` stands, which this reader does not follow."""
    loose = []
    for call in STDERR_CALL.finditer(text):
        stack, quote, escaped = _scan(text, call.start())
        if quote or escaped:
            continue
        read, _, end, frames = command_context(text, call.start(), call.end(), starts)
        right = text.find("\n", call.end())
        line = text[text.rfind("\n", 0, call.start()) + 1:right if right >= 0 else len(text)]
        marker = "__ci_log_guard_call__"
        while marker in read:
            marker += "_"
        if any(not routed and marker in words and guard_behind_runner(words)
               for routed, words in commands(read[:end] + marker)):
            # A program runner cannot invoke the function; read() reports that failure separately.
            continue
        captured = any(kind in ("capture", "`") for kind, _ in frames)
        if not captured and any(kind == "subshell" and ARRAY_VALUES_OPEN.search(read[:pos])
                                for kind, pos in frames):
            loose.append((call.group(0).strip(" \t"), line.strip(" \t")))
            continue
        if not stdout_safe(read, end, frames, outer_safe=outer_safe, shadows=shadows, expanded=expanded):
            loose.append((call.group(0).strip(" \t"), line.strip(" \t")))
    return loose


# The commands that run the words after them are shell_commands.RUNNERS, which the here-document
# reader shares: a runner one of them reads and the other misses is a command one check passes.
# find runs the words after each of these, up to `;` or `+`.
FIND_EXEC = ("-exec", "-execdir", "-ok", "-okdir")


def run_commands(words: list, within=None) -> list:
    """(routed, words) for each command the words run: past each of RUNNERS with its options,
    through a shell's `-c` script or the script it is handed and eval's words (command_of reads
    through the interpreter and its flags), and behind find's -exec. RawScanner keeps guards in
    shell strings routed. A scanner `within` can also judge those strings' original text."""
    words = list(words)
    while words and named_program(words[0], RUNNERS):
        if words[0].rsplit("/", 1)[-1] == "command" and words[1:2] and words[1] in ("-v", "-V"):
            return []
        runner = strip_runner(words)
        # env accepts names that are not shell identifiers, including BASH_FUNC_name%%.
        while runner == "env" and words and "=" in words[0] and not words[0].startswith("="):
            words.pop(0)
        if runner == "flock" and len(words) > 1 and words[0] in ("-c", "--command"):
            # flock [options] <lock file> -c <string> runs the string as sh -c does.
            return run_commands(["sh", "-c", words[1]], within)
    if not words:
        return []
    if words[0].rsplit("/", 1)[-1] == "harness-pool.sh" and words[1:2] == ["start"]:
        # The pool's script and the command it queues both run in this directory, with output
        # copied to the log: start [--minutes <n>] <name> <command>...
        rest = words[2:]
        if rest[:1] == ["--minutes"]:
            rest = rest[2:]
        return [(False, words[:1])] + run_commands(rest[1:], within)
    if words[0].rsplit("/", 1)[-1] == "gotestsum" and "--" in words:
        separator = words.index("--")
        if "--raw-command" in words[1:separator]:
            return run_commands(words[separator + 1:], within)
    if named_program(words[0], INTERPRETERS) or words[0] == "eval":
        found = []
        if within is not None:
            within.fresh_shell = named_program(words[0], STDIN_SHELLS)
        for inner in command_of(list(words), within or RawScanner()):
            routed, command = inner if isinstance(inner, tuple) else (False, inner)
            if routed:
                found.append((True, command))
            elif command != words:
                found.extend(run_commands(command, within))
        return found
    if words[0].rsplit("/", 1)[-1] == "find":
        return [run for i, word in enumerate(words) if word in FIND_EXEC for run in run_commands(words[i + 1:], within)]
    return [(False, words)]


def client_of(runs: list) -> str:
    """The client of NETWORK an unrouted command from run_commands runs against a server, or ''.
    A bunx that runs Playwright is read as Playwright; an npx is npx, whatever it runs."""
    for routed, run in runs:
        if routed:
            continue
        if run[0].rsplit("/", 1)[-1] == "bunx" and len(run) > 1 and run[1].startswith("playwright"):
            run = ["playwright"] + run[2:]
        client = run[0].rsplit("/", 1)[-1]
        if client not in NETWORK:
            continue
        subcommands = NETWORK[client]
        if subcommands is None:
            return client
        rest = run[1:]
        while rest and rest[0].startswith("-"):
            flag = rest.pop(0)
            if flag in VALUED.get(client, ()) and rest:
                rest.pop(0)
        if rest and rest[0] in subcommands:
            if client == "git" and rest[0] == "remote" and git_remote_is_local(rest[1:]):
                continue
            return client
    return ""


def git_remote_is_local(rest: list) -> bool:
    """Whether `git remote REST` touches only the repository's config: a subcommand of
    GIT_REMOTE_LOCAL, and for `add` no -f or --fetch (a short-option cluster holding f counts)."""
    if not rest or rest[0] not in GIT_REMOTE_LOCAL:
        return False
    if rest[0] == "add":
        return not any(word == "--fetch" or (word.startswith("-") and not word.startswith("--") and "f" in word[1:])
                       for word in rest[1:])
    return True


def guard_behind_runner(words: list) -> str:
    """The first runner of RUNNERS before a ci_log_guard or ci_log_guard_stderr in the words that
    runs a program, or '' when the words reach no guard that way. The guards are shell functions
    ci-log-guard.sh defines, and env, xargs, nohup, timeout, nice, setsid, sudo, exec, command and
    the rest run a program, so a guard behind one is a step that cannot run (`xargs: ci_log_guard:
    No such file or directory`), not a guarded one. Only the bare reserved word `time` times the
    shell's own pipeline, function and all; `command -v` looks a name up and runs nothing."""
    words = list(words)
    behind = ""
    while words and named_program(words[0], RUNNERS):
        if words[0].rsplit("/", 1)[-1] == "command" and words[1:2] and words[1] in ("-v", "-V"):
            return ""
        if words[0] != "time" and not behind:
            behind = words[0].rsplit("/", 1)[-1]
        strip_runner(words)
    return behind if words and words[0] in WRAPPERS else ""


def run_setting(document: dict, holder: dict, step: dict, key: str):
    """The step's `key` of `run:` settings (`shell`, `working-directory`), else its job's
    `defaults.run`, else the workflow's, as GitHub resolves it; None where none sets it."""
    return step.get(key) or ((holder.get("defaults") or {}).get("run") or {}).get(key) \
        or ((document.get("defaults") or {}).get("run") or {}).get(key)


def helper_environment(*holders) -> bool:
    """Whether YAML environments can supply Bash startup bindings. Unknown mappings or names
    keep bindings possible; values and overrides need no evaluation to retain that possibility."""
    for holder in holders:
        environment = holder.get("env")
        if environment is None:
            continue
        if not isinstance(environment, dict):
            return True
        if any(not isinstance(name, str) or name == "BASH_ENV" or name.startswith("BASH_FUNC_")
               or "${{" in name for name in environment):
            return True
    return False


def shell_of(document: dict, holder: dict, step: dict):
    shell = run_setting(document, holder, step, "shell")
    return str(shell).split()[0].rsplit("/", 1)[-1] if shell else None


def workdir_of(document: dict, holder: dict, step: dict):
    """The directory a step runs in, from the repository root, or None where an expression names it."""
    given = str(run_setting(document, holder, step, "working-directory") or ".")
    given = re.sub(r"^\$\{\{\s*github\.workspace\s*\}\}", ".", given)
    return None if "${{" in given else os.path.normpath(given)


# A script named from a directory a variable or a substitution holds: `"$script_dir/x.sh"`,
# `"$(dirname "$0")/x.sh"`, `"$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)/x.sh"`. The
# scanner keeps a variable as written and a substitution as a lone `$` (or a backtick).
FROM_DIRECTORY = re.compile(r"(?:\$\{?[A-Za-z_][A-Za-z0-9_]*(?:\[[^]]*\])?\}?|\$|`)(/[^$`*?\[~]+\.sh)")
# A variable a script sets to a directory under another one, `drivers="${script_dir}/role-takeover"`,
# which a script path after it is read through (subdirectories).
SUBDIRECTORY = re.compile(r"(?m)^[ \t]*(?:(?:readonly|local|export|declare(?:[ \t]+-\w+)?)[ \t]+)?"
                          r"([A-Za-z_][A-Za-z0-9_]*)=\"?\$\{?[A-Za-z_][A-Za-z0-9_]*\}?(/[^\"$`\s;&|]+)\"?[ \t]*$")


def subdirectories(text: str) -> dict:
    """{a variable of `text` set to a directory under another variable: that directory's path below
    it} (SUBDIRECTORY)."""
    return {name: below.rstrip("/") for name, below in SUBDIRECTORY.findall(text)}


def above(directory: str) -> list:
    """`directory` and each directory above it, to the repository root."""
    found = [directory]
    while directory not in (".", ""):
        directory = os.path.dirname(directory) or "."
        found.append(directory)
    return found


def script_path(word: str, workdir, action, own, moved=(), below=None) -> tuple:
    """(the shell script of this repository a command's first word names, as a path from the
    repository root, or ''; whether the word names a script, a word ending in .sh, that it could
    not find). `$GITHUB_WORKSPACE/` names the root and `$GITHUB_ACTION_PATH/` the composite
    action's directory (`action`, None outside one); any other relative path is read from
    `workdir` (None: not known), else from each directory a `cd` of the same text moves to
    (`moved`), else from `own`, the directory of the script the word is in, and each directory
    above it (a script that runs `cd "$(dirname "$0")/.."` first names its neighbours from there).
    A path after a variable or a substitution (FROM_DIRECTORY) is read from `own` (the step's
    directory for a step) and each directory above it to the repository root: the directory the
    variable holds is one of those wherever this repository's scripts compute it. A variable
    `below` maps to a directory under another is read as that directory."""
    for prefix, base in (("$GITHUB_WORKSPACE/", "."), ("${GITHUB_WORKSPACE}/", "."),
                         ("$GITHUB_ACTION_PATH/", action), ("${GITHUB_ACTION_PATH}/", action)):
        if word.startswith(prefix):
            word, workdir = word[len(prefix):], base
            break
    candidates = []
    computed = FROM_DIRECTORY.fullmatch(word)
    if computed and own is not None:
        name = re.match(r"\$\{?([A-Za-z_][A-Za-z0-9_]*)", word)
        rest = computed.group(1)[1:]
        if name and name.group(1) in (below or {}):
            rest = below[name.group(1)].lstrip("/") + "/" + rest
        candidates = [os.path.normpath(os.path.join(directory, rest)) for directory in above(own)]
    elif workdir is not None and word and not any(c in word for c in "$`*?[~") and not word.startswith("/"):
        if "/" in word or word.endswith(".sh"):  # a bare name other than x.sh is looked up on PATH
            candidates += [os.path.normpath(os.path.join(base, word))
                           for base in (workdir, *moved, *(above(own) if own is not None else ()))]
    for path in candidates:
        if path.endswith(".sh") and not path.startswith("..") and not os.path.isabs(path) and os.path.isfile(path):
            return path, False
    return "", word.endswith(".sh")


def is_script(job: str, label: str) -> bool:
    """Whether a finding's (job, step) is a script's own, which names neither."""
    return (job, label) == ("-", "-")


def subject(file: str, job: str, label: str) -> str:
    """How a problem names where its command is: a step, or a script and the first step that runs it."""
    if not is_script(job, label):
        return f"job {job} step \"{label}\""
    by_file, by_job, by_label = scripts[file]
    return f"the script {file} (job {by_job} step \"{by_label}\" of {by_file} runs it)"


def queue_bindings(index: int) -> None:
    """Schedules a read whose possible bindings or sourced-file summaries strengthen."""
    if index not in binding_queued:
        binding_queued.add(index)
        binding_queue.append(index)


def read(text: str, key: tuple, workdir, action, runner: tuple, own, inherited: bool = False) -> int:
    """Read each (script, working directory, composite action) context depth first, preserving
    the first runner's diagnostics and one set of environment-independent findings per script.
    `inherited` seeds possible exported startup bindings in this context."""
    text = EXPRESSION.sub("EXPR", text)
    index = len(binding_reads)
    entry = {"text": text, "key": key, "workdir": workdir, "action": action, "runner": runner, "own": own,
             "inherited": inherited, "exported": False, "children": [], "source_callers": []}
    binding_reads.append(entry)
    if key[0] in scripts:
        script_reads[(key[0], workdir, action)] = index
    first_read = key[0] not in scripts or key not in read_keys
    read_keys.add(key)
    if first_read:
        if key[0] not in (".github/scripts/ci-log-guard.sh", ".github/scripts/gh-read.sh"):
            definitions.extend(key + (name,) for name in invalid_guard_definitions(text))
        if STDERR_CALL.search(text) and literal_xtrace(text):
            tracing.add(key)
    found = commands(text)
    below = subdirectories(text)
    # The directories a literal `cd` of this text moves to, from where it runs: a relative script
    # path after it is read from there too (script_path).
    moved = [os.path.normpath(os.path.join(workdir or ".", words[1])) for _, words in found
             if len(words) == 2 and words[0] == "cd" and not any(c in words[1] for c in "$`*?[~")
             and not words[1].startswith("/")]
    entry["moved"], entry["below"] = moved, below
    for routed, words in found:
        if routed:
            continue
        behind = guard_behind_runner(words)
        if behind and first_read:
            unrunnable.append(key + (behind, " ".join(words)))
        runs = run_commands(words)
        client = client_of(runs)
        if client and first_read:
            findings.setdefault(key + (client,), []).append(
                (words.identity() if isinstance(words, Words) else " ".join(words), " ".join(words)))
        for routed, run in runs:
            if routed:
                continue
            script, missed = script_path(run[0], workdir, action, own, moved, below)
            if missed:
                unresolved.add((key[0], run[0]))
            if script:
                child = read_script(script, workdir, action, runner, inherited)
                if child not in entry["children"]:
                    entry["children"].append(child)
    queue_bindings(index)
    return index


def read_script(script: str, workdir, action, runner: tuple, inherited: bool) -> int:
    """Read a script in each resolution context, upgrading that context's inherited bindings.
    Registering the context in read() before following its children also terminates source cycles."""
    scripts.setdefault(script, runner)
    context = (script, workdir, action)
    if context not in script_reads:
        with open(script, errors="replace") as handle:
            return read(handle.read(), (script, "-", "-"), workdir, action, runner, os.path.dirname(script), inherited)
    index = script_reads[context]
    if inherited and not binding_reads[index]["inherited"]:
        binding_reads[index]["inherited"] = True
        queue_bindings(index)
    return index


def read_bindings() -> None:
    """Propagates possible startup exports down script calls and back through source edges only.
    Each inherited/exported bit strengthens once; changed source summaries revisit their callers.
    Ordinary subprocess exports never flow back to the caller."""
    while binding_queue:
        index = binding_queue.popleft()
        binding_queued.remove(index)
        entry = binding_reads[index]

        def source_exports(word: str, inherited: bool) -> bool:
            script, missed = script_path(word, entry["workdir"], entry["action"], entry["own"],
                                         entry["moved"], entry["below"])
            if missed:
                unresolved.add((entry["key"][0], word))
            if not script:
                return True
            source = read_script(script, entry["workdir"], entry["action"], entry["runner"], inherited)
            callers = binding_reads[source]["source_callers"]
            if index not in callers:
                callers.append(index)
            return binding_reads[source]["exported"]

        bindings = {"local": True, "exported": entry["inherited"]}
        calls = loose_stderr_guards(entry["text"], bindings, source_exports)
        # Contexts can find the same source call. Report the greatest multiplicity any context
        # observes, not one duplicate diagnostic per context or fixed-point visit.
        for call, count in Counter(calls).items():
            identity = entry["key"] + call
            if count > reported_calls[identity]:
                loose.extend([identity] * (count - reported_calls[identity]))
                reported_calls[identity] = count
        if bindings["exported"] and not entry["exported"]:
            entry["exported"] = True
            for caller in entry["source_callers"]:
                queue_bindings(caller)
        if entry["exported"]:
            for child in entry["children"]:
                if not binding_reads[child]["inherited"]:
                    binding_reads[child]["inherited"] = True
                    queue_bindings(child)


def writes_startup_environment(index: int, seen=None) -> bool:
    """A literal startup-binding write to GITHUB_ENV in this step or a script it reaches.
    The runner loads it for following steps of this job, never a prior step or another job."""
    seen = set() if seen is None else seen
    if index in seen:
        return False
    seen.add(index)
    entry = binding_reads[index]
    if re.search(r"\$(?:GITHUB_ENV\b|\{GITHUB_ENV\})", entry["text"]) and re.search(
            r"\bBASH_(?:ENV\b|FUNC_)", entry["text"]):
        return True
    return any(writes_startup_environment(child, seen) for child in entry["children"])


files = sorted(p for p in Path(".github/workflows").iterdir() if p.suffix in (".yaml", ".yml"))
files += sorted(p for p in Path(".github/actions").glob("**/action.y*ml"))
# (file, job, step, client) -> [(identity, command text)]: allow rows name each command's identity
# (Words.identity) separately.
findings = {}
loose = []  # (file, job, step, helper, line): a call of STDERR_CALL whose stdout reaches the log
unrunnable = []  # (file, job, step, runner, line): a guard behind a runner that runs a program
scripts = {}  # each script read -> (file, job, step) of the first step that runs it
binding_reads = []  # each step or script, its binding summary and its script/source edges
script_reads = {}  # (resolved script, working directory, composite action) -> its read
read_keys = set()  # script-independent findings already recorded under this diagnostic key
reported_calls = Counter()
definitions = []  # (file, job, step, protected name) with an unverified definition
tracing = set()  # diagnostic keys containing a stderr-only call and literal xtrace
binding_queue = deque()
binding_queued = set()
unresolved = set()  # (the file, a word naming a script this check found no file for)
unread = 0
unloaded = []  # an ::error line for each file that is not YAML this check can read
for path in files:
    try:
        document = yaml.load(path.read_text(), Loader=UniqueKeyLoader) or {}
    except yaml.YAMLError as error:
        unloaded.append(f"::error file={path}::{path} is not YAML this check can read: {' '.join(str(error).split())}; "
                        f"fix it, so that its steps are read")
        continue
    holders = [(job_id, job) for job_id, job in (document.get("jobs") or {}).items() if isinstance(job, dict)]
    action = None
    if isinstance(document.get("runs"), dict):
        holders.append(("-", document["runs"]))
        action = str(path.parent)
    for job_id, holder in holders:
        job_environment = False
        for index, step in enumerate(holder.get("steps") or []):
            if not isinstance(step, dict) or not isinstance(step.get("run"), str):
                continue
            if shell_of(document, holder, step) not in SHELLS:
                unread += 1
                continue
            label = str(step.get("name") or step.get("id") or f"step {index + 1}")
            run = step["run"]
            for expression, variable in DIRECTORY_EXPRESSIONS:
                run = expression.sub(lambda _: variable, run)
            key = (str(path), str(job_id), label)
            workdir = workdir_of(document, holder, step)
            inherited = action is not None or job_environment or helper_environment(document, holder, step)
            entry = read(run, key, workdir, action, key, workdir, inherited)
            if STDERR_CALL.search(run) and (xtrace_flags(str(run_setting(document, holder, step, "shell") or "").split()[1:])
                                           or any(isinstance(h.get("env"), dict) and
                                                  "xtrace" in str(h["env"].get("SHELLOPTS", "")).split(":")
                                                  for h in (document, holder, step))):
                tracing.add(key)
            job_environment |= writes_startup_environment(entry)

read_bindings()

if not files:
    print("::error::check-log-guard: read no workflow file and no composite action, so it checked nothing")
    sys.exit(1)

if MODE == "list":
    for key in sorted(findings):
        for identity in sorted({identity for identity, _ in findings[key]}):
            print("\t".join(key[:3] + (identity,)) + "\t")
    sys.exit(0)
if MODE == "scripts":
    print("\n".join(sorted(scripts)))
    sys.exit(0)
if MODE == "unresolved":
    for file, word in sorted(unresolved):
        print(f"{file}\t{word}")
    sys.exit(0)

problems = unloaded + [f"::error file={file}::{subject(file, job, label)} runs `{line}`: {helper} blocks only "
                       f"stderr. This command's stdout reaches the log outside the block, directly or through "
                       f"a capture's consumer. Keep its stdout in a variable or file. Use `ci_log_guard …` "
                       f"around the command that prints it. For process substitution, retain the input first: "
                       f"concurrent guards can interleave the runner's stop-commands state."
                       for file, job, label, helper, line in loose]
problems += [f"::error file={file}::{subject(file, job, label)} runs `{line}`: {runner} runs a program, and "
             f"ci_log_guard and ci_log_guard_stderr are shell functions ci-log-guard.sh defines, so {runner} "
             f"cannot run the guard and the step fails; guard the whole command in the shell instead, as "
             f"`{{ …; }} 2>&1 | ci_log_guard cat` under `set -o pipefail`"
             for file, job, label, runner, line in unrunnable]
problems += [f"::error file={file}::{subject(file, job, label)} defines {name} outside its library or the "
             f"verified inline template; keep the guard's definition intact"
             for file, job, label, name in definitions]
problems += [f"::error file={file}::{subject(file, job, label)} enables literal xtrace and calls a stderr-only "
             f"helper; tracing can print its arguments before the stop-commands block"
             for file, job, label in sorted(tracing)]


def listed_rows(path: Path, text: str, shape: str, width: int, why: str) -> dict:
    """{each row's fields but its last, the reason: its line} of a tab-separated list's text, which
    a `#` line and a blank one leave out. A row of another width, one with no reason, and one whose
    fields an earlier row holds each add a problem naming its line, and only the first of two equal
    rows is kept, so neither stands unread for the other."""
    rows = {}
    for number, line in enumerate(text.split("\n"), 1):
        if not line.strip() or line.startswith("#"):
            continue
        fields = line.split("\t")
        if len(fields) != width or not fields[-1].strip():
            problems.append(f"::error file={path},line={number}::row {number} is not {shape} and a reason, "
                            f"tab-separated, with the reason given: a row says why {why}")
            continue
        key = tuple(fields[:-1])
        if key in rows:
            problems.append(f"::error file={path},line={number}::row {number} names what row {rows[key]} names "
                            f"({', '.join(key)}): each has one row and one reason, so remove one of the two")
            continue
        rows[key] = number
    return rows


rows = listed_rows(ALLOW, ALLOW.read_text(), "file, job, step, command", 5, "its command needs no guard")
try:
    unread_text = UNREAD.read_text()
except FileNotFoundError:
    unread_text = ""
listed = listed_rows(UNREAD, unread_text, "file, script name", 3, "its script needs no reading")
for file, word in sorted(unresolved):
    if (file, word) not in listed:
        problems.append(f"::error file={file}::{file} runs `{word}`, a script no file of this repository answers, so "
                        f"this check cannot read it: name it by a path the check resolves, or add a row to {UNREAD} "
                        f"saying why it needs no reading")
for (file, word), number in sorted(listed.items(), key=lambda item: item[1]):
    if (file, word) not in unresolved:
        problems.append(f"::error file={UNREAD},line={number}::row {number} names `{word}` in {file}, and no script "
                        f"name there now goes unread (it names a file the check reads, or {file} no longer holds it): "
                        f"remove the row")
command_findings = {key[:3] + (identity,): (key[3], command) for key, commands_found in findings.items()
                    for identity, command in commands_found}
for key in sorted(command_findings):
    if key not in rows:
        file, job, label, identity = key
        client, command = command_findings[key]
        problems.append(f"::error file={file}::{subject(file, job, label)} runs `{command}`, a {client} "
                        f"command that can copy a server's reply into the log, outside "
                        f".github/scripts/ci-log-guard.sh: run it as `ci_log_guard …` (output to the log) or "
                        f"`ci_log_guard_stderr …` (stdout captured), or add a row to {ALLOW} naming the "
                        f"command `{identity}` and saying why it needs no guard")
for key, number in sorted(rows.items(), key=lambda item: item[1]):
    if key not in command_findings:
        file, job, label, command = key
        problems.append(f"::error file={ALLOW},line={number}::row {number} names "
                        + (f"the script {file} running `{command}` unguarded, and no script a step runs does"
                           if is_script(job, label) else
                           f"job {job} step \"{label}\" of {file} running `{command}` unguarded, and no such step "
                           f"does") + ": remove the row")

for problem in problems:
    print(problem)
print(f"check-log-guard: {len(files)} files and {len(scripts)} scripts, {len(command_findings)} unguarded network commands, "
      f"every one on {ALLOW}; {unread} steps under another shell not read, and {len(unresolved)} script names "
      f"no file of this repository answers not read, every one on {UNREAD}" if not problems
      else f"::error::check-log-guard: {len(problems)} problem(s)")
sys.exit(1 if problems else 0)
PY
