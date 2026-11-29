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
# ("$RUNNER" go test, $(command -v xargs) go test, timeout "$T" go test). A text that a shell runs
# as commands of its own is read as a script too (script_texts), and the program it goes to comes
# from a reading of the command line, not from the words next to it: the programs that stand in
# the command (program_words), past the options each wrapper takes and into the words of a program
# with no grammar here, which can run any of them (chroot /srv su ci -c), and the words each of
# them reads by its own grammar (program_reading): a shell's -c past its options as that shell reads
# them (bash -euo pipefail -c, zsh -opipefail -c), su's, runuser's, script's or flock's -c and env's
# -S with the words env adds, the input of a shell or su as a here-string where the command's input
# reaches it (input_reaches), eval's words, parallel's command words or its inputs where it has
# none; and a quoted string that spans lines and the body of each command substitution the outer
# shell runs. A here-document's lines are read each alone, and one of a document whose end word is
# unquoted is read as bash hands it to the program that reads it (fill_heredoc_line): the backslash
# taken off before a $, a backtick and a backslash, and each substitution bash runs read as a
# command of the outer shell's own, its output standing in the line. Where no shell reads the
# document, as under cat, the line stands as it is and the program runs none of it. A go test in
# such a text that xargs or parallel runs, or a word this check cannot read, is refused as one they
# run, and one in a text whose word holds a value bash or GitHub fills in is refused REPARSED: the
# shell parses that value again, as words and quotes of the command. A command substitution's own
# go test is the outer shell's, and the text the shell parses again holds only its output
# (Token.handed). What the rule cannot see: a go test that another program runs from a file or a
# value (a script, a Makefile, bash -c "$CMD", an alias), from its input (printf ... | parallel,
# parallel :::: file) or from a one-line string handed to it any other way (ssh host '...',
# nix-shell --run '...'); and a go or test that bash fills in after a program outside WRAPPERS that
# runs its arguments (docker exec, ssh, valgrind), which it reads as that program's argument. A go
# test of a plain go and test is read wherever it stands.
RESULTS_ACTION = "./.github/actions/dispatch-results"
VERBOSE = re.compile(r"--?(test\.)?v(?:=(.*))?")
JSON = re.compile(r"--?json(?:=(?:1|t|T|TRUE|true|True))?")
TEST_BINARY_ARGUMENTS = {"-args", "--args"}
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
# The text of one expansion that starts at a $ DOLLAR_EXPANDS follows, as a refusal names it: a
# GitHub expression's ${{, a ${ } to its brace, $( and $[, a name, or one parameter.
FILLED = re.compile(r"\$(?:\{\{|\{[^{}]*\}|\(|\[|[A-Za-z_][A-Za-z0-9_]*|[0-9*#?$!@-]|\{)")


