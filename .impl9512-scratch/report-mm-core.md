# Report: block mm-core (INFRA-9512) — DONE (second turn)

Workspace: /legion/workspaces/cybermonklabs/legion/infra-9512. No commit, no jj/git write (control patches only through
`git apply` / `git apply -R` on the working copy, each reversed). No Bazel. No subagents.

## Second turn (Main's items a-d)

(a) Classification rows for the two base families, both `ClassServiceRecord`, beside the listener's own lanes in `classify.go`:
- `envoy.private.direct_send.>`. Writer read: `internal/bus/direct_send_receipt.go`. `RecordDirectSendOrigin` and
  `RecordDirectSendHandling` write the listener's origin and handling receipts of a direct send under
  `envoy.private.direct_send.origin.*.*.*` / `handled.*.*.*.*.*.*`, and only the listener reads them back
  (`DirectSendReceivedAt`, `awaitDirectSendRecord`). It is a private stream subject and the listener's own lane, never a
  session's mail, so fan-out must never route it: another service's record.
- `notifications.envoy.github_rate.>`. Writer read: `githubrateevents/githubrateevents.go`. Its `Pass` publishes each program's
  GitHub API use into ENVOY_NOTIFICATIONS once a minute per scope (`contracts.GithubRateSubject`). `bus` carries it as a reader's
  own lane (`readerOwnStreamLanes`), which no session consumer's filter holds (`bus.StreamSubjects` leaves it out). It is no
  session's mail, so fan-out must never route it: another service's record.
- Row assertions added to `TestEachClassificationRowDecidesItsSubjects`: one subject of each family, plus a mark subject and an
  owner lane. Seen failing first (both new rows read `unroutable`, and `TestEverySubjectFamilyHasAClassificationRow` named both
  families), then `--- PASS` for both tests. I also updated the docs of `ClassServiceRecord` and `ClassOwnRecord`.

(b) The presence reader (`store/readers.go`), test first: see "Files changed" and "Tests".

(c) Controls: see "Controls".

(d) Final checks: see "Final checks".

## Files changed

