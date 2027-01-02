cd /legion/scratch/tmp/impl/judge-prog
STAT=25 bash tools/shipto.sh judge-prog-c5 c355dc7314771fcb3a764c90fa19009dab95e242 c5 c5.txt legion/INFRA-9351.login-judge-program
c=$(git -C ../w-lossj rev-parse refs/keep/judge-prog-c5); E=//packages/envoy
TITLE="the live tests of the judge" bash tools/run.sh c5 $c $E:go_vet_linux $E:go_vet_darwin //:gazelle_test $E/internal/envoylogin:envoylogin_test $E/cmd/cipherd:cipherd_envoy_login_test $E/cmd/cipherd:cipherd_envoy_login_pace_test $E/cmd/cipherd:cipherd_envoy_login_pace_frozen_test $E/cmd/cipherd:cipherd_envoy_login_pace_no_database_test
