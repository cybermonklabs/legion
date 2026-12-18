#!/usr/bin/env python3
"""One reading of measure/run.sh's output: for each test target, what its database work cost, read
from the PostgreSQL log of each server the target started and from its test log. Never merged.

Usage: measure/read.py <out dir> <json out> [--shapes <file>]

The servers log under log_line_prefix '%m|%p|%d|%a| ' with log_min_duration_statement=0 and
log_checkpoints=on (bazel/postgres/defs.bzl on this branch). Each logged statement, each phase of
an extended-protocol statement included, lands in exactly one bucket:

  clone      CREATE DATABASE ... TEMPLATE ...                 (count, seconds)
  create     CREATE DATABASE with no TEMPLATE clause           (count, seconds)
  drop       DROP DATABASE                                      (count, seconds)
  migration  a statement in a template database up to the last write of the migration runner's
             version table there (schema_migrations, Dispatch's pgmigrate; schema_version, the
             daemon's store)
  seed       a statement in a template database after that write, or in one with no such write
  admin      any other statement in the server's postgres database (JIT off, allow_connections,
             renames, advisory locks, the template hold, catalog reads)
  test       any other statement: the test's own work in its own database

A template database is one whose name a helper gives its templates: dispatch_shared_v1_build_*
(storetest's server template build), dispatch_template_* (storetest's binary templates, and the
store package's per-version ladder), dispatch_scratch_template_* (the daemon's scratch Dispatch,
migrated by its boot), legion_*_template_* (the daemon's testdb.Template, testpg.Main's prefix and
"_template"), broker_template_* (the broker's storetest).

A checkpoint the log names as requested (its flags hold neither time, wal, shutdown nor
end-of-recovery) is joined to each CREATE DATABASE, DROP DATABASE or CHECKPOINT whose execution
window, its log time less its duration, covers the checkpoint's start; one checkpoint that several
requests share counts once. A requested checkpoint no statement covers is unattributed. Timed,
WAL-size, shutdown and end-of-recovery checkpoints are counted by cause.
"""
import collections
import json
import pathlib
import re
import subprocess
import sys
from datetime import datetime, timedelta

ENTRY = re.compile(
    r"^(\d{4}-\d\d-\d\d \d\d:\d\d:\d\d\.\d{3}) (\w+)\|(\d+)\|([^|]*)\|([^|]*)\| "
    r"(LOG|ERROR|WARNING|FATAL|PANIC|DETAIL|HINT|CONTEXT|STATEMENT|NOTICE|INFO|DEBUG\d?):  (.*)$"
)
DURATION = re.compile(r"^duration: (\d+(?:\.\d+)?) ms(?:  (statement|execute|parse|bind|fastpath function call)(?: ([^:]*))?: ?(.*))?$", re.S)
CHECKPOINT_START = re.compile(r"^checkpoint starting: (.*)$")
TEMPLATE_DB = re.compile(r"^(dispatch_shared_v1_build_|dispatch_template_|dispatch_scratch_template_|legion_[a-z0-9_]*_template_|broker_template_)")
CLONE = re.compile(r"^\s*create\s+database\b.*\btemplate\b", re.I | re.S)
CREATE = re.compile(r"^\s*create\s+database\b", re.I | re.S)
DROP = re.compile(r"^\s*drop\s+database\b", re.I | re.S)
CHECKPOINT_STMT = re.compile(r"^\s*checkpoint\b", re.I)
VERSION_WRITE = re.compile(r"\b(insert\s+into|update|delete\s+from)\s+(schema_migrations|schema_version)\b", re.I)
UNREQUESTED = {"time", "wal", "shutdown", "end-of-recovery"}
CLONE_LINE = re.compile(r"storetest clones: n=(\d+) wait_s=([\d.]+) wait_max_s=([\d.]+) create_s=([\d.]+) create_max_s=([\d.]+) open_s=([\d.]+) in_progress_s=([\d.]+) tests_s=([\d.]+)")


def parse_time(stamp):
    return datetime.strptime(stamp, "%Y-%m-%d %H:%M:%S.%f")


def entries(path):
    """Each prefixed entry of one server log, with its continuation lines joined."""
    current = None
    preamble = 0
    with open(path, encoding="utf-8", errors="replace") as f:
        for line in f:
            line = line.rstrip("\n")
            m = ENTRY.match(line)
            if m:
                if current:
                    yield current
                current = {
                    "time": parse_time(m.group(1)),
                    "pid": int(m.group(3)),
                    "db": m.group(4),
                    "app": m.group(5),
                    "level": m.group(6),
                    "message": m.group(7),
                }
            elif current is None:
                preamble += 1
            else:
                current["message"] += "\n" + line
    if current:
        yield current


def statement_text(phase, rest):
    return rest if phase else ""


