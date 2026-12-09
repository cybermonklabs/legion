"""The matched-pair and quoted-text reads of shell_commands.py's scanner: where an ANSI-C string,
a double-quoted string, a `$(…)`, a `$((…))` or a subshell's `(…)` ends, as bash's
matched-pair parse finds it, and the substitutions a text that is no command (an unquoted
here-document's body, arithmetic, a case pattern) runs. Each function reads text and an index and
knows nothing of the scanner that calls it; shell_commands.py's docstring gives the rules.
"""

import functools
import re


def ansi_c_end(text: str, i: int) -> int:
    """The index of the `'` that closes the ANSI-C string whose text starts at `i`, a backslash
    escaping the character after it, or the text's end."""
    while i < len(text):
        if text[i] == "\\":
            i += 2
        elif text[i] == "'":
            return i
        else:
            i += 1
    return len(text)


ANSI_C_SIMPLE = {"a": "\a", "b": "\b", "e": "\x1b", "E": "\x1b", "f": "\f", "n": "\n", "r": "\r", "t": "\t",
                 "v": "\v", "\\": "\\", "'": "'", '"': '"', "?": "?"}
ANSI_C_ESCAPE = re.compile(r"\\(?:([0-7]{1,3})|x([0-9A-Fa-f]{1,2})|u([0-9A-Fa-f]{1,4})|U([0-9A-Fa-f]{1,8})|c(.)|(.))",
                           re.S)


def ansi_c(text: str) -> str:
    """The text of an ANSI-C string's body, its escapes decoded as bash's `$'…'` decodes them: the
    named ones, octal `\\NNN`, hex `\\xHH`, `\\uHHHH`, `\\UHHHHHHHH` and control `\\cX`; any other
    backslash stays with its character."""
    def decode(match: re.Match) -> str:
        octal, hexa, short, long, control, other = match.groups()
        if octal:
            return chr(int(octal, 8) & 0xFF)
        if hexa or short or long:
            return chr(min(int(hexa or short or long, 16), 0x10FFFF))
        if control:
            return chr(ord(control.upper()) ^ 0x40)
        return ANSI_C_SIMPLE.get(other, "\\" + other)
    return ANSI_C_ESCAPE.sub(decode, text)


@functools.lru_cache(maxsize=4096)
def is_arithmetic(text: str, i: int) -> bool:
    """Whether the `((` at `i` opens arithmetic, as bash decides it: the `)` that closes its inner
    `(` is followed at once by a `)`. Otherwise it is a subshell in a subshell, or a command
    substitution of one (`((cmd) || true)`, `$((cmd) | sort)`, `((echo "))"; cmd) || true)`)."""
    inner = arithmetic_end(text, i + 1)
    return text[inner:inner + 1] == ")"


def nonarithmetic_substitution(text: str, i: int):
    """A `$((` at `i` (`text[i]` is `$`) that is not arithmetic is a `$(` command substitution whose
    content opens with a subshell (`$((cmd) | sort)`, `$((echo 1) # x\\n) …)`). Returns its inner
    text, between the `$(` and the `)` that closes it, and the index just past that `)`, so a caller
    reads the inner as the commands it runs; returns None for an arithmetic `$((…))` or other text."""
    if text[i:i + 3] != "$((" or is_arithmetic(text, i + 1):
        return None
    end = arithmetic_end(text, i + 1, commands=True)
    return text[i + 2:end - 1], end


# The characters that end a word, and so an unquoted `case`, `in` or `esac` word.
WORD_ENDS = " \t\n;&|()<>"
# The reserved words after which the next word stands where a command does, so a `case` or an
# `esac` there is the case command's.
COMMAND_WORDS = ("then", "do", "else", "elif", "if", "while", "until", "{", "!", "time")


def _is_word(text: str, i: int, word: str) -> bool:
    """Whether the word at `i` is `word` alone."""
    end = i + len(word)
    return text.startswith(word, i) and (end >= len(text) or text[end] in WORD_ENDS)


