#!/usr/bin/env python3
"""One reading of measure/run.sh's output: for each test target, what its database work cost, read
from the PostgreSQL log of each server the target used and from its test log. Never merged.

Usage: measure/read.py <out dir> <json out> [--shapes <file>]

The servers log under log_line_prefix '%m|%p|%d|%a| ' with log_min_duration_statement=0 and
log_checkpoints=on. Each logged statement, each phase of an extended-protocol statement included,
lands in exactly one bucket:

  clone      CREATE DATABASE ... TEMPLATE ...
  create     CREATE DATABASE with no TEMPLATE clause
  drop       DROP DATABASE
  migration  every statement in a schema template's build (dispatch_shared_v1_build_*,
             dispatch_scratch_template_*, legion_*_template_*, broker_template_*: their helpers
             migrate and set the template's form, and write no rows); and in a binary template
             (dispatch_template_*) the statements up to the last write of the migration runner's
             version table there (schema_migrations), with the later statements of the session
             that made that write (the runner's own unlock and reset)
  seed       any other statement in a binary template: a Fill or Build writes through connections
             of its own
  admin      any other statement in the server's postgres database
  test       any other statement: the test's own work in its own database

A template database is one whose name a shared helper gives the databases it builds templates and
seeds in: dispatch_shared_v1_build_* (storetest's server template), dispatch_template_*
(storetest's binary templates, and the store package's per-version ladder),
dispatch_scratch_template_* (the daemon's scratch Dispatch, migrated by its boot),
legion_*_template_* (the daemon's testdb.Template: testpg.Main's prefix and "_template"),
broker_template_* (the broker's storetest).

A target's own server (test.outputs/postgres-<port>.log) serves its binary alone. On the Job's
shared server (shared-server/*), an entry is the binary its application_name names: PGAPPNAME, the
target's label (its last 63 bytes); psql's entries are the Job's own (the image's start, the
runner's read-back, this branch's log copy); any other name is unattributed.

A statement that fails logs its error and no duration. Under log_statement=all its start is logged
too, so its seconds are the error's time less the start's on the same backend; without a logged
start it is counted and not timed. A failed statement lands in the bucket its text names.

storetest_made counts the databases named dispatch_test_* that a CREATE DATABASE made (a clone or
a copy of template1), the names Dispatch's storetest gives each test's database, for the
cross-check with its "storetest clones" line.

read_only counts each test database a binary cloned from a template (the clone's execute phase) and,
of those, the ones in which no statement of the test's own work (test or ambiguous) was a write: an
INSERT, UPDATE, DELETE, MERGE, COPY, DDL, GRANT, REVOKE, LOCK, CALL, DO, a maintenance statement,
a SELECT ... FOR UPDATE or SHARE, nextval or setval, failed ones included. Seed statements are the
fill, not the test's writes. A write through a function a plain SELECT calls is not seen, so the
count is an upper bound of the tests that only read. Their clone, drop and seed seconds are summed.

A checkpoint whose logged cause holds neither time, wal, shutdown nor end-of-recovery is requested.
It is joined to each CREATE DATABASE, DROP DATABASE or CHECKPOINT whose execution window, its log
time less its duration with 1 ms of slack each side, covers the checkpoint's start; a checkpoint
that several requests share counts once for each binary among them. On the shared server, a
binary's checkpoints requested by others are the requested checkpoints within its span (its first
statement's start to its last statement's end) that none of its own statements covers. Requested
checkpoints no statement covers are listed as unattributed.

The log is read twice, entry by entry, so memory holds aggregates and the requesting statements
alone.
"""
import bisect
import collections
import json
import pathlib
import re
import subprocess
import sys
from datetime import datetime, timedelta

