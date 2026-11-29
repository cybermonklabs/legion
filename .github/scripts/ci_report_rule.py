"""Rule 26 of check-ci-filters.sh: a job of any workflow that runs the results action makes its go
test -json report with no -v but -json's own test2json, with the reader of a run: script's bash that
it reads each go test command with, or runs the models command's run with --report, which writes
those lines itself (MODELS_COMMAND). ci_filter_coverage.main() runs it over the workflows of the
directory, as ci_workflow_rules.directory_workflows read them once for every rule that walks it.
"""

import functools
import json
import re
from enum import Enum
from typing import NamedTuple

from ci_filter_coverage import as_go_test, error, step_label


# ------------------------------------------- the report the results step reads
# The action that reads a job's `go test -json` report and writes one result for each check whose
# test ran (packages/envoy/cmd/ci-report). go test -json runs the test binary with
# -test.v=test2json, whose frame lines carry a mark. A -v or -test.v of any other value, false too,
# replaces it, so the frame lines carry no mark: a test can print a line that reads as its own pass,
# and the report cannot be told from one of `go test -json` by its content. Before -args go test
# reads -v and -test.v; after -args or --args the test binary reads -test.v alone, and a -v there
# is a flag of the test's own, such as the log level that glog and klog register. A -v that GOFLAGS
# carries reaches no test binary: under -json, go drops v and test.v from the flags it forwards from
# GOFLAGS (cmd/go/internal/test/testflag.go, go1.27.3, the -json branch of testFlags), so only the
# command line can carry it. go test reads its flags after the package list too, so the rule reads
# a go test command to its end, past its redirections, and refuses a word whose value it cannot
# see. One such word passes: a word that bash fills in only inside double quotes, which it neither
# splits nor matches to file names, as the value of a flag that takes one (-run "$pattern",
# -run="$pattern"). go test gives that flag the word as its value whatever it holds, so the word is
# never a flag of go test, a -v or -args among them. A go test that xargs or GNU parallel runs is
# refused too: each puts words of its input after the command's own, and no reading of the line
# sees them. So is one after a word this check cannot read in its simple command, a word bash fills
# in or a substitution, which can name the program that runs it, as xargs, or be an option's value
# ("$RUNNER" go test, $(command -v xargs) go test, timeout "$T" go test). A text that a shell runs
# as commands of its own is read as a script too (script_texts): a quoted string that spans lines,
# the operand of a shell's -c, su's, runuser's, script's or flock's -c and env's -S with the words
# env adds, a here-string to a shell, eval's words, parallel's command words or its inputs where it
# has none, and a backtick's body, as a here-document's lines are; and a go test in such a text
# that xargs or parallel runs, or a word this check cannot read, is refused as one they run. What
# the rule cannot see: a go test that another program runs from a file or a value (a script, a
# Makefile, bash -c "$CMD", an alias), from its input (printf ... | parallel, parallel :::: file)
# or from a one-line string handed to it any other way (ssh host '...', nix-shell --run '...'); and
# a go or test that bash fills in after a program outside WRAPPERS that runs its arguments (chroot,
# ssh, docker run), which it reads as that program's argument. A go test of a plain go and test is
# read wherever it stands.
RESULTS_ACTION = "./.github/actions/dispatch-results"


def runs_results_action(steps) -> bool:
    """Whether one of a job's steps, each a mapping, runs RESULTS_ACTION."""
    return any(str(s.get("uses", "")).split("@")[0].rstrip("/") == RESULTS_ACTION for s in steps)


VERBOSE = re.compile(r"--?(test\.)?v(?:=(.*))?")
JSON = re.compile(r"--?json(?:=(?:1|t|T|TRUE|true|True))?")
TEST_BINARY_ARGUMENTS = {"-args", "--args"}
# The models command's run (tests/models/README.md, "Command"), whose --report it writes itself as
# go test -json lines: each property's verdict as a test of package models:<model id>, with frame
# lines of its own, and each Go check's events from a go test -json of its own with no -v (the
# formal_models gate of .github/ci-gates holds that line). A run: step that runs it as the program
# of its command, with --report and its file or --report=<file>, makes the job's report.
MODELS_COMMAND = ("python3", "tests/models/models.py", "run")
MODELS_REPORT = "--report"
# The characters bash reads as operators outside quotes.
OPERATOR_CHARACTERS = set("();<>|&")
# The operators bash reads in a run of those characters, longest first, as its lexer takes them
# (bash(1), DEFINITIONS' control operators and REDIRECTION): `;>` is ; then >, `)&>` is ) then &>,
# `2>&1` is 2>& then the word 1. `<(` and `>(` open a process substitution. shell_tokens makes each
# a token of its own, so a command's end is never part of the token of a redirection after it.
OPERATORS = (";;&", "<<<", "&>>", "&&", "||", ";;", ";&", "|&", "<<", ">>", "<&", ">&", "<>", ">|", "&>", "<(",
             ">(", "(", ")", ";", "&", "|", "<", ">")
# The operators that end a simple command: a pipe, the lists of bash and the ends of a case arm. A
# ")" ends the command of the subshell or the substitution it closes.
COMMAND_ENDS = {"|", "|&", "||", "&&", ";", "&", ";;", ";&", ";;&"}
# A redirection, with the descriptor before it: its next word is its target, and neither is an
# argument of the command. <<- is the here-document whose lines lose their leading tabs.
REDIRECTION = re.compile(r"\d*(?:<|>|>>|>\||<>|<<|<<-|<<<|<&|>&|&>|&>>)")
# A flag as go reads one (cmdflag.ParseOne, cmd/go/internal/cmdflag/flag.go, go1.27.3): one dash or
# two, a name that starts with neither, and the value an = joins to it.
FLAG = re.compile(r"--?([^-=][^=]*)(=.*)?", re.S)
# go's -C as main's handleChdirFlag takes it off the command line, right after go or right after
# test (cmd/go/main.go, go1.27.3): -C or --C, with its directory in the next word or after an =.
CHDIR = re.compile(r"--?C(=.*)?", re.S)
# The flags of go test that take a value: every flag of its flag set but the booleans
# (cmd/go/internal/test/testflag.go's init, and the AddBuildFlags and AddCoverFlags it calls,
# cmd/go/internal/work/build.go, go1.27.3). cmdflag.ParseOne gives such a flag the next word as its
# value whatever that word holds. -C reads its next word too: go takes `-C dir` off the command
# line when it is the first flag after test, and fails on it anywhere else.
GO_TEST_VALUE_FLAGS = {
    "asmflags", "bench", "benchtime", "blockprofile", "blockprofilerate", "buildmode", "C", "compiler",
    "count", "covermode", "coverpkg", "coverprofile", "cpu", "cpuprofile", "debug-actiongraph",
    "debug-runtime-trace", "debug-trace", "exec", "fuzz", "fuzzminimizetime", "fuzztime", "gccgoflags",
    "gcflags", "installsuffix", "ldflags", "list", "memprofile", "memprofilerate", "mod", "modfile",
    "mutexprofile", "mutexprofilefraction", "o", "outputdir", "overlay", "p", "parallel", "pgo", "pkgdir",
    "run", "shuffle", "skip", "tags", "timeout", "toolexec", "trace", "vet",
}
# Those that go test reads under a test. prefix too (passFlagToTest,
# cmd/go/internal/test/flagdefs.go, go1.27.3).
TEST_PREFIX_VALUE_FLAGS = {
    "bench", "benchtime", "blockprofile", "blockprofilerate", "count", "coverprofile", "cpu", "cpuprofile",
    "fuzz", "fuzzminimizetime", "fuzztime", "list", "memprofile", "memprofilerate", "mutexprofile",
    "mutexprofilefraction", "outputdir", "parallel", "run", "shuffle", "skip", "timeout", "trace",
}


class ValueIn(Enum):
    """Where a flag of go test that takes a value holds it."""
    JOINED = "after an = in the flag's own word"
    NEXT_WORD = "in the word after the flag"


def takes_a_value(argument: str) -> ValueIn | None:
    """How a word that go test reads as one of its flags that take a value holds that value; None
    for any other word."""
    flag = FLAG.fullmatch(argument)
    if not flag:
        return None
    name = flag[1]
    if name not in GO_TEST_VALUE_FLAGS and not (name.startswith("test.") and name[5:] in TEST_PREFIX_VALUE_FLAGS):
        return None
    return ValueIn.JOINED if flag[2] is not None else ValueIn.NEXT_WORD


