#!/usr/bin/env python3
r"""Reads one step's standard output and standard error as the runner does.

    python3 .github/scripts/ci-log-parse.py <stdout file> <stderr file>

Prints one line for each workflow command the runner would act on, as
`<order>\t<stream>\t<command>\t<data>`, and `<order>\t<stream>\tSTOPPED-AT-END\t<token>` for a
stop that no line of that order resumed.

It applies the runner's rules (actions/runner v2.338.2):
  - a line ends at `\n`, at `\r\n` and at a lone `\r` (StreamReader.ReadLine,
    src/Runner.Sdk/ProcessInvoker.cs:513);
  - a line is a command when, after the white space .NET's TrimStart removes, it starts with
    `::<registered command>…::`, or when its first `##[` starts `##[<registered command>…]`
    (src/Runner.Common/ActionCommand.cs:51-189), the names compared without case;
  - `::stop-commands::<token>` stops every command until a line that parses as the command
    `<token>` (src/Runner.Worker/ActionCommandManager.cs:86-124).
The runner keeps one stop state for the step and handles the two streams in an order nobody
promises, so this reads each log in four orders, and a case passes only when all four agree: each
stream with a stop state of its own ("per-stream", where a block on one stream covers nothing on
the other), all of standard error and then all of standard output under one state
("stderr-first", what one batch of ProcessInvoker.cs:417-440 does), the reverse ("stdout-first"),
and standard output read while standard error's first block is open ("stdout-in-block", the order
that drops a step's own command written on stdout beside a block).
"""
import sys
import unicodedata

# Every name the runner registers (src/Runner.Worker/ActionCommandManager.cs: each extension's
# Command, and stop-commands itself).
REGISTERED = {
    "internal-set-repo-path", "set-env", "set-output", "save-state", "add-mask", "add-path",
    "add-matcher", "remove-matcher", "debug", "warning", "error", "notice", "group", "endgroup",
    "echo", "stop-commands",
}


def is_white(c):
    # .NET Char.IsWhiteSpace, which String.TrimStart() with no argument removes.
    return c in "\t\n\v\f\r\x85\xa0" or unicodedata.category(c) in ("Zs", "Zl", "Zp")


def lines_of(data):
    text = data.decode("utf-8", errors="replace")
    out, cur, i, n = [], [], 0, len(text)
    while i < n:
        c = text[i]
        if c == "\n":
            out.append("".join(cur))
            cur = []
        elif c == "\r":
            out.append("".join(cur))
            cur = []
            if i + 1 < n and text[i + 1] == "\n":
                i += 1
        else:
            cur.append(c)
        i += 1
    if cur:
        out.append("".join(cur))
    return out


def parse(line, registered):
    s = line
    while s and is_white(s[0]):
        s = s[1:]
    if s.startswith("::"):
        end = s.find("::", 2)
        if end >= 0:
            name = s[2:end].split(" ", 1)[0]
            if name.lower() in registered:
                return name.lower(), s[end + 2:]
    p = line.find("##[")
    if p >= 0:
        rb = line.find("]", p)
        if rb >= 0:
            name = line[p + 3:rb].split(" ", 1)[0]
            if name.lower() in registered:
                return name.lower(), line[rb + 1:]
    return None


class State:
    def __init__(self):
        self.token = None

    def feed(self, order, stream, line, out):
        registered = REGISTERED | ({self.token} if self.token else set())
        cmd = parse(line, registered)
        if cmd is None:
            return
        name, data = cmd
        if self.token is not None:
            if name == self.token:
                self.token = None
            return
        if name == "stop-commands":
            if not data or data.lower() in REGISTERED:
                out.append(f"{order}\t{stream}\tREFUSED-STOP\t{data}")
                return
            self.token = data.lower()
            return
        out.append(f"{order}\t{stream}\t{name}\t{data}")

    def end(self, order, stream, out):
        if self.token is not None:
            out.append(f"{order}\t{stream}\tSTOPPED-AT-END\t{self.token}")


streams = {}
for stream, path in (("stdout", sys.argv[1]), ("stderr", sys.argv[2])):
    with open(path, "rb") as fh:
        streams[stream] = lines_of(fh.read())

out = []
for stream in ("stdout", "stderr"):
    st = State()
    for line in streams[stream]:
        st.feed("per-stream", stream, line, out)
    st.end("per-stream", stream, out)
for order, first, second in (("stderr-first", "stderr", "stdout"), ("stdout-first", "stdout", "stderr")):
    st = State()
    for stream in (first, second):
        for line in streams[stream]:
            st.feed(order, stream, line, out)
    st.end(order, first + "+" + second, out)
# stdout-in-block: standard error up to its first stop, then all of standard output, then the rest
# of standard error, all under one state. A batch hands the parser its standard error lines first
# (ProcessInvoker.cs:417-440), so a stdout line written beside a block can reach it while the block
# is open; the runner's own reader dropped a step's own `::warning::` written on stdout just after
# a block in 32 of 50 runs. A step's own command beside a block survives this order only on stderr.
stops = [i for i, line in enumerate(streams["stderr"]) if (parse(line, REGISTERED) or ("",))[0] == "stop-commands"]
cut = stops[0] + 1 if stops else len(streams["stderr"])
st = State()
for stream, lines in (("stderr", streams["stderr"][:cut]), ("stdout", streams["stdout"]), ("stderr", streams["stderr"][cut:])):
    for line in lines:
        st.feed("stdout-in-block", stream, line, out)
st.end("stdout-in-block", "stderr+stdout", out)
print("\n".join(out))
