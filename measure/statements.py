#!/usr/bin/env python3
"""Every statement a PostgreSQL server logged, grouped by its text and bound parameters, for R4's
statement proof. Never merged.

Usage: measure/statements.py <log> [--db <regex>] [--top <n>] [--json <out>]

The log is one server's, written with log_min_duration_statement=0 and
log_line_prefix='%m|%p|%d|%a| ' (the measurement branch's settings), with or without
log_statement=all (measure/search-base.sh sets it). Each execution is joined from its pid's lines:
a simple-protocol statement and its duration; or an extended-protocol `parse` and `bind` (each
logged with its duration) and the `execute` with its `DETAIL:  Parameters:` and its duration.
With log_statement=all the server logs the text first and a bare `duration:` after it; without,
it logs the duration and the text on one line. A statement's cost is the sum of its parse, bind
and execute durations; planning a custom plan happens in bind. --db keeps the statements of the
databases whose names match. Prints the groups by text and parameters, then by text alone, each
with its count and milliseconds, most milliseconds first; --json writes every execution in log
order.
"""

import argparse
import collections
import json
import re

ENTRY = re.compile(r"^(\d{4}-\d\d-\d\d \d\d:\d\d:\d\d\.\d{3}) UTC\|(\d+)\|([^|]*)\|([^|]*)\| (\w+):  (.*)$")
DURATION = re.compile(r"^duration: ([0-9.]+) ms(?:  (?:(parse|bind|execute) ([^:]*)|(statement)): (.*))?$", re.S)
EXECUTE = re.compile(r"^execute ([^:]*): (.*)$", re.S)
STATEMENT = re.compile(r"^statement: (.*)$", re.S)
PARAMETERS = re.compile(r"^Parameters: (.*)$", re.S)


def entries(path):
    """Each log entry, its continuation lines (a tab first) joined to it."""
    current = None
    with open(path, encoding="utf-8", errors="replace") as log:
        for line in log:
            line = line.rstrip("\n")
            match = ENTRY.match(line)
            if match:
                if current:
                    yield current
                current = list(match.groups())
            elif current is not None and line.startswith("\t"):
                current[5] += "\n" + line[1:]
        if current:
            yield current


def squash(text):
    return " ".join(text.split())


def read(path, db_pattern):
    keep = re.compile(db_pattern) if db_pattern else None
    executions = []
    pending = {}  # pid -> the execution log_statement logged, awaiting its bare duration
    last = {}  # pid -> the execution of the pid's latest LOG entry, whose DETAIL names its parameters
    prepared = {}  # pid -> {statement name: parse and bind ms of its latest preparation}

    def execution(stamp, pid, db, app, name, text, ms):
        before = prepared.get(pid, {}).pop(name, 0.0) if name is not None else 0.0
        row = {"at": stamp, "pid": pid, "db": db, "app": app, "text": squash(text), "params": "",
               "prepare_ms": before, "execute_ms": ms}
        executions.append(row)
        return row

    for stamp, pid, db, app, level, message in entries(path):
        if keep and not keep.search(db):
            continue
        if level == "DETAIL":
            params = PARAMETERS.match(message)
            if params and last.get(pid):
                last[pid]["params"] = params.group(1)
            continue
        if level != "LOG":
            continue
        last[pid] = None
        duration = DURATION.match(message)
        if duration:
            ms, step, name, simple, text = duration.groups()
            ms = float(ms)
            if step in ("parse", "bind"):
                # Its milliseconds go to the next execute of that statement name on this pid.
                prepared.setdefault(pid, collections.defaultdict(float))[name] += ms
            elif step == "execute":
                last[pid] = execution(stamp, pid, db, app, name, text, ms)
            elif simple:
                execution(stamp, pid, db, app, None, text, ms)
            elif pid in pending:
                pending.pop(pid)["execute_ms"] = ms
            continue
        execute = EXECUTE.match(message)
        statement = STATEMENT.match(message)
        if execute:
            last[pid] = pending[pid] = execution(stamp, pid, db, app, execute.group(1), execute.group(2), 0.0)
        elif statement:
            pending[pid] = execution(stamp, pid, db, app, None, statement.group(1), 0.0)
    return executions


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("log")
    parser.add_argument("--db")
    parser.add_argument("--top", type=int, default=25)
    parser.add_argument("--json")
    args = parser.parse_args()
    executions = read(args.log, args.db)
    by_both = collections.defaultdict(lambda: [0, 0.0])
    by_text = collections.defaultdict(lambda: [0, 0.0, set()])
    for row in executions:
        ms = row["prepare_ms"] + row["execute_ms"]
        both = by_both[(row["text"], row["params"])]
        both[0] += 1
        both[1] += ms
        text = by_text[row["text"]]
        text[0] += 1
        text[1] += ms
        text[2].add(row["params"])
    total = sum(row["prepare_ms"] + row["execute_ms"] for row in executions)
    print(f"executions {len(executions)}, statement ms {total:.1f}, distinct texts {len(by_text)}, "
          f"distinct text and parameter pairs {len(by_both)}")
    print("\n## by text and parameters")
    for (text, params), (count, ms) in sorted(by_both.items(), key=lambda kv: -kv[1][1])[:args.top]:
        print(f"{count}\t{ms:.1f}\t{text[:220]}\t{params[:160]}")
    print("\n## by text")
    for text, (count, ms, params) in sorted(by_text.items(), key=lambda kv: -kv[1][1])[:args.top]:
        print(f"{count}\t{ms:.1f}\t{len(params)} parameter sets\t{text[:260]}")
    if args.json:
        with open(args.json, "w") as out:
            json.dump(executions, out)


if __name__ == "__main__":
    main()
