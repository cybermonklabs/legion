#!/usr/bin/env python3
"""Independent figures of contract-v8 API observations, for INFRA-8193's check c-reading.

Usage:
  api-record-proof-totals.py --extract ARCHIVE.zip|JOB.log.gz ... > rows.jsonl
  api-record-proof-totals.py --inventory RUN.json JOBS-PAGES.json [RUN.json JOBS-PAGES.json ...] > inventory.json
  api-record-proof-totals.py ROWS.jsonl INVENTORY.json MERGED-COUNT [--start RFC3339 --end RFC3339] > expected.json
  api-record-proof-totals.py --compare EXPECTED.json READING.md DETAIL.tsv

--extract reads every member of each archive (and any single job log given) line by line. A record is read from
the first `api-record: ` or `api-inline: ` on a line after GitHub's timestamp prefix; the rest of the line must be
one contract observation. Each logical observation is printed once with every copy's archive, member index,
member name, line number and log timestamp; a marker line that is no observation is printed as unreadable with
its reason; two different logical contents under one observation_id are printed as a conflict.

The totals mode applies the record contract (Dispatch INFRA-8063 artifact api-record-contract-md, version 8) to
those rows and the independent inventory (GET actions/runs/<id> and GET actions/runs/<id>/jobs?filter=all) and
prints, as JSON, each job's completeness, its inventory join, and every figure of the reading's "GitHub API
requests" section. --start/--end give the reading's window [start, end); without them every request counts.

--compare reads a reading's markdown and its --api-detail-out file, prints each difference from EXPECTED.json and
exits 1 when there is one.

This file shares no code with any reader candidate. RFC 8785 bytes come from cyberphone's Python implementation
(https://github.com/cyberphone/json-canonicalization, python3/src), found at $CYBERPHONE_JCS_SRC or beside this file
under json-canonicalization/python3/src.
"""
import collections
import csv
import gzip
import hashlib
import io
import json
import math
import os
import re
import sys
import zipfile
from datetime import datetime

MARKERS = ("api-record: ", "api-inline: ")
LOG_PREFIX = re.compile(r"(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2}):(\d{2})(?:\.(\d+))?Z ?")
HOUR_NS = 3600 * 10 ** 9
SECOND_NS = 10 ** 9

# The record schema of contract v8 ("Record schema"), by type.
INT64 = ("schema_version", "run_attempt", "request_seq", "request_offset_ns", "response_offset_ns", "status",
         "rate_limit", "rate_remaining", "rate_used", "rate_reset", "graphql_cost", "charged_units",
         "charge_upper_bound")
TIMESTAMP = ("run_attempt_started_at", "job_started_at", "request_started_at", "response_at")
JSON_OBJECT = ("matrix", "summary")
BOOLEAN = ("content_creation",)
STRING = ("observation_id", "kind", "repository", "repository_id", "workflow_path", "workflow_revision", "event_name",
          "run_id", "job_instance_id", "job_key", "job_name", "runner_name", "step_key", "client", "method", "api_host",
          "route", "budget_owner_kind", "budget_owner_id", "rate_resource", "charge_class", "charge_basis")
LOGICAL = INT64 + TIMESTAMP + JSON_OBJECT + BOOLEAN + STRING          # every schema column but written_at
REQUIRED = ("schema_version", "observation_id", "kind", "repository", "workflow_path", "event_name", "run_id",
            "run_attempt", "job_instance_id", "job_key", "matrix")
REQUEST_REQUIRED = ("request_seq", "method", "api_host", "route", "request_started_at", "client",
                    "budget_owner_kind", "budget_owner_id")
KINDS = ("job_open", "request_start", "response", "job_close", "collection_error")
OWNER_KINDS = ("actions_repository", "app_installation", "anonymous_egress", "unknown")
CHARGE_CLASSES = ("free", "charged_rest", "charged_graphql", "unknown")
CLOSE_COUNTERS = ("expected_request_count", "response_count", "last_request_seq")
SUMMARY_COUNTERS = CLOSE_COUNTERS + ("bytes",)
ANCHOR_INT = ("offset_origin_mono_ns", "mono_ns", "utc_ns", "utc_resolution_ns", "sample_gap_ns")
ANCHOR_FIELDS = ("mono_clock", "utc_source") + ANCHOR_INT
# A start and its response describe one request: these fields must agree.
PAIR_FIELDS = ("method", "api_host", "route", "request_started_at", "request_offset_ns", "client", "step_key",
               "budget_owner_kind", "budget_owner_id")
# The job context every observation of one job_instance_id repeats.
CONTEXT = ("repository", "repository_id", "workflow_path", "workflow_revision", "event_name", "run_id", "run_attempt",
           "job_key", "job_name", "matrix", "runner_name", "job_started_at", "run_attempt_started_at")


class NotObservation(ValueError):
    pass


# ------------------------------------------------------------------------------------------------ RFC 8785
_CANONICALIZE = None


def jcs(value):
    """RFC 8785 bytes of value, by cyberphone's implementation."""
    global _CANONICALIZE
    if _CANONICALIZE is None:
        here = os.path.dirname(os.path.abspath(__file__))
        src = os.environ.get("CYBERPHONE_JCS_SRC") or os.path.join(here, "json-canonicalization", "python3", "src")
        if not os.path.isfile(os.path.join(src, "org", "webpki", "json", "Canonicalize.py")):
            sys.exit(f"api-record-proof-totals: no cyberphone RFC 8785 implementation at {src} "
                     "(clone https://github.com/cyberphone/json-canonicalization or set CYBERPHONE_JCS_SRC)")
        sys.dont_write_bytecode = True
        sys.path.insert(0, src)
        from org.webpki.json.Canonicalize import canonicalize
        _CANONICALIZE = canonicalize
    return _CANONICALIZE(value)


def sha256_hex(data):
    return hashlib.sha256(data).hexdigest()


# ------------------------------------------------------------------------------------------------ time
def epoch_us(text):
    """Integer epoch microseconds of an RFC 3339 time; fractional digits past six are cut (floor)."""
    m = re.fullmatch(r"(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2}):(\d{2})(?:\.(\d{1,9}))?(Z|[+-]\d{2}:\d{2})", text)
    if not m:
        raise NotObservation(f"{text!r} is no RFC 3339 time")
    y, mo, d, h, mi, s = (int(x) for x in m.groups()[:6])
    if not (1 <= mo <= 12 and 1 <= d <= 31 and h < 24 and mi < 60 and s < 60):
        raise NotObservation(f"{text!r} is no valid time")
    try:
        days = datetime(y, mo, d).toordinal() - datetime(1970, 1, 1).toordinal()
    except ValueError:
        raise NotObservation(f"{text!r} is no valid date") from None
    micro = int(((m.group(7) or "") + "000000")[:6])
    zone = m.group(8)
    shift = 0 if zone == "Z" else (1 if zone[0] == "+" else -1) * (int(zone[1:3]) * 3600 + int(zone[4:6]) * 60)
    return ((days * 86400 + h * 3600 + mi * 60 + s - shift) * 1000000) + micro


def utc_text(us):
    """Contract v8's stored form: UTC, exactly six fractional digits."""
    seconds, micro = divmod(us, 1000000)
    days, rest = divmod(seconds, 86400)
    day = datetime.fromordinal(datetime(1970, 1, 1).toordinal() + days)
    return f"{day:%Y-%m-%d}T{rest // 3600:02d}:{rest // 60 % 60:02d}:{rest % 60:02d}.{micro:06d}Z"


def hour_label(hour):
    return utc_text(hour * 3600 * 1000000)[:13] + ":00:00Z"


def log_time_ns(text):
    """GitHub's line prefix time (seven fractional digits) as integer epoch ns, or None."""
    m = LOG_PREFIX.fullmatch(text.strip()) if text else None
    if not m:
        return None
    whole = epoch_us(f"{m.group(1)}-{m.group(2)}-{m.group(3)}T{m.group(4)}:{m.group(5)}:{m.group(6)}Z") * 1000
    return whole + int(((m.group(7) or "") + "000000000")[:9])


def inventory_ns(text):
    return None if not text else epoch_us(text) * 1000


# ------------------------------------------------------------------------------------------------ normalization
def strict_json_object(text):
    def pairs(items):
        out = {}
        for key, value in items:
            if key in out:
                raise NotObservation(f"duplicate key {key!r}")
            out[key] = value
        return out

    def constant(name):
        raise NotObservation(f"non-JSON number {name}")

    try:
        value = json.loads(text, object_pairs_hook=pairs, parse_constant=constant)
    except json.JSONDecodeError as error:
        raise NotObservation(f"no JSON object ({error.msg} at column {error.colno})") from None
    if not isinstance(value, dict):
        raise NotObservation("no JSON object")
    return value