class Role(Enum):
    """What go test makes of one argument of a go test command."""
    GO_TEST = "a flag of go test or a package"
    VALUE = "the value of the flag before it"
    TEST_BINARY = "-args or an argument after it, which the test binary reads"


def go_test_reading(arguments: list[str]) -> list[Role]:
    """The Role of each argument of a go test command, as testFlags reads them through
    cmdflag.ParseOne (cmd/go/internal/test/testflag.go, go1.27.3): VALUE for the word after a flag
    that takes a value and holds none, whatever that word holds, a -v or -args among them;
    TEST_BINARY for -args or --args and each word after it; and GO_TEST for each other word."""
    roles, reading, value_next = [], Role.GO_TEST, False
    for argument in arguments:
        if value_next:
            roles.append(Role.VALUE)
            value_next = False
            continue
        if reading is Role.GO_TEST and argument in TEST_BINARY_ARGUMENTS:
            reading = Role.TEST_BINARY
        elif reading is Role.GO_TEST:
            value_next = takes_a_value(argument) is ValueIn.NEXT_WORD
        roles.append(reading)
    return roles


def verbose_flags(arguments: list[str]) -> list[str]:
    """The arguments of a `go test` command that take the marks off its report's frame lines: a -v
    or -test.v of go test before -args, and a -test.v of the test binary after it, with one dash or
    two, bare or with any value but go's own test2json. The value of a flag that takes one is no
    flag."""
    found = []
    for argument, role in zip(arguments, go_test_reading(arguments)):
        flag = VERBOSE.fullmatch(argument)
        if flag and role is not Role.VALUE and (flag[1] or role is Role.GO_TEST) and flag[2] != "test2json":
            found.append(argument)
    return found


def makes_a_report(arguments: list[str]) -> bool:
    """Whether a `go test` command's arguments ask for its -json report: a -json of go test, before
    -args, bare or true, and not the value of a flag that takes one."""
    return any(role is Role.GO_TEST and JSON.fullmatch(argument)
               for argument, role in zip(arguments, go_test_reading(arguments)))


# The text after a $ that bash fills in as one word inside double quotes: a name, a positional or
# special parameter but @, and a ${ } that holds no quote, $, backtick, backslash, @ or brace,
# since "$@", "${a[@]}" and "${!p@}" become several words and a quote or a $ inside ${ } is read
# by rules this reader does not follow.
ONE_WORD_EXPANSION = re.compile(r"\$(?:[A-Za-z_][A-Za-z0-9_]*|[0-9*#?$!-]|\{[^{}\"'`$\\@]*\})")
# The character after a $ that makes bash expand it (a name, a parameter, ${, $( or $[); any other
# $ is a literal one, as the $ of `-run "^TestA$"`. Outside quotes, a $' or $" expands too.
DOLLAR_EXPANDS = re.compile(r"[A-Za-z0-9_{(\[@*#?$!-]")
# A go test command's head as text, for a line shell_tokens cannot split, in each form go_test_head
# reads: go, or a path that ends in go, then a -C in any of CHDIR's spellings with its directory
# or none, then test or a word bash fills in where test stands; or a word with a $ or a backtick
# where go stands, then the same -C, then test. The line's words cannot be told apart, so a head
# is read anywhere on it.
_CHDIR_TEXT = r"(?:\s+--?C(?:=\S*|\s+\S+))?"
UNSPLIT_GO_TEST = re.compile(
    rf"(?:(?<![^\s;&|(`])(?:\S*/)?go{_CHDIR_TEXT}\s+(?:test\b|[\"']?[$`])|\S*[$`]\S*{_CHDIR_TEXT}\s+test\b)")
# What bash expands outside quotes into words of its own: a glob character, or a brace expansion,
# a list `{a,b}` or a sequence `{1..3}`, `{a..c}`. The words keep the text before it, so they can
# start with a - only where that text is empty or starts with a - and holds no = (-[v], ?v,
# {./...,-v}); after `./mod/` or `-run=` they cannot.
GLOB_OR_BRACE = re.compile(
    r"[*?\[]|(?<!\$)\{(?:[^{}]*,[^{}]*|-?\d+\.\.-?\d+(?:\.\.-?\d+)?|[A-Za-z]\.\.[A-Za-z](?:\.\.-?\d+)?)\}")


def can_make_a_flag(text: str, bare: str) -> bool:
    """Whether bash's glob or brace expansion of a word can give a word that starts with a -: text
    is the word with its quotes taken off, and bare the same text with each character that was
    inside quotes or behind a backslash put as "\\0", so only what bash expands matches."""
    found = GLOB_OR_BRACE.search(bare)
    if found is None:
        return False
    before = text[:found.start()]
    return before == "" or before.startswith("-") and "=" not in before


class Token(NamedTuple):
    """One token of a line of bash, as shell_tokens reads it: a word with its quotes taken off, or
    an operator; whether bash fills in any of it; whether bash or GitHub can make it more words than
    one, or words this reader cannot see; and the body of each backtick substitution in the word,
    which bash runs as a command of its own."""
    text: str
    operator: bool
    expands: bool
    splits: bool
    inner: tuple[str, ...]


# The escapes bash reads inside $'...' (bash(1), QUOTING): a letter's character, \\, \', \", \?,
# an octal \nnn, \xHH, \uHHHH, \UHHHHHHHH and the control character \cx. Any other backslash is kept
# with the character after it.
ANSI_C_LETTERS = {"a": "\a", "b": "\b", "e": "\x1b", "E": "\x1b", "f": "\f", "n": "\n", "r": "\r", "t": "\t",
                  "v": "\v", "\\": "\\", "'": "'", '"': '"', "?": "?"}
ANSI_C_NUMBER = re.compile(r"[0-7]{1,3}|x[0-9A-Fa-f]{1,2}|u[0-9A-Fa-f]{1,4}|U[0-9A-Fa-f]{1,8}|c.", re.S)
# The backslashes bash takes off inside a backtick substitution before it runs the body: before \,
# a backtick and $, and inside double quotes before " too.
BACKTICK_ESCAPE = re.compile(r"\\([\\`$])")
QUOTED_BACKTICK_ESCAPE = re.compile(r"\\([\\`$\"])")


def ansi_c_quote(line: str, i: int) -> tuple[str, int] | None:
    """The text of the $'...' whose $ is line[i], with bash's escapes read, and the index after its
    closing quote; None where it does not close on the line. An escaped quote closes nothing, so
    `$'don\\'t'` is the word don't, and `$'-\\x76'` is -v."""
    text, k = [], i + 2
    while k < len(line):
        c = line[k]
        if c == "'":
            return "".join(text), k + 1
        if c == "\\" and k + 1 < len(line):
            if line[k + 1] in ANSI_C_LETTERS:
                text.append(ANSI_C_LETTERS[line[k + 1]])
                k += 2
                continue
            number = ANSI_C_NUMBER.match(line, k + 1)
            if number:
                n = number[0]
                code = ord(n[1]) & 0x1F if n[0] == "c" else int(n, 8) if n[0] in "01234567" else int(n[1:], 16)
                text.append(chr(min(code, 0x10FFFF)))
                k = number.end()
                continue
        text.append(c)
        k += 1
    return None


def backtick_close(line: str, i: int, stop: str) -> int | None:
    """The index of the backtick that closes the one at line[i], past each backslash's escape; None
    where none does before the line's end or an unescaped character of stop."""
    close = i + 1
    while close < len(line) and line[close] != "`":
        if line[close] in stop:
            return None
        close += 2 if line[close] == "\\" else 1
    return close if close < len(line) else None


