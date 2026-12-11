"""Bounded shell command discovery for workflow `run:` scripts.

One Scanner reads the whole script. Quotes, continuations, substitutions, case arms,
parameter expansions, arithmetic, arrays (including indexed writes) and here-documents keep their own contexts.
Substitutions execute even inside otherwise inert assignments or printed arguments.
Quoted here-document bodies are data. Unquoted bodies execute only their substitutions.
A comment starts only at an unquoted word start of command or array text, case patterns and
array literals included; never inside a parameter expansion, arithmetic or a pattern's bracket
class. Single quotes inside `${...}` pair as Bash 5.2 pairs them, inside double quotes too, so
an unpaired one leaves the script unterminated, as it leaves Bash's.

Private Word pieces retain literal, parameter, command, process and Actions provenance
until interpreter and wrapper classification finishes. Literal handed scripts are read
by this same Scanner. Unknown handed scripts, stored command vectors/runtime values and a
same-run generated script that a known shell, source or dot takes as its file operand refuse
rather than disappear. Direct execution of a generated file and data flow through other
programs (tee, cp, sed) are outside this reader. This is not a shell interpreter: it executes
no expansion and reads no generated file. Only known literal scalar path aliases resolve for
file identity. Opaque command heads keep their original full argv.

Command publishes decoded words, the original source span and a closed role: command
or wrapper. Transparent wrappers retain their full argv for credential policy, while
Go readers match only executable records. Handed scripts retain their invocation's
span. Actions expressions retain runtime provenance even inside shell single quotes.

Unclassified is a ValueError with a closed kind, and no partial command list escapes it:
- unterminated: an unclosed quote, substitution, case or here-document, or a `<<` with no
  delimiter;
- stdin: a known shell that reads an unseen script from standard input;
- dynamic: a handed script, command position or script operand supplied by an expansion, a
  substitution, an Actions expression, a stored command vector or a same-run generated file;
- unsupported: a form this bounded reader does not classify: nested escaped legacy
  backticks, extended case patterns, ANSI-C control or unrepresentable escapes, env's split
  strings, a wrapper or shell option outside the closed inventories, one with a runtime value
  or a missing operand, and the `=` spellings of --rcfile and --init-file, which Bash refuses.
"""

from __future__ import annotations

import posixpath
import re
from bisect import bisect_left, bisect_right
from dataclasses import dataclass, field
from typing import Literal, get_args

EXPRESSION = re.compile(r"\$\{\{.*?\}\}", re.S)
ELIDED = "\ue000"
ASSIGNMENT = re.compile(r"^([A-Za-z_][A-Za-z0-9_]*)(\[[^]]*\])?(\+?)=")
# A selector identifies its tracked variable, not an index value to resolve or evaluate.
PARAMETER = re.compile(r"\$(?:([A-Za-z_][A-Za-z0-9_]*)|\{([A-Za-z_][A-Za-z0-9_]*)(?:\[[^]]*\])?\})$")
# An unbraced parameter: `$name`, or a positional or special parameter of one character.
UNBRACED_PARAMETER = re.compile(r"\$(?:[A-Za-z_][A-Za-z0-9_]*|[0-9@*#?$!_-])")
SKIP_WORDS = {"if", "then", "else", "elif", "fi", "do", "done", "while", "until", "!", "{", "}"}
INTERPRETERS = {"bash", "sh", "dash", "zsh", "source", "."}
WRAPPERS = {"env", "exec", "command", "nohup", "sudo", "time", "timeout", "nice"}
DECLARATIONS = {"local", "declare", "typeset", "readonly", "export"}
BODY = "<<"
Kind = Literal["unterminated", "stdin", "dynamic", "unsupported"]
Role = Literal["command", "wrapper"]
PieceKind = Literal["literal", "parameter", "command", "process", "actions"]
Mode = Literal["command", "body", "arithmetic", "parameter", "array"]
InterpreterMode = Literal["query", "script", "stdin", "file"]
Redirect = Literal["output", "input"]

WRAPPER_NO_VALUE = {"env": {"-i", "--ignore-environment"}, "command": {"-p"}, "time": {"-p"},
                    "timeout": {"--preserve-status", "--foreground", "--verbose"}}
