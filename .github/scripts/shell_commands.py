"""Just enough shell to find each simple command's first word in a workflow step's `run:` or a
script.

check-release-credentials.sh imports it from the repository it checks, running
`PYTHONDONTWRITEBYTECODE=1 PYTHONPATH=.github/scripts python3` from that repository's root, and
classifies each command commands_of returns. check-log-guard.sh reads each step and each script a
step runs with it.

Command position is found by one quote-aware scan of the `run:` (its `${{ … }}` expressions
elided first), as bash reads it: a `#` starts a comment only at word start — the start of the run,
after unquoted whitespace or a newline, or after an unquoted `;`, `&`, `|`, `(`, `)`, `<`, `>` or
backtick, not `{` (`$#` is a word, and so are a length expansion such as ${#x} and a#b) — and the comment runs to the real newline,
so a backslash inside it continues nothing; escaped whitespace and an escaped `#` are word
characters (`echo a\\ #` has no comment); a backslash-newline joins lines outside single quotes,
whatever the number of backslashes before it (an escaped backslash is a character: `printf 'x' \\\\`
ends its command, `printf 'x' \\\\\\` continues it, and `a\\` + newline + `#` glues `a#`); a quote
carries across newlines, and `;`, `&`, `|` and `#` inside one are literal; a `$'…'` string's
escapes are decoded as bash decodes them (`$'\\x63url'` is `curl`); `$(…)`, `<(…)`, `>(…)` and
backticks open a command of their own, inside a double-quoted string too, and at the close the
string and the command around them resume, so a word after the close is that command's (`is
"$(cut …)" gh` runs `is`); `(…)` is a subshell, whose commands are its own, and `((` opens
arithmetic only where bash reads it so, the `)` closing its inner `(` followed at once by `)`
(`((cmd) || true)` is two subshells), its parentheses counted as bash's matched-pair parse counts
them, none inside a quoted string (`((echo "))"; cmd) || true)` is two subshells too) nor in a
comment a `#` at word start begins inside a `$(…)` (`$(: # )` + newline + `cmd)` is one
substitution), where a `#` just after a quoted string or a substitution's `)` continues the word
(`$(echo $(echo y)#)`); an unquoted `;`, `&`, `|`, `(`, `)` or newline ends a
command, but `&>` and `&>>` redirect, and a redirection's target (`>/dev/null`, `>> "$GITHUB_OUTPUT"`,
`2>&1`) is not one of its words; the descriptor word before an operator stays one, marked (FdWord).
Each command's redirections, the pipe that reads its output and the compound command, the
substitution, the string or the text a shell reads that holds it are its Context. A here-document's
body, from the newline after its `<<WORD` (or `<<-WORD`, whose body's
lines may start with tabs) to the line that is WORD (or, inside a `$(…)` or a backtick pair, WORD,
any blanks and the close, as bash 5.2 accepts: `EOF)`, `EOF )`, ``EOF` ``), is a script when a command of the line that writes it is a shell reading its
standard input, before the `<<` or after it, behind any of RUNNERS (`bash <<'EOT'`, `cat <<'EOT' |
bash`, `setsid bash <<'EOT'`, `bash /dev/stdin <<'EOT'`, `. /dev/stdin <<EOT`, `xargs -I{} bash -c
'{}'`: feeds_shell), and is read as one; so is a body inside a substitution whose output a shell
runs (`eval "$(cat <<'EOT' …)"`, `bash -c "$(…)"`, `. <(…)`: hands_output_to_shell), a here-string
(`bash <<< 'cmd'`) and the text an echo or printf pipes straight into such a shell (`echo 'cmd' |
bash`). Any other body is text, but
with an unquoted WORD bash expands its `$(…)` and backtick substitutions, which are read as the
commands they run; commands_of's `every_body`, the release check's rule, reads every body as
commands instead, in a string the text hands a shell (`bash -c '…'`, eval, a trap) too, and
every array's values as a command, so a copy, a slice, an element or a
nameref of the array that runs them is read. Such a
string is read by the rules of the text that holds it, sharing its arrays and aliases, so an array
an eval or `bash -c` string assigns is the text's too (`eval 'a=(cmd)'`, then `"${a[@]}"`). Arithmetic (`$(( … ))`, `(( … ))`) runs no command but its substitutions
(`$(( $(cmd) ))` runs `cmd`). An array's values (`tools+=(curl jq)`), to the first `)` outside
their quotes and comments, are words of no command, but a substitution among them runs, `<(…)` and
`>(…)` too. A case pattern runs no command but its substitutions (`case x in "$(cmd)")` runs cmd),
from the `in` or the `;;`, `;&` or `;;&` before it to its unquoted `)`, and a case inside a
substitution ends its patterns at their `)` too (shell_pairs.arithmetic_end: `$(case x in x) cmd ;;
esac)` is one substitution); nor does the name of a function a `()` defines (`curl() {`).

A command word a shell builds rather than one written is read as what it will be only where the
text itself says what: `"${name[@]}"` of an array the text assigns is each list of values an
assignment gives it, wherever the assignment stands (a `+=` is a list of its own too; a numeric
element assignment `name[N]=value` gives each list with that element set. At ARRAY_ALTERNATIVES
lists the reader stops enumerating alternatives and collects every value conservatively instead:
each can be a command word and each can be its first argument; a value written
`[N]=value` is its value; an element assignment with any other subscript, `a[-2]=`, `a[1-1]=` or
`a[0]+=`, sets no element of those lists, a listed limit, though every_body reads its value as a
command of its own); an alias the text defines is each text a definition gives it, read as the
words of its first command, its quotes and escapes taken off as bash takes them (`alias b="'curl'
x"` runs curl) and its substitutions' commands discovered separately when that alias is invoked,
whether or not expand_aliases is set. The first word of its outer text is read as an
alias again, as bash does (`alias c=b`); compound alias text and an alias after a reserved word
are listed limits; a
`$'…'` word is decoded; env's `-S STRING` is STRING's words, and the `$@`, `$*`
and `${name[@]}` words env is handed are arguments of env, and so are their slices (`"${@:2}"`,
`"${a[@]:0}"`); `trap 'cmd' …` runs cmd, but for commands_of's `immediate`, which reads what a
text runs at once and so reads no command of a function's body, called or not, nor an assignment or
an alias it makes; `function NAME {` and `coproc [NAME]` stand before the
command. Every other assignment and definition is kept, whether or not bash would run it where it
stands (a trap that never fires, `if false`, an uncalled function, a `bash -c` child), so none
shadows another: this reads more, never less. Any other built word, a variable or a substitution in
command position (`"$tool" build`, `$cmd`, `"$@"`), is read as that word, not as a command this
reader can name.

Each command sheds its leading `VAR=value` and `name[N]=value` assignments and the keywords that
precede a command (if, then, for, do, `{`, `}`, …), env, exec and time with their options, by name
or by a path under a system executable directory (`/usr/bin/env`, `/bin/`, `/usr/local/bin/`;
named_program), and the wrappers that run the words after them (`ci_log_guard` and
`ci_log_guard_stderr`, .github/scripts/ci-log-guard.sh's), and the first word left is the command;
an interpreter there, by name or by such a system path (one of INTERPRETERS: bash, sh, dash, zsh,
source, `.`),
is looked through, past its flags and the option name an `-o`, `+o`, `-O` or `+O` takes, to the
word after it (`bash -o pipefail scripts/x.sh` runs `scripts/x.sh`), and the script string behind
its `-c`, like the words behind `eval`, is scanned the same way (`sh -c 'bun install'`, `eval "bun
install"` and `eval bun install` run `bun`).
"""

import functools
import itertools
import posixpath
import shlex
import re
from collections.abc import Container

# The matched-pair reads (where a quoted string, a substitution or a subshell ends), a module of
# their own: they read text and an index and know nothing of the Scanner below.
from shell_pairs import (COMMAND_WORDS, ansi_c, ansi_c_end, arithmetic_end, double_quote_end, is_arithmetic,
                         nonarithmetic_substitution, substitutions)

