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


def expected_jobs(path):
    rows = json.loads(path.read_text())
    if not isinstance(rows, list):
        raise ValueError("expected jobs must be a JSON array of [run, job] pairs")
    identities = set()
    for row in rows:
        if not isinstance(row, list) or len(row) != 2 or not all(isinstance(v, str) and v for v in row):
            raise ValueError("invalid identity in expected jobs")
        identity = tuple(row)
        if identity in identities:
            raise ValueError(f"duplicate expected job {identity}")
        identities.add(identity)
    return identities


def load(db, paths, through, expected):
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
            if meta["scope"] == "scratch":
                counts["excluded_scope"] += 1
                continue
            if meta["scope"] != "shared":
                raise ValueError(f"invalid cache scope in {path}")
            if identity in seen:
                raise ValueError(f"duplicate trace for {identity} in {path}")
            seen.add(identity)
            counts["shared_files"] += 1
            counts["partial_files"] += bool(
                meta["queue_pending"] or meta["truncated"]
                or meta.get("dropped_uploads") != 0 or meta.get("failed_uploads") != 0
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
    counts["expected_jobs"] = len(expected)
    counts["missing_jobs"] = len(expected - seen)
    if expected:
        counts["unexpected_jobs"] = len(seen - expected)
    db.commit()
    return counts


def fraction(num, den):
    return num / den if den else None


def report(db, start, through, counts, coverage_complete):
    end = start + DAY
    invalid = db.execute("SELECT key FROM events GROUP BY key HAVING min(bytes) <> max(bytes) LIMIT 1").fetchone()
    if invalid:
        raise ValueError(f"conflicting logical sizes for {invalid[0]}")
    rows = db.execute("""
        WITH writes AS (
          SELECT key, min(at) AS first_write, count(*) AS uploads
          FROM events WHERE op='put' AND at>=:start AND at<:end GROUP BY key
        ), sizes AS (
          SELECT key, max(bytes) AS bytes FROM events WHERE bytes IS NOT NULL GROUP BY key
        ), reuse AS (
          SELECT w.key, w.uploads, s.bytes, CASE WHEN EXISTS (
            SELECT 1 FROM events AS r WHERE r.key=w.key AND r.op='read'
              AND r.at>w.first_write AND r.at<=w.first_write+:followup AND r.bytes=s.bytes
              AND NOT EXISTS (SELECT 1 FROM events AS p WHERE p.key=w.key AND p.op='put'
                AND p.at<=r.at AND p.run=r.run)
          ) THEN 'read' WHEN EXISTS (
            SELECT 1 FROM events AS r WHERE r.key=w.key AND r.op IN ('read','get')
              AND r.at>=w.first_write AND r.at<=w.first_write+:followup
              AND EXISTS (SELECT 1 FROM events AS p WHERE p.key=w.key AND p.op='put'
                AND p.at=w.first_write AND p.run<>r.run)
          ) THEN 'possible' ELSE 'unread' END AS readership
          FROM writes AS w LEFT JOIN sizes AS s ON s.key=w.key
        )
        SELECT readership, count(*), sum(uploads), coalesce(sum(bytes),0), count(*)-count(bytes)
        FROM reuse GROUP BY readership
    """, {"start": start, "end": end, "followup": LOOKAHEAD}).fetchall()
    groups = {kind: {"keys": keys, "uploads": uploads, "known_bytes": total, "unknown_size_keys": unknown}
              for kind, keys, uploads, total, unknown in rows}

    def group(kind, field):
        return groups.get(kind, {}).get(field, 0)

    keys = sum(row[1] for row in rows)
    known = sum(row[3] for row in rows)
    unknown = sum(row[4] for row in rows)
    unread = group("unread", "known_bytes")
    maybe_unread = unread + group("possible", "known_bytes")
    min_extra = 4 * 1024**2 * (unknown - group("unread", "unknown_size_keys"))
    max_extra = 4 * 1024**2 * (unknown - group("read", "unknown_size_keys"))
    known_interval = [fraction(unread, known), fraction(maybe_unread, known)]
    coverage = (coverage_complete and counts["expected_jobs"] > 0
                and not any(counts[key] for key in ("missing_files", "missing_jobs", "partial_files", "unexpected_jobs")))
    mature = coverage and through >= end + LOOKAHEAD
    decision = "UNKNOWN"
    if mature and known and not unknown:
        if known_interval[1] < 0.2:
            decision = "PASS"
        elif known_interval[0] >= 0.2:
            decision = "FAIL"
    largest = db.execute("""
        WITH sizes AS (
          SELECT key,max(bytes) AS bytes FROM events WHERE bytes IS NOT NULL GROUP BY key
        )
        SELECT p.run,count(*),coalesce(sum(s.bytes),0),count(*)-count(s.bytes)
        FROM events p LEFT JOIN sizes s ON s.key=p.key
        WHERE p.op='put' AND p.at>=? AND p.at<?
        GROUP BY p.run ORDER BY 3 DESC,p.run LIMIT 10
    """, (start, end)).fetchall()
    return {
        "scope": "github_hosted_cas",
        "cohort_start_utc": datetime.fromtimestamp(start, timezone.utc).isoformat(),
        "observed_through_utc": datetime.fromtimestamp(through, timezone.utc).isoformat(),
        "complete_and_mature": mature,
        "decision": decision,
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
        "observed_unread_key_share_interval": [fraction(group("unread", "keys"), keys), fraction(keys-group("read", "keys"), keys)],
        "observed_unread_known_logical_byte_share_interval": known_interval,
        "observed_all_logical_byte_share_interval": known_interval if not unknown else [None, None],
        "sensitivity_unread_logical_byte_share_if_unknown_keys_at_most_4_mib": [fraction(unread, known+min_extra), fraction(maybe_unread+max_extra, known+max_extra)],
    }


def main():
    parser = argparse.ArgumentParser(description="Join Bazel cache trace keys to later reads of the same content.")
    parser.add_argument("--day", type=date.fromisoformat, required=True, help="UTC write cohort date")
    parser.add_argument("--observed-through", type=datetime.fromisoformat, required=True)
    parser.add_argument("--complete", action="store_true", help="expected jobs enumerate eligible hosted jobs through the cutoff")
    parser.add_argument("--expected-jobs", type=Path,
                        help='JSON array of independently enumerated shared-cache [run, job] pairs, e.g. ["github:123", "1:main-cache:web"]')
    parser.add_argument("traces", nargs="*", type=Path)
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
        expected = expected_jobs(args.expected_jobs) if args.expected_jobs else set()
        counts = load(db, args.traces, through, expected)
        print(json.dumps(report(db, start, through, counts, args.complete), sort_keys=True))


if __name__ == "__main__":
    main()
