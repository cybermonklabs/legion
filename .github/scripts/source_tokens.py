"""The tokens of shell and code texts: a shell lexer, and a lexer of JS, TS, Go, Python and
Starlark. Each knows its language's syntax and nothing of what a reader of its tokens looks for.

The shell lexer (ShellLexer, lex_shell) reads a shell text into words and operators as bash splits
it: a quoted string is one word; backslash escapes, and backslash-newline joins lines; a # at a
word start runs a comment to the newline; $(...), backticks and <(...) are lexed into their word as
token lists of their own; name=(...) is an array of words; ;, &&, ||, |, &, (, ), ;; and the
redirection operators are operators; a heredoc's body is stepped past and kept on its delimiter
word, with its first line, for a reader that hands it to a shell; and an fd number written against
a redirection is no word. Each token is ("w", Word, line), ("op", operator, line) or ("nl", None,
line).

The code lexer gives each token as (kind, value, line, start, end, statement start), kind one of
str (value the string's text, None where it cannot read it), tmpl (a JS template literal: its
literal parts, None in each expression's place, and its expression texts), name, op and x (any
other atom): lex_code for JS, TS and Go (comments skipped, a JS regex literal one atom), lex_python
for Python and Starlark through the tokenize module, where a string that starts a statement (a
docstring) is marked. Tokens matches their brackets.

envoy_test_tags.py imports it from beside its own file, which python3 puts first on sys.path.
"""

import ast
import io
import re
import tokenize

# An assignment's name and operator at a word's start: name=, name+=, name[i]=.
ASSIGN_RAW = re.compile(r"[A-Za-z_][A-Za-z0-9_]*(?:\[[^\]]*\])?\+?=")
REDIRECTS = {"<", ">", ">>", "<<", "<<-", "<<<", "<&", ">&", "<>", ">|", "&>", "&>>"}
OPS = ("<<<", "<<-", ";;&", "&>>", "&&", "||", ";;", ";&", "|&", "<<", ">>", "<&", ">&", "<>", ">|",
       "&>", ";", "&", "|", "<", ">")


class Unreadable(Exception):
    """A text that does not read as its language."""


def collapse(text):
    return re.sub(r"\s+", " ", text.replace("\\\n", "")).strip()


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


# ---------------------------------------------------------------------------------------------
# Code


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