ENTRY = re.compile(
    r"^(\d{4}-\d\d-\d\d \d\d:\d\d:\d\d\.\d{3}) \w+\|(\d+)\|([^|]*)\|([^|]*)\| "
    r"(LOG|ERROR|WARNING|FATAL|PANIC|DETAIL|HINT|CONTEXT|STATEMENT|NOTICE|INFO|DEBUG\d?):  "
)
DURATION = re.compile(r"duration: (\d+(?:\.\d+)?) ms(?:  (statement|execute|parse|bind|fastpath function call)[^:]*: ?)?", re.S)
CHECKPOINT_START = "checkpoint starting: "
START = re.compile(r"(statement|execute)[^:]*: ", re.S)
TEMPLATE_DB = re.compile(r"^(dispatch_shared_v1_build_|dispatch_template_|dispatch_scratch_template_|legion_[a-z0-9_]*_template_|broker_template_)")
SCHEMA_DB = re.compile(r"^(dispatch_shared_v1_build_|dispatch_scratch_template_|legion_[a-z0-9_]*_template_|broker_template_)")
CLONE = re.compile(r"\s*create\s+database\b.*\btemplate\b", re.I | re.S)
CLONE_NAMES = re.compile(r"\s*create\s+database\s+\"?([A-Za-z0-9_]+)\"?.*?\btemplate\s*=?\s*\"?([A-Za-z0-9_]+)", re.I | re.S)
CREATE = re.compile(r"\s*create\s+database\b", re.I)
DROP = re.compile(r"\s*drop\s+database\b", re.I)
CHECKPOINT_STMT = re.compile(r"\s*checkpoint\b", re.I)
DROP_NAME = re.compile(r'\s*drop\s+database\s+(?:if\s+exists\s+)?"?([A-Za-z0-9_]+)', re.I)
WRITE = re.compile(r"\s*(?:with\b.*?\b(?:insert|update|delete|merge)\b|insert|update|delete|merge|copy|create|alter|drop"
                   r"|truncate|grant|revoke|comment\s+on|refresh|reindex|vacuum|analyze|cluster|lock|call|do\b"
                   r"|select\b.*\bfor\s+(?:update|no\s+key\s+update|share|key\s+share)\b|select\s+(?:nextval|setval)\b)", re.I | re.S)
VERSION_WRITE = re.compile(r'\b(insert\s+into|update|delete\s+from)\s+(?:"?public"?\.)?"?(schema_migrations|schema_version)\b', re.I)
UNREQUESTED = {"time", "wal", "shutdown", "end-of-recovery"}
CLONE_LINE = re.compile(r"storetest clones: n=(\d+) wait_s=([\d.]+) wait_max_s=([\d.]+) create_s=([\d.]+) create_max_s=([\d.]+) open_s=([\d.]+) in_progress_s=([\d.]+) tests_s=([\d.]+)")
JOB = "<the Job: psql>"
STATEMENT_PHASES = ("statement", "execute", "fastpath function call")


def parse_time(stamp):
    return datetime.strptime(stamp, "%Y-%m-%d %H:%M:%S.%f")


def entries(path):
    """(time, pid, db, app, level, message) of each prefixed entry, continuation lines joined. A
    .json log is a jsonlog (the ompsessions servers' own log), one record a line; an ERROR record's
    statement field becomes the STATEMENT entry a text log writes after it."""
    if path.suffix == ".json":
        yield from json_entries(path)
        return
    current = None
    with open(path, encoding="utf-8", errors="replace") as f:
        for line in f:
            m = ENTRY.match(line)
            if m:
                if current:
                    yield current
                current = [m.group(1), m.group(2), m.group(3), m.group(4), m.group(5), line[m.end():].rstrip("\n")]
            elif current is not None:
                current[5] += "\n" + line.rstrip("\n")
    if current:
        yield current


def json_entries(path):
    with open(path, encoding="utf-8", errors="replace") as f:
        for line in f:
            try:
                r = json.loads(line)
            except ValueError:
                continue
            head = [r.get("timestamp", "")[:23], str(r.get("pid", "")), r.get("dbname") or "", r.get("application_name") or ""]
            yield head + [r.get("error_severity", "LOG"), r.get("message", "")]
            if r.get("error_severity") == "ERROR" and r.get("statement"):
                yield head + ["STATEMENT", r["statement"]]


