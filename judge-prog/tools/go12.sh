cd /legion/scratch/tmp/impl/judge-prog; E=//packages/envoy
STAT=6 bash tools/shipto.sh judge-prog-p7t3 refs/keep/judge-prog-p7t2 p7/t3 p7t3.txt legion/INFRA-9351.wip-judge-prog-answers-2 || exit 1
TITLE="part 7 B step 2, look 1" bash tools/run.sh p7t3 $(git -C ../w-lossj rev-parse refs/keep/judge-prog-p7t3) //:gazelle_test $E:go_vet_linux $E/internal/envoylogin:envoylogin_test $E/internal/cipher/natscallout:natscallout_postgres_test $E/internal/cipher/natscallout:natscallout_test_shard_1