def shell_tokens(line: str) -> list[Token] | None:
    """The Tokens of one line of bash: a word with its quotes taken off, or an operator of OPERATORS
    standing outside quotes, a run of them read longest first as bash reads it, with the digits of a
    descriptor that stand right before a < or > joined to it, the - of <<- to it, and the "$(" that
    opens a command substitution as an operator of its own. A word expands when bash fills in any
    of it: a $ that DOLLAR_EXPANDS follows or a backtick, outside single quotes. A $ followed by
    anything else is a literal one, and $'...' is a quote whose backslash escapes bash reads
    (ansi_c_quote). A word splits when bash or GitHub can make it more words than one, or words
    this reader cannot see: an expansion outside double quotes, which bash splits and matches to
    file names; inside double quotes, every expansion but those of ONE_WORD_EXPANSION; and a glob or
    a brace expansion outside quotes whose words can start with a - (can_make_a_flag). A word that
    holds a GitHub expression's ${{ expands and splits, whatever its quotes and behind a backslash
    too: GitHub puts the value in the text before bash reads it, so `\\${{ inputs.f }}` gives bash
    `\\-v` for a value of -v, which it reads as -v, and a value can close a quote. Each quote and
    each backslash keeps the $ and the {{ in the word's text, so the text holds ${{ wherever the
    line does. A backtick substitution is part of its word to its closing backtick, as bash reads
    it, so `command -v go` is one word that expands and splits, and its body, with the backslashes
    bash takes off, is one of the word's inner texts. A backslash and the newline after it inside
    double quotes are taken out, as bash takes them. A # that starts a word ends the line. None for
    a line whose quote or backtick does not close, which no reading of it can split."""
    tokens, word, bare, inner, expands, splits, in_word = [], [], [], [], False, False, False
    i = 0

    def end_word():
        nonlocal word, bare, inner, expands, splits, in_word
        if in_word:
            text = "".join(word)
            github = "${{" in text
            tokens.append(Token(text, False, expands or github,
                                splits or github or can_make_a_flag(text, "".join(bare)), tuple(inner)))
        word, bare, inner, expands, splits, in_word = [], [], [], False, False, False

    def quoted(text: str):
        word.append(text)
        bare.append("\0" * len(text))

    while i < len(line):
        c = line[i]
        if c in " \t":
            end_word()
        elif c == "#" and not in_word:
            break
        elif c in OPERATOR_CHARACTERS:
            descriptor = "".join(word) if in_word and not expands and "".join(word).isdigit() and c in "<>" else ""
            if descriptor:
                word, bare, in_word = [], [], False
            end_word()
            j = i
            while j < len(line) and line[j] in OPERATOR_CHARACTERS:
                operator = next(o for o in OPERATORS if line.startswith(o, j))
                j += len(operator)
                if operator == "<<" and line[j:j + 1] == "-":
                    operator, j = "<<-", j + 1
                tokens.append(Token(descriptor + operator, True, False, False, ()))
                descriptor = ""
            i = j
            continue
        elif c == "'":
            close = line.find("'", i + 1)
            if close < 0:
                return None
            quoted(line[i + 1:close])
            in_word, i = True, close + 1
            continue
        elif c == "$" and line[i + 1:i + 2] == "'":
            ansi = ansi_c_quote(line, i)
            if ansi is None:
                return None
            quoted(ansi[0])
            in_word, i = True, ansi[1]
            continue
        elif c == '"':
            i += 1
            while i < len(line) and line[i] != '"':
                if line[i] == "\\" and line[i + 1:i + 2] == "\n":
                    i += 2
                    continue
                if line[i] == "\\" and i + 1 < len(line) and line[i + 1] in '$`"\\':
                    quoted(line[i + 1])
                    i += 2
                    continue
                one = ONE_WORD_EXPANSION.match(line, i)
                if one:
                    expands = True
                    quoted(one[0])
                    i = one.end()
                    continue
                close = backtick_close(line, i, '"') if line[i] == "`" else None
                if close is not None:
                    inner.append(QUOTED_BACKTICK_ESCAPE.sub(r"\1", line[i + 1:close]))
                    expands = splits = True
                    quoted(line[i:close + 1])
                    i = close + 1
                    continue
                if line[i] == "`" or line[i] == "$" and DOLLAR_EXPANDS.match(line, i + 1):
                    expands = splits = True
                quoted(line[i])
                i += 1
            if i >= len(line):
                return None
            in_word = True
        elif c == "\\":
            if i + 1 < len(line):
                quoted(line[i + 1])
            in_word = True
            i += 2
            continue
        elif c == "`":
            close = backtick_close(line, i, "")
            if close is None:
                return None
            inner.append(BACKTICK_ESCAPE.sub(r"\1", line[i + 1:close]))
            word.append(line[i:close + 1])
            bare.append(line[i:close + 1])
            expands = splits = in_word = True
            i = close + 1
            continue
        elif c == "$" and line[i + 1:i + 2] == "(":
            # A command substitution, or arithmetic: the opener is an operator of its own, so the
            # check names it as bash reads it.
            end_word()
            tokens.append(Token("$(", True, True, True, ()))
            i += 2
            continue
        else:
            if c == "$" and (DOLLAR_EXPANDS.match(line, i + 1) or line[i + 1:i + 2] == '"'):
                expands = splits = True
            word.append(c)
            bare.append(c)
            in_word = True
        i += 1
    end_word()
    return tokens


class Reason(Enum):
    """Why rule 26 refuses a go test command without reading its flags."""
    UNSPLIT = "its line is one shell_tokens cannot split into words"
    APPENDS = "a program of APPENDERS, which puts words of its input after the command's own or into its text, runs it"
    RUNNER = "a word before its go that this check cannot read can be the program that runs it, or an option's value"
    UNREAD = "it holds a word or an operator this check cannot read past"


class Refusal(NamedTuple):
    """A refusal of a go test command, and the word it names ("" for an UNSPLIT line)."""
    reason: Reason
    word: str


class GoTest(NamedTuple):
    """One go test command of a run: script: its line, its arguments up to the end of the command,
    and the Refusal of it, or None for a command whose every flag this check read."""
    line: str
    arguments: tuple[str, ...]
    refusal: Refusal | None


class Head(NamedTuple):
    """The head of a go test command, its go, -C and test, as go_test_head reads it: the first word
    of it this check cannot read, or None; the index of the token after test; and whether bash
    fills in the word that stands for go or the one that stands for test."""
    unread: str | None
    end: int
    filled: bool


def go_test_head(tokens: list[Token], i: int) -> Head | None:
    """The Head of the go test command whose go is tokens[i], or None where tokens[i] starts no go
    test command. go may be written as a path, with a -C before test in any of CHDIR's spellings,
    and a word bash fills in where go or test stands, as "$GO" test, counts as a go test command
    too, and so does a command substitution closed right before them, as `$(command -v go) test`,
    whose tokens[i] is the operator holding its ")". What it could not read is the first of: a word
    bash fills in, or a substitution, where go stands, which runs a program this check cannot name;
    the directory of go's -C, which main's handleChdirFlag takes off the command line, where it
    splits or is a substitution; and a word bash fills in where test stands, which can be test."""
    go = tokens[i]
    if go.operator:
        if go.text != ")" or opener_of(tokens, i) is None:
            return None
        filled, unread = True, tokens[opener_of(tokens, i)].text
    else:
        filled, unread = go.expands, (go.text if go.expands else None)
    j = i + 1
    chdir = CHDIR.fullmatch(tokens[j].text) if j < len(tokens) and not tokens[j].operator else None
    if chdir:
        if chdir[1] and not (chdir[1] == "=" and j + 1 < len(tokens) and tokens[j + 1].text in ("$(", "<(", ">(")):
            directory, j = tokens[j], j + 1
        else:
            # -C dir, or a -C= whose directory starts with a substitution, as
            # -C=$(git rev-parse --show-toplevel)/mod: the directory is the token after the flag's.
            directory, j = (tokens[j + 1] if j + 1 < len(tokens) else None), j + 2
        if directory is None:
            return None
        if directory.operator:
            # A substitution where the directory stands, as -C $(git rev-parse --show-toplevel)/mod:
            # the word goes on to the ")" that closes it, and a word glued to that ")" is part of
            # it.
            closed = closing(tokens, j - 1) if directory.text in ("$(", "<(", ">(") else None
            if closed is None:
                return None
            j = closed
            if j + 1 < len(tokens) and not tokens[j].operator and tokens[j].text != "test" and (
                    tokens[j + 1].text == "test"):
                j += 1
            unread = directory.text if unread is None else unread
        elif directory.splits and unread is None:
            unread = directory.text
    if j >= len(tokens) or tokens[j].operator:
        return None
    subcommand = tokens[j]
    if subcommand.expands and not filled:
        unread = subcommand.text if unread is None else unread
    elif subcommand.text != "test" or subcommand.expands:
        return None
    return Head(unread, j + 1, filled or subcommand.expands)


# The operators that open a subshell or a substitution, each closed by a ")". Each operator token of
# shell_tokens holds one operator, so its text is compared whole.
OPENERS = {"(", "$(", "<(", ">("}


def opener_of(tokens: list[Token], k: int) -> int | None:
    """For the ")" that tokens[k] is, the index of the "$(" whose command substitution it closes,
    or None where it closes no "$(" of the line."""
    depth = 0
    for m in range(k, -1, -1):
        if tokens[m].operator and tokens[m].text == ")":
            depth += 1
        elif tokens[m].operator and tokens[m].text in OPENERS:
            depth -= 1
            if depth == 0:
                return m if tokens[m].text == "$(" else None
    return None