def durations(path):
    """The entries read.py counts, in log order:
    ("duration", stamp, db, app, ms, phase, text, pid): a completed statement or phase; under
      log_statement=all its text is the one logged at its start on the same backend;
    ("failed", stamp, db, app, seconds or None, text, pid): a statement that ended in an ERROR, its
      seconds from the start logged on the same backend, or None where no start was logged, its text
      from that start or from the error's STATEMENT entry;
    ("checkpoint", stamp, flags); ("other", level)."""
    pending = {}  # pid -> (stamp, text, phase) of a statement logged at its start
    failing = {}  # pid -> the failed entry waiting for its STATEMENT text

    def finish(pid):
        entry = failing.pop(pid, None)
        return [tuple(entry)] if entry else []

    for stamp, pid, db, app, level, msg in entries(path):
        if level == "STATEMENT":
            entry = failing.pop(pid, None)
            if entry:
                if not entry[5]:
                    entry[5] = msg
                yield tuple(entry)
            continue
        if level in ("DETAIL", "HINT", "CONTEXT"):
            yield ("other", level)
            continue
        yield from finish(pid)
        if level == "ERROR":
            started = pending.pop(pid, None)
            seconds = (parse_time(stamp) - parse_time(started[0])).total_seconds() if started else None
            failing[pid] = ["failed", stamp, db, app, seconds, started[1] if started else "", pid]
            yield ("other", level)
            continue
        if level != "LOG":
            yield ("other", level)
            continue
        if msg.startswith("duration: "):
            d = DURATION.match(msg)
            phase, text = d.group(2) or "", msg[d.end():]
            if not phase:
                started = pending.pop(pid, None)
                phase, text = (started[2], started[1]) if started else ("", "")
            yield ("duration", stamp, db, app, float(d.group(1)), phase, text, pid)
        elif msg.startswith(CHECKPOINT_START):
            yield ("checkpoint", stamp, msg[len(CHECKPOINT_START):].split())
        elif msg.startswith("statement: ") or msg.startswith("execute "):
            m = START.match(msg)
            pending[pid] = (stamp, msg[m.end():], m.group(1))
            yield ("other", "LOG start")
        else:
            yield ("other", "LOG other")
    for pid in list(failing):
        yield from finish(pid)


def bucket_of(db, text, index, pid, last_write):
    if CLONE.match(text):
        return "clone"
    if CREATE.match(text):
        return "create"
    if DROP.match(text):
        return "drop"
    if SCHEMA_DB.match(db):
        return "migration"
    if TEMPLATE_DB.match(db):
        last = last_write.get(db)
        return "migration" if last and (index <= last[0] or pid == last[1]) else "seed"
    if db == "postgres":
        return "admin"
    return "test"


def shape(text):
    s = re.sub(r"\s+", " ", text).strip()
    s = re.sub(r"\b[a-z_]+_[0-9a-f]{8,}\b", "<name>", s)
    s = re.sub(r"\$\d+", "$n", s)
    s = re.sub(r"'[^']*'", "'…'", s)
    s = re.sub(r"\b\d+\b", "N", s)
    return s[:200]


class Row:
    def __init__(self, label):
        self.label = label
        self.buckets = collections.defaultdict(lambda: [0, 0, 0.0])
        self.span = None
        self.requested = 0
        self.requested_by = collections.Counter()
        self.others = 0
        self.by_cause = collections.Counter()
        self.unattributed = []
        self.servers = []
        self.tests = None
        self.clones_line = None
        self.clones = collections.Counter()
        self.clone_seconds = collections.Counter()
        self.failed = collections.defaultdict(lambda: [0, 0.0, 0])  # bucket -> [count, timed seconds, untimed count]
        self.seed_helpers = None
        self.storetest_made = [0, 0.0]
        self.read_only = {"databases": 0, "read_only": 0, "clone_s": 0.0, "drop_s": 0.0, "seed_s": 0.0}

    def add(self, start, end, bucket, phase, ms):
        b = self.buckets[bucket]
        b[0] += 1
        if phase in STATEMENT_PHASES:
            b[1] += 1
        b[2] += ms / 1000
        self.span = (min(self.span[0], start), max(self.span[1], end)) if self.span else (start, end)

    def json(self):
        return {
            "label": self.label,
            "servers": self.servers,
            "tests": self.tests,
            "storetest_clones_line": self.clones_line,
            "storetest_made": {"count": self.storetest_made[0], "seconds": round(self.storetest_made[1], 3)},
            "read_only": {k: round(v, 3) if isinstance(v, float) else v for k, v in self.read_only.items()},
            "clones": {k: {"count": n, "seconds": round(self.clone_seconds[k], 3)} for k, n in self.clones.items()},
            "buckets": {k: {"entries": v[0], "statements": v[1], "seconds": round(v[2], 3)} for k, v in sorted(self.buckets.items())},
            "checkpoints": {"requested": self.requested, "requested_by": dict(self.requested_by),
                            "other_binaries_same_server": self.others, "by_cause": dict(self.by_cause),
                            "unattributed": self.unattributed},
            "failed": {k: {"count": v[0], "seconds": round(v[1], 3), "not_timed": v[2]} for k, v in sorted(self.failed.items())},
            "span": [t.isoformat() for t in self.span] if self.span else None,
        }


