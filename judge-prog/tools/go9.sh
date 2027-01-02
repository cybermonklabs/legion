cd /legion/scratch/tmp/impl/judge-prog; E=//packages/envoy
STAT=6 bash tools/shipto.sh judge-prog-p7t1 refs/keep/judge-prog-join p7/t1 p7t1.txt legion/INFRA-9351.wip-judge-prog-answers || exit 1
TITLE="part 7 B step 1" bash tools/run.sh p7t1 $(git -C ../w-lossj rev-parse refs/keep/judge-prog-p7t1) //:gazelle_test $E:go_vet_linux $E/cmd/cipherd:cipherd_envoy_login_answers_test
