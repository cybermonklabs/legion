s=0; T='^(TestABlockerThatFinishesWakesTheWorkerThatIsNotStopped|TestAWaitWhose.*|TestAHandedOverChildKeepsItsArchitectsSession|TestBlockedIssuesAreNotStartedAgainstScratchDispatch)$'
go -C packages/daemon vet ./internal/workflow ./internal/admit ./internal/daemon ./internal/api || s=1
echo "== the waits, the handed-over child, the slow test"
go -C packages/daemon test ./internal/daemon -vet=off -count=5 -timeout 45m -run "$T" -v >/work/out/fix.log 2>&1 || s=1; grep -aE '^--- |^ok|^FAIL|^panic' /work/out/fix.log | cut -c1-200 | sort | uniq -c | sort -rn | head -40
echo "== workflow, admit, api"
go -C packages/daemon test ./internal/workflow ./internal/admit ./internal/api -vet=off -count=1 -timeout 30m >/work/out/three.log 2>&1 || s=1; grep -aE '^(ok|FAIL|panic)|^ *--- FAIL' /work/out/three.log | cut -c1-220 | head -40
exit $s
