import argparse
from collections import Counter
from datetime import date, datetime, timezone
import json
from pathlib import Path
import re
import sqlite3
import tempfile

DAY = 86400
LOOKAHEAD = 7 * DAY
HASH = re.compile(r"[a-f0-9]{64}")
OPERATIONS = {"size", "put", "get", "read", "ac_put", "ac_get"}


def load(db, paths, through):
    counts = Counter()
    seen = set()
    for path in paths:
        if not path.is_file():
            counts["missing_files"] += 1
            continue
        with path.open() as trace:
            meta = json.loads(next(trace))
            identity = meta["run"], meta["job"]
            if meta["format"] != 1 or not all(isinstance(value, str) and value for value in identity):
                raise ValueError(f"invalid trace header in {path}")
            if identity in seen:
                raise ValueError(f"duplicate trace for {identity} in {path}")
            seen.add(identity)
            scope = meta.get("scope")
            if scope == "scratch":
                counts["excluded_scope"] += 1
                continue
            if scope != "shared":
                counts["invalid_scope_files"] += 1
                continue
            counts["shared_files"] += 1
            counts["partial_files"] += bool(
                meta.get("truncated") is not False
                or any(type(meta.get(counter)) is not int or meta[counter] != 0
                       for counter in ("queue_pending", "dropped_uploads", "failed_uploads"))
                or meta.get("action_upload_accounting_ambiguous") is not False
                or meta.get("upload_quiescence_confirmed") is not True
            )
            for line in trace:
                at, op, key, size = json.loads(line)
                if not isinstance(at, int) or not isinstance(key, str) or not HASH.fullmatch(key) or op not in OPERATIONS:
                    raise ValueError(f"invalid cache event in {path}")
                if size is not None and (not isinstance(size, int) or size <= 0 or op not in {"size", "read"}):
                    raise ValueError(f"invalid logical size in {path}")
                if at > through:
                    counts["past_cutoff"] += 1
                    continue
                db.execute("INSERT INTO events VALUES (?, ?, ?, ?, ?, ?)", (at, op, key, size, *identity))
    db.commit()
    return counts


def unknown_interval(population):
    return [0.0, 1.0] if population else [None, None]