def normalize(sql):
    sql = re.sub(r"--[^\n]*", " ", sql)
    return re.sub(r"\s+", " ", sql).strip().lower().rstrip(";").rstrip()


def seed_bucket(row, text):
    """seed, ambiguous or test for a statement in a test's own database, by measure/seed_sql.py's
    statements of the shared seed helper: one equal to the statement, or a fragment it begins or
    ends with (a helper statement built by concatenation)."""
    helpers = row.seed_helpers
    if not helpers:
        return "test"
    norm = normalize(text)
    match = norm if norm in helpers["set"] else next((h for h in helpers["list"] if norm.startswith(h) or norm.endswith(h)), None)
    if match is None:
        return "test"
    return "ambiguous" if match in helpers["ambiguous"] else "seed"


class Own:
    """A target's own server: every entry is its binary's."""

    def __init__(self, row):
        self.one = row

    def note(self, app, db, text, stamp):
        pass

    def row(self, app, db, stamp):
        return self.one


class Shared:
    """The Job's shared server. An entry is the binary its application_name names (PGAPPNAME, the
    label's last 63 bytes); psql's are the Job's own. An entry under another name (a child process
    a test starts with an environment of its own, or a helper that sets its own application_name)
    is the binary that alone named the database it ran in, or created it, under its label. Where
    one binary alone made labelled entries on the server (a Job that ran one external target), every
    other entry but psql's is that binary's. Dispatch's storetest names its template hold
    connection 'storetest template <pid>' (storetest/server_template.go) and opens it in TestMain,
    before the binary's first test: that connection is the binary whose first labelled statement in
    a dispatch_ database comes first after the hold's first statement, within ten minutes. Any other
    is unattributed."""

    def __init__(self, rows, job):
        self.by_tail = {label[-63:]: row for label, row in rows.items()}
        self.job = job
        self.owners = collections.defaultdict(set)
        self.families = collections.defaultdict(set)
        self.spans = {}
        self.first_dispatch = {}
        self.first_other = {}
        self.holds = {}

    def labelled(self, app):
        return self.job if app == "psql" else self.by_tail.get(app)

    def note(self, app, db, text, stamp):
        row = self.labelled(app)
        if row is None:
            self.first_other.setdefault(app, parse_time(stamp))
            return
        if row is self.job:
            return
        if db.startswith("dispatch_"):
            self.first_dispatch.setdefault(id(row), (parse_time(stamp), row))
        self.owners[db].add(id(row))
        self.families[db.split("_")[0]].add(id(row))
        if CREATE.match(text):
            m = CLONE_NAMES.match(text) or re.match(r'\s*create\s+database\s+"?([A-Za-z0-9_]+)', text, re.I)
            if m:
                self.owners[m.group(1)].add(id(row))
        t = parse_time(stamp)
        span = self.spans.get(id(row))
        self.spans[id(row)] = (min(span[0], t), max(span[1], t), row) if span else (t, t, row)

    def row(self, app, db, stamp):
        row = self.labelled(app)
        if row is not None:
            return row
        owners = self.owners.get(db, set())
        if len(owners) == 1:
            return self.spans[next(iter(owners))][2]
        if len(self.spans) == 1:
            return next(iter(self.spans.values()))[2]
        if app.startswith("storetest template ") and app in self.first_other:
            if app not in self.holds:
                t0 = self.first_other[app]
                after = [(t, r) for t, r in self.first_dispatch.values() if t0 <= t <= t0 + timedelta(minutes=10)]
                self.holds[app] = min(after, key=lambda x: x[0])[1] if after else None
            return self.holds[app]
        return None