class Wrapper(NamedTuple):
    """How a program of WRAPPERS reads its words before the program it runs: the options that take
    the next word as their value, the options that take none, and how many words it takes after its
    options before that program (timeout's duration, flock's file)."""
    values: frozenset[str]
    flags: frozenset[str]
    operands: int


# The programs that run the rest of their command as a program of its own, each with the options it
# takes, from its manual: bash's builtin, command, eval and exec, and its keyword time with GNU
# time's options (bash(1), SHELL BUILTIN COMMANDS and Pipelines; time(1)); env, nice, nohup, stdbuf
# and timeout of GNU coreutils 9.4, with env's -a (--argv0) of uutils' env 0.8 and env's lone -,
# which means -i; xargs of GNU findutils 4.9; sudo 1.9; setsid and flock of util-linux 2.39; and GNU
# parallel, whose many options are none of them listed. An option a wrapper's entry does not list
# can take the next word as its value or none (program_words). A program outside this table that
# runs its arguments as a command (chroot, ssh, docker run, strace, xvfb-run) is read as any other
# program: a go or test that bash fills in after it is its argument, and a go test of a plain go
# and test after it is read wherever it stands.
WRAPPERS = {
    "builtin": Wrapper(frozenset(), frozenset(), 0),
    "command": Wrapper(frozenset(), frozenset({"-p", "-v", "-V"}), 0),
    "eval": Wrapper(frozenset(), frozenset(), 0),
    "exec": Wrapper(frozenset({"-a"}), frozenset({"-c", "-l"}), 0),
    "time": Wrapper(frozenset({"-f", "--format", "-o", "--output"}),
                    frozenset({"-p", "--portability", "-a", "--append", "-q", "--quiet", "-v", "--verbose"}), 0),
    "env": Wrapper(frozenset({"-u", "--unset", "-C", "--chdir", "-a", "--argv0", "-S", "--split-string"}),
                   frozenset({"-", "-i", "--ignore-environment", "-0", "--null", "-v", "--debug",
                              "--list-signal-handling", "--block-signal", "--default-signal", "--ignore-signal"}), 0),
    "nice": Wrapper(frozenset({"-n", "--adjustment"}), frozenset(), 0),
    "nohup": Wrapper(frozenset(), frozenset(), 0),
    "stdbuf": Wrapper(frozenset({"-i", "--input", "-o", "--output", "-e", "--error"}), frozenset(), 0),
    "timeout": Wrapper(frozenset({"-s", "--signal", "-k", "--kill-after"}),
                       frozenset({"-v", "--verbose", "--preserve-status", "--foreground"}), 1),
    "xargs": Wrapper(frozenset({"-a", "--arg-file", "-d", "--delimiter", "-E", "-I", "-L", "-n", "--max-args", "-P",
                                "--max-procs", "-s", "--max-chars", "--process-slot-var"}),
                     frozenset({"-0", "--null", "-o", "--open-tty", "-p", "--interactive", "-r", "--no-run-if-empty",
                                "-t", "--verbose", "-x", "--exit", "--show-limits"}), 0),
    "sudo": Wrapper(frozenset({"-C", "--close-from", "-D", "--chdir", "-g", "--group", "-p", "--prompt", "-R",
                               "--chroot", "-r", "--role", "-T", "--command-timeout", "-t", "--type", "-U",
                               "--other-user", "-u", "--user"}),
                    frozenset({"-A", "--askpass", "-B", "--bell", "-b", "--background", "-E", "--preserve-env", "-H",
                               "--set-home", "-i", "--login", "-k", "--reset-timestamp", "-n", "--non-interactive",
                               "-P", "--preserve-groups", "-S", "--stdin", "-s", "--shell"}), 0),
    "setsid": Wrapper(frozenset(), frozenset({"-c", "--ctty", "-f", "--fork", "-w", "--wait"}), 0),
    "flock": Wrapper(frozenset({"-w", "--timeout", "--wait", "-E", "--conflict-exit-code", "-c", "--command"}),
                     frozenset({"-s", "--shared", "-x", "-e", "--exclusive", "-u", "--unlock", "-n", "--nb",
                                "--nonblock", "-o", "--close", "-F", "--no-fork", "--verbose"}), 1),
    "parallel": Wrapper(frozenset(), frozenset(), 0),
}
# The reserved words of bash that can stand before the first word of a simple command.
RESERVED = {"!", "{", "do", "elif", "else", "if", "then", "until", "while"}
# The words after which coproc's next word is the name of the compound command it runs.
COMPOUND_OPENERS = {"{", "if", "while", "until", "for", "select", "case", "[["}
# The programs of WRAPPERS that put words of their input after the command's own, whatever they
# are, a -v among them: xargs, and GNU parallel, from its input or its ::: lists.
APPENDERS = {"parallel", "xargs"}
# A NAME=value word: one that leads a simple command, or one of env's, sets a variable and names no
# program.
ASSIGNMENT = re.compile(r"[A-Za-z_][A-Za-z0-9_]*\+?=")


def names_no_program(token: Token, leading: bool) -> bool:
    """Whether a word before a command's program names none: a NAME=value word that holds no GitHub
    expression, which bash does not split where it leads the command (leading), and which passes
    elsewhere, as one of env's, unless it splits."""
    return not token.operator and bool(ASSIGNMENT.match(token.text)) and "${{" not in token.text and (
        leading or not token.splits)


def is_pair(tokens: list[Token], k: int) -> bool:
    """Whether tokens[k] and the token after it are the ( ) of a function's definition."""
    return k + 1 < len(tokens) and tokens[k].operator and tokens[k].text == "(" and tokens[k + 1].text == ")"


def past_pattern(tokens: list[Token], k: int, end: int) -> int:
    """For the case at tokens[k], the index after the ) that ends its first pattern, as in
    `case "$os" in (linux) go test`; k itself where no `case WORD in` and ) stand before end."""
    m = k + 1
    if m < end and tokens[m].text in ("$(", "<(", ">(") and tokens[m].operator:
        m = closing(tokens, m) or end
    else:
        m += 1
    if m >= end or tokens[m].operator or tokens[m].text != "in":
        return k
    for n in range(m + 1, end):
        if tokens[n].operator and tokens[n].text == ")":
            return n + 1
    return k


def past_openers(tokens: list[Token], k: int, end: int) -> int:
    """The index of the first token from tokens[k] that is no word of bash's grammar opening a
    command before its first word, up to end: the reserved words of RESERVED; coproc, and the name
    of the compound command it runs; function NAME and NAME (), with their ( ); a case and its
    first pattern to the ) that ends it; and the ( of a case arm's pattern that opens a line, closed
    before end, since a subshell closed there holds no word at end."""
    while k < end:
        token = tokens[k]
        word = token.text if not token.operator and not token.expands else None
        if word in RESERVED:
            k += 1
        elif word == "coproc":
            k += 1
            after = tokens[k + 1] if k + 1 < len(tokens) else None
            if k + 1 < end and not tokens[k].operator and not tokens[k].expands and after is not None and (
                    after.operator and after.text == "(" or not after.operator and after.text in COMPOUND_OPENERS):
                k += 1
        elif word == "function":
            k += 2
            if is_pair(tokens, k):
                k += 2
        elif word is not None and is_pair(tokens, k + 1):
            k += 3
        elif word == "case":
            after = past_pattern(tokens, k, end)
            if after == k:
                return k
            k = after
        elif token.operator and token.text == "(":
            closed = closing(tokens, k)
            if closed is None or closed > end:
                return k
            k = closed
        else:
            return k
    return k


def option_takes(wrapper: Wrapper, text: str) -> int | None:
    """How many words after it the option word text of a program of WRAPPERS takes as its value:
    1 or 0, None where the wrapper's entry does not list it. A long option with an = holds its
    value; a word of one dash holds its letters' options, and the first of them that takes a value
    holds it in the letters after it, or takes the next word where none follow (-oL, -Eu user)."""
    if text.startswith("--"):
        name = text.split("=", 1)[0]
        if "=" in text or name in wrapper.flags:
            return 0
        return 1 if name in wrapper.values else None
    for n, letter in enumerate(text[1:], 2):
        if f"-{letter}" in wrapper.values:
            return 0 if n < len(text) else 1
        if f"-{letter}" not in wrapper.flags:
            return None
    return 0


