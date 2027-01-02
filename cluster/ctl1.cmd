cd packages/daemon
go test -c -o /dev/null ./internal/record >/dev/null 2>&1
run() { # name package... regex
  n=$1; re=$2; shift 2
  git diff --stat | tail -1
  go test "$@" -count=1 -timeout 15m -run "$re" > /work/out/ctl-$n.log 2>&1; echo "== $n: exit $?"
  grep -aE '^(ok|FAIL|panic)|^ *--- FAIL|undefined|cannot|declared' /work/out/ctl-$n.log | cut -c1-200 | head -${MAXL:-14}
  git checkout -q .
}
D='^(TestAFreedSlotIsGivenWhateverDispatchAnswersOfTheOrder|TestWhatADaemonWithoutAnOrderStartsByEachAnswer|TestTheReader.*|TestTheOrderOfABootWhileDispatchCanReadNone|TestARunningDaemonFollowsTheRanksWhileDispatchCanReadNoOrder|TestAdmission.*DispatchStopsAnswering|TestARootThatArrives.*|TestEachPass.*|TestAFreeSlotIsGivenWhatever.*|TestTheRanksAndTheNextOrder.*|TestAnOlderOrder.*|TestAStartGivesNoSlot.*|TestAFailedReadLeaves.*)$'
export MAXL=14
run none "$D" ./internal/daemon ./internal/admit
echo "# 1 an unread rank goes last"
perl -0pi -e 's/\t\tcase unread:\n\t\t\tbehind\[before\] = append\(behind\[before\], key\)\n//' internal/record/admission_rank.go
run unread-last "$D|^TestStartOrder$" ./internal/daemon ./internal/record
echo "# 2 a read without an order takes the order out of force"
perl -0pi -e 's/\tkept := \*state\.Decision\n/\tif reason != "" {\n\t\tstate.Unread = a.unreadFor(nil, reason)\n\t\treturn true, a.putRankState(ctx, tx, state)\n\t}\n\tkept := *state.Decision\n/' internal/admit/rank.go
run displaced "$D" ./internal/daemon ./internal/admit
echo "# 3 a read without an order wakes no reader"
perl -0pi -e 's/case w\.rankWake <- struct\{\}\{\}:/case <-ctx.Done():/' internal/daemon/rank_order.go
run no-reader "$D" ./internal/daemon
echo "# 4 a read at the revision in force is ignored"
perl -0pi -e 's/counted && work\.Revision < stored\.Revision\(\)/counted \&\& work.Revision <= stored.Revision()/' internal/admit/rank.go
run same-revision "$D" ./internal/daemon ./internal/admit
echo "# 5 an event at an older revision is taken"
perl -0pi -e 's/if stored := state\.Decision; stored\.Keys\(\) != nil && order\.Revision <= stored\.Revision\(\)/if stored := state.Decision; stored.Keys() == nil \&\& order.Revision < 0/' internal/admit/rank.go
run older-event '.' ./internal/admit
echo "# 6 no route is a read that failed"
perl -0pi -e 's/case dispatch\.NoRouteAtV2\(err\):/case dispatch.NoRouteAtV2(nil):/' internal/daemon/rank_order.go
run no-route "$D" ./internal/daemon
exit 0
