# Report: block mm-listener (INFRA-9512)

Workspace: `/legion/scratch/tmp/impl9512/ws-aux` (aux jj workspace). No commits, no jj/git writes, no Bazel, no BUILD file touched.

## Where it stands
- Done and green: the implementation, all six named tests, `TestTheListenerServesEverySeriesOfItsList`, the alerts check tests, `go vet` with and without `natslive`, `gofmt -l`.
- All 22 controls written and proved: the 18 of mm-listener and the four language-classification controls Main assigned. Each applies, fails its named test, and is reversed; both runners ended `== sources restored byte for byte`. No control is applied in the tree now.
- `RecordWrites`' help text (`cmd/listener/production_check_counters.go`) now names "a mark-family prune".
- The `node_modules` links I made for the TS runs (aux root, `packages/contracts`, `packages/envoy-client`) are removed.

## Files changed
- `packages/envoy/cmd/listener/mark_families.go` (new): `markFamilies`, `reachesMarkFamily`, `filterReachesMarkFamily`, `newMarkFamilyWithheldCounter` (`envoy_listener_mark_family_withheld_total`, declared at 0); `owedRefilters` (own mutex, per-session sequence, `owe`/`snapshot`/`discharge`/`empty`); `markFamilyCleanup` (`start`/`run`: waits for `Registry.WaitForCacheReady`, a pass at once, then every `markFamilyCleanupEvery` = 30 s on its clock); `pass` (List; asks `holdsConsumerGrant` only when a row reaches or a repair is owed; no grant: nothing written; with grant: owe, then `Registry.Remove(..., RoleReleaseAuthority{}, sentSeries(RecordWrites, "term", "mark_family_prune"))`, `recordFollowedTopics` for a live row, each in `listenerSendRequestBudget`; then each owed repair); `repairMarkFamilyFilter` (`storedFilterWrite(..., filterAfterMarkCleanup)`, then `Info`: only a missing consumer or a filter reaching neither family discharges); `private` (the gauge: 0 unless `Servable` and `WatchErr` are nil, nothing owed and no listed row reaches).
- `packages/envoy/cmd/listener/session_relay.go`: `relayRewindPrivateWithheld` (`"private_withheld"`); fields `markFamilyWithheld`, `markRefilters` (made in `startSessionRelays`), `markFamilyLogMu`/`markFamilyLogged` in a group of their own (no realignment of the existing fields); `errPrivateFrameWithheld`; checks at the top of `publishFrame` (before any bookkeeping) and `sendFrame`; `relayNATS` hands that error to `withholdPrivateFrame`; `probeNATS` checks the re-read stored subject right after its incarnation check (the `msg` literal moved up for it); `withholdPrivateFrame(run, streamID, msg)` counts, owes, acks this delivery only, logs at most once a minute per session (`markFamilyLogDue`), returns `relayRewind`.
- `packages/envoy/cmd/listener/main.go`: the counter on `relays`; the cleanup built on `ready` with `relays.markRefilters` and `ready.clk()`; `envoy_listener_mark_families_private` via `NewGaugeFunc`; `markFamilies.start(kvLoopsCtx)` among the kv loops (so shutdown waits for it).
- `packages/envoy/cmd/listener/session_filter_fence.go`: `filterAfterMarkCleanup = "mark family cleanup"` beside `filterAfterUnsubscribe`.
- `packages/envoy/cmd/listener/testdata/served-series.txt`: the two `# TYPE` lines.
- `packages/envoy/cmd/listener/production_check_counters.go`: `RecordWrites`' help text names "a mark-family prune".
- `packages/envoy/cmd/listener/mark_families_test.go` (new): the five cleanup tests and their rig.
- `packages/envoy/cmd/listener/mark_families_relay_test.go` (new): `TestTheRelayNeverSendsAMarkFamilyFrame` (four rows: ordinary pull, prefetched behind a public frame, pause probe, delivered again after a restart at the ack floor; each row both sizes and both families).
- `packages/envoy/internal/fanout/controls/mm-vowner-{keep-stored-interest,sweep-unstops,cleanup-on-session-events,filter-keeps-family,sweep-forgets-filter,nogrant-rewrites,nogrant-repairs,gauge-dirty-row,gauge-unhealthy-watch,gauge-owed-repair,guard-misses-ordinary,guard-misses-prefetched,guard-misses-probe,guard-misses-restored,withheld-outstanding,probe-resent,private-not-acked,private-too-large-notice}.patch` (new).
- `packages/envoy/internal/fanout/controls/mm-vowner-{go-no-literal,go-no-wildcard,ts-no-literal,ts-no-wildcard}.patch` (new; they patch `internal/bus/stream.go` and `packages/envoy-client/src/stream-topics.ts`).

