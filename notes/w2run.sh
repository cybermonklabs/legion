#!/usr/bin/env bash
# usage: w2run.sh <commit>; waits until the lock rule's Job is placed, pushes the commit, and runs the named store tests there.
unset GIT_DIR GIT_INDEX_FILE; D=/legion/scratch/tmp/fd; G=/legion/repos/github.com/cybermonklabs/legion/.git; C=$1
for i in $(seq 1 90); do grep -qE 'placed the Job|exit [0-9]+:|refused' $D/lk1.out && break; sleep 10; done
timeout 420 git --git-dir=$G push origin +$C:refs/heads/scratch/INFRA-10507-w2-queues 2>&1 | tail -2
cd /legion/workspaces/cybermonklabs/legion/infra-10507
bash $D/again.sh w2a bash -c '"$LEGION_REMOTE_TEST" "$@" > '$D'/w2a.out 2>&1' _ --ref $C --out $D/w2a.log --bazel //packages/envoy/internal/dispatch/store:store_test_shard_1 --test-arg -test.v --test-arg '-test.run=^(TestContentRowSecurityMigrationMatchesRegistry|TestTheDatabaseHoldsWhatTheGeneratorRenders|TestNewestSchemaPropagationFunctionsMatchFinalStageByteForByte|TestAnEarlierReleasesKeyFillPassesOverTheDroppedQueue|TestInstalledStampAndPredecessorAgreeWithQuery|TestPrimaryKeyStampReadsPreservePredecessorLocks|TestThisChangesMigrationsTakeNoAccessExclusiveLockOnAHeldRelation|TestEachKeyFunctionHasOnePlanOrAReason|TestNoLaterFileTakesTheSettingsOfAKeyFunction)$'
tail -2 $D/w2a.out | cut -c1-200; grep -a 'run record receipt' $D/w2a.out | tail -1 | cut -c1-200; grep -aE '^(--- |ok|PASS|FAIL)|(PASSED|FAILED)|\.go:[0-9]+:[0-9]+:' $D/w2a.log | cut -c1-200 | head -60
