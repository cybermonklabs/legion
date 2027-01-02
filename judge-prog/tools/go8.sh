cd /legion/scratch/tmp/impl/judge-prog; E=//packages/envoy
STAT=6 bash tools/shipto.sh judge-prog-r3b refs/keep/judge-prog-join r3 r3.txt legion/INFRA-9351.wip-judge-prog-red-r3b || exit 1
TITLE="red 3 on the join" bash tools/run.sh r3b $(git -C ../w-lossj rev-parse refs/keep/judge-prog-r3b) --test-arg=-test.run='^TestTheJudgeDecidesAsCipherDoes$' $E/cmd/cipherd:cipherd_envoy_login_test
