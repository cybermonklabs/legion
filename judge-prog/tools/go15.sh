cd /legion/scratch/tmp/impl/judge-prog; E=//packages/envoy
STAT=5 bash tools/shipto.sh judge-prog-c9 refs/keep/judge-prog-c8 c9 c9.txt legion/INFRA-9351.wip-judge-prog-join || exit 1
C=$(git -C ../w-lossj rev-parse refs/keep/judge-prog-c9)
TITLE="the join, its last repairs" bash tools/run.sh c9 $C //:gazelle_test $E:go_vet_linux $E:go_vet_darwin $E/internal/envoylogin:envoylogin_test $E/internal/cipher/config:config_test $E/internal/cipher/settingsfields:settingsfields_test $E/cmd/envoy-login:envoy-login_test $(bash ../login-answer/apply.sh) //docs/site:broker_reference_test //docs/site:broker_refusals_test
