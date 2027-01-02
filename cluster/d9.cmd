log=/proc/$PPID/fd/1; s=0
say() { tee -a $log; }
run() { local n=$1; shift; $BZ test --noshow_progress --keep_going --test_output=errors --flaky_test_attempts=2 --local_resources=cpu=96 "$@" >/work/out/$n.log 2>&1 || s=1
  { echo "== $n $(date -u +%T)"; grep -aE '^//|^Executed|^ERROR' /work/out/$n.log | grep -v ' PASSED in ' | head -60; echo "passed: $(grep -acE '^//.* PASSED in ' /work/out/$n.log)"
  grep -aE '^ *--- FAIL|^panic' /work/out/$n.log | cut -c1-200 | sort | uniq -c
  grep -aE '_test\.go:[0-9]+:|DATA RACE|ran past' /work/out/$n.log | grep -v ':1285:\|:1286:' | cut -c1-900 | sort | uniq -c | sort -rn | head -120; } | say; }
( cd packages/daemon && go build ./... && echo "go build: ok" &&
    go vet ./internal/dispatch/ ./internal/daemon/ ./internal/admit/ ./internal/api/ ./internal/blockers/ ./internal/record/ ./internal/intake/ ./cmd/legion/ && echo "go vet: ok" &&
    go vet -tags e2e ./internal/dispatch/ ./internal/daemon/ ./internal/admit/ ./cmd/legion/ && echo "go vet -tags e2e: ok"
  code=$?; echo "exit of build and vets: $code"; exit $code
) 2>&1 | grep --line-buffered -v 'go: downloading' | tee /work/out/own.log | say
[ "$(grep -c 'exit of build and vets: 0' /work/out/own.log)" = 1 ] || exit 1
D=//packages/daemon/internal/daemon
run first //packages/daemon/internal/api:all //packages/daemon/internal/dispatch:all $D:daemon_test $D:daemon_task_lifecycle_test $D:daemon_held_child_start_test $D:daemon_next_change_doors_test $D:daemon_admission_grant_test $D:composed_outside_verified_close_test $D:composed_subset_test //scripts:delivery_rank_admission_test //scripts:delivery_rank_cross_project_test
for t in delivery_rank_admission_test delivery_rank_cross_project_test; do mkdir -p /work/out/$t; cp -rL "$($BZ info bazel-testlogs 2>/dev/null)/scripts/$t/." /work/out/$t/; done
{ echo "== the command by hand"
$BZ build --noshow_progress //packages/daemon/cmd/legion:legion 2>&1 | tail -3; L=$($BZ cquery --noshow_progress --output=files //packages/daemon/cmd/legion:legion 2>/dev/null | head -1); L=$($BZ info execution_root 2>/dev/null)/$L
echo token-of-the-proof >/work/tmp/token
for args in "--since yesterday --dispatch-url http://127.0.0.1:9 --dispatch-token-file /work/tmp/token" "--since 2027-01-01T00:00:00Z --dispatch-url http://127.0.0.1:9 --dispatch-token-file /work/tmp/token" "--since 2027-01-01T00:00:00Z --dispatch-url ftp://x --dispatch-token-file /work/tmp/token"; do echo "$ legion rank-readers $args"; $L rank-readers $args 2>&1 | head -5; echo "exit ${PIPESTATUS[0]}"; done; } | say
echo "== release reads" | say; DELIVERY_RANK_STEPS=c-release-read-stale,c-release-read-clear,c-release-read-no-list DELIVERY_RANK_EVIDENCE_DIR=/work/out/rank timeout 1200 bash scripts/e2e/delivery-rank.sh --rollback >/work/out/release.log 2>&1 || s=1
{ tail -5 /work/out/release.log; grep -aE -A3 'legion rank-readers \(exit|--- (PASS|FAIL)|^FAIL' /work/out/release.log | cut -c1-500 | head -80; } | say
run rest //packages/contracts:all //:gazelle_test //:changelog_fragments_test //packages/daemon/cmd/legion:legion_test //packages/daemon/internal/admit:all //packages/daemon/internal/blockers:all //packages/daemon/internal/record:all //packages/daemon/internal/intake:all $D:daemon_held_shutdown_test $D:daemon_real_task_process_test $D:daemon_state_event_wire_test $D:daemon_task_launch_roles_test $D:daemon_stopped_helper_bound_test $D:daemon_tree_stop_test $D:daemon_session_park_stop_test $D:daemon_acceptance_brief_test $D:daemon_returned_implementer_test $D:daemon_retro_wait_test $D:daemon_task_agents_test $D:daemon_pod_update_orders_test
T=TestBlockedIssuesAreNotStartedAgainstScratchDispatch; logs=$($BZ info bazel-testlogs 2>/dev/null)/packages/daemon/internal/daemon
shard=$(grep -rl "\"$T\"" "$logs" --include=test.xml 2>/dev/null | head -1 | sed "s#^$logs/##;s#/.*##"); echo "== $T five times, in ${shard:-no shard}" | say
if [ -n "$shard" ]; then
  $BZ test --noshow_progress --runs_per_test=5 --local_test_jobs=5 --test_output=all --test_filter="^$T\$" $D:$shard >/work/out/five.log 2>&1 || s=1
  grep -aE "^//|^Executed|^--- (PASS|FAIL)" /work/out/five.log | cut -c1-160 | say
else s=1; fi
{ echo "== gazelle"; $BZ run --noshow_progress //:gazelle 2>&1 | tail -2; git status --short | head; } 2>&1 | say
exit $s
