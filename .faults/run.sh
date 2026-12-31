#!/usr/bin/env bash
# Tester r3 driver: at the repository root, runs the baseline (no fault) when asked, then each named
# fault alone: apply with patch(1), run its sets (sets.txt: w waysback, a admincmd ^TestWaysBack,
# p platform/pg, s store ^TestTheRunner, m store/migrations, S release script), take it back.
# Usage: bash .faults/run.sh [baseline] <fault-id-glob>...
set -uo pipefail
root=$(pwd)
faults="$root/.faults"
out=$(mktemp -d)
echo "driver: $(date -u +%FT%TZ) root $root head $(git rev-parse HEAD) args $*"
go version || { echo "driver: no go"; exit 2; }
if [[ -n ${LEGION_TEST_PG_DSN:-} ]]; then echo "driver: LEGION_TEST_PG_DSN is set"; else echo "driver: LEGION_TEST_PG_DSN is NOT set"; fi
echo "driver: shallow=$(git rev-parse --is-shallow-repository)"
git cat-file -e af2e0f8545044c2cd0e6648b43bbc5961682c943^{commit} 2>/dev/null && echo "driver: legion-v30.47.0 commit present" || echo "driver: legion-v30.47.0 commit ABSENT"

go_set() { # label set
  local label=$1 set=$2 json="$out/$2.json"
  case $set in
    w) (cd packages/daemon && go test -count=1 -json ./internal/waysback/... >"$json" 2>&1) ;;
    a) (cd packages/daemon && go test -count=1 -json -run '^TestWaysBack' ./internal/app/admincmd >"$json" 2>&1) ;;
    p) (cd packages/daemon && go test -count=1 -json -run 'WaysBack|WithNotices|Commit' ./internal/platform/pg >"$json" 2>&1) ;;
    s) (cd packages/daemon && go test -count=1 -json -p 1 -run '^TestTheRunner' ./internal/store >"$json" 2>&1) ;;
    m) (cd packages/daemon && go test -count=1 -json ./internal/store/migrations >"$json" 2>&1) ;;
    P) (cd packages/daemon && go test -count=1 -json -p 1 -run '^TestTesterProbe' ./internal/store ./internal/waysback >"$json" 2>&1) ;;
    d) (cd packages/daemon && go test -count=1 -json -run '^TestTheReleaseBootsAgainAndWritesAfterARefusedWaysBack$' ./internal/daemon >"$json" 2>&1) ;;
    *) echo "[$label $set] STATUS UNKNOWN(no such set)"; return ;;
  esac
  python3 -I "$faults/summarize.py" "$json" "$label $set"
}
sh_set() { # label
  local label=$1 rc pass fail status=GREEN
  bash .github/scripts/release-check-daemon-rollback.test.sh >"$out/sh.log" 2>&1
  rc=$?
  sed "s/^/[$label S] /" "$out/sh.log"
  # The test prints "  PASS:"/"  FAIL:" lines (until main's #18249), or only "FAIL <case>: ..." lines and, where
  # every case passed, the line "release-check-daemon-rollback.test.sh: every case passed" (since #18249).
  pass=$(awk '/^  PASS:/ || /: every case passed$/ { n++ } END { print n + 0 }' "$out/sh.log")
  fail=$(awk '/^  FAIL:/ || /^FAIL / { n++ } END { print n + 0 }' "$out/sh.log")
  if ((pass + fail == 0 && rc == 0)); then status="UNKNOWN(no check ran)"; elif ((rc != 0 || fail > 0)); then status=RED; fi
  echo "[$label S] STATUS $status rc=$rc checks pass=$pass fail=$fail"
}
run_sets() { # label sets
  local label=$1 sets=$2 i
  for ((i = 0; i < ${#sets}; i++)); do
    case ${sets:i:1} in
      S) sh_set "$label" ;;
      *) go_set "$label" "${sets:i:1}" ;;
    esac
  done
}
for arg in "$@"; do
  if [[ $arg == baseline ]]; then
    echo "=== baseline $(date -u +%TZ)"
    run_sets baseline wapsmS
    continue
  fi
  if [[ $arg == probebase ]]; then
    echo "=== probebase $(date -u +%TZ)"
    run_sets probebase P
    continue
  fi
  if [[ $arg == dbase ]]; then
    echo "=== dbase $(date -u +%TZ)"
    run_sets dbase d
    continue
  fi
  for patch in "$faults"/$arg.patch; do
    [[ -f $patch ]] || { echo "[$arg] STATUS NO-PATCH"; continue; }
    id=$(basename "$patch" .patch)
    sets=${SETS_OVERRIDE:-$(awk -v id="$id" '$1 == id { print $2 }' "$faults/sets.txt")}
    if [[ -z $sets || $sets == D ]]; then
      echo "[$id] STATUS SKIPPED(sets '$sets': runs under Bazel alone)"
      continue
    fi
    echo "=== $id $(date -u +%TZ) sets $sets"
    if ! patch -p1 -s -f <"$patch"; then
      echo "[$id] STATUS PATCH-FAILED"
      continue
    fi
    sed -n 's/^+++ b\///p' "$patch" | sed "s/^/[$id] file /"
    run_sets "$id" "$sets"
    if ! patch -R -p1 -s -f <"$patch"; then
      echo "[$id] could not take the patch back; checking out"
      git checkout -- .
    fi
    for f in $(sed -n 's/^+++ b\///p' "$patch"); do
      git show "HEAD:$f" | cmp -s - "$f" || { echo "[$id] $f differs from HEAD after the fault; restoring"; git show "HEAD:$f" >"$f"; }
    done
  done
done
echo "driver: done $(date -u +%FT%TZ)"
