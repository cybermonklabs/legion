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
1. Done: every run at a42ae421 passed. Scaled: `--- PASS: TestMarksVOwner5 (6.77s)`. Record runs:
   - `--- PASS: TestMarksVOwner1 (5.77s)`
   - `--- PASS: TestMarksVOwner2 (5.46s)`
   - `--- PASS: TestMarksVOwner3 (11.83s)`
   - `--- PASS: TestMarksVOwner3b (16.98s)`
   - `--- PASS: TestMarksVOwner4 (9.94s)`
   - `--- PASS: TestMarksVOwner5 (6.91s)`
   - `--- PASS: TestMarksVOwner6 (5.47s)`
   
   Logs: `/legion/scratch/tmp/vowner.0ZgM/rt2-*.log`.
2. Done in the pod. The six controls of the row for (1)–(6) each apply (`git apply --check`) and fail their lowest test. Each run used `podgo.sh go -C packages/envoy test [-tags natslive] -p 2 -parallel 1 -count=1 -timeout 300s -v -run '^<test>$' <pkg>` in the worktree at a42ae421, with the patch applied and then reversed:
   - `mm-vowner-clean-other-binding` (new) → `--- FAIL: TestApplyEndTouchesOnlyItsBinding`, at `end_test.go:106: ApplyEnd: …`.
   - `mm-vowner-create-other-owner` → `--- FAIL: TestTheOwnerCheckReadsEachContextsAuthority/one_names_another_owner (17.76s)`, at `marks_owner_live_test.go:106: the mark is answered {… Applied:0x… }, want refused: not_owner`.
   - `mm-vowner-no-owner-matches` → `--- FAIL: …/one_names_no_owner (6.38s)`, at `marks_owner_live_test.go:117`.
   - `mm-vowner-refuse-own-view` → `--- FAIL: TestANoHeadRefusalNeedsTheLeadersListing (7.69s)`, at `marks_heads_live_test.go:81: while the leader's listing … does not answer: fan-out answered the mark …`.
   - `mm-vowner-refuse-leaderless` → `--- FAIL: TestANoHeadRefusalWaitsForAHeadTheViewLacks (7.88s)`, at `marks_heads_live_test.go:110`.
   - `mm-vowner-answer-unread` → `--- FAIL: TestANoHeadRefusalWaitsForAHeadTheViewLacks (7.11s)`, at `marks_heads_live_test.go:117`.
   
   Their case runs at head 73541d60, each patch applied in turn in remote job (B) (record settings, log `rt4-controls.full.log`): every one fails its case at the clause it breaks.
   - `mm-vowner-create-other-owner` → `--- FAIL: TestMarksVOwner2 (5.73s)`, at `marks_vowner_live_test.go:169: a session with a context of another-owner: the mark is answered {…}` (applied, want refused not_owner).
   - `mm-vowner-no-owner-matches` → `--- FAIL: TestMarksVOwner6 (5.71s)`, at `:507`.
   - `mm-vowner-refuse-own-view` → `--- FAIL: TestMarksVOwner3 (5.43s)`, at `:183: while the leader's listing … does not answer: fan-out answered the mark …`.
   - `mm-vowner-refuse-leaderless` → `--- FAIL: TestMarksVOwner3b (5.43s)`, at `:304: while a member that knows no leader answers …`.
   - `mm-vowner-answer-unread` → `--- FAIL: TestMarksVOwner3b (8.68s)`, at `:313: while the listing … reaches no responder …`.
   - `mm-vowner-clean-other-binding` → `--- FAIL: TestMarksVOwner4 (5.92s)`, at `:383: the end (b) of binding 2 requested the retirements map[…:[8] …:[5]], want …'s alone`.
   (9)'s seven controls in the pod. Each was applied in the worktree at 73541d60, run with `podgo.sh go -C packages/envoy test -tags natslive -p 2 -parallel 1 -count=1 -timeout 300s -run '^<test>$' ./internal/fanout/scan/`, then reversed:
   - `mm-vowner-mark-past-empty-line` → `--- FAIL: TestAMarkSourceFromADirectGetIsWithheld (19.08s)`, at `marks_block_live_test.go:307: an answer whose block hides the four headers past an empty line: the planted answer at 28 is decided {… Reason: …}`.
   - `-mark-skip-id` → `--- FAIL: … (19.59s)`, at `:307: a no_hdr direct get's answer: …`.
   - `-mark-direct-get-headers` → `--- FAIL: … (16.49s)`, at `:307: a direct get's answer: …`.
   - `-mark-no-key-rule` → `--- FAIL: … (26.91s)`, at `:307: a Nats-Expected-Stream beside the Nats-Msg-Id: …`.
   - `-mark-no-block` → `--- FAIL: TestEveryArmReadsAMarkSourcesBlock (23.27s)`, at `marks_block_live_test.go:204: the live step: the owner's mark at 10 is decided {… Reason:protocol: no reader read the header bl…}`.
   - `-bad-publication-silent` → `--- FAIL: TestAMalformedPublicationIDIsRefused (272.34s)`, at `marks_step_live_test.go:300: … gave up waiting for the answer to the mark with publication id aaaa…`.
   - `-bad-publication-writes` → `--- FAIL: TestAMalformedPublicationIDIsRefused (18.70s)`, at `marks_step_live_test.go:309: … is answered {… PublicationID:0000…}`.
