# Report: block mm-vmail (INFRA-9512), worker MmVmail

Status: in progress (started 2026-12-25 ~06:15Z).
Workspace: `/legion/workspaces/cybermonklabs/legion/infra-9512` (markcheck) and `/legion/scratch/tmp/impl9512/ws-fj`
(f-joined's rows, for Main's one commit). No commit or jj/git write by me in either. No Bazel.

## Decisions asked and answered (through Main)
- Q1, catch-up's identities and grants (f-joined puts them in nativeaccounts and fanouttest, outside markcheck). INFRA-8633's
  architect: INFRA-9512 writes f-joined's nativeaccounts and fanouttest rows now, word for word, with f-joined's named
  tests and controls, as one commit that holds only those (ws-fj). One catch-up process with one token connects once per
  identity. fanouttest's callout maps that token as testnats' `catchup_callout.go` does: catchup-answer into SERVING,
  catchup-store into STORE, reusing that file's decision.
- f-joined's text did not match the tree in two places. INFRA-8633's architect answered (Envoy 0292a5b3): (1) `cross()`
  reports every refused crossing with `errors.Join`, and the test asserts that contextSource's `$JS.API.>` crossing from
  SERVING into NOTIFICATIONS is among them. A first-refusal `cross()` names fan-out's MSG.GET crossing of the same bucket
  first. (2) A row carries catch-up-answer's live frames `envoy.live.session.>` from SERVING into SESSION (v24 line 231).
  `cross()` already accepted serving→serving Served crossings (mm-rig), so the session import needed only the threshold
  field. The threshold is R from v43 line 441: catch-up's default of 30 min, `ENVOY_CATCHUP_RESPONSE_THRESHOLD`.
- Q2, the listener: INFRA-9512's architect (dispatch://INFRA-9512/comment/55d1ce4a-41f6-4c19-b987-2de452cbd844). The
  listener joins the rig as its own user, in the account production's layout gives it. It is not on an unauthenticated
  leaf, so the imports case (8) crosses (envoy_transfers, positions) are tested. Use the production builder for that
  account and grant if the tree has one. Otherwise render it in markcheck test code from Cipher's v24 listener rows, name
  that source in the function's doc comment, and list the gap for the handoff.
- Case (8), what I found before writing it: origin/main (9a9789d8) has no `envoy-admin delivery cohort move`, and main's
  listener does not read `envoy_transfers`. INFRA-7053's spec ("Cohorts and rollback") states the listener side of the
  move back: `<sid>.legacy` by compare-and-set, or its delete under `floor_unknown`; `aborted` written last; the
  listener's leader read of the transfer key before legacy delivery. It never names `retire`. INFRA-9512's architect
  (same comment) set the move tool stand-in's order: 1, the compensating transition, waiting for its complete
  acknowledgement; 2, `retire`, repeated until done, then a leader read showing every head retired; 3, `<sid>.legacy` by
  compare-and-set, or its delete under `floor_unknown`; 4, `aborted` last.
- Fan-out's absence bound was the constant `protocol.AbsenceLimit` (72h). Main approved `service.Options.AbsenceBound`.
  MmService added it to the shared tree (zero = 72h, passed through scan.Config to protocol.Config; control
  `mm-service-absence-bound-ignored`).
