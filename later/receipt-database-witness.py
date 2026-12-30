#!/usr/bin/env python3
import argparse
import datetime
import hashlib
import ipaddress
import json
import os
from pathlib import Path
import posixpath
import re
import shlex
import subprocess
import sys
from urllib.parse import parse_qsl, unquote, urlsplit


SCHEMA_VERSION = 2
# The watcher asks every 30 seconds; a query may take a while under load.
LONGEST_GAP_S = 90
IDENTITY_FIELDS = ("systemIdentifier", "postmasterStart", "dataDirectory", "port")
SETTINGS = ("fsync", "full_page_writes", "synchronous_commit")
SERVER_SQL = """json_build_object(
  'systemIdentifier', (pg_control_system()).system_identifier::text,
  'postmasterStart', to_char(pg_postmaster_start_time() AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"'),
  'dataDirectory', current_setting('data_directory'),
  'address', host(inet_server_addr()), 'port', inet_server_port())"""
SERVER_PROGRAM = r"""set -eu
export LC_ALL=C
data=$1
[ -d "$data" ]
resolved=$(CDPATH= cd -P "$data" && pwd -P)
wal=$(CDPATH= cd -P "$data/pg_wal" && pwd -P)
printf '%s\n' RECEIPT_DATABASE_WITNESS_V1 DATA_DIRECTORY "$data" RESOLVED_DATA_DIRECTORY "$resolved" RESOLVED_WAL_DIRECTORY "$wal" DF
command df -PT "$data"
printf '%s\n' FINDMNT
if command -v findmnt >/dev/null 2>&1; then
  command findmnt -n -T "$resolved" -o SOURCE,FSTYPE,TARGET,OPTIONS
else
  printf '%s\n' UNAVAILABLE
fi
printf '%s\n' MOUNTINFO
cat /proc/self/mountinfo
printf '%s\n' END_RECEIPT_DATABASE_WITNESS_V1
"""
SHOW_SQL = "\n".join(f"SHOW {key}\n\\gset receipt_" for key in ("data_directory", *SETTINGS))
METADATA_SQL = """json_build_object(
  'at', clock_timestamp(), 'database', current_database(),
  'server', """ + SERVER_SQL + """,
  'shownDataDirectory', :'receipt_data_directory',
  'settings', json_build_object(
    'fsync', :'receipt_fsync', 'full_page_writes', :'receipt_full_page_writes',
    'synchronous_commit', :'receipt_synchronous_commit'))"""


class WitnessError(ValueError):
    pass


def require(condition, reason):
    if not condition:
        raise WitnessError(reason)


def timestamp(value):
    require(isinstance(value, str), "missing timestamp")
    try:
        parsed = datetime.datetime.fromisoformat(value.replace("Z", "+00:00"))
    except ValueError:
        raise WitnessError("unparseable timestamp") from None
    require(parsed.tzinfo is not None, "timestamp has no timezone")
    return parsed


def absolute_path(value):
    require(isinstance(value, str) and value.startswith("/") and not value.startswith("//"), "missing absolute server path")
    require(posixpath.normpath(value) == value and not any(ord(char) < 32 or ord(char) == 127 for char in value), "noncanonical server path")
    return value


def runner_dsn(value):
    require(isinstance(value, str) and value, "dedicated runner database URL is missing")
    try:
        parsed = urlsplit(value)
        port = parsed.port
        query = parse_qsl(parsed.query, keep_blank_values=True, strict_parsing=True)
    except ValueError:
        raise WitnessError("dedicated runner database URL is malformed") from None
    require(parsed.scheme in ("postgres", "postgresql") and parsed.hostname in ("localhost", "127.0.0.1", "::1")
            and port == 5432 and parsed.username == "postgres" and unquote(parsed.path) == "/postgres" and not parsed.fragment,
            "database URL is not the dedicated loopback runner maintenance database")
    require(query == [("sslmode", "disable")], "unexpected database URL connection options")
    return parsed


