#!/usr/bin/env bash
# Repair B's red pass and negative controls, run at the repository root of the tested head: bash .pwctl-B/run.sh
# Each pass puts its code in place, runs the named tests of ./internal/runtime/sandbox, and restores the head.
set -u
root=$(pwd)
here=$root/.pwctl-B
pkg=packages/daemon/internal/runtime/sandbox
out=$(mktemp -d "${TMPDIR:-/tmp}/pwctlB.XXXXXX") || { printf 'PWB no scratch directory\n'; exit 2; }
say() { printf 'PWB %s %s\n' "$(date -u +%H:%M:%SZ)" "$*"; }
say "out=$out head=$(git rev-parse HEAD 2>/dev/null || echo UNKNOWN) $(go version)"

new='TestAMovedChildKeepsItsPodWhenItsOldTreeEnds|TestAMovedChildsLaunchInItsTreeKeepsItsPod|TestTheSandboxOfAMovedChildWithNoTreeIsDeleted|TestAWorkerStillInTheOldTreeHoldsTheMovedChildsSandbox|TestALaunchOfTheOldTreeDoesNotTakeTheMovedChildsSandboxBack|TestAChildWaitingForItsSlotKeepsItsPodUnderItsOwnKey|TestTheSandboxOfAWaitingChildEndsWithItsWait'
changed='TestATreeCleanupKeepsTheSandboxOfAnIssueCarriedIntoItsOwnTree|TestOldTreeCleanupKeepsACarriedChildsScopedDiskInItsOwnTree|TestAnOrphanRootKeepsTheSandboxItsOldTreeLeft|TestTheOrphanSweepDeletesAChildsSandboxThatNoLiveTreeHolds|TestTheOrphanSweepMovesAWorkingChildsSandboxIntoTheTreeItIsIn|TestALaunchInTheChildsTreeKeepsThePodOfASandboxUnderTheChildsOwnKey|TestTheSweepKeepsTheSandboxOfAnIssueWhoseHomeIsTheTreeItIsLabelledWith|TestRetryWaitsForThePreviousTreesSandboxWithoutCharging|TestStaleTreeStartDoesNotWaitToRelabelTheCurrentSandbox|TestCarriedScopedCodexIssueWaitsForTheDestinationCacheBeforeRelabel|TestATreeCleanupForegroundDeletesEveryIssueSandboxAndItsVolume|TestATreeCleanupListsAgainUntilNoSandboxRemains|TestATreeCleanupListsAgainAfterAConflict|TestATreeCleanupThatFailedFinishesOnItsRetry'

tests() {
	local name=$1 re=$2
	(cd packages/daemon && go test ./internal/runtime/sandbox -count=1 -v -run "^($re)\$" >"$out/$name.log" 2>&1)
	local rc=$?
	local ran failed
	ran=$(grep -cE '^=== RUN   Test[A-Za-z]+$' "$out/$name.log")
	failed=$(grep -cE '^--- FAIL: Test[A-Za-z]+ ' "$out/$name.log")
	say "RESULT $name exit=$rc top-level-ran=$ran top-level-failed=$failed"
	if [ "$ran" = 0 ]; then
		say "UNKNOWN $name: no test ran"
		tail -20 "$out/$name.log" | sed "s/^/PWB $name | /"
	fi
	grep -E -- '--- (FAIL|PASS): ' "$out/$name.log" | sed "s/^/PWB $name | /"
	grep -E '^\s+[a-z_]+_test\.go:[0-9]+: ' "$out/$name.log" | head -60 | sed "s/^/PWB $name | /"
	grep -E '^(panic|FAIL|ok) ' "$out/$name.log" | sed "s/^/PWB $name | /"
}

restore() { git checkout -q -- "$pkg" && git diff --quiet -- "$pkg" || say "RESTORE FAILED"; }

control() {
	local name=$1 re=$2
	if ! git apply "$here/patches/$name.patch"; then
		say "RESULT $name: the patch did not apply"
		return
	fi
	say "applied $name: $(git diff --stat -- "$pkg" | tail -1)"
	tests "$name" "$re"
	restore
}

(cd packages/daemon && go test ./internal/runtime/sandbox -count=1 -timeout 15m -v >"$out/whole.log" 2>&1)
rc=$?
say "RESULT whole exit=$rc top-level-ran=$(grep -cE '^=== RUN   Test[A-Za-z0-9_]+$' "$out/whole.log") top-level-passed=$(grep -cE '^--- PASS: Test[A-Za-z0-9_]+ ' "$out/whole.log") top-level-failed=$(grep -cE '^--- FAIL: Test[A-Za-z0-9_]+ ' "$out/whole.log")"
grep -E -- '--- FAIL: ' "$out/whole.log" | sed 's/^/PWB whole | /'
grep -E '^\s+[a-z_]+_test\.go:[0-9]+: ' "$out/whole.log" | head -80 | sed 's/^/PWB whole | /'
grep -E '^(panic|FAIL|ok) ' "$out/whole.log" | sed 's/^/PWB whole | /'
grep -qE '^=== RUN' "$out/whole.log" || { say "UNKNOWN whole: no test ran"; tail -20 "$out/whole.log" | sed 's/^/PWB whole | /'; }

tests head "$new|$changed"

for f in cleanup.go sandbox.go relaunch.go; do cp "$here/red/$f" "$pkg/$f"; done
say "red: code of the test commit in place: $(git diff --stat -- "$pkg" | tail -1)"
tests red "$new|$changed"
restore

control B-always-keep 'TestTheSandboxOfAMovedChildWithNoTreeIsDeleted|TestTheSandboxOfAWaitingChildEndsWithItsWait|TestTheOrphanSweepDeletesAChildsSandboxThatNoLiveTreeHolds|TestATreeCleanupForegroundDeletesEveryIssueSandboxAndItsVolume'
control B-no-held 'TestAWorkerStillInTheOldTreeHoldsTheMovedChildsSandbox'
control B-own-key-needs-live 'TestAChildWaitingForItsSlotKeepsItsPodUnderItsOwnKey|TestTheSandboxOfAWaitingChildEndsWithItsWait|TestATreeCleanupKeepsTheSandboxOfAnIssueCarriedIntoItsOwnTree|TestOldTreeCleanupKeepsACarriedChildsScopedDiskInItsOwnTree'
control B-cleanup-deletes 'TestAMovedChildKeepsItsPodWhenItsOldTreeEnds|TestATreeCleanupKeepsTheSandboxOfAnIssueCarriedIntoItsOwnTree'
control B-no-take-back-refusal 'TestALaunchOfTheOldTreeDoesNotTakeTheMovedChildsSandboxBack|TestALaunchInTheChildsTreeKeepsThePodOfASandboxUnderTheChildsOwnKey'
control B-launch-ends-pod 'TestAMovedChildsLaunchInItsTreeKeepsItsPod|TestAnOrphanRootKeepsTheSandboxItsOldTreeLeft'
say "done"
