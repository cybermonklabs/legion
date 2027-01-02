cd /legion/scratch/tmp/impl/judge-prog; E=//packages/envoy; export LEGION_REMOTE_TEST_SRC_BUNDLE=off
bash tools/treecommit.sh judge-prog-b8 refs/keep/judge-prog-b7 b8 b8.txt refs/keep/judge-prog-b7 || exit 1
C=$(git -C ../w-lossj rev-parse refs/keep/judge-prog-b8); git -C ../w-lossj diff --stat refs/keep/judge-prog-b7 $C | cat
for i in 1 2 3; do timeout 300 git -C ../w-lossj push -q -f origin $C:refs/heads/legion/INFRA-9351.wip-judge-prog-answers-4 && echo "pushed $C" && break; done
until grep -q 'TEST_EXIT=\|job ended' runs/run-b7.log runs/run-b7.console; do sleep 10; done
TITLE="7 B: the live tests of a copy that answers" LINES_MAX=150 bash tools/run.sh b8 $C //:gazelle_test $E:go_vet_linux $E/cmd/envoy-login:envoy-login_test $E/cmd/cipherd:cipherd_envoy_login_answers_test $E/cmd/cipherd:cipherd_envoy_login_outage_test $E/cmd/cipherd:cipherd_envoy_login_join_test $E/cmd/cipherd:cipherd_envoy_login_test $E/cmd/cipherd:cipherd_envoy_login_pace_test
