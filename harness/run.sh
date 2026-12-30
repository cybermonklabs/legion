#!/usr/bin/env bash
# run.sh [<go test pattern of daemon tests>]: runs every test of admit, record, store and workflow, a package at a time, then every test of daemon in batches of 40, four at a time.
# A daemon test whose batch stopped before its end runs again by itself. Each part prints its cases, subtests included, and the first lines of each failing test, as one compressed block as soon as it ends.
set -uo pipefail
top=$PWD; work=$(mktemp -d); start=$SECONDS; cd packages/daemon
cat >"$work/cases.py" <<'P'
import sys, pathlib, re
package, paths = sys.argv[1], sys.argv[2:]
case = re.compile(r'^ *--- (PASS|FAIL|SKIP|NOEND): (.+?) \(')
noise = re.compile(r' (INFO|WARN|ERROR) ')
said = re.compile(r'_test\.go:\d+:|^panic|^ *--- (FAIL|NOEND)|^goroutine \d+ \[running|internal/\S+\.go:\d+')
for path in sorted(paths):
    lines = pathlib.Path(path).read_text(errors="replace").splitlines()
    for line in lines:
        if m := case.match(line): print("CASE", package, m[1], m[2])
    if any(re.match(r'^--- (FAIL|NOEND)|^panic', l) for l in lines):
        for line in [l[:400] for l in lines if not noise.search(l) and said.search(l)][:3000]: print("TRACE", package, line)
P
block() { local p=$1; shift; echo "CASES_BEGIN $p"; python3 -I "$work/cases.py" "$p" "$@" | gzip -9 | base64 -w 180; echo "CASES_END $p"; }
if [ $# = 0 ]; then
  for p in admit record store workflow; do
    go test "./internal/$p" -count 1 -v -timeout 40m >"$work/$p.log" 2>&1
    echo "PACKAGE_END $p +$((SECONDS-start))s exit=$? pass=$(grep -ac '^ *--- PASS' "$work/$p.log") fail=$(grep -ac '^ *--- FAIL' "$work/$p.log")"
    block $p "$work/$p.log"
  done
fi
mkdir "$work/daemon"; go test -c -o "$work/daemon.test" ./internal/daemon || { echo "PACKAGE_END daemon does not compile"; exit 1; }
cd internal/daemon; "$work/daemon.test" -test.list "${1:-^Test}" 2>/dev/null | grep '^Test' >"$work/list"
split -l 40 -d -a 3 "$work/list" "$work/batch."
batch() {
  local work=$1 f=$2 s; local out="$work/daemon/$(basename "$f").log"
  GOMAXPROCS=8 timeout -k 10 900 "$work/daemon.test" -test.run "^($(paste -sd'|' "$f"))\$" -test.count 1 -test.v -test.timeout 14m >"$out" 2>&1; s=$?
  local left=0; while read -r t; do grep -aq "^--- [A-Z]*: $t " "$out" && continue; left=$((left+1))
    GOMAXPROCS=8 timeout -k 10 300 "$work/daemon.test" -test.run "^$t\$" -test.count 1 -test.v -test.timeout 4m >"$out.$t.log" 2>&1 || grep -aq "^--- [A-Z]*: $t " "$out.$t.log" || echo "--- NOEND: $t (exit $?)" >>"$out.$t.log"
  done <"$f"
  echo "BATCH $(basename "$f") exit=$s again=$left"
}
export -f batch
ls "$work"/batch.* | xargs -P 4 -I{} bash -c 'batch "$@"' _ "$work" {} | while read -r l; do echo "$l +$((SECONDS-start))s"; done
echo "PACKAGE_END daemon +$((SECONDS-start))s tests=$(wc -l <"$work/list") pass=$(cat "$work"/daemon/*.log | grep -ac '^--- PASS') fail=$(cat "$work"/daemon/*.log | grep -ac '^--- FAIL') noend=$(cat "$work"/daemon/*.log | grep -ac '^--- NOEND')"
block daemon "$work"/daemon/*.log