@functools.lru_cache(maxsize=4096)
def arithmetic_end(text: str, i: int, commands: bool = False) -> int:
    """Just past the `)` that closes the `(` at `i` (for a `((`, past its `))`), counting the
    parentheses between as bash's matched-pair parse does: none inside a `'…'` or `"…"` string
    (double_quote_end) or after a backslash. With `commands`, the parentheses hold commands (a
    `$(…)`, or a subshell inside one), where a `#` at the start of a word starts a comment to the
    end of its line, as bash's parse of a command substitution reads it (`$(: # )` + newline +
    `cmd)` is one substitution), and the `)` that ends a case command's pattern list is the case's,
    not the substitution's close (`$(case x in x) cmd ;; esac)` is one substitution, as bash
    parses it): a `case` where a command starts, its word and `in` open the patterns, an optional
    `(` before each list and the `)` after it are the case's, `;;`, `;&` or `;;&` opens the next
    list, and `esac` ends the case. A `$((…))` always has `commands=False`, as bash reads it."""
    depth = 0
    # Whether the next character starts a word: after the `(` itself, a blank, a newline or an
    # operator (`;`, `&`, `|`, `<`, `>`, and a `(` or `)` that opens or closes a subshell). A
    # quoted string, a backslash, a substitution `$(…)`, `<(…)` or `>(…)` and an arithmetic
    # expansion `$((…))` are parts of a word, so a `#` just after one of those continues the word
    # (`$(echo y)#`, `$((1))#`), as bash reads it.
    word_start = True
    # Whether that word stands where a command does; and, innermost last, [state, depth] of each
    # case command open: "word" (its word next), "in", "patterns" (a list's first word, its `(` or
    # `esac` next), "pattern" (the list being read, to its `)`) or "body" (the item's commands).
    command_start = True
    cases: list[list] = []
    while i < len(text):
        char = text[i]
        if commands and word_start and char not in WORD_ENDS + "#":
            state = cases[-1][0] if cases else None
            if state == "word":
                cases[-1][0] = "in"
            elif state == "in":
                if _is_word(text, i, "in"):
                    cases[-1][0] = "patterns"
                else:
                    cases.pop()
            elif state == "patterns":
                if _is_word(text, i, "esac"):
                    cases.pop()
                else:
                    cases[-1][0] = "pattern"
            elif command_start and _is_word(text, i, "case"):
                cases.append(["word", depth])
            elif command_start and state == "body" and _is_word(text, i, "esac"):
                cases.pop()
            command_start = state in (None, "body") and any(_is_word(text, i, word) for word in COMMAND_WORDS)
        case = cases[-1] if commands and cases and cases[-1][1] == depth else None
        if case and (char == ")" and case[0] == "pattern" or char == "(" and case[0] == "patterns"):
            # The `)` after a pattern list, or the optional `(` before one: the case's own.
            case[0] = "body" if char == ")" else "pattern"
            command_start = char == ")"
            word_start = True
            i += 1
            continue
        if case and case[0] == "body" and char == ";" and text[i + 1:i + 2] in (";", "&"):
            i += 2 + (text[i + 1] == ";" and text[i + 2:i + 3] == "&")
            case[0] = "patterns"
            word_start, command_start = True, False
            continue
        if char == "\\":
            i += 2
            word_start = False
            continue
        if char == "'":
            end = text.find("'", i + 1)
            i = len(text) if end < 0 else end + 1
            word_start = False
            continue
        if char == '"':
            i = double_quote_end(text, i)
            word_start = False
            continue
        if char in "$<>" and text[i + 1:i + 2] == "(":
            # An arithmetic expansion holds no commands, so no `#` in it starts a comment. Read a
            # non-arithmetic `$((` the same way to find its matching close; Scanner scans its text.
            i = arithmetic_end(text, i + 1, commands=not (char == "$" and text[i + 2:i + 3] == "("))
            word_start = False
            continue
        if commands and char == "#" and word_start:
            end = text.find("\n", i)
            i = len(text) if end < 0 else end
            continue
        if char == "(":
            depth += 1
        elif char == ")":
            depth -= 1
            while cases and cases[-1][1] > depth:
                cases.pop()  # a case a subshell left open ends with it
            if depth == 0:
                return i + 1
        word_start = char in WORD_ENDS
        if char in ";&|\n()":
            command_start = True
        i += 1
    return i


def double_quote_end(text: str, i: int) -> int:
    """Just past the `"` that closes the double-quoted string at `i`: a backslash escapes the
    character after it, and a `$(…)` or a backtick pair inside opens text of its own, whose quotes
    are its own (`"$(echo ")")"` is one string)."""
    i += 1
    while i < len(text):
        char = text[i]
        if char == "\\":
            i += 2
        elif char == '"':
            return i + 1
        elif char == "$" and text[i + 1:i + 2] == "(":
            i = arithmetic_end(text, i + 1, commands=text[i + 2:i + 3] != "(")
        elif char == "`":
            end = text.find("`", i + 1)
            i = len(text) if end < 0 else end + 1
        else:
            i += 1
    return i


def substitutions(text: str) -> list[str]:
    """The text inside each outermost `$(…)` (a non-arithmetic `$((` among them, which is a `$(`
    command substitution of a subshell: nonarithmetic_substitution) and backtick pair of `text`,
    which bash expands in an unquoted here-document's body, in arithmetic and in a case pattern.
    Outside a substitution a quote there is a character, not a quote; inside one, the substitution's
    own quotes hold its parentheses, as bash's parse of it does (arithmetic_end)."""
    found, i = [], 0
    while i < len(text):
        if text[i] == "\\":
            i += 2
            continue
        if text.startswith("$((", i):
            sub = nonarithmetic_substitution(text, i)
            if sub:
                inner, end = sub
                found.append(inner)
                i = end
            else:  # an arithmetic `$((…))` runs no command of its own; its own substitutions do
                i += 2
            continue
        if text.startswith("$(", i):
            end = arithmetic_end(text, i + 1, commands=True)
            found.append(text[i + 2:end - 1])
            i = end
            continue
        if text[i] == "`":
            end = text.find("`", i + 1)
            end = len(text) if end < 0 else end
            found.append(text[i + 1:end])
            i = end + 1
            continue
        i += 1
    return found