WRAPPER_VALUES = {"env": {"-u", "--unset"}, "exec": {"-a"}, "sudo": {"-u", "-g"},
                  "timeout": {"-s", "--signal", "-k", "--kill-after"}, "nice": {"-n", "--adjustment"}}
SHELL_NO_VALUE = {"--noprofile", "--norc", "--posix", "--restricted", "--verbose", "--login"}
SHELL_VALUES = {"--rcfile", "--init-file"}
SHELL_FLAGS = frozenset("abcefhiklmnoprstuvxBCEHOPT")
ANSI_ESCAPES = {"a": "\a", "b": "\b", "e": "\x1b", "E": "\x1b", "f": "\f", "n": "\n",
                "r": "\r", "t": "\t", "v": "\v", "\\": "\\", "'": "'", '"': '"', "?": "?"}


class Unclassified(ValueError):
    """A complete reading is unavailable. kind identifies syntax, stdin, dynamic code or grammar."""

    def __init__(self, kind: Kind, reason: str) -> None:
        if kind not in get_args(Kind):
            raise ValueError(f"unknown shell refusal kind: {kind}")
        self.kind = kind
        super().__init__(f"[{kind}] {reason}")


@dataclass(frozen=True)
class Command:
    """Decoded argv, original half-open source span, and executable or carrier role."""

    words: list[str]
    span: tuple[int, int]
    role: Role


@dataclass(frozen=True)
class Piece:
    kind: PieceKind
    text: str


@dataclass
class Word:
    pieces: list[Piece] = field(default_factory=list)
    quoted: bool = False
    array: list[Word] | None = None

    @property
    def text(self) -> str:
        return "".join(piece.text for piece in self.pieces)

    @property
    def literal(self) -> bool:
        return all(piece.kind == "literal" for piece in self.pieces)

    def add(self, text: str, kind: PieceKind = "literal") -> None:
        # Adjacent expansions are separate provenance, even when they have the same kind.
        if kind == "literal" and self.pieces and self.pieces[-1].kind == "literal":
            self.pieces[-1] = Piece(kind, self.pieces[-1].text + text)
        else:
            self.pieces.append(Piece(kind, text))

    def after(self, offset: int) -> Word:
        """The assignment value, retaining every expansion boundary after NAME[+]=."""
        pieces = []
        for piece in self.pieces:
            if offset < len(piece.text):
                pieces.append(Piece(piece.kind, piece.text[offset:]))
            offset = max(0, offset - len(piece.text))
        return Word(pieces, self.quoted)


@dataclass(frozen=True)
class Binding:
    words: tuple[Word, ...]
    vector: bool = False
    aliases: tuple[Binding, ...] = ()

    @classmethod
    def from_words(cls, words: tuple[Word, ...], bindings: dict[str, Binding],
                   *, vector: bool = False) -> Binding:
        aliases = []
        for word in words:
            path = any(piece.kind == "literal" and "/" in piece.text for piece in word.pieces)
            for piece in word.pieces:
                bound = binding_of(piece, bindings)
                # A visible path stays opaque: its runtime components are filename data.
                # Known multiword values still refuse, even beside a path component.
                if bound and (not path or bound.multiword):
                    aliases.append(bound)
        # Keep the binding at assignment time, not a later reassignment of its source variable.
        return cls(words, vector, tuple(aliases))

    @property
    def multiword(self) -> bool:
        return ((self.vector and len(self.words) > 1) or
                any(re.search(r"\s", word.text) for word in self.words))

    @property
    def dynamic(self) -> bool:
        return (self.multiword or any(piece.kind in ("command", "process", "actions")
                                     for word in self.words for piece in word.pieces) or
                any(alias.dynamic for alias in self.aliases))


def binding_of(piece: Piece, bindings: dict[str, Binding]) -> Binding | None:
    """The binding of the variable a plain parameter piece names; None for any other piece."""
    if piece.kind == "parameter" and (match := PARAMETER.fullmatch(piece.text)):
        return bindings.get(match[1] or match[2])
    return None