def expansion_at(line: str, i: int) -> str:
    """The text of the expansion that starts at line[i], a $ (FILLED), or the $ and the character
    after it, as $" is."""
    found = FILLED.match(line, i)
    return found[0] if found else line[i:i + 2]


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
    one, or words this reader cannot see; the body of each command substitution in the word that
    the outer shell runs, a backtick's bare or in double quotes and a $(...)'s in double quotes,
    each a command of its own; whether it is a part of the word of the token before it, with no
    blank between: a "$(" glued to the text or the substitution before it, and a text glued to the
    ")" that closes a "$(", so GOMAXPROCS=$(nproc) is one word of three parts (word_end); the first
    expansion bash fills in in it, as a refusal names it; whether any of its characters stood inside
    quotes or behind a backslash, as the end word of a here-document whose lines bash then fills in
    nothing in; the text a program that parses the word again is handed: the text with each
    command substitution written as $__, a value bash fills in, since the program gets the
    substitution's output and never its command; and whether bash or GitHub can make it more words
    than one: an expansion outside quotes, "$@" and its kin, or a GitHub expression, but not a
    substitution inside double quotes, which is one word, as the value of --wd="$(pwd)" is."""
    text: str
    operator: bool
    expands: bool
    splits: bool
    inner: tuple[str, ...]
    joins: bool = False
    filled: str = ""
    quoted: bool = False
    handed: str = ""
    spreads: bool = False


# What a program that parses a word again gets in place of a command substitution's output.
OUTPUT = "$__"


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


def substitution_close(line: str, i: int) -> int | None:
    """The index of the ")" that closes the "$(" at line[i], past nested parentheses, quotes,
    backslashes, backticks and the substitutions inside it, a ")" inside a double-quoted string of
    one of them among them, as in "$(printf %s "$(go test -run "A|[)]")")", and the ")" that ends a
    pattern of a case inside it, nested cases among them, as in "$(case "$m" in test) go test ;;
    esac)"; None where none does before the line's end. It keeps a list of the substitutions and
    double quotes still open, not a call for each, so no depth of nesting needs a deeper stack."""
    # Each open context: a substitution, as [start of its body, its depth of parentheses, the depths
    # of its open cases, the index after its last case pattern's ")"], or a double quote, as None.
    contexts: list[list | None] = [[i + 2, 1, [], -1]]
    j = i + 2
    while j < len(line):
        c, top = line[j], contexts[-1]
        if c == "\\":
            j += 2
            continue
        if c == "`":
            close = backtick_close(line, j, "")
            if close is None:
                return None
            j = close + 1
            continue
        if line.startswith("$(", j):
            contexts.append([j + 2, 1, [], -1])
            j += 2
            continue
        if top is None:
            # Inside a double quote, only a quote, a substitution or a backtick counts.
            if c == '"':
                contexts.pop()
            j += 1
            continue
        start, depth, cases, pattern_end = top
        if line.startswith(("case", "esac"), j) and (
                command_position(line, j, start) or line[pattern_end:j].strip(" \t") == "" and pattern_end > 0):
            word = CASE_WORD.match(line, j)
            if word:
                # A case's patterns end in a ")" that closes nothing until its esac.
                if word[1] == "case":
                    cases.append(depth)
                elif cases:
                    cases.pop()
                j = word.end()
                continue
        if c == "'":
            close = line.find("'", j + 1)
            if close < 0:
                return None
            j = close + 1
            continue
        if c == '"':
            contexts.append(None)
        elif c == ")" and cases and depth == cases[-1]:
            top[3] = j + 1
        elif c == "(":
            top[1] += 1
        elif c == ")":
            top[1] -= 1
            if top[1] == 0:
                contexts.pop()
                if not contexts:
                    return j
        j += 1
    return None


# The words that open and close a case, where a word starts and ends.
CASE_WORD = re.compile(r"(case|esac)(?=[\s;&|()]|$)")


def command_position(line: str, j: int, start: int) -> bool:
    """Whether line[j] starts a word where a command starts, in a substitution whose body starts at
    line[start]: at the body's start, or after an operator that ends a command or opens one, or
    after a reserved word of RESERVED, blanks between. It reads back only over the blanks and the
    one word before line[j]."""
    k = j - 1
    while k >= start and line[k] in " \t":
        k -= 1
    if k < start or line[k] in ";&|(\n":
        return True
    end = k
    while k >= start and (line[k].isalpha() or line[k] in "!{"):
        k -= 1
    return line[k + 1:end + 1] in RESERVED and (k < start or line[k] in " \t;&|(\n")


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
    bash takes off, is one of the word's inner texts; so is the body of a $(...) inside double
    quotes, which the outer shell runs too. A backslash and the newline after it inside double
    quotes are taken out, as bash takes them. A # that starts a word ends the line, and a # glued
    to a substitution's ")" is part of its word. Each word records whether it joins the word before
    it (Token.joins), the first expansion it holds, whether any of it was quoted, and the text a
    program that parses it again is handed (Token.handed). None for a line whose quote or backtick
    does not close, which no reading of it can split."""
    tokens, word, bare, handed, inner, expands, splits, in_word = [], [], [], [], [], False, False, False
    # joins: the word being read starts right after a substitution's ")"; glued: the text read last
    # was such a ")"; opened: the openers not yet closed, so a ")" is known to close a "$(";
    # spreads: bash can make the word more words than one.
    filled, literal, joins, glued, opened, spreads = "", False, False, False, [], False
    i = 0

    def end_word():
        nonlocal word, bare, handed, inner, expands, splits, in_word, filled, literal, spreads
        if in_word:
            text = "".join(word)
            github = "${{" in text
            tokens.append(Token(text, False, expands or github,
                                splits or github or can_make_a_flag(text, "".join(bare)), tuple(inner), joins,
                                filled or ("${{" if github else ""), literal, "".join(handed), spreads or github))
        word, bare, handed, inner = [], [], [], []
        expands, splits, in_word, filled, literal, spreads = False, False, False, "", False, False

    def quoted(text: str, given: str | None = None):
        word.append(text)
        bare.append("\0" * len(text))
        handed.append(text if given is None else given)

    def fill(text: str):
        nonlocal filled
        filled = filled or text

    while i < len(line):
        c = line[i]
        if not in_word:
            joins = glued
        if c in " \t":
            end_word()
            glued = False
        elif c == "#" and not in_word and not glued:
            break
        elif c in OPERATOR_CHARACTERS:
            descriptor = "".join(word) if in_word and not expands and "".join(word).isdigit() and c in "<>" else ""
            if descriptor:
                word, bare, handed, in_word = [], [], [], False
            end_word()
            j, glued = i, False
            while j < len(line) and line[j] in OPERATOR_CHARACTERS:
                operator = next(o for o in OPERATORS if line.startswith(o, j))
                j += len(operator)
                if operator == "<<" and line[j:j + 1] == "-":
                    operator, j = "<<-", j + 1
                if operator in OPENERS:
                    opened.append(operator)
                glued = operator == ")" and bool(opened) and opened.pop() == "$("
                tokens.append(Token(descriptor + operator, True, False, False, ()))
                descriptor = ""
            i = j
            continue
        elif c == "'":
            close = line.find("'", i + 1)
            if close < 0:
                return None
            quoted(line[i + 1:close])
            in_word, literal, i = True, True, close + 1
            continue
        elif c == "$" and line[i + 1:i + 2] == "'":
            ansi = ansi_c_quote(line, i)
            if ansi is None:
                return None
            quoted(ansi[0])
            in_word, literal, i = True, True, ansi[1]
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
                close = substitution_close(line, i) if line.startswith("$(", i) else None
                if close is not None:
                    # The outer shell runs the body and puts its output in the word.
                    inner.append(line[i + 2:close])
                    expands = splits = True
                    fill("$(")
                    quoted(line[i:close + 1], OUTPUT)
                    i = close + 1
                    continue
                one = ONE_WORD_EXPANSION.match(line, i)
                if one:
                    expands = True
                    fill(one[0])
                    quoted(one[0])
                    i = one.end()
                    continue
                close = backtick_close(line, i, '"') if line[i] == "`" else None
                if close is not None:
                    inner.append(QUOTED_BACKTICK_ESCAPE.sub(r"\1", line[i + 1:close]))
                    expands = splits = True
                    fill(line[i:close + 1])
                    quoted(line[i:close + 1], OUTPUT)
                    i = close + 1
                    continue
                if line[i] == "`" or line[i] == "$" and DOLLAR_EXPANDS.match(line, i + 1):
                    expands = splits = spreads = True
                    fill(line[i] if line[i] == "`" else expansion_at(line, i))
                quoted(line[i])
                i += 1
            if i >= len(line):
                return None
            in_word = literal = True
        elif c == "\\":
            if i + 1 < len(line):
                quoted(line[i + 1])
            in_word = literal = True
            i += 2
            continue
        elif c == "`":
            close = backtick_close(line, i, "")
            if close is None:
                return None
            inner.append(BACKTICK_ESCAPE.sub(r"\1", line[i + 1:close]))
            word.append(line[i:close + 1])
            bare.append(line[i:close + 1])
            handed.append(OUTPUT)
            fill(line[i:close + 1])
            expands = splits = spreads = in_word = True
            i = close + 1
            continue
        elif c == "$" and line[i + 1:i + 2] == "(":
            # A command substitution, or arithmetic: the opener is an operator of its own, so the
            # check names it as bash reads it, and it is a part of the word it is glued to.
            joined = in_word or glued
            end_word()
            tokens.append(Token("$(", True, True, True, (), joined, "$("))
            opened.append("$(")
            glued = False
            i += 2
            continue
        else:
            if c == "$" and (DOLLAR_EXPANDS.match(line, i + 1) or line[i + 1:i + 2] == '"'):
                expands = splits = spreads = True
                fill(expansion_at(line, i))
            word.append(c)
            bare.append(c)
            handed.append(c)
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
    REPARSED = "it stands in a text a shell parses again after the outer shell or GitHub fills a value into it"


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
    the directory of go's -C, which main's handleChdirFlag takes off the command line, where a part
    of its word (word_end) splits or is a substitution, as -C $(git rev-parse --show-toplevel)/mod;
    and a word bash fills in where test stands, which can be test."""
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
        # -C=dir holds its directory in its own word, glued parts and all; -C dir in the next word.
        first = j if chdir[1] else j + 1
        if first >= len(tokens) or tokens[first].operator and tokens[first].text not in SUBSTITUTIONS:
            return None
        j = word_end(tokens, first)
        part = next((t for t in tokens[first:j] if t.operator or t.splits), None)
        if part is not None and unread is None:
            unread = part.text
    if j >= len(tokens) or tokens[j].operator:
        return None
    subcommand = tokens[j]
    if subcommand.expands and not filled:
        unread = subcommand.text if unread is None else unread
    elif subcommand.text != "test" or subcommand.expands:
        return None
    return Head(unread, j + 1, filled or subcommand.expands)


# The operators that open a subshell or a substitution, each closed by a ")". Each operator token of
# shell_tokens holds one operator, so its text is compared whole. The substitutions among them are
# words of a command, or parts of one.
OPENERS = {"(", "$(", "<(", ">("}
SUBSTITUTIONS = {"$(", "<(", ">("}


def word_end(tokens: list[Token], k: int) -> int:
    """The index after the word of bash that starts at tokens[k]: a word, or a substitution to the
    ")" that closes it, with each part glued to it (Token.joins), so GOMAXPROCS=$(nproc),
    -C=$(git rev-parse --show-toplevel)/mod and a$(b)$(c)d are one word each, as bash reads them."""
    while True:
        if tokens[k].operator and tokens[k].text in SUBSTITUTIONS:
            k = closing(tokens, k) or len(tokens)
        else:
            k += 1
        if k >= len(tokens) or not tokens[k].joins:
            return k


def fills(tokens: list[Token], k: int) -> Token | None:
    """The first part of the word at tokens[k] (word_end) that bash fills in: a part that expands, or
    a substitution; None for a word bash fills in nothing of."""
    return next((part for part in tokens[k:word_end(tokens, k)] if part.expands or part.operator), None)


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
# takes, from its manual: bash's builtin, command, eval and exec, and GNU time with its options,
# which bash's keyword time leading a command is not (past_time) (bash(1), SHELL BUILTIN COMMANDS
# and Pipelines; time(1)); env, nice, nohup, stdbuf, timeout and chroot of GNU coreutils 9.4, with
# env's -a (--argv0) of uutils' env 0.8 and env's lone -, which means -i; xargs of GNU findutils
# util-linux 2.39, an option whose value is optional taking none of the next word (nsenter -w);
# strace 6.8 and numactl 2.0.18, whose options their usage messages give, strace's long options
# that take a value taking it after an = and its -k, -r, -t, -T, -x, -y and --tips taking none of
# the next word, and numactl's options standing before the command it runs; GNU parallel;
# busybox, whose first word names its applet; and doas, pkexec, gosu and su-exec, with the words
# before their command that their manuals give (chroot's new root, taskset's mask, chrt's
# priority, gosu's and su-exec's user). An option a wrapper's entry does not list can take the
# next word as its value or none (program_words), as each of parallel's does. A program outside
# this table that runs its arguments as a command, at a place among them the reader cannot find
# (docker exec, kubectl exec, ssh, and valgrind, xvfb-run and the others of INPUT_RUNNERS, whose
# options are many), has no grammar here: each later word that names a program this check
# reads (KNOWN_PROGRAMS) can be the program it runs, and is read as one, so `docker exec ctr su ci
# -c '…'` reads su's -c; a go or test that bash fills in after it is its argument, and a go test of
# a plain go and test after it is read wherever it stands.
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
    "chroot": Wrapper(frozenset({"--userspec", "--groups"}), frozenset({"--skip-chdir"}), 1),
    "ionice": Wrapper(frozenset({"-c", "--class", "-n", "--classdata", "-p", "--pid", "-P", "--pgid", "-u", "--uid"}),
                      frozenset({"-t", "--ignore"}), 0),
    "taskset": Wrapper(frozenset(), frozenset({"-a", "--all-tasks", "-c", "--cpu-list"}), 1),
    "chrt": Wrapper(frozenset({"-T", "--sched-runtime", "-P", "--sched-period", "-D", "--sched-deadline"}),
                    frozenset({"-a", "--all-tasks", "-b", "--batch", "-d", "--deadline", "-f", "--fifo", "-i",
                               "--idle", "-m", "--max", "-o", "--other", "-p", "--pid", "-r", "--rr", "-R",
                               "--reset-on-fork", "-v", "--verbose"}), 1),
    "prlimit": Wrapper(frozenset({"-p", "--pid", "-o", "--output"}),
                       frozenset({"--noheadings", "--raw", "--verbose", "-c", "--core", "-d", "--data", "-e", "--nice",
                                  "-f", "--fsize", "-i", "--sigpending", "-l", "--memlock", "-m", "--rss", "-n",
                                  "--nofile", "-q", "--msgqueue", "-r", "--rtprio", "-s", "--stack", "-t", "--cpu",
                                  "-u", "--nproc", "-v", "--as", "-x", "--locks", "-y", "--rttime"}), 0),
    "nsenter": Wrapper(frozenset({"-t", "--target", "-W", "--wdns"}),
                       frozenset({"-a", "--all", "-m", "--mount", "-u", "--uts", "-i", "--ipc", "-n", "--net", "-p",
                                  "--pid", "-C", "--cgroup", "-U", "--user", "-T", "--time", "-S", "--setuid", "-G",
                                  "--setgid", "-r", "--root", "-w", "--wd", "-e", "--env", "-F", "--no-fork", "-Z",
                                  "--follow-context"}), 0),
    "unshare": Wrapper(frozenset({"-R", "--root", "-w", "--wd", "-S", "--setuid", "-G", "--setgid", "--map-user",
                                  "--map-group", "--map-users", "--map-groups", "--propagation", "--setgroups",
                                  "--monotonic", "--boottime"}),
                       frozenset({"-m", "--mount", "-u", "--uts", "-i", "--ipc", "-n", "--net", "-p", "--pid", "-U",
                                  "--user", "-C", "--cgroup", "-T", "--time", "-f", "--fork", "-r", "--map-root-user",
                                  "-c", "--map-current-user", "--map-auto", "--kill-child", "--mount-proc",
                                  "--keep-caps"}), 0),
    "setpriv": Wrapper(frozenset({"--ambient-caps", "--inh-caps", "--bounding-set", "--ruid", "--euid", "--rgid",
                                  "--egid", "--reuid", "--regid", "--groups", "--securebits", "--pdeathsig",
                                  "--selinux-label", "--apparmor-profile"}),
                       frozenset({"-d", "--dump", "--nnp", "--no-new-privs", "--clear-groups", "--keep-groups",
                                  "--init-groups", "--reset-env"}), 0),
    "strace": Wrapper(frozenset({"-E", "--env", "-I", "--interruptible", "-O", "--summary-syscall-overhead",
                                 "-P", "--trace-path", "-S", "--summary-sort-by", "-U", "--summary-columns",
                                 "-X", "--const-print-style", "-a", "--columns", "-b", "--detach-on", "-e",
                                 "-o", "--output", "-p", "--attach", "-s", "--string-limit", "-u", "--user",
                                 "--argv0", "--trace", "--signal", "--status", "--trace-fds", "--abbrev",
                                 "--verbose", "--raw", "--read", "--write", "--kvm", "--inject", "--fault",
                                 "--stack-trace-frame-limit", "--syscall-limit"}),
                      frozenset({"-A", "--output-append-mode", "-C", "--summary", "-c", "--summary-only",
                                 "-D", "--daemonize", "-d", "--debug", "-f", "--follow-forks", "-h", "--help",
                                 "-i", "--instruction-pointer", "-k", "--stack-trace", "-n", "--syscall-number",
                                 "-q", "--quiet", "-r", "--relative-timestamps", "-t", "--absolute-timestamps",
                                 "-T", "--syscall-times", "-v", "--no-abbrev", "-w", "--summary-wall-clock",
                                 "-x", "--strings-in-hex", "-y", "--decode-fds", "-Y", "--decode-pids",
                                 "-z", "--successful-only", "-Z", "--failed-only", "--kill-on-exit",
                                 "--output-separately", "--seccomp-bpf", "--tips"}), 0),
    "numactl": Wrapper(frozenset({"-i", "--interleave", "-p", "--preferred", "-P", "--preferred-many",
                                  "-C", "--physcpubind", "-N", "--cpunodebind", "--cpubind", "-m", "--membind",
                                  "-L", "--length", "-o", "--offset", "-M", "--shmmode", "-I", "--shmid",
                                  "-S", "--shm", "-f", "--file"}),
                       frozenset({"-a", "--all", "-b", "--balancing", "-l", "--localalloc", "-s", "--show",
                                  "-H", "--hardware", "--cpu-compress", "--version", "-t", "--strict",
                                  "-u", "--huge", "-T", "--touch", "-d", "--dump", "-D", "--dump-nodes"}), 0),
    "busybox": Wrapper(frozenset(), frozenset(), 0),
    "doas": Wrapper(frozenset({"-u", "-C"}), frozenset({"-n", "-s", "-L"}), 0),
    "pkexec": Wrapper(frozenset({"--user"}), frozenset({"--disable-internal-agent", "--keep-cwd"}), 0),
    "gosu": Wrapper(frozenset(), frozenset(), 1),
    "su-exec": Wrapper(frozenset(), frozenset(), 1),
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
# The shells: each runs as its commands the text its -c names, or its input where it has neither a
# -c nor a file to run (shell_arguments). The Bourne shells among them take an option word of one -
# or + that holds letters, c among them, which makes the first word after all the options its
# commands; they read an o's value in one of two ways. bash and dash, and ash and sh, which are one
# of them, give each o or O of a cluster the next word, in order (bash(1), INVOCATION, and dash's
# options()), so `-euo pipefail` and `-oc pipefail` take pipefail, and --rcfile and --init-file take
# the next word. ksh, mksh and zsh read their options with getopt, whose o takes the rest of its
# word, or the next word where nothing follows it (zsh -opipefail, zsh -feopipefail), and zsh's
# --emulate takes the next word. The others (csh, fish, pwsh, tcsh) take the word after their -c
# word, past their other option words.
NEXT_WORD_SHELLS = {"ash", "bash", "dash", "sh"}
GETOPT_SHELLS = {"ksh", "mksh", "zsh"}
SHELLS = NEXT_WORD_SHELLS | GETOPT_SHELLS | {"csh", "fish", "pwsh", "tcsh"}
SHELL_VALUE_OPTIONS = {"--rcfile", "--init-file", "--emulate"}
SHELL_SCRIPT_OPTION = re.compile(r"-[A-Za-z]*c[A-Za-z]*")


class ScriptOption(NamedTuple):
    """How a program other than a shell hands a word to a shell as its commands: the letter of its
    short option, which can stand in a word of one dash after its other letters; its long option,
    and the shortest start of it that names it alone among the program's long options, which
    getopt_long takes for it (--split for --split-string); whether it takes a value joined to the
    short option's word, and after an = of the long one; and whether it adds the command's
    remaining words to the text, as env adds them to -S's string."""
    letter: str
    long: str
    shortest: str
    joined: bool
    appends: bool


