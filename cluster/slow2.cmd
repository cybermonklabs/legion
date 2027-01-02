T=TestBlockedIssuesAreNotStartedAgainstScratchDispatch
go -C packages/daemon test ./internal/daemon -count=6 -failfast -timeout 40m -run "^$T\$" -v > /work/out/full.log 2>&1; s=$?
grep -aE "^--- |^ok|^FAIL" /work/out/full.log
exit $s