@dataclass
class PendingCommand:
    words: list[Word] = field(default_factory=list)
    word: Word = field(default_factory=Word)
    started: bool = False
    redirect: Redirect | None = None
    # None: no delimiter pending; False: <<; True: <<- (strip leading tabs).
    delimiter: bool | None = None
    outputs: list[Word] = field(default_factory=list)
    start: int | None = None
    end: int = 0

    def touch(self, start: int, end: int) -> None:
        if self.start is None:
            self.start = start
        self.end = end

    def add(self, text: str, start: int, end: int, kind: PieceKind = "literal") -> None:
        self.word.add(text, kind)
        self.started = True
        self.touch(start, end)


@dataclass
class CaseFrame:
    phase: Literal["subject", "pattern", "body"] = "subject"
    bracket: bool = False


@dataclass
class ForHeader:
    name: str | None = None
    values: list[Word] = field(default_factory=list)
    in_values: bool = False


@dataclass
class Context:
    mode: Mode
    close: str | None = None
    pending: PendingCommand = field(default_factory=PendingCommand)
    quote: str | None = None
    cases: list[CaseFrame] = field(default_factory=list)
    for_header: ForHeader | None = None
    depth: int = 0


class Scanner:
    """One lexer, with a fresh named pending command in every explicit context frame."""

    def __init__(self, body: bool = False, *, bindings: dict[str, Binding] | None = None,
                 generated: set[str] | None = None, actions: set[int] | None = None) -> None:
        self.body = body
        self.bindings = {} if bindings is None else bindings
        self.generated = set() if generated is None else generated
        self.actions = set() if actions is None else actions
        self.commands: list[Command] = []
        self.heredocs: list[tuple[str, bool, bool]] = []
        self.text = ""
        self.at = 0
        self.contexts: list[Context] = []

    def end_word(self, context: Context) -> None:
        pending = context.pending
        if not pending.started:
            return
        word = pending.word
        text = word.text
        if pending.delimiter is not None:
            self.heredocs.append((text, word.quoted, pending.delimiter))
            pending.delimiter = None
        elif pending.redirect:
            if pending.redirect == "output":
                pending.outputs.append(word)
        elif context.mode == "command" and context.cases and context.cases[-1].phase != "body":
            case = context.cases[-1]
            if text == "esac" and word.literal and not word.quoted and case.phase == "pattern":
                context.cases.pop()
            elif text == "in" and word.literal and not word.quoted and case.phase == "subject":
                case.phase = "pattern"
        elif context.for_header is not None:
            header = context.for_header
            if header.name is None:
                header.name = text
            elif text == "in" and word.literal and not word.quoted and not header.in_values:
                header.in_values = True
            elif header.in_values:
                header.values.append(word)
        elif context.mode == "command" and word.literal and not word.quoted and not pending.words:
            # Recognize grammar at command position, before a pattern's ')' is considered.
            # Prefix keywords consume no argv slot, including same-line then/do/else.
            if text == "case":
                context.cases.append(CaseFrame())
            elif text == "esac":
                if context.cases:
                    context.cases.pop()
            elif text == "for":
                context.for_header = ForHeader()
            elif text not in SKIP_WORDS:
                pending.words.append(word)
        else:
            pending.words.append(word)
        pending.word = Word()
        pending.started = False
        pending.redirect = None

    def end_command(self, context: Context) -> None:
        self.end_word(context)
        pending = context.pending
        if pending.delimiter is not None:
            raise Unclassified("unterminated", "a `<<` has no here-document delimiter")
        if context.for_header is not None:
            header = context.for_header
            if header.name and header.values:
                # Loop alternatives are not an argv vector. Each value retains its provenance.
                self.bindings[header.name] = Binding.from_words(tuple(header.values), self.bindings)
        # Redirections on compound commands and bare redirections write files too.
        self.generated.update(file_key(word, self.bindings) for word in pending.outputs)
        if pending.words:
            self.commands.extend(command_of(pending.words, (pending.start, pending.end),
                                            self.bindings, self.generated))
        context.pending = PendingCommand()
        context.for_header = None

    def close_context(self, context: Context) -> None:
        self.end_command(context)
        if context.cases:
            raise Unclassified("unterminated", "a case context is never closed")
        self.contexts.pop()

    def substitution(self, context: Context, opening: str) -> None:
        start = self.at
        self.at += len(opening)
        self.read_scoped("`" if opening == "`" else ")")
        kind = "process" if opening in ("<(", ">(") else "command"
        context.pending.add("$", start, self.at, kind)

    def read_scoped(self, close: str) -> None:
        """Read a child command context up to close. Child assignments are scoped. File effects
        persist in the shared generated set."""
        bindings = self.bindings
        self.bindings = dict(bindings)
        self.read(Context("command", close))
        self.bindings = bindings

    def ansi_quote(self, context: Context) -> None:
        pending = context.pending
        start = self.at
        self.at += 2
        pending.word.quoted = True
        pending.add("", start, self.at)
        while self.at < len(self.text):
            at = self.at
            char = self.text[at]
            if at in self.actions:
                pending.add(ELIDED, at, at + 1, "actions")
                self.at += 1
            elif char == "'":
                self.at += 1
                pending.touch(start, self.at)
                return
            elif char != "\\":
                pending.add(char, at, at + 1)
                self.at += 1
            else:
                self.at += 1
                if self.at == len(self.text):
                    break
                escape = self.text[self.at]
                self.at += 1
                if escape in ANSI_ESCAPES:
                    value = ANSI_ESCAPES[escape]
                elif escape == "\n":
                    value = ""
                elif escape in "01234567xXuU":
                    if escape in "01234567":
                        self.at -= 1
                        count, digits, base = 3, "01234567", 8
                    else:
                        count = 2 if escape in "xX" else 4 if escape == "u" else 8
                        digits, base = "0123456789abcdefABCDEF", 16
                    begin = self.at
                    while self.at < len(self.text) and self.at - begin < count and self.text[self.at] in digits:
                        self.at += 1
                    if self.at == begin:
                        raise Unclassified("unsupported", "an ANSI-C numeric escape has no digits")
                    number = int(self.text[begin:self.at], base)
                    if number == 0 or number > 0x10ffff or 0xd800 <= number <= 0xdfff:
                        raise Unclassified("unsupported", "an ANSI-C escape cannot be represented as a shell word")
                    value = chr(number % 256 if base == 8 or escape in "xX" else number)
                elif escape == "c":
                    raise Unclassified("unsupported", "ANSI-C control escapes are not classified")
                else:
                    value = "\\" + escape
                pending.add(value, at, self.at)
        raise Unclassified("unterminated", "an ANSI-C quote is never closed")

    def read_heredocs(self) -> None:
        docs, self.heredocs = self.heredocs, []
        for word, quoted, strip in docs:
            start = self.at
            while True:
                if self.at >= len(self.text):
                    raise Unclassified("unterminated", f"no line ends the here-document {word}")
                newline = self.text.find("\n", self.at)
                stop = len(self.text) if newline < 0 else newline
                line = self.text[self.at:stop]
                if (line.lstrip("\t") if strip else line) == word:
                    body, self.at = self.text[start:self.at], min(stop + 1, len(self.text))
                    break
                self.at = min(stop + 1, len(self.text))
            if not quoted:
                nested = Scanner(body=True, bindings=dict(self.bindings), generated=self.generated,
                                 actions={at - start for at in self.actions if start <= at < start + len(body)})
                self.commands.extend(Command(command.words, (command.span[0] + start, command.span[1] + start), command.role)
                                     for command in nested.scan(body))

    def read(self, context: Context) -> list[Word]:
        self.contexts.append(context)
        if context.mode == "body":
            context.quote = BODY
        while self.at < len(self.text):
            pending = context.pending
            at = self.at
            char = self.text[at]
            after = self.text[at + 1:at + 2]
            # Actions run before the shell, including inside its single quotes.
            if at in self.actions:
                pending.add(ELIDED, at, at + 1, "actions")
                self.at += 1
                continue
            if char == "\\" and after == "`" and any(frame.close == "`" for frame in self.contexts):
                raise Unclassified("unsupported", "nested escaped legacy backticks are not classified")
            if context.quote == "'":
                if char == "'":
                    context.quote = None
                    pending.touch(at, at + 1)
                else:
                    pending.add(char, at, at + 1)
                self.at += 1
                continue
            if char == "\\" and after and (context.quote is None or after in ("$", "`", '"', "\\", "\n")):
                if after != "\n":
                    pending.add(after, at, at + 2)
                    pending.word.quoted = True
                self.at += 2
                continue
            if context.close == "`" and char == "`":
                self.close_context(context)
                self.at += 1
                return []
            if char == "`":
                self.substitution(context, "`")
                continue
            if self.text.startswith("$((", at):
                self.at += 3
                self.read(Context("arithmetic", "))"))
                pending.add(self.text[at:self.at], at, self.at, "parameter")
                continue
            if self.text.startswith("$(", at):
                self.substitution(context, "$(")
                continue
            if self.text.startswith("${", at):
                self.at += 2
                self.read(Context("parameter", "}"))
                pending.add(self.text[at:self.at], at, self.at, "parameter")
                continue
            if char == "$" and context.quote != BODY:
                match = UNBRACED_PARAMETER.match(self.text, at)
                if match:
                    self.at += len(match[0])
                    pending.add(match[0], at, self.at, "parameter")
                    continue
                if after == "'" and context.quote is None:
                    self.ansi_quote(context)
                    continue
            if context.quote in ('"', BODY):
                if char == '"' and context.quote == '"':
                    context.quote = None
                    pending.touch(at, at + 1)
                else:
                    pending.add(char, at, at + 1)
                self.at += 1
                continue
            # A comment starts at an unquoted word start of command or array text, before a quote,
            # case-pattern or array branch reads its characters: an apostrophe or parenthesis in it
            # opens and closes nothing. `${#a[@]}`, `$#`, `$((16#ff))`, `a#b` and a pattern's `[#]`
            # are no comment.
            if (char == "#" and not pending.started and context.mode in ("command", "array")
                    and not (context.cases and context.cases[-1].phase == "pattern" and context.cases[-1].bracket)):
                stop = self.text.find("\n", at)
                self.at = len(self.text) if stop < 0 else stop
                continue
            if char in "'\"":
                context.quote = char
                pending.started = True
                pending.word.quoted = True
                pending.touch(at, at + 1)
                self.at += 1
                continue
            if char in "<>" and after == "(":
                self.substitution(context, char + after)
                continue
            if context.mode == "parameter":
                if char == "}":
                    self.at += 1
                    self.contexts.pop()
                    return []
                pending.add(char, at, at + 1)
                self.at += 1
                continue
            if context.mode == "arithmetic":
                if self.text.startswith("))", at) and context.depth == 0:
                    self.at += 2
                    self.contexts.pop()
                    return []
                if char == "(":
                    context.depth += 1
                elif char == ")":
                    context.depth -= 1
                self.at += 1
                continue
            # Flush a keyword before deciding whether punctuation is command grammar or case data.
            array_open = char == "(" and pending.started and ASSIGNMENT.fullmatch(pending.word.text)
            if (char in " \t\n;|&()" or (char in "<>" and not pending.word.text.isdecimal())) and pending.started and not array_open:
                self.end_word(context)
            pattern = bool(context.cases and context.cases[-1].phase == "pattern")
            if pattern:
                case = context.cases[-1]
                if char == "[":
                    case.bracket = True
                elif char == "]":
                    case.bracket = False
                if char == "(" and not case.bracket and at > 0 and self.text[at - 1] in "@?!+*":
                    raise Unclassified("unsupported", "extended case patterns are not classified")
                if char == ")" and not case.bracket:
                    context.cases[-1].phase = "body"
                    context.pending = PendingCommand()
                elif char not in " \t\n|(":
                    pending.add(char, at, at + 1)
                self.at += 1
                continue
            if context.mode == "array":
                if char == ")":
                    self.end_word(context)
                    self.at += 1
                    self.contexts.pop()
                    return context.pending.words
                if char in " \t\n":
                    self.end_word(context)
                else:
                    pending.add(char, at, at + 1)
                self.at += 1
                continue
            if array_open:
                self.at += 1
                elements = self.read(Context("array", ")"))
                pending.word.array = elements
                pending.add("(" + " ".join(word.text for word in elements) + ")", at, self.at)
                continue
            if self.text.startswith("((", at):
                self.at += 2
                self.read(Context("arithmetic", "))"))
                continue
            if char == "(":
                self.end_command(context)
                self.at += 1
                self.read_scoped(")")
                continue
            if char == ")" and context.close == ")":
                self.close_context(context)
                self.at += 1
                return []
            if char in "<>":
                # An adjacent decimal fd is redirection syntax, not an argv word.
                if pending.started and pending.word.text.isdecimal():
                    pending.word = Word()
                    pending.started = False
                self.end_word(context)
                pending.redirect = "output" if char == ">" else "input"
                pending.touch(at, at + 1)
                if self.text.startswith("<<", at) and not self.text.startswith("<<<", at):
                    self.at += 2
                    pending.delimiter = self.text[self.at:self.at + 1] == "-"
                    if pending.delimiter:
                        self.at += 1
                else:
                    self.at += 1
                    while self.text[self.at:self.at + 1] in ("<", ">", "&", "|"):
                        self.at += 1
                continue
            if char == "\n":
                self.end_command(context)
                self.at += 1
                if self.heredocs:
                    self.read_heredocs()
                continue
            if char in ";&|":
                self.end_command(context)
                if context.cases and self.text.startswith((";;", ";&"), at):
                    context.cases[-1].phase = "pattern"
                    self.at += 2
                    if self.text[self.at:self.at + 1] == "&":
                        self.at += 1
                else:
                    self.at += 1
                continue
            if char in " \t":
                self.end_word(context)
            else:
                pending.add(char, at, at + 1)
            self.at += 1
        # A final esac is still a pending word at EOF, with no delimiter to flush it.
        self.end_word(context)
        if context.close or (context.quote and context.quote != BODY) or context.cases:
            what = context.quote or context.close or "case"
            raise Unclassified("unterminated", f"the {what!r} context is never closed")
        if context.mode != "body":
            self.end_command(context)
        if self.heredocs:
            raise Unclassified("unterminated", f"no line ends the here-document {self.heredocs[0][0]}")
        self.contexts.pop()
        return []

    def scan(self, text: str) -> list[Command]:
        self.text = text
        self.read(Context("body" if self.body else "command"))
        return self.commands


