#!/usr/bin/env python3
"""The assertions of the INFRA-7577 diagnostics smoke job (T1d). Each failed one exits 1 and says which.

Usage: smoke-check.py scan <dir>
       smoke-check.py backtrace <dir> <container>

scan       the scanner's answers for the two captures smoke-abort.sh made:
             pg-before.log is not empty, holds server lines, and its job line is `clean`;
             pg-after.log has a job line `hit`, signature `other`, signal=1 and panics=0.
backtrace  what diag-end.sh printed after the abort, against what it recorded:
             1. the division error's BACKTRACE: block (pg.symbolized.txt): every frame of the postgres
                executable resolves to a function, a file and a line, and the first frames are
                `int4div` in utils/adt/int.c and its callers in the executor;
             2. the absolute address of each such frame resolves through the core of that process
                (`info line *<address>`) to the same file and line;
             3. the core's `bt` (gdb-core.<pid>.txt) is the idle backend's stack: PostgresMain and its
                callees, each with a file and a line (or the library it is in), and `info sharedlibrary`
                lists the mapped objects.
"""
from __future__ import annotations

import bisect
import json
import os
import re
import subprocess
import sys

KEYVALUE = re.compile(r'(\w+)=("(?:[^"\\]|\\.)*"|\S*)')
ROW = re.compile(r"^(\S+)\s+(\d+)\s+0x([0-9a-fA-F]+)\b")  # a line of objdump --dwarf=decodedline
INT4DIV = re.compile(r"^int4div(\.[a-z]+(\.\d+)?)?$")  # the compiler may name the cold part int4div.cold
FRAME = re.compile(r"^#(?P<index>\d+)\s+(?:0x[0-9a-fA-F]+ in )?(?P<function>[^\s(]+) \(.*?\)(?: at (?P<file>\S+?):(?P<line>\d+)| from (?P<library>\S+))?$")
INFO_LINE = re.compile(r'Line (?P<line>\d+) of "(?P<file>[^"]+)"')
IDLE = re.compile(r"^(epoll_wait|epoll_pwait|__GI_epoll_wait|recv|__libc_recv|__GI___libc_recv|poll|WaitEventSetWait|WaitEventSetWaitBlock|ReadCommand|SocketBackend|secure_read|pq_getbyte)$")


def fail(message: str) -> None:
    print(f"smoke-check: FAILED: {message}", file=sys.stderr)
    sys.exit(1)


def ok(message: str) -> None:
    print(f"smoke-check: ok: {message}")


def fields(line: str) -> dict[str, str]:
    return {key: json.loads(value) if value.startswith('"') else value for key, value in KEYVALUE.findall(line)}


def read(path: str) -> str:
    try:
        with open(path, encoding="utf-8", errors="replace") as handle:
            return handle.read()
    except OSError as error:
        fail(f"cannot read {path}: {error}")
        raise


def scanner_lines(path: str) -> tuple[list[dict[str, str]], dict[str, str]]:
    lines = [fields(line) for line in read(path).splitlines() if line.startswith("pg-log-scan: ")]
    jobs = [line for line in lines if line.get("server") == "job"]
    if len(jobs) != 1:
        fail(f"{path} has {len(jobs)} job lines, want 1")
    return [line for line in lines if line.get("server") != "job"], jobs[0]


def check_scan(directory: str) -> None:
    before = read(os.path.join(directory, "pg-before.log"))
    if not before.strip():
        fail("pg-before.log is empty")
    if "database system is ready to accept connections" not in before:
        fail("pg-before.log does not hold the server's start-up lines")
    servers, job = scanner_lines(os.path.join(directory, "pg-before.scan.txt"))
    if not servers:
        fail("the scanner printed no server line for pg-before.log")
    if job.get("verdict") != "clean":
        fail(f"pg-before.log is {job.get('verdict')} (signature {job.get('signature')}), want clean")
    ok(f"pg-before.log: {len(before.splitlines())} lines, {len(servers)} server line(s), job verdict clean")
    servers, job = scanner_lines(os.path.join(directory, "pg-after.scan.txt"))
    want = {"verdict": "hit", "signature": "other", "signal": "1", "panics": "0"}
    got = {key: job.get(key) for key in want}
    if not servers or got != want:
        fail(f"pg-after.log: the scanner says {got} with {len(servers)} server line(s), want {want}")
    ok("pg-after.log: hit, signature other, signal=1 panics=0")


def docker(container: str, *argv: str) -> str:
    done = subprocess.run(["docker", "exec", "-u", "root", container, *argv], capture_output=True, text=True, check=False)
    if done.returncode != 0:
        fail(f"docker exec {' '.join(argv[:3])} failed with {done.returncode}: {done.stderr.strip()[:400]}")
    return done.stdout