- `packages/envoy/internal/bus/stream_status.go`: `StreamStatus.MaxAge`; `streamPageConfig.MaxAge` (`json:"max_age"`); assigned in `(*subjectsPage).status`.
- `packages/envoy/internal/bus/stream_status_test.go`: `TestStreamStatusDecodesMaxAge` (+ `agedStatusPage`).
- `packages/envoy/internal/bus/stream.go`: `privateNativeSubjects` (`native.MarkOwnerPrefix+">"`, `native.OwnerWakePrefix+">"`), `PrivateNativeSubjects()`, `IsPrivateNativeSubject`; `OverlapsPrivateStreamSubject` reads both lists. `streamSubjects` unchanged.
- `packages/envoy/internal/bus/native_subject_project_test.go`: `TestTheMarkFamiliesArePrivateSubjects` (untagged file, as `bus` puts in-process tests).
- `packages/envoy/internal/bus/testdata/private-stream-subjects.json`: 8 rows (a mark literal, an owner-lane literal, both wildcards; each with and without roles).
- `packages/envoy-client/src/stream-topics.ts`: both prefixes in `PRIVATE_STREAM_SUBJECTS` (Main approved; Main adds the changelog fragment).
- `packages/envoy/internal/nativeaccounts/private_native_subjects_live_test.go` (new, natslive): `TestEveryPrivateNativeSubjectIsANotificationsSubject`.
- `packages/envoy/cmd/listener/api_test.go`: `TestTheMarkFamiliesAreRefusedAtSubscribe` (+ `listenerwire/native` import).
- `packages/envoy/listenerwire/native/subjects.go`: `Families()` gains both families.
- `packages/envoy/internal/contracts/subject_project.go`: two `noProject` rows after the retire row.
- `packages/contracts/src/envoy-native-subjects.ts` (`envoyNativeFamilies`), `packages/contracts/src/subject-project.ts` (two `none` rows, constants only), `packages/contracts/fixtures/envoy-native/subjects.json` and `fixtures/subject-project.json` (`families`).
- `packages/envoy/internal/fanout/protocol/classify.go`: `ClassMark` (`Session` = sid, `Key` = `<owner>.<sid>`, refused shapes are `ClassUnroutable` with `ParseMarkSubject`'s reason); owner lane is a `ClassOwnRecord` row; two `ClassServiceRecord` rows for `envoy.private.direct_send.>` and `notifications.envoy.github_rate.>` (item a); docs of `ClassOwnRecord`/`ClassServiceRecord`.
- `protocol/classify_live_test.go`: four rows in `TestEachClassificationRowDecidesItsSubjects` (one per new family, mark, owner lane).
- `packages/envoy/internal/fanout/store/readers.go`: `store.Presence` is now `{Key, Rev, At, Removed}`, with the session read from `Key` in the core; `take` passes every entry of the partition, markers as `Removed`; `readMessage.removes` also reads `Nats-Marker-Reason` (`markerReasonHeader`, which a subject-delete marker carries with no `KV-Operation`, nats-server v2.15.4 `filestore.go:7745-7752`); `Apply` calls `core.PresenceEntry`; `reader.maxAge` is kept from the activation's leader read, before the `holds` check; `PresenceReader.MaxAge()`.
- `packages/envoy/internal/fanout/store/readers_entries_live_test.go` (new, natslive): `TestThePresenceReaderPassesEveryEntry`. No `t.Parallel()`: no test in `store` calls it, since each starts its own three-server rig.
- `packages/envoy/internal/fanout/controls/`: 16 new patches (listed under Controls).
- `protocol/protocol.go`: `RewakeInterval` (24h); `Config.Marks`, `Config.RewakeInterval`; `WriteMark`, `WriteReadReleased`, `WriteMarkWake`; `RetirementOrigin` (`OriginAbsence`, `OriginEndB`, `OriginMoveBack`); `WakeKind` (`WakeCopy`, `WakeRewake`, `WakeLapse`); `MarkWake`; `Write.Origin`, `Write.MarkWake`; the partition's mark state (kept out of `State`).
- `protocol/absence.go` (rewritten): `Tick` decides by view (`absenceDue`); `AbsenceRetirementOwed`; `rewake()`.
- `protocol/marks.go` (new): `MarkView`/`SettledView`/`Standing`/`Ended`/`PendingView`, `MarkOutcome` (`MarkSettled`, `MarkRefused`), `SetMarked`, `ResumeMark`, `MarkPending`, `MarksLoaded`, `Release`, the mark step.
- `protocol/markwakes.go` (new): `OldestWaiting` (`WaitingCopy`, `NoneWaiting`), `HandledPosition`, `CopyAges`/`CopyAge`, copy and tick wakes, `markWakeWrite`.
- `protocol/presence.go` (new): `PresenceEntry`, `PresenceMaxAge`, `PresenceKey`, `PresenceRev`, `CarryPresenceFrom`, lapse weighing.
- `protocol/route.go`: `ClassMark` goes to the mark step; `copies` adds copy wakes. `protocol/backfill.go`: backfilled copies of a marked session owe a copy wake.
- Tests: `protocol/marks_live_test.go` (new), `protocol/markwakes_live_test.go` (new), `protocol/absence_live_test.go` (the wake test checks every `WriteMarkWake` has its payload and no other write has one).

## Tests and their last runs (pod, `-parallel 1 -count=1`)

- Seen failing first, then passing:
  - `TestStreamStatusDecodesMaxAge`: red was a compile failure (`MaxAge undefined`); then `--- PASS`.
  - `TestTheMarkFamiliesArePrivateSubjects`: red with an empty list (`IsPrivateNativeSubject("notifications.envoy.mark.owner.owner-a.ses_a") = false, want true`); then `--- PASS`.
  - The client `stream-topics.test.ts`: red `(fail) a topic reaching a private stream subject is the listener's rule, case for case`; then `12 pass 0 fail`.
  - `TestEverySubjectProjectFamilyIsAPrefixAndWildcardOrALiteralSubject`: red; then `--- PASS`.
  - `TestNativeSubjectVectors` (natslive): red on `Families()`; then `--- PASS`.
  - The contracts TS tests (`envoy-native-subjects`, `subject-project`, `subject`, `barrel`): red `(fail) each native family has a row of subjectProject…`; then `45 pass 0 fail`.
  - `TestThePresenceReaderPassesEveryEntry`: red first as a compile failure (`reader.MaxAge undefined`), then a behaviour red with the reader's new code but no `Nats-Marker-Reason` check (`readers_entries_live_test.go:89: after a subject-delete marker the core holds {Key: Rev:0 …} (false) …, want revision 5, removed true`), then `--- PASS`.
  - `TestEachClassificationRowDecidesItsSubjects` and `TestEverySubjectFamilyHasAClassificationRow`: red (`Classify(notifications.envoy.github_rate._app.7) = {Class:unroutable …}`; `… envoy.private.direct_send.> lies under 0 classification rows`), then `--- PASS`.
- Red shown through a control, because the test came after its code or its first run came after the code compiled: every protocol test (the controls table names one or more for each), `TestTheMarkFamiliesAreRefusedAtSubscribe` and `TestEveryPrivateNativeSubjectIsANotificationsSubject`.
- Final runs (pod, one process at a time):
  - every protocol test by name (52 top-level tests: the names `go test -tags natslive -list '.*' ./internal/fanout/protocol/` gives, joined into `-run`): 52 `--- PASS`, `ok github.com/sjawhar/envoy/internal/fanout/protocol`. This includes my nine named tests, the extended wake test, `TestTheAbsenceClockDecidesEachCase`, `TestEverySubjectFamilyHasAClassificationRow` and `TestEachClassificationRowDecidesItsSubjects`.
  - the store reader tests by name, 17 tests (every test of `readers_live_test.go`, `readers_restore_live_test.go` and `readers_entries_live_test.go`; the reader's `deliver` and `take` changed): 17 `--- PASS`, `ok github.com/sjawhar/envoy/internal/fanout/store 113.321s`.
  - `internal/bus` by name, without the overlay (mm-store's file builds now): `TestStreamStatusDecodesMaxAge`, `TestTheMarkFamiliesArePrivateSubjects`, `TestReachesPrivateStreamSubjectBoundsInterests`, `TestTheAgentInputFamilyIsAPrivateStreamSubject`, `TestContextRecordFamiliesAnswerNoProject`, `TestStreamStatusCombinesOnlyPagesOfOneStream` and `TestStreamStatusDecodesDenyDeleteAndAllowMsgTTL` all `--- PASS`.
  - `TestEveryFamilyTheBusCarriesHasASubjectProjectRow` fails, from the base and not from these edits: `subject_project_coverage_test.go:74: the bus carries "envoy.private.direct_send.>", which the census does not name`. The census (`subjectProjectCensus`) has no entry for the listener's direct-send lane, which the base already carries; I changed neither `streamCarriedSubjects` nor the census. It is outside my paths, so I left it unfixed.
  - `cmd/listener` by name: `TestTheMarkFamiliesAreRefusedAtSubscribe` and `TestSubscribeHandlerNamesThePrivateRuleBeforeTheUncapturedOne` both `--- PASS`, `ok`.
  - `nativeaccounts`: `TestEveryPrivateNativeSubjectIsANotificationsSubject` `--- PASS`.

## Final checks

- `go -C packages/envoy vet -tags natslive ./internal/fanout/protocol/ ./internal/fanout/store/ ./internal/contracts/` and `… ./internal/bus/`: no output.
- `gofmt -l` on every changed Go file: no output.
- `bun run --cwd packages/contracts check:go`: exit 0. `bun run typecheck` in `packages/contracts` and `packages/envoy-client`: no output after the command line. `bunx biome check` on the changed TS and JSON: `Checked 5 files … No fixes applied` and `Checked 1 file … No fixes applied`. No TS changed after those runs.
- My scratch dir `/legion/scratch/tmp/impl9512/mmcore` (the bus overlay) is deleted.

## Controls

All are in `packages/envoy/internal/fanout/controls/`, in the existing form. Each was checked with `git apply --check -v`
(no offsets), applied, its test run by name (`-parallel 1 -count=1`, `-tags natslive` for protocol, store and nativeaccounts;
`internal/bus` with the overlay while mm-store's file did not build), seen failing, then reversed with `git apply -R`. Each
control is the red-first evidence for the test it fails.

| Control | Test | Failing line |
| --- | --- | --- |
| mm-vmail-retire-absent | TestAMarkedSessionsContextsNeverRetireForAbsence | `marks_live_test.go:168: the ticks owe retirements ["ses_a/c1@72h0m0s" "ses_b/c2@72h0m0s"], want ["ses_b/c2@72h0m0s"]` |
| mm-vmail-lapse-while-stopped | TestAMarkedSessionsContextsNeverRetireForAbsence | `marks_live_test.go:190: before the views load the ticks owe retirements ["ses_a/c1@201h0m0s" "ses_b/c2@201h0m0s"], want none` |
| mm-vmail-presence-alone | TestAbsenceCountsFromTheLaterOfEndAndPresence | `marks_live_test.go:240: the ticks owe retirements ["ses_a/c1@150h0m0s"], want ["ses_a/c1@172h0m0s"]` |
| mm-vmail-keep-after-end | TestAbsenceCountsFromTheLaterOfEndAndPresence | `marks_live_test.go:240: the ticks owe retirements [], want ["ses_a/c1@172h0m0s"]` |
| mm-vcopy-cr37-retire-pending | TestAPendingMarkStopsOnlyItsSessionsRetirements | `marks_live_test.go:430: while ses_a's mark is pending the ticks owe retirements ["ses_a/c1@72h0m0s" "ses_b/c2@72h0m0s"], want ["ses_b/c2@72h0m0s"]` |
| mm-vcopy-cr37-no-wake-pending | TestAPendingMarkStopsOnlyItsSessionsRetirements | `marks_live_test.go:416: the copy owes mark wakes [], want one copy wake of the copy stored at 2h` |
| mm-core-pending-holds-copies (block's unnamed "holds later copies" control) | TestAPendingMarkStopsOnlyItsSessionsRetirements | `marks_live_test.go:412: a copy of ses_a's direct mail while its mark is pending goes to [], want ses_a/c1` |
| mm-core-owed-ignores-mark | TestAQueuedAbsenceRetirementIsOwedOnlyWhileItsReleaseStands | `marks_live_test.go:374: owed before its release, want not` (and `:383 … after a newer mark removed the retained (b)`) |
| mm-core-age-from-handled-alone | TestTheOldestWaitingReadSettlesThePendingAge | `markwakes_live_test.go:298: with c2's handled position alone the age = {… Pending:false Waiting:true}, want still pending, 2h from the activation` |
| mm-core-age-not-pending-at-activation (new, red evidence) | TestAPendingAgeReadCountsFromActivation | `markwakes_live_test.go:255: ses_a's age at 2.5h = {Session:ses_a Age:0s Pending:false Waiting:false} (true), want a pending read of age 90m, …` |
| mm-vcopy-cr50-no-lapse-decision | TestAMarkedSessionOwesAWakeOnItsCopyAndAgainEachInterval | `markwakes_live_test.go:123: the mark wakes are ["copy@1m0s/rev7"], want the copy wake, then one lapse wake once the write is an hour old` |
| mm-core-mark-unclassified (new, red evidence) | TestClassifyNamesTheMarkSubject | `marks_live_test.go:109: Classify("notifications.envoy.mark.owner.owner-a.ses_a") = {Class:unroutable … Reason:no row names the subject}, want {Class:mark …}` |
| mm-core-mark-wake-no-payload (new, red evidence) | TestACopyToASessionWithNoPresenceForSixtySecondsOwesOneWake | `absence_live_test.go:208: a mark wake carries no payload: {Kind:mark_wake Session:ses_b …}` |
| mm-vmail-hold-ended-binding (mm-rules', the "then" test) | TestALateContextOfAnEndedBindingGoesByAbsence | `marks_live_test.go:308: the ticks owe retirements [], want ["ses_a/c1@122h0m0s"]` |
| mm-vmail-release-after-entry-goes (mm-rules', the "then" test) | TestALateContextOfAnEndedBindingGoesByAbsence | `marks_live_test.go:326: the ticks owe retirements ["ses_a/c1@216h0m0s" "ses_a/c2@216h0m0s"], want none under the newer mark` |
| mm-core-status-drops-age | TestStreamStatusDecodesMaxAge | `stream_status_test.go:103: the max age of {"max_age":30000000000} = 0s, want 30s` |
| mm-vowner-families-public | TestTheMarkFamiliesArePrivateSubjects | `native_subject_project_test.go:89: ReachesPrivateStreamSubject("ses_a", "notifications.envoy.mark.owner.owner-a.ses_a", []) = false, want true` |
| mm-vowner-families-public (then) | TestTheMarkFamiliesAreRefusedAtSubscribe | `api_test.go:3800: warnings = ["notifications.envoy.mark.owner.owner-a.ses_marked_0 is registered, but no stream subject captures it yet, …` (both subtests fail) |
| mm-vowner-families-public (red evidence) | TestEveryPrivateNativeSubjectIsANotificationsSubject | `private_native_subjects_live_test.go:20: bus.PrivateNativeSubjects() names no family` |
| mm-core-reader-skips-markers | TestThePresenceReaderPassesEveryEntry | `readers_entries_live_test.go:72: after a delete marker the core holds {… Rev:1 … Removed:false} (true) …, want revision 2, removed true` (also `:80` purge, `:89` subject-delete) |

## Departures and choices

1. `Pending{Kind; Prior *SettledView}` became `PendingView{Kind; Prior SettledView; Owner; P}`.
   - The name `Pending` is taken by INFRA-8633's held-source type.
   - `Prior` is a plain interface; nil means unmarked.
   - `Owner` and `P` are added because a pending create (`PendingOwnPut{}`, which holds nothing) still owes wakes, and those name the owner, the lane and P. A write-back's `Kind.Mark` is used where present.
2. `Standing`/`Ended` hold the whole `native.MarkRecord`. The end's application time is `Record.Ended.At`, not a separate `endApplied` field. `SetMarked` and `ResumeMark` return an error for a malformed view.
3. `ReadReleased{Key}` is the write kind `WriteReadReleased` (Session, Context, Revision), so `scan` dispatches it by kind as the block says.
4. `ResumeMark` takes `MarkSettled{View}` or `MarkRefused{}`. A refusal sets the view back to `Prior`.
5. `Config.Marks` (opt-in) gates "no absence retirement until the views load" (`MarksLoaded(activatedAt)`, which also starts the age reads), so INFRA-8633's own uses of the core are unchanged. `Config.RewakeInterval` defaults to 24h.
6. Decided copies vs handled positions. The core cannot know a decided copy's mailbox sequence. It counts such a copy as handled once a handled position passes every mailbox position it knew for that context at decision time. A decided copy's `OldestSeq` is its source sequence; a read copy's is its mailbox sequence. Re-wakes are owed for any known waiting copy, even while the age read is pending. A lapse wake takes the place of a re-wake that is due at the same tick.
7. A pending view stops release reads as well as retirements. Any view change drops the session's releases.
8. `CarryPresenceFrom` does not carry the max age; `mm-apply` sets it again.
9. #12707 (718c2b293d, in this base) deleted three tests the block names, and I did not re-add them (per Main):
   - `TestEveryPrivateStreamSubjectHasALiteralSharedCase`
   - `TestEveryStreamSubjectIsClassifiedForInterestRegistration`
   - `TestEveryNativeEnvoyFamilyHasASubjectProjectRow`

   I read #12707's diff. Its only added bus tests are `TestASessionConsumerHandsOverItsOwnMessagesInBothFormsBehindOtherSessionsTraffic`, `TestTheListenerRefusesAServerThatSkipsAFilter` and `TestAStartAndTheKeeperLeaveAnUncappedStreamOnAServerThatDoesNotCapIt`; none covers the same property. Coverage that remains: `TestReachesPrivateStreamSubjectBoundsInterests` and the client test read the new shared rows; the families rows are held by `TestNativeSubjectVectors`, `TestEverySubjectProjectFamilyIsAPrefixAndWildcardOrALiteralSubject` and `TestEverySubjectFamilyHasAClassificationRow`.