def past_target(tokens: list[Token], k: int) -> int | None:
    """The index after the target of the redirection tokens[k]: the word after it, or a process or
    command substitution there to its ")"; None where no target stands, or where it holds a GitHub
    expression, whose value GitHub puts in the text before bash reads it and which can end the word
    and add words to the command. bash splits no other target into words: one that expands to more
    than one is an ambiguous redirect, and the command does not run."""
    target = tokens[k + 1] if k + 1 < len(tokens) else None
    if target is None or target.operator and target.text not in ("<(", ">(", "$(") or (
            not target.operator and "${{" in target.text):
        return None
    return closing(tokens, k + 1) if target.operator else k + 2


def program_words(tokens: list[Token], start: int, end: int) -> list[tuple[int, Token | None]]:
    """Each index, up to end, where a program of the simple command from tokens[start] stands or can
    stand, with the word of APPENDERS it runs under, or None: each program of WRAPPERS, which runs
    the rest of the command, and the program it runs, past the words that open the command
    (past_openers, at its start and after time, which can stand before a !), its NAME=value words
    (names_no_program) and its redirections (past_target), wherever they stand, and each wrapper's
    options and operands. An option that a wrapper's entry does not list can take the next word as
    its value or none, so the program can stand at either word; a redirection between an option and
    its value is no value, since bash takes it away before the wrapper reads its words; and a lone -
    is env's -i, and a program's name under any other wrapper. The index of a word bash fills in,
    or of a substitution, that stands there is one too: what it runs this check cannot name. An
    index past end is none: the word at end was an option's value or an operand."""
    found, seen = [], set()

    def walk(k: int, wrapper: Wrapper | None, options: bool, operands: int, value: bool, appender: Token | None):
        while k <= end and k < len(tokens):
            state = (k, id(wrapper), options, operands, value, appender is None)
            if state in seen:
                return
            seen.add(state)
            token = tokens[k]
            if token.operator and REDIRECTION.fullmatch(token.text):
                after = past_target(tokens, k)
                if after is None:
                    found.append((k + 1 if k + 1 < len(tokens) and not tokens[k + 1].operator else k, appender))
                    return
                k = after
                continue
            if token.operator:
                found.append((k, appender))
                return
            if value:
                # The value of the option before it: bash took any redirection between them away.
                k, value = k + 1, False
                continue
            if names_no_program(token, wrapper is None):
                k += 1
                continue
            if wrapper is not None and options and not token.expands and token.text.startswith("-") and (
                    token.text != "-" or "-" in wrapper.flags):
                if token.text == "--":
                    k, options = k + 1, False
                    continue
                takes = option_takes(wrapper, token.text)
                if takes is None:
                    walk(k + 1, wrapper, options, operands, True, appender)
                k, value = k + 1, takes == 1
                continue
            if wrapper is not None and operands:
                k, operands = k + 1, operands - 1
                continue
            name = token.text.rsplit("/", 1)[-1]
            if token.expands or name not in WRAPPERS:
                found.append((k, appender))
                return
            appender = appender or (token if name in APPENDERS else None)
            found.append((k, appender))
            wrapper, options, operands = WRAPPERS[name], True, WRAPPERS[name].operands
            k = past_openers(tokens, k + 1, end) if name == "time" else k + 1

    walk(past_openers(tokens, start, end), None, False, 0, False, None)
    return found


def runner_of(tokens: list[Token], start: int, go: int) -> Token | None:
    """What, before the go of tokens[go] in the simple command from tokens[start], can run that go
    with words after its own: the first word that names a program of APPENDERS; the first word bash
    fills in, which can be xargs or name the program that runs go, as the "$RUNNER" of `"$RUNNER" go
    test` and the "$tool" of `env "$tool" go test`; and the first subshell or substitution, whose
    output can be, as `$(command -v xargs) go test`. The words that open the command (past_openers)
    name none, nor does a NAME=value word (names_no_program), nor a redirection and its target, a
    process or command substitution there among them (past_target). None for none of these."""
    k, leading = past_openers(tokens, start, go), True
    while k < go:
        token = tokens[k]
        if token.operator and REDIRECTION.fullmatch(token.text):
            after = past_target(tokens, k)
            target = tokens[k + 1] if k + 1 < go else None
            if after is None or target is None:
                return target or token
            k = after
            continue
        k += 1
        if token.operator:
            return token
        if names_no_program(token, leading):
            continue
        leading = False
        if token.expands or token.text.rsplit("/", 1)[-1] in APPENDERS:
            return token
    return None


def filled_runner(tokens: list[Token], start: int, go: int) -> tuple[bool, Token | None]:
    """For a go test whose go or test bash fills in, with its go at tokens[go] in the simple command
    from tokens[start]: whether it counts, and what runs it, or None. It counts where the program of
    its command can stand (program_words), and where a word bash fills in, or a substitution, stands
    there before it, since that word can name the program that runs it; elsewhere it is an argument
    of another program. What runs it is the word of APPENDERS it runs under, else that word."""
    words = program_words(tokens, start, go)
    appender = next((runs for k, runs in words if k == go and runs is not None), None)
    unknown = next((tokens[k] for k, _ in words if k < go and (tokens[k].operator or tokens[k].expands)), None)
    return any(k == go for k, _ in words) or unknown is not None, appender or unknown


def closing(tokens: list[Token], k: int) -> int | None:
    """For the subshell or substitution whose opener is the operator tokens[k], the index of the
    token after its closing ")"; None where the line does not close it."""
    depth = 0
    for m in range(k, len(tokens)):
        if tokens[m].operator and tokens[m].text in OPENERS:
            depth += 1
        elif tokens[m].operator and tokens[m].text == ")":
            depth -= 1
            if depth == 0:
                return m + 1
    return None


def command_start(tokens: list[Token], at: int) -> int:
    """The index of the first token of the simple command that holds tokens[at]: the token after
    the nearest operator before it that ends a command (COMMAND_ENDS) or opens the subshell or the
    substitution that holds it. A subshell or a substitution closed before tokens[at] is part of
    the command, as the $(...) of `$(command -v xargs) go test`; a ")" that closes nothing opened
    before it on the line ends a command, as the ")" of a case arm `linux) go test`; a redirection
    is no end of one."""
    closers = []
    for k in range(at - 1, -1, -1):
        token = tokens[k]
        if not token.operator:
            continue
        if token.text == ")":
            closers.append(k)
        elif token.text in OPENERS:
            if not closers:
                return k + 1
            closers.pop()
        elif not closers and token.text in COMMAND_ENDS:
            return k + 1
    return closers[0] + 1 if closers else 0


class Arguments(NamedTuple):
    """The arguments of a go test command as read_arguments reads them: each word, the first word
    or operator it could not read past, or None, the index of the token that ends the command, and
    the index of the first substitution it passed over as a redirection's target, or None: the
    words inside it are a command of their own, which go_test_commands still reads."""
    words: list[str]
    unread: str | None
    end: int
    inner: int | None


def read_arguments(tokens: list[Token], j: int) -> Arguments:
    """The Arguments of a go test command from tokens[j] to the end of the command: a pipe, a list
    operator or the ")" that closes it. A redirection and its target are no arguments of it, a
    process or command substitution in the place of the target among them, as the tee of
    `> >(tee r.json)`: its words run apart from go test, and the command goes on after its ")". It
    stops at a word that splits (a $ or a backtick outside double quotes, a GitHub expression, in
    any quotes or none, or in the target of a redirection), a word that expands anywhere but as the
    value of a flag that takes one (go_test_reading's VALUE, or the value an = joins to such a
    flag), and an operator that opens a subshell or a substitution anywhere else, since any of them
    can carry a -v past this check."""
    words, unread, inner = [], None, None
    while j < len(tokens):
        token = tokens[j]
        if token.operator and (token.text in COMMAND_ENDS or token.text == ")"):
            break
        if token.operator and REDIRECTION.fullmatch(token.text):
            after = past_target(tokens, j)
            target = tokens[j + 1] if j + 1 < len(tokens) else None
            # bash reads the target as one word, but a GitHub expression in it can end the word,
            # and the value after it reads as words of the command.
            if after is None:
                unread = token.text if target is None else target.text
                j += 1
                break
            if target.operator:
                inner = j + 1 if inner is None else inner
            j = after
            continue
        j += 1
        if token.operator or token.splits:
            unread = token.text
            break
        words.append(token)
    # The first word that expands anywhere but as the value of a flag that takes one is what it
    # could not read, before what it stopped at.
    arguments = [word.text for word in words]
    for word, role in zip(words, go_test_reading(arguments)):
        if word.expands and role is not Role.VALUE and not (
                role is Role.GO_TEST and takes_a_value(word.text) is ValueIn.JOINED):
            unread = word.text
            break
    return Arguments(arguments, unread, j, inner)