def read_server(path):
    durations = []
    checkpoints = []
    other_levels = collections.Counter()
    for e in entries(path):
        msg = e["message"]
        if e["level"] == "LOG":
            d = DURATION.match(msg)
            if d:
                durations.append({
                    "time": e["time"], "pid": e["pid"], "db": e["db"], "app": e["app"],
                    "ms": float(d.group(1)), "phase": d.group(2) or "", "text": d.group(4) or "",
                })
                continue
            c = CHECKPOINT_START.match(msg)
            if c:
                checkpoints.append({"time": e["time"], "flags": c.group(1).split()})
                continue
            other_levels["LOG other"] += 1
        else:
            other_levels[e["level"]] += 1
    return durations, checkpoints, other_levels


def classify(durations):
    """The bucket of each duration entry, by the rules in the module's docstring."""
    last_version_write = {}
    for i, d in enumerate(durations):
        if TEMPLATE_DB.match(d["db"]) and VERSION_WRITE.search(d["text"]):
            last_version_write[d["db"]] = i
    # A parse or bind phase carries its statement's text; the bucket follows the text.
    for i, d in enumerate(durations):
        text = d["text"]
        if CLONE.match(text):
            d["bucket"] = "clone"
        elif CREATE.match(text):
            d["bucket"] = "create"
        elif DROP.match(text):
            d["bucket"] = "drop"
        elif TEMPLATE_DB.match(d["db"]):
            d["bucket"] = "migration" if i <= last_version_write.get(d["db"], -1) else "seed"
        elif d["db"] == "postgres":
            d["bucket"] = "admin"
        else:
            d["bucket"] = "test"


def join_checkpoints(durations, checkpoints):
    requesters = [d for d in durations if d["bucket"] in ("clone", "create", "drop") or CHECKPOINT_STMT.match(d["text"])]
    windows = [(d["time"] - timedelta(milliseconds=d["ms"]) - timedelta(milliseconds=1), d["time"] + timedelta(milliseconds=1), d) for d in requesters]
    result = {"requested": 0, "requested_by": collections.Counter(), "unattributed": [], "by_cause": collections.Counter()}
    for c in checkpoints:
        flags = set(c["flags"])
        cause = flags & UNREQUESTED
        if cause:
            result["by_cause"][",".join(sorted(cause))] += 1
            continue
        covering = [d for start, end, d in windows if start <= c["time"] <= end]
        if not covering:
            result["unattributed"].append({"time": c["time"].isoformat(), "flags": c["flags"]})
            continue
        result["requested"] += 1
        for d in covering:
            d.setdefault("checkpoints", 0)
            d["checkpoints"] += 1
        kinds = sorted({d["bucket"] if d["bucket"] != "test" else "checkpoint" for d in covering})
        result["requested_by"]["+".join(kinds)] += 1
    return result


def test_events(test_log, package):
    """Top-level and sub-test outcomes from the test log, through go tool test2json (package only
    labels the events)."""
    with open(test_log, "rb") as f:
        out = subprocess.run(["go", "tool", "test2json", "-p", package], stdin=f, capture_output=True, check=True).stdout
    counts = collections.Counter()
    for line in out.splitlines():
        try:
            e = json.loads(line)
        except ValueError:
            continue
        if e.get("Test") and e.get("Action") in ("pass", "fail", "skip"):
            counts[("sub" if "/" in e["Test"] else "top") + "_" + e["Action"]] += 1
    return counts


def shape(text):
    s = re.sub(r"\s+", " ", text).strip()
    s = re.sub(r"\b[a-z_]+_[0-9a-f]{8,}\b", "<name>", s)
    s = re.sub(r"\$\d+", "$n", s)
    s = re.sub(r"'[^']*'", "'…'", s)
    s = re.sub(r"\b\d+\b", "N", s)
    return s[:200]


def new_row(label):
    return {
        "label": label,
        "servers": [],
        "buckets": collections.defaultdict(lambda: {"entries": 0, "statements": 0, "seconds": 0.0}),
        "checkpoints": {"requested": 0, "requested_by": collections.Counter(), "by_cause": collections.Counter(),
                        "unattributed": [], "other_binaries_same_server": 0},
        "span": None,
    }


def add_durations(row, durations, shape_rows):
    for d in durations:
        b = row["buckets"][d["bucket"]]
        b["entries"] += 1
        if d["phase"] in ("statement", "execute", "fastpath function call"):
            b["statements"] += 1
        b["seconds"] += d["ms"] / 1000
        if d["phase"] in ("statement", "execute"):
            shape_rows[row["label"]][(d["bucket"], d["db"].split("_")[0] if d["db"] else "", shape(d["text"]))] += 1
        start = d["time"] - timedelta(milliseconds=d["ms"])
        span = row["span"]
        row["span"] = (min(span[0], start), max(span[1], d["time"])) if span else (start, d["time"])


