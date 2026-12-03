#!/usr/bin/env python3
"""Resolve every BACKTRACE: block of a PostgreSQL server log from a Debian dbgsym package.

PostgreSQL writes a BACKTRACE: block when `backtrace_functions` names the function that raised the
error. Each frame is a line `<tab><object>(<symbol>+0x<offset>) [0x<address>]`, the `backtrace_symbols`
(glibc) form, in two spellings:

    (symbol+0x1c)   the offset is from the symbol: the symbol's value in the debug file, plus the offset
    (+0x2f1a3c)     the offset is from the object's load base: the offset is the address in the debug file

A frame can also be a bare `[0x<address>]` (no object): it has nothing to resolve.

The object of a frame in the postgres executable is its process title (`postgres: postgres db ::1(51234)
idle in transaction`), because glibc reads argv[0] and PostgreSQL overwrites it. A frame in a shared
library carries the library's path. The debug file of the executable is the one that defines
`PostgresMain` (--main-debug names it and skips the search); --object PATH=DEBUGFILE names the debug
file of a library (llvmjit.so). A frame in an object with no debug file stays unresolved: libc is
outside the dbgsym package.

Each frame holds a return address, so the call is the byte before it: the lookup address is the
address minus 1 (gdb does the same for a caller's frame). Without it a call that ends a function
(`ereport(ERROR, ...)` ends in `errfinish`, then `pg_unreachable()`) resolves to the next function.

Output, one line per frame and inline level (`-i`: level 0 is the innermost, the line-table row):

    bt-symbolize: block=1 frame=0 inline=0 function=int4div.cold file=src/backend/utils/adt/int.c line=870 object=postgres call=0x5603b658576d lookup=0x15676d form=off at=+0x15676e

`call` is the absolute address that was looked up (the frame's address minus 1), the one for
`gdb -ex 'info line *<call>'` on a core of the same process. `lookup` is the same address in the
debug file. A frame it could not resolve prints `function=?? file=?? line=0` and a `reason=`.

The tools (find, nm, addr2line) run through `docker exec -i -u root <container>` when --container is
given, so the log can sit on the runner while the debug files sit in the service container.

Exit status: 0 when the log was read, 1 when a tool failed or the executable's debug file is missing,
2 on a usage error.
"""
from __future__ import annotations

import argparse
import json
import os
import re
import subprocess
import sys
from dataclasses import dataclass, field

HEADER = re.compile(r"\sBACKTRACE:\s*$")
PID = re.compile(r"\[(\d+)\]")
MESSAGE = re.compile(r"\[(\d+)\]\s+((?:DEBUG[1-5]|LOG|INFO|NOTICE|WARNING|ERROR|FATAL|PANIC):\s.*)$")
FRAME_LINE = re.compile(r"^ ?\t(.*)$")  # `docker logs --details` puts one space before each line
FRAME_SYMBOL = re.compile(r"^(?P<object>.*)\((?P<symbol>[^()]*)\+0x(?P<offset>[0-9a-fA-F]+)\) \[0x(?P<address>[0-9a-fA-F]+)\]$")
FRAME_ADDRESS = re.compile(r"^\[0x(?P<address>[0-9a-fA-F]+)\]$")
ADDRESS_LINE = re.compile(r"^0x[0-9a-fA-F]+$")
LOCATION = re.compile(r"^(?P<file>.*):(?P<line>\d+|\?)(?: \(discriminator \d+\))?$")
PLAIN = re.compile(r"[\w@%+=:,./?-]+")


class ToolError(Exception):
    pass


@dataclass
class Frame:
    index: int
    form: str  # sym, off, addr or unparsed
    raw: str
    object: str = ""
    symbol: str = ""
    offset: int = 0
    address: int = 0


@dataclass
class Block:
    number: int
    line: int
    pid: str
    message: str
    frames: list[Frame] = field(default_factory=list)


def quote(value) -> str:
    text = str(value)
    return text if PLAIN.fullmatch(text) else json.dumps(text)


def emit(**fields) -> None:
    print("bt-symbolize: " + " ".join(f"{key}={quote(value)}" for key, value in fields.items()))


def parse_frame(index: int, text: str) -> Frame:
    match = FRAME_SYMBOL.match(text)
    if match:
        symbol = match["symbol"]
        return Frame(index, "sym" if symbol else "off", text, match["object"], symbol,
                     int(match["offset"], 16), int(match["address"], 16))
    match = FRAME_ADDRESS.match(text)
    if match:
        return Frame(index, "addr", text, address=int(match["address"], 16))
    return Frame(index, "unparsed", text)