def end_state(text: str) -> tuple[str | None, bool]:
    """Where the end of some bash text stands: the quote open there (', ", the $' whose backslash
    escapes a quote too, or a backtick whose substitution does not close), or None, and whether it
    is inside a comment, one that a # starting a word outside quotes opens, as `# a note \\` or
    `go vet ./... # a note \\`, and not a # inside a word, as the one after `a\\ ` in `-run a\\ #b`.
    A backtick substitution runs to its closing backtick, as bash reads it, so a quote inside its
    body opens nothing outside it."""
    quote, word_start, i = None, True, 0
    while i < len(text):
        c = text[i]
        if quote == "'":
            quote = None if c == "'" else quote
        elif quote in ('"', "$'"):
            if c == "\\":
                i += 1
            elif c == quote[-1]:
                quote = None
        elif c == "\\":
            i += 1
            word_start = False
        elif c == "$" and text[i + 1:i + 2] == "'":
            quote, word_start = "$'", False
            i += 1
        elif c == "`":
            close = backtick_close(text, i, "")
            if close is None:
                return "`", False
            i, word_start = close, False
        elif c in "'\"":
            quote, word_start = c, False
        elif c == "#" and word_start:
            return None, True
        else:
            word_start = c in " \t\n" or c in OPERATOR_CHARACTERS
        i += 1
    return quote, False


def without_arithmetic(line: str) -> str:
    """line with each arithmetic expansion $((...)) and $[...] and each arithmetic command ((...))
    written as the word 0, so the << of a shift inside one, as `mask=$((1<<3))`, `echo $[1<<3]` or
    `(( n <<= 1 ))`, opens no here-document. One that does not close stays as it is."""
    line = re.sub(r"\$\[[^\[\]]*\]", "0", line)
    out, i = [], 0
    while (start := line.find("((", i)) >= 0:
        depth, k = 0, start
        while k < len(line):
            depth += {"(": 1, ")": -1}.get(line[k], 0)
            if depth == 0:
                break
            k += 1
        if k >= len(line):
            break
        out += [line[i:start - (line[start - 1:start] == "$")], "0"]
        i = k + 1
    return "".join(out) + line[i:]


def heredoc_ends(line: str) -> list[tuple[str, bool]]:
    """The word that ends each here-document a line of bash opens, in order, and whether its lines
    and that word lose their leading tabs: <<WORD and <<'WORD' keep them, and the dash form, <<-WORD
    or <<- WORD, loses them (bash(1), Here Documents). A << inside arithmetic is a shift, and opens
    none (without_arithmetic). None for a line that opens none or that shell_tokens cannot split."""
    tokens = shell_tokens(without_arithmetic(line)) or []
    return [(tokens[k + 1].text, tokens[k].text.endswith("-")) for k in range(len(tokens) - 1)
            if tokens[k].operator and re.fullmatch(r"\d*<<-?", tokens[k].text) and not tokens[k + 1].operator]


def command_lines(script: str) -> list[str]:
    """The lines of a run: script as bash reads its commands, with comments and blank lines aside:
    a quote that does not close on its line runs on across the newline to the line where it closes,
    as bash reads it; a line that ends in a backslash, one that no other backslash escapes and that
    is outside a quote and a comment, goes on with the next line with nothing between, as bash
    removes the backslash and the newline; and the lines of a here-document are each read alone, as
    before its quote rules, since what reads them is no shell this check can see. A quote that never
    closes leaves the rest of the script as one line, which shell_tokens cannot split. Each line
    reads a CI gotestsum command as its go test (as_go_test), as script_lines does."""
    lines, pending, heredocs = [], None, []
    for raw in script.split("\n"):
        if heredocs:
            end, tabs = heredocs[0]
            if (raw.lstrip("\t") if tabs else raw) == end:
                heredocs.pop(0)
            else:
                lines.append(raw)
            continue
        text = raw if pending is None else pending + raw
        quote, comment = end_state(text)
        if quote is not None:
            pending = text + "\n"
            continue
        if not comment and (len(text) - len(text.rstrip("\\"))) % 2 == 1:
            pending = text[:-1]
            continue
        lines.append(text)
        pending = None
        heredocs = heredoc_ends(text)
    if pending is not None:
        # A quote that never closes: the line is the rest of the script, without the newline the
        # loop added after its last line.
        lines.append(pending.removesuffix("\n"))
    stripped = (line.strip(" \t") for line in lines)
    return [as_go_test(line) for line in stripped if line and not line.startswith("#")]


# The shells whose -c, in any word of one dash whose letters hold a c, hands them the next word as
# their commands, past their option words and the values of SHELL_VALUE_OPTIONS, on either side of
# the -c.
SHELLS = {"ash", "bash", "csh", "dash", "fish", "ksh", "mksh", "pwsh", "sh", "tcsh", "zsh"}
SHELL_SCRIPT_OPTION = re.compile(r"-[A-Za-z]*c[A-Za-z]*")
# The options of those shells that take the next word as their value: bash's -o and -O, set or
# unset, and its --rcfile and --init-file.
SHELL_VALUE_OPTIONS = {"-o", "+o", "-O", "+O", "--rcfile", "--init-file"}


class ScriptOption(NamedTuple):
    """How a program other than a shell hands a word to a shell as its commands: the letter of its
    short option, which can stand in a word of one dash after its other letters; its long option;
    whether it takes a value joined to the short option's word, and after an = of the long one; and
    whether it adds the command's remaining words to the text, as env adds them to -S's string."""
    letter: str
    long: str
    joined: bool
    appends: bool


# The programs other than shells that hand a word to a shell as its commands, as their manuals
# give them: su and runuser of util-linux 2.39 (-c, --command), and its script (-c, --command);
# its flock, whose -c takes no value of its own, the command being the next word, so neither -c'…'
# nor --command=… runs; and env of GNU coreutils 9.4 (-S, --split-string).
SCRIPT_OPTIONS = {
    "env": ScriptOption("S", "--split-string", True, True),
    "flock": ScriptOption("c", "--command", False, False),
    "runuser": ScriptOption("c", "--command", True, False),
    "script": ScriptOption("c", "--command", True, False),
    "su": ScriptOption("c", "--command", True, False),
}
# The words that start GNU parallel's inputs and end its command words: ::: and :::+ before inputs
# written on the line, :::: and ::::+ before files of inputs.
PARALLEL_INPUTS = {":::", "::::", ":::+", "::::+"}


def command_end(tokens: list[Token], k: int) -> int:
    """The index of the operator that ends the simple command that holds tokens[k] (COMMAND_ENDS or
    a ")"), or len(tokens)."""
    return next((m for m in range(k + 1, len(tokens))
                 if tokens[m].operator and (tokens[m].text in COMMAND_ENDS or tokens[m].text == ")")), len(tokens))


def next_word(tokens: list[Token], m: int) -> int | None:
    """The index of the first word from tokens[m] in its command, past redirections and their
    targets (past_target); None where the command ends first."""
    while m < len(tokens):
        if tokens[m].operator and REDIRECTION.fullmatch(tokens[m].text):
            m = past_target(tokens, m) or len(tokens)
        elif tokens[m].operator:
            return None
        else:
            return m
    return None


def word_before(tokens: list[Token], start: int, k: int) -> Token | None:
    """The nearest word before tokens[k] in the simple command from tokens[start] that is no option
    word, no value of SHELL_VALUE_OPTIONS and no redirection's target: the program whose option
    tokens[k] is, where that program is a shell."""
    program, m = None, start
    while m < k:
        token = tokens[m]
        if token.operator and REDIRECTION.fullmatch(token.text):
            m = past_target(tokens, m) or k
            continue
        if not token.operator and token.text in SHELL_VALUE_OPTIONS:
            m += 2
            continue
        if not token.operator and (token.text[:1] not in "-+" or len(token.text) == 1):
            program = token
        m += 1
    return program


def shell_operand(tokens: list[Token], k: int) -> int | None:
    """The index of the operand of a shell's -c word at tokens[k]: the next word past redirections,
    the shell's option words (--, -e, +x) and the values of SHELL_VALUE_OPTIONS; None where the
    command ends first."""
    m = next_word(tokens, k + 1)
    while m is not None and not tokens[m].expands and tokens[m].text[:1] in "-+" and len(tokens[m].text) > 1:
        if tokens[m].text in SHELL_VALUE_OPTIONS:
            m = next_word(tokens, m + 1)
            if m is None:
                return None
        m = next_word(tokens, m + 1)
    return m


