cd /legion/scratch/tmp/impl/judge-prog; E=//packages/envoy; export LEGION_REMOTE_TEST_SRC_BUNDLE=off
bash tools/mergeboth.sh judge-prog-b1 refs/keep/judge-prog-7a refs/keep/judge-prog-c11 "Join envoy-login as the judge with the cut in natslogin" || exit 1
bash tools/mergeboth.sh judge-prog-b2 refs/keep/judge-prog-b1 refs/keep/judge-prog-p7t5 "Join look 1 and the contacts of envoy-login" || exit 1
git -C ../w-lossj push -q origin refs/keep/judge-prog-b2:refs/heads/legion/INFRA-9351.wip-judge-prog-answers-3; echo "pushed $?"
git -C ../w-lossj rev-parse refs/keep/judge-prog-b1 refs/keep/judge-prog-b2
TITLE="part 7 B on 7 A and part 6" LINES_MAX=90 bash tools/run.sh b2 $(git -C ../w-lossj rev-parse refs/keep/judge-prog-b2) //:gazelle_test $E:go_vet_linux $E:go_vet_darwin $E/internal/cipher/natslogin:natslogin_test $E/internal/envoylogin:envoylogin_test $E/cmd/envoy-login:envoy-login_test $E/internal/cipher/natscallout:natscallout_postgres_test $E/internal/cipher/natscallout:natscallout_test_shard_1 $E/checks/subject-order:subject_order_test $E/cmd/cipherd:cipherd_test $(bash ../login-answer/apply.sh)
