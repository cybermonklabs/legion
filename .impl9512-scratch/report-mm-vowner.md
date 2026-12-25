# Report: block mm-vowner (INFRA-9512), worker MmVowner

Status: in progress, second turn (from ~10:40Z).
Workspace: `/legion/workspaces/cybermonklabs/legion/infra-9512`. I made no commit and no jj/git write there.
Scratch worktree: `/legion/scratch/tmp/vowner.0ZgM/tree`. It started at snapshot 74e2caf3 (`origin/scratch/INFRA-9512-implementer`). My pushes to `refs/heads/scratch/INFRA-9512-vowner`:
- 70d0b9ff2673dc6106c8c25578443cf24f908c4d = 74e2caf3 + cases (1)–(6) and (3b), the opt-in row and the sender controls.
- 7f2122a6 = it + case (5)'s leak-check fix + the moveback.go change and its test + the re-cut and extended controls. It does not compile (an unused import), so use none of its runs.
- **a42ae421ed6280f6a8a14462ff73b9c39be42e54** = 7f2122a6 with the import dropped. Vet is clean in the worktree with `natslive` and with `natslive,markcheck_scaled`.

## Decisions asked and answered
- (8), (9) and (10) need "a CLIENTS client's direct get", but the rig's CLIENTS account had no JetStream and no direct-get import. Main ruled option (a): an opt-in rig row, never part of the default layout, which only (8), (9) and (10) set. I write it.
- Listener for (12), agreed with MmVmailC: `markcheck/listener.go`, `StartListener(t, ListenerOptions{NoConsumerGrant}) *Listener`. Whoever reaches it first writes it and tells the other. My helpers go in my own file.
- Two findings I reported to Main, both seen live on nats-server v2.15.4:
  1. A direct get's answer that crosses back into CLIENTS goes on through a **wildcard** service import under its `_R_.…` subject. No stream holds that subject, so the answer is never stored. Through a **literal** import it goes on under the import's own subject. CLIENTS' default imports of the mark and end-key families are wildcards. So the opt-in also takes `ClientsLiteral`, the subjects CLIENTS imports by name. This matches the Verification's "a rig layout in which CLIENTS imports that session's mark subject".
  2. An answer that arrives over a route enters no further service import. `processServiceImport` returns for a ROUTER client unless the import is the answer's own. So CLIENTS_HELD must be R3, so that each direct get is answered on the client's own member.
- (11): Main ruled to extend `mm-vowner-wake-id-unkeyed.patch` to the re-stored wake's id, with the same header and rule. Done; proven below.
- (7): the architect accepted the departure (Envoy ff90950b), on three conditions:
  1. The refusal log line must name the second session, and the case must read it. The rig's grant does admit the daemon's publish: ClientsGrant gives every CLIENTS client each subject CLIENTS imports, the move back among them. So the case tests the handler, not the grant.
  2. The case's doc comment must say why the request leg is left out (text in "Handoff note" below).
  3. `mm-vowner-sender-any` and `-skip-name-tag` must each fail (7).
