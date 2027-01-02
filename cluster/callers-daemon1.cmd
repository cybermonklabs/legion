s=0
run() { go -C packages/daemon test ./internal/daemon -count=$1 -timeout 15m -run '^(TestALineWithAnIssueWhoseRankIsUnreadKeepsItsPlaces|TestTheBoot.*Rank.*|TestARunningDaemonFollowsTheRanks.*)$' -v 2>&1 | grep -aE '^(ok|FAIL|panic)|^ *--- (FAIL|PASS)|_test.go:[0-9]+:' | cut -c1-330 | sort | uniq -c | sort -rn | head -30; }
echo "== three times"; run 3
echo "== control: an unread issue is ranked last"
sed -i 's/if slices.Contains(named, unread.Issue) {/if false \&\& slices.Contains(named, unread.Issue) {/' packages/daemon/internal/dispatch/project_work.go; git diff --stat | tail -1
run 1; git checkout -q packages/daemon/internal/dispatch/project_work.go
echo "== the composed wake"
bun install --frozen-lockfile --ignore-scripts >/work/out/bun.log 2>&1 || tail -3 /work/out/bun.log
mapfile -t stamp < <(packages/envoy/scripts/nats-server-stamp.sh)
GOWORK=off go -C packages/envoy build "${stamp[@]}" -o /work/tmp/nats-server github.com/nats-io/nats-server/v2 || echo "no nats-server"
mkdir -p /work/tmp/js /work/out/composed; /work/tmp/nats-server -js -sd /work/tmp/js -a 127.0.0.1 -p 14222 >/work/out/nats.log 2>&1 & nats=$!
sleep 2; grep -c "Server is ready" /work/out/nats.log
composed() { LEGION_E2E_REPO_ROOT=$PWD LEGION_E2E_NATS_URL=nats://127.0.0.1:14222 LEGION_E2E_COMPOSED_EVIDENCE=/work/out/composed timeout 900 go -C packages/daemon test -tags e2e -v -count=1 -timeout 14m "${stamp[@]}" -run '^TestComposedOutsideScopedWakeReachesWorkerReceipt$' ./internal/daemon >/work/out/composed-$1.log 2>&1; echo "exit $?"
  grep -aE '^(ok|FAIL|panic)|^ *--- |_test.go:[0-9]+:' /work/out/composed-$1.log | cut -c1-500 | tail -12; }
composed real
echo "== control: the daemon asks for the held tasks at an address that Dispatch does not serve"
sed -i 's#"/held-tasks"#"/held-tasks-elsewhere"#' packages/daemon/internal/dispatch/task_workflow.go; git diff --stat | tail -1
composed control; git checkout -q packages/daemon/internal/dispatch/task_workflow.go; kill $nats
$BZ test --noshow_progress --keep_going --test_output=errors --local_test_jobs=6 //packages/daemon/internal/daemon:daemon_test_shard_49 //packages/daemon/internal/dispatch:all //:gazelle_test >/work/out/tests.log 2>&1 || s=1
grep -E '^//|^Executed|^ERROR' /work/out/tests.log
exit $s
