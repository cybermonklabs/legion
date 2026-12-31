#!/usr/bin/env bash
# F4 run: the ensureSandbox repair of #18515 (a launch whose Sandbox a role in the old tree still holds answers
# ErrPreviousTreeInUse at its first read of the home). Vet and build of the daemon, the whole runtime/sandbox
# package, the new rows, and the control with the repair reverted. Run at the repository root: bash .pwctlF4/run.sh
set -u
root=$(pwd)
here=$root/.pwctlF4
out=$(mktemp -d "${TMPDIR:-/tmp}/pwctlF4.XXXXXX") || { printf 'PWB no scratch directory\n'; exit 2; }
say() { printf 'PWB %s %s\n' "$(date -u +%H:%M:%SZ)" "$*"; }
say "out=$out head=$(git rev-parse HEAD 2>/dev/null || echo UNKNOWN) $(go version) pg=$([ -n "${LEGION_TEST_PG_DSN:-}" ] && echo set || echo UNSET)"

sb=./internal/runtime/sandbox
new='TestAWorkerThatStopsDuringTheMovedChildsLaunchTakesNoPodWithIt|TestAPodRoundStartOverAMovedChildsSandboxThatAWorkerStillHoldsWaitsAndEndsNoPod'
held='TestAWorkerStillInTheOldTreeHoldsTheMovedChildsSandbox|TestAMovedChildsLaunchInItsTreeKeepsItsPod|TestAMovedChildKeepsItsPodWhenItsOldTreeEnds'

report() {
	local name=$1 log=$2 rc=$3
	local ran failed passed skipped
	ran=$(grep -cE '^=== RUN   Test[A-Za-z0-9_]+$' "$log")
	failed=$(grep -cE '^--- FAIL: Test[A-Za-z0-9_]+ ' "$log")
	passed=$(grep -cE '^--- PASS: Test[A-Za-z0-9_]+ ' "$log")
	skipped=$(grep -cE '^--- SKIP: Test[A-Za-z0-9_]+ ' "$log")
	say "RESULT $name exit=$rc top-level-ran=$ran top-level-passed=$passed top-level-failed=$failed top-level-skipped=$skipped"
	if [ "$ran" = 0 ]; then
		say "UNKNOWN $name: no test ran"
		tail -30 "$log" | sed "s#^#PWB $name | #"
	fi
	grep -E -- '^--- (FAIL|PASS|SKIP): ' "$log" | sed "s#^#PWB $name | #" | head -60
	grep -E '^\s+[a-z_]+_test\.go:[0-9]+: ' "$log" | head -40 | sed "s#^#PWB $name | #"
	grep -E '^(panic|FAIL|ok) ' "$log" | sed "s#^#PWB $name | #"
}

tests() {
	local name=$1 pkg=$2 re=$3 log=$out/$1.log
	(cd packages/daemon && go test "$pkg" -count=1 -v -timeout 20m -run "^($re)\$" </dev/null >"$log" 2>&1)
	report "$name" "$log" $?
}

(cd packages/daemon && go vet ./internal/runtime/... ./internal/daemon/... ./internal/supervise/... </dev/null) >"$out/vet.log" 2>&1
rc=$?
say "RESULT vet exit=$rc lines=$(wc -l <"$out/vet.log")"
grep -v '^go: downloading' "$out/vet.log" | head -40 | sed 's#^#PWB vet | #'

(cd packages/daemon && go test $sb -count=1 -v -timeout 20m </dev/null >"$out/whole.log" 2>&1)
report whole-sandbox "$out/whole.log" $?

tests head-new $sb "$new"
tests head-held $sb "$held"

if git apply "$here/patches/no-repair.patch"; then
	say "applied no-repair: $(git diff --stat -- packages/daemon | tail -1)"
	tests ctl-no-repair $sb "$new"
	git checkout -q -- packages/daemon
	git diff --quiet -- packages/daemon || { say "RESTORE FAILED"; exit 3; }
else
	say "RESULT ctl-no-repair: the patch did not apply"
fi
say "done"