def int64(value, field):
    """Contract v8: an INT64 column as its canonical decimal string."""
    if isinstance(value, bool):
        raise NotObservation(f"{field} is a boolean, not INT64")
    if isinstance(value, int):
        number = value
    elif isinstance(value, str) and re.fullmatch(r"-?[0-9]+", value):
        number = int(value)
    else:
        raise NotObservation(f"{field} is no INT64 ({value!r})")
    if not -(1 << 63) <= number < (1 << 63):
        raise NotObservation(f"{field} is outside INT64")
    return str(number)


def logical(record):
    """The normalized logical object of one record (contract v8, "Logical equality and close digest")."""
    unknown = sorted(set(record) - set(LOGICAL) - {"written_at"})
    if unknown:
        raise NotObservation("not a contract observation: fields outside contract v8: " + ", ".join(unknown))
    out = {}
    for field in LOGICAL:
        value = record.get(field)
        if value is not None:
            if field in INT64:
                value = int64(value, field)
            elif field in TIMESTAMP:
                if not isinstance(value, str):
                    raise NotObservation(f"{field} is no timestamp")
                value = utc_text(epoch_us(value))
            elif field in JSON_OBJECT:
                if not isinstance(value, dict):
                    raise NotObservation(f"{field} is no JSON object")
                value = json.loads(json.dumps(value))
            elif field in BOOLEAN:
                if not isinstance(value, bool):
                    raise NotObservation(f"{field} is no boolean")
            elif not isinstance(value, str):
                raise NotObservation(f"{field} is no string")
        out[field] = value
    missing = [f for f in REQUIRED if out[f] is None]
    if missing:
        raise NotObservation("required field absent: " + ", ".join(missing))
    if out["schema_version"] != "1":
        raise NotObservation(f"schema_version {out['schema_version']} is not 1")
    if int(out["run_attempt"]) < 1:
        raise NotObservation("run_attempt is not positive")
    kind, instance = out["kind"], out["job_instance_id"]
    if kind not in KINDS:
        raise NotObservation(f"kind {kind!r} is no contract kind")
    if kind in ("request_start", "response"):
        missing = [f for f in REQUEST_REQUIRED if out[f] is None]
        if missing:
            raise NotObservation(f"{kind} lacks " + ", ".join(missing))
        if int(out["request_seq"]) < 1:
            raise NotObservation("request_seq is not positive")
        if out["method"] != out["method"].upper():
            raise NotObservation("method is not uppercase")
        suffix = f"/{out['request_seq']}/" + ("start" if kind == "request_start" else "response")
    else:
        if out["request_seq"] is not None:
            raise NotObservation(f"{kind} carries a request_seq")
        if kind == "collection_error":
            suffix = out["observation_id"][len(instance):]
            if not re.fullmatch(r"/error/[^/]+", suffix):
                suffix = "/error/<id>"
        else:
            suffix = "/open" if kind == "job_open" else "/close"
    if out["observation_id"] != instance + suffix:
        raise NotObservation(f"observation_id is not {instance}{suffix}")
    if out["budget_owner_kind"] not in (None,) + OWNER_KINDS:
        raise NotObservation(f"budget_owner_kind {out['budget_owner_kind']!r} is no contract kind")
    if out["charge_class"] not in (None,) + CHARGE_CLASSES:
        raise NotObservation(f"charge_class {out['charge_class']!r} is no contract class")
    summary = out["summary"]
    if summary is not None:
        for counter in SUMMARY_COUNTERS:
            if counter in summary:
                summary[counter] = int64(summary[counter], "summary." + counter)
    if kind == "job_close":
        if summary is None or any(k not in summary for k in CLOSE_COUNTERS + ("observation_digest", "unacknowledged_ids")):
            raise NotObservation("job_close summary lacks a contract field")
        ids = summary["unacknowledged_ids"]
        if not isinstance(ids, list) or not all(isinstance(i, str) for i in ids):
            raise NotObservation("unacknowledged_ids is no list of ids")
        summary["unacknowledged_ids"] = sorted(ids, key=lambda i: i.encode("utf-8"))
        if not (isinstance(summary["observation_digest"], str)
                and re.fullmatch(r"[0-9a-f]{64}", summary["observation_digest"])):
            raise NotObservation("observation_digest is no lowercase SHA-256")
    try:
        jcs(out)
    except Exception as error:  # cyberphone refuses what RFC 8785 cannot represent (lone surrogates)
        raise NotObservation(f"no RFC 8785 form: {error}") from None
    return out


# ------------------------------------------------------------------------------------------------ --extract
def physical_lines(data):
    """(number, text, decode problem) of each LF-ended line; CR before LF and a first-line BOM removed."""
    for number, raw in enumerate(data.split(b"\n"), 1):
        if raw.endswith(b"\r"):
            raw = raw[:-1]
        try:
            text, problem = raw.decode("utf-8"), None
        except UnicodeDecodeError:
            text, problem = raw.decode("utf-8", errors="replace"), "invalid UTF-8"
        if number == 1 and text.startswith("\ufeff"):
            text = text[1:]
        yield number, text, problem


def read_sources(paths):
    """[(source path, sha256, bytes, [(member index, member name, bytes)])], members in archive order."""
    out = []
    for path in paths:
        with open(path, "rb") as fh:
            blob = fh.read()
        if zipfile.is_zipfile(io.BytesIO(blob)):
            members = []
            with zipfile.ZipFile(io.BytesIO(blob)) as archive:
                for index, info in enumerate(archive.infolist()):
                    if not info.is_dir():
                        members.append((index, info.filename, archive.open(info).read()))
        else:
            data = gzip.decompress(blob) if path.endswith(".gz") else blob
            members = [(0, os.path.basename(path), data)]
        out.append((path, sha256_hex(blob), len(blob), members))
    return out


def extract(paths):
    observations = {}        # (observation_id, content sha256) -> entry
    by_id = collections.defaultdict(set)
    sources, unreadable = [], []
    for path, digest, size, members in read_sources(paths):
        listing = []
        for index, name, data in members:
            marked = 0
            for number, text, problem in physical_lines(data):
                prefix = LOG_PREFIX.match(text)
                stamp = prefix.group(0).strip() if prefix else None
                body = text[prefix.end():] if prefix else text
                found = [(body.find(m), m) for m in MARKERS if body.find(m) >= 0]
                place = dict(source=path, member_index=index, member=name, line=number, log_time=stamp,
                             text_sha256=sha256_hex(body.encode("utf-8")))
                if not found:
                    if body.startswith(("api-record:", "api-inline:")):
                        marked += 1
                        unreadable.append(dict(entry="unreadable", marker=None, reason="cut marker (no space)",
                                               instance_hint=None, **place))
                    continue
                marked += 1
                at, marker = min(found)
                record_text = body[at + len(marker):]
                place["marker"] = marker.strip()
                hint = re.search(r'"job_instance_id":"([^"]+)"', record_text)
                hint = hint.group(1) if hint else None
                if problem:
                    unreadable.append(dict(entry="unreadable", reason=problem, instance_hint=hint, **place))
                    continue
                if len((marker + record_text).encode("utf-8")) + 1 >= 4096:
                    unreadable.append(dict(entry="unreadable", reason="4,096 bytes or more with its newline",
                                           instance_hint=hint, **place))
                    continue
                if "***" in record_text:
                    unreadable.append(dict(entry="unreadable", reason="masked value (***)", instance_hint=hint,
                                           **place))
                    continue
                try:
                    row = logical(strict_json_object(record_text))
                except NotObservation as error:
                    unreadable.append(dict(entry="unreadable", reason=str(error), instance_hint=hint, **place))
                    continue
                content = sha256_hex(jcs(row))
                key = (row["observation_id"], content)
                if key not in observations:
                    observations[key] = dict(entry="observation", observation_id=row["observation_id"],
                                             instance=row["job_instance_id"], kind=row["kind"],
                                             content_sha256=content, logical=row, copies=[])
                    by_id[row["observation_id"]].add(content)
                observations[key]["copies"].append(place)
            listing.append(dict(index=index, name=name, marker_lines=marked))
        sources.append(dict(entry="source", source=path, sha256=digest, bytes=size, members=listing))
    conflicts = [dict(entry="conflict", observation_id=oid, contents=sorted(contents),
                      copies=[c for (o, h), e in observations.items() if o == oid for c in e["copies"]])
                 for oid, contents in sorted(by_id.items()) if len(contents) > 1]
    for entry in sources + list(observations.values()) + unreadable + conflicts:
        print(json.dumps(entry, ensure_ascii=False, sort_keys=True))