## Tests (pod, `-parallel 1 -count=1`, untagged files)
Red first (skeleton with no behaviour, before the implementation):
- `TestTheListenerDropsStoredMarkFamilyInterestsAtStart`: `mark_families_test.go:219: envoy_listener_mark_families_private reads 1 before the first pass, over rows that follow the mark families, want 0`
- `TestADispatchGrantListenerOnlyObserves`: `the server refused no consumer list of the listener beside Dispatch, so no pass asked it for the grant`
- `TestTheMarkFamiliesSeriesWaitsForTheSweep`: `the pass sent 0 compare-and-sets of ses_family_sweep_wait's row, want 3` (that version of the test; see departures for the rule it uses now)
- `TestAnOwedRefilterOutlivesItsCleanRow`: `pass 1 sent 0 filter updates in all, want 1: one for each pass`
- `TestCleanupRemovesALaterOldRegistrationWithoutASessionEvent`: `envoy_listener_mark_families_private reads 1 once the listener's copy holds the older listener's rows, before the next pass, want 0`
- `TestTheRelayNeverSendsAMarkFamilyFrame/ordinary_pull`: `gave up waiting for envoy_listener_mark_family_withheld_total to count 1 withheld deliveries ...; last read: 0`

Green, the block's fast loop in one command (`go -C packages/envoy test -count=1 -parallel 1 -timeout 600s -v -run '^(TestTheListenerDropsStoredMarkFamilyInterestsAtStart|TestCleanupRemovesALaterOldRegistrationWithoutASessionEvent|TestTheRelayNeverSendsAMarkFamilyFrame|TestAnOwedRefilterOutlivesItsCleanRow|TestADispatchGrantListenerOnlyObserves|TestTheMarkFamiliesSeriesWaitsForTheSweep|TestTheListenerServesEverySeriesOfItsList)$' ./cmd/listener`):
```
--- PASS: TestADispatchGrantListenerOnlyObserves (0.75s)
--- PASS: TestTheListenerServesEverySeriesOfItsList (12.90s)
--- PASS: TestTheMarkFamiliesSeriesWaitsForTheSweep (0.51s)
--- PASS: TestCleanupRemovesALaterOldRegistrationWithoutASessionEvent (0.53s)
--- PASS: TestAnOwedRefilterOutlivesItsCleanRow (0.48s)
--- PASS: TestTheListenerDropsStoredMarkFamilyInterestsAtStart (0.62s)
--- PASS: TestTheRelayNeverSendsAMarkFamilyFrame (0.00s)
    --- PASS: TestTheRelayNeverSendsAMarkFamilyFrame/ordinary_pull (0.54s)
    --- PASS: TestTheRelayNeverSendsAMarkFamilyFrame/pause_probe (0.57s)
    --- PASS: TestTheRelayNeverSendsAMarkFamilyFrame/delivered_again_after_a_restart_at_the_ack_floor (0.69s)
    --- PASS: TestTheRelayNeverSendsAMarkFamilyFrame/prefetched_behind_a_public_frame (0.57s)
ok  	github.com/sjawhar/envoy/cmd/listener	18.279s
```
Every new test and row is under 2 s (limit 25 s). `TestTheListenerServesEverySeriesOfItsList` is an existing test; I did not watch it fail without the two series.

