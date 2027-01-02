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

check_fault 11 python3 -B "$src/crash.py" control "$work/write-base/cgcow.so" "$work/base-control"
CGCOW_FAULT_BLOCK=1 check_fault 12 python3 -B "$src/crash.py" control "$work/drop-block/cgcow.so" "$work/digest-control"
CGCOW_FAULT_BLOCK=1 check_fault 1 "$fuzzer" "$work/drop-block/cgcow.so" "$work/fuzz-control" 1 1 > "$work/fuzz-drop.log" 2>&1
cat "$work/fuzz-drop.log"
grep -q 'byte differs' "$work/fuzz-drop.log"
check_fault 13 python3 -B "$src/faults.py" skip-map "$work/skip-map/cgcow.so" "$work/prod/cgcow.so" "$work/map-control"
check_fault 14 python3 -B "$src/faults.py" copy-base "$work/copy-base/cgcow.so" "$work/prod/cgcow.so" "$work/size-control"

python3 -B "$src/crash.py" control "$work/prod/cgcow.so" "$work/positive-control"
python3 -B "$src/faults.py" skip-map "$work/hooks/cgcow.so" "$work/prod/cgcow.so" "$work/map-positive"
python3 -B "$src/faults.py" skip-map-close "$work/skip-map/cgcow.so" "$work/prod/cgcow.so" "$work/map-close"
python3 -B "$src/faults.py" copy-base "$work/prod/cgcow.so" "$work/prod/cgcow.so" "$work/size-positive"
python3 -B "$src/faults.py" shadow "$work/hooks/cgcow.so" "$work/prod/cgcow.so" "$work/shadow"
"$fuzzer" "$work/prod/cgcow.so" "$work/fuzz" 16 300
python3 -B "$src/crash.py" coherence "$work/prod/cgcow.so" "$work/coherence"
python3 -B "$src/crash.py" campaign "$work/prod/cgcow.so" "$work/hooks/cgcow.so" "$work/campaign"
