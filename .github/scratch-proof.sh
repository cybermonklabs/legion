#!/usr/bin/env bash
# SCRATCH (INFRA-8065, PR #9800; not for merge): one job of the scratch proof (.github/workflows/ci.yaml).
#   scratch-proof.sh baseline|populate|reuse|changed|planted
# The targets are scratch-targets.txt and the external control scratch-control.txt, beside this
# script. Prints one TESTRESULT line per test from the BEP, keeps each target's test.log and its case
# list (<log>.census, "<outcome> <case>") in $RUNNER_TEMP/out, and exits 1 when the job's
# expectation does not hold.
set -uo pipefail
mode=$1
here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
out=$RUNNER_TEMP/out
mkdir -p "$out"
mapfile -t TARGETS < <(grep -v '^#' "$here/scratch-targets.txt" | awk 'NF')
CONTROL=$(grep -v '^#' "$here/scratch-control.txt" | awk 'NF' | head -n 1)
failed=0
fail() { echo "EXPECTATION FAILED: $*"; failed=1; }

bep() {
  python3 - "$1" << 'EOF'
import json, sys
for line in open(sys.argv[1]):
    try:
        event = json.loads(line)
    except ValueError:
        continue
    result = event.get("testResult")
    if result is None:
        continue
    info = result.get("executionInfo", {})
    print("TESTRESULT %s status=%s strategy=%s cachedRemotely=%s millis=%s" % (
        event["id"]["testResult"]["label"], result.get("status"), info.get("strategy"),
        info.get("cachedRemotely", False), result.get("testAttemptDurationMillis")))
EOF
}

census() {
  python3 - "$1" << 'EOF'
import re, sys
from collections import Counter
case = re.compile(r"^[\s\x16]*--- (PASS|FAIL|SKIP): (\S+) \(")
cases = {}
for line in open(sys.argv[1], errors="replace"):
    m = case.match(line)
    if m:
        cases[m.group(2)] = m.group(1)
with open(sys.argv[1] + ".census", "w") as f:
    for k, v in sorted(cases.items()):
        f.write("%s %s\n" % (v, k))
c = Counter(cases.values())
print("CENSUS %s PASS=%d SKIP=%d FAIL=%d total=%d" % (sys.argv[1].rsplit("/", 1)[-1], c["PASS"], c["SKIP"], c["FAIL"], len(cases)))
EOF
}

