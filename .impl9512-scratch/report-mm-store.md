# Report: block mm-store (INFRA-9512, plan v55)

Workspace: `/legion/workspaces/cybermonklabs/legion/infra-9512`. No commit, no jj/git write.

Status: DONE. Every named test passes by name on the final tree with no overlay. Every control applied, failed its named test, and was reversed. Vet and gofmt print nothing. Main has said it will send the note to INFRA-8633's architect (the `refreshStores` paragraph below is for that note). Gazelle and BUILD files are left to the caller.

## Files changed

- `packages/envoy/internal/bus/subject_listing.go` (new): `SubjectListing`, `Client.ListSubjects`, `Client.ListOwnKeys`, `listRounds`, `listingEnds`.
- `packages/envoy/internal/bus/subject_listing_test.go` (new, untagged, package bus): `TestAPagedListingAcceptsOnlyOneSequence`, `TestAnOwnKeysListingTakesNoPairFence`.
- `packages/envoy/internal/fanout/store/owner_marks.go` (new): `Owner.Revision`, `WriteOwnKey`, `PurgeOwnKey`, `PurgeUnreadableKey`, `RecordGate`, and their helpers.
- `packages/envoy/internal/fanout/store/owner.go`: `refreshStores` (the broader form INFRA-8633's architect asked for), and the doc comment of `clearDamage`, whose stated reason the change made false.
- `packages/envoy/internal/fanout/store/marks.go` (new): the adapter `Marks` (`OpenMarks`, `MarksConfig`, `MarkWriteHooks`, `Record`, `Write`, `PutRecordAgain`, `WriteBack`, `Delete`, `CreateHeld`, `DeleteHeld`, `PutFence`, `PutMarksKey`, `ReadRecordsUpTo`, `EndKey`, `DeleteEndKey`, `ListMarks`, `ListOwn`, `AnyFanoutKey`, `ReadFanoutKey`, `Identity`), `WriteResult` (`Stored`, `Refused`, `HeldBack`, `Unknown`), `EndKeyRead` (`EndKey`, `NoEndKey`, `EndKeyUnknown`).
- `packages/envoy/internal/fanout/store/marks_test.go` (new, untagged, package store): `TestEachWriteResultIsOneOfFour`.
- `packages/envoy/internal/fanout/store/owner_marks_live_test.go` (new, natslive): `TestWriteOwnKeyIsFencedByTheOwnerKey`, `TestATakeoverDropsTheGate`.
- `packages/envoy/internal/fanout/store/fence_room_live_test.go`: new `TestRecordGateKeepsTheOwnerWriting` and `TestADamageStopDuringARefreshStands`, and helpers `fillStream`, `makeRoomIn`, `namedFences`, `heldFences`.
- `packages/envoy/internal/fanout/store/marks_live_test.go` (new, natslive): the adapter's tests and their helpers (`described`, `inFlight`, `splitPages`, …).
- `packages/envoy/internal/fanout/store/ids_live_test.go`: the 15 mark write-kind rows, the world with `Options{Marks: true}`, the adapter opened on the pinned connection, and the row field `unconditioned` with its check in the loop.
- `packages/envoy/internal/fanout/store/stored_headers_live_test.go`: the kind "envoy_fanout mark key" and the records of `WriteOwnKey`, `PurgeOwnKey` (its marker and the owner key it commits), `RecordGate` and `PurgeUnreadableKey`; the test's doc lists them.
- `packages/envoy/internal/fanout/fanouttest/markhooks.go` (new): `MarkHooks` with `HoldBeforeWriteBack`, `HoldRecordWrite`, `HoldRecordWritePastTheTimeout`, `DropRecordAnswers`.
- `packages/envoy/internal/fanout/fanouttest/writekinds.go`: the 15 mark write kinds before "repair copy", and the doc.
- Re-cut INFRA-8633 controls: `keep-old-fences`, `delete-without-leader-read`, `control-refresh-repairs-restored-fence`.
- Controls (new), 26: `mm-vstorage-unavailable-on-page`, `mm-vstorage-pages-at-two-sequences`, `mm-vstorage-no-closing-read`, `mm-vstorage-last-seq-alone`, `mm-vcopy-cr33-leader-in-replicas`, `mm-vcopy-cr34-below-own-write`, `mm-vcopy-cr02-copy-no-cas`, `mm-vcopy-cr02-copy-outside-batch`, `mm-store-own-key-no-owner-condition`, `mm-vcopy-cr08-create-no-expectation`, `mm-store-purge-no-owner-condition`, `mm-store-purge-no-own-revision`, `mm-store-purge-lost-revision`, `mm-store-gate-under-refresh`, `mm-store-refresh-writes-start-copy`, `mm-store-gate-beside-revision`, `mm-vcopy-cr31-carry-gate`, `mm-vcopy-cr01-record-first`, `mm-vcopy-cr02-record-no-cas`, `mm-vcopy-cr24-held-by-purge`, `mm-vcopy-cr24-held-by-marker`, `mm-vcopy-cr34-other-partitions`, `mm-vowner-endkey-unchecked`, `mm-store-put-resend-lands-twice`, `mm-store-write-off-pinned-connection`, `mm-store-purge-owner-row-headers`. All were applied, failed their named test, and were reversed (lines below).

## The refreshStores behaviour change (for INFRA-8633's architect)

Before: `refreshStores` took a copy of `o.record` when it began. After each fence install it set the new fence sequence on that copy, assigned the copy to `o.record`, and at the end wrote the copy to the owner key; it also built each fence version from the copy's phase. `installLocked` lets `o.mu` go while a store waits for room, and two writes can land in that window: `RecordGate` (the gate) and `stopAtDamage` (phase damaged with its `Damaged` record). Both move `o.revision`. The refresh then put its stale copy back in `o.record` and wrote it to the owner key, which lands because it is conditioned on the moved revision, so the gate or the stop at damage was lost. After: the refresh keeps no copy. After each install returns, holding `o.mu`, it takes `o.record` as it stands then, sets only that fence's field (`CopyFenceSeq`, `MailboxFenceSeq` or `ControlFenceSeq`), assigns it to `o.record`, and builds each later fence version from `o.record`'s current phase. The final write writes `o.record`. So no field written while an install waits is lost: the gate and the damage now, and any field added later. Nothing else the refresh sets: Term, Holder and Unknown never change, Phase and Damaged change only through `stopAtDamage` and `clearDamage`, and `clearDamage` stays shut out by `cleanupMu`. `cleanupMu`, the install order and every term and compare-and-set check are unchanged. Tests: `TestRecordGateKeepsTheOwnerWriting` (the gate) and the new `TestADamageStopDuringARefreshStands` (a stop at damage recorded during the wait survives in the owner key and in `o.record`). Controls: `mm-store-gate-under-refresh` (resets the gate to the start copy's) and `mm-store-refresh-writes-start-copy` (the old behaviour, so it fails both tests). Re-cut for the new context: `keep-old-fences`, `control-refresh-repairs-restored-fence` and `delete-without-leader-read` (the last now reads the recorded sequence from `o.record`). All 35 controls that patch `store/owner.go` pass `git apply --check`. The edit is self-contained in `owner.go`: the `refreshStores` loop and the `clearDamage` doc comment.

