#!/usr/bin/env bash
# Repair B's green, red pass and negative controls, run at the repository root of the tested head: bash .pwctl-B/run.sh
# Each pass puts its code in place, runs the named tests, and restores the head.
set -u
root=$(pwd)
here=$root/.pwctl-B
out=$(mktemp -d "${TMPDIR:-/tmp}/pwctlB.XXXXXX") || { printf 'PWB no scratch directory\n'; exit 2; }
say() { printf 'PWB %s %s\n' "$(date -u +%H:%M:%SZ)" "$*"; }
say "out=$out head=$(git rev-parse HEAD 2>/dev/null || echo UNKNOWN) $(go version) pg=$([ -n "${LEGION_TEST_PG_DSN:-}" ] && echo set || echo UNSET)"

sb=./internal/runtime/sandbox
sup=./internal/supervise
dmn=./internal/daemon
new='TestAMovedChildKeepsItsPodWhenItsOldTreeEnds|TestAMovedChildsLaunchInItsTreeKeepsItsPod|TestTheSandboxOfAMovedChildWithNoTreeIsDeleted|TestAWorkerStillInTheOldTreeHoldsTheMovedChildsSandbox|TestALaunchOfTheOldTreeDoesNotTakeTheMovedChildsSandboxBack|TestAChildWaitingForItsSlotKeepsItsPodUnderItsOwnKey|TestTheSandboxOfAWaitingChildEndsWithItsWait|TestAMoveAndATreeEndBetweenTheHomeReadsDeleteNoSandbox|TestALaunchOfATreeItsIssueLeftAdoptsNoWarmPod|TestAMoveDuringALaunchDoesNotRelabelTheSandboxForTheTreeItLeft|TestAWarmPodAdoptedByALaunchThatItsIssuesMoveRefusesIsLabelledForTheTreeTheIssueIsIn'
warm='TestAWarmPodAdoptedByALaunchThatItsIssuesMoveRefusesIsLabelledForTheTreeTheIssueIsIn'
carried='TestAnOldTreesCleanupBeforeTheNewTreesStartDeletesTheCarriedChildsSandbox|TestTheSweepDeletesACarriedChildsOwnSandboxOnceItLeavesTheLine'
changed='TestATreeCleanupKeepsTheSandboxOfAnIssueCarriedIntoItsOwnTree|TestOldTreeCleanupKeepsACarriedChildsScopedDiskInItsOwnTree|TestAnOrphanRootKeepsTheSandboxItsOldTreeLeft|TestTheOrphanSweepDeletesAChildsSandboxThatNoLiveTreeHolds|TestTheOrphanSweepMovesAWorkingChildsSandboxIntoTheTreeItIsIn|TestALaunchInTheChildsTreeKeepsThePodOfASandboxUnderTheChildsOwnKey|TestTheSweepKeepsTheSandboxOfAnIssueWhoseHomeIsTheTreeItIsLabelledWith|TestRetryWaitsForThePreviousTreesSandboxWithoutCharging|TestStaleTreeStartDoesNotWaitToRelabelTheCurrentSandbox|TestCarriedScopedCodexIssueWaitsForTheDestinationCacheBeforeRelabel|TestACarriedScopedCodexIssueKeepsItsPodUntilTheRoundForItsNewRepository|TestATreeCleanupForegroundDeletesEveryIssueSandboxAndItsVolume|TestATreeCleanupListsAgainUntilNoSandboxRemains|TestATreeCleanupListsAgainAfterAConflict|TestATreeCleanupThatFailedFinishesOnItsRetry'
taskstart='TestATaskStartThatWaitsIsNotChargedToTheClaim'
deferral='TestAWorkerWaitsUnchargedWhileItsIssuesPreviousTreeHoldsTheSandbox'
st=./internal/store
storehome='TestIssueSandboxHomeIsATreeTheIssueIsInOrCanStillBeAdmittedInto|TestIssueSandboxHomeReadsNoRecordAnotherProjectKeepsOfTheIssue'
dmnstore='TestBurstableKind.*|TestTheOrphanSweepKeepsAQueuedControllersSandbox.*|TestAGatewayClass.*|TestGatewayClass.*|TestTheGatewayClassLane.*|TestALaunchsWord.*|TestABurstOfLaunchWords.*|TestALaunchWordAfter.*|TestRunsLastWait.*|TestIssueCloseDeletesTheSandboxAfterARestart|TestACloseDeletesAKeptVolumesSandbox|TestAChildClosedDoneDeletesItsSandboxWhileItsParentRuns|TestAStartThatOutlivesItsIssuesDepartureStartsNothing|TestAnIssueThatComesBackIsNotStrandedByTheStartFence|TestAProductionCheckLook.*|TestAQueuedProductionCheckLook.*|TestScoped.*'