- For condition 1, Main ruled that I change `service/moveback.go` test first (it is INFRA-8633's part (11); Main tells its architect): on a refusal, log `session` where the body decodes. Nothing else in the handler changed.
- MmVmailC added `RigOptions.ClientsDirectGet` and `ClientsLiteral` to rig.go (passed to fanouttest.RigConfig).

## Files changed (shared tree)
- `internal/nativeaccounts/nativeaccounts.go`:
  - `ClientsHeldStream` ("CLIENTS_HELD").
  - `clientsDirectGets(placement, literal)`: CLIENTS imports `$JS.API.DIRECT.GET.CLIENTS_HELD` and `.>` from STORE, `$JS.API.INFO` (Ungranted; without it nats-server's own `$JS.API.>` import answers 503 first), and each literal subject from its store's account.
  - `Layout.ClientsDirectGet` and `Layout.ClientsLiteral`; `Accounts` adds these crossings only when the option is set.
  - `ClientsGrant(directGet bool)` derives the grant from the same crossings.
- `internal/nativeaccounts/clients_direct_get_live_test.go` (new): `TestOnlyACaseLayoutGivesAClientsClientTheHeldStreamsDirectGets`.
- `internal/fanout/fanouttest/fanouttest.go`: `RigConfig.ClientsDirectGet`, `RigConfig.ClientsLiteral`, passed through `Users` into the Layout. `clients.go`: the callout grants `ClientsGrant(u.clientsDirectGet)`.
- `internal/fanout/markcheck/marks_vowner_live_test.go` (new): `TestMarksVOwner1`, `2`, `3`, `3b`, `4`, `5` and `6`, with their helpers. The helpers are named so they do not collide with MmVstorageB's `registered`.
- `internal/fanout/controls/` (new): `mm-vowner-sender-any`, `-skip-user`, `-skip-name-tag`, `-sender-three-fields`, `-parsed-header`, `-sender-no-key-rule`, `-sender-first-json-only` and `-sender-other-key` `.patch`. All target `listenerwire/moveback_sender.go`. The generator is `/legion/scratch/tmp/vowner.0ZgM/ctl/mk.py`.
- `internal/fanout/service/moveback.go`: on a refusal, the log line adds `session` where `native.DecodeMoveBackRequest(msg.Data)` decodes.
- `internal/fanout/service/marks_waiting_live_test.go`: `TestTheMoveBackSubscriptionChecksTheSender` reads the refusal line through the service's Logger (`logtest.Recorder`, helper `refusalsOf`) and requires each forged request's session in it.
- Controls I re-cut because my `moveback.go` change moved their context; headers unchanged: `mm-service-moveback-no-sender-check.patch` (mm-service's) and `moveback-any-requester.patch` (INFRA-8633's).
- `controls/mm-vowner-wake-id-unkeyed.patch` (mm-rules', extended by Main's ruling): it unkeys `WakeID` and now `RewakeID` too. Its header names `TestMarksVOwner11` after `TestWakeIDsAreKeyedAndStable`.
- `controls/mm-vowner-skip-name-tag.patch`: also drops the `"strings"` import, which became unused.

## Checks run (pod)
- Default rendering byte-identical. A scratch test (since deleted) rendered `Accounts` before and after the change, with Case placement, a second owner, a session and the callout. It also rendered `ClientsGrant(false)` against the old `ClientsGrant()`. `cmp` found them IDENTICAL.
- New test, red first: it failed to compile on `undefined: nativeaccounts.ClientsHeldStream`. Then it failed live, until the JS INFO import, the literal imports and R3 were in. Then:
  `go -C packages/envoy test -tags natslive -p 2 -parallel 1 -count=1 -timeout 150s -v -run '^TestOnlyACaseLayoutGivesAClientsClientTheHeldStreamsDirectGets$' ./internal/nativeaccounts/`
  → `--- PASS ... (18.42s)`, with subtests: case layout 15.51s, default layout 2.91s.
- All 11 existing nativeaccounts tests, run by name → every one `--- PASS`, `ok ... 34.932s`.
- fanouttest by name: `TestTheFanoutUserIsRefusedOutsideItsPermissions` (9.50s), `TestTheMoveToolStandInSendsAsTheOperatorEntry` (2.91s) and `TestTheSessionStandInsPublishAsTheirGrantsAllow` (4.49s) → PASS.
- `go vet -tags natslive ./internal/fanout/markcheck/` (shared tree) → clean. `go vet -tags natslive ./internal/fanout/markcheck/ ./internal/nativeaccounts/` (worktree) → rc 0. `gofmt -l` on nativeaccounts, fanouttest and markcheck → empty.
- Sender controls in the worktree: each was applied, then `go -C packages/envoy test -parallel 1 -count=1 -run '^TestCheckMoveBackSenderVectors$' ./listenerwire/` was run, then the patch was reversed with `git apply -R`:
  - sender-any → `--- FAIL: TestCheckMoveBackSenderVectors`. Failing row: "a status line ending in a bare LF with no closing empty line: … = <nil>, want refused true".
  - skip-user → FAIL. Failing row: "a user that is no name of an entry beside the operator entry's name_tag … = <nil>, want refused true".
  - skip-name-tag → the first try did not build (`strings` unused). After the fix: `--- FAIL: TestCheckMoveBackSenderVectors`, failing rows "a daemon entry's name_tag, with user equal to it … = <nil>, want refused true" and "a name_tag without operator/ …".
  - sender-three-fields → FAIL. Failing row: "a space after the JSON object …" / "a joined block that holds Nats-Msg-Id …".
  - parsed-header → FAIL. Failing row: "the server's header written with bare-LF lines … = <nil>, want refused true".
  - sender-no-key-rule → FAIL. Failing rows: "a joined block that holds Nats-Msg-Id …" and the 64-key padded block.
  - sender-first-json-only → FAIL. Failing row: "a second JSON object after the server's … = <nil>, want refused true".
  - sender-other-key → FAIL. Failing row: "a joined block that holds Nats-Msg-Id beside the server's Nats-Request-Info … = <nil>, want refused true".
  - After the eight runs, `git status` showed nothing changed in the worktree's listenerwire: every patch was reversed.
- `mm-vowner-wake-id-unkeyed` (extended), in the worktree: `go -C packages/envoy test -parallel 1 -count=1 -run '^TestWakeIDsAreKeyedAndStable$' ./internal/fanout/marks/` → `--- FAIL: TestWakeIDsAreKeyedAndStable`, failing at `ids_test.go:90` (WakeID of "a first wake …"), `:94` and `:104` (RewakeID of "a re-store …"). Reversed.
- INFRA-9901's vectors by name (shared tree), `go -C packages/envoy test -parallel 1 -count=1 -v -run '^(TestCheckStoredHeaderBlockVectors|TestCheckOwnerEndKeyVectors|TestCheckOperatorEndKeyVectors|TestCheckMoveBackSenderVectors)$' ./listenerwire/`: all four `--- PASS` (0.00s), `ok … 0.100s`.
- `TestTheMoveBackSubscriptionChecksTheSender`, run with `go -C packages/envoy test -tags natslive -p 2 -parallel 1 -count=1 -timeout 240s -v -run '^TestTheMoveBackSubscriptionChecksTheSender$' ./internal/fanout/service/`:
  - Red, with the test row added before the handler change: `marks_waiting_live_test.go:88: a CLIENTS client outside operator/: fan-out's refusal log line names the session "", want ses_moveback_sender_0` (both rows), `--- FAIL (10.35s)`.
  - Green, after the change: `--- PASS: TestTheMoveBackSubscriptionChecksTheSender (12.12s)`.
- The two re-cut controls, proven in the worktree with my `moveback.go` and test copied in; each was applied, run, then reversed:
  - `mm-service-moveback-no-sender-check` → `--- FAIL: TestTheMoveBackSubscriptionChecksTheSender (210.24s)`: `marks_waiting_live_test.go:80: a CLIENTS client outside operator/: retire of ses_moveback_sender_0 is answered {Retire:not_done Error:}, want no retire answer`, then the refusal-line wait gives up.
  - `moveback-any-requester` → `--- FAIL: TestTheMoveBackEndpointRetiresForTheOperatorAloneWhileServing (6.57s)`: `moveback_live_test.go:189: a retire that ses_other_0's client sent answered "not done", want an answer with nothing done`.
- Not run: the code-rules vettool vet, which needs a fresh GOCACHE and a full rebuild.

## Remote runs
Each run is `"$LEGION_REMOTE_TEST" --ref <sha> --class build-nosandbox-spot --mem 8Gi --out <log>.full.log --sh 'packages/envoy/internal/fanout/markcheck/remote-case.sh Owner<case> [scaled]'`. Logs are under `/legion/scratch/tmp/vowner.0ZgM/` (rt1-* at 70d0b9ff, rt2-* at a42ae421).
- Scaled at 70d0b9ff, all seven run at once on one node:
  - `--- PASS: TestMarksVOwner1 (5.99s)`
  - `--- PASS: TestMarksVOwner2 (6.80s)`
  - `--- PASS: TestMarksVOwner3 (9.06s)`
  - `--- PASS: TestMarksVOwner3b (19.96s)`
  - `--- PASS: TestMarksVOwner4 (9.89s)`
  - `--- PASS: TestMarksVOwner6 (9.59s)`
  - `--- FAIL: TestMarksVOwner5 (7.46s)`: `marks_vowner_live_test.go:480: the wake {"v":1,"marked_mail":{"session":"ses_owner_wake_privacy","oldest_waiting_at":"2026-12-25T10:17:13.650336304Z"}}, … names "17"`.
- The (5) failure was my test's fault, not fan-out's. It checked the mail's source sequences as substrings, and "17" sat in the timestamp. The wake itself held only the session and the oldest time. P2's mail was copied, so the rig needs no P2 among fan-out's projects. The fix drops the sequence substrings: the exact field and header sets already exclude any position.

## Handoff note
- (7), why the request leg is left out (the architect's condition 2; the same words go in TestMarksVOwner7's doc comment): no rig identity can publish into a CLIENTS client's inbox, so the layout closes the reply path, which INFRA-7057's own check holds. The daemon's reply would also carry the same Nats-Request-Info as the case's publish. So the case sends the daemon's publish on envoy.fanout.v1.moveback with no reply of its own.

## Case notes and departures
- (1): marks through the owner stand-in's own connection (`Rig.Mark`). It asserts that the connection sits in OWNER_THEOREM_SESSION, that the stored block is the owner's `Nats-Msg-Id` alone, that the answer is applied, and the record's owner, binding, N, publication id and P.
- (2), (6): refused not_owner, and neither a record nor a copy is written.
- (3): `f.Proxy.RefuseRequests` on `$JS.API.STREAM.INFO.KV_envoy_context_records` with the session's head-key filter: no answer for 3 s. Released: the retry is refused not_owner, with a recorded leader listing.
- (3b): the "live head the view lacks" is made by pausing the heads source's consumer (`$JS.API.CONSUMER.PAUSE` of `store.ContextHeadsConsumer(1)`), as store's heads tests do. Then a creation record and a registration are written straight into envoy_context_records (`unsourcedRegistration`). Three marks get no answer: on the leaderless rewrite, on no responders, and on the leader's listing. Then the source resumes, the registration marker lands, and the retry is applied. A departure: the block says "no answer twice". I follow the lower test, which also requires no answer on the leader's listing while the view lacks the head.
- (4): contexts of binding 1 and binding 2, mark at binding 2, owner's end (b) at binding 2. Asserted: the record ended (b), a retirement request for binding 2's context alone, and binding 1's context kept, for 3 s.
- (5): mark applied, then the owner stand-in stopped, then daemon mail of INFRA and P2. The lane is read through the owner's lane durable as the owner's user (OWNER account, which sees neither project). Asserted: the top-level keys are exactly {v, marked_mail}, the wake's keys exactly {session, oldest_waiting_at}, and the headers exactly Nats-Msg-Id; no project, context id or source sequence appears; the oldest time is not before the first waiting mail's stored time. Not yet seen to pass: whether fan-out copies P2's daemon mail, since only INFRA is in Settings.Projects.
- (7), to be written; the departure below awaits the architect, through Main.
  - The Verification's clause (verification-v17, marks-v-owner, run), verbatim: "(7) with `CLIENTS` importing `envoy.fanout.v1.moveback` with `share`, let the move tool's stand-in send `retire` for one marked session from the operator entry of `BROKER_NATS_SERVICES`, and let a `CLIENTS` client of a non-operator entry of `BROKER_NATS_SERVICES`, a daemon's, connecting as user `service`, answer a request whose reply subject is `envoy.fanout.v1.moveback` with a well-formed `retire` for a second marked session;"
  - Its pass clause, verbatim: "and in (7) the operator's `retire` retires the first session's contexts and ends its mark with case `m`, while the forged `retire` is refused and changes nothing".
  - Its negative control, verbatim: "A handler that acts on any request on `envoy.fanout.v1.moveback`, or checks `acc`, `user`, `svc` and the four direct-get headers but not `name_tag`: (7) fails."
  - Proposed departure: no request can reach the daemon in the rig. The callout's grant for a CLIENTS client publishes only the subjects of CLIENTS' crossings, so no rig identity may publish into a CLIENTS client's inbox. A daemon's answer to a request whose reply subject is `envoy.fanout.v1.moveback` reaches the wire as that connection's publish on `envoy.fanout.v1.moveback` with no reply subject of its own. So the case sends exactly that publish, the well-formed `retire` of the second session, from a CLIENTS connection as user `service` of the entry `daemon/host-a`, and sends no request first. It then checks four things:
    - fan-out logs "fan-out refused a move-back request" for it; the case captures that line through the service's Logger, since a publish with no reply gets no answer;
    - the second session's record stands;
    - no retirement request names the second session's contexts;
    - the second session's context stays registered.
  - The operator's half is unchanged. `fanouttest.MoveTool` (entry `operator/move-tool`) sends `retire` until done. The rig has no running catch-up, so the case stands in for its retirement at an owner's request: on each retirement request for the first session, it writes the retired head with `Retirement{Term: req.Term, Revision: req.Revision}`. Then the record must read ended (m), and the owner's lane must hold the end (m) answer.
- (11), to be written. The existing `controls/mm-vowner-wake-id-unkeyed.patch` unkeys `WakeID` (the copy wake) alone, so it cannot fail (11), whose planted id is the next re-stored wake's (`RewakeID`). Main ruled: extend the patch to `RewakeID` too, under the same header and rule, and prove it again against `TestWakeIDsAreKeyedAndStable` and then case (11).

## Where to resume
1. Remote runs at a42ae421: Owner5 scaled, and the record runs of Owner1, 2, 3, 3b, 4, 5 and 6, all started together at ~11:05Z (logs `rt2-<case>-record.log`, `rt2-5-scaled.log`). Read each for its own `--- PASS/FAIL` line. A run without one gets the command under "Remote runs", at a42ae421.
2. Existing controls of the row for (1)–(6): run `git apply --check`, prove each against its lowest test in the pod, then run the case remotely at a control commit, a42ae421 + the patch, whose case must FAIL. Not yet done:
   - `mm-vowner-create-other-owner` and `-no-owner-matches` → `TestTheOwnerCheckReadsEachContextsAuthority` (scan, natslive), then Owner2 / Owner6.
   - `-refuse-own-view` → `TestANoHeadRefusalNeedsTheLeadersListing`, then Owner3.
   - `-refuse-leaderless` and `-answer-unread` → `TestANoHeadRefusalWaitsForAHeadTheViewLacks`, then Owner3b.
   - Also run `TestAMarkThroughTheServiceImportApplies` by name.
   - Write `mm-vowner-clean-other-binding.patch`: in `marks/end.go` `owed()`, change `a.Owner() == e.owner && a.BindingGeneration() == e.binding` to `a.Owner() == e.owner`. It must fail `TestApplyEndTouchesOnlyItsBinding`, then Owner4.
3. Write case (7) as accepted, with the handoff note's words in its doc comment. It reads fan-out's refusal line naming the second session, by setting the service's Logger to a `logtest.Recorder` in `FanoutOptions`, as service's `refusalsOf` does. Its controls: `mm-vowner-sender-any` and `-skip-name-tag` must each fail Owner7.
4. Write cases (8), (9) and (10) on `RigOptions{ClientsDirectGet: true, ClientsLiteral: <the target sessions' mark subjects, end keys and .op keys>}`, with an R3 `CLIENTS_HELD` stream made as STORE's operator (see `nativeaccounts/clients_direct_get_live_test.go`). Forged messages are stored with `testnats.PublishHeaderBlock(t, url, r.Rig.OperatorSeed(nativeaccounts.ClientsHeldStream), subject, block, body)`. `mm-vowner-sender-three-fields` must fail Owner8. Then the controls of the rows for (9) and (10).
5. Write case (11): the host-planted unkeyed ids are `marks.MarkAnswerID(nil, …)`, `marks.EndAnswerID(nil, …, UnkeyedEnd{C, binding})` and `marks.RewakeID(nil, sid, lane, nextInterval)`. Run the shared lane-id vectors from `packages/contracts/fixtures/envoy-native/marks.json` against the marks functions. Then its four controls; the extended `mm-vowner-wake-id-unkeyed` among them must fail Owner11.
6. Write case (12) with `markcheck/listener.go` (agreed with MmVmailC; MmVmailC has not started it), then the row's controls.
7. Before any push that changes markcheck: `go -C packages/envoy vet -tags natslive ./internal/fanout/markcheck/...` and the same with `natslive,markcheck_scaled`, each checked by its own exit status. Gazelle is the caller's. `nativeaccounts_test` gains one natslive file, and service's test now imports `internal/logtest`.