# The programs other than shells that hand a word to a shell as its commands, as their manuals
# give them: su and runuser of util-linux 2.39 (-c, --command), and its script (-c, --command);
# its flock, whose -c takes no value of its own, the command being the next word, so neither -c'…'
# nor --command=… runs, and whose --close and --conflict-exit-code share --co; and env of GNU
# coreutils 9.4 (-S, --split-string). su, runuser and script run a shell on their input where no
# -c names its commands.
SCRIPT_OPTIONS = {
    "env": ScriptOption("S", "--split-string", "--s", True, True),
    "flock": ScriptOption("c", "--command", "--com", False, False),
    "runuser": ScriptOption("c", "--command", "--c", True, False),
    "script": ScriptOption("c", "--command", "--c", True, False),
    "su": ScriptOption("c", "--command", "--c", True, False),
}
INPUT_SHELLS = {"runuser", "script", "su"}
# The programs whose words this check reads: those of WRAPPERS, which run the rest of their command,
# the shells, and the programs of SCRIPT_OPTIONS. Of them, bash's builtins run only in bash: another
# program can run none of them, so docker exec's exec is no program of its own.
KNOWN_PROGRAMS = set(WRAPPERS) | SHELLS | set(SCRIPT_OPTIONS)
BUILTINS = {"builtin", "command", "eval", "exec"}
# The programs outside WRAPPERS that run a command at a place among their words the reader cannot
# find, and hand it their input, as their manuals give them: docker, podman and kubectl exec and
# run with -i, ssh, and find's -exec (findutils 4.9); and ltrace, valgrind, xvfb-run,
# systemd-run, fakeroot, firejail, bwrap, tini, dumb-init, unbuffer and faketime, whose options
# this table does not list, so an option's value, as valgrind --log-file="$LOG"'s, is no program.
# So a here-string or a here-document reaches a shell their words name, as `docker exec -i ctr bash
# <<< '…'`. A word bash fills in can name any of them. Any other program, as grep or printf, reads
# its input as data, so `grep -q bash <<< '…'` hands bash nothing, and so does `prlimit -- printf
# bash <<< '…'`, whose prlimit runs printf; and strace and numactl, whose options WRAPPERS lists,
# run the program their words name and no other, so `strace -o f printf bash <<< '…'` hands bash
# nothing either.
INPUT_RUNNERS = {
    "bwrap", "docker", "dumb-init", "fakeroot", "faketime", "find", "firejail", "kubectl", "ltrace",
    "podman", "ssh", "systemd-run", "tini", "unbuffer", "valgrind", "xvfb-run",
}


