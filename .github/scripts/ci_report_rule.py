"""Rule 26 of check-ci-filters.sh: a job of any workflow that runs the results action makes its go
test -json report with no -v but -json's own test2json, with the reader of a run: script's bash that
it reads each go test command with. ci_filter_coverage.main() runs it over the workflows of the
directory, as ci_workflow_rules.directory_workflows read them once for every rule that walks it.
"""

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
# ("$RUNNER" go test, $(command -v xargs) go test, timeout "$T" go test).
RESULTS_ACTION = "./.github/actions/dispatch-results"
VERBOSE = re.compile(r"--?(test\.)?v(?:=(.*))?")
JSON = re.compile(r"--?json(?:=(?:1|t|T|TRUE|true|True))?")
TEST_BINARY_ARGUMENTS = {"-args", "--args"}
# The characters bash reads as operators outside quotes, which shell_tokens joins into one token
# when they stand together, as `|&`, `&&`, `2>&1` and `<(`.
OPERATOR_CHARACTERS = set("();<>|&")
# The operators that end a simple command: a pipe, the lists of bash and the ends of a case arm. A
# ")" ends the command of the subshell or the substitution it closes.
COMMAND_ENDS = {"|", "|&", "||", "&&", ";", "&", ";;", ";&", ";;&"}
# A redirection, with the descriptor before it: its next word is its target, and neither is an
# argument of the command.
REDIRECTION = re.compile(r"\d*(?:<|>|>>|>\||<>|<<|<<<|<&|>&|&>|&>>)")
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
    a run of operator characters; whether bash fills in any of it; and whether bash or GitHub can
    make it more words than one, or words this reader cannot see."""
    text: str
    operator: bool
    expands: bool
    splits: bool


def shell_tokens(line: str) -> list[Token] | None:
    """The Tokens of one line of bash: a word with its quotes taken off, or a run of operator
    characters standing together outside quotes, with the digits of a descriptor that stand right
    before a < or > joined to it, and the "$(" that opens a command substitution as an operator of
    its own. A word expands when bash fills in any of it: a $ that DOLLAR_EXPANDS follows or a
    backtick, outside single quotes. A $ followed by anything else is a literal one. A word splits
    when bash or GitHub can make it more words than one, or words this reader cannot see: an
    expansion outside double quotes, which bash splits and matches to file names; inside double
    quotes, every expansion but those of ONE_WORD_EXPANSION; and a glob or a brace expansion outside
    quotes whose words can start with a - (can_make_a_flag). A word that holds a GitHub expression's
    ${{ expands and splits, whatever its quotes and behind a backslash too: GitHub puts the value in
    the text before bash reads it, so `\\${{ inputs.f }}` gives bash `\\-v` for a value of -v, which it
    reads as -v, and a value can close a quote. Each quote and each backslash keeps the $ and the
    {{ in the word's text, so the text holds ${{ wherever the line does. A backtick substitution
    outside quotes is part of its word to its closing backtick, as bash reads it, so
    `command -v go` is one word that expands and splits. A # that starts a word ends the line. None
    for a line whose quote or backtick does not close, which no reading of it can split."""
    tokens, word, bare, expands, splits, in_word = [], [], [], False, False, False
    i = 0

    def end_word():
        nonlocal word, bare, expands, splits, in_word
        if in_word:
            text = "".join(word)
            github = "${{" in text
            tokens.append(Token(text, False, expands or github,
                                splits or github or can_make_a_flag(text, "".join(bare))))
        word, bare, expands, splits, in_word = [], [], False, False, False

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
                j += 1
            tokens.append(Token(descriptor + line[i:j], True, False, False))
            i = j
            continue
        elif c == "'":
            close = line.find("'", i + 1)
            if close < 0:
                return None
            quoted(line[i + 1:close])
            in_word, i = True, close + 1
            continue
        elif c == '"':
            i += 1
            while i < len(line) and line[i] != '"':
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
            close = i + 1
            while close < len(line) and line[close] != "`":
                close += 2 if line[close] == "\\" else 1
            if close >= len(line):
                return None
            word.append(line[i:close + 1])
            bare.append(line[i:close + 1])
            expands = splits = in_word = True
            i = close + 1
            continue
        elif c == "$" and line[i + 1:i + 2] == "(":
            # A command substitution, or arithmetic: the opener is an operator of its own, so the
            # check names it as bash reads it.
            end_word()
            tokens.append(Token("$(", True, True, True))
            i += 2
            continue
        else:
            if c == "$" and (DOLLAR_EXPANDS.match(line, i + 1) or line[i + 1:i + 2] in ("'", '"')):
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
    APPENDS = "a program of APPENDERS, which puts words of its input after the command's own, runs it"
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
    arguments: list[str]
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
        if chdir[1]:
            directory, j = tokens[j], j + 1
        else:
            directory, j = (tokens[j + 1] if j + 1 < len(tokens) else None), j + 2
        if directory is None:
            return None
        if directory.operator:
            # A substitution where the directory stands, as -C $(git rev-parse --show-toplevel)/mod:
            # the word goes on to the ")" that closes it, and a word glued to that ")" is part of it.
            closed = closing(tokens, j - 1) if directory.text in ("$(", "<(", ">(") else None
            if closed is None or closed[1]:
                return None
            j = closed[0]
            if j + 1 < len(tokens) and not tokens[j].operator and tokens[j].text != "test" and tokens[j + 1].text == "test":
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


def opener_of(tokens: list[Token], k: int) -> int | None:
    """For the operator tokens[k] that starts with the ")" closing a command substitution, the
    index of its "$(", or None where it closes no "$(" of the line."""
    depth = 0
    for m in range(k, -1, -1):
        if not tokens[m].operator:
            continue
        text = tokens[m].text if m != k else tokens[m].text[:1]
        for character in reversed(text):
            if character == ")":
                depth += 1
            elif character == "(":
                depth -= 1
                if depth == 0:
                    return m if tokens[m].text == "$(" else None
    return None


# The programs that run the rest of their command as a program of its own, past the options,
# numbers and NAME=value words they take: those the repository writes before a go (env, xargs) and
# their kin.
WRAPPERS = {"command", "env", "exec", "nice", "nohup", "parallel", "stdbuf", "sudo", "time", "timeout", "xargs"}
# The reserved words of bash that can stand before the first word of a simple command.
RESERVED = {"!", "{", "do", "elif", "else", "if", "then", "until", "while"}
# The programs of WRAPPERS that put words of their input after the command's own, whatever they
# are, a -v among them: xargs, and GNU parallel, from its input or its ::: lists.
APPENDERS = {"parallel", "xargs"}
# A NAME=value word: one that leads a simple command, or one of env's, sets a variable and names no
# program.
ASSIGNMENT = re.compile(r"[A-Za-z_][A-Za-z0-9_]*\+?=")
# A number or a duration that a wrapper takes before the program it runs, as timeout's 600 or 60m.
NUMBER = re.compile(r"\d+(?:\.\d+)?[smhd]?")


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
        if not token.operator or REDIRECTION.fullmatch(token.text):
            continue
        for character in reversed(token.text):
            if character == ")":
                closers.append(k)
            elif character == "(":
                if not closers:
                    return k + 1
                closers.pop()
            elif not closers and character in "|;&":
                return k + 1
    return closers[0] + 1 if closers else 0


def program_at(tokens: list[Token], start: int) -> int:
    """The index of the word bash runs as the program of the simple command from tokens[start]:
    past the reserved words of RESERVED that open it, the NAME=value words that lead it, and each
    word of WRAPPERS, with the options, numbers and NAME=value words it takes, to the program it
    runs. An operator's index, or len(tokens), where no word stands there."""
    k, wrapped, opening = start, False, True
    while k < len(tokens) and not tokens[k].operator:
        word = tokens[k]
        if opening and not word.expands and word.text in RESERVED:
            k += 1
            continue
        opening = False
        if not word.splits and (ASSIGNMENT.match(word.text) or wrapped and (
                word.text.startswith("-") or NUMBER.fullmatch(word.text))):
            k += 1
        elif not word.expands and word.text.rsplit("/", 1)[-1] in WRAPPERS:
            k, wrapped = k + 1, True
        else:
            return k
    return k


def may_run_at(tokens: list[Token], start: int, at: int) -> bool:
    """Whether the word tokens[at] can be the program bash runs in the simple command from
    tokens[start]: it stands where program_at stops, or after a word of WRAPPERS, whose options
    this check does not know, so that a word it stops at can be an option's value and the program
    stand after it (xargs -I {} "$GO" test, env -u NAME "$GO" test, timeout -s KILL 60 "$GO" test)."""
    return at == program_at(tokens, start) or any(
        not word.operator and not word.expands and word.text.rsplit("/", 1)[-1] in WRAPPERS
        for word in tokens[start:at])


def runner_of(tokens: list[Token], start: int, go: int) -> Token | None:
    """What, before the go of tokens[go] in the simple command from tokens[start], can run that go
    with words after its own: the first word that names a program of APPENDERS; the first word bash
    fills in, which can be xargs or name the program that runs go, as the "$RUNNER" of `"$RUNNER" go
    test` and the "$tool" of `env "$tool" go test`; and the first subshell or substitution, whose
    output can be, as `$(command -v xargs) go test`. A NAME=value word names no program, whether it
    leads the command or is env's, and a redirection's target names none either, so each passes
    unless it splits. None for none of these."""
    k = start
    while k < go:
        token = tokens[k]
        k += 1
        if token.operator and REDIRECTION.fullmatch(token.text):
            target = tokens[k] if k < go else None
            if target is None or target.operator or target.splits:
                return token if target is None else target
            k += 1
            continue
        if token.operator:
            return token
        if not token.splits and ASSIGNMENT.match(token.text):
            continue
        if token.expands or token.text.rsplit("/", 1)[-1] in APPENDERS:
            return token
    return None


class Arguments(NamedTuple):
    """The arguments of a go test command as read_arguments reads them: each word, the first word
    or operator it could not read past, or None, the index of the token that ends the command, and
    the index of the first substitution it passed over as a redirection's target, or None: the
    words inside it are a command of their own, which go_test_commands still reads."""
    words: list[str]
    unread: str | None
    end: int
    inner: int | None


def closing(tokens: list[Token], k: int) -> tuple[int, str] | None:
    """For the subshell or substitution whose opener is the operator tokens[k], the index of the
    token after the one that holds its closing ")", and what that token holds after the ")"; None
    where the line does not close it."""
    depth = 0
    for m in range(k, len(tokens)):
        if not tokens[m].operator:
            continue
        for n, character in enumerate(tokens[m].text):
            if character == "(":
                depth += 1
            elif character == ")":
                depth -= 1
                if depth == 0:
                    return m + 1, tokens[m].text[n + 1:]
    return None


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
        if token.operator and (token.text in COMMAND_ENDS or token.text.startswith(")")):
            break
        j += 1
        redirection = token.text if token.operator and REDIRECTION.fullmatch(token.text) else None
        while redirection is not None:
            target = tokens[j] if j < len(tokens) else None
            redirection = None
            if target is not None and target.operator and target.text in ("<(", ">(", "$("):
                closed = closing(tokens, j)
                if closed is None:
                    unread = target.text
                    break
                inner = j if inner is None else inner
                j, rest = closed
                # What the token of the ")" holds after it: nothing, the end of the command (a pipe,
                # a list operator, or the ")" of a subshell around it), or another redirection.
                if rest and (rest[0] in "|;&)" or rest in COMMAND_ENDS):
                    return finish(words, unread, j - 1, inner)
                if rest and REDIRECTION.fullmatch(rest):
                    redirection = rest
                elif rest:
                    unread = rest
                    break
                continue
            j += 1
            # bash reads the target as one word, but a GitHub expression in it can end the word,
            # and the value after it reads as words of the command.
            if target is None or target.operator or "${{" in target.text:
                unread = token.text if target is None else target.text
                break
        if unread is not None:
            break
        if token.operator and REDIRECTION.fullmatch(token.text):
            continue
        if token.operator or token.splits:
            unread = token.text
            break
        words.append(token)
    return finish(words, unread, j, inner)


def finish(words: list[Token], unread: str | None, end: int, inner: int | None) -> Arguments:
    """The Arguments of read_arguments' words: the first word that expands anywhere but as the
    value of a flag that takes one is what it could not read, before what it stopped at."""
    arguments = [word.text for word in words]
    for word, role in zip(words, go_test_reading(arguments)):
        if word.expands and role is not Role.VALUE and not (
                role is Role.GO_TEST and takes_a_value(word.text) is ValueIn.JOINED):
            unread = word.text
            break
    return Arguments(arguments, unread, end, inner)


def end_state(text: str) -> tuple[str | None, bool]:
    """Where the end of some bash text stands: the quote open there (' or "), or None, and whether
    it is inside a comment, one that a # starting a word outside quotes opens, as `# a note \\` or
    `go vet ./... # a note \\`, and not a # inside a word, as the one after `a\\ ` in `-run a\\ #b`."""
    quote, word_start, i = None, True, 0
    while i < len(text):
        c = text[i]
        if quote == "'":
            quote = None if c == "'" else quote
        elif quote == '"':
            if c == "\\":
                i += 1
            elif c == '"':
                quote = None
        elif c == "\\":
            i += 1
            word_start = False
        elif c in "'\"":
            quote, word_start = c, False
        elif c == "#" and word_start:
            return None, True
        else:
            word_start = c in " \t\n" or c in OPERATOR_CHARACTERS
        i += 1
    return quote, False


def heredoc_ends(line: str) -> list[str]:
    """The words that end each here-document a line of bash opens (<<WORD, <<-WORD, <<'WORD'), in
    order; none for a line that opens none or that shell_tokens cannot split."""
    tokens = shell_tokens(line) or []
    return [tokens[k + 1].text.lstrip("-") for k in range(len(tokens) - 1)
            if tokens[k].operator and tokens[k].text.endswith("<<")
            and not tokens[k].text.endswith("<<<") and not tokens[k + 1].operator]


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
            if raw.lstrip("\t") == heredocs[0]:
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
        lines.append(pending)
    stripped = (line.strip(" \t") for line in lines)
    return [as_go_test(line) for line in stripped if line and not line.startswith("#")]


def go_test_commands(script: str) -> list[GoTest]:
    """Each `go test` command of a run: script, as a GoTest, read over command_lines: one
    go_test_head reads at a go, and read_arguments to the end of the command; the words of a
    substitution read_arguments passes over as a redirection's target are read for a go test of
    their own. A head whose go or test bash fills in ("$GO" test, go "$verb", $(command -v go)
    test) counts where its command has something before it that runner_of names, and where the
    program of its command can stand (may_run_at); elsewhere such a word is an argument of another
    program, as the "$dir" test of `make -C "$dir" test` or the go "$GOVERSION" of
    `echo go "$GOVERSION"`. A head of a plain go and test counts anywhere on the line. Its refusal is APPENDS for one that xargs or parallel
    runs, naming it, and RUNNER for one that a word before its go can make xargs run, naming that
    word (runner_of): each puts words of its input after the command's own, whatever they are, a -v
    among them, and no reading of the line sees them; else UNREAD for one whose head or arguments
    hold what this check could not read past, naming it; and UNSPLIT for a line that shell_tokens
    cannot split and that holds a go test head in any form go_test_head reads (UNSPLIT_GO_TEST)."""
    commands = []
    for line in command_lines(script):
        tokens = shell_tokens(line)
        if tokens is None:
            if UNSPLIT_GO_TEST.search(line):
                commands.append(GoTest(line, [], Refusal(Reason.UNSPLIT, "")))
            continue
        # A token that a go test command read is no start of another: the -C directory of
        # `go -C "$dir" test`, as a word bash fills in before test, would otherwise count again.
        read_to = 0
        for i, token in enumerate(tokens):
            if i < read_to or not token.operator and not token.expands and token.text.rsplit("/", 1)[-1] != "go":
                continue
            head = go_test_head(tokens, i)
            if head is None:
                continue
            go = opener_of(tokens, i) if token.operator else i
            start = command_start(tokens, go)
            runner = runner_of(tokens, start, go)
            if head.filled and runner is None and not may_run_at(tokens, start, go):
                continue
            read = read_arguments(tokens, head.end)
            read_to = read.end if read.inner is None else read.inner + 1
            unread = head.unread if head.unread is not None else read.unread
            if runner is not None:
                appends = not runner.operator and not runner.expands and runner.text.rsplit("/", 1)[-1] in APPENDERS
                refusal = Refusal(Reason.APPENDS if appends else Reason.RUNNER, runner.text)
            else:
                refusal = Refusal(Reason.UNREAD, unread) if unread is not None else None
            commands.append(GoTest(line, read.words, refusal))
    return commands


def refusal_words(refusal: Refusal) -> str:
    """What a refusal of a go test command says after the command's line: why this check cannot
    read its flags, and what to write instead."""
    match refusal.reason:
        case Reason.UNSPLIT:
            return (f"which this check cannot split into words, so it cannot read whether its go test "
                    f"passes -v: the job runs {RESULTS_ACTION}, which reads the job's go test -json report")
        case Reason.APPENDS:
            return (f"whose go test {json.dumps(refusal.word)} runs: {refusal.word.rsplit('/', 1)[-1]} puts words "
                    f"of its input after the "
                    f"command's own, which this check cannot read and which can be a -v, and the job runs "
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
    or parallel runs, which puts words of its input after the command's own, or that a word before
    its go which this check cannot read can make xargs run. A job with no `go test -json` command
    where this rule reads it is refused too. The rule does not tie a command to the report path the
    action is given: a job that makes its report in a script or another job's artifact, and holds an
    unrelated `go test -json` of its own, passes, so the report is made in a run: step of the job.
    Returns its one report line, which says how many jobs and commands it read, so a run that read
    none says so."""
    jobs = commands = 0
    for path, document in workflows.items():
        for job_id, job in ((document or {}).get("jobs") or {}).items():
            steps = [s for s in (job or {}).get("steps") or [] if isinstance(s, dict)]
            if not any(str(s.get("uses", "")).split("@")[0].rstrip("/") == RESULTS_ACTION for s in steps):
                continue
            jobs += 1
            reports = False
            for step in steps:
                for test in go_test_commands(str(step.get("run", ""))):
                    commands += 1
                    where = f"{path} job {job_id} step \"{step_label(step)}\" runs `{test.line}`"
                    if test.refusal is not None:
                        reports = True
                        problems.append(error(path, f"{where}, {refusal_words(test.refusal)}"))
                        continue
                    reports = reports or makes_a_report(test.arguments)
                    verbose = verbose_flags(test.arguments)
                    if verbose:
                        problems.append(error(path, f"{where}, which passes {', '.join(f'`{a}`' for a in verbose)}: the "
                                                    f"job runs {RESULTS_ACTION}, which reads the job's go test -json "
                                                    f"report, and a -v or -test.v of any value but test2json, false "
                                                    f"too, replaces the -test.v=test2json that -json passes the test "
                                                    f"binary, so its frame lines carry no mark, a test can print a "
                                                    f"line that reads as its own pass and the report cannot be told "
                                                    f"from one made without -v. Remove the flag"))
            if not reports:
                problems.append(error(path, f"{path} job {job_id} runs {RESULTS_ACTION}, and no run: step of it runs "
                                            f"`go test -json` where this check reads it: the report the action reads "
                                            f"is held to no -v but -json's own test2json, so the go test -json "
                                            f"command that makes it is a line of a run: step of the same job"))
    return [f"{RESULTS_ACTION}: run by {jobs} job(s), which hold {commands} go test command(s)"]