def json_query(sql, connection):
    env = {"PATH": os.environ.get("PATH", "/usr/bin:/bin"), "LC_ALL": "C", "PGCONNECT_TIMEOUT": "10",
           "PGHOST": connection.hostname, "PGPORT": str(connection.port), "PGUSER": connection.username,
           "PGPASSWORD": unquote(connection.password or ""), "PGDATABASE": "postgres", "PGSSLMODE": "disable"}
    result = subprocess.run(["psql", "-XAtq", "-v", "ON_ERROR_STOP=1", "-f", "-"], input=sql, text=True, capture_output=True, env=env)
    if result.returncode != 0:
        print(result.stderr, end="", file=sys.stderr)
    require(result.returncode == 0, "server-side PostgreSQL witness query failed")
    try:
        row = json.loads(result.stdout)
    except json.JSONDecodeError:
        raise WitnessError("PostgreSQL witness query returned unparseable JSON") from None
    require(isinstance(row, dict), "PostgreSQL witness query returned no object")
    return row


def sql_literal(value):
    return "'" + value.replace("'", "''") + "'"


def metadata_valid(row):
    require(isinstance(row, dict) and isinstance(row.get("server"), dict) and isinstance(row.get("settings"), dict), "missing database metadata")
    timestamp(row.get("at"))
    server = row["server"]
    absolute_path(server.get("dataDirectory"))
    require(isinstance(server.get("systemIdentifier"), str) and re.fullmatch(r"[1-9][0-9]*", server["systemIdentifier"]) is not None, "missing PostgreSQL system identifier")
    require(timestamp(server.get("postmasterStart")) <= timestamp(row["at"]), "server observation predates PostgreSQL startup")
    try:
        loopback = ipaddress.ip_address(server.get("address", "")).is_loopback
    except ValueError:
        loopback = False
    require(loopback and server.get("port") == 5432, "metadata is not from the dedicated loopback runner server")
    require(isinstance(row.get("database"), str) and row["database"], "missing observed database name")
    require(all(row["settings"].get(key) == "on" for key in SETTINGS), "PostgreSQL durability settings are not all on")
    return server


def same_server(left, right):
    return all(left.get(key) == right.get(key) for key in IDENTITY_FIELDS)


def mount_unescape(value):
    require(re.search(r"\\(?![0-7]{3})", value) is None, "unparseable mount escape")
    return re.sub(r"\\([0-7]{3})", lambda match: chr(int(match.group(1), 8)), value)


def covers(directory, target):
    return directory == target or directory.startswith(target.rstrip("/") + "/")


def parse_program(lines, data_directory):
    require(isinstance(lines, list) and all(isinstance(line, str) for line in lines), "missing server-side program output")
    require(len(lines) >= 14 and lines[:2] == ["RECEIPT_DATABASE_WITNESS_V1", "DATA_DIRECTORY"]
            and lines[2] == data_directory and lines[3] == "RESOLVED_DATA_DIRECTORY" and lines[5] == "RESOLVED_WAL_DIRECTORY" and lines[7] == "DF"
            and lines[-1] == "END_RECEIPT_DATABASE_WITNESS_V1", "server-side program has the wrong data directory or framing")
    resolved, wal = absolute_path(lines[4]), absolute_path(lines[6])
    require(wal == resolved + "/pg_wal", "the write-ahead log is outside the data directory")
    require(lines.count("FINDMNT") == 1 and lines.count("MOUNTINFO") == 1, "ambiguous server-side program sections")
    findmnt_at, mountinfo_at = lines.index("FINDMNT"), lines.index("MOUNTINFO")
    require(8 < findmnt_at < mountinfo_at < len(lines) - 1, "missing filesystem program section")
    df_lines = lines[8:findmnt_at]
    require(len(df_lines) == 2 and df_lines[0].split() == ["Filesystem", "Type", "1024-blocks", "Used", "Available", "Capacity", "Mounted", "on"], "unparseable server df header")
    fields = df_lines[1].split()
    require(len(fields) == 7 and all(re.fullmatch(r"[0-9]+", part) for part in fields[2:5])
            and re.fullmatch(r"[0-9]+%", fields[5]) is not None, "unparseable server df row")
    df = {"source": fields[0], "filesystem": fields[1], "target": absolute_path(fields[6])}
    findmnt = lines[findmnt_at + 1:mountinfo_at]
    require(bool(findmnt) and (findmnt == ["UNAVAILABLE"] or all(line.strip() for line in findmnt)), "missing findmnt availability record")
    mounts = []
    for line in lines[mountinfo_at + 1:-1]:
        split = line.split(" - ")
        require(len(split) == 2, "unparseable server mountinfo separator")
        left, right = split[0].split(), split[1].split()
        require(len(left) >= 6 and len(right) == 3 and all(part.isdigit() for part in left[:2])
                and re.fullmatch(r"[0-9]+:[0-9]+", left[2]) is not None, "unparseable server mountinfo record")
        target = absolute_path(mount_unescape(left[4]))
        require(not covers(target, wal), "the write-ahead log is on a mount of its own")
        if covers(resolved, target):
            mounts.append({"target": target, "filesystem": right[0], "source": mount_unescape(right[1]),
                           "majorMinor": left[2], "root": mount_unescape(left[3]), "record": line})
    require(bool(mounts), "no server mount covers the actual data directory")
    longest = max(len(mount["target"]) for mount in mounts)
    selected = [mount for mount in mounts if len(mount["target"]) == longest]
    require(len(selected) == 1, "ambiguous covering server mount")
    mount = selected[0]
    require(all(df[key] == mount[key] for key in ("source", "filesystem", "target")), "server df and covering mountinfo disagree")
    require(df["filesystem"].lower() not in ("tmpfs", "ramfs", "devtmpfs")
            and df["source"].lower() not in ("tmpfs", "ramfs", "devtmpfs"), "database data directory is memory-backed")
    require(covers(resolved, df["target"]), "server df target does not cover the actual data directory")
    return {"dataDirectory": data_directory, "resolvedDataDirectory": resolved, "df": df,
            "coveringMount": mount, "findmnt": findmnt, "mountEvidence": "server df -PT plus server /proc/self/mountinfo"}