3. Written (shared tree). Scaled runs at head 73541d60, job (A), log `rt4-scaled.full.log`:
   - `--- PASS: TestMarksVOwner7 (7.70s)`
   - `--- PASS: TestMarksVOwner8 (8.68s)`
   - `--- PASS: TestMarksVOwner11 (52.73s)`
   - `--- FAIL: TestMarksVOwner9 (1771.61s)` at `marks_vowner_forged_live_test.go:318`: the owner's mark of another session, published after the seven forged sources, never got an answer. All seven forged sources were stored at new sequences. Fan-out logged nothing at INFO beyond its start, and its partition waited in `receive`.
   
   I then gave (9) a 2-minute bound on that answer. On failure it now prints partition 0's checkpoint, the forged sequences and fan-out's whole log, debug level included, which a `logtest.Recorder` captures. The fix is not yet run.
   
   Batch at **928c6f2a** = snapshot 31bcd028 + (9)'s diagnostics; (10) and (11) were already in the snapshot. Vet is clean (natslive, in the worktree, through podgo). `launch5.sh 928c6f2a… "9:scaled 10:scaled 7 8 11" "<the 7 controls of (7), (8) and (11)>" a` runs job (C), the case runs (log `rt5a-cases.full.log`), and job (D), each control as its case's record run with its patch applied by `git apply` (log `rt5a-controls.full.log`).
   Form of the control runs on the remote route, per Main's rule. One job at my pushed head applies each patch in turn. Its log shows, for each control:
   - `== git apply <patch>`
   - `git diff --stat`
   - the case's own `--- FAIL:` line
   - `== git apply -R <patch>`, and `git diff --stat` again
   
   Job (B) above, the row for (1)–(6), predates this rule. Its log shows each case's `--- FAIL:` line and the `== control <patch> on Owner<case>` line, but no `git diff --stat`. Job (D) at 928c6f2a was stopped and restarted in the logged form; its log is `rt5b-controls.full.log`.
   Results of job (C) at 928c6f2a (log `rt5a-cases.full.log`):
   - `--- PASS: TestMarksVOwner9 (15.64s)`, scaled. The earlier failure did not recur on snapshot 31bcd028.
   - `--- FAIL: TestMarksVOwner10 (1770.84s)`, scaled, at `marks_vowner_endkeys_live_test.go:199: … gave up waiting for KV_envoy_session_ends to store the answer aimed at …ses_owner_key_op_empty.op`. The direct-get answer with the planted empty line after `Nats-Expected-Last-Subject-Sequence: 0` is never stored, while the variant without the planted line is. Cause not found; the log search `bg_752` was still running. Ideas to check: the bucket's 512 B message limit, or how nats-server reads that header past a planted empty line when the answer crosses CLIENTS' literal import.
   - `--- PASS: TestMarksVOwner7 (8.39s)`, record.
   - `--- FAIL: TestMarksVOwner8 (5.39s)`, record, at `marks_vowner_forged_live_test.go:207`: `requireUnchanged`'s single read of the context's value in envoy_fanout found none. The context's value had not been written yet; scaled, the same check passed. Fix, not yet made: wait up to settleWithin for the value to read registered.
   - `--- PASS: TestMarksVOwner11 (187.87s)`, record.
   
   Job (D) at **cf580425** (= 928c6f2a + every wait bounded at settleWithin, so a control fails its case at once) runs the 14 controls of (7), (8), (9) and (11) in the logged form. Log: `rt5c-controls.full.log`. It was still running when I stopped. launch5.sh's summary grep at its end has a quoting error, so read the log directly.
   The files:
   - (7) `markcheck/marks_vowner_moveback_live_test.go`.
   - (8) and (9) `markcheck/marks_vowner_forged_live_test.go`.
   - (11) `markcheck/marks_vowner_ids_live_test.go`.
   
   Vet is clean with `natslive` and with `natslive,markcheck_scaled`, in the worktree on e4c1642c. The shared tree's markcheck vet now fails in another worker's file: `judgerule.go:33:6: Sample redeclared`. Head **73541d60** = e4c1642c + (7), (8), (9), (11) + `mm-vowner-clean-other-binding`. Control commits (head + one patch) are listed in `/legion/scratch/tmp/vowner.0ZgM/ctl-commits.all`; carrier 57037333, whose tree is head's and whose parents are head and every control commit, is pushed to `scratch/INFRA-9512-vowner`. Under Main's limit of two runs in flight, I stopped my first launch, ten jobs. Its partial `rt3-*` logs count for nothing. `launch4.sh 73541d60…` runs two chained `--sh` jobs at head: (A) the scaled runs of Owner7, 8, 9 and 11, one after another, log `rt4-scaled.full.log`; (B) each control of the row for (1)–(6) as its case's record run with that one patch applied by `git apply`, then reversed, log `rt4-controls.full.log`. Each case and control counts only on its own `--- PASS/FAIL` line.
