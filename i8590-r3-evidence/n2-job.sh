set -uo pipefail
printf 'N2_HEAD=%s\n' "$(git rev-parse HEAD)"
export N2_OVERLAYS="$(mktemp -d "$TMPDIR/n2-overlays.XXXXXX")"
python3 - "$PWD" "$N2_OVERLAYS" <<'PY'
import json
import pathlib
import sys

repo, out = map(pathlib.Path, sys.argv[1:])

def overlay(name, relative, before, after):
    source = (repo / 'packages/envoy' / relative).resolve()
    text = source.read_text()
    assert text.count(before) == 1, (name, text.count(before))
    replacement = out / (name + '.go.txt')
    replacement.write_text(text.replace(before, after, 1))
    (out / (name + '.json')).write_text(json.dumps({
        'Replace': {str(source): str(replacement.resolve())}
    }))

bus_defer = '\tctx, cancel := serviceboot.FromStop(context.Background(), c.stopCh)\n\tdefer cancel()\n'
bus_omit = '\tctx, cancel := serviceboot.FromStop(context.Background(), c.stopCh)\n\t_ = cancel\n'
store_defer = '\tctx, cancel := serviceboot.FromStop(context.Background(), s.stopped)\n\tdefer cancel()\n'
store_omit = '\tctx, cancel := serviceboot.FromStop(context.Background(), s.stopped)\n\t_ = cancel\n'

overlay('rec-no-cleanup', 'internal/bus/recovery.go', bus_defer, bus_omit)
overlay(
    'install-no-cleanup', 'internal/bus/nats.go',
    '\t\terr := c.ensureStreamReported(ctx, ctx, nc, js, atStart)\n\t\tcancel()\n',
    '\t\terr := c.ensureStreamReported(ctx, ctx, nc, js, atStart)\n\t\t_ = cancel\n',
)
overlay('keeper-no-cleanup', 'internal/bus/keeper.go', bus_defer, bus_omit)
follow = '\treturn c.readDeployedSubjects('
overlay('follow-no-cleanup', 'internal/bus/nats.go', bus_defer + follow, bus_omit + follow)
retry = '\tresult, err := s.attemptRepair(ctx)\n'
overlay('retry-no-cleanup', 'internal/session/known.go', store_defer + retry, store_omit + retry)
opened = '\tif err := watcher.WaitComplete(ctx); err != nil {\n'
overlay('opened-no-cleanup', 'internal/session/known.go', store_defer + opened, store_omit + opened)
overlay(
    'fromstop-no-wait', 'internal/serviceboot/serviceboot.go',
    '\treturn ctx, func() {\n\t\tcancel()\n\t\t<-done\n\t}\n}',
    '\treturn ctx, func() {\n\t\tcancel()\n\t}\n}',
)
PY
fail=0
pos() { go -C packages/envoy test "$1" -run "$2" -count=10 -v -timeout=600s > "$N2_OVERLAYS/pos-$3.out" 2>&1; rc=$?; echo "NORMAL $3 exit=$rc passes=$(grep -cE '^--- PASS: ' "$N2_OVERLAYS/pos-$3.out") fails=$(grep -cE -- '--- FAIL' "$N2_OVERLAYS/pos-$3.out")"; [ $rc -eq 0 ] || fail=1; }
run() { name=$1 pkg=$2 sel=$3 want=$4; go -C packages/envoy test -overlay "$N2_OVERLAYS/$name.json" "$pkg" -run "$sel" -count=10 -v -timeout=600s > "$N2_OVERLAYS/$name.out" 2>&1; rc=$?; hits=$(grep -c -- "$want" "$N2_OVERLAYS/$name.out"); build=$(grep -c 'build failed\|setup failed\|panic:' "$N2_OVERLAYS/$name.out"); if [ $rc -ne 0 ] && [ "$hits" -ge 10 ] && [ "$build" -eq 0 ]; then echo "CONTROL $name FAILED AS WANTED (exit $rc, assertion in $hits of 10 runs)"; else echo "CONTROL $name DID NOT FAIL AS WANTED (exit $rc, hits $hits, build $build)"; fail=1; fi; grep -m1 -- "$want" "$N2_OVERLAYS/$name.out" | cut -c1-200; }
pos ./internal/bus '^(TestAClosedStopEndsRecoveryWithoutLeavingItsStopAdapter|TestAnOwningClientsInstallLeavesNoStopAdapterWhileTheClientRuns|TestAKeeperPassLeavesNoStopAdapterWhileTheClientRuns|TestASubjectsFollowReadLeavesNoStopAdapterWhileTheClientRuns)$' bus
pos ./internal/session '^(TestAKnownSessionRepairAttemptLeavesNoStopAdapterWhileTheStoreRuns|TestAKnownSessionOpenWaitLeavesNoStopAdapterWhileTheStoreRuns)$' session
pos ./internal/serviceboot '^TestFromStopEndsAtParentStopOrCleanup$' serviceboot
pos ./internal/goroutinetest '^TestStartedByFindsWhatAFunctionStartedFromOneGoroutineUntilItReturns$' goroutinetest
run rec-no-cleanup ./internal/bus '^TestAClosedStopEndsRecoveryWithoutLeavingItsStopAdapter$/^already_healthy_with_stop_open$' 'recovery returned with a stranded stop adapter'
run install-no-cleanup ./internal/bus '^TestAnOwningClientsInstallLeavesNoStopAdapterWhileTheClientRuns$' 'the call returned with a stranded stop adapter'
run keeper-no-cleanup ./internal/bus '^TestAKeeperPassLeavesNoStopAdapterWhileTheClientRuns$' 'the call returned with a stranded stop adapter'
run follow-no-cleanup ./internal/bus '^TestASubjectsFollowReadLeavesNoStopAdapterWhileTheClientRuns$' 'the call returned with a stranded stop adapter'
run retry-no-cleanup ./internal/session '^TestAKnownSessionRepairAttemptLeavesNoStopAdapterWhileTheStoreRuns$' 'the call returned with a stranded stop adapter'
run opened-no-cleanup ./internal/session '^TestAKnownSessionOpenWaitLeavesNoStopAdapterWhileTheStoreRuns$' 'the call returned with a stranded stop adapter'
run fromstop-no-wait ./internal/serviceboot '^TestFromStopEndsAtParentStopOrCleanup$' "cleanup returned while FromStop's helper was still held"
echo "N2 EXIT $fail"
exit $fail
