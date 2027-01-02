cd /legion/scratch/tmp/impl/judge-prog; E=//packages/envoy; export LEGION_REMOTE_TEST_SRC_BUNDLE=off
git -C ../w-lossj push -q origin refs/keep/judge-prog-p7t3:refs/heads/legion/INFRA-9351.wip-judge-prog-answers-2; echo "pushed $?"
TITLE="part 7 B step 2, look 1" bash tools/run.sh p7t3 $(git -C ../w-lossj rev-parse refs/keep/judge-prog-p7t3) //:gazelle_test $E:go_vet_linux $E/internal/envoylogin:envoylogin_test $E/internal/cipher/natscallout:natscallout_postgres_test $E/internal/cipher/natscallout:natscallout_test_shard_1
