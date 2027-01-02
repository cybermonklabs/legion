#!/bin/sh
set -eu

src=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/cgcow.XXXXXX")
trap 'rm -rf -- "$work"' EXIT
mkdir "$work/prod" "$work/hooks" "$work/write-base" "$work/drop-page" "$work/fuzz-control" "$work/fuzz"
cp -- "$1" "$work/prod/cgcow.so"
cp -- "$2" "$work/hooks/cgcow.so"
cp -- "$3" "$work/write-base/cgcow.so"
cp -- "$4" "$work/drop-page/cgcow.so"
fuzzer=$5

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
check_fault 12 python3 -B "$src/crash.py" control "$work/drop-page/cgcow.so" "$work/digest-control"
check_fault 1 "$fuzzer" "$work/drop-page/cgcow.so" "$work/fuzz-control" 1 1 > "$work/fuzz-drop.log" 2>&1
cat "$work/fuzz-drop.log"
grep -q 'byte differs' "$work/fuzz-drop.log"

python3 -B "$src/crash.py" control "$work/prod/cgcow.so" "$work/positive-control"
"$fuzzer" "$work/prod/cgcow.so" "$work/fuzz" 16 300
python3 -B "$src/crash.py" coherence "$work/prod/cgcow.so" "$work/coherence"
python3 -B "$src/crash.py" campaign "$work/prod/cgcow.so" "$work/hooks/cgcow.so" "$work/campaign"
