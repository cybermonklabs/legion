cd /legion/scratch/tmp/impl/judge-prog; E=//packages/envoy; B=legion/INFRA-9351.wip-judge-prog-red
STAT=3 bash tools/shipto.sh judge-prog-c6 refs/keep/judge-prog-c5 c6 c6.txt legion/INFRA-9351.login-judge-program
for r in r1 r2 r3; do STAT=6 bash tools/shipto.sh judge-prog-$r refs/keep/judge-prog-c6 $r $r.txt $B-$r; done
s() { git -C ../w-lossj rev-parse refs/keep/judge-prog-$1; }
TITLE="red 1" bash tools/run.sh r1 $(s r1) --test-arg=-test.run='^(TestAJudgeAnswersNobody|TestAJudgesPoolsOnlyRead|TestAFailedLookKeepsTheProgramOutUntilItsCauseIsGone|TestTheGuideListsEachSettingOfTheProgram)$' $E/internal/cipher/natscallout:natscallout_test $E/internal/cipher/natslogin:natslogin_test $E/internal/envoylogin:envoylogin_test &
TITLE="red 2" bash tools/run.sh r2 $(s r2) --test-arg=-test.run='^(TestAJudgeAsksForNoOtherQueue|TestTheGuideListsEachSettingOfTheProgram|TestAJudgeStoresNothing)$' $E/internal/cipher/natscallout:natscallout_test $E/internal/envoylogin:envoylogin_test $E/cmd/cipherd:cipherd_envoy_login_test &
TITLE="red 3" bash tools/run.sh r3 $(s r3) --test-arg=-test.run='^TestTheJudgeDecidesAsCipherDoes$' $E/cmd/cipherd:cipherd_envoy_login_test &
TITLE="the stored faults apply" bash tools/run.sh c6 $(s c6) $(bash ../login-answer/apply.sh) $E:go_vet_linux &
wait