Alerts (`GOWORK=off go -C packages/envoy/alerts/check test -count=1 -parallel 1 -v -run '^(TestEveryRuleNamesOnlyServedSeriesAndItsThresholdAsAParameter|TestEveryRuleAggregatesAwayTargetLabels|TestEveryRuleHasARuleTestThatFiresAndOneThatDoesNot|TestThePromQLParserIsTheReleaseOfThePromtoolRow)$' .`): all four `--- PASS`, `ok`; `go -C packages/envoy test -count=1 -run '^TestTheCommittedRenderIsAFreshRender$' ./alertrules/`: `--- PASS`. The promtool half of `test-rules.sh` was not run (no promtool in the pod; it reads only the rule files, which this block does not change).

Static checks on the final tree: `go -C packages/envoy vet ./cmd/listener/ ./internal/bus/` and `go -C packages/envoy vet -tags natslive ./cmd/listener/ ./internal/bus/` print nothing; `gofmt -l` of the six touched Go files prints nothing. (`gofmt -l cmd/listener/` lists `role_guard_remote_work_test.go`, untouched by me and unformatted before this block.) The code-rules vettool with a fresh `GOCACHE` was not run.

## Controls
Each patch's header names the control, what it breaks, the test it must fail first (then `TestMarksVOwner12`, the remote record run, not run here) and the exact command. Proved with `/legion/scratch/tmp/impl9512/mmlistener-scratch/ctl/run-controls.sh` (git apply --check, apply, the header's command, git apply -R; the run ended `== sources restored byte for byte`). Failing lines:
- `mm-vowner-keep-stored-interest` → `TestTheListenerDropsStoredMarkFamilyInterestsAtStart` (90.02s): `mark_families_test.go:232: ... gave up waiting for the first pass's first consumer repair 30s before the test binary's deadline`
- `mm-vowner-sweep-unstops` → same test (0.52s): `mark_families_test.go:245: the stopped row reads stopped false, updated at 1798149600907 after the pass, want it stopped still at 1797724800000`
- `mm-vowner-cleanup-on-session-events` → `TestCleanupRemovesALaterOldRegistrationWithoutASessionEvent` (0.49s): `mark_families_test.go:282: ses_old_registration_unrecorded's interest row holds [notifications.envoy.mark.owner.> notifications.envoy.ownerwake.> notifications.team.mark-family-later], want [notifications.team.mark-family-later]`
- `mm-vowner-filter-keeps-family` → `TestTheListenerDropsStoredMarkFamilyInterestsAtStart` (0.72s): `mark_families_test.go:238: ses_family_local_literal's interest row holds [notifications.envoy.mark.owner.owner-a.ses_marked_literal notifications.team.mark-family-start], want [notifications.team.mark-family-start]`
- `mm-vowner-sweep-forgets-filter` → `TestAnOwedRefilterOutlivesItsCleanRow` (0.47s): `mark_families_test.go:328: envoy_listener_mark_families_private reads 1 after a refilter refused by the server, over a clean row, want 0`
- `mm-vowner-nogrant-rewrites` → `TestADispatchGrantListenerOnlyObserves` (0.83s): `mark_families_test.go:402: the row of ses_family_dispatch_grant moved from revision 2 to 3 under the listener beside Dispatch, want it untouched`
- `mm-vowner-nogrant-repairs` → same test (60.68s): `mark_families_test.go:412: the listener beside Dispatch made a consumer call other than its grant probe: ... "$G/user:dispatch" - Publish Violation - Subject "$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.s-ses_family_dispatch_grant"`
- `mm-vowner-gauge-dirty-row` → `TestCleanupRemovesALaterOldRegistrationWithoutASessionEvent` (0.53s): `mark_families_test.go:278: envoy_listener_mark_families_private reads 1 once the listener's copy holds the older listener's rows, before the next pass, want 0`
- `mm-vowner-gauge-unhealthy-watch` → `TestTheMarkFamiliesSeriesWaitsForTheSweep` (0.40s): `mark_families_test.go:474: envoy_listener_mark_families_private reads 1 once the interest watch has lost confidence, before the next pass, want 0`
- `mm-vowner-gauge-owed-repair` → `TestAnOwedRefilterOutlivesItsCleanRow` (0.39s): `mark_families_test.go:328: envoy_listener_mark_families_private reads 1 after a refilter refused by the server, over a clean row, want 0`
- `mm-vowner-ts-no-literal` → the shared-vector test of `packages/envoy-client/src/__tests__/stream-topics.test.ts`: `(fail) a topic reaching a private stream subject is the listener's rule, case for case`, `"reaches": true` expected, `false` received at `stream-topics.test.ts:69:8`; `0 pass 1 fail` (baseline before it: `1 pass 0 fail`).
- `mm-vowner-ts-no-wildcard` → same test: the same failing line, `0 pass 1 fail`.
- `mm-vowner-go-no-literal` → `TestReachesPrivateStreamSubjectBoundsInterests` (`./internal/bus/`): `stored_test.go:309: ReachesPrivateStreamSubject("ses_a", "notifications.envoy.mark.owner.owner-a.ses_a", []) = false, want true` (and the three other literal rows).
- `mm-vowner-go-no-wildcard` → same test: `stored_test.go:309: ReachesPrivateStreamSubject("ses_a", "notifications.envoy.mark.>", []) = false, want true` (and the three other wildcard rows).
The language controls are proved with `/legion/scratch/tmp/impl9512/mmlistener-scratch/ctl/run-language-controls.sh <name>...`, which restores `internal/bus/stream.go` and `stream-topics.ts` byte for byte. The TS runs needed `node_modules` links in the aux tree (root, `packages/contracts`, `packages/envoy-client`, each to the main workspace's), removed after.

Relay controls, each → `TestTheRelayNeverSendsAMarkFamilyFrame` (`-timeout 150s`):
- `mm-vowner-guard-misses-ordinary` (50s): `ordinary_pull: mark_families_relay_test.go:137: the session's deliver subject carried a frame of the private message at 2: subject "notifications.envoy.ownerwake.owner-a"` (the restored row fails the same way, since its delivery again is a first delivery of a recreated consumer).
- `mm-vowner-guard-misses-prefetched` (50s): `prefetched_behind_a_public_frame: mark_families_relay_test.go:137: the session's deliver subject carried a frame of the private message at 3: subject "notifications.envoy.ownerwake.owner-a"`
- `mm-vowner-guard-misses-probe` (55s): `pause_probe: mark_families_relay_test.go:321: envoy_listener_mark_family_withheld_total counts 0 withheld deliveries once the run restarted on a reduced filter, want 1`
- `mm-vowner-guard-misses-restored` (63s): `delivered_again_after_a_restart_at_the_ack_floor: mark_families_relay_test.go:116: the session's deliver subject carried a frame of the private message at 2: subject "notifications.envoy.ownerwake.owner-a"`
- `mm-vowner-withheld-outstanding` (49s): `ordinary_pull: mark_families_relay_test.go:398: the relay recorded a delivery of the private message at 2` (and at 4, 6, 8; the restored row likewise)
- `mm-vowner-probe-resent` (172s): `pause_probe` gives up after 119.56s, the run never restarting on a reduced filter: `mark_families_relay_test.go:143: read ses_private_frame_2's consumer: context deadline exceeded` (the wait's last read, made past the give-up)
- `mm-vowner-private-not-acked` (80s): `ordinary_pull: mark_families_relay_test.go:398: timed out waiting for an acknowledgement of the private message at 2 on ses_private_frame_0's consumer` (probe and prefetched rows likewise; the restored row: `mark_families_relay_test.go:354: the restart after the private delivery began with 0 of its acknowledgements held, want 1`)
- `mm-vowner-private-too-large-notice` (57s): `ordinary_pull: mark_families_relay_test.go:137: the session's deliver subject carried a frame of the private message at 6: subject "notifications.envoy.ownerwake.owner-a"` (6 is the first too-large private message; the prefetched and restored rows likewise; `pause_probe: ... counts 2 withheld deliveries ..., want 3`)

After the first relay batch showed each control failing only at a two-minute counter wait, I made the relay test's waits also fail at once on a frame of the private message published meanwhile (`awaitWithheld`, `awaitFilterPrivate`), read the counter once after the restart on a reduced filter (`requireWithheld`), and bound the acknowledgement wait to 10 s. The test then passed again (`ordinary_pull` 0.47s, `pause_probe` 0.51s, `delivered_again_after_a_restart_at_the_ack_floor` 0.55s, `prefetched_behind_a_public_frame` 0.48s; `ok ... 2.093s`) before the batch above.

## Departures from the block, with reasons
- No production-terms inventory row: `cmd/listener/production_terms_inventory_test.go`, `bucketWriterTerms`, `TestEveryWriterOfTheSessionInterestAndKnownBucketsHasATerm` and `:listener_writer_inventory_test` are not in the tree; #12705 (INFRA-6469, 8bcab02d85) deleted them. Instead `TestTheListenerDropsStoredMarkFamilyInterestsAtStart` asserts the pass counts its writes on `envoy_listener_record_writes_total{term="mark_family_prune"}`, and `RecordWrites`' help text names the term.
- The probe withholds before its filter checks, not only through `sendFrame`: in this tree `probeNATS` rewinds a private probe on its stored-row filter check (mm-core's reduction drops the families) before it reaches `sendFrame`, leaving the delivery unacknowledged and uncounted. `sendFrame` keeps its check; `mm-vowner-guard-misses-probe` removes both.
- `owedRefilters` lives on `sessionRelays` and is handed to the cleanup in `main.go`, so `session_delivery.go` (not named) is untouched.
- `withholdPrivateFrame` takes `(run, streamID, msg)`, no `ctx`: nothing in it waits or calls out.
- The relay test's failed acknowledgment is a lost one: a `testnats.Proxy.DropPublishes` rule on the delivery connection drops the private message's first ack and is released before the restart's first pull; the restart is made to deliver it again by an older listener's filter written under that pull (a `bus.PullObserver`). No production hook was added.
- The probe row reaches a private probe through a test seam: the paused frame is pointed at a stored private message the test took from the session's consumer (the same seam `withHeldRelayFrame` gives other probe tests); this build never records a frame of a private subject itself.
- `TestTheMarkFamiliesSeriesWaitsForTheSweep` refuses the three compare-and-sets with `testnats.Proxy.Withhold`, writing the row under each held write so the server refuses it for its stale revision; a `StaleAnswers` rule only replaced the answer while the server stored the write.
- `mm-vowner-filter-keeps-family`: my reading of "a filter reduction that keeps a family topic" is the cleanup's reduction of a row's topics matching the family patterns by equality, keeping a literal mark subject. In this design the repair builds the filter from the already-cleaned row, so a broken `storedRowFilter` reduction cannot show in that test.
- `mm-vowner-private-too-large-notice` names 4096, the rig's `privateFrameLimit`, in the patch.
- `mm-vowner-guard-misses-{ordinary,prefetched,restored}` model each path as a predicate in both checks: first delivery with no earlier frame awaiting an answer; an earlier frame awaiting an answer; a stream sequence at or below the run record's `priorDelivered`.

## Remaining (caller's)
- Changelog fragment under `packages/envoy/.changes/unreleased/` (Main writes it).
- Gazelle for the three new Go files (`mark_families.go` in `listener_lib`, the two test files in `listener_test`), then the remote route: `//packages/envoy/cmd/listener:listener_test`, the alerts set (`//packages/envoy/alerts:test_rules` with promtool, `//packages/envoy/alertrules:alertrules_test`), `internal/bus` and the envoy-client TS target for the language controls, and `TestMarksVOwner12`'s record runs under each control.