def read_log(path, resolver, shapes):
    """Two passes over one server log; resolver (Own or Shared) gives each entry's Row, or None."""
    per_db = collections.Counter()
    last_write = {}
    for e in durations(path):
        if e[0] == "duration":
            db, text = e[2], e[6]
            per_db[db] += 1
            if TEMPLATE_DB.match(db) and VERSION_WRITE.search(text):
                last_write[db] = (per_db[db], e[7])
            resolver.note(e[3], db, text, e[1])
    per_db.clear()
    requesters = []  # (start, end, row)
    checkpoints = []
    levels = collections.Counter()
    unattributed = collections.Counter()
    seen = {}
    dbs = {}  # test database -> [row, clone s, drop s, seed s, wrote]
    for e in durations(path):
        if e[0] == "other":
            levels[e[1]] += 1
            continue
        if e[0] == "checkpoint":
            checkpoints.append((parse_time(e[1]), e[2]))
            continue
        if e[0] == "failed":
            _, stamp, db, app, seconds, text, pid = e
            row = resolver.row(app, db, stamp)
            bucket = bucket_of(db, text, per_db[db], pid, last_write)
            if bucket == "test" and row is not None:
                bucket = seed_bucket(row, text)
            if db in dbs and bucket in ("test", "ambiguous") and WRITE.match(text):
                dbs[db][4] = True
            if row is None:
                unattributed[(app, db.split("_")[0], "failed " + bucket, shape(text))] += 1
                continue
            f = row.failed[bucket]
            f[0] += 1
            if seconds is None:
                f[2] += 1
            else:
                f[1] += seconds
                end = parse_time(stamp)
                if bucket in ("clone", "create", "drop"):
                    requesters.append((end - timedelta(seconds=seconds, milliseconds=1), end + timedelta(milliseconds=1), row, bucket))
            shapes[(row.label, "failed " + bucket, db.split("_")[0])][shape(text)][0] += 1
            continue
        _, stamp, db, app, ms, phase, text, pid = e
        per_db[db] += 1
        end = parse_time(stamp)
        start = end - timedelta(milliseconds=ms)
        bucket = bucket_of(db, text, per_db[db], pid, last_write)
        row = resolver.row(app, db, stamp)
        if bucket == "test" and row is not None and row.seed_helpers:
            bucket = seed_bucket(row, text)
        if row is None:
            unattributed[(app, db.split("_")[0], bucket, shape(text) if phase in STATEMENT_PHASES else phase)] += 1
            continue
        row.add(start, end, bucket, phase, ms)
        seen[id(row)] = row
        if db in dbs:
            if bucket == "seed":
                dbs[db][3] += ms / 1000
            elif bucket in ("test", "ambiguous") and phase in STATEMENT_PHASES and WRITE.match(text):
                dbs[db][4] = True
        if bucket == "drop":
            dropped = DROP_NAME.match(text)
            if dropped and dropped.group(1) in dbs:
                dbs[dropped.group(1)][2] += ms / 1000
        if bucket in ("clone", "create") and phase in STATEMENT_PHASES:
            made = re.match(r'\s*create\s+database\s+"?([A-Za-z0-9_]+)', text, re.I)
            if made and made.group(1).startswith("dispatch_test_"):
                row.storetest_made[0] += 1
                row.storetest_made[1] += ms / 1000
        if bucket == "clone" and phase in STATEMENT_PHASES:
            m = CLONE_NAMES.match(text)
            into, source = (m.group(1), m.group(2)) if m else ("?", "?")
            kind = (("into template" if TEMPLATE_DB.match(into) else "into test database")
                    + (" from " + source if source in ("template0", "template1") else " from a template"))
            row.clones[kind] += 1
            row.clone_seconds[kind] += ms / 1000
            if kind.startswith("into test database"):
                dbs.setdefault(into, [row, 0.0, 0.0, 0.0, False])[1] += ms / 1000
        if phase in STATEMENT_PHASES:
            counted = shapes[(row.label, bucket, db.split("_")[0])][shape(text)]
            counted[0] += 1
            counted[1] += ms / 1000
        if bucket in ("clone", "create", "drop") or (phase in STATEMENT_PHASES and CHECKPOINT_STMT.match(text)):
            requesters.append((start - timedelta(milliseconds=1), end + timedelta(milliseconds=1), row, bucket if bucket != "test" else "checkpoint"))
    requesters.sort(key=lambda r: r[0])
    starts = [r[0] for r in requesters]
    longest = max((r[1] - r[0] for r in requesters), default=timedelta(0))
    summary = {"log": path.name, "requested": 0, "unattributed_checkpoints": [], "by_cause": collections.Counter(),
               "other_log_entries": dict(levels),
               "unattributed_statements": [list(k) + [n] for k, n in unattributed.most_common()]}
    for row in seen.values():
        row.servers.append(path.name)
    for row, clone_s, drop_s, seed_s, wrote in dbs.values():
        r = row.read_only
        r["databases"] += 1
        if not wrote:
            r["read_only"] += 1
            r["clone_s"] += clone_s
            r["drop_s"] += drop_s
            r["seed_s"] += seed_s
    requested = []
    for t, flags in checkpoints:
        cause = set(flags) & UNREQUESTED
        if cause:
            summary["by_cause"][",".join(sorted(cause))] += 1
            continue
        lo = bisect.bisect_left(starts, t - longest)
        hi = bisect.bisect_right(starts, t)
        covering = [r for r in requesters[lo:hi] if r[0] <= t <= r[1]]
        owners = {id(r[2]): r[2] for r in covering}
        if not owners:
            summary["unattributed_checkpoints"].append({"time": t.isoformat(), "flags": flags})
            continue
        summary["requested"] += 1
        requested.append((t, owners))
        for row in owners.values():
            row.requested += 1
            row.requested_by["+".join(sorted({r[3] for r in covering if r[2] is row}))] += 1
    summary["by_cause"] = dict(summary["by_cause"])
    return summary, requested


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
    return dict(counts)


