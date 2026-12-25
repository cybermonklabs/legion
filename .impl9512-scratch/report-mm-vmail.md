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
- `marks_vmail5_live_test.go` `TestMarksVMail5`, with my shared helpers (keepPresent, lossMarked, retiredLost,
  answerRetirement, requireRetiredAtBound, endAnswered, endedAt, ...).
- `marks_vmail5a_live_test.go` `TestMarksVMail5a`.
- `marks_vmail9_live_test.go` `TestMarksVMail9`.
- `marks_vmail10_live_test.go` `TestMarksVMail10`.
No remote result yet.

## Where to resume (MmVmailE)
1. Commit cases 5, 5a, 9, 10 on bede3ae0 in the worktree, vet once, push, run one `--sh` job chaining their scaled runs.
2. Then cases 6, 7, 5b, listener.go and 8; then controls (two new: mm-vmail-kept-context-not-target, mm-vmail-alert-at-once).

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
