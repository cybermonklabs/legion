#!/usr/bin/env bash
# Credential non-disclosure checks for `go-cpu-exec.py` and `pg-service-readings.py`.
# Each case uses a stand-in `pg-counters` and verifies that neither argv, serialized wrapper rows
# nor service-reading stdout expose ://, @ or the password.
#
# Captured runner inputs and their original capture methods:
# files are under testdata/go-cpu/, with provenance in .github/ci-notes/ci-database-cost.md#captured-cpu-input-provenance, captured on 2026-11-28:
#
#   lscpu-140585658657.txt
#       gh api --allow-escape-sequences repos/cybermonklabs/legion/actions/jobs/140585658657/logs
#       | tr -d '\033' | cut -c30-
#     the output lines of that probe job's `nproc; lscpu | sed -n '1,20p'` step on
#     ubuntu-24.04-arm, nproc's 4 and lscpu's first 20 lines, without their timestamps.
#   raw-runner-facts-140938293854.txt
#     the same read of the log of envoy-go-checks (ubuntu-24.04, x64) of run 46131638614: the lines
#     between `##[group]go-cpu raw runner facts` and the next `##[endgroup]`, as the runner shows
#     the ::group:: and ::endgroup:: that `start` prints, its lscpu output and /proc/cpuinfo.
#   go-test-events-140938293835/cpu/runner/
#     leg 5's lscpu.txt, cpuinfo.txt, stat-start.txt, stat-end.txt and
#     postgres-service.cpu.stat, from its artifact as .github/ci-notes/ci-database-cost.md#captured-cpu-input-provenance says.
#   cpu-stat-140938293848/
#       gh run download 46131638614 -R cybermonklabs/legion -n go-test-events-140938293848 -D <dir>
#     race-impossible's two cpu.stat files, of its service and its Postgres that preloads
#     pg_stat_statements, from that artifact's cpu/runner/.
#   log-140938293835.excerpt.txt, log-140938293848.excerpt.txt, log-140938293854.excerpt.txt
#     the `go-cpu` lines the three jobs' logs printed, the excerpts .github/ci-notes/ci-database-cost.md#captured-cpu-input-provenance
#     names, whose runner and usage lines are as captured.
#
# Run from anywhere: .github/scripts/go-cpu.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
wrapper="$script_dir/go-cpu-exec.py"

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'chmod -R u+rwx "$work" 2> /dev/null || true; rm -rf "$work"' EXIT
# The wrapper reads its directory from the kernel, which names it by its physical path, so the
# paths the cases expect are physical too.
work=$(cd "$work" && pwd -P)
cd "$work"
# No case reads a real server, and only the M4 cases, which set them, run a pg-counters.
unset DISPATCH_TEST_DATABASE_URL BROKER_TEST_DATABASE_URL LEGION_TEST_PG_DSN DISPATCH_BENCH_DATABASE_URL DISPATCH_PG_STAT_DATABASE_URL GO_CPU_PG_COUNTERS

# program <path>: writes this shell's stdin to <path> and makes it executable.
program() {
  cat > "$1"
  chmod +x "$1"
}

# run <command...>: runs <command> in this shell, so a wrapper it starts is a child of $$, with
# no stdin; its stdout goes to $work/stdout and its stderr to $work/stderr, byte for byte, and its
# status to $status.
run() {
  { "$@" < /dev/null > "$work/stdout" 2> "$work/stderr" && status=0 || status=$?; } 2> /dev/null
}

# row <dir> <expression> [<arg>...]: the value of a Python <expression> over the rows in <dir>:
# `rows`, the objects of its `*.json` files in name order; `r`, the one row when there is exactly
# one, else None; `names`, the name of every file in it, dot files too; and `a`, the <arg>s. A
# string prints as itself and anything else as JSON. A row that is not JSON, or an expression that
# cannot be read, prints `unreadable: <why>`, so it fails the check that reads it rather than
# ending this script.
row_reader='
import json, os, sys
try:
    where, a = sys.argv[1], sys.argv[3:]
    names = sorted(os.listdir(where)) if os.path.isdir(where) else []
    rows = []
    for name in names:
        if name.endswith(".json") and not name.startswith("."):
            with open(os.path.join(where, name), encoding="utf-8") as f:
                rows.append(json.load(f))
    r = rows[0] if len(rows) == 1 else None
    value = eval(sys.argv[2])
