cd /legion/scratch/tmp/impl/judge-prog; N=//packages/envoy/internal/cipher/natscallout
bash tools/ship.sh judge-prog-2a 630f1f51ca12cdd9093be4304d8a9e879760009e tree2 2.txt 2a
TITLE="judge, silent service" bash tools/run.sh 2a $(git -C ../w-lossj rev-parse refs/keep/judge-prog-2a) '--test-arg=-test.run=^(TestAJudgeAnswersNobody|TestAJudgeSeesEachQuestionOnce|TestAJudgeWaitsForItsQueue|TestAJudgeAsksForNoOtherQueue|TestLoginLevelLoop.*|TestADecisionIsLogged.*)$' $N:natscallout_test_shard_1
