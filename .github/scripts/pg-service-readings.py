#!/usr/bin/env python3
"""Read a CI job's own Postgres service right before its first test and right after its last.

    .github/scripts/pg-service-readings.py before
    ... the job's test steps ...
    .github/scripts/pg-service-readings.py after

Each run reads the servers that the job's variables name, the variables go-cpu-exec.py reads a
test binary's servers through (its PG_VARS: DISPATCH_TEST_DATABASE_URL, BROKER_TEST_DATABASE_URL,
LEGION_TEST_PG_DSN and DISPATCH_BENCH_DATABASE_URL), so it reads the service the job's test
binaries use and no server a test starts itself. It reads them with go-cpu-exec.py's own reader
(read_counters), as that wrapper reads a binary's servers: pg-counters, the first of
GO_CPU_PG_COUNTERS and $RUNNER_TEMP/pg-counters that is an executable file, given the names of the
variables that are set and never their values, with this process's environment less
DATABASE_COST_DIR and RUNNER_TEMP, its stderr dropped, within 10 s. pg-counters prints one line per
server, so variables that name one server give one line, which names each of them.

It writes the reading whole (go-cpu-exec.py's write_row) to
$RUNNER_TEMP/go-test-events/pg-service/<phase>.json, a directory of its own, so the job's upload of
go-test-events carries it and no reader takes it for go test events (a *.jsonl at the artifact's
top), a wrapper row (cpu/*.json) or a span file (database-cost/*.jsonl):

    {"v": 1, "phase": "before", "job": "<GITHUB_JOB>", "time": <epoch seconds>,
     "names": ["DISPATCH_TEST_DATABASE_URL", ...], "unread": null, "seconds": 0.021,
     "read_start": <epoch seconds>, "read_end": <epoch seconds>,
     "lines": [<pg-counters' line of each server>]}

time is when the reading started; names the variables that were set, in PG_VARS' order; lines
pg-counters' lines as it printed them, each a server's identity, its checkpoint counters and its
WAL insertion position (wal_insert_lsn), or the fixed reason it was not read; unread null, or why
there are no lines: `no reader` (no pg-counters, or one that cannot start, fails or prints no
line), `timeout` (it ran past its 10 s) or `no variable` (none of the variables is set, so nothing
was read); seconds the wall seconds the reading took. read_start and read_end keep the reader's
actual wall-clock boundaries when returned by read_counters; a path with no boundaries supplies
neither. It then prints one line for each server,
naming its first variable and its instance id and position, or why it has none, and never a URL.
.github/scripts/database_cost.py takes, from the two records, the bytes of log each server wrote
over the job's tests.

The script only measures, so it never fails the job: a reading it cannot take is written with its
reason, a file it cannot write is left unwritten, and it exits 0. Only a usage error exits 2: no
phase or another one, or no RUNNER_TEMP to write under. It writes nothing to $GITHUB_ENV or
$GITHUB_OUTPUT. Standard library only.
"""

import importlib.util
import os
import sys
import time
from pathlib import Path

# No __pycache__ beside the scripts this one loads.
sys.dont_write_bytecode = True

# go-cpu-exec.py, loaded by its path, since its hyphens keep it from an import: the variables it
# reads a test binary's servers through, its reader of them and its writer of a whole file, so the
# job's readings and a binary's are taken one way.
WRAPPER_SPEC = importlib.util.spec_from_file_location("go_cpu_exec", Path(__file__).with_name("go-cpu-exec.py"))
go_cpu_exec = importlib.util.module_from_spec(WRAPPER_SPEC)
WRAPPER_SPEC.loader.exec_module(go_cpu_exec)

PHASES = ("before", "after")
# The directory under $RUNNER_TEMP/go-test-events that holds the two readings.
DIRECTORY = "pg-service"
# The reason a reading was not taken where none of the variables is set.
NO_VARIABLE = "no variable"


def described(phase: str, reading: dict) -> list[str]:
    """The lines the step prints of a reading: one for each server, or the reason there is none."""
    if reading["unread"]:
        return [f"pg-service {phase}: not read: {reading['unread']}"]
    out = []
    for line in reading["lines"]:
        if "unread" in line:
            out.append(f"pg-service {phase}: {line['var']} not read: {line['unread']}")
        else:
            out.append(f"pg-service {phase}: {line['var']} {line.get('instance_id')} "
                       f"wal_insert_lsn {line.get('wal_insert_lsn') or 'none'}")
    return out


def main(argv: list[str]) -> int:
    if len(argv) != 1 or argv[0] not in PHASES:
        sys.stderr.write("pg-service-readings: usage: pg-service-readings.py before|after\n")
        return 2
    runner_temp = os.environ.get("RUNNER_TEMP")
    if not runner_temp:
        sys.stderr.write("pg-service-readings: RUNNER_TEMP is not set, so there is no go-test-events directory\n")
        return 2
    phase = argv[0]
    environment = go_cpu_exec.exec_environment()
    names = [name for name in go_cpu_exec.PG_VARS if environment.get(name.encode())]
    started = time.time()
    if names:
        reader_environment = {k: v for k, v in environment.items() if k not in go_cpu_exec.NOT_FOR_PG_COUNTERS}
        reading = go_cpu_exec.read_counters(go_cpu_exec.pg_counters(), names, reader_environment)
    else:
        reading = {"lines": [], "unread": NO_VARIABLE, "seconds": 0.0}
    record = {"v": 1, "phase": phase, "job": os.environ.get("GITHUB_JOB") or None, "time": round(started, 6),
              "names": names, "unread": reading["unread"], "seconds": round(reading["seconds"], 6),
              "lines": reading["lines"]}
    for key in ("read_start", "read_end"):
        if key in reading:
            record[key] = reading[key]
    try:
        go_cpu_exec.write_row(os.path.join(runner_temp, "go-test-events", DIRECTORY), phase, record)
    except OSError as error:
        print(f"pg-service {phase}: the reading was not written: {error.strerror}")
        return 0
    print("\n".join(described(phase, reading)))
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
