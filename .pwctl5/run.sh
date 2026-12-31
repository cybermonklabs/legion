#!/usr/bin/env bash
# ctl5: the joined head of #18515 and #18392. Green rows, every test file each PR changes, the join row, vet and
# build, the admit package at the head and at the base, and the negative controls. Run at the repository root of
# the tested head: bash .pwctl5/run.sh. Each control puts its code in place, runs the named tests, and restores
# the head.
set -u
root=$(pwd)
here=$root/.pwctl5
out=$(mktemp -d "${TMPDIR:-/tmp}/pwctl5.XXXXXX") || { printf 'PWB no scratch directory\n'; exit 2; }
say() { printf 'PWB %s %s\n' "$(date -u +%H:%M:%SZ)" "$*"; }
say "out=$out head=$(git rev-parse HEAD 2>/dev/null || echo UNKNOWN) $(go version) pg=$([ -n "${LEGION_TEST_PG_DSN:-}" ] && echo set || echo UNSET)"

sb=./internal/runtime/sandbox
sup=./internal/supervise
dmn=./internal/daemon
st=./internal/store
adm=./internal/admit
new='TestAMovedChildKeepsItsPodWhenItsOldTreeEnds|TestAMovedChildsLaunchInItsTreeKeepsItsPod|TestTheSandboxOfAMovedChildWithNoTreeIsDeleted|TestAWorkerStillInTheOldTreeHoldsTheMovedChildsSandbox|TestALaunchOfTheOldTreeDoesNotTakeTheMovedChildsSandboxBack|TestAChildWaitingForItsSlotKeepsItsPodUnderItsOwnKey|TestTheSandboxOfAWaitingChildEndsWithItsWait|TestAMoveAndATreeEndBetweenTheHomeReadsDeleteNoSandbox|TestALaunchOfATreeItsIssueLeftAdoptsNoWarmPod|TestAMoveDuringALaunchDoesNotRelabelTheSandboxForTheTreeItLeft|TestAWarmPodAdoptedByALaunchThatItsIssuesMoveRefusesIsLabelledForTheTreeTheIssueIsIn'
warm='TestAWarmPodAdoptedByALaunchThatItsIssuesMoveRefusesIsLabelledForTheTreeTheIssueIsIn'
carried='TestAnOldTreesCleanupBeforeTheNewTreesStartKeepsTheCarriedChildsSandboxForItsImplementer|TestTheSweepDeletesACarriedChildsOwnSandboxOnceItLeavesTheLine'
changed='TestATreeCleanupKeepsTheSandboxOfAnIssueCarriedIntoItsOwnTree|TestOldTreeCleanupKeepsACarriedChildsScopedDiskInItsOwnTree|TestAnOrphanRootKeepsTheSandboxItsOldTreeLeft|TestTheOrphanSweepDeletesAChildsSandboxThatNoLiveTreeHolds|TestTheOrphanSweepMovesAWorkingChildsSandboxIntoTheTreeItIsIn|TestALaunchInTheChildsTreeKeepsThePodOfASandboxUnderTheChildsOwnKey|TestTheSweepKeepsTheSandboxOfAnIssueWhoseHomeIsTheTreeItIsLabelledWith|TestRetryWaitsForThePreviousTreesSandboxWithoutCharging|TestStaleTreeStartDoesNotWaitToRelabelTheCurrentSandbox|TestCarriedScopedCodexIssueWaitsForTheDestinationCacheBeforeRelabel|TestACarriedScopedCodexIssueKeepsItsPodUntilTheRoundForItsNewRepository|TestATreeCleanupForegroundDeletesEveryIssueSandboxAndItsVolume|TestATreeCleanupListsAgainUntilNoSandboxRemains|TestATreeCleanupListsAgainAfterAConflict|TestATreeCleanupThatFailedFinishesOnItsRetry'
taskstart='TestATaskStartThatWaitsIsNotChargedToTheClaim'
deferral='TestAWorkerWaitsUnchargedWhileItsIssuesPreviousTreeHoldsTheSandbox'
storehome='TestIssueSandboxHomeIsATreeTheIssueIsInOrCanStillBeAdmittedInto|TestIssueSandboxHomeReadsNoRecordAnotherProjectKeepsOfTheIssue'
dmnstore='TestBurstableKind.*|TestTheOrphanSweepKeepsAQueuedControllersSandbox.*|TestAGatewayClass.*|TestGatewayClass.*|TestTheGatewayClassLane.*|TestALaunchsWord.*|TestABurstOfLaunchWords.*|TestALaunchWordAfter.*|TestRunsLastWait.*|TestIssueCloseDeletesTheSandboxAfterARestart|TestACloseDeletesAKeptVolumesSandbox|TestAChildClosedDoneDeletesItsSandboxWhileItsParentRuns|TestAStartThatOutlivesItsIssuesDepartureStartsNothing|TestAnIssueThatComesBackIsNotStrandedByTheStartFence|TestAProductionCheckLook.*|TestAQueuedProductionCheckLook.*|TestScoped.*'
standing='TestARequestRefusedForItsStandingCutsNoStartInFlight|TestARequestsStandingIsJudgedUnderTheLockAtItsFirstAct'
jointest=packages/daemon/internal/daemon/task_backlog_reopen_moved_test.go
join='TestAMovedChildsStoppedTaskOpensAgainAndStartsInItsOwnTreeAfterItsTodo'
dropped=