def file_key(word: Word, bindings: dict[str, Binding]) -> str:
    """Same-run identity, resolving only known literal scalar path pieces. Never open a file."""
    parts = []
    for piece in word.pieces:
        binding = binding_of(piece, bindings)
        if binding and not binding.vector and len(binding.words) == 1 and binding.words[0].literal:
            parts.append(binding.words[0].text)
        else:
            parts.append(piece.text)
    return posixpath.normpath("".join(parts))


def commands_of(run: str) -> list[Command]:
    """All classified records, mapped through Actions elision to the original half-open spans."""
    text = []
    places: list[tuple[int, int, int]] = []
    last = shift = 0
    for match in EXPRESSION.finditer(run):
        text += [run[last:match.start()], ELIDED]
        places.append((match.start() - shift, match.start(), match.end()))
        shift += match.end() - match.start() - len(ELIDED)
        last = match.end()
    text.append(run[last:])
    starts = [place[0] for place in places]

    def written(offset: int, end: bool) -> int:
        k = (bisect_left(starts, offset) if end else bisect_right(starts, offset)) - 1
        if k < 0:
            return offset
        at, start, stop = places[k]
        if offset - at < len(ELIDED):
            return stop if end else start
        return stop + offset - at - len(ELIDED)

    return [Command(command.words, (written(command.span[0], False), written(command.span[1], True)), command.role)
            for command in Scanner(actions=set(starts)).scan("".join(text))]