def validate_witness(witness):
    require(isinstance(witness, dict) and witness.get("schemaVersion") == SCHEMA_VERSION
            and witness.get("route") == "postgresql-server-copy-from-program", "missing supported server-side database witness")
    require(isinstance(witness.get("helperSha256"), str) and re.fullmatch(r"[0-9a-f]{64}", witness["helperSha256"]) is not None, "missing witness helper source hash")
    before, after = witness.get("before"), witness.get("after")
    first, last = metadata_valid(before), metadata_valid(after)
    require(before["database"] == after["database"] == "postgres", "witness did not use the dedicated maintenance database")
    require(before.get("shownDataDirectory") == first["dataDirectory"] and after.get("shownDataDirectory") == last["dataDirectory"], "SHOW data_directory differs from server identity")
    require(same_server(first, last), "database server changed during witness capture")
    require(timestamp(before["at"]) <= timestamp(after["at"]), "database capture timestamps are reversed")
    captured = timestamp(witness.get("capturedAt"))
    require(timestamp(after["at"]) <= captured, "database capture completed before its server observation")
    filesystem = parse_program(witness.get("programLines"), last["dataDirectory"])
    return {"valid": True, "server": last, "settings": after["settings"], "capturedAt": witness["capturedAt"], **filesystem}


def validate_sample(sample, witness):
    server = metadata_valid(sample)
    require(sample["database"] != "postgres", "observed session used the maintenance database")
    require(same_server(server, witness["after"]["server"]), "observed session database is on another PostgreSQL server")
    require(timestamp(sample["at"]) >= timestamp(witness["capturedAt"]), "session observation predates the database witness")
    require(isinstance(sample.get("paths"), list), "session observation has no paths")


def save(path, payload):
    descriptor = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    with os.fdopen(descriptor, "w") as file:
        json.dump(payload, file, separators=(",", ":"))
        file.write("\n")


def load(path):
    return json.loads(Path(path).read_text())


