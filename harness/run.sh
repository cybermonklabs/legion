#!/usr/bin/env bash
# run.sh <storage commit> <shared commit> <older commit>: runs the harness in three releases, one after the other, over one directory of saved states.
# The checkout is the storage release. harness/shared holds the tree of the shared repair's release and harness/older the tree of the release before that.
# The commits only name the releases in the output.
set -euo pipefail
storage=$PWD APPROVAL_STATE_DIR=$(mktemp -d)
export APPROVAL_STATE_DIR APPROVAL_STORAGE_MIGRATION=$storage/packages/daemon/internal/store/migrations/20261230125723_readmitted_approval_step_key.up.sql
sha256sum "$APPROVAL_STORAGE_MIGRATION" "$storage"/harness/*.go "$storage"/harness/*.sh
runs() {
  local root=$1 commit=$2 tests=$3
  shift 3
  echo "== $tests at $commit"
  for file in approval_state "$@"; do cp "$storage/harness/${file}_harness_test.go" "$root/packages/daemon/internal/daemon/"; done
  (cd "$root/packages/daemon" && go test ./internal/daemon -run "^$tests" -count 1 -v)
}
older=TestSaveTheStartThatHoldsAnApprovalItDoesNotName newer=TestAStartOfAnOlderReleaseLosesNoApprovalThatItDoesNotName
APPROVAL_RELEASE=shared runs "$storage/harness/shared" "$2" $older older_start
APPROVAL_RELEASE=older runs "$storage/harness/older" "$3" $older older_start
runs "$storage" "$1" $newer approval_sequence older_start_read
wrapper=$storage/packages/daemon/internal/daemon/kept_task_store.go rule='if !d.ConfirmedAt.IsZero() && claim.IsTreeArchitect('
[ "$(grep -cF "$rule" "$wrapper")" = 1 ]
cp "$wrapper" "$APPROVAL_STATE_DIR/kept_task_store"
sed -i 's/if !d\.ConfirmedAt\.IsZero() && claim\.IsTreeArchitect(/if false \&\& !d.ConfirmedAt.IsZero() \&\& claim.IsTreeArchitect(/' "$wrapper"
if red=$(runs "$storage" "$1, with a planted fault: a confirmation gives nothing back" $newer approval_sequence older_start_read 2>&1); then
  echo "NOT CAUGHT: the planted fault passes"; exit 1
fi
cp "$APPROVAL_STATE_DIR/kept_task_store" "$wrapper"
rm "$APPROVAL_STATE_DIR/kept_task_store"
grep -a '^ *--- \|_test.go:[0-9]*: the approvals' <<<"$red"
[ "$(grep -ac '^ *--- FAIL: .*/.*sent_' <<<"$red")" = 12 ] && [ "$(grep -ac '^ *--- PASS: .*/.*nothing_to_say' <<<"$red")" = 6 ] ||
  { echo "NOT CAUGHT: the 12 cases that confirm the start do not all fail, or one of the 6 that retire it does"; exit 1; }
echo "== the planted fault is caught by each of the 12 cases that confirm the start"
taken=TestSaveTheStartThatWasTakenBack tells=TestAStartThatAnOlderReleaseTookBackLosesNoApproval whole=$APPROVAL_STORAGE_MIGRATION
APPROVAL_RELEASE=shared runs "$storage/harness/shared" "$2" $taken older_start
APPROVAL_RELEASE=older runs "$storage/harness/older" "$3" $taken older_start
runs "$storage" "$1" $tells approval_sequence older_start_read
export APPROVAL_STORAGE_MIGRATION=$APPROVAL_STATE_DIR/without_the_insert.sql
python3 -I - "$whole" "$APPROVAL_STORAGE_MIGRATION" <<'P'
import re, sys
text, planted = re.subn(r"\ninsert into readmitted_approvals .*?;(?=\n)", "", open(sys.argv[1]).read(), flags=re.S)
assert planted == 1, planted
open(sys.argv[2], "w").write(text)
P
if red=$(runs "$storage" "$1, with a planted fault: the upgrade gives a taken back start no row" $tells approval_sequence older_start_read 2>&1); then
  echo "NOT CAUGHT: the planted fault of the upgrade passes"; exit 1
fi
rm "$APPROVAL_STORAGE_MIGRATION"
export APPROVAL_STORAGE_MIGRATION=$whole
grep -a '^ *--- \|_test.go:[0-9]*: the architect hears' <<<"$red" | cut -c1-240
[ "$(grep -ac '^ *--- FAIL: .*/' <<<"$red")" = 6 ] || { echo "NOT CAUGHT: not all 6 cases of a start that was taken back fail"; exit 1; }
echo "== the planted fault of the upgrade is caught by each of the 6 cases"
runs "$storage" "$1" TestSaveTheStatesOfTwoApprovalsOwedInOneRun approval_sequence storage_release
runs "$storage/harness/shared" "$2" TestTheSharedRepairReleaseKeepsTheApprovalAfterTheStorageWayBack approval_sequence shared_release
runs "$storage/harness/older" "$3" TestTheReleaseBeforeTheSharedRepair older_release
sha256sum "$APPROVAL_STATE_DIR"/*