EXPRESSION = re.compile(r"\$\{\{.*?\}\}")
ASSIGNMENT = re.compile(r"^[A-Za-z_][A-Za-z0-9_]*(?:\[[^]]*\])?\+?=")
# An element assignment of an indexed array whose index is a plain number: `name[N]=value`.
ELEMENT_ASSIGNMENT = re.compile(r"([A-Za-z_][A-Za-z0-9_]*)\[([0-9]+)\]=(.*)", re.S)
# The maximum exact alternatives per array. Above it, keep every value and read command/argument
# pairs conservatively instead of enumerating exponentially many combinations (bound_array).
# Measured with the reader unbounded: the largest array of main's
# workflow steps, actions and .sh files (4290530d: 1,568 texts, 1,280 arrays) takes 17 lists
# (`scripts/e2e/pack-memory-probe.sh#expected`), while n numbered assignments, then `a[0]=curl`
# and `"${a[@]}"`, read as 4,096 commands in 0.15 s at n=12, 8,192 in 0.69 s at n=13 and 16,384
# in 2.3 s at n=14. 32 keeps every array of that tree read exactly, as below the bound.
ARRAY_ALTERNATIVES = 32
# Any element assignment, `name[subscript]=value` or `name[subscript]+=value`, with its value: the
# subscript may be arithmetic (`a[1-1]=`), negative (`a[-2]=`) or a key, which this reader does not
# evaluate; under every_body the value is read as a command, since bash runs what it names.
ELEMENT_VALUE = re.compile(r"[A-Za-z_][A-Za-z0-9_]*\[[^]]*\]\+?=(.*)", re.S)
# The `[N]=` or `[key]=` before a value of an array written with its index (`a=([0]=cmd)`).
INDEXED_VALUE = re.compile(r"^\[[^]]*\]=")
# A program invoked by path is a runner or interpreter only under a system executable directory.
# A repository file named `scripts/env` or `out/sh` is its own command, not env or sh.
SYSTEM_PROGRAMS = ("/bin/", "/usr/bin/", "/usr/local/bin/")


def named_program(word: str, names: Container[str]) -> bool:
    """Whether `word` names one of `names`: exactly, or, under a system executable directory
    (SYSTEM_PROGRAMS: /bin/, /usr/bin/, /usr/local/bin/), by its last path part, repeated slashes
    read as one as the kernel reads them (`//usr/bin/env`, `/usr//bin/env`) and each `..` taking
    off the directory before it (posixpath.normpath: `/usr/local/../bin/env` is /usr/bin/env, and
    `/usr/bin/../../repository/scripts/env` leaves the system directories). A repository file
    named `scripts/env` or `out/sh` is its own command, never env or sh."""
    if word in names:
        return True
    path = posixpath.normpath(re.sub(r"/{2,}", "/", word))
    return path.startswith(SYSTEM_PROGRAMS) and path.rsplit("/", 1)[-1] in names


# The library wrappers and verified inline copies each run the words after them as a command.
WRAPPERS = ("ci_log_guard", "ci_log_guard_stderr")
SKIP_WORDS = {
    "if", "then", "else", "elif", "fi", "do", "done", "while", "until", "for", "in",
    "time", "exec", "env", "!", "{", "}", "case", "esac",
    *WRAPPERS,
}
# Transparent in command position: the command is the word after the interpreter and its flags (an
# `-o`, `+o`, `-O` or `+O`, alone or ending a cluster such as `-eo`, takes the next word as the
# option's name), or each command of the script string after its `-c`. `eval` runs the words after
# it as such a script string.
INTERPRETERS = {"bash", "sh", "dash", "zsh", "source", "."}
# The word before a redirection operator that names the descriptor it redirects (`2` of
# `2>/dev/null`, `{fd}` of `{fd}>&-`), when nothing in it is quoted or escaped.
FD_WORD = re.compile(r"[0-9]+|\{[A-Za-z_][A-Za-z0-9_]*\}")
# Each word that opens a compound command, and the word that closes it.
OPENERS = {"{": "}", "if": "fi", "while": "done", "until": "done", "for": "done", "select": "done", "case": "esac"}


class FdWord(str):
    """A descriptor word before a redirection operator (FD_WORD). It stays among the command's
    words, equal to the text it is, so every reader reads the words it always read; a reader that
    needs the command alone (check-log-guard.sh) leaves it out, and its Context holds it with the
    operator (`2>/dev/null`)."""

    __slots__ = ()


class Context:
    """Where the output of a command goes, as the scanner reads it: the command's redirections as
    written, in order, each a descriptor, an operator and a target (`2>&1`, `>/dev/null`, `&>log`,
    `<<EOF`, `<<<word`); the pipe that reads its output (`|` or `|&`); and `around`, (kind, Context)
    of what holds it, or None. Kind `{` is a compound command (a brace group, a subshell, if, case,
    a loop), whose own Context has no `words`, holds the redirections and the pipe after its closer,
    and is a function's body when `function` is set. `$(`, `` ` ``, `<(` and `>(` are a substitution
    in the command its Context names; `string` a string that command hands a shell (`bash -c`,
    eval, a trap); `<<`, `<<<` and `|` the here-document, here-string or printed text that command
    is the shell reading or the writer of. A simple command's `words` are its words as written,
    once it ends."""

    __slots__ = ("words", "redirects", "piped", "next", "members", "around", "function", "closer")

    def __init__(self, around: "tuple | None" = None, words: "list | None" = None, function: bool = False) -> None:
        self.words, self.redirects, self.piped, self.around = words, [], "", around
        self.function, self.closer = function, ""
        self.next: Context | None = None
        self.members: list[Context] = []

    def in_function(self) -> bool:
        """Whether this Context is in a function's body, at any depth: no command of it runs until
        the function is called."""
        context = self
        while context is not None:
            if context.function:
                return True
            context = context.around[1] if context.around else None
        return False

    def output(self) -> str:
        """The ordered redirections and the rest of this command's pipeline. Keep the consumer's
        words and routing too: `curl x | cat >/dev/null` must not allow `curl x | cat`."""
        out = "".join(" " + redirect for redirect in self.redirects)
        if self.piped:
            out += " " + self.piped
            if self.next is not None:
                out += " " + self.next.program()
        return out

    def program(self) -> str:
        """This pipeline stage, including a compound stage's commands, without walking back to
        its enclosing context: those links would return to the pipeline that reads this stage."""
        if self.words is None:
            text = "{ " + "; ".join(member.program() for member in self.members) + "; }"
        else:
            text = shlex.join(word for word in self.words if not isinstance(word, FdWord))
        return text + self.output()

    def render(self, text: str) -> str:
        """`text`, the words of a command this Context holds, with every redirection and pipe
        between it and the log: its own, each compound command's around it (`{ text; } >/dev/null`,
        written so for every kind), and, through a substitution, a string or a text a shell reads,
        the command around that, in parentheses (`curl x (in $( of v=$)`, its substitution's place
        a `$`). A substitution's command is written whole, since what it does with the captured
        text decides where that goes; a shell's, an eval's or a trap's by its first word."""
        own = self.output()
        if self.words is None:
            text = f"{{ {text}; }}{own}" if own else text
        else:
            text += own
        if not self.around:
            return text
        kind, outer = self.around
        if kind == "{":
            return outer.render(text)
        words = [word for word in outer.words or () if not isinstance(word, FdWord)]
        if kind not in ("$(", "`", "<(", ">(", "=("):
            words = words[next((k for k, word in enumerate(words)
                                if word not in SKIP_WORDS and not ASSIGNMENT.match(word)), len(words)):][:1]
        return f"{text} (in {kind} of {outer.render(shlex.join(words))})"