def capture(args):
    connection = runner_dsn(os.environ.get("LEGION_TEST_PG_DSN"))
    before = json_query(SHOW_SQL + "\nSELECT " + METADATA_SQL + ";\n", connection)
    require(isinstance(before.get("server"), dict), "missing initial server identity")
    data_directory = absolute_path(before["server"].get("dataDirectory"))
    save(args.out, {"schemaVersion": SCHEMA_VERSION, "valid": False, "before": before, "error": "database witness capture did not complete"})
    program = shlex.join(["/bin/sh", "-c", SERVER_PROGRAM, "receipt-database-witness", data_directory])
    sql = ("BEGIN;\nSET LOCAL standard_conforming_strings = on;\n" + SHOW_SQL + "\n"
           "CREATE TEMP TABLE receipt_database_program (seq bigint GENERATED ALWAYS AS IDENTITY, line text) ON COMMIT DROP;\n"
           "COPY pg_temp.receipt_database_program (line) FROM PROGRAM " + sql_literal(program)
           + " WITH (FORMAT csv, DELIMITER E'\\x1f', QUOTE E'\\x1e');\n"
           "SELECT json_build_object('metadata', " + METADATA_SQL
           + ", 'programLines', (SELECT json_agg(line ORDER BY seq) FROM pg_temp.receipt_database_program));\nROLLBACK;\n")
    observed = json_query(sql, connection)
    witness = {"schemaVersion": SCHEMA_VERSION, "route": "postgresql-server-copy-from-program",
               "helperSha256": hashlib.sha256(Path(__file__).read_bytes()).hexdigest(), "before": before,
               "after": observed.get("metadata"), "programLines": observed.get("programLines"),
               "capturedAt": datetime.datetime.now(datetime.timezone.utc).isoformat()}
    save(args.out, witness)
    validate_witness(witness)


def validate(args):
    result = {"valid": False, "samplesChecked": 0, "samplesProvided": 0, "failedSamples": 0}
    try:
        witness = load(args.witness)
        result.update(validate_witness(witness))
        result["valid"] = False
        require(isinstance(args.source_sha256, str) and re.fullmatch(r"[0-9a-f]{64}", args.source_sha256) is not None, "manifest has no database witness helper hash")
        require(hashlib.sha256(Path(args.helper).read_bytes()).hexdigest() == args.source_sha256 == witness["helperSha256"], "database witness helper bytes differ from the manifest")
        require(timestamp(witness["capturedAt"]) <= timestamp(args.driver_started_at), "database witness was not captured before the driver")
        lines = Path(args.samples).read_text().splitlines()
        require(bool(lines) and all(line.strip() for line in lines), "missing or empty session database observations")
        result["samplesProvided"] = len(lines)
        window_start = timestamp(args.window_started_at)
        require(args.window_ms > 0, "the measured window has no length")
        window_end = window_start + datetime.timedelta(milliseconds=args.window_ms)
        seen = []
        for line in lines:
            row = json.loads(line)
            require(isinstance(row, dict), "unparseable session database observation")
            if row.get("paths") is None:
                result["failedSamples"] += 1
                continue
            validate_sample(row, witness)
            result["samplesChecked"] += 1
            seen.append(timestamp(row["at"]))
        require(result["samplesChecked"] > 0, "no actual session database matched the server witness")
        inside = sorted(at for at in seen if window_start <= at <= window_end)
        points = [window_start, *inside, window_end]
        gap = max((later - earlier).total_seconds() for earlier, later in zip(points, points[1:]))
        result.update({"samplesInWindow": len(inside), "longestGapSeconds": gap, "windowStartedAt": args.window_started_at, "windowMs": args.window_ms})
        require(len(inside) > 0 and gap <= LONGEST_GAP_S, "the server was not observed throughout the measured window")
        result["valid"] = True
    except (WitnessError, OSError, ValueError, KeyError, TypeError) as error:
        result["valid"] = False
        result["error"] = str(error) if isinstance(error, WitnessError) else "missing or unparseable database witness evidence"
    save(args.out, result)
    return 0 if result["valid"] else 1


def main():
    parser = argparse.ArgumentParser()
    commands = parser.add_subparsers(dest="command", required=True)
    capture_parser = commands.add_parser("capture")
    capture_parser.add_argument("--out", required=True)
    commands.add_parser("server-sql")
    validate_parser = commands.add_parser("validate")
    for option in ("witness", "samples", "driver-started-at", "source-sha256", "helper", "out"):
        validate_parser.add_argument("--" + option, required=True)
    validate_parser.add_argument("--window-started-at", required=True)
    validate_parser.add_argument("--window-ms", required=True, type=float)
    args = parser.parse_args()
    if args.command == "server-sql":
        print(SERVER_SQL)
        return 0
    if args.command == "validate":
        return validate(args)
    try:
        capture(args)
        return 0
    except (WitnessError, OSError, ValueError, KeyError, TypeError) as error:
        reason = str(error) if isinstance(error, WitnessError) else "server-side database witness capture failed"
        if not Path(args.out).exists():
            save(args.out, {"schemaVersion": SCHEMA_VERSION, "valid": False, "error": reason})
        print("database witness capture rejected: " + reason + "; no workload is qualified", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
