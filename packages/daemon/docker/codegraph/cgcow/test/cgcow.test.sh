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
node_archive_arg=$9

run_python() {
    LD_PRELOAD="$sqlite" python3 -B "$@"
}

test_smoke() {
    mkdir "$work/node-bundle" "$work/node-smoke"
    case "$node_archive_arg" in
        /*) node_archive=$node_archive_arg ;;
        *) node_archive="${TEST_SRCDIR:?}/$node_archive_arg" ;;
    esac
    tar -xf "$node_archive" -C "$work/node-bundle"
    case "$(uname -m)" in
        x86_64) arch=x64 ;;
        aarch64) arch=arm64 ;;
        *) printf '%s\n' 'No pinned CodeGraph Node binary for this architecture' >&2; exit 1 ;;
    esac
    bundle="$work/node-bundle/node_modules/@colbymchenry/codegraph-linux-$arch"
    node="$bundle/node"
    env -u NODE_OPTIONS "$node" -e 'const { node, sqlite } = process.versions;
        console.log(`Worker Node ${node}, SQLite ${sqlite}`);
        if (node !== "24.22.1" || sqlite !== "3.53.4") process.exit(1);'
    # The preload loads cgcow.so from its own directory, as the image installs the two.
    cp -- "$src/../preload.cjs" "$work/prod/preload.cjs"
    env -u NODE_OPTIONS "$node" --disable-warning=ExperimentalWarning \
        "$src/smoke.cjs" "$work/node-smoke" "$work/prod/cgcow.so" "$bundle"
}

test_controls() {
    run_python -c 'import sqlite3; print("Crash driver SQLite", sqlite3.sqlite_version); assert sqlite3.sqlite_version == "3.53.4"'

    check_fault 11 run_python "$src/crash.py" control "$work/write-base/cgcow.so" "$work/base-control"
    CGCOW_FAULT_BLOCK=1 check_fault 12 run_python "$src/crash.py" control "$work/drop-block/cgcow.so" "$work/digest-control"
    check_fault 13 run_python "$src/faults.py" skip-map "$work/skip-map/cgcow.so" "$work/prod/cgcow.so" "$work/map-control"
    check_fault 14 run_python "$src/faults.py" copy-base "$work/copy-base/cgcow.so" "$work/prod/cgcow.so" "$work/size-control"

    run_python "$src/crash.py" control "$work/prod/cgcow.so" "$work/positive-control"
    run_python "$src/faults.py" skip-map "$work/hooks/cgcow.so" "$work/prod/cgcow.so" "$work/map-positive"
    run_python "$src/faults.py" skip-map-close "$work/skip-map/cgcow.so" "$work/prod/cgcow.so" "$work/map-close"
    run_python "$src/faults.py" copy-base "$work/prod/cgcow.so" "$work/prod/cgcow.so" "$work/size-positive"
    run_python "$src/faults.py" shadow "$work/hooks/cgcow.so" "$work/prod/cgcow.so" "$work/shadow"
    run_python "$src/crash.py" coherence "$work/prod/cgcow.so" "$work/coherence"
    run_python "$src/publication.py" suite "$work/prod/cgcow.so" "$work/hooks/cgcow.so" "$work/publication"
}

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

test_fuzz() {
    CGCOW_FAULT_BLOCK=1 check_fault 1 "$fuzzer" "$work/drop-block/cgcow.so" "$work/fuzz-control" 1 1 > "$work/fuzz-drop.log" 2>&1
    cat "$work/fuzz-drop.log"
    grep -q 'byte differs' "$work/fuzz-drop.log"
    "$fuzzer" "$work/prod/cgcow.so" "$work/fuzz" 16 300
}

run_phase() {
    printf 'cgcow test phase: %s\n' "$1"
    case "$1" in
        smoke) test_smoke ;;
        controls) test_controls ;;
        fuzz) test_fuzz ;;
        wal|delete)
            run_python "$src/crash.py" campaign "$work/prod/cgcow.so" "$work/hooks/cgcow.so" \
                "$work/campaign-$1" --journal "$1" --part-index "$2" --part-count "$3" ;;
        *) printf 'unknown cgcow test phase: %s\n' "$1" >&2; exit 2 ;;
    esac
}

phase=${10:-all}
if [ "$phase" = all ]; then
    for phase in smoke controls fuzz wal delete; do
        run_phase "$phase" 0 1
    done
else
    run_phase "$phase" "${11:-0}" "${12:-1}"
fi