def handed(words: list[Word], span: tuple[int, int], bindings: dict[str, Binding],
           generated: set[str]) -> list[Command]:
    """Read literal handed code, or a visible literal command prefix with expanded arguments."""
    pieces: list[Piece] = []
    for word in words:
        if pieces:
            pieces.append(Piece("literal", " "))
        pieces.extend(word.pieces)
    if any(piece.kind != "literal" for piece in pieces):
        prefix = ""
        for piece in pieces:
            if piece.kind != "literal":
                break
            prefix += piece.text
        if not re.match(r"^\s*[^\s;&|()]+\s", prefix):
            raise Unclassified("dynamic", "the interpreter's script has no literal executable prefix")
    text = ""
    actions = set()
    for piece in pieces:
        if piece.kind == "actions":
            actions.update(range(len(text), len(text) + len(piece.text)))
        text += piece.text
    return [Command(command.words, span, command.role)
            for command in Scanner(bindings=bindings, generated=generated, actions=actions).scan(text)]


def store_binding(word: Word, bindings: dict[str, Binding]) -> None:
    match = ASSIGNMENT.match(word.text)
    if not match:
        return
    name, index, append = match.groups()
    if word.array is not None:
        value = Binding.from_words(tuple(word.array), bindings, vector=True)
    else:
        value = Binding.from_words((word.after(match.end()),), bindings, vector=index is not None)
    # An opaque index may replace any element. Keep every known value's provenance.
    if (append or index is not None) and name in bindings:
        previous = bindings[name]
        if previous.vector or value.vector:
            value = Binding(previous.words + value.words, vector=True, aliases=previous.aliases + value.aliases)
        else:
            value = Binding((Word([piece for part in (*previous.words, *value.words)
                                   for piece in part.pieces]),), aliases=previous.aliases + value.aliases)
    bindings[name] = value


