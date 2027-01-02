#!/bin/sh
set -eu

src=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/cgcow.XXXXXX")
trap 'rm -rf -- "$work"' EXIT
mkdir "$work/prod" "$work/hooks" "$work/write-base" "$work/drop-block" \
    "$work/skip-map" "$work/copy-base" "$work/fuzz-control" "$work/fuzz"
cp -- "$1" "$work/prod/cgcow.so"
cp -- "$2" "$work/hooks/cgcow.so"
cp -- "$3" "$work/write-base/cgcow.so"
cp -- "$4" "$work/drop-block/cgcow.so"
fuzzer=$5
cp -- "$6" "$work/skip-map/cgcow.so"
cp -- "$7" "$work/copy-base/cgcow.so"
sqlite=$(realpath "$8")
mkdir "$work/node-bundle" "$work/node-smoke"
case "$9" in
    /*) node_archive=$9 ;;
    *) node_archive="${TEST_SRCDIR:?}/$9" ;;
esac
tar -xf "$node_archive" -C "$work/node-bundle"
case "$(uname -m)" in
    x86_64) arch=x64 ;;
    aarch64) arch=arm64 ;;
    *) printf '%s\n' 'No pinned CodeGraph Node binary for this architecture' >&2; exit 1 ;;
esac
node="$work/node-bundle/node_modules/@colbymchenry/codegraph-linux-$arch/node"
env -u NODE_OPTIONS "$node" -e 'const { node, sqlite } = process.versions;
    console.log(`Worker Node ${node}, SQLite ${sqlite}`);
    if (node !== "24.22.1" || sqlite !== "3.53.4") process.exit(1);'
env -u NODE_OPTIONS "$node" --disable-warning=ExperimentalWarning \
    "$src/smoke.cjs" "$work/node-smoke" "$work/prod/cgcow.so"

run_python() {
    LD_PRELOAD="$sqlite" python3 -B "$@"
}
run_python -c 'import sqlite3; print("Crash driver SQLite", sqlite3.sqlite_version); assert sqlite3.sqlite_version == "3.53.4"'

check_fault() {
    expected=$1
    shift
    rc=0
    "$@" || rc=$?
    if [ "$rc" -ne "$expected" ]; then
        printf 'expected fault exit %s, got %s\n' "$expected" "$rc" >&2
        exit 1
    fi
}

check_fault 11 run_python "$src/crash.py" control "$work/write-base/cgcow.so" "$work/base-control"
CGCOW_FAULT_BLOCK=1 check_fault 12 run_python "$src/crash.py" control "$work/drop-block/cgcow.so" "$work/digest-control"
CGCOW_FAULT_BLOCK=1 check_fault 1 "$fuzzer" "$work/drop-block/cgcow.so" "$work/fuzz-control" 1 1 > "$work/fuzz-drop.log" 2>&1
cat "$work/fuzz-drop.log"
grep -q 'byte differs' "$work/fuzz-drop.log"
check_fault 13 run_python "$src/faults.py" skip-map "$work/skip-map/cgcow.so" "$work/prod/cgcow.so" "$work/map-control"
check_fault 14 run_python "$src/faults.py" copy-base "$work/copy-base/cgcow.so" "$work/prod/cgcow.so" "$work/size-control"

run_python "$src/crash.py" control "$work/prod/cgcow.so" "$work/positive-control"
run_python "$src/faults.py" skip-map "$work/hooks/cgcow.so" "$work/prod/cgcow.so" "$work/map-positive"
run_python "$src/faults.py" skip-map-close "$work/skip-map/cgcow.so" "$work/prod/cgcow.so" "$work/map-close"
run_python "$src/faults.py" copy-base "$work/prod/cgcow.so" "$work/prod/cgcow.so" "$work/size-positive"
run_python "$src/faults.py" shadow "$work/hooks/cgcow.so" "$work/prod/cgcow.so" "$work/shadow"
"$fuzzer" "$work/prod/cgcow.so" "$work/fuzz" 16 300
run_python "$src/crash.py" coherence "$work/prod/cgcow.so" "$work/coherence"
run_python "$src/publication.py" suite "$work/prod/cgcow.so" "$work/hooks/cgcow.so" "$work/publication"
run_python "$src/crash.py" campaign "$work/prod/cgcow.so" "$work/hooks/cgcow.so" "$work/campaign"