def read_blocks(path: str) -> list[Block]:
    with open(path, encoding="utf-8", errors="replace") as handle:
        lines = handle.read().splitlines()
    blocks: list[Block] = []
    last_message: dict[str, str] = {}
    i = 0
    while i < len(lines):
        line = lines[i]
        if not HEADER.search(line):
            message = MESSAGE.search(line)
            if message:
                last_message[message[1]] = message[2].strip()
            i += 1
            continue
        pid = PID.search(line)
        pid = pid[1] if pid else "?"
        block = Block(len(blocks) + 1, i + 1, pid, last_message.get(pid, ""))
        i += 1
        while i < len(lines):
            frame = FRAME_LINE.match(lines[i])
            if not frame:
                break
            block.frames.append(parse_frame(len(block.frames), frame[1]))
            i += 1
        blocks.append(block)
    return blocks


def is_executable(obj: str) -> bool:
    return not obj.startswith("/") or os.path.basename(obj) == "postgres"


def short_path(path: str) -> str:
    """The path from the source tree's root: Debian's build records `./build/src/a/./build/../src/a/b.c`."""
    return path.rpartition("/../")[2] if "/../" in path else path


class Tools:
    def __init__(self, container: str | None, debug_root: str, main_debug: str | None, objects: dict[str, str]):
        self.prefix = ["docker", "exec", "-i", "-u", "root", container] if container else []
        self.debug_root = debug_root
        self.main_debug = main_debug
        self.objects = objects
        self.tables: dict[str, dict[str, int]] = {}

    def run(self, argv: list[str], stdin: str | None = None) -> str:
        try:
            done = subprocess.run(self.prefix + argv, input=stdin, capture_output=True, text=True, check=False)
        except OSError as error:
            raise ToolError(f"cannot run {argv[0]}: {error}") from error
        if done.returncode != 0:
            raise ToolError(f"{' '.join(argv[:3])} failed with {done.returncode}: {done.stderr.strip()[:300]}")
        return done.stdout

    def find_executable_debug(self) -> str:
        if self.main_debug:
            return self.main_debug
        build_id_dir = os.path.join(self.debug_root, "usr/lib/debug/.build-id")
        for debug in self.run(["find", build_id_dir, "-name", "*.debug"]).split():
            if re.search(r"^[0-9a-fA-F]+ T PostgresMain$", self.run(["nm", "-g", "--defined-only", debug]), re.M):
                self.main_debug = debug
                return debug
        raise ToolError(f"no debug file under {build_id_dir} defines PostgresMain")

    def symbols(self, debug: str) -> dict[str, int]:
        if debug not in self.tables:
            table: dict[str, tuple[int, bool]] = {}
            for line in self.run(["nm", "-n", "--defined-only", debug]).splitlines():
                parts = line.split()
                if len(parts) != 3 or parts[1] not in "TtWwiI" or parts[2].startswith("$"):  # $x, $d: AArch64 mapping symbols
                    continue
                value, kind, name = int(parts[0], 16), parts[1], parts[2]
                if name not in table or (kind.isupper() and not table[name][1]):
                    table[name] = (value, kind.isupper())
            self.tables[debug] = {name: value for name, (value, _) in table.items()}
        return self.tables[debug]

    def addr2line(self, debug: str, addresses: list[int]) -> dict[int, list[tuple[str, str, int]]]:
        text = "".join(f"0x{address:x}\n" for address in addresses)
        found: dict[int, list[tuple[str, str, int]]] = {}
        current: list[tuple[str, str, int]] | None = None
        pending: str | None = None
        for line in self.run(["addr2line", "-a", "-f", "-i", "-C", "-e", debug], stdin=text).splitlines():
            if ADDRESS_LINE.match(line):
                current = found.setdefault(int(line, 16), [])
                pending = None
            elif pending is None:
                pending = line
            else:
                where = LOCATION.match(line)
                path = where["file"] if where and where["file"] else "??"
                number = int(where["line"]) if where and where["line"].isdigit() else 0
                current.append(("??" if pending.startswith("$") else pending, path, number))
                pending = None
        return found

    def debug_for(self, frame: Frame) -> tuple[str | None, str]:
        if frame.form == "addr":
            return None, "a bare address has no object"
        if is_executable(frame.object):
            return self.find_executable_debug(), ""
        if frame.object in self.objects:
            return self.objects[frame.object], ""
        return None, f"no debug file for {frame.object}"


