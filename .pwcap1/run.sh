#!/usr/bin/env bash
# cap-1 run: TestAtCapOneTheReleasedChildOfAParentThatHoldsTheLastSlotStarts (admit), placed on this tree as a
# scratch file, run 3 times. Run at the repository root: bash .pwcap1/run.sh
set -u
out=$(mktemp -d "${TMPDIR:-/tmp}/pwcap1.XXXXXX") || { printf 'PWB no scratch directory\n'; exit 2; }
say() { printf 'PWB %s %s\n' "$(date -u +%H:%M:%SZ)" "$*"; }
say "out=$out head=$(git rev-parse HEAD 2>/dev/null || echo UNKNOWN) $(go version) pg=$([ -n "${LEGION_TEST_PG_DSN:-}" ] && echo set || echo UNSET)"
say "admit.go usesLegacyChildWaits line: $(grep -n 'return known && ' packages/daemon/internal/admit/admit.go | head -3 | tr '\n' ';')"
log=$out/cap1.log
(cd packages/daemon && go test ./internal/admit -count=3 -v -timeout 15m -run '^TestAtCapOneTheReleasedChildOfAParentThatHoldsTheLastSlotStarts$' </dev/null >"$log" 2>&1)
rc=$?
ran=$(grep -cE '^=== RUN   TestAtCapOne' "$log")
passed=$(grep -cE '^--- PASS: TestAtCapOne' "$log")
failed=$(grep -cE '^--- FAIL: TestAtCapOne' "$log")
say "RESULT cap1 exit=$rc ran=$ran passed=$passed failed=$failed"
if [ "$ran" = 0 ]; then say "UNKNOWN cap1: no test ran"; tail -40 "$log" | sed 's#^#PWB cap1 | #'; fi
grep -E 'cap_one_child_start_test\.go:[0-9]+: ' "$log" | head -12 | sed 's#^#PWB cap1 | #'
grep -E '^(panic|FAIL|ok|--- )' "$log" | sed 's#^#PWB cap1 | #'
say "done"