4. (11)'s three answer-id controls are proven in the pod. Each was applied in the worktree at 73541d60 and run with `podgo.sh go -C packages/envoy test -parallel 1 -count=1 -run '^TestWakeIDsAreKeyedAndStable$' ./internal/fanout/marks/`, then reversed. Each fails with `--- FAIL: TestWakeIDsAreKeyedAndStable` at `ids_test.go:118: MarkAnswerID of "a mark's answer …" = …, want envoy-fanout:mark_answer:560062a3…`: `mm-vowner-answer-id-unkeyed`, `-answer-id-no-n` and `-answer-id-no-pub`. Case (11) also checks the shared id vectors itself, so a build whose ids drift from them fails (11) too. Still to prove: (9)'s seven existing controls, against `TestAMarkSourceFromADirectGetIsWithheld`, `TestEveryArmReadsAMarkSourcesBlock` and `TestAMalformedPublicationIDIsRefused`. Then run the case controls for (7), (8), (9) and (11) in one chained job, as job (B) does.
5. Case (10). Root cause, confirmed in the pod (`diag10.log`): envoy_session_ends' MaxMsgSize is `native.MarkEndMaxBytes` 216 + 70 = **286** (`topology/fixed_infra-9512.go:112`), not 512 B. At CLIENTS' literal import into STORE, nats-server adds `Nats-Request-Info: {"acc":"STORE"}` (36 B; `client.go:5259-5276` at v2.15.4). A clustered stream checks the size (`jetstream_cluster.go:13745`) before it strips that header (`stream.go:6769`). Measured sizes, header + body of 65 B:
   - `op_headers`: 277, stored.
   - `op_empty` (`X-Planted: 1` after the empty line): 293, refused.
   - a bare planted empty line: 279.
   - `own_headers`: 284.
   - `own_empty`: 300, refused.
   
   The lower scan test has no import hop, so its `empty` row is 257 B. Control: the 293 B block, with max_msg_size raised to -1, was stored on its first aim.
   
   Fix in the shared tree, accepted by Main as V17's words:
   - a bare planted empty line, with the answer's own four headers past it: 279 B (op), 286 B (owner, exactly the limit);
   - each owner row's own Nats-Msg-Id, since CLIENTS_HELD drops a repeated id.
   
   Main asked whether the longest legitimate owner or operator end fits 286 B through its import. It does not. Main has the write-up; (10)'s runs are stopped until Main decides. Figures from the source: header block + `Nats-Request-Info` line (rtt left out) + value 216.
   
   | Writer | Header | Request-Info line | Value | Total |
   | --- | --- | --- | --- | --- |
   | Operator, ENDTOOL, 19-digit sequence | 70 | 38 | 216 | 324 |
   | Owner, `OWNER_` + 64-char token | 59 | 101 | 216 | 376 |
   | Owner, the rig's `OWNER_THEOREM_SESSION` | 59 | 52 | 216 | **327** |
   
   My message to Main gave the rig owner's row wrongly as 58 / 333; the right figures are 52 / 327. The conclusion is the same. A pod probe of these two writes is in the untracked diagnostic; it was queued as bg_790, log `diag10b.log`. Delete the diagnostic after.
   envoy_session_marks, the same way, computed from the source:
   - The limit is sessionMarksMaxValueBytes 6265 (MarkRecordMaxBytes) + 70 = **6335**, R3.
   - Fan-out's record put (`store/marks.go:353` → `bus.publishIfLast`, `internal/bus/subject_messages.go:407-408`) carries `Nats-Expected-Stream: KV_envoy_session_marks` (46 B) besides the compare-and-set line (39 + digits, at most 58). So its header block is 97 + digits, at most **116**, not the 70 the limit counts.
   - It crosses FANOUT's import `$KV.envoy_session_marks.>` (`nativeaccounts.go:540-541`), which adds `Nats-Request-Info: {"acc":"FANOUT"}`, 37 B with rtt left out.
   - The largest record through that path: 116 + 37 + 6265 = **6418**, over by 83. With no import, 6381, still over by 46 because of Nats-Expected-Stream alone. A create at sequence 0: 98 + 37 + 6265 = 6400.
   - The largest record that fits: 6335 − 116 − 37 = 6182 B.
   
   A probe of exactly 6335 B put at sequence 0, through FANOUT's import and by STORE's operator, was added to the same untracked diagnostic before it ran.
   **Sizing fix.** Rulings so far, through Main:
   - (a) The constant is `RequestInfoHeaderMaxBytes`, derived on each line from the account layout's names. The names now live in topology, and nativeaccounts defines its own from them (T, with no caller migration).
   - (b) envoy_fanout and envoy_fanout_liveness stay INFRA-8633's: my edits there are reverted.
   - (c) The need terms must count the stored headers we send. SessionMarksRecordBytes is INFRA-9901's function: do not change it; only add a vector against it.
   
   Originals of the edited files are in `orig-sizing/`; the port patch is `sizing.diff`.
   - **Base commit, for INFRA-8633:** in the worktree `/legion/scratch/tmp/vowner.0ZgM/base8633` at 5043396c, uncommitted. It holds `topology/request_info.go` (8 account names, `RequestInfoHeaderMaxBytes` = 70), `topology/request_info_test.go` (vector 70 against NOTIFICATIONS), the nativeaccounts store and serving names from topology, and the topology BUILD srcs. bg_1074 is checking it: gofmt, the vector test, and vet of nativeaccounts and topology. Next:
     1. Commit it alone.
     2. Make it reachable through a carrier merge on `scratch/INFRA-9512-vowner`, since that is the only ref I may push.
     3. Send Main the commit id.
   - **Our line, in the shared tree:**
     - `request_info.go`: the full set plus CLIENTS, ENDTOOL and OWNER_ (+ native.MarkOwnerMaxBytes) = 127.
     - `request_info_test.go`: the 127 vector.
     - `fixed_infra-9512.go`: marks 6508 and ends 413, plus `markRecordWriteHeaderBytes` (116).
     - `fixed_infra-9512_test.go`: `TestTheMarkStoresMaxMsgSizeVectors`, and `TestTheMarkRecordTermCoversTheStoredRecord`, which is red until INFRA-9901 counts the 116 B header.
     - `fixed_infra-9512_live_test.go`: updated to the new limits.
     - nativeaccounts: every name from topology.
     - New `mark_store_size_live_test.go`, the control `mm-vowner-ends-size-without-request-info.patch` (it applies), the changelog figures and the topology BUILD srcs.
     - `git apply --check` passes for MmVstorageB's six controls and for fanout-state/fanout-with-jetstream.
     - Vet of topology with natslive: rc=0.
     - All of it is ported to the worktree, uncommitted.
   - **Next on our line:**
     - Vet topology, nativeaccounts and markcheck in the worktree.
     - Pod-run `TestTheRequestInfoHeaderVector` and `TestTheMarkStoresMaxMsgSizeVectors`.
     - Commit and push.
     - Remote: `TestTheMarkStoresFixedSettings`, then `TestTheLargestEndKeyWritesThroughTheirImportsAreStored` with and without the control.
     - Remote: Owner9 record twice (the case's owner now retries: same N, a fresh id, 1 s doubling to 1 min, `markAsOwner`), then `mm-vowner-mark-no-block` on Owner9, then Owner10 scaled.
     - nativeaccounts' BUILD (gazelle) is still missing `clients_direct_get_live_test.go` and `mark_store_size_live_test.go`.
   - **Probe:** relaunched as bg_1046 at 2684af0a, log `rt6-probe.full.log`. The first launch failed with exit 70: the manager timed out and nothing was submitted. When it lands, send Main the header bytes per key kind (record, end, held, identity records, marks-repair and the others) and the Nats-Request-Info form, and check the 116 B record header in `TestTheMarkRecordTermCoversTheStoredRecord`.
   - **Case (12)** is unblocked: MmListenerRig's `markcheck/listener.go` passes remotely. Use `r.StartListener(t, member, ListenerOptions{NoConsumerGrant})`, `MetricsURL()` and `Restart(t)`.
6. Case (8): `requireUnchanged` now waits up to settleWithin for the context's value to read registered. The owner writes that value at its next checkpoint (`store/owner.go:400`), after the registration marker. Vetted (`vet rc 0 0`), committed and pushed as **b372311a**.
   Running at b372311a, read each log directly:
   - Job `rt5d-cases`, done:
     - `--- PASS: TestMarksVOwner8 (6.47s)` record.
     - `--- FAIL: TestMarksVOwner9 (125.50s)` record, at `marks_vowner_forged_live_test.go:341: the owner's mark of ses_owner_real_mark at 21 got no answer within 2m; partition 0's checkpoint is 262`. Fan-out logged no mark-source line. This is the same failure as the scaled run at 73541d60; the scaled run at 928c6f2a passed, so it is intermittent. Cause unknown.
     - The failure dump of (9) now also prints the gate, MarkStats, both sessions' MarkView and MarkPending, the other session's record and the owner's lane. It is in bg_867's push, with (10)'s fix. Next: run Owner9 record again, read the dump, and debug from it.
   - Job `rt5e-controls` at b372311a, done in the logged form. Each of the 12 controls fails its case, rc=1:
     - sender-three-fields fails Owner8 at `forged_live_test.go:202`.
     - wake-id-unkeyed fails Owner11 at `ids_live_test.go:203` and `:214`.
     - answer-id-unkeyed fails Owner11 at `:173`; answer-id-no-n at `:203`; answer-id-no-pub at `:181`.
     - mark-past-empty-line, mark-skip-id, mark-direct-get-headers and mark-no-key-rule fail Owner9 at `forged_live_test.go:360` and `:362`: a record and a copy written for the forged session.
     - bad-publication-silent and bad-publication-writes fail Owner9 at `:348`.
     - mark-no-block fails Owner9 at `:341`, the intermittent no-answer line. It proves nothing until (9) is stable.
   
   In those control runs, the real mark of (9) was answered within about 13 s five times out of seven.
   
   Job (D) at cf580425 died when its launcher hit the 3600 s tool limit. Its log `rt5c-controls.full.log` shows two controls done:
   - `mm-vowner-sender-any` fails Owner7 at `marks_vowner_moveback_live_test.go:149: fan-out's refusal of the forged retire: not within 2m0s` (rc=1), `git diff --stat` logged.
   - `mm-vowner-skip-name-tag`: the same failure on Owner7.
   
   Launch long jobs with no tool deadline, and never edit launch5.sh while a job runs it.
7. Case (12): written by no one yet. MmListenerRig (the rig's listener worker; MmVmailE handed it over) is adding the listener's NATS identity and `markcheck/listener.go`: `StartListener(t, member, ListenerOptions{NoConsumerGrant})`, `MetricsURL()` and `Restart(t)`. My helpers go in `marks_vowner_listener_live_test.go` once that file compiles: PutLegacyInterest, OldRegistration and HoldReplies. Then the row's 23 controls, each already proven against its lowest test by mm-listener, as their case's runs.
8. Rules now in force: every pod go command through `podgo.sh` (one slot); vet a package once before a push; at most two remote runs in flight, chained `--sh` jobs; controls applied inside a job in the logged form above; base remote commits on the latest snapshot with my files copied in.
7. Before any push that changes markcheck: `podgo.sh go -C packages/envoy vet -tags natslive ./internal/fanout/markcheck/...` and the same with `natslive,markcheck_scaled`, each checked by its own exit status. Gazelle is the caller's. `nativeaccounts_test` gains one natslive file, and service's test imports `internal/logtest`.