# report <name> <log> <exit> [all] [quiet]: one RESULT line, then the FAIL (or every) top-level line; "quiet" prints
# the test files' log lines only for a row that failed.
report() {
	local name=$1 log=$2 rc=$3 all=${4:-} quiet=${5:-}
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
	if [ -n "$all" ]; then
		grep -E -- '--- (FAIL|PASS|SKIP): ' "$log" | sed "s#^#PWB $name | #"
	else
		grep -E -- '--- (FAIL|SKIP): ' "$log" | sed "s#^#PWB $name | #"
	fi
	if [ -z "$quiet" ] || [ "$rc" != 0 ] || [ "$failed" != 0 ]; then
		grep -E '^\s+[a-z_]+_test\.go:[0-9]+: ' "$log" | head -80 | sed "s#^#PWB $name | #"
	fi
	grep -E '^(panic|FAIL|ok) ' "$log" | sed "s#^#PWB $name | #"
}

# tests <name> <pkg> <regex> [timeout] [tags]
tests() {
	local name=$1 pkg=$2 re=$3 timeout=${4:-20m} tags=${5:-} log=$out/$1-${2##*/}.log
	(cd packages/daemon && go test "$pkg" ${tags:+-tags "$tags"} -count=1 -v -timeout "$timeout" -run "^($re)\$" </dev/null >"$log" 2>&1)
	report "$name/${pkg##*/}" "$log" $? all
}

restore() {
	git checkout -q -- packages/daemon
	if [ -n "$dropped" ]; then
		rm -f "$dropped"
		git diff --quiet -- packages/daemon ":(exclude)$dropped" || { say "RESTORE FAILED; stopping"; exit 3; }
		return
	fi
	git diff --quiet -- packages/daemon || { say "RESTORE FAILED; stopping"; exit 3; }
}

# control <name> <pkg> <regex> [timeout]
control() {
	local name=$1 pkg=$2 re=$3 timeout=${4:-20m}
	if ! git apply "$here/patches/$name.patch"; then
		say "RESULT $name: the patch did not apply"
		return
	fi
	say "applied $name: $(git diff --stat -- packages/daemon | tail -1)"
	tests "$name" "$pkg" "$re" "$timeout"
	restore
}

# The join row's test is a scratch commit on the join only. If the daemon tests do not compile with it, the run
# says so, removes it, and the other rows run without it.
(cd packages/daemon && go test -count=1 -run '^$' $dmn </dev/null) >"$out/compile-daemon.log" 2>&1
rc=$?
say "RESULT compile/daemon exit=$rc"
if [ "$rc" != 0 ]; then
	head -60 "$out/compile-daemon.log" | sed "s#^#PWB compile/daemon | #"
	if grep -q 'task_backlog_reopen_moved_test.go' "$out/compile-daemon.log"; then
		dropped=$jointest
		rm -f "$dropped"
		say "UNKNOWN join: its test does not compile; removed for the rest of the run"
		(cd packages/daemon && go test -count=1 -run '^$' $dmn </dev/null) >"$out/compile-daemon2.log" 2>&1
		rc=$?
		say "RESULT compile/daemon-without-join exit=$rc"
		head -40 "$out/compile-daemon2.log" | sed "s#^#PWB compile/daemon-without-join | #"
	fi
fi

(cd packages/daemon && go test $sb $sup -count=1 -timeout 20m -v </dev/null >"$out/whole.log" 2>&1)
report whole "$out/whole.log" $?

tests head $sb "$new|$changed"
tests head $sup "$taskstart"
tests head $dmn "$deferral"
tests head $st "$storehome"
tests head $dmn "$dmnstore"
tests head-carried $dmn "$carried"
tests head-standing $sup "$standing"
if [ -z "$dropped" ]; then
	tests join $dmn "$join"
fi

wholepkg() {
	local name=$1 pkg=$2 log=$out/$1-whole-${2##*/}.log
	(cd packages/daemon && go test "$pkg" -count=1 -v -timeout 30m </dev/null >"$log" 2>&1)
	report "$name/${pkg##*/}" "$log" $?
}
vetbuild() {
	local name=$1 log=$out/$1-vetbuild.log rc
	(cd packages/daemon && go build ./... && go vet ./...) </dev/null >"$log" 2>&1
	rc=$?
	say "RESULT vetbuild/$name exit=$rc lines=$(wc -l <"$log")"
	head -60 "$log" | sed "s#^#PWB vetbuild/$name | #"
}
vetbuild head
wholepkg head $adm
if git apply "$here/patches/zz-to-base.patch"; then
	say "base: the head's packages/daemon is the base's (main 5da27b37 + #18392 + its 3-argument daemonDispatchClient fix): $(git diff --stat -- packages/daemon | tail -1)"
	vetbuild base
	wholepkg base $adm
	restore
else
	say "RESULT base: the patch did not apply"
fi

# One row per test file that #18515 or #18392 changes: its top-level Test functions, in its own package.
while IFS=$'\t' read -r src pkg file tags names; do
	name="file$src:$file"
	if [ "$tags" = absent ]; then
		say "RESULT $name: absent at the head"
		continue
	fi
	if [ -z "$names" ]; then
		say "RESULT $name: no top-level Test function (a helper file); not run"
		continue
	fi
	log=$out/file-${pkg##*/}-$(basename "$file" .go).log
	(cd packages/daemon && go test "$pkg" ${tags:+-tags "$tags"} -count=1 -v -timeout 20m -run "^($names)\$" </dev/null >"$log" 2>&1)
	report "$name${tags:+ tags=$tags}" "$log" $? "" quiet
done <"$here/files.tsv"

control B-always-keep $sb 'TestTheSandboxOfAMovedChildWithNoTreeIsDeleted|TestTheSandboxOfAWaitingChildEndsWithItsWait|TestTheOrphanSweepDeletesAChildsSandboxThatNoLiveTreeHolds|TestATreeCleanupForegroundDeletesEveryIssueSandboxAndItsVolume'
control B-no-held $sb 'TestAWorkerStillInTheOldTreeHoldsTheMovedChildsSandbox'
control B-home-separate-reads $sb 'TestAMoveAndATreeEndBetweenTheHomeReadsDeleteNoSandbox'
control S-home-reads-own-tree $st 'TestIssueSandboxHomeIsATreeTheIssueIsInOrCanStillBeAdmittedInto'
control B-own-key-needs-live $sb 'TestAChildWaitingForItsSlotKeepsItsPodUnderItsOwnKey|TestTheSandboxOfAWaitingChildEndsWithItsWait|TestATreeCleanupKeepsTheSandboxOfAnIssueCarriedIntoItsOwnTree|TestOldTreeCleanupKeepsACarriedChildsScopedDiskInItsOwnTree'
control B-cleanup-deletes $sb 'TestAMovedChildKeepsItsPodWhenItsOldTreeEnds|TestATreeCleanupKeepsTheSandboxOfAnIssueCarriedIntoItsOwnTree|TestACarriedScopedCodexIssueKeepsItsPodUntilTheRoundForItsNewRepository'
control B-no-take-back-refusal $sb 'TestALaunchOfTheOldTreeDoesNotTakeTheMovedChildsSandboxBack|TestAMoveDuringALaunchDoesNotRelabelTheSandboxForTheTreeItLeft|TestALaunchInTheChildsTreeKeepsThePodOfASandboxUnderTheChildsOwnKey|TestStaleTreeStartDoesNotWaitToRelabelTheCurrentSandbox'
control B-adopt-before-check $sb 'TestALaunchOfATreeItsIssueLeftAdoptsNoWarmPod'
control B-relabel-label-only $sb 'TestAMoveDuringALaunchDoesNotRelabelTheSandboxForTheTreeItLeft'
control B-no-left-tree-check $sb 'TestALaunchOfTheOldTreeDoesNotTakeTheMovedChildsSandboxBack|TestALaunchInTheChildsTreeKeepsThePodOfASandboxUnderTheChildsOwnKey'
control B-launch-ends-pod $sb 'TestAMovedChildsLaunchInItsTreeKeepsItsPod|TestAnOrphanRootKeepsTheSandboxItsOldTreeLeft'
control B-left-tree-waits $sb 'TestStaleTreeStartDoesNotWaitToRelabelTheCurrentSandbox|TestALaunchOfTheOldTreeDoesNotTakeTheMovedChildsSandboxBack'
control B-pending-charged $sb 'TestALaunchInTheChildsTreeKeepsThePodOfASandboxUnderTheChildsOwnKey|TestALaunchOfTheOldTreeDoesNotTakeTheMovedChildsSandboxBack'
control S-task-start-charged $sup "$taskstart"
control S-task-not-deferred $dmn "$deferral"
control R-no-settle $sb "$warm"
control B-waiting-root-not-kept $sb 'TestTheSandboxOfAWaitingChildEndsWithItsWait'
control S-no-waiting-root $st 'TestIssueSandboxHomeIsATreeTheIssueIsInOrCanStillBeAdmittedInto'
control S-end-cut-without-standing $sup 'TestARequestRefusedForItsStandingCutsNoStartInFlight'
control R-old-carried-file $dmn "$carried" 25m
say "done"
