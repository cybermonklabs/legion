cd /legion/scratch/tmp/impl/judge-prog; E=//packages/envoy
STAT=3 bash tools/shipto.sh judge-prog-r5 refs/keep/judge-prog-join r5 r5.txt legion/INFRA-9351.wip-judge-prog-red-r5 || exit 1
TITLE="red 5 on the join" bash tools/run.sh r5 $(git -C ../w-lossj rev-parse refs/keep/judge-prog-r5) --test-arg=-test.run='^TestADifferenceIsFound$' $E/cmd/cipherd:cipherd_envoy_login_test