class Scanner:
    """One quote-aware pass over a `run:` or a script, as bash reads it (the module's rules),
    collecting each simple command's words. Between characters it holds the word being read, the
    words of the command being read, whether the next character begins a word (where a `#` starts a
    comment), whether the next word is a redirection's target (dropped: `>/dev/null` names no
    command) or a here-string's, whether the command reads a pipe, the here-documents whose bodies
    start at the next newline, and, inside a `case`, the pattern being read. Before it reads a text,
    a first pass over the same text, which runs on every text, collects the arrays it assigns and
    the aliases it defines (`arrays`, `aliases`), so a command that expands one reads as what it
    runs, wherever in the text the assignment stands."""

    def __init__(self) -> None:
        self.commands: list[list[str]] = []
        self.words: list[str] = []
        self.word = ""
        self.started = False
        self.at_word_start = True
        # False, True for a redirection's target (dropped), or "herestring" for a `<<<`'s word
        # (kept in `herestrings` until the line ends).
        self.redirect_target: bool | str = False
        # (delimiter, whether `<<-` strips its tabs, whether the delimiter is quoted) of each
        # here-document whose body starts at the next newline.
        self.heredocs: list[tuple[str, bool, bool]] = []
        self.herestrings: list[str] = []  # the word of each here-string on the line being read
        # The words of each command ended on the line being read, before command_of reads through
        # them, and whether each reads the one before it through a pipe: the newline decides from
        # them whether a shell of the line reads its here-documents, its here-strings, or the text
        # an `echo` or `printf` before it prints.
        self.line_words: list[list[str]] = []
        self.line_pipes: list[bool] = []
        self.pipe_in = False  # whether the command being read reads the one before it through `|`
        self.bodies: list[tuple[int, int]] = []  # (start, end) of each here-document body skipped
        self.line_quotes: dict[int, str] = {}  # index of each line that starts inside a quote -> it
        self.cases = 0  # the `case`s open
        self.pattern: str | None = None  # the case pattern being read, or None outside one
        # name -> each list of values an assignment of the text gives the array; name -> the text
        # an alias stands for. The first pass collects them (`collecting`); the text's own pass and
        # each scanner of a part of it (child) read them.
        self.arrays: dict[str, list[list[str]]] = {}
        self.array_overflow: dict[str, list[str]] = {}
        self.aliases: dict[str, list[str]] = {}
        self.collecting = False
        self.prepared = False
        # Whether every here-document body is read as commands, whatever its line runs: the release
        # check's rule (commands_of's every_body), which reads more than bash may run, never less.
        self.every_body = False
        # Whether a trap's string and a function's body are left unread, as no command the text
        # runs at once (commands_of's immediate): the release check's deploy-key allow test.
        self.immediate = False
        self.pattern_text = ""  # the text of the case pattern being read, as written
        # Where each command's output goes (Context): the command being read's, each compound
        # command open around it, innermost last, what holds this text (`root`), and how many of
        # those compound commands stand outside the substitution being read (`floor`), which its
        # own closers cannot close. The Context of each command ended on the line being read, beside
        # `line_words`, and of the command that wrote each pending here-document, beside `heredocs`.
        self.root: tuple | None = None
        self.context = Context(words=[])
        self.groups: list[Context] = []
        self.floor = 0
        self.line_contexts: list[Context] = []
        self.heredoc_contexts: list[Context] = []
        self.defining = False  # a `name()` was just read: the compound command after it is its body
        self.quoted = False  # whether the word being read has a quoted or an escaped part
        self.pending_pipe: Context | None = None  # the left stage, until its right stage is read

    def child(self) -> "Scanner":
        """A scanner of a part of this text (a substitution, a here-document's body, a string a
        shell reads), which reads the arrays and aliases of the whole text, by the same rules."""
        part = type(self)()
        part.arrays, part.aliases, part.collecting, part.prepared = self.arrays, self.aliases, self.collecting, True
        part.array_overflow = self.array_overflow
        part.every_body, part.immediate = self.every_body, self.immediate
        return part

    def string_scanner(self) -> "Scanner":
        """A scanner of a string this text hands a shell to run (a `-c` script, eval's words, a
        trap's string): by the same rules, sharing the arrays and aliases of the whole text, so
        one the string assigns is the text's too (`eval 'a=(cmd)'`, then `"${a[@]}"`), as it is
        in the shell that runs an eval or a trap. Its first pass collects into those, so a text's
        own first pass, which reads the strings its commands hand a shell, collects them too."""
        part = type(self)()
        part.arrays, part.aliases = self.arrays, self.aliases
        part.array_overflow = self.array_overflow
        part.every_body, part.immediate = self.every_body, self.immediate
        part.root = ("string", self.context)
        part.context = Context(part.root, [])
        return part

    def part(self, kind: str, context: Context) -> "Scanner":
        """A child scanner of a part of this text whose commands' output goes through `context`'s
        command, as `kind` (Context): a substitution, a here-document, a here-string or the text
        a shell reads from a pipe."""
        part = self.child()
        part.root = (kind, context)
        part.context = Context(part.root, [])
        return part

    def add(self, char: str) -> None:
        self.word += char
        self.started = True
        self.at_word_start = False

    def end_word(self) -> None:
        if self.started:
            if self.redirect_target and self.context.redirects:
                self.context.redirects[-1] += shlex.quote(self.word)
            if self.redirect_target == "herestring":
                self.herestrings.append(self.word)
            elif not self.redirect_target:
                self.words.append(self.word)
                self.compound(self.word)
            self.redirect_target = False
        self.word = ""
        self.started = False
        self.quoted = False
        self.at_word_start = True
        if (len(self.words) >= 3 and self.words[-3] == "case" and self.words[-1] == "in"
                and all(word in COMMAND_WORDS for word in self.words[:-3])):
            # `case WORD in`, where a command starts (`{ case …`, `then case …`), runs nothing, and
            # its first pattern follows.
            self.words = []
            self.cases += 1
            self.pattern = ""
        elif self.words == ["esac"] and self.cases:
            self.cases -= 1
            self.close_group("esac")

    def compound(self, word: str) -> None:
        """Opens or closes the compound command that `word`, just read, stands for where a command
        does (after nothing but COMMAND_WORDS); an opener just after a function's name and `()`,
        or after `function NAME`, opens that function's body. `esac` closes in end_word and
        pattern_char, which read the end of a `case`."""
        lead = self.words[:-1]
        function = self.defining or (len(lead) == 2 and lead[0] == "function")
        self.defining = False
        if not function and not all(lead_word in COMMAND_WORDS for lead_word in lead):
            return
        if word in OPENERS:
            self.open_group(OPENERS[word], function)
        elif word in ("}", "fi", "done"):
            self.close_group(word)

    def around(self) -> tuple | None:
        """What holds a command that starts now: the innermost compound command open in the
        substitution being read, or what holds that substitution or this text."""
        return ("{", self.groups[-1]) if len(self.groups) > self.floor else self.root

    def open_group(self, closer: str, function: bool) -> None:
        """Opens a compound command `closer` ends, holding the command being read."""
        parent = self.around()
        group = Context(parent, None, function)
        group.closer = closer
        if parent and parent[0] == "{":
            parent[1].members.append(group)
        if self.pending_pipe is not None:
            self.pending_pipe.next, self.pending_pipe = group, None
        self.groups.append(group)
        self.context.around = ("{", group)

    def close_group(self, closer: str) -> None:
        """Closes the innermost compound command when `closer` ends it: the redirections and pipe
        that follow its closer are its own."""
        if len(self.groups) > self.floor and self.groups[-1].closer == closer:
            self.context = self.groups.pop()

    def deferred(self) -> bool:
        """Whether, for a reader of what a text runs at once (`immediate`), the command being read
        runs only when a function is called: its words are no command and assign nothing yet."""
        return self.immediate and self.context.in_function()

    def end_command(self) -> None:
        self.end_word()
        if self.words or self.context.redirects:
            if self.pending_pipe is not None:
                self.pending_pipe.next, self.pending_pipe = self.context, None
            if self.context.words is not None:
                parent = self.context.around
                if parent and parent[0] == "{":
                    parent[1].members.append(self.context)
        if self.words:
            if self.context.words is not None:
                self.context.words = list(self.words)
            deferred = self.deferred()
            # `alias` past the keywords and assignments before it (`{ alias b=…; }`, `then alias …`).
            at = next((k for k, word in enumerate(self.words) if word not in SKIP_WORDS and not ASSIGNMENT.match(word)),
                      len(self.words))
            if self.collecting and not deferred and self.words[at:at + 1] == ["alias"]:
                for definition in self.words[at + 1:]:
                    name, _, value = definition.partition("=")
                    if _ and name and value not in self.aliases.setdefault(name, []):
                        self.aliases[name].append(value)
            if self.collecting and not deferred:
                # `a[0]=cmd`: each list an assignment gave the array, with that element set, is a list
                # of its own; the earlier lists stay, as the assignment may be one bash never runs.
                # bound_array caps the exact alternatives and retains every value on overflow.
                for word in self.words[:at]:
                    element = ELEMENT_ASSIGNMENT.fullmatch(word)
                    if element:
                        name, index, value = element.group(1), int(element.group(2)), element.group(3)
                        lists = self.arrays.setdefault(name, [])
                        for values in list(lists) or [[]]:
                            changed = values[:index] + [value] + values[index + 1:]
                            if changed not in lists:
                                lists.append(changed)
                        self.bound_array(name)
            if self.every_body and not self.collecting:
                # `a[N]=cmd`, `a[1-1]+=cmd`, `a[key]=cmd`: bash runs what the value names where the
                # element is later expanded, so every_body reads each element assignment's value as
                # a command, whatever the subscript (ELEMENT_ASSIGNMENT collects only plain indexes
                # into the array; this reaches the rest).
                for word in self.words[:at]:
                    value = ELEMENT_VALUE.fullmatch(word)
                    if value and value.group(1):
                        self.commands += command_of(value.group(1).split(), self)
            for words in self.expand(self.words):
                self.line_words.append(list(words))
                self.line_pipes.append(self.pipe_in)
                self.line_contexts.append(self.context)
                if not deferred:
                    self.record(words)
        self.words = []
        self.redirect_target = False
        self.pipe_in = False
        self.context = Context(self.around(), [])

    def bound_array(self, name: str) -> None:
        """Keep at most ARRAY_ALTERNATIVES exact lists. Once that bound is crossed, retain every
        value from every later assignment too; expansion reads those conservatively as command
        words and arguments, without selecting a branch or forgetting an earlier value."""
        lists = self.arrays[name]
        if len(lists) <= ARRAY_ALTERNATIVES and name not in self.array_overflow:
            return
        values = self.array_overflow.setdefault(name, [])
        known = set(values)
        for alternative in lists:
            for value in alternative:
                if value not in known:
                    known.add(value)
                    values.append(value)
        del lists[ARRAY_ALTERNATIVES:]

    def expand(self, words: list[str]) -> list[list[str]]:
        """The words a command runs: each `"${name[@]}"` or `"${name[*]}"` of an array the text
        assigns read as that array's values (one command for each list an assignment gives it),
        and an alias at command position, past the assignments before it, read as its text (one
        command for each definition the text gives it). Every assignment and definition is kept,
        wherever it stands and whether or not bash would run it there (a trap that never fires,
        `if false`, an uncalled function, a `bash -c` child): a reader of more than bash runs,
        never less, may not let one shadow another."""
        options: list[list[list[str]]] = []
        for word in words:
            ref = ARRAY_REFERENCE.fullmatch(word)
            name = ref.group(1) if ref else ""
            if name in self.array_overflow:
                values = self.array_overflow[name]
                # No runtime branch is selected: every value can name a command, and every
                # value can be its first argument (including a client's subcommand or a shell's
                # script). Keep all values after them for runner/option traversal as well.
                options.append([left.split() + [right] + values for left in values for right in values])
            else:
                options.append(self.arrays[name] if name and self.arrays.get(name) else [[word]])
        expanded = [[w for part in choice for w in part] for choice in itertools.product(*options)]
        return [out for words in expanded for out in self.unalias(words, frozenset())]

    def unalias(self, words: list[str], seen: frozenset) -> list[list[str]]:
        """The words with the alias at command position, past the assignments before it, read as
        each text a definition gives it, and the first word of that text read as an alias again,
        but not one already being read (`alias c=b` runs b's text; `alias ls='ls -l'` stops).
        Invoked alias text also expands substitutions. Scan those with this reader's contexts and
        modes, without recording or alias-expanding the outer commands a second time."""
        at = next((i for i, word in enumerate(words) if not ASSIGNMENT.match(word)), len(words))
        if at >= len(words) or words[at] not in self.aliases or words[at] in seen:
            return [words]
        # The aliases being read, which neither the alias text's scan nor the next unalias expands.
        blocked = seen | {words[at]}
        expanded = []
        for value in self.aliases[words[at]]:
            if not self.collecting and not self.deferred():
                part = self.part("string", self.context)
                # A map of its own for each text: a string its scan hands a shell can define aliases.
                part.aliases = {name: values for name, values in self.aliases.items() if name not in blocked}
                # Ordinary $(...), backticks and process substitutions use suspend/resume on
                # this same scanner, not a child. Suppress only the alias text's outer root;
                # nested roots and child scanners must retain native record/expand dispatch.
                part.record = lambda command, scanner=part, outer=part.root, native=part.record: (
                    None if scanner.root is outer else native(command))
                part.expand = lambda command, scanner=part, outer=part.root, native=part.expand: (
                    [command] if scanner.root is outer else native(command))
                self.commands += part.scan(value)
            expanded += self.unalias(words[:at] + alias_words(value) + words[at + 1:], blocked)
        return expanded

    def record(self, words: list[str]) -> None:
        """Notes the command an ended simple command's words run (command_of), a string it hands a
        shell (`bash -c`, eval, trap) read by this scanner's rules and with its arrays and aliases."""
        self.commands += command_of(words, self)

    def suspend(self, placeholder: str) -> tuple:
        """The command a `$(…)`, a backtick pair, a process substitution or an array's values
        interrupt, which takes `placeholder` into the word being read where the substitution stands;
        a command of the substitution's own starts inside it, its output going to the command
        interrupted (Context), and no compound command opened outside it closes inside it."""
        saved = (self.words, self.word + placeholder, self.redirect_target, self.pipe_in,
                 self.context, self.root, self.floor, self.pending_pipe)
        self.pending_pipe = None
        self.words, self.word, self.started, self.at_word_start = [], "", False, True
        self.redirect_target, self.pipe_in, self.quoted = False, False, False
        self.root = ({"$": "$(", "(…)": "=("}.get(placeholder, placeholder), self.context)
        self.floor = len(self.groups)
        self.context = Context(self.root, [])
        return saved

    def restore(self, saved: tuple) -> None:
        """Reads on in the command a substitution interrupted (suspend): a compound command the
        substitution left open ends with it."""
        del self.groups[self.floor:]
        (self.words, self.word, self.redirect_target, self.pipe_in, self.context, self.root,
         self.floor, self.pending_pipe) = saved
        self.started, self.at_word_start = True, False

    def resume(self, saved: tuple) -> None:
        """Ends the substitution's command, and reads on in the command it interrupted."""
        self.end_command()
        self.restore(saved)

    def end_values(self, saved: tuple) -> None:
        """Ends an array's values, which are words of no command, noting them as the array's when
        collecting, and reads on in the assignment the array's `(` interrupted."""
        self.end_word()
        # `a=([0]=cmd [1]=arg)`: each value is the text after its `[N]=`.
        self.words = [INDEXED_VALUE.sub("", word, count=1) for word in self.words]
        assigned = ARRAY_TARGET.fullmatch(saved[1])
        if self.collecting and assigned and not self.deferred():
            name, append = assigned.group(1), assigned.group(2)
            lists = self.arrays.setdefault(name, [])
            # `name+=(…)` extends each list an earlier assignment gave the array, and is a list of
            # its own too: the earlier assignment may be one bash never runs (a trap, `if false`,
            # an uncalled function, a child shell), and then the array holds only these values.
            if append:
                for values in lists:
                    values.extend(self.words)
            if self.words not in lists:
                lists.append(list(self.words))
            self.bound_array(name)
        # The release check's rule (every_body) reads an array's values as a command too: a copy
        # (`b=("${a[@]}")`), a slice (`"${a[@]:0}"`), an element (`${a[0]}`) or a nameref
        # (`declare -n r=a`) of the array can run them, and this reader expands none of those.
        if self.every_body and self.words and not self.collecting:
            self.commands += command_of(list(self.words), self)
        self.restore(saved)

    def read_line_strings(self) -> None:
        """At a line's end: when a command of the line is a shell reading its standard input, each
        here-string of the line is its script, and so is the text an `echo` or `printf` piped
        straight into that shell prints (`echo 'curl …' | bash`); each is read as commands."""
        shells = [feeds_shell(words) for words in self.line_words]
        if self.herestrings and any(shells):
            shell = self.line_contexts[next(k for k, feeds in enumerate(shells) if feeds)]
            for text in self.herestrings:
                self.commands += self.part("<<<", shell).scan(text)
        for at in range(1, len(self.line_words)):
            if self.line_pipes[at] and shells[at]:
                for before in command_of(list(self.line_words[at - 1])):
                    printed = printed_text(before)
                    if printed:
                        self.commands += self.part("|", self.line_contexts[at]).scan(printed)
        self.herestrings = []

    def end_line(self) -> None:
        self.line_words, self.line_pipes, self.line_contexts = [], [], []

    def is_function_name(self) -> bool:
        """Whether the words read so far are `name` or `function name`, which a `()` after them
        makes a function's definition rather than a command."""
        words = self.words + ([self.word] if self.started else [])
        if words[:1] == ["function"]:
            words = words[1:]
        return len(words) == 1 and "=" not in words[0] and "$" not in words[0]

    def read_heredoc(self, text: str, i: int) -> int:
        """Reads the delimiter of the here-document whose `<<` ends just before `i`, and returns
        where reading resumes. The body, from the next newline to the delimiter's own line, is read
        there (skip_heredocs): whether the delimiter is quoted, and whether a command of the line
        is a shell reading its standard input (feeds_shell), decide how."""
        self.end_word()
        strip = text[i:i + 1] == "-"
        i += strip
        while text[i:i + 1] in (" ", "\t"):
            i += 1
        delimiter, quoted = "", False
        while i < len(text) and text[i] not in " \t\n;&|<>()":
            if text[i] in "'\"":
                quoted = True
                end = text.find(text[i], i + 1)
                end = len(text) if end < 0 else end
                delimiter += text[i + 1:end]
                i = end + 1
            elif text[i] == "\\":
                quoted = True
                delimiter += text[i + 1:i + 2]
                i += 2
            else:
                delimiter += text[i]
                i += 1
        if delimiter:
            self.heredocs.append((delimiter, strip, quoted))
            self.heredoc_contexts.append(self.context)
            self.context.redirects.append("<<" + "-" * strip + shlex.quote(delimiter))
        return i

    def skip_heredocs(self, text: str, i: int, closer: str = "", runs_output: bool = False) -> int:
        """Reads the body of each here-document pending, from `i`, the start of a line; a body no
        delimiter line ends runs to the end, as bash reads it, and inside a `$(…)` or a process
        substitution (`closer` `)`) or a backtick pair (`closer` a backtick) a line that is the
        delimiter, any blanks and the closer ends it too, as bash 5.2 accepts (`EOF)`, `EOF )`,
        ``EOF` ``), the closer then read as the substitution's close. When a command of the line that wrote
        them is a shell reading its standard input (`bash <<'EOT'`, `cat <<'EOT' | bash`, `setsid
        bash <<'EOT'`), when the substitution the line stands in hands its output to a shell
        (`runs_output`: `eval "$(cat <<'EOT' …)"`, hands_output_to_shell), or when the scanner reads
        every body (`every_body`), each body is commands, read as a script: the line is read whole,
        before the body, so the shell may stand after the `<<`. Any other body is text, noted in
        `bodies`, but bash expands the `$(…)` and backtick substitutions of a body whose delimiter
        is unquoted, so those are read as commands."""
        feeders = [context for words, context in zip(self.line_words, self.line_contexts) if feeds_shell(words)]
        shell = self.every_body or runs_output or feeders
        close = None
        for n, (delimiter, strip, quoted) in enumerate(self.heredocs):
            # The body's commands write where the shell that reads it does, and a substitution of
            # a body that is text writes into what its writer reads.
            writer = self.heredoc_contexts[n] if n < len(self.heredoc_contexts) else self.context
            start = i
            while i < len(text):
                end = text.find("\n", i)
                line = text[i:] if end < 0 else text[i:end]
                after = len(text) if end < 0 else end + 1
                content = line.lstrip("\t") if strip else line
                if content == delimiter:
                    break
                ended = closer and re.match(re.escape(delimiter) + r"[ \t]*" + re.escape(closer), content)
                if ended:
                    close = i + len(line) - len(content) + ended.end() - 1
                    break
                i = after
            body = text[start:i]
            if shell:
                self.commands += self.part("<<", feeders[0] if feeders else writer).scan(body)
            else:
                self.bodies.append((start, i))
                if not quoted:
                    self.scan_substitutions(body, ("<<", writer))
            if close is not None:
                i = close
                break
            if i < len(text):
                end = text.find("\n", i)
                i = len(text) if end < 0 else end + 1
        self.heredocs, self.heredoc_contexts = [], []
        self.end_line()
        return i

    def scan_substitutions(self, text: str, around: tuple | None = None) -> None:
        """Reads each `$(…)` and backtick substitution of `text`, which is no command itself (an
        unquoted here-document's body, arithmetic, a case pattern), as the commands bash runs to
        expand it, their output going where `around` says (Context), by default into the command
        being read."""
        kind, context = around or ("$(", self.context)
        for inner in substitutions(text):
            self.commands += self.part(kind, context).scan(inner)

    def read_pattern(self, text: str, i: int) -> int:
        """Reads the character at `i` of a case pattern list, and returns where reading resumes.
        The list ends at its unquoted `)`, and an `esac` in its place ends the case. A pattern is
        no command, so nothing in it is a word, but bash expands it, so each `$(…)` and backtick
        substitution in it is read as the commands it runs (`case x in "$(cmd)")` runs cmd)."""
        resume = self.pattern_char(text, i)
        if self.pattern is None:
            self.scan_substitutions(self.pattern_text)
            self.pattern_text = ""
        else:
            self.pattern_text += text[i:resume]
        return resume

    def pattern_char(self, text: str, i: int) -> int:
        """read_pattern's step over one character, or one quoted part, of the pattern."""
        char = text[i]
        if self.pattern.strip() == "esac" and char in " \t\n;&|)":
            self.pattern = None
            self.cases -= 1
            self.close_group("esac")
            return i
        if char == "'":
            end = text.find("'", i + 1)
            self.pattern += "x"
            return len(text) if end < 0 else end + 1
        if char == '"':
            self.pattern += "x"
            return double_quote_end(text, i)
        if char == "\\":
            self.pattern += "x"
            return i + 2
        if char == "#" and not self.pattern.strip():
            end = text.find("\n", i)
            return len(text) if end < 0 else end
        if char == ")":
            self.pattern = None
        elif char != "(" or self.pattern.strip():
            self.pattern += char
        return i + 1

    def scan(self, text: str) -> list[list[str]]:
        if not self.prepared:
            self.prepared = True
            # Always run the collecting first pass: a hand-kept trigger (`=(`, `]=`, `alias` in the
            # text) drifts from what the pass reads.
            first = self.child()
            first.collecting = True
            first.root, first.context = self.root, Context(self.root, [])
            first.scan(text)
        quote = None
        # The open `$(`, `<(`, `>(`, `(`, backticks and arrays' `name=(`, innermost last, each with
        # the quote it interrupted and the command it suspended (None for a subshell, which starts
        # commands of its own): inside, an unquoted command of its own starts, but for an array's
        # values, which are words, read with the quotes and comments a command's are; at the close,
        # the string and the command it interrupted resume.
        open_subs: list[tuple[str, str | None, tuple | None]] = []
        i = 0
        while i < len(text):
            char = text[i]
            after = text[i + 1:i + 2]
            if char == "\n" and quote:
                self.line_quotes[text.count("\n", 0, i) + 1] = quote
            if quote == "'":
                if char == "'":
                    quote = None
                else:
                    self.add(char)
            elif self.pattern is not None and quote is None:
                i = self.read_pattern(text, i)
                continue
            elif char == "`":
                if open_subs and open_subs[-1][0] == "tick":
                    _, quote, saved = open_subs.pop()
                    self.resume(saved)
                else:
                    open_subs.append(("tick", quote, self.suspend("`")))
                    quote = None
            elif char == "$" and text[i + 1:i + 3] == "((":
                # `$((…))` always takes quotes but never a shell comment. An arithmetic one is a
                # value whose substitutions run; a non-arithmetic one is a `$(` command substitution
                # of a subshell, so the `$` stays in the word and a child reads its inner commands.
                sub = nonarithmetic_substitution(text, i)
                self.add(char)
                if sub:
                    inner, end = sub
                    self.commands += self.part("$(", self.context).scan(inner)
                else:
                    end = arithmetic_end(text, i + 1)
                    self.scan_substitutions(text[i + 3:end - 2])
                i = end
                continue
            elif char == "$" and after == "(":
                open_subs.append(("paren", quote, self.suspend("$")))
                quote = None
                i += 1
            elif quote == '"':
                if char == '"':
                    quote = None
                elif char == "\\" and after in ("$", "`", '"', "\\"):
                    self.add(after)
                    i += 1
                elif char == "\\" and after == "\n":
                    i += 1
                else:
                    self.add(char)  # any other `\x` keeps both characters
            elif char == "#" and self.at_word_start:
                end = text.find("\n", i)  # the newline stays, to end the command below
                i = len(text) if end < 0 else end
                continue
            elif char == "\\" and after == "\n":
                i += 1
            elif char == "\\" and after:
                self.add(after)
                self.quoted = True
                i += 1
            elif char == "$" and after == "'":
                # An ANSI-C string, `$'…'`: its escapes decoded as bash decodes them (`$'\x63url'`
                # is `curl`), each line it spans noted as starting inside it.
                end = ansi_c_end(text, i + 2)
                line = text.count("\n", 0, i)
                for at in range(i + 2, end):
                    if text[at] == "\n":
                        line += 1
                        self.line_quotes[line] = "$'"
                self.add(ansi_c(text[i + 2:end]))
                self.quoted = True
                i = end + 1
                continue
            elif char in "'\"":
                quote = char
                self.started = True
                self.quoted = True
                self.at_word_start = False
            elif char == "(" and after == "(" and self.at_word_start and not self.words and is_arithmetic(text, i):
                end = arithmetic_end(text, i)  # `(( … ))`, an arithmetic command
                self.scan_substitutions(text[i + 2:end - 2])
                i = end
                continue
            elif char == "(" and FUNCTION_PARENS.match(text, i) and self.is_function_name():
                self.words, self.word, self.started, self.at_word_start = [], "", False, True
                self.defining = True
                i = FUNCTION_PARENS.match(text, i).end()
                continue
            elif char in "<>" and after == "(":
                open_subs.append(("paren", None, self.suspend(char + "(")))
                i += 1
            elif char == "(" and self.started and ASSIGNMENT.fullmatch(self.word):
                # `tools+=(curl jq)`, `helm=(go run "$HELM")`: an array's values, no command, up to
                # the first unquoted `)`; a substitution among them runs, `<(…)` and `>(…)` too.
                open_subs.append(("array", None, self.suspend("(…)")))
            elif char == "(" and open_subs and open_subs[-1][0] == "array":
                self.end_word()  # bash refuses it; read it as no command
            elif char == "(":
                self.end_command()
                open_subs.append(("paren", None, None))
                self.open_group(")", self.defining)
                self.defining = False
            elif char == ")" and open_subs and open_subs[-1][0] == "array":
                self.end_values(open_subs.pop()[2])
            elif char == ")":
                if open_subs and open_subs[-1][0] == "paren":
                    _, quote, saved = open_subs.pop()
                    if saved is None:
                        self.end_command()
                        self.close_group(")")
                    else:
                        self.resume(saved)
                else:
                    self.end_command()
            elif char == "<" and after == "<" and text[i + 2:i + 3] != "<":
                i = self.read_heredoc(text, i + 2)
                continue
            elif char in "<>":
                # The descriptor this redirection names, when the word before it is one (FdWord).
                if self.started and not self.quoted and not self.redirect_target and FD_WORD.fullmatch(self.word):
                    self.word = FdWord(self.word)
                descriptor = self.word if isinstance(self.word, FdWord) else ""
                self.end_word()
                # A here-string's word (`<<<`) is kept: a shell of the line reads it as its script.
                self.redirect_target = "herestring" if text[i:i + 3] == "<<<" else True
                start = i
                while text[i + 1:i + 2] in ("<", ">", "&", "|"):  # `>>`, `2>&1`, `<<<`, `>|`
                    i += 1
                self.context.redirects.append(descriptor + text[start:i + 1])
            elif char in "\n;&|" and open_subs and open_subs[-1][0] == "array":
                self.end_word()  # a newline between an array's values; bash refuses `;`, `&` and `|`
            elif char == "\n":
                self.end_command()
                self.read_line_strings()
                if self.heredocs:
                    # The innermost substitution open, whose close can end a body, and whether the
                    # command it interrupts hands its output to a shell (skip_heredocs).
                    inner, saved = next(((kind, saved) for kind, _, saved in reversed(open_subs)
                                         if kind == "tick" or (kind == "paren" and saved is not None)), ("", None))
                    i = self.skip_heredocs(text, i + 1, {"tick": "`", "paren": ")"}.get(inner, ""),
                                           hands_output_to_shell(saved))
                    continue
                self.end_line()
            elif char == ";" and self.cases and after in (";", "&"):
                # `;;`, `;&` or `;;&` ends a case item, and the next item's patterns follow.
                self.end_command()
                i += 1 + (after == ";" and text[i + 2:i + 3] == "&")
                self.pattern = ""
            elif char == "|" and after == "|":
                self.end_command()
                i += 1
            elif char == "|":
                # A pipe: the next command reads this one's output, `|&` its errors too.
                self.end_word()  # a closer immediately before `|` redirects its whole group
                left = self.context
                left.piped = "|&" if after == "&" else "|"
                self.end_command()
                self.pending_pipe = left
                self.pipe_in = True
                i += after == "&"
            elif char == "&" and after == ">":
                # `&>` and `&>>` send stdout and stderr to the target and end no command: `curl x
                # &>log y` runs `curl x y`.
                self.end_word()
                self.redirect_target = True
                start = i
                i += 1 + (text[i + 2:i + 3] == ">")
                self.context.redirects.append(text[start:i + 1])
            elif char in ";&":
                self.end_command()
            elif char in " \t":
                self.end_word()
            else:
                self.add(char)
            i += 1
        self.end_command()
        self.read_line_strings()
        self.end_line()
        return self.commands