except Exception as e:
    value = "unreadable: %r" % (e,)
print(value if isinstance(value, str) else json.dumps(value))
'
row() { python3 -c "$row_reader" "$@"; }

# The M4 credential non-disclosure cases: their pg-counters is a stand-in that prints the line the
# real one printed in the pod against PostgreSQL 18.7.
m4_line='{"var":"LEGION_TEST_PG_DSN","vars":["LEGION_TEST_PG_DSN"],"server":"7715521568005943328","server_version_num":180007,"system_identifier":"7715521568005943328","instance_id":"fe7181c7d3a2","source":"pg_stat_checkpointer","num_timed":66,"num_requested":285,"num_done":291,"write_time":126040,"sync_time":291,"buffers_written":21598,"stats_reset":"2026-12-04 18:44:12.855244+00","read_s":0.020112}'
# Two servers' URLs, with a password this script searches for. No literal URL here holds a user,
# a password and an @.
m4_password="m4-password-$$"
at='@'
service_dsn="postgres://m4user:$m4_password${at}127.0.0.1:5432/m4?sslmode=disable"
second_dsn="postgres://m4user:$m4_password${at}127.0.0.1:5433/m4?sslmode=disable"

# standin <dir> <mode>: writes a stand-in pg-counters to <dir>/pg-counters.
standin() {
  mkdir -p "$1"
  printf '%s' "$2" > "$1/mode"
  printf '%s' "$m4_line" > "$1/line"
  program "$1/pg-counters" << 'EOF'
#!/usr/bin/env python3
import json, os, sys, time
here = os.path.dirname(os.path.abspath(sys.argv[0]))
def text(name):
    with open(os.path.join(here, name), encoding="utf-8") as f:
        return f.read()
mode, names = text("mode"), sys.argv[1:]
try:
    call = text("calls").count("\n")
except OSError:
    call = 0
with open(os.path.join(here, "calls"), "a", encoding="utf-8") as f:
    f.write(json.dumps({"argv": names, "set": [bool(os.environ.get(n)) for n in names], "environ": sorted(os.environ),
                        "pid": os.getpid(), "time": time.time(),
                        "binary_started": os.path.exists(os.path.join(here, "pid"))}) + "\n")
servers = {}
for name in names:
    servers.setdefault(os.environ.get(name, "").partition("@")[2].partition("/")[0], []).append(name)
for n, group in enumerate(servers.values()):
    line = dict(json.loads(text("line")), var=group[0], vars=group)
    if n:
        line["server"] = line["system_identifier"] = str(int(line["server"]) + n)
        line["instance_id"] = "%012x" % n
    line["num_requested"] += call
    line["num_done"] += call
    print(json.dumps(line))
EOF
}

# called <dir> <expression> [<arg>...]: the value of a Python <expression> over `calls`, the
# objects of the lines of <dir>/calls (none when it is absent), and `a`, the <arg>s, printed as
# row prints a value.
called_reader='
import json, os, sys
try:
    where, a = sys.argv[1], sys.argv[3:]
    calls = []
    if os.path.exists(os.path.join(where, "calls")):
        with open(os.path.join(where, "calls"), encoding="utf-8") as f:
            calls = [json.loads(line) for line in f]
    value = eval(sys.argv[2])
except Exception as e:
    value = "unreadable: %r" % (e,)
print(value if isinstance(value, str) else json.dumps(value))
'
called() { python3 -c "$called_reader" "$@"; }

