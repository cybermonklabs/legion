#!/usr/bin/env bash
# end5.sh: once all5.sh is through: the commits with their messages, the quick run 25, and where cmd/cipherd compiles the whole run 26 and the stored faults
cd /legion/scratch/tmp/impl/login-answer; E=//packages/envoy; g() { git -C ../w-lossj "$@"; }
while p=$(pgrep -f 'all5.sh 4' | head -1); [ -n "$p" ]; do tail --pid="$p" -f /dev/null; done
g rev-parse -q --verify refs/keep/login-start-r7 || { echo "no row 7"; exit 1; }
bash finish5.sh || exit 1; c=$(g rev-parse refs/keep/login-start-f7)
TITLE="INFRA-9351 part 5: all of it, the quick labels" bash run.sh 25 "$c" $E/internal/cipher/store/signin:signin_test $E/internal/cipher/natslogin:natslogin_test $E/internal/cipher/identity/boot:boot_test $E/cmd/cipher-refgen:cipher-refgen_test $E/internal/ciphertoken:ciphertoken_test $E/internal/cipher/logindb:logindb_test $E/checks/subject-order:subject_order_test $E/cmd/cipherd:cipherd_test_shard_1 //:gazelle_test $(bash apply.sh)
grep 'FAILED\|PASSED in\|\.go:[0-9]*:[0-9]*: ' run-25.log | sort -u | cut -c1-200
grep -q 'cipherd_test_shard_1 .*PASSED' run-25.log || { echo "STOP: shard 1 is not green"; exit 1; }
bash faultcommits.sh refs/keep/login-start-0 refs/keep/login-start-f7 legion/INFRA-9351.wip-start-faults; rm -f fault-results.txt
TITLE="INFRA-9351 part 5: the whole of cmd/cipherd" bash run.sh 26 "$c" $E/cmd/cipherd:cipherd_test $E/cmd/cipherd:cipherd_loss_away_test $E/cmd/cipherd:cipherd_loss_door_test $E/cmd/cipherd:cipherd_loss_notes_test & bash faultruns.sh; wait
grep 'FAILED\|TIMEOUT\|PASSED in' run-26.log | sort -u | cut -c1-200
