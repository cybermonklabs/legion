#!/usr/bin/env bash
# usage: queue27.sh; the leaving migration of jg/lv/l2: push, the tests that failed (run lvn), then vets and the whole store suite (run lvu)
D=/legion/scratch/tmp/fd; eval "$(sed -n '/^unset GIT_DIR/,/^started()/p' $D/queue2.sh)"
L=$(cat $D/jg/lv/l2); rm -f $D/lvn.{sum,out,log} $D/lvu.{sum,out,log}
there $L scratch/INFRA-10507-w2-leave-key-fill
named lvn $L 'TestEveryKeyIsItsParents.*|TestAFilledMessagePassesLateCopiedProtectionThroughItsCanonicalEdges|TestACopyThatComesBeforeItsItemStaysClosedOrTakesItsKeys|TestARowWrittenBeforeItsTableIsStampedEndsWithTheLastKeys|TestACommentOnAFile.*|TestACopyWhoseItemNobodyFindsIsReadByNobody|TestEveryKeyFillIsTimedByOneRoot|TestKeyFillsFinishBlocksAndDearestRowsProject[1-8]|TestFixedKeysEndsPropagationAndTheStampLockThatOrdersIt|TestEachRowSecurityKeyCaseIsInOnePart|TestTheKeyFillFillsEveryStoredRowPart.|TestAnUnfilledRowTakesTheOldWritersUpdatesPart.'
echo "== lvn"; cut -c1-300 $D/lvn.sum
grep -aq 'PASSED' $D/lvn.sum || exit 1
many lvu $L $E:go_vet_linux $E:go_vet_darwin //:gazelle_test $S:store_test
echo "== lvu"; cut -c1-260 $D/lvu.sum
