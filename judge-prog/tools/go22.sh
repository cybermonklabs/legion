cd /legion/scratch/tmp/impl/judge-prog; E=//packages/envoy; export LEGION_REMOTE_TEST_SRC_BUNDLE=off
timeout 200 git -C ../w-lossj push -q origin refs/keep/judge-prog-c10:refs/heads/legion/INFRA-9351.login-judge-program; echo "login-judge-program to b4b094b9f488: $?"
bash tools/shipto.sh judge-prog-c11 refs/keep/judge-prog-c10 c11 c11.txt legion/INFRA-9351.wip-judge-prog-join || exit 1
bash tools/shipto.sh judge-prog-c11t refs/keep/judge-prog-c10 c11t c11t.txt legion/INFRA-9351.wip-judge-prog-red-c11 || exit 1
for i in $(seq 60); do grep -q 'attempt 1: pod\|cannot' runs/run-r5.console 2>/dev/null && break; sleep 5; done
TITLE="the logger and a missing address" LINES_MAX=90 bash tools/run.sh c11 $(git -C ../w-lossj rev-parse refs/keep/judge-prog-c11) //:gazelle_test $E:go_vet_linux $E:go_vet_darwin $E/internal/cipher/natslogin:natslogin_test $E/internal/envoylogin:envoylogin_test $E/cmd/envoy-login:envoy-login_test $E/cmd/cipherd:cipherd_test $(bash ../login-answer/apply.sh) &
for i in $(seq 360); do grep -q 'attempt 1: pod\|cannot' runs/run-c11.console 2>/dev/null && break; sleep 5; done
TITLE="red 6, the logger and a missing address" bash tools/run.sh c11t $(git -C ../w-lossj rev-parse refs/keep/judge-prog-c11t) --test-arg=-test.run='^(TestALoginLogsWhereItsProgramSays|TestALoginWithoutADatabaseNamesTheSetting)$' $E/internal/cipher/natslogin:natslogin_test
wait
