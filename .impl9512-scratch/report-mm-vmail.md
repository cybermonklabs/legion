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

# Third worker (MmVmailC)

Started 2026-12-25 ~09:00Z. Worktree `/legion/scratch/tmp/vmailC.heG5/tree` from snapshot e7344dba2a5ad2f118a5875d563fa09718927e38
(holds ApplyFix's fixes and markcheck as the second worker left it). Scratch ref `refs/heads/scratch/INFRA-9512-vmail`.

## Rig option for the mark stores' byte limits (shared tree, told MmVstorageB)
`RigOptions.MarksMaxBytes, EndsMaxBytes int64`, passed to `fanouttest.Options`' MarksMaxBytes/EndsMaxBytes in StartRig:
envoy_session_marks' and envoy_session_ends' byte limits, 0 for none.

## remote-case.sh ran no test for `<check><case>` (fixed)
At e7344dba the script's last line still ran `-run "^TestMarksVMail${case}$"`, so `Mail2b` ran `^TestMarksVMailMail2b$`:
no test, exit 0. Now `-run "^TestMarksV${case}$"`. Told MmVstorageB (its `StorageRepair` runs at e7344dba proved nothing).

## Scratch commits (on e7344dba)
- 1949ed2f10deb8b250496166e247d0f158420f80 = e7344dba + rig.go (byte limits) + remote-case.sh (fix).
- 4db745b6c7a170c40861c8a34a0f0b7672d2eb27 = 1949ed2f + `controls/mm-vmail-answer-while-held.patch` applied.
- 24e7de0d1c02d3d130d5d8244648134e2a10460c = 4db745b6 with the control reverted + case (1)'s bounded freeze wait (below).
- 351171bb15608db4f0cb95ecae8d10f932134b35 = 24e7de0d + `controls/mm-vmail-stop-delivery.patch` applied.

## Case (1): the freeze wait now fails fast with evidence
`marks_vmail1_live_test.go`: the wait for each Suspend to freeze is bounded at `freezeWithin` (2 min, the owner asks again at
once after each applied answer with a copy unhandled), and on timeout the failure names every answer on the lane with its
P, each context's last_below_p and handled, beside each context's copies and what the session wrote (`answersReport`).
Before, it waited until the binary's deadline (1770 s) and named nothing. Diagnosis run: `remote-case.sh Mail1 scaled` at 24e7de0d.

## Control mm-vmail-alert-on-unread-wake (written; Main chose option (a))
`controls/mm-vmail-alert-on-unread-wake.patch`: `service/marks_series.go`'s markSamples reports the oldest copy age only
while an owner lane durable (each of OwnerLanes) holds a message unread for two re-wake intervals (consumer info:
num_pending > 0 and delivered.last_active older than 2×RewakeInterval), else 0. The patch also adds
`$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.*` to fanoutCrossings in nativeaccounts (only in the control, never in the tree).
The two re-wake intervals keep a running owner, which reads each wake within milliseconds, from ever counting.
Row: no lower test reads a nonzero envoy_marks_copy_unhandled_age_seconds (service's TestTheServiceServesEveryMarkSeries reads
it at 0), so the row's lowest test is TestMarksVMail1 itself, as for keep-position (Main's ruling). It must fail case (1) at
"the alert to fire for the owner that reads every wake and never resumes". `git apply --check` on the shared tree: applies.

## TestMarksVMail2b at 1949ed2f (snapshot e7344dba, holds ApplyFix's fixes)
- Record: `"$LEGION_REMOTE_TEST" --ref 1949ed2f10deb8b250496166e247d0f158420f80 --class build-nosandbox-spot --mem 8Gi --sh 'packages/envoy/internal/fanout/markcheck/remote-case.sh Mail2b'`
  → `--- PASS: TestMarksVMail2b (13.40s)`, `ok ... 13.435s`, exit 0. Log: `/legion/scratch/tmp/vmailC.heG5/rt-2b-record.full.log`.
- Control `mm-vmail-answer-while-held` at 4db745b6c7a170c40861c8a34a0f0b7672d2eb27 (record run, `... --sh '.../remote-case.sh Mail2b'`) → exit 1:
  `marks_vmail_live_test.go:80: while ses_held's writes below the mark are held, fan-out answered the mark with {Session:ses_held Echo:{... N:1 PublicationID:2fb8a0d36bcec24da7dc0253c353f43a} Applied:0x3ad2cfd04a20 ...}, want no answer`
  `--- FAIL: TestMarksVMail2b (9.22s)`. Log: `rt-2b-ctl.full.log`.
- Scaled: `... --ref 1949ed2f10deb8b250496166e247d0f158420f80 ... --sh '.../remote-case.sh Mail2b scaled'` → `--- PASS: TestMarksVMail2b (14.47s)`,
  `ok ... 14.509s`, exit 0. Log: `rt-2b-scaled.full.log`.
- Handoff note: 2b's scaled run 14.5 s, its record run 13.4 s (remote, build-nosandbox-spot, 8Gi; the case waits on the 5 s hold,
  not on a setting, so the scale changes little). Item 1 of the brief is done.

## Case (1): diagnosis (the owner never froze), fixed in the case
Scaled run at 24e7de0d (`remote-case.sh Mail1 scaled`) → `--- FAIL: TestMarksVMail1 (290.34s)` at the bounded freeze wait
(`marks_vmail1_live_test.go:132`). Evidence (`rt-1-scaled-diag.full.log`): fan-out started 09:23:03, and the first answer to
ses_project came at 09:25:50. Every answer named last_below_p 8 and 9 with handled 0, and at the failure both contexts held
`copies at []`, with "its session wrote handled through 0".
Cause:
1. The never-resumed session held only its registration marker. Its applied answer named that marker's mailbox seq as
   last_below_p. scan/marks_apply.go lastBelow's fallback `below()` takes any message with source headers, and a
   registration marker carries them (native.BuildFanoutMarkerHeader); ownCopyBelow counts WriteCopy alone. The never-resumes
   owner's synchronous Suspend asked again until the marker aged out (the scaled CopyTTL, 2m45s).
2. By then ses_project's and ses_no_project's waiting copies had aged out too, so `r.Copies` was empty and the stand-in
   handled nothing. ownCopyBelow still named the gone copies, so handled stayed 0 and no agent froze.
Fix (markcheck only; Main approved): the never-resumed mark comes first, and its session stand-in handles its registration
marker, as a library that reads its registration does. The handle loop fails at once if a context holds fewer copies than
were sent (a copy aged out). The marker question (should lastBelow skip markers?) is with the architect through Main; scan
is unchanged. Commit 6474e2147ca8db677b7d90806b036a1b9ccb76b4.

