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
  for p in admit record store store/migrations store/migrationtest workflow; do
    go test "./internal/$p" -count 1 -v -timeout 40m >"$work/${p//\//-}.log" 2>&1
    echo "PACKAGE_END $p +$((SECONDS-start))s exit=$? pass=$(grep -ac '^ *--- PASS' "$work/${p//\//-}.log") fail=$(grep -ac '^ *--- FAIL' "$work/${p//\//-}.log")"
    block $p "$work/${p//\//-}.log"
  done
fi
