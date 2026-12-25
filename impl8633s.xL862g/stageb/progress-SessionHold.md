# SessionHold progress (f-resolver part 2), workspace /legion/scratch/tmp/ws-hold

Paused at Main's request, 2026-12-24 ~17:3xZ. Scratch: /legion/scratch/tmp/tmp.7BCA2wMe8o
(remote-cmd.sh and remote-controls.sh run commands and control batches in builds Jobs; staging
timeouts raised to 1200 s).

## Commits (local wip, on e0f6bc98)
- nvpomotl 9a4e2695: part 2 restored after the pod loss from the staged remote4 diff
  (gs://theorem-build-io/in/legion/INFRA-8633/rgt-diff-03636cec65521a0c) plus the Stage A test's
  alert filter. Pushed as push-nvpomotllkot.
- lrtwpnmr 3c3b1505: rebuild markers wait for the held session's release (Main's option a). Push
  push-lrtwpnmrtzsp was running when I paused; read /legion/scratch/tmp/tmp.7BCA2wMe8o/push2.exit
  and push2.log.
- oynuqqkk d6892f1e: the mailbox filler writes until the stream refuses (fixes
  TestQueuedWritesEnterTheHoldWhenItsCauseBegins' setup), TestTheHoldSurvivesARestartAndATakeover
  checks hold_at against the hold's start (so hold-at-not-checkpointed fails it), and
  TestAHookRegisteredTwiceFailsTheServicesStart retires through the head context it registered
  (it panicked on a fresh HeadContext). Local only, not pushed.

## Rebuild-marker change (store/recovery.go lines Main asked to name)
- recovery.go:394-396: `Held(sid string) bool` added to RebuildArm with its doc.
- recovery.go:501-503: storeInRegistered's doc says held sessions are skipped.
- recovery.go:512: `|| arm.Held(key.Session)` added to the skip condition. No other change to the loop.
- restore_live_test.go:112: `func (a *partitionArm) Held(string) bool { return false }`.
- scan: Partition.Held (hold.go), oweHeld/oweRetention/rebuildCompletes, drainMarkers writes owed
  markers in order before later copies; owed gains `markers []store.Marker`, stored first by
  Partition.store; Activate, recoverInPlace and RebuildStep record owed markers after
  StartRebuild/Step; routed.go TakeGone/TakeRetentionGap record retention gaps.
- Test row: TestHoldCausesAreReDerivedAtActivation/"a restore's rebuild markers wait for the held
  session's release" (ReidentifyNotifications at a restart while held).
- Controls: held-rebuild-markers-into-held-session, held-rebuild-markers-dropped.
- Known limit: owed markers are in memory; a restart after the rebuild's checkpoint and before the
  release loses them (no stored field carries them). Ask Main/architect.

## Results seen (builds Jobs, code before the rebuild-marker change)
- service package (-v): 11 of 13 new tests pass (times 4.7-16.7 s); TestQueuedWrites failed in
  setup (fixed in d6892f1e); TestAPendingSession passed 21.11 s; TestAHookRegisteredTwice panicked
  (fixed in d6892f1e); TestADrainCatchesUp: read gsvc.log. TestADrainingOrDisconnected passes.
- scan package whole: 60 pass, 1 FAIL: TestThePartitionCopiesNothingPastAnUnstoredConfirmation
  (scan_live_test.go:953: other sessions' copies go on past an unstored confirmation). Cause: my
  decide routes a ConfirmRegistration error into holdHead (session hold); the confirmation is not
  a head the resolver cannot resolve, so it must keep the partition-wide hold (p.held). FIX NEXT.
- Controls failing their tests as required: hold-stops-partition, hook-second-registration-replaces,
  hook-late-registration-accepted, hold-kept-without-cause, rederive-per-session,
  unavailable-not-rederived, rederive-error-ends-hold, hold-leaves-queued-writes and
  ack-before-hold-batch (these two only through the setup bug: rerun), the four hold-position-*,
  hold-drops-held-copies, unavailable-ends-at-first-context, window-from-held-checkpoint,
  rebuild-before-first-decision, replacement-ends-hold-at-held-source, hold-stays-at-expired-source,
  and the four regenerated existing controls (commit-at-rebuild-start, commit-settles-restore,
  decision-held-as-final, omitted-source-decided).
- hold-at-not-checkpointed passed its test: fixed by the hold_at check in d6892f1e; rerun.
- Not run yet: the six pending-*, drain-stops-at-start, hold-position-dropped-before-catch-up,
  hold-position-dropped-with-unsettled-source (rebased onto the new catch-up check), the two
  held-rebuild-markers-*.
- bun run check:go exit 0; gofmt -l clean on every changed file. Vet not run on the final code.
- git apply --check: 437 controls, all apply.

## Unread remote results
- gsvc.log, gscan.log, gmisc.log, ctl2.log, ctl3.log are read; gmisc.log printed no test lines
  (read its .launcher). No other remote run is outstanding: fv, fs, k1, k2, k3 were killed while
  staging.

## Remaining, in order
1. Keep ConfirmRegistration errors on the partition-wide hold (scan/partition.go decide).
2. One builds Job: gofmt, vet -tags natslive and `go test -run '^$'` on protocol, scan, store,
   service, listenerwire, router, replay, fenceproof, cmd/fanout; the service package (-v); the scan
   package; the other packages.
3. Control batches: every part-2 control, the two held-rebuild-markers-* and the four regenerated.
4. Wake row and pending-stops-wakes wait for SBOps; gauge readings wait for part (3).