class _WordsScanner(Scanner):
    """A Scanner that keeps the words of each simple command of the text itself (`outer`), as bash
    splits them, its quotes and escapes taken off, and reads no command in them: not the commands
    of a substitution, an array's values or a process substitution the text holds, which end
    before the command around them does."""

    def __init__(self) -> None:
        super().__init__()
        self.outer: list[list[str]] = []
        self.depth = 0  # the substitutions and arrays open around the command being read

    def suspend(self, placeholder: str) -> tuple:
        self.depth += 1
        return super().suspend(placeholder)

    def resume(self, saved: tuple) -> None:
        super().resume(saved)
        self.depth -= 1

    def end_values(self, saved: tuple) -> None:
        super().end_values(saved)
        self.depth -= 1

    def record(self, words: list[str]) -> None:
        if not self.depth:
            self.outer.append(list(words))


@functools.lru_cache(maxsize=1024)
def _alias_words(text: str) -> tuple:
    scanner = _WordsScanner()
    scanner.prepared = True
    scanner.scan(text)
    return tuple(scanner.outer[0]) if scanner.outer else ()


def alias_words(text: str) -> list[str]:
    """The words of the first simple command of an alias's text, read as shell, as bash reads an
    alias's text again as the command's words: `alias b="'curl' -sS x"` and `alias b='\\curl -sS
    x'` both run curl, and `alias b='curl -sS "$(echo x)"'` runs curl, the command around the
    substitution, not the echo inside it, which ends first. A text of more than one command (`cd .
    && curl`) gives its first command's words alone, a listed limit."""
    return list(_alias_words(text))


