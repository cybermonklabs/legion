#!/usr/bin/env bash
# Tests for the record of a bun test run: bun_test_record.py's rule, bun_test_run.py, the wrapper
# that writes the record, and bun_test_reports.py, the reader of a run's artifacts: the wrapper's
# bun-test-reports-* and the bazel-bep-* of Bazel legs, a current leg's (.github/scripts/ci-leg.sh,
# .github/scripts/leg-evidence.sh) and the older layout's.
#
# The cases follow the rule's five clauses: for each, the run that keeps it reads whole, and each
# way a run can break it (the instances bun 1.4.4 was seen or probed to give) reads as an unknown
# line naming that clause, and, where bun exited 0, fails the step. Every record is written by the
# real wrapper running the real bun (the one setup-bun installed) on scratch test files, but for
# the shapes of the rule's clauses bun does not give on demand, which a stand-in bun writes; the
# job list and the artifacts are a store directory read with --offline, or a stand-in gh for the
# reader's own REST reads. A Bazel leg's artifact holds the real bun's JUnit report of scratch test
# files as a bun_test target's test.xml, beside stand-in build events and BUILD files.
set -euo pipefail
script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=test-lib.sh
source "$script_dir/test-lib.sh"
reader="$script_dir/bun_test_reports.py"
wrapper="$script_dir/bun_test_run.py"
# The Python that runs both, by its own path, for the cases whose PATH holds no bun or no gh.
python=$(python3 -c 'import sys; print(sys.executable)')

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
ws="$work/ws"
export GITHUB_WORKSPACE="$ws"
mkdir -p "$work/empty"

wrap() {
  local temp=$1 package=$2
  shift 2
  local -a timer=()
  if [ -n "${WRAP_TIMEOUT:-}" ]; then timer=(timeout "$WRAP_TIMEOUT"); fi
  set +e
  wrap_log=$(
    cd "$ws/packages/$package" || exit
    export PATH="${WRAP_PATH:-$PATH}" RUNNER_TEMP="$temp"
    if [ -n "${WRAP_STDERR_HANDOFF_AT:-}" ]; then
      "${timer[@]}" "$python" -c '
import os, subprocess, sys, time

# Leave only one page in the step pipe so the copier can fall behind bun.
with subprocess.Popen([sys.executable, *sys.argv[1:]], stdin=subprocess.PIPE,
                      stderr=subprocess.PIPE, pipesize=4096) as run:
    first = run.stderr.read(int(os.environ["WRAP_STDERR_HANDOFF_AT"]))
    sys.stdout.buffer.write(first)
    # Let the copier finish handling these bytes while bun still waits.
    time.sleep(0.2)
    run.stdin.write(b"\n")
    run.stdin.close()
    time.sleep(float(os.environ.get("WRAP_STDERR_DELAY", "0")))
    sys.stdout.buffer.write(run.stderr.read())
    sys.exit(run.wait())
' "$wrapper" "$@"
    else
      "${timer[@]}" "$python" "$wrapper" "$@" 2>&1
    fi
  )
  wrapped=$?
  set -e
}
package() { mkdir -p "$ws/packages/$1/src" && printf '%s\n' "$3" > "$ws/packages/$1/src/$2"; }
imports='import { afterAll, beforeAll, describe, expect, test } from "bun:test";'

store() {
  local dir=$1 temp=${2:-$work/t-outcomes}
  mkdir -p "$dir"
  cp -r "$temp/bun-test-reports" "$dir/bun-test-reports-101"
  cat > "$dir/jobs.json" <<'EOF'
[{"id": 101, "name": "pkg / pkg", "conclusion": "failure", "attempt": 1, "steps": [{"name": "Test pkg", "conclusion": "failure"}, {"name": "Keep the bun test reports", "conclusion": "success"}]},
 {"id": 102, "name": "lint / lint", "conclusion": "success", "attempt": 1, "steps": [{"name": "Lint", "conclusion": "success"}]}]
EOF
}

two_job_store() {
  local dir=$1
  store "$dir" "$work/t-ok"
  cp -r "$dir/bun-test-reports-101" "$dir/bun-test-reports-102"
  "$python" - "$dir/jobs.json" <<'EOF'
import json, sys
from pathlib import Path
jobs = Path(sys.argv[1])
first, _ = json.loads(jobs.read_text())
jobs.write_text(json.dumps([first, {**first, "id": 102, "name": "ok / ok"}]))
EOF
}

read_store() { # read_store <store> [reader argument]...: the reader on the store alone, --offline
  local dir=$1
  shift
  set +e
  out=$("$python" "$reader" --store "$dir" --offline "$@" 2>&1)
  status=$?
  set -e
}

row() {
  python3 -c '
import json, sys
for line in sys.stdin:
    if line.startswith("{"):
        row = json.loads(line)
        if row.get("name") == sys.argv[1]:
            print(json.dumps({k: row[k] for k in ("job_id", "attempt", "report", "file", "status", "line")}, sort_keys=True))
' "$1" <<<"$out"
}

unknowns() { grep -c '"unknown"' <<<"$out" || true; }
exit_of() { cat "$1.exit" 2>/dev/null || echo none; }
# manifest <path> [path from it]...: each entry at and under <path>, one a line and sorted, as its
# type, its path from <path>, and a file's sha256 or a link's target; a directory its walk cannot
# list is a line of its own, and a <path> that does not exist is the one line `absent`. The paths
# given are left out, with all under them. A case whose read meets a filesystem call that fails
# compares the store's manifest from before the read with the one after it, leaving out only what
# the read records (artifacts.json, jobs.json) and what it names.
manifest() {
  "$python" - "$@" <<'EOF'
import hashlib, os, stat, sys

top, left_out = sys.argv[1], [os.path.normpath(path) for path in sys.argv[2:]]
lines = []
if not os.path.lexists(top):
    sys.exit(print("absent"))


def note(path):
    rel = os.path.relpath(path, top)
    if any(rel == out or rel.startswith(out + os.sep) for out in left_out):
        return
    mode = os.lstat(path).st_mode
    if stat.S_ISLNK(mode):
        lines.append(f"link {rel} -> {os.readlink(path)}")
    elif stat.S_ISDIR(mode):
        lines.append(f"dir {rel}")
    elif stat.S_ISREG(mode):
        with open(path, "rb") as file:
            lines.append(f"file {rel} {hashlib.sha256(file.read()).hexdigest()}")
    else:
        lines.append(f"other {rel}")


note(top)
if os.path.isdir(top) and not os.path.islink(top):
    for here, dirs, files in os.walk(top, onerror=lambda error: lines.append(f"unlisted {os.path.relpath(error.filename, top)}")):
        for name in dirs + files:
            note(os.path.join(here, name))
print("\n".join(sorted(lines)))
EOF
}

package pkg outcomes.test.ts "$imports
describe(\"outer\", () => {
  describe(\"inner\", () => {
    test(\"passes\", () => { expect(1).toBe(1); });
  });
  test.skip(\"is skipped\", () => {});
});
test(\"fails\", () => { expect(1).toBe(2); });
test.todo(\"is to do\");
test(\"sleeps a little\", async () => { await Bun.sleep(50); });"
wrap "$work/t-outcomes" pkg test bun test
outcomes_status=$wrapped
outcomes_log=$wrap_log
written="$work/t-outcomes/bun-test-reports/packages/pkg/test.xml"

package ok ok.test.ts "$imports
test(\"passes\", () => {});"
wrap "$work/t-ok" ok test bun test
ok_status=$wrapped
honest="$work/t-ok/bun-test-reports/packages/ok/test.xml"
beside() { WRAP_PATH="" wrap "$1" ok "ok-$2" bun test; }
clean_beside() {
  check "the honest run beside it still reads clean" \
    "$(is "$(grep -c "\"report\": \"packages/ok/ok-$1.xml\", .*\"status\": \"pass\"" <<<"$out"):$(grep -c "\"report\": \"packages/ok/ok-$1.xml\", \"unknown\"" <<<"$out" || true)" 1:0)"
}

echo "case: the wrapper runs bun, keeps its status and console, and writes the record around it"
check "keeps bun's exit status, 1 for the failing test" "$(is "$outcomes_status" 1)"
check "prints bun's own console" "$(contains "$outcomes_log" '(fail) fails')"
check "prints bun's summary" "$(contains "$outcomes_log" '^Ran 5 tests across 1 file')"
check "wrote the report" "$([ -s "$written" ] && echo true || echo false)"
check "wrote the marker, holding the command" "$(is "$(cat "$written.run")" 'bun test')"
check "wrote bun's exit status and its count of errors" "$(is "$(exit_of "$written")" '{"status": 1, "errors": 0}')"
check "wrote no pattern for a run without -t" "$([ -e "$written.t" ] && echo false || echo true)"

echo "case: a whole run's tests are rows, with status, file from the root, time, line and attempt"
store "$work/s1"
read_store "$work/s1"
check "exits 0" "$(is "$status" 0)"
check "five rows, all of job 101" "$(is "$(grep -c '"job_id": 101' <<<"$out")" 5)"
check "no row of the job that ran no bun test" "$(is "$(grep -c '"job_id": 102' <<<"$out" || true)" 0)"
check "a nested test's name holds its describe blocks" \
  "$(is "$(row 'outer > inner > passes')" '{"attempt": 1, "file": "packages/pkg/src/outcomes.test.ts", "job_id": 101, "line": 4, "report": "packages/pkg/test.xml", "status": "pass"}')"
check "a failure is a fail" "$(contains "$(row fails)" '"status": "fail"')"
check "a skip is a skip" "$(contains "$(row 'outer > is skipped')" '"status": "skip"')"
check "a todo is a todo" "$(contains "$(row 'is to do')" '"status": "todo"')"
check "test rows follow the report's depth-first order" \
  "$(python3 -c '
import json, sys, xml.etree.ElementTree as ET
expected = [c.get("name") for c in ET.parse(sys.argv[1]).iter("testcase")]
actual = [json.loads(line)["name"].split(" > ")[-1] for line in sys.stdin if line.startswith("{")]
print("true" if actual == expected else "false")' "$written" <<<"$out")"
check "a test's seconds are the time bun wrote for it" \
  "$(python3 -c '
import json, sys, xml.etree.ElementTree as ET
time = [c.get("time") for c in ET.parse(sys.argv[1]).iter("testcase") if c.get("name") == "sleeps a little"]
rows = [json.loads(l) for l in sys.stdin if l.startswith("{")]
seconds = [r["seconds"] for r in rows if r["name"] == "sleeps a little"]
print("true" if len(time) == 1 and float(time[0]) >= 0.04 and seconds == [float(time[0])] else "false")' "$written" <<<"$out")"

echo "case: the honest run of a passing file is whole"
check "the wrapper exits 0" "$(is "$ok_status" 0)"
store "$work/s-ok" "$work/t-ok"
read_store "$work/s-ok"
check "exits 0" "$(is "$status" 0)"
check "one pass row and no unknown line" "$(is "$(grep -c '"status": "pass"' <<<"$out"):$(unknowns)" 1:0)"

# A test that takes long enough to be stopped in.
package slow slow.test.ts "$imports
test(\"slow\", async () => { await Bun.sleep(1500); });"
until_file() { for _ in $(seq 300); do [ -e "$1" ] && return 0; sleep 0.1; done; return 1; }
# start_slow <runner temp> [setsid|step]: the wrapper on the slow file in the background: as is, in
# a session of its own (setsid), or as the last command of a step script bash runs, as the runner
# runs a step's `run:`; sets launched, and checks the run's marker is there while bun runs.
start_slow() {
  local temp=$1 seen=false
  printf 'cd %q\n%q %q test bun test\n' "$ws/packages/slow" "$python" "$wrapper" > "$temp.step.sh"
  case ${2:-} in
    setsid) (cd "$ws/packages/slow" && RUNNER_TEMP="$temp" exec setsid "$python" "$wrapper" test bun test > "$temp.log" 2>&1) & ;;
    step) (RUNNER_TEMP="$temp" exec bash -e "$temp.step.sh" > "$temp.log" 2>&1) & ;;
    *) (cd "$ws/packages/slow" && RUNNER_TEMP="$temp" exec "$python" "$wrapper" test bun test > "$temp.log" 2>&1) & ;;
  esac
  launched=$!
  until_file "$temp/bun-test-reports/packages/slow/test.xml.run" && kill -0 "$launched" 2>/dev/null && seen=true
  check "the wrapper wrote the run's marker while bun ran" "$seen"
  sleep 0.3
}
slow_report() { printf '%s' "$1/bun-test-reports/packages/slow/test.xml"; }

echo "case: clause 1 (an exit status): a step killed with bun, which leaves the marker alone"
temp="$work/t-killed"
start_slow "$temp" setsid
kill -KILL -- "-$launched" 2>/dev/null || true
wait "$launched" || true
check "left the marker alone" \
  "$(is "$(cd "$temp/bun-test-reports/packages/slow" && find . -type f | sort | tr '\n' ' ')" './test.xml.run ')"
store "$work/s-killed" "$temp"
read_store "$work/s-killed"
check "the reader exits 1" "$(is "$status" 1)"
check "names clause 1" \
  "$(contains "$out" '"report": "packages/slow/test.xml", "unknown": "clause 1: it has no exit status: bun had not ended, or the wrapper was killed, when the job uploaded its reports')"
check "and clause 2, as it has no report" "$(contains "$out" '"report": "packages/slow/test.xml", "unknown": "clause 2: it has no report"')"

echo "case: clause 1: a step the runner cancels, which signals the step's shell alone"
temp="$work/t-cancelled"
start_slow "$temp" step
kill -TERM "$launched"
set +e
wait "$launched"
shell_status=$?
set -e
check "the step's shell ended on the TERM" "$(is "$shell_status" 143)"
store "$work/s-cancelled" "$temp"
read_store "$work/s-cancelled"
check "an upload while the wrapper runs on finds no exit status: clause 1" \
  "$(is "$status:$(contains "$out" '"unknown": "clause 1: it has no exit status')" 1:true)"
until_file "$temp/bun-test-reports/packages/slow/test.xml.exit"
check "the wrapper, which the TERM did not reach, wrote bun's status once bun ended" \
  "$(is "$(exit_of "$(slow_report "$temp")")" '{"status": 0, "errors": 0}')"
store "$work/s-cancelled-later" "$temp"
read_store "$work/s-cancelled-later"
check "an upload after bun ended on its own reads the run whole" "$(is "$status:$(unknowns)" 0:0)"

echo "case: clause 1: a wrapper killed while bun goes on to write its report"
temp="$work/t-orphan"
start_slow "$temp"
kill -KILL "$launched" 2>/dev/null || true
wait "$launched" || true
until_file "$(slow_report "$temp")" || true
sleep 0.5
check "bun wrote its report and nothing wrote an exit status" \
  "$([ -s "$(slow_report "$temp")" ] && [ ! -e "$(slow_report "$temp").exit" ] && echo true || echo false)"
store "$work/s-orphan" "$temp"
read_store "$work/s-orphan"
check "the reader exits 1, naming clause 1" "$(is "$status:$(contains "$out" '"unknown": "clause 1: it has no exit status')" 1:true)"
check "and prints the test bun reported beside it" "$(contains "$(row slow)" '"status": "pass"')"

echo "case: clause 1: an exit status file that is not the wrapper's"
store "$work/s-exit-text" "$work/t-ok"
echo "zero" > "$work/s-exit-text/bun-test-reports-101/packages/ok/test.xml.exit"
read_store "$work/s-exit-text"
check "exits 1, naming clause 1" \
  "$(is "$status:$(contains "$out" "\"unknown\": \"clause 1: its exit status file test.xml.exit holds 'zero', not the wrapper's\"")" 1:true)"

echo "case: clause 1: an exit status file with deeply nested JSON does not stop the reader"
deep_exit_store="$work/s-deep-exit"
two_job_store "$deep_exit_store"
"$python" -c 'print("[" * 200_000, end="")' \
  >"$deep_exit_store/bun-test-reports-101/packages/ok/test.xml.exit"
read_store "$deep_exit_store"
check "deep JSON: exits 1, naming clause 1 with no traceback" \
  "$(is "$status:$(contains "$out" "\"job_id\": 101, .*\"unknown\": \"clause 1: its exit status file test.xml.exit holds .*not the wrapper's\""):$(contains "$out" Traceback)" 1:true:false)"
check "the reader still prints tests from both jobs" \
  "$(is "$(contains "$out" '"job_id": 101, .*"status": "pass"'):$(contains "$out" '"job_id": 102, .*"status": "pass"')" true:true)"

echo "case: clause 1: an exit status file that is not UTF-8 does not stop the reader"
binary_exit_store="$work/s-binary-exit"
two_job_store "$binary_exit_store"
printf '\xff\xfe' > "$binary_exit_store/bun-test-reports-101/packages/ok/test.xml.exit"
read_store "$binary_exit_store"
check "non-UTF-8 exit: exits 1, naming clause 1 with no traceback" \
  "$(is "$status:$(contains "$out" '"job_id": 101, .*"unknown": "clause 1: its exit status file test.xml.exit cannot be read:'):$(contains "$out" Traceback)" 1:true:false)"
check "after a non-UTF-8 exit status, the reader still prints the next job's test" \
  "$(contains "$out" '"job_id": 102, .*"status": "pass"')"

echo "case: clause 1: a run marker of the longest name the filesystem allows, whose exit status file name is longer, does not stop the reader"
# A run's marker can have the longest name the filesystem allows: the marker and its report exist,
# and the lookup of its exit status file beside them, whose name is longer than that limit, raises.
# That stays an unknown line of clause 1 for that run, and the reader still prints its test and the
# next job's.
long_marker_store="$work/s-long-marker"
two_job_store "$long_marker_store"
long_report="$(printf 'a%.0s' $(seq 247)).xml"
long_marker_dir="$long_marker_store/bun-test-reports-101/packages/ok"
mv "$long_marker_dir/test.xml" "$long_marker_dir/$long_report"
mv "$long_marker_dir/test.xml.run" "$long_marker_dir/$long_report.run"
rm "$long_marker_dir/test.xml.exit"
before=$(manifest "$long_marker_store")
read_store "$long_marker_store"
check "a marker of the longest name, whose exit status file lookup fails: exits 1, naming clause 1, beside its test and the next job's" \
  "$(is "$status:$(unknowns):$(contains "$out" '^{"job_id": 101, "job": "pkg / pkg", "attempt": 1, "report": "packages/ok/a\{247\}\.xml", "unknown": "clause 1: its exit status file a\{247\}\.xml\.exit cannot be looked up: '):$(contains "$out" Traceback):$(contains "$out" '"job_id": 101, .*"report": "packages/ok/a\{247\}\.xml", .*"status": "pass"'):$(contains "$out" '"job_id": 102, .*"status": "pass"')" 1:1:true:false:true:true)"
check "the long marker's store after the read is the store before it, file by file" "$(is "$(manifest "$long_marker_store")" "$before")"

echo "case: a run in a directory the reader may list but not search is UNKNOWN, and the store's other runs still print"
# The reader's walk lists the run's files in a directory of mode 0444, and held()'s stat of each
# fails with PermissionError. The run stays, on unknown lines of clauses 1 and 2 that give that
# reason, beside its job's other run and the next job's. Root searches the directory anyway, so the
# case needs an unprivileged user, as CI's runner is.
if [ "$(id -u)" = 0 ]; then
  check "runs as an unprivileged user, which this case needs" false
else
  unsearchable_store="$work/s-unsearchable"
  two_job_store "$unsearchable_store"
  cp -r "$unsearchable_store/bun-test-reports-101/packages/ok" "$unsearchable_store/bun-test-reports-101/packages/open"
  before=$(manifest "$unsearchable_store")
  chmod 0444 "$unsearchable_store/bun-test-reports-101/packages/ok"
  read_store "$unsearchable_store"
  chmod 755 "$unsearchable_store/bun-test-reports-101/packages/ok"
  check "a run in a directory of mode 0444: exits 1, naming clauses 1 and 2 with the directory's reason, with no traceback, beside its job's other run and the next job's" \
    "$(is "$status:$(unknowns):$(contains "$out" '^{"job_id": 101, "job": "pkg / pkg", "attempt": 1, "report": "packages/ok/test.xml", "unknown": "clause 1: its exit status file test.xml.exit cannot be looked up: \[Errno 13\] Permission denied: '):$(contains "$out" '^{"job_id": 101, "job": "pkg / pkg", "attempt": 1, "report": "packages/ok/test.xml", "unknown": "clause 2: its report test.xml cannot be looked up: \[Errno 13\] Permission denied: '):$(contains "$out" Traceback):$(contains "$out" '"job_id": 101, .*"report": "packages/open/test.xml", .*"status": "pass"'):$(contains "$out" '"job_id": 102, .*"status": "pass"')" 1:2:true:true:false:true:true)"
  check "the mode-0444 directory's store after the read is the store before it, file by file" \
    "$(is "$(manifest "$unsearchable_store")" "$before")"
fi

echo "case: a directory of a job's artifact that the reader cannot list is UNKNOWN under that job, and the store's other runs still print"
# The reader's walk cannot list a directory of mode 000, so whatever runs it holds are unknown: the
# directory stays, on an unknown line of its job that names it and the error, beside the job's
# readable run and the next job's. Root lists the directory anyway, so the case needs an
# unprivileged user, as CI's runner is.
if [ "$(id -u)" = 0 ]; then
  check "runs as an unprivileged user, which this case needs" false
else
  unlistable_store="$work/s-unlistable"
  two_job_store "$unlistable_store"
  cp -r "$unlistable_store/bun-test-reports-101/packages/ok" "$unlistable_store/bun-test-reports-101/packages/locked"
  before=$(manifest "$unlistable_store")
  chmod 000 "$unlistable_store/bun-test-reports-101/packages/locked"
  read_store "$unlistable_store"
  chmod 755 "$unlistable_store/bun-test-reports-101/packages/locked"
  check "a directory of mode 000 beside a readable run: exits 1, naming the directory and the error under its job, with no traceback, beside its job's other run and the next job's" \
    "$(is "$status:$(unknowns):$(contains "$out" '^{"job_id": 101, "job": "pkg / pkg", "attempt": 1, "report": null, "unknown": "the artifact bun-test-reports-101 holds a directory this reader cannot list (packages/locked: \[Errno 13\] Permission denied: '):$(contains "$out" Traceback):$(contains "$out" '"job_id": 101, .*"report": "packages/ok/test.xml", .*"status": "pass"'):$(contains "$out" '"job_id": 102, .*"status": "pass"')" 1:1:true:false:true:true)"
  check "the mode-000 directory's store after the read is the store before it, file by file" \
    "$(is "$(manifest "$unlistable_store")" "$before")"
fi

echo "case: an artifact whose own directory the reader cannot list is UNKNOWN under its job, with no line that it holds no run, and the next job still prints"
# The reader's walk cannot list the artifact's directory itself (mode 000): it names that directory,
# `.` from the artifact's root, on an unknown line of its job, and says nothing of the runs it may
# hold, so no line says it holds none. The next job's run still prints. Root lists the directory
# anyway, so the case needs an unprivileged user, as CI's runner is.
if [ "$(id -u)" = 0 ]; then
  check "runs as an unprivileged user, which this case needs" false
else
  unlistable_artifact_store="$work/s-unlistable-artifact"
  two_job_store "$unlistable_artifact_store"
  before=$(manifest "$unlistable_artifact_store")
  chmod 000 "$unlistable_artifact_store/bun-test-reports-101"
  read_store "$unlistable_artifact_store"
  chmod 755 "$unlistable_artifact_store/bun-test-reports-101"
  check "an artifact directory of mode 000: exits 1, naming . and the error under its job, with no line that it holds no run and no traceback, beside the next job's run" \
    "$(is "$status:$(unknowns):$(contains "$out" '^{"job_id": 101, "job": "pkg / pkg", "attempt": 1, "report": null, "unknown": "the artifact bun-test-reports-101 holds a directory this reader cannot list (\.: \[Errno 13\] Permission denied: '):$(contains "$out" 'holds no run'):$(contains "$out" Traceback):$(contains "$out" '"job_id": 102, .*"status": "pass"')" 1:1:true:false:false:true)"
  check "the mode-000 artifact's store after the read is the store before it, file by file" \
    "$(is "$(manifest "$unlistable_artifact_store")" "$before")"
fi

echo "case: a directory that vanishes between its parent's listing and its own is no directory, and the store's other runs still print"
# A reader that replaces an artifact of a shared store removes its directories while another
# reader's walk is in it: the walk finds a directory in its parent's listing, and its own listing
# then fails with ENOENT, a NO_FILE error, which is no directory, as held() reads it as no file. No
# store that holds still gives the walk such an error, since it lists only directories it has just
# found, so an observer around the reader's CLI removes the directory the moment the walk comes to
# list it. No line names the directory, and its job's other run and the next job's still print.
vanishing_store="$work/s-vanishing"
two_job_store "$vanishing_store"
cp -r "$vanishing_store/bun-test-reports-101/packages/ok" "$vanishing_store/bun-test-reports-101/packages/gone"
cat > "$work/remove-before-listing.py" <<'EOF'
import os, runpy, shutil, sys

gone = os.path.normpath(sys.argv[1])
listing = os.scandir
pending = True


def remove_before_listing(path=".", *rest):
    global pending
    if pending and isinstance(path, (str, os.PathLike)) and os.path.normpath(os.fspath(path)) == gone:
        pending = False
        shutil.rmtree(gone)
    return listing(path, *rest)


os.scandir = remove_before_listing
sys.argv = sys.argv[2:]
runpy.run_path(sys.argv[0], run_name="__main__")
EOF
before=$(manifest "$vanishing_store" bun-test-reports-101/packages/gone)
set +e
out=$("$python" -B "$work/remove-before-listing.py" "$vanishing_store/bun-test-reports-101/packages/gone" "$reader" \
  --store "$vanishing_store" --offline 2>&1)
status=$?
set -e
check "a directory removed as the walk comes to list it (ENOENT): exits 0 with no unknown line and no traceback, beside its job's other run and the next job's" \
  "$(is "$status:$(unknowns):$(contains "$out" Traceback):$([ -e "$vanishing_store/bun-test-reports-101/packages/gone" ] && echo kept || echo removed):$(contains "$out" '"job_id": 101, .*"report": "packages/ok/test.xml", .*"status": "pass"'):$(contains "$out" '"job_id": 102, .*"status": "pass"')" 0:0:false:removed:true:true)"
check "the vanishing directory's store after the read is the store before it, but for the directory the observer removed, file by file" \
  "$(is "$(manifest "$vanishing_store" bun-test-reports-101/packages/gone)" "$before")"

echo "case: clause 1: an exit status file the wrapper cannot write is named on an ::error:: line, and the step fails with no traceback"
# A directory where the run's .exit goes makes the wrapper's write of it fail with IsADirectoryError.
# The wrapper names the file and the error, and the run keeps no exit status, which clause 1 makes
# unknown: bun exited 0, so the wrapper fails the step.
temp="$work/t-exit-dir"
mkdir -p "$temp/bun-test-reports/packages/ok/exitdir.xml.exit"
wrap "$temp" ok exitdir bun test
check "a directory in place of the exit status file: the wrapper exits 1, naming the file, the error and clause 1, with no traceback" \
  "$(is "$wrapped:$(contains "$wrap_log" '^::error::the exit status file .*/packages/ok/exitdir\.xml\.exit could not be written: \[Errno 21\] Is a directory: '):$(contains "$wrap_log" '^::error::bun exited 0 and its run .*/packages/ok/exitdir\.xml breaks clause 1: it has no exit status'):$(contains "$wrap_log" Traceback)" 1:true:true:false)"

echo "case: a store that is no directory is UNKNOWN on one run line that names it, with no traceback"
# --store names a regular file, so the reader cannot make the store: the read ends there, on a run
# line that names the store and the error.
printf 'not a directory\n' > "$work/s-store-file"
before=$(manifest "$work/s-store-file")
read_store "$work/s-store-file"
check "a regular file as the store: exits 1 with one run line naming the store and the error, and no traceback" \
  "$(is "$status:$(unknowns):$(contains "$out" '^{"run": null, "unknown": "the store .*/s-store-file is no directory this reader can use: \[Errno 17\] File exists: '):$(contains "$out" Traceback)" 1:1:true:false)"
check "the regular file given as the store after the read is the file before it" "$(is "$(manifest "$work/s-store-file")" "$before")"

echo "case: a store the reader may search but not list is UNKNOWN on a run line that names it, and the reader reads on"
# A store of mode 0111 lets the reader open the files it names (jobs.json, each job's artifact), not
# list the store for the artifacts its artifacts.json does not name. One run line names the store
# and the error; the jobs' runs still print, and so does the line of a required file no record
# holds. Root lists the store anyway, so the case needs an unprivileged user, as CI's runner is.
if [ "$(id -u)" = 0 ]; then
  check "runs as an unprivileged user, which this case needs" false
else
  unlistable_root_store="$work/s-unlistable-store"
  two_job_store "$unlistable_root_store"
  before=$(manifest "$unlistable_root_store")
  chmod 0111 "$unlistable_root_store"
  read_store "$unlistable_root_store" --require-file scripts/bz/c.test.ts
  chmod 755 "$unlistable_root_store"
  check "a store of mode 0111: exits 1, naming the store and the error, with no traceback, beside both jobs' runs and the required file's line" \
    "$(is "$status:$(unknowns):$(contains "$out" '^{"run": null, "unknown": "the store .*/s-unlistable-store cannot be listed (\[Errno 13\] Permission denied: .*), so an artifact it keeps that its artifacts.json does not name is unknown"}$'):$(contains "$out" Traceback):$(contains "$out" '"job_id": 101, .*"status": "pass"'):$(contains "$out" '"job_id": 102, .*"status": "pass"'):$(contains "$out" '^{"run": null, "unknown": "no record of the run holds an entry of the required file scripts/bz/c.test.ts')" 1:2:true:false:true:true:true)"
  check "the mode-0111 store after the offline read is the store before it, file by file" \
    "$(is "$(manifest "$unlistable_root_store")" "$before")"
fi

echo "case: an artifact-named link in the store whose target the reader may not reach is UNKNOWN on a run line that names it, and the reader reads on"
# A store the reader may list and search can hold a symbolic link named as an artifact, whose target
# lies under a directory of mode 000, and which its artifacts.json does not name. held()'s stat of it
# follows the link and fails with PermissionError. One run line names the entry and the error, and
# both jobs' runs still print. Root reaches the target anyway, so the case needs an unprivileged
# user, as CI's runner is.
if [ "$(id -u)" = 0 ]; then
  check "runs as an unprivileged user, which this case needs" false
else
  linked_store="$work/s-linked-entry"
  two_job_store "$linked_store"
  mkdir -p "$work/locked-target/leg"
  ln -s "$work/locked-target/leg" "$linked_store/bazel-bep-bz-bz-9"
  before=$(manifest "$linked_store")
  chmod 000 "$work/locked-target"
  read_store "$linked_store"
  chmod 755 "$work/locked-target"
  check "an artifact-named link into a directory of mode 000: exits 1, naming the entry and the error, with no traceback, beside both jobs' runs" \
    "$(is "$status:$(unknowns):$(contains "$out" '^{"run": null, "unknown": "the store.s bazel-bep-bz-bz-9 cannot be looked up (\[Errno 13\] Permission denied: .*/s-linked-entry/bazel-bep-bz-bz-9.), so an artifact it keeps that its artifacts.json does not name is unknown"}$'):$(contains "$out" Traceback):$(contains "$out" '"job_id": 101, .*"status": "pass"'):$(contains "$out" '"job_id": 102, .*"status": "pass"')" 1:1:true:false:true:true)"
  check "the store holding the link after the read is the store before it, file by file" "$(is "$(manifest "$linked_store")" "$before")"
fi

echo "case: an artifact name longer than the filesystem allows, from the store's jobs.json or artifacts.json, is UNKNOWN by name"
# The store's jobs.json can hold a job id of 300 digits, and its artifacts.json a bazel-bep name of
# 300 characters: the lookup of either artifact's directory fails with ENAMETOOLONG. Each stays an
# unknown line that names the artifact and the error, and the other jobs' runs still print.
long_name_store="$work/s-long-names"
two_job_store "$long_name_store"
"$python" - "$long_name_store" <<'EOF'
import json, sys
from pathlib import Path
store = Path(sys.argv[1])
jobs = json.loads((store / "jobs.json").read_text())
jobs.append({**jobs[0], "id": int("1" + "0" * 299), "name": "long / long"})
(store / "jobs.json").write_text(json.dumps(jobs))
(store / "artifacts.json").write_text(json.dumps({"bazel-bep-" + "a" * 300: {"id": None, "refusal": None}}))
EOF
before=$(manifest "$long_name_store")
read_store "$long_name_store"
check "a job id of 300 digits and a bazel-bep name of 300 characters: exits 1, naming each artifact and the error, with no traceback, beside the other jobs' runs" \
  "$(is "$status:$(unknowns):$(contains "$out" '"job": "long / long", "attempt": 1, "report": null, "unknown": "the artifact bun-test-reports-10\{299\} cannot be looked up in the store .*: \[Errno 36\] File name too long: '):$(contains "$out" '^{"run": null, "unknown": "the artifact bazel-bep-a\{300\} cannot be looked up in the store .*: \[Errno 36\] File name too long: .*, so the bun_test targets its leg ran are unknown"}$'):$(contains "$out" Traceback):$(contains "$out" '"job_id": 101, .*"status": "pass"'):$(contains "$out" '"job_id": 102, .*"status": "pass"')" 1:2:true:true:false:true:true)"
check "the store of the long names after the read is the store before it, file by file" "$(is "$(manifest "$long_name_store")" "$before")"

echo "case: an exit status file, a -t pattern or a report the reader may not read is UNKNOWN by its clause, and the store's other runs still print"
# Three runs of job 101 each hold one file of mode 000: run a its exit status file, run b its -t
# pattern, run c its report. The read of each fails with PermissionError, which stays an unknown
# line of that run's clause naming the file and the error, beside job 101's readable run and job
# 102's. Root reads the files anyway, so the case needs an unprivileged user, as CI's runner is.
if [ "$(id -u)" = 0 ]; then
  check "runs as an unprivileged user, which this case needs" false
else
  unreadable_store="$work/s-unreadable-files"
  two_job_store "$unreadable_store"
  unreadable_runs="$unreadable_store/bun-test-reports-101/packages"
  for run in a b c; do cp -r "$unreadable_runs/ok" "$unreadable_runs/$run"; done
  printf 'passes' > "$unreadable_runs/b/test.xml.t"
  before=$(manifest "$unreadable_store")
  chmod 000 "$unreadable_runs/a/test.xml.exit" "$unreadable_runs/b/test.xml.t" "$unreadable_runs/c/test.xml"
  read_store "$unreadable_store"
  chmod 644 "$unreadable_runs/a/test.xml.exit" "$unreadable_runs/b/test.xml.t" "$unreadable_runs/c/test.xml"
  check "an exit status file, a -t pattern and a report of mode 000: exits 1, naming each run's clause, the file and the error, with no traceback, beside job 101's readable run and job 102's" \
    "$(is "$status:$(contains "$out" '"report": "packages/a/test.xml", "unknown": "clause 1: its exit status file test.xml.exit cannot be read: \[Errno 13\] Permission denied: '):$(contains "$out" '"report": "packages/b/test.xml", "unknown": "clause 2: its -t pattern test.xml.t cannot be read: \[Errno 13\] Permission denied: '):$(contains "$out" '"report": "packages/c/test.xml", "unknown": "clause 2: the report cannot be read: \[Errno 13\] Permission denied: '):$(contains "$out" Traceback):$(contains "$out" '"job_id": 101, .*"report": "packages/ok/test.xml", .*"status": "pass"'):$(contains "$out" '"job_id": 102, .*"status": "pass"')" 1:true:true:true:false:true:true)"
  check "the store of the unreadable files after the read is the store before it, file by file" "$(is "$(manifest "$unreadable_store")" "$before")"
fi

echo "case: an artifacts.json or a jobs.json the reader may not read ends the read on one run line that names it"
# A store whose artifacts.json, or whose jobs.json, has mode 000: the read of either fails with
# PermissionError, and with no inventory or no job list no record can be judged, so the read ends
# on one run line that names the file and the error. Root reads the files anyway, so the case needs
# an unprivileged user, as CI's runner is.
if [ "$(id -u)" = 0 ]; then
  check "runs as an unprivileged user, which this case needs" false
else
  for file in artifacts.json jobs.json; do
    unreadable_file_store="$work/s-unreadable-$file"
    two_job_store "$unreadable_file_store"
    printf '{}' > "$unreadable_file_store/artifacts.json"
    before=$(manifest "$unreadable_file_store")
    chmod 000 "$unreadable_file_store/$file"
    read_store "$unreadable_file_store"
    chmod 644 "$unreadable_file_store/$file"
    case $file in
      artifacts.json) what="artifact inventory" ;;
      jobs.json) what="job list" ;;
    esac
    check "a store whose $file has mode 000: exits 1 on one run line naming the file and the error, with no row and no traceback, and leaves the store as it was" \
      "$(is "$status:$(unknowns):$(contains "$out" "^{\"run\": null, \"unknown\": \"the store .* holds no $what this reader can read: $file: \[Errno 13\] Permission denied: "):$(grep -c '"status"' <<<"$out" || true):$(contains "$out" Traceback):$(is "$(manifest "$unreadable_file_store")" "$before")" 1:1:true:0:false:true)"
  done