def main():
    out, json_out = pathlib.Path(sys.argv[1]), pathlib.Path(sys.argv[2])
    shapes_out = pathlib.Path(sys.argv[sys.argv.index("--shapes") + 1]) if "--shapes" in sys.argv else None
    rows = {}
    shapes = collections.defaultdict(lambda: collections.defaultdict(lambda: [0, 0.0]))
    own = []
    seed_path = out / "seed-sql.json"
    seed = json.loads(seed_path.read_text()) if seed_path.exists() else {"helper": [], "packages": {}}
    helper_list = sorted(seed["helper"], key=len, reverse=True)
    for test_log in sorted(out.glob("testlogs/**/test.log")):
        rel = test_log.parent.relative_to(out / "testlogs")
        row = rows[f"//{rel.parent}:{rel.name}"] = Row(f"//{rel.parent}:{rel.name}")
        if str(rel.parent) in seed["packages"]:
            row.seed_helpers = {"set": set(seed["helper"]), "list": helper_list,
                                "ambiguous": set(seed["packages"][str(rel.parent)]["ambiguous"])}
        m = CLONE_LINE.search(test_log.read_text(encoding="utf-8", errors="replace"))
        row.clones_line = m.group(0) if m else None
        try:
            row.tests = test_events(test_log, str(rel.parent))
        except (OSError, subprocess.CalledProcessError) as err:
            row.tests = f"not read: {err}"
        own += [(row, log) for pattern in ("test.outputs/**/postgres-*.log", "test.outputs/**/postgres-*.json")
                for log in sorted(test_log.parent.glob(pattern))]
    servers = []
    for row, log in own:
        summary, _ = read_log(log, Own(row), shapes)
        summary["kind"], summary["target"] = "own", row.label
        servers.append(summary)
    job = rows[JOB] = Row(JOB)
    for log in sorted(out.glob("shared-server/*")):
        summary, requested = read_log(log, Shared({k: v for k, v in rows.items() if k != JOB}, job), shapes)
        summary["kind"] = "shared"
        servers.append(summary)
        for row in rows.values():
            if row.span and log.name in row.servers:
                for t, owners in requested:
                    if id(row) not in owners and row.span[0] <= t <= row.span[1]:
                        row.others += 1
    result = {"targets": [r.json() for r in rows.values()], "servers": servers}
    json_out.write_text(json.dumps(result, indent=1, default=str) + "\n")
    if shapes_out:
        with open(shapes_out, "w") as f:
            for (label, bucket, db), counted in shapes.items():
                for s, (n, secs) in sorted(counted.items(), key=lambda kv: -kv[1][1])[:40]:
                    f.write(f"{label}\t{bucket}\t{db}\t{n}\t{secs:.3f}\t{s}\n")
    for r in result["targets"]:
        print(r["label"], json.dumps(r["buckets"]), json.dumps(r["checkpoints"]["requested"]), r["checkpoints"]["other_binaries_same_server"])
    for s in servers:
        print(s["log"], s["kind"], "requested", s["requested"], "unattributed checkpoints", len(s["unattributed_checkpoints"]),
              "unattributed statements", sum(x[-1] for x in s["unattributed_statements"]), s["by_cause"])


if __name__ == "__main__":
    main()