## Case (1) control commits (a chain on 6474e214, each the one control applied; pushed with the tip)
- mm-vmail-answer-before-handled 8a661ec878acb7f5905492f02f42e197d709ea80 (lowest: TestApplyMarkAnswersEachContextsPositions,
  mm-apply's report: `marks_apply_live_test.go:40: the mark at 14 is answered ... LastBelowP:6 ... LastBelowP:7 ..., want ... LastBelowP:10 ... LastBelowP:11`)
- mm-vmail-position-ahead 062a7d44c43db532e853701dcdd56edc74e8641b (lowest: TestTheAnswerNeverRunsAheadOfTheHandledPosition,
  `marks_answer_live_test.go:132: the answer names handled 10 for 775e7b40..., ahead of the position 8 its library wrote`)
- mm-vmail-wake-once d9c2c4e061b129adfc7a0c7a71d7f9d0fc4c23fd (lowest: TestTheWakeIsStoredAgainEachInterval,
  `marks_wakes_live_test.go:397: gave up after 10s waiting for the re-wake 1 of ses_rewake_0; last read: [the copy wake]`)
- mm-vmail-retire-absent e9cb8d4caf17a5f4299522302854f1f0cc469a5f (lowest: TestAMarkedSessionsContextsNeverRetireForAbsence,
  `marks_live_test.go:168: the ticks owe retirements ["ses_a/c1@72h0m0s" "ses_b/c2@72h0m0s"], want ["ses_b/c2@72h0m0s"]`)
- mm-vmail-no-hour-alert 3f765c7402529fd5c4dcbeb2eff2f12dc1f84f9e (lowest: the promtool rule tests of
  envoy_marks_copy_unhandled_hour, mm-alerts' report: FAILED `a copy unhandled past the hour`, `the age series stood and went`)
- mm-vmail-alert-on-unread-wake f5ef8d3a33fd0102ec67d90e151cd55f64601ec7 (lowest: TestMarksVMail1 itself, see above)
Each patch passed `git apply --check` at 6474e214 (the chain applies each on the one before reversed).

## Cases (3) and (4), written (shared tree; vet clean, gofmt clean)
- Rig (`rig.go`): `keepPositions` (StartRig gives envoy_session_positions MaxAge = PositionKeep, as the block asks: the
  position keep set to ENVOY_NOTIFICATIONS' age); `positionOf`/`Registered` (the library's registered position write);
  `PositionKey`; `AwaitRuns(t, f, p)` (f runs p with its marks gate On, after a takeover); `LaneEnd`, `EndAnswersOf`;
  `AwaitAnswer`. `catchup.go`: `CatchupRead(t, c, after)`, the session's own-mailbox catchup request as its user
  (RigOptions.Sessions) on member 2, retried while refused, returning the decoded frames on the live subject and the result.
- `marks_vmail3_live_test.go` `TestMarksVMail3`: marked session (2 contexts, alpha) and a control session (stays present,
  handles nothing); `r.Mark` then `Owner.Stop`; a session copy each and one topic copy; the wait is PresenceAge + 2×max(
  NotificationsAge, AbsenceBound), polling once a second. Asserted: each copy of both sessions leaves at CopyTTL from its own
  stored time (within `expirySlack` 10 s), the marked position leaves at PositionKeep from its write, and both marked
  contexts are kept. Then one more copy, a new owner reads a stored wake and ends by (a), and the session's catch-up read
  from 0 gives as its first copy frame the copy stored before the owner started, with GapBefore retention. Then the
  session handles it. Departure: the mark is `r.Mark` (one publish, applied answer), not `Owner.Suspend`, because a context
  with only its registration marker never freezes (the marker question above). Role clauses are left out (INFRA-8538 with INFRA-7055).
- `marks_vmail4_live_test.go` `TestMarksVMail4`: 2 partitions; fanout-a (its end reader of partition 1 held by
  `deposedPull` through `MarksTestHooks.Ends.BeforePull` once armed) and fanout-b. Marks in both partitions; the first
  takeover of partition 1 by withholding fanout-a's liveness renewals (`a.Proxy.Withhold("$KV.envoy_fanout_liveness.1","")`)
  → b. A mark after it; the end (a) of ses_ended and its mark again at N 2. The second takeover: a's withhold dropped and b's
  withheld, so b keeps running deposed. Right after a runs partition 1, the operator stand-in's end (b) of ses_operated is
  put by CAS (`Operator.End(..., 2, OwnerActor, 1)`). a's hold waits (up to 30 s) until the end durable's delivered stream
  sequence reaches that end. Asserted: the end answer comes within EndPullExpiry + ReWake of the takeover, the record is
  ended by case b, the deposed pull took it (else an Errorf, so the premise is visible), and ses_ended stands at N 2 and the
  other session at N 2.
  Not sure: whether fanout-b, deposed with only its renewals withheld, keeps pulling long enough. Also, under
  `mm-vmail-reset-takeover-only` the record run's bound (1 s + 3 min) passes the reader's one-minute tail check, so that
  control may fail only the scaled run (bound 1 s + 45 s).

## Where to resume (third worker, MmVmailC; stopped at the request budget)
Worktree `/legion/scratch/tmp/vmailC.heG5/tree`; the scratch ref `scratch/INFRA-9512-vmail` is a linear chain on e7344dba:
1949ed2f (byte limits, script fix) → 4db745b6 (ctl answer-while-held) → 24e7de0d (case 1 diag) → 351171bb (ctl
stop-delivery) → 72d578c0 (case 3, rig position keep, catch-up read, alert-on-unread-wake patch) → 6474e214 (case 1 fix) →
8a661ec8 / 062a7d44 / d9c2c4e0 / e9cb8d4c / 3f765c74 / f5ef8d3a (case 1's six controls, one each) → 6fab5512 (case 4; its
push was in flight at the stop: check `git ls-remote origin refs/heads/scratch/INFRA-9512-vmail`, and push the worktree's HEAD
if the ref is not at 6fab55121f68e57bca305c9045655cfee6d3ab7d).
Every run below is `"$LEGION_REMOTE_TEST" --ref <sha> --class build-nosandbox-spot --mem 8Gi --sh 'packages/envoy/internal/fanout/markcheck/remote-case.sh <arg>'`
(async, about 60 min). These runs were in flight when I stopped. They die with my session, so start each again:
1. Case (1) at 6474e2147ca8db677b7d90806b036a1b9ccb76b4: `Mail1 scaled` and `Mail1` (record). If both pass, the six control
   runs at the commits above (record runs, `Mail1`). Each must FAIL case 1: answer-before-handled and position-ahead at
   requireAppliedPositions or the freeze; wake-once at requireRewakes or the started owner's wake; retire-absent at the Kept
   check; no-hour-alert at unhandledHour's "the alert rules hold no rule" (line ~255); alert-on-unread-wake at the last wait,
   "the alert to fire for the owner that reads every wake and never resumes".
2. Case (2) control: `Mail2 scaled` at 351171bb15608db4f0cb95ecae8d10f932134b35. It must FAIL at the after-mark AwaitItems
   (testwait give-up near the 30 m bound).
3. Case (3): `Mail3 scaled` at 72d578c0a0aa39b7d433ec80ed33ad16e145496c (or at any later commit), then `Mail3` record (about
   25 min of waits). Then its controls: retire-absent (exists), ttl-other (exists, lowest TestAMarkedSessionsCopiesKeepTheir72Hours),
   and two to write, both proven against TestMarksVMail3 itself (scaled): keep-position (a fan-out that keeps the
   session's position past its keep) and hide-gap (catch-up's reader never sets RetentionGap, `internal/catchup/reader.go`
   sendItem). hide-gap is also case (7)'s.
4. Case (4): `Mail4 scaled` at 6fab55121f68e57bca305c9045655cfee6d3ab7d, then record. Its controls lose-at-takeover,
   replay-ends-new and reset-takeover-only (each exists).
5. Not written: cases 5, 5a, 5b, 6, 7, 8, 9, 10. Notes for (5): the loss-mark helpers are in scan's
   `marks_endc_live_test.go` (`loseHead`: head.Lost = CatchupLostKept; `retireLost`; `retireByRequest`). The rig's Heads
   gives `HeadContext.Head()/Write()`, so markcheck can do the same. (m) is case (8)'s. For (9) use
   `RigOptions{MarksMaxBytes: n}`. (8) needs the listener: agreed with MmVowner that whoever reaches it first writes
   `markcheck/listener.go` with `StartListener(t, ListenerOptions{NoConsumerGrant bool}) *Listener` and tells the other.
6. Pending with the architect (through Main): should scan's lastBelow fallback skip markers. Scan is unchanged until then.
(Update: the case (4) push finished; the ref is at 6fab55121f68e57bca305c9045655cfee6d3ab7d, so every commit above is on origin.
Runs still in flight at the stop, to start again: Mail1 scaled and Mail1 at 6474e214, Mail2 scaled at 351171bb, Mail3 scaled at 72d578c0.)

## The marker ruling (reading (B), through Main)
LastBelowP names only mail copies below P, 0 for a context with none; LastBelowB changes scan/marks_apply.go. In markcheck no
clause relies on the answer naming a marker: requireAppliedPositions computes each context's last copy below P from its
copies alone, and case (3) marks with `r.Mark`. Case (1)'s never-resumed stand-in still writes its position past its
registration marker (harmless under (B), and needed at commits without LastBelowB's change); its comment now says so
without naming what the answer holds. Shared tree only (not yet in a scratch commit); vet rc=0, gofmt empty.

## Case (1) scaled at 6474e214: PASS
`"$LEGION_REMOTE_TEST" --ref 6474e2147ca8db677b7d90806b036a1b9ccb76b4 --class build-nosandbox-spot --mem 8Gi --sh 'packages/envoy/internal/fanout/markcheck/remote-case.sh Mail1 scaled'`
→ `--- PASS: TestMarksVMail1 (132.73s)`, `ok ... 132.766s`, exit 0. Log: `/legion/scratch/tmp/vmailC.heG5/rt-1-scaled.full.log`.
Next: `Mail1` (record) at 6474e214 (was in flight), then the six control runs (record, `Mail1`) at their commits above.

## Control mm-vmail-stop-delivery on case (2): FAILS it, at the clause (scaled, at 351171bb)
`"$LEGION_REMOTE_TEST" --ref 351171bb15608db4f0cb95ecae8d10f932134b35 --class build-nosandbox-spot --mem 8Gi --sh 'packages/envoy/internal/fanout/markcheck/remote-case.sh Mail2 scaled'`
→ exit 1: `marks_vmail2_live_test.go:42: testwait: TestMarksVMail2: gave up waiting for after the mark: ses_stopped_at_mark's mailbox in its context c49da3e4… to hold [registration copy 14 copy 15 copy 17] 30s before the test binary's deadline; last read: []`
`--- FAIL: TestMarksVMail2 (1771.25s)`. Log: `rt-2-ctl-scaled.full.log`. Item 3 of the brief is done (scaled is enough there).

## Case (1) record at 6474e214: PASS
`... --ref 6474e2147ca8db677b7d90806b036a1b9ccb76b4 ... --sh '.../remote-case.sh Mail1'` → `--- PASS: TestMarksVMail1 (515.52s)`, `ok ... 515.557s`,
exit 0. Log: `rt-1-record.full.log`. Case (1) times: scaled 132.7 s, record 515.5 s. The six control runs were started next.

## Control mm-vmail-hide-gap (written, shared tree; not yet proven)
`controls/mm-vmail-hide-gap.patch`: `internal/catchup/reader.go`: sendItem never sets a frame's RetentionGap (`gap := false`)
and read's answer never carries the retention gap (`case false:`). The row names TestMarksVMail3 and TestMarksVMail7
themselves as its lowest tests, so it is proven by case (3)'s scaled run at a control commit, which must fail at
"the woken session's read of <ctx> from 0 sent the frames [...] ... want its first copy the one stored before its owner
started, ..., told of a retention gap below it". `git apply --check` on the shared tree: applies.

## Where to resume (MmVmailC, final at ~09:58Z)
Done: 2b (scaled 14.47 s, record 13.40 s, control fails at :80); case (1) scaled 132.7 s and record 515.5 s PASS at 6474e214;
case (2)'s control mm-vmail-stop-delivery FAILS it at :42 (scaled). Shared tree: markcheck vet rc=0, gofmt empty; controls
mm-vmail-alert-on-unread-wake and mm-vmail-hide-gap written (each compiles in the worktree, each `git apply --check` clean).
In flight at my stop (they die with my session; start each again with the usual `--sh '.../remote-case.sh <arg>'` form):
1. Case (1)'s six control record runs, `Mail1` at: 8a661ec878acb7f5905492f02f42e197d709ea80 (answer-before-handled),
   062a7d44c43db532e853701dcdd56edc74e8641b (position-ahead), d9c2c4e061b129adfc7a0c7a71d7f9d0fc4c23fd (wake-once),
   e9cb8d4caf17a5f4299522302854f1f0cc469a5f (retire-absent), 3f765c7402529fd5c4dcbeb2eff2f12dc1f84f9e (no-hour-alert),
   f5ef8d3a33fd0102ec67d90e151cd55f64601ec7 (alert-on-unread-wake). Each must FAIL case (1). Logs would be
   `/legion/scratch/tmp/vmailC.heG5/rt-1-ctl-<name>.full.log`.
2. Case (3) `Mail3 scaled` at 72d578c0a0aa39b7d433ec80ed33ad16e145496c. It had run 22 min at 09:56Z with no output past fan-out's
   start (its waits total about 6 min scaled), so it is likely stuck in StartCatchup's /readyz wait or in CatchupRead's
   retries. Read its give-up line in `rt-3-scaled.full.log` if it finished; else run it again and look first at catch-up's
   start and whether the session's catchup request reaches catch-up (its user's grant, the reply family).
3. Case (4) `Mail4 scaled` at 6fab55121f68e57bca305c9045655cfee6d3ab7d (never started).
4. Then items 3 to 5 of the earlier "Where to resume (third worker)" list: case (3)'s and (4)'s controls (hide-gap and
   keep-position against case 3 itself), and cases 5, 5a, 5b, 6, 7, 8, 9, 10.
The shared tree's markcheck is ahead of 6fab5512 only by case (1)'s comment for the marker ruling, and the controls dir by
mm-vmail-hide-gap.patch.

## Case (3) scaled at 72d578c0: FAIL at the catch-up read (everything before it held)
`... --ref 72d578c0a0aa39b7d433ec80ed33ad16e145496c ... --sh '.../remote-case.sh Mail3 scaled'` → exit 1:
`marks_vmail3_live_test.go:169: testwait: TestMarksVMail3: gave up waiting for catch-up's answer to ses_kept/d7ffb3a0…'s read after 0 30s before the test binary's deadline; last read: {id:440710bc… answer:{RequestID: Result:<nil> Refusal:<nil>} err:nats: no responders available for request}`
`--- FAIL: TestMarksVMail3 (1770.68s)`. Log: `rt-3-scaled.full.log`.
Line 169 is `r.CatchupRead`, after the wait. So the clauses before it passed: the copy/position expiry checks, the
contexts kept, the started owner's stored wake, and its end (a).
Cause, not yet found: the session user's request on `envoy.catchup.v1.catchup.session.<sid>.<ctx>` (SESSION account)
reaches no responder, though StartCatchup saw /readyz 200. Next step: check that catch-up's answering identity
(catchup-answer in SERVING, `CatchupAccount`) subscribes its session endpoints in SERVING, and that SESSION's import
(nativeaccounts' Served row SERVING→SESSION `envoy.catchup.v1.*.session.>`) matches `SessionServiceSubject`'s form.
A first look: does catchupmain dial its answering identity at all (NATSTokenFileSetting, IdentitySetting = testnats.CatchupIdentity)?
Check catch-up's own log in the case's failure output (cmdtest.Process Output) by adding it to CatchupRead's give-up reading.

## Rig: ClientsDirectGet, ClientsLiteral (for MmVowner, told)
`RigOptions.ClientsDirectGet bool` and `ClientsLiteral []string`, passed to fanouttest.RigConfig. Shared tree; vet rc=0.

## Case (1)'s six control record runs (`Mail1`), results
- mm-vmail-position-ahead at 062a7d44 → FAIL, at the clause: `marks_vmail1_live_test.go:130: the owner froze ses_project's agent while the copy at 8 in its context 838f0c87… was unhandled` / `--- FAIL: TestMarksVMail1 (7.82s)`.
- mm-vmail-wake-once at d9c2c4e0 → FAIL, at the clause: `marks_vmail1_live_test.go:178: the owner's lane holds the wakes [10:14:47.7 10:16:16.4] of ses_project, none in the re-wake interval from 2026-12-25T10:18:00Z` (and the same for ses_no_project) / `--- FAIL: TestMarksVMail1 (516.05s)`.
- mm-vmail-no-hour-alert at 3f765c74 → FAIL, at the clause: `marks_vmail1_live_test.go:71: the alert rules hold no rule envoy_marks_copy_unhandled_hour` / `--- FAIL: TestMarksVMail1 (5.05s)`.
- mm-vmail-answer-before-handled at 8a661ec8 → PASS (516.33s): the case does NOT catch it. Likely cause, not checked: the
  control makes ownCopyBelow name the first kept copy, but pruneCopies keeps only each context's last copy at or below a
  committed checkpoint, and in the case the checkpoint passes both waiting copies before the mark, so first == last. To catch
  it, the case needs two copies below P not yet passed by a checkpoint when the answer is made (for instance the second
  waiting copy stored right before the mark), or the owner must ask again before the commit. Not fixed.
- mm-vmail-retire-absent at e9cb8d4c → PASS (516.29s): the case does NOT catch it. Not diagnosed. The wait (PresenceAge +
  6 min) passes the absence bound (2 min) after the presence lapsed, so under that control the contexts should retire. Read
  the log `rt-1-ctl-retire-absent.full.log` for absence retirements; perhaps the joined path keeps them by another rule (the
  view's mark as standing), and the patch only reaches the core's tick table.
- mm-vmail-alert-on-unread-wake at f5ef8d3a → no result: the remote tool could not read the Job's worker on the manager
  (`could not read the Job's worker on the manager theorem-multikueue ... couldn't get current server API group list`).
  Run it again.
Logs: `/legion/scratch/tmp/vmailC.heG5/rt-1-ctl-<name>.full.log`.

## Where to resume (MmVmailC, after the control runs, ~10:40Z)
1. Case (1): rerun `Mail1` at f5ef8d3a33fd0102ec67d90e151cd55f64601ec7 (alert-on-unread-wake). Make the case catch
   answer-before-handled and retire-absent (see above), then run those two control commits again (rebuild them on the new case).
2. Case (3): the catch-up read gets "no responders" (above); fix it, then `Mail3 scaled` and record, then hide-gap,
   keep-position (to write), ttl-other and retire-absent against case 3.
3. Case (4): `Mail4 scaled` at 6fab55121f68e57bca305c9045655cfee6d3ab7d, then record and its three controls.
4. Cases 5, 5a, 5b, 6, 7, 8, 9, 10 (not written). The shared tree is ahead of 6fab5512 by case (1)'s marker comment,
   RigOptions.ClientsDirectGet/ClientsLiteral, and controls/mm-vmail-hide-gap.patch.

## remote-case.sh name check widened (MmVrecord's request)
Line 18 now checks `^[A-Z][A-Za-z]*[0-9]*[A-Za-z]*$` (it takes Mail2b, Owner3b, StorageRepair, Record2Unanswered,
Record4Core; refuses 2b, mail1). Shared tree only. `bash -n` passes; shellcheck not run this time.
LastBelowB's reading (B) is in the shared tree: no clause of case (1) reads the never-resumed context's LastBelowP
(requireAppliedPositions runs only for ses_project and ses_no_project), so case (1) needs no change for it.

# MmVmailC, new role (Main): the rig (rig.go, scaled.go, catchup.go, catchupmain, remote-case.sh) and case (1) only
Cases (3) and (4) are MmVmailD's, (5) to (10) MmVmailE's. The listener (markcheck/listener.go, StartListener) is
MmVmailE's, agreed with MmVowner, which builds case (12)'s helpers on it.

## Rig requests done
- MmVstorageB: RigOptions.MarksMaxBytes/EndsMaxBytes. MmVowner: RigOptions.ClientsDirectGet/ClientsLiteral.
- MmVrecord, then VCopyC: remote-case.sh's name check is now `^[A-Z][A-Za-z0-9]*$` (Record2Unanswered, Copy15CR47).
- rig.go: `RetirementRequests(t, sid)` (fan-out's retirement requests on the partition's retire subject, decoded).

## Case (1): why two controls slipped, and the case's change
- retire-absent: under the control fan-out's core does owe the absence retirement, but it only *requests* it
  (store.RequestRetirement on notifications.envoy.retire.<partition>); catch-up commits it, and case (1) runs no catch-up,
  so the contexts' values stayed registered and Kept held. The case now also reads fan-out's retirement requests for each
  marked session after the stopped period and fails where any names it.
- answer-before-handled: the control makes ownCopyBelow name the first kept copy; a commit prunes each context's kept copies
  to its last one at or below the checkpoint, and the case's commits passed both waiting copies before the answer. The case
  now stores the first waiting copies, waits until partition 0's checkpoint passes them, then stores the second ones and
  marks at once, so the answer is made within the next commit tick (CheckpointEvery 1 s) while both copies stand unpruned.
  Not certain in every run: a commit that passes the second copies before the answer would hide the control again.
- Shared tree: vet rc=0 (through podgo.sh); gofmt clean on my files.

# MmVmailD: cases (3) and (4)
Started 2026-12-25 ~11:00Z from snapshot e4c1642c9f00b239a822a2a14c981b384ad4a741. Scratch dir `/legion/scratch/tmp/vmailD.Wpox`
(worktree `tree/`, logs `rt-*.full.log`). Scratch ref `refs/heads/scratch/INFRA-9512-mmvmaild`.

## Case (3)'s "no responders": cause (read in the code; proof run pending)
catch-up never added its endpoints. `catchup.Service.start` reports healthy once its stores are read (service.go:526),
so /readyz answers 200, then runs its start check (start.go `startCheck`): it serves only once Dispatch reports the
native removal step on AND fan-out's readiness entry reads owned; until then it re-reads both every 5 s and serves
nothing (`waitAtStart`). In the rig neither fact can hold:
1. Rig cause: `StartCatchup` sets no `ENVOY_CATCHUP_DISPATCH_HEALTH_URL`, which the start check reads as the step off
   ("ENVOY_CATCHUP_DISPATCH_HEALTH_URL is unset", start.go:64). f-joined's text gives catch-up a Dispatch /healthz
   stand-in reporting the step on; catchuptest.DispatchStepOn is that stand-in (cmd/catchup's tests use it through
   catchuptest.Environ).
2. Production gap (fan-out): nothing in this tree or on origin/main (3f670058) writes fan-out's readiness entry
   (`envoy_fanout` key `readiness`, which `internal/fanout/readiness` reads and whose doc says partition 0's owner puts it
   every five minutes); a grep of internal/fanout and cmd/fanout finds no writer. f-joined's text has the rig's partition 0
   owner write it. Until fan-out writes it, the rig stands in for that put (spec v19 line 91, Decision 2: a stand-in of a
   part another issue builds that is not on main), as cmd/catchup's tests do with catchuptest.FanoutOwned.
Not a cause: the SESSION import and the answering identity's grant (with no subscriber at all, the request reaches no
responder whatever the import).

## Scratch commits on snapshot e4c1642c (the ref was force-moved; an ours-merge of 6fab5512 keeps the old chain reachable)
- f79591834b33b9ed6f0b7b28f35238bdb140017b = e4c1642c + rig.go (RetirementRequests, Clients* options), remote-case.sh (names),
  case (1) (marks right after a commit; reads retirement requests).
- 5eb1cacb086aea2a92249657ce7e0cd6e9480bd1 = f7959183 + mm-vmail-answer-before-handled applied.
- d42810b72152904fa4a936327cc1a73fe7cfa39e = 5eb1cacb with it reversed + mm-vmail-retire-absent applied.
Runs started (background): `Mail1 scaled` and `Mail1` at f7959183; `Mail1` at 5eb1cacb and at d42810b7 (each must FAIL).
Still running from before: `Mail1` at f5ef8d3a (alert-on-unread-wake). Logs: `/legion/scratch/tmp/vmailC.heG5/rt-1k-*.full.log`,
`rt-1-ctl-alert-on-unread-wake-2.full.log`.

## Where to resume (MmVmailC)
1. Read the five case (1) runs above. f7959183 must PASS scaled and record. 5eb1cacb must FAIL at requireAppliedPositions ("names
   … as …'s last copy below the mark") or at the freeze. d42810b7 must FAIL at "fan-out requested the retirement of …".
   f5ef8d3a must FAIL at the never-resumes alert wait. A run that dies with my session: start it again by the same command.
2. Rig requests as they come (MmVstorageB, MmVowner, MmVrecord, VCopyA/B/C, MmTurnon, MmVmailD, MmVmailE).

## State at my stop (MmVmailC, request budget)
- Ref `scratch/INFRA-9512-vmail` = 675cf6430b6c403451b7aa93d541fa89ca201eb1 (an ours-merge of 6fab5512 on d42810b7, so the old chain
  and the new one are both reachable).
- The five case (1) runs had launched but their pods were still unscheduled (the cluster queue) when I stopped; they die
  with my session. Start them again, at most two at a time (Main's rule), chained where possible, e.g.:
  `--ref f79591834b33b9ed6f0b7b28f35238bdb140017b --sh 'cd packages/envoy/internal/fanout/markcheck && ./remote-case.sh Mail1 scaled; ./remote-case.sh Mail1'`
  then `--ref 5eb1cacb086aea2a92249657ce7e0cd6e9480bd1 --sh '... ./remote-case.sh Mail1'` (must FAIL),
  `--ref d42810b72152904fa4a936327cc1a73fe7cfa39e --sh '... ./remote-case.sh Mail1'` (must FAIL),
  `--ref f5ef8d3a33fd0102ec67d90e151cd55f64601ec7 --sh '... ./remote-case.sh Mail1'` (must FAIL; f5ef8d3a is on the old chain,
  reachable through the merge).
- MmVmailD applies its catch-up start fix in catchup.go (approved by me): the fan-out readiness entry, the Dispatch health
  step, and a wait for "catch-up serves its endpoints". It tells me once it is in the shared tree and proven.
- MmVmailE writes markcheck/listener.go (agreed with MmVowner).

## Queued rig work not started (Main, for marks-v-production's TestMarksVProduction1/2/Object; see report-mm-turnon.md "Where to resume")
(a) `Rig.StartListener(t, member)` → `Listener` with `MetricsURL()`: one helper with MmVmailE's (8) and MmVowner's (12)
    listener (MmVmailE writes markcheck/listener.go; agree the signature with it so all three use one).
(b) `Rig.StartRoleServices(t, n)` over `fanouttest.NewRoleService`, plus one extra target whose registry lacks the
    readiness series.
(c) `fanouttest.Options.FanoutMaxBytes` (envoy_fanout's byte limit, in fanouttest.go; ask MmVowner first whether it is
    editing that file) and `markcheck.RigOptions.FanoutMaxBytes`, passed through StartRig.
(d) a markcheck helper `turnOnLimits(population, owners, partitions)`: each bucket's need ÷ 0.7 for MarksMaxBytes,
    EndsMaxBytes, FanoutMaxBytes (file-backed stores, not StoreRoom's /dev/shm).
Tell Main when they compile (vet through podgo.sh once, before a push).

# MmVmailE: cases (5), (5a), (5b), (6), (7), (8), (9), (10)

Started 2026-12-25 ~11:00Z. Worktree `/legion/scratch/tmp/vmailE.pqc5/tree` (snapshot bede3ae0). Scratch ref
`refs/heads/scratch/INFRA-9512-mmvmaile` (my only push).

## Agreements
- Listener (case 8): I write `markcheck/listener.go`: `func (r *Rig) StartListener(t *testing.T, member int, o ListenerOptions) *Listener`,
  `ListenerOptions{NoConsumerGrant bool}`, `(*Listener).MetricsURL() string`, `(*Listener).Restart(t)`. Agreed with
  MmVmailC (turn-on side) and MmVowner (case 12, adds its own helpers on top).
- Rig: MmVmailC added `StartFanout(t, member, opts, prepare ...func(*testnats.Proxy))` for case (10) (proxy rules in place
  before the replica's first request).

## Cases written (shared tree, `packages/envoy/internal/fanout/markcheck/`)
- `marks_vmail5_live_test.go` `TestMarksVMail5`, with the helpers my other cases share (keepPresent, lossMarked,
  retiredLost, awaitStatus, requireNoRetirement, requireStands, answerRetirement, firstRetirement,
  requireRetiredAtBound, endedAt, endAnswered, endKey, requireEnded, first, laterOf). They depend only on rig.go,
  vowner's `retirementsOf` and their own file, so they build at a snapshot without the vrecord/vcopy helper files.
  Sessions: end (a) then registers again and keeps presence; owner end (b) of binding 1 beside a binding-2 context
  (that context retires by absence at max(end, last presence) + bound, not at the end); operator end (b) of binding 2
  first (record must stand, answer standing: catches end-other-binding), then of binding 1 at N 2; own retirement
  (c); loss-mark own retirement while running and while stopped before a restart; two loss-mark control sessions
  retired by an owner's request (must stay marked, no end answer).
- `marks_vmail5a_live_test.go` `TestMarksVMail5a`: two sessions absent past the bound, both ended (a); one registers
  again within the bound and stays present (no retirement request, kept); the other's contexts must be requested
  for retirement at end.At + bound (± 10 s), not before.
- `marks_vmail5b_live_test.go` `TestMarksVMail5b` (written after the push; not yet vetted or run).
- `marks_vmail6_live_test.go` `TestMarksVMail6`: 100 sessions over two owners (rig owner and `owner-b`), 34 project,
  33 no project (one team topic each), 33 role-only (no message: role wakes left out, INFRA-8538); 10 keep presence.
  Wake time = first wake stored at/after the message's stored time; p99 of 67 ≤ 2 s; copy-age series ≤ the hour
  rule's threshold (unhandledHour) throughout.
- `marks_vmail7_live_test.go` `TestMarksVMail7`: needs `CatchupRead`, which MmVmailD is fixing ("no responders").
- `marks_vmail9_live_test.go` `TestMarksVMail9`: MarksMaxBytes 16 KiB, marks one session at a time until refused full.
  Departure: "fan-out's metrics report a count ... and the age of the oldest" is read from the replica's standing-mark
  reader `Service.StandingMarks()` (the reader the series is made from); fan-out's /metrics serves no
  envoy_fanout_standing_marks in this tree.
- `marks_vmail10_live_test.go` `TestMarksVMail10`: guard rule `envoy_marks_guard_failing` judged by JudgeRule at
  for = AtScale(5 min); probe refused through `Proxy.RefuseRequests` set by StartFanout's prepare; second owner
  `undeclared` has an account and lane (RigOptions.Owners) but is removed from OwnerLanes; the gate hold after a new
  envoy_session_marks identity (RestoreMarks) is held by MarksHooks.BeforeMarkcopyListing.

## Controls written (shared tree, `controls/`)
- `mm-vmail-alert-at-once.patch` (6): envoy_marks_copy_unhandled_hour's threshold 0 in delivery.rules.yaml and the
  rendered file. `git apply --check`: applies. Not yet proven (needs promtool: run its rule tests on the remote route
  with `packages/envoy/alerts/test-rules.sh`, then case 6 at a control commit).
- `mm-vmail-kept-context-not-target.patch` (5b): protocol/route.go skips an older binding's context beside a standing
  mark that retains no end of that binding. `git apply --check`: applies. Lowest test is TestMarksVMail5b's scaled run.
- Every other control my rows name already exists under `controls/` (checked by name).

## Scratch commit and remote runs
- 118ca274b610c6b7b1bf84eedf5a495744852f08 = bede3ae0 + my cases 5, 5a, 6, 7, 9, 10 + rig.go's `prepare` (MmVmailC's
  change, applied alone) + the shared tree's `scan/marks_restore.go` (Main's fix) + the shared tree's
  `marks_vcopy_live_test.go` (the snapshot's copy lacked two imports). Vet (natslive) rc=0 in the worktree. Pushed to
  `refs/heads/scratch/INFRA-9512-mmvmaile`.
- In flight when I stopped (they die with my session; logs in `/legion/scratch/tmp/vmailE.pqc5/`):
  `--sh '<S> Mail5 scaled; <S> Mail5a scaled; <S> Mail9 scaled; <S> Mail10 scaled; <S> Mail6 scaled'` →
  `rt1-batch-scaled.full.log`, and `--sh '<S> Mail7 scaled'` → `rt1-7-scaled.full.log`, where
  `<S>` = `packages/envoy/internal/fanout/markcheck/remote-case.sh`, each `"$LEGION_REMOTE_TEST" --ref 118ca274...
  --class build-nosandbox-spot --mem 8Gi`.

## Batch of scaled runs at 118ca274 (one --sh job: Mail5, Mail5a, Mail9, Mail10, Mail6)
Log `/legion/scratch/tmp/vmailE.pqc5/rt1-batch-scaled.full.log`, full log
`/legion/scratch/tmp/legion-remote-test-20261225T121017Z-118ca274b610-f861.log`.
- `--- PASS: TestMarksVMail5a (87.09s)`.
- `--- PASS: TestMarksVMail6 (80.55s)`: the 67 session-mail wake times, median 8.2 ms, 99th percentile 11.5 ms.
- `--- FAIL: TestMarksVMail5 (1771.19s)` at `marks_vmail5_live_test.go:342`: the case waited for fan-out's value of a
  loss-mark context retired by an owner's request to read retired; fan-out keeps it unknown (a head that keeps Lost
  stays unknown in the core, as scan's own test expects). Everything before passed, the loss-mark own retirement's end
  (c) while fan-out runs among it. Fixed in the shared tree (not yet vetted or run): the case now waits until partition
  0's checkpoint passes the retired head instead.
- `--- FAIL: TestMarksVMail9 (23.98s)`: a nil dereference in `HeadContext.Retire` (`marks_vmail9_live_test.go:138`),
  since the case retired a fresh, unregistered HeadContext. The fill by marks, the refusal and the takeover had passed.
  Fixed in the shared tree (not yet vetted or run): the case keeps each registered context and retires that one.
- `--- FAIL: TestMarksVMail10 (247.60s)`, at `marks_vmail10_live_test.go:213` alone: "with ENVOY_FANOUT_MARKS off
  fan-out sent its probe $JS.API.STREAM.INFO.KV_envoy_session_marks 100 times". Other fan-out reads use that subject
  too, so the count at the proxy is no reading of the guard. Every pass clause held: refused: off both times, the
  series and the rule judged, the third mark applied, the undeclared owner refused off, also under the held gate.
  Fixed in the shared tree (not yet vetted or run): that count is dropped; while off the series reads 0 and the rule
  stays quiet, which mm-vmail-probe-while-off breaks.

## Case (7) scaled at 118ca274: FAIL, fan-out does not start after the stop (a finding for Main)
`"$LEGION_REMOTE_TEST" --ref 118ca274b610c6b7b1bf84eedf5a495744852f08 --class build-nosandbox-spot --mem 8Gi --sh 'packages/envoy/internal/fanout/markcheck/remote-case.sh Mail7 scaled'`
→ exit 1, `--- FAIL: TestMarksVMail7 (1770.11s)` at `marks_vmail7_live_test.go:121: gave up waiting for fanout-b to run every
partition`. Everything before the stop held (marks applied, frozen, copy copied, operator end and own retirements put
early in the stop). After fan-out stood stopped for twice ENVOY_NOTIFICATIONS' scaled age (5.5 min), each start of
fanout-b logged `ERROR ENVOY_CONTROL leads ENVOY_NOTIFICATIONS by more than one pass ... control_newest_copy=16
notifications_newest_pass=0` and `the owner of partition 0 ... stopped: store: a stored record cannot be loaded:
ENVOY_CONTROL's newest pass copy at 16 leads ENVOY_NOTIFICATIONS by more than one pass, or over an empty pass subject,
with no restore of ENVOY_NOTIFICATIONS since its newest pass`, 198 terms over 24 min. So partition 0's pass records aged
out of ENVOY_NOTIFICATIONS during the stop while ENVOY_CONTROL kept its pass copy, and fan-out takes that as stream
damage. Either the rig must give ENVOY_CONTROL the shortened age as well (StartRig shortens only ENVOY_NOTIFICATIONS'
age, and the mailbox, positions and presence ages), or fan-out's damage rule must allow a stop longer than the stream's
age. That is not mine to decide: case (7) waits on Main's ruling. Full log:
`/legion/scratch/tmp/legion-remote-test-20261225T121017Z-118ca274b610-d814.log` (line 140 onward).

## Main's ruling on case (7)'s stream ages, done
The rig keeps production's ratio of ages: ENVOY_CONTROL 48h under ENVOY_NOTIFICATIONS 72h
(topology/fixed_infra-8633.go). `fanouttest.Options.ControlAge` already existed (zero keeps the fixed 48h; the store
tests' "aged out" rows already read it), so no fanouttest change was needed. markcheck's `StartRig` now passes
`ControlAge: settings.NotificationsAge * 2 / 3`, and its doc comment says so (MmVmailC told). Fan-out's damage rule is
unchanged. The red is case (7)'s own failure at 118ca274 above; its green is the next Mail7 run.

## Controls' lowest-test failures, recorded from their blocks' reports (each patch exists under controls/)
| Control | Lowest test | Failing line (report) |
| --- | --- | --- |
| mm-vmail-end-other-binding | TestApplyEndTouchesOnlyItsBinding | `--- FAIL: …/an_end_(a)_of_a_newer_binding_touches_nothing` (report-mm-rules-2) |
| mm-vmail-c-forwarding-only, mm-vmail-c-reject-lost | TestALossMarkSessionsOwnRetirementEndsItsMarkByC | `marks_endc_live_test.go:452: … gave up waiting for the record of ses_lossc_running_0 ended (c)` (report-mm-ends) |
| mm-vmail-c-from-owner-retirement | TestAnOwnersRetirementNeverEndsAMarkByCAfterATakeover | `:183: once its requested retirement landed the copy is {…} (found true), want the standing mark's copy` (report-mm-moveback) |
| mm-vmail-presence-alone | TestAbsenceCountsFromTheLaterOfEndAndPresence | `marks_live_test.go:240: the ticks owe retirements ["ses_a/c1@150h0m0s"], want ["ses_a/c1@172h0m0s"]` (report-mm-core) |
| mm-vmail-keep-after-end | same | `marks_live_test.go:240: the ticks owe retirements [], want ["ses_a/c1@172h0m0s"]` (report-mm-core) |
| mm-vmail-take-refused | TestApplyMarkTable | `--- FAIL: …/a_newer_binding's_mark_over_an_older_binding's_standing_record_whose_end_(b)_has_not_applied_takes_it` (report-mm-rules-2) |
| mm-vmail-older-b-ends-record | TestAnOlderBindingsEndBAppliesBesideATake | `end_test.go:279: binding 1's end (b) wrote the record ended …, want it standing at binding 2` (report-mm-rules-2) |
| mm-vmail-end-b-no-request | TestAnEndBDeletesNoCopy | `marks_ends_live_test.go:195: … gave up waiting for the end (b)'s retirement requests of both contexts` (report-mm-ends) |
| mm-vmail-scope-by-binding | TestAReplayedEndRetiresOnlyItsSnapshot | `marks_ends_live_test.go:284: the replayed end requested map[<early>:[4 4 4] <late>:[12]], want only the early context` (report-mm-ends) |
| mm-vmail-hold-ended-binding / release-after-entry-goes | TestReleasedByTable, then TestALateContextOfAnEndedBindingGoesByAbsence | `release_test.go:52` rows; then `marks_live_test.go:308` / `:326` (report-mm-rules-2, report-mm-core) |
| mm-vmail-wake-at-interval, mm-vmail-60s-wait | TestTheWakeIsStoredOnTheCopysStore | `:289: gave up after 10s waiting for the copy wake of ses_cr50_0`; `:335: … 67 sessions` (report-mm-wakes) |
| mm-vmail-c-no-context / c-gen0-ignored | TestEndCDueTable | `endc_test.go:62: …: EndCDue = true, want false` / `= false, want true` (report-mm-rules-2) |
| mm-vmail-lapse-while-stopped | TestAMarkedSessionsContextsNeverRetireForAbsence | `marks_live_test.go:190: before the views load the ticks owe retirements […], want none` (report-mm-core) |
| mm-vmail-ends-as-messages | TestAnEndKeyAppliesAfterAnyStop | `marks_ends_live_test.go:168: … gave up waiting for fan-out's answer to the end key …op` (report-mm-ends) |
| mm-vmail-c-only-on-arrival | TestEndCIsDerivedAgainAtStartAndTakeover | `marks_endc_live_test.go:195: … gave up waiting for the record of ses_endc_stopped_0 ended (c)` (report-mm-ends) |
| mm-vmail-stop-at-refusal / retry-refused-mark / keep-refused-copy | TestARefusedRecordWriteAnswersFull | `marks_answer_live_test.go:229` / `:233` / `:223` (report-mm-apply-2) |
| mm-vmail-takeover-waits | TestAFullMarksBucketStopsNoPartition | `marks_ends_full_live_test.go:85: … gave up waiting for the marks gate to answer On …; last read: {Full:true}` (report-mm-ends) |
| mm-vmail-stop-on-end-refusal / drop-refused-end | TestARefusedEndWriteIsRetriedInTheBackground | `marks_ends_full_live_test.go:42` / `:34` (report-mm-ends) |
| mm-vmail-count-every-key / count-ended | TestTheStandingCountCountsStandingRecordsAlone | `marks_stats_live_test.go:80: from the owner's start: MarkStats names the standing marks […]` (report-mm-wakes) |
| mm-vmail-apply-while-off / apply-while-guarded / undeclared-owner | TestRefusedOffComesAheadOfEveryHold | `marks_step_live_test.go:220: … gave up waiting for fan-out's answer to the mark … of ses_off_0` (report-mm-apply-2) |
| mm-vmail-off-behind-hold | same | `marks_step_live_test.go:255: …/an_undeclared_owner_under_the_gate: gave up waiting …` (report-mm-frontier) |
| mm-vmail-probe-while-off / guard-probes-head | TestTheStartGuardRefusesUntilItsProbeAnswers | `start_guard_live_test.go:48` / `:57` (report-mm-apply) |
Not found in a report yet: mm-vmail-end-b-deletes-copy, mm-vmail-replay-newer-binding (mm-ends' report says its test
was changed so it fails; no line quoted), mm-vmail-undeclared-behind-gate (left to mm-restore). New, not yet proven:
mm-vmail-alert-at-once (rule test), mm-vmail-kept-context-not-target (TestMarksVMail5b scaled itself).

## Scratch commit 87f58e32 (on snapshot 31bcd028)
87f58e32e8c39941159dfc6ac43e82aa43bfb169 = 31bcd028 + cases 5, 5a, 5b, 6, 7, 9, 10 (with the fixes above) + rig.go's
ControlAge line (applied alone to the snapshot's rig.go; the shared tree's rig.go needs `service.MarksOptions.EndedStreamAge`,
which the snapshot lacks) + the two new controls. Vet (natslive) in the worktree: rc 0. Force-pushed to
`refs/heads/scratch/INFRA-9512-mmvmaile` (it replaced 118ca274, which is on another base).
Running: `--sh '<S> Mail5 scaled; <S> Mail5b scaled; <S> Mail9 scaled; <S> Mail10 scaled'` → `rt2-batch-scaled.full.log`,
and `--sh '<S> Mail7 scaled'` → `rt2-7-scaled.full.log` (both under `/legion/scratch/tmp/vmailE.pqc5/`).

## Case (7) scaled at 87f58e32: PASS
`--sh 'packages/envoy/internal/fanout/markcheck/remote-case.sh Mail7 scaled'` → `--- PASS: TestMarksVMail7 (350.88s)`, `ok … 350.915s`,
exit 0. Full log `/legion/scratch/tmp/legion-remote-test-20261225T132410Z-87f58e32e8c3-9191.log`. With ENVOY_CONTROL at two
thirds of the stream's age, fan-out started after the stop; the operator's end, the ends (c) at the start and at the
takeover, the fifth session's mark standing, and catch-up's read telling the retention gap below the copy stored after
the start all held. Running next: `--sh '<S> Mail7; <S> Mail5a; <S> Mail6'` (record runs) → `rt2-record-7-5a-6.full.log`.

## Cases 5, 5b, 9, 10 scaled at 87f58e32 (one job)
Full log `/legion/scratch/tmp/legion-remote-test-20261225T132410Z-87f58e32e8c3-59f6.log`.
- `--- PASS: TestMarksVMail5 (56.03s)`.
- `--- PASS: TestMarksVMail10 (248.60s)`.
- `--- FAIL: TestMarksVMail5b (58.06s)` at `:201`: once marked again, the record keeps the newer mark's own end (a) as a
  prior end ({binding 2, case a, N 1}); my check wanted no prior end at all. The pass clause is that the end (b)'s
  entry goes, which it did. Fixed: the check now wants no entry of binding 1's end (b).
- `--- FAIL: TestMarksVMail9 (154.11s)` at `:199`: after the raise and restart, fanout-f's reconcile wrote ses_full_00's
  ended record forward from its copy (log line 466), so the end (c) landed, but no end (c) answer reached the owner's
  lane within 2 min. V17's (9) asks only that the refused end (c) "is retried and lands" and that each refused end's
  writer learns of it; (c) has no writer, so the case now requires the record ended (c) and answers for the operator's
  and the owner's ends. Asked Main whether the owner must also get the (c) answer (a fan-out gap if so).
- Fixes committed on top of 87f58e32 (vet, push and the 5b/9 scaled runs follow).

## Record runs at 87f58e32 (one job: Mail7, Mail5a, Mail6): all PASS
Full log `/legion/scratch/tmp/legion-remote-test-20261225T133644Z-87f58e32e8c3-78bc.log`.
- `--- PASS: TestMarksVMail7 (1341.25s)` (fan-out stopped 22 min, twice the record ENVOY_NOTIFICATIONS age).
- `--- PASS: TestMarksVMail5a (266.62s)`.
- `--- PASS: TestMarksVMail6 (147.68s)`: 67 session-mail wake times, median 10.1 ms, 99th percentile 15.1 ms.
Scaled times at 87f58e32 / 118ca274: 7 350.9 s, 5a 87.1 s, 6 80.6 s, 5 56.0 s, 10 248.6 s.

## Main's ruling on (9)'s end (c) answer
The architect ruled yes: an end (c) landed by the reconcile's forward write is answered on the owner's lane with the
same id. MmRules20 fixes fan-out; (9) now requires that answer, as its last check (shared tree; not in f34fa726), and the
control `mm-vmail-forward-end-unanswered` must fail (9) once it exists.

## Commit f34fa726 (on 87f58e32): 5b's entry check, 9's end (c) landing
f34fa726bb4747789b08aa2d893aa67efb3710c9, vet rc 0. Running: `--sh '<S> Mail5b scaled; <S> Mail9 scaled; <S> Mail5; <S> Mail10'`
→ `rt3-batch.full.log`; and the controls of (5a) and (6) inside one job (Main's form: per control `git apply`, `git diff
--stat`, the case's lines, `git apply -R`, `git diff --stat`; scaled, go test bounded at 10m) → `rt3-ctl-5a-6.full.log`,
with alert-at-once also against `packages/envoy/alerts/test-rules.sh --part rules`.

## At f34fa726: 5b and 9 scaled, 5 and 10 record, all PASS
Full log `/legion/scratch/tmp/legion-remote-test-20261225T135610Z-f34fa726bb47-9cf6.log`.
- `--- PASS: TestMarksVMail5b (190.42s)` (scaled).
- `--- PASS: TestMarksVMail9 (37.67s)` (scaled; this commit's case 9 requires the end (c) to land, not yet its answer).
- `--- PASS: TestMarksVMail5 (146.55s)` (record).
- `--- PASS: TestMarksVMail10 (698.65s)` (record).
Running next: `<S> Mail5b; <S> Mail9` (record) and case (5)'s four controls inside the same job → `rt3-record-5b-9-ctl-5.full.log`.

## Controls of (5a) and (6), inside one job at f34fa726 (Main's in-job form; scaled, go test bounded at 10m)
Full log `/legion/scratch/tmp/legion-remote-test-20261225T141203Z-f34fa726bb47-5aff.log`. Each block shows `git apply`,
`git diff --stat`, the case's lines, then `git apply -R`.
- mm-vmail-presence-alone → `--- FAIL: TestMarksVMail5a (86.35s)`: `marks_vmail5a_live_test.go:70: … fan-out requested the
  retirement of ses_long_absent_stays/… 1.00159563s after [the end]; want it once fan-out's absence bound 30s has passed`.
- mm-vmail-keep-after-end → `--- FAIL: TestMarksVMail5a (86.36s)`: `marks_vmail5a_live_test.go:70: … fan-out requested no
  retirement of ses_long_absent_stays/… by …, fan-out's absence bound 30s and 10s past [the end]`.
- mm-vmail-wake-at-interval → `--- FAIL: TestMarksVMail6 (127.13s)`: `:175: the 99th percentile of the 67 session-mail
  wake times is 45.721189124s, want at most 2s` and `:179: … envoy_marks_copy_unhandled_age_seconds read 15.1 s, past the 15 s`.
- mm-vmail-alert-at-once → the rule tests: `test-rules.sh --part rules` FAILED (`envoy_marks_copy_unhandled_hour: a copy
  unhandled past the hour` and the hour's other groups); but `--- PASS: TestMarksVMail6 (80.83s)`: NOT caught by (6). The
  case reads the rule's threshold from delivery.rules.yaml through `unhandledHour`, which the control sets to 0, yet no
  scraped age read above 0 s while the owners ran. To fix in the case.
- mm-vmail-60s-wait → `--- PASS: TestMarksVMail6 (82.58s)`: NOT caught by (6). Under it every one of the 67 sessions,
  the 7 frozen-but-present ones among them, still had a wake 357 to 369 ms after its message (normal run: about 10 ms).
  The core's `absent` (protocol/route.go) answers true where the session has no presence entry; a lapse may drop that
  entry, but the present sessions should hold one. Not yet explained: to diagnose (which wake the present sessions
  got, and whether fan-out saw their heartbeats).

## Record runs of 5b and 9, and case (5)'s controls, at f34fa726 (one job)
Full log `/legion/scratch/tmp/legion-remote-test-20261225T142005Z-f34fa726bb47-67d8.log`.
- `--- PASS: TestMarksVMail5b (678.60s)` (record). `--- PASS: TestMarksVMail9 (38.11s)` (record; before the end (c)
  answer clause the architect's ruling adds).
- Controls, scaled, in Main's in-job form; each FAILS case (5) at its clause:
  - mm-vmail-end-other-binding → `marks_vmail5_live_test.go:391: the operator's end (b) of binding 2 beside the mark of
    binding 1 is answered {… Ended:… }, want standing at N 1` and `:394: … record reads {… Ended:… }` (19.21s).
  - mm-vmail-c-forwarding-only → `:343: while fan-out runs: within 2m0s the owner's lane holds the end answers [] of
    ses_end_c_lost_running, none to its end (c) at N 1` (132.62s).
  - mm-vmail-c-reject-lost → the same line `:343` (133.63s).
  - mm-vmail-c-from-owner-retirement → `:414: … ses_end_requested_running's record reads {… Ended:… }` and `:416: … has
    the end answers [{… Case:c …}]; want none`, for both control sessions (56.73s).

## mm-vmail-60s-wait re-cut (Main: a control may not pass its case)
Diagnosis: the patch held only the copy wake. protocol/markwakes.go's `markWakes` stores a re-wake at the next tick for
a marked session with a copy waiting and no wake yet in the re-wake interval, so under the old patch every session,
the frozen-but-present ones too, was woken at that tick (0.36 s), which is not the fault V17 names ("keep the
60-second wait"). Re-cut: the 60-second wait now holds the tick's re-wake too (a second hunk in `markWakes`: a
re-wake of a session whose presence is under WakeAfter old waits). Its header names TestMarksVMail6 as well. Applies on
the shared tree and on 31bcd028.
Proven against its lowest test in the pod (my worktree at 6f1a02bb, the patch applied, `git diff --stat`: protocol/markwakes.go
`| 8 ++++++++`; `podgo.sh go -C packages/envoy test -tags natslive -parallel 1 -count=1 -run '^TestTheWakeIsStoredOnTheCopysStore$' ./internal/fanout/scan/`;
then `git apply -R`): `--- FAIL: TestTheWakeIsStoredOnTheCopysStore (67.60s)`,
`marks_wakes_live_test.go:289: gave up after 10s waiting for the copy wake of ses_cr50_0; last read: []` and `:335: gave up
after 15s waiting for a wake of each of the 67 sessions with session mail`.

## Commit 05403067 (on my commit 6f1a02bb = MmVmailD's E + my cases): (9) with MmRules20's end answer, (6) re-cut
05403067b8f9cd4f16971113d9e49fadf20b7035 = 6f1a02bb + the shared tree's `marks/reconcile.go` and `reconcile_test.go`
(MmRules20's forward-write end answer, not yet reported finished by MmRules20) + the shared tree's `scan/marks_restore.go`
with its fan-out identity read put back to the snapshot's decoder (`native.DecodeIdentityRecord`; the shared tree's
`DecodeFanoutIdentityRecord` is not in the snapshot) + `marks_vmail6_live_test.go` (scrapes the age series for half the
checks' alert hour while the owners run) + `controls/mm-vmail-60s-wait.patch` (re-cut) and
`controls/mm-vmail-forward-end-unanswered.patch` (MmRules20's). Vet natslive of markcheck and scan in the worktree: rc 0.
Pushed to `refs/heads/scratch/INFRA-9512-mmvmaile`. Job (one `--sh`): `<S> Mail9 scaled; <S> Mail9; <S> Mail6 scaled;`
then in-job controls (patch, `git diff --stat`, the case's lines, `git apply -R`): forward-end-unanswered on Mail9
(12m), 60s-wait on Mail6 (10m). Log `/legion/scratch/tmp/vmailE.pqc5/rt5-9-6-ctl.full.log` (its last lines name the full log).
Also running: `rt4-E-7-ctl.full.log` at 6f1a02bb: `Mail7 scaled`, then hide-gap, c-no-context, c-gen0-ignored,
lapse-while-stopped on Mail7 (12m each).

## Case (8): scope, read from Verification v17 (not yet written)
Nine sessions: (1) stopped owner, move back ending with retire, a loss-mark repeat with no re-registration, a message
after the move back reaching the session through the listener, the owner started, both new marks refused not_owner;
(2) an ended-(a) kept record moved back, then marked again; (3) a mark whose record write is held across retire's hook;
(4) a deposed create at the batch bound racing the new owner's hook; (5) as (4) with part (2)'s RegisterRetireEnd call
held and the owner's retry, run twice (takeover, restart); (6) as (5) on a kept ended record (a deposed retake);
(7) a crash after the end (m) write and before its answer, retire again; (8) a deposed create held past the bound with the
owner stopped, run twice (plain, a restart of the new owner after its write-back); (9) the new owner's reconcile held
before and after its markcopy.* listing. Left out (V17): the move tool's order around retire (INFRA-7053); the owner's
start rule (INFRA-9380 v61); the owner's resume on the end (m) answer is checked on the stand-in (INFRA-9380).
Rig pieces it reuses: `fanouttest.Rig.MoveTool`/`Retire`, `HookedFanoutOptions` (its `Marks.TestHooks` pointer takes
`WrapRetireEnd` from the case's own file), `CopyHooks.Writes` (`HoldRecordWrite`), `Rig.TakeOver`, `Fanout.Crash`,
`vcopyDeposedCreate`-style batch-bound filling, `vcopyRetireAtRequest`, `StartListener` (shared tree, not in any snapshot yet).
Main (14:5xZ): no snapshot with listener.go and MmRules20's fix yet; he sends one to every worker once it compiles.

## Where to resume (MmVmailE)
1. Read `rt5-9-6-ctl.full.log` and `rt4-E-7-ctl.full.log` (above). (9) must PASS scaled and record with the end (c)
   answer; forward-end-unanswered must FAIL (9) at its last requireEnded ("the end (c) the full bucket refused, which the
   reconcile's forward write landed after the raise"); (6) must PASS, and 60s-wait must FAIL (6). (7) must PASS scaled;
   each of its four controls must FAIL it. A run that died with my session: start it again by the same command.
2. Still to run: kept-context-not-target on Mail5b (scaled, in-job); alert-at-once on the promtool rule tests
   (`packages/envoy/alerts/test-rules.sh --part rules` in a `--sh` job) and then on Mail6; the controls of (9) and (10)
   my rows name (the table above lists their lowest-test failures); record runs of (7) and (10) at the newest commit.
3. Case (8): write `marks_vmail8_live_test.go` on the snapshot Main sends (it needs listener.go). A first draft that
   used unchecked names is at `/legion/scratch/tmp/vmailE.pqc5/marks_vmail8_draft.go.txt` (outside the tree; it does not
   compile; do not copy it in as is). Write it under `//go:build natslive && mmvmail8draft` until a vet with that tag
   passes, so a half-written file never breaks the package for other workers; then make the tag `natslive`.
   The plan, checked against the source (one top-level test, a fresh `StartRig` per `t.Run`, as TestMarksVCopy11 does):
   - Sessions 1 to 3, one rig: `HookedFanoutOptions("fanout-a", CopyHooks{Writes: hooks})`, then set
     `opts.Marks.TestHooks.WrapRetireEnd` (type `service.RetireEndFunc func(ctx, sid) (bool, error)`) to signal the
     third session's call. Move back = `r.Rig.MoveTool(t, 0).Retire(ctx, sid, run)` on a goroutine, plus
     `vcopyRetireAtRequest(t, r, c)` for each context (it stands in for catch-up); the case's result type needs its own
     name, since vcopy declares a local `retired`. Loss-mark repeat: `lossMarked` (marks_vmail5). Stored heads at
     the leader: read `native.ContextHeadKey(sid, ctx)` in the context-records bucket that `HeadContext.Write` writes
     (find its bucket name in fanouttest/heads.go before use). Listener (Main's ruling): after the move back, register
     the session at `l.URL+"/v1/interests/subscribe"` with bearer `listenerAPIToken` and
     `listenerwire.SubscribeRequest{SessionID, SelfSubscribed: true, Topics: []string{}, Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: …}}`
     (cmd/listener/current_registration_test.go's form); the message counts as reaching the session once the
     consumer `bus.SessionConsumerName(sid)` (`"s-"+sid`, answers (name, ok)) on ENVOY_NOTIFICATIONS yields it, with
     no copy in the retired contexts' mailboxes (`r.Items`). Then `fanouttest.NewOwner`, its agent awake, and new
     marks of session 1 and of the ended-(a) session refused not_owner. Third session: `hooks.HoldRecordWrite`
     after `r.RetirementRequests(t, sid)` is non-empty and before the requests are answered; release once the
     wrapped hook's signal came; require ended m and its answer stored before done.
   - Sessions 4, 5, 6, 8, 9: `vcopyDeposedCreate(t, r, sid, n, true, before)` (checkpoint past P at the batch
     bound, create withheld on the wire), `d.takeOver(t, opts)`, `newVcopySignal`/`newVcopyHold`,
     `d.landCreate`/`d.requireRefused`. 4: the wrap releases `d.create` when called for sid. 5 (takeover, and a
     restart: `d.a.conn.Close()` then `StartFanout(t, 0, …"fanout-a")`): the wrap holds the call; once the retry
     `r.Mark(t, sid, 1, 1)` is answered not_owner, release; then `d.requireRefused`. 6: as 5 with `before` =
     `markApplied` + `r.Owner.End(… MarkEndCaseA, 1, 1)` + `awaitRecord(… endedBy(MarkEndCaseA, 1))`, n 2. 8:
     `r.Owner.Stop()` before the takeover; a run with `b.Stop`/`StartFanout`/`AwaitRuns` after the write-back; release
     the create after done. 9: `BeforeMarkcopyListing` or `BeforeReconcileSession` held (vcopy (11)'s held-reconcile
     rows), wait for the wrap's signal, `d.landCreate`, then release the reconcile; the record must be the deposed
     create's, ended m. 7: the owner suspends (agent frozen), crash after the end (m) record write and before the
     answer (see `TestRetireStoresTheAnswerAgainAfterACrash`, scan/marks_moveback_live_test.go:324, for the seam),
     then a new fan-out on member 1; the move tool's loop sends retire again; done only once the answer is stored,
     and the running owner's agent is awake.
   - Then its controls (the row above; most patches exist under controls/), each in Main's in-job form.
4. Remote runs in flight at my stop (they die with my session; start each again by its command): `rt5-9-6-ctl` at
   05403067 (command above) and `rt4-E-7-ctl` at 6f1a02bb (`--ref 6f1a02bb6abb09d2dd2410963b4283325ddccb79`, `<S> Mail7
   scaled`, then in-job controls hide-gap, c-no-context, c-gen0-ignored, lapse-while-stopped on Mail7, 12m each).


## Rig batch for the turn-on cases and MmVmailE (shared tree)
- `StartFanout(t, member, opts, prepare ...func(*testnats.Proxy))`: each prepare runs on the replica's proxy before
  KeepPinned and service.Run (MmVmailE's case (10), told).
- (a) the listener: MmVmailE writes `markcheck/listener.go` as `func (r *Rig) StartListener(t *testing.T, member int, o ListenerOptions) *Listener`
  with `(*Listener).MetricsURL() string` and `(*Listener).Restart(t)`, `ListenerOptions{NoConsumerGrant bool}`: one helper
  for case (8), MmVowner's (12) and the turn-on cases (agreed with MmVmailE; MmVowner agreed MmVmailE writes it). Not in yet.
- (b) `markcheck/turnon.go`: `(*Rig).StartRoleServices(t, n) []*fanouttest.RoleService` (members 0..n-1) and
  `OlderRoleService() http.Handler` (a registry with RolesLegacyPathRoles and without RolesMarksReaderReady).
- (c) `fanouttest.Options.FanoutMaxBytes` (envoy_fanout's state row in `declared`; MmVowner said it is not editing
  fanouttest.go) and `markcheck.RigOptions.FanoutMaxBytes`, passed through StartRig.
- (d) `turnOnLimits(p turnon.Population, owners uint64, partitions uint32) (marks, ends, fanout int64)`: each need
  (topology.SessionMarksNeedBytes, SessionEndsNeedBytes, FanoutMarkTermsBytes) × 10 / 7, rounded up.

# MmVmailD (continued)

## The fix (MmVmailC agreed I apply it in catchup.go; shared tree, and scratch commit adc8cf7c)
`markcheck/catchup.go`: `StartCatchup` puts fan-out's readiness entry (`putFanoutReadiness`: envoy_fanout `readiness`
as the operator, a health body naming each rig partition's owner active, Service fanout), sets
`ENVOY_CATCHUP_DISPATCH_HEALTH_URL` to `catchuptest.DispatchStepOn(t).URL`, and after /readyz 200 waits for catch-up's log
`"msg":"catch-up serves its endpoints"` (cmdtest WaitForOutput: a start that never serves now gives up with catch-up's
whole log as the last read). Imports catchuptest and `fanoutready "…/internal/fanout/readiness"` (Gazelle: markcheck has
no BUILD target; catchupmain's is unchanged).
Scratch commit adc8cf7c5cdafc48f0103cc720dd123b599ecbe6 = e4c1642c + that catchup.go + a scratch-only test file
`scratch_catchup_live_test.go` (never in the shared tree): `TestMarksVScratchCatchupUnstarted` starts catch-up with the old
environment and requires both start-check warnings in its log and "no responders" for a catchup request (the red proof
of the cause); `TestMarksVScratchCatchup` starts it through StartCatchup and reads a registered context (green).
vet (`go vet -tags natslive -p 1 ./internal/fanout/markcheck/...` in the worktree, through podgo.sh) rc=0; gofmt -l empty.
Pushed to `refs/heads/scratch/INFRA-9512-mmvmaild`.

## Case (4) scaled at e4c1642c: PASS
`"$LEGION_REMOTE_TEST" --ref e4c1642c9f00b239a822a2a14c981b384ad4a741 --class build-nosandbox-spot --mem 8Gi --sh 'packages/envoy/internal/fanout/markcheck/remote-case.sh Mail4 scaled'`
→ `--- PASS: TestMarksVMail4 (25.25s)`, `ok … 25.275s`, exit 0 (test command 151 s with the build, peak 1.56 GiB). The case
fails with an Errorf where the deposed pull did not take the operator's end, so that pull took it. Log:
`/legion/scratch/tmp/vmailD.Wpox/rt-4-scaled.full.log`.

## Control mm-vmail-keep-position (written; shared tree)
`controls/mm-vmail-keep-position.patch`: store/readers.go `PositionReader.take` puts each position it takes again,
unchanged, 30 s later (each put is taken again, so the key's newest write never ages out); a control-only crossing of
`$KV.envoy_session_positions.>` into fan-out's account in nativeaccounts' fanoutCrossings (FanoutGrant follows the
crossings). Its lowest test is TestMarksVMail3 itself (the row). `go build ./internal/fanout/store/ ./internal/nativeaccounts/`
with it applied: rc=0. `git apply --check` on the shared tree: applies.

## How the remote runs go now (Main's limits: ≤2 launches in flight, chain runs in one --sh job)
One `--sh` job per commit runs a script (`/legion/scratch/tmp/vmailD.Wpox/job<N>.sh`, launched by `launch.sh <sha> <script>
<log>`) that chains the cases and applies each control in the job (`git apply` / run / `git apply -R`), printing
`=== RESULT <name> rc=<n>`. Departure in form from "a control commit": the same tree as a commit with the patch applied, with
one launch instead of one per control. Case (4)'s control runs use `go test -tags natslive[,markcheck_scaled] -timeout 10m
-run '^TestMarksVMail4$'` (remote-case.sh's command with a 10 m bound instead of 90 m/30 m, so a control that stalls a wait
does not hold the job for 90 minutes).
Job 1 at adc8cf7c (running): scratch red/green; Mail3 scaled; Mail4 record; Mail4 under lose-at-takeover (record),
replay-ends-new (record), reset-takeover-only (record and scaled); then Mail3 record if Mail3 scaled passed.
Log `rt-job1.full.log`.

## Case (1) at f7959183 (snapshot e4c1642c, reading (B) in): PASS; the two rebuilt controls FAIL it at their clauses
- `Mail1 scaled` at f79591834b33b9ed6f0b7b28f35238bdb140017b → `--- PASS: TestMarksVMail1 (132.70s)`.
- `Mail1` (record) at f7959183 → `--- PASS: TestMarksVMail1 (516.56s)`.
- mm-vmail-answer-before-handled at 5eb1cacb086aea2a92249657ce7e0cd6e9480bd1 (record) → exit 1:
  `marks_vmail1_live_test.go:168: the applied answer at 36 to ses_project's mark at 31 names 9 as fe7edcd5…'s last copy below the mark, want 17`
  (and the same for the other context and for ses_no_project).
- mm-vmail-retire-absent at d42810b72152904fa4a936327cc1a73fe7cfa39e (record) → exit 1, `--- FAIL: TestMarksVMail1 (516.45s)`:
  `marks_vmail1_live_test.go:202: fan-out requested the retirement of ses_project's contexts [{SessionID:ses_project ContextID:838f0c87… Term:1 Revision:14} {… fe7edcd5… Revision:11}] while its mark stood, without presence past the absence bound; want them kept`
  (and the same for ses_no_project).
- Logs: `/legion/scratch/tmp/vmailC.heG5/rt-1k-{base-scaled,base-record,ctl-answer-before-handled-2,ctl-retire-absent-2}.full.log`.
- mm-vmail-alert-on-unread-wake's rerun at f5ef8d3a got no result: the tool lost the Job's worker on the manager and my job's
  hour ran out. It will run again on the new base (f7959183 + the control).
So case (1)'s controls now stand: position-ahead :130, wake-once :178, no-hour-alert :71 (earlier runs, the older base),
answer-before-handled :168, retire-absent :202 (on f7959183); alert-on-unread-wake still to prove.

## Scratch commits on snapshot bede3ae0 (ref tip 9ece55c96ed47055449d482bcd8ada6b54476e4b, an ours-merge keeping the older chains reachable)
- 111806f4cd7cec0aebcfb332981b985fe9ed11c6 = bede3ae0 + rig.go (StartFanout prepare, FanoutMaxBytes), turnon.go, fanouttest.go
  (Options.FanoutMaxBytes). The snapshot already held case (1) and remote-case.sh as in the shared tree.
- bc11698b9e3232823ca11728b030c08eeed83bc3 = 111806f4 + mm-vmail-alert-on-unread-wake applied.
Runs started (two, background): `Mail1` at bc11698b (must FAIL at the never-resumes alert wait), `Mail1 scaled` at 111806f4.

## Commit D and job 2
- Snapshot bede3ae0 does not vet (`marks_vcopy_live_test.go:2227:31: undefined: logtest`, a sibling's file), so my next
  commit is on adc8cf7c (Main agreed). e4c1642c's scan/marks_restore.go puts the fence in reconcileAll (no control in it).
- Case (3) change (shared tree and D): after the expiry and kept clauses, `if t.Failed() { t.FailNow() }`, and the copy
  stored before the owner starts is awaited by its arrival, then the mailbox must hold it alone (Fatalf otherwise), so
  ttl-other, keep-position and retire-absent fail at once instead of waiting to the binary's deadline.
- D = 335631e0aae6a3fc5e1cd299916915f5aaceeb7b = adc8cf7c + that case (3) change + controls/mm-vmail-keep-position.patch,
  the scratch test file removed. vet (natslive) rc=0, gofmt empty. Pushed to `scratch/INFRA-9512-mmvmaild`.
- Job 2 at D (`job2.sh`, log `rt-job2.full.log`), two lanes in one job (lane B in a second tree of the same commit):
  A: Mail3 scaled, Mail3 record, hide-gap record, ttl-other record; B: hide-gap scaled, keep-position scaled,
  keep-position record, retire-absent record.
- The two runs on bede3ae0 (111806f4, bc11698b) were stopped before any result: that snapshot carried a control in
  scan/marks_restore.go (Main). Snapshot 31bcd028 holds my rig batch and case (1) as in the shared tree; on it:
  `Mail1 scaled` at 31bcd028e4bdec7a3e73d8e57e085cdb6382bac8, and mm-vmail-alert-on-unread-wake at a commit on 31bcd028 (see
  push11), each a background run.

## The fix proven (job 1 at adc8cf7c, live log `/legion/scratch/tmp/legion-remote-test-20261225T115312Z-adc8cf7c5cda-31bc.log`)
- Red, `TestMarksVScratchCatchupUnstarted` (catch-up with the old environment) → `--- PASS (7.40s)`: catch-up logged
  `"msg":"catch-up waits at its start: Dispatch does not report the native removal step on","fact":"dispatch_step","reason":"ENVOY_CATCHUP_DISPATCH_HEALTH_URL is unset"`
  and `"msg":"catch-up waits at its start: fan-out does not own its partitions","fact":"fanout_ownership","reason":"the read of fan-out's readiness entry $KV.envoy_fanout.readiness answered status 404: Message Not Found"`,
  and the catchup request answered `nats: no responders available for request`: case (3)'s failure, reproduced.
- Green, `TestMarksVScratchCatchup` (StartCatchup with the fix) → `--- PASS (5.01s)`: catch-up served and answered
  ses_kept's read from 0 with the registration marker's frame and its result. Told MmVmailC.
- Rig: MmVmailD's catch-up start fix is in catchup.go (approved by me): StartCatchup puts fan-out's readiness entry and sets
  the Dispatch health step, and waits for "catch-up serves its endpoints". Proven by MmVmailD at adc8cf7c (red: catch-up waits
  at its start, "no responders"; green: a registered context's read from 0 answered). Its details: "MmVmailD (continued)".
- remote-case.sh: `listener_cases` now also holds Production1 and Production2 (MmVproduction's two cases each start two
  listeners). Shared tree; `bash -n` passes.
- `Mail1 scaled` at 31bcd028e4bdec7a3e73d8e57e085cdb6382bac8 (snapshot with the rig batch) → `--- PASS: TestMarksVMail1 (132.56s)`,
  exit 0. Log: `rt-1c-base-scaled.full.log`. The rig batch (FanoutMaxBytes 0, StartFanout's prepare) leaves case (1) passing.

## Job 1 results (at adc8cf7c, `launch.sh … job1.sh`, ended exit 0; live log above)
- Mail3 scaled → `--- FAIL: TestMarksVMail3 (524.36s)` at the woken read, every clause before it passed (copies and
  positions aged out at their ages within 10 s, both contexts kept, the started owner's wake, its end (a)):
  `marks_vmail3_live_test.go:180: the woken session's read of d7ffb3a0… from 0 sent the frames [] and answered {MailboxStreamID:673f802b… TailSeq:24 TailAt:… LastFrameSeq:0 Gap:0xebe1246f440 BoundEnded:false}; want its first copy the one stored before its owner started, at 21, told of a retention gap below it`.
  Cause (production, catch-up; written up to Main): fan-out names copy 21's predecessor, an aged-out copy, with its write
  time (store/copy.go tipOf, from its in-memory tip). catch-up's chain check (mailbox_chain.go explainMissing) explains a
  missing predecessor only once that time + retentionTTL − 3S − 60 s has passed, and retentionTTL is
  native.FanoutCopyTTL (72h) unless catch-up's unexported test hook sets it; catchupmain cannot, and no setting carries it.
  So each read is a persisting miss (unavailable); CatchupRead asks again until copy 21 itself ages out, then the read
  answers no frame with the gap in its answer. Main asked INFRA-8632's implementer for a catch-up setting of the copy
  TTL (default FanoutCopyTTL); until then (3)'s woken read and hide-gap wait. Case (3) now logs catch-up's whole output
  when it fails, to show the persisting-miss lines.
- Mail4 record → `--- PASS: TestMarksVMail4 (24.78s)`.
- mm-vmail-replay-ends-new (record, `-timeout 10m`) → FAIL at the clause:
  `marks_vmail4_live_test.go:163: after the second takeover, which read its end at N 1 again: ses_ended_4's record reads {… N:2 … Ended:0xca0a61279e0 …} (present true), want its mark at N 2 standing` / `--- FAIL: TestMarksVMail4 (24.68s)`.
- mm-vmail-lose-at-takeover (record) → `--- PASS (28.77s)`: the case did not catch it. Its clauses read only the stored
  records and answers, which the lost view does not change. Fixed in the case: `stands(f, sid, n, when)` also waits for
  the partition's current owner (Fanout.Owner(p).MarkView) to hold the mark standing at N, after each takeover ("each
  mark … across each takeover … the new mark stands").
- mm-vmail-reset-takeover-only → record `--- PASS (24.75s)` and scaled `--- PASS (25.53s)`: not caught, even scaled.
  The end durables take no acknowledgement (AckNone), so the end the deposed pull took would reach the new owner only at
  its reset or the minute's tail check; the end was answered within the 25 s run, so (inference, to be shown by the
  diagnostic run below) the deposed owner fanout-b, still running with only its renewals withheld, applied and answered
  the end itself. If so the case's premise ("the deposed owner's pending pull takes it, so the new owner must read it
  again at its reset") needs the deposed owner to take the end without applying it.

## Where to resume (MmVmailD, stopped at the request budget, ~12:35Z)
Shared tree (my files): `markcheck/catchup.go` (the start fix, proven), `marks_vmail3_live_test.go` (fail-fast after the
expiry clauses; catch-up's log on failure), `marks_vmail4_live_test.go` (owner's standing view after each takeover; imports
protocol), `controls/mm-vmail-keep-position.patch`. Not yet vetted in the shared tree; vetted in my worktree (see below).
Worktree `/legion/scratch/tmp/vmailD.Wpox/tree`: at D 335631e0 with the shared vmail3/vmail4 copied in (uncommitted) and the
scratch-only `markcheck/diag-vmail4.patch` (untracked; a t.Logf of both owners' views of ses_operated and the end answers).
A vet of markcheck with the diag applied was running (bg job; check `go vet -tags natslive ./internal/fanout/markcheck/...`
there, then `git apply -R …/diag-vmail4.patch` if still applied). Ref `scratch/INFRA-9512-mmvmaild` tip 335631e0 (or E if my
last push landed: check `git ls-remote origin refs/heads/scratch/INFRA-9512-mmvmaild`).
Remote job 2 at D (`rt-job2.full.log`, live log `/legion/scratch/tmp/legion-remote-test-20261225T120748Z-335631e0aae6-75a1.log`)
was running and dies with my session; read whatever it printed, then start the rest again:
1. Commit E = D + the shared vmail3/vmail4 + diag-vmail4.patch (vet once), push, run `job3.sh` at E
   (`launch.sh <E> job3.sh rt-job3.full.log`, async, timeout 0): Mail4 scaled and record; lose-at-takeover,
   replay-ends-new, reset-takeover-only (record, 10 m bound; reset-takeover-only also scaled, and with the diag); the diag
   alone; Mail3 scaled in lane B (its failure now prints catch-up's log: look for "names … which a re-read reaching it
   lacks, and the server's time … is not past …", the persisting miss, to confirm the TTL cause).
2. Case (4), reset-takeover-only: if the diag shows fanout-b's view of ses_operated Ended (the deposed owner applied and
   answered the end), the case cannot catch that control as written; also its record bound (pull expiry 1 s + ReWake
   3 min) passes the one-minute tail check by design, so at best the scaled run (45 s) catches it. Decision for Main:
   keep the deposed owner from applying (e.g. withhold its envoy_session_marks writes and lane answers at its proxy after
   the second takeover) and accept a scaled-only failure, or record the control as caught by its lowest test alone.
3. Case (3): the woken read and hide-gap wait for catch-up's copy-TTL setting (Main asked INFRA-8632's implementer).
   Once it lands, StartCatchup sets it to r.Settings.CopyTTL (MmVmailC's catchup.go; MmVmailC agreed I edit
   StartCatchup), then Mail3 scaled and record, and hide-gap (scaled, then record). The other controls run at D in job 2:
   keep-position (scaled, record), retire-absent (record), ttl-other (record); each must fail before the read, at
   requireAgedOut (copies/position) or the kept check. If job 2 did not finish them, run them again (job2.sh's lanes).
4. Record each result here with its command, sha, duration and failing line.

## Job 2 partial results (at D 335631e0, read ~12:37Z; the job dies with my session)
- Lane A Mail3 scaled → `--- FAIL: TestMarksVMail3 (526.89s)`, `marks_vmail3_live_test.go:188: … sent the frames [] and answered {… TailSeq:24 … LastFrameSeq:0 Gap:0x4870a52ab40 …}` (the TTL cause above).
- Lane B hide-gap scaled → `--- FAIL: TestMarksVMail3 (525.88s)`, the same line with `Gap:<nil>`: the control removes the
  answer's gap, but the read fails without it too, so this proves nothing until catch-up's TTL setting lands.
- keep-position scaled had just started. Lane A's Mail3 record, hide-gap record, ttl-other record and lane B's
  keep-position scaled/record and retire-absent record: not read; run them again.

## catch-up's copy-TTL setting, prepared (Main's form from INFRA-8632; shared tree catchup.go, not yet vetted or run)
StartCatchup now builds catchupmain with `-tags natslive` and passes `ENVOY_CATCHUP_TEST_COPY_TTL` = Settings.CopyTTL
(local const `catchupCopyTTLSetting`; switch to catch-up's exported name if #9133 gives one) and `ENVOY_CATCHUP_READ_BOUND`
= CopyTTL/20. catch-up ignores a name it does not list (ReadSettings), so this is inert until #9133's push lands. If that
push reads the setting in cmd/catchup's main rather than in ReadSettings (`catchup.SetCopyTTL(cfg, ttl)`), catchupmain
(MmVmailC's) needs the same call. gofmt clean; vet not run on the shared tree after this edit.

## Where to resume (MmVmailD)
The list in "Where to resume (MmVmailD, stopped at the request budget, ~12:35Z)" above holds, with these additions:
- Before committing E, copy the shared tree's newer catchup.go (the copy-TTL and read-bound env, natslive build tag) into the
  worktree too, and vet markcheck once there. If the vet job left diag-vmail4.patch applied in the worktree, reverse it
  (`git apply -R packages/envoy/internal/fanout/markcheck/diag-vmail4.patch`) before committing.
- Job 2's unread runs (Mail3 record, keep-position scaled and record, ttl-other record, retire-absent record) go in job 3's
  lane B at E, after Mail3 scaled.
- Done so far: catch-up's start cause found and fixed (proven red/green); case (4) passes scaled (25.25 s at e4c1642c) and
  record (24.78 s at adc8cf7c); replay-ends-new fails case (4) at its line; keep-position written. Not done: case (3) pass
  (blocked on #9133's catch-up copy-TTL setting), its controls' case runs, case (4) with the view check and its
  lose-at-takeover and reset-takeover-only runs.
- Correction (INFRA-8632's implementer, through Main): `ENVOY_CATCHUP_READ_BOUND` is now a fixed 30 s in scaled and record
  runs (`catchupReadBound` in catchup.go), not CopyTTL/20: catch-up stops sending frames about 5 s before D ends. The
  retention rule then holds while a session's reads come closer together than TTL − D (about 2m15s scaled, 10m30s record).
  Shared tree only; gofmt clean; not vetted or run. Their commit id comes from Main when it lands.
- rig.go (by VCopyA, per Main): FanoutOptions sets `EndedStreamAge: r.Settings.NotificationsAge` in service.MarksOptions (a new
  field VCopyA added in service/marks.go), so a record ended (c)/(m) goes a stream's age after its end on the rig.
- Vet finished: in the worktree (D 335631e0 + the shared vmail3/vmail4 with diag-vmail4.patch applied),
  `go vet -tags natslive -p 1 ./internal/fanout/markcheck/...` rc=0, gofmt empty; the diag was then reversed and the
  worktree's vmail4 matches the shared tree's. The worktree's catchup.go is still adc8cf7c's (no copy-TTL, read-bound or
  natslive-tag change): copy the shared one in and vet once more before committing E.
- Main's decision on reset-takeover-only (item 2): make the case catch it. Done in the shared tree's case (4): after the
  second takeover, with fanout-b's liveness withheld, its proxy also drops its publishes on `$KV.envoy_session_marks.` and
  on the owner's lane (`DropPublishes`), so its pending pull takes the end but cannot apply or answer it; the end takes
  effect only once fanout-a's end reader reads it again. The doc comment says so. gofmt clean; not vetted or run.
  Expected: the control fails the scaled run (answer about a minute after the takeover, past 1 s + 45 s); the record
  run's bound (1 s + 3 min) passes the one-minute tail check by design, so record its PASS beside the scaled FAIL, with
  that reason. Run both, and the clean case scaled and record, in job 3 (the diag patch's context lines moved by 5; drop
  the diag runs or regenerate the patch).
- mm-vmail-alert-on-unread-wake at 56ae677268e82dd479987ce0fb2935ba2af344d3 (31bcd028 + the patch): a record run was stopped
  at about 40 min, since under the control the case's last wait runs to the 90 m bound and my job's hour would have ended it
  first. Restarted with no job deadline: record (`Mail1`) and scaled (`Mail1 scaled`, its 30 m bound gives the FAIL sooner).
  Each must FAIL at "the alert to fire for the owner that reads every wake and never resumes".

## Where to resume (MmVmailC)
1. Read the two alert-on-unread-wake runs at 56ae6772 (logs `rt-1d-ctl-alert-{record,scaled}.full.log`). If either PASSes,
   the control (two re-wake intervals of an unread lane) does not stop the series for the running owners: check the
   lanes' consumer info then. With that, every case (1) control has its run.
2. Rig requests as they come. Waiting on MmVmailE's listener.go (StartListener with MetricsURL and Restart), which the
   turn-on cases, case (8) and MmVowner's (12) use.

## INFRA-8632's copy-TTL setting on our branch (Main's request; commit 1f3066af60a043a4a38b3e0b5105248e271301ed)
Shared tree, under packages/envoy:
- As is (`git apply` of the commit's own hunk, no index): `internal/catchup/mailbox_chain.go` (explainMissing: `3*s.retentionSkew - s.retentionStepBack`),
  `internal/catchup/reader.go` (retentionDue: `2*s.retentionSkew`).
- By hand, each text exactly as in the commit (its hunk's context differs on our base, so `git apply --check` refused it;
  I did not use `git apply -3`, which would write the git index of the jj workspace):
  - `internal/catchup/hooks.go`: the field `retentionMarginsScaled bool` and its two comment lines, after `retentionTTL`.
  - `internal/catchup/hooks_natslive.go`: `SetCopyTTL` with its doc comment, placed after SetSlotClock (our base has no
    SetCollectionAges, after which the commit puts it).
  - `internal/catchup/service.go`: the struct fields `retentionSkew, retentionStepBack time.Duration` with their comment
    after `retentionTTL`; the `retentionTTL := cfg.hooks.retentionTTL … }` block replaced by the commit's block
    (copyTTL, cmp.Or, the scaled margins); `retentionSkew:` and `retentionStepBack:` in the literal after `retentionTTL:`.
- Left out: `copy_ttl_live_test.go` (and its BUILD.bazel line): it needs `replicaConfig.configure`, which our base's
  rig_live_test.go lacks. `cmd/catchup` gets nothing (no test-settings hook on our base).
- markcheck: `catchupmain/main.go` builds its catchup.Config, applies `testSettings` (nil without the tag), then
  catchup.New; `catchupmain/copy_ttl_natslive.go` (natslive) sets it to read `ENVOY_CATCHUP_TEST_COPY_TTL`, a Go duration in
  (0, native.FanoutCopyTTL], refused otherwise (exit 2), and call `catchup.SetCopyTTL`. Gazelle: catchupmain gains a
  natslive source file. `StartCatchup` builds it with `-tags natslive` and passes the TTL = Settings.CopyTTL and
  `ENVOY_CATCHUP_READ_BOUND` = 30 s.
- gofmt clean on every file above. Vet and the named catch-up tests were running at my stop (see below).

## Control mm-vmail-keep-position fails case (3), scaled (job 2 lane B, at D 335631e0, the patch applied in the job)
`--- FAIL: TestMarksVMail3 (362.05s)`, at the clause:
`marks_vmail3_live_test.go:140: ses_kept/d7ffb3a0…'s position, stored at 2026-12-25T12:27:19.369781881Z, is still held past its age 2m45s`
(and the same for the second context). Its record run had just started in the same lane (live log
`/legion/scratch/tmp/legion-remote-test-20261225T120748Z-335631e0aae6-75a1.log`).

## Where to resume (MmVmailD)
1. Vet (queued in podgo's one slot at my stop, dies with my session): `go vet -tags natslive ./internal/catchup/`,
   `go vet -tags natslive ./internal/fanout/markcheck/catchupmain/` and the same without the tag, then
   `go vet -tags natslive ./internal/fanout/markcheck/...`. Then the catch-up tests the change touches, by name, one at a
   time: `TestAMissingSessionPredecessorPastItsExpiryIsTold`, `TestAZeroTimePredecessorIsToldAtOnce` (mailbox_chain) and
   the retention_live_test.go test that sets RetentionTTL.
2. Worktree `/legion/scratch/tmp/vmailD.Wpox/tree` (at D 335631e0, the shared vmail3/vmail4 copied in, uncommitted): copy in
   the shared tree's catchup.go, catchupmain/ (main.go, copy_ttl_natslive.go), internal/catchup's hooks.go,
   hooks_natslive.go, service.go, reader.go, mailbox_chain.go, vet once, commit E, push to
   `scratch/INFRA-9512-mmvmaild`.
3. One job at E (`launch.sh <E> <script> <log>`, two lanes), dropping the diag runs (diag-vmail4.patch no longer applies):
   lane A: Mail3 scaled, Mail3 record, hide-gap scaled then record, ttl-other record, retire-absent record;
   lane B: Mail4 scaled and record, lose-at-takeover, replay-ends-new (record, 10 m bound), reset-takeover-only scaled
   (must FAIL at the late answer) and record (expected PASS: its bound 1 s + 3 min passes the one-minute tail check),
   keep-position record. Then case (7)'s catch-up part (MmVmailE's case) once MmVmailE has it.
4. Job 2 at D, read at my stop: Mail3 scaled and hide-gap scaled FAIL at the read (the TTL cause, before this change),
   keep-position scaled FAIL at its clause (above); its other runs had not finished and die with my session.
- rig.go (by MmVmailE, per Main's ruling for case (7)): StartRig's Stores options set `ControlAge: settings.NotificationsAge * 2 / 3`
  (production's ENVOY_CONTROL 48 h under ENVOY_NOTIFICATIONS' 72 h); without it a stop of twice the notifications age left
  ENVOY_CONTROL's pass copy behind and fan-out refused every start as stream damage.

## Vet of the copy-TTL change (shared tree, through podgo)
`go vet -tags natslive -p 1 ./internal/catchup/` rc=0; `go vet -tags natslive -p 1 ./internal/fanout/markcheck/catchupmain/`
rc=0; the same without the tag rc=0. Next: `TestAMissingSessionPredecessorPastItsExpiryIsTold` and
`TestTheRetentionWatermarkDecidesEachCase` by name (running at my stop).
- The named tests in the pod (`go test -tags natslive -p 1 -parallel 1 -count=1 -run '^(TestAMissingSessionPredecessorPastItsExpiryIsTold|TestTheRetentionWatermarkDecidesEachCase)$' ./internal/catchup/`)
  → `FAIL … 7.411s`: `retention_live_test.go:190: testnats: a cluster whose stores are in memory needs room at /dev/shm: /dev/shm has 67108864 bytes free, less than the 117440512 the stores need`.
  catch-up's cluster tests cannot run in this pod (64 MiB /dev/shm); run them on the remote route with `--sh 'cd packages/envoy && go test -tags natslive -p 1 -parallel 1 -count=1 -v -run "^(TestAMissingSessionPredecessorPastItsExpiryIsTold|TestTheRetentionWatermarkDecidesEachCase|TestAZeroTimePredecessorIsToldAtOnce)$" ./internal/catchup/'`
  at commit E, in the same job as the cases.
- mm-vmail-alert-on-unread-wake, scaled at 56ae677268e82dd479987ce0fb2935ba2af344d3 → exit 1, at its clause:
  `marks_vmail1_live_test.go:257: testwait: TestMarksVMail1: gave up waiting for the alert to fire for the owner that reads every wake and never resumes 30s before the test binary's deadline; last read: 0`
  `--- FAIL: TestMarksVMail1 (1771.33s)`. Log: `rt-1d-ctl-alert-scaled.full.log`. The record run at the same commit is still running.
So every case (1) control now fails case (1) at its clause: position-ahead :130, wake-once :178, no-hour-alert :71,
answer-before-handled :168, retire-absent :202, alert-on-unread-wake :257 (scaled; record pending).

## Job 2 complete (at D 335631e0aae6a3fc5e1cd299916915f5aaceeb7b, each control applied in the job; live log `/legion/scratch/tmp/legion-remote-test-20261225T120748Z-335631e0aae6-75a1.log`)
Line numbers are D's file (the catch-up log dump came later). Every run before the copy-TTL change, so the woken read
(:188) fails in each run that reaches it, for the 72-hour cause.
- Mail3 scaled → FAIL :188 (526.89s); Mail3 record → FAIL :188 (2077.17s). Every clause before the read passed at the
  record settings too (copies and position aged out at 11m0s within 10 s, contexts kept, wake, end (a)).
- mm-vmail-ttl-other (record) → FAIL at its clause, `marks_vmail3_live_test.go:136: ses_kept/25d669af…'s copy of the source at 21, stored at 2026-12-25T13:36:42.149Z, is still held past its age 11m0s` (and each other copy), `--- FAIL (1416.86s)`.
- mm-vmail-keep-position: scaled → FAIL `:140 … position, stored at 2026-12-25T12:27:19.37Z, is still held past its age 2m45s` (362.05s);
  record → FAIL `:140 … position, stored at 2026-12-25T12:33:22.60Z, is still held past its age 11m0s` (1416.93s).
- mm-vmail-retire-absent (record) → FAIL at its clause, `marks_vmail3_live_test.go:144: ses_kept's context d7ffb3a0…, without presence past twice fan-out's absence bound while marked, has the value {Status:retired …}` (1417.56s): with catch-up serving, fan-out's absence retirement request is committed.
- mm-vmail-hide-gap: scaled and record FAIL at :188 (the read), as without the control: not yet a proof; run again at E.
So case (3)'s controls ttl-other, keep-position (scaled and record) and retire-absent each fail it at the expected line.
Left for E: Mail3 scaled and record PASS, hide-gap scaled and record, and the catch-up tests on the remote route.

## Form of the control runs, and the base of the next commit
- Form used for every control's case run (Main's rule): the patch applied inside the job at the pushed head, one job running
  several controls in turn. Jobs 1 and 2 logged `=== APPLIED <patch>`, the case's `--- FAIL:` and `=== REVERSED <patch>`,
  but not `git diff --stat`; `job3.sh` (rewritten) logs `=== git apply <patch>`, `git diff --stat` after it, the case's
  `--- FAIL:` line and `=== git apply -R <patch>` with `git diff --stat` after the reversal. The lowest tests of these
  controls were run by their blocks (cited above), not in the jobs.
- Base of E (Main, after INFRA-9901 round 1 entered the shared tree's history): snapshot 31bcd028e4bdec7a3e73d8e57e085cdb6382bac8,
  not the shared tree, with my files copied in: markcheck's catchup.go, catchupmain/ (main.go, copy_ttl_natslive.go),
  marks_vmail3/4_live_test.go, controls/mm-vmail-keep-position.patch, and internal/catchup's hooks.go, hooks_natslive.go,
  service.go, reader.go, mailbox_chain.go (the copy-TTL change, which touches no INFRA-9901 record). Vet markcheck and
  internal/catchup there (not the shared tree's fan-out packages), push, then run `job3.sh` at E:
  lane A: catch-up's retention tests, Mail3 scaled and record, hide-gap scaled and record;
  lane B: Mail4 scaled and record, lose-at-takeover and replay-ends-new (record), reset-takeover-only (record and scaled).
- mm-vmail-alert-on-unread-wake, record at 56ae677268e82dd479987ce0fb2935ba2af344d3 → exit 1, at its clause:
  `marks_vmail1_live_test.go:257: testwait: TestMarksVMail1: gave up waiting for the alert to fire for the owner that reads every wake and never resumes 30s before the test binary's deadline; last read: 0`
  `--- FAIL: TestMarksVMail1 (5370.70s)`. Log: `rt-1d-ctl-alert-record.full.log`.

## Case (1): done
Scaled PASS (132.70 s at f7959183, 132.56 s at 31bcd028); record PASS (516.56 s at f7959183). Each control FAILS it at its
clause (record runs): position-ahead :130 (062a7d44), wake-once :178 (d9c2c4e0), no-hour-alert :71 (3f765c74),
answer-before-handled :168 (5eb1cacb), retire-absent :202 (d42810b7), alert-on-unread-wake :257 (56ae6772, scaled and record).
Left out, with the issue that proves each (Verification's left-out list): the role message and role claim clauses
(INFRA-8538 with INFRA-7055's mark change); the owner's own freeze rule (INFRA-9380), whose pass clause the case checks on
the owner's stand-in.

## Where to resume (MmVmailC)
Case (1) is done. My remaining role is the rig: answer rig requests as they come (MmVstorageB, MmVowner, MmVrecord,
VCopyA/B/C, MmVproduction, MmVmailD, MmVmailE, MmRecords9901). Waiting on MmVmailE's markcheck/listener.go
(StartListener(t, member, ListenerOptions) *Listener with MetricsURL and Restart). Until Main sends a snapshot that compiles
against INFRA-9901's round 1, remote commits base on 31bcd028 and nobody vets the shared tree's fan-out packages.

## Commit E and job 3
- E = b53f5d002f7a04388caf9dc68e77a78602a37699 = snapshot 31bcd028 + internal/catchup's copy-TTL change (hooks.go,
  hooks_natslive.go, service.go, reader.go, mailbox_chain.go) + markcheck's catchup.go, catchupmain/main.go,
  catchupmain/copy_ttl_natslive.go, marks_vmail3/4_live_test.go (31bcd028 already held my start fix and
  mm-vmail-keep-position.patch). Vet in the worktree through podgo: `go vet -tags natslive -p 1 ./internal/fanout/markcheck/...` rc=0,
  `go vet -tags natslive -p 1 ./internal/catchup/` rc=0, `go vet -p 1 ./internal/fanout/markcheck/catchupmain/` rc=0; gofmt
  lists only a sibling's file (marks_vcopy15b_live_test.go). Pushed to `scratch/INFRA-9512-mmvmaild` (forced over 335631e0,
  my own ref; adc8cf7c and 335631e0 stay as cited above).
- Job 3 at E (`launch.sh b53f5d00 job3.sh rt-job3.full.log`, running): lane A catch-up's retention tests
  (TestAMissingSessionPredecessorPastItsExpiryIsTold, TestTheRetentionWatermarkDecidesEachCase, TestAZeroTimePredecessorIsToldAtOnce),
  Mail3 scaled and record, hide-gap scaled and record; lane B Mail4 scaled and record, lose-at-takeover and
  replay-ends-new (record), reset-takeover-only (record and scaled), each control in Main's logged form.
- Case (7): MmVmailE's TestMarksVMail7 passed scaled at its 87f58e32 (without the copy-TTL change); MmVmailE keeps (7)
  and runs Mail7 scaled and hide-gap against E (told E's sha).

## Case (1): the catch of answer-before-handled made certain (Main's request)
The case now holds partition 0's checkpoint commits through fan-out's proxy (`f.Proxy.Withhold("$KV.envoy_fanout.<CheckpointKey(0)>", "")`,
the form service's resolver test uses) from a checkpoint past the first waiting copies until both owners froze, then drops
the held puts. A commit error is only logged and the commit retried (scan/partition.go's loop), and settled, which gates the
answer, moves without a commit, so every answer is made while both copies below P stand.
Commits on 31bcd028 (the old API, as Main asks while the tree adapts to INFRA-9901's round 1):
- 073f4402e1e5b1ead71e654368410b77ff1789ff = 31bcd028 + the hold in case (1). The shared tree's case (1) holds the same text.
- a4f5a313eff7e10bc1ba37c7878360c4d56db399 = 073f4402 + mm-vmail-answer-before-handled applied.
- Ref tip c173b5a538658e55272572db4da5527944a8f777 (an ours-merge keeping the older chains reachable).
Runs started (two, background, no job deadline): `Mail1 scaled` at 073f4402 (must PASS), `Mail1` at a4f5a313 (must FAIL at :168
or at the freeze).

## Job 3 results so far (at E b53f5d00; live log `/legion/scratch/tmp/legion-remote-test-20261225T142836Z-b53f5d002f7a-3256.log`)
- **Case (3) scaled PASS at E**: `--- PASS: TestMarksVMail3 (360.29s)` (copy-TTL change in): the woken read is told of the
  retention gap and gets the copy stored before its owner started. Record run and hide-gap running.
- Catch-up tests (lane A, `--sh` without --shm): `--- PASS: TestAZeroTimePredecessorIsToldAtOnce (5.08s)`,
  `--- PASS: TestAMissingSessionPredecessorPastItsExpiryIsTold (5.05s)`; `TestTheRetentionWatermarkDecidesEachCase` FAIL
  (0.00s) on the job's 64 MiB /dev/shm (`needs 117440512`), not on its assertions. Run again with `--shm 256Mi`
  (`launch-shm.sh … job4.sh`, running).
- Case (4) at E: scaled `--- PASS (24.85s)`, record `--- PASS (25.08s)`.
  - replay-ends-new (record) → FAIL at its clause, `marks_vmail4_live_test.go:174: after the second takeover, which read its end at N 1 again: ses_ended_4's record reads {… N:2 … Ended:…}, want its mark at N 2 standing` (24.71s).
  - lose-at-takeover (record) → `--- PASS (24.73s)`: still not caught, even with the owner's view checked after each
    takeover. Likely (not yet shown): the new owner's view comes from another path than loadViews' copy read (the
    reconcile's listing, or the replay), which the lowest test holds by withholding the start guard's probe.
  - reset-takeover-only → record `--- PASS (25.45s)`, scaled `--- PASS (24.70s)`: still not caught, even with fanout-b's
    envoy_session_marks writes and lane answers dropped.
  A diagnostic run (`diag-vmail4.patch`, scratch only: logs each owner, its view and the dropped publishes, and fails at
  the end so every log prints) is being prepared at commit F = E + that patch file, `job5.sh`.
- Catch-up's tests the copy-TTL lines touch, at E with `--shm 256Mi` (`"$LEGION_REMOTE_TEST" --ref b53f5d002f7a04388caf9dc68e77a78602a37699 --class build-nosandbox-spot --mem 8Gi --shm 256Mi --sh "$(cat job4.sh)"`,
  `go test -tags natslive -p 1 -parallel 1 -count=1 -v -run '^(TestTheRetentionWatermarkDecidesEachCase|TestARetentionGapWhoseFrameIsLostComesAgainOnTheNextRead|TestAMissingSessionPredecessorPastItsExpiryIsTold|TestAZeroTimePredecessorIsToldAtOnce)$' ./internal/catchup/`;
  live log `/legion/scratch/tmp/legion-remote-test-20261225T143748Z-b53f5d002f7a-3ef1.log`): `--- PASS: TestAZeroTimePredecessorIsToldAtOnce (4.97s)`,
  `--- PASS: TestAMissingSessionPredecessorPastItsExpiryIsTold (4.96s)`, `--- PASS: TestARetentionGapWhoseFrameIsLostComesAgainOnTheNextRead (3.84s)`,
  `--- PASS: TestTheRetentionWatermarkDecidesEachCase (198.11s)`, `ok … 211.904s`. (The commit's own
  copy_ttl_live_test.go is left out, as above.)
- RESULT: holding the commits breaks the case. `Mail1 scaled` at 073f4402 → `--- FAIL: TestMarksVMail1 (181.77s)` at
  `marks_vmail1_live_test.go:166` (no freeze). Fan-out's log: each held commit took about 25 s (`store: commit the checkpoint:
  ... 5 batches failed while the owner key held the owner'...`), the answer path's context read timed out (`the owner could not
  read the session's contexts once a mark's answer could go ... context deadline exceeded`), only the first answer came
  (handled 0, before the stand-in handled), and at the end the partition's owner stopped (`the copy fence refused a control
  record`). So the commit goroutine is the partition's own, and a held commit stalls the answers too. Log:
  `rt-1e-base-scaled.full.log`. The shared tree's case (1) is back to 31bcd028's text (the checkpoint-aligned marks).
- The answer-before-handled run at a4f5a313 (on the hold commit) was stopped: it proves nothing either way.
- Asked Main to choose: (a) keep the checkpoint-aligned marks (likely, not certain); (b) a long CheckpointEvery, a large
  Batch and a slower AuthorityPassEvery for case (1)'s fan-out; (c) my recommendation, a scan test seam
  `MarksHooks.BeforePruneCopies(partition)` (nil in production) that case (1) blocks from the second copies to the freezes.

## Where to resume (MmVmailC)
1. Main's choice above. (c): once the seam is in a snapshot, case (1) sets it in its FanoutOptions' LagReadHooks (scan.MarksHooks)
   to block pruning from the second copies until both freezes, then rerun `Mail1 scaled` and answer-before-handled (two runs).
   (b): set those three options on case (1)'s fan-out and rerun the same two.
2. Rig requests as they come; MmListenerRig writes the listener.

## mm-vmail-lose-at-takeover re-cut (Main's ruling)
Why: V17's control is "Lose a mark applied before a takeover: (4) fails." The old patch emptied only loadViews' read of the
markcopy copies; the new owner's reconcile then settles each session with an own markcopy key and sets its view from
the record it reads (scan/marks_restore.go readSession → settleAct → postRestore setView) before its marks gate opens, so
the mark was never lost and the patch planted no defect the joined service shows (a mis-cut control, not a gap in (4)).
Re-cut (`controls/mm-vmail-lose-at-takeover.patch`, name, check, tests and command unchanged, the description of what it
breaks updated): loadViews' read empty as before, and `readSession` answers `sessionRead{}` (no record, no copy), so the
reconcile settles every session as unmarked: each mark applied before the takeover is lost by the new owner. `git apply
--check`: applies at E/F and on the shared tree.
Case (4): `stands(f, sid, n, when)` now waits only until the partition's owner has decided its view (not PendingView), then
requires Standing at N (Fatalf otherwise), so a lost mark fails at once, on the clause "each mark is applied … across each
takeover … the new mark stands", with no hold the block text does not name.
Runs (job 6 at G = F + that case change + the re-cut patch): the lowest test TestAMarkAppliedBeforeATakeoverStands under the
re-cut, then case (4) record and scaled under it; case (4) clean scaled and record; replay-ends-new again; the
reset-takeover-only diagnostic.
