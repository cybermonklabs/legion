#!/usr/bin/env bash
# runs18.sh: run 45, the time of one opening by its steps; then run 44, the three stored faults of part 14 by airlock-mutants.sh. Lines in runs18.out
cd /legion/scratch/tmp/impl/login-answer; exec > >(tee runs18.out) 2>&1; export LEGION_REMOTE_TEST_SRC_BUNDLE=off; g() { git -C ../w-lossj "$@"; }
until [ -n "$(g ls-remote origin refs/heads/legion/INFRA-9351.wip-part14-time2)" ]; do sleep 3; done
t=$(g rev-parse refs/keep/login-part14-time2); echo "times $t"
TITLE="INFRA-9351 part 14: how long the opening takes, has to fail" bash run.sh 45 "$t" '--test-arg=-test.run=^TestTheOpeningOfABurstIsMeasured$' //packages/envoy/internal/cipher/natscallout:natscallout_test_shard_1
grep -h ' sealed, \|of a processor each\|\.go:[0-9]*:[0-9]*: \|FAILED' run-45.log | sed 's/^.*queue_test.go:[0-9]*: //' | sort -u | cut -c1-240; grep -ohE '20270102T[0-9]{6}Z-[0-9a-f]{12}-[0-9a-f]{4}' run-45.console | head -1; echo "RUN45 END"
LEGION_REMOTE_TEST_OWN_ACCOUNT=1 "$LEGION_REMOTE_TEST" --ref "$(g rev-parse refs/keep/login-part14-main)" --cpus 8 --mem 32Gi --title "INFRA-9351: part 14's stored faults" --out "$PWD/run-44.log" \
  --script packages/envoy/scripts/airlock-mutants.sh nats-login-receipt-by-another-clock nats-session-path-request-without-a-time-as-1970 nats-login-one-room-for-both >run-44.console 2>&1; echo "run 44 exit $?"
grep -hE '^(PASS|FAIL|UNKNOWN|BASELINE)|mutants, |TEST_EXIT' run-44.log | cut -c1-300 | sort -u; grep -ohE '20270102T[0-9]{6}Z-[0-9a-f]{12}-[0-9a-f]{4}' run-44.console | head -1; echo "RUN44 END"
