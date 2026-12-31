#!/usr/bin/env bash
# files8: the 8 tests that failed in files8 at dc705230 (scratch/parent-waits-18515-proxyfix). Each runs by name at
# dc705230, at main fc66080a (the main it merges; main's own files) and at 16839e75 (dc705230's first parent, before
# that merge), twice each. A name absent at a tree prints no RUN line for it; the per-name lines show which ran.
# Run at the repository root: bash .pwnames/run.sh
set -u
root=$(pwd)
out=$(mktemp -d "${TMPDIR:-/tmp}/pwnames.XXXXXX") || { printf 'PWB no scratch directory\n'; exit 2; }
say() { printf 'PWB %s %s\n' "$(date -u +%H:%M:%SZ)" "$*"; }
say "out=$out head=$(git rev-parse HEAD 2>/dev/null || echo UNKNOWN) $(go version) pg=$([ -n "${LEGION_TEST_PG_DSN:-}" ] && echo set || echo UNSET)"

names='TestARootOnAPositionalPlanWaitsForTheChildrenItFiledBeforeItsGateOpened|TestARefusedSettledCloseOfATreeWithNoArchitectLeftTellsTheController|TestAPrepareRefusalOnResumeNeverLeavesASupervisedRoleChildRunning|TestASpawnRefusalForAnUnregisteredClaimNeverLeavesItsChildRunning|TestASpecBuilderRefusalOnResumeNeverLeavesASupervisedRoleChildRunning|TestAFailedLauncherBindingReadNeverLeavesASupervisedRoleChildRunning|TestStaleTreeStartDoesNotWaitToRelabelTheCurrentSandbox|TestAnAPIServerThrottleOnTheAddressRecordSpendsNoLaunchBudget'

report() {
	local name=$1 log=$2 rc=$3
	local ran failed passed skipped giveups
	ran=$(grep -cE '^=== RUN   Test[A-Za-z0-9_]+$' "$log")
	failed=$(grep -cE '^--- FAIL: Test[A-Za-z0-9_]+ ' "$log")
	passed=$(grep -cE '^--- PASS: Test[A-Za-z0-9_]+ ' "$log")
	skipped=$(grep -cE '^--- SKIP: Test[A-Za-z0-9_]+ ' "$log")
	giveups=$(grep -c 'gave up waiting\|give-up is collateral\|testwait.Remaining' "$log")
	say "RESULT $name exit=$rc top-level-ran=$ran top-level-passed=$passed top-level-failed=$failed top-level-skipped=$skipped testwait-give-up-lines=$giveups"
	if [ "$ran" = 0 ]; then
		say "UNKNOWN $name: no test ran"
		tail -30 "$log" | sed "s#^#PWB $name | #"
	fi
	for n in $(printf '%s\n' "$names" | tr '|' ' '); do say "NAME $name $n pass=$(grep -c -- "^--- PASS: $n " "$log") fail=$(grep -c -- "^--- FAIL: $n " "$log")"; done
	grep -E -- '^--- (FAIL|PASS|SKIP): Test[A-Za-z0-9_]+ ' "$log" | sed "s#^#PWB $name | #"
	if [ "$rc" != 0 ] || [ "$failed" != 0 ]; then
		grep -E '^\s+[a-z_]+_test\.go:[0-9]+: ' "$log" | head -30 | sed "s#^#PWB $name | #"
	fi
	grep -E '^(panic|FAIL|ok) ' "$log" | sed "s#^#PWB $name | #"
}

# rows <name> <tree> <count> <timeout>
rows() {
	local name=$1 tree=$2 count=$3 timeout=$4 run=${5:-$names} log=$out/$1.log
	(cd "$tree/packages/daemon" && go test ./internal/admit ./internal/daemon ./internal/runtime/sandbox -count="$count" -v -timeout "$timeout" -run "^($run)\$" </dev/null >"$log" 2>&1)
	report "$name" "$log" $?
}

tree() {
	local label=$1 sha=$2
	if git worktree add -q --detach "$out/$label" "$sha" >>"$out/worktree.log" 2>&1 ||
		{ git fetch -q origin "$sha" >>"$out/worktree.log" 2>&1 && git worktree add -q --detach "$out/$label" "$sha" >>"$out/worktree.log" 2>&1; }; then
		say "$label tree at $(git -C "$out/$label" rev-parse HEAD)"
		return 0
	fi
	say "UNKNOWN $label: no worktree at $sha"
	head -20 "$out/worktree.log" | sed "s#^#PWB $label-worktree | #"
	return 1
}

rows head "$root" 2 20m
tree main fc66080ad70b3fdd333dbfb2c7a72f4ff9272798 && rows main "$out/main" 2 20m
tree premerge 16839e755d21aa3379b257ae112dcf0885118b46 && rows premerge "$out/premerge" 2 20m
say "done"
