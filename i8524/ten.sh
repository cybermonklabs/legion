#!/usr/bin/env bash
set -u
name=$1 ref=$2
l="/legion/scratch/tmp/i8524/job-$name.log"
"$LEGION_REMOTE_TEST" --ref "$ref" --bazel //packages/daemon/internal/daemon:daemon_test --test-arg '-test.run=^(TestAPersonCanStopAReopenedRootDuringItsArchitectsTurn|TestAForgedDispatchEventAppliesNothing|TestStateEventsGolden|TestTheOwedPassTimer|TestAClaudeCodePodMadeBeforeTheStateReadCredentialIsReplacedByAFloorRound|TestABootedDaemonTakesTheScopedIntakeAcrossAReconnect|TestAParkedTaskEndWhoseIssueIsGoneComesBackWithoutStoppingTheBootAndRunsAsAnyEndOfAGoneIssue|TestParentMoveOfADoneIssueKeepsTheCloseReadFailure|TestTheGoalCheckFollowsTheRootsLifecycle|TestTheDaemonEndsAnExpiredOrARefusedNotice|TestNoDaemonHearsAReportOfAFailedRoleMessage)$' --test-arg -test.v > "$l" 2>&1
echo "$name exit $?"
grep -oE '^Executed .*|legion-remote-test: (exit|job builds).{0,160}' "$l"
f=$(grep -ohE '/legion/scratch/tmp/legion-remote-test-[^ ]+\.log' "$l" | head -1)
tr -d '\026' < "$f" | grep -E '^--- (FAIL|PASS)|cap [0-9]+ s' | sort -u | cut -c1-220
