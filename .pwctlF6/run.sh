#!/usr/bin/env bash
# F6 run: #18515's F5 (927c6f1d) joined with main 399c7e70 (merge f414b4db). Hand changes: task_launch_spec.go
# (generatedRetro with claim.RetroTaskPrefix), task_outside_test.go (both imports, both tests), dispatch_board_test.go
# listIssues (main's sorted loop with the parent filter), and the e2e rig of TestParentWaitsLive (/api/v2/issues,
# dispatchwire.Page). Rows: vet of the whole daemon module (default, e2e tag, darwin); every top-level test in the
# internal/daemon test files around the hand changes (task_outside, the retro launch tests, the role app, take_task,
# task_launch_recovery); the five tests of //packages/daemon/internal/dispatch:api_document_test. Controls: no-fix
# (line 214 back to three arguments: vet must fail there) and no-rig-import (the e2e rig without its dispatchwire
# import: vet -tags e2e must fail in parent_waits_close_orders_live_test.go).
# Run at the repository root: bash .pwctlF6/run.sh
set -u
root=$(pwd)
here=$root/.pwctlF6
out=$(mktemp -d "${TMPDIR:-/tmp}/pwctlF6.XXXXXX") || { printf 'PWB no scratch directory\n'; exit 2; }
say() { printf 'PWB %s %s\n' "$(date -u +%H:%M:%SZ)" "$*"; }
say "out=$out head=$(git rev-parse HEAD 2>/dev/null || echo UNKNOWN) $(go version) pg=$([ -n "${LEGION_TEST_PG_DSN:-}" ] && echo set || echo UNSET) nproc=$(nproc)"

hand=$(tr -d '\n' <"$here/hand-tests.txt")
docs='TestEachCallMatchesDispatchsDocument|TestEachCallUnderV1StillGoesThere|TestEachMethodOfTheClientIsComparedWithDispatchsDocument|TestEachPathOutsideTheClientIsNamed|TestEachRefusalCodeTheDaemonReadsIsInDispatchsDocument'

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
		tail -40 "$log" | sed "s#^#PWB $name | #"
	fi
	grep -E -- '^--- (FAIL|SKIP): Test[A-Za-z0-9_]+ ' "$log" | sed "s#^#PWB $name | #" | head -80
	grep -E -- '^    --- FAIL: ' "$log" | sed "s#^#PWB $name | #" | head -40
	grep -E '^\s+[a-z_0-9]+_test\.go:[0-9]+: ' "$log" | head -60 | sed "s#^#PWB $name | #"
	grep -E '^(panic|FAIL|ok) ' "$log" | sed "s#^#PWB $name | #"
}

tests() {
	local name=$1 re=$2 log=$out/$1.log
	shift 2
	(cd packages/daemon && go test "$@" -count=1 -v -timeout 30m -run "^($re)\$" </dev/null >"$log" 2>&1)
	report "$name" "$log" $?
}

whole() {
	local name=$1 log=$out/$1.log
	shift
	(cd packages/daemon && go test "$@" -count=1 -v -timeout 30m </dev/null >"$log" 2>&1)
	report "$name" "$log" $?
}

vet() {
	local name=$1 log=$out/$1.log
	shift
	(cd packages/daemon && "$@" </dev/null) >"$log" 2>&1
	local rc=$?
	say "RESULT $name exit=$rc lines=$(grep -vc '^go: downloading' "$log")"
	grep -v '^go: downloading' "$log" | head -40 | sed "s#^#PWB $name | #"
}

laneA() {
	vet vet go vet ./...
	vet vet-e2e go vet -tags e2e ./...
	vet vet-darwin env GOOS=darwin go vet ./...
	say "lane A done"
}

laneB() {
	tests hand "$hand" ./internal/daemon
	tests api-document "$docs" ./internal/dispatch
	say "lane B done"
}

laneA >"$out/laneA.txt" 2>&1 &
a=$!
laneB >"$out/laneB.txt" 2>&1 &
b=$!
wait "$a"
cat "$out/laneA.txt"
wait "$b"
cat "$out/laneB.txt"

control() {
	local name=$1 patch=$2 want=$3
	shift 3
	if git apply "$here/patches/$patch"; then
		say "applied $patch: $(git diff --stat -- packages/daemon | tail -1)"
		vet "$name" "$@"
		if grep -q "$want" "$out/$name.log"; then say "CONTROL $name names $want"; else say "CONTROL $name does NOT name $want"; fi
		git checkout -q -- packages/daemon
		git diff --quiet -- packages/daemon || { say "RESTORE FAILED"; exit 3; }
	else
		say "RESULT $name: the patch did not apply"
	fi
}
control ctl-no-fix no-fix.patch 'task_launch_recovery_test.go:214' go vet ./internal/daemon/
control ctl-no-rig-import no-rig-import.patch 'parent_waits_close_orders_live_test.go' go vet -tags e2e ./internal/daemon/
say "done"
