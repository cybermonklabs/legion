# Report: block mm-rig (INFRA-9512, plan v53), second worker — FIVE CONTINUATION STEPS DONE

Workspace: `/legion/workspaces/cybermonklabs/legion/infra-9512`. No commit, no jj/git write.

## Starting state, re-run by name (all `-tags natslive -parallel 1 -count=1 -v`, from packages/envoy)

- `--- PASS: TestTheSettingsRefuseTheScaleUnlessAllowed (0.00s)`
- `--- PASS: TestThePresenceAgeShortensItsDuplicateWindow (0.00s)`
- `--- PASS: TestTheMarksSwitchMakesBothBucketsAndTheEndDurable (7.13s)`
- `--- PASS: TestTheRigExpiresPresenceAtItsConfiguredAge (33.28s)`
- `--- PASS: TestTheEndReaderDurableReadsOnlyTheEndKeys (0.00s)` (scan)
- nativeaccounts: the first worker's edits are lost, as the brief says; `nativeaccounts.go` is at the base.

## Progress

(kept current below)

### nativeaccounts rows (rewritten from the first report's design)
- `nativeaccounts.go`: `ClientsAccount`, `EndToolAccount`, `OwnerAccount` (`OWNER_THEOREM_SESSION`), `RigOwner` (`theorem-session`), `MoveBackSubject`, `OwnerLaneDurable`; `NotificationsSubjects()` gains `notifications.envoy.mark.owner.>` and `notifications.envoy.ownerwake.>` (kept out of the writer's crossings); `Crossing.Served`/`Shared`; `markCrossings` (role: owner lanes + leader MSG.GET of marks; owner: its mark subject, its end keys, lane durable info/pull/acks, `$JS.API.INFO`; ENDTOOL: `end.*.*.op` alone; CLIENTS: move back from FANOUT `share: true`, marks, `end.*.*`, `end.*.*.op`); fan-out's crossings gain the owner lanes, marks bucket writes/direct gets/info/leader reads/deletes, ends info/leader reads/deletes, `endReaderCrossings`; `FanoutGrant` publishes `_R_.>` and subscribes the move back; `OwnerGrant`, `EndToolGrant`; `Layout.Owner/EndTool/Callout`; `Accounts` renders the three accounts and, with a callout, `authorization { auth_callout { issuer, account: CLIENTS, auth_users: [every static nkey, ready among them], xkey } }`; `cross()` takes Served crossings and renders `share: true`.
- fanouttest: `Users.Owner`, `Users.EndTool`, callout keys; `OwnerLaneConsumer`/`ProvisionOwnerLane` (Stores makes it with Marks).
- Tests (new `nativeaccounts/marks_live_test.go`), red first by compile (missing API), then:
  - `--- PASS: TestFanoutReachesTheMarkStoresTheEndDurableAndTheOwnerLanes (6.62s)`
  - `--- PASS: TestTheOwnerAndTheOperatorReachOnlyTheirOwnMarkSubjects (8.18s)`
- Fast loop, every nativeaccounts test by name, after the change: TestALayoutThatPutsFanoutInAJetStreamAccountIsRefused 0.00s, TestTheFanoutUserMayWriteTheRegistrationConfirmation 5.00s, TestAWritersPublishOnEachLaneIsStoredInTheRig 7.50s, TestOnlyFanoutMayReadTheLivenessMessageAtItsLeader 7.30s, TestEnvoyControlSitsWithNotificationsAndFanoutReachesItsSubjects 4.48s — all PASS.

### MoveTool through a real auth callout
- `fanouttest/clients.go` (unix): `ClientsUser` (`service`), `Rig.ConnectClients(t, member, entry)` — user `service`, password = entry; the rig's callout (`serveClientsCallout`, once per rig, a queue group on every member, xkey-sealed) admits it into CLIENTS under Name = entry with `nativeaccounts.ClientsGrant()`, refuses any other user. `Rig.clients sync.Once`.
- `fanouttest/movetool.go` (natslive): `MoveToolEntry` (`operator/move-tool`), `Rig.MoveTool`, `MoveTool.Retire(ctx, sid, runID)` sends retire until `done` (again after `not_done`, no responders or no answer; an `error` answer stops it).
- Red: compile (`rig.MoveTool undefined`). Then `--- PASS: TestTheMoveToolStandInSendsAsTheOperatorEntry (2.43s)`: asserts Nats-Request-Info alone, `acc` CLIENTS, `name_tag` = `operator/move-tool` = `user`, no `svc`; not_done → resend → done; a `dispatch/forged` entry crosses under its own name; a connection as another user is refused (`ErrAuthorization`). Not asserted: `CheckMoveBackSender` (its user rule refuses `user == name_tag`; INFRA-8633's change not in tree).

### Owner stand-in (`fanouttest/owner.go`, natslive)
- `NewOwner(t, rig, member, OwnerOptions{AnswerWait, NeverRetry, NeverResume, OldestBackup, EndRetry, Now})`, `Owner.Suspend`, `End`, `Restart`, `Agent`, `Wakes`, `EndsRefusedFull`, `Refused`, `RoleMessages`, `AwaitRead`, `Conn`; `AgentAwake/AgentFrozen`, `EndPut`, `LaneRefusal`, `ErrNoAnswer`, `OwnerActor`.
- Reads its lane by `Consume` (pull) on its own durable; refuses direct-get headers, ids neither `envoy-fanout:` (ParseLaneMsgID) nor `envoy-roles:<[a-z_]+>:<64 hex>` (my reading; no source defines the roles form), undecodable bodies and an id kind ≠ message kind; DoubleAcks each message.
- Options.MarksMaxBytes / EndsMaxBytes added (fanouttest.go) for the full-bucket tests.
- Tests (written before owner.go; first run failed on my test helper's context id, then):
  - `--- PASS: TestTheOwnerStandInFreezesOnlyOnceEachCopyIsHandled (3.69s)`
  - `--- PASS: TestTheOwnerStandInReadsItsLaneByPull (7.83s)`
  - `--- PASS: TestTheOwnerStandInRePutsItsLastIntentAtARestoreWake (3.71s)`
  - `--- PASS: TestAnEndKeyRefusedFullIsPutAgain (3.90s)`
- Red seen by mutation (each reverted): handledAll always true → Freezes fails "gave up waiting for the owner's mark of ses_freeze after 1"; no direct-get check → ReadsItsLaneByPull fails "the agent is awake after forged end (m) answers, want frozen"; restore window ignored → RePuts fails "ses_ended_long_ago's end key is at 4, <nil>; want the end at 1 alone".

### RestoreMarks, PutRolesFence, HeldPurge (`fanouttest/marks_restore.go`, natslive)
- `SnapshotBucket` now returns `BucketSnapshot{Stream, HoldStart}`; `RestoreBucket` takes it (every caller used `snap :=` and compiles unchanged).
- `RestoreMarks(t, ops, snap, RestoreMarksOptions{Proxies, MarksAlone, SnapshotHoldStart, Identity, RecoveryID}) *MarksRestore{Admitted, Generation, Link}` + `Lift()`; `MarksRepairBackupAge` = 72h; `PutRolesFence`, `RolesFenceKey`; `HeldPurge`.
- testnats: `Proxy.DropPublishes(prefix)` (+ `RecordedPublishes.Release`): drops each publish under the prefix until Release — the writer hold's refusal of fan-out's puts.
- Reading: on the empty path the put is {max(g,1)} with g the (empty) restored bucket's generation, so {1,false}.
- `--- PASS: TestTheRestoreStandInPutsTheGenerationAndBoundsTheBackup (7.83s)`, `--- PASS: TestTheHeldPurgeRemovesEachPlantedKeyAndTheRolesFenceTakesItsSize (3.32s)`. Red by mutation (no drop rule): "fan-out's put under the writer hold after the restore of a snapshot holding generation 3 landed, want it refused".

### UndecodedAuthorityHead, BlockAuthorityPart (`fanouttest/authority.go`, natslive)
- `AuthorityKind` (Unanswered, Undecodable, FencedAbsent). The fixture writes the loss-mark head as the context's first head (no creation record) through `openHeads` (bucket and source made by the caller's `ContextHeads`). For Unanswered it waits until the view behind `proxy` has read part 0 (RecordAnswers), then creates the parts and withholds `MSG.GET` with `last_by_subj ... authority.0"`. `Heads.ContextOf(sid, auth)` added (Context calls it).
- `--- PASS: TestEachAuthorityKindReadsAsItsState (4.53s)`, `--- PASS: TestUndecodedAuthorityHeadIsHeldWithoutADecode (4.32s)` (its AuthorityRevision clause left out: no such field in the tree). Red by mutation (no withhold): "the unanswered part answered ... before its release".
- Red by mutation for the full end: End returning at the first full refusal → `TestAnEndKeyRefusedFullIsPutAgain` fails "gave up waiting for the full bucket to refuse the owner's end key" (reverted; owner.go is back, grep of the mutation = 0).

### Written, vetted, NOT yet run
- `fanouttest/operator.go`: `NewOperator(t, rig, member, ops)`, `Operator.End(ctx, owner, sid, mark, actor, binding)`, `ErrOperatorEndRefused` — direct get of `mark.<sid>` (as the store's operator), `.op` last sequence at the leader, put from ENDTOOL with `Nats-Expected-Last-Subject-Sequence` alone, end (b).
- `fanouttest/marksobject.go`: `NewMarksObject`, `Set(MarksObjectFound|Absent|Failing)`, `URL`, `Reads` (httptest; JSON metadata, `?alt=media`, 404, 503).
- `fanouttest/roleservice.go`: `NewRoleService(t, rig, member, ops)`, `Mark` (absent/standing/ended at the leader), `KeepsClaim`, `StoreRoleMessage`, `Registry()` with `envoy_roles_marks_reader_ready` (1 once its leader read of reconcile-gen answers) and `envoy_roles_legacy_path_roles`, `SetMarksReaderReady`, `SetLegacyPathRoles`. `fanouttest.ScrapeTarget` is mm-turnon's.
- `fanouttest/sessions.go`: `Rig.HostSession`, `HostSession.Publish(ctx, project, id, data)`, `Rig.Senders` (Dispatch/Daemon/Topic as the writer, Session as its own user), `NewSessionClient` (`Register` through `Heads.ContextOf` with the token answer's authority, `KeepPresence`, `Next` on its live subjects, `Handle` writes `n.<pkey>`). `RigConfig.Sessions` / `Users.Sessions` added (session users in the layout).
- Their tests, `fanouttest/standins_live_test.go`: `TestTheOperatorStandInPutsTheOpKeyByCompareAndSet`, `TestTheMarksObjectStandInAnswersAsItsStateSays`, `TestTheRoleServiceStandInReadsTheMarkAtTheLeaderAndExportsItsReadiness`, `TestTheSessionStandInsPublishAsTheirGrantsAllow`. `go vet -tags natslive` is clean on fanouttest, testnats and nativeaccounts; `gofmt -l` is clean on fanouttest, nativeaccounts, testnats and scan.

## Where I stopped and what remains
1. Run the four tests above by name (`go -C packages/envoy test -tags natslive -parallel 1 -count=1 -timeout 300s -v -run '^(TestTheOperatorStandInPutsTheOpKeyByCompareAndSet|TestTheMarksObjectStandInAnswersAsItsStateSays|TestTheRoleServiceStandInReadsTheMarkAtTheLeaderAndExportsItsReadiness|TestTheSessionStandInsPublishAsTheirGrantsAllow)$' ./internal/fanout/fanouttest`), fix any failure, and show a red for each by a mutation.
2. Prove the two existing controls: `controls/mm-rig-presence-age-leaves-duplicates.patch` and `mm-rig-presence-age-not-applied.patch`. fanouttest.go has moved since they were cut (new Options fields, imports, declared's marks block), so first `git apply --check` each, re-cut the hunk if needed, apply, run `TestThePresenceAgeShortensItsDuplicateWindow`, record the failing line, then `git apply -R`.
3. Rerun the whole set of new and earlier tests by name on the final tree, then the nativeaccounts fast loop again (it ran green after the nativeaccounts change but before the later fanouttest edits: Sessions, ContextOf, BucketSnapshot).
4. The two INFRA-8633 rig tests with `Options.Marks` false: not run. Candidates: `scan`'s `TestARunningPositionsReaderCountsAWriteWhoseDeliveryWasLostWithinAMinute` (or any rig test in `internal/fanout/scan/readers_live_test.go`) and a `router` rig test, for example the one in `router/readers_live_test.go` that uses `SnapshotBucket`/`RestoreBucket`, since those signatures changed.
5. Vet over the callers of the changed fanouttest API (`go vet -tags natslive ./internal/fanout/...`), because `SnapshotBucket` now returns `BucketSnapshot`. This needs no Bazel; Gazelle is the caller's.

## Departures and readings, each with its reason
- The rig always renders CLIENTS' auth callout, with every static nkey as an auth user. Only ConnectClients starts the responder. One layout serves every rig. INFRA-8633's rig tests must confirm this (item 4).
- MoveTool's test does not assert `CheckMoveBackSender` (brief: INFRA-8633's rule change is not in the tree).
- The writer hold's refusal is a proxy drop (`DropPublishes`): the put is never stored, and fan-out sees no answer instead of a JetStream error. I could not inject an answer without a server-to-client injection in the proxy.
- `envoy-roles:<kind>:<part>` is read as `[a-z_]+` and 64 lowercase hex, because no source defines it.
- On a marked-mail wake the owner only counts the wake (`Wakes`). The block names a resume only on an end (m) answer.
- At a restore wake the owner puts again the last intent of each session it ended within OldestBackup (default 72h). That intent is the end, or a later mark: the mark is put again and the older end is not.
- SessionClient registers through the rig's stand-in for catch-up's writes (`Heads`), not through a running catch-up. In this tree catch-up reads no token answer: `EncodeTokenAnswer` is used only by its own tests. The joined rig of mm-vmail must swap to catch-up's registration. "Reads its mailbox through catch-up" is likewise left to that rig; the live subject is covered.
- The RoleService's role-claim rule (`KeepsClaim`: kept while the mark stands) is my reading. Contract row 10 is not among my sources.
- Rows left for later blocks: `TestUndecodedAuthorityHeadIsHeldWithoutADecode`'s AuthorityRevision clause (no such field; mm-apply's view, to be confirmed). Every owner row that needs fan-out's mark loop is mm-apply's / mm-service's (the owner tests play fan-out themselves). The fan-out side of `TestAnEndKeyRefusedFullIsPutAgain` is mm-vstorage's `TestMarksVStorageEndsFull`. The per-replica override of `ENVOY_FANOUT_MARKS` and the marks loop's config (CR57) cannot be built here: no `MarksLoopConfig` exists and the rig runs no fan-out service. It belongs to mm-service.

## Files changed (this worker)
nativeaccounts: `nativeaccounts.go`, new `marks_live_test.go`. testnats: `proxy.go` (`DropPublishes`). fanouttest: `fanouttest.go` (Options.MarksMaxBytes/EndsMaxBytes, owner lane at Stores, Users.Owner/EndTool/callout/Sessions, RigConfig.Sessions, Rig.clients), `readers.go` (OwnerLaneConsumer, ProvisionOwnerLane), `restore.go` (BucketSnapshot), `heads.go` (ContextOf); new `clients.go`, `movetool.go`, `owner.go`, `marks_restore.go`, `authority.go`, `operator.go`, `marksobject.go`, `roleservice.go`, `sessions.go`, and the tests `movetool_live_test.go`, `owner_live_test.go`, `restore_marks_live_test.go`, `authority_live_test.go`, `standins_live_test.go`. No BUILD files (Gazelle is the caller's; fanouttest now imports `github.com/nats-io/jwt/v2`, `nkeys`, `internal/metrics`, `internal/contracts`, `internal/fanout/protocol`).

## Continuation (Main's five steps)

### Step 1: the four stand-in tests
- First run: `TestTheRoleServiceStandInReadsTheMarkAtTheLeaderAndExportsItsReadiness` failed, "a replica on a stack with no envoy_session_marks exports , want envoy_roles_marks_reader_ready 0". The test's fault: `metrics.Registry.Text(names...)` renders only the series it names. Fixed by naming both series.
- Red by deliberate break, one run, then restored (grep of each break = 0):
  - Operator, refusal removed: "standins_live_test.go:91: the operator's end at N 5 of the record's binding at N 5 answered <nil>, want its refusal".
  - RoleService, end ignored: "standins_live_test.go:172: ses_role_ended's mark reads standing, <nil>, and the claim is kept true, <nil>; want ended".
  - SessionClient, authority without owner and binding: "standins_live_test.go:228: the client registered 4a293cf4… at 7, want its token answer's context 3050745d…".
  - MarksObject, absent answered as found: "standins_live_test.go:128: the absent object answered 200, want 404".
- After restore:
  - `--- PASS: TestTheOperatorStandInPutsTheOpKeyByCompareAndSet (3.30s)`
  - `--- PASS: TestTheRoleServiceStandInReadsTheMarkAtTheLeaderAndExportsItsReadiness (6.23s)`
  - `--- PASS: TestTheSessionStandInsPublishAsTheirGrantsAllow (3.34s)`
  - `--- PASS: TestTheMarksObjectStandInAnswersAsItsStateSays (0.00s)`

### Step 2: the two presence-age controls, proven and reversed
- Both applied with an offset; I re-cut their hunk headers to today's `fanouttest.go`: leaves-duplicates `@@ -163,7 +163,6 @@`, not-applied `@@ -161,10 +161,6 @@`. Each was proven with `git apply --check`, then `git apply`, then `go -C packages/envoy test -tags natslive -parallel 1 -count=1 -run '^TestThePresenceAgeShortensItsDuplicateWindow$' ./internal/fanout/fanouttest/`, then `git apply -R`.
  - `mm-rig-presence-age-leaves-duplicates`: "declared_test.go:53: a presence age of 30s gives KV_envoy_presence MaxAge 30s and Duplicates 2m0s, want 30s and 30s".
  - `mm-rig-presence-age-not-applied`: "declared_test.go:53: a presence age of 30s gives KV_envoy_presence MaxAge 0s and Duplicates 2m0s, want 30s and 30s" (and the 3m row).
  - After both reversals: `--- PASS: TestThePresenceAgeShortensItsDuplicateWindow (0.00s)`.

### Step 3: every new test and the nativeaccounts fast loop, on the final tree
- fanouttest, one process: `go -C packages/envoy test -tags natslive -parallel 1 -count=1 -timeout 900s -v -run '^(<the 17 names>)$' ./internal/fanout/fanouttest` → `ok ... 102.298s`, every test PASS: TestThePresenceAgeShortensItsDuplicateWindow 0.00s, TestTheSessionStandInsPublishAsTheirGrantsAllow 7.47s, TestTheOwnerStandInFreezesOnlyOnceEachCopyIsHandled 3.70s, TestTheRoleServiceStandInReadsTheMarkAtTheLeaderAndExportsItsReadiness 6.19s, TestTheMarksObjectStandInAnswersAsItsStateSays 0.01s, TestTheOperatorStandInPutsTheOpKeyByCompareAndSet 3.26s, TestTheSettingsRefuseTheScaleUnlessAllowed 0.00s, TestTheHeldPurgeRemovesEachPlantedKeyAndTheRolesFenceTakesItsSize 3.69s, TestTheRestoreStandInPutsTheGenerationAndBoundsTheBackup 8.19s, TestAnEndKeyRefusedFullIsPutAgain 3.88s, TestTheOwnerStandInRePutsItsLastIntentAtARestoreWake 4.72s, TestTheOwnerStandInReadsItsLaneByPull 8.48s, TestEachAuthorityKindReadsAsItsState 5.06s, TestTheMoveToolStandInSendsAsTheOperatorEntry 2.40s, TestTheRigExpiresPresenceAtItsConfiguredAge 33.41s, TestTheMarksSwitchMakesBothBucketsAndTheEndDurable 7.38s, TestUndecodedAuthorityHeadIsHeldWithoutADecode 4.40s.
- nativeaccounts, all seven tests by name, `ok ... 22.783s`: TestFanoutReachesTheMarkStoresTheEndDurableAndTheOwnerLanes 3.66s, TestTheOwnerAndTheOperatorReachOnlyTheirOwnMarkSubjects 4.37s, TestALayoutThatPutsFanoutInAJetStreamAccountIsRefused 0.00s, TestTheFanoutUserMayWriteTheRegistrationConfirmation 3.45s, TestAWritersPublishOnEachLaneIsStoredInTheRig 2.96s, TestOnlyFanoutMayReadTheLivenessMessageAtItsLeader 2.96s, TestEnvoyControlSitsWithNotificationsAndFanoutReachesItsSubjects 5.36s.
- scan: `--- PASS: TestTheEndReaderDurableReadsOnlyTheEndKeys (0.00s)`.

### Step 4: INFRA-8633 rig tests with Options.Marks off
The rig every test opens now has the CLIENTS, ENDTOOL and OWNER accounts, the mark crossings and the auth callout. These tests call `fanouttest.Options{}` (Marks off), and both scan and router use `SnapshotBucket`/`RestoreBucket`, whose snapshot type changed.
- scan: `--- PASS: TestARestoreOfEitherBucketWhileTheOwnerRunsIsReadAsTheRestoreAsks (8.62s)`
- router: `--- PASS: TestARestoreOfEitherBucketWhileTheOwnerRunsIsReadAsTheRestoreAsks (12.72s)`
- store: `--- PASS: TestAPositionsReaderResumesPastRestoredThroughUnderARestoredIdentity (5.22s)`. Its rig is `fanouttest.StartRig` + `Stores` (store/rig_live_test.go:77-79), and it uses `SnapshotBucket`/`RestoreBucket`.
- replay: `TestARigATraceUsedStartsTheNextWorldAsANewRigDoes` cannot run in the pod: "model replay unavailable: pinned quint not on PATH … Run the Bazel target that declares Quint". Replay needs the Bazel target (remote route). I ran fenceproof in its place.
- fenceproof, `fanouttest.Cluster`, which renders the same authorization: `--- PASS: TestAPausedOldHolderIsRefusedEveryWrite/scan/retirement_request (6.32s)`.

### Step 5: vet
- `go -C packages/envoy vet -tags natslive ./internal/fanout/... ./internal/nativeaccounts/` → exit 0, no output. `./internal/fanout/...` includes the marks package of the other worker.
- `gofmt -l` on fanouttest, nativeaccounts, testnats and scan: clean.

### Still open after the five steps
- The rows the "Departures and readings" section lists for later blocks: AuthorityRevision; the owner rows that need fan-out's mark loop; the fan-out side of the full ends bucket; and the CR57 per-replica marks override.
- Gazelle and the remote route are the caller's.
