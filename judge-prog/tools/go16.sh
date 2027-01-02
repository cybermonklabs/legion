cd /legion/scratch/tmp/impl/judge-prog; E=//packages/envoy; export LEGION_REMOTE_TEST_SRC_BUNDLE=off
STAT=2 bash tools/shipto.sh judge-prog-c10 refs/keep/judge-prog-c9 c10 c10.txt legion/INFRA-9351.wip-judge-prog-join || exit 1
TITLE="the join, the list of settings" bash tools/run.sh c10 $(git -C ../w-lossj rev-parse refs/keep/judge-prog-c10) //:gazelle_test $E:go_vet_linux $E/internal/envoylogin:envoylogin_test
