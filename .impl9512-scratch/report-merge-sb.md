# Report: merge INFRA-8633 stage-b 77ea9a21 into legion/INFRA-9512 (MergeSB)

Workspace: `/legion/scratch/tmp/impl9512/ws-aux`. Nothing pushed; the shared workspace untouched.

## State
- `jj new vyloyrkt 77ea9a21… -m 'chore(merge): …'` made `yqrwsxnr`, parents vyloyrkt 18ccf23c and wtoqwmzu 77ea9a21. Merge base 8c00512bca.
- 11 conflicts reported, the brief's 11. All resolved: `jj resolve --list` answers "No conflicts found at this revision".

## Conflicts and resolutions
- scan/BUILD.bazel, topology/BUILD.bazel: union of both sides' srcs (stage-b: acquire_retry.go, fanout_state_header.go, fixed_infra-8633_value_limit_live_test.go; branch: hold.go, marks_*.go, fanout_marks_infra-9512*.go, fixed_infra-9512*.go). Deps already merged cleanly. Gazelle not run (caller's).
- scan/partition.go: branch's side (`p.dropJoined(through)` then `p.marks.pruneCopies(through)`); stage-b's side is `dropJoined` alone.
- scan/scan.go: branch's side (stage-b's HoldHooks/RetireEnd/BatchBoundReached plus the branch's `Marks`); the rest of 77ea9a21's scan.go (Arm backoff, `failed`, `retries`) merged cleanly.
- scan/routed.go CheckAbsence + scan/marks_absence.go dispatchAbsence (marks_absence.go had no conflict, but holds the loop the branch moved out of CheckAbsence): branch's structure kept (serveMarks, loadViews, readAges, dispatch by kind and origin, pending hold for absence only), 77ea9a21's change folded in:
  - CheckAbsence calls `p.owner.ResolveRetirements(ctx, now)` after readAges (its error logged as in 77ea9a21, a stop returned) and passes its answers to `dispatchAbsence(ctx, owed, again)`.
  - dispatchAbsence takes `again` as queued requests (`queued := append(p.retirements, again...)`); they carry no origin, so they fall to the absence arm.
  - Absence arm: `p.core.RetirementOwed(...)` replaces the registered-at-revision guard (77ea9a21's own replacement of INFRA-8633's line, which governs); a queued or answered request also needs `AbsenceRetirementOwed` (branch's mark rule, control mm-core-owed-ignores-mark); pending hold unchanged. End (b) / move-back arm unchanged.
  - Doc comments of both functions merged.
- protocol/classify_live_test.go, store/fence_room_live_test.go, service/resolver_live_test.go: branch's whole file. Stage-b's copies come only from INFRA-9512's commits taken byte for byte (3c18bc97, 3f07b5e6, e7daf5d4/4f19e44e/7c7eb12c; `jj log` over the range shows no INFRA-8633 commit touching them); `diff -u stage-b branch` shows only branch additions (mark rows; RecordGate test and its gate check; the join's race fix in the pending test and `native.NewContextAuthority`).
- controls/mm-store-refresh-writes-start-copy.patch (add/add): branch's (names both TestADamageStopDuringARefreshStands and TestRecordGateKeepsTheOwnerWriting; stage-b's names the first only, same diff body); hunk headers re-cut to merged owner.go (applied at offset +7: `@@ -595`, `@@ -608`, `@@ -622`).
- controls/pending-stored.patch (add/add): branch's (its partition.go hunk carries `p.marks = newMarksLoop(...)` context, which stage-b's lacks; applies exactly).
- controls/pending-absence-retires.patch (add/add): branch's (it targets marks_absence.go's pending hold; stage-b's targets routed.go's loop, which the branch moved out), with its hunk header moved from line 52 to 56 for the four doc lines the merge adds above (the only difference from the branch's file).
- topology/fixed_infra-9512_test.go, topology/fanout_marks_infra-9512_test.go (no conflict; a compile clash): first vet failed with `vet: topology/fixed_infra-9512_test.go:98:2: stateBatchHeader redeclared in this block` (b84c831c's fixed_infra-8633_test.go declares `func stateBatchHeader`; INFRA-9901's test declares `var stateBatchHeader`). INFRA-8633's name kept; the branch's var renamed `longestStateBatchHeader` (definition + 2 uses).
- scan/marks_absence_live_test.go (no conflict; a test change the merge needs, decided by Main): TestAnAbsenceCheckReadsTheAuthorityBeforeReleasingAMarkedContext/"a context an end (b) released, read at the leader" failed on the merge with `marks_absence_live_test.go:182: the released context's requests name the revisions [4 4 4], want one naming 4`: 77ea9a21's hourly re-publish (ResolveRetirements answers a stored request again an hour after its send while the retirement does not land) and the test's 12 h clock steps past the bound. Now: at least one request; each names the head revision; no two less than an hour apart on the owner's clock (`store.RetirementResolveEvery`); the "none before the bound" check unchanged. To know each request's owner time, the subtest moves the clock through `requestLog.step`, which waits after each move until the committed absence of the released context in envoy_fanout has grown by the move (the check commits after it sends), then logs the requests stored since at that owner time. Doc comment updated to say so.

## Checks
- `go -C packages/envoy vet -tags natslive -p 2 ./internal/fanout/... ./topology/`: exit=0 after the rename, and `vet-exit=0` again on the final tree (after the test change); `gofmt -l` on touched files: empty.
- Final `git apply --check` on each of the 647 `controls/*.patch` (final tree, controls reverted): `ok=647 bad=0`.
- Final state: merge commit `yqrwsxnr 050f34f7`, described from `/legion/scratch/tmp/tmp.kCgvxldqfE/merge-msg.txt` (Resolutions list, trailers Legion-Role and Omp-Session); `jj resolve --list`: "No conflicts found at this revision". Not pushed.
- scan after the test change: TestAnAbsenceCheckReadsTheAuthorityBeforeReleasingAMarkedContext all rows PASS: "a context an end (b) released, read at the leader" 9.11s, "a failed authority read" 21.72s, "no matching retained end (b)" 13.65s, "a later presence restarts the clock" 13.09s; `ok github.com/sjawhar/envoy/internal/fanout/scan 57.683s`.
- `git apply --check` on each of the 647 `controls/*.patch`: `ok=647 bad=0` (run before the topology rename, which no control touches; run again at the end, below).
- protocol (`-tags natslive -parallel 1 -count=1`): TestEverySubjectFamilyHasAClassificationRow, TestEachClassificationRowDecidesItsSubjects, TestTheSessionASubjectNamesIsASessionOfTheNativePath, TestFanoutsOwnRecordsAreNeverRoutedAsSources, TestTheCILaneIsNeverCopied, TestOnlyTheKeptSessionFamilyIsASenderNotice, TestARetirementRequestStaysOwedWhileItsSessionStaysAbsentAtItsRevision, TestAQueuedAbsenceRetirementIsOwedOnlyWhileItsReleaseStands, TestAMarkedSessionsContextsNeverRetireForAbsence: all PASS (0.00s each), `ok github.com/sjawhar/envoy/internal/fanout/protocol 0.167s`.
- topology: TestFanoutMarkTermsVectors, TestTheFanoutMarkRowsCountTheirTerms, TestFanoutStateFixedSettingsContract, TestFanoutLivenessFixedSettingsContract, TestFanoutBucketValuesFitTheServersMaxPayload, TestTheMarkStoresNeedCoversTheirTerms (0.00s each), TestEachFanoutBucketStoresItsLargestValueUnderItsWritesHeaderAtItsLimit (6.11s): all PASS, `ok github.com/sjawhar/envoy/topology 6.229s`.
- store fence-room: TestAContenderWhoseInstallIsRefusedForRoomActivatesOnceBothFencesInstall (21.52s), TestARefreshRefusedForRoomForADayAlerts (17.19s), TestRecordGateKeepsTheOwnerWriting (37.82s; subtests 16.19s, 21.64s), TestADamageStopDuringARefreshStands (22.96s), TestARefreshOverAnUnreadableFenceWaitsAndStoresOnceItReads (11.00s): all PASS, `ok github.com/sjawhar/envoy/internal/fanout/store 110.914s`.
- scan (merged tree, `-tags natslive -parallel 1 -count=1 -timeout 1500s`): TestAcquisitionRetryWaits (5 rows, 0.00s), TestAFailingAcquisitionStoresCopyFenceVersionsOnlyAsItsBackoffAllows (rows 12.55s, 21.49s; logs "by 125 s replica B stored 16 copy-fence versions", "by 3600 s … 19", "by 7200 s … 23"), TestTheMarkStepCallsSetPendingAndEndPending (15.79s), TestAnInPlaceRecoveryKeepsTheMarkedSessions (14.41s): PASS. TestAnAbsenceCheckReadsTheAuthorityBeforeReleasingAMarkedContext: rows "no matching retained end (b)" (11.09s), "a failed authority read" (28.39s), "a later presence restarts the clock" (11.61s) PASS; row "a context an end (b) released, read at the leader" (10.30s) FAIL `[4 4 4]` before the test change above; rerun after it below.
- service (resolver_live_test.go, all 13 tests in one run, `-tags natslive -parallel 1 -count=1 -timeout 2400s`, `ok`-less: `FAIL github.com/sjawhar/envoy/internal/fanout/service 835.014s`): PASS TestAnUnavailableContextHoldsOnlyItsSession (8.87s), TestAHeldSessionResumesInOrderWhenItsContextResolves (14.88s), TestAReplacingRegistrationEndsTheHoldFromItsCut (16.02s), TestASessionHoldEndsOnlyWhenItsLastCauseEnds (17.10s), TestRetentionPastAHeldSourceMovesTheHoldToTheFirstRetainedSource (18.81s), TestTheHoldSurvivesARestartAndATakeover (13.80s), TestHoldCausesAreReDerivedAtActivation (35.69s), TestQueuedWritesEnterTheHoldWhenItsCauseBegins (61.48s), TestHoldPositionAnswersTheSessionsLowestHeldSource (17.84s), TestALongHoldDelaysNoOtherSessionsCopiesAfterATakeover (15.26s), TestADrainCatchesUpBeforeItsSessionLeavesTheHold (570.82s: rows 525.33s, 45.49s), TestAHookRegisteredTwiceFailsTheServicesStart (12.99s); FAIL TestAPendingSessionStopsItsAbsenceRetirementsButNotItsWakesOrItsRetireHook (31.32s) with `resolver_live_test.go:886: partition 0's checkpoint is at 8 while the session is pending below the bound, want below the mark 8`. Run alone afterwards it passed 5 times of 5 (`-count=1`: 10.93s; `-count=4`: 13.71s, 21.59s, 20.24s, 12.00s, `ok … 67.584s`): flaky under the pod's load, cause not found. These existing tests are over the 25 s budget (QueuedWrites, ReDerived, Drain); none is new.
- controls proved on the merged tree (apply, the header's test, `git apply -R`):
  - pending-absence-retires: `--- FAIL: TestAPendingSessionStopsItsAbsenceRetirementsButNotItsWakesOrItsRetireHook (8.48s)`, `resolver_live_test.go:883: the owner requested 5 retirements of the pending session's absent context, want none`; reverted.
  - pending-stored: `--- FAIL: TestAPendingSessionStopsItsAbsenceRetirementsButNotItsWakesOrItsRetireHook (150.60s)`, `resolver_live_test.go:930: testwait: … gave up waiting for the restarted owner to request the absent context's retirement, the session not pending … last read: 1`; reverted.
  - mm-store-refresh-writes-start-copy: `--- FAIL: TestRecordGateKeepsTheOwnerWriting (23.51s)` (both rows: `fence_room_live_test.go:282: after the refresh the owner key holds the gate <nil>, want {MarksStreamID:marks-1 …}`), `--- FAIL: TestADamageStopDuringARefreshStands (8.35s)` (`fence_room_live_test.go:351: after the refresh the owner key holds {Term:1 Holder:replica-a Phase:active … Damaged:<nil> …}, want the phase damaged at 3`); reverted.
- scan TestAnOwnerRequestsTheRetirementOfAContextAbsentPastTheLimit (`-timeout 170s`, its control's command): FAIL on the merge, and FAIL the same way on stage-b's own head 77ea9a21 (`git archive 77ea9a21 packages/envoy` into scratch, `GOWORK=off`, same command). The parent test passes its first request; the subtest "a refused request stays owed until the stream accepts again" fails because its owner stops: both runs print `rig_live_test.go:224: partition 0's run ended with store: the owner of partition 0 at term 1 stopped: store: the liveness key no longer holds the owner's renewal: renew partition 0's liveness at revision 1: nats: nats: API error: code=400 err_code=10071 description=wrong last sequence: 0: nats: key revision mismatch`, and the merge's goroutine dump holds no Run goroutine of the subtest's partition. Merge: `absence_live_test.go:119: … gave up waiting for the kept retirement request to be stored once the stream accepts again … last read: 0` (the refusal was logged first). Stage-b: `absence_live_test.go:112: … gave up waiting for the owner's refused retirement request`. The owner renews its liveness on its clock (`store.(*Owner).renew`, `clock.NewTicker(o.clock, …)`), the subtest's fake clock, and "renew … at revision 1" is the first renewal after the key's creation, which found the key gone: [INFERENCE] the subtest's register, awaitMarker and fillUp took longer than the liveness bucket's 7-second age before the fake clock first moved, on this loaded pod; nothing in the merge's resolution touches it. The first combined scan run hung on this subtest for 13 minutes before I stopped it.

## Open points for the caller
- The requests that `ResolveRetirements` answers carry no `Origin`, so dispatchAbsence weighs them as absence requests. No code in this merge sends an end (b) or move-back request, but the shared workspace's `scan/marks_ends.go` (mm-ends) does. Once it joins, an end (b) request whose answer is lost, or that is stored but whose retirement does not land, comes back from the store an hour later without its origin. `RetirementOwed` then drops it, because only a tick sets `p.owed`. Carrying the origin across the store's kept map is mm-ends' integration, not this merge's.
- INFRA-9901's `longestStateBatchHeader` (a 64-byte batch id, sequence 2^62-1, owner key `owner.4294967295`) differs from b84c831c's `topology.FanoutStateBatchHeader` (a 32-character id, 1,000 messages, the `router` slot). INFRA-9901's is the longer, so its mark sizing stays conservative. This merge leaves it unchanged.
- Two tests fail outside the resolution: the retirement-refusal subtest (also fails on stage-b) and one flaky pending-test run. Details are under Checks.
- Scratch: logs are in `/legion/scratch/tmp/tmp.kCgvxldqfE/` and the side files are in `/legion/scratch/tmp/tmp.sd03UuaDEe/`. The stage-b extract `…/tmp.kCgvxldqfE/sb` has been removed.

## Second merge (stage-b 5043396c)
- `jj new yqrwsxnr 5043396c… -m 'chore(merge): merge INFRA-8633 stage-b 5043396c into legion/INFRA-9512 (INFRA-9512)'` made `xzztpqlw`. There were 6 conflicts, all resolved (`jj resolve --list`: no conflicts). The message is at `/legion/scratch/tmp/tmp.kCgvxldqfE/merge-msg-2.txt`, with a Resolutions list and both trailers. `jj describe` is the last step of job bg_920.
- Main approved decisions (1)-(5), which give one CLIENTS account. Check: `internal/nativeaccounts` is imported only by fanouttest, the test rig, so no production grant row is involved. Part (11)'s FanoutGrant governs: a queue-group subscription to the move back and `_R_.>` answers.
- Resolutions:
  - nativeaccounts.go: the branch's always-rendered CLIENTS account with its callout and crossings, now on `listenerwire.MoveBackSubject`, with stage-b's FanoutGrant and its doc comment. Removed `nativeaccounts.MoveBackSubject` and `Layout.MoveBackImporters`, the second export.
  - fanouttest.go and clients.go: the branch's versions (ConnectClients and ClientsGrant). Removed part (11)'s RigConfig.Clients, its second CLIENTS account and authorization block, and its callout. Kept `OperatorEntry`, and kept `SessionClient` as `SessionClientName`, because the branch's sessions.go has a `SessionClient` type (vet: "SessionClient redeclared in this block").
  - Departure from (3): instead of a `ConnectClient` wrapper, both call sites in moveback_live_test.go now call `ConnectClients`, and the test starts with `startHoldWorld(t, 2, …)`.
  - movetool.go and movetool_live_test.go: use `listenerwire.MoveBackSubject`. The test's stand-in for fan-out now uses `ChanQueueSubscribe` in `MoveBackQueue`, the only subscription part (11)'s grant allows. This is a test change the merge needs.
  - Both BUILD files: union. In fanouttest/BUILD the conflicts were taken from stage-b's side (jwt, jetstream, nkeys) and `authority.go` was restored. In store/BUILD, `settle_live_test.go` was added.
  - pending-absence-retires.patch: the branch's.
  - fanout-grant-no-moveback.patch did not apply on the merged nativeaccounts.go. I re-cut it: hunk header `@@ -548,9 +548,10 @@`, and the last context line is now the doc line of `serviceImportReplies`. The proof after the re-cut has not been run (see below).
- Checks:
  - `go -C packages/envoy vet -tags natslive -p 2 ./internal/fanout/... ./topology/ ./listenerwire/... ./internal/nativeaccounts/`: `vet-exit=0`. `gofmt -l` on the touched files: empty.
  - All PASS (`-parallel 1 -count=1`):
    - TestTheMoveBackEndpointRetiresForTheOperatorAloneWhileServing (10.09s).
    - TestTheFanoutUserIsRefusedOutsideItsPermissions (8.89s).
    - TestTheMoveToolStandInSendsAsTheOperatorEntry (2.52s).
    - TestABackfillCopyStoredAgainUnderANonceSettlesWithItsRegistration (5.01s).
    - TestARebuiltCopyStoredAgainUnderANonceSettlesPastTheRebuildInPlace (5.89s).
    - The `./internal/nativeaccounts/` package (`ok … 41.291s`).
  - Part (11)'s 10 new controls, the 8 named plus the 2 nonce controls from afdc3e2f: logs are `/legion/scratch/tmp/tmp.kCgvxldqfE/ctl2-<name>.log`.
    - end-hook-before-heads-view: FAIL as wanted, `moveback_live_test.go:159: the first retire: replica-b's retire-end hook was called with {…routine:true retired:false}, want it called … once its heads view holds the sessi…`.
    - fanout-grant-no-moveback: APPLY FAILED in the loop. Re-cut after that; its proof is not yet run.
    - The other 8: results arrive from bg_920, as is the final `git apply --check` count.
- bg_920 results. Each control was applied, its header test run with `-parallel 1`, then reverted:
  - FAIL as wanted:
    - moveback-answers-not-serving: `moveback_live_test.go:219`.
    - moveback-any-requester: `:189`.
    - moveback-retire-done-on-publish: `:148`.
    - moveback-retire-no-responder-done: `:204`.
    - moveback-retire-own-partitions-only: `:148`.
    - retire-done-without-end-hook: `:173`.
    - rebuild-settle-from-write-source: `settle_live_test.go:119`.
    - settle-from-write-source: `settle_live_test.go:48`.
    - end-hook-before-heads-view: `:159`.
  - fanout-grant-no-moveback: re-cut after the loop and now applies (counted in the check below), but its failing run is not yet proven.
- Final `git apply --check` over 657 patches: `ok=656 bad=1`. `pending-stored.patch` no longer applies: 5043396c moved the lines its partition.go hunk targets. It needs a re-cut and a new proof against TestAPendingSessionStopsItsAbsenceRetirementsButNotItsWakesOrItsRetireHook. NOT DONE.
- Merge described: `xzztpqlw 931cb30e`; `jj resolve --list`: no conflicts. Not pushed.
- Stopped at the run's request budget. Remaining:
  1. Re-cut pending-stored.patch on the merged partition.go and hold.go, and prove it.
  2. Prove fanout-grant-no-moveback with `go -C packages/envoy test -tags natslive -parallel 1 -count=1 -timeout 170s -run '^TestTheFanoutUserIsRefusedOutsideItsPermissions$' ./internal/fanout/fanouttest/`.
  3. Run `git apply --check` over every control again.
  4. Update the merge message's Resolutions with both control re-cuts.
- Remaining items done:
  - pending-stored.patch: re-cut on the merged partition.go. The hunk is now `@@ -276,7 +276,7 @@`, and its context includes 5043396c's `retires: make(chan retireCall),`. Proven: `--- FAIL: TestAPendingSessionStopsItsAbsenceRetirementsButNotItsWakesOrItsRetireHook (150.89s)`, `resolver_live_test.go:933: … gave up waiting for the restarted owner to request the absent context's retirement, the session not pending`. Reverted.
  - fanout-grant-no-moveback.patch (re-cut earlier). Proven: `--- FAIL: TestTheFanoutUserIsRefusedOutsideItsPermissions (4.29s)`, `permissions_live_test.go:97: the server refused the Subscription to envoy.fanout.v1.moveback: nats: permissions violation: … using queue "envoy-fanout"`. Reverted.
  - `git apply --check` on each control: `ok=657 bad=0`.
  - The merge message now lists the SessionClientName rename (with its reason) and both re-cuts. Re-described with `jj describe -r xzztpqlw`.

## WIP commit trxoqkpk on xzztpqlw (ws-aux)
- Final commit: `trxoqkpk d7ce1f66`, no conflicts. Resolved in `jj new trxoqkpk` children and squashed in twice: first to b81f6b1a, then to d7ce1f66. The working copy is an empty child.
- Conflict resolutions:
  - scan/marks_absence.go: merge1's dispatchAbsence doc and `queued := append(p.retirements, again...)`, plus the WIP's `now` parameter: `dispatchAbsence(ctx, now, owed, again)`. The WIP's wake storing and `absenceHeld` check, outside the conflict, are kept as merged.
  - scan/routed.go: the WIP's `p.noteCopyAges()` after `readAges`, then merge1's `ResolveRetirements` block, then `return p.dispatchAbsence(ctx, now, owed, again)`.
  - scan/marks_absence_live_test.go: merge1's doc for TestAnAbsenceCheckReadsTheAuthorityBeforeReleasingAMarkedContext, plus the WIP's sentence on a release that a new end removes.
  - controls/pending-absence-retires.patch: the WIP's body (it keeps the `absenceHeld` hold and drops the pending one), with the hunk moved to `@@ -61,7 +61,8 @@`.
- Not a conflict, but the build broke: the WIP's service/marks_waiting_live_test.go (a skipped test) used `nativeaccounts.MoveBackSubject`, which merge2 removed. Vet failed with `marks_waiting_live_test.go:47:86: undefined: nativeaccounts.MoveBackSubject`. It now uses `listenerwire.MoveBackSubject`.
- Checks:
  - `go -C packages/envoy vet -tags natslive -p 2 ./internal/fanout/... ./internal/nativeaccounts/`: `vet-exit=0`.
  - pending-absence-retires: `git apply --check` passes. Applied, `--- FAIL: TestAPendingSessionStopsItsAbsenceRetirementsButNotItsWakesOrItsRetireHook (11.10s)`, `resolver_live_test.go:889: the owner requested 5 retirements of the pending session's absent context, want none`; reverted.
  - marks_absence tests, run on b81f6b1a (`ok … scan 126.342s`); the only later change is the one test file above, in service. All PASS:
    - TestAnAbsenceCheckReadsTheAuthorityBeforeReleasingAMarkedContext, all 5 rows: released 14.47s, no matching (b) 12.61s, a release a new end removes 17.58s, failed read 31.11s, later presence 14.65s.
    - TestARefusedAbsenceRetirementIsCheckedAgainBeforeItsRetry, both rows: 20.85s, 15.02s.
