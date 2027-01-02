cd /legion/scratch/tmp/impl/judge-prog; E=//packages/envoy; export LEGION_REMOTE_TEST_SRC_BUNDLE=off; B=legion/INFRA-9351.wip-judge-prog-red
STAT=2 bash tools/shipto.sh judge-prog-r3c refs/keep/judge-prog-c9 r3 r3.txt $B-r3c || exit 1
STAT=2 bash tools/shipto.sh judge-prog-r5 refs/keep/judge-prog-c9 r5 r5.txt $B-r5 || exit 1
TITLE="red 3 on the join" bash tools/run.sh r3c $(git -C ../w-lossj rev-parse refs/keep/judge-prog-r3c) --test-arg=-test.run='^(TestTheJudgeDecidesAsCipherDoes)$' $E/cmd/cipherd:cipherd_envoy_login_test
TITLE="red 5 on the join" bash tools/run.sh r5 $(git -C ../w-lossj rev-parse refs/keep/judge-prog-r5) --test-arg=-test.run='^(TestADifferenceIsFound)$' $E/cmd/cipherd:cipherd_envoy_login_test