fi

echo "case: a signal sent to the wrapper itself is passed to bun, and bun's status is still written"
temp="$work/t-term"
start_slow "$temp"
kill -TERM "$launched" 2>/dev/null || true
set +e
wait "$launched"
termed=$?
set -e
check "the wrapper exits with bun's status, 143 for its TERM" "$(is "$termed" 143)"
check "and wrote it" "$(contains "$(exit_of "$(slow_report "$temp")")" '"status": 143')"
store "$work/s-term" "$temp"
read_store "$work/s-term"
check "the reader exits 1, naming clause 2: bun wrote no report" \
  "$(is "$status:$(contains "$out" '"unknown": "clause 2: it has no report: bun exited 143 and wrote none')" 1:true)"

# A stand-in bun, for the shapes of a record bun does not give on demand: it writes STANDIN_REPORT
# (a file) as its report, prints STANDIN_STDERR on its standard error, and exits STANDIN_EXIT.
mkdir -p "$work/standin"
cat > "$work/standin/bun" <<'EOF'
#!/usr/bin/env bash
for word in "$@"; do case $word in --reporter-outfile=*) out=${word#*=} ;; esac; done
if [ -n "${STANDIN_REPORT:-}" ]; then cp "$STANDIN_REPORT" "$out"; fi
printf '%b' "${STANDIN_STDERR:-}" >&2
if [ -n "${STANDIN_STDERR_FILE:-}" ]; then cat "$STANDIN_STDERR_FILE" >&2; fi
if [ -n "${WRAP_STDERR_HANDOFF_AT:-}" ]; then
  # Wait until the step reader has received the initial stderr.
  read -r
  printf '%b' "${STANDIN_STDERR_TRAILER:-}" >&2
fi
if [ "${STANDIN_LATE_STDERR:-}" = yes ]; then
  # The child waits for the wrapper to reap bun, writes once, then exits and closes the pipe.
  python3 -c '
import os, sys, time
parent = int(sys.argv[1])
while True:
    try:
        os.kill(parent, 0)
    except ProcessLookupError:
        break
    time.sleep(0.01)
sys.stderr.write("x" * 99_999 + "\n")
' "$$" >/dev/null &
fi
exit "${STANDIN_EXIT:-0}"
EOF
chmod +x "$work/standin/bun"
summary_ok=' 1 pass\n 0 fail\nRan 1 test across 1 file. [1.00ms]\n'
printf '<testsuites name="bun test" tests="1"><testsuite name="src/ok.test.ts" file="src/ok.test.ts">' > "$work/cut.xml"
standin() {
  STANDIN_REPORT=$3 STANDIN_STDERR=$4 STANDIN_EXIT=$5 WRAP_PATH="$work/standin:$PATH" wrap "$1" ok "$2" bun test
}

echo "case: a process a test leaves holding bun's standard error keeps the wrapper at most DRAIN_SECONDS"
package holder holder.test.ts "$imports
test(\"leaves a child\", async () => {
  const child = Bun.spawn([\"sleep\", \"25\"], { stdout: \"ignore\", stderr: \"inherit\" });
  await Bun.write(process.env.HOLDER_PID_FILE!, String(child.pid));
  child.unref();
});"
started=$(date +%s)
HOLDER_PID_FILE="$work/holder.pid" wrap "$work/t-holder" holder test bun test
held=$(( $(date +%s) - started ))
kill "$(cat "$work/holder.pid")" 2>/dev/null || true
check "the wrapper ended within DRAIN_SECONDS (5) and a margin, not with the child ($held s)" \
  "$(is "$wrapped:$(( held < 15 ))" 0:1)"
check "and wrote zero errors at status 0" \
  "$(is "$(exit_of "$work/t-holder/bun-test-reports/packages/holder/test.xml")" '{"status": 0, "errors": 0}')"

echo "case: a child a test leaves writes past the summary buffer's limit across bun's exit, before the wrapper reaps bun"
# The real bun, and a child that writes to bun's standard error from inside the test until 2 s
# later, so its output keeps arriving between bun's summary and the reap. The step's output goes to
# /dev/null, not into a variable: the child writes far more than a variable should hold.
package flood flood.test.ts "$imports
test(\"leaves a child writing\", async () => {
  const child = Bun.spawn([\"sh\", \"-c\", \"exec timeout 2 yes 'a line a leaked child writes' >&2\"], { stdin: \"ignore\", stdout: \"ignore\", stderr: \"inherit\" });
  child.unref();
  await Bun.sleep(200);
});"
set +e
(cd "$ws/packages/flood" && RUNNER_TEMP="$work/t-flood" "$python" "$wrapper" test bun test >/dev/null 2>&1)
flood_status=$?
set -e
check "the wrapper exits 0, bun's status, despite the child's output" "$(is "$flood_status" 0)"
check "and kept bun's summary, not the child's output, in the exit status" \
  "$(is "$(exit_of "$work/t-flood/bun-test-reports/packages/flood/test.xml")" '{"status": 0, "errors": 0}')"

# A report of one failing test: the stand-in bun writes it as its report in the cases below.
cat > "$work/failed.xml" <<'EOF'
<testsuites tests="1"><testsuite name="src/test.ts" file="src/test.ts">
  <testcase name="fails" file="src/test.ts" line="1" time="0.1"><failure /></testcase>
</testsuite></testsuites>
EOF

echo "case: stderr shapes at status 0 and status 1"
ran=$'Ran 1 test across 1 file. [0.10s]\n'
summary_error=$'\n 0 pass\n 1 fail\n 1 error\n'"$ran"
earlier=$' 0 pass\n 2 errors\nRan 0 tests across 1 file. [0.10s]\n'
while IFS='|' read -r shape errors_on_failure; do
  for bun_status in 0 1; do
    errors=$errors_on_failure
    report=$work/failed.xml
    block=$summary_error
    if [ "$bun_status" = 0 ]; then
      errors=0 report=$honest
      printf -v block '\n%b' "$summary_ok"
    fi
    input="$work/shape-stderr"
    printf '%s' "$block" > "$input"
    handoff= trailer= late= capture_timeout=
    case $shape in
      snapshots) printf '%ssnapshots: +1 added\nRan %s' "${block%Ran *}" "${block##*Ran }" > "$input" ;;
      flood-after-reap) late=yes ;;
      flood-before-reap) printf '%s%099999d\n' "$block" 0 > "$input" ;;
      cut-tail-with-Ran) printf '%140000s%s' '' "${block#$'\n'}" > "$input" ;;
      65499-byte-tail) printf '%s%065498d\n' "$block" 0 > "$input" ;;
      later-files-line)
        printf '%s%065499d\n' "$block" 0 > "$input"
        handoff=$(( ${#block} + 65500 )) trailer='Removed 2 files.\n' ;;
      bare-Ran)
        handoff=${#block} trailer='child: done\nRan 3 tests across 2 files.\n' ;;
      earlier-block) printf '%s%s' "$earlier" "$block" > "$input" ;;
      long-line-before-block)
        printf '%0100000d' 0 > "$input"
        handoff=100000 trailer=$block ;;
      same-read-bare-Ran|carriage-return-Ran)
        # A single write after the handoff puts the summary and the progress line in one read.
        printf 'child: ready\n' > "$input"
        handoff=13
        if [ "$shape" = same-read-bare-Ran ]; then
          trailer=$block$'child: done\nRan 3 tests across 2 files.\n'
        else
          trailer=$block$'progress\rRan 1 test across 1 file.\n'
        fi ;;
      5000-digit-count)
        printf -v digits '%05000d' 0
        printf '\n 0 pass\n %s error\n%s%0300000d\n%b' "${digits//0/9}" "$ran" 0 "$summary_ok" > "$input"
        capture_timeout=30 ;;
      split-Ran)
        printf '%sRan 1 test acr' "${block%Ran *}" > "$input"
        handoff=$(wc -c < "$input") trailer='oss 1 file. [0.10s]\n' ;;
    esac
    temp="$work/t-shape-$shape-$bun_status"
    PYTHONINTMAXSTRDIGITS=4300 WRAP_STDERR_HANDOFF_AT=$handoff WRAP_TIMEOUT=$capture_timeout STANDIN_LATE_STDERR=$late \
      STANDIN_STDERR_FILE=$input STANDIN_STDERR_TRAILER=$trailer \
      standin "$temp" test "$report" "" "$bun_status"
    full_copy=true
    case $shape in
      flood-after-reap)
        if ! "$python" -c 'import sys; sys.exit("x" * 99_999 not in sys.stdin.read().splitlines())' <<<"$wrap_log"; then
          full_copy=false
        fi ;;
      5000-digit-count)
        # wrap strips the last newline; the here-string restores it for the byte comparison.
        if ! cmp -s "$input" - <<<"$wrap_log"; then full_copy=false; fi ;;
    esac
    check "$shape, status $bun_status" \
      "$(is "$wrapped:$(exit_of "$temp/bun-test-reports/packages/ok/test.xml"):$full_copy" \
        "$bun_status:{\"status\": $bun_status, \"errors\": $errors}:true")"
  done
done <<'EOF'
snapshots|1
flood-after-reap|1
flood-before-reap|1
cut-tail-with-Ran|null
65499-byte-tail|1
later-files-line|1
earlier-block|1
long-line-before-block|1
bare-Ran|1
same-read-bare-Ran|1
carriage-return-Ran|1
5000-digit-count|0
split-Ran|1
EOF

echo "case: the block reader classifies the lines before a trigger"
if PYTHONPATH="$script_dir" "$python" -B - > "$work/block-results" <<'PY'
from bun_test_run import block_errors, NOT_A_BLOCK, NULL

ran = b"Ran 1 test across 1 file.\n"
whole = b"\n 0 pass\n 1 fail\n 1 error\n"
colored = (b"\n 0 pass\x1b[0m\n\x1b[0m\x1b[2m 1 fail\x1b[0m\n"
           b" \x1b[0m\x1b[31m1 error\x1b[0m\n")
rows = [
    ("whole block", whole, ran, False, 1),
    ("colored block", colored, b"\x1b[0m" + ran, False, 1),
    ("snapshots and filtered tests", b"\n 0 pass\n 2 filtered out\n 1 error\nsnapshots: +1 added\n", ran, False, 1),
    ("no error line", b"\n 1 pass\n 0 fail\n", ran, False, 0),
    ("whole block after a long line in a trimmed buffer", b"x" * 65_000 + whole, ran, True, 1),
    ("start cut at line 0", whole[1:], ran, True, NULL),
    ("bare Ran after other output", b"child: done\n", ran, False, NOT_A_BLOCK),
    ("Ran at offset 0, untrimmed", b"", ran, False, NOT_A_BLOCK),
    ("Ran at offset 0, trimmed", b"", ran, True, NULL),
    ("5,000-digit count", b"\n 0 pass\n " + b"9" * 5_000 + b" error\n", ran, False, NOT_A_BLOCK),
]
for name, before, trigger, trimmed, expected in rows:
    result = block_errors(before + trigger, len(before), trimmed)
    print(name, "true" if result == expected else "false", sep="\t")
PY
then
  while IFS=$'\t' read -r name passed; do check "$name" "$passed"; done < "$work/block-results"
else
  check "block reader table imports and runs" false
fi