def lookup(blocks: list[Block], tools: Tools) -> tuple[dict[tuple[int, int], list[tuple[str, str, int]]], dict[tuple[int, int], str], dict[tuple[int, int], int]]:
    """Return addr2line's rows by (block, frame), the reason each unresolvable frame has none, and the debug-file address looked up."""
    pending: dict[str, list[tuple[tuple[int, int], int]]] = {}
    unresolved: dict[tuple[int, int], str] = {}
    addresses: dict[tuple[int, int], int] = {}
    for block in blocks:
        for frame in block.frames:
            key = (block.number, frame.index)
            if frame.form == "unparsed":
                unresolved[key] = "the frame line has neither backtrace_symbols form"
                continue
            debug, reason = tools.debug_for(frame)
            if debug is None:
                unresolved[key] = reason
                continue
            if frame.form == "sym":
                value = tools.symbols(debug).get(frame.symbol)
                if value is None:
                    unresolved[key] = f"{frame.symbol} is not a symbol of {debug}"
                    continue
                virtual = value + frame.offset
            else:
                virtual = frame.offset
            pending.setdefault(debug, []).append((key, virtual - 1))
            addresses[key] = virtual - 1
    rows: dict[tuple[int, int], list[tuple[str, str, int]]] = {}
    for debug, items in pending.items():
        table = tools.addr2line(debug, sorted({address for _, address in items}))
        for key, address in items:
            rows[key] = table.get(address, [])
    return rows, unresolved, addresses


def symbolize(blocks: list[Block], tools: Tools) -> None:
    rows, unresolved, addresses = lookup(blocks, tools)
    resolved = 0
    for block in blocks:
        emit(block=block.number, log_line=block.line, pid=block.pid, frames=len(block.frames), message=block.message)
        for frame in block.frames:
            key = (block.number, frame.index)
            at = "-" if frame.form in ("addr", "unparsed") else (
                "+0x%x" % frame.offset if frame.form == "off" else "%s+0x%x" % (frame.symbol, frame.offset))
            object_name = "postgres" if frame.form in ("sym", "off") and is_executable(frame.object) else (frame.object or "-")
            tail = dict(object=object_name, call="0x%x" % (frame.address - 1) if frame.address else "-",
                        lookup="0x%x" % addresses[key] if key in addresses else "-", form=frame.form, at=at)
            found = rows.get(key, [])
            if not found:
                emit(block=block.number, frame=frame.index, inline=0, function="??", file="??", line=0, **tail,
                     reason=unresolved.get(key, "addr2line printed nothing"))
            elif all(path == "??" for _, path, _ in found):
                emit(block=block.number, frame=frame.index, inline=0, function=found[0][0], file="??", line=0, **tail,
                     reason="the debug file has no line for the address")
            else:
                resolved += 1
                for level, (function, path, number) in enumerate(found):
                    emit(block=block.number, frame=frame.index, inline=level, function=function, file=short_path(path),
                         line=number, **tail)
    total = sum(len(block.frames) for block in blocks)
    emit(blocks=len(blocks), frames=total, resolved=resolved, unresolved=total - resolved)


def show_parse(blocks: list[Block]) -> None:
    for block in blocks:
        emit(block=block.number, log_line=block.line, pid=block.pid, frames=len(block.frames), message=block.message)
        for frame in block.frames:
            emit(block=block.number, frame=frame.index, form=frame.form, object=frame.object or "-",
                 symbol=frame.symbol or "-", offset="0x%x" % frame.offset if frame.form in ("sym", "off") else "-",
                 address="0x%x" % frame.address if frame.address else "-",
                 raw=frame.raw if frame.form == "unparsed" else "-")
    emit(blocks=len(blocks), frames=sum(len(block.frames) for block in blocks), parse_only="yes")


def main() -> int:
    parser = argparse.ArgumentParser(description="Resolve the BACKTRACE: blocks of a server log from dbgsym debug files.")
    parser.add_argument("--server-log", required=True, help="the server log (docker logs --details output)")
    parser.add_argument("--container", help="run find, nm and addr2line in this container, as root")
    parser.add_argument("--debug-root", default="/", help="the root the dbgsym packages were extracted to (default /)")
    parser.add_argument("--main-debug", help="the debug file of the postgres executable (default: the one that defines PostgresMain)")
    parser.add_argument("--object", action="append", default=[], metavar="PATH=DEBUGFILE",
                        help="the debug file of a shared library, by the path the backtrace prints")
    parser.add_argument("--parse-only", action="store_true", help="print each frame's parts and resolve nothing")
    args = parser.parse_args()
    objects = {}
    for item in args.object:
        path, separator, debug = item.partition("=")
        if not separator or not path or not debug:
            parser.error(f"--object wants PATH=DEBUGFILE, got {item!r}")
        objects[path] = debug
    try:
        blocks = read_blocks(args.server_log)
    except OSError as error:
        print(f"bt-symbolize: cannot read {args.server_log}: {error}", file=sys.stderr)
        return 1
    if args.parse_only:
        show_parse(blocks)
        return 0
    try:
        symbolize(blocks, Tools(args.container, args.debug_root, args.main_debug, objects))
    except ToolError as error:
        print(f"bt-symbolize: {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