def names_no_program(tokens: list[Token], k: int, leading: bool) -> bool:
    """Whether the word at tokens[k] (word_end), before a command's program, names none: a NAME=value
    word, a substitution glued to it among its parts (GOMAXPROCS=$(nproc)), that holds no GitHub
    expression, which bash does not split where it leads the command (leading), and which passes
    elsewhere, as one of env's, unless a part of it splits."""
    token = tokens[k]
    if token.operator or not ASSIGNMENT.match(token.text):
        return False
    parts = tokens[k:word_end(tokens, k)]
    return all("${{" not in part.text for part in parts) and (leading or not any(part.splits for part in parts))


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


def long_option(wrapper: Wrapper, word: str) -> str:
    """The long option of a program of WRAPPERS that word names: word itself where the wrapper's
    entry lists it, else the one long option of the entry that starts with it, which getopt_long
    takes for it (numactl --cpunode for --cpunodebind, strace --interrupt for --interruptible, env
    --split for --split-string); word itself where none does, and where more than one does, which
    getopt_long refuses as ambiguous. The entry lists no program's long options in full, so an
    abbreviation it reads as one of them can be ambiguous in the program."""
    if word in wrapper.values or word in wrapper.flags:
        return word
    named = [option for option in (*wrapper.values, *wrapper.flags)
             if option.startswith("--") and option.startswith(word)]
    return named[0] if len(named) == 1 else word


def option_takes(wrapper: Wrapper, text: str) -> int | None:
    """How many words after it the option word text of a program of WRAPPERS takes as its value:
    1 or 0, None where the wrapper's entry does not list it. A long option with an = holds its
    value, and one written short enough to name one option of the entry alone is that option
    (long_option); a word of one dash holds its letters' options, and the first of them that takes
    a value holds it in the letters after it, or takes the next word where none follow (-oL,
    -Eu user)."""
    if text.startswith("--"):
        if "=" in text:
            return 0
        name = long_option(wrapper, text)
        if name in wrapper.flags:
            return 0
        return 1 if name in wrapper.values else None
    for n, letter in enumerate(text[1:], 2):
        if f"-{letter}" in wrapper.values:
            return 0 if n < len(text) else 1
        if f"-{letter}" not in wrapper.flags:
            return None
    return 0


def past_target(tokens: list[Token], k: int) -> int | None:
    """The index after the target of the redirection tokens[k]: the word after it (word_end), a
    process or command substitution there to its ")", and each part glued to it; None where no
    target stands, or where it holds a GitHub expression, whose value GitHub puts in the text before
    bash reads it and which can end the word and add words to the command. bash splits no other
    target into words: one that expands to more than one is an ambiguous redirect, and the command
    does not run."""
    target = tokens[k + 1] if k + 1 < len(tokens) else None
    if target is None or target.operator and target.text not in SUBSTITUTIONS:
        return None
    after = word_end(tokens, k + 1)
    if any(not part.operator and "${{" in part.text for part in tokens[k + 1:after]):
        return None
    return after


class Place(NamedTuple):
    """Where a program of a simple command stands or can stand (program_words): the index of its
    word, the word of APPENDERS it runs under, or None, and the index of the program whose words
    hold it, a wrapper or a program this check reads no grammar for, or None for the command's
    first program."""
    index: int
    appender: Token | None
    parent: int | None


def program_words(tokens: list[Token], start: int, stop: int) -> list[Place]:
    """Each Place, before stop, where a program of the simple command from tokens[start] stands or
    can stand: its first program, past the words that open the command (past_openers, at its start
    and after bash's keyword time, past_time), its NAME=value words (names_no_program), with any
    substitution glued to them, and its redirections (past_target), wherever they stand; each
    program of WRAPPERS, which runs the rest of the command, and the program it runs, past each
    wrapper's options and operands; and, after a program this check reads no grammar for (one
    outside KNOWN_PROGRAMS, a word bash fills in, or a substitution), which can run any of its
    words, each later word that names a program of KNOWN_PROGRAMS, read on from there, as chroot's
    su and docker exec's bash, but for bash's BUILTINS after a program named on the line, which
    only bash runs. An option that a wrapper's entry does not list can take the next word as its
    value or none, so the program can stand at either word; a redirection between an option and
    its value is no value, since bash takes it away before the wrapper reads its words; and a lone
    - is env's -i, and a program's name under any other wrapper. The index of a word bash fills
    in, or of a substitution, that stands there is one too: what it runs this check cannot name.
    The words are read from a list of the readings still to make, in the order a reading that
    called itself would make them, so a line of thousands of programs needs no deeper stack."""
    found, added, seen, placed, covered = [], set(), set(), set(), set()
    # Each reading still to make: ("walk", k, wrapper, options, operands, value, appender, parent) or
    # ("words", k, appender, parent); the last is made first.
    tasks: list[tuple] = [("walk", past_openers(tokens, start, stop), None, False, 0, False, None, None)]

    def add(k: int, appender: Token | None, parent: int | None):
        place = Place(k, appender, parent)
        placed.add(k)
        if place not in added:
            added.add(place)
            found.append(place)

    def words_of(k: int, appender: Token | None, parent: int):
        # The words of the program at tokens[parent], which this check reads no grammar for: each
        # that names a program of KNOWN_PROGRAMS can be the program it runs; a builtin only where
        # bash fills that program in, which can be bash's eval. A word another program's words
        # already reached, or that already stands as a program, is not read again, so a line of
        # such programs is read once and not once for each of them.
        builtins = fills(tokens, parent) is not None
        while k < stop:
            if (k, builtins, appender is None) in covered:
                return
            covered.add((k, builtins, appender is None))
            token = tokens[k]
            if token.operator and REDIRECTION.fullmatch(token.text):
                k = past_target(tokens, k) or stop
                continue
            if token.operator and token.text not in SUBSTITUTIONS:
                return
            name = token.text.rsplit("/", 1)[-1]
            if not token.operator and not token.expands and name in KNOWN_PROGRAMS and (
                    builtins or name not in BUILTINS) and k not in placed:
                # Read the program it names first, then the words after it.
                tasks.append(("words", word_end(tokens, k), appender, parent))
                tasks.append(("walk", k, None, False, 0, False, appender, parent))
                return
            k = word_end(tokens, k)

    def walk(k: int, wrapper: Wrapper | None, options: bool, operands: int, value: bool, appender: Token | None,
             parent: int | None):
        while k < stop:
            state = (k, id(wrapper), options, operands, value, appender is None, parent)
            if state in seen:
                return
            seen.add(state)
            token = tokens[k]
            if token.operator and REDIRECTION.fullmatch(token.text):
                after = past_target(tokens, k)
                if after is None:
                    add(k + 1 if k + 1 < len(tokens) and not tokens[k + 1].operator else k, appender, parent)
                    return
                k = after
                continue
            if token.operator:
                # A substitution where the program stands names a program this check cannot read; a
                # subshell there holds commands of its own.
                add(k, appender, parent)
                if token.text in SUBSTITUTIONS:
                    tasks.append(("words", word_end(tokens, k), appender, k))
                return
            if value:
                # The value of the option before it: bash took any redirection between them away.
                k, value = word_end(tokens, k), False
                continue
            if wrapper is None and parent is None and not token.expands and token.text == "time":
                # bash's keyword time, which leads a pipeline: the command after it and its -p leads.
                k = past_time(tokens, k, stop)
                continue
            if names_no_program(tokens, k, wrapper is None):
                k = word_end(tokens, k)
                continue
            # An option word: one that starts with a - and holds no value bash fills in before an =,
            # nor one bash can make more words of (--user="$U" and --wd="$(pwd)" are an option and
            # its value, not a program).
            named = not token.expands or not token.spreads and "=" in token.text and not re.search(
                r"[$`]", token.text.split("=", 1)[0])
            if wrapper is not None and options and named and token.text.startswith("-") and (
                    token.text != "-" or "-" in wrapper.flags):
                if token.text == "--":
                    k, options = k + 1, False
                    continue
                takes = option_takes(wrapper, token.text)
                if takes is None:
                    # The option can take the next word or none: read the one, then the other.
                    tasks.append(("walk", k + 1, wrapper, options, operands, False, appender, parent))
                    tasks.append(("walk", k + 1, wrapper, options, operands, True, appender, parent))
                    return
                k, value = k + 1, takes == 1
                continue
            if wrapper is not None and operands:
                k, operands = word_end(tokens, k), operands - 1
                continue
            name = token.text.rsplit("/", 1)[-1]
            if fills(tokens, k) is not None or name not in WRAPPERS:
                add(k, appender, parent)
                if fills(tokens, k) is not None or name not in KNOWN_PROGRAMS:
                    tasks.append(("words", word_end(tokens, k), appender, k))
                return
            appender = appender or (token if name in APPENDERS else None)
            add(k, appender, parent)
            wrapper, options, operands, parent = WRAPPERS[name], True, WRAPPERS[name].operands, k
            k = past_openers(tokens, k + 1, stop) if name == "time" else k + 1

    while tasks:
        task = tasks.pop()
        if task[0] == "words":
            words_of(*task[1:])
        else:
            walk(*task[1:])
    return found