def own_server(row, log, shape_rows):
    """A target's own server: every entry is that target's binary."""
    durations, checkpoints, levels = read_server(log)
    classify(durations)
    j = join_checkpoints(durations, checkpoints)
    c = row["checkpoints"]
    c["requested"] += j["requested"]
    c["requested_by"].update(j["requested_by"])
    c["by_cause"].update(j["by_cause"])
    c["unattributed"] += j["unattributed"]
    row["servers"].append({"log": log.name, "kind": "own", "other_log_entries": dict(levels)})
    add_durations(row, durations, shape_rows)


def shared_server(rows, log, shape_rows, unattributed):
    """The Job's shared server: each entry is the binary its application_name names (the label's
    last 63 bytes); an entry whose name names no target is unattributed. A requested checkpoint is
    each covering binary's; for every other binary it is one another binary requested where it
    falls within that binary's span."""
    durations, checkpoints, levels = read_server(log)
    classify(durations)
    by_tail = {row["label"][-63:]: row for row in rows.values()}
    for d in durations:
        d["row"] = by_tail.get(d["app"])
    j = join_checkpoints(durations, checkpoints)
    for row in rows.values():
        row["servers"].append({"log": log.name, "kind": "shared"})
    for d in durations:
        if d["row"] is None:
            unattributed[(d["app"], d["db"].split("_")[0] if d["db"] else "", d["bucket"], shape(d["text"]))] += 1
    for row in {id(d["row"]): d["row"] for d in durations if d["row"]}.values():
        add_durations(row, [d for d in durations if d["row"] is row], shape_rows)
    requested = []
    for cp in checkpoints:
        if set(cp["flags"]) & UNREQUESTED:
            continue
        covering = [d for d in durations if d.get("checkpoints") and
                    d["time"] - timedelta(milliseconds=d["ms"] + 1) <= cp["time"] <= d["time"] + timedelta(milliseconds=1)]
        requested.append((cp, {id(d["row"]): d["row"] for d in covering if d["row"]}))
    for row in rows.values():
        if not row["span"]:
            continue
        for cp, owners in requested:
            if id(row) in owners:
                row["checkpoints"]["requested"] += 1
            elif row["span"][0] <= cp["time"] <= row["span"][1]:
                row["checkpoints"]["other_binaries_same_server"] += 1
    return {"log": log.name, "requested": j["requested"], "by_cause": dict(j["by_cause"]),
            "unattributed_checkpoints": j["unattributed"], "other_log_entries": dict(levels)}


def main():
    out, json_out = pathlib.Path(sys.argv[1]), pathlib.Path(sys.argv[2])
    shapes_out = pathlib.Path(sys.argv[sys.argv.index("--shapes") + 1]) if "--shapes" in sys.argv else None
    rows = {}
    shape_rows = collections.defaultdict(collections.Counter)
    for test_log in sorted(out.glob("testlogs/**/test.log")):
        target_dir = test_log.parent
        rel = target_dir.relative_to(out / "testlogs")
        label = f"//{rel.parent}:{rel.name}"
        row = rows[label] = new_row(label)
        text = test_log.read_text(encoding="utf-8", errors="replace")
        m = CLONE_LINE.search(text)
        row["storetest_clones_line"] = m.group(0) if m else None
        try:
            row["tests"] = dict(test_events(test_log, str(rel.parent)))
        except (OSError, subprocess.CalledProcessError) as err:
            row["tests"] = f"not read: {err}"
        for log in sorted(target_dir.glob("test.outputs/**/postgres-*.log")):
            own_server(row, log, shape_rows)
    unattributed = collections.Counter()
    shared = [shared_server(rows, log, shape_rows, unattributed) for log in sorted(out.glob("shared-server/*"))]
    result = {"targets": [], "shared_servers": shared,
              "unattributed_shared_statements": [list(k) + [n] for k, n in unattributed.most_common()]}
    for row in rows.values():
        row["buckets"] = {k: {**v, "seconds": round(v["seconds"], 3)} for k, v in sorted(row["buckets"].items())}
        row["checkpoints"]["requested_by"] = dict(row["checkpoints"]["requested_by"])
        row["checkpoints"]["by_cause"] = dict(row["checkpoints"]["by_cause"])
        row["span"] = [t.isoformat() for t in row["span"]] if row["span"] else None
        result["targets"].append(row)
    json_out.write_text(json.dumps(result, indent=2, default=str) + "\n")
    if shapes_out:
        with open(shapes_out, "w") as f:
            for label, counter in shape_rows.items():
                for (bucket, db, s), n in counter.most_common():
                    f.write(f"{label}\t{bucket}\t{db}\t{n}\t{s}\n")
    for r in result["targets"]:
        print(r["label"], json.dumps(r["buckets"]), json.dumps(r["checkpoints"], default=str))
    print("unattributed shared statements:", sum(k[-1] for k in result["unattributed_shared_statements"]))


if __name__ == "__main__":
    main()