- Main: the control `mm-vmail-alert-on-unread-wake` is mine. Its fault goes in the computation of the series the hour
  rule reads (the oldest unhandled copy's age), counting only while the owner's wake is unread. It is proven against the
  lowest-level test of that series, then case (1). `mm-vmail-no-hour-alert` stays MmAlerts'.

## ws-fj: f-joined's rows (ready to commit, reported to Main)
Files (under packages/envoy):
- `internal/nativeaccounts/nativeaccounts.go`:
  - `Crossing.ResponseThreshold`.
  - `CatchupAccount(user)`: catchup-answer→SERVING, catchup-store→STORE.
  - `CatchupResponseThreshold` (R = 30m, listenerwire's default).
  - `SessionGrant(sid)`, which adds `envoy.catchup.v1.*.session.<sid>.>`.
  - The Served rows SERVING→SESSION for catch-up's session verbs (with R, citing v43) and its live frames (delivered).
  - `cross()`: accepts Served streams, renders `response_threshold`, and reports every refusal (errors.Join).
- `internal/nativeaccounts/nativeaccounts_live_test.go`: `TestCrossRefusesACrossingFromAServingAccountIntoAStoreAccount`,
  `TestTheCatchupAccountsImportsAreExactlyTheLayoutsRows`.
- `internal/fanout/fanouttest/fanouttest.go`, `clients.go`: the rig's catch-up token (24h) and `Rig.CatchupTokenFile(t)`.
  The callout admits catch-up's kinds with the token into `CatchupAccount`, with `testnats.CatchupKindGrant`'s grant.
- `internal/testnats/catchup_callout.go`: `CatchupKindGrant(user)` exported; catch-up's own callout uses it.
- `internal/fanout/controls/cross-accepts-any.patch`, `catchup-threshold-dropped.patch`,
  `catchup-crossing-extra-subject.patch`.

Runs:
- Both new tests: `--- PASS` (0.00s). All 10 nativeaccounts tests by name: `ok ... 30.150s`.
- Vet (natslive) on nativeaccounts, testnats and fanouttest is clean. gofmt is clean.
- Controls, each applied, failed and reversed:
  - cross-accepts-any: `nativeaccounts_live_test.go:74: envoy_context_records placed in SERVING: Accounts answered <nil>
    and a configuration of 26172 bytes; want a refusal naming the crossing "$JS.API.> crosses from SERVING into
    NOTIFICATIONS"`.
  - catchup-threshold-dropped: `nativeaccounts_live_test.go:107` (ResponseThreshold 0s, want 30m0s) and `:137` (no
    `response_threshold: "30m0s"` export).
  - catchup-crossing-extra-subject: `nativeaccounts_live_test.go:107` (an extra `envoy.catchup.v1.*.daemon.>` row).
- A scratch smoke test (deleted) on an all-STORE placement: catchup-answer admitted into SERVING, a wrong token refused,
  a session's catch-up request answered across the import, a live frame from SERVING delivered to the session, and
  catchup-store read ENVOY_NOTIFICATIONS in STORE.
- Not run: testnats' two catch-up callout tests. Each needs 112 MiB of /dev/shm, and the pod has 64 MiB.

## markcheck: files (shared tree, `packages/envoy/internal/fanout/markcheck/`)
- `rig.go` (natslive), the joined rig's fan-out part:
  - `StartRig(t, RigOptions{Partitions, Sessions})`: fanouttest's 3-server rig with `joinedPlacement` (ENVOY_NOTIFICATIONS,
    envoy_context_records, ENVOY_MAILBOXES, envoy_presence and ENVOY_CONTROL in STORE), `fanouttest.Stores` with
    Marks and the settings' NotificationsAge and PresenceAge, and each partition's durable.
  - On the rig: Heads; the Owner stand-in (member 1); the marks-on object stand-in read through `marksobject.New`
    paced at ReWake; Senders (Project INFRA, `ses_sender`); and the Cipher stand-in (no repositories, as the service
    tests have it).
  - `FanoutOptions(holder)`: marks on, owner lanes [RigOwner], and CopyTTL, AbsenceBound, ReWake, EndKeyKeep,
    TombstoneKeep, IdentityPurge and RestoredWindow from `fanouttest.Settings`. AuthorityPassEvery 500ms and
    ContendEvery 250ms, as in the service tests.
  - Helpers: `StartFanout`/`Fanout.Stop`; `AwaitMarksOn` (every partition owned and marks-reconciled naming both
    current identities: the real zero path, nothing planted); `StreamIdentity`, `SessionIn`, `Context(sid, n, binding)`,
    `Mark` (owner's connection, one publication id), `AnswersTo` (lane answers with sequence and stored time),
    `Messages`, `Mailbox`, `Items`, `CopyOf`, `AwaitItems`, `Checkpoint`, `ContextValue`, `Record`.
- `scaled.go` (`natslive && markcheck_scaled`): sets the scale to 0.25.
- `main_live_test.go`: `TestMain` through `cmdtest.Main`, which catchupmain's build needs.
- `marks_vmail_live_test.go`: `TestMarksVMail2b`. The hold is the real unavailable cause:
  `fanouttest.NoMessageForKey` on fan-out's storage proxy for the held context's topic key. The other context's
  registration is stored first. d1, t1 and d2 are stored, the hold is seen in the value, and the checkpoint passes d2.
  Then the owner's mark, and the record waited for. No answer is allowed for `heldFor` (5 s). Then the release.
  Asserted: both mailboxes hold exactly the held copies in order; no held copy's stored time is after the answer's;
  the answer is applied, and its last_below_p is each context's last held copy.
- `catchupmain/main.go`: cmd/catchup's run with `catchuptest.NewHistories()` as ProfileHistory. Vetted with the
  package, and `go build -o /dev/null ./internal/fanout/markcheck/catchupmain` → rc=0 in my worktree.
- `catchup.go`: `makeCatchupStores` (ENVOY_CATCHUP_REQUESTS with its durable and envoy_sender_budget, through the
  topology applier in the placement's account, and the catchup-retirements durable on ENVOY_NOTIFICATIONS), which
  StartRig calls; and `StartCatchup(t)`, which builds `./catchupmain` and runs it with every member's URL,
  `testnats.CatchupIdentity`, the rig's catch-up token file and context cap 8, waiting for /readyz 200. No case calls
  StartCatchup yet. It relies on the hand-written `testnats.CatchupKindGrant` (via the rig's callout). INFRA-8632's
  #9133 round moves those grants onto `natsgrant.CatchupStore`/`CatchupAnswer`, which are narrower (no
  `envoy.catchup.v1.>`, no `$SRV.>`, with `read.>`). markcheck must ask no more of catch-up than those grants allow.

## Owner generalization (Main approved; shared tree)
- nativeaccounts:
  - `OwnerAccountOf(owner)`. `Crossings(..., owners ...string)`. markCrossings loops over RigOwner plus the extra
    owners; RigOwner's rows are unchanged.
  - `OwnerGrant(owner)` replaces `OwnerGrant()`.
  - `Layout.Owners []Owner{Token, NKey}`.
- fanouttest:
  - `RigConfig.Owners`, `Users.Owners`, `Options.Owners` (lane durables).
  - `OwnerLaneConsumer(owner)` and `ProvisionOwnerLane(t, ops, owner)`.
  - `OwnerOptions.Token`, and `(*Owner).Stop()`.
- f-joined's rows (e3fd5a1c) are untouched.
- Tests:
  - `TestASecondOwnerReachesOnlyItsOwnMarkSubjectsAndLane`. Red at the snapshot: `marks_live_test.go:252:68: unknown
    field Owners in struct literal of type fanouttest.RigConfig`. Now `--- PASS` (5.49s).
  - `TestAStoppedOwnersLaneWaitsForTheNextOwner`. Red with a no-op Stop: `owner_live_test.go:433: the stopped owner
    read 2 wakes of ses_stopped_owner, want the one stored before its stop`. Now `--- PASS` (6.83s).
  - Existing, by name: nativeaccounts' owner, mark-store and catch-up row tests PASS; fanouttest's 4 owner tests PASS
    (ok 35.5s).
- vet: nativeaccounts, fanouttest and markcheck clean. Gazelle: fanouttest.go imports `maps`.

## markcheck: tests
- `go -C packages/envoy vet -tags natslive -p 2 ./internal/fanout/markcheck/...` → rc=0 (no output). Also with
  `-tags natslive,markcheck_scaled` → rc=0. `gofmt -l` is empty (after `gofmt -w rig.go`). Both ran before
  catchupmain was added.
- Remote route: `--go packages/envoy` is refused at our line (exit 64: no `.github/ci-images.yaml`, so no PostgreSQL
  and NATS sidecars). Main approved `--sh` for the cases that start no listener:
  `"$LEGION_REMOTE_TEST" --ref <sha> --mem 8Gi --sh 'cd packages/envoy && go test -tags natslive[,markcheck_scaled] -p 1 -parallel 1 -count=1 -v -timeout 20m -run "^TestMarksVMail2b$" ./internal/fanout/markcheck'`.
  Main is deciding the listener cases' database route.
- Scratch commits on `refs/heads/scratch/INFRA-9512-vmail`:
  - ec88f7ec = 9e8b2b11 + e3fd5a1c cherry-picked (1153708d) + markcheck.
  - 27a65193 = ec88f7ec + `mm-vmail-answer-while-held.patch`.
- TestMarksVMail2b: the scaled and record runs at ec88f7ec, and the control run at 27a65193, are running (logs
  `/legion/scratch/tmp/vmailwt.zTjT/rt-2b-{scaled,record,ctl}.log`).
- At the last read (07:10Z) the scaled and record runs had built and were inside the case. Fan-out logged the held
  context's topic key as "answered no message twice" and "its session is held from it" (seq 10): the real
  unavailable hold took effect on the remote rig. No `--- PASS/FAIL` line yet; the control run had just started.
- Route for every record run (the architect, Envoy 4533d8f0, through Main): no Bazel target. One `--sh` job on
  `--class build-nosandbox-spot`. For a listener case it builds `//bazel/postgres:server` with the ref's pinned
  bazelisk, starts it as the job's non-root user, and sets `LEGION_TEST_PG_DSN`. It then runs
  `go test -tags natslive[,markcheck_scaled] -run '^TestMarksVMail<case>$' ./internal/fanout/markcheck` in
  `packages/envoy`. This goes in a shellcheck-clean `markcheck/remote-case.sh <case> [scaled]` (NOT WRITTEN).
  `bazel/postgres/pg_server.sh` needs PORT, POSTGRES (runfiles path of bin/postgres), LOCALE_CTYPE (…/C.utf8/LC_CTYPE),
  TEST_TMPDIR, and RUNFILES_DIR or TEST_SRCDIR.
- Not done: the `bazel/test-inventory.sh` EXCLUDED line for `packages/envoy/internal/fanout/markcheck/*_test.go`.
  `grep loadrun bazel/test-inventory.sh` found no line, so its neighbour must be found by another name first.

## Controls
- mm-vmail-answer-while-held (existing, mm-apply's) → `TestTheAnswerWaitsForTheHeldWritesBelowTheMark`. Proven again
  in my worktree (applied, run, reversed): `marks_answer_live_test.go:63: while the hold holds a source below P:
  fan-out answered the mark … of ses_held_0 with {… Applied:… }, want no answer` (FAIL, 16.58s). Its case run is
  running at 27a65193.
- mm-vmail-alert-on-unread-wake (mine): the hour rule reads `envoy_marks_copy_unhandled_age_seconds` (alerts line 55).
  The series is computed in `service/marks_series.go`, and its lowest tests are in `scan/marks_stats_live_test.go` and
  `service/marks_series_live_test.go`. Not written.

## Departures
- Registration goes through the Heads stand-in (catch-up's writes), not through catch-up's verbs; no case starts
  catch-up yet. 2b does not depend on catch-up.
- 2b marks through the owner's own connection and subject with one publication id (`Rig.Mark`), not through
  `Owner.Suspend`. Suspend asks again after each applied answer that has a copy unhandled, which would bury the one
  answer the case reads.
- The Cipher stand-in answers no repositories (the service tests' form), not Cipher's real handler.
- The f-joined text's departures are in the ws-fj section above.

## Where to resume
1. Read the three 2b runs. Record the scaled and record times and the control's `--- FAIL` line.
   - If 2b fails because the owner check waits on the held context's unresolved registration, it would also pass
     under the control. Then hold the session with a cause that leaves every context's authority readable.
2. Start catch-up in the rig (`StartCatchup` after `AwaitMarksOn`) and see it ready on the remote route. Switch the
   session client's registration to catch-up's verbs within production catch-up's grants.
3. Listener: production's builder is `natsgrant.Listener(machineID)` + `natsgrant.PrivateProjectsRead()` in CLIENTS
   (Cipher's `natscallout/decide.go` `serviceGrant`). The rig's CLIENTS would need every store the listener uses
   imported, which nativeaccounts lacks. Render that in markcheck from Cipher's v24 listener rows, citing them, and list
   the gap. The database is `$LEGION_TEST_PG_DSN`, as in cmd/listener's tests; Main decides the remote route.
4. Cases in order: 1 (uses `Owner.Stop`, plus a second owner via `RigConfig.Owners` for the owner that never
   resumes), 2, 3, 4, 5, 5a, 5b, 6, 7, 8 (with the architect's move-back order), 9, 10 (a second owner not in
   OwnerLanes). Then each row's controls: many patches exist; record each lowest-test failure from its block's report,
   and run each against its case on the remote route. Then `mm-vmail-alert-on-unread-wake` on
   `envoy_marks_copy_unhandled_age_seconds`.
5. The architect's route, before any further record run:
   - Write `markcheck/remote-case.sh <case> [scaled]` (shellcheck clean). It runs `go test -tags natslive[,markcheck_scaled]
     -p 1 -parallel 1 -count=1 -v -timeout <bound> -run "^TestMarksVMail<case>$" ./internal/fanout/markcheck` in
     `packages/envoy`. For a listener case it first builds `//bazel/postgres:server` with the ref's pinned bazelisk
     (from `.github/ci-tools.yaml`, as `legion-remote-test --bazel` does), starts it on a free PORT as the job's
     non-root user with POSTGRES, LOCALE_CTYPE, TEST_TMPDIR and RUNFILES_DIR from the built target's runfiles, and
     exports `LEGION_TEST_PG_DSN`.
   - Its `--sh` line: `"$LEGION_REMOTE_TEST" --ref <sha> --class build-nosandbox-spot --mem 8Gi --sh 'packages/envoy/internal/fanout/markcheck/remote-case.sh 2b scaled'`.
   - Prove it with 2b (scaled, then record), then with the first listener case.
   - Add the `bazel/test-inventory.sh` EXCLUDED line in the existing lines' form: `packages/envoy/internal/fanout/markcheck/*_test.go joined-rig cases that wait real minutes; run on the remote route by go test, outside main's test budget`.

# Second worker (MmVmailB)

Started 2026-12-25 ~07:20Z. Worktree `/legion/scratch/tmp/vmailwt.zTjT/tree`, rebased onto Main's snapshot
d8bc79b8 (`origin/scratch/INFRA-9512-implementer`). Scratch ref `refs/heads/scratch/INFRA-9512-vmail` (my only push;
the first push of this worker replaced the first worker's ec88f7ec/27a65193 by `--force-with-lease`).

## The first worker's three 2b runs (read from their logs)
- None reached `--- PASS/FAIL`: the session ended while each ran (about 9 min into the case).
- Two rig defects, both fixed in `rig.go`:
  1. The mark got no answer and no record: `a mark waits under a hold of the mark state; the owner's retry decides it
     ... gate={Full:false}`, one second after `AwaitMarksOn` returned. marks-reconciled was already written, but the
     partition's gate opens only at its reconcile's next pass after that write, and `Rig.Mark` publishes once.
     `AwaitMarksOn` now also waits until each partition's `MarksGate().MarksOn` answers `scan.On`, as the service
     tests' `awaitGate` does. The rig records each owner's partition through `HoldHooks.Turn` (`Fanout.Owner`).
  2. In the scaled run the partition's owner stopped every 2m45s (= the scaled ENVOY_NOTIFICATIONS age):
     `the copy fence refused a control record ... at the last sequence 1 of notifications.envoy.fanout.owner.0`.
     The fence refresh was production's 24h against an 11 min (record) or 2m45s (scaled) stream age.
     `FanoutOptions` now sets `FenceRefreshEvery` and `AuthorityRewriteEvery` to a third of NotificationsAge, as
     production's 24h are of 72h.

## remote-case.sh and the EXCLUDED line
- `packages/envoy/internal/fanout/markcheck/remote-case.sh <case> [scaled]` (mode 100755). shellcheck v0.11.0 (the
  ci-tools.yaml row, fetched through `.github/scripts/ci-tools.sh`; `bunx shellcheck` hit GitHub's rate limit):
  no findings, rc=0.
  - For a case in its listener list (now `8`): fetches the ref's pinned bazelisk (`scripts/fetch-ci-tool.sh
    bazelisk`), builds `//bazel/postgres:server` and `:pg_server`, takes POSTGRES, LOCALE_CTYPE and pg_isready's
    runfiles paths from `bazel cquery --output=files`, starts `bazel/postgres/pg_server.sh` on a free port with
    RUNFILES_DIR = pg_server's runfiles and TEST_TMPDIR = a mktemp dir, waits up to 60 s on `pg_ready.sh`, exports
    `LEGION_TEST_PG_DSN=postgres://postgres:ci@127.0.0.1:<port>/postgres?sslmode=disable` (services.bzl's form), and
    stops the server with SIGINT at exit.
  - Every case: `go test -tags natslive[,markcheck_scaled] -p 1 -parallel 1 -count=1 -v -timeout 90m|30m -run
    '^TestMarksVMail<case>$' ./internal/fanout/markcheck` in packages/envoy.
- `bazel/test-inventory.sh` EXCLUDED: `packages/envoy/internal/fanout/markcheck/*_test.go joined-rig cases that wait
  real minutes; run on the remote route by go test, outside the test budget of main`.
  Departure: the brief's text says "main's test budget"; its apostrophe would end EXCLUDED's single-quoted string
  (the edit tool's parser flagged it), so the words are reordered.
- vet: `go -C packages/envoy vet -tags natslive -p 2 ./internal/fanout/markcheck/...` → no output, rc 0; also with
  `-tags natslive,markcheck_scaled`. `gofmt -l` on markcheck → empty.

## Scratch commits (on d8bc79b8)
- 521ed5db71ccb3c8964e0c043930f9767582d0f5 = d8bc79b8 + rig.go (gate wait, fence refresh), remote-case.sh, the EXCLUDED line.
- 686af408d16cfc8dcece98a390f6f99a2805c3ef = 521ed5db + `controls/mm-vmail-answer-while-held.patch` applied.

## Control mm-vmail-answer-while-held on TestMarksVMail2b (record run at 686af408)
`"$LEGION_REMOTE_TEST" --ref 686af408d16cfc8dcece98a390f6f99a2805c3ef --class build-nosandbox-spot --mem 8Gi --sh 'packages/envoy/internal/fanout/markcheck/remote-case.sh 2b'`
→ exit 1, the case fails at the clause the control breaks:
`marks_vmail_live_test.go:80: while ses_held's writes below the mark are held, fan-out answered the mark with {Session:ses_held ... N:1 PublicationID:7732feb3adba5f2f2fffa5bd68e98eec} Applied:0xd75690ae680 ...}, want no answer`
`--- FAIL: TestMarksVMail2b (7.40s)`. Log: `/legion/scratch/tmp/vmailwt.zTjT/rt2-2b-ctl.log` (full: `rt2-2b-ctl.full.log`).
So the owner check does not also wait on the held context: the hold alone holds the answer.

## TestMarksVMail2b scaled and record runs at 521ed5db (both FAIL, a fan-out finding)
- Scaled: `"$LEGION_REMOTE_TEST" --ref 521ed5db71ccb3c8964e0c043930f9767582d0f5 --class build-nosandbox-spot --mem 8Gi --sh 'packages/envoy/internal/fanout/markcheck/remote-case.sh 2b scaled'` → `--- FAIL: TestMarksVMail2b (13.43s)`.
- Record: the same without `scaled` → `--- FAIL: TestMarksVMail2b (13.43s)`.
- Both: `marks_vmail_live_test.go:114: the applied answer names the last copies below the mark map[faddf87e…:10], want the last held copy of each context map[7bf561f1…:9 faddf87e…:10]`.
- What held: the hold took effect (seq 12, cause unavailable), the gate was On, the record was written, no answer came for 5 s, and
  the answer came once the hold was released (`a session's drain has caught up ... through=30`).
- Cause (read, not changed): `scan/marks_apply.go` `answerApplied` takes the answer's contexts from `job.candidates`, which
  are read when the mark is decided. The held context's registration is the held source below P, so the core did not hold
  it then. After the drain it is registered below P, and the answer still leaves it out.
- Reported to Main (options: re-read the contexts after awaitAnswerable in marks_apply.go, which I recommend, or start
  2b's hold at a later change of a registered context). I am outside marks_apply.go's scope.
- Logs: `/legion/scratch/tmp/vmailwt.zTjT/rt2-2b-{scaled,record}.log` and `.full.log`.

## remote-case.sh's PostgreSQL start, proven at 521ed5db (no listener case exists yet)
`"$LEGION_REMOTE_TEST" --ref 521ed5db71ccb3c8964e0c043930f9767582d0f5 --class build-nosandbox-spot --mem 8Gi --sh 'packages/envoy/internal/fanout/markcheck/remote-case.sh 8'` → exit 0.
- `fetch-ci-tool.sh: bazelisk 1.31.0, the bazelisk row of .github/ci-tools.yaml`. Bazelisk fetched Bazel 8.9.0 from
  releases.bazel.build. `INFO: Analyzed 2 targets ... Build completed successfully, 29 total actions`, `Elapsed time: 105.405s`.
- `remote-case.sh: PostgreSQL ready on port 35565 (pg_server.sh, pid 25427)`. go test then ran:
  `testing: warning: no tests to run` / `ok ... [no tests to run]`. The test command took 232 s, peak memory 3.96 GiB.
- This counts for no case: TestMarksVMail8, the one marks-v-mail case that starts a listener, is not written yet. It proves
  the server's build and start, and that pg_isready answers. It does not prove a login with the DSN.
  Log: `/legion/scratch/tmp/vmailwt.zTjT/rt2-pg-proof.full.log`.

## Main's ruling on 2b (option a)
2b stays as written. ApplyFix fixes `scan/marks_apply.go` test first and tells me when the fix is in the shared tree. Then
I run 2b's scaled, record and control runs again.

## Case (1): TestMarksVMail1 (`marks_vmail1_live_test.go`), written
- Rig additions (`rig.go`): `RigOptions.Owners` (RigConfig.Owners and the lane durables; every rig owner goes in
  FanoutOptions' OwnerLanes); `Lane`, `AnswersOf`, `WakesOf`, `MarkSources`; `Handle` and `HandledBy` (the session
  library's position writes through `fanouttest.PositionWriter`, each with the time its write began); `Copies`, `Kept`;
  `Fanout.Scrape` (/metrics through `Service.Handler`).
- Sessions: `ses_project` (two contexts: Project, and Project+P2; daemon mail) and `ses_no_project` (two contexts of no
  project, scopes person and consented, following `notifications.team.beta`; topic mail). Each gets two waiting messages,
  presence once, then `Owner.Suspend`. The session's stand-in handles each waiting copy 250 ms apart, and fails if the
  owner froze before the copy was handled. Each applied answer is checked: each context's last_below_p equals the
  mailbox's last copy below that mark's P, and handled is at most what the session had begun writing when the answer
  was stored. Then one more message each (unhandled), and `Owner.Stop`. The sessions stay without presence until
  PresenceAge + max(PresenceAge, HandBackReap, UnhandledAlert, 2×ReWake) after their presence. Meanwhile
  `envoy_marks_copy_unhandled_age_seconds` is scraped once a second and must pass the alert threshold. The threshold is
  read from the rules file through `alertrules.Load` (rule `envoy_marks_copy_unhandled_hour`, its `seconds`) times
  UnhandledAlert/1h, so the control `mm-vmail-no-hour-alert`, which removes the rule, fails the case. After the wait:
  each context is kept registered, and a wake was stored in each whole re-wake interval since the stop (intervals
  aligned as `marks.RewakeID`'s). A new owner, started within ENVOY_NOTIFICATIONS' age of the first unhandled copy,
  must read a stored wake of each session. It then ends each mark by (a). Each context must hold each source's copy once,
  in order, and the session handles the rest.
- Third session `ses_never_resumed`, of a second owner `never-resumes` (its own account and lane, in OwnerLanes, stand-in
  with NeverResume): marked at the start (applied and frozen), sent a message after the stop period. The owner must read
  every message of its lane and keep the agent frozen. The alert must then fire with every other session ended and
  handled, at a value no older than that copy.
- Left out, with the issue that proves each (Verification v17's list): the role message and role claim clauses
  (INFRA-8538 with INFRA-7055's mark change); the owner's own freeze rule (INFRA-9380). The stand-in freezes by that
  rule, and the case checks the pass clause on the stand-in.

## Case (2): TestMarksVMail2 (`marks_vmail2_live_test.go`), written
Two contexts with two waiting copies. `Rig.Mark` (one publish), then `Owner.Stop` at once, before any answer. The record
must be written. A message stored after the mark must reach both contexts (control `mm-vmail-stop-delivery`). The awake
agent handles every copy. A new owner reads its whole lane. The agent must stay awake, the answer must be applied with
the right positions, and the mark must still stand. Left out: the owner's abandon on a refusal and its revert
(INFRA-9380).

## Scratch commits, continued
- 5d43976a813c376b1dcea2556845074139901a14 = 686af408 with the control reverted + case (1) (before the alertrules threshold).
- b6f1563f957c51686ceab1225cb455693ae0e03d = 5d43976a + case (2) + case (1)'s threshold from the rules file.

## Where to resume (second worker, MmVmailB)
Worktree `/legion/scratch/tmp/vmailwt.zTjT/tree`, HEAD b6f1563f957c51686ceab1225cb455693ae0e03d (its push to
`refs/heads/scratch/INFRA-9512-vmail` was in progress when I stopped; check `git ls-remote origin
refs/heads/scratch/INFRA-9512-vmail` and push it again if it is not there). Shared tree markcheck = b6f1563f's markcheck
(vet clean with both tag sets, gofmt clean). Every run below is `"$LEGION_REMOTE_TEST" --ref <sha> --class
build-nosandbox-spot --mem 8Gi --sh 'packages/envoy/internal/fanout/markcheck/remote-case.sh <case> [scaled]'`, async,
timeout 60 min, log kept under `/legion/scratch/tmp/vmailwt.zTjT/`.
1. 2b: once ApplyFix says its `scan/marks_apply.go` fix is in the shared tree, take a fresh snapshot, commit markcheck on
   it, and run `2b scaled`, `2b`, and `2b` at a commit with `controls/mm-vmail-answer-while-held.patch` applied. The control
   already fails the case at line 80 (above). Record both pass times.
2. Case (1): see the scaled run at 5d43976a below. If it did not finish, run `1 scaled` at b6f1563f, then `1` (record).
   The record run takes about PresenceAge + 2×ReWake + 1 min ≈ 9 min plus setup. Then its controls, each at a control
   commit on top, record run, case 1 must fail: `mm-vmail-answer-before-handled`, `mm-vmail-position-ahead`,
   `mm-vmail-wake-once`, `mm-vmail-retire-absent`, `mm-vmail-no-hour-alert` (patch exists, MmAlerts'), and
   `mm-vmail-alert-on-unread-wake`. That last one is not written: its fault goes in `service/marks_series.go`'s age
   (counted only while the owner's wake is unread). Prove it first against `service/marks_series_live_test.go` or
   `scan/marks_stats_live_test.go` in the pod, by name. Each existing patch's lowest test is named in its header.
3. Case (2): run `2 scaled` and `2` at b6f1563f, then `mm-vmail-stop-delivery` at a control commit (record run).
4. Catch-up for (3) and (7): the gap is catch-up's retention gap in its read answer (spec R4; `CatchupFramesResult.Gap`).
   The session reads by request on `envoy.catchup.v1.catchup.session.<sid>.<ctx>` with
   `listenerwire.CatchupCatchupRequest{RequestID, MailboxSeq}`, gets frames on its live subject, then the answer. That
   needs `Rig.StartCatchup` (catchup.go) and a session user (RigOptions.Sessions, `SessionGrant`). Production's
   narrower grants still apply (no `envoy.catchup.v1.>`, no `$SRV.>`). The form is in
   `cmd/catchup/main_live_test.go` (~line 900).
5. Cases 3, 4, 5, 5a, 5b, 6, 7, 8, 9, 10: not written. 8 is the one listener case. The listener is still to be rendered
   in markcheck from Cipher's v24 listener rows (`natsgrant.Listener` + `PrivateProjectsRead` in CLIENTS; the rig's
   CLIENTS lacks the listener's store imports), with case (8)'s move-back order as the architect set it. remote-case.sh
   already starts PostgreSQL for case 8.
6. Gazelle (caller): markcheck is in test-inventory's EXCLUDED, so it needs no go_test target. If Gazelle makes one for
   the natslive files, the caller decides how to keep it out.

## Case (2) scaled run at b6f1563f: PASS
`"$LEGION_REMOTE_TEST" --ref b6f1563f957c51686ceab1225cb455693ae0e03d --class build-nosandbox-spot --mem 8Gi --sh 'packages/envoy/internal/fanout/markcheck/remote-case.sh 2 scaled'`
→ `--- PASS: TestMarksVMail2 (5.48s)`, `ok ... 5.511s`. Log: `/legion/scratch/tmp/vmailwt.zTjT/rt3-2-scaled.full.log`.

## Case (2) record run at b6f1563f: PASS
`... --sh 'packages/envoy/internal/fanout/markcheck/remote-case.sh 2'` → `--- PASS: TestMarksVMail2 (5.49s)`, `ok ... 5.519s`.
Log: `/legion/scratch/tmp/vmailwt.zTjT/rt3-2-record.full.log`.
Control commit 00528af03de5ba697d4644612b28b2368e3e5ded = b6f1563f + `mm-vmail-stop-delivery.patch` (pushed). Its record run on case 2 was started.

## 2b again, with ApplyFix's fix (commits made, runs pending at the time of writing)
- 8a155f69c2afb33543fe34d710ca306ffd6357e1 = b6f1563f + the shared tree's `scan/marks_apply.go` (ApplyFix's answerApplied
  fix; the only non-test file of scan that differed). Vet of scan and markcheck in the worktree: clean.
- 0271bc395a42b31f59843d67826697ae7d9b7f03 = 8a155f69 + `mm-vmail-answer-while-held.patch`.
- Runs to read or start again: `2b scaled` and `2b` at 8a155f69, and `2b` at 0271bc39 (it must FAIL at line 80).

## TestMarksVMail2b with ApplyFix's fix: PASS, and its control FAILS it
- Scaled at 8a155f69c2afb33543fe34d710ca306ffd6357e1: `--sh '.../remote-case.sh 2b scaled'` → `--- PASS: TestMarksVMail2b (13.43s)`, exit 0.
- Record at 8a155f69: `--sh '.../remote-case.sh 2b'` → `--- PASS: TestMarksVMail2b (17.19s)`, exit 0.
- Control `mm-vmail-answer-while-held` at 0271bc395a42b31f59843d67826697ae7d9b7f03 (record run) → exit 1:
  `marks_vmail_live_test.go:80: while ses_held's writes below the mark are held, fan-out answered the mark with {Session:ses_held ... PublicationID:d05e2437…} ...` /
  `--- FAIL: TestMarksVMail2b (6.55s)`.
- Each run: hold at seq 12 (cause unavailable), cause ended about 7 s later, drain caught up through 30, and the answer named
  both contexts. Each test command took about 2 min of setup plus the case; peak memory about 1.5 GiB.
- Logs: `/legion/scratch/tmp/vmailwt.zTjT/rt4-2b-{scaled,record,ctl}.full.log`.
- Handoff note: 2b's scaled run is 13.4 s, its record run 17.2 s (remote, build-nosandbox-spot, 8Gi).

## Case (1) scaled run at 5d43976a: FAIL (the owner never froze)
`--sh '.../remote-case.sh 1 scaled'` → `--- FAIL: TestMarksVMail1 (1770.78s)`:
`marks_vmail1_live_test.go:126: testwait: TestMarksVMail1: gave up waiting for the owner's suspend of ses_project to freeze its agent 30s before the test binary's deadline`.
The session's stand-in handled every waiting copy, but `Owner.Suspend` never saw handled >= last_below_p in any applied
answer. Likely cause, not yet checked: fan-out's positions reader does not take the positions `Rig.Handle` writes
through `fanouttest.PositionWriter` (its RegistrationSeq 1 and RegistrationStream, or the mailbox identity), so every
answer reports handled 0. Next step: log each answer's Applied contexts on a failed wait, compare with `HandledBy`, and
look at the position key and value against `scan`'s positions reader. Log: `/legion/scratch/tmp/vmailwt.zTjT/rt3-1-scaled.full.log`.
The case's control runs wait until this passes.

## Control mm-vmail-stop-delivery on case (2), record run at 00528af03de5ba697d4644612b28b2368e3e5ded
Started; still running when I stopped. Under the control the case's wait for the after-mark copies lasts until the
record bound's give-up (about 89 min, -timeout 90m), so a FAIL line comes only then. Start it again if it did not finish:
`"$LEGION_REMOTE_TEST" --ref 00528af03de5ba697d4644612b28b2368e3e5ded --class build-nosandbox-spot --mem 8Gi --sh 'packages/envoy/internal/fanout/markcheck/remote-case.sh 2'`
(or run it scaled, whose bound is 30m, for a faster FAIL). It must fail at `the after the mark: ... mailbox ... to hold`.

## remote-case.sh usage (MmVstorage uses it too)
`packages/envoy/internal/fanout/markcheck/remote-case.sh <case> [scaled]`, where `<case>` matches `^[0-9]+[ab]?$` and
the script runs `-run '^TestMarksVMail<case>$'`. It starts PostgreSQL only for the cases in `listener_cases` (now `8`).
Another check's cases (TestMarksVStorage<case>) need the script to take a check name too: a change to the script, which
MmVstorage asks me (or Main) for.

## f-joined controls re-cut on the shared tree (Main's request)
`controls/catchup-crossing-extra-subject.patch` (hunk now `@@ -333,6 +333,7 @@`) and
`controls/catchup-threshold-dropped.patch` (`@@ -332,7 +332,7 @@`): the lines moved by 12 and the context line now
reads `markCrossings(fanoutAccount, placement, owners)`. Headers and the change itself are unchanged. Both pass
`git apply --check` on the shared tree. The runs against `TestTheCatchupAccountsImportsAreExactlyTheLayoutsRows` follow.
Proven in the pod, each applied, run by its header's command (with `-parallel 1`), and reversed (`git apply -R`; the
file's context line is back, 1 match):
- catchup-crossing-extra-subject → `--- FAIL: TestTheCatchupAccountsImportsAreExactlyTheLayoutsRows (0.00s)`,
  `nativeaccounts_live_test.go:107: the rig's catch-up crossings are [... {Into:SESSION From:SERVING Subject:envoy.catchup.v1.*.daemon.> ...`.
- catchup-threshold-dropped → `--- FAIL: TestTheCatchupAccountsImportsAreExactlyTheLayoutsRows (0.00s)`,
  `nativeaccounts_live_test.go:107: ... Subject:envoy.catchup.v1.*.session.> ... ResponseThreshold:0s ...` and
  `nativeaccounts_live_test.go:137: the rendered layout holds no { service: "envoy.catchup.v1.*.session.>", accounts: ["SESSION"], response_threshold: "30m0s" }`.

## Where to resume (final, 08:4xZ; the pod is being replaced)
Count only what is in the shared tree: `packages/envoy/internal/fanout/markcheck/` (rig.go, remote-case.sh,
marks_vmail_live_test.go, marks_vmail1_live_test.go, marks_vmail2_live_test.go, catchup.go, catchupmain/, scaled.go,
main_live_test.go), `bazel/test-inventory.sh` (the EXCLUDED line), and the two re-cut f-joined controls. The worktree
`/legion/scratch/tmp/vmailwt.zTjT` is lost with the pod. The scratch commits stay on the remote ref
`scratch/INFRA-9512-vmail` (tip 0271bc39).
Every remote run ended with the pod. The `mm-vmail-stop-delivery` control run on case (2) did not finish.
1. 2b: ApplyFix fixed the applied answer's contexts in `scan/marks_apply.go` (in the shared tree). At a commit holding it
   (8a155f69) 2b passed scaled (13.43s) and record (17.19s), and its control failed it (line 80). Run 2b again at the
   next snapshot that holds ApplyFix's fix, scaled, record and control, before counting it at the head.
2. remote-case.sh and other checks: ApplyFix and MmVstorage asked for remote-case.sh to take other case names
   (`TestMarksV<name>`, e.g. `VStorage3`). Today it takes `<case>` matching `^[0-9]+[ab]?$` and runs
   `^TestMarksVMail<case>$`. Change: take `<check><case>` (e.g. `Mail2b`, `Storage3`), validate
   `^[A-Z][a-z]+[0-9]+[ab]?$`, run `^TestMarksV<arg>$`, and match the listener list on the whole name (`Mail8`). Update
   every caller's usage line and this report.
3. Case (1): its scaled run failed: the owner never froze (`marks_vmail1_live_test.go:126`). Find why fan-out's
   applied answers report handled below last_below_p after `Rig.Handle` wrote every copy handled. Then run (1) scaled and
   record, and its controls: answer-before-handled, position-ahead, wake-once, retire-absent, no-hour-alert, and
   alert-on-unread-wake (not written; in `service/marks_series.go`).
4. Case (2): passes scaled and record. Run `mm-vmail-stop-delivery` at a control commit (scaled for speed); it must fail
   at the after-mark AwaitItems.
5. Cases 3, 4, 5, 5a, 5b, 6, 7, 8, 9, 10: not written. (3) and (7) need catch-up's read and its retention gap. (8) needs
   the listener rendered in markcheck, and the script already starts PostgreSQL for it.
