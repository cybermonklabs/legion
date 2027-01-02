#!/usr/bin/env bash
# runs5.sh: part 5's last commit pushed, run 25 (quick labels), then run 26 (the whole of cmd/cipherd) and each rewritten stored fault; every line also in runs5.out
cd /legion/scratch/tmp/impl/login-answer; exec > >(tee runs5.out) 2>&1; E=//packages/envoy; g() { git -C ../w-lossj "$@"; }; c=630f1f51ca12cdd9093be4304d8a9e879760009e
g push -q -f origin "$c:refs/heads/legion/INFRA-9351.wip-start-final"; echo "push $? $c"; bash savetools.sh
TITLE="INFRA-9351 part 5: all of it, the quick labels" bash run.sh 25 "$c" $E/internal/cipher/store/signin:signin_test $E/internal/cipher/natslogin:natslogin_test $E/internal/cipher/identity/boot:boot_test $E/cmd/cipher-refgen:cipher-refgen_test $E/internal/ciphertoken:ciphertoken_test $E/internal/cipher/logindb:logindb_test $E/checks/subject-order:subject_order_test $E/cmd/cipherd:cipherd_test_shard_1 //:gazelle_test $(bash apply.sh)
grep 'FAILED\|PASSED in\|\.go:[0-9]*:[0-9]*: ' run-25.log | sort -u | cut -c1-200
grep -q 'cipherd_test_shard_1 .*PASSED' run-25.log || { echo "RUNS5 STOP: shard 1 is not green"; exit 1; }
bash faultcommits.sh refs/keep/login-start-0 $c legion/INFRA-9351.wip-start-faults; rm -f fault-results.txt
TITLE="INFRA-9351 part 5: the whole of cmd/cipherd" bash run.sh 26 "$c" $E/cmd/cipherd:cipherd_test $E/cmd/cipherd:cipherd_loss_away_test $E/cmd/cipherd:cipherd_loss_door_test $E/cmd/cipherd:cipherd_loss_notes_test & r=$!
bash faultruns.sh; wait $r; grep 'FAILED\|TIMEOUT\|PASSED in' run-26.log | sort -u | cut -c1-200; bash savetools.sh; echo "RUNS5 END"