# The `()` after a function's name, with any blanks inside it.
FUNCTION_PARENS = re.compile(r"\([ \t]*\)")
# The assignment word an array's values interrupt, as suspend leaves it: its name, and `+` for `+=`.
ARRAY_TARGET = re.compile(r"([A-Za-z_][A-Za-z0-9_]*)(?:\[[^]]*\])?(\+?)=\(…\)")
# A word that expands to an array's values, once its quotes are taken off: `${name[@]}`, `${name[*]}`.
ARRAY_REFERENCE = re.compile(r"\$\{([A-Za-z_][A-Za-z0-9_]*)\[[@*]\]\}")


def printed_text(words: list[str]) -> str:
    """The text an `echo` or `printf` command prints, as a shell after a pipe would read it as its
    script, or '' for any other command: echo's words after its -n, -e and -E; printf's arguments
    one a line when its format holds a `%`, else its format with `\\n` read as a newline."""
    if words[:1] == ["echo"]:
        rest = words[1:]
        while rest and re.fullmatch(r"-[neE]+", rest[0]):
            rest = rest[1:]
        return " ".join(rest)
    if words[:1] == ["printf"] and len(words) > 1:
        return "\n".join(words[2:]) if "%" in words[1] and len(words) > 2 else words[1].replace("\\n", "\n")
    return ""


