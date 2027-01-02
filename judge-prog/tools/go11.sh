cd /legion/scratch/tmp/impl/judge-prog; E=//packages/envoy
STAT=6 bash tools/shipto.sh judge-prog-r4 refs/keep/judge-prog-join r4 r4.txt legion/INFRA-9351.wip-judge-prog-red-r4 || exit 1
TITLE="red 4 on the join" bash tools/run.sh r4 $(git -C ../w-lossj rev-parse refs/keep/judge-prog-r4) $E/cmd/cipherd:cipherd_envoy_login_test $E/cmd/cipherd:cipherd_envoy_login_pace_test $E/cmd/cipherd:cipherd_envoy_login_pace_frozen_test $E/cmd/cipherd:cipherd_envoy_login_pace_no_database_test