## Tests (name, first red, pass line)

Pod note: during most of my work, `internal/bus` did not compile because the other worker's `native_subject_project_test.go` was still in progress. I ran the bus tests with `go test -overlay`, which replaced only that file with an empty `package bus` file. I did not edit that file. The final runs below use no overlay.

- `TestAPagedListingAcceptsOnlyOneSequence`, `TestAnOwnKeysListingTakesNoPairFence`: first red was the compile failure `r.client.ListSubjects undefined` / `r.client.ListOwnKeys undefined` (`go vet ./internal/bus/`). Pass (`go test -overlay … -count=1 -parallel 1 -v -run '^(TestAPagedListingAcceptsOnlyOneSequence|TestAnOwnKeysListingTakesNoPairFence)$' ./internal/bus`):
  - `--- PASS: TestAPagedListingAcceptsOnlyOneSequence (3.54s)` (7 subtests PASS)
  - `--- PASS: TestAnOwnKeysListingTakesNoPairFence (2.46s)` (3 subtests PASS)

Pod note for `store`: the other worker's in-progress `protocol` package and its `store/readers*` files did not compile during most of my runs. So those runs used `go test -overlay`, which pinned those files (none mine, none edited) to their `@-` versions. The final runs below use no overlay. Every run is `-tags natslive -count=1 -parallel 1 -v` with the tests named, one `go test` process at a time.

