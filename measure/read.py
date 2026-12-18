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
store package's per-version ladder), legion_store_test_template_* and legion_*_template_* (the
daemon's testdb.Template), broker_template_* (the broker's storetest).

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
TEMPLATE_DB = re.compile(r"^(dispatch_shared_v1_build_|dispatch_template_|legion_store_test_template_|legion_[a-z0-9_]*template_|broker_template_)")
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
    """Top-level and sub-test outcomes from the test log, through go tool test2json."""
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


def main():
    out, json_out = pathlib.Path(sys.argv[1]), pathlib.Path(sys.argv[2])
    shapes_out = pathlib.Path(sys.argv[sys.argv.index("--shapes") + 1]) if "--shapes" in sys.argv else None
    rows = []
    shape_rows = collections.defaultdict(lambda: collections.Counter())
    for test_log in sorted(out.glob("testlogs/**/test.log")):
        target_dir = test_log.parent
        rel = target_dir.relative_to(out / "testlogs")
        package_dir, target = str(rel.parent), rel.name
        label = f"//{package_dir}:{target}"
        logs = sorted(target_dir.glob("test.outputs/**/postgres-*.log"))
        row = {"label": label, "servers": len(logs)}
        text = test_log.read_text(encoding="utf-8", errors="replace")
        m = CLONE_LINE.search(text)
        row["storetest_clones_line"] = m.group(0) if m else None
        try:
            row["tests"] = dict(test_events(test_log, "github.com/sjawhar/envoy/" + package_dir.removeprefix("packages/envoy/")))
        except (OSError, subprocess.CalledProcessError) as err:
            row["tests"] = f"not read: {err}"
        buckets = collections.defaultdict(lambda: {"entries": 0, "statements": 0, "seconds": 0.0})
        joined = {"requested": 0, "requested_by": collections.Counter(), "unattributed": [], "by_cause": collections.Counter()}
        other = collections.Counter()
        for log in logs:
            durations, checkpoints, levels = read_server(log)
            classify(durations)
            j = join_checkpoints(durations, checkpoints)
            joined["requested"] += j["requested"]
            joined["requested_by"].update(j["requested_by"])
            joined["unattributed"] += j["unattributed"]
            joined["by_cause"].update(j["by_cause"])
            other.update(levels)
            for d in durations:
                b = buckets[d["bucket"]]
                b["entries"] += 1
                if d["phase"] in ("statement", "execute", "fastpath function call"):
                    b["statements"] += 1
                b["seconds"] += d["ms"] / 1000
                if d["phase"] in ("statement", "execute"):
                    shape_rows[label][(d["bucket"], d["db"].split("_")[0] if d["db"] else "", shape(d["text"]))] += 1
        row["buckets"] = {k: {**v, "seconds": round(v["seconds"], 3)} for k, v in sorted(buckets.items())}
        row["checkpoints"] = {
            "requested": joined["requested"],
            "requested_by": dict(joined["requested_by"]),
            "unattributed": joined["unattributed"],
            "by_cause": dict(joined["by_cause"]),
            "other_binaries_same_server": 0 if logs else None,
        }
        row["other_log_entries"] = dict(other)
        rows.append(row)
    json_out.write_text(json.dumps(rows, indent=2, default=str) + "\n")
    if shapes_out:
        with open(shapes_out, "w") as f:
            for label, counter in shape_rows.items():
                for (bucket, db, s), n in counter.most_common():
                    f.write(f"{label}\t{bucket}\t{db}\t{n}\t{s}\n")
    for r in rows:
        print(r["label"], r["servers"], json.dumps(r["buckets"]), json.dumps(r["checkpoints"], default=str))


if __name__ == "__main__":
    main()
