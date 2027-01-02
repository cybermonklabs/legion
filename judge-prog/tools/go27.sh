cd /legion/scratch/tmp/impl/judge-prog; E=//packages/envoy; export LEGION_REMOTE_TEST_SRC_BUNDLE=off; mkdir -p empty
bash tools/treecommit.sh judge-prog-b5m 0452b13392e3ca3c72f68389f8095c9b6e9e0a0c empty b5m.txt refs/keep/judge-prog-b4a refs/keep/judge-prog-7a2 || exit 1
bash tools/treecommit.sh judge-prog-b5 refs/keep/judge-prog-b5m b5 b5.txt refs/keep/judge-prog-b5m || exit 1
C=$(git -C ../w-lossj rev-parse refs/keep/judge-prog-b5); git -C ../w-lossj diff --stat refs/keep/judge-prog-b5m $C | cat
for i in 1 2 3; do timeout 300 git -C ../w-lossj push -q origin $C:refs/heads/legion/INFRA-9351.wip-judge-prog-answers-4 && echo "pushed $C" && break; done
TITLE="7 B: the program answers, first compile" LINES_MAX=150 bash tools/run.sh b5 $C //:gazelle_test $E:go_vet_linux $E/internal/ciphertoken:ciphertoken_test $E/internal/cipher/natslogin:natslogin_test $E/internal/envoylogin:envoylogin_test $E/cmd/envoy-login:envoy-login_test $E/cmd/cipherd:cipherd_test_shard_1 $E/cmd/cipherd:cipherd_envoy_login_answers_test $E/cmd/cipherd:cipherd_envoy_login_test $E/cmd/cipherd:cipherd_connection_cut_test $E/cmd/cipherd:cipherd_nats_sets_test $(bash ../login-answer/apply.sh) | grep -v ' PASSED'