def past_time(tokens: list[Token], k: int, stop: int) -> int:
    """The index after bash's keyword time at tokens[k] and its -p, and the words that open a command
    after them (past_openers), as the ! of `time ! go test`: the command after them leads its
    pipeline, so a NAME=value word there sets a variable, as one at the command's start does."""
    k += 1
    if k < stop and not tokens[k].operator and tokens[k].text == "-p":
        k += 1
    return past_openers(tokens, k, stop)


def runner_of(tokens: list[Token], start: int, go: int) -> Token | None:
    """What, before the go of tokens[go] in the simple command from tokens[start], can run that go
    with words after its own: the first word that names a program of APPENDERS; the first word bash
    fills in, which can be xargs or name the program that runs go, as the "$RUNNER" of `"$RUNNER" go
    test` and the "$tool" of `env "$tool" go test`; and the first subshell or substitution, whose
    output can be, as `$(command -v xargs) go test`. The words that open the command (past_openers)
    name none, nor does bash's keyword time before them (past_time), nor a NAME=value word with the
    substitutions glued to it (names_no_program), as GOMAXPROCS=$(nproc), nor a redirection and its
    target, a process or command substitution there among them (past_target). None for none of
    these."""
    k = first = past_openers(tokens, start, go)
    leading = True
    while k < go:
        token = tokens[k]
        if token.operator and REDIRECTION.fullmatch(token.text):
            after = past_target(tokens, k)
            target = tokens[k + 1] if k + 1 < go else None
            if after is None or target is None:
                return target or token
            k = after
            continue
        if k == first and not token.operator and token.text == "time":
            k = past_time(tokens, k, go)
            continue
        if names_no_program(tokens, k, leading):
            k = word_end(tokens, k)
            continue
        k += 1
        if token.operator:
            return token
        leading = False
        if token.expands or token.text.rsplit("/", 1)[-1] in APPENDERS:
            return token
    return None


class Command(NamedTuple):
    """A simple command of a line as simple_command reads it: the index of the operator that ends it
    (command_end), its Places (program_words), the indices of the Places that each program's words
    hold, by the index of that program (Place.parent), the programs whose words can hold each
    Place's index, None for the command's first, and the index of the first Place whose word bash
    fills in, or None."""
    stop: int
    places: list[Place]
    programs: dict[int, list[int]]
    parents: dict[int, set[int | None]]
    filled: int | None


def simple_command(tokens: list[Token], start: int) -> Command:
    """The Command that starts at tokens[start]."""
    stop = command_end(tokens, start)
    places = program_words(tokens, start, stop)
    programs: dict[int, list[int]] = {}
    parents: dict[int, set[int | None]] = {}
    for place in places:
        parents.setdefault(place.index, set()).add(place.parent)
        if place.parent is not None and place.index > place.parent:
            programs.setdefault(place.parent, []).append(place.index)
    filled = min((place.index for place in places if fills(tokens, place.index)), default=None)
    return Command(stop, places, programs, parents, filled)


def runner_at(tokens: list[Token], command: Command, place: Place) -> Token | None:
    """What runs the program at place and can hand it words this check cannot read: the word of
    APPENDERS it runs under, else the first part bash fills in (fills) of a word at a Place of the
    command before it, which can name xargs or parallel; None for neither."""
    if place.appender is not None:
        return place.appender
    if command.filled is not None and command.filled < place.index:
        return fills(tokens, command.filled)
    return None


def input_reaches(tokens: list[Token], command: Command, k: int) -> bool:
    """Whether the command's input can reach the program at tokens[k]: it is the command's first
    program, or a program that hands its input on runs it, in some reading of the command (one of
    WRAPPERS, one of INPUT_RUNNERS, or a word bash fills in or a substitution, which can name one).
    grep's input, as `grep -q bash <<< '…'`'s, reaches no program its words name."""
    seen, todo = set(), [k]
    while todo:
        k = todo.pop()
        for parent in command.parents.get(k, ()):
            if parent is None or fills(tokens, parent) is not None:
                return True
            name = tokens[parent].text.rsplit("/", 1)[-1]
            if (name in WRAPPERS or name in INPUT_RUNNERS) and parent not in seen:
                seen.add(parent)
                todo.append(parent)
    return False


def filled_runner(tokens: list[Token], start: int, go: int) -> tuple[bool, Token | None]:
    """For a go test whose go or test bash fills in, with its go at tokens[go] in the simple command
    from tokens[start]: whether it counts, and what runs it, or None. It counts where the program of
    its command can stand (program_words), and where a word bash fills in, or a substitution, stands
    there before it, since that word can name the program that runs it; elsewhere it is an argument
    of another program. What runs it is the word of APPENDERS it runs under, else that word."""
    places = program_words(tokens, start, go + 1)
    appender = next((place.appender for place in places if place.index == go and place.appender), None)
    unknown = next((fills(tokens, place.index) for place in places
                    if place.index < go and fills(tokens, place.index)), None)
    return any(place.index == go for place in places) or unknown is not None, appender or unknown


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
            substitution = next((m for m in range(j + 1, after) if tokens[m].operator), None)
            if substitution is not None:
                inner = substitution if inner is None else inner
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


class Heredoc(NamedTuple):
    """A here-document a line opens (heredoc_ends): the word that ends it; whether its lines and
    that word lose their leading tabs; whether a program of its command reads its lines as commands
    (program_reading); the word that runs that program and can hand it words this check cannot
    read, or None; and whether bash fills values into its lines before that program reads them,
    which it does where no character of the end word is quoted (bash(1), Here Documents)."""
    end: str
    tabs: bool
    read: bool
    runner: Token | None
    filled: bool


def heredoc_ends(line: str) -> list[Heredoc]:
    """Each here-document a line of bash opens, in order (Heredoc): <<WORD and <<'WORD' keep their
    lines' leading tabs, and the dash form, <<-WORD or <<- WORD, loses them. A << inside arithmetic
    is a shift, and opens none (without_arithmetic). None for a line that opens none or that
    shell_tokens cannot split."""
    tokens = shell_tokens(without_arithmetic(line)) or []
    found = []
    for k in range(len(tokens) - 1):
        if not tokens[k].operator or not re.fullmatch(r"\d*<<-?", tokens[k].text) or tokens[k + 1].operator:
            continue
        command = simple_command(tokens, command_start(tokens, k))
        readers = [reading for reading in (program_reading(tokens, command, place) for place in command.places)
                   if reading.input]
        runner = next((reading.runs for reading in readers if reading.runs is not None), None)
        found.append(Heredoc(tokens[k + 1].text, tokens[k].text.endswith("-"), bool(readers), runner,
                             not tokens[k + 1].quoted))
    return found


def fill_heredoc_line(raw: str) -> tuple[str, list[str], str | None]:
    """A line of a here-document whose end word is unquoted, as bash hands it on to the program
    that reads the document: the line with the backslash taken off before a $, a backtick or a
    backslash, and each command substitution bash runs written as OUTPUT, the value bash fills in;
    the bodies of those substitutions, each $(...)'s and each backtick's, whatever quotes stand
    around them, each a command of the outer shell's own; and the first expansion bash fills in,
    as a refusal names it, or None. A quote is text here, and only a backslash keeps a $ or a
    backtick from expanding, so bash runs the go test of `echo '$(go test -v)'` and hands the
    program its output, and runs none of `echo "\\$(go test -v)"`, which it hands on as
    `echo "$(go test -v)"` for that program to read by its own quote rules."""
    text, bodies, first, i = [], [], None, 0
    while i < len(raw):
        if raw[i] == "\\":
            text.append(raw[i + 1] if raw[i + 1:i + 2] in ("\\", "$", "`") else raw[i:i + 2])
            i += 2
            continue
        if raw[i] == "`":
            close = backtick_close(raw, i, "")
            first = first if first is not None else (raw[i:close + 1] if close is not None else "`")
            if close is None:
                text.append(raw[i])
                i += 1
                continue
            bodies.append(BACKTICK_ESCAPE.sub(r"\1", raw[i + 1:close]))
            text.append(OUTPUT)
            i = close + 1
            continue
        if raw[i] == "$" and DOLLAR_EXPANDS.match(raw, i + 1):
            first = first if first is not None else expansion_at(raw, i)
            close = substitution_close(raw, i) if raw.startswith("$(", i) else None
            if close is not None:
                bodies.append(raw[i + 2:close])
                text.append(OUTPUT)
                i = close + 1
                continue
        text.append(raw[i])
        i += 1
    return "".join(text), bodies, first


class Line(NamedTuple):
    """A line of a run: script as command_lines reads it; the Refusal of each go test on it, or
    None (document_refusal); and the bodies of the command substitutions the outer shell runs as
    it fills a here-document's line in (fill_heredoc_line), each a command of the outer shell's
    own, read as any line's and given no refusal of the line's (commands_of)."""
    text: str
    refusal: Refusal | None
    bodies: tuple[str, ...] = ()