def division_frames(directory: str, pid: str) -> dict[int, list[dict[str, str]]]:
    rows = [fields(line) for line in read(os.path.join(directory, "pg.symbolized.txt")).splitlines() if line.startswith("bt-symbolize: ")]
    headers = [row for row in rows if "log_line" in row and "division by zero" in row.get("message", "") and row.get("pid") == pid]
    if not headers:
        fail(f"pg.symbolized.txt has no BACKTRACE: block of the division error of backend {pid}")
    block = headers[0]["block"]
    frames: dict[int, list[dict[str, str]]] = {}
    for row in rows:
        if row.get("block") == block and "frame" in row:
            frames.setdefault(int(row["frame"]), []).append(row)
    if sorted(frames) != list(range(len(frames))) or not frames:
        fail(f"block {block} has frames {sorted(frames)}, want 0..n with no gap")
    return frames


def check_error_backtrace(frames: dict[int, list[dict[str, str]]]) -> list[dict[str, str]]:
    """Assert the error-time backtrace resolves; return the first row of each resolved frame of the executable."""
    resolved = []
    bad = []
    for index, rows in sorted(frames.items()):
        row = rows[0]
        if row["object"] != "postgres":
            continue
        if row["function"] == "_start" or row["at"].startswith("_start+"):
            continue  # the C runtime's entry point: crt1.o carries no line table
        if row["function"] == "??" or row["file"] == "??" or row["line"] == "0":
            bad.append(f"#{index} {row['function']} {row['file']}:{row['line']} {row.get('reason', '')}")
        else:
            resolved.append(row)
    if bad:
        fail("frames of the postgres executable that did not resolve:\n  " + "\n  ".join(bad))
    first = frames[0]
    if not any(INT4DIV.match(row["function"]) and row["file"].endswith("utils/adt/int.c") for row in first):
        fail("frame 0 is not int4div in utils/adt/int.c: " + "; ".join(f"{row['function']} {row['file']}:{row['line']}" for row in first))
    executor = [index for index in range(1, min(4, len(frames))) if any(row["file"].endswith("executor/execExprInterp.c") for row in frames[index])]
    if not executor:
        fail("none of frames 1 to 3 is in executor/execExprInterp.c")
    for index in range(min(4, len(frames))):
        row = frames[index][0]
        print(f"smoke-check:   #{index} {row['function']} {row['file']}:{row['line']} ({row['at']} in {row['object']})")
    outside = sorted({rows[0]["object"] for rows in frames.values() if rows[0]["object"] not in ("postgres", "-")})
    ok(f"the division error's BACKTRACE: block has {len(frames)} frames, {len(resolved)} in the postgres executable resolved offline; "
       f"int4div in utils/adt/int.c, then the executor at frame {executor[0]}; outside the dbgsym package: {', '.join(outside) or 'none'}")
    return resolved


def executable_debug_file(directory: str) -> str:
    """The debug file diag-container.sh install matched to the image's postgres."""
    match = re.search(r"^diag-debug: object=/usr/lib/postgresql/\d+/bin/postgres .*\bdebug=(\S+)", read(os.path.join(directory, "diag-debug.txt")), re.M)
    if not match:
        fail("diag-debug.txt names no debug file for the postgres executable")
    return match[1]


def line_table_rows(container: str, debug: str, addresses: list[int]) -> dict[int, set[tuple[str, int]]]:
    """The line-table rows (file name, line) at the greatest row address at or below each address.

    addr2line and gdb can choose different rows when the table holds two at one address (a statement
    row of one line and a not-a-statement row of the next); either one is then a right answer."""
    by_address: dict[int, set[tuple[str, int]]] = {}
    for line in docker(container, "objdump", "--dwarf=decodedline", debug).splitlines():
        match = ROW.match(line)
        if match:
            by_address.setdefault(int(match[3], 16), set()).add((match[1], int(match[2])))
    known = sorted(by_address)
    found: dict[int, set[tuple[str, int]]] = {}
    for address in addresses:
        at = bisect.bisect_right(known, address)
        found[address] = by_address[known[at - 1]] if at else set()
    return found


