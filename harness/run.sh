#!/usr/bin/env bash
# run.sh: runs every test of admit, record, store and workflow, a package at a time, and every test of daemon in a process of its own.
# It prints the result of each case, subtests included, and the first lines of each failing test, as one compressed block between CASES_BEGIN and CASES_END.
set -uo pipefail
work=$(mktemp -d); cd packages/daemon
for p in admit record store workflow; do
  go test "./internal/$p" -count 1 -v -timeout 40m >"$work/$p.log" 2>&1
  echo "PACKAGE_END $p exit=$? pass=$(grep -ac '^ *--- PASS' "$work/$p.log") fail=$(grep -ac '^ *--- FAIL' "$work/$p.log") skip=$(grep -ac '^ *--- SKIP' "$work/$p.log") $(grep -a '^panic: \|build failed' "$work/$p.log" | head -2)"
done
mkdir "$work/daemon"; go test -c -o "$work/daemon.test" ./internal/daemon || { echo "PACKAGE_END daemon does not compile"; exit 1; }
cd internal/daemon; "$work/daemon.test" -test.list '^Test' | grep '^Test' >"$work/list"
one() {
  timeout -k 10 600 "$1/daemon.test" -test.run "^$2\$" -test.count 1 -test.v -test.timeout 9m >"$1/daemon/$2.log" 2>&1; local s=$?
  grep -aq "^--- [A-Z]*: $2 " "$1/daemon/$2.log" || echo "--- NOEND: $2 (exit $s)" >>"$1/daemon/$2.log"
}
export -f one
xargs -a "$work/list" -P 14 -I{} bash -c 'one "$@"' _ "$work" {}
echo "PACKAGE_END daemon tests=$(wc -l <"$work/list") pass=$(cat "$work"/daemon/*.log | grep -ac '^--- PASS') fail=$(cat "$work"/daemon/*.log | grep -ac '^--- FAIL') skip=$(cat "$work"/daemon/*.log | grep -ac '^--- SKIP') noend=$(cat "$work"/daemon/*.log | grep -ac '^--- NOEND')"
python3 -I - "$work" >"$work/cases" <<'P'
import sys, pathlib, re
W = pathlib.Path(sys.argv[1])
case = re.compile(r'^ *--- (PASS|FAIL|SKIP|NOEND): (.+?) \(')
def emit(package, path):
    for line in path.read_text(errors="replace").splitlines():
        if m := case.match(line): print("CASE", package, m[1], m[2])
for p in ("admit", "record", "store", "workflow"): emit(p, W/f"{p}.log")
for path in sorted((W/"daemon").glob("*.log")): emit("daemon", path)
noise = re.compile(r' (INFO|WARN|ERROR) ')
def trace(package, path, whole):
    kept = [l[:400] for l in path.read_text(errors="replace").splitlines() if not noise.search(l) and (re.search(r'_test\.go:\d+:|^panic|^ *--- FAIL|^goroutine \d+ \[running|internal/\S+\.go:\d+', l))]
    for line in kept[:whole]: print("TRACE", package, path.stem, line)
for p in ("admit", "record", "store", "workflow"): trace(p, W/f"{p}.log", 4000)
for path in sorted((W/"daemon").glob("*.log")):
    if re.search(r'^--- (FAIL|NOEND)', path.read_text(errors="replace"), re.M): trace("daemon", path, 24)
P
echo CASES_BEGIN; gzip -9 <"$work/cases" | base64 -w 180; echo CASES_END