def dynamic_command(word: Word, bindings: dict[str, Binding]) -> bool:
    if any(piece.kind in ("command", "process", "actions") for piece in word.pieces):
        return True
    for piece in word.pieces:
        binding = binding_of(piece, bindings)
        if binding and binding.dynamic:
            return True
    return False


def wrapper_end(name: str, words: list[Word]) -> int:
    """Index of a closed wrapper's program, or len(words) for a terminal query."""
    index = 1
    while index < len(words):
        word = words[index]
        flag = word.text
        if name == "env" and ASSIGNMENT.match(flag):
            # Options end at the first assignment: after the assignments, even `--` or a `-` word
            # is the program.
            index += 1
            while index < len(words) and ASSIGNMENT.match(words[index].text):
                index += 1
            break
        if flag == "--":
            index += 1
            break
        if not flag.startswith("-") or flag == "-":
            break
        if not word.literal:
            raise Unclassified("unsupported", f"`{name}` has a runtime option with unknown arity")
        if name == "env" and (flag.startswith("-S") or flag.split("=", 1)[0] == "--split-string"):
            raise Unclassified("unsupported", "env split-string options are not classified")
        if (name == "command" and flag in ("-v", "-V")) or (
                name in ("nohup", "timeout", "nice") and flag in ("--help", "--version")):
            return len(words)
        if flag in WRAPPER_NO_VALUE.get(name, set()):
            index += 1
            continue
        if name in ("exec", "sudo") and re.fullmatch("-[cl]+" if name == "exec" else "-[nEHS]+", flag):
            index += 1
            continue
        options = WRAPPER_VALUES.get(name, set())
        if flag in options:
            if index + 1 >= len(words):
                raise Unclassified("unsupported", f"`{name} {flag}` has no option operand")
            index += 2
            continue
        if any((option.startswith("--") and flag.startswith(option + "=")) or
               (not option.startswith("--") and flag.startswith(option) and len(flag) > len(option))
               for option in options):
            index += 1
            continue
        raise Unclassified("unsupported", f"`{name}` option {flag!r} has unknown arity")
    if name == "timeout" and index < len(words):
        index += 1  # duration, not the executable
    if index == len(words) and name not in ("env", "exec", "command", "nice"):
        raise Unclassified("unsupported", f"`{name}` has no program operand")
    return index