def check_core_lines(directory: str, container: str, pid: str, resolved: list[dict[str, str]]) -> None:
    pgdata = docker(container, "printenv", "PGDATA").strip()
    core = f"{pgdata}/core.{pid}"
    present = docker(container, "sh", "-c", 'ls -l "$1"/core.* 2>&1 || true', "_", pgdata)
    if f"core.{pid}" not in present:
        fail(f"no core of backend {pid} in {pgdata}: {present.strip()}")
    script = os.path.join(os.path.dirname(os.path.abspath(__file__)), "diag-container.sh")
    copied = subprocess.run(["docker", "cp", script, f"{container}:/tmp/infra-7577-diag-container.sh"], capture_output=True, text=True, check=False)
    if copied.returncode != 0:
        fail(f"docker cp of diag-container.sh failed: {copied.stderr.strip()[:300]}")
    addresses = [row["call"] for row in resolved]
    text = docker(container, "bash", "/tmp/infra-7577-diag-container.sh", "lines", core, *addresses)
    answers: dict[str, str] = {}
    current = None
    for line in text.splitlines():
        if line.startswith("diag-line: "):
            current = line.removeprefix("diag-line: ").strip()
            answers[current] = ""
        elif current:
            answers[current] += line + "\n"
    mismatches = []
    differing = []
    for row in resolved:
        gdb = INFO_LINE.search(answers.get(row["call"], ""))
        if not gdb:
            mismatches.append(f"{row['call']} ({row['function']}): gdb says {answers.get(row['call'], '').strip()!r}")
        elif os.path.basename(gdb["file"]) != os.path.basename(row["file"]) or gdb["line"] != row["line"]:
            differing.append((row, gdb))
    accepted = 0
    if differing:
        table = line_table_rows(container, executable_debug_file(directory), [int(row["lookup"], 16) for row, _ in differing])
        for row, gdb in differing:
            rows = table[int(row["lookup"], 16)]
            ours = (os.path.basename(row["file"]), int(row["line"]))
            theirs = (os.path.basename(gdb["file"]), int(gdb["line"]))
            if ours in rows and theirs in rows:
                accepted += 1
                print(f"smoke-check:   {row['call']} ({row['function']}): addr2line says {ours[0]}:{ours[1]}, gdb says {theirs[0]}:{theirs[1]}; "
                      f"the line table has both rows at that address: {sorted(rows)}")
            else:
                mismatches.append(f"{row['call']} ({row['function']}): addr2line {ours[0]}:{ours[1]}, gdb {theirs[0]}:{theirs[1]}; the line table rows there: {sorted(rows)}")
    if mismatches:
        fail("addresses that gdb resolves to another line than the dbgsym package:\n  " + "\n  ".join(mismatches))
    ok(f"{len(resolved)} absolute addresses of the error-time backtrace resolve through {core} to the same file and line"
       + (f" ({accepted} of them to the other of two rows of one address)" if accepted else ""))


def check_core_report(directory: str, pid: str) -> None:
    report = read(os.path.join(directory, f"gdb-core.{pid}.txt"))
    sections: dict[str, str] = {}
    current = None
    for line in report.splitlines():
        if line.startswith("diag-core: "):
            current = line.removeprefix("diag-core: ").strip()
            sections[current] = ""
        elif current:
            sections[current] += line + "\n"
    for name in ("bt full", "info sharedlibrary", "p *TopTransactionResourceOwner", "p *CurrentResourceOwner"):
        if name not in sections:
            fail(f"gdb-core.{pid}.txt has no section {name!r}")
    frames = []
    for line in sections["bt full"].splitlines():
        if line.startswith("#"):
            match = FRAME.match(line)
            if not match:
                fail(f"a bt frame that this check cannot read: {line[:200]}")
            frames.append(match)
    if not frames:
        fail("the core's bt has no frame")
    unresolved = [m[0][:160] for m in frames if not m["file"] and not m["library"]]
    if unresolved:
        fail("bt frames with neither a file and a line nor a library:\n  " + "\n  ".join(unresolved))
    main = [m for m in frames if m["function"] == "PostgresMain"]
    if not main or not main[0]["file"]:
        fail("the core's bt has no PostgresMain frame with a file and a line")
    if not any(IDLE.match(m["function"]) for m in frames[: frames.index(main[0])]):
        fail("below PostgresMain the core's bt has no wait for the next message (" + ", ".join(m["function"] for m in frames[: frames.index(main[0])]) + ")")
    ok(f"the core's bt is the idle backend's stack: {len(frames)} frames, PostgresMain at {main[0]['file']}:{main[0]['line']}, "
       f"callees {', '.join(m['function'] for m in frames[: frames.index(main[0])])}")
    libraries = re.findall(r"(/\S+\.so\S*)\s*$", sections["info sharedlibrary"], re.M)
    if not any(os.path.basename(path).startswith("libc.so") for path in libraries):
        fail("info sharedlibrary does not list libc.so")
    sampled = read(os.path.join(directory, "pg-modules.txt")) if os.path.exists(os.path.join(directory, "pg-modules.txt")) else ""
    missing = [path for path in libraries if path not in sampled]
    ok(f"info sharedlibrary lists {len(libraries)} objects; {len(libraries) - len(missing)} of them are in the loaded-module sample"
       + (f" (not in it: {', '.join(missing)})" if missing else ""))
    for name in ("p *TopTransactionResourceOwner", "p *CurrentResourceOwner"):
        text = sections[name].strip()
        if "No symbol" in text:
            fail(f"gdb does not know the symbol of {name}: {text[:200]}")
        ok(f"{name}: {text.splitlines()[0][:120] if text else '(no output)'}")


def main() -> None:
    args = sys.argv[1:]
    if len(args) == 2 and args[0] == "scan":
        check_scan(args[1])
    elif len(args) == 3 and args[0] == "backtrace":
        directory, container = args[1], args[2]
        pid = read(os.path.join(directory, "backend-pid")).strip()
        resolved = check_error_backtrace(division_frames(directory, pid))
        check_core_lines(directory, container, pid, resolved)
        check_core_report(directory, pid)
    else:
        print(__doc__, file=sys.stderr)
        sys.exit(2)


if __name__ == "__main__":
    main()
