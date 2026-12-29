#!/usr/bin/env bash
# run.sh <storage commit> <shared commit> <older commit>: runs the harness in three releases, one after the other, over one directory of saved states.
# The checkout is the storage release. harness/shared holds the tree of the shared repair's release and harness/older the tree of the release before that.
# The commits only name the releases in the output.
set -euo pipefail
storage=$PWD APPROVAL_STATE_DIR=$(mktemp -d)
export APPROVAL_STATE_DIR APPROVAL_STORAGE_MIGRATION=$storage/packages/daemon/internal/store/migrations/20261229163244_readmitted_approval_step_key.up.sql
sha256sum "$APPROVAL_STORAGE_MIGRATION" "$storage"/harness/*.go "$storage"/harness/*.sh
runs() {
  local root=$1 commit=$2 tests=$3
  shift 3
  echo "== $tests at $commit"
  for file in approval_state "$@"; do cp "$storage/harness/${file}_harness_test.go" "$root/packages/daemon/internal/daemon/"; done
  (cd "$root/packages/daemon" && go test ./internal/daemon -run "^$tests" -count 1 -v)
}
runs "$storage" "$1" TestSaveTheStatesOfTwoApprovalsOwedInOneRun approval_sequence storage_release
runs "$storage/harness/shared" "$2" TestTheSharedRepairReleaseKeepsTheApprovalAfterTheStorageWayBack approval_sequence shared_release
runs "$storage/harness/older" "$3" TestTheReleaseBeforeTheSharedRepair older_release
sha256sum "$APPROVAL_STATE_DIR"/*
