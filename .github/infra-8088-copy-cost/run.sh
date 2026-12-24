#!/usr/bin/env bash
# The measurement .github/workflows/infra-8088-copy-cost.yaml runs: the copy-cost series of
# copycost_*_test.go against CI's own //bazel/postgres:pg_server, once with the server's
# TEST_TMPDIR (and so its data directory) on the filesystem of Bazel's output base, where a test
# leg's service keeps it, and once on /dev/shm. COPY_COST_OUT names the directory the workflow
# uploads.
set -u
cd "${GITHUB_WORKSPACE:?}" || exit 3
OUT=${COPY_COST_OUT:?COPY_COST_OUT names no output directory}
W=$RUNNER_TEMP/copy-cost-work
HERE=$GITHUB_WORKSPACE/.github/infra-8088-copy-cost
# As the step 1 Job's --load 2 did: stress-ng holds the first two CPUs, and the server, the timer
# and the writers run on those same two, so the copies meet a loaded runner.
LOAD=2
mkdir -p "$OUT" "$W"
exec > >(tee -a "$OUT/run.log") 2>&1

facts() {
    local dir
    echo "== $(date -u +%FT%T.%NZ)"
    uname -a
    nproc
    lscpu
    free -m
    lsblk -o NAME,TYPE,SIZE,ROTA,MODEL
    for dir in "$@"; do
        echo "-- $dir"
        findmnt -T "$dir" -o TARGET,SOURCE,FSTYPE,SIZE,OPTIONS
        df -T "$dir"
    done
    sysctl vm.dirty_ratio vm.dirty_background_ratio vm.dirty_bytes vm.dirty_background_bytes vm.dirty_expire_centisecs vm.dirty_writeback_centisecs
    for pressure in io cpu memory; do
        printf 'pressure %s: ' "$pressure"
        cat "/proc/pressure/$pressure" 2>&1 | tr '\n' ' '
        echo
    done
}
facts "$GITHUB_WORKSPACE" "$RUNNER_TEMP" /dev/shm >"$OUT/runner.txt" 2>&1
cat "$OUT/runner.txt"

sudo apt-get update -qq && sudo DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends sysstat stress-ng || exit 3

BROKER=packages/envoy/internal/cipher/store/storetest
DISPATCH=packages/envoy/internal/dispatch/store/storetest
cp "$HERE/copycost_common_test.go" "$HERE/copycost_broker_test.go" "$BROKER/" || exit 3
cp "$HERE/copycost_common_test.go" "$HERE/copycost_dispatch_test.go" "$DISPATCH/" || exit 3
CPUS=$(nproc)
[ "$CPUS" -gt "$LOAD" ] || { echo "the runner has $CPUS CPUs, not more than the $LOAD that stress-ng holds"; exit 3; }
AFF=0-$((LOAD - 1))
OFF=$LOAD-$((CPUS - 1))
printf 'cpus=%s affinity=%s off=%s\n' "$CPUS" "$AFF" "$OFF" | tee "$OUT/affinity.txt"

(cd packages/envoy && go test -c -o "$W/broker-copycost.test" ./internal/cipher/store/storetest/ &&
    go test -c -o "$W/dispatch-copycost.test" ./internal/dispatch/store/storetest/) >"$OUT/go-build.txt" 2>&1
code=$?
cat "$OUT/go-build.txt"
[ "$code" = 0 ] || exit 3
bazel build --config=ci //bazel/postgres:pg_server >"$OUT/bazel-build.txt" 2>&1
code=$?
cat "$OUT/bazel-build.txt"
[ "$code" = 0 ] || exit 3
BIN=$(bazel info --config=ci bazel-bin) || exit 3
OUTPUT_BASE=$(bazel info --config=ci output_base) || exit 3
bazel shutdown

