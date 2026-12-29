#!/usr/bin/env bash
# run.sh <storage commit> <shared commit> <older commit>: runs the harness in three releases, one after the other, over one directory of saved states.
# The checkout is the storage release. harness/shared holds the tree of the shared repair's release and harness/older the tree of the release before that.
# The commits only name the releases in the output.
set -euo pipefail
storage=$PWD APPROVAL_STATE_DIR=$(mktemp -d)
export APPROVAL_STATE_DIR APPROVAL_STORAGE_MIGRATION=$storage/packages/daemon/internal/store/migrations/20261229163244_readmitted_approval_step_key.up.sql
sha256sum "$APPROVAL_STORAGE_MIGRATION" "$storage"/harness/*.go "$storage"/harness/*.sh
runs() {
  local root=$1 commit=$2 file=$3 test=$4
  echo "== $test at $commit"
  cp "$storage/harness/approval_state_harness_test.go" "$storage/harness/$file" "$root/packages/daemon/internal/daemon/"
  (cd "$root/packages/daemon" && go test ./internal/daemon -run "^$test\$" -count 1 -v)
}
runs "$storage" "$1" storage_release_harness_test.go TestSaveTheStatesOfTwoApprovalsOwedInOneRun
runs "$storage/harness/shared" "$2" shared_release_harness_test.go TestTheSharedRepairReleaseKeepsTheApprovalAfterTheStorageWayBack
runs "$storage/harness/older" "$3" older_release_harness_test.go TestTheReleaseBeforeTheSharedRepairLosesWhatItsWayBackRefuses
sha256sum "$APPROVAL_STATE_DIR"/*