# Commands that run the words after them, each with its options that take a value (their value is
# skipped with them) and the number of plain words it takes before the command (timeout's
# duration, flock's lock file). env also takes `NAME=value` words; `command -v` and `command -V`
# look a name up rather than run it; flock runs a `-c` string as sh -c does. check-log-guard.sh
# reads a client through every one; feeds_shell reads a shell through every one but xargs, whose
# command reads no standard input, which xargs itself reads, but with -I and a shell `-c` script
# holding the replacement token runs each line it reads as that script (xargs_runs_lines).
RUNNERS = {
    "sudo": ({"-u", "-g", "-C", "-h", "-p", "-U", "-r", "-t", "-D", "-R", "--user", "--group", "--chdir",
              "--host", "--prompt", "--other-user", "--role", "--type", "--close-from"}, 0),
    "timeout": ({"-s", "--signal", "-k", "--kill-after"}, 1),
    "nice": ({"-n", "--adjustment"}, 0),
    "nohup": (set(), 0),
    "stdbuf": ({"-i", "-o", "-e", "--input", "--output", "--error"}, 0),
    "xargs": ({"-n", "-L", "-P", "-I", "-s", "-d", "-E", "-a", "--max-args", "--max-lines", "--max-procs",
               "--replace", "--delimiter", "--eof", "--arg-file", "--max-chars"}, 0),
    "env": ({"-u", "--unset", "-C", "--chdir"}, 0),
    "exec": ({"-a"}, 0),
    "command": (set(), 0),
    "time": (set(), 0),
    "flock": ({"-w", "--wait", "--timeout", "-E", "--conflict-exit-code"}, 1),
    "ionice": ({"-c", "--class", "-n", "--classdata", "-p", "--pid", "-P", "--pgid", "-u", "--uid"}, 0),
    "setsid": (set(), 0),
    # taskset and chrt take their CPU mask or list, and their priority, before the command.
    "taskset": (set(), 1),
    "chrt": ({"-T", "--sched-runtime", "-P", "--sched-period", "-D", "--sched-deadline"}, 1),
    "unshare": ({"-S", "--setuid", "-G", "--setgroups", "-R", "--root", "-w", "--wd", "--map-user", "--map-group",
                 "--propagation", "--kill-child"}, 0),
    # .github/scripts/gh-read.sh's two: each runs the command after it. check-log-guard.sh reads a
    # call of either as routed before it reads a runner (its GH_READ), since each prints every run's
    # stderr inside a block of its own; a call with --stderr, which writes the words of the run it
    # ends on bare to a file, is read through here as calling the client.
    "gh_wait_reset": ({"--stderr"}, 0),
    "gh_read": ({"--stderr"}, 0),
}