# m4_binary <path>: writes a test binary to <path>, which writes its pid to the file its first
# argument names, prints a line to stdout and bytes with no newline after them to stderr, and
# exits with its second argument.
m4_binary() {
  program "$1" << 'EOF'
#!/usr/bin/env bash
echo $$ > "$1"
printf 'x.test out\n'
printf 'x.test err, no newline' >&2
exit "$2"
EOF
}

echo "case M4d: no argument pg-counters is given holds a URL, a DSN or a password, and its environment holds no DATABASE_COST_DIR or RUNNER_TEMP"
d="$work/m4d"
standin "$d/bin" read
m4_binary "$d/x.test"
mkdir -p "$d/runner"
run env -u GO_CPU_PARENT -u GO_CPU_DIR RUNNER_TEMP="$d/runner" DATABASE_COST_DIR="$d/cost" GO_CPU_PG_COUNTERS="$d/bin/pg-counters" \
  DISPATCH_TEST_DATABASE_URL="$service_dsn" BROKER_TEST_DATABASE_URL="$second_dsn" LEGION_TEST_PG_DSN="$service_dsn" DISPATCH_BENCH_DATABASE_URL="$second_dsn" DISPATCH_PG_STAT_DATABASE_URL="$second_dsn" \
  "$wrapper" "$d/x.test" "$d/bin/pid" 0
check "the wrapper exits 0, and pg-counters ran twice" "$(is "$status:$(called "$d/bin" 'len(calls)')" 0:2)"
check "each time its arguments were the five variables' names and nothing else" "$(called "$d/bin" 'all(c["argv"] == a for c in calls)' DISPATCH_TEST_DATABASE_URL BROKER_TEST_DATABASE_URL LEGION_TEST_PG_DSN DISPATCH_BENCH_DATABASE_URL DISPATCH_PG_STAT_DATABASE_URL)"
check "none of which holds ://, an @ or the password" "$(called "$d/bin" 'len(calls) == 2 and not any("://" in x or "@" in x or a[0] in x for c in calls for x in c["argv"])' "$m4_password")"
check "while each variable was set in its environment, for it to read" "$(called "$d/bin" 'len(calls) == 2 and all(all(c["set"]) for c in calls)')"
check "which held neither DATABASE_COST_DIR nor RUNNER_TEMP, so a pg-counters that links testdbcost writes no span file" "$(called "$d/bin" 'len(calls) == 2 and not any(n in c["environ"] for c in calls for n in ("DATABASE_COST_DIR", "RUNNER_TEMP"))')"
check "the row, under RUNNER_TEMP, holds both servers' readings and no ://, @ or password" "$(row "$d/runner/go-test-events/cpu" 'len(r["postgres"]) == 2 and not any(s in json.dumps(r) for s in ("://", "@", a[0]))' "$m4_password")"

echo "case M4i: pg-service-readings.py prints each server it read by its first variable and instance id and no credential"
service_readings="$script_dir/pg-service-readings.py"
d="$work/m4i"
standin "$d/bin" read
for phase in before after; do
  run env -u GO_CPU_DIR RUNNER_TEMP="$d/runner" DATABASE_COST_DIR="$d/cost" GO_CPU_PG_COUNTERS="$d/bin/pg-counters" \
    DISPATCH_TEST_DATABASE_URL="$service_dsn" BROKER_TEST_DATABASE_URL="$service_dsn" DISPATCH_PG_STAT_DATABASE_URL="$second_dsn" "$service_readings" "$phase"
  check "$phase: it exits 0 and prints the server's first variable and instance id, and no ://, @ or password" \
    "$(is "$status:$(contains "$(cat "$work/stdout")" "^pg-service $phase: DISPATCH_TEST_DATABASE_URL fe7181c7d3a2 "):$(grep -c -e '://' -e '@' -e "$m4_password" "$work/stdout" || true)" 0:true:0)"
done

summary "go-cpu-exec.py and pg-service-readings.py credential checks"