def script_operand(tokens: list[Token], start: int, k: int,
                   stands: list[tuple[int, Token | None]]) -> tuple[str, Token | None] | None:
    """For the word tokens[k] of the simple command from tokens[start], the text it hands a shell as
    its commands, with the word that names the program that runs it where this check cannot name
    that program, or None; None for a word that hands none. A -c word (SHELL_SCRIPT_OPTION) hands
    its operand (shell_operand) to the program the nearest word before it names (word_before), where
    that is a shell of SHELLS, as `bash -O extglob -c '…'`, `sh 2>/dev/null -c '…'` and the sh -c
    of `docker run golang sh -c '…'`, and not grep's or jq's -c, or where bash fills that word in,
    as "$SHELL" -c '…'. An option of SCRIPT_OPTIONS hands its value where the program it belongs
    to, the last program before it that program_words gives (stands), takes it: in a word of one
    dash after the program's other letters (su -lc '…', env -iS '…'), joined to its value or not as
    the program takes it, or as the long option; env adds the command's remaining words to the -S
    string."""
    token = tokens[k]
    if token.operator or token.expands:
        return None
    if SHELL_SCRIPT_OPTION.fullmatch(token.text):
        program = word_before(tokens, start, k)
        if program is not None and (program.expands or program.text.rsplit("/", 1)[-1] in SHELLS):
            m = shell_operand(tokens, k)
            if m is not None:
                return tokens[m].text, program if program.expands else None
    owner = next((tokens[p] for p, _ in reversed(stands) if p < k and not tokens[p].operator), None)
    option = None if owner is None or owner.expands else SCRIPT_OPTIONS.get(owner.text.rsplit("/", 1)[-1])
    if option is None:
        return None
    text, value, last = token.text, None, k
    if text == option.long or option.joined and text.startswith(option.long + "="):
        value = text[len(option.long) + 1:] if "=" in text else None
    elif text.startswith("-") and not text.startswith("--"):
        i = text.find(option.letter, 1)
        if i < 0 or i > 1 and not text[1:i].isalpha():
            return None
        if i + 1 < len(text):
            if not option.joined:
                return None
            value = text[i + 1:]
    else:
        return None
    if value is None:
        last = next_word(tokens, k + 1)
        if last is None:
            return None
        value = tokens[last].text
    words, m = [value], next_word(tokens, last + 1) if option.appends else None
    while m is not None:
        words.append(tokens[m].text)
        m = next_word(tokens, m + 1)
    return " ".join(words), None


def parallel_texts(tokens: list[Token], k: int, start: int, end: int,
                   runs: Token | None) -> list[tuple[str, Token | None]]:
    """The texts GNU parallel at tokens[k] hands a shell, each with the word that runs it: its
    command words, from each place its program can stand to its first input marker, joined with
    spaces, under runs; and, where it can have no command words, each input after the first ::: on
    the line, which it runs as a command, under runs where another group of inputs follows, whose
    words it joins to each, and alone where none does. Inputs from a file (::::) or from standard
    input are no text of the line."""
    places = [p for p, _ in program_words(tokens, start, end) if p > k and not tokens[p].operator]
    texts = []
    for first in (p for p in places if tokens[p].text not in PARALLEL_INPUTS):
        words = []
        for after in tokens[first:end]:
            if after.operator or after.text in PARALLEL_INPUTS:
                break
            words.append(after.text)
        texts.append((" ".join(words), runs))
    if not places or any(tokens[p].text in PARALLEL_INPUTS for p in places):
        groups, m = [], next_word(tokens, k + 1)
        while m is not None and m < end:
            if tokens[m].text in PARALLEL_INPUTS:
                groups.append((tokens[m].text, []))
            elif groups:
                groups[-1][1].append(tokens[m].text)
            m = next_word(tokens, m + 1)
        if groups and groups[0][0] in (":::", ":::+"):
            texts += [(word, None if len(groups) == 1 else runs) for word in groups[0][1]]
    return texts


def script_texts(tokens: list[Token]) -> list[tuple[str, Token | None]]:
    """The texts in the words of a line that a shell runs as commands of their own, which
    commands_of reads as scripts of their own, each with the word that runs it and hands it words
    this check cannot read, or None: each word that holds a newline, a quoted string that spans
    lines, as the body of bash -c or sh -c (and of python -c, whose own quotes then hold its
    strings); a script operand (script_operand); a here-string, where the program of its command is
    a shell, or one bash fills in, and no APPENDER reads it as its input; the body of each backtick
    substitution (Token.inner); and, where eval or parallel stands as a program, eval's words to the
    end of its command, joined with spaces as eval joins them, and parallel's (parallel_texts). The
    word that runs a text is the word of APPENDERS that runs its command (program_words), else the
    first word bash fills in, or substitution, at a place a program can stand before it, which can
    be xargs or parallel ("$XARGS" -I% sh -c '…'); a script operand, eval's words and parallel's
    command words get it, and a backtick's body, which the outer shell runs, does not. A text given
    both with a runner and without is kept with it, once."""
    texts = []
    for k, token in enumerate(tokens):
        if token.operator:
            continue
        start, end = command_start(tokens, k), command_end(tokens, k)
        stands = program_words(tokens, start, k)
        appender = next((runner for _, runner in stands if runner is not None), None)
        runs = appender or next(
            (tokens[p] for p, _ in stands if p < k and (tokens[p].operator or tokens[p].expands)), None)
        own = [(body, None) for body in token.inner]
        if "\n" in token.text:
            own.append((token.text, None))
        if k and tokens[k - 1].operator and tokens[k - 1].text.endswith("<<<") and runs is None:
            places = program_words(tokens, start, end)
            program = tokens[places[-1][0]] if places and places[-1][0] < len(tokens) else None
            if program is not None and not program.operator and (
                    program.expands or program.text.rsplit("/", 1)[-1] in SHELLS):
                own.append((token.text, program if program.expands else None))
        operand = script_operand(tokens, start, k, stands)
        if operand is not None:
            own.append((operand[0], runs or operand[1]))
        name = None if token.expands else token.text.rsplit("/", 1)[-1]
        if name == "eval" and any(p == k for p, _ in stands):
            words = []
            for after in tokens[k + 1:end]:
                if after.operator:
                    break
                words.append(after.text)
            own.append((" ".join(words), runs))
        elif name == "parallel" and any(p == k for p, _ in stands):
            own += parallel_texts(tokens, k, start, end, runs)
        kept = {}
        for text, runner in own:
            if kept.get(text) is None:
                kept[text] = runner
        texts += kept.items()
    return texts


def runner_refusal(runner: Token) -> Refusal:
    """The Refusal of a go test that runner runs: APPENDS for a program of APPENDERS, which puts
    words of its input after the command's own or into its text, and RUNNER for a word this check
    cannot read, a word bash fills in or a substitution, which can name such a program."""
    appends = not runner.operator and not runner.expands and runner.text.rsplit("/", 1)[-1] in APPENDERS
    return Refusal(Reason.APPENDS if appends else Reason.RUNNER, runner.text)


def go_test_commands(script: str) -> list[GoTest]:
    """Each `go test` command of a run: script, as a GoTest (commands_of), in a list of the caller's
    own."""
    return list(commands_of(script))