def document_refusal(document: Heredoc, expansion: str | None) -> Refusal | None:
    """The Refusal of each go test on a line of a here-document (Line): none where no program
    reads its lines as commands; the refusal of the word that runs that program where this check
    cannot read that word (runner_refusal); and REPARSED, naming the first value bash fills into
    the line (fill_heredoc_line), since the program then parses that value as commands of its
    own."""
    if not document.read:
        return None
    if document.runner is not None:
        return runner_refusal(document.runner)
    return Refusal(Reason.REPARSED, expansion) if expansion else None


def command_lines(script: str) -> list[Line]:
    """The lines of a run: script as bash reads its commands, with comments and blank lines aside:
    a quote that does not close on its line runs on across the newline to the line where it closes,
    as bash reads it; a line that ends in a backslash, one that no other backslash escapes and that
    is outside a quote and a comment, goes on with the next line with nothing between, as bash
    removes the backslash and the newline; and the lines of a here-document are each read alone, as
    before its quote rules, with the refusal its document gives them (document_refusal). A line of
    a document that a program reads as commands, and that bash fills values into, is read as bash
    hands it to that program (fill_heredoc_line); every other line of a document stands as it is,
    since a program that reads the document as data, as `cat <<EOF` does, runs none of it, and
    bash fills nothing into a document whose end word is quoted. A line that starts with a # is
    kept where bash runs a command substitution of it, since bash runs it before the program reads
    any comment. A quote that never closes leaves the rest of the script as one line, which
    shell_tokens cannot split. Each line reads a CI gotestsum command as its go test (as_go_test),
    as script_lines does."""
    lines, pending, heredocs = [], None, []
    for raw in script.split("\n"):
        if heredocs:
            document = heredocs[0]
            if (raw.lstrip("\t") if document.tabs else raw) == document.end:
                heredocs.pop(0)
            else:
                filled, bodies, expansion = fill_heredoc_line(raw) if document.filled else (raw, [], None)
                lines.append((filled if document.read else raw,
                              document_refusal(document, expansion), tuple(bodies)))
            continue
        text = raw if pending is None else pending + raw
        quote, comment = end_state(text)
        if quote is not None:
            pending = text + "\n"
            continue
        if not comment and (len(text) - len(text.rstrip("\\"))) % 2 == 1:
            pending = text[:-1]
            continue
        lines.append((text, None, ()))
        pending = None
        heredocs = heredoc_ends(text)
    if pending is not None:
        # A quote that never closes: the line is the rest of the script, without the newline the
        # loop added after its last line.
        lines.append((pending.removesuffix("\n"), None, ()))
    stripped = ((text.strip(" \t"), refusal, bodies) for text, refusal, bodies in lines)
    return [Line(as_go_test(text), refusal, bodies) for text, refusal, bodies in stripped
            if bodies or text and not text.startswith("#")]


# The words that start GNU parallel's inputs and end its command words: ::: and :::+ before inputs
# written on the line, :::: and ::::+ before files of inputs.
PARALLEL_INPUTS = {":::", "::::", ":::+", "::::+"}


def command_end(tokens: list[Token], k: int) -> int:
    """The index of the operator that ends the simple command that holds tokens[k] (COMMAND_ENDS or
    a ")"), past each subshell and substitution that opens in it from tokens[k] on, or
    len(tokens)."""
    m = k
    while m < len(tokens):
        token = tokens[m]
        if token.operator and token.text in OPENERS:
            m = closing(tokens, m) or len(tokens)
        elif token.operator and (token.text in COMMAND_ENDS or token.text == ")"):
            return m
        else:
            m += 1
    return len(tokens)


def next_part(tokens: list[Token], m: int, stop: int) -> int | None:
    """The index of the first word or substitution from tokens[m] before stop, past redirections
    and their targets (past_target); None where the command ends first."""
    while m < stop:
        token = tokens[m]
        if token.operator and REDIRECTION.fullmatch(token.text):
            m = past_target(tokens, m) or stop
        elif token.operator and token.text not in SUBSTITUTIONS:
            return None
        else:
            return m
    return None


def word_text(tokens: list[Token], k: int) -> str:
    """The text of the word at tokens[k] (word_end) as a program that parses it again is handed it:
    each part's handed text (Token.handed), and OUTPUT for a substitution among its parts, since
    that program gets the substitution's output, not its command."""
    end, parts, m = word_end(tokens, k), [], k
    while m < end:
        if tokens[m].operator:
            parts.append(OUTPUT)
            m = closing(tokens, m) or end
        else:
            parts.append(tokens[m].handed)
            m += 1
    return "".join(parts)


def shell_word(tokens: list[Token], k: int) -> str:
    """The word at tokens[k] written so that a shell reads it back as one word: in single quotes
    where bash fills in no part of it, and in double quotes where it does, each value it fills in
    left to expand, so a shell that parses the text again sees that value as a value."""
    text = word_text(tokens, k)
    if fills(tokens, k) is None:
        return "'" + text.replace("'", "'\\''") + "'"
    return '"' + re.sub(r'(["\\`])', r"\\\1", text) + '"'


def text_refusal(runs: Token | None, filled: Token | None) -> Refusal | None:
    """The Refusal of each go test in a text a program hands a shell: the refusal of the word that
    runs that program and can hand it words this check cannot read (runner_refusal); else REPARSED
    where the word that holds the text has a part bash or GitHub fills in (fills), naming its first
    expansion, since the shell then parses that value as commands of its own, a -v or a closing
    quote among them; else None."""
    if runs is not None:
        return runner_refusal(runs)
    if filled is not None:
        return Refusal(Reason.REPARSED, filled.filled or filled.text)
    return None


class ShellArguments(NamedTuple):
    """How a shell reads its words (shell_arguments): the index of the word it runs as its commands
    (its -c), or None; whether it reads its commands from its input; and the index of the first word
    among its options that bash fills in, which can be any options, or None."""
    script: int | None
    input: bool
    unread: int | None


def shell_arguments(tokens: list[Token], p: int, stop: int, grammar: str) -> ShellArguments:
    """How the shell at tokens[p] reads its words before stop, under one grammar of its options:
    past redirections and their targets, its options run to the first word that is none, or past a
    -- or a lone -. A Bourne shell's option word of one - or + holds letters: under "next"
    (NEXT_WORD_SHELLS), each o or O takes one word after it, in order; under "getopt"
    (GETOPT_SHELLS), an o takes the rest of its word, or the next word where nothing follows it;
    under both, c makes the first word after all the options its commands, s reads its commands
    from its input, and --rcfile and --init-file take the next word. Under "other", a -c word
    (SHELL_SCRIPT_OPTION) takes the next word that is no option word as its commands. A shell with
    no -c reads its input as commands where no word names a file for it to run, or under s. A word
    bash fills in where an option or the first word after them stands can be either: it is the
    commands after a -c, and, as options, it can make any later word the commands, or the input
    (unread)."""
    command = from_input = False
    m = next_part(tokens, word_end(tokens, p), stop)
    while m is not None:
        if fills(tokens, m) is not None:
            return ShellArguments(m if command else None, not command, m)
        text = tokens[m].text
        if text in ("--", "-"):
            m = next_part(tokens, m + 1, stop)
            break
        if text[:1] not in "-+" or len(text) == 1:
            break
        takes = 1 if text in SHELL_VALUE_OPTIONS else 0
        if not text.startswith("--") and grammar != "other":
            letters = text[1:]
            if grammar == "getopt" and "o" in letters:
                takes = 0 if letters.index("o") + 1 < len(letters) else 1
                letters = letters[:letters.index("o")]
            elif grammar == "next":
                takes = letters.count("o") + letters.count("O")
            command = command or text[0] == "-" and "c" in letters
            from_input = from_input or text[0] == "-" and "s" in letters
        elif not text.startswith("--") and text[0] == "-" and SHELL_SCRIPT_OPTION.fullmatch(text):
            m = next_part(tokens, m + 1, stop)
            while m is not None and fills(tokens, m) is None and tokens[m].text[:1] in "-+" and (
                    len(tokens[m].text) > 1):
                m = next_part(tokens, m + 1, stop)
            return ShellArguments(m, False, None)
        m = next_part(tokens, m + 1, stop)
        for _ in range(takes):
            if m is None:
                break
            m = next_part(tokens, word_end(tokens, m), stop)
    if command:
        return ShellArguments(m, False, None)
    return ShellArguments(None, m is None or from_input, None)


def split_string(text: str) -> str:
    """env's -S string as a shell reads it: env splits it at blanks outside quotes and at a \\_
    outside single quotes, which is a space inside double quotes (GNU coreutils 9.4, env -S), and a
    space read by a shell does the same, so each such \\_ is written as a space."""
    out, quote, i = [], None, 0
    while i < len(text):
        c = text[i]
        if quote == "'":
            quote = None if c == "'" else quote
        elif c == "\\" and i + 1 < len(text):
            out.append(" " if text[i + 1] == "_" else text[i:i + 2])
            i += 2
            continue
        elif quote == '"':
            quote = None if c == '"' else quote
        elif c in "'\"":
            quote = c
        out.append(c)
        i += 1
    return "".join(out)


