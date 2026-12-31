# F5 run: #18515 (d08d75ef) joined with main bac08c4b35 (merge 4d318a27, two hand changes: the end of
# taskSessionPlacementMatches in task_launch.go, a conflict with #18705; the argument supervise.EndsWithIssue in
# task_launch_recovery_test.go:214), then #18946's two commits (merge 927c6f1d), which repair main's API document
# test. Rows: vet of the whole daemon module (default, e2e tag, darwin); the whole supervise and runtime/sandbox
# packages; the f4 tests; main's TestAnOutsideStartThatStillGoesOnIsNotStopped; the five tests of the Bazel
# target //packages/daemon/internal/dispatch:api_document_test; every top-level test in the internal/daemon test
# files that main (to bac08c4b35) or #18515 changed; the packages that main's commits on #18515's paths touch.
# Controls: no-fix reverts the line-214 change (its vet must fail at line 214); no-18946 reverts #18946 (the
# api-document row must fail). Two lanes run side by side.
# Run at the repository root: bash .pwctlF5/run.sh
set -u
root=$(pwd)
here=$root/.pwctlF5
out=$(mktemp -d "${TMPDIR:-/tmp}/pwctlF5.XXXXXX") || { printf 'PWB no scratch directory\n'; exit 2; }
say() { printf 'PWB %s %s\n' "$(date -u +%H:%M:%SZ)" "$*"; }
say "out=$out head=$(git rev-parse HEAD 2>/dev/null || echo UNKNOWN) $(go version) pg=$([ -n "${LEGION_TEST_PG_DSN:-}" ] && echo set || echo UNSET) nproc=$(nproc)"

sb=./internal/runtime/sandbox
f4='TestAWorkerThatStopsDuringTheMovedChildsLaunchTakesNoPodWithIt|TestAPodRoundStartOverAMovedChildsSandboxThatAWorkerStillHoldsWaitsAndEndsNoPod'
outside='TestAnOutsideStartThatStillGoesOnIsNotStopped'
changed=$(tr -d '\n' <"$here/daemon-tests.txt")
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
	whole whole-supervise ./internal/supervise
	whole whole-sandbox $sb
	tests f4 "$f4" $sb
	tests outside "$outside" ./internal/daemon
	tests api-document "$docs" ./internal/dispatch
	whole others2 ./internal/store ./internal/blockers ./internal/admit ./internal/workflow ./internal/projection ./internal/claim
	say "lane A done"
}

laneB() {
	tests daemon-changed "$changed" ./internal/daemon
	whole others ./internal/api ./internal/apifixture ./internal/config ./internal/intake ./internal/record ./internal/fault ./cmd/legion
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

# launcher last and alone: its tests may need user namespaces, which these pods may not give.
whole launcher ./internal/launcher

# Control: revert the hand change. The vet of internal/daemon with its test files must fail at line 214.
if git apply "$here/patches/no-fix.patch"; then
	say "applied no-fix: $(git diff --stat -- packages/daemon | tail -1)"
	vet ctl-no-fix go vet ./internal/daemon/
	if grep -q 'task_launch_recovery_test.go:214' "$out/ctl-no-fix.log"; then say "CONTROL ctl-no-fix names task_launch_recovery_test.go:214"; else say "CONTROL ctl-no-fix does NOT name line 214"; fi
	git checkout -q -- packages/daemon
	git diff --quiet -- packages/daemon || { say "RESTORE FAILED"; exit 3; }
else
	say "RESULT ctl-no-fix: the patch did not apply"
fi

# Control: revert #18946. The API document rows must fail, as on main since 14:04Z.
if git apply "$here/patches/no-18946.patch"; then
	say "applied no-18946: $(git diff --stat | tail -1)"
	tests ctl-no-18946 "$docs" ./internal/dispatch
	git checkout -q -- packages
	git diff --quiet -- packages || { say "RESTORE FAILED"; exit 3; }
else
	say "RESULT ctl-no-18946: the patch did not apply"
fi
say "done"
