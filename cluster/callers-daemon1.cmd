s=0
run() { go -C packages/daemon test ./internal/daemon -count=$1 -timeout 15m -run '^(TestALineWithAnIssueWhoseRankIsUnreadKeepsItsPlaces|TestTheBoot.*Rank.*|TestARunningDaemonFollowsTheRanks.*)$' -v 2>&1 | grep -aE '^(ok|FAIL|panic)|^ *--- (FAIL|PASS)|_test.go:[0-9]+:' | cut -c1-330 | sort | uniq -c | sort -rn | head -30; }
echo "== three times"; run 3
echo "== control: an unread issue is ranked last"
sed -i 's/if slices.Contains(named, unread.Issue) {/if false \&\& slices.Contains(named, unread.Issue) {/' packages/daemon/internal/dispatch/project_work.go; git diff --stat | tail -1
run 1; git checkout -q packages/daemon/internal/dispatch/project_work.go
$BZ test --noshow_progress --keep_going --test_output=errors --local_test_jobs=6 //packages/daemon/internal/daemon:daemon_test_shard_49 //packages/daemon/internal/dispatch:all //:gazelle_test >/work/out/tests.log 2>&1 || s=1
grep -E '^//|^Executed|^ERROR' /work/out/tests.log
exit $s