# ------------------------------------------------------------------------------------------------ --inventory
def build_inventory(paths):
    if len(paths) % 2:
        sys.exit("api-record-proof-totals: --inventory takes RUN.json JOBS-PAGES.json pairs")
    runs, jobs, sources = {}, [], []
    for run_path, jobs_path in zip(paths[::2], paths[1::2]):
        with open(run_path) as fh:
            run = json.load(fh)
        with open(jobs_path) as fh:
            pages = json.load(fh)
        pages = pages if isinstance(pages, list) else [pages]
        rid = str(run["id"])
        runs[rid] = {k: run.get(k) for k in ("id", "run_attempt", "path", "event", "status", "conclusion", "created_at",
                                             "updated_at", "run_started_at", "head_sha", "name")}
        listed = [j for page in pages for j in page.get("jobs", [])]
        total = {page.get("total_count") for page in pages}
        for j in listed:
            jobs.append({k: j.get(k) for k in ("id", "run_id", "run_attempt", "name", "status", "conclusion",
                                               "created_at", "started_at", "completed_at", "runner_name",
                                               "workflow_name", "head_sha")})
        for path in (run_path, jobs_path):
            with open(path, "rb") as fh:
                sources.append(dict(path=path, sha256=sha256_hex(fh.read())))
        if len(total) != 1 or total.pop() != len(listed):
            sys.exit(f"api-record-proof-totals: {jobs_path} lists {len(listed)} jobs, not its total_count")
    print(json.dumps(dict(runs=runs, jobs=jobs, sources=sources), indent=1, sort_keys=True))


# ------------------------------------------------------------------------------------------------ totals
def nearest_rank(values, q):
    ordered = sorted(values)
    return ordered[max(1, math.ceil(q * len(ordered))) - 1]


def per_merged(count, merged):
    return None if not merged else f"{count / merged:.1f}"


def budget_label(row):
    return f"{row['budget_owner_kind']}:{row['budget_owner_id']}"


def anchor_problems(anchor):
    if not isinstance(anchor, dict):
        return ["clock_anchor is no object"], None
    problems = []
    missing = [f for f in ANCHOR_FIELDS if f not in anchor]
    extra = sorted(set(anchor) - set(ANCHOR_FIELDS))
    if missing:
        problems.append("clock_anchor lacks " + ", ".join(missing))
    if extra:
        problems.append("clock_anchor has fields outside contract v8: " + ", ".join(extra))
    if anchor.get("mono_clock", "CLOCK_MONOTONIC") != "CLOCK_MONOTONIC":
        problems.append("clock_anchor mono_clock is not CLOCK_MONOTONIC")
    if "utc_source" in anchor and not (isinstance(anchor["utc_source"], str) and anchor["utc_source"].strip()):
        problems.append("clock_anchor utc_source names no source")
    values = {}
    for field in ANCHOR_INT:
        if field in anchor:
            v = anchor[field]
            if not (isinstance(v, str) and re.fullmatch(r"0|-?[1-9][0-9]*", v) and -(1 << 63) <= int(v) < (1 << 63)):
                problems.append(f"clock_anchor {field} is no canonical decimal INT64 string")
            else:
                values[field] = int(v)
    if values.get("utc_resolution_ns", 1) <= 0:
        problems.append("clock_anchor utc_resolution_ns is not positive")
    if values.get("sample_gap_ns", 0) < 0:
        problems.append("clock_anchor sample_gap_ns is negative")
    return problems, (values if not problems else None)


