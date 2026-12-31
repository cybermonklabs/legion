#!/usr/bin/env bash
# names: the three top-level daemon tests that failed in the all-targets run at 8f454469 (in shard 24, after a
# main-red test held that shard's binary near its deadline) and passed in the all-targets run at main ce5c027b.
# Each runs by name, three times, at this head and at main ce5c027b. A control runs them with the binary's
# deadline 29 s away (testwait leaves 28.25 s to fail in, as in that shard), and must FAIL.
# Run at the repository root: bash .pwnames/run.sh
set -u
root=$(pwd)
out=$(mktemp -d "${TMPDIR:-/tmp}/pwnames.XXXXXX") || { printf 'PWB no scratch directory\n'; exit 2; }
say() { printf 'PWB %s %s\n' "$(date -u +%H:%M:%SZ)" "$*"; }
base=ce5c027b3bbad852ab526ad456982a198587ed68
say "out=$out head=$(git rev-parse HEAD 2>/dev/null || echo UNKNOWN) base=$base $(go version) pg=$([ -n "${LEGION_TEST_PG_DSN:-}" ] && echo set || echo UNSET)"

names='TestACIFailureAtOneHeadAndCheckReachesEachIssueAndEachRepository|TestAPersonsStopMadeWhileTheDaemonRunsAppliesOverAnOwnWriteThatNeverLanded|TestAStopWalkWakesAProvenRunBeneathAnUnrecordedIntermediate'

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
	local name=$1 tree=$2 count=$3 timeout=$4 log=$out/$1.log
	(cd "$tree/packages/daemon" && go test ./internal/daemon -count="$count" -v -timeout "$timeout" -run "^($names)\$" </dev/null >"$log" 2>&1)
	report "$name" "$log" $?
}

rows head "$root" 3 20m

if git worktree add -q --detach "$out/base" "$base" >"$out/worktree.log" 2>&1 ||
	{ git fetch -q origin "$base" >>"$out/worktree.log" 2>&1 && git worktree add -q --detach "$out/base" "$base" >>"$out/worktree.log" 2>&1; }; then
	say "base tree at $(git -C "$out/base" rev-parse HEAD)"
	rows base "$out/base" 3 20m
else
	say "UNKNOWN base: no worktree at $base"
	head -20 "$out/worktree.log" | sed 's#^#PWB base-worktree | #'
fi

rows ctl-near-deadline "$root" 1 29s
say "done"
