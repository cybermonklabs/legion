# Report: block mm-rig (INFRA-9512, plan v53), stopped early

Workspace: `/legion/scratch/tmp/impl9512/ws-aux`. Main asked me to stop because the pod is being deleted. I made no commit and no jj or git write. **This block is not finished.** The tree holds edits that are partly done, and one of them does not compile yet (see "State of the tree").

## Done, with tests that passed

All runs used `-tags natslive -parallel 1 -count=1 -v`, from `packages/envoy`. I watched each test fail before I wrote the code that makes it pass.

- `internal/fanout/fanouttest/settings.go` (new, natslive) adds:
  - `Scale` and `Scaled(f)`.
  - `MarkSettings` and `Settings(t, scaleAllowed, scale)`, which calls Fatalf on a non-zero scale unless `scaleAllowed`. It also calls Fatalf on a factor outside (0,1).
  - `Longest()`.
  - Record values, which I chose: NotificationsAge, CopyTTL, RoleDeadline and PositionKeep 11 min; PresenceAge 90 s; Heartbeat 30 s; HandBackReap 30 s; AbsenceBound 2 min; ReWake 3 min; EndKeyKeep and TombstoneKeep 15 min; UnhandledAlert, IdentityPurge, ReconcileHeld and RestoredWindow 1 min each.
  - Test `settings_test.go`: `--- PASS: TestTheSettingsRefuseTheScaleUnlessAllowed (0.00s)`.
- `internal/fanout/scan/scan.go` adds `EndReaderConsumerConfig(partition)`: `ReaderConsumerConfig(topology.SessionEndsBucket, p)` with the filter `$KV.envoy_session_ends.end.>`. It also adds an import of `listenerwire/native`.
  - Test `scan/end_reader_test.go`: `--- PASS: TestTheEndReaderDurableReadsOnlyTheEndKeys (0.00s)`.
- `internal/fanout/fanouttest/fanouttest.go`:
  - `Options.Marks` adds `SessionMarksFixedSettings()` and `SessionEndsFixedSettings()` to `declared`, each with a stream identity, and `Stores` calls `ProvisionEndReaders`.
  - `Options.PresenceAge` sets presence `MaxAge` and `Duplicates = min(Duplicates, age)`.
  - The doc comments are updated.
- `internal/fanout/fanouttest/readers.go` adds `EndReaderConsumers(partitions)` and `ProvisionEndReaders`.
- `internal/fanout/fanouttest/restore.go`: `provisionReadersOf` now also makes the end durables, so a restore or recreate of envoy_session_ends makes them again.
- Tests:
  - `declared_test.go`, an internal package test: `--- PASS: TestThePresenceAgeShortensItsDuplicateWindow (0.00s)`.
  - `marks_switch_live_test.go`:
    - `--- PASS: TestTheMarksSwitchMakesBothBucketsAndTheEndDurable (7.33s)`.
    - `--- PASS: TestTheRigExpiresPresenceAtItsConfiguredAge (33.31s)`. This test waits in real time, and its first pod time is 33 s.
- Controls written but **not proven**: `controls/mm-rig-presence-age-leaves-duplicates.patch` and `controls/mm-rig-presence-age-not-applied.patch`. Each must fail `TestThePresenceAgeShortensItsDuplicateWindow`. Their hunks are at the current lines 156-160 of fanouttest.go. Check them again with `git apply --check` after any further edit to that file.

## State of the tree: partial and does not compile

- `internal/nativeaccounts/nativeaccounts.go` holds these new parts:
  - Constants `ClientsAccount`, `EndToolAccount`, `OwnerAccount` ("OWNER_THEOREM_SESSION"), `RigOwner` ("theorem-session") and `MoveBackSubject`.
  - The function `OwnerLaneDurable(owner)`.
  - `Crossing.Served` and `Crossing.Shared`.
  - `Layout.Owner`, `Layout.EndTool` and `Layout.Callout`, and the type `Callout{Issuer, XKey, Service}`.

  Nothing uses these parts yet. No crossings, grants (`OwnerGrant`, `EndToolGrant`, `ClientsGrant`), account placement, callout block or cross() share/served rendering exist.
