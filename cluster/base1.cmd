s=0; T='^(TestABlockerThatFinishesWakesTheWorkerThatIsNotStopped|TestAnEditPreparedBeforeARecoveryRecordedTheIssueIsFollowed|TestAnEditOfARecoveredIssuesRepositoryIsFollowedOnceGitHubAnswers|TestAHandedOverChildKeepsItsArchitectsSession|TestAWaitWhose.*)$'
run() { echo "== $1"; go -C packages/daemon test ./internal/daemon -vet=off -count=2 -timeout 25m -run "$T" -v >/work/out/$1.log 2>&1; grep -aE '^ *--- |^ok|^FAIL|^panic' /work/out/$1.log | cut -c1-200; }
run head
git checkout -q 1312523ae3d9d65067d886e5116c4f92905d9d96 && run callers
git checkout -q 0ee247d02530ed1451bf01505536115a34993cb5 && run base
exit 0
