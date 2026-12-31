#!/usr/bin/env bash
# readmit: TestATaskLaunchStartsTheFailedLaunchHourOverOnlyOnceForAPersonsTodo failed in files7 at 5663cf7b
# (the second attempt launched; want none while its hour is full) and passed in files5 at f780e174.
# It runs by name, five times each, at this head (5663cf7b), at main fa2583ad (the main it merges) and at
# f414b4db (this branch before that merge). Its two sibling tests run as rows that must pass.
# Run at the repository root: bash .pwnames/run.sh
set -u
root=$(pwd)
out=$(mktemp -d "${TMPDIR:-/tmp}/pwnames.XXXXXX") || { printf 'PWB no scratch directory\n'; exit 2; }
say() { printf 'PWB %s %s\n' "$(date -u +%H:%M:%SZ)" "$*"; }
say "out=$out head=$(git rev-parse HEAD 2>/dev/null || echo UNKNOWN) $(go version) pg=$([ -n "${LEGION_TEST_PG_DSN:-}" ] && echo set || echo UNSET)"

names='TestATaskLaunchStartsTheFailedLaunchHourOverOnlyOnceForAPersonsTodo'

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
	grep -E -- '^--- (FAIL|PASS|SKIP): Test[A-Za-z0-9_]+ ' "$log" | sed "s#^#PWB $name | #"
	if [ "$rc" != 0 ] || [ "$failed" != 0 ]; then
		grep -E '^\s+[a-z_]+_test\.go:[0-9]+: ' "$log" | head -30 | sed "s#^#PWB $name | #"
	fi
	grep -E '^(panic|FAIL|ok) ' "$log" | sed "s#^#PWB $name | #"
}

# rows <name> <tree> <count> <timeout>
rows() {
	local name=$1 tree=$2 count=$3 timeout=$4 run=${5:-$names} log=$out/$1.log
	(cd "$tree/packages/daemon" && go test ./internal/daemon -count="$count" -v -timeout "$timeout" -run "^($run)\$" </dev/null >"$log" 2>&1)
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

rows head "$root" 5 20m
tree main fa2583ad27de97910bf0e83e23fe8c0126e393ec && rows main "$out/main" 5 20m
tree premerge f414b4db90dd5acc3927ebccc15b4397d6d967be && rows premerge "$out/premerge" 5 20m
# The file's two other top-level tests pass in files7 at this head; a row that must pass, at count 5.
others=$(grep -hoE '^func (Test[A-Za-z0-9_]+)\(t \*testing\.T\)' packages/daemon/internal/daemon/task_launch_readmission_test.go | sed -E 's/^func (Test[A-Za-z0-9_]+).*/\1/' | grep -v '^TestATaskLaunchStartsTheFailedLaunchHourOverOnlyOnceForAPersonsTodo$' | paste -sd'|' -)
say "others=${others:-NONE}"
if [ -n "$others" ]; then rows head-siblings "$root" 5 20m "$others"; else say "UNKNOWN head-siblings: no other Test in the file"; fi
say "done"
