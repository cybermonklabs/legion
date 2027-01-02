s=0
echo "== delivery-rank.sh --rollback"; DELIVERY_RANK_EVIDENCE_DIR=/work/out/rank timeout 2400 bash scripts/e2e/delivery-rank.sh --rollback >/work/out/rollback.log 2>&1; c=$?; [ $c = 0 ] || s=1; echo "exit $c"
tail -5 /work/out/rollback.log | cut -c1-300; grep -aE -A3 'legion rank-readers \(exit|^ *--- (PASS|FAIL)|^FAIL' /work/out/rollback.log | cut -c1-400 | head -80
echo "== the composed wake"
bun install --frozen-lockfile --ignore-scripts >/work/out/bun.log 2>&1 || tail -3 /work/out/bun.log
mapfile -t stamp < <(packages/envoy/scripts/nats-server-stamp.sh)
GOWORK=off go -C packages/envoy build "${stamp[@]}" -o /work/tmp/nats-server github.com/nats-io/nats-server/v2 || echo "no nats-server"
mkdir -p /work/tmp/js /work/out/composed; /work/tmp/nats-server -js -sd /work/tmp/js -a 127.0.0.1 -p 14222 >/work/out/nats.log 2>&1 & nats=$!
sleep 2; grep -c "Server is ready" /work/out/nats.log
LEGION_E2E_REPO_ROOT=$PWD LEGION_E2E_NATS_URL=nats://127.0.0.1:14222 LEGION_E2E_COMPOSED_EVIDENCE=/work/out/composed timeout 900 go -C packages/daemon test -tags e2e -v -count=1 -timeout 14m "${stamp[@]}" -run '^TestComposedOutsideScopedWakeReachesWorkerReceipt$' ./internal/daemon >/work/out/composed.log 2>&1 || s=1
grep -aE '^(ok|FAIL|panic)|^ *--- |_test.go:[0-9]+:' /work/out/composed.log | cut -c1-500 | tail -12; kill $nats
echo '== the tool and the pane on the changed fixtures'
(cd packages/claude-envoy && timeout 600 bun test tests/legion-tool.test.ts tests/legion-pane-mcp.test.ts) >/work/out/bun-tests.log 2>&1 || s=1; grep -aE '^ *[0-9]+ (pass|fail)|^\(fail\)' /work/out/bun-tests.log | head -20
T=TestBlockedIssuesAreNotStartedAgainstScratchDispatch
go -C packages/daemon test ./internal/daemon -count=10 -failfast -timeout 40m -run "^$T\$" -v > /work/out/full.log 2>&1 || s=1
grep -aE "^--- |^ok|^FAIL" /work/out/full.log
echo '== control: an issue whose rank is unread loses its place'
perl -0pi -e 's/behind\[before\] = append\(behind\[before\], key\)/_ = before/' packages/daemon/internal/record/admission_rank.go; git diff --stat | tail -1
go -C packages/daemon test ./internal/record ./internal/daemon -count=1 -timeout 15m -run '^(TestStartOrder|TestAFreedSlotIsGivenWhateverDispatchAnswersOfTheOrder|TestTheOrderOfABootWhileDispatchCanReadNone|TestARunningDaemonFollowsTheRanksWhileDispatchCanReadNoOrder)$' >/work/out/ctl-unread.log 2>&1; echo "exit $?"
grep -aE '^(ok|FAIL|panic)|^ *--- FAIL|declared|undefined' /work/out/ctl-unread.log | cut -c1-200 | head -20; git checkout -q packages/daemon/internal/record
exit $s