report() {
	local name=$1 log=$2 rc=$3 all=${4:-}
	local ran failed
	ran=$(grep -cE '^=== RUN   Test[A-Za-z0-9_]+$' "$log")
	failed=$(grep -cE '^--- FAIL: Test[A-Za-z0-9_]+ ' "$log")
	say "RESULT $name exit=$rc top-level-ran=$ran top-level-passed=$(grep -cE '^--- PASS: Test[A-Za-z0-9_]+ ' "$log") top-level-failed=$failed"
	if [ "$ran" = 0 ]; then
		say "UNKNOWN $name: no test ran"
		tail -30 "$log" | sed "s#^#PWB $name | #"
	fi
	if [ -n "$all" ]; then
		grep -E -- '--- (FAIL|PASS): ' "$log" | sed "s#^#PWB $name | #"
	else
		grep -E -- '--- FAIL: ' "$log" | sed "s#^#PWB $name | #"
	fi
	grep -E '^\s+[a-z_]+_test\.go:[0-9]+: ' "$log" | head -80 | sed "s#^#PWB $name | #"
	grep -E '^(panic|FAIL|ok) ' "$log" | sed "s#^#PWB $name | #"
}

tests() {
	local name=$1 pkg=$2 re=$3 log=$out/$1-${2##*/}.log
	(cd packages/daemon && go test "$pkg" -count=1 -v -timeout 20m -run "^($re)\$" >"$log" 2>&1)
	report "$name/${pkg##*/}" "$log" $? all
}

restore() { git checkout -q -- packages/daemon && git diff --quiet -- packages/daemon || { say "RESTORE FAILED; stopping"; exit 3; }; }

control() {
	local name=$1 pkg=$2 re=$3
	if ! git apply "$here/patches/$name.patch"; then
		say "RESULT $name: the patch did not apply"
		return
	fi
	say "applied $name: $(git diff --stat -- packages/daemon | tail -1)"
	tests "$name" "$pkg" "$re"
	restore
}

(cd packages/daemon && go test $sb $sup -count=1 -timeout 20m -v >"$out/whole.log" 2>&1)
report whole "$out/whole.log" $?

tests head $sb "$new|$changed"
tests head $sup "$taskstart"
tests head $dmn "$deferral"
tests head $st "$storehome"
tests head $dmn "$dmnstore"
tests head-carried $dmn "$carried"

adm=./internal/admit
wholepkg() {
	local name=$1 pkg=$2 log=$out/$1-whole-${2##*/}.log
	(cd packages/daemon && go test "$pkg" -count=1 -v -timeout 30m >"$log" 2>&1)
	report "$name/${pkg##*/}" "$log" $?
}
vetbuild() {
	local name=$1 log=$out/$1-vetbuild.log rc
	(cd packages/daemon && go build ./... && go vet ./...) >"$log" 2>&1
	rc=$?
	say "RESULT vetbuild/$name exit=$rc lines=$(wc -l <"$log")"
	head -60 "$log" | sed "s#^#PWB vetbuild/$name | #"
}
vetbuild head
wholepkg head $adm
if git apply "$here/patches/zz-to-base.patch"; then
	say "base: the head's packages/daemon is the main base's: $(git diff --stat -- packages/daemon | tail -1)"
	vetbuild base
	wholepkg base $adm
	restore
else
	say "RESULT base: the patch did not apply"
fi

cp "$here/red/cleanup.go" "$here/red/sandbox.go" "$here/red/relaunch.go" "$here/red/warmpool.go" packages/daemon/internal/runtime/sandbox/
cp "$here/red/machine.go" packages/daemon/internal/supervise/
cp "$here/red/task_launch.go" packages/daemon/internal/daemon/
say "red: the base's code in place: $(git diff --stat -- packages/daemon | tail -1)"
tests red $sb "$new|$changed"
tests red $sup "$taskstart"
tests red $dmn "$deferral"
restore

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
say "done"