def interpreter_operand(name: str, words: list[Word]) -> tuple[InterpreterMode, int]:
    """Locate a script after all supported options, including options following -c."""
    index = 1
    command_string = stdin = False
    if name in ("source", "."):
        if index < len(words) and words[index].text == "--":
            index += 1
        elif index < len(words) and words[index].text.startswith("-"):
            raise Unclassified("unsupported", f"`{name}` has an unclassified option")
    else:
        while index < len(words) and words[index].text.startswith(("-", "+")):
            word = words[index]
            flag = word.text
            index += 1
            if not word.literal:
                raise Unclassified("unsupported", f"`{name}` has a runtime option with unknown arity")
            if flag == "--":
                break
            if flag in ("--help", "--version"):
                return "query", index
            if flag in SHELL_NO_VALUE:
                continue
            if flag in SHELL_VALUES:
                if index >= len(words):
                    raise Unclassified("unsupported", f"`{name} {flag}` has no filename operand")
                index += 1
                continue
            if flag.split("=", 1)[0] in SHELL_VALUES:
                # Bash refuses `--rcfile=FILE` and `--init-file=FILE` as invalid options: it takes
                # the file as the next word only.
                raise Unclassified("unsupported", f"`{name}` option {flag!r} is no Bash option; its file is the next word")
            if flag.startswith("--") or not re.fullmatch(r"[-+][a-zA-Z]+", flag):
                raise Unclassified("unsupported", f"`{name}` option {flag!r} has unknown arity")
            flags = flag[1:]
            if any(letter in flags[:-1] for letter in ("o", "O")):
                raise Unclassified("unsupported", f"`{name}` option {flag!r} has ambiguous operand arity")
            if any(letter not in SHELL_FLAGS for letter in flags):
                raise Unclassified("unsupported", f"`{name}` option {flag!r} has unknown arity")
            if flag.startswith("-"):
                command_string |= "c" in flags
                stdin |= "s" in flags
            if flags.endswith(("o", "O")):
                if index >= len(words):
                    raise Unclassified("unsupported", f"`{name} {flag}` has no option name")
                index += 1
    if command_string:
        if index >= len(words):
            raise Unclassified("unsupported", f"`{name} -c` has no script operand")
        return "script", index
    return ("stdin" if stdin or index >= len(words) else "file"), index


