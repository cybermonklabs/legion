cd /legion/scratch/tmp/impl/judge-prog; E=//packages/envoy; export LEGION_REMOTE_TEST_SRC_BUNDLE=off
STAT=2 bash tools/shipto.sh judge-prog-p7t5 refs/keep/judge-prog-p7t4 p7/t5 p7t5.txt legion/INFRA-9351.wip-judge-prog-answers-2 || exit 1
TITLE="part 7 B step 2, the contacts" bash tools/run.sh p7t5 $(git -C ../w-lossj rev-parse refs/keep/judge-prog-p7t5) //:gazelle_test $E:go_vet_linux $E/internal/envoylogin:envoylogin_test