def report(db, start, through, counts, coverage_complete):
    """Classify each upload independently and each key by its strongest observation."""
    end = start + DAY
    invalid = db.execute("""
        SELECT key FROM events WHERE op='size' GROUP BY key HAVING min(bytes) <> max(bytes) LIMIT 1
    """).fetchone()
    if invalid:
        raise ValueError(f"conflicting logical sizes for {invalid[0]}")
    rows = db.execute("""
        WITH sizes AS (
          SELECT key, max(bytes) AS bytes FROM events WHERE op='size' GROUP BY key
        ), uploads AS (
          SELECT w.key, s.bytes, EXISTS (
            SELECT 1 FROM events AS r WHERE r.key=w.key AND r.op IN ('read','get')
              AND r.run<>w.run AND r.at>w.at AND r.at<=w.at+:followup
              AND (r.bytes IS NULL OR s.bytes IS NULL OR r.bytes=s.bytes)
          ) AS possible
          FROM events AS w LEFT JOIN sizes AS s ON s.key=w.key
          WHERE w.op='put' AND w.at>=:start AND w.at<:end
        ), key_readership AS (
          SELECT max(possible) AS possible, max(bytes) AS bytes FROM uploads GROUP BY key
        ), key_counts AS (
          SELECT possible, count(*) AS keys, sum(bytes) AS known_bytes, count(*)-count(bytes) AS unknown_sizes
          FROM key_readership GROUP BY possible
        )
        SELECT CASE WHEN u.possible THEN 'possible' ELSE 'unobserved' END,
               coalesce(k.keys,0), count(*), coalesce(k.known_bytes,0), coalesce(k.unknown_sizes,0)
        FROM uploads AS u LEFT JOIN key_counts AS k USING (possible)
        GROUP BY u.possible, k.keys, k.known_bytes, k.unknown_sizes
    """, {"start": start, "end": end, "followup": LOOKAHEAD}).fetchall()
    groups = {kind: {"keys": keys, "uploads": uploads, "known_bytes": total, "unknown_size_keys": unknown}
              for kind, keys, uploads, total, unknown in rows}

    keys = sum(row[1] for row in rows)
    known = sum(row[3] for row in rows)
    unknown = sum(row[4] for row in rows)
    known_interval = unknown_interval(known)
    coverage = (
        coverage_complete and counts["shared_files"] > 0
        and not (counts["missing_files"] or counts["partial_files"] or counts["invalid_scope_files"])
    )
    mature = coverage and through >= end + LOOKAHEAD
    largest = db.execute("""
        WITH sizes AS (
          SELECT key,max(bytes) AS bytes FROM events WHERE op='size' GROUP BY key
        )
        SELECT p.run,count(*),coalesce(sum(s.bytes),0),count(*)-count(s.bytes)
        FROM events p LEFT JOIN sizes s ON s.key=p.key
        WHERE p.op='put' AND p.at>=? AND p.at<?
        GROUP BY p.run ORDER BY 3 DESC,p.run LIMIT 10
    """, (start, end)).fetchall()
    return {
        "scope": "github_ci_only",
        "cohort_start_utc": datetime.fromtimestamp(start, timezone.utc).isoformat(),
        "observed_through_utc": datetime.fromtimestamp(through, timezone.utc).isoformat(),
        "trace_inventory_complete_and_mature": mature,
        "complete_and_mature": False,
        "client_read_coverage": "UNKNOWN",
        "decision": "UNKNOWN",
        "coverage": dict(counts),
        "observed_event_counts": dict(db.execute("SELECT op,count(*) FROM events GROUP BY op")),
        "cohort_ac_uploads": db.execute("SELECT count(*) FROM events WHERE op='ac_put' AND at>=? AND at<?", (start,end)).fetchone()[0],
        "cohort_cas_uploads": sum(row[2] for row in rows),
        "cohort_cas_distinct_keys": keys,
        "largest_writers_by_known_logical_bytes": [
            {"run": run, "uploads": uploads, "known_bytes": size, "unknown_size_uploads": missing}
            for run, uploads, size, missing in largest
        ],
        "logical_size_known_bytes": known,
        "logical_size_unknown_keys": unknown,
        "readership": groups,
        "observed_unread_key_share_interval": unknown_interval(keys),
        "observed_unread_known_logical_byte_share_interval": known_interval,
        "observed_all_logical_byte_share_interval": known_interval if not unknown else [None, None],
        "sensitivity_unread_logical_byte_share_if_unknown_keys_at_most_4_mib": unknown_interval(keys),
    }


def main():
    parser = argparse.ArgumentParser(
        description="Summarize Bazel cache uploads and later proxy read observations. "
                    "These traces cannot confirm complete client reads.")
    parser.add_argument("--day", type=date.fromisoformat, required=True, help="UTC write cohort date")
    parser.add_argument("--observed-through", type=datetime.fromisoformat, required=True)
    parser.add_argument("--complete", action="store_true", help="the independently enumerated GitHub CI job list has complete coverage through the cutoff")
    parser.add_argument("traces", nargs="+", type=Path)
    args = parser.parse_args()
    if args.observed_through.utcoffset() is None:
        parser.error("--observed-through requires a timezone")
    start = int(datetime.combine(args.day, datetime.min.time(), timezone.utc).timestamp())
    through = int(args.observed_through.timestamp())
    if through < start:
        parser.error("--observed-through is before the cohort")
    with tempfile.TemporaryDirectory(prefix="bazel-cache-reuse-") as work, sqlite3.connect(Path(work, "trace.db")) as db:
        db.executescript("""
            CREATE TABLE events(at INTEGER, op TEXT, key TEXT, bytes INTEGER, run TEXT, job TEXT);
            CREATE INDEX key_time ON events(key, at);
        """)
        counts = load(db, args.traces, through)
        print(json.dumps(report(db, start, through, counts, args.complete), sort_keys=True))


if __name__ == "__main__":
    main()
