#!/usr/bin/env bash
# run.sh <older commit>: runs the harness in three releases, one after the other, over one directory of saved states.
# The checkout is the storage release, RT_SECOND_ROOT the shared repair release, and <older commit> the release before that.
set -euo pipefail
storage=$PWD shared=$RT_SECOND_ROOT older=/work/older
export APPROVAL_STATE_DIR=/work/approval-states
export APPROVAL_STORAGE_MIGRATION=$storage/packages/daemon/internal/store/migrations/20261229163244_readmitted_approval_step_key.up.sql
mkdir -p "$APPROVAL_STATE_DIR"
git fetch -q --depth 1 "$(git remote get-url origin)" "$1"
git worktree add -q --detach "$older" FETCH_HEAD
sha256sum "$APPROVAL_STORAGE_MIGRATION" "$storage"/harness/*
runs() {
  local root=$1 file=$2 test=$3
  echo "== $test at $(git -C "$root" rev-parse HEAD)"
  cp "$storage/harness/approval_state_harness_test.go" "$storage/harness/$file" "$root/packages/daemon/internal/daemon/"
  (cd "$root/packages/daemon" && go test ./internal/daemon -run "^$test\$" -count 1 -v)
}
runs "$storage" storage_release_harness_test.go TestSaveTheStatesOfTwoApprovalsOwedInOneRun
runs "$shared" shared_release_harness_test.go TestTheSharedRepairReleaseKeepsTheApprovalAfterTheStorageWayBack
runs "$older" older_release_harness_test.go TestTheReleaseBeforeTheSharedRepairLosesWhatItsWayBackRefuses
sha256sum "$APPROVAL_STATE_DIR"/*