# The service as //bazel/postgres:server's itest_service starts it (bazel/postgres/defs.bzl): the
# pg_server executable with its runfiles, PORT, POSTGRES and LOCALE_CTYPE as runfiles paths,
# SCRAM_ITERATIONS=1, and a TEST_UNDECLARED_OUTPUTS_DIR that receives postgres-<port>.log.
EXE=$BIN/bazel/postgres/pg_server
RUN=$EXE.runfiles
POSTGRES=$(cd "$RUN" && find . -path '*/bin/postgres')
LOCALE_CTYPE=$(cd "$RUN" && find . -path '*/share/locale/C.utf8/LC_CTYPE')
[ -n "$POSTGRES" ] && [ "$(printf '%s\n' "$POSTGRES" | wc -l)" = 1 ] || { echo "the runfiles of $EXE hold not one bin/postgres: $POSTGRES"; exit 3; }
[ -n "$LOCALE_CTYPE" ] && [ "$(printf '%s\n' "$LOCALE_CTYPE" | wc -l)" = 1 ] || { echo "the runfiles of $EXE hold not one C.utf8/LC_CTYPE: $LOCALE_CTYPE"; exit 3; }
POSTGRES=${POSTGRES#./}
LOCALE_CTYPE=${LOCALE_CTYPE#./}
PGBIN=$(dirname "$RUN/$POSTGRES")
DISK_TMP=$(dirname "$OUTPUT_BASE")/infra-8088-copy-cost-tmp
{
    printf 'pg_server=%s\nRUNFILES_DIR=%s\nPOSTGRES=%s\nLOCALE_CTYPE=%s\noutput_base=%s\n' "$EXE" "$RUN" "$POSTGRES" "$LOCALE_CTYPE" "$OUTPUT_BASE"
    sha256sum "$EXE" "$RUN/$POSTGRES"
    "$PGBIN/postgres" --version
    facts "$OUTPUT_BASE"
} 2>&1 | tee "$OUT/server.txt"

# pg_server.sh runs initdb with a `locale` script it writes under TEST_TMPDIR on PATH, which a
# noexec /dev/shm would refuse.
if findmnt -no OPTIONS /dev/shm | tr ',' '\n' | grep -qx noexec; then
    sudo mount -o remount,exec /dev/shm || exit 3
    echo "remounted /dev/shm exec: $(findmnt -no OPTIONS /dev/shm)"
fi
mkdir -p /dev/shm/infra-8088-copy-cost || exit 3

stress-ng --cpu "$LOAD" --taskset "$AFF" --timeout 0 >"$OUT/stress-ng.txt" 2>&1 &
STRESS=$!
status=0

measure() {
    local place=$1 tmp=$2 port=$3
    local out=$OUT/$place
    local log=$out/pg/postgres-$port.log
    local dsn="postgres://postgres:ci@127.0.0.1:$port/postgres?sslmode=disable"
    local server writers ok code
    mkdir -p "$out/pg" "$out/go" "$out/monitor" "$tmp"
    env PORT="$port" POSTGRES="$POSTGRES" LOCALE_CTYPE="$LOCALE_CTYPE" SCRAM_ITERATIONS=1 TEST_TMPDIR="$tmp" \
        TEST_UNDECLARED_OUTPUTS_DIR="$out/pg" RUNFILES_DIR="$RUN" taskset -c "$AFF" "$EXE" -c log_checkpoints=on &
    server=$!
    ok=0
    for _ in $(seq 1 120); do
        "$PGBIN/pg_isready" -q -h 127.0.0.1 -p "$port" -U postgres && { ok=1; break; }
        kill -0 "$server" 2>/dev/null || break
        sleep 0.5
    done
    [ "$ok" = 1 ] || { echo "$place: the server did not answer on 127.0.0.1:$port"; cat "$log"; status=1; return; }
    facts "$tmp/pg-$port" >"$out/data-dir.txt" 2>&1
    cat "$out/data-dir.txt"
    run_broker() {
        env BROKER_TEST_DATABASE_URL="$dsn" COPYCOST_OUT="$out" COPYCOST_PGLOG="$log" TEST_UNDECLARED_OUTPUTS_DIR="$out/go" "$@" \
            taskset -c "$AFF" "$W/broker-copycost.test" -test.run '^TestCopyCost$' -test.v -test.timeout 40m
    }
    run_dispatch() {
        env -u DISPATCH_TEST_DATABASE_URL -u DISPATCH_TEST_DATABASE_URL_FROM COPYCOST_DISPATCH_URL="$dsn" COPYCOST_OUT="$out" \
            COPYCOST_PGLOG="$log" TEST_UNDECLARED_OUTPUTS_DIR="$out/go" "$@" \
            taskset -c "$AFF" "$W/dispatch-copycost.test" -test.run '^TestCopyCostDispatch$' -test.v -test.timeout 40m
    }
    step() {
        local name=$1 vm io code
        shift
        local at=$out/monitor/$name
        { date -u +%FT%T.%NZ; cat /proc/diskstats; for p in io cpu memory; do echo "pressure $p"; cat "/proc/pressure/$p"; done; } >"$at-before.txt" 2>&1
        taskset -c "$OFF" vmstat -t 1 >"$at-vmstat.txt" 2>&1 &
        vm=$!
        taskset -c "$OFF" iostat -x -t -y 1 >"$at-iostat.txt" 2>&1 &
        io=$!
        "$@" >"$out/$name.txt" 2>&1
        code=$?
        kill "$vm" "$io"
        { date -u +%FT%T.%NZ; cat /proc/diskstats; for p in io cpu memory; do echo "pressure $p"; cat "/proc/pressure/$p"; done; } >"$at-after.txt" 2>&1
        du -sb "$tmp/pg-$port" >"$at-data-dir-bytes.txt" 2>&1
        cat "$out/$name.txt"
        echo "$place $name exit=$code"
        [ "$code" = 0 ] || status=1
        return "$code"
    }
    if step broker-template run_broker COPYCOST_MODE=template; then
        step broker-series-idle run_broker COPYCOST_MODE=series COPYCOST_SERIES=idle
        step dispatch-prebuilt-idle run_dispatch COPYCOST_MODE=prebuilt COPYCOST_SERIES=idle
        step dispatch-fresh-idle run_dispatch COPYCOST_MODE=fresh COPYCOST_SERIES=idle
        rm -f "$W/writers.ready" "$W/writers.stop"
        run_broker COPYCOST_MODE=writers COPYCOST_READY="$W/writers.ready" COPYCOST_STOP="$W/writers.stop" >"$out/writers.txt" 2>&1 &
        writers=$!
        for _ in $(seq 1 600); do
            [ -e "$W/writers.ready" ] && break
            kill -0 "$writers" 2>/dev/null || break
            sleep 1
        done
        if [ -e "$W/writers.ready" ]; then
            step broker-series-writers run_broker COPYCOST_MODE=series COPYCOST_SERIES=writers
            step dispatch-prebuilt-writers run_dispatch COPYCOST_MODE=prebuilt COPYCOST_SERIES=writers
            step dispatch-fresh-writers run_dispatch COPYCOST_MODE=fresh COPYCOST_SERIES=writers
        else
            echo "$place: the writers wrote no $W/writers.ready"
            status=1
        fi
        touch "$W/writers.stop"
        wait "$writers"
        code=$?
        cat "$out/writers.txt"
        echo "$place writers exit=$code"
        [ "$code" = 0 ] || status=1
    fi
    kill -INT "$server"
    wait "$server"
    echo "$place postgres exit=$?"
    echo "===== $place summary"
    cat "$out/summary.txt"
}
measure disk "$DISK_TMP" 55432
measure tmpfs /dev/shm/infra-8088-copy-cost 55433
kill "$STRESS"
wait "$STRESS"
exit "$status"