def option_texts(tokens: list[Token], p: int, stop: int, end: int,
                 option: ScriptOption) -> list[tuple[str, Token | None]]:
    """The texts the program at tokens[p] hands a shell through its option of SCRIPT_OPTIONS among
    its words before stop, each with the first part bash fills in of the word that holds it (fills),
    or None: the option in a word of one dash after the program's other letters (su -lc '…', env
    -iS '…'), joined to its value or not as the program takes it, or as the long option, or a start
    of it that names it alone (env --split). env adds the command's remaining words, to end, to the
    -S string, which it splits as split_string reads, each as one word as it stands (shell_word),
    since env hands each to the program as it is."""
    texts = []
    m = next_part(tokens, word_end(tokens, p), stop)
    while m is not None:
        text, value, holder = tokens[m].text, None, None
        name, matched = text.split("=", 1)[0], False
        if text.startswith("--") and len(name) >= len(option.shortest) and option.long.startswith(name) and (
                "=" not in text or option.joined):
            matched = True
            if "=" in text:
                value, holder = tokens[m].handed[len(name) + 1:], m
        elif text.startswith("-") and not text.startswith("--"):
            i = text.find(option.letter, 1)
            if i == 1 or i > 1 and text[1:i].isalpha():
                matched = i + 1 == len(text) or option.joined
                if i + 1 < len(text) and option.joined:
                    value, holder = tokens[m].handed[i + 1:], m
        if matched:
            last = m
            if value is None:
                last = next_part(tokens, word_end(tokens, m), end)
                if last is None:
                    break
                value, holder = word_text(tokens, last), last
            words = [split_string(value) if option.appends else value]
            n = next_part(tokens, word_end(tokens, last), end) if option.appends else None
            while n is not None:
                words.append(shell_word(tokens, n))
                n = next_part(tokens, word_end(tokens, n), end)
            texts.append((" ".join(words), fills(tokens, holder)))
        m = next_part(tokens, word_end(tokens, m), stop)
    return texts


def reads_back(tokens: list[Token], k: int) -> bool:
    """Whether the word at tokens[k] reads back as the same word where a shell parses its text
    again: one token, nothing of it quoted and nothing filled in. A text made of such words alone
    gives the line's own words again, which the line's reading already reads."""
    token = tokens[k]
    return word_end(tokens, k) == k + 1 and not token.operator and not token.quoted and not token.expands


def parallel_texts(tokens: list[Token], command: Command, k: int) -> list[tuple[str, bool, Token | None, bool]]:
    """The texts GNU parallel at tokens[k] hands a shell, each with whether words of its input reach
    it, the first part bash fills in of the words that hold it, or None, and whether those words
    read back as they stand (reads_back): its command words, from each Place its program can stand
    (Command.programs) to its first input marker, joined with spaces, which they reach; and, where
    it can have no command words, each input after the first ::: on the line, which it runs as a
    command, which they reach where another group of inputs follows, whose words it joins to each,
    and do not where none does. Inputs from a file (::::) or from standard input are no text of the
    line."""
    stop = command.stop
    programs = [m for m in command.programs.get(k, []) if not tokens[m].operator]
    texts = []
    for first in (m for m in programs if tokens[m].text not in PARALLEL_INPUTS):
        words, filled, plain, m = [], None, True, first
        while m is not None and tokens[m].text not in PARALLEL_INPUTS:
            words.append(word_text(tokens, m))
            filled = filled or fills(tokens, m)
            plain = plain and reads_back(tokens, m)
            m = next_part(tokens, word_end(tokens, m), stop)
        texts.append((" ".join(words), True, filled, plain))
    if not programs or any(tokens[m].text in PARALLEL_INPUTS for m in programs):
        groups, m = [], next_part(tokens, word_end(tokens, k), stop)
        while m is not None:
            if tokens[m].text in PARALLEL_INPUTS:
                groups.append((tokens[m].text, []))
            elif groups:
                groups[-1][1].append(m)
            m = next_part(tokens, word_end(tokens, m), stop)
        if groups and groups[0][0] in (":::", ":::+"):
            texts += [(word_text(tokens, m), len(groups) > 1, fills(tokens, m), reads_back(tokens, m))
                      for m in groups[0][1]]
    return texts


class Reading(NamedTuple):
    """What a program of a simple command hands a shell (program_reading): the texts of its words,
    each with the Refusal of each go test in it (text_refusal); whether it reads its input as
    commands; and the word that runs it and can hand it words this check cannot read, which a text
    from its input gets, or None."""
    texts: list[tuple[str, Refusal | None]]
    input: bool
    runs: Token | None


def program_reading(tokens: list[Token], command: Command, place: Place) -> Reading:
    """What the program at place of command hands a shell, as its grammar reads its words up to the
    program it runs (Command.programs) or the command's end: a shell's -c and input
    (shell_arguments); the option of SCRIPT_OPTIONS of su, runuser, script, flock and env
    (option_texts), and the input of the first three where no -c names their commands, since they
    run a shell on it; eval's words to the end of its command, joined with spaces as eval joins
    them; and parallel's (parallel_texts). An eval that another eval runs, and a parallel that
    another parallel runs, stand in that one's text, which is read on its own, so their words are
    read there, once, and not again for each of the chain; and an eval's or a parallel's text whose
    words each read back as they stand (reads_back) is not read at all, since it gives the line's
    own words again. A word bash fills in, or a
    substitution, where the program stands can be a shell and is read as a Bourne one under each of
    the two grammars, run by itself. A text is run by what runs the program (runner_at), and a text
    of eval's words, a shell's operand or a program's option is parsed again where a part of its word
    is filled in (text_refusal). A program reads the command's input only where that input reaches
    it (input_reaches) and no program of APPENDERS runs it, which reads that input itself."""
    k, stop = place.index, command.stop
    runner = runner_at(tokens, command, place)
    filled = fills(tokens, k)
    name = None if filled is not None else tokens[k].text.rsplit("/", 1)[-1]
    end = min(command.programs.get(k, []), default=stop)
    texts, from_input, runs = [], False, runner
    if filled is not None and filled.operator and filled.text not in SUBSTITUTIONS:
        return Reading(texts, False, None)
    if filled is not None or name in SHELLS:
        grammars = ("next", "getopt") if filled is not None else (
            "next" if name in NEXT_WORD_SHELLS else "getopt" if name in GETOPT_SHELLS else "other",)
        runs = runner or filled
        for grammar in grammars:
            reading = shell_arguments(tokens, k, end, grammar)
            if reading.script is not None:
                texts.append((word_text(tokens, reading.script), text_refusal(runs, fills(tokens, reading.script))))
            if reading.unread is not None:
                # Options this check cannot read can make any later word its commands, or its input.
                unread_runs = runs or fills(tokens, reading.unread)
                m = next_part(tokens, word_end(tokens, reading.unread), end)
                while m is not None:
                    texts.append((word_text(tokens, m), text_refusal(unread_runs, fills(tokens, m))))
                    m = next_part(tokens, word_end(tokens, m), end)
                if reading.input:
                    runs = unread_runs
            from_input = from_input or reading.input
    elif name in SCRIPT_OPTIONS:
        found = option_texts(tokens, k, end, stop, SCRIPT_OPTIONS[name])
        texts += [(text, text_refusal(runner, holder)) for text, holder in found]
        from_input = name in INPUT_SHELLS and not found
    elif name == "eval" and (place.parent is None or tokens[place.parent].text.rsplit("/", 1)[-1] != "eval"):
        words, holder, plain, m = [], None, True, next_part(tokens, word_end(tokens, k), stop)
        while m is not None:
            words.append(word_text(tokens, m))
            holder = holder or fills(tokens, m)
            plain = plain and reads_back(tokens, m)
            m = next_part(tokens, word_end(tokens, m), stop)
        if not plain:
            texts.append((" ".join(words), text_refusal(runner, holder)))
    elif name == "parallel" and (
            place.appender is tokens[k] or place.appender.text.rsplit("/", 1)[-1] != "parallel"):
        # place.appender is this parallel's own token where no other program of APPENDERS runs it.
        texts += [(text, text_refusal(runner if reach else None, holder))
                  for text, reach, holder, plain in parallel_texts(tokens, command, k) if not plain]
    reads = from_input and place.appender is None and input_reaches(tokens, command, k)
    return Reading(texts, reads, runs)


def script_texts(tokens: list[Token]) -> list[tuple[str, Refusal | None]]:
    """The texts in the words of a line that a shell runs as commands of their own, which
    commands_of reads as scripts of their own, each with the Refusal of each go test in it, or
    None: the body of each command substitution the outer shell runs (Token.inner); each word that
    holds a newline, a quoted string that spans lines, as the body of bash -c or sh -c (and of
    python -c, whose own quotes then hold its strings), whatever runs it; and, for each simple
    command of the line (command_start, command_end), what each program at each of its Places
    hands a shell (program_reading), with each here-string of the command where that program reads
    its input as commands. A text given more than once is kept once, with a refusal where any
    gives one, whichever word gives it."""
    kept: dict[str, Refusal | None] = {}

    def keep(text: str, refusal: Refusal | None):
        if kept.get(text) is None:
            kept[text] = refusal

    for token in tokens:
        for body in token.inner:
            keep(body, None)
        if not token.operator and "\n" in token.text:
            keep(token.handed, None)
    for start in command_starts(tokens):
        command = simple_command(tokens, start)
        here_strings = [h + 1 for h in range(start, command.stop - 1)
                        if tokens[h].operator and tokens[h].text.endswith("<<<") and command_start(tokens, h) == start
                        and (not tokens[h + 1].operator or tokens[h + 1].text in SUBSTITUTIONS)]
        for place in command.places:
            reading = program_reading(tokens, command, place)
            for text, refusal in reading.texts:
                keep(text, refusal)
            if reading.input:
                for h in here_strings:
                    keep(word_text(tokens, h), text_refusal(reading.runs, fills(tokens, h)))
    return list(kept.items())