- `internal/nativeaccounts/marks_live_test.go` (new) is written first and has not been run. It holds `TestFanoutReachesTheMarkStoresTheEndDurableAndTheOwnerLanes` and `TestTheOwnerAndTheOperatorReachOnlyTheirOwnMarkSubjects`. It refers to `rig.Owner`, `rig.EndTool` and `fanouttest.ProvisionOwnerLane`, which do not exist yet, so **the nativeaccounts test package does not compile**. Either finish them or move this file aside before you run any nativeaccounts test.

Not run at all: `vet`, and the two INFRA-8633 rig tests (one in scan, one in router) with Marks off. `gofmt -l` was clean on the files I changed when I last ran it.

## Design for the nativeaccounts rows that remain

1. Add the two families `native.MarkOwnerPrefix+">"` and `native.OwnerWakePrefix+">"` to `NotificationsSubjects()`. Keep both out of the writer's ServingAccount crossings: the owner lanes are written only by fan-out and the role accounts.
2. Fan-out's crossings, each an Addition:
   - From NOTIFICATIONS: `notifications.envoy.ownerwake.>`.
   - From STORE, for KV_envoy_session_marks: `$KV.envoy_session_marks.>`, plus `DIRECT.GET` (both forms), `STREAM.INFO` (the start guard's probe), `STREAM.MSG.GET` and `STREAM.MSG.DELETE`.
   - For KV_envoy_session_ends: `STREAM.INFO`, `MSG.GET` and `MSG.DELETE`.
   - A new `endReaderCrossings` for each partition's end durable: `CONSUMER.INFO`, `MSG.NEXT` (Streamed) and `RESET`. mm-ends' text plans this same function, so tell mm-ends that it exists.
   - `FanoutGrant`: publish `_R_.>` for the move-back answers (catch-up's convention), and subscribe to `MoveBackSubject`.
3. ROLE: add `notifications.envoy.ownerwake.>` and `STREAM.MSG.GET.KV_envoy_session_marks`.
4. OWNER account:
   - `notifications.envoy.mark.owner.theorem-session.*`.
   - `$KV.envoy_session_ends.end.theorem-session.*`.
   - On the lane durable: `CONSUMER.INFO`, `MSG.NEXT` (Streamed) and both `$JS.ACK` forms.
   - `jetStreamInfo` (Ungranted).
   - Subscribe `_INBOX.>` only.
5. ENDTOOL: one import only, `$KV.envoy_session_ends.end.*.*.op`.
6. CLIENTS:
   - `MoveBackSubject` from FANOUT, with Served and Shared (`share: true`).
   - `notifications.envoy.mark.owner.>`, `$KV.envoy_session_ends.end.*.*` and `.op`.
   - Users come through an auth callout. The callout service user sits in CLIENTS, with publish `$SYS._INBOX.>` and subscribe `$SYS.REQ.USER.AUTH`. Render `authorization { auth_callout { issuer, account: "CLIENTS", auth_users: [every static nkey, the no_auth_user among them], xkey } }`.
   - cross(): allow a From without JetStream where Served, and render `, share: true`.
7. fanouttest:
   - `Users.Owner`, `Users.EndTool` and the callout keys.
   - `Rig.ConnectClients(t, member, entryName)`, a callout responder that admits user `service` under that Name.
   - `ProvisionOwnerLane(t, ops)`, made by the operator: filter `notifications.envoy.ownerwake.<owner>`, ack explicit.

## Finding: CheckMoveBackSender (Main has already raised it)

On nats-server 2.15.4, a client admitted by an auth callout gets `Username = arc.Name` and `nameTag = arc.Name` (`auth_callout.go:489-497`). I saw this on a scratch cluster with a config-mode callout and a `share` import: the client connected as `service` and was admitted under the Name `operator/move`. Fan-out received `"acc":"CLIENTS","user":"operator/move","name_tag":"operator/move"`.

So `listenerwire.CheckMoveBackSender`, which requires user `service`, refuses every request from the operator entry, in the rig and in production. Main raised this at dispatch://INFRA-8633/comment/e8576ac6-41d6-463f-8d23-73100aeea2c6. MoveTool's test should assert the account, the name tag `operator/…`, no svc and no header of the tool's own, and not that CheckMoveBackSender passes. I deleted the scratch test.

## Not written: stand-ins, tests and controls

- **Owner** and its tests:
  - `TestTheOwnerStandInFreezesOnlyOnceEachCopyIsHandled`
  - `TestTheOwnerStandInRePutsItsLastIntentAtARestoreWake`
  - `TestTheOwnerStandInReadsItsLaneByPull`
  - `TestAnEndKeyRefusedFullIsPutAgain`

  The design (see also "Design notes for the stand-ins" below):
  - It publishes each mark with a fresh 32-hex Nats-Msg-Id and asks again with the same N and a fresh id until an applied answer shows every context with handled >= last_below_p. It does not retry for an N that its options mark never to retry.
  - It reads its lane by pull and refuses a message that carries a direct-get header or a Msg-Id that is neither `envoy-fanout:` (`native.ParseLaneMsgID`) nor `envoy-roles:<kind>:<64 hex>`. The `envoy-roles` form is my reading; no source defines it.
  - It resumes on an end (m) answer that it did not write.
  - It puts its end keys with fresh ids.
  - It puts an end key again after a full refusal, with a backoff.
  - It keeps the last intent for each session. It puts that intent again at a restart. At `marks_restored` it puts an end again only where that end is the last intent and falls within `OldestBackup`.
  - It has a `NeverResume` option.
- **MoveTool** and `TestTheMoveToolStandInSendsAsTheOperatorEntry`: it needs the CLIENTS callout.
- **Operator**: `.op` compare-and-set puts from ENDTOOL. It reads `mark.<sid>` and the `.op` key's last sequence through the store's operator connection, because INFRA-7057's verifier allows ENDTOOL only one import.
- **MarksObject**: an httptest server that answers found, 404 or an error.
- **UndecodedAuthorityHead** and **BlockAuthorityPart**, with `TestEachAuthorityKindReadsAsItsState` and `TestUndecodedAuthorityHeadIsHeldWithoutADecode`.
- **RoleService**, with its registry series `envoy_roles_marks_reader_ready` and `envoy_roles_legacy_path_roles`. `fanouttest.ScrapeTarget` is mm-turnon's.
- **SessionClient**, **HostSession** and **Senders**.
- **RestoreMarks** with `TestTheRestoreStandInPutsTheGenerationAndBoundsTheBackup`, **PutRolesFence** and **HeldPurge**.
- The nativeaccounts rows (design above).
- The fast loop: `TestEnvoyControlSitsWithNotificationsAndFanoutReachesItsSubjects` and `TestOnlyFanoutMayReadTheLivenessMessageAtItsLeader`.
- Vet.
- The two INFRA-8633 rig tests.
- Proof of the two controls.

## Rows left for later blocks

- `TestUndecodedAuthorityHeadIsHeldWithoutADecode`, the row "its `AuthorityRevision` differs from its `Revision`". No `AuthorityRevision` field and no heads-view type exist in this tree; `protocol.ContextState` has only `Revision`. No block of plan v53 except mm-rig names the field. It needs the block that adds the heads view's AuthorityRevision; my guess is mm-apply, but the architect should confirm.
- Each owner row that needs fan-out's mark loop to answer (a lane answer from fan-out, a mark applied) is mm-apply's, and from mm-service on. The owner's own tests play fan-out on the lane themselves, so they do not depend on those rows.
- `TestAnEndKeyRefusedFullIsPutAgain`: per rows-mm-rig, the stand-in's own put again only. The fan-out side is `TestMarksVStorageEndsFull` (mm-vstorage).

## Design notes for the stand-ins

- A suspend asks again with the same N, because a stale read only keeps the agent awake and asks again (spec.md line 125). Each ask carries a fresh publication id, or the duplicate window drops it.
- Contract rows 2 and 10 are not among my local sources. The RoleService "role claims" behaviour would be my reading.

Scratch directory: `/legion/scratch/tmp/tmp.oicyyv214P`, which holds the copies used to build the controls. Deleting it is safe.