echo "case: real bun prints a line over 64 KiB before its summary"
package long-line output.test.ts "$imports
test(\"a\", () => { console.error(\"hello\") });
test(\"b\", () => { process.stderr.write(\"x\".repeat(100000)) });"
wrap "$work/t-real-long-line" long-line test bun test
check "the wrapper exits 0 and records zero errors" \
  "$(is "$wrapped:$(exit_of "$work/t-real-long-line/bun-test-reports/packages/long-line/test.xml")" '0:{"status": 0, "errors": 0}')"

echo "case: the last summary supplies the error count when the stderr reader is slow"
earlier_summary=$' 0 pass\n 2 errors\nRan 0 tests across 1 file. [0.10s]\n'
# The reader receives the earlier block, then pauses. The trailer fills the step's pipe,
# but bun can write its own summary into the copier's input pipe and exit.
printf -v trailer '%08191d\n%s' 0 "$summary_error"
WRAP_STDERR_HANDOFF_AT=${#earlier_summary} WRAP_STDERR_DELAY=2 STANDIN_STDERR_TRAILER=$trailer \
  standin "$work/t-slow-stderr" test "$work/failed.xml" "$earlier_summary" 1
check "the wrapper exits 1 and records the last block's one error" \
  "$(is "$wrapped:$(exit_of "$work/t-slow-stderr/bun-test-reports/packages/ok/test.xml")" '1:{"status": 1, "errors": 1}')"

echo "case: clause 2 (a report bun 1.4.4 writes): bun exits 0 and leaves a report that does not parse"
standin "$work/t-cut" test "$work/cut.xml" "$summary_ok" 0
check "the wrapper fails the step" "$(is "$wrapped" 1)"
check "naming clause 2" "$(contains "$wrap_log" '^::error::bun exited 0 and its run .*/packages/ok/test.xml breaks clause 2: the report does not parse')"
beside "$work/t-cut" cut
store "$work/s-cut" "$work/t-cut"
read_store "$work/s-cut"
check "the reader exits 1, naming clause 2" \
  "$(is "$status:$(contains "$out" '"report": "packages/ok/test.xml", "unknown": "clause 2: the report does not parse')" 1:true)"
clean_beside cut

echo "case: clause 2: an outfile bun cannot write (bun exits 0 and writes nothing)"
mkdir -p "$work/t-unwritable/bun-test-reports/packages/ok/test.xml"
wrap "$work/t-unwritable" ok test bun test
check "bun itself exited 0" "$(contains "$(exit_of "$work/t-unwritable/bun-test-reports/packages/ok/test.xml")" '"status": 0')"
check "the wrapper fails the step, naming clause 2" \
  "$(is "$wrapped:$(contains "$wrap_log" 'breaks clause 2: it has no report: bun exited 0 and wrote none')" 1:true)"
beside "$work/t-unwritable" unwritable
store "$work/s-unwritable" "$work/t-unwritable"
read_store "$work/s-unwritable"
check "the reader exits 1, naming clause 2" \
  "$(is "$status:$(contains "$out" '"report": "packages/ok/test.xml", "unknown": "clause 2: it has no report: bun exited 0 and wrote none')" 1:true)"
clean_beside unwritable

echo "case: clause 2: a test calls process.exit(0) before the run ends"
package exits e.test.ts "$imports
test(\"passes first\", () => {});
test(\"exits\", () => { process.exit(0); });
test(\"never runs\", () => { throw new Error(\"this test must not run\"); });"
wrap "$work/t-exit" exits test bun test
check "bun exited 0 and the exit record counts zero errors" \
  "$(is "$(exit_of "$work/t-exit/bun-test-reports/packages/exits/test.xml")" '{"status": 0, "errors": 0}')"
check "the wrapper fails the step, naming clause 2 alone" \
  "$(is "$wrapped:$(contains "$wrap_log" 'breaks clause 2: it has no report'):$(grep -c 'breaks clause' <<<"$wrap_log")" 1:true:1)"
beside "$work/t-exit" exit
store "$work/s-exit" "$work/t-exit"
read_store "$work/s-exit"
check "the reader exits 1, naming clause 2" \
  "$(is "$status:$(contains "$out" '"report": "packages/exits/test.xml", "unknown": "clause 2: it has no report: bun exited 0 and wrote none')" 1:true)"
clean_beside exit

echo "case: clause 2: a report cut short, or whose test count is not its number of entries"
store "$work/s4"
head -c 400 "$written" > "$work/s4/bun-test-reports-101/packages/pkg/test.xml"
read_store "$work/s4"
check "cut short: exits 1, naming clause 2" \
  "$(is "$status:$(contains "$out" '"report": "packages/pkg/test.xml", "unknown": "clause 2: the report does not parse')" 1:true)"
store "$work/s5"
python3 - "$work/s5/bun-test-reports-101/packages/pkg/test.xml" <<'EOF'
import sys, xml.etree.ElementTree as ET
tree = ET.parse(sys.argv[1])
for parent in tree.iter():
    for case in list(parent.findall("testcase")):
        if case.get("name") == "fails":
            parent.remove(case)
tree.write(sys.argv[1])
EOF
read_store "$work/s5"
check "a count off by one: exits 1, naming the two counts" \
  "$(is "$status:$(contains "$out" '"unknown": "clause 2: the report says 5 tests and holds 4 entries"')" 1:true)"

echo "case: clause 2: the report's test count is a digit but not a decimal"
store "$work/s-nondecimal-count" "$work/t-ok"
python3 - "$work/s-nondecimal-count/bun-test-reports-101/packages/ok/test.xml" <<'EOF'
import sys, xml.etree.ElementTree as ET
tree = ET.parse(sys.argv[1])
tree.getroot().set("tests", "²")
tree.write(sys.argv[1], encoding="utf-8")
EOF
read_store "$work/s-nondecimal-count"
check "non-decimal count: exits 1, naming clause 2 and the two counts with no traceback" \
  "$(is "$status:$(contains "$out" '"unknown": "clause 2: the report says \\u00b2 tests and holds 1 entries"'):$(contains "$out" Traceback)" 1:true:false)"

echo "case: clause 2: unsupported XML encodings, an oversized count, and non-finite times"
for fault in utf-7 rot13 oversized-count nan inf; do
  dir="$work/s-$fault"
  two_job_store "$dir"
  "$python" - "$dir" "$fault" <<'EOF'
import sys, xml.etree.ElementTree as ET
from pathlib import Path

report, fault = Path(sys.argv[1]) / "bun-test-reports-101/packages/ok/test.xml", sys.argv[2]
tree = ET.parse(report)
if fault in ("utf-7", "rot13"):
    report.write_text(f'<?xml version="1.0" encoding="{fault}"?>\n'
                      + ET.tostring(tree.getroot(), encoding="unicode"))
elif fault == "oversized-count":
    tree.getroot().set("tests", "9" * 5000)
    tree.write(report)
else:
    tree.find(".//testcase").set("time", fault)
    tree.write(report)
EOF
  case $fault in
    oversized-count) reason="the report's test count is longer than 64 characters\"}" ;;
    nan|inf) reason="its test 'passes' has time '$fault', which is not finite\"}" ;;
    *) reason="the report does not parse:" ;;
  esac
  set +e
  out=$("$python" "$reader" --store "$dir" --offline 2>"$work/read-errors")
  status=$?
  set -e
  check "$fault: exits 1 with a clause 2 unknown and no traceback" \
    "$(is "$status:$(contains "$out" "\"job_id\": 101, .*\"unknown\": \"clause 2: $reason"):$(contains "$(cat "$work/read-errors")" Traceback)" 1:true:false)"
  check "$fault: the next job of the store still reads as a pass" \
    "$(contains "$out" '^{"job_id": 102, .*"status": "pass"')"
  check "$fault: every output line is strict JSON" \
    "$(if "$python" -c '
import json, sys
def reject_constant(value):
    raise ValueError(value)
try:
    for line in sys.stdin:
        json.loads(line, parse_constant=reject_constant)
except ValueError:
    sys.exit(1)
' <<<"$out"; then echo true; else echo false; fi)"
done

echo "case: clause 2: suite nesting beyond the bound does not stop the reader"
store "$work/s-deep-report" "$work/t-ok"
python3 - "$work/s-deep-report/bun-test-reports-101/packages/ok/test.xml" <<'EOF'
import sys
from pathlib import Path
levels = 100_000
Path(sys.argv[1]).write_text(
    '<testsuites tests="1">' + '<testsuite name="nested">' * levels
    + '<testcase name="passes" file="src/ok.test.ts" line="2" time="0"/>'
    + '</testsuite>' * levels + '</testsuites>')
EOF
read_store "$work/s-deep-report"
check "deep XML: exits 1, naming clause 2 and the suite nesting bound with no traceback" \
  "$(is "$status:$(contains "$out" '"report": "packages/ok/test.xml", "unknown": "clause 2: the report.s <testsuite> nesting exceeds the bound of 100 levels"'):$(contains "$out" Traceback)" 1:true:false)"

echo "case: clause 2: a test with no time, line or file is a format this reader does not know, not a test of 0 s"
for attribute in time line file; do
  store "$work/s-no-$attribute"
  python3 - "$work/s-no-$attribute/bun-test-reports-101/packages/pkg/test.xml" "$attribute" <<'EOF'
import sys, xml.etree.ElementTree as ET
tree = ET.parse(sys.argv[1])
for case in tree.iter("testcase"):
    if case.get("name") == "sleeps a little":
        del case.attrib[sys.argv[2]]
tree.write(sys.argv[1])
EOF
  read_store "$work/s-no-$attribute"
  check "with no $attribute: exits 1, naming the test and the attribute" \
    "$(is "$status:$(contains "$out" "\"unknown\": \"clause 2: the report does not parse: its entry 'sleeps a little' has no $attribute attribute")" 1:true)"
  check "with no $attribute: prints no row of the report" "$(is "$(grep -c '"status"' <<<"$out" || true)" 0)"
done

echo "case: clause 2: a -t pattern beside the report that is not a literal name is refused, never compiled"
# An artifact is written by the run's own tests too: a pattern built to backtrack, against a long
# test name, would hang a reader that compiled it.
package long long.test.ts "$imports
test(\"$(printf 'a%.0s' $(seq 64))!\", () => {});"
wrap "$work/t-long" long test bun test
store "$work/s-bad-t" "$work/t-long"
printf '%s' '(a+)+$' > "$work/s-bad-t/bun-test-reports-101/packages/long/test.xml.t"
started=$(date +%s)
set +e
out=$(timeout 60 "$python" "$reader" --store "$work/s-bad-t" --offline 2>&1)
status=$?
set -e
check "a backtracking pattern: exits 1 at once, naming clause 2 and the special characters" \
  "$(is "$status:$(contains "$out" '"unknown": "clause 2: its -t pattern test.xml.t is not a literal name: it holds \$ ( ) +')":$(( $(date +%s) - started < 10 )) 1:true:1)"
# The one bound counts characters, including when UTF-8 needs four bytes for each one.
python3 -c 'print(chr(0x1f600) * 1001, end="")' > "$work/s-bad-t/bun-test-reports-101/packages/long/test.xml.t"
read_store "$work/s-bad-t"
check "a pattern longer than the bound: exits 1, naming it" \
  "$(is "$status:$(contains "$out" 'clause 2: its -t pattern test.xml.t is not a literal name: it is 1001 characters, above the bound of 1000')" 1:true)"

echo "case: clause 3 (no error outside a test): a file that does not load, in a run with no failing test"
package load a.test.ts "$imports
test(\"loads\", () => {});"
package load b.test.ts "import { x } from \"./missing\";
$imports
test(\"never\", () => { x(); });"
wrap "$work/t-load" load test bun test
check "the step fails with bun's own status" "$(is "$wrapped" 1)"
check "bun's console counts the error, and the wrapper kept it" \
  "$(is "$(contains "$wrap_log" '^ 1 error$'):$(exit_of "$work/t-load/bun-test-reports/packages/load/test.xml")" 'true:{"status": 1, "errors": 1}')"
check "bun's report holds the loaded file's one test and no failure" \
  "$(is "$(python3 -c 'import sys, xml.etree.ElementTree as ET; r = ET.parse(sys.argv[1]).getroot(); print(r.get("tests"), r.get("failures"))' "$work/t-load/bun-test-reports/packages/load/test.xml")" '1 0')"
beside "$work/t-load" load
store "$work/s-load" "$work/t-load"
read_store "$work/s-load"
check "the reader exits 1, naming clause 3 and the error" \
  "$(is "$status:$(contains "$out" '"report": "packages/load/test.xml", "unknown": "clause 3: bun counted 1 error(s) outside any test (a file that did not load')" 1:true)"
check "and clause 3 alone, not clause 5 as well" "$(is "$(grep -c '"report": "packages/load/test.xml", "unknown"' <<<"$out")" 1)"
check "still prints the test that ran" "$(contains "$(row loads)" '"status": "pass"')"
clean_beside load

echo "case: bun exits non-zero when its only test file does not load"
# It runs b.test.ts, the file that does not load, of the package load that the case above wrote.
wrap "$work/t-load-alone" load test bun test src/b.test.ts
check "bun exits 1 and the wrapper records one error" \
  "$(is "$wrapped:$(exit_of "$work/t-load-alone/bun-test-reports/packages/load/test.xml")" '1:{"status": 1, "errors": 1}')"

echo "case: bun exits non-zero on an unhandled rejection between tests"
between="$imports
test(\"passes\", () => {
  globalThis.rejectBetweenTests ??= () => { Promise.reject(new Error(\"between tests\")); };
});
if (globalThis.rejectBetweenTests) {
  globalThis.rejectBetweenTests();
  await Bun.sleep(0);
}"
package between a.test.ts "$between"
package between b.test.ts "$between"
wrap "$work/t-between" between test bun test
between_exit=$(exit_of "$work/t-between/bun-test-reports/packages/between/test.xml")
between_result=$(is "$(contains "$wrap_log" '^# Unhandled error between tests'):$wrapped:$between_exit" \
  'true:1:{"status": 1, "errors": 1}')
if [ "$between_result" != true ]; then printf '%s\nwrapper: %s, record: %s\n' "$wrap_log" "$wrapped" "$between_exit" >&2; fi
check "bun exits 1 and the wrapper records one error" "$between_result"

echo "case: clause 3: a file that does not load, in a run that also has a failing test"
package loadfail a.test.ts "$imports
test(\"loads\", () => {});
test(\"fails here\", () => { expect(1).toBe(2); });"
package loadfail b.test.ts "import { x } from \"./missing\";
$imports
test(\"never\", () => { x(); });"
wrap "$work/t-loadfail" loadfail test bun test
beside "$work/t-loadfail" loadfail
store "$work/s-loadfail" "$work/t-loadfail"
read_store "$work/s-loadfail"
check "the reader exits 1, naming clause 3, though the report holds a failing test" \
  "$(is "$status:$(contains "$out" '"report": "packages/loadfail/test.xml", "unknown": "clause 3: bun counted 1 error(s)')" 1:true)"
check "and prints both tests the report holds" "$(is "$(row 'fails here' | grep -c fail):$(row loads | grep -c pass)" 1:1)"
clean_beside loadfail

echo "case: clause 3: a file that does not load, in a run whose summary also prints the snapshot it added"
# bun 1.4.4 prints `snapshots: +1 added` between ` 1 error` and `Ran N tests across M files.` when
# a run writes a new snapshot (--update-snapshots, or CI=false).
package snapload a.test.ts "$imports
test(\"snaps\", () => { expect({ a: 1 }).toMatchSnapshot(); });
test(\"fails here\", () => { expect(1).toBe(2); });"
package snapload b.test.ts "import { x } from \"./missing\";
$imports
test(\"never\", () => { x(); });"
wrap "$work/t-snapload" snapload test bun test --update-snapshots
check "bun's console counts the error above its snapshots line" \
  "$(is "$(contains "$wrap_log" '^ 1 error$'):$(contains "$wrap_log" '^snapshots: +1 added$')" true:true)"
check "the wrapper kept bun's count of errors" \
  "$(is "$(exit_of "$work/t-snapload/bun-test-reports/packages/snapload/test.xml")" '{"status": 1, "errors": 1}')"
beside "$work/t-snapload" snapload
store "$work/s-snapload" "$work/t-snapload"
read_store "$work/s-snapload"
check "the reader exits 1, naming clause 3, though the report holds a failing test" \
  "$(is "$status:$(contains "$out" '"report": "packages/snapload/test.xml", "unknown": "clause 3: bun counted 1 error(s)')" 1:true)"
clean_beside snapload

echo "case: status 0 records zero errors regardless of stderr"
standin "$work/t-nosummary" test "$honest" "" 0
check "no summary: the wrapper exits 0 and records zero errors" \
  "$(is "$wrapped:$(exit_of "$work/t-nosummary/bun-test-reports/packages/ok/test.xml")" '0:{"status": 0, "errors": 0}')"
standin "$work/t-errors" test "$honest" ' 1 pass\n 0 fail\n 2 errors\nRan 1 test across 1 file. [1.00ms]\n' 0
check "a block claiming two errors: the wrapper exits 0 and records zero errors" \
  "$(is "$wrapped:$(exit_of "$work/t-errors/bun-test-reports/packages/ok/test.xml")" '0:{"status": 0, "errors": 0}')"

echo "case: clause 3: bun exits non-zero without a summary"
standin "$work/t-nosummary-failure" test "$work/failed.xml" "" 1
store "$work/s-nosummary-failure" "$work/t-nosummary-failure"
read_store "$work/s-nosummary-failure"
reason="clause 3: the wrapper read no whole summary block (for example, bun printed none, "
reason+="the start was cut from the wrapper's 64 KiB buffer, a line inside the block was not a "
reason+="summary line, or the step's log reader stalled past DRAIN_SECONDS before the wrapper "
reason+="reached the block), so its count of errors outside any test is unknown"
check "the reader exits 1 and gives the cause of the unknown error count" \
  "$(is "$status:$(contains "$out" "$reason")" 1:true)"

echo "case: an error line before a summary is not part of the block"
standin "$work/t-stray" test "$work/failed.xml" ' 9 error\na line a test printed\n 0 pass\n 1 fail\nRan 1 test across 1 file.\n' 1
check "the wrapper exits 1 and records zero errors" \
  "$(is "$wrapped:$(exit_of "$work/t-stray/bun-test-reports/packages/ok/test.xml")" '1:{"status": 1, "errors": 0}')"

echo "case: clause 3: bun that cannot start (not on PATH)"
WRAP_PATH="$work/empty" wrap "$work/t-nobun" ok test bun test
check "the wrapper exits 127, naming the error" "$(is "$wrapped:$(contains "$wrap_log" '::error::bun_test_run.py: bun could not start')" 127:true)"
check "and wrote why beside the marker" "$(contains "$(exit_of "$work/t-nobun/bun-test-reports/packages/ok/test.xml")" '"status": 127, "errors": null, "start": ')"
store "$work/s-nobun" "$work/t-nobun"
read_store "$work/s-nobun"
check "the reader exits 1, naming clause 3, not a cancel" \
  "$(is "$status:$(contains "$out" '"unknown": "clause 3: bun could not start (')" 1:true)"
check "and no clause 1" "$(is "$(contains "$out" 'clause 1')" false)"

echo "case: clause 4 (no failure with no line): a beforeAll that throws"
package hook a.test.ts "$imports
describe(\"guarded\", () => {
  beforeAll(() => { throw new Error(\"boom\"); });
  test(\"never runs\", () => {});
});
describe(\"guarded too\", () => {
  beforeAll(() => { throw new Error(\"boom again\"); });
  test(\"never runs either\", () => {});
});
test(\"plain\", () => {});"
wrap "$work/t-hook" hook test bun test
check "the step fails with bun's status" "$(is "$wrapped" 1)"
beside "$work/t-hook" hook
store "$work/s-hook" "$work/t-hook"
read_store "$work/s-hook"
check "the reader exits 1, naming clause 4, the describe and the file" \
  "$(is "$status:$(contains "$out" "\"unknown\": \"clause 4: a beforeAll or afterAll hook of 'guarded' in packages/hook/src/a.test.ts threw: the tests of that describe may not have run, and those that did not are not in the report\"")" 1:true)"
check "two hooks that threw give two clause 4 lines, one for each" \
  "$(is "$(grep -c '"report": "packages/hook/test.xml", "unknown": "clause 4: ' <<<"$out")" 2)"
check "and prints the report's other test beside it" "$(contains "$(row plain)" '"status": "pass"')"
check "and no clause 2 or clause 5" "$(is "$(contains "$out" 'clause [25]')" false)"
clean_beside hook

echo "case: clause 4: an afterAll at the top of a file that throws"
package afterall a.test.ts "$imports
afterAll(() => { throw new Error(\"late\"); });
test(\"ran\", () => {});"
wrap "$work/t-afterall" afterall test bun test
store "$work/s-afterall" "$work/t-afterall"
read_store "$work/s-afterall"
check "the reader exits 1, naming clause 4 at the top of the file" \
  "$(is "$status:$(contains "$out" '"unknown": "clause 4: a beforeAll or afterAll hook at the top in packages/afterall/src/a.test.ts threw: the tests of that file may not have run, and those that did not are not in the report"')" 1:true)"
check "and prints the test that ran, which the report holds" "$(contains "$(row ran)" '"status": "pass"')"

echo "case: clause 4: a --parallel worker that crashes"
package crash a.test.ts "$imports
test(\"a1\", () => {});"
package crash b.test.ts "$imports
test(\"b1 ran\", () => {});
test(\"dies\", () => { process.kill(process.pid, \"SIGKILL\"); });"
wrap "$work/t-crash" crash test bun test --parallel=2
check "the step fails with bun's status" "$(is "$wrapped" 1)"
beside "$work/t-crash" crash
store "$work/s-crash" "$work/t-crash"
read_store "$work/s-crash"
check "the reader exits 1, naming clause 4 and the file the worker ran" \
  "$(is "$status:$(contains "$out" '"unknown": "clause 4: the --parallel worker running packages/crash/src/b.test.ts crashed: the tests of that file it had not reported are not in the report"')" 1:true)"
check "and prints the other file's test" "$(contains "$(row a1)" '"status": "pass"')"
check "and the crashed file's test it had reported" "$(contains "$(row 'b1 ran')" '"status": "pass"')"
clean_beside crash

echo "case: clause 4: the hooks of a skipped describe are entries bun writes with no line, and no test"
package hooks hooks.test.ts "$imports
describe.skipIf(true)(\"skipped with hooks\", () => {
  beforeAll(() => {});
  afterAll(() => {});
  test(\"inner\", () => {});
});
test(\"plain\", () => {});"
wrap "$work/t-hooks" hooks test bun test
hooked="$work/t-hooks/bun-test-reports/packages/hooks/test.xml"
check "the wrapper exits 0" "$(is "$wrapped" 0)"
check "bun wrote two (unnamed) entries with no line, and counted them" \
  "$(is "$(python3 -c '
import sys, xml.etree.ElementTree as ET
root = ET.parse(sys.argv[1]).getroot()
hooks = [c for c in root.iter("testcase") if c.get("name") == "(unnamed)" and c.get("line") is None]
print(len(hooks), root.get("tests"))' "$hooked")" '2 4')"
store "$work/s-hooks" "$work/t-hooks"
read_store "$work/s-hooks"
check "exits 0, printing the two tests and no entry of a hook" \
  "$(is "$status:$(grep -o '"name": "[^"]*"' <<<"$out" | tr '\n' ';')" '0:"name": "skipped with hooks > inner";"name": "plain";')"
entry() {
  store "$1" "$work/t-hooks"
  python3 - "$1/bun-test-reports-101/packages/hooks/test.xml" "$2" <<'EOF'
import sys, xml.etree.ElementTree as ET
tree = ET.parse(sys.argv[1])
case = next(c for c in tree.iter("testcase") if c.get("name") == "(unnamed)")
exec(sys.argv[2])
tree.write(sys.argv[1])
EOF
  read_store "$1"
}
entry "$work/s-hook-line" 'case.set("line", "3"); case.set("time", "0")'
check "a skipped (unnamed) entry with a line is a test, read as a skip" \
  "$(is "$status:$(row 'skipped with hooks > (unnamed)' | grep -c '"status": "skip"')" 0:1)"
entry "$work/s-hook-ran" 'case.remove(case.find("skipped"))'
check "an (unnamed) entry with no line, neither skipped nor failed, breaks clause 2" \
  "$(is "$status:$(contains "$out" "clause 2: the report does not parse: its entry 'skipped with hooks > (unnamed)' has no line")" 1:true)"
entry "$work/s-hook-name" 'case.set("name", "(another)")'
check "a skipped entry with no line of another name breaks clause 2" \
  "$(is "$status:$(contains "$out" "clause 2: the report does not parse: its entry 'skipped with hooks > (another)' has no line")" 1:true)"

echo "case: clause 5 (a non-zero exit the record explains): bun exits non-zero with nothing to show for it"
standin "$work/t-unexplained" test "$honest" "$summary_ok" 3
check "the wrapper exits with bun's status" "$(is "$wrapped" 3)"
store "$work/s-unexplained" "$work/t-unexplained"
read_store "$work/s-unexplained"
check "the reader exits 1, naming clause 5" \
  "$(is "$status:$(contains "$out" '"unknown": "clause 5: bun exited 3, and the record shows no failure that explains it"')" 1:true)"
check "and prints the test the report holds" "$(contains "$(row passes)" '"status": "pass"')"

echo "case: a run given -t keeps its pattern, and a test it did not select is unselected, not skipped"
package sel selection.test.ts "$imports
describe(\"group\", () => {
  test(\"picked one\", () => {});
  test.skip(\"picked but skipped\", () => {});
});
test(\"left out\", () => {});"
wrap "$work/t-sel" sel test bun test -t "group picked"
selected="$work/t-sel/bun-test-reports/packages/sel/test.xml"
check "the wrapper exits 0" "$(is "$wrapped" 0)"
check "the wrapper wrote the pattern beside the report" "$(is "$(cat "$selected.t")" 'group picked')"
store "$work/s7" "$work/t-sel"
read_store "$work/s7"
check "exits 0" "$(is "$status" 0)"
check "bun wrote the test.skip and the test -t left out, both as <skipped>" \
  "$(is "$(python3 - "$selected" <<'EOF'
import sys, xml.etree.ElementTree as ET
print(sorted(c.get("name") for c in ET.parse(sys.argv[1]).iter("testcase") if c.find("skipped") is not None))
EOF
)" "['left out', 'picked but skipped']")"
check "the selected test passed" "$(contains "$(row 'group > picked one')" '"status": "pass"')"
check "the selected test.skip is a skip" "$(contains "$(row 'group > picked but skipped')" '"status": "skip"')"
check "the test the pattern left out is unselected" "$(contains "$(row 'left out')" '"status": "unselected"')"
check "the files beside the report are read as no run of their own" "$(is "$(unknowns)" 0)"
rm -f "$work/s7/bun-test-reports-101/packages/sel/test.xml.t"
read_store "$work/s7"
check "with no pattern beside it, the left-out test reads as a skip" "$(contains "$(row 'left out')" '"status": "skip"')"
wrap "$work/t-sel-long" sel test bun test "--test-name-pattern=group picked"
check "the pattern's --test-name-pattern=<p> form is kept too" "$(is "$wrapped:$(cat "$work/t-sel-long/bun-test-reports/packages/sel/test.xml.t")" '0:group picked')"

echo "case: an attached -t pattern is kept on the command line and in a script"
# It runs the package sel that the case above wrote, and writes that package's package.json, which no
# later case reads.
wrap "$work/t-sel-attached" sel cli bun test -tpicked
check "the wrapper writes picked from a command-line -tpicked" \
  "$(is "$wrapped:$(cat "$work/t-sel-attached/bun-test-reports/packages/sel/cli.xml.t" 2>/dev/null || echo none)" 0:picked)"
store "$work/s-sel-attached" "$work/t-sel-attached"
read_store "$work/s-sel-attached"
check "the test left out by the command-line -tpicked is unselected" \
  "$(is "$status:$(contains "$(row 'left out')" '"status": "unselected"')" 0:true)"
printf '%s\n' '{"scripts": {"picked": "bun test -tpicked"}}' > "$ws/packages/sel/package.json"
wrap "$work/t-sel-attached-script" sel test bun run picked
check "the wrapper writes picked from a package script's -tpicked" \
  "$(is "$wrapped:$(cat "$work/t-sel-attached-script/bun-test-reports/packages/sel/test.xml.t" 2>/dev/null || echo none)" 0:picked)"

echo "case: the wrapper refuses, before bun starts, a run whose record could not be whole"
cat > "$ws/packages/ok/package.json" <<'EOF'
{"scripts": {
  "test": "bun test",
  "chain": "bun test src && bun test src",
  "newline": "bun test src\nbun test src",
  "carriage-return": "bun test src\r",
  "build": "tsc",
  "picked": "bun test -t passes",
  "dots": "bun test --reporter=dots"
}}
EOF
refused() {
  local name=$1
  shift
  wrap "$work/t-refused" ok "$name" "$@"
  refusal=false
  if [ "$wrapped" = 2 ] && [ ! -e "$work/t-refused/bun-test-reports/packages/ok/$name.xml.run" ]; then refusal=true; fi
}
refused re bun test -t '(?<g>x)'
check "a -t pattern that is not a literal name, which bun would run" "$refusal"
check "and says so, naming its special characters" "$(contains "$wrap_log" "the -t pattern '(?<g>x)' is not a literal name: it holds ( ) ?")"
refused attached-re bun test '-t(a+)+$'
check "an attached pattern with special characters is refused before bun starts" \
  "$(is "$refusal:$(contains "$wrap_log" 'is not a literal name')" true:true)"
refused dots bun run dots
check "a reporter the script gives" "$refusal"
refused twice bun run picked -t other
check "a -t the script gives, and one the command adds" "$refusal"
refused chain bun run chain
check "a bun run of a script that chains two bun tests" "$refusal"
check "and says the reporter would reach the last alone" "$(contains "$wrap_log" "not one \`bun test\` command")"
refused newline bun run newline
check "a bun run of a script that chains two bun tests with a newline is refused before bun starts" \
  "$(is "$refusal:$(contains "$wrap_log" "not one \`bun test\` command")" true:true)"
refused carriage-return bun run carriage-return
check "a bun run of a script with a carriage return is refused before bun starts" \
  "$(is "$refusal:$(contains "$wrap_log" "not one \`bun test\` command")" true:true)"
refused build bun run build
check "a bun run of a script that is no bun test" "$refusal"
refused none bun run none
check "a bun run of a script the package does not have" "$refusal"
set +e
subdir=$(cd "$ws/packages/ok/src" && RUNNER_TEMP="$work/t-refused" "$python" "$wrapper" sub bun run test 2>&1)
subdir_status=$?
set -e
check "a bun run from a directory with no package.json" \
  "$(is "$subdir_status:$(contains "$subdir" 'which holds no package.json')" 2:true)"
refused 'aé' bun test
check "a report name with a letter outside ASCII" "$refusal"
refused other node test
check "a command that is no bun" "$refusal"
refused other bun test --reporter=dots
check "a command with a reporter of its own" "$refusal"
refused other bun test -t a --test-name-pattern=b
check "two -t patterns, in either form" "$refusal"
wrap "$work/t-refused" ok taken bun test
wrap "$work/t-refused" ok taken bun test
check "a name another run of the job took" "$(is "$wrapped:$(contains "$wrap_log" 'already wrote')" 2:true)"
set +e
outside=$(cd "$work" && RUNNER_TEMP="$work/t-refused" "$python" "$wrapper" outside bun test 2>&1)
outside_status=$?
set -e
check "a working directory outside the workspace" \
  "$(is "$outside_status:$(contains "$outside" 'is outside GITHUB_WORKSPACE')" 2:true)"
wrap "$work/t-script" ok test bun run test
check "and runs a bun run of a script that is one bun test" "$(is "$wrapped:$(exit_of "$work/t-script/bun-test-reports/packages/ok/test.xml")" '0:{"status": 0, "errors": 0}')"
wrap "$work/t-script" ok picked bun run picked
check "and keeps the -t pattern a script gives, as the command's" "$(is "$wrapped:$(cat "$work/t-script/bun-test-reports/packages/ok/picked.xml.t")" '0:passes')"

echo "case: a job's record: nothing uploaded, no run, a cancel, a store of another reader, an artifact of no job"
store "$work/s2"
rm -rf "$work/s2/bun-test-reports-101"
read_store "$work/s2"
check "an artifact the store does not hold: exits 1, saying so, not that GitHub has none" \
  "$(is "$status:$(contains "$out" '"job_id": 101.*"unknown": "the store .*/s2 holds no bun-test-reports-101; its upload step concluded success"')" 1:true)"
store "$work/s3"
rm -rf "$work/s3/bun-test-reports-101/packages"
read_store "$work/s3"
check "an artifact that holds no run: exits 1" \
  "$(is "$status:$(contains "$out" '"unknown": "the artifact bun-test-reports-101 holds no run: no report and no run marker"')" 1:true)"
store "$work/s6"
python3 - "$work/s6/jobs.json" <<'EOF'
import json, sys
jobs = json.load(open(sys.argv[1]))
jobs[0]["conclusion"] = "cancelled"
json.dump(jobs, open(sys.argv[1], "w"))
EOF
read_store "$work/s6"
check "a cancelled job: exits 1, saying its later steps did not run" \
  "$(is "$status:$(contains "$out" '"job_id": 101.*"report": null, "unknown": "the job ended cancelled: its bun test steps after the cancel did not run')" 1:true)"
check "and still prints the tests its reports hold" "$(is "$(grep -c '"status"' <<<"$out")" 5)"
mkdir -p "$work/s-nojobs"
read_store "$work/s-nojobs"
check "no jobs.json: exits 1 with one run line, and no traceback" \
  "$(is "$status:$(contains "$out" '^{"run": null, "unknown": "the store .* holds no job list this reader can read: jobs.json: \[Errno 2\] No such file or directory: '):$(contains "$out" Traceback)" 1:true:false)"
store "$work/s-oldjobs"
python3 - "$work/s-oldjobs/jobs.json" <<'EOF'
import json, sys
jobs = json.load(open(sys.argv[1]))
for job in jobs:
    del job["attempt"]
json.dump(jobs, open(sys.argv[1], "w"))
EOF
read_store "$work/s-oldjobs"
check "a job list without attempts: exits 1, naming what it lacks, and prints no row" \
  "$(is "$status:$(contains "$out" 'lacks its id, name, conclusion, attempt or steps'):$(grep -c '"status"' <<<"$out" || true)" 1:true:0)"
store "$work/s-renamed"
python3 - "$work/s-renamed/jobs.json" <<'EOF'
import json, sys
jobs = json.load(open(sys.argv[1]))
jobs[0]["steps"][1]["name"] = "Upload the reports"
json.dump(jobs, open(sys.argv[1], "w"))
EOF
read_store "$work/s-renamed"
check "an artifact of a job with no upload step of that name: exits 1, naming it" \
  "$(is "$status:$(contains "$out" "\"unknown\": \"the artifact bun-test-reports-101 is named for no job of the run with a step named 'Keep the bun test reports'")" 1:true)"
store "$work/s-partial" "$work/t-ok"
mkdir -p "$work/s-partial/bun-test-reports-999.partial"
read_store "$work/s-partial"
check "a download's .partial directory left in the store is no artifact" "$(is "$status:$(unknowns)" 0:0)"

# A Bazel leg's artifact in the older layout, which earlier runs uploaded: bep.json, targets.txt and
# the testlogs directory of each target at its root. Each bun_test target's test.xml is the real
# bun's JUnit report of scratch test files, written from the directory bazel/bun/runner.sh runs bun
# in (the package, or a BUILD call's `directory`), as the runner has bun write Bazel's
# XML_OUTPUT_FILE. The job list, the build events (in Bazel 8.9.0's shape) and the BUILD files under
# --root are stand-ins.
package bz a.test.ts "$imports
describe(\"outer\", () => {
  describe(\"inner\", () => {
    test(\"passes\", () => { expect(1).toBe(1); });
  });
  test.skip(\"is skipped\", () => {});
});
test(\"fails\", () => { expect(1).toBe(2); });
test.todo(\"is to do\");"
package bz b.test.ts "$imports
test(\"b passes\", () => {});"
cat > "$ws/packages/bz/BUILD.bazel" <<'EOF'
load("//bazel/bun:defs.bzl", "bun_script_test", "bun_test")
load("//bazel/sh:defs.bzl", "harness_test")

bun_test(
    name = "bun_test",
    srcs = glob(["src/*.test.ts"]),
)

bun_script_test(
    name = "typecheck",
    directory = "elsewhere",
)

harness_test(
    name = "bun_test_x_test",
    src = "bun_test_x.test.sh",
)
EOF
mkdir -p "$ws/scripts/bz"
printf '%s\n' "$imports" 'test("c passes", () => {});' > "$ws/scripts/bz/c.test.ts"
cat > "$ws/scripts/bz/BUILD.bazel" <<'EOF'
load("//bazel/bun:defs.bzl", "bun_test")

bun_test(
    name = "bun_test",
    srcs = ["c.test.ts"],
    bun_args = ["scripts/bz/"],
    directory = "",
    script = None,
)
EOF
testlogs="$work/bz-testlogs"
bun_xml() { # bun_xml <directory from the root> <report> [bun test argument]...: the real bun's report
  local directory=$1 report=$2
  shift 2
  mkdir -p "$(dirname "$report")"
  (cd "$ws/$directory" && bun test "$@" --reporter=junit "--reporter-outfile=$report" >/dev/null 2>&1) || true
}
bun_xml packages/bz "$testlogs/packages/bz/bun_test/test.xml"
bun_xml . "$testlogs/scripts/bz/bun_test/test.xml" ./scripts/bz/
# The test.xml Bazel writes for a target that wrote none: a bun_script_test's, or a bun_test's
# whose bun wrote no report.
bazel_xml='<?xml version="1.0" encoding="UTF-8"?>
<testsuites>
  <testsuite name="packages/bz/typecheck" tests="1" failures="0" errors="0">
    <testcase name="packages/bz/typecheck" status="run" duration="11" time="11"></testcase>
  </testsuite>
</testsuites>'
mkdir -p "$testlogs/packages/bz/typecheck"
printf '%s\n' "$bazel_xml" > "$testlogs/packages/bz/typecheck/test.xml"
# The leg's Bazel command starts at 10:01, inside job 301's 10:00 to 10:10.
epoch_ms() { "$python" -c 'import sys; from datetime import datetime; print(int(datetime.fromisoformat(sys.argv[1]).timestamp() * 1000))' "$1"; }
bz_start=$(epoch_ms 2026-11-27T10:01:00+00:00)
# bep <artifact dir> <start ms> <label>=<status>...: the leg's bep.json: started, the pattern's
# expansion, each target configured and its testResult (none for the status `none`) naming its
# test.log and test.xml under bazel-out/k8-fastbuild/testlogs/, and buildFinished.
bep() {
  "$python" - "$@" <<'EOF'
import json, sys
where, start, *targets = sys.argv[1:]
out = "file:///home/runner/.cache/bazel/_bazel_runner/0123/execroot/_main/bazel-out/k8-fastbuild/testlogs"
labels = [target.rsplit("=", 1)[0] for target in targets]
events = [{"id": {"started": {}}, "started": {"uuid": "u", "startTimeMillis": start, "buildToolVersion": "8.9.0",
                                              "command": "test"}},
          {"id": {"pattern": {"pattern": labels}}, "children": [{"targetConfigured": {"label": l}} for l in labels],
           "expanded": {}}]
for target in targets:
    label, status = target.rsplit("=", 1)
    path = label[2:].replace(":", "/")
    events.append({"id": {"targetConfigured": {"label": label}}, "configured": {"targetKind": "sh_test rule"}})
    if status != "none":
        events.append({"id": {"testResult": {"label": label, "run": 1, "shard": 1, "attempt": 1}},
                       "testResult": {"testActionOutput": [{"name": "test.log", "uri": f"{out}/{path}/test.log"},
                                                           {"name": "test.xml", "uri": f"{out}/{path}/test.xml"}],
                                      "status": status}})
events.append({"id": {"buildFinished": {}}, "finished": {"finishTimeMillis": str(int(start) + 30000)}})
with open(f"{where}/bep.json", "w") as bep:
    bep.writelines(json.dumps(event) + "\n" for event in events)
EOF
}
# bazel_store <dir> <label>=<status>...: a store of job 301, bz / bz (10:00 to 10:10), beside a lint
# job, and its leg's artifact bazel-bep-bz-bz-1, whose Bazel command started at BZ_START (10:01),
# holding each target's testlogs directory.
bazel_store() {
  local dir=$1 leg="$1/bazel-bep-bz-bz-1" target
  shift
  mkdir -p "$leg"
  cat > "$dir/jobs.json" <<'EOF'
[{"id": 301, "name": "bz / bz", "conclusion": "failure", "attempt": 1, "steps": [{"name": "Run the reached bz targets with Bazel", "conclusion": "failure"}], "started_at": "2026-11-27T10:00:00Z", "completed_at": "2026-11-27T10:10:00Z"},
 {"id": 302, "name": "lint / lint", "conclusion": "success", "attempt": 1, "steps": [{"name": "Lint", "conclusion": "success"}], "started_at": "2026-11-27T10:00:00Z", "completed_at": "2026-11-27T10:10:00Z"}]
EOF
  bep "$leg" "${BZ_START:-$bz_start}" "$@"
  for target in "$@"; do
    target=${target%=*}
    target=${target#//}
    target=${target/://}
    if [ -d "$testlogs/$target" ]; then mkdir -p "$leg/testlogs/$target" && cp -r "$testlogs/$target/." "$leg/testlogs/$target/"; fi
  done
  printf '%s\n' "${@%=*}" > "$leg/targets.txt"
}
# read_bazel <store> [reader argument]...: read_store, --root the scratch workspace
read_bazel() { read_store "$1" --root "$ws" "${@:2}"; }
bz_xml="bazel-bep-bz-bz-1/testlogs/packages/bz/bun_test/test.xml"
# The Bazel fixtures need both reports bun_xml has the real bun write: a missing or empty one stops
# the harness here, before any Bazel reader check runs.
for bz_report in "$testlogs/packages/bz/bun_test/test.xml" "$testlogs/scripts/bz/bun_test/test.xml"; do
  if [ ! -s "$bz_report" ]; then
    echo "setup error: the real bun wrote no report, or an empty one, at $bz_report" >&2
    exit 1
  fi
done

echo "case: a Bazel bun_test target's test.xml reads into the rows a wrapper's report gives, its files from the directory bun ran in"
bazel_store "$work/s-bazel" //packages/bz:bun_test=FAILED //packages/bz:typecheck=PASSED //scripts/bz:bun_test=PASSED
read_bazel "$work/s-bazel" --require-file packages/bz/src/a.test.ts --require-file ./packages/bz/src/b.test.ts \
  --require-file scripts/bz/c.test.ts
check "exits 0 with no unknown line, each required file holding entries" "$(is "$status:$(unknowns)" 0:0)"
check "a nested test's name holds its describe blocks, and its file is from the package bun ran in" \
  "$(is "$(row 'outer > inner > passes')" '{"attempt": 1, "file": "packages/bz/src/a.test.ts", "job_id": 301, "line": 4, "report": "bazel-bep-bz-bz-1 //packages/bz:bun_test", "status": "pass"}')"
check "a failure, a skip and a todo keep their statuses" \
  "$(is "$(row fails | grep -c '"status": "fail"'):$(row 'outer > is skipped' | grep -c '"status": "skip"'):$(row 'is to do' | grep -c '"status": "todo"')" 1:1:1)"
check "a target whose BUILD call runs bun at the root has its file from the root" \
  "$(is "$(row 'c passes')" '{"attempt": 1, "file": "scripts/bz/c.test.ts", "job_id": 301, "line": 2, "report": "bazel-bep-bz-bz-1 //scripts/bz:bun_test", "status": "pass"}')"
check "six rows, each of job 301, bz / bz, and none of the typecheck target, which is no bun_test" \
  "$(is "$(grep -c '^{"job_id": 301, "job": "bz / bz", "attempt": 1, ' <<<"$out"):$(contains "$out" typecheck)" 6:false)"
check "a test's seconds are the time bun wrote for it" \
  "$(python3 -c '
import json, sys, xml.etree.ElementTree as ET
time = [float(c.get("time")) for c in ET.parse(sys.argv[1]).iter("testcase") if c.get("name") == "b passes"]
print("true" if [json.loads(l)["seconds"] for l in sys.stdin if "\"b passes\"" in l] == time else "false")' "$work/s-bazel/$bz_xml" <<<"$out")"

# run_store <dir> <run> <label>=<status>...: bazel_store's store, with job 301 named bz (1) and its
# leg's artifact laid out as .github/scripts/ci-leg.sh uploads a current leg's: bazel-bep-bz-1, whose
# run directory <run> holds the run's bep.json and testlogs/, and the run's Go ledger
# go-test-events/bazel/bz-1/ its targets.txt and a copy of its bep.json, which is no run of its own.
run_store() {
  local dir=$1 run="$1/bazel-bep-bz-1/$2"
  shift 2
  bazel_store "$dir" "$@"
  mkdir -p "$run/go-test-events/bazel/bz-1"
  mv "$dir/bazel-bep-bz-bz-1/bep.json" "$dir/bazel-bep-bz-bz-1/testlogs" "$run/"
  mv "$dir/bazel-bep-bz-bz-1/targets.txt" "$run/go-test-events/bazel/bz-1/"
  cp "$run/bep.json" "$run/go-test-events/bazel/bz-1/"
  rmdir "$dir/bazel-bep-bz-bz-1"
  sed -i 's|"name": "bz / bz"|"name": "bz (1)"|' "$dir/jobs.json"
}
for bazel_run in ordinary fresh; do
  echo "case: a current leg's $bazel_run/ run reads whole, its rows job 301's, each report the artifact, the run and the target"
  run_store "$work/s-bazel-$bazel_run" "$bazel_run" \
    //packages/bz:bun_test=FAILED //packages/bz:typecheck=PASSED //scripts/bz:bun_test=PASSED
  read_bazel "$work/s-bazel-$bazel_run" --require-file packages/bz/src/a.test.ts \
    --require-file packages/bz/src/b.test.ts --require-file scripts/bz/c.test.ts
  check "$bazel_run/: exits 0 with no unknown line, each required file holding entries" "$(is "$status:$(unknowns)" 0:0)"
  check "$bazel_run/: six rows, each of job 301, bz (1), its report bazel-bep-bz-1/$bazel_run and the target" \
    "$(is "$(grep -c "^{\"job_id\": 301, \"job\": \"bz (1)\", \"attempt\": 1, \"report\": \"bazel-bep-bz-1/$bazel_run //" <<<"$out" || true):$(grep -c '"status"' <<<"$out" || true)" 6:6)"
  check "$bazel_run/: each test once, as the ledger's copy of the build events is no second run" \
    "$(is "$(row 'c passes'):$(grep '"status"' <<<"$out" | sort | uniq -d | wc -l)" "{\"attempt\": 1, \"file\": \"scripts/bz/c.test.ts\", \"job_id\": 301, \"line\": 2, \"report\": \"bazel-bep-bz-1/$bazel_run //scripts/bz:bun_test\", \"status\": \"pass\"}:0")"
done

echo "case: a current leg's run is matched to the matrix job its artifact's name names, not to another leg of the matrix that ran then"
run_store "$work/s-bazel-matrix" ordinary //packages/bz:bun_test=FAILED //scripts/bz:bun_test=PASSED
"$python" - "$work/s-bazel-matrix/jobs.json" <<'EOF'
import json, sys
jobs = json.load(open(sys.argv[1]))
json.dump(jobs + [{**jobs[0], "id": 303, "name": "bz (2)"}], open(sys.argv[1], "w"))
EOF
read_bazel "$work/s-bazel-matrix"
check "bz (1) and bz (2) ran when the leg started: exits 0 with no unknown line, its six rows job 301's, bz (1)" \
  "$(is "$status:$(unknowns):$(grep -c '^{"job_id": 301, "job": "bz (1)", "attempt": 1, "report": "bazel-bep-bz-1/ordinary //' <<<"$out" || true):$(grep -c '"status"' <<<"$out" || true)" 0:0:6:6)"
"$python" - "$work/s-bazel-matrix/jobs.json" <<'EOF'
import json, sys
jobs = json.load(open(sys.argv[1]))
json.dump([job for job in jobs if job["name"] == "bz (2)"], open(sys.argv[1], "w"))
EOF
read_bazel "$work/s-bazel-matrix"
check "bz (2) alone in the job list: exits 1, naming the leg with no job that its name names, and prints its rows with no job" \
  "$(is "$status:$(unknowns):$(contains "$out" '^{"run": null, "unknown": "the artifact bazel-bep-bz-1 holds a bun_test target in ordinary/bep.json, and no job of the run that it names (bazel-bep-<job>-<leg> names the job <job> (<leg>)) ran when its Bazel command started (2026-11-27T10:01:00.000+00:00), so its tests are printed with no job"}$'):$(grep -c '^{"job_id": null, "job": null, "attempt": null, "report": "bazel-bep-bz-1/ordinary //' <<<"$out" || true)" 1:1:true:6)"

echo "case: a bazel-bep artifact that holds only empty-part is the leg of a validated empty part, which gives no line"
# .github/scripts/ci-leg.sh validate writes empty-part, the selection manifest's SHA-256, at the root
# of a leg whose part the selection gave no target, and that leg runs no test: its artifact holds
# that file alone. The store holds such a leg, bazel-bep-bz-2, beside the current leg bazel-bep-bz-1.
run_store "$work/s-bazel-empty-part" ordinary //packages/bz:bun_test=FAILED //scripts/bz:bun_test=PASSED
mkdir -p "$work/s-bazel-empty-part/bazel-bep-bz-2"
printf '%064x\n' 0 > "$work/s-bazel-empty-part/bazel-bep-bz-2/empty-part"
read_bazel "$work/s-bazel-empty-part" --require-file scripts/bz/c.test.ts
check "beside a current leg: exits 0 with no unknown line, printing the leg's six rows and no line of bazel-bep-bz-2 (a reader that reads its root as a run with no bep.json names it unknown)" \
  "$(is "$status:$(unknowns):$(contains "$out" bazel-bep-bz-2):$(grep -c '"report": "bazel-bep-bz-1/ordinary //' <<<"$out" || true)" 0:0:false:6)"
read_bazel "$work/s-bazel-empty-part" --require-file packages/bz/src/absent.test.ts
check "with a required file no record holds: exits 1 on that file's run line alone, none of bazel-bep-bz-2 (an empty part's leg holds no entry, and is no unknown leg)" \
  "$(is "$status:$(unknowns):$(contains "$out" '^{"run": null, "unknown": "no record of the run holds an entry of the required file packages/bz/src/absent.test.ts, so whether its tests ran is unknown"}$'):$(contains "$out" bazel-bep-bz-2)" 1:1:true:false)"
# A guard: empty-part beside a run directory leaves that run read as before, so its missing
# bep.json stays unknown.
cp -r "$work/s-bazel-empty-part" "$work/s-bazel-empty-part-run"
cp "$work/s-bazel-empty-part/bazel-bep-bz-2/empty-part" "$work/s-bazel-empty-part-run/bazel-bep-bz-1/"
rm "$work/s-bazel-empty-part-run/bazel-bep-bz-1/ordinary/bep.json"
read_bazel "$work/s-bazel-empty-part-run"
check "empty-part beside a run with no bep.json: exits 1 naming ordinary/bep.json (a reader that takes any empty-part for an empty part's leg hides the run)" \
  "$(is "$status:$(contains "$out" '"unknown": "the artifact bazel-bep-bz-1 holds no ordinary/bep.json, so the bun_test targets its leg ran are unknown')" 1:true)"

echo "case: negative control: the expected target's test.xml removed is UNKNOWN and fails, not an empty read"
bazel_store "$work/s-bazel-no-xml" //packages/bz:bun_test=FAILED
rm "$work/s-bazel-no-xml/$bz_xml"
read_bazel "$work/s-bazel-no-xml"
check "exits 1, naming the artifact and the target, and prints no row" \
  "$(is "$status:$(contains "$out" '^{"job_id": 301, "job": "bz / bz", "attempt": 1, "report": "bazel-bep-bz-bz-1 //packages/bz:bun_test", "unknown": "clause 2: it has no report: the artifact holds no testlogs/packages/bz/bun_test/test.xml, its test.xml"}$'):$(grep -c '"status"' <<<"$out" || true)" 1:true:0)"
read_bazel "$work/s-bazel-no-xml" --require-file packages/bz/src/a.test.ts
check "required, the file that report held is UNKNOWN too" \
  "$(is "$status:$(unknowns):$(contains "$out" '"unknown": "no record of the run holds an entry of the required file packages/bz/src/a.test.ts')" 1:2:true)"

echo "case: negative control: a Bazel report with every entry of one required file removed is UNKNOWN and fails"
bazel_store "$work/s-bazel-no-file" //packages/bz:bun_test=FAILED
"$python" - "$work/s-bazel-no-file/$bz_xml" <<'EOF'
import sys, xml.etree.ElementTree as ET
tree = ET.parse(sys.argv[1])
root = tree.getroot()
for suite in root.findall("testsuite"):
    if suite.get("file") == "src/b.test.ts":
        root.remove(suite)
root.set("tests", str(sum(1 for _ in root.iter("testcase"))))
tree.write(sys.argv[1], encoding="UTF-8", xml_declaration=True)
EOF
read_bazel "$work/s-bazel-no-file"
check "unrequired, the report reads whole without b.test.ts: exits 0" "$(is "$status:$(unknowns):$(contains "$out" b.test.ts)" 0:0:false)"
read_bazel "$work/s-bazel-no-file" --require-file packages/bz/src/b.test.ts --require-file packages/bz/src/a.test.ts
check "required, the file with no entry is UNKNOWN and fails, and the file with entries is not" \
  "$(is "$status:$(unknowns):$(contains "$out" '^{"run": null, "unknown": "no record of the run holds an entry of the required file packages/bz/src/b.test.ts, so whether its tests ran is unknown"}$')" 1:1:true)"

echo "case: a Bazel result reused from a cache is no test the job ran: its rows say so, and hold no required file"
# A result Bazel took from its local or remote cache (cachedLocally, or executionInfo.cachedRemotely)
# keeps the test.xml of an earlier run. Each row of it carries that reuse, and a required file only
# such rows hold is UNKNOWN, while the leg's other target, whose result Bazel ran, reads as before.
reuse_result() { # reuse_result <store> <JSON object>: //scripts/bz:bun_test's testResult, with the object's fields
  "$python" - "$1/bazel-bep-bz-bz-1/bep.json" "$2" <<'EOF'
import json, sys
bep, fields = sys.argv[1], json.loads(sys.argv[2])
lines = [json.loads(line) for line in open(bep)]
for event in lines:
    if event["id"].get("testResult", {}).get("label") == "//scripts/bz:bun_test":
        event["testResult"].update(fields)
open(bep, "w").writelines(json.dumps(event) + "\n" for event in lines)
EOF
}
bazel_store "$work/s-bazel-reused" //packages/bz:bun_test=FAILED //scripts/bz:bun_test=PASSED
reuse_result "$work/s-bazel-reused" '{"cachedLocally": true}'
read_bazel "$work/s-bazel-reused" --require-file scripts/bz/c.test.ts --require-file packages/bz/src/a.test.ts
check "a locally reused result: its row carries reused-local, and the five rows of the result Bazel ran carry none" \
  "$(is "$(grep -c '"report": "bazel-bep-bz-bz-1 //scripts/bz:bun_test", "file": "scripts/bz/c.test.ts", .*"execution": "reused-local"}$' <<<"$out"):$(grep -c '//packages/bz:bun_test", "file"' <<<"$out"):$(grep -c '//packages/bz:bun_test", "file".*"execution"' <<<"$out" || true)" 1:5:0)"
check "required, the reused result's file is UNKNOWN and fails, and the ran result's file is not" \
  "$(is "$status:$(unknowns):$(contains "$out" '^{"run": null, "unknown": "no record of the run holds an entry of the required file scripts/bz/c.test.ts, so whether its tests ran is unknown"}$')" 1:1:true)"
bazel_store "$work/s-bazel-reused-remote" //packages/bz:bun_test=FAILED //scripts/bz:bun_test=PASSED
reuse_result "$work/s-bazel-reused-remote" '{"executionInfo": {"cachedRemotely": true}}'
read_bazel "$work/s-bazel-reused-remote" --require-file scripts/bz/c.test.ts
check "a remotely reused result: its row carries reused-remote, and its required file is UNKNOWN" \
  "$(is "$status:$(unknowns):$(grep -c '"report": "bazel-bep-bz-bz-1 //scripts/bz:bun_test", "file": "scripts/bz/c.test.ts", .*"execution": "reused-remote"}$' <<<"$out"):$(contains "$out" 'required file scripts/bz/c.test.ts')" 1:1:1:true)"

echo "case: a Bazel bun_test target's test.xml that is not bun's report, or a result that names none, is UNKNOWN"
bazel_store "$work/s-bazel-bazel-xml" //packages/bz:bun_test=FAILED
printf '%s\n' "$bazel_xml" > "$work/s-bazel-bazel-xml/$bz_xml"
read_bazel "$work/s-bazel-bazel-xml"
check "Bazel's own test.xml, as for a bun that wrote none: exits 1, naming clause 2" \
  "$(is "$status:$(contains "$out" '"report": "bazel-bep-bz-bz-1 //packages/bz:bun_test", "unknown": "clause 2: the report does not parse: its entry .packages/bz/typecheck. has no line or file attribute')" 1:true)"
head -c 300 "$testlogs/packages/bz/bun_test/test.xml" > "$work/s-bazel-bazel-xml/$bz_xml"
read_bazel "$work/s-bazel-bazel-xml"
check "a report cut short: exits 1, naming clause 2" \
  "$(is "$status:$(contains "$out" '"unknown": "clause 2: the report does not parse: ')" 1:true)"
bazel_store "$work/s-bazel-no-output" //packages/bz:bun_test=FAILED
"$python" - "$work/s-bazel-no-output/bazel-bep-bz-bz-1/bep.json" <<'EOF'
import json, sys
lines = [json.loads(line) for line in open(sys.argv[1])]
for event in lines:
    if "testResult" in event["id"]:
        event["testResult"]["testActionOutput"] = event["testResult"]["testActionOutput"][:1]
open(sys.argv[1], "w").writelines(json.dumps(event) + "\n" for event in lines)
EOF
read_bazel "$work/s-bazel-no-output"
check "a result that names no test.xml: exits 1, saying so" \
  "$(is "$status:$(contains "$out" '"unknown": "clause 2: it has no report: its Bazel result names no test.xml"')" 1:true)"

echo "case: a bun_test target Bazel did not run, or whose status its report does not explain, is UNKNOWN"
bazel_store "$work/s-bazel-no-result" //packages/bz:bun_test=none //scripts/bz:bun_test=FAILED
read_bazel "$work/s-bazel-no-result"
check "a configured target with no result: exits 1, naming it" \
  "$(is "$status:$(contains "$out" '"report": "bazel-bep-bz-bz-1 //packages/bz:bun_test", "unknown": "the bep.json of its bazel test holds no result for it')" 1:true)"
check "a FAILED result whose report holds only passes: named, beside its rows" \
  "$(is "$(contains "$out" '"report": "bazel-bep-bz-bz-1 //scripts/bz:bun_test", "unknown": "Bazel.s status for it is FAILED, and its report shows no failure that explains it'):$(row 'c passes' | grep -c '"status": "pass"')" true:1)"

echo "case: a bazel-bep artifact whose bep.json is missing, cut short or unfinished is UNKNOWN"
bazel_store "$work/s-bazel-no-bep" //packages/bz:bun_test=FAILED
rm "$work/s-bazel-no-bep/bazel-bep-bz-bz-1/bep.json"
read_bazel "$work/s-bazel-no-bep"
check "no bep.json: exits 1, naming the artifact" \
  "$(is "$status:$(contains "$out" '^{"run": null, "unknown": "the artifact bazel-bep-bz-bz-1 holds no bep.json')" 1:true)"
: > "$work/s-bazel-no-bep/bazel-bep-bz-bz-1/targets.txt"
read_bazel "$work/s-bazel-no-bep"
check "no bep.json beside an empty targets.txt, a leg that took no target: exits 0, printing nothing" \
  "$(is "$status:$(grep -c '^{' <<<"$out" || true)" 0:0)"
bazel_store "$work/s-bazel-cut" //packages/bz:bun_test=FAILED
cut_bep="$work/s-bazel-cut/bazel-bep-bz-bz-1/bep.json"
head -c "$(( $(stat -c '%s' "$cut_bep") - 20 ))" "$cut_bep" > "$cut_bep.cut"
mv "$cut_bep.cut" "$cut_bep"
read_bazel "$work/s-bazel-cut"
check "a bep.json cut short: exits 1, naming its line, printing no row and no traceback" \
  "$(is "$status:$(contains "$out" '"unknown": "the artifact bazel-bep-bz-bz-1 holds a bep.json that does not parse at line 5: '):$(grep -c '"status"' <<<"$out" || true):$(contains "$out" Traceback)" 1:true:0:false)"
bazel_store "$work/s-bazel-no-start" //packages/bz:bun_test=FAILED
grep -v '"started"' "$work/s-bazel-no-start/bazel-bep-bz-bz-1/bep.json" > "$work/no-start.json"
mv "$work/no-start.json" "$work/s-bazel-no-start/bazel-bep-bz-bz-1/bep.json"
read_bazel "$work/s-bazel-no-start"
check "a bep.json with no started event: exits 1, naming it, printing no row" \
  "$(is "$status:$(contains "$out" 'holds a bep.json with no started event'):$(grep -c '"status"' <<<"$out" || true)" 1:true:0)"
# Bazel stopped before its build ended, having run the leg's first target and not reached the
# second, which its targets.txt lists and no event names.
unfinished="$work/s-bazel-unfinished/bazel-bep-bz-bz-1"
bazel_store "$work/s-bazel-unfinished" //packages/bz:bun_test=FAILED
echo //scripts/bz:bun_test >> "$unfinished/targets.txt"
grep -v buildFinished "$unfinished/bep.json" > "$work/unfinished.json"
mv "$work/unfinished.json" "$unfinished/bep.json"
read_bazel "$work/s-bazel-unfinished"
check "no buildFinished event: the bun_test target targets.txt lists and Bazel did not reach is UNKNOWN, beside the rows it ran" \
  "$(is "$status:$(contains "$out" '"report": "bazel-bep-bz-bz-1 //scripts/bz:bun_test", "unknown": "the bep.json of its bazel test holds no result for it'):$(grep -c '"status"' <<<"$out")" 1:true:5)"
rm "$unfinished/targets.txt"
read_bazel "$work/s-bazel-unfinished"
check "no buildFinished event and no targets.txt to name what it did not reach: exits 1, naming the artifact" \
  "$(is "$status:$(contains "$out" 'holds a bep.json with no buildFinished event and no targets.txt it can read')" 1:true)"
bazel_store "$work/s-bazel-go" //packages/go:go_test=PASSED
grep -v buildFinished "$work/s-bazel-go/bazel-bep-bz-bz-1/bep.json" > "$work/go.json"
mv "$work/go.json" "$work/s-bazel-go/bazel-bep-bz-bz-1/bep.json"
read_bazel "$work/s-bazel-go"
check "a leg of no bun_test target, though Bazel was stopped: exits 0, printing nothing" \
  "$(is "$status:$(grep -c '^{' <<<"$out" || true)" 0:0)"

echo "case: a bep.json whose startTimeMillis no float holds is UNKNOWN, and the leg after it still reads"
# int(startTimeMillis) / 1000 raises OverflowError for an integer whose seconds are beyond a float's
# range. That stays the leg's unknown line, and the reader still prints the leg after it, a copy of
# the leg as bazel_store writes it.
overflow_store="$work/s-bazel-overflow"
bazel_store "$overflow_store" //scripts/bz:bun_test=PASSED
cp -r "$overflow_store/bazel-bep-bz-bz-1" "$overflow_store/bazel-bep-bz-bz-2"
bep "$overflow_store/bazel-bep-bz-bz-1" "$(printf '1%0399d' 0)" //scripts/bz:bun_test=PASSED
read_bazel "$overflow_store"
check "a startTimeMillis of 400 digits: exits 1, naming the leg, with no traceback, beside the next leg's row" \
  "$(is "$status:$(unknowns):$(contains "$out" '^{"run": null, "unknown": "the artifact bazel-bep-bz-bz-1 holds a bep.json that does not parse at line 1: OverflowError: '):$(contains "$out" Traceback):$(row 'c passes')" '1:1:true:false:{"attempt": 1, "file": "scripts/bz/c.test.ts", "job_id": 301, "line": 2, "report": "bazel-bep-bz-bz-2 //scripts/bz:bun_test", "status": "pass"}')"

echo "case: a bazel-bep artifact whose directory the reader may not search is UNKNOWN, and the leg after it still reads"
# The lookup of bep.json in a directory the reader may not search raises PermissionError. That stays
# the leg's unknown line, and the reader still prints the leg after it. Root searches the directory
# anyway, so the case needs an unprivileged user, as CI's runner is.
if [ "$(id -u)" = 0 ]; then
  check "runs as an unprivileged user, which this case needs" false
else
  locked_store="$work/s-bazel-locked"
  bazel_store "$locked_store" //scripts/bz:bun_test=PASSED
  cp -r "$locked_store/bazel-bep-bz-bz-1" "$locked_store/bazel-bep-bz-bz-2"
  before=$(manifest "$locked_store")
  chmod 000 "$locked_store/bazel-bep-bz-bz-1"
  read_bazel "$locked_store"
  chmod 700 "$locked_store/bazel-bep-bz-bz-1"
  check "an artifact directory of mode 000: exits 1, naming the leg, with no traceback, beside the next leg's row" \
    "$(is "$status:$(unknowns):$(contains "$out" '^{"run": null, "unknown": "the artifact bazel-bep-bz-bz-1 holds no bep.json this reader can look up (\[Errno 13\] Permission denied: '):$(contains "$out" Traceback):$(row 'c passes')" '1:1:true:false:{"attempt": 1, "file": "scripts/bz/c.test.ts", "job_id": 301, "line": 2, "report": "bazel-bep-bz-bz-2 //scripts/bz:bun_test", "status": "pass"}')"
  check "the store of the mode-000 leg after the read is the store before it, file by file" "$(is "$(manifest "$locked_store")" "$before")"
fi

echo "case: a bazel-bep artifact whose targets.txt the reader cannot read is UNKNOWN, and its leg still reads"
# A targets.txt of mode 000 makes its read fail with PermissionError. A target only it names would
# be passed over, so the leg names the file and the error on an unknown line, and its rows from the
# build events still print. Root reads the file anyway, so the case needs an unprivileged user, as
# CI's runner is.
if [ "$(id -u)" = 0 ]; then
  check "runs as an unprivileged user, which this case needs" false
else
  unreadable_targets_store="$work/s-bazel-unreadable-targets"
  bazel_store "$unreadable_targets_store" //scripts/bz:bun_test=PASSED
  before=$(manifest "$unreadable_targets_store")
  chmod 000 "$unreadable_targets_store/bazel-bep-bz-bz-1/targets.txt"
  read_bazel "$unreadable_targets_store"
  chmod 644 "$unreadable_targets_store/bazel-bep-bz-bz-1/targets.txt"
  check "a targets.txt of mode 000: exits 1, naming the file and the error, with no traceback, beside the leg's row" \
    "$(is "$status:$(unknowns):$(contains "$out" '^{"run": null, "unknown": "the artifact bazel-bep-bz-bz-1 holds a targets.txt that cannot be read (\[Errno 13\] Permission denied: .*/targets.txt.), so a bun_test target only it names is unknown"}$'):$(contains "$out" Traceback):$(row 'c passes')" '1:1:true:false:{"attempt": 1, "file": "scripts/bz/c.test.ts", "job_id": 301, "line": 2, "report": "bazel-bep-bz-bz-1 //scripts/bz:bun_test", "status": "pass"}')"
  check "the store of the unreadable targets.txt after the read is the store before it, file by file" \
    "$(is "$(manifest "$unreadable_targets_store")" "$before")"
fi

echo "case: a bep.json or a BUILD file the reader may not read is UNKNOWN, naming the file and the error"
# A leg whose bep.json has mode 000 cannot be read at all: the leg's line names the file and the
# error. Under a root whose BUILD file of packages/bz has mode 000, the directory bun ran that
# package's target in is unknown: its line names the file and the error, beside the row of the leg's
# other target. Root reads the files anyway, so the case needs an unprivileged user, as CI's runner
# is.
if [ "$(id -u)" = 0 ]; then
  check "runs as an unprivileged user, which this case needs" false
else
  unreadable_bep_store="$work/s-bazel-unreadable-bep"
  bazel_store "$unreadable_bep_store" //scripts/bz:bun_test=PASSED
  before=$(manifest "$unreadable_bep_store")
  chmod 000 "$unreadable_bep_store/bazel-bep-bz-bz-1/bep.json"
  read_bazel "$unreadable_bep_store"
  chmod 644 "$unreadable_bep_store/bazel-bep-bz-bz-1/bep.json"
  check "a bep.json of mode 000: exits 1, naming the file and the error, with no row and no traceback, and leaves the store as it was" \
    "$(is "$status:$(unknowns):$(contains "$out" '^{"run": null, "unknown": "the artifact bazel-bep-bz-bz-1 holds a bep.json that cannot be read: \[Errno 13\] Permission denied: .*/bep.json., so the bun_test targets its leg ran are unknown"}$'):$(grep -c '"status"' <<<"$out" || true):$(contains "$out" Traceback):$(is "$(manifest "$unreadable_bep_store")" "$before")" 1:1:true:0:false:true)"
  unreadable_build_root="$work/root-unreadable-build"
  mkdir -p "$unreadable_build_root/packages/bz" "$unreadable_build_root/scripts/bz"
  cp "$ws/packages/bz/BUILD.bazel" "$unreadable_build_root/packages/bz/"
  cp "$ws/scripts/bz/BUILD.bazel" "$unreadable_build_root/scripts/bz/"
  unreadable_build_store="$work/s-bazel-unreadable-build"
  bazel_store "$unreadable_build_store" //packages/bz:bun_test=FAILED //scripts/bz:bun_test=PASSED
  before=$(manifest "$unreadable_build_store")
  chmod 000 "$unreadable_build_root/packages/bz/BUILD.bazel"
  read_bazel "$unreadable_build_store" --root "$unreadable_build_root"
  chmod 644 "$unreadable_build_root/packages/bz/BUILD.bazel"
  check "a BUILD file of mode 000 under --root: exits 1, naming the file and the error for its target, with no traceback, beside the other target's row, and leaves the store as it was" \
    "$(is "$status:$(contains "$out" '"report": "bazel-bep-bz-bz-1 //packages/bz:bun_test", "unknown": "the directory bun ran it in is unknown: .*/packages/bz/BUILD.bazel cannot be read: \[Errno 13\] Permission denied: '):$(contains "$out" Traceback):$(row 'c passes'):$(is "$(manifest "$unreadable_build_store")" "$before")" '1:true:false:{"attempt": 1, "file": "scripts/bz/c.test.ts", "job_id": 301, "line": 2, "report": "bazel-bep-bz-bz-1 //scripts/bz:bun_test", "status": "pass"}:true')"
fi

echo "case: a bep.json event whose string holds U+0085, U+2028 or U+2029 raw is one event, and the leg reads whole"
# A JSON string may hold these three raw (a progress event's stderr), and str.splitlines splits a
# line at each. The file holds one event a line, so each event still parses.
separator_store="$work/s-bazel-separators"
bazel_store "$separator_store" //scripts/bz:bun_test=PASSED
"$python" - "$separator_store/bazel-bep-bz-bz-1/bep.json" <<'EOF'
import json, sys
with open(sys.argv[1], encoding="utf-8") as bep:
    lines = bep.read().split("\n")
progress = {"id": {"progress": {"opaqueCount": 1}}, "progress": {"stderr": "one\u0085two\u2028three\u2029four\n"}}
lines.insert(1, json.dumps(progress, ensure_ascii=False))
with open(sys.argv[1], "w", encoding="utf-8") as bep:
    bep.write("\n".join(lines))
EOF
read_bazel "$separator_store"
check "a progress event whose stderr holds the three raw: exits 0 with no unknown line, printing the leg's row" \
  "$(is "$status:$(unknowns):$(row 'c passes')" '0:0:{"attempt": 1, "file": "scripts/bz/c.test.ts", "job_id": 301, "line": 2, "report": "bazel-bep-bz-bz-1 //scripts/bz:bun_test", "status": "pass"}')"

echo "case: a bazel-bep artifact's leg is matched to the one job that ran then; two that ran then share it, and none is UNKNOWN"
BZ_START=$(epoch_ms 2026-11-27T11:00:00+00:00) bazel_store "$work/s-bazel-late" //packages/bz:bun_test=FAILED
read_bazel "$work/s-bazel-late"
check "no job of bz ran when the leg started: exits 1, naming the artifact and the time" \
  "$(is "$status:$(contains "$out" '^{"run": null, "unknown": "the artifact bazel-bep-bz-bz-1 holds a bun_test target, and no job of the run whose name begins with the job it names ran when its Bazel command started (2026-11-27T11:00:00.000+00:00), so its tests are printed with no job"}$')" 1:true)"
check "and prints its tests with no job and no attempt" \
  "$(is "$(grep -c '^{"job_id": null, "job": null, "attempt": null, "report": "bazel-bep-bz-bz-1 //packages/bz:bun_test", "file"' <<<"$out")" 5)"
bazel_store "$work/s-bazel-two" //packages/bz:bun_test=FAILED
"$python" - "$work/s-bazel-two/jobs.json" <<'EOF'
import json, sys
jobs = json.load(open(sys.argv[1]))
json.dump(jobs + [{**jobs[0], "id": 303, "name": "bz / bz-harness"}], open(sys.argv[1], "w"))
EOF
read_bazel "$work/s-bazel-two"
check "two jobs of bz ran when the leg started: exits 0 with no unknown line, its rows of no check run, job bz and the attempt they share" \
  "$(is "$status:$(unknowns):$(grep -c '^{"job_id": null, "job": "bz", "attempt": 1, "report": "bazel-bep-bz-bz-1 //packages/bz:bun_test", "file"' <<<"$out")" 0:0:5)"
check "and the required files it holds read, the one it lacks UNKNOWN" \
  "$(read_bazel "$work/s-bazel-two" --require-file packages/bz/src/a.test.ts --require-file scripts/bz/c.test.ts; is "$status:$(unknowns):$(contains "$out" 'required file scripts/bz/c.test.ts')" 1:1:true)"

echo "case: a bazel-bep artifact's leg read with a job list that holds no job's start is UNKNOWN for that reason"
# load_jobs accepts a store's jobs.json with no job's start and end (one an older reader kept), and
# then no leg can be matched to a job: the leg's unknown line says the job list holds no start, not
# that no job ran when the leg started.
bazel_store "$work/s-bazel-untimed" //packages/bz:bun_test=FAILED
"$python" - "$work/s-bazel-untimed/jobs.json" <<'EOF'
import json, sys
jobs = json.load(open(sys.argv[1]))
json.dump([{k: v for k, v in job.items() if k not in ("started_at", "completed_at")} for job in jobs], open(sys.argv[1], "w"))
EOF
read_bazel "$work/s-bazel-untimed"
check "a job list with no job's start: exits 1, saying so, and prints the leg's tests with no job" \
  "$(is "$status:$(unknowns):$(contains "$out" '^{"run": null, "unknown": "the artifact bazel-bep-bz-bz-1 holds a bun_test target, and the run.s job list holds no job.s start, so the job that ran its leg is unknown and its tests are printed with no job"}$'):$(grep -c '^{"job_id": null, "job": null, "attempt": null, "report": "bazel-bep-bz-bz-1 //packages/bz:bun_test", "file"' <<<"$out")" 1:1:true:5)"

echo "case: a bep.json whose start is past year 9999 is UNKNOWN, and the leg's tests and the leg after it still print"
# No datetime holds a start past year 9999, so naming it as a date raises. The leg's unknown line
# names it in seconds instead, and the reader still prints the leg's tests, with no job, and the leg
# after it, a copy of the leg as bazel_store writes it.
far_store="$work/s-bazel-far"
bazel_store "$far_store" //scripts/bz:bun_test=PASSED
cp -r "$far_store/bazel-bep-bz-bz-1" "$far_store/bazel-bep-bz-bz-2"
bep "$far_store/bazel-bep-bz-bz-1" 99999999999999999 //scripts/bz:bun_test=PASSED
read_bazel "$far_store"
check "a startTimeMillis of 99999999999999999: exits 1, naming the start in seconds, with no traceback, beside the leg's row with no job and the next leg's row" \
  "$(is "$status:$(unknowns):$(contains "$out" '^{"run": null, "unknown": "the artifact bazel-bep-bz-bz-1 holds a bun_test target, and no job of the run whose name begins with the job it names ran when its Bazel command started (100000000000000.0 s from the epoch, outside the years 1 to 9999), so its tests are printed with no job"}$'):$(contains "$out" Traceback):$(row 'c passes' | tr '\n' ';')" '1:1:true:false:{"attempt": null, "file": "scripts/bz/c.test.ts", "job_id": null, "line": 2, "report": "bazel-bep-bz-bz-1 //scripts/bz:bun_test", "status": "pass"};{"attempt": 1, "file": "scripts/bz/c.test.ts", "job_id": 301, "line": 2, "report": "bazel-bep-bz-bz-2 //scripts/bz:bun_test", "status": "pass"};')"

echo "case: a bazel-bep artifact's leg is matched to the longest caller its name begins with, not to a caller that begins that one"
bazel_store "$work/s-bazel-prefix" //packages/bz:bun_test=FAILED
mv "$work/s-bazel-prefix/bazel-bep-bz-bz-1" "$work/s-bazel-prefix/bazel-bep-t-x-t-x-1"
"$python" - "$work/s-bazel-prefix/jobs.json" <<'EOF'
import json, sys
first, _ = json.load(open(sys.argv[1]))
json.dump([{**first, "id": 401, "name": "t / t"}, {**first, "id": 402, "name": "t-x / t-x"}], open(sys.argv[1], "w"))
EOF
read_bazel "$work/s-bazel-prefix"
check "t and t-x ran when the leg of bazel-bep-t-x-t-x-1 started: exits 0 with no unknown line, its rows job 402's, t-x / t-x" \
  "$(is "$status:$(unknowns):$(grep -c '^{"job_id": 402, "job": "t-x / t-x", "attempt": 1, "report": "bazel-bep-t-x-t-x-1 //packages/bz:bun_test", "file"' <<<"$out")" 0:0:5)"
mv "$work/s-bazel-prefix/bazel-bep-t-x-t-x-1" "$work/s-bazel-prefix/bazel-bep-t-x-1"
read_bazel "$work/s-bazel-prefix"
check "and the leg of bazel-bep-t-x-1, which only t fits (job t, unit x), is job 401's, t / t" \
  "$(is "$status:$(unknowns):$(grep -c '^{"job_id": 401, "job": "t / t", "attempt": 1, "report": "bazel-bep-t-x-1 //packages/bz:bun_test", "file"' <<<"$out")" 0:0:5)"

echo "case: a bun_test target whose BUILD call does not say which directory bun ran it in is UNKNOWN"
bazel_store "$work/s-bazel-lane" //packages/bz:bun_test_lane=PASSED
read_bazel "$work/s-bazel-lane"
check "a lane the BUILD file has no call of: exits 1, naming it" \
  "$(is "$status:$(contains "$out" '"report": "bazel-bep-bz-bz-1 //packages/bz:bun_test_lane", "unknown": "the directory bun ran it in is unknown: the BUILD file of packages/bz under .* has no bun_test call named .bun_test_lane.')" 1:true)"
bazel_store "$work/s-bazel-no-build" //packages/bz:bun_test=FAILED
read_bazel "$work/s-bazel-no-build" --root "$work/empty"
check "a root with no BUILD file of the package: exits 1, naming it" \
  "$(is "$status:$(contains "$out" 'holds no BUILD file of the package packages/bz')" 1:true)"

echo "case: a target named as a bun_test's that its BUILD file gives to another macro is no bun_test, and is left out"
# As .github/scripts/BUILD.bazel gives bun_test_reports_test to a harness_test, the BUILD file of
# packages/bz gives bun_test_x_test to one. A name the file gives to no call (bun_test_lane, above)
# stays a bun_test's, whose directory is unknown.
bazel_store "$work/s-bazel-harness" //packages/bz:bun_test=FAILED //packages/bz:bun_test_x_test=PASSED
read_bazel "$work/s-bazel-harness"
check "beside a bun_test target: exits 0 with no unknown line, printing the bun_test's five rows and no line of it" \
  "$(is "$status:$(unknowns):$(contains "$out" bun_test_x_test):$(grep -c '"report": "bazel-bep-bz-bz-1 //packages/bz:bun_test", "file"' <<<"$out")" 0:0:false:5)"
bazel_store "$work/s-bazel-harness-alone" //packages/bz:bun_test_x_test=none
read_bazel "$work/s-bazel-harness-alone"
check "alone, configured and listed in targets.txt with no result: exits 0, printing nothing" \
  "$(is "$status:$(grep -c '^{' <<<"$out" || true)" 0:0)"

echo "case: a harness the real .github/scripts/BUILD.bazel declares through a family file it loads is no bun_test, and is left out"
# That BUILD file calls ci_run_targets() and workflow_checks_targets(), whose files under families/
# give bun_test_reports_test and bun_test_steps_test to harness_test calls, so a leg that ran either
# harness holds its executed result. The root holds copies of this checkout's BUILD file and family
# files, and the BUILD file of packages/bz, whose loads name files the root does not hold.
family_root="$work/root-families"
mkdir -p "$family_root/.github/scripts/families" "$family_root/packages/bz"
cp "$script_dir/BUILD.bazel" "$family_root/.github/scripts/"
cp "$script_dir"/families/*.bzl "$family_root/.github/scripts/families/"
cp "$ws/packages/bz/BUILD.bazel" "$family_root/packages/bz/"
# Each harness's test.xml is the one Bazel writes for a target whose test wrote none.
for harness in bun_test_reports_test bun_test_steps_test; do
  mkdir -p "$testlogs/.github/scripts/$harness"
  printf '%s\n' "${bazel_xml//packages\/bz\/typecheck/.github/scripts/$harness}" > "$testlogs/.github/scripts/$harness/test.xml"
done
run_store "$work/s-bazel-families" ordinary //packages/bz:bun_test=FAILED \
  //.github/scripts:bun_test_reports_test=PASSED //.github/scripts:bun_test_steps_test=PASSED
read_bazel "$work/s-bazel-families" --root "$family_root"
check "both harnesses beside a bun_test: exits 0 with no unknown line, printing no line of either and the bun_test's five rows (a reader of the BUILD file alone names each harness unknown)" \
  "$(is "$status:$(unknowns):$(contains "$out" bun_test_reports_test):$(contains "$out" bun_test_steps_test):$(grep -c '"report": "bazel-bep-bz-1/ordinary //packages/bz:bun_test", "file"' <<<"$out" || true)" 0:0:false:false:5)"
rm "$family_root/.github/scripts/families/ci_run.bzl"
read_bazel "$work/s-bazel-families" --root "$family_root"
check "the same root without families/ci_run.bzl: exits 1, naming bun_test_reports_test unknown (a reader that leaves out a name no file it read gives to another call hides a bun_test)" \
  "$(is "$status:$(contains "$out" '"report": "bazel-bep-bz-1/ordinary //.github/scripts:bun_test_reports_test", "unknown": ')" 1:true)"

echo "case: malformed package labels stay UNKNOWN before any BUILD lookup"
# Each malformed path resolves to a real BUILD that assigns bun_test to another macro. Without
# package validation that lookup silently hides the target, rather than finding a missing file.
mkdir -p "$ws/label-paths/child"
for sentinel in "$work/package-parent" "$work/package-absolute" "$ws/label-paths/internal" \
  "$ws/label-paths/dot" "$ws/label-paths/empty"; do
  mkdir -p "$sentinel"
  printf 'harness_test(name = "bun_test")\n' > "$sentinel/BUILD.bazel"
done
relabel_bazel() { # Keep the real Bun XML and its output URI; change only the fixture's label.
  "$python" - "$1/bazel-bep-bz-bz-1" "$2" <<'EOF'
import json, sys
from pathlib import Path
leg, label = Path(sys.argv[1]), sys.argv[2]
events = [json.loads(line) for line in (leg / "bep.json").read_text().splitlines()]
for event in events:
    ident = event["id"]
    if "pattern" in ident:
        ident["pattern"]["pattern"] = [label]
        for child in event.get("children", []):
            child["targetConfigured"]["label"] = label
    for kind in ("targetConfigured", "testResult"):
        if kind in ident:
            ident[kind]["label"] = label
(leg / "bep.json").write_text("".join(json.dumps(event) + "\n" for event in events))
(leg / "targets.txt").write_text(label + "\n")
EOF
}
# read_package_label <name> <package> <bep|targets>: one malformed label, in BEP alone or targets.txt
# alone; `before` holds the store's manifest from before the read.
read_package_label() {
  local package=$2 input=$3 dir="$work/s-package-$1-$3"
  local label="//$package:bun_test"
  bazel_store "$dir" //scripts/bz:bun_test=PASSED
  if [ "$input" = bep ]; then
    relabel_bazel "$dir" "$label"
    : > "$dir/bazel-bep-bz-bz-1/targets.txt"
  else
    printf '%s\n' "$label" >> "$dir/bazel-bep-bz-bz-1/targets.txt"
  fi
  before=$(manifest "$dir")
  read_bazel "$dir"
}
read_package_label parent ../package-parent bep
check "invalid parent package in BEP stays UNKNOWN" \
  "$(is "$status:$(unknowns):$(contains "$out" 'is not a canonical relative POSIX package'):$(grep -c '"status"' <<<"$out" || true)" 1:1:true:0)"
read_package_label parent ../package-parent targets
check "invalid parent package in targets stays UNKNOWN" \
  "$(is "$status:$(unknowns):$(contains "$out" 'holds no result for it'):$(row 'c passes' | grep -c '"status": "pass"')" 1:1:true:1)"
read_package_label absolute "$work/package-absolute" bep
check "absolute package in BEP stays UNKNOWN" \
  "$(is "$status:$(unknowns):$(contains "$out" 'is not a canonical relative POSIX package'):$(grep -c '"status"' <<<"$out" || true)" 1:1:true:0)"
read_package_label absolute "$work/package-absolute" targets
check "absolute package in targets stays UNKNOWN" \
  "$(is "$status:$(unknowns):$(contains "$out" 'holds no result for it'):$(row 'c passes' | grep -c '"status": "pass"')" 1:1:true:1)"
read_package_label internal label-paths/child/../internal bep
check "internal parent component in BEP stays UNKNOWN" \
  "$(is "$status:$(unknowns):$(contains "$out" 'is not a canonical relative POSIX package'):$(grep -c '"status"' <<<"$out" || true)" 1:1:true:0)"
read_package_label internal label-paths/child/../internal targets
check "internal parent component in targets stays UNKNOWN" \
  "$(is "$status:$(unknowns):$(contains "$out" 'holds no result for it'):$(row 'c passes' | grep -c '"status": "pass"')" 1:1:true:1)"
read_package_label dot label-paths/./dot bep
check "dot package component in BEP stays UNKNOWN" \
  "$(is "$status:$(unknowns):$(contains "$out" 'is not a canonical relative POSIX package'):$(grep -c '"status"' <<<"$out" || true)" 1:1:true:0)"
read_package_label dot label-paths/./dot targets
check "dot package component in targets stays UNKNOWN" \
  "$(is "$status:$(unknowns):$(contains "$out" 'holds no result for it'):$(row 'c passes' | grep -c '"status": "pass"')" 1:1:true:1)"
read_package_label empty label-paths//empty bep
check "empty package component in BEP stays UNKNOWN" \
  "$(is "$status:$(unknowns):$(contains "$out" 'is not a canonical relative POSIX package'):$(grep -c '"status"' <<<"$out" || true)" 1:1:true:0)"
read_package_label empty label-paths//empty targets
check "empty package component in targets stays UNKNOWN" \
  "$(is "$status:$(unknowns):$(contains "$out" 'holds no result for it'):$(row 'c passes' | grep -c '"status": "pass"')" 1:1:true:1)"

echo "case: a package component longer than the filesystem allows stays UNKNOWN"
# A canonical relative package can still name a path the filesystem refuses: a component longer
# than its name limit, under the root's packages directory, makes the BUILD lookup raise (a parent
# that does not exist would raise ENOENT first). For a label the build events give, that stays an
# unknown line of the label that names the lookup and the error; a label targets.txt alone names
# has no result, which its line says. The reader still prints every other record.
too_long=$(printf 'a%.0s' $(seq 300))
root_before=$(manifest "$ws")
read_package_label too-long "packages/$too_long" bep
check "overlong package component in BEP stays UNKNOWN, naming the BUILD file's lookup and the error" \
  "$(is "$status:$(unknowns):$(contains "$out" '"unknown": "the directory bun ran it in is unknown: the BUILD file of the package packages/a\{300\} cannot be looked up: \[Errno 36\] File name too long: '):$(contains "$out" Traceback):$(grep -c '"status"' <<<"$out" || true)" 1:1:true:false:0)"
check "the overlong component in BEP leaves its store and the root as they were, file by file" \
  "$(is "$(manifest "$work/s-package-too-long-bep"):$(manifest "$ws")" "$before:$root_before")"
read_package_label too-long "packages/$too_long" targets
check "overlong package component in targets stays UNKNOWN on the line that its leg holds no result for it" \
  "$(is "$status:$(unknowns):$(contains "$out" '"report": "bazel-bep-bz-bz-1 //packages/a\{300\}:bun_test", "unknown": "the bep.json of its bazel test holds no result for it: '):$(contains "$out" Traceback):$(row 'c passes' | grep -c '"status": "pass"')" 1:1:true:false:1)"
check "the overlong component in targets leaves its store and the root as they were, file by file" \
  "$(is "$(manifest "$work/s-package-too-long-targets"):$(manifest "$ws")" "$before:$root_before")"

echo "case: a test.xml path component longer than the filesystem allows stays UNKNOWN"
# A result's test.xml URI can name a testlogs path the filesystem refuses: a component longer than
# its name limit makes the artifact's lookup of that report raise. That stays an unknown line of
# that result, and the reader still prints the rows of the leg's other target.
retarget_xml() { # retarget_xml <bep.json> <old> <new>: //packages/bz:bun_test's test.xml URI, its <old> replaced by <new>
  "$python" - "$@" <<'EOF'
import json, sys
bep, old, new = sys.argv[1:]
lines = [json.loads(line) for line in open(bep)]
for event in lines:
    if event["id"].get("testResult", {}).get("label") == "//packages/bz:bun_test":
        for output in event["testResult"]["testActionOutput"]:
            if output["name"] == "test.xml":
                output["uri"] = output["uri"].replace(old, new)
open(bep, "w").writelines(json.dumps(event) + "\n" for event in lines)
EOF
}
bazel_store "$work/s-bazel-long-xml" //packages/bz:bun_test=FAILED //scripts/bz:bun_test=PASSED
retarget_xml "$work/s-bazel-long-xml/bazel-bep-bz-bz-1/bep.json" /testlogs/packages/bz/bun_test/ \
  "/testlogs/packages/bz/$too_long/"
before=$(manifest "$work/s-bazel-long-xml")
read_bazel "$work/s-bazel-long-xml"
check "overlong test.xml path component stays UNKNOWN beside the other target's rows" \
  "$(is "$status:$(unknowns):$(contains "$out" '^{"job_id": 301, "job": "bz / bz", "attempt": 1, "report": "bazel-bep-bz-bz-1 //packages/bz:bun_test", "unknown": "clause 2: it has no report: '):$(contains "$out" Traceback):$(grep -c '"status"' <<<"$out" || true):$(row 'c passes')" '1:1:true:false:1:{"attempt": 1, "file": "scripts/bz/c.test.ts", "job_id": 301, "line": 2, "report": "bazel-bep-bz-bz-1 //scripts/bz:bun_test", "status": "pass"}')"
check "the store of the overlong test.xml component after the read is the store before it, file by file" \
  "$(is "$(manifest "$work/s-bazel-long-xml")" "$before")"

echo "case: a test.xml of the longest name the filesystem allows, whose -t pattern name is longer, stays UNKNOWN"
# A report's name can be the longest the filesystem allows: the report exists and parses, and the
# lookup of its -t pattern file beside it, whose name is longer than that limit, raises. That stays
# an unknown line of that result, and the reader still prints the rows of the leg's other target.
longest_name="$(printf 'a%.0s' $(seq 251)).xml"
bazel_store "$work/s-bazel-long-name" //packages/bz:bun_test=FAILED //scripts/bz:bun_test=PASSED
mv "$work/s-bazel-long-name/$bz_xml" "$work/s-bazel-long-name/${bz_xml%/*}/$longest_name"
retarget_xml "$work/s-bazel-long-name/bazel-bep-bz-bz-1/bep.json" /testlogs/packages/bz/bun_test/test.xml \
  "/testlogs/packages/bz/bun_test/$longest_name"
before=$(manifest "$work/s-bazel-long-name")
read_bazel "$work/s-bazel-long-name"
check "a report of the longest name, whose -t pattern lookup fails, stays UNKNOWN beside the other target's rows" \
  "$(is "$status:$(unknowns):$(contains "$out" '^{"job_id": 301, "job": "bz / bz", "attempt": 1, "report": "bazel-bep-bz-bz-1 //packages/bz:bun_test", "unknown": "clause 2: its -t pattern a\{251\}\.xml\.t cannot be looked up: '):$(contains "$out" Traceback):$(grep -c '"status"' <<<"$out" || true):$(row 'c passes')" '1:1:true:false:1:{"attempt": 1, "file": "scripts/bz/c.test.ts", "job_id": 301, "line": 2, "report": "bazel-bep-bz-bz-1 //scripts/bz:bun_test", "status": "pass"}')"
check "the store of the longest report name after the read is the store before it, file by file" \
  "$(is "$(manifest "$work/s-bazel-long-name")" "$before")"

echo "case: valid root and ordinary package labels still read real Bun reports"
printf 'bun_test(name = "bun_test")\n' > "$ws/BUILD.bazel"
bazel_store "$work/s-package-root" //scripts/bz:bun_test=PASSED
relabel_bazel "$work/s-package-root" //:bun_test
read_bazel "$work/s-package-root" --require-file scripts/bz/c.test.ts
check "root Bun package still reads its report" \
  "$(is "$status:$(unknowns):$(row 'c passes')" '0:0:{"attempt": 1, "file": "scripts/bz/c.test.ts", "job_id": 301, "line": 2, "report": "bazel-bep-bz-bz-1 //:bun_test", "status": "pass"}')"
bazel_store "$work/s-package-ordinary" //packages/bz:bun_test=FAILED
read_bazel "$work/s-package-ordinary" --require-file packages/bz/src/a.test.ts
check "ordinary Bun package still reads its report" \
  "$(is "$status:$(unknowns):$(row 'outer > inner > passes')" '0:0:{"attempt": 1, "file": "packages/bz/src/a.test.ts", "job_id": 301, "line": 4, "report": "bazel-bep-bz-bz-1 //packages/bz:bun_test", "status": "pass"}')"

# A stand-in gh on PATH answers the reader's REST reads of run 7 from files, so the reader's own
# job listing is held: GH_ANSWERS names a directory with one file per path it answers (`--slurp`
# wraps the one page in a list, as gh does), and a path it holds no file for fails as GitHub's
# 502 did.
mkdir -p "$work/bin" "$work/answers"
cat > "$work/bin/gh" <<'EOF'
#!/usr/bin/env bash
path=${*: -1}
path=${path#repos/acme/repo/}
file="$GH_ANSWERS/$(printf '%s' "$path" | tr '/?&=' '____').json"
if [ ! -f "$file" ]; then echo "gh: Server Error (HTTP 502)" >&2; exit 1; fi
case " $* " in
  *" --slurp "*) printf '['; cat "$file"; printf ']' ;;
  *) cat "$file" ;;
esac
EOF
chmod +x "$work/bin/gh"
answer_file() { printf '%s' "$work/answers/$(printf '%s' "$1" | tr '/?&=' '____').json"; }
answer() { printf '%s' "$2" > "$(answer_file "$1")"; }
job() {
  local steps='[{"name": "Test", "conclusion": "success"}]'
  [ "$4" = yes ] && steps='[{"name": "Test", "conclusion": "success"}, {"name": "Keep the bun test reports", "conclusion": "success"}]'
  printf '{"id": %s, "name": "%s", "conclusion": "success", "started_at": "%s", "completed_at": "%s", "steps": %s}' "$1" "$2" "$3" "$3" "$steps"
}
answer "actions/runs/7" '{"id": 7, "run_attempt": 2}'
answer "actions/runs/7/attempts/1/jobs?per_page=30" "{\"jobs\": [$(job 101 'pkg / pkg' 2026-11-27T10:00:00Z yes), $(job 102 'go / go' 2026-11-27T10:00:00Z no)]}"
# The second attempt re-ran go / go (a new id, a new time) and lists pkg / pkg again, a copy under
# a new id with its first run's start and end, whose artifact is 101's.
answer "actions/runs/7/attempts/2/jobs?per_page=30" "{\"jobs\": [$(job 201 'pkg / pkg' 2026-11-27T10:00:00Z yes), $(job 202 'go / go' 2026-11-27T11:00:00Z no)]}"
answer "actions/runs/7/artifacts?per_page=100" '{"artifacts": [{"id": 9, "name": "bun-test-reports-101", "expired": false, "size_in_bytes": 4096}]}'
read_run_of() { # read_run_of <run> [reader argument]...: the reader on the run, gh the stand-in
  local run=$1
  shift
  set +e
  out=$(PATH="$work/bin:$PATH" GH_ANSWERS="$work/answers" "$python" "$reader" "$run" --repo acme/repo "$@" 2>&1)
  status=$?
  set -e
}
# read_run [store]: the reader on run 7, keeping what it downloads in the store where one is given
read_run() { read_run_of 7 ${1:+--store "$1"}; }

echo "case: a later attempt's copy of a job it did not re-run is read as that job, not as a job whose record is missing"
store "$work/s8" "$work/t-ok"
rm -f "$work/s8/jobs.json"
read_run "$work/s8"
check "exits 0" "$(is "$status" 0)"
check "reads job 101's test once, as attempt 1's" "$(is "$(row passes)" '{"attempt": 1, "file": "packages/ok/src/ok.test.ts", "job_id": 101, "line": 2, "report": "packages/ok/test.xml", "status": "pass"}')"
check "prints nothing of the copy 201" "$(is "$(grep -c '"job_id": 201' <<<"$out" || true)" 0)"
check "and no unknown line" "$(is "$(unknowns)" 0)"
check "keeps the attempt in the store's job list" "$(contains "$(cat "$work/s8/jobs.json")" '"id": 101, "name": "pkg / pkg", "conclusion": "success", "attempt": 1')"

echo "case: a job re-run in a later attempt prints each attempt's tests with its attempt"
zipped() { # zipped <dir> <zip> [a]: the artifact GitHub serves for an uploaded directory; with a, its files added to <zip>
  python3 - "$1" "$2" "${3:-w}" <<'EOF'
import sys, zipfile
from pathlib import Path
with zipfile.ZipFile(sys.argv[2], sys.argv[3]) as z:
    for p in sorted(Path(sys.argv[1]).rglob("*")):
        if p.is_file():
            z.write(p, p.relative_to(sys.argv[1]).as_posix())
EOF
}
answer "actions/runs/7/attempts/2/jobs?per_page=30" "{\"jobs\": [$(job 201 'pkg / pkg' 2026-11-27T11:00:00Z yes), $(job 202 'go / go' 2026-11-27T11:00:00Z no)]}"
answer "actions/runs/7/artifacts?per_page=100" '{"artifacts": [{"id": 9, "name": "bun-test-reports-101", "expired": false, "size_in_bytes": 4096}, {"id": 10, "name": "bun-test-reports-201", "expired": false, "size_in_bytes": 4096}]}'
zipped "$work/t-ok/bun-test-reports" "$(answer_file actions/artifacts/9/zip)"
zipped "$work/t-ok/bun-test-reports" "$(answer_file actions/artifacts/10/zip)"
# A download cut short in an earlier read left its .partial directory in the store.
mkdir -p "$work/s-rerun/bun-test-reports-101.partial/packages"
printf 'stale' > "$work/s-rerun/bun-test-reports-101.partial/packages/stale.xml"
read_run "$work/s-rerun"
check "exits 0, downloading both artifacts" "$(is "$status" 0)"
check "prints attempt 1's row of job 101 and attempt 2's of job 201" \
  "$(is "$(grep -o '"job_id": [0-9]*, "job": "pkg / pkg", "attempt": [0-9]*' <<<"$out" | tr '\n' ';')" '"job_id": 101, "job": "pkg / pkg", "attempt": 1;"job_id": 201, "job": "pkg / pkg", "attempt": 2;')"
check "the stale .partial directory is not unpacked into the artifact" \
  "$([ ! -e "$work/s-rerun/bun-test-reports-101/packages/stale.xml" ] && echo true || echo false)"

echo "case: an artifact that cannot be downloaded is an UNKNOWN line for its job, not a traceback"
answer "actions/runs/7/attempts/2/jobs?per_page=30" "{\"jobs\": [$(job 201 'pkg / pkg' 2026-11-27T11:00:00Z yes), $(job 202 'go / go' 2026-11-27T11:00:00Z no)]}"
answer "actions/runs/7/artifacts?per_page=100" '{"artifacts": [{"id": 9, "name": "bun-test-reports-101", "expired": false, "size_in_bytes": 4096}, {"id": 10, "name": "bun-test-reports-201", "expired": false, "size_in_bytes": 4096}]}'
rm -f "$(answer_file actions/artifacts/10/zip)"
printf 'not a zip' > "$(answer_file actions/artifacts/9/zip)"
read_run ""
check "exits 1" "$(is "$status" 1)"
check "names job 201's failed download and gh's error" \
  "$(contains "$out" '"job_id": 201, "job": "pkg / pkg", "attempt": 2, "report": null, "unknown": "the artifact bun-test-reports-201 could not be downloaded: gh: Server Error (HTTP 502)"')"
check "names job 101's artifact that does not unpack" \
  "$(contains "$out" '"job_id": 101, .*"unknown": "the artifact bun-test-reports-101 could not be unpacked: File is not a zip file"')"
check "no traceback" "$(is "$(contains "$out" Traceback)" false)"

echo "case: an artifact larger than the bound is refused by name, never downloaded or unpacked in part"
answer "actions/runs/7/attempts/2/jobs?per_page=30" "{\"jobs\": [$(job 201 'pkg / pkg' 2026-11-27T11:00:00Z yes), $(job 202 'go / go' 2026-11-27T11:00:00Z no)]}"
answer "actions/runs/7/artifacts?per_page=100" '{"artifacts": [{"id": 9, "name": "bun-test-reports-101", "expired": false, "size_in_bytes": 67108865}, {"id": 10, "name": "bun-test-reports-201", "expired": false}]}'
read_run ""
check "a listed size above the bound: exits 1, naming it" \
  "$(is "$status:$(contains "$out" '"job_id": 101, .*"unknown": "the artifact bun-test-reports-101 is not downloaded: the run lists it at 67,108,865 bytes, above the bound of 67,108,864 bytes"')" 1:true)"
check "no listed size: refused, naming it" \
  "$(contains "$out" '"job_id": 201, .*"unknown": "the artifact bun-test-reports-201 is not downloaded: the run lists no size for it (None)')"
answer "actions/runs/7/artifacts?per_page=100" '{"artifacts": [{"id": 9, "name": "bun-test-reports-101", "expired": false, "size_in_bytes": 4096}, {"id": 10, "name": "bun-test-reports-201", "expired": false, "size_in_bytes": 4096}]}'
zipped "$work/t-ok/bun-test-reports" "$(answer_file actions/artifacts/10/zip)"
python3 - "$(answer_file actions/artifacts/9/zip)" <<'EOF'
import sys, zipfile
with zipfile.ZipFile(sys.argv[1], "w", zipfile.ZIP_DEFLATED) as z:
    z.writestr("packages/ok/test.xml", b"\0" * (64 * 1024 * 1024 + 1))
EOF
read_store_dir="$work/s-bomb"
read_run "$read_store_dir"
check "members that unpack above the bound: exits 1, naming it, and unpacks nothing" \
  "$(is "$status:$(contains "$out" '"job_id": 101, .*"unknown": "the artifact bun-test-reports-101 is not unpacked: its members unpack to 67,108,865 bytes, above the bound of 67,108,864 bytes"'):$([ -e "$read_store_dir/bun-test-reports-101" ] && echo kept || echo none)" 1:true:none)"
check "and reads the job beside it" "$(contains "$out" '"job_id": 201, .*"status": "pass"')"

echo "case: an artifact with too many zip members is refused by name, before any extraction"
answer "actions/runs/7/attempts/2/jobs?per_page=30" "{\"jobs\": [$(job 201 'pkg / pkg' 2026-11-27T11:00:00Z yes), $(job 202 'go / go' 2026-11-27T11:00:00Z no)]}"
zipped "$work/t-ok/bun-test-reports" "$(answer_file actions/artifacts/10/zip)"
member_zip="$(answer_file actions/artifacts/9/zip)"
python3 - "$member_zip" <<'EOF'
import sys, zipfile
with zipfile.ZipFile(sys.argv[1], "w") as z:
    for i in range(10_001):
        z.writestr(f"empty-{i}", b"")
EOF
answer "actions/runs/7/artifacts?per_page=100" "{\"artifacts\": [{\"id\": 9, \"name\": \"bun-test-reports-101\", \"expired\": false, \"size_in_bytes\": $(stat -c '%s' "$member_zip")}, {\"id\": 10, \"name\": \"bun-test-reports-201\", \"expired\": false, \"size_in_bytes\": 4096}]}"
read_store_dir="$work/s-many-members"
read_run "$read_store_dir"
check "too many members: exits 1, names the artifact and the bound, and unpacks nothing" \
  "$(is "$status:$(contains "$out" '"job_id": 101, .*"unknown": "the artifact bun-test-reports-101 is not unpacked: it holds 10,001 members, above the bound of 10,000"'):$([ ! -e "$read_store_dir/bun-test-reports-101" ] && [ ! -e "$read_store_dir/bun-test-reports-101.partial" ] && echo none || echo unpacked)" 1:true:none)"
check "and reads the job beside the artifact with too many members" \
  "$(contains "$out" '"job_id": 201, .*"status": "pass"')"

echo "case: an artifact the run does not list, or lists expired, is an UNKNOWN line for its job"
answer "actions/runs/7/attempts/2/jobs?per_page=30" "{\"jobs\": [$(job 201 'pkg / pkg' 2026-11-27T11:00:00Z yes), $(job 202 'go / go' 2026-11-27T11:00:00Z no)]}"
answer "actions/runs/7/artifacts?per_page=100" '{"artifacts": [{"id": 10, "name": "bun-test-reports-201", "expired": true, "size_in_bytes": 4096}]}'
read_run ""
check "exits 1" "$(is "$status" 1)"
check "names job 101's missing artifact and its upload step's conclusion" \
  "$(contains "$out" '"job_id": 101, .*"unknown": "the artifact bun-test-reports-101 is missing (the run lists no such artifact); its upload step concluded success"')"
check "names job 201's expired one" \
  "$(contains "$out" '"job_id": 201, .*"unknown": "the artifact bun-test-reports-201 is expired; its upload step concluded success"')"
check "prints no test row" "$(is "$(grep -c '"status"' <<<"$out" || true)" 0)"

echo "case: a run's bazel-bep artifact is listed, downloaded and read, its leg matched to the job that ran it"
answer "actions/runs/8" '{"id": 8, "run_attempt": 1}'
answer "actions/runs/8/attempts/1/jobs?per_page=30" '{"jobs": [{"id": 301, "name": "bz / bz", "conclusion": "failure", "started_at": "2026-11-27T10:00:00Z", "completed_at": "2026-11-27T10:10:00Z", "steps": [{"name": "Run the reached bz targets with Bazel", "conclusion": "failure"}]}]}'
bazel_store "$work/s-bazel-download" //packages/bz:bun_test=FAILED //packages/bz:typecheck=PASSED //scripts/bz:bun_test=PASSED
zipped "$work/s-bazel-download/bazel-bep-bz-bz-1" "$(answer_file actions/artifacts/12/zip)"
answer "actions/runs/8/artifacts?per_page=100" "{\"artifacts\": [{\"id\": 12, \"name\": \"bazel-bep-bz-bz-1\", \"expired\": false, \"size_in_bytes\": $(stat -c '%s' "$(answer_file actions/artifacts/12/zip)")}, {\"id\": 13, \"name\": \"go-test-events-301\", \"expired\": false, \"size_in_bytes\": 4096}]}"
read_run_of 8 --store "$work/s-bazel-live" --root "$ws" --require-file scripts/bz/c.test.ts
check "exits 0, printing the six rows as job 301's, and no unknown line" \
  "$(is "$status:$(grep -c '^{"job_id": 301, "job": "bz / bz", "attempt": 1, ' <<<"$out"):$(unknowns)" 0:6:0)"
check "keeps the artifact, unpacked, and each job's start and end in the store's job list" \
  "$(is "$([ -f "$work/s-bazel-live/bazel-bep-bz-bz-1/bep.json" ] && echo kept):$(contains "$(cat "$work/s-bazel-live/jobs.json")" '"started_at": "2026-11-27T10:00:00Z", "completed_at": "2026-11-27T10:10:00Z"')" kept:true)"
answer "actions/runs/8/artifacts?per_page=100" '{"artifacts": [{"id": 12, "name": "bazel-bep-bz-bz-1", "expired": true, "size_in_bytes": 4096}]}'
read_run_of 8 --root "$ws"
check "an expired bazel-bep artifact: exits 1, naming it" \
  "$(is "$status:$(contains "$out" '^{"run": "8", "unknown": "the artifact bazel-bep-bz-bz-1 is expired, so the bun_test targets its leg ran are unknown"}$')" 1:true)"

echo "case: a downloaded bep.json whose startTimeMillis no float holds is UNKNOWN, and the leg after it is still downloaded and read"
# A live read reads a Bazel leg's bep.json as it downloads the leg, to unpack the reports it names:
# the overflow stays the leg's unknown line there too, and the next leg is still downloaded. The two
# legs are the ones the case above of a startTimeMillis no float holds reads offline.
zipped "$overflow_store/bazel-bep-bz-bz-1" "$(answer_file actions/artifacts/14/zip)"
zipped "$overflow_store/bazel-bep-bz-bz-2" "$(answer_file actions/artifacts/15/zip)"
answer "actions/runs/19" '{"id": 19, "run_attempt": 1}'
answer "actions/runs/19/attempts/1/jobs?per_page=30" '{"jobs": [{"id": 301, "name": "bz / bz", "conclusion": "failure", "started_at": "2026-11-27T10:00:00Z", "completed_at": "2026-11-27T10:10:00Z", "steps": [{"name": "Run the reached bz targets with Bazel", "conclusion": "failure"}]}]}'
answer "actions/runs/19/artifacts?per_page=100" '{"artifacts": [{"id": 14, "name": "bazel-bep-bz-bz-1", "expired": false, "size_in_bytes": 4096}, {"id": 15, "name": "bazel-bep-bz-bz-2", "expired": false, "size_in_bytes": 4096}]}'
read_run_of 19 --root "$ws"
check "a downloaded startTimeMillis of 400 digits: exits 1, naming the leg, with no traceback, beside the next leg's row" \
  "$(is "$status:$(unknowns):$(contains "$out" '^{"run": "19", "unknown": "the artifact bazel-bep-bz-bz-1 holds a bep.json that does not parse at line 1: OverflowError: '):$(contains "$out" Traceback):$(row 'c passes')" '1:1:true:false:{"attempt": 1, "file": "scripts/bz/c.test.ts", "job_id": 301, "line": 2, "report": "bazel-bep-bz-bz-2 //scripts/bz:bun_test", "status": "pass"}')"

echo "case: a live read of a run in progress matches no job to a leg whose start is past year 9999, and the leg is UNKNOWN"
# A job of a run in progress has no end yet (completed_at null), so its start and end would hold any
# later start, one no date holds too. Such a start matches no job: the leg's unknown line names it
# in seconds, and its tests print with no job. The leg is the one the case above of a start past
# year 9999 reads offline.
zipped "$far_store/bazel-bep-bz-bz-1" "$(answer_file actions/artifacts/16/zip)"
answer "actions/runs/14" '{"id": 14, "run_attempt": 1}'
answer "actions/runs/14/attempts/1/jobs?per_page=30" '{"jobs": [{"id": 301, "name": "bz / bz", "conclusion": null, "started_at": "2026-11-27T10:00:00Z", "completed_at": null, "steps": [{"name": "Run the reached bz targets with Bazel", "conclusion": null}]}]}'
answer "actions/runs/14/artifacts?per_page=100" '{"artifacts": [{"id": 16, "name": "bazel-bep-bz-bz-1", "expired": false, "size_in_bytes": 4096}]}'
read_run_of 14 --root "$ws"
check "a job with no end and a start of 99999999999999999: exits 1, naming the start in seconds, with no traceback, and prints the leg's row with no job" \
  "$(is "$status:$(unknowns):$(contains "$out" '^{"run": "14", "unknown": "the artifact bazel-bep-bz-bz-1 holds a bun_test target, and no job of the run whose name begins with the job it names ran when its Bazel command started (100000000000000.0 s from the epoch, outside the years 1 to 9999), so its tests are printed with no job"}$'):$(contains "$out" Traceback):$(row 'c passes')" '1:1:true:false:{"attempt": null, "file": "scripts/bz/c.test.ts", "job_id": null, "line": 2, "report": "bazel-bep-bz-bz-1 //scripts/bz:bun_test", "status": "pass"}')"

# recorded <store> <artifact>...: for each artifact, its name and whether the store's artifacts.json
# holds, as its refusal, the words the read printed after its name on its line.
recorded() {
  "$python" - "$1/artifacts.json" "$out" "${@:2}" <<'EOF'
import json, sys

inventory = json.load(open(sys.argv[1]))
lines = [json.loads(line) for line in sys.argv[2].split("\n") if line.startswith("{")]
for name in sys.argv[3:]:
    printed = [line["unknown"].removeprefix(f"the artifact {name} ") for line in lines
               if line.get("unknown", "").startswith(f"the artifact {name} ")]
    print(name, (inventory.get(name) or {}).get("refusal") in printed)
EOF
}

echo "case: a live read into a store it may not write names the store once, refuses each artifact by name, and writes nothing"
# A store of mode 0555 lets the reader list and read it, not write it. Publishing the inventory
# fails with PermissionError, so the job list is not written either (an offline read must never find
# a job list without its inventory), and the read writes nothing more into the store: it downloads
# nothing, and it does not try the inventory again for job 102, whose artifact the run does not
# list, so one run line names the store. Each job's line says why its artifact is not read. Root
# writes the store anyway, so the case needs an unprivileged user, as CI's runner is.
if [ "$(id -u)" = 0 ]; then
  check "runs as an unprivileged user, which this case needs" false
else
  zipped "$work/t-ok/bun-test-reports" "$(answer_file actions/artifacts/42/zip)"
  answer "actions/runs/16" '{"id": 16, "run_attempt": 1}'
  answer "actions/runs/16/attempts/1/jobs?per_page=30" "{\"jobs\": [$(job 101 'pkg / pkg' 2026-11-27T10:00:00Z yes), $(job 102 'ok / ok' 2026-11-27T10:00:00Z yes)]}"
  answer "actions/runs/16/artifacts?per_page=100" '{"artifacts": [{"id": 42, "name": "bun-test-reports-101", "expired": false, "size_in_bytes": 4096}]}'
  unwritable_store="$work/s-live-unwritable"
  mkdir -p "$unwritable_store"
  before=$(manifest "$unwritable_store")
  chmod 0555 "$unwritable_store"
  read_run_of 16 --store "$unwritable_store"
  chmod 755 "$unwritable_store"
  check "a store of mode 0555: exits 1, naming the store once and each artifact it does not read, with no traceback, and leaves the store empty" \
    "$(is "$status:$(grep -c '^{"run": .*cannot keep this read' <<<"$out"):$(contains "$out" '^{"run": "16", "unknown": "the store .*/s-live-unwritable cannot keep this read.s inventory (\[Errno 13\] Permission denied: .*), so an offline read of the store does not hold this read"}$'):$(contains "$out" '"job_id": 101, .*"report": null, "unknown": "the artifact bun-test-reports-101 is not downloaded: the store .*/s-live-unwritable cannot keep this read.s inventory (\[Errno 13\] Permission denied: .*), so what it holds for the artifact stays as it is"'):$(contains "$out" '"job_id": 102, .*"report": null, "unknown": "the artifact bun-test-reports-102 is missing (the run lists no such artifact); its upload step concluded success"'):$(contains "$out" Traceback):$(find "$unwritable_store" -mindepth 1 | wc -l)" 1:1:true:true:true:false:0)"
  check "the empty store of mode 0555 after the read is the store before it" "$(is "$(manifest "$unwritable_store")" "$before")"
fi

echo "case: a live read whose store cannot keep its inventory leaves the store's job list as it was"
# A store of mode 0555 holding an earlier read's jobs.json, which the reader may still write: the
# inventory cannot be staged in the store, so the read must not write the job list either, or an
# offline read would find a job list without its inventory. The file keeps its bytes, one run line
# names the store, and the job's line says why its artifact is not read. Root writes the store
# anyway, so the case needs an unprivileged user, as CI's runner is.
if [ "$(id -u)" = 0 ]; then
  check "runs as an unprivileged user, which this case needs" false
else
  zipped "$work/t-ok/bun-test-reports" "$(answer_file actions/artifacts/45/zip)"
  answer "actions/runs/18" '{"id": 18, "run_attempt": 1}'
  answer "actions/runs/18/attempts/1/jobs?per_page=30" "{\"jobs\": [$(job 101 'pkg / pkg' 2026-11-27T10:00:00Z yes)]}"
  answer "actions/runs/18/artifacts?per_page=100" '{"artifacts": [{"id": 45, "name": "bun-test-reports-101", "expired": false, "size_in_bytes": 4096}]}'
  kept_jobs_store="$work/s-kept-jobs"
  store "$kept_jobs_store" "$work/t-ok"
  rm -rf "$kept_jobs_store/bun-test-reports-101"
  cp "$kept_jobs_store/jobs.json" "$work/kept-jobs.json"
  before=$(manifest "$kept_jobs_store")
  chmod 0555 "$kept_jobs_store"
  read_run_of 18 --store "$kept_jobs_store"
  chmod 755 "$kept_jobs_store"
  check "a store of mode 0555 with a writable jobs.json: exits 1, naming the store once and the artifact, with no traceback, and the job list keeps its bytes" \
    "$(is "$status:$(grep -c '^{"run": .*cannot keep this read' <<<"$out"):$(contains "$out" '"job_id": 101, .*"report": null, "unknown": "the artifact bun-test-reports-101 is not downloaded: the store .*/s-kept-jobs cannot keep this read.s inventory (\[Errno 13\] Permission denied: .*), so what it holds for the artifact stays as it is"'):$(contains "$out" Traceback):$(cmp -s "$work/kept-jobs.json" "$kept_jobs_store/jobs.json" && echo kept || echo changed)" 1:1:true:false:kept)"
  check "the store of mode 0555 with a writable jobs.json after the read is the store before it, file by file" \
    "$(is "$(manifest "$kept_jobs_store")" "$before")"
fi

echo "case: a live read that cannot remove an artifact's old files or a stale .partial refuses that artifact by name, and reads no old file"
# The store's old copy of an artifact whose id changed, and the .partial directory a download cut
# short left, each hold a directory of mode 0555 whose files the reader may not remove; the .partial
# directory also holds one of mode 000, which the naming of what remains cannot list. The old copy
# is moved into its artifact's .partial directory before its removal, so its name holds no part of
# it, and no old file may stay to be read as part of the new download: each artifact gets a refusal
# that names what remains, the store records it, its job's line prints it, and no row prints. The
# next live read, and an offline read, name what is left of the old copy in that .partial directory
# again. Root removes them anyway, so the case needs an unprivileged user, as CI's runner is.
if [ "$(id -u)" = 0 ]; then
  check "runs as an unprivileged user, which this case needs" false
else
  zipped "$work/t-ok/bun-test-reports" "$(answer_file actions/artifacts/43/zip)"
  zipped "$work/t-ok/bun-test-reports" "$(answer_file actions/artifacts/44/zip)"
  answer "actions/runs/17" '{"id": 17, "run_attempt": 1}'
  answer "actions/runs/17/attempts/1/jobs?per_page=30" "{\"jobs\": [$(job 101 'pkg / pkg' 2026-11-27T10:00:00Z yes), $(job 102 'ok / ok' 2026-11-27T10:00:00Z yes)]}"
  answer "actions/runs/17/artifacts?per_page=100" '{"artifacts": [{"id": 43, "name": "bun-test-reports-101", "expired": false, "size_in_bytes": 4096}, {"id": 44, "name": "bun-test-reports-102", "expired": false, "size_in_bytes": 4096}]}'
  stuck_store="$work/s-unremovable"
  mkdir -p "$stuck_store/bun-test-reports-101/stuck" "$stuck_store/bun-test-reports-102.partial/stuck" \
    "$stuck_store/bun-test-reports-102.partial/locked"
  cp "$work/t-ok/bun-test-reports/packages/ok/test.xml"* "$stuck_store/bun-test-reports-101/stuck/"
  cp "$work/t-ok/bun-test-reports/packages/ok/test.xml"* "$stuck_store/bun-test-reports-102.partial/stuck/"
  printf '%s' '{"bun-test-reports-101": {"id": 41, "refusal": null}}' > "$stuck_store/artifacts.json"
  old_copy=$(manifest "$stuck_store/bun-test-reports-101")
  stale_partial=$(manifest "$stuck_store/bun-test-reports-102.partial")
  chmod 0555 "$stuck_store/bun-test-reports-101/stuck" "$stuck_store/bun-test-reports-102.partial/stuck"
  chmod 000 "$stuck_store/bun-test-reports-102.partial/locked"
  read_run_of 17 --store "$stuck_store"
  first_status=$status first_out=$out
  first_recorded=$(recorded "$stuck_store" bun-test-reports-101 bun-test-reports-102 | tr '\n' ' ')
  read_run_of 17 --store "$stuck_store"
  second_out=$out
  read_store "$stuck_store"
  # Each directory gets its mode back as find comes to it, before find lists it, wherever the read
  # left it.
  find "$stuck_store" -type d -exec chmod 755 {} \;
  check "an old copy and a stale .partial holding a directory of mode 0555: exits 1, refusing each artifact by name, naming what remains, with no row and no traceback, and the store's inventory records each refusal" \
    "$(is "$first_status:$(contains "$first_out" '"job_id": 101, .*"report": null, "unknown": "the artifact bun-test-reports-101 could not be unpacked: its old copy, moved to .*/s-unremovable/bun-test-reports-101\.partial, cannot be removed: \[Errno 13\] Permission denied: .*; what remains of it: stuck, '):$(contains "$first_out" '"job_id": 102, .*"report": null, "unknown": "the artifact bun-test-reports-102 could not be unpacked: its \.partial directory .*/s-unremovable/bun-test-reports-102\.partial cannot be removed: \[Errno 13\] Permission denied: .*; what remains of it: .*locked (unlisted)'):$first_recorded:$(grep -c '"status"' <<<"$first_out" || true):$(contains "$first_out" Traceback)" '1:true:true:bun-test-reports-101 True bun-test-reports-102 True :0:false')"
  check "the next live read and an offline read name what is left of the old copy in its .partial directory, and print no row" \
    "$(is "$(contains "$second_out" '"job_id": 101, .*"unknown": "the artifact bun-test-reports-101 could not be unpacked: its \.partial directory .*/s-unremovable/bun-test-reports-101\.partial cannot be removed: \[Errno 13\] Permission denied: .*; what remains of it: stuck, '):$(contains "$out" '"job_id": 101, .*"unknown": "the artifact bun-test-reports-101 could not be unpacked: its \.partial directory .*/s-unremovable/bun-test-reports-101\.partial cannot be removed: '):$(grep -c '"status"' <<<"$second_out$out" || true)" true:true:0)"
  check "the old copy is whole in its .partial directory, the stale .partial as it was, and the store holds nothing else but what the read records" \
    "$(is "$(manifest "$stuck_store/bun-test-reports-101.partial"):$(manifest "$stuck_store/bun-test-reports-102.partial"):$(manifest "$stuck_store" artifacts.json jobs.json bun-test-reports-101.partial bun-test-reports-102.partial)" "$old_copy:$stale_partial:dir .")"
fi

# An observer around the reader's CLI: refuse.py <Path method> <suffix> <reader> <argument>... runs
# the reader with that method of pathlib.Path raising PermissionError for each target whose path
# ends with the suffix, as a writable store can still refuse one write.
cat > "$work/refuse.py" <<'EOF'
import errno, pathlib, runpy, sys

method, suffix = sys.argv[1], sys.argv[2]
original = getattr(pathlib.Path, method)


def refuse(path, target):
    if str(target).endswith(suffix):
        raise PermissionError(errno.EACCES, "Permission denied", str(target))
    return original(path, target)


setattr(pathlib.Path, method, refuse)
sys.argv = sys.argv[3:]
runpy.run_path(sys.argv[0], run_name="__main__")
EOF

echo "case: a live read whose inventory cannot be published replaces no artifact, and an offline read after it still reads every run"
# A writable store holds a copy of job 101's artifact, five runs, that its artifacts.json vouches
# for as id 50, and the run now lists id 51 for that artifact, which would replace the copy. The
# observer makes the publish of artifacts.json fail, so the inventory still says id 50: had the read
# replaced the copy, an offline read would take id 51's files for id 50's. It refuses the artifact
# by name and leaves the store as it was, and the offline read after it prints all five runs.
zipped "$work/t-ok/bun-test-reports" "$(answer_file actions/artifacts/51/zip)"
answer "actions/runs/20" '{"id": 20, "run_attempt": 1}'
answer "actions/runs/20/attempts/1/jobs?per_page=30" "{\"jobs\": [$(job 101 'pkg / pkg' 2026-11-27T10:00:00Z yes)]}"
answer "actions/runs/20/artifacts?per_page=100" '{"artifacts": [{"id": 51, "name": "bun-test-reports-101", "expired": false, "size_in_bytes": 4096}]}'
vouched_store="$work/s-vouched-unpublished"
store "$vouched_store" "$work/t-ok"
for run in a b c d e; do cp -r "$vouched_store/bun-test-reports-101/packages/ok" "$vouched_store/bun-test-reports-101/packages/$run"; done
rm -r "$vouched_store/bun-test-reports-101/packages/ok"
printf '%s' '{"bun-test-reports-101": {"id": 50, "refusal": null}}' > "$vouched_store/artifacts.json"
before=$(manifest "$vouched_store")
set +e
live_out=$(PATH="$work/bin:$PATH" GH_ANSWERS="$work/answers" "$python" -B "$work/refuse.py" replace /artifacts.json \
  "$reader" 20 --repo acme/repo --store "$vouched_store" 2>&1)
live_status=$?
set -e
read_store "$vouched_store"
check "an inventory whose publish fails in a writable store, whose vouched copy the run lists anew: exits 1, refusing the artifact by name with no traceback, and an offline read after it prints all five runs and exits 0" \
  "$(is "$live_status:$(contains "$live_out" '"job_id": 101, .*"report": null, "unknown": "the artifact bun-test-reports-101 is not downloaded: the store .*/s-vouched-unpublished cannot keep this read.s inventory (\[Errno 13\] Permission denied: .*), so what it holds for the artifact stays as it is"'):$(contains "$live_out" Traceback):$status:$(grep -c '"job_id": 101, .*"status": "pass"' <<<"$out" || true)" 1:true:false:0:5)"
check "the writable store whose inventory publish failed is after the read the store before it, file by file" \
  "$(is "$(manifest "$vouched_store")" "$before")"

echo "case: an old copy the reader cannot move to its .partial directory is refused by name and stays whole at its name"
# The observer makes the move of job 101's old copy to its artifact's .partial directory fail. The
# read refuses the artifact, naming both places and the error, the store records that refusal, and
# the old copy stays whole at its name.
zipped "$work/t-ok/bun-test-reports" "$(answer_file actions/artifacts/65/zip)"
answer "actions/runs/33" '{"id": 33, "run_attempt": 1}'
answer "actions/runs/33/attempts/1/jobs?per_page=30" "{\"jobs\": [$(job 101 'pkg / pkg' 2026-11-27T10:00:00Z yes)]}"
answer "actions/runs/33/artifacts?per_page=100" '{"artifacts": [{"id": 65, "name": "bun-test-reports-101", "expired": false, "size_in_bytes": 4096}]}'
unmoved_store="$work/s-unmoved"
store "$unmoved_store"
printf '%s' '{"bun-test-reports-101": {"id": 64, "refusal": null}}' > "$unmoved_store/artifacts.json"
before=$(manifest "$unmoved_store" artifacts.json jobs.json)
set +e
out=$(PATH="$work/bin:$PATH" GH_ANSWERS="$work/answers" "$python" -B "$work/refuse.py" rename .partial \
  "$reader" 33 --repo acme/repo --store "$unmoved_store" 2>&1)
status=$?
set -e
check "an old copy whose move to its .partial directory fails: exits 1, naming both places and the error on its job's line, with no row and no traceback, and the store records that refusal" \
  "$(is "$status:$(unknowns):$(contains "$out" '"job_id": 101, .*"report": null, "unknown": "the artifact bun-test-reports-101 could not be unpacked: what the store holds at .*/s-unmoved/bun-test-reports-101 cannot be moved to .*/s-unmoved/bun-test-reports-101\.partial: \[Errno 13\] Permission denied: '):$(grep -c '"status"' <<<"$out" || true):$(contains "$out" Traceback):$(recorded "$unmoved_store" bun-test-reports-101)" '1:1:true:0:false:bun-test-reports-101 True')"
check "the store whose old copy could not be moved is after the read the store before it but for what the read records, file by file" \
  "$(is "$(manifest "$unmoved_store" artifacts.json jobs.json)" "$before")"

echo "case: a download the reader cannot move into its artifact's name is refused by name, and its .partial directory is all it leaves"
# The observer makes the last step of an unpack fail: the move of the .partial directory, which
# holds the download's files, to the artifact's name. The read refuses the artifact, naming the
# error, the store records that refusal, and the store holds the .partial directory, which the
# artifact's next download removes, and nothing at the artifact's name.
zipped "$work/t-ok/bun-test-reports" "$(answer_file actions/artifacts/66/zip)"
answer "actions/runs/35" '{"id": 35, "run_attempt": 1}'
answer "actions/runs/35/attempts/1/jobs?per_page=30" "{\"jobs\": [$(job 101 'pkg / pkg' 2026-11-27T10:00:00Z yes)]}"
answer "actions/runs/35/artifacts?per_page=100" '{"artifacts": [{"id": 66, "name": "bun-test-reports-101", "expired": false, "size_in_bytes": 4096}]}'
unplaced_store="$work/s-unplaced"
set +e
out=$(PATH="$work/bin:$PATH" GH_ANSWERS="$work/answers" "$python" -B "$work/refuse.py" rename /bun-test-reports-101 \
  "$reader" 35 --repo acme/repo --store "$unplaced_store" 2>&1)
status=$?
set -e
check "a download whose move into its artifact's name fails: exits 1, naming the error on its job's line, with no row and no traceback, the store records that refusal, and holds only the .partial directory beside what the read records" \
  "$(is "$status:$(unknowns):$(contains "$out" '"job_id": 101, .*"report": null, "unknown": "the artifact bun-test-reports-101 could not be unpacked: \[Errno 13\] Permission denied: .*/s-unplaced/bun-test-reports-101."}$'):$(grep -c '"status"' <<<"$out" || true):$(contains "$out" Traceback):$(recorded "$unplaced_store" bun-test-reports-101):$(manifest "$unplaced_store" artifacts.json jobs.json bun-test-reports-101.partial):$([ -d "$unplaced_store/bun-test-reports-101.partial" ] && echo partial || echo none)" '1:1:true:0:false:bun-test-reports-101 True:dir .:partial')"

echo "case: a download refuses a .partial directory another reader made after its slot was cleared, and never unpacks over it"
# The download unpacks into the artifact's .partial directory, which it makes anew. An observer
# around the reader's CLI plays another reader of the store: once this read has cleared that slot,
# when the download asks for its temporary file, it makes the .partial directory with a run of its
# own. The read refuses the artifact on its job's line, naming the directory and the error, prints
# none of the other reader's rows, and leaves that directory as the other reader made it.
zipped "$work/t-ok/bun-test-reports" "$(answer_file actions/artifacts/96/zip)"
answer "actions/runs/40" '{"id": 40, "run_attempt": 1}'
answer "actions/runs/40/attempts/1/jobs?per_page=30" "{\"jobs\": [$(job 101 'pkg / pkg' 2026-11-27T10:00:00Z yes)]}"
answer "actions/runs/40/artifacts?per_page=100" '{"artifacts": [{"id": 96, "name": "bun-test-reports-101", "expired": false, "size_in_bytes": 4096}]}'
raced_store="$work/s-raced-partial"
mkdir -p "$raced_store"
set +e
out=$(PATH="$work/bin:$PATH" GH_ANSWERS="$work/answers" "$python" -B -c '
import runpy, shutil, sys, tempfile

source, partial, made = sys.argv[1], sys.argv[2], tempfile.TemporaryFile


def after_another_reader(*args, **kwargs):
    shutil.copytree(source, partial)
    tempfile.TemporaryFile = made
    return made(*args, **kwargs)


tempfile.TemporaryFile = after_another_reader
sys.argv = sys.argv[3:]
runpy.run_path(sys.argv[0], run_name="__main__")
' "$work/t-outcomes/bun-test-reports" "$raced_store/bun-test-reports-101.partial" "$reader" 40 --repo acme/repo --store "$raced_store" 2>&1)
status=$?
set -e
check "a .partial directory another reader made once the slot was cleared: exits 1, naming the directory and the error on its job's line, with no row and no traceback, the store records that refusal, and the directory is as the other reader made it" \
  "$(is "$status:$(unknowns):$(contains "$out" '"job_id": 101, .*"report": null, "unknown": "the artifact bun-test-reports-101 could not be unpacked: \[Errno 17\] File exists: .*/s-raced-partial/bun-test-reports-101\.partial'):$(grep -c '"status"' <<<"$out" || true):$(contains "$out" Traceback):$(recorded "$raced_store" bun-test-reports-101):$(manifest "$raced_store/bun-test-reports-101.partial"):$([ -e "$raced_store/bun-test-reports-101" ] && echo placed || echo none)" "1:1:true:0:false:bun-test-reports-101 True:$(manifest "$work/t-outcomes/bun-test-reports"):none")"

echo "case: a live read whose store cannot keep its job list still downloads the artifacts its published inventory records"
# A writable store whose jobs.json, an earlier read's, has mode 0444: the inventory is published,
# and the write of the job list fails with PermissionError. The read names the job list on a run
# line of its own, downloads the artifact the published inventory records as pending, prints its
# row and records the artifact usable. Root writes the file anyway, so the case needs an
# unprivileged user, as CI's runner is.
if [ "$(id -u)" = 0 ]; then
  check "runs as an unprivileged user, which this case needs" false
else
  zipped "$work/t-ok/bun-test-reports" "$(answer_file actions/artifacts/58/zip)"
  answer "actions/runs/27" '{"id": 27, "run_attempt": 1}'
  answer "actions/runs/27/attempts/1/jobs?per_page=30" "{\"jobs\": [$(job 101 'pkg / pkg' 2026-11-27T10:00:00Z yes)]}"
  answer "actions/runs/27/artifacts?per_page=100" '{"artifacts": [{"id": 58, "name": "bun-test-reports-101", "expired": false, "size_in_bytes": 4096}]}'
  locked_jobs_store="$work/s-locked-jobs"
  mkdir -p "$locked_jobs_store"
  printf '[]' > "$locked_jobs_store/jobs.json"
  chmod 0444 "$locked_jobs_store/jobs.json"
  read_run_of 27 --store "$locked_jobs_store"
  chmod 644 "$locked_jobs_store/jobs.json"
  kept=$("$python" -c 'import json, sys; print(json.load(open(sys.argv[1]))["bun-test-reports-101"])' "$locked_jobs_store/artifacts.json")
  check "a jobs.json of mode 0444 in a writable store: exits 1 on the job list's run line alone, with no traceback, prints the artifact's row, records it usable, and leaves the job list as it was" \
    "$(is "$status:$(unknowns):$(contains "$out" '^{"run": "27", "unknown": "the store .*/s-locked-jobs cannot keep this read.s job list (\[Errno 13\] Permission denied: .*/jobs.json.), so an offline read of the store does not hold this read.s jobs"}$'):$(contains "$out" Traceback):$(grep -c '"job_id": 101, .*"status": "pass"' <<<"$out" || true):$kept:$(cat "$locked_jobs_store/jobs.json")" "1:1:true:false:1:{'id': 58, 'refusal': None}:[]")"
fi

echo "case: a live read of a store it may search but not list looks up each artifact it knows, and an offline read after it still reads every run"
# A store of mode 0111 holds a copy of job 101's artifact, four runs, that its artifacts.json vouches
# for at the id the run still lists. The read cannot list the store, so it looks the artifact up by
# name: the copy is there and good, so nothing is downloaded or removed, and the read prints its
# runs. One run line names the store it cannot list, one that it cannot keep this read. The offline
# read after it prints all four runs. Root lists the store anyway, so the case needs an
# unprivileged user, as CI's runner is.
if [ "$(id -u)" = 0 ]; then
  check "runs as an unprivileged user, which this case needs" false
else
  zipped "$work/t-ok/bun-test-reports" "$(answer_file actions/artifacts/52/zip)"
  answer "actions/runs/21" '{"id": 21, "run_attempt": 1}'
  answer "actions/runs/21/attempts/1/jobs?per_page=30" "{\"jobs\": [$(job 101 'pkg / pkg' 2026-11-27T10:00:00Z yes)]}"
  answer "actions/runs/21/artifacts?per_page=100" '{"artifacts": [{"id": 52, "name": "bun-test-reports-101", "expired": false, "size_in_bytes": 4096}]}'
  searchable_store="$work/s-searchable-live"
  store "$searchable_store" "$work/t-ok"
  for run in a b c d; do cp -r "$searchable_store/bun-test-reports-101/packages/ok" "$searchable_store/bun-test-reports-101/packages/$run"; done
  rm -r "$searchable_store/bun-test-reports-101/packages/ok"
  printf '%s' '{"bun-test-reports-101": {"id": 52, "refusal": null}}' > "$searchable_store/artifacts.json"
  before=$(manifest "$searchable_store")
  chmod 0111 "$searchable_store"
  read_run_of 21 --store "$searchable_store"
  chmod 755 "$searchable_store"
  live_status=$status live_out=$out
  read_store "$searchable_store"
  check "a live read of a store of mode 0111 whose copy the run lists at the same id: exits 1 on the store's two run lines alone, with no traceback, prints all four runs, and an offline read after it prints them and exits 0" \
    "$(is "$live_status:$(grep -c '"unknown"' <<<"$live_out" || true):$(contains "$live_out" '^{"run": "21", "unknown": "the store .*/s-searchable-live cannot be listed (\[Errno 13\] Permission denied: '):$(contains "$live_out" '^{"run": "21", "unknown": "the store .*/s-searchable-live cannot keep this read.s inventory (\[Errno 13\] Permission denied: '):$(contains "$live_out" Traceback):$(grep -c '"job_id": 101, .*"status": "pass"' <<<"$live_out" || true):$status:$(grep -c '"job_id": 101, .*"status": "pass"' <<<"$out" || true)" 1:2:true:true:false:4:0:4)"
  check "the store of mode 0111 after the live read is the store before it, file by file" \
    "$(is "$(manifest "$searchable_store")" "$before")"
fi

echo "case: a live read of a store it may write but not list keeps a good copy of an expired artifact usable"
# A store of mode 0311 lets the reader search and write it, not list it. Its copy of job 101's
# artifact, three runs, is good, and the run now lists that artifact as expired. The read looks the
# artifact up by name and finds the copy, so the inventory it saves refuses nothing: a live read
# after the store can be listed again, and an offline one, print all three runs. Root lists the
# store anyway, so the case needs an unprivileged user, as CI's runner is.
if [ "$(id -u)" = 0 ]; then
  check "runs as an unprivileged user, which this case needs" false
else
  answer "actions/runs/22" '{"id": 22, "run_attempt": 1}'
  answer "actions/runs/22/attempts/1/jobs?per_page=30" "{\"jobs\": [$(job 101 'pkg / pkg' 2026-11-27T10:00:00Z yes)]}"
  answer "actions/runs/22/artifacts?per_page=100" '{"artifacts": [{"id": 53, "name": "bun-test-reports-101", "expired": true, "size_in_bytes": 4096}]}'
  expired_store="$work/s-expired-unlisted"
  store "$expired_store" "$work/t-ok"
  for run in a b c; do cp -r "$expired_store/bun-test-reports-101/packages/ok" "$expired_store/bun-test-reports-101/packages/$run"; done
  rm -r "$expired_store/bun-test-reports-101/packages/ok"
  printf '%s' '{"bun-test-reports-101": {"id": 53, "refusal": null}}' > "$expired_store/artifacts.json"
  before=$(manifest "$expired_store" artifacts.json jobs.json)
  chmod 0311 "$expired_store"
  read_run_of 22 --store "$expired_store"
  chmod 755 "$expired_store"
  unlisted_status=$status unlisted_out=$out
  kept=$("$python" -c 'import json, sys; print(json.load(open(sys.argv[1]))["bun-test-reports-101"])' "$expired_store/artifacts.json")
  after=$(manifest "$expired_store" artifacts.json jobs.json)
  read_run_of 22 --store "$expired_store"
  live_status=$status live_out=$out
  read_store "$expired_store"
  check "a live read of a store of mode 0311 with a good copy of an expired artifact: exits 1 on the store's run line alone, with no traceback, records the copy usable, and later live and offline reads print all three runs and exit 0" \
    "$(is "$unlisted_status:$(grep -c '"unknown"' <<<"$unlisted_out" || true):$(contains "$unlisted_out" '^{"run": "22", "unknown": "the store .*/s-expired-unlisted cannot be listed (\[Errno 13\] Permission denied: '):$(contains "$unlisted_out" Traceback):$(grep -c '"job_id": 101, .*"status": "pass"' <<<"$unlisted_out" || true):$kept:$live_status:$(grep -c '"job_id": 101, .*"status": "pass"' <<<"$live_out" || true):$status:$(grep -c '"job_id": 101, .*"status": "pass"' <<<"$out" || true)" "1:1:true:false:3:{'id': 53, 'refusal': None}:0:3:0:3")"
  check "the store of mode 0311 after the read is the store before it but for what the read records, file by file" "$(is "$after" "$before")"
fi

echo "case: an artifact a store it may not list cannot look up keeps the record the store had, and a later read that reaches it reads its run"
# A store of mode 0311 holds job 101's artifact as a symbolic link to a copy under a directory of
# mode 000, and the run now lists that artifact as expired. The read cannot list the store, and the
# artifact's own lookup fails with PermissionError, so the read decides nothing about it: its job's
# line names the lookup and the error, and the inventory keeps the record the store had. Once the
# copy can be reached, an offline read prints its run. Root reaches the copy anyway, so the case
# needs an unprivileged user, as CI's runner is.
if [ "$(id -u)" = 0 ]; then
  check "runs as an unprivileged user, which this case needs" false
else
  answer "actions/runs/26" '{"id": 26, "run_attempt": 1}'
  answer "actions/runs/26/attempts/1/jobs?per_page=30" "{\"jobs\": [$(job 101 'pkg / pkg' 2026-11-27T10:00:00Z yes)]}"
  answer "actions/runs/26/artifacts?per_page=100" '{"artifacts": [{"id": 57, "name": "bun-test-reports-101", "expired": true, "size_in_bytes": 4096}]}'
  unseen_store="$work/s-unseen-entry"
  store "$unseen_store" "$work/t-ok"
  mkdir -p "$work/unseen-copy"
  mv "$unseen_store/bun-test-reports-101" "$work/unseen-copy/leg"
  ln -s "$work/unseen-copy/leg" "$unseen_store/bun-test-reports-101"
  printf '%s' '{"bun-test-reports-101": {"id": 57, "refusal": null}}' > "$unseen_store/artifacts.json"
  before=$(manifest "$unseen_store" artifacts.json jobs.json):$(manifest "$work/unseen-copy")
  chmod 000 "$work/unseen-copy"
  chmod 0311 "$unseen_store"
  read_run_of 26 --store "$unseen_store"
  chmod 755 "$unseen_store" "$work/unseen-copy"
  unseen_status=$status unseen_out=$out
  kept=$("$python" -c 'import json, sys; print(json.load(open(sys.argv[1]))["bun-test-reports-101"])' "$unseen_store/artifacts.json")
  after=$(manifest "$unseen_store" artifacts.json jobs.json):$(manifest "$work/unseen-copy")
  read_store "$unseen_store"
  check "a store of mode 0311 whose artifact link the read cannot follow: exits 1, naming the store and the artifact's lookup, with no traceback, keeps the record it had, and an offline read that reaches the copy prints its run and exits 0" \
    "$(is "$unseen_status:$(grep -c '"unknown"' <<<"$unseen_out" || true):$(contains "$unseen_out" '^{"run": "26", "unknown": "the store .*/s-unseen-entry cannot be listed (\[Errno 13\] Permission denied: '):$(contains "$unseen_out" '"job_id": 101, .*"report": null, "unknown": "the artifact bun-test-reports-101 cannot be looked up in the store .*/s-unseen-entry: \[Errno 13\] Permission denied: '):$(contains "$unseen_out" Traceback):$kept:$status:$(grep -c '"job_id": 101, .*"status": "pass"' <<<"$out" || true)" "1:2:true:true:false:{'id': 57, 'refusal': None}:0:1")"
  check "the store and the copy its link names after the read are as they were but for what the read records, file by file" "$(is "$after" "$before")"
fi

echo "case: an artifact name the live read cannot look up, which the inventory lacks, is recorded pending, and an offline read names it"
# A store of mode 0311 lets the reader write it, not list it. The run lists job 101's artifact, whose
# copy the store holds, and a bazel-bep artifact whose name of 310 bytes is longer than the
# filesystem allows and which the store's artifacts.json does not name. Its lookup fails with
# ENAMETOOLONG, and the read decides nothing from a lookup that failed: the inventory records it as
# pending, and the offline read after the store can be listed again names that leg and exits 1.
# Root lists the store anyway, so the case needs an unprivileged user, as CI's runner is.
if [ "$(id -u)" = 0 ]; then
  check "runs as an unprivileged user, which this case needs" false
else
  long_leg="bazel-bep-$(printf 'a%.0s' $(seq 300))"
  answer "actions/runs/28" '{"id": 28, "run_attempt": 1}'
  answer "actions/runs/28/attempts/1/jobs?per_page=30" "{\"jobs\": [$(job 101 'pkg / pkg' 2026-11-27T10:00:00Z yes)]}"
  answer "actions/runs/28/artifacts?per_page=100" "{\"artifacts\": [{\"id\": 59, \"name\": \"bun-test-reports-101\", \"expired\": false, \"size_in_bytes\": 4096}, {\"id\": 60, \"name\": \"$long_leg\", \"expired\": false, \"size_in_bytes\": 4096}]}"
  unlisted_long_store="$work/s-unlisted-long-name"
  store "$unlisted_long_store" "$work/t-ok"
  printf '%s' '{"bun-test-reports-101": {"id": 59, "refusal": null}}' > "$unlisted_long_store/artifacts.json"
  before=$(manifest "$unlisted_long_store" artifacts.json jobs.json)
  chmod 0311 "$unlisted_long_store"
  read_run_of 28 --store "$unlisted_long_store"
  chmod 755 "$unlisted_long_store"
  live_status=$status live_out=$out
  after=$(manifest "$unlisted_long_store" artifacts.json jobs.json)
  read_store "$unlisted_long_store"
  check "a name of 310 bytes the live read of a store of mode 0311 cannot look up: the live read names the leg's lookup, and the offline read after it names the leg as not unpacked, prints job 101's row and exits 1" \
    "$(is "$live_status:$(contains "$live_out" '^{"run": "28", "unknown": "the artifact bazel-bep-a\{300\} cannot be looked up in the store .*: \[Errno 36\] File name too long: .*, so the bun_test targets its leg ran are unknown"}$'):$(contains "$live_out" Traceback):$status:$(contains "$out" '^{"run": null, "unknown": "the artifact bazel-bep-a\{300\} has not been unpacked, so the bun_test targets its leg ran are unknown"}$'):$(grep -c '"job_id": 101, .*"status": "pass"' <<<"$out" || true)" 1:true:false:1:true:1)"
  check "the store of mode 0311 with a name it cannot look up is after the read the store before it but for what the read records, file by file" \
    "$(is "$after" "$before")"
fi

echo "case: an artifact whose link the reader cannot follow is not replaced while its record is pending, and stays pending"
# A writable store holds job 101's artifact as a symbolic link to a copy under a directory of mode
# 000, and its artifacts.json records that artifact as id 60 and pending, as a read stopped before
# its download leaves it; the run now lists id 61. The artifact's lookup fails with PermissionError,
# and the read decides nothing from a lookup that failed: it refuses the artifact on its job's line,
# leaves the link as it is, and records the artifact pending for id 61, the id the run lists. Root
# reaches the copy anyway, so the case needs an unprivileged user, as CI's runner is.
if [ "$(id -u)" = 0 ]; then
  check "runs as an unprivileged user, which this case needs" false
else
  zipped "$work/t-ok/bun-test-reports" "$(answer_file actions/artifacts/61/zip)"
  answer "actions/runs/29" '{"id": 29, "run_attempt": 1}'
  answer "actions/runs/29/attempts/1/jobs?per_page=30" "{\"jobs\": [$(job 101 'pkg / pkg' 2026-11-27T10:00:00Z yes)]}"
  answer "actions/runs/29/artifacts?per_page=100" '{"artifacts": [{"id": 61, "name": "bun-test-reports-101", "expired": false, "size_in_bytes": 4096}]}'
  pending_link_store="$work/s-pending-link"
  store "$pending_link_store" "$work/t-ok"
  mkdir -p "$work/pending-copy"
  mv "$pending_link_store/bun-test-reports-101" "$work/pending-copy/leg"
  ln -s "$work/pending-copy/leg" "$pending_link_store/bun-test-reports-101"
  printf '%s' '{"bun-test-reports-101": {"id": 60, "refusal": "has not been unpacked"}}' > "$pending_link_store/artifacts.json"
  before=$(manifest "$pending_link_store" artifacts.json jobs.json):$(manifest "$work/pending-copy")
  chmod 000 "$work/pending-copy"
  read_run_of 29 --store "$pending_link_store"
  chmod 755 "$work/pending-copy"
  kept=$("$python" -c 'import json, sys; print(json.load(open(sys.argv[1]))["bun-test-reports-101"])' "$pending_link_store/artifacts.json")
  check "a pending artifact whose link into a directory of mode 000 the read cannot follow: exits 1, naming its lookup on its job's line, with no row and no traceback, and records it pending for the listed id" \
    "$(is "$status:$(unknowns):$(contains "$out" '"job_id": 101, .*"report": null, "unknown": "the artifact bun-test-reports-101 cannot be looked up in the store .*/s-pending-link: \[Errno 13\] Permission denied: '):$(grep -c '"status"' <<<"$out" || true):$(contains "$out" Traceback):$kept" "1:1:true:0:false:{'id': 61, 'refusal': 'has not been unpacked'}")"
  check "the store holding the pending link, and the copy it names, are after the read as they were but for what the read records, file by file" \
    "$(is "$(manifest "$pending_link_store" artifacts.json jobs.json):$(manifest "$work/pending-copy")" "$before")"
fi

echo "case: an artifact recorded usable for an id the run no longer lists, whose link the reader cannot follow, is recorded pending, and an offline read names it"
# A writable store holds job 101's artifact as a symbolic link to a copy under a directory of mode
# 000, and its artifacts.json records that artifact as usable, id 91; the run now lists id 92. The
# artifact's lookup fails with PermissionError, and the record of id 91 cannot stand for the
# artifact the run lists: the read refuses the artifact and records it pending for id 92. Once the
# copy can be reached, an offline read names the artifact as not unpacked and exits 1, rather than
# take id 91's files for id 92's. Root reaches the copy anyway, so the case needs an unprivileged
# user, as CI's runner is.
if [ "$(id -u)" = 0 ]; then
  check "runs as an unprivileged user, which this case needs" false
else
  answer "actions/runs/36" '{"id": 36, "run_attempt": 1}'
  answer "actions/runs/36/attempts/1/jobs?per_page=30" "{\"jobs\": [$(job 101 'pkg / pkg' 2026-11-27T10:00:00Z yes)]}"
  answer "actions/runs/36/artifacts?per_page=100" '{"artifacts": [{"id": 92, "name": "bun-test-reports-101", "expired": false, "size_in_bytes": 4096}]}'
  relisted_store="$work/s-relisted-link"
  store "$relisted_store" "$work/t-ok"
  mkdir -p "$work/relisted-copy"
  mv "$relisted_store/bun-test-reports-101" "$work/relisted-copy/leg"
  ln -s "$work/relisted-copy/leg" "$relisted_store/bun-test-reports-101"
  printf '%s' '{"bun-test-reports-101": {"id": 91, "refusal": null}}' > "$relisted_store/artifacts.json"
  chmod 000 "$work/relisted-copy"
  read_run_of 36 --store "$relisted_store"
  chmod 755 "$work/relisted-copy"
  live_status=$status live_out=$out
  kept=$("$python" -c 'import json, sys; print(json.load(open(sys.argv[1])).get("bun-test-reports-101"))' "$relisted_store/artifacts.json")
  read_store "$relisted_store"
  check "an artifact recorded usable as id 91 whose link the read cannot follow, the run listing id 92: the live read exits 1 naming the lookup, records it pending for id 92, and an offline read that reaches the copy names it as not unpacked, prints no row and exits 1" \
    "$(is "$live_status:$(contains "$live_out" '"job_id": 101, .*"report": null, "unknown": "the artifact bun-test-reports-101 cannot be looked up in the store .*/s-relisted-link: \[Errno 13\] Permission denied: '):$kept:$status:$(contains "$out" '"job_id": 101, .*"report": null, "unknown": "the artifact bun-test-reports-101 has not been unpacked"'):$(grep -c '"status"' <<<"$out" || true)" "1:true:{'id': 92, 'refusal': 'has not been unpacked'}:1:true:0")"
fi

echo "case: an expired artifact name the live read cannot look up, which the inventory lacks, is recorded expired, and an offline read names it"
# A store of mode 0311 lets the reader write it, not list it. The run lists job 101's artifact, whose
# copy the store holds, and, as expired, a bazel-bep artifact whose name of 310 bytes is longer than
# the filesystem allows and which the store's artifacts.json does not name. Its lookup fails with
# ENAMETOOLONG, so its record refuses it as an expired artifact the store does not hold, as for any
# such listed name, and the offline read after the store can be listed again names that leg as
# expired and exits 1. Root lists the store anyway, so the case needs an unprivileged user, as CI's
# runner is.
if [ "$(id -u)" = 0 ]; then
  check "runs as an unprivileged user, which this case needs" false
else
  expired_leg="bazel-bep-$(printf 'b%.0s' $(seq 300))"
  answer "actions/runs/37" '{"id": 37, "run_attempt": 1}'
  answer "actions/runs/37/attempts/1/jobs?per_page=30" "{\"jobs\": [$(job 101 'pkg / pkg' 2026-11-27T10:00:00Z yes)]}"
  answer "actions/runs/37/artifacts?per_page=100" "{\"artifacts\": [{\"id\": 93, \"name\": \"bun-test-reports-101\", \"expired\": false, \"size_in_bytes\": 4096}, {\"id\": 94, \"name\": \"$expired_leg\", \"expired\": true, \"size_in_bytes\": 4096}]}"
  unlisted_expired_store="$work/s-unlisted-expired-name"
  store "$unlisted_expired_store" "$work/t-ok"
  printf '%s' '{"bun-test-reports-101": {"id": 93, "refusal": null}}' > "$unlisted_expired_store/artifacts.json"
  chmod 0311 "$unlisted_expired_store"
  read_run_of 37 --store "$unlisted_expired_store"
  chmod 755 "$unlisted_expired_store"
  live_status=$status
  read_store "$unlisted_expired_store"
  check "an expired name of 310 bytes the live read of a store of mode 0311 cannot look up: the live read exits 1, and the offline read after it names the leg as expired, prints job 101's row and exits 1" \
    "$(is "$live_status:$status:$(contains "$out" '^{"run": null, "unknown": "the artifact bazel-bep-b\{300\} is expired, so the bun_test targets its leg ran are unknown"}$'):$(grep -c '"job_id": 101, .*"status": "pass"' <<<"$out" || true)" 1:1:true:1)"
fi

echo "case: a copy the first read to record it could not reach is recorded pending, and refused once its artifact expires"
# A store with no artifacts.json, as an older reader kept it, holds job 101's good copy as a symbolic
# link to a copy under a directory of mode 000. The first live read cannot look the copy up, and
# decides nothing from that lookup: it records the artifact as pending. Once the copy can be reached,
# a later live read whose run lists that artifact as expired refuses it as expired on its job's line
# and exits 1, though the copy is whole: the exception to cached files staying usable after their
# artifact expires. Root reaches the copy anyway, so the case needs an unprivileged user, as CI's
# runner is.
if [ "$(id -u)" = 0 ]; then
  check "runs as an unprivileged user, which this case needs" false
else
  answer "actions/runs/38" '{"id": 38, "run_attempt": 1}'
  answer "actions/runs/38/attempts/1/jobs?per_page=30" "{\"jobs\": [$(job 101 'pkg / pkg' 2026-11-27T10:00:00Z yes)]}"
  answer "actions/runs/38/artifacts?per_page=100" '{"artifacts": [{"id": 95, "name": "bun-test-reports-101", "expired": false, "size_in_bytes": 4096}]}'
  answer "actions/runs/39" '{"id": 39, "run_attempt": 1}'
  answer "actions/runs/39/attempts/1/jobs?per_page=30" "{\"jobs\": [$(job 101 'pkg / pkg' 2026-11-27T10:00:00Z yes)]}"
  answer "actions/runs/39/artifacts?per_page=100" '{"artifacts": [{"id": 95, "name": "bun-test-reports-101", "expired": true, "size_in_bytes": 4096}]}'
  unreached_store="$work/s-unreached-legacy"
  store "$unreached_store" "$work/t-ok"
  mkdir -p "$work/unreached-copy"
  mv "$unreached_store/bun-test-reports-101" "$work/unreached-copy/leg"
  ln -s "$work/unreached-copy/leg" "$unreached_store/bun-test-reports-101"
  chmod 000 "$work/unreached-copy"
  read_run_of 38 --store "$unreached_store"
  chmod 755 "$work/unreached-copy"
  first_status=$status first_out=$out
  kept=$("$python" -c 'import json, sys; print(json.load(open(sys.argv[1])).get("bun-test-reports-101"))' "$unreached_store/artifacts.json")
  read_run_of 39 --store "$unreached_store"
  check "a copy in a store with no artifacts.json that the first live read cannot reach: that read exits 1 naming the lookup and records it pending, and a later live read whose run lists it as expired refuses it as expired on its job's line, prints no row and exits 1" \
    "$(is "$first_status:$(contains "$first_out" '"job_id": 101, .*"report": null, "unknown": "the artifact bun-test-reports-101 cannot be looked up in the store .*/s-unreached-legacy: \[Errno 13\] Permission denied: '):$kept:$status:$(contains "$out" '"job_id": 101, .*"report": null, "unknown": "the artifact bun-test-reports-101 is expired; its upload step concluded success"'):$(grep -c '"status"' <<<"$out" || true):$(contains "$out" Traceback)" "1:true:{'id': 95, 'refusal': 'has not been unpacked'}:1:true:0:false")"
fi

echo "case: a stale .partial whose entries vanish as the reader removes it is removed whole on every Python, and no stale file is read"
# A .partial directory a download cut short left holds three stale runs. Another reader removes
# entries of it while this one does: an observer around the reader's CLI, on each unlink the removal
# makes that has a file beside it, until it has done so three times, first unlinks one such file and
# writes its name to a marker file. Python 3.12's rmtree stops at each vanished entry and 3.13's goes
# on; the reader passes over each either way, so the new download holds no stale run, on every
# Python.
zipped "$work/t-ok/bun-test-reports" "$(answer_file actions/artifacts/54/zip)"
answer "actions/runs/23" '{"id": 23, "run_attempt": 1}'
answer "actions/runs/23/attempts/1/jobs?per_page=30" "{\"jobs\": [$(job 101 'pkg / pkg' 2026-11-27T10:00:00Z yes)]}"
answer "actions/runs/23/artifacts?per_page=100" '{"artifacts": [{"id": 54, "name": "bun-test-reports-101", "expired": false, "size_in_bytes": 4096}]}'
vanished_partial_store="$work/s-vanished-partial"
mkdir -p "$vanished_partial_store/bun-test-reports-101.partial/packages"
for run in stale-a stale-b stale-c; do
  cp -r "$work/t-ok/bun-test-reports/packages/ok" "$vanished_partial_store/bun-test-reports-101.partial/packages/$run"
done
cat > "$work/vanish-during-removal.py" <<'EOF'
# shutil reads at import whether os.unlink takes dir_fd, and walks with file descriptors only if it
# does: it is imported here, before the patch, so rmtree keeps the walk the reader's removal has.
import os, runpy, shutil, stat, sys

marker = sys.argv[1]
unlink = os.unlink
vanished = []


def vanish_a_sibling(path, *, dir_fd=None):
    if len(vanished) < 3 and dir_fd is not None:
        siblings = [name for name in sorted(os.listdir(dir_fd))
                    if name != path and not stat.S_ISDIR(os.stat(name, dir_fd=dir_fd, follow_symlinks=False).st_mode)]
        if siblings:
            unlink(siblings[0], dir_fd=dir_fd)
            vanished.append(siblings[0])
            with open(marker, "w") as file:
                file.write("".join(f"{name}\n" for name in vanished))
    return unlink(path, dir_fd=dir_fd)


os.unlink = vanish_a_sibling
sys.argv = sys.argv[2:]
runpy.run_path(sys.argv[0], run_name="__main__")
EOF
set +e
out=$(PATH="$work/bin:$PATH" GH_ANSWERS="$work/answers" "$python" -B "$work/vanish-during-removal.py" "$work/vanished.txt" \
  "$reader" 23 --repo acme/repo --store "$vanished_partial_store" 2>&1)
status=$?
set -e
check "a stale .partial three of whose files vanish one at a time as it is removed: exits 0 with the download's one run, no stale run, no traceback, and no .partial left" \
  "$(is "$status:$(unknowns):$(grep -c '"status"' <<<"$out" || true):$(contains "$out" stale-):$(contains "$out" Traceback):$([ -e "$vanished_partial_store/bun-test-reports-101.partial" ] && echo kept || echo removed):$([ -f "$work/vanished.txt" ] && wc -l < "$work/vanished.txt" || echo none)" 0:0:1:false:false:removed:3)"

echo "case: a stale .partial that is a symbolic link is removed as a link, never what it names"
# A .partial a download cut short left can be a symbolic link to a directory outside the store. The
# reader removes the link itself, as it removes a file, and downloads the artifact; the directory
# the link named keeps every file.
zipped "$work/t-ok/bun-test-reports" "$(answer_file actions/artifacts/55/zip)"
answer "actions/runs/24" '{"id": 24, "run_attempt": 1}'
answer "actions/runs/24/attempts/1/jobs?per_page=30" "{\"jobs\": [$(job 101 'pkg / pkg' 2026-11-27T10:00:00Z yes)]}"
answer "actions/runs/24/artifacts?per_page=100" '{"artifacts": [{"id": 55, "name": "bun-test-reports-101", "expired": false, "size_in_bytes": 4096}]}'
linked_partial_store="$work/s-linked-partial"
mkdir -p "$linked_partial_store" "$work/partial-target/packages"
cp -r "$work/t-ok/bun-test-reports/packages/ok" "$work/partial-target/packages/stale"
ln -s "$work/partial-target" "$linked_partial_store/bun-test-reports-101.partial"
target_before=$(manifest "$work/partial-target")
read_run_of 24 --store "$linked_partial_store"
check "a .partial that is a link to a directory: exits 0 with the download's one run, no traceback, the link removed and the directory it named whole" \
  "$(is "$status:$(unknowns):$(grep -c '"status"' <<<"$out" || true):$(contains "$out" stale):$(contains "$out" Traceback):$([ -L "$linked_partial_store/bun-test-reports-101.partial" ] && echo kept || echo removed):$(is "$(manifest "$work/partial-target")" "$target_before")" 0:0:1:false:false:removed:true)"

echo "case: a live read replaces an artifact of a name 240 bytes long whose id changed"
# The artifact's .partial directory is 8 bytes longer than its name, so a name of 240 bytes leaves
# room for it: the read moves the old copy there, removes it, and downloads the new copy.
long_id=$(printf '1%0222d' 0)
zipped "$work/t-ok/bun-test-reports" "$(answer_file actions/artifacts/62/zip)"
answer "actions/runs/30" '{"id": 30, "run_attempt": 1}'
answer "actions/runs/30/attempts/1/jobs?per_page=30" "{\"jobs\": [$(job "$long_id" 'long / long' 2026-11-27T10:00:00Z yes)]}"
answer "actions/runs/30/artifacts?per_page=100" "{\"artifacts\": [{\"id\": 62, \"name\": \"bun-test-reports-$long_id\", \"expired\": false, \"size_in_bytes\": 4096}]}"
long_replace_store="$work/s-long-replace"
mkdir -p "$long_replace_store"
cp -r "$work/t-outcomes/bun-test-reports" "$long_replace_store/bun-test-reports-$long_id"
printf '{"bun-test-reports-%s": {"id": 61, "refusal": null}}' "$long_id" > "$long_replace_store/artifacts.json"
read_run_of 30 --store "$long_replace_store"
check "an artifact name of 240 bytes whose id changed: exits 0 with the new copy's one row, no traceback, and no .partial left" \
  "$(is "$status:$(unknowns):$(grep -c '"status"' <<<"$out" || true):$(contains "$out" Traceback):$([ -e "$long_replace_store/bun-test-reports-$long_id.partial" ] && echo kept || echo removed)" 0:0:1:false:removed)"

echo "case: an artifact name 250 bytes long, whose .partial directory the filesystem refuses, is refused with nothing named as remaining"
# A name of 250 bytes leaves no room for its .partial directory, 8 bytes longer: its removal fails
# with ENAMETOOLONG. The read decides nothing from a lookup that failed: it refuses the artifact
# rather than unpack into a slot it could not clear. Its lookup of what remains finds nothing, so
# the refusal names nothing as remaining, and the store keeps only what the read records.
longer_id=$(printf '1%0232d' 0)
zipped "$work/t-ok/bun-test-reports" "$(answer_file actions/artifacts/63/zip)"
answer "actions/runs/31" '{"id": 31, "run_attempt": 1}'
answer "actions/runs/31/attempts/1/jobs?per_page=30" "{\"jobs\": [$(job "$longer_id" 'long / long' 2026-11-27T10:00:00Z yes)]}"
answer "actions/runs/31/artifacts?per_page=100" "{\"artifacts\": [{\"id\": 63, \"name\": \"bun-test-reports-$longer_id\", \"expired\": false, \"size_in_bytes\": 4096}]}"
mkdir -p "$work/s-long-partial"
read_run_of 31 --store "$work/s-long-partial"
check "an artifact name of 250 bytes: exits 1, refusing the artifact on its job's line with the error and nothing remaining, with no traceback, and the store holds only what the read records" \
  "$(is "$status:$(contains "$out" '"report": null, "unknown": "the artifact bun-test-reports-10\{232\} could not be unpacked: its \.partial directory .*/bun-test-reports-10\{232\}\.partial cannot be removed: \[Errno 36\] File name too long: .*; nothing remains of it"'):$(contains "$out" 'what remains of it'):$(contains "$out" Traceback):$(manifest "$work/s-long-partial" artifacts.json jobs.json)" '1:true:false:false:dir .')"

# with_temp_dir <dir> <reader argument>...: the reader on a run, gh the stand-in, with Python's
# temporary directory set to <dir> for this read alone by an observer around the reader's CLI.
with_temp_dir() {
  local dir=$1
  shift
  set +e
  out=$(PATH="$work/bin:$PATH" GH_ANSWERS="$work/answers" "$python" -B -c '
import runpy, sys, tempfile

tempfile.tempdir = sys.argv[1]
sys.argv = sys.argv[2:]
runpy.run_path(sys.argv[0], run_name="__main__")
' "$dir" "$reader" "$@" 2>&1)
  status=$?
  set -e
}

echo "case: a temporary file or store the reader cannot make is named as that, not as a gh that could not start"
# The reader keeps gh's standard error in a temporary file, and without --store makes its store in
# Python's temporary directory. with_temp_dir sets that directory to one of mode 0555, where neither
# can be made. With --store, the artifact's refusal names the temporary file and the error, the
# store records it, and nothing else in the store changes. Without --store, the read ends on one run
# line that names the error, before it asks gh for anything of run 34. Root writes the directory
# anyway, so the case needs an unprivileged user, as CI's runner is.
if [ "$(id -u)" = 0 ]; then
  check "runs as an unprivileged user, which this case needs" false
else
  zipped "$work/t-ok/bun-test-reports" "$(answer_file actions/artifacts/56/zip)"
  answer "actions/runs/25" '{"id": 25, "run_attempt": 1}'
  answer "actions/runs/25/attempts/1/jobs?per_page=30" "{\"jobs\": [$(job 101 'pkg / pkg' 2026-11-27T10:00:00Z yes)]}"
  answer "actions/runs/25/artifacts?per_page=100" '{"artifacts": [{"id": 56, "name": "bun-test-reports-101", "expired": false, "size_in_bytes": 4096}]}'
  no_temp_store="$work/s-no-temp"
  mkdir -p "$no_temp_store" "$work/unwritable-temp"
  before=$(manifest "$no_temp_store" artifacts.json jobs.json)
  chmod 0555 "$work/unwritable-temp"
  with_temp_dir "$work/unwritable-temp" 25 --repo acme/repo --store "$no_temp_store"
  stored_status=$status stored_out=$out stored_recorded=$(recorded "$no_temp_store" bun-test-reports-101)
  with_temp_dir "$work/unwritable-temp" 34 --repo acme/repo
  chmod 755 "$work/unwritable-temp"
  check "a temporary directory of mode 0555: exits 1, naming the temporary file and the error on the job's line, not gh, with no traceback, and the store records that refusal" \
    "$(is "$stored_status:$(grep -c '"unknown"' <<<"$stored_out" || true):$(contains "$stored_out" '"job_id": 101, .*"report": null, "unknown": "the artifact bun-test-reports-101 could not be downloaded: the temporary file for gh.s errors cannot be made: \[Errno 13\] Permission denied: .*/unwritable-temp'):$(contains "$stored_out" 'gh could not start'):$(contains "$stored_out" Traceback):$stored_recorded" '1:1:true:false:false:bun-test-reports-101 True')"
  check "the store after the read is the store before it but for what the read records, file by file" \
    "$(is "$(manifest "$no_temp_store" artifacts.json jobs.json)" "$before")"
  check "a temporary directory of mode 0555 and no --store: exits 1 on one run line naming the error, with no row and no traceback, and makes nothing there" \
    "$(is "$status:$(unknowns):$(contains "$out" '^{"run": "34", "unknown": "this reader cannot make a store in a temporary directory: \[Errno 13\] Permission denied: .*/unwritable-temp'):$(grep -c '"status"' <<<"$out" || true):$(contains "$out" Traceback):$(find "$work/unwritable-temp" -mindepth 1 | wc -l)" 1:1:true:0:false:0)"
fi

echo "case: a job list that cannot be read, or a gh that cannot start, makes the whole run UNKNOWN"
rm -f "$(answer_file "actions/runs/7/attempts/2/jobs?per_page=30")"
read_run ""
check "a 502: exits 1, naming it, with no row" \
  "$(is "$status:$(contains "$out" '"run": "7", "unknown": "the run.s jobs or artifacts could not be read: gh: Server Error (HTTP 502)'):$(grep -c '"status"' <<<"$out" || true)" 1:true:0)"
set +e
out=$(PATH="$work/empty" "$python" "$reader" 7 --repo acme/repo 2>&1)
status=$?
set -e
check "no gh on PATH: exits 1 with the run line, and no traceback" \
  "$(is "$status:$(contains "$out" '"run": "7", "unknown": "the run.s jobs or artifacts could not be read: gh could not start: '):$(contains "$out" Traceback)" 1:true:false)"

# The cases below read runs 9 to 13 through the gh stand-in, into stores of their own: which members
# of an archive the reader unpacks and the bounds it holds them to, and which refused, missing or
# cached artifacts the store's inventory keeps UNKNOWN or usable.
bz_jobs='{"jobs": [{"id": 301, "name": "bz / bz", "conclusion": "failure", "started_at": "2026-11-27T10:00:00Z", "completed_at": "2026-11-27T10:10:00Z", "steps": [{"name": "Run the reached bz targets with Bazel", "conclusion": "failure"}]}]}'
answer "actions/runs/9" '{"id": 9, "run_attempt": 1}'
answer "actions/runs/9/attempts/1/jobs?per_page=30" "$bz_jobs"
archive_source="$work/archive-source"
archive_zip="$(answer_file actions/artifacts/20/zip)"
# A Go target's testlogs, which no read unpacks: a test.log of 65 MiB, above the bound, and a test.xml
# that is no bun report. Built once; archive_with_go_log adds a leg's files to a copy of it.
go_log_zip="$work/go-log.zip"
"$python" - "$go_log_zip" <<'EOF'
import sys, zipfile
with zipfile.ZipFile(sys.argv[1], "w", zipfile.ZIP_DEFLATED) as z:
    with z.open("testlogs/packages/go/go_test/test.log", "w") as log:
        for _ in range(65):
            log.write(b"x" * (1024 * 1024))
    z.writestr("testlogs/packages/go/go_test/test.xml", "<not-a-bun-report/>")
EOF
archive_with_go_log() { # archive_with_go_log <dir> <zip>: the Go target's testlogs and, as zipped adds them, <dir>'s files
  cp "$go_log_zip" "$2"
  zipped "$1" "$2" a
}
padded_zip() { # padded_zip <dir> <zip> <member name>...: zipped, deflated, each member of those names padded to 32 MiB
  "$python" - "$@" <<'EOF'
import sys, zipfile
from pathlib import Path
source, archive, names = Path(sys.argv[1]), sys.argv[2], sys.argv[3:]
with zipfile.ZipFile(archive, "w", zipfile.ZIP_DEFLATED) as z:
    for path in sorted(source.rglob("*")):
        if not path.is_file():
            continue
        with z.open(path.relative_to(source).as_posix(), "w") as member:
            data = path.read_bytes()
            member.write(data)
            if path.name in names:
                remaining = 32 * 1024 * 1024 - len(data)
                while remaining:
                    chunk = min(remaining, 1024 * 1024)
                    member.write(b" " * chunk)
                    remaining -= chunk
EOF
}
archive_refusal() { # archive_refusal <reason> <artifact id>: the shared failed-artifact fixture
  case "$1" in
    download) rm -f "$(answer_file "actions/artifacts/$2/zip")"; expired=false; listed=4096; reason='could not be downloaded: gh: Server Error' ;;
    unpack) printf 'not a zip' > "$(answer_file "actions/artifacts/$2/zip")"; expired=false; listed=4096; reason='could not be unpacked: File is not a zip file' ;;
    expired) expired=true; listed=4096; reason='is expired' ;;
    listed) expired=false; listed=67108865; reason='is not downloaded: the run lists it at 67,108,865 bytes' ;;
  esac
}
# The leg most of the cases below download, a bun_test target beside a Go target; and run 10, which
# the cases of known legs read: a job of bz, and that leg as its artifact 22. Each case writes the
# artifact list it reads.
bazel_store "$archive_source/mixed" //scripts/bz:bun_test=PASSED //packages/go:go_test=PASSED
answer "actions/runs/10" '{"id": 10, "run_attempt": 1}'
answer "actions/runs/10/attempts/1/jobs?per_page=30" "$bz_jobs"
zipped "$archive_source/mixed/bazel-bep-bz-bz-1" "$(answer_file actions/artifacts/22/zip)"

echo "case: a bounded Go-only BEP reads without unpacking its oversized unrelated testlogs"
bazel_store "$archive_source/go" //packages/go:go_test=PASSED
archive_with_go_log "$archive_source/go/bazel-bep-bz-bz-1" "$archive_zip"
answer "actions/runs/9/artifacts?per_page=100" "{\"artifacts\": [{\"id\": 20, \"name\": \"bazel-bep-bz-bz-1\", \"expired\": false, \"size_in_bytes\": $(stat -c '%s' "$archive_zip")}]}"
read_run_of 9 --store "$work/s-archive-go" --root "$ws"
check "Go-only archive: exits 0 without extracting unrelated testlogs" \
  "$(is "$status:$(grep -c '^{' <<<"$out" || true):$([ ! -e "$work/s-archive-go/bazel-bep-bz-bz-1/testlogs" ] && echo absent || echo extracted)" 0:0:absent)"

echo "case: a mixed leg reads Bun's bounded report beside oversized Go logs"
archive_with_go_log "$archive_source/mixed/bazel-bep-bz-bz-1" "$archive_zip"
answer "actions/runs/9/artifacts?per_page=100" "{\"artifacts\": [{\"id\": 20, \"name\": \"bazel-bep-bz-bz-1\", \"expired\": false, \"size_in_bytes\": $(stat -c '%s' "$archive_zip")}]}"
read_run_of 9 --store "$work/s-archive-mixed" --root "$ws" --require-file scripts/bz/c.test.ts
check "mixed archive: reads Bun rows beside oversized Go logs" \
  "$(is "$status:$(unknowns):$(contains "$(row 'c passes')" '"file": "scripts/bz/c.test.ts".*"status": "pass"'):$([ ! -e "$work/s-archive-mixed/bazel-bep-bz-bz-1/testlogs/packages/go" ] && echo absent || echo extracted)" 0:0:true:absent)"

echo "case: discarding unrelated logs never hides a missing Bun report or missing BEP"
bazel_store "$archive_source/no-report" //scripts/bz:bun_test=PASSED //packages/go:go_test=PASSED
rm "$archive_source/no-report/bazel-bep-bz-bz-1/testlogs/scripts/bz/bun_test/test.xml"
archive_with_go_log "$archive_source/no-report/bazel-bep-bz-bz-1" "$archive_zip"
answer "actions/runs/9/artifacts?per_page=100" "{\"artifacts\": [{\"id\": 20, \"name\": \"bazel-bep-bz-bz-1\", \"expired\": false, \"size_in_bytes\": $(stat -c '%s' "$archive_zip")}]}"
read_run_of 9 --store "$work/s-archive-no-report" --root "$ws" --require-file scripts/bz/c.test.ts
check "selected report absent: exits 1 for the report and required file" \
  "$(is "$status:$(unknowns):$(contains "$out" 'clause 2: it has no report: the artifact holds no testlogs/scripts/bz/bun_test/test.xml'):$(contains "$out" 'required file scripts/bz/c.test.ts')" 1:2:true:true)"
rm "$archive_source/no-report/bazel-bep-bz-bz-1/bep.json"
archive_with_go_log "$archive_source/no-report/bazel-bep-bz-bz-1" "$archive_zip"
read_run_of 9 --store "$work/s-archive-no-bep" --root "$ws"
check "selected BEP absent: exits 1 naming the artifact" \
  "$(is "$status:$(contains "$out" 'the artifact bazel-bep-bz-bz-1 holds no bep.json')" 1:true)"

echo "case: a live read keeps an empty part's empty-part, so its leg gives no line, live or offline"
# The archive of a leg that ran no test holds empty-part alone. Beside an entry under a run
# directory, which holds no bep.json, empty-part stays packed, and the leg stays unknown.
mkdir -p "$archive_source/empty-part"
printf '%064x\n' 0 > "$archive_source/empty-part/empty-part"
zipped "$archive_source/empty-part" "$archive_zip"
answer "actions/runs/9/artifacts?per_page=100" "{\"artifacts\": [{\"id\": 20, \"name\": \"bazel-bep-bz-2\", \"expired\": false, \"size_in_bytes\": $(stat -c '%s' "$archive_zip")}]}"
read_run_of 9 --store "$work/s-archive-empty-part" --root "$ws"
check "empty-part alone: the live read keeps it, exits 0 and prints nothing (a reader that leaves it packed, or reads the root as a run, names the leg unknown)" \
  "$(is "$status:$(grep -c '^{' <<<"$out" || true):$([ -f "$work/s-archive-empty-part/bazel-bep-bz-2/empty-part" ] && echo kept || echo packed)" 0:0:kept)"
read_bazel "$work/s-archive-empty-part"
check "the offline read of that store: exits 0 and prints nothing (a store that kept no empty-part reads as a leg with no bep.json)" \
  "$(is "$status:$(grep -c '^{' <<<"$out" || true)" 0:0)"
mkdir -p "$archive_source/empty-part/ordinary/testlogs/packages/bz/bun_test"
printf 'log\n' > "$archive_source/empty-part/ordinary/testlogs/packages/bz/bun_test/test.log"
zipped "$archive_source/empty-part" "$archive_zip"
answer "actions/runs/9/artifacts?per_page=100" "{\"artifacts\": [{\"id\": 20, \"name\": \"bazel-bep-bz-2\", \"expired\": false, \"size_in_bytes\": $(stat -c '%s' "$archive_zip")}]}"
read_run_of 9 --store "$work/s-archive-empty-part-run" --root "$ws"
check "empty-part beside an entry under ordinary/: the live read leaves it packed and exits 1 naming the missing bep.json (a reader that unpacks it there reads a leg that ran as an empty part's)" \
  "$(is "$status:$(contains "$out" 'the artifact bazel-bep-bz-2 holds no bep.json'):$([ -e "$work/s-archive-empty-part-run/bazel-bep-bz-2/empty-part" ] && echo kept || echo packed)" 1:true:packed)"

echo "case: Bazel metadata and selected reports share the extraction bound"
metadata_zip="$(answer_file actions/artifacts/21/zip)"
"$python" - "$metadata_zip" <<'EOF'
import sys, zipfile
with zipfile.ZipFile(sys.argv[1], "w", zipfile.ZIP_DEFLATED) as z:
    with z.open("bep.json", "w") as bep:
        for _ in range(64):
            bep.write(b" " * (1024 * 1024))
        bep.write(b"\n")
EOF
answer "actions/runs/9/artifacts?per_page=100" '{"artifacts": [{"id": 21, "name": "bazel-bep-bz-bz-1", "expired": false, "size_in_bytes": 4096}]}'
read_run_of 9 --store "$work/s-archive-metadata-bound" --root "$ws"
check "oversized BEP: exits 1 before reading it" \
  "$(is "$status:$(contains "$out" 'its members unpack to 67,108,865 bytes, above the bound of 67,108,864 bytes'):$(contains "$out" Traceback)" 1:true:false)"
bazel_store "$archive_source/aggregate" //packages/bz:bun_test=FAILED //scripts/bz:bun_test=PASSED
padded_zip "$archive_source/aggregate/bazel-bep-bz-bz-1" "$archive_zip" test.xml
answer "actions/runs/9/artifacts?per_page=100" '{"artifacts": [{"id": 20, "name": "bazel-bep-bz-bz-1", "expired": false, "size_in_bytes": 4096}]}'
read_run_of 9 --store "$work/s-archive-aggregate-bound" --root "$ws"
check "selected files together exceed the bound: exits 1 without publishing reports" \
  "$(is "$status:$(contains "$out" 'its members unpack to .*above the bound of 67,108,864 bytes'):$(grep -c '"status"' <<<"$out" || true)" 1:true:0)"
read_bazel "$work/s-archive-aggregate-bound"
check "selected files refused by the bound: still UNKNOWN offline" \
  "$(is "$status:$(contains "$out" 'the artifact bazel-bep-bz-bz-1 is not unpacked: its members unpack to .*above the bound of 67,108,864 bytes')" 1:true)"

echo "case: unrelated Bazel members still count toward the zip member bound"
answer "actions/runs/9/artifacts?per_page=100" '{"artifacts": [{"id": 20, "name": "bazel-bep-bz-bz-1", "expired": false, "size_in_bytes": 4096}]}'
"$python" - "$archive_zip" <<'EOF'
import sys, zipfile
with zipfile.ZipFile(sys.argv[1], "w") as z:
    for number in range(10_001):
        z.writestr(f"testlogs/unrelated/{number}", b"")
EOF
read_run_of 9 --store "$work/s-archive-member-bound" --root "$ws"
check "Bazel member bound: exits 1 before selecting reader files" \
  "$(is "$status:$(contains "$out" 'it holds 10,001 members, above the bound of 10,000')" 1:true)"

echo "case: known failed legs stay UNKNOWN offline even when another leg has the required file"
for refusal in download unpack expired listed; do
  archive_refusal "$refusal" 23
  answer "actions/runs/10/artifacts?per_page=100" "{\"artifacts\": [{\"id\": 22, \"name\": \"bazel-bep-bz-bz-1\", \"expired\": false, \"size_in_bytes\": 4096}, {\"id\": 23, \"name\": \"bazel-bep-bz-bz-2\", \"expired\": $expired, \"size_in_bytes\": $listed}]}"
  refused_store="$work/s-archive-refused-$refusal"
  read_run_of 10 --store "$refused_store" --root "$ws" --require-file scripts/bz/c.test.ts
  check "known leg $refusal: live UNKNOWN despite another leg's required-file row" \
    "$(is "$status:$(unknowns):$(contains "$out" "the artifact bazel-bep-bz-bz-2 $reason"):$(contains "$(row 'c passes')" '"status": "pass"')" 1:1:true:true)"
  read_bazel "$refused_store" --require-file scripts/bz/c.test.ts
  check "known leg $refusal: offline preserves its refusal despite another leg's row" \
    "$(is "$status:$(unknowns):$(contains "$out" "the artifact bazel-bep-bz-bz-2 $reason"):$(contains "$(row 'c passes')" '"status": "pass"')" 1:1:true:true)"
done

echo "case: a known successful leg that disappears or leaves only a partial directory is UNKNOWN offline"
zipped "$archive_source/mixed/bazel-bep-bz-bz-1" "$(answer_file actions/artifacts/23/zip)"
answer "actions/runs/10/artifacts?per_page=100" '{"artifacts": [{"id": 22, "name": "bazel-bep-bz-bz-1", "expired": false, "size_in_bytes": 4096}, {"id": 23, "name": "bazel-bep-bz-bz-2", "expired": false, "size_in_bytes": 4096}]}'
read_run_of 10 --store "$work/s-archive-disappeared" --root "$ws"
seed_status=$status
mv "$work/s-archive-disappeared/bazel-bep-bz-bz-2" "$work/s-archive-disappeared/bazel-bep-bz-bz-2.partial"
read_bazel "$work/s-archive-disappeared" --require-file scripts/bz/c.test.ts
check "known leg missing offline: partial reports do not replace its missing evidence" \
  "$(is "$seed_status:$status:$(unknowns):$(contains "$out" 'the artifact bazel-bep-bz-bz-2 is missing from the store'):$(grep -c '"name": "c passes"' <<<"$out")" 0:1:1:true:1)"

echo "case: an unsuccessful replacement cannot reuse a formerly successful artifact"
zipped "$archive_source/mixed/bazel-bep-bz-bz-1" "$(answer_file actions/artifacts/23/zip)"
for refusal in download unpack expired listed; do
  replacement_store="$work/s-archive-replacement-$refusal"
  answer "actions/runs/10/artifacts?per_page=100" '{"artifacts": [{"id": 22, "name": "bazel-bep-bz-bz-1", "expired": false, "size_in_bytes": 4096}, {"id": 23, "name": "bazel-bep-bz-bz-2", "expired": false, "size_in_bytes": 4096}]}'
  read_run_of 10 --store "$replacement_store" --root "$ws"
  seed_status=$status
  archive_refusal "$refusal" 24
  answer "actions/runs/10/artifacts?per_page=100" "{\"artifacts\": [{\"id\": 22, \"name\": \"bazel-bep-bz-bz-1\", \"expired\": false, \"size_in_bytes\": 4096}, {\"id\": 24, \"name\": \"bazel-bep-bz-bz-2\", \"expired\": $expired, \"size_in_bytes\": $listed}]}"
  read_run_of 10 --store "$replacement_store" --root "$ws" --require-file scripts/bz/c.test.ts
  check "replacement $refusal: live refuses the new artifact instead of reading old rows" \
    "$(is "$seed_status:$status:$(unknowns):$(contains "$out" "the artifact bazel-bep-bz-bz-2 $reason"):$(grep -c '"name": "c passes"' <<<"$out")" 0:1:1:true:1)"
  # Stale files may survive a refusal or be restored by a user; they are still not evidence.
  mkdir -p "$replacement_store/bazel-bep-bz-bz-2"
  cp -r "$replacement_store/bazel-bep-bz-bz-1/." "$replacement_store/bazel-bep-bz-bz-2/"
  read_bazel "$replacement_store" --require-file scripts/bz/c.test.ts
  check "replacement $refusal: offline refusal wins over stale complete reports" \
    "$(is "$status:$(unknowns):$(contains "$out" "the artifact bazel-bep-bz-bz-2 $reason"):$(grep -c '"name": "c passes"' <<<"$out")" 1:1:true:1)"
done

echo "case: wrapper artifact download failures also remain UNKNOWN offline"
answer "actions/runs/11" '{"id": 11, "run_attempt": 1}'
answer "actions/runs/11/attempts/1/jobs?per_page=30" "{\"jobs\": [$(job 101 'pkg / pkg' 2026-11-27T10:00:00Z yes)]}"
answer "actions/runs/11/artifacts?per_page=100" '{"artifacts": [{"id": 25, "name": "bun-test-reports-101", "expired": false, "size_in_bytes": 4096}]}'
read_run_of 11 --store "$work/s-archive-wrapper-refusal"
read_store "$work/s-archive-wrapper-refusal"
check "wrapper refusal offline: keeps the failed download reason for its job" \
  "$(is "$status:$(contains "$out" '"job_id": 101, .*the artifact bun-test-reports-101 could not be downloaded: gh: Server Error'):$(contains "$out" Traceback)" 1:true:false)"

echo "case: the downloaded bytes are bounded even when the listed compressed size is wrong"
"$python" - "$(answer_file actions/artifacts/26/zip)" <<'EOF'
import sys
with open(sys.argv[1], "wb") as archive:
    archive.truncate(64 * 1024 * 1024 + 1)
EOF
answer "actions/runs/9/artifacts?per_page=100" '{"artifacts": [{"id": 26, "name": "bazel-bep-bz-bz-1", "expired": false, "size_in_bytes": 4096}]}'
read_run_of 9 --store "$work/s-archive-download-bound" --root "$ws"
check "compressed download bound: exits 1 when the bytes exceed the listed size and bound" \
  "$(is "$status:$(contains "$out" 'its download holds more than the bound of 67,108,864 bytes'):$(contains "$out" Traceback)" 1:true:false)"

echo "case: successful legacy and tracked caches outlive remote expiry and omission"
answer "actions/runs/12" '{"id": 12, "run_attempt": 1}'
answer "actions/runs/12/attempts/1/jobs?per_page=30" "{\"jobs\": [$(job 101 'pkg / pkg' 2026-11-27T10:00:00Z yes), {\"id\": 301, \"name\": \"bz / bz\", \"conclusion\": \"success\", \"started_at\": \"2026-11-27T10:00:00Z\", \"completed_at\": \"2026-11-27T10:10:00Z\", \"steps\": []}]}"
for cache in legacy tracked; do
  for remote in expired omitted; do
    retained_store="$work/s-archive-retained-$cache-$remote"
    if [ "$cache" = legacy ]; then
      mkdir -p "$retained_store"
      cp -r "$archive_source/mixed/bazel-bep-bz-bz-1" "$retained_store/"
      cp -r "$work/t-ok/bun-test-reports" "$retained_store/bun-test-reports-101"
    else
      zipped "$work/t-ok/bun-test-reports" "$(answer_file actions/artifacts/27/zip)"
      zipped "$archive_source/mixed/bazel-bep-bz-bz-1" "$(answer_file actions/artifacts/28/zip)"
      answer "actions/runs/12/artifacts?per_page=100" '{"artifacts": [{"id": 27, "name": "bun-test-reports-101", "expired": false, "size_in_bytes": 4096}, {"id": 28, "name": "bazel-bep-bz-bz-1", "expired": false, "size_in_bytes": 4096}]}'
      read_run_of 12 --store "$retained_store" --root "$ws" --require-file scripts/bz/c.test.ts --require-file packages/ok/src/ok.test.ts
      check "tracked $remote: seed both successful cached artifacts" \
        "$(is "$status:$(unknowns):$(contains "$(row passes)" '"status": "pass"'):$(contains "$(row 'c passes')" '"status": "pass"')" 0:0:true:true)"
    fi
    rm -f "$(answer_file actions/artifacts/27/zip)" "$(answer_file actions/artifacts/28/zip)"
    if [ "$remote" = expired ]; then
      answer "actions/runs/12/artifacts?per_page=100" '{"artifacts": [{"id": 27, "name": "bun-test-reports-101", "expired": true, "size_in_bytes": 4096}, {"id": 28, "name": "bazel-bep-bz-bz-1", "expired": true, "size_in_bytes": 4096}]}'
    else
      answer "actions/runs/12/artifacts?per_page=100" '{"artifacts": []}'
    fi
    read_run_of 12 --store "$retained_store" --root "$ws" --require-file scripts/bz/c.test.ts --require-file packages/ok/src/ok.test.ts
    check "$cache $remote: cached wrapper and Bazel rows remain usable live" \
      "$(is "$status:$(unknowns):$(contains "$(row passes)" '"status": "pass"'):$(contains "$(row 'c passes')" '"status": "pass"')" 0:0:true:true)"
    read_bazel "$retained_store" --require-file scripts/bz/c.test.ts --require-file packages/ok/src/ok.test.ts
    check "$cache $remote: cached wrapper and Bazel rows remain usable offline" \
      "$(is "$status:$(unknowns):$(contains "$(row passes)" '"status": "pass"'):$(contains "$(row 'c passes')" '"status": "pass"')" 0:0:true:true)"
    if [ "$remote" = omitted ]; then
      if [ "$cache" = legacy ]; then
        answer "actions/runs/12/artifacts?per_page=100" '{"artifacts": [{"id": 27, "name": "bun-test-reports-101", "expired": true, "size_in_bytes": 4096}, {"id": 28, "name": "bazel-bep-bz-bz-1", "expired": true, "size_in_bytes": 4096}]}'
        read_run_of 12 --store "$retained_store" --root "$ws" --require-file scripts/bz/c.test.ts --require-file packages/ok/src/ok.test.ts
        check "legacy omission: a saved unknown id remains a usable cache when listed again" \
          "$(is "$status:$(unknowns):$(contains "$(row passes)" '"status": "pass"'):$(contains "$(row 'c passes')" '"status": "pass"')" 0:0:true:true)"
      fi
      answer "actions/runs/12/artifacts?per_page=100" '{"artifacts": [{"id": 29, "name": "bun-test-reports-101", "expired": true, "size_in_bytes": 4096}, {"id": 30, "name": "bazel-bep-bz-bz-1", "expired": true, "size_in_bytes": 4096}]}'
      read_run_of 12 --store "$retained_store" --root "$ws"
      check "$cache omission: a later changed id cannot reuse retained files" \
        "$(is "$status:$(unknowns):$(contains "$out" 'the artifact bun-test-reports-101 is expired'):$(contains "$out" 'the artifact bazel-bep-bz-bz-1 is expired'):$(grep -c '"status"' <<<"$out" || true)" 1:2:true:true:0)"
    fi
  done
done

echo "case: a remote expiry or omission never clears a prior refusal to reuse stale files"
# It reads again the store the case above left for an expired replacement: its inventory refuses
# bazel-bep-bz-bz-2, and it holds that leg's stale complete reports.
for remote in expired omitted; do
  if [ "$remote" = expired ]; then
    answer "actions/runs/10/artifacts?per_page=100" '{"artifacts": [{"id": 22, "name": "bazel-bep-bz-bz-1", "expired": false, "size_in_bytes": 4096}, {"id": 24, "name": "bazel-bep-bz-bz-2", "expired": true, "size_in_bytes": 4096}]}'
    reason='is expired'
  else
    answer "actions/runs/10/artifacts?per_page=100" '{"artifacts": [{"id": 22, "name": "bazel-bep-bz-bz-1", "expired": false, "size_in_bytes": 4096}]}'
    reason='is missing (the run lists no such artifact)'
  fi
  read_run_of 10 --store "$work/s-archive-replacement-expired" --root "$ws" --require-file scripts/bz/c.test.ts
  check "prior refusal $remote: live does not reuse stale complete reports" \
    "$(is "$status:$(unknowns):$(contains "$out" "the artifact bazel-bep-bz-bz-2 $reason"):$(grep -c '"name": "c passes"' <<<"$out")" 1:1:true:1)"
  read_bazel "$work/s-archive-replacement-expired" --require-file scripts/bz/c.test.ts
  check "prior refusal $remote: offline does not reuse stale complete reports" \
    "$(is "$status:$(unknowns):$(contains "$out" "the artifact bazel-bep-bz-bz-2 $reason"):$(grep -c '"name": "c passes"' <<<"$out")" 1:1:true:1)"
done

echo "case: selective extraction preserves the report reader's pattern sidecar"
bazel_store "$archive_source/pattern" //packages/bz:bun_test=FAILED
printf '%s' 'not selected' > "$archive_source/pattern/$bz_xml.t"
zipped "$archive_source/pattern/bazel-bep-bz-bz-1" "$archive_zip"
answer "actions/runs/9/artifacts?per_page=100" '{"artifacts": [{"id": 20, "name": "bazel-bep-bz-bz-1", "expired": false, "size_in_bytes": 4096}]}'
read_run_of 9 --store "$work/s-archive-pattern" --root "$ws"
check "selected pattern sidecar: preserves unselected and todo classifications live" \
  "$(is "$status:$(unknowns):$(contains "$(row 'outer > is skipped')" '"status": "unselected"'):$(contains "$(row 'is to do')" '"status": "todo"')" 0:0:true:true)"
read_bazel "$work/s-archive-pattern"
check "selected pattern sidecar: preserves unselected and todo classifications offline" \
  "$(is "$status:$(unknowns):$(contains "$(row 'outer > is skipped')" '"status": "unselected"'):$(contains "$(row 'is to do')" '"status": "todo"')" 0:0:true:true)"
padded_zip "$archive_source/pattern/bazel-bep-bz-bz-1" "$archive_zip" test.xml test.xml.t
read_run_of 9 --store "$work/s-archive-pattern-bound" --root "$ws"
check "pattern sidecar and report share the bound: refuses before publishing rows" \
  "$(is "$status:$(contains "$out" 'its members unpack to .*above the bound of 67,108,864 bytes'):$(grep -c '"status"' <<<"$out" || true)" 1:true:0)"
read_bazel "$work/s-archive-pattern-bound"
check "pattern sidecar bound refusal: remains UNKNOWN offline" \
  "$(is "$status:$(contains "$out" 'its members unpack to .*above the bound of 67,108,864 bytes'):$(grep -c '"status"' <<<"$out" || true)" 1:true:0)"

echo "case: selective extraction does not depend on --root, so a store kept under one root reads under another"
# The live read's root gives bun_test_x_test to a harness_test, so that read leaves the target out;
# the offline read's root gives the name to a bun_test call, so it reads the target's report, which
# the live read extracted all the same.
mkdir -p "$work/root-bun-x/packages/bz"
printf 'bun_test(name = "bun_test_x_test")\n' > "$work/root-bun-x/packages/bz/BUILD.bazel"
bazel_store "$archive_source/root" //packages/bz:bun_test_x_test=FAILED
mkdir -p "$archive_source/root/bazel-bep-bz-bz-1/testlogs/packages/bz/bun_test_x_test"
cp "$testlogs/packages/bz/bun_test/test.xml" "$archive_source/root/bazel-bep-bz-bz-1/testlogs/packages/bz/bun_test_x_test/"
zipped "$archive_source/root/bazel-bep-bz-bz-1" "$archive_zip"
answer "actions/runs/9/artifacts?per_page=100" '{"artifacts": [{"id": 20, "name": "bazel-bep-bz-bz-1", "expired": false, "size_in_bytes": 4096}]}'
read_run_of 9 --store "$work/s-archive-root" --root "$ws"
check "live, under a root that gives the name to a harness_test: exits 0, printing nothing of the target" \
  "$(is "$status:$(grep -c '^{' <<<"$out" || true)" 0:0)"
read_bazel "$work/s-archive-root" --root "$work/root-bun-x"
check "offline, under a root that gives the name to a bun_test call: reads its report, with no unknown line" \
  "$(is "$status:$(unknowns):$(contains "$out" 'holds no'):$(row 'outer > inner > passes')" '0:0:false:{"attempt": 1, "file": "packages/bz/src/a.test.ts", "job_id": 301, "line": 4, "report": "bazel-bep-bz-bz-1 //packages/bz:bun_test_x_test", "status": "pass"}')"

echo "case: a first live read stopped right after it writes the job list leaves its known leg UNKNOWN offline"
# The reader's own CLI under an observer that ends the process with no cleanup (os._exit, as a kill
# would) the moment its write of the store's jobs.json returns, before any download: the store
# holds only what the read had published by then.
cat > "$work/stop-after-jobs.py" <<'EOF'
import os, pathlib, runpy, sys

jobs_path = pathlib.Path(sys.argv[sys.argv.index("--store") + 1]) / "jobs.json"
write_text = pathlib.Path.write_text


def stop_after_jobs(path, *args, **kwargs):
    written = write_text(path, *args, **kwargs)
    if path == jobs_path:
        os._exit(75)
    return written


pathlib.Path.write_text = stop_after_jobs
sys.argv = sys.argv[1:]
runpy.run_path(sys.argv[0], run_name="__main__")
EOF
answer "actions/runs/13" '{"id": 13, "run_attempt": 1}'
answer "actions/runs/13/attempts/1/jobs?per_page=30" '{"jobs": []}'
answer "actions/runs/13/artifacts?per_page=100" '{"artifacts": [{"id": 31, "name": "bazel-bep-pkg-unit-1", "expired": false, "size_in_bytes": 4096}]}'
set +e
PATH="$work/bin:$PATH" GH_ANSWERS="$work/answers" "$python" -B "$work/stop-after-jobs.py" "$reader" 13 \
  --repo acme/repo --store "$work/s-stopped-first-read" --root "$ws"
stopped_status=$?
set -e
read_bazel "$work/s-stopped-first-read"
check "first read stopped after its job list: offline keeps its known leg UNKNOWN, not an empty exit 0" \
  "$(is "$stopped_status:$status:$(unknowns):$(contains "$out" '^{"run": null, "unknown": "the artifact bazel-bep-pkg-unit-1 has not been unpacked, so the bun_test targets its leg ran are unknown"}$')" 75:1:1:true)"

summary "bun_test_record.py, bun_test_run.py and bun_test_reports.py"