def command_starts(tokens: list[Token]) -> list[int]:
    """The index of the first token of each simple command of a line, as command_start gives each:
    the line's first, and the one after each operator that ends a command or opens a subshell or a
    substitution, and after each ")" that closes nothing opened before it, as a case arm's."""
    starts, opened = {0}, 0
    for k, token in enumerate(tokens):
        if not token.operator:
            continue
        if token.text in OPENERS:
            opened += 1
            starts.add(k + 1)
        elif token.text == ")" and opened:
            opened -= 1
        elif token.text == ")" or token.text in COMMAND_ENDS:
            starts.add(k + 1)
    return sorted(start for start in starts if start < len(tokens))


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


# The go tests of each script commands_of has read, for the whole run of this check: each eval or
# parallel of a chain of them gives the rest of the chain as a text of its own, and reading each
# text again for each text that holds it doubles the work with each word. GoTest holds its
# arguments as a tuple, and go_test_commands hands each caller a list of its own, so no caller can
# change what this dictionary keeps.
READ: dict[str, tuple[GoTest, ...]] = {}


class LineReading(NamedTuple):
    """One line of a script as commands_of reads it, before the texts of its words are read: the
    Line; the go test of a line shell_tokens cannot split, or None, which no refusal of the line's
    reaches; each go test the line's own words give; and each text of the line that a shell runs as
    commands of its own, with the Refusal of each go test in it, or None, and whether the outer
    shell runs it, which the command substitutions it fills the line in with are (Line.bodies) and
    the texts of its words (script_texts) are not."""
    line: Line
    unsplit: GoTest | None
    found: list[GoTest]
    texts: list[tuple[str, Refusal | None, bool]]


def commands_of(script: str) -> tuple[GoTest, ...]:
    """Each `go test` command of a run: script, as a GoTest, read over command_lines: one
    go_test_head reads at a go, and read_arguments to the end of the command; the words of a
    substitution read_arguments passes over as a redirection's target are read for a go test of
    their own, and so is each text of a line that a shell runs (script_texts), and the body of each
    command substitution the outer shell runs as it fills a here-document's line in (Line.bodies),
    keeping each go test the line's own reading did not already give. The scripts are read from a
    list of the readings still to make, each script's lines read before its texts (line_reading)
    and joined after them (joined_lines), in the order a reading that called itself would read
    them, so no depth of nesting needs a deeper stack: 500 "$(…)" nested in one another raised
    RecursionError where this reading called itself. A text is read unless it is a script this
    reading has started and not finished, as the script's whole line again, which this reading has
    split: each text is a part of the words of the script it came from, so the reading ends. A
    text is read once (READ), however many texts hold it: each eval or parallel of a chain of them
    gives the rest of the chain as a text of its own, and reading each text again for each text
    that holds it doubles the work with each word. A head of a plain go and test counts anywhere on
    the line, so one after a program of any name counts. A head whose go or test bash fills in
    ("$GO" test, go "$verb", $(command -v go) test) counts where filled_runner says it does;
    elsewhere such a word is an argument of another program, as the "$dir" test of
    `make -C "$dir" test` or the go "$GOVERSION" of `echo go "$GOVERSION"`. Its refusal is APPENDS
    or RUNNER (runner_refusal) for one that a program of APPENDERS, or a word this check cannot
    read, runs (runner_of, filled_runner); for each go test of a text a shell runs, the text's
    (script_texts), and of a here-document's line, the line's (Line), but for a go test of a
    command substitution the outer shell runs as it fills that line in; else UNREAD for one whose
    head or arguments hold what this check could not read past, naming it; and UNSPLIT for a line
    that shell_tokens cannot split and that holds a go test head in any form go_test_head reads
    (UNSPLIT_GO_TEST)."""
    if script in READ:
        return READ[script]
    # Each script still to read, and whether its texts are read already; and the scripts this
    # reading has started and not finished.
    stack: list[tuple[str, bool]] = [(script, False)]
    open_scripts: set[str] = set()
    readings: dict[str, list[LineReading]] = {}
    while stack:
        text, texts_read = stack.pop()
        if texts_read:
            commands = tuple(joined_lines(readings.pop(text), open_scripts))
            open_scripts.discard(text)
            READ[text] = commands
            continue
        if text in READ or text in open_scripts:
            continue
        readings[text] = [line_reading(line) for line in command_lines(text)]
        open_scripts.add(text)
        # The last reading pushed is the first made, so the texts are pushed back to front.
        stack.append((text, True))
        stack += [(inner, False) for reading in reversed(readings[text])
                  for inner, _, _ in reversed(reading.texts)]
    return READ[script]


def read_texts(texts: list[tuple[str, Refusal | None, bool]], found: list[tuple[GoTest, bool]],
               open_scripts: set[str]) -> list[tuple[GoTest, bool]]:
    """found, with each go test of each text (READ) that it does not already hold, each with the
    text's refusal where it has one and whether the outer shell runs it. A text that is a script
    the reading has started and not finished (open_scripts) is not read: it is that script's whole
    line again, which the reading has split."""
    for text, refusal, outer in texts:
        if text in open_scripts:
            continue
        for test in READ[text]:
            if refusal is not None:
                test = test._replace(refusal=refusal)
            if not any(test.arguments == own.arguments and test.refusal == own.refusal for own, _ in found):
                found.append((test, outer))
    return found


def line_reading(line: Line) -> LineReading:
    """What one line of a script gives commands_of before the texts of its words are read
    (LineReading)."""
    tokens = shell_tokens(line.text)
    unsplit, read_to, found = None, 0, []
    if tokens is None:
        if UNSPLIT_GO_TEST.search(line.text):
            unsplit = GoTest(line.text, (), Refusal(Reason.UNSPLIT, ""))
        tokens = []
    # A token that a go test command read is no start of another: the -C directory of
    # `go -C "$dir" test`, as a word bash fills in before test, would otherwise count again.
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
        found.append(GoTest(line.text, tuple(read.words), refusal))
    texts = [(text, refusal, False) for text, refusal in script_texts(tokens)]
    return LineReading(line, unsplit, found, texts + [(body, None, True) for body in line.bodies])


def joined_lines(readings: list[LineReading], open_scripts: set[str]) -> list[GoTest]:
    """The go tests of a script, line by line: those of each line and of the texts of its words
    (read_texts), with the line's refusal on each but those of the command substitutions the outer
    shell runs as it fills the line in, which are commands of the outer shell's own."""
    commands = []
    for line, unsplit, own, texts in readings:
        if unsplit is not None:
            commands.append(unsplit)
        found = read_texts(texts, [(test, False) for test in own], open_scripts)
        if line.refusal is not None:
            found = [(test if outer else test._replace(refusal=line.refusal), outer) for test, outer in found]
        commands += [test for test, _ in found]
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
        case Reason.REPARSED:
            return (f"whose go test stands in a text that a shell parses again after bash or GitHub fills "
                    f"{json.dumps(refusal.word)} into it, so its value is read as words of the command, a -v "
                    f"or a quote that ends the one around it among them, which this check cannot read, and "
                    f"the job runs {RESULTS_ACTION}, which reads the job's go test -json report. Write the "
                    f"text so the outer shell fills in nothing in it (in single quotes, or a here-document "
                    f"whose end word is quoted), and hand a value to the shell as an argument it reads in "
                    f"double quotes, as bash -c 'go test -json -run \"$1\" ./...' _ \"$pattern\"")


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
    commands of its own (script_texts) is held to the same, and is refused where the text holds a
    value bash or GitHub fills in, which that shell parses again (Reason.REPARSED). A job with no
    `go test -json` command where this rule reads it is refused too. The rule does not tie a command
    to the report path the action is given: a job that makes its report in a script or another
    job's artifact, and holds an unrelated `go test -json` of its own, passes, so the report is made
    in a run: step of the job. Returns its one report line, which says how many jobs and commands
    it read, so a run that read none says so."""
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
                                            f"`go test -json` where this check reads it: the report the action reads "
                                            f"is held to no -v but -json's own test2json, so the go test -json "
                                            f"command that makes it is a line of a run: step of the same job"))
    return [f"{RESULTS_ACTION}: run by {jobs} job(s), which hold {commands} go test command(s)"]