def command_of(words: list[Word], span: tuple[int, int], bindings: dict[str, Binding],
               generated: set[str]) -> list[Command]:
    """Classify provenance before discarding assignment data or unwrapping a carrier."""
    words = list(words)
    while words and ((words[0].literal and words[0].text in SKIP_WORDS) or ASSIGNMENT.match(words[0].text)):
        if ASSIGNMENT.match(words[0].text):
            store_binding(words[0], bindings)
        words.pop(0)
    if not words:
        return []
    if words[0].literal and words[0].text in DECLARATIONS:
        for word in words[1:]:
            store_binding(word, bindings)
        return []
    if dynamic_command(words[0], bindings):
        raise Unclassified("dynamic", "command position consumes a stored command vector or generated program")
    name = posixpath.basename(words[0].text) if words[0].literal else ""
    argv = [word.text for word in words]
    if name in WRAPPERS:
        carrier = Command(argv, span, "wrapper")
        index = wrapper_end(name, words)
        return [carrier] + (command_of(words[index:], span, bindings, generated) if index < len(words) else [])
    if name == "eval":
        return [Command(argv, span, "wrapper")] + handed(words[1:], span, bindings, generated)
    if name not in INTERPRETERS:
        return [Command(argv, span, "command")]
    carrier = Command(argv, span, "wrapper")
    mode, index = interpreter_operand(name, words)
    if mode == "query":
        return [carrier]
    if mode == "script":
        return [carrier] + handed(words[index:index + 1], span, dict(bindings), generated)
    if mode == "stdin":
        raise Unclassified("stdin", f"`{name}` reads an unseen script from standard input")
    operand = words[index]
    if file_key(operand, bindings) in generated or dynamic_command(operand, bindings):
        raise Unclassified("dynamic", f"`{name}` consumes a generated script operand")
    return [carrier, Command([word.text for word in words[index:]], span, "command")]