def strip_runner(words: list[str]) -> str:
    """Takes the runner at the head of `words` (one of RUNNERS), its options and its plain words
    off `words` in place, and returns its name. env's `-S STRING` (`--split-string`) puts the words
    of STRING in their place, as env does (`env -S 'curl http://x'` runs curl)."""
    runner = words.pop(0).rsplit("/", 1)[-1]
    valued, plain = RUNNERS[runner]
    while words and words[0].startswith("-") and words[0] != "-":
        flag = words.pop(0)
        split = None
        if runner == "env" and flag in ("-S", "--split-string") and words:
            split = words.pop(0)
        elif runner == "env" and flag.startswith("--split-string="):
            split = flag.split("=", 1)[1]
        elif runner == "env" and flag.startswith("-S"):
            split = flag[2:]
        if split is not None:
            words[:0] = split.split()
        elif flag in valued and words:
            words.pop(0)
    # env's NAME=value words, and a word that is wholly `$@`, `$*` or an array's `${name[@]}`: env
    # takes the words such a word expands to as more of them (`env "${unset[@]}" "$@" bash x.sh`).
    while runner == "env" and words and (ASSIGNMENT.match(words[0]) or WHOLE_EXPANSION.fullmatch(words[0])):
        words.pop(0)
    del words[:plain]
    return runner


def xargs_runs_lines(words: list[str]) -> bool:
    """Whether `xargs …` (words from xargs on) runs each line it reads as a shell's script: given
    -I TOKEN (or -i / --replace, whose token is `{}`), its command is a shell whose `-c` script
    holds TOKEN, as `xargs -I{} bash -c '{}'` does."""
    token, rest = None, words[1:]
    while rest and rest[0].startswith("-") and rest[0] != "-":
        flag = rest.pop(0)
        if flag == "-I" and rest:
            token = rest.pop(0)
        elif flag.startswith("-I"):
            token = flag[2:]
        elif flag.startswith("--replace="):
            token = flag.split("=", 1)[1]
        elif flag in ("-i", "--replace"):
            token = "{}"
        elif flag in RUNNERS["xargs"][0] and rest:
            rest.pop(0)
    if not token or not rest or not named_program(rest[0], STDIN_SHELLS):
        return False
    for at, word in enumerate(rest[1:], 1):
        if word.startswith("-") and not word.startswith("--") and "c" in word[1:]:
            return at + 1 < len(rest) and token in rest[at + 1]
    return False


# The shells whose standard input is a script when they are given no script and no `-c` (or `-s`),
# and the paths that name a process's standard input, which a shell or `.` given one reads.
STDIN_SHELLS = {"bash", "sh", "dash", "zsh"}
STDIN_PATHS = {"/dev/stdin", "/dev/fd/0", "/proc/self/fd/0"}