- `TestEachWriteResultIsOneOfFour` (untagged): red first, `go vet -tags natslive ./internal/fanout/store/` → `marks_test.go:31:8: undefined: WriteResult` (and the other types). Pass: `--- PASS: TestEachWriteResultIsOneOfFour (0.00s)`.
- `TestWriteOwnKeyIsFencedByTheOwnerKey`: written before `owner_marks.go`; red by compile (no `WriteOwnKey`). Pass: `--- PASS: TestWriteOwnKeyIsFencedByTheOwnerKey (8.77s)` with its four subtests PASS (the purge whose key moved; CR8's create over a tombstone; the purge whose answer is lost, 5.01s; the deposed owners' write, markheld create (CR23), purge and unreadable-key purge).
- `TestATakeoverDropsTheGate`: red by compile (no `RecordGate`). Pass: `--- PASS: TestATakeoverDropsTheGate (8.84s)`.
- `TestRecordGateKeepsTheOwnerWriting`: red by compile (no `RecordGate`, `Revision`). The first run after the code failed in the ENVOY_MAILBOXES row on the test's own assertion (it compared the fence sequences with the owner key as stored before RecordGate, not with the ones the refresh had adopted); fixed to compare with the owner's held fences, as the block says. Pass: `--- PASS: TestRecordGateKeepsTheOwnerWriting (8.91s)`, both rows PASS.
- `TestACrashAfterEachMarkWriteStepReplaysToOneRecord`: `--- PASS: TestACrashAfterEachMarkWriteStepReplaysToOneRecord (13.53s)`, five subtests PASS.
- `TestARecordWriteNeverLowersTheVersion` (4.65s), `TestADeleteChecksTheStreamIdentity` (4.70s), `TestEveryMarksWriteUsesThePinnedConnection` (4.92s), `TestEveryMarkListingPages` (6.34s, six rows), `TestEndKeyReadsOnlyAHeaderCheckedKey` (4.18s): `--- PASS`. These tests were written after `marks.go`; their reds are the controls below.
- `TestAPutSentAgainAtTheSameRevisionLandsOnce`: its raise row failed. I logged the Unknown's error first: `the raise's resend answered Unknown (bus: store on $KV.envoy_session_marks.mark.ses_again_raise … at the last sequence 1 …: bus: the stream's last sequence is not the one the write names: nats: API error: code=400 err_code=10164 description=wrong last sequence)`. The cause: the kept put is sent ahead of the resend on the same connection, and the R3 leader still has it in flight when the resend arrives, so it answers 10164 (`JSStreamWrongLastSequenceConstantErr`, nats-server v2.15.4). The block, and `internal/bus`'s own comment on 10164, call that answer Unknown, settled by sending again, so the adapter classifies it correctly. The test now sends the resend again while it answers Unknown for 10164 (`inFlight`), and asserts the refusal that follows. Pass: `--- PASS: TestAPutSentAgainAtTheSameRevisionLandsOnce (4.08s)`.
- `TestADamageStopDuringARefreshStands` (new, for the broader `refreshStores`): `--- PASS (6.04s)`. Its red is the control `mm-store-refresh-writes-start-copy`, which is the old behaviour.
- `TestEveryFanoutWriteKindHasItsIdFormAndCondition`, with the 15 mark kinds and their rows: `--- PASS: TestEveryFanoutWriteKindHasItsIdFormAndCondition (5.24s)` (red above).

**Final run, on the final tree, no overlay** (one process for each package, tests by name, `-parallel 1`):

`go -C packages/envoy test -count=1 -parallel 1 -v -run '^(TestAPagedListingAcceptsOnlyOneSequence|TestAnOwnKeysListingTakesNoPairFence)$' ./internal/bus`:
```
--- PASS: TestAPagedListingAcceptsOnlyOneSequence (5.22s)
--- PASS: TestAnOwnKeysListingTakesNoPairFence (3.36s)
ok  	github.com/sjawhar/envoy/internal/bus	8.696s
```
`go -C packages/envoy test -tags natslive -count=1 -parallel 1 -v -run '^(TestRecordGateKeepsTheOwnerWriting|TestADamageStopDuringARefreshStands|TestEveryFanoutWriteKindHasItsIdFormAndCondition|TestACrashAfterEachMarkWriteStepReplaysToOneRecord|TestARecordWriteNeverLowersTheVersion|TestAPutSentAgainAtTheSameRevisionLandsOnce|TestADeleteChecksTheStreamIdentity|TestEveryMarksWriteUsesThePinnedConnection|TestEveryMarkListingPages|TestEndKeyReadsOnlyAHeaderCheckedKey|TestWriteOwnKeyIsFencedByTheOwnerKey|TestATakeoverDropsTheGate|TestEachWriteResultIsOneOfFour|TestEachStoredRecordKindCarriesTheHeaderLinesItsRowCounts)$' ./internal/fanout/store/`:
```
--- PASS: TestRecordGateKeepsTheOwnerWriting (10.14s)
--- PASS: TestADamageStopDuringARefreshStands (4.95s)
--- PASS: TestEveryFanoutWriteKindHasItsIdFormAndCondition (4.84s)
--- PASS: TestACrashAfterEachMarkWriteStepReplaysToOneRecord (13.08s)
--- PASS: TestARecordWriteNeverLowersTheVersion (3.95s)
--- PASS: TestAPutSentAgainAtTheSameRevisionLandsOnce (4.20s)
--- PASS: TestADeleteChecksTheStreamIdentity (4.26s)
--- PASS: TestEveryMarksWriteUsesThePinnedConnection (4.29s)
--- PASS: TestEveryMarkListingPages (4.01s)
--- PASS: TestEndKeyReadsOnlyAHeaderCheckedKey (4.03s)
--- PASS: TestWriteOwnKeyIsFencedByTheOwnerKey (8.61s)
--- PASS: TestATakeoverDropsTheGate (3.45s)
--- PASS: TestEachStoredRecordKindCarriesTheHeaderLinesItsRowCounts (3.95s)
--- PASS: TestEachWriteResultIsOneOfFour (0.00s)
ok  	github.com/sjawhar/envoy/internal/fanout/store	73.799s
```
The block's confirm also runs `TestEveryPersistedFanoutKindHasACapacityTerm` again. `go -C packages/envoy test -tags natslive -count=1 -parallel 1 -v -run '^TestEveryPersistedFanoutKindHasACapacityTerm$' ./topology/` → `--- PASS: TestEveryPersistedFanoutKindHasACapacityTerm (0.00s)`, `ok github.com/sjawhar/envoy/topology 0.022s`.

## Controls (name, test, failing line)

Each: `git apply --check`, `git apply`, the named test by name, `git apply -R`. After the last control run, every patch listed (the 26 new ones and the 3 re-cut ones) passes `git apply --check` again, so none is left applied.

- `mm-vstorage-unavailable-on-page` → `TestAPagedListingAcceptsOnlyOneSequence`: `subject_listing_test.go:299: the listing failed: bus: list the subjects of stream LISTING_0 under listing.LISTING_0.> from its leader: NATS is unreachable: 3 rounds of the listing were refused, the last: NATS is unreachable`
- `mm-vstorage-pages-at-two-sequences` → same test: `subject_listing_test.go:310: the listing holds map[…k1 …k2 …k3] at last sequence 4 with 4 messages, want map[…k0 …k1 …k2 …k3] at 4 with 4`
- `mm-vstorage-no-closing-read` → same test: `subject_listing_test.go:289: the listing opened 1 rounds of [2] filtered pages and made 0 closing reads, want 1 rounds of [2] and 1 closing reads`
- `mm-vstorage-last-seq-alone` → same test: `subject_listing_test.go:310: the listing holds map[…k1 …k2 …k3] at last sequence 3 with 3 messages, want map[…k2 …k3] at 3 with 2` (the key deleted between the pages)
- `mm-vcopy-cr33-leader-in-replicas` (patches `answeredByLeader` in `internal/bus/kv.go`) → same test: `subject_listing_test.go:310: the listing holds map[…k2 …k3] at last sequence 3 with 3 messages, want map[…k1 …k2 …k3] at 3 with 3`
- `mm-vcopy-cr34-below-own-write` → `TestAnOwnKeysListingTakesNoPairFence`: `subject_listing_test.go:381: the listing answered {Subjects:map[…k1:1 …k2:1 …k3:2] LastSeq:3 Messages:4}, <nil>; want ErrUnavailable`
- `mm-vcopy-cr02-copy-no-cas` → `TestWriteOwnKeyIsFencedByTheOwnerKey`: `owner_marks_live_test.go:176: A's copy write at 7, below the copy's revision 9: <nil>, want it refused for its last sequence`
- `mm-vcopy-cr02-copy-outside-batch` → same test: `owner_marks_live_test.go:258: the deposed A's write: <nil>, want the owner's stop for store: a state batch was not committed` (and the CR8 row: `owner_marks_live_test.go:226: … the batches answered [], want the index read again after one batch refused …`)
- `mm-store-own-key-no-owner-condition` (the block's "own-key write with no owner condition", name mine) → same test: `owner_marks_live_test.go:258: the deposed A's write: <nil>, want the owner's stop for store: a state batch was not committed`
- `mm-vcopy-cr08-create-no-expectation` → same test: `owner_marks_live_test.go:221: A's create over a tombstone its guard read as absent: <nil>, want the guard's read again to find the tombstone`
- `mm-store-purge-no-owner-condition` (the block's "purge with no owner condition", name mine) → same test: `owner_marks_live_test.go:205: A's purge answered 13; A's revision is 13 and its owner key at 5, want all three the purge's commit, past 5` (with no owner-key message the purge's batch does not move the owner key, so A's later batches stop it superseded and the later rows fail on that stop before the deposed purge row is reached)
- `mm-store-purge-no-own-revision` (the block's "purge with no condition on its own revision", name mine) → same test: `owner_marks_live_test.go:192: A's purge of markcopy.ses_store_0 at 9, below its revision 12: <nil>, want it refused for its last sequence`
- `mm-store-purge-lost-revision` → same test: `owner_marks_live_test.go:242: A's purge whose answer was lost: store: the owner of partition 0 at term 1 stopped: store: a state batch was not committed: purge partition 0's markcopy.ses_store_lost at 19: the owner key moved past revision 14: … context deadline exceeded`
- `mm-store-gate-under-refresh` (re-cut for the broader form: it resets the gate of the refreshed record to the start copy's) → `TestRecordGateKeepsTheOwnerWriting`: `fence_room_live_test.go:282: after the refresh the owner key holds the gate <nil>, want {MarksStreamID:marks-1 … Term:1 …}` (both rows)
- `mm-store-refresh-writes-start-copy` (the old behaviour: versions and the record from the refresh's start copy) → `TestADamageStopDuringARefreshStands`: `fence_room_live_test.go:351: after the refresh the owner key holds {Term:1 Holder:replica-a Phase:active … Damaged:<nil> …}, want the phase damaged at 3`; and `TestRecordGateKeepsTheOwnerWriting`: `fence_room_live_test.go:282: after the refresh the owner key holds the gate <nil>, want {…}` (both rows)
- `mm-store-gate-beside-revision` (the block's "gate written beside the owner's revision", name mine) → same test: `fence_room_live_test.go:260: after RecordGate the owner key holds the gate &{…} at 7 and the owner's revision is 6, want {…} at the owner's revision, past 6` (both rows)
- `mm-vcopy-cr31-carry-gate` → `TestATakeoverDropsTheGate`: `owner_marks_live_test.go:340: B's takeover wrote the owner key {Term:2 Holder:replica-b Phase:acquiring … Gate:0x… } with the gate &{MarksStreamID:marks-1 … Term:1 …}, want B's with none`
- `keep-old-fences` (INFRA-8633's, re-cut again for the broader `refreshStores`) → `TestARefreshedMailboxFenceKeepsExactlyOneVersion`: `fence_live_test.go:124: notifications.envoy.mailbox.fence.0 in ENVOY_MAILBOXES holds versions of terms [1 1] …, want [1]`; `TestFanoutDeletesOnlyOlderVersionsOfItsOwnFenceSubjects`: `fence_live_test.go:261: … holds versions of terms [1 1] …, want [1]`
- `delete-without-leader-read` (INFRA-8633's, re-cut: it reads the recorded sequence from `o.record.MailboxFenceSeq`, since the loop no longer holds a pointer to the local copy's field) → `TestFanoutDeletesOnlyOlderVersionsOfItsOwnFenceSubjects`: `fence_live_test.go:295: the writer's message at 8 in ENVOY_MAILBOXES is gone`
- `control-refresh-repairs-restored-fence` (INFRA-8633's, re-cut: context only) → `TestARestoreOfTheControlStoreBehindGoesOnWithNoRepairCopy`: `lead_live_test.go:1411: the refresh after a restore that lost the control fence's version = <nil>, owner's stop <nil>; want store.ErrRestored`
- `mm-vcopy-cr01-record-first` → `TestACrashAfterEachMarkWriteStepReplaysToOneRecord`: `marks_live_test.go:181: while the record put is held, markcopy.ses_mark_cr1 holds "" (a value false), want the copy at version 1` (and `marks_live_test.go:199: the write whose copy answer was lost put mark.ses_mark_copy_lost at 2`)
- `mm-vcopy-cr02-record-no-cas` → `TestARecordWriteNeverLowersTheVersion`: `marks_live_test.go:322: a put at revision 1, which the record moved past, answered store.Stored{Revision:0x3}, <nil>; want it refused for its last sequence`
- `mm-vcopy-cr24-held-by-purge` → `TestADeleteChecksTheStreamIdentity`: `marks_live_test.go:465: delete held.ses_mark_delete at 1: nats: nats: API error: code=500 err_code=10111 description=rollup not permitted`
- `mm-vcopy-cr24-held-by-marker` → same test: `marks_live_test.go:469: after DeleteHeld the guard's read of held.ses_mark_delete answered {Listed:true Seq:2 Marker:true}, <nil>; want nothing listed, no marker`
- `mm-vcopy-cr34-other-partitions` → `TestEveryMarkListingPages`: `marks_live_test.go:700: the listing holds [$KV.envoy_fanout.markcopy.ses_listing_0 … ses_listing_2 … ses_listing_3 … ses_listing_6], want the subjects of [ses_listing_0 ses_listing_1 ses_listing_6] alone` (both ListOwn rows)
- `mm-vowner-endkey-unchecked` → `TestEndKeyReadsOnlyAHeaderCheckedKey`: `marks_live_test.go:765: a block whose Nats-Msg-Id is not 32 hexadecimal characters reads as store.EndKey{Seq:0x2, End:native.MarkEnd{Kind:"a", N:0x3, …}}, want no end key`
- `mm-store-put-resend-lands-twice` (new, the red of the test that had no named control) → `TestAPutSentAgainAtTheSameRevisionLandsOnce`: `marks_live_test.go:396: the raise's resend answered store.Stored{Revision:0x3}, <nil>; want it refused as a 10071, by the guard's read false` (and `marks_live_test.go:431: the raise's second resend answered store.Stored{Revision:0x8} …`)
- `mm-store-write-off-pinned-connection` (new, the red of the test that had no named control: the record put goes on the owner's shared connection) → `TestEveryMarksWriteUsesThePinnedConnection`: `marks_live_test.go:512: the create answered store.Refused{Reason:store.Reason{Code:10008, Description:"JetStream system temporarily unavailable"}}, want it stored` (the shared connection's refused API request)
- `mm-store-purge-owner-row-headers` (new, the red of the new stored-header rows: the purge's owner-key entry is conditioned through the batch's subject header) → `TestEachStoredRecordKindCarriesTheHeaderLinesItsRowCounts`: `--- FAIL: TestEachStoredRecordKindCarriesTheHeaderLinesItsRowCounts (5.32s)`. My output filter also dropped the fault line, which holds `|`. By the row rule it names the owner key of "an own-key purge's commit" storing `Nats-Expected-Last-Subject-Sequence-Subject`. Without the control the test passes: `--- PASS: TestEachStoredRecordKindCarriesTheHeaderLinesItsRowCounts (4.20s)`.

The refresh tests the `owner.go` edit reaches (every store test that calls `RefreshFences`, but the write-kind inventory, which ran separately), in one process: `ok … 128.986s`, each `--- PASS`: TestAcquisitionDecidesEachCase, TestCopiesAfterARestoreNameTheNewIdentity, TestAMailboxRestoredBeforeAFenceDeleteStopsTheInstallWithNoDelete, TestAnOwnerRecoveredInPlaceRefreshesItsMailboxFenceUnderTheRestoredIdentity, TestACopyFenceWriteDeletesNothing, TestFanoutDeletesOnlyOlderVersionsOfItsOwnFenceSubjects, TestAMissingMailboxFenceRefusesStaleWritesUntilReinstalled, TestAMailboxFenceHoldsAtMostTwoVersionsAndOneOnceItsCleanupHasEnded, TestAnUnansweredDeleteBeforeAStoreStoresNothing, TestEveryConditionHoldsAcrossTheImport, TestARefreshDeletesTheVersionItReplacedBeforeTheNextRefresh, TestARefreshRefusedForRoomForADayAlerts, TestRecordGateKeepsTheOwnerWriting (15.77s), TestADamageStopDuringARefreshStands (6.04s), TestARefreshOverAnUnreadableFenceWaitsAndStoresOnceItReads, TestARestoreOfTheControlStoreBehindGoesOnWithNoRepairCopy (31.71s), TestEachMailboxFenceDeleteReadsItsVersionAndThenTheIdentity.

`TestEveryFanoutWriteKindHasItsIdFormAndCondition`, red first with the 15 kinds added to `WriteKinds()` and no rows: `ids_live_test.go:288: the write kind "mark copy" has no row naming its id form and its condition` (and one line for each of the other 14), `--- FAIL`.

## Departures from the block text, with reasons

1. **`ListSubjects` and `ListOwnKeys` are methods of `bus.Client`**, beside `StreamStatus`. A page that a copy other than the leader answered (or any page error other than a missing stream, a reconnecting or ended connection, or ctx's end) ends the round and lists again within the three rounds, then `ErrUnavailable`. Reason: `streamStatusPageAt` (the other worker's file) returns the leader refusal as a plain error, so I cannot tell it apart from other page errors without editing that file. A page of `ListOwnKeys` below `minSeq` also lists again within the three rounds.
2. **CR8 row.** The test makes the guard's own index read (filtered `STREAM.INFO`) answer the tombstone as absent with `testnats.ReplacedAnswers` (`StaleAnswers`), because `WriteOwnKey`'s create goes through `bus.CreateIfAbsent` as the block says; a "no message" on the caller's read alone never reaches a batch at expectation 0. The batch at 0 is then refused, the guard reads again, finds the tombstone and answers `bus.ErrSubjectExists`.
3. **Added API:** `Marks.WriteBack` (runs `BeforeWriteBack`, then `WriteOwnKey`, or `PurgeOwnKey` where there is no prior), so the `BeforeWriteBack` hook has a caller; `Marks.Identity`. `Write`'s copy failure is an error, not a `WriteResult`; `Delete` takes a `MarkDelete` (session, seq, tombstone, copy revision), since the tombstone needs a value and a revision.
4. **`ReadRecordsUpTo`** names `fanout-fence` in every direct get, so every answer ends with an end of batch that carries `Nats-UpTo-Sequence` (a get that matches nothing answers "404 No Results" with no such header). So each get holds at most 1,023 records.
5. **No `t.Parallel()`** in the new natslive store tests: the package's rig tests do not call it (one does), and each starts three in-process servers.
6. **No envoy_fanout key builder is exported** (native's key constants are used), so the `built` list of `TestEveryPersistedFanoutKindHasACapacityTerm` needs no change.
7. **Reds of the adapter tests:** I wrote `marks_live_test.go` after `marks.go`. Each test's red is a control that fails it: the six named ones, and for the two tests with no named control, `mm-store-put-resend-lands-twice` and `mm-store-write-off-pinned-connection`. The new stored-header rows' red is `mm-store-purge-owner-row-headers`.
8. **`TestAPutSentAgainAtTheSameRevisionLandsOnce`, raise row:** the resend is sent again while it answers Unknown for 10164 (the kept put still in flight), then asserted refused. 10164 is Unknown by the block's outcome rules, and the adapter classifies it so.
9. **`refreshStores`**, at INFRA-8633's architect's request, takes the broader form described above, not the block's one-line gate merge. The `clearDamage` doc comment changed with it, since its stated reason (the refresh writes back its start copy) was no longer true. New test `TestADamageStopDuringARefreshStands`, new control `mm-store-refresh-writes-start-copy`.
10. **Control names I chose,** where the block gives none: `mm-store-own-key-no-owner-condition`, `mm-store-purge-no-owner-condition`, `mm-store-purge-no-own-revision`, `mm-store-gate-beside-revision`, `mm-store-put-resend-lands-twice`, `mm-store-write-off-pinned-connection` and `mm-store-purge-owner-row-headers`. Main's message named `mm-store-refresh-writes-start-copy`.
11. **`TestEveryFanoutWriteKindHasItsIdFormAndCondition`** now runs on a world with the mark stores (`Options{Marks: true}`), and its loop takes a row field `unconditioned`, since `fanout-fence` is a plain put with no `Nats-Expected-Last-Subject-Sequence`.

## Final checks

- `go -C packages/envoy vet -tags natslive ./internal/fanout/store/ ./internal/bus/ ./internal/fanout/fanouttest/` on the final tree, no overlay: no output, exit 0.
- `gofmt -l` on every Go file I changed (`bus/subject_listing.go`, `bus/subject_listing_test.go`, `store/owner_marks.go`, `store/owner.go`, `store/marks.go`, `store/marks_test.go`, `store/owner_marks_live_test.go`, `store/marks_live_test.go`, `store/fence_room_live_test.go`, `store/ids_live_test.go`, `store/stored_headers_live_test.go`, `fanouttest/markhooks.go`, `fanouttest/writekinds.go`): no output.
- The tests: the final run above.
- Use, with wrong inputs: I ran a throwaway natslive test through an overlay and then deleted it. It used partition 1's owner on a rig with the mark stores, and gave these results:
  - `OpenMarks` with no pinned connection → `store: the marks store adapter needs the replica's pinned connection`.
  - `OpenMarks` for partition 4 of 4 → `store: partition 4 is not one of 4`.
  - `WriteOwnKey("owner.1")`, `WriteOwnKey("wake-key")` (a partition-0 key) and `WriteOwnKey("markcopy.a.b")` are each refused with `store: "<key>" is no mark key of partition 1's in envoy_fanout`. The stream is unchanged, and the owner's revision stays 5 and its stop nil.
  - `WriteOwnKey("markcopy.ses_use")` stores at 7, the key reads at 7, and the owner key's revision stays 5. The write is conditioned on the owner key and does not write it.
- Not run, as the brief and the pod rules require: Gazelle, Bazel and the remote-route sets. No BUILD file was touched. The new Go files are in packages whose BUILD files Gazelle writes (`store`, `bus`, `fanouttest`), so the caller's Gazelle run must add `subject_listing.go`, `subject_listing_test.go`, `owner_marks.go`, `marks.go`, `marks_test.go`, `owner_marks_live_test.go`, `marks_live_test.go` and `markhooks.go`.
- CI: not read; this block has no assigned head.

## Scratch

I deleted my scratch directory, `/legion/scratch/tmp/impl9512/mmstore/`, by its exact path. No scratch file is left, and none was in the workspace.
