# SBOps (S2) progress, workspace /legion/scratch/tmp/ws-sb-s2

## Rebuilt after the 15:18Z pod loss (working copy; wip push pending the vet run)
- Wake path: scan/wake.go (new), scan/partition.go, scan/routed.go, scan/state.go, scan/scan.go (Config.WakesRefused, Config.LagClock),
  scan/owed.go (lagClock, Arm.LastOwedRead, Arm.OwedReads), scan/BUILD.bazel; store/owner.go (nil value = purge),
  store/store.go (WakePrefix, wakeMarkerTTL), store/takeover_state.go (wake keys read at a takeover).
- Service: service.go (Options.LagReadEvery, Options.LagClock, PartitionLagSeries gauge, WakesRefusedSeries counter,
  Service.LastOwedRead), BUILD.bazel; rig_live_test.go (startWith, metrics), lag_live_test.go (Verification v72 case (1)),
  wake_live_test.go (7 tests), ops_live_test.go (TestAWakeOwedAtTheSoftLimitIsKeptAcrossATakeoverAndSentOnce).
- listenerwire/fanout_wake_live_test.go (moved + new test), BUILD.bazel; contracts/src/envoy-fanout.test.ts case.
- Controls: 8 wake controls, wake-session-as-text, lag-gauge-other-label/padded-label/keeps-released-series (new);
  service command added to lag-gauge-not-stored-time/delivered-only/reads-only-at-acquisition; regenerated
  router-reads-partition-contexts, takeover-drops-authority, lag-gauge-reads-only-at-acquisition (context lines moved).
  All 418 controls pass git apply --check.
- Fragments: INFRA-8633-fanout-partition-lag-Added-20261224-120000.yaml, INFRA-8633-fanout-wakes-Added-20261224-150000.yaml.

## Before the loss (same code): the 8 wake tests passed by name, 5-10 s each; wake-dropped and wake-ignores-presence failed their tests.

## Remaining
1. vet/gofmt result; wip push.
2. Tests through remote-go-test.sh: 8 wake tests, lag test, listenerwire wake tests, representative scan/router/store tests.
3. Controls through /legion/scratch/tmp/sbops.PwNd2j/remote-controls.sh (builds Job), bun case locally.
4. Report.

## 16:10Z
- vet exit 0 (scan, store, service, listenerwire); gofmt clean. Pushed wip: change lttkvnkmnkzt, bookmark push-lttkvnkmnkzt (push log /legion/scratch/tmp/sbops.PwNd2j/push1.log; context.md's --allow-new flag is unknown to jj 0.46, pushed without it).
- TS: bun test src/envoy-fanout.test.ts 10 pass; wake-session-as-text's TS half fails its case.
- Remote jobs (staging to GCS slow; my copies with longer bounds): tests /legion/scratch/tmp/sbops.PwNd2j/rgt-tests4.*, controls rctl3.*.

## 16:45Z
- Pushed: push-lttkvnkmnkzt (change lttkvnkmnkzt, commit 6f5afe3e) holds every rebuilt path and control.
- Remote runs could not stage (GCS cp/describe time out in the overloaded pod; tests4 "staging the runner failed").
  One detached chain now runs both batches with retries: /legion/scratch/tmp/sbops.PwNd2j/chain.sh;
  results: tests-final.{summary,log,exit}, controls-final.{summary,log,exit}; chain.done when it ends.

## 17:00Z, paused on the parent's order
- Wip commit: 6f5afe3e (change lttkvnkmnkzt), pushed as push-lttkvnkmnkzt; the working copy holds nothing after it.
- Done and seen passing in this pod: vet exit 0 and gofmt clean on scan, store, service, listenerwire (before the no-compile
  order); bun test src/envoy-fanout.test.ts 10 pass; wake-session-as-text's TS half fails its case. All 418 controls
  pass git apply --check. The same wake code passed the 8 wake tests by name before the 15:18Z loss (5-10 s each).
- Not run since the rebuild (no remote Job ever started: GCS staging timed out each time, and I killed my chain):
  the test batch (8 wake tests, the refitted lag test, listenerwire wake tests, and representative scan/router/store
  tests) and the 17-control batch. Commands are in /legion/scratch/tmp/sbops.PwNd2j/chain.sh; my launchers with longer
  staging bounds are remote-go-test-slow.sh and remote-controls-slow.sh there. No unread remote result.
- Remaining after the pause: run chain.sh's two batches, fix what fails, report.