def feeds_shell(words: list[str]) -> bool:
    """Whether the command `words` runs is a shell reading its standard input as its script, so a
    here-document, a here-string or a piped echo its line writes is commands: bash, sh, dash or
    zsh, past the assignments and keywords before it and each of RUNNERS with its options, given
    no script, `-s`, or a path of STDIN_PATHS as its script, and no `-c`; `.` or `source` of such a
    path; or xargs running each line as a shell's `-c` script (xargs_runs_lines). As in `bash
    <<'EOT'`, `setsid bash <<'EOT'`, `timeout --signal KILL 5m bash <<'EOT'`, `sudo bash -s <<EOT`,
    `bash /dev/stdin <<'EOT'`, `. /dev/stdin <<EOT` and `xargs -I{} bash -c '{}'`."""
    words = list(words)
    while words:
        if named_program(words[0], {"xargs"}):
            return xargs_runs_lines(words)
        if named_program(words[0], RUNNERS):
            strip_runner(words)
        elif ASSIGNMENT.match(words[0]) or words[0] in SKIP_WORDS:
            words.pop(0)
        else:
            break
    if not words:
        return False
    if words[0] in ("source", ".") and words[1:2] and words[1] in STDIN_PATHS:
        return True
    if not named_program(words[0], STDIN_SHELLS):
        return False
    rest, stdin = words[1:], False
    while rest:
        word = rest.pop(0)
        if word == "--":
            return stdin or not rest or rest[0] in STDIN_PATHS
        elif word.startswith(("-", "+")) and not word.startswith("--"):
            if "c" in word[1:]:
                return False
            stdin = stdin or "s" in word[1:]
            if word[-1] in "oO":
                rest = rest[1:]  # `-eo pipefail`: the option's name
        elif not word.startswith("--"):
            return stdin or word in STDIN_PATHS  # with -s, the arguments; else a script file
    return True


def hands_output_to_shell(saved: tuple | None) -> bool:
    """Whether the command a substitution interrupts (`saved`, as Scanner.suspend left it: the
    command's words so far, the word the substitution stands in, ending in the substitution's
    placeholder, and whether that word is a redirection's target) runs the substitution's output as
    shell: `eval "$(…)"`; a shell's `-c` script (`bash -c "$(…)"`); a process substitution a shell
    or `.` reads as its script (`bash <(…)`, `. <(…)`); or a process substitution or a here-string
    a redirection hands as standard input to a shell reading it (`bash < <(…)`, `bash <<< "$(…)"`).
    Past the assignments, keywords and runners before it."""
    if saved is None:
        return False
    words, word, redirected = list(saved[0]), saved[1], saved[2]
    while words:
        if named_program(words[0], RUNNERS) and not named_program(words[0], {"xargs"}):
            strip_runner(words)
        elif ASSIGNMENT.match(words[0]) or words[0] in SKIP_WORDS:
            words.pop(0)
        else:
            break
    if not words:
        return False
    if words[0] == "eval":
        return True
    process = word.endswith("<(")
    if (process and redirected) or redirected == "herestring":
        return feeds_shell(words)
    if not named_program(words[0], INTERPRETERS):
        return False
    rest = words[1:]
    while rest:
        flag = rest.pop(0)
        if not flag.startswith(("-", "+")) or flag.startswith("--"):
            return False  # a script file before the substitution: the substitution is its argument
        if "c" in flag[1:]:
            return not rest and not process  # the substitution is the -c script itself
        if flag[-1] in "oO" and rest:
            rest.pop(0)  # `-o pipefail`: the option's name
    return process


# A word that is wholly an expansion of many words: `$@`, `$*`, `${@}`, `${name[@]}`, `${name[*]}`,
# `${!name[@]}`, and an operator form such as `set -u`'s `${name[@]+"${name[@]}"}`, its quotes taken
# off as the scanner takes them.
WHOLE_EXPANSION = re.compile(r"\$[@*]|\$\{[@*](?::[^{}]*)?\}|\$\{!?[A-Za-z_][A-Za-z0-9_]*\[[@*]\]"
                             r"(?::?[-+=?](?:[^{}]|\$\{[^{}]*\})*|:[^{}]*)?\}")


def commands_of(run: str, every_body: bool = False, within: "Scanner | None" = None,
                immediate: bool = False) -> list[list[str]]:
    """Each simple command of a `run:`, as its words with the command first. With `every_body`
    (check-release-credentials.sh's rule), every here-document body is read as commands, whatever
    its line runs, so a body that reaches a shell by any route the reader does not follow
    (`eval "$(cat <<'EOT' …)"`, `. <(cat <<'EOT' …)`, a runner it does not know) is read too. With
    `immediate`, a trap's string is not read: its commands run when the signal comes, if ever, not
    as the text runs; nor is a function's body, whose commands run when a call comes, if ever, nor
    the assignments and aliases it makes. A check that allows what a step runs at once reads so
    (the release check's deploy key). A string that a text `within` hands a shell is read by that
    text's scanner's rules (string_scanner)."""
    scanner = within.string_scanner() if within is not None else Scanner()
    scanner.every_body = scanner.every_body or every_body
    scanner.immediate = scanner.immediate or immediate
    return scanner.scan(EXPRESSION.sub("EXPR", run))


# A shell name: a variable's, a function's or a coprocess's.
NAME = re.compile(r"[A-Za-z_][A-Za-z0-9_]*")


def shed_prefix(words: list[str], keywords: frozenset | set = frozenset(), runners: tuple = ("env", "exec", "time")) -> None:
    """Takes off `words`, in place, what stands before the command: `VAR=value` assignments, the
    words of `keywords` (SKIP_WORDS when none are given), each of `runners` with its options, by
    name or by a path under /bin, /usr/bin or /usr/local/bin (named_program, strip_runner), `function
    NAME` (a body on its line follows), and coproc with the NAME a
    compound command after it takes."""
    keywords = keywords or SKIP_WORDS
    while words:
        if named_program(words[0], runners):
            strip_runner(words)
        elif ASSIGNMENT.match(words[0]) or words[0] in keywords:
            words.pop(0)
        elif words[0] == "function" and len(words) > 1:
            del words[:2]
        elif words[0] == "coproc":
            words.pop(0)
            if len(words) > 1 and NAME.fullmatch(words[0]) and words[1] in ("{", "(", "while", "until", "if", "for"):
                words.pop(0)
        else:
            break


def command_of(words: list[str], within: "Scanner | None" = None) -> list[list[str]]:
    """The command the words run, after the assignments and keywords before it (env, exec and time
    with their options, as strip_runner reads them; `function NAME`, which a body on the same line
    follows; coproc, with the NAME a compound command after it takes): the words from the command
    on; or, when the command is an interpreter, the command it is handed (`bash -o pipefail
    scripts/x.sh` runs `scripts/x.sh`), or each command of the script string behind its `-c`
    (`sh -c 'bun install && go build'` runs `bun install` and `go build`); or, when it is `eval`,
    each command of the words after it, joined (`eval "bun install"` and `eval bun install` both
    run `bun install`); or, when it is `trap`, each command of the string it sets (`trap 'curl …'
    EXIT` runs curl when the shell exits), but for a scanner `within` that reads what a text runs
    at once (its `immediate`). Each such string is read by the rules, the arrays and the aliases
    of the scanner `within`, the one reading the text that holds it."""
    shed_prefix(words)
    if not words:
        return []
    if words[0] == "trap":
        rest = words[1:]
        if rest[:1] == ["--"]:
            rest = rest[1:]
        if within is not None and within.immediate:
            return []
        return commands_of(rest[0], within=within) if rest and not rest[0].startswith("-") else []
    if words[0] == "eval":
        return commands_of(" ".join(words[1:]), within=within)
    if not named_program(words[0], INTERPRETERS):
        return [words]
    words.pop(0)
    while words and words[0].startswith(("-", "+")):
        flag = words.pop(0)
        if flag.startswith("--"):
            continue
        if "c" in flag:
            return commands_of(words[0], within=within) if words else []
        if flag.endswith(("o", "O")) and words:
            words.pop(0)
    return command_of(words, within)