class Totals:
    def __init__(self, rows_path, inventory_path, merged, start, end):
        self.merged = merged
        self.lo = None if start is None else epoch_us(start) * 1000
        self.hi = None if end is None else epoch_us(end) * 1000
        self.window = (start, end)
        self.observations, self.unreadable, self.conflicts, self.sources = [], [], [], []
        with open(rows_path) as fh:
            for line in fh:
                e = json.loads(line)
                {"observation": self.observations, "unreadable": self.unreadable, "conflict": self.conflicts,
                 "source": self.sources}[e["entry"]].append(e)
        with open(inventory_path) as fh:
            self.inv = json.load(fh)
        self.runs = self.inv["runs"]
        # The independent inventory: every job that ran (a start and not skipped), as the contract's
        # "Independent completion inventory" names it.
        self.jobs = {str(j["id"]): j for j in self.inv["jobs"]
                     if j.get("started_at") and j.get("conclusion") != "skipped"}
        with open(rows_path, "rb") as fh:
            self.rows_sha = sha256_hex(fh.read())
        with open(inventory_path, "rb") as fh:
            self.inventory_sha = sha256_hex(fh.read())

    # ---------------------------------------------------------------------------------------- the join
    def candidates(self, row):
        """Contract v8: correlate by run, attempt, workflow/caller, rendered job identity, matrix, runner and
        start time. Every identity the row supplies must agree; the start second narrows only a tie."""
        run = self.runs.get(row["run_id"])
        if run is None or run["path"].split("@", 1)[0] != row["workflow_path"].split("@", 1)[0]:
            return []
        found = [j for j in self.jobs.values() if str(j["run_id"]) == row["run_id"]
                 and str(j["run_attempt"]) == row["run_attempt"]]
        if row["runner_name"] is not None:
            found = [j for j in found if j.get("runner_name") == row["runner_name"]]
        if row["job_name"] is not None:
            found = [j for j in found if j.get("name") == row["job_name"]]
        if len(found) > 1:
            key = row["job_key"].rsplit(":", 1)[-1]
            narrowed = [j for j in found if j.get("name") == key or (j.get("name") or "").endswith(" / " + key)]
            found = narrowed or found
        if len(found) > 1 and row["job_started_at"] is not None:
            second = row["job_started_at"][:19]
            narrowed = [j for j in found if utc_text(epoch_us(j["started_at"]))[:19] == second]
            found = narrowed or found
        return sorted(str(j["id"]) for j in found)

    # ---------------------------------------------------------------------------------------- per instance
    def analyze(self):
        by_instance = collections.defaultdict(list)
        for o in self.observations:
            by_instance[o["instance"]].append(o)
        conflicted = {c["observation_id"] for c in self.conflicts}
        # Members (source, index) and what each holds.
        member_instances = collections.defaultdict(set)
        member_names = {}
        for s in self.sources:
            for m in s["members"]:
                member_names[(s["source"], m["index"])] = m["name"]
        for o in self.observations:
            for c in o["copies"]:
                member_instances[(c["source"], c["member_index"])].add(o["instance"])
        for u in self.unreadable:
            if u["instance_hint"]:
                member_instances[(u["source"], u["member_index"])].add(u["instance_hint"])
        # Joins.
        cands = {}
        for instance, rows in by_instance.items():
            opens = [o["logical"] for o in rows if o["kind"] == "job_open"]
            cands[instance] = sorted({j for row in opens for j in self.candidates(row)})
        blocked = {j for found in cands.values() if len(found) > 1 for j in found}
        owners = {i: found[0] for i, found in cands.items() if len(found) == 1 and found[0] not in blocked}
        claimed = collections.Counter(owners.values())
        self.blocked, self.cands = blocked, cands
        jobs = []
        for instance in sorted(by_instance):
            jobs.append(self.job(instance, by_instance[instance], conflicted, member_instances, member_names,
                                 owners, claimed))
        joined = {j["job_id"] for j in jobs if j["job_id"] is not None}
        for jid, inv in sorted(self.jobs.items()):
            if jid in joined:
                continue
            jobs.append(dict(
                run_id=str(inv["run_id"]), run_attempt=str(inv["run_attempt"]), job_id=jid, instance=None,
                workflow=self.runs.get(str(inv["run_id"]), {}).get("path"), job_key=inv.get("name"), matrix={},
                verdict="UNKNOWN", invalid=False,
                reasons=[f"UNKNOWN job {jid}: " + ("its inventory job matches an ambiguous job_open"
                                                   if jid in blocked else "no readable record")],
                named_lines=[], refused=[], unacknowledged=[],
                join=dict(status="ambiguous" if jid in blocked else "no record",
                                                      candidates=[jid]),
                digest=None, counted=[], uncounted_reason="no record", rows=[],
                timing=dict(status="UNKNOWN", reasons=["no observation"], bases={}, instants={})))
        self.jobs_out = jobs
        return jobs

    def job(self, instance, entries, conflicted, member_instances, member_names, owners, claimed):
        reasons, named, refused, unacknowledged = [], [], [], []
        invalid = False
        ids = collections.defaultdict(list)
        for o in entries:
            ids[o["observation_id"]].append(o)
        conflicts = sorted(i for i in ids if i in conflicted or len(ids[i]) > 1)
        if conflicts:
            invalid = True
            reasons.append("invalid: conflicting logical content under " + ", ".join(conflicts))
            for i in conflicts:
                for o in ids[i]:
                    for c in o["copies"]:
                        named.append(dict(c, group=i, why=f"conflicting content of {i}"))
        rows = [variants[0]["logical"] for oid, variants in sorted(ids.items()) if len(variants) == 1]
        first = {oid: variants[0] for oid, variants in ids.items()}
        reference = rows[0] if rows else entries[0]["logical"]
        for field in CONTEXT:
            values = {json.dumps(r[field], sort_keys=True) for r in rows}
            if len(values) > 1:
                invalid = True
                reasons.append(f"invalid: job context {field} changes between observations")
        if any(r["repository_id"] is None for r in rows):
            reasons.append("repository_id missing")
        # Join.
        found = self.cands.get(instance, [])
        jid = owners.get(instance)
        if jid is not None and claimed[jid] > 1:
            reasons.append(f"UNKNOWN: several job instances join inventory job {jid}")
            join = dict(status="multiple instances", candidates=found)
            jid = None
        elif jid is not None:
            join = dict(status="unambiguous", candidates=found)
        elif len(found) > 1:
            join = dict(status="ambiguous", candidates=found)
            reasons.append(f"UNKNOWN: job_open matches {len(found)} inventoried jobs ({', '.join(found)})")
        elif found and found[0] in self.blocked:
            join = dict(status="blocked", candidates=found)
            reasons.append(f"UNKNOWN: inventory job {found[0]} is also matched by an ambiguous job_open")
        else:
            join = dict(status="none", candidates=found)
            reasons.append("UNKNOWN: " + ("no job_open" if not any(r["kind"] == "job_open" for r in rows)
                                          else "no inventoried job matches its job_open"))
        inv = self.jobs.get(jid) if jid else None
        opens = [r for r in rows if r["kind"] == "job_open"]
        if len(opens) != 1:
            reasons.append("missing job_open")
        closes = [r for r in rows if r["kind"] == "job_close"]
        prior = [r for r in rows if r["kind"] != "job_close"]
        # Coverage by the close.
        digest = None
        covered = []
        if len(closes) != 1:
            reasons.append("missing job_close")
        else:
            close = closes[0]
            summary = close["summary"]
            last = int(summary["last_request_seq"])
            unacked = set(summary["unacknowledged_ids"])
            close_places = first[close["observation_id"]]["copies"]
            close_members = {(c["source"], c["member_index"]): c["line"] for c in close_places}
            close_time = max((log_time_ns(c["log_time"]) or 0) for c in close_places)
            for r in prior:
                copies = first[r["observation_id"]]["copies"]
                shared = [c for c in copies if (c["source"], c["member_index"]) in close_members]
                if shared:
                    after = any(c["line"] > close_members[(c["source"], c["member_index"])] for c in shared)
                else:
                    after = min((log_time_ns(c["log_time"]) or 0) for c in copies) > close_time
                beyond = r["request_seq"] is not None and int(r["request_seq"]) > last
                if after or beyond:
                    why = "after the job_close" if after else f"request_seq above last_request_seq {last}"
                    reasons.append(f"{r['observation_id']} is not covered by job_close ({why})")
                    named.extend(dict(c, group=r["observation_id"], why="not covered by job_close: " + why)
                                 for c in copies)
                    continue
                if r["observation_id"] in unacked:
                    reasons.append(f"{r['observation_id']} is in the log though its job_close lists it unacknowledged")
                    continue
                covered.append(r)
            ordered = sorted(covered, key=lambda r: r["observation_id"].encode("utf-8"))
            recomputed = sha256_hex(jcs(ordered))
            digest = dict(close=summary["observation_digest"], recomputed=recomputed,
                          match=recomputed == summary["observation_digest"],
                          observation_ids=[r["observation_id"] for r in ordered])
            if not digest["match"]:
                reasons.append("job_close observation_digest differs from the recomputed digest")
            starts = sorted(int(r["request_seq"]) for r in covered if r["kind"] == "request_start")
            responses = sorted(int(r["request_seq"]) for r in covered if r["kind"] == "response")
            if int(summary["expected_request_count"]) != len(starts):
                reasons.append(f"job_close expected_request_count {summary['expected_request_count']} is not the "
                               f"{len(starts)} covered starts")
            if int(summary["response_count"]) != len(responses):
                reasons.append(f"job_close response_count {summary['response_count']} is not the "
                               f"{len(responses)} covered responses")
            if starts != list(range(1, len(starts) + 1)) or last != len(starts):
                reasons.append(f"request numbers are not 1 to last_request_seq {last}")
            if unacked:
                reasons.append("job_close unacknowledged_ids: " + ", ".join(sorted(unacked)))
                unacknowledged.extend(sorted(unacked))
        for r in prior:
            if r["kind"] == "collection_error":
                s = r["summary"] or {}
                text = f"collection_error {r['observation_id']}: {s.get('reason', 'no reason')}"
                if s.get("observation_id"):
                    text += f", refused {s['observation_id']}"
                    refused.append(s["observation_id"])
                if s.get("bytes") is not None:
                    text += f", {s['bytes']} bytes"
                reasons.append(text)
        # Every line of the job's log members must be one of its own covered observations.
        members = {(c["source"], c["member_index"]) for o in entries for c in o["copies"]}
        for u in self.unreadable:
            if (u["source"], u["member_index"]) in members or u["instance_hint"] == instance:
                reasons.append(f"{u['member']} (archive file {u['member_index']}) line {u['line']} is unreadable "
                               f"({u['reason']})")
                named.append(dict({k: u[k] for k in ("source", "member_index", "member", "line", "log_time")},
                                  group="unreadable line text " + u["text_sha256"],
                                  why="unreadable: " + u["reason"]))
        for o in self.observations:
            if o["instance"] != instance:
                for c in o["copies"]:
                    if (c["source"], c["member_index"]) in members:
                        reasons.append(f"{c['member']} (archive file {c['member_index']}) line {c['line']} is "
                                       f"another job instance's record ({o['observation_id']})")
                        named.append(dict(c, group=o["observation_id"], why="another job instance's record"))
        # Requests, from covered rows whose close verifies them.
        by_seq = collections.defaultdict(dict)
        for r in covered:
            if r["kind"] in ("request_start", "response"):
                by_seq[int(r["request_seq"])][r["kind"]] = r
        counted = []
        for seq in sorted(by_seq):
            pair = by_seq[seq]
            if "request_start" not in pair:
                reasons.append(f"response {seq} has no request_start")
                continue
            if "response" not in pair:
                reasons.append(f"request_start {seq} has no response")
            elif any(pair["request_start"][f] != pair["response"][f] for f in PAIR_FIELDS):
                invalid = True
                reasons.append(f"invalid: response {seq} differs from its request_start")
            counted.append(pair.get("response", pair["request_start"]))
        verified = digest is not None and digest["match"] and not invalid
        uncounted = None if verified else ("conflicting or invalid content" if invalid else
                                           "no job_close" if digest is None else "job_close digest differs")
        timing = self.timing(instance, rows, opens, inv, conflicts)
        return dict(run_id=reference["run_id"], run_attempt=reference["run_attempt"], job_id=jid, instance=instance,
                    workflow=reference["workflow_path"], job_key=reference["job_key"], matrix=reference["matrix"],
                    verdict="complete" if not reasons else "UNKNOWN", invalid=invalid,
                    reasons=list(dict.fromkeys(reasons)), named_lines=named, refused=sorted(set(refused)),
                    unacknowledged=unacknowledged, join=join, digest=digest, counted=counted if verified else [],
                    uncounted_reason=uncounted,
                    rows=rows, timing=timing)

    def timing(self, instance, rows, opens, inv, conflicts):
        """Contract v8 "Derived trace clock origin": each present offset m maps to W + (O - M) + m, which floored to
        microseconds must equal its stored UTC time; a null offset keeps its stored UTC time."""
        reasons, bases, instants = [], collections.Counter(), {}
        anchors = [o["summary"].get("clock_anchor") if isinstance(o["summary"], dict) else None for o in opens]
        values = None
        if conflicts:
            reasons.append("conflicting observations")
        if any(a is not None for a in anchors):
            problems, values = anchor_problems(next(a for a in anchors if a is not None))
            reasons.extend(problems)
        pairs = collections.defaultdict(dict)
        for r in rows:
            if r["kind"] in ("request_start", "response"):
                pairs[int(r["request_seq"])][r["kind"]] = r
        if not pairs and not rows:
            reasons.append("no observation")
        present = False
        for seq in sorted(pairs):
            pair = pairs[seq]
            req = pair.get("request_start") or pair["response"]
            resp = pair.get("response")
            for event, offset, stored in (("request", req["request_offset_ns"], req["request_started_at"]),
                                          ("response", resp["response_offset_ns"] if resp else None,
                                           resp["response_at"] if resp else None)):
                if offset is not None:
                    present = True
                    if stored is None:
                        reasons.append(f"{instance}/{seq} {event} offset has no UTC time")
                        bases["unmapped"] += 1
                    elif values is None:
                        bases["unmapped"] += 1
                    else:
                        instant = values["utc_ns"] + (values["offset_origin_mono_ns"] - values["mono_ns"]) + int(offset)
                        bases["anchor"] += 1
                        instants[(seq, event)] = instant
                        if instant // 1000 != epoch_us(stored):
                            reasons.append(f"{instance}/{seq} {event}: stored {stored} is not floor-to-microsecond "
                                           f"of its anchored instant {instant} ns")
                elif stored is not None:
                    bases["utc_fallback"] += 1
                    instants[(seq, event)] = epoch_us(stored) * 1000
                else:
                    bases["absent"] += 1
        if present and not any(a is not None for a in anchors):
            reasons.append("present monotonic offsets with no clock_anchor")
        if inv is None:
            reasons.append("replay origin I UNKNOWN: no unambiguous inventory join")
        elif not inv.get("started_at"):
            reasons.append("replay origin I UNKNOWN: inventory job has no start")
        complete = not reasons
        return dict(status="complete" if complete else "UNKNOWN", reasons=reasons, bases=dict(bases),
                    instants=instants if complete else {})

    # ---------------------------------------------------------------------------------------- spans
    def independent_span(self, job):
        """Where an unknown-time request may lie: the joined inventory job's start and end, else its run's
        creation and update once completed, else the reading's window; each whole-second end widened by 1 s."""
        inv = self.jobs.get(job["job_id"]) if job["job_id"] else None
        if inv and inv.get("started_at") and inv.get("completed_at"):
            return inventory_ns(inv["started_at"]) - SECOND_NS, inventory_ns(inv["completed_at"]) + SECOND_NS
        run = self.runs.get(job["run_id"])
        if run and run.get("status") == "completed" and run.get("created_at") and run.get("updated_at"):
            return inventory_ns(run["created_at"]) - SECOND_NS, inventory_ns(run["updated_at"]) + SECOND_NS
        return self.lo, self.hi

    def gap_span(self, job):
        """An incomplete or timing-UNKNOWN job's possible sending time: its inventory lifetime (else its run's),
        widened to every stored time its rows name, and by one second at each end."""
        inv = self.jobs.get(job["job_id"]) if job["job_id"] else None
        first = inventory_ns(inv.get("started_at")) if inv else None
        last = inventory_ns(inv.get("completed_at")) if inv else None
        run = self.runs.get(job["run_id"])
        if run:
            if first is None and run.get("created_at"):
                first = inventory_ns(run["created_at"])
            if last is None and run.get("status") == "completed" and run.get("updated_at"):
                last = inventory_ns(run["updated_at"])
        seen = [epoch_us(r[f]) * 1000 for r in job["rows"] for f in ("request_started_at", "response_at") if r[f]]
        if seen and first is not None:
            first = min(first, min(seen))
        if seen and last is not None:
            last = max(last, max(seen))
        return (None if first is None else first - SECOND_NS), (None if last is None else last + SECOND_NS)

    # ---------------------------------------------------------------------------------------- figures
    def figures(self):
        jobs = self.analyze()
        requests = []        # (job index, row, request instant or None)
        for index, job in enumerate(jobs):
            for r in job["counted"]:
                at = job["timing"]["instants"].get((int(r["request_seq"]), "request"))
                if at is not None:
                    keep = (self.lo is None or at >= self.lo) and (self.hi is None or at < self.hi)
                else:
                    first, last = self.independent_span(job)
                    keep = ((self.hi is None or first is None or first < self.hi)
                            and (self.lo is None or last is None or last > self.lo))
                if keep:
                    requests.append((index, r, at))
        rows = [r for _, r, _ in requests]
        totals = collections.Counter(raw_requests=len(rows))
        for r in rows:
            charge = r["charge_class"]
            if charge == "free":
                totals["free_requests"] += 1
            if charge == "charged_rest" and r["charged_units"] is not None:
                totals["charged_rest_units"] += int(r["charged_units"])
            if r["route"] == "/graphql":
                if r["graphql_cost"] is None:
                    totals["graphql_unknown_cost"] += 1
                else:
                    totals["graphql_points"] += int(r["graphql_cost"])
            if charge != "free" and r["charged_units"] is None:
                if r["charge_upper_bound"] is not None and r["charge_basis"]:
                    totals["bounded_requests"] += 1
                    totals["bounded_units"] += int(r["charge_upper_bound"])
                else:
                    totals["unknown_charge_requests"] += 1
        for k in ("free_requests", "charged_rest_units", "graphql_points", "graphql_unknown_cost", "bounded_requests",
                  "bounded_units", "unknown_charge_requests"):
            totals.setdefault(k, 0)
        tables = {}
        for name, key in (("by_workflow_budget", lambda r: (r["workflow_path"], budget_label(r))),
                          ("by_workflow", lambda r: (r["workflow_path"],)),
                          ("by_budget", lambda r: (budget_label(r),))):
            counts = collections.Counter(key(r) for r in rows)
            tables[name] = [dict(key=list(k), requests=v, per_merged_change=per_merged(v, self.merged))
                            for k, v in sorted(counts.items())]
        kept_by_job = collections.defaultdict(list)
        for index, r, _ in requests:
            kept_by_job[index].append(r)
        attempts = collections.defaultdict(list)
        for index, job in enumerate(jobs):
            attempts[(job["run_id"], job["run_attempt"])].append(index)
        for rid, run in self.runs.items():
            attempts.setdefault((rid, str(run["run_attempt"])), [])
        attempt_complete = {k: bool(v) and all(jobs[i]["verdict"] == "complete" for i in v)
                            for k, v in attempts.items()}
        per_job, per_attempt = collections.defaultdict(list), collections.defaultdict(lambda: collections.defaultdict(int))
        for index, job in enumerate(jobs):
            if job["verdict"] != "complete":
                continue
            key = (job["workflow"], job["job_key"])
            per_job[key].append((len(kept_by_job[index]),
                                 f"{job['run_id']}/{job['run_attempt']}/{job['job_id']}/{job['instance']}"))
            if attempt_complete[(job["run_id"], job["run_attempt"])]:
                per_attempt[key][f"{job['run_id']}/{job['run_attempt']}"] += len(kept_by_job[index])

        def distribution(groups):
            out, top = [], []
            for key in sorted(groups):
                values = groups[key]
                counts = [n for n, _ in values]
                out.append(dict(workflow=key[0], job_key=key[1], count=len(values), median=nearest_rank(counts, .5),
                                p90=nearest_rank(counts, .9), most=max(counts)))
                for n, identity in sorted(values, key=lambda v: (-v[0], v[1]))[:10]:
                    top.append(dict(workflow=key[0], job_key=key[1], identity=identity, requests=n))
            return dict(distribution=out, top=top)

        figures = dict(totals=dict(totals), **tables,
                       per_job=distribution(per_job),
                       per_run_attempt=distribution({k: [(n, a) for a, n in v.items()] for k, v in per_attempt.items()}))
        figures["unknown_time_requests"] = sum(at is None for _, _, at in requests)
        figures.update(self.rates(jobs, requests))
        return jobs, attempts, attempt_complete, kept_by_job, figures

    def rates(self, jobs, requests):
        """Contract v8 and the plan's owner block T: lowest remaining per budget, resource and UTC hour, and each
        rate window (budget, resource, the answer's own x-ratelimit-reset)."""
        answers = []
        for index, r, _ in requests:
            if r["response_at"] is None:
                continue
            at = jobs[index]["timing"]["instants"].get((int(r["request_seq"]), "response"))
            answers.append(dict(job=index, row=r, at=at, budget=(budget_label(r), r["rate_resource"])))
        hours = collections.defaultdict(lambda: dict(known=[], unknown=[]))
        for a in answers:
            if a["at"] is not None:
                hours[(a["budget"], a["at"] // HOUR_NS)]["known"].append(a)
        known_hours = set(hours)
        apart = collections.defaultdict(list)
        for a in answers:
            if a["at"] is not None:
                continue
            first, last = self.independent_span(jobs[a["job"]])
            lo = first if self.lo is None else (self.lo if first is None else max(first, self.lo))
            hi = last if self.hi is None else (self.hi if last is None else min(last, self.hi))
            relevant = set(range(lo // HOUR_NS, (hi - 1) // HOUR_NS + 1)) if lo is not None and hi is not None and lo < hi else set()
            relevant |= {h for b, h in known_hours if b == a["budget"]
                         and (first is None or first < (h + 1) * HOUR_NS) and (last is None or last > h * HOUR_NS)}
            for h in relevant:
                hours[(a["budget"], h)]["unknown"].append(a)
            if a["row"]["rate_reset"] is None:
                apart[a["budget"]].append(a)

        def lowest(group):
            values = [int(a["row"]["rate_remaining"]) for a in group if a["row"]["rate_remaining"] is not None]
            return min(values) if values else None

        hour_rows = []
        for (budget, h), group in sorted(hours.items(), key=lambda kv: (kv[0][0][0], str(kv[0][0][1]), kv[0][1])):
            known, maybe = group["known"], group["unknown"]
            hour_rows.append(dict(budget=budget[0], resource=budget[1], hour=hour_label(h), remaining=lowest(known),
                                  resets=sorted({int(a["row"]["rate_reset"]) for a in known
                                                 if a["row"]["rate_reset"] is not None}),
                                  known_answers=len(known),
                                  unknown_time=dict(answers=len(maybe), remaining=lowest(maybe)) if maybe else None))
        gaps = self.gaps(jobs, requests)
        windows = collections.defaultdict(list)
        for a in answers:
            if a["row"]["rate_reset"] is not None:
                windows[a["budget"] + (int(a["row"]["rate_reset"]),)].append(a)
        window_rows = []
        for key, group in sorted(windows.items(), key=lambda kv: (kv[0][0], str(kv[0][1]), kv[0][2])):
            budget, resource, reset = key
            reset_ns = reset * SECOND_NS
            known = [a for a in group if a["at"] is not None]
            maybe = [a for a in group if a["at"] is None]
            named = sorted({g["label"] for g in gaps
                            if (g["first"] is None or g["first"] < reset_ns)
                            and (g["last"] is None or g["last"] > reset_ns - HOUR_NS)})
            inside = (self.lo is None or self.lo <= reset_ns - HOUR_NS) and (self.hi is None or self.hi >= reset_ns)
            figures = dict(highest_used=None, explained=None, unexplained=None)
            used = [a for a in known if a["row"]["rate_used"] is not None]
            if used:
                top = max(used, key=lambda a: (int(a["row"]["rate_used"]), a["at"]))
                explained = sum(int(a["row"]["charged_units"]) for a in known
                                if a["row"]["charged_units"] is not None and a["at"] <= top["at"])
                figures = dict(highest_used=int(top["row"]["rate_used"]), explained=explained,
                               unexplained=int(top["row"]["rate_used"]) - explained)
            item = dict(budget=budget, resource=resource, reset=reset,
                        coverage="complete" if inside and not named else "partial", remaining=lowest(group),
                        gap_jobs=named, unknown_time=None, known_time=None, **figures)
            if maybe:
                every = [int(a["row"]["rate_used"]) for a in group if a["row"]["rate_used"] is not None]
                item.update(highest_used=max(every) if every else None, explained="UNKNOWN", unexplained="UNKNOWN",
                            unknown_time=dict(answers=len(maybe), remaining=lowest(maybe)),
                            known_time=dict(answers=len(known), **figures))
            window_rows.append(item)
        apart_rows = [dict(budget=b[0], resource=b[1], answers=len(g), remaining=lowest(g))
                      for b, g in sorted(apart.items(), key=lambda kv: (kv[0][0], str(kv[0][1])))]
        return dict(hours=hour_rows, windows=window_rows, unknown_time_no_reset=apart_rows)

    def gaps(self, jobs, requests):
        """Each job that may have spent a budget unseen: incomplete, or complete with UNKNOWN timing."""
        out = []
        for index, job in enumerate(jobs):
            if job["verdict"] == "complete" and job["timing"]["status"] == "complete":
                continue
            label = f"{job['run_id']}/{job['run_attempt']}/{job['job_id'] or 'UNKNOWN'}"
            first, last = self.gap_span(job)
            out.append(dict(label=label, first=first, last=last))
            if job["timing"]["status"] != "complete":
                for reset in sorted({int(r["rate_reset"]) for i, r, _ in requests if i == index
                                     and r["rate_reset"] is not None and r["response_at"] is not None}):
                    out.append(dict(label=label, first=reset * SECOND_NS - HOUR_NS, last=reset * SECOND_NS))
        return out

    def report(self):
        jobs, attempts, attempt_complete, kept_by_job, figures = self.figures()
        out_jobs = []
        for index, job in enumerate(jobs):
            kept = kept_by_job[index]
            budgets = collections.Counter((r["budget_owner_kind"], r["budget_owner_id"], r["rate_resource"]) for r in kept)
            out_jobs.append(dict(
                run_id=job["run_id"], run_attempt=job["run_attempt"], job_id=job["job_id"], instance=job["instance"],
                workflow=job["workflow"], job_key=job["job_key"], matrix=job["matrix"], verdict=job["verdict"],
                invalid=job["invalid"], reasons=job["reasons"], refused_ids=job["refused"],
                unacknowledged_ids=job["unacknowledged"],
                named_lines=[{k: n[k] for k in ("group", "member_index", "member", "line", "why")}
                             for n in job["named_lines"]],
                join=job["join"], digest=job["digest"], uncounted_reason=job["uncounted_reason"],
                observed_requests=len(kept),
                requests_by_budget_resource=[dict(budget_owner_kind=k[0], budget_owner_id=k[1], resource=k[2],
                                                  requests=v) for k, v in sorted(budgets.items(), key=str)],
                graphql_points=sum(int(r["graphql_cost"]) for r in kept if r["graphql_cost"] is not None
                                   and r["route"] == "/graphql"),
                timing=dict(status=job["timing"]["status"], reasons=job["timing"]["reasons"],
                            bases=job["timing"]["bases"])))
        out_attempts = []
        for (rid, attempt), indexes in sorted(attempts.items()):
            out_attempts.append(dict(run_id=rid, run_attempt=attempt, complete=attempt_complete[(rid, attempt)],
                                     jobs=[jobs[i]["job_id"] or "UNKNOWN" for i in indexes],
                                     observed_requests=sum(len(kept_by_job[i]) for i in indexes)))
        represented = {j["run_id"] for j in jobs if j["rows"]}
        unread = sorted(rid for rid in self.runs if rid not in represented)
        archives = []
        owners = {j["instance"] for j in jobs if j["job_id"] is not None and j["instance"]}
        ambiguous = {i for i, found in self.cands.items() if len(found) > 1 or (found and found[0] in self.blocked
                                                                              and i not in owners)}
        for s in self.sources:
            ids = collections.Counter()
            for o in self.observations:
                if any(c["source"] == s["source"] for c in o["copies"]):
                    ids[(o["logical"]["run_id"], o["logical"]["run_attempt"])] += 1
            held = collections.defaultdict(set)
            for o in self.observations:
                for c in o["copies"]:
                    if c["source"] == s["source"]:
                        held[c["member_index"]].add(o["instance"])
            archives.append(dict(source=s["source"], sha256=s["sha256"], bytes=s["bytes"],
                                 run_attempts=[list(k) for k in ids], files=len(s["members"]),
                                 files_joined=sum(bool(h & owners) for h in held.values()),
                                 record_files_joining_no_job=sum(bool(h) and not h & owners for h in held.values()),
                                 ambiguous_files=sum(bool(h & ambiguous) for h in held.values()),
                                 marker_lines=sum(m["marker_lines"] for m in s["members"])))
        result = dict(
            calculator="api-record-proof-totals.py", contract="INFRA-8063 api-record-contract-md v8",
            inputs=dict(rows_sha256=self.rows_sha, inventory_sha256=self.inventory_sha, merged_count=self.merged,
                        window=list(self.window)),
            jobs=out_jobs, run_attempts=out_attempts, runs_without_readable_record=unread,
            conflicts=[c["observation_id"] for c in self.conflicts],
            unreadable_lines=len(self.unreadable), archives=archives, **figures)
        print(json.dumps(result, indent=1, sort_keys=True))


# ------------------------------------------------------------------------------------------------ --compare
def section(text):
    start = text.find("\n## GitHub API requests\n")
    if start < 0:
        raise SystemExit("api-record-proof-totals: the reading has no \"GitHub API requests\" section")
    rest = text[start + 1:]
    end = rest.find("\n## ", 3)
    return rest if end < 0 else rest[:end]


def tables_after(lines, header):
    """Rows (lists of cells) of each markdown table whose header row is exactly `header`."""
    out = []
    want = "| " + " | ".join(header) + " |"
    for i, line in enumerate(lines):
        if line == want:
            rows = []
            for row in lines[i + 2:]:
                if not row.startswith("|"):
                    break
                rows.append([c.strip() for c in row.strip()[1:-1].split(" | ")])
            out.append(rows)
    return out


def number(cell):
    """An integer cell (thousands separators allowed), else the cell's text, so a mismatch is printed."""
    text = cell.replace(",", "")
    return int(text) if re.fullmatch(r"-?[0-9]+", text) else cell


def json_cell(cell):
    """A JSON list cell sorted for comparison, else the cell's text."""
    try:
        value = json.loads(cell)
    except ValueError:
        return cell
    return sorted(value, key=str) if isinstance(value, list) else value


def subsection(lines, title):
    try:
        i = lines.index(title)
    except ValueError:
        return []
    out = []
    for line in lines[i + 1:]:
        if line.startswith("### "):
            break
        out.append(line)
    return out


class Compare:
    def __init__(self, expected_path, reading_path, detail_path):
        with open(expected_path) as fh:
            self.e = json.load(fh)
        with open(reading_path) as fh:
            self.text = section(fh.read())
        self.lines = self.text.split("\n")
        csv.field_size_limit(1 << 31)
        with open(detail_path, newline="") as fh:
            self.detail = list(csv.DictReader(fh, delimiter="\t"))
        self.diffs, self.checked = [], 0

    def check(self, what, expected, actual):
        self.checked += 1
        if expected != actual:
            self.diffs.append(f"{what}: calculator {expected!r}, reading {actual!r}")

    def differ(self, what, text):
        self.checked += 1
        self.diffs.append(f"{what}: {text}")

    def run(self):
        self.totals()
        self.tables()
        self.distributions()
        self.hours()
        self.windows()
        self.apart()
        self.coverage()
        self.detail_rows()
        self.archives()
        for d in self.diffs:
            print("DIFF " + d)
        print(f"compared {self.checked} figures and verdicts; {len(self.diffs)} differences")
        return 1 if self.diffs else 0

    def totals(self):
        t = self.e["totals"]
        m = re.search(r"Raw requests (\d+); free requests (\d+); charged REST units (\d+); GraphQL points (\d+); "
                      r"GraphQL requests of unknown cost (\d+); requests of unproven charge (\d+) with a justified "
                      r"upper bound and (\d+) unknown-charge requests with none\.", self.text)
        b = re.search(r"Bound: the justified upper bounds of those (\d+) requests total (\d+) units", self.text)
        u = re.search(r"Requests of unknown time: (\d+)\.", self.text)
        if not (m and b and u):
            self.differ("totals", "the reading prints no totals, bound or unknown-time line")
            return
        for name, value in zip(("raw_requests", "free_requests", "charged_rest_units", "graphql_points",
                                "graphql_unknown_cost", "bounded_requests", "unknown_charge_requests"), m.groups()):
            self.check(f"totals.{name}", t[name], int(value))
        self.check("totals.bounded_requests (bound line)", t["bounded_requests"], int(b.group(1)))
        self.check("totals.bounded_units", t["bounded_units"], int(b.group(2)))
        self.check("requests of unknown time", self.e["unknown_time_requests"], int(u.group(1)))

    def tables(self):
        for name, header in (("by_workflow_budget", ["Workflow", "Budget", "Requests", "Per merged change"]),
                             ("by_workflow", ["Workflow", "Requests", "Per merged change"]),
                             ("by_budget", ["Budget", "Requests", "Per merged change"])):
            found = tables_after(self.lines, header)
            if not found:
                self.differ(name, "table missing from the reading")
                continue
            width = len(header) - 2
            actual = {tuple(r[:width]): (r[width], r[width + 1]) for r in found[0]}
            expected = {tuple(r["key"]): (str(r["requests"]), r["per_merged_change"] or "n/a") for r in self.e[name]}
            for key in sorted(set(actual) | set(expected)):
                exp, act = expected.get(key), actual.get(key)
                if exp is None or act is None:
                    self.check(f"{name} row {' / '.join(key)}", exp, act)
                    continue
                self.check(f"{name} {' / '.join(key)} requests", int(exp[0]), number(act[0]))
                self.check(f"{name} {' / '.join(key)} per merged change", exp[1], act[1].replace(",", ""))

    def distributions(self):
        for scope, title, label in (("per_run_attempt", "### Requests per run attempt", "run attempts"),
                                    ("per_job", "### Requests per job", "jobs")):
            lines = subsection(self.lines, title)
            dist = tables_after(lines, ["Workflow", "job_key", "Count", "Median", "90th percentile", "Most"])
            top = tables_after(lines, ["Workflow", "job_key", f"Ten {label} with most requests", "Requests"])
            if not dist or not top:
                self.differ(scope, "table missing from the reading")
                continue
            actual = {(r[0], r[1]): [number(x) for x in r[2:6]] for r in dist[0]}
            expected = {(d["workflow"], d["job_key"]): [d["count"], d["median"], d["p90"], d["most"]]
                        for d in self.e[scope]["distribution"]}
            for key in sorted(set(actual) | set(expected)):
                self.check(f"{scope} {key[1]} count/median/p90/most", expected.get(key), actual.get(key))
            actual = {(r[0], r[1], r[2]): number(r[3]) for r in top[0]}
            expected = {(d["workflow"], d["job_key"], d["identity"]): d["requests"] for d in self.e[scope]["top"]}
            for key in sorted(set(actual) | set(expected)):
                self.check(f"{scope} top {key[2]}", expected.get(key), actual.get(key))

    @staticmethod
    def resource_key(cell):
        return None if cell in ("None", "UNKNOWN", "none", "", "n/a") or cell.startswith("UNKNOWN") else cell

    def none_cells(self, what, cells):
        for name, cell in cells:
            if cell == "None":
                self.differ(f"{what} {name}", "the reading prints Python's None where the contract's null (no such "
                                              "header in the answers) must stay an explicit, named unknown")

    def hours(self):
        lines = subsection(self.lines, "### Lowest remaining per UTC hour")
        found = tables_after(lines, ["Budget", "Resource", "UTC hour", "Remaining", "Reset", "Answers of unknown time"])
        if not found:
            self.differ("hours", "table missing from the reading")
            return
        actual = {}
        for r in found[0]:
            actual[(r[0], self.resource_key(r[1]), r[2])] = r
        expected = {(h["budget"], h["resource"], h["hour"]): h for h in self.e["hours"]}
        for key in sorted(set(actual) | set(expected), key=str):
            what = f"hour {key[0]} {key[1]} {key[2]}"
            h, r = expected.get(key), actual.get(key)
            if h is None or r is None:
                self.check(what + " row", None if h is None else "present", None if r is None else "present")
                continue
            self.none_cells(what, (("resource", r[1]), ("remaining", r[3])))
            m = re.match(r"(\d+)", r[3])
            self.check(what + " remaining", h["remaining"], int(m.group(1)) if m else None)
            if h["unknown_time"] is not None and h["remaining"] is not None:
                self.check(what + " remaining label", True, "(known-time answers only)" in r[3])
            self.check(what + " resets", h["resets"], sorted(int(x) for x in r[4].split(", ") if x))
            u = h["unknown_time"]
            if u is None:
                self.check(what + " answers of unknown time", "none", r[5])
            else:
                m = re.match(r"incomplete; answers of unknown time that may fall in it: (\d+) \(lowest remaining "
                             r"(\S+?)\)", r[5])
                self.check(what + " answers of unknown time",
                           [str(u["answers"]), "UNKNOWN" if u["remaining"] is None else str(u["remaining"])],
                           list(m.groups()) if m else r[5])

    def windows(self):
        lines = subsection(self.lines, "### Rate windows")
        header = ["Budget", "Resource", "Reset", "Coverage", "Remaining", "Highest used",
                  "Explained units up to that answer", "Unexplained units", "Answers of unknown time",
                  "Known-time answers only", "Completeness gaps"]
        found = tables_after(lines, header)
        if not found:
            self.differ("rate windows", "table missing from the reading")
            return
        actual = {(r[0], self.resource_key(r[1]), number(r[2])): r for r in found[0]}
        expected = {(w["budget"], w["resource"], w["reset"]): w for w in self.e["windows"]}
        for key in sorted(set(actual) | set(expected), key=str):
            what = f"window {key[0]} {key[1]} reset {key[2]}"
            w, r = expected.get(key), actual.get(key)
            if w is None or r is None:
                self.check(what + " row", None if w is None else "present", None if r is None else "present")
                continue
            self.none_cells(what, (("resource", r[1]), ("remaining", r[4]), ("highest used", r[5])))
            self.check(what + " coverage", w["coverage"], r[3])
            for name, col in (("remaining", 4), ("highest_used", 5), ("explained", 6), ("unexplained", 7)):
                value, cell = w[name], r[col]
                if value is None:
                    self.check(f"{what} {name}", "no value", cell if re.fullmatch(r"-?\d+", cell) else "no value")
                else:
                    self.check(f"{what} {name}", str(value), cell)
            u = w["unknown_time"]
            self.check(what + " answers of unknown time",
                       "none" if u is None else f"{u['answers']} (lowest remaining "
                       f"{'UNKNOWN' if u['remaining'] is None else u['remaining']}); time order unproven", r[8])
            k = w["known_time"]
            if k is None:
                exp = "n/a: every answer's time is known"
            elif k["highest_used"] is None:
                exp = f"known-time answers only ({k['answers']}): none with x-ratelimit-used"
            else:
                exp = (f"known-time answers only ({k['answers']}): highest used {k['highest_used']}, explained "
                       f"{k['explained']} up to it, unexplained {k['unexplained']}")
            self.check(what + " known-time answers only", exp, r[9])
            named = sorted({"/".join(m) for m in re.findall(r"run (\d+) attempt (\d+) job (\d+|UNKNOWN):", r[10])})
            self.check(what + " completeness gaps (jobs)", w["gap_jobs"], named)

    def apart(self):
        lines = subsection(self.lines, "### Answers of unknown time with no reset")
        found = tables_after(lines, ["Budget", "Resource", "Answers of unknown time", "Lowest remaining"])
        actual = {(r[0], self.resource_key(r[1])): r for r in (found[0] if found else [])}
        if not found and "None." not in lines:
            self.differ("unknown-time answers with no reset", "neither a table nor None.")
        expected = {(a["budget"], a["resource"]): a for a in self.e["unknown_time_no_reset"]}
        for key in sorted(set(actual) | set(expected), key=str):
            a, r = expected.get(key), actual.get(key)
            self.check(f"unknown-time answers with no reset {key}",
                       None if a is None else [str(a["answers"]), "UNKNOWN" if a["remaining"] is None
                                               else str(a["remaining"])],
                       None if r is None else [r[2], r[3]])

    def coverage(self):
        lines = subsection(self.lines, "### Coverage")
        attempts = {m.groups() for l in lines
                    for m in [re.match(r"- UNKNOWN run (\d+) attempt (\d+): request total UNKNOWN", l)] if m}
        for a in self.e["run_attempts"]:
            key = (a["run_id"], a["run_attempt"])
            self.check(f"run {key[0]} attempt {key[1]} named UNKNOWN", not a["complete"], key in attempts)
        unknown_runs = {m.group(1) for l in lines for m in [re.match(r"- UNKNOWN run (\d+): ", l)] if m}
        for rid in self.e["runs_without_readable_record"]:
            self.check(f"run {rid} with no readable record named UNKNOWN by id", True, rid in unknown_runs)
        jobs, timing = {}, {}
        for l in lines:
            m = re.match(r"- run (\d+) attempt (\d+) job (\d+|UNKNOWN) \((.*?)\): (complete observations|UNKNOWN: .*)\.$", l)
            if m:
                jobs.setdefault((m.group(1), m.group(2), m.group(3)), []).append((m.group(4), m.group(5)))
            m = re.match(r"  - run (\d+) attempt (\d+) job (\d+|UNKNOWN) \((.*?)\): timing (.*)\.$", l)
            if m:
                timing.setdefault((m.group(1), m.group(2), m.group(3)), []).append((m.group(4), m.group(5)))
        seen = collections.Counter()
        for j in self.e["jobs"]:
            key = (j["run_id"], j["run_attempt"], j["job_id"] or "UNKNOWN")
            what = f"job {'/'.join(key)} ({j['job_key']})"
            got = jobs.get(key, [])
            if seen[key] >= len(got):
                self.check(what + " coverage line", "present", None)
                continue
            job_key, text = got[seen[key]]
            tim = timing.get(key, [])[seen[key]][1] if seen[key] < len(timing.get(key, [])) else None
            seen[key] += 1
            verdict = "complete" if text == "complete observations" else "UNKNOWN"
            self.check(what + " verdict", j["verdict"], verdict)
            for refused in j["refused_ids"]:
                self.check(f"{what} names refused id {refused}", True, refused in text)
            groups = collections.defaultdict(list)
            for n in j["named_lines"]:
                groups[n["group"]].append(n)
            for group, places in groups.items():
                hit = any(re.search(rf"archive file {n['member_index']} \(\"(?:[^\"\\]|\\.)*\"\) line {n['line']}\b",
                                    text) for n in places)
                where = " or ".join(f"archive file {n['member_index']} line {n['line']}" for n in places)
                self.check(f"{what} names {where} ({places[0]['why']})", True, hit)
            t = j["timing"]
            if tim is None:
                self.check(what + " timing line", "present", None)
                continue
            if t["status"] == "complete":
                bases = t["bases"]
                exp = ("complete (" + ", ".join(f"{bases[b]} {b}" for b in ("anchor", "utc_fallback", "absent")
                                               if bases.get(b)) + ")") if bases else "complete (no request events)"
                self.check(what + " timing", exp, tim)
            else:
                self.check(what + " timing", "UNKNOWN", tim.split(":", 1)[0])
        for key, got in jobs.items():
            extra = len(got) - seen[key]
            if extra > 0:
                self.check(f"job {'/'.join(key)} coverage lines", seen[key], len(got))

    def detail_rows(self):
        by_key = collections.defaultdict(list)
        for row in self.detail:
            if row["kind"] == "job":
                by_key[(row["run"], row["attempt"], row["job_id"])].append(row)
        seen = collections.Counter()
        for j in self.e["jobs"]:
            key = (j["run_id"], j["run_attempt"], j["job_id"] or "UNKNOWN")
            what = f"detail job {'/'.join(key)}"
            rows = by_key.get(key, [])
            if seen[key] >= len(rows):
                self.check(what + " row", "present", None)
                continue
            row = rows[seen[key]]
            seen[key] += 1
            complete = j["verdict"] == "complete"
            self.check(what + " coverage", "complete" if complete else "not complete",
                       "complete" if row["coverage"] == "complete" else "not complete")
            self.check(what + " request_count", str(j["observed_requests"]) if complete else "UNKNOWN",
                       row["request_count"])
            self.check(what + " observed_request_count",
                       "UNKNOWN (conflicting content)" if j["invalid"] else str(j["observed_requests"]),
                       row["observed_request_count"])
            budgets = [dict(budget_owner_id=b["budget_owner_id"], budget_owner_kind=b["budget_owner_kind"],
                            requests=b["requests"], resource=b["resource"]) for b in j["requests_by_budget_resource"]]
            self.check(what + " observed requests by budget and resource", sorted(budgets, key=str),
                       json_cell(row["observed_requests_by_budget_resource"]))
            if complete:
                self.check(what + " requests_by_budget_resource", sorted(budgets, key=str),
                           json_cell(row["requests_by_budget_resource"]))
                self.check(what + " graphql_points", str(j["graphql_points"]), row["graphql_points"])
            else:
                self.check(what + " requests_by_budget_resource", "UNKNOWN", row["requests_by_budget_resource"])
            self.check(what + " timing", j["timing"]["status"], "complete" if row["timing"] == "complete" else "UNKNOWN")
        for key, rows in by_key.items():
            if len(rows) > seen[key]:
                self.check(f"detail job {'/'.join(key)} rows", seen[key], len(rows))
        attempts = {(r["run"], r["attempt"]): r for r in self.detail if r["kind"] == "run_attempt"}
        for a in self.e["run_attempts"]:
            key = (a["run_id"], a["run_attempt"])
            row = attempts.get(key)
            if row is None:
                self.check(f"detail run attempt {'/'.join(key)} row", "present", None)
                continue
            self.check(f"detail run attempt {'/'.join(key)} request_count",
                       str(a["observed_requests"]) if a["complete"] else "UNKNOWN", row["request_count"])
            if row["observed_request_count"].isdigit():
                self.check(f"detail run attempt {'/'.join(key)} observed_request_count", a["observed_requests"],
                           int(row["observed_request_count"]))

    def archives(self):
        lines = subsection(self.lines, "### Log archives")
        found = tables_after(lines, ["Run", "Attempt", "Inventoried jobs", "Archive", "Bytes", "SHA-256", "Files",
                                     "Files joined", "Record files joining no job", "Ambiguous files",
                                     "Jobs' own logs"])
        actual = {r[5]: r for r in (found[0] if found else [])}
        for a in self.e["archives"]:
            if not a["source"].endswith(".zip"):
                continue
            r = actual.get(a["sha256"])
            if r is None:
                self.check(f"archive {a['sha256'][:12]} row", "present", None)
                continue
            self.check(f"archive {a['sha256'][:12]} files / joined / joining no job / ambiguous",
                       [a["files"], a["files_joined"], a["record_files_joining_no_job"], a["ambiguous_files"]],
                       [number(r[6]), number(r[7]), number(r[8]), number(r[9])])


# ------------------------------------------------------------------------------------------------ main
def main(argv):
    if argv and argv[0] == "--extract" and len(argv) > 1:
        extract(argv[1:])
        return 0
    if argv and argv[0] == "--inventory" and len(argv) > 2:
        build_inventory(argv[1:])
        return 0
    if argv and argv[0] == "--compare" and len(argv) == 4:
        return Compare(*argv[1:]).run()
    args, start, end = [], None, None
    it = iter(argv)
    for a in it:
        if a == "--start":
            start = next(it, None)
        elif a == "--end":
            end = next(it, None)
        else:
            args.append(a)
    if len(args) != 3 or not re.fullmatch(r"[0-9]+", args[2]) or (start is None) != (end is None):
        print(__doc__, file=sys.stderr)
        return 2
    Totals(args[0], args[1], int(args[2]), start, end).report()
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
