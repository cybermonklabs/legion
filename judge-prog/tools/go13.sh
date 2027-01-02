cd /legion/scratch/tmp/impl/judge-prog; E=//packages/envoy
STAT=3 bash tools/shipto.sh judge-prog-c8 refs/keep/judge-prog-join c8 c8.txt legion/INFRA-9351.wip-judge-prog-join || exit 1
C=$(git -C ../w-lossj rev-parse refs/keep/judge-prog-c8)
TITLE="the join, the guide's test" bash tools/run.sh c8 $C //:gazelle_test $E:go_vet_linux $E:go_vet_darwin $E/internal/envoylogin:envoylogin_test