@functools.cache
def commands_of(script: str) -> tuple[GoTest, ...]:
    """Each `go test` command of a run: script, as a GoTest, read over command_lines: one
    go_test_head reads at a go, and read_arguments to the end of the command; the words of a
    substitution read_arguments passes over as a redirection's target are read for a go test of
    their own, and so is each text of a line that a shell runs (script_texts), keeping each go test
    the line's own reading did not already give. A text is read again only where it is shorter than
    the script it came from, which makes the reading end; one that is not is the script's whole line
    again, which this reading has split. A text is read once (functools.cache), however many texts
    hold it: each eval or parallel of a chain of them gives the rest of the chain as a text of its
    own, and reading each text again for each text that holds it doubles the work with each word.
    GoTest holds its arguments as a tuple, so no caller can change what the cache keeps. A head of a
    plain go and test counts anywhere on the line, so one after a program of any name counts. A head
    whose go or test bash fills in ("$GO" test, go "$verb", $(command -v go) test) counts where
    filled_runner says it does; elsewhere such a word is an argument of another program, as the
    "$dir" test of `make -C "$dir" test` or the go "$GOVERSION" of `echo go "$GOVERSION"`. Its
    refusal is APPENDS or RUNNER (runner_refusal) for one that a program of APPENDERS, or a word
    this check cannot read, runs (runner_of, filled_runner), and for each go test of a text that
    one runs (script_texts); else UNREAD for one whose head or arguments hold what this check could
    not read past, naming it; and UNSPLIT for a line that shell_tokens cannot split and that holds a
    go test head in any form go_test_head reads (UNSPLIT_GO_TEST)."""
    commands = []
    for line in command_lines(script):
        tokens = shell_tokens(line)
        if tokens is None:
            if UNSPLIT_GO_TEST.search(line):
                commands.append(GoTest(line, (), Refusal(Reason.UNSPLIT, "")))
            continue
        # A token that a go test command read is no start of another: the -C directory of
        # `go -C "$dir" test`, as a word bash fills in before test, would otherwise count again.
        read_to, found = 0, []
        for i, token in enumerate(tokens):
            if i < read_to or not token.operator and not token.expands and token.text.rsplit("/", 1)[-1] != "go":
                continue
            head = go_test_head(tokens, i)
            if head is None:
                continue
            go = opener_of(tokens, i) if token.operator else i
            start = command_start(tokens, go)
            counts, runner = filled_runner(tokens, start, go) if head.filled else (True, runner_of(tokens, start, go))
            if not counts:
                continue
            read = read_arguments(tokens, head.end)
            read_to = read.end if read.inner is None else read.inner + 1
            unread = head.unread if head.unread is not None else read.unread
            refusal = runner_refusal(runner) if runner is not None else (
                Refusal(Reason.UNREAD, unread) if unread is not None else None)
            found.append(GoTest(line, tuple(read.words), refusal))
        for text, runs in script_texts(tokens):
            if len(text) >= len(script):
                continue
            for test in commands_of(text):
                if runs is not None:
                    test = test._replace(refusal=runner_refusal(runs))
                if not any(test.arguments == own.arguments and test.refusal == own.refusal for own in found):
                    found.append(test)
        commands += found
    return tuple(commands)


def models_reports(script: str) -> bool:
    """Whether a run: script runs MODELS_COMMAND with MODELS_REPORT, read over command_lines: its
    three words as words of the line, the first where the program of its command can stand
    (program_words, so `echo python3 tests/models/models.py run --report r` runs none), then, before
    the command's end - a pipe, a list operator or the ")" that closes it - MODELS_REPORT and a word
    after it, or MODELS_REPORT joined to its file by an =. A redirection's target is no word of it,
    a process substitution there (past_target) to its ")"; a target this rule cannot read ends the
    command's words."""
    width = len(MODELS_COMMAND)
    for line in command_lines(script):
        tokens = shell_tokens(line)
        if tokens is None:
            continue
        for i in range(len(tokens) - width + 1):
            if not all(not token.operator and not token.expands and token.text == word
                       for token, word in zip(tokens[i:i + width], MODELS_COMMAND)):
                continue
            if all(k != i for k, _ in program_words(tokens, command_start(tokens, i), i)):
                continue
            j = i + width
            while j < len(tokens):
                token = tokens[j]
                if token.operator and (token.text in COMMAND_ENDS or token.text == ")"):
                    break
                if token.operator and REDIRECTION.fullmatch(token.text):
                    after = past_target(tokens, j)
                    if after is None:
                        break
                    j = after
                    continue
                following = tokens[j + 1] if j + 1 < len(tokens) else None
                if not token.operator and not token.expands and (
                        token.text.startswith(MODELS_REPORT + "=") and token.text != MODELS_REPORT + "="
                        or token.text == MODELS_REPORT and following is not None and not following.operator):
                    return True
                j += 1
    return False


def refusal_words(refusal: Refusal) -> str:
    """What a refusal of a go test command says after the command's line: why this check cannot
    read its flags, and what to write instead."""
    match refusal.reason:
        case Reason.UNSPLIT:
            return (f"which this check cannot split into words, so it cannot read whether its go test "
                    f"passes -v: the job runs {RESULTS_ACTION}, which reads the job's go test -json report")
        case Reason.APPENDS:
            return (f"whose go test {json.dumps(refusal.word)} runs: {refusal.word.rsplit('/', 1)[-1]} puts words "
                    f"of its input after the command's own or into its text, which this check cannot read and "
                    f"which can be a -v, and the job runs "
                    f"{RESULTS_ACTION}, which reads the job's go test -json report. Write each flag of the go "
                    f"test command as a word of the line")
        case Reason.RUNNER:
            return (f"whose go test runs after {json.dumps(refusal.word)}, which this check cannot read: it "
                    f"can name the program that runs go test, or be the value of an option before it, and "
                    f"which program runs go test decides whether words this check cannot read reach it, as "
                    f"xargs and parallel put words of their input after the command's own, a -v among "
                    f"them; the job runs {RESULTS_ACTION}, which reads the job's go test -json report. "
                    f"Write each word before go test as a word of the line")
        case Reason.UNREAD:
            return (f"whose go test holds {json.dumps(refusal.word)}, which this check cannot read past: a word "
                    f"that bash or GitHub expands, a subshell or a substitution can carry a -v, and the job "
                    f"runs {RESULTS_ACTION}, which reads the job's go test -json report. Write each flag of "
                    f"the go test command as a word of the line, and a value bash fills in inside double "
                    f"quotes after the flag that takes it, as -run \"$pattern\"")


def check_report_steps(workflows: dict, problems: list) -> list:
    """A job of any of workflows ({a repository-relative path: its parsed document}) that runs
    RESULTS_ACTION makes its report with no -v but -json's own test2json. Each `go test` command in
    a run: script of the job is held to no flag that verbose_flags names (a -v or -test.v of go test
    before -args, and a -test.v of the test binary after it, one dash or two, bare or with any value
    but test2json), since the report the action reads is one of them; a command whose flags it
    cannot read to the command's end - a line it cannot split, a word bash or GitHub expands but one
    that bash fills in inside double quotes as the value of a flag that takes one, a subshell or a
    substitution - is refused, since any of them can carry such a flag; so is a go test that xargs
    or parallel runs, which puts words of its input after the command's own or into its text, or
    that runs after a word this check cannot read, a word bash fills in or a substitution, which can
    name the program that runs it or be an option's value. A go test in a text a shell runs as
    commands of its own (script_texts) is held to the same. A job with no `go test -json` command
    where this rule reads it is refused too, but one whose run: step runs the models command's run
    with --report (models_reports): that command writes the report's go test -json lines itself,
    each Go check's from a go test -json of its own with no -v. The rule does not tie a command to
    the report path the action is given: a job that makes its report in a script or another job's
    artifact, and holds an unrelated `go test -json` of its own, passes, so the report is made in a
    run: step of the job. Returns its one report line, which says how many jobs and go test commands
    it read, so a run that read none says so."""
    jobs = commands = 0
    for path, document in workflows.items():
        for job_id, job in ((document or {}).get("jobs") or {}).items():
            steps = [s for s in (job or {}).get("steps") or [] if isinstance(s, dict)]
            if not runs_results_action(steps):
                continue
            jobs += 1
            reports = False
            for step in steps:
                script = str(step.get("run", ""))
                reports = reports or models_reports(script)
                for test in go_test_commands(script):
                    commands += 1
                    where = f"{path} job {job_id} step \"{step_label(step)}\" runs `{test.line}`"
                    if test.refusal is not None:
                        reports = True
                        problems.append(error(path, f"{where}, {refusal_words(test.refusal)}"))
                        continue
                    reports = reports or makes_a_report(test.arguments)
                    verbose = verbose_flags(test.arguments)
                    if verbose:
                        problems.append(error(path, f"{where}, which passes "
                                                    f"{', '.join(f'`{a}`' for a in verbose)}: the "
                                                    f"job runs {RESULTS_ACTION}, which reads the job's go test -json "
                                                    f"report, and a -v or -test.v of any value but test2json, false "
                                                    f"too, replaces the -test.v=test2json that -json passes the test "
                                                    f"binary, so its frame lines carry no mark, a test can print a "
                                                    f"line that reads as its own pass and the report cannot be told "
                                                    f"from one made without -v. Remove the flag"))
            if not reports:
                problems.append(error(path, f"{path} job {job_id} runs {RESULTS_ACTION}, and no run: step of it runs "
                                            f"`go test -json` where this check reads it, nor `{' '.join(MODELS_COMMAND)}` "
                                            f"with {MODELS_REPORT}: the report the action reads is held to no -v but "
                                            f"-json's own test2json, so the go test -json command that makes it, or "
                                            f"the models command that writes its lines, is a line of a run: step of "
                                            f"the same job"))
    return [f"{RESULTS_ACTION}: run by {jobs} job(s), which hold {commands} go test command(s)"]