# run <name> <bazel option>... -- <target>...: bazel test, its BEP lines, each target's log and census.
run() {
  local name=$1 args=() t pkg n logs
  shift
  while [ "$1" != -- ]; do args+=("$1"); shift; done
  shift
  bazel test --config=ci --keep_going --build_event_json_file="$out/$name.bep.json" \
    --nobuild_event_json_file_path_conversion "${args[@]}" "$@" 2>&1 | tee "$out/$name.out" | grep -aE '^//|^Executed|^ERROR'
  status=${PIPESTATUS[0]}
  echo "$name: bazel test exited $status"
  bep "$out/$name.bep.json" | tee "$out/$name.bep"
  logs=$(bazel info --config=ci bazel-testlogs 2> /dev/null)
  for t in "$@"; do
    pkg=${t#//}; pkg=${pkg%%:*}; n=${t##*:}
    if cp -L "$logs/$pkg/$n/test.log" "$out/$name-${pkg//\//_}-$n.log" 2> /dev/null; then
      census "$out/$name-${pkg//\//_}-$n.log"
    else
      echo "NO-LOG $name $t"
    fi
  done
}

expect_each() { # expect_each <bep file> <pattern after the label> <what> <target>...
  local file=$1 pattern=$2 what=$3 t
  shift 3
  for t in "$@"; do
    grep -q "^TESTRESULT $t $pattern" "$file" || fail "$t $what"
  done
}

case $mode in
  baseline)
    run baseline -- "${TARGETS[@]}"
    ;;
  populate)
    run populate --noremote_accept_cached -- "${TARGETS[@]}" "$CONTROL"
    expect_each "$out/populate.bep" "status=PASSED strategy=linux-sandbox cachedRemotely=False" "did not pass, executed under linux-sandbox" "${TARGETS[@]}"
    ;;
  reuse)
    run reuse -- "${TARGETS[@]}" "$CONTROL"
    expect_each "$out/reuse.bep" "status=PASSED strategy=remote cache hit cachedRemotely=True" "was not served from the remote cache" "${TARGETS[@]}"
    grep -q "^TESTRESULT $CONTROL status=PASSED strategy=linux-sandbox cachedRemotely=False" "$out/reuse.bep" \
      || grep -q "^TESTRESULT $CONTROL status=PASSED strategy=local cachedRemotely=False" "$out/reuse.bep" \
      || fail "the external control was not executed again, so this job cannot tell a hit from a run"
    ;;
  changed)
    edited=//packages/daemon/internal/testpg/testdb:testdb_test
    printf '\n// A declared input of testdb_test alone, edited for the cache proof.\n' >> packages/daemon/internal/testpg/testdb/testdb_test.go
    git diff --stat
    run changed -- "${TARGETS[@]}"
    expect_each "$out/changed.bep" "status=PASSED strategy=linux-sandbox cachedRemotely=False" "did not run again after its input changed" "$edited"
    others=()
    for t in "${TARGETS[@]}"; do [ "$t" = "$edited" ] || others+=("$t"); done
    expect_each "$out/changed.bep" "status=PASSED strategy=remote cache hit cachedRemotely=True" "ran again, though the edit reaches none of its inputs" "${others[@]}"
    ;;
  planted)
    f=packages/daemon/internal/daemon/fleet_alerts_test.go
    python3 - "$f" << 'EOF' || fail "the database fault was not planted"
import sys
path = sys.argv[1]
old = 'want := []store.FleetAlertLine{own, {Project: "ACME", Case: fleetalert.NoLiveSession.Word}}'
text = open(path).read()
if text.count(old) != 1:
    sys.exit("the line is not there once")
open(path, "w").write(text.replace(old, "want := []store.FleetAlertLine{own}", 1))
EOF
    cat >> packages/daemon/internal/daemon/automatic_upgrade_config_test.go << 'EOF'

func TestPlantedReadOfTheJobsPostgres(t *testing.T) {
	conn, err := net.DialTimeout("tcp", "127.0.0.1:5432", 5*time.Second)
	if err != nil {
		t.Fatalf("planted: 127.0.0.1:5432 unreachable: %v", err)
	}
	_ = conn.Close()
	t.Log("planted: 127.0.0.1:5432 reached")
}
EOF
    git diff --stat
    run planted '--test_filter=^(TestLoadFleetAlertsReadsTheOpenLinesOfItsOwnProject|TestPlantedReadOfTheJobsPostgres)$' -- //packages/daemon/internal/daemon:daemon_test
    log=$out/planted-packages_daemon_internal_daemon-daemon_test.log
    grep -aE -- "--- (FAIL|PASS|SKIP)|ACME's open lines|planted: " "$log" | tr -d '\026' | cut -c1-300
    [ "$status" = 3 ] || fail "daemon_test did not fail on the planted faults (bazel exited $status)"
    grep -aqF -- "ACME's open lines" "$log" || fail "the database fault did not fail its test with the rows its own database holds"
    grep -aqF -- "planted: 127.0.0.1:5432 unreachable" "$log" || fail "the sandboxed test reached the job's Postgres, or did not run"
    ;;
  *)
    echo "usage: scratch-proof.sh baseline|populate|reuse|changed|planted" >&2
    exit 2
    ;;
esac
bazel shutdown
[ "$failed" = 0 ] && echo "PROOF HELD: $mode" || echo "PROOF NOT HELD: $mode"
exit "$failed"
