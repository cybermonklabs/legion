# Round 4, W4's test-claim rule at the candidate head

Candidate head `bc04f996d97c785ac1e430e0bfafa1e18fb64d72`, merge base `c2d5629723e750109bab17842fb8af5263079aa8`. Input: `claims-head.tsv` (220 rows). Output: `claims-classified.tsv` (the 7 input columns byte for byte, `cmp` clean, plus `class`, `carried_by`, `action`, `detail`; 220 rows and the header).

Of the 220 rows, 32 make a claim about what a test catches. 9 are carried by plants that already exist, 7 need only a new plant, 8 need only a restatement, and 8 need a mix. I wrote 15 plant patches under `claim-plants/` and 11 exact restatements (R1 to R11, below). Nothing was compiled or run. Each patch applies to the candidate's file with `patch --dry-run -p1`, and that is the only check made on them.

## Counts

| class | rows |
| --- | ---: |
| claim | 32 |
| observes | 105 |
| none | 83 |
| total | 220 |

| action (claim rows) | rows |
| --- | ---: |
| carried | 9 |
| plant | 7 |
| restate | 8 |
| carried+plant | 5 |
| carried+restate | 2 |
| carried+plant+restate | 1 |
| total | 32 |

By kind: of the 108 comments, 25 are claims and 83 are `none`. Of the 112 failure messages, 7 are claims and 105 are `observes`.

## How rows were classed

- **claim**: the text says what the test (or a named test or control) fails on, catches, tells apart, or cannot pass, or a failure message names, after its observed values, a defect it detects (the plan's small case: `window_size_check_test.go:68` is such a message). A sentence carried word for word from `main`, whose check the diff did not change, is `main`'s claim, not the diff's, and is named as such where it occurs (`missing_buckets_known_grant_test.go:120`, `session_relay_reply_session_test.go:182`'s "On main" paragraph). A carried sentence whose check the diff rewrote is in scope (`session_relay_reply_session_test.go:277`, where `requireNotAcknowledged` replaced the old reads).
- **observes**: a failure message that states observed and wanted values. Some add a reason for the wanted value ("the same message is refused however often it is sent"). Others give a control's or a guard's verdict on the run's proof ("so the count sees nothing", "so this test proved nothing about the bucket", `UNKNOWN: ...`). None of these names a defect the test catches.
- **none**: a comment that describes setup, a helper, a field, a value, or why a step is there.

## Claims, row by row

"Job" means a `-race` run in a `builds` Job. A plant whose catching test is in `cmd/listener` counts only by that run (l20). "Pod" means one `-race` run in the pod, `internal/bus`.

| file:line | carried by | new plant / restatement | catching test and failure text |
| --- | --- | --- | --- |
| api_test.go:3438 | - | R1 | a past per-subject failure that is a goroutine race, so it has no deterministic plant |
| api_test.go:3541 | c413-routes-api base, c413-routes-keep base | - | ...TheDeadline / ...WhateverItsKeep: "... sent [... notifications.legion.wake] while the route ran, want nothing"; the c413-routes-keep base also fails "status = 404, want 413" |
| api_test.go:3589 | c413-routes-api base | claim-api413-early-check-drops-header; R2a, R2b | ...WhateverIsLeftOfTheDeadline: "a publish within the bound but for its header, from a sender at its limit, its deadline live: status = 429, want 413 naming the server's max payload" (Job) |
| api_test.go:3825 | - | R3 | - |
| api_test.go:3829 | - | R4 | - |
| missing_buckets_known_grant_test.go:120 | controls/plant274 | claim-start-wait-holds-refused-read | TestAStartGoesOnAtOnceOverAKnownSessionBucketTheServerRefuses: "the wait took %s over a known-session bucket the server refuses, every other bucket there, want within 2s: the refusal ends the read" (Job) |
| relay_socket_fixture_test.go:508 | cleanup-raw584read-never, cleanup-raw584stop-never, cleanup-fragmentreader-never, cleanup-stalledsender-never | - | TestSocketCleanup*Never: the child prints "gave up waiting for <worker> within 10s, in the cleanup of a failed test" |
| relay_socket_live_test.go:554 | W6 live plant `plants/w6-live-unflushed-sub.patch`; w6-nonlive-unflushed-sub | - | natslive, hosted route: "a request on the other session's relay subject ... want no responders" |
| relay_socket_live_test.go:572 | - | claim-probe-all-three-steps-removed, as a live control | natslive, hosted route: TestAProbeOfASocketSessionReadsConnected "the socket forwarded the connection probe" |
| relay_socket_test.go:190 | w6-nonlive-unflushed-sub | - | TestARelaySocketRefusesASubjectAndAReplyItWasNotGranted: "want no responders" (Job) |
| relay_socket_test.go:224 | - | claim-probe-header-filter-removed, claim-probe-all-three-steps-removed | TestAProbeOfASocketIsNeitherForwardedNorAnswered: "a message carrying the probe's header under a relay receipt: the socket sent" / "the connection probe: the socket sent" (Job) |
| relay_socket_test.go:474 | 584 head arm (must pass) | M-584-drop, -lock, -ping, -stop (rebound from #7985) | ...ClosesWithinTheGrace: four give-up texts, listed under "Plants" (Job) |
| role_keep_test.go:374 | c413-routes-keep base | R5 | "a publish past the max payload to an unheld role with keep: false: status = 404, want 413 ..." |
| send_route_acceptance_test.go:441 | - | R6 | - |
| send_route_acceptance_test.go:501 | - | R7 | - |
| session_relay_reply_session_test.go:182 | 5200-reforge head, 5200-notfound head (must pass) | claim-reply-grant-admits-inboxes, claim-reply-forgery-any-session | as for :277 and :294 |
| session_relay_reply_session_test.go:277 | - | claim-reply-grant-admits-inboxes | TestAnotherSessionsDoneMovesNoFrameAndTheSessionIsStillDeliveredIt: "s1's done on s2's reply subject %s acknowledged s2's frame (seq %d) away" (Job) |
| session_relay_reply_session_test.go:294 | 5200-reforge head (must pass) | claim-reply-forgery-any-session | same test: "s1's done on %s, its own prefix carrying s2's frame token, acknowledged s2's frame (seq %d) away" (Job, with `ENVOY_TEST_GO_OVERLAY`) |
| startup_test.go:812 | controls/plant274 | - | TestTheListenerOpensV1AndPicksUpTheBucketItMayNotOpenYet: "gave up waiting for the listener test-machine to log \"envoy-listener /v1 open\"" (Job, with `ENVOY_TEST_GO_OVERLAY`) |
| test_build_test.go:41 | controls/plant274 | - | as for startup_test.go:812 |
| every_send_payload_test.go:331 | W1 plant-aftersub; W4 window-request-move-after-3ade2f48 | w1-plant-aftersub-rebound (W1's plant rewritten from the candidate) | TestEverySend...: "refused request subscribed before its size check: account num_inserts" (pod) |
| keeper_test.go:80 | - | claim-closeclient-keeper-stuck | TestARetainedPublishRefusalNamesTheHeaderItsOptionWrote: "gave up waiting for the NATS client to close and its stream keeper to end within 10s, in the cleanup of a failed test" (pod) |
| publish_physical_payload_test.go:366 | - | R8 | - |
| publish_physical_payload_test.go:396 | c5734-forward base; W4 Client-startStoredForward-drop-header-0e4ddd3c | claim-forward-check-after-subscribe-unended | TestAForwardPastThePhysicalLimitIsRefusedWhateverItsWindow: "the forwards' connection holds %d subscriptions after the refused forwards, %d before them; want them as they were" (pod) |
| publish_physical_payload_test.go:524 | c5701-rawwrite base; W4 Client-publishStoredRaw-drop-header-fca856de | - | "a cursor write one byte past the max payload under an ended context =" |
| publish_physical_payload_test.go:630 | c5701-window base; W4 window-send-drop-header-47a89f4d, -9cadd55b | - | "a window send one byte past the max payload at nats.go's pending limit =" |
| publish_physical_payload_test.go:698 | - | R9 | - |
| window_size_check_test.go:18 | c5701-request base (the refusal itself) | R10 | - |
| window_size_check_test.go:68 | - | R11 | - |
| window_size_check_test.go:71 | - | claim-request-check-after-subscribe-unended | TestAWindowRequestPastThePhysicalLimitIsRefusedBeforeItsHandshakeWait: "the connection holds %d subscriptions after the refused request, want %d: the refused request left an inbox subscribed" (pod) |
| window_size_check_test.go:75 | - | claim-send-deadline-read-after-write | TestAWindowSendWhoseDeadlinePassesDuringItsSizeCheckWritesNothing: "the stream holds %d messages on %s once it stored the marker, want the marker alone: the send past the window's deadline was written" (pod) |
| window_size_check_test.go:122 | - | claim-send-deadline-read-after-write | as for :75 |

The TSV's `detail` column gives each row's reason, and for each claim the sentence it covers.

### Why a plant or a restatement

- **Plant** where the claim names a product fault that one change produces and the named test then fails at a fixed text. Examples: the early check without the header, a check after the subscribe that leaves the inbox, the deadline read after the write, the relay that takes another session's reply, the keeper that never ends.
- **Restate** where no deterministic plant reaches the text, or where the test cannot tell the claimed mechanism from another one:
  - R1: the past failure it narrates is a goroutine race.
  - R3: a band outside its size is stopped by the `UNKNOWN` guards first.
  - R9: nats.go clears a stalled publish's pending entry, so the count need not move.
  - R10 and R11: the plan's small case, since W1's plant-aftersub passes `TestAWindowRequestPastThePhysicalLimitIsRefusedBeforeItsHandshakeWait`.
  - R6, R7 and R8: under a live context, nats.go's own refusal gives the same `ErrTooLarge` in the same words (`Client.refused`, nats.go:3741-3751), so these tests pass with the attributed check removed.
  - R2 and R5: sentences about the test's own control rows, which are plain reads of the count and the watch.
  - R4: the only plant would change the test's own band size, and would run only in a Job.

## Plants (`claim-plants/`)

Each file is a unified diff against the candidate (`a/` and `b/` = `packages/envoy/...`). All 15 pass `patch --dry-run -p1` against the candidate's files, read with `git show bc04f996:<path>`.

| patch | sha256 | changes | catching test: failure text | run |
| --- | --- | --- | --- | --- |
| claim-api413-early-check-drops-header.patch | 67bad730e67f72dd0f27a82c95ba1b1523acf2eb35717ec11a650debfe577bf0 | internal/bus/nats.go `tooLargeUnder` stops adding the Nats-Msg-Id header's size | TestAMessageNATSCannotTakeWholeIs413BeforeTheBusIsAskedWhateverIsLeftOfTheDeadline: "a publish within the bound but for its header, from a sender at its limit, its deadline live: status = 429, want 413 naming the server's max payload" | cmd/listener, Job |
| claim-start-wait-holds-refused-read.patch | 72a73006537204ce18f0336592a3bb83881037fd97c3edf8f89a17850bf7fac5 | cmd/listener/missing_buckets.go: the start's wait reads the known-session bucket and, when the read is refused, waits 10 s | TestAStartGoesOnAtOnceOverAKnownSessionBucketTheServerRefuses: "the wait took ... want within 2s: the refusal ends the read" | cmd/listener (in process), Job |
| claim-probe-header-filter-removed.patch | fe197564fb5ec4a1ec946125e851e8ce1210ddb815f48d90038a5ed0861fd4a8 | relay_socket.go `forward` without the probe header's filter | TestAProbeOfASocketIsNeitherForwardedNorAnswered: "a message carrying the probe's header under a relay receipt: the socket sent" | cmd/listener, Job |
| claim-probe-all-three-steps-removed.patch | 9e4cae666475b26c4a4fd8e5a3afff2b2e4f42415cf7e696e4ca9f4f2ad25833 | `forward` without the header filter, the stray reply filter and the edge's rule | TestAProbeOfASocketIsNeitherForwardedNorAnswered: "the connection probe: the socket sent"; live control for TestAProbeOfASocketSessionReadsConnected: "the socket forwarded the connection probe" | Job; live on step 2's hosted route |
| M-584-drop.patch | 119a4cafdc353f37b41ea04618f73bcd3a63bf99efe10edcf31b5424059c089a | after a failed close write, `end` drops the connection on the sockets' clock (prints `FORCED M-584-drop`) | ...ClosesWithinTheGrace/a_revoke: "gave up waiting for the client's read to end, with the frame's write still held" | Job |
| M-584-lock.patch | cc08fc2e1dc2ab7bcf6ebab4ea63702e11654362cc1d04d1b94a69d4ee84b7fe | `end` takes the data writers' lock | a_revoke: "gave up waiting for the socket's close write" | Job |
| M-584-ping.patch | db2e1ef1478dd7691fb8aed1dd91fef881a54b9a77ce197ca7a48535f902098d | `ping` writes in line | a_revoke: "gave up waiting for the socket's next check, armed once the first one's work has returned" | Job |
| M-584-stop.patch | 12f49a4ec6eff8615ae02a82aaf135e6359c3c3dc36c27a8c83666d2195f3164 | `stop` waits for each socket's pump | the_listener's_stop: "gave up waiting for the listener's stop to return, with the frame's write still held" | Job |
| claim-reply-grant-admits-inboxes.patch | 74f98cb60e87f76856c688225165f15d08e4b0cfcbc9ba73e8ff40f909f9f3b4 | test side: s1's rendered grant also publishes `_INBOX.>` | TestAnotherSessionsDoneMovesNoFrameAndTheSessionIsStillDeliveredIt: "s1's done on s2's reply subject ... acknowledged s2's frame (seq N) away" | Job |
| claim-reply-forgery-any-session.patch | 61ef2d2185a3a9baf896ca4e3dd340071531c30740f6ef7fdfffbc8f5ea21309 | session_relay.go `onReply` moves a frame whatever session the reply names | same test: "s1's done on ..., its own prefix carrying s2's frame token, acknowledged s2's frame (seq N) away" | Job, with `ENVOY_TEST_GO_OVERLAY` (child listener) |
| claim-forward-check-after-subscribe-unended.patch | 9aaf3c1bf6feec9cd59f6d80f3a8d9c93faeb1895eb30b2d264062204f719935 | nats.go `startStoredForward`: the size check after `SubscribeSync`, with the inbox left subscribed | TestAForwardPastThePhysicalLimitIsRefusedWhateverItsWindow: "the forwards' connection holds N subscriptions after the refused forwards, M before them; want them as they were" | pod |
| claim-request-check-after-subscribe-unended.patch | ab0fb98492c26a6881583141a65ce8e2bdb0cc1ed91632ec63f5d7aaf67d20f7 | async.go `request`: the size verdict after `ChanSubscribe`, with the inbox left subscribed | TestAWindowRequestPastThePhysicalLimitIsRefusedBeforeItsHandshakeWait: "the connection holds N subscriptions after the refused request, want M: the refused request left an inbox subscribed" | pod |
| claim-send-deadline-read-after-write.patch | 3948a020d6e9b791f35130439627027c7e883e2df5b4b6f909ef1c43e2bc1dcd | async.go `send`: the deadline read after the size read moved after `sendJetStream` | TestAWindowSendWhoseDeadlinePassesDuringItsSizeCheckWritesNothing: "the stream holds 2 messages on ... want the marker alone: the send past the window's deadline was written" | pod |
| claim-closeclient-keeper-stuck.patch | d0e983648480314f55fe25fc001b81e52c45d45d1b07ab4d0853a4dffc3cf220 | keeper.go: the keeper never ends after a stop. publish_physical_payload_test.go: TestARetainedPublishRefusalNamesTheHeaderItsOptionWrote fails before its cleanup (`FORCED` text) | that test: exit 1 with "gave up waiting for the NATS client to close and its stream keeper to end within 10s, in the cleanup of a failed test", about 10 s after its body; `main`'s `closeClient` waits for the shared give-up instead | pod |
| w1-plant-aftersub-rebound.patch | b460fc1cc9b344fb4b2c0d9f09c119a98a3222e3c47361929fe91b86ca31d7d2 | W1's plant-aftersub on the candidate: `ChanSubscribe` before the size verdict, with `_ = inboxSub.Unsubscribe()` on both returns | TestEverySendRefusesAMessagePastTheMaxPayloadBeforeItWaitsOrReadsItsContext: "refused request subscribed before its size check: account num_inserts" | pod |

Notes on the plants:

- The M-584 patches are #7985's controls of the same names (`/legion/scratch/tmp/t2/ctlrt.iI3b/socket-8ffb3ccd-h2-evidence-80eb8a1d0df5-tar-gz/inputs/packet/patches/H2/control-M-584-*.patch`). They are rebound to the candidate's `relay_socket.go` and keep their `FORCED` prints. Their failure texts come from that packet's `controls.json` and match the candidate's wait names (relay_socket_test.go:527, :584, :608 and :616). The comment at relay_socket_test.go:474 names them, and no manifest of this issue lists them.
- W1's `plant-aftersub/async.go` differs from the candidate's `async.go` in three comment blocks besides its change (the candidate's lines 142-144, 220-227 and 468-469). By W4's rule ("differs from the head's file by more than its one change") it fails the list until it is rewritten. `w1-plant-aftersub-rebound.patch` is that rewrite. `plant-hdr` and `plant-sizefirst` have the same drift but carry none of these claims.
- `controls/plant274` replaces `internal/session/known_jetstream.go` and adds `internal/bus/plant_export.go`. The candidate's `known_jetstream.go` differs from the plant's copy only in the planted return, and `clientOwning` and `jetStreamWait` exist at the candidate (denials.go:326, nats.go:1950). Its `overlay.json` keys name `/legion/scratch/tmp/i8446-ws-step4`, so they must be rewritten for the run tree. Its one recorded run (`plant274/plant.log`) was a pod run without `-race`, so it counts as no catch until its Job run.
- Plants that reach a child listener need `ENVOY_TEST_GO_OVERLAY`: `claim-reply-forgery-any-session` and plant274. The non-live socket tests run the socket in process. The live controls run listener binaries on the hosted route, so `claim-probe-all-three-steps-removed` and W6's live plant must be in the tree that route builds, as step 2's wrongsub control was.
- The W4 rows named above (`Client-startStoredForward-drop-header-0e4ddd3c`, `Client-publishStoredRaw-drop-header-fca856de`, `window-send-drop-header-47a89f4d` and `-9cadd55b`, `window-request-move-after-3ade2f48`) are at `3bd920b6` with test `TBD`. They must be generated again at the candidate. The TSV's detail column names the test and text each must fail.

## Restatements

Each block is the candidate's text, then its replacement. Line numbers are the candidate's. Each old block was checked line by line against `git show bc04f996:<path>`. The working copy at `/legion/workspaces/cybermonklabs/legion/infra-8446` no longer equals the candidate (see the last section), so apply these by text, not by its line numbers. The new comment lines keep the files' 100-column wrap; the two 101-column lines in R2b are the candidate's own, unchanged.

### R1: cmd/listener/api_test.go:3444-3453 (subjectWatch)

Old:
```go
// The watch takes every subject of the test's account through one subscription and picks out the
// watched ones and the control itself here. nats.go runs each subscription's handler on a
// goroutine of its own (nats.go v1.55.0 waitForMsgs), so a subscription per subject ordered
// nothing: the control's handler could record it before an earlier session read or wake was
// recorded, and a row then missed what its route sent, which the next row was charged with. One
// subscription has one queue and one goroutine, in the order the server delivered, and the server
// hands one connection's messages on in the order it took them, so the control comes after
// everything that connection published before it. The subscription keeps every message it is
// handed (no pending limit), and through fails, naming the count, if nats.go dropped any: a watch
// that lost a message cannot say nothing reached its subjects.
```
New:
```go
// The watch takes every subject of the test's account through one subscription and picks out the
// watched ones and the control itself here. nats.go runs each subscription's handler on a
// goroutine of its own (nats.go v1.55.0 waitForMsgs), so the handlers of separate subscriptions
// would record the control in no fixed order with the messages published before it. One
// subscription has one queue and one goroutine, in the order the server delivered, and the server
// hands one connection's messages on in the order it took them, so the control comes after
// everything that connection published before it. The subscription keeps every message it is
// handed (no pending limit), and through fails, naming the count, if nats.go dropped any: a watch
// that lost a message cannot say nothing reached its subjects.
```

### R2a: cmd/listener/api_test.go:3605-3608

Old:
```go
// (noWakeAndNothingWatched says what it catches). Beside each row's spent half, a short message
// under the same spent deadline is the bus-unavailable 503 with Retry-After: 1 and is not recorded
// too_large: it fits whether or not the read of the limit answers, and its spent bus work is the
// 503, so the early check answers only the size.
```
New:
```go
// (noWakeAndNothingWatched says what it catches). Beside each row's spent half, a short message
// under the same spent deadline must be the bus-unavailable 503 with Retry-After: 1, not recorded
// too_large: it fits whether or not the read of the limit answers, so its bus work under the spent
// deadline answers it.
```

### R2b: cmd/listener/api_test.go:3624-3637

Old:
```go
// The band the early check leaves is a message within the bound until the route adds its sender
// stamp (senderStamp), which the check before each send (bus checkEnvelopePayload) refuses. A
// publish of one is 413 with no wake report and nothing on the watched subjects: the topic publish
// reports no wake, and the stamp reads the session bucket only for a sender its cache misses. A send
// of one to a stopped session is 413 only after the route's own work for it: the watch must see the
// session read and the wake report, which show the message passed the early check, and nothing on
// the target's subjects, which shows the publish sent nothing. Each band message is sized, under the
// idempotency key its request sends, to be within the bound without the stamp and one byte past it
// with, so a message outside the band fails the row: a smaller one is published, a larger one is
// refused before the route's reads.
//
// The control is the first three rows with a message within the max payload and a live deadline:
// each is published, and the same count and the same watch see each go out, so a count or a watch
// that could not see a request cannot pass the refusals.
```
New:
```go
// The band the early check leaves is a message within the bound until the route adds its sender
// stamp (senderStamp), which the route's publish refuses: under a live deadline this test does not
// tell the bus's check before each send (checkEnvelopePayload) from nats.go's own refusal. A
// publish of one is 413 with no wake report and nothing on the watched subjects: the topic publish
// reports no wake, and the stamp reads the session bucket only for a sender its cache misses. A send
// of one to a stopped session is 413 only after the route's own work for it: the watch must see the
// session read and the wake report, which show the message passed the early check, and nothing on
// the target's subjects, which shows the publish sent nothing. Each band message is sized, under the
// idempotency key its request sends, to be within the bound without the stamp and one byte past it
// with, and the test fails UNKNOWN when the text it solves is not (bandText, stampBand).
//
// The control is the first three rows with a message within the max payload and a live deadline:
// each must be answered 200, with at least one message counted on the listener's connection and
// at least one watched subject seen while its route ran.
```

### R3: cmd/listener/api_test.go:3825 (two tabs of indent)

Old:
```go
t.Errorf("%s sent %v while the route ran, want the session read and the wake report: without them the 413 is the route's early check, and the message is not in the band", sendBandName, sent)
```
New:
```go
t.Errorf("%s sent %v while the route ran, want the session read and the wake report", sendBandName, sent)
```

### R4: cmd/listener/api_test.go:3829 (three tabs of indent)

Old:
```go
t.Errorf("%s sent %v while the route ran, including %s: the message was published", sendBandName, sent, subject)
```
New:
```go
t.Errorf("%s sent %v while the route ran, including the target's subject %s, want none of the target's subjects", sendBandName, sent, subject)
```

### R5: cmd/listener/role_keep_test.go:380-382

Old:
```go
// says what it catches). The control is a short publish with keep: false to the same role, the 404
// and its wake report, which the same watch sees, so a watch that could not see the route's sends
// cannot pass the refusals.
```
New:
```go
// says what it catches). The control is a short publish with keep: false to the same role: it must
// be the 404, and the same watch must see its wake report.
```

### R6: cmd/listener/send_route_acceptance_test.go:447-456 (the paragraph as it stands on `main`)

Old:
```go
// The two answers that must not be swept into that 503 are asserted in the same test, against the
// same live bus: an envelope past the server's max payload is still the caller's own 413, which
// the route's early check answers first (refuseTooLargeToPublish), and a subject NATS does not
// accept is still a 400, neither carrying Retry-After, since retrying either sends the same bytes
// to the same refusal. The invalid subject is reached through the publish route, not the send
// route: a send's subject is built from target_session, and a target that would make an invalid
// agent subject is first read from the session bucket, where nats.go refuses the key and the route
// answers 404 before the bus ever sees the subject. A publish's topic goes to the bus as written,
// so `notifications..x` clears the handler's prefix checks and is refused by the bus's own subject
// check (bus.ErrInvalidSubject).
```
New:
```go
// The two answers that must not be swept into that 503 are asserted in the same test, against the
// same live bus: an envelope past the server's max payload is still the caller's own 413, and a
// subject NATS does not accept is still a 400, neither carrying Retry-After, since retrying
// either sends the same bytes to the same refusal. The invalid subject is reached through the
// publish route, not the send route: a send's subject is built from target_session, and a target
// that would make an invalid agent subject is first read from the session bucket, where nats.go
// refuses the key and the route answers 404 before the bus ever sees the subject. A publish's
// topic goes to the bus as written, so `notifications..x` clears the handler's prefix checks and
// is refused by the bus's own subject check (bus.ErrInvalidSubject).
```

### R7: cmd/listener/send_route_acceptance_test.go:501-504 (one tab of indent on each line)

Old:
```go
// An envelope past the server's max payload: the route's early check reads the limit the
// connection advertises and answers the caller's own 413 before the bus is asked
// (refuseTooLargeToPublish); nats.go's refusal, which the bus reports as bus.ErrTooLarge,
// answers it only where that read did not. Either way it is not a bus that did not answer.
```
New:
```go
// An envelope past the server's max payload is the caller's own 413, not a bus that did not
// answer, whether the route's early check (refuseTooLargeToPublish) or the send's own refusal
// (bus.ErrTooLarge) answers it: this row does not tell the two apart.
```

### R8: internal/bus/publish_physical_payload_test.go:366-370

Old:
```go
// A raw stored publish weighs its message, the data with every header it carries, against the max
// payload its connection advertises before its send (publishStoredRaw, checkEnvelopePayload). The
// Nats-Msg-Id a msgID gives PublishRetained is one of those headers, so data that fits the limit
// alone, pushed past it by the header, is refused and named with the header, as the listener's 413
// answer carries it.
```
New:
```go
// Data that fits the max payload its connection advertises alone, pushed past it by the
// Nats-Msg-Id a msgID gives PublishRetained, is refused ErrTooLarge and named with the header, as
// the listener's 413 answer carries it. Under a live context nats.go's own refusal names the same
// size in the same words (Client.refused), so this row does not tell it from the raw stored
// publish's check before its send (publishStoredRaw, checkEnvelopePayload).
```

### R9: internal/bus/publish_physical_payload_test.go:698 (two tabs of indent)

Old:
```go
t.Errorf("nats.go holds %d publishes waiting for their acknowledgement after the refused send, want %d: the refused send was handed to nats.go", pending, pendingLimit)
```
New:
```go
t.Errorf("nats.go holds %d publishes waiting for their acknowledgement after the refused send, want %d", pending, pendingLimit)
```

### R10: internal/bus/window_size_check_test.go:18-22

Old:
```go
// A window's request past the max payload answers ErrTooLarge before it subscribes its reply
// inbox: a reconnect's handshake that begins after that subscribe holds the request's pre-send
// state read (observeToSend) until the request's deadline, which an earlier size check does not
// meet. The seam that runs right after the subscribe holds the handshake there, so a request that
// subscribes first answers ErrUnavailable, and one refused first never reaches the seam.
```
New:
```go
// A window's request past the max payload answers ErrTooLarge without reaching requestSubscribed,
// the seam that runs right after its reply inbox's subscribe, and leaves the connection holding
// the subscriptions it held before. A reconnect's handshake that begins after that subscribe holds
// the request's pre-send state read (observeToSend) until the request's deadline, and the seam
// holds such a handshake. A size check moved between the subscribe and the seam, which ends its
// inbox on its refusal, passes this row: the window-request cell of
// TestEverySendRefusesAMessagePastTheMaxPayloadBeforeItWaitsOrReadsItsContext reads the account's
// count of subscriptions across the refusal.
```

### R11: internal/bus/window_size_check_test.go:68 (two tabs of indent)

Old:
```go
t.Error("a window request past the max payload subscribed its reply inbox before refusing the message")
```
New:
```go
t.Error("a window request past the max payload reached requestSubscribed, the seam after its reply inbox's subscribe, before it answered")
```

No restatement touches a manifest's recorded text. The recorded texts are at api_test.go:3524, role_keep_test.go via refusedTooLarge, window_size_check_test.go:65 and publish_physical_payload_test.go:474, :610 and :695.

## What the parent still has to do

- Add rows to `mutations.tsv` for the 15 patches and for plant274, with the head, the file hashes, the test and its text. Time the first one.
- Name two live controls in the manifest: W6's `w6-live-unflushed-sub` (relay_socket_live_test.go:554) and `claim-probe-all-three-steps-removed` (relay_socket_live_test.go:572). Each runs once on step 2's hosted route at the final head.
- Before the c413 rows count, create their base commits, which are pending in `ctlrebuild/params.dryrun.txt`. Their recorded text is the status line. The watch's line that carries api_test.go:3541 is read from the same base log.

## Not done, and not sure

- Nothing was compiled, vetted, formatted or run. That follows the contract. The failure texts are read from the candidate's source, and for M-584 from #7985's `controls.json`.
- Points I reasoned through but did not run:
  - `claim-probe-all-three-steps-removed` leaves `stray`, `withhold`, `endUnknownNaks` and possibly `edgeFrameVerdict` without a caller. Go does not reject an unused function.
  - `claim-closeclient-keeper-stuck` blocks the keeper with `select {}` after a stop, so `Client.Close` never returns.
  - The request and send plants redeclare `err` with `:=` next to a new variable.
- `claim-start-wait-holds-refused-read` stands in for "waits a refused read out for its whole ten-second bound": it reads the bucket once and, when the read is refused, waits 10 s on the wait's clock. It does not make a JetStream request wait out its own timeout. The 2 s assertion cannot tell the two apart.
- The 500 ms windows of `TestAProbeOfASocketIsNeitherForwardedNorAnswered` (`client.none`) are the test's own. `claim-probe-header-filter-removed` and the non-live use of `claim-probe-all-three-steps-removed` count on the forwarded frame reaching the client inside them. I have no timing record for that.
- Outside this rule, two places break the comment rule. api_test.go:3594-3597 says in the past tense what a refusal "answered" (c413-routes-api's base carries its content). The "On main" paragraph at session_relay_reply_session_test.go:196-201 is `main`'s text. I left both alone.
- The working copy moved past the candidate while I worked. At the end, `git diff --numstat bc04f996 -- packages/envoy` lists `cmd/listener/relay_socket_test.go` (+13 -5), `internal/bus/every_send_payload_test.go` (+31 -1) and `internal/bus/BUILD.bazel` (+1). In `relay_socket_test.go`, a new doc comment on `TestARelaySocketRefusesASubjectAndAReplyItWasNotGranted` ends "Control: the replica also subscribes the other session's relay subject ... with no flush of its own; the row fails naming the subscription the server lists". That is a new claim, and the server-list check now runs before the request. If this reaches the next head, the claim listing must cover it, and w6-nonlive-unflushed-sub's recorded text would be "the server lists", no longer "want no responders". This report covers the candidate only.
- One step left the contract's paths: checking the old blocks wrote one temporary file under `/tmp`, which I deleted at once. My scratch copies under `claim-plants/.work/` and the column file `claim-plants/.map.tsv` are deleted too. `claim-plants/` now holds only the 15 patches.

## The claim plants as mutation rows (`claim-mutations.py`)

`/legion/scratch/tmp/i8446/r4/claim-mutations.py <head>` turns each single-file patch in `claim-plants/` into one `claim-plant` row of `data/mutations.tsv` and one mutant under `mutations/<id>/<basename>`. I ran it once at `bc04f996d97c785ac1e430e0bfafa1e18fb64d72` into a scratch controls dir, and it wrote the 14 rows below. The real `data/mutations.tsv` is untouched: its sha256 is `2167197b494a63b69143890e8a24a589a34143566888b07b6785e4c2bab9342b` before and after.

Run: `python3 /legion/scratch/tmp/i8446/r4/claim-mutations.py <head> [--controls DIR] [--repo DIR] [--plants DIR]`. The defaults are the real controls tree, the issue's workspace and `claim-plants/` next to the script. A run without `--controls` writes the real table and the real `mutations/`.

What it does:

- It refuses a head that is not 40 hex or that is not a commit of the repository.
- It reads `data/mutations.tsv` as Go's `encoding/csv` reads a tab table, and checks the header against w4mut's 13 columns. It also checks that writing the parsed rows back gives the same bytes, and stops if not, so it never rewrites a row it does not own. It then writes the table as w4mut's `writeRows` does: Go's quoting rules, `\n` line ends, through a staged file and a rename.
- It skips `claim-closeclient-keeper-stuck` because that patch changes two files (`keeper.go` and `publish_physical_payload_test.go`); it goes to the control manifest. plant274 is not in `claim-plants/`.
- For each other patch it checks three things before any write:
  - The named test function exists in the test file at the head.
  - The source fragments that the failure text is built from are still there.
  - The patch applies to `git show <head>:<file>` with `patch --batch --forward --fuzz=0 --reject-file=-`. An offset is allowed and printed. Fuzz or a failure stops the run.
- Only when every row is ready does it write the mutants and then add or replace each row by id. Other rows keep their place and bytes.
- Ids are `claim-<patch name>`, with no second `claim-`: `claim-M-584-drop`, `claim-w1-plant-aftersub-rebound`.
- `line` is the first head line that the mutant replaces or deletes, or the line that inserted lines now go before.
- `outcome` is empty.
- `failure_text` is the fixed prefix of what the test prints: the text up to the first value the plant does not fix. The text after `file.go:NN:` is the part that counts.
- The one row whose plant must reach the child listener build through `ENVOY_TEST_GO_OVERLAY` has `child` at the head of its `change`: `claim-reply-forgery-any-session`.

### Evidence from the scratch run

Scratch dir: `/legion/scratch/tmp/claim-mutations-scratch.JLn0K5`, made with `mktemp -d`; it can be deleted by that exact path.

- First run: 14 rows written, no offsets, 42 rows in all (the 28 rows that were there and the 14 new ones). The closeclient patch was skipped as a two-file arm.
- `head -29` of the scratch table compared with `cmp` against the real table: the header and the 28 existing rows are byte-identical.
- A second run replaced the 14 rows by id and printed "the table is unchanged".
- For each mutant, `diff -u` against `git show bc04f996:<file>` is byte-identical to its patch.
- Wrong input: `bc04f996` (short) exits 1 with "is not a 40-hex commit". Head `3bd920b6` exits 1 with "claim-api413-early-check-drops-header.patch does not apply at fuzz 0 ... Hunk #1 FAILED at 3844". The table's sha256 is unchanged after both, and no mutant was written.

The rows. Full values are in `<scratch>/data/mutations.tsv`. Every row has head `bc04f996d97c…`, kind `claim-plant` and an empty outcome.

| id | file:line | file / mutant / test-file sha256 (first 12) | test | failure_text | change |
| --- | --- | --- | --- | --- | --- |
| claim-M-584-drop | cmd/listener/relay_socket.go:69 | 1b765faa43d8 / e16fe2101920 / 814463a661db | TestARelaySocketWhoseClientReadsNothingClosesWithinTheGrace | testwait: TestARelaySocketWhoseClientReadsNothingClosesWithinTheGrace/a_revoke: gave up waiting for the client's read to end, with the frame's write still held | #7985's M-584-drop: after a failed close write, end drops the connection on the sockets' clock (prints FORCED M-584-drop) |
| claim-M-584-lock | relay_socket.go:69 | 1b765faa43d8 / 08bcc0ae683c / 814463a661db | same | testwait: ...WithinTheGrace/a_revoke: gave up waiting for the socket's close write | #7985's M-584-lock: end takes the data writers' lock before its close write (prints FORCED M-584-lock) |
| claim-M-584-ping | relay_socket.go:69 | 1b765faa43d8 / e3fe6c094cb9 / 814463a661db | same | testwait: ...WithinTheGrace/a_revoke: gave up waiting for the socket's next check, armed once the first one's work has returned (at least 1 timers armed on the fake clock) | #7985's M-584-ping: ping writes in line on the watch's goroutine (prints FORCED M-584-ping) |
| claim-M-584-stop | relay_socket.go:69 | 1b765faa43d8 / 050d0fc2a93b / 814463a661db | same | testwait: ...WithinTheGrace/the_listener's_stop: gave up waiting for the listener's stop to return, with the frame's write still held | #7985's M-584-stop: stop waits for each socket's pump (prints FORCED M-584-stop) |
| claim-api413-early-check-drops-header | internal/bus/nats.go:3847 | 08e7cafe995a / 7df5ed7b4d32 / 6b8e319376ff | TestAMessageNATSCannotTakeWholeIs413BeforeTheBusIsAskedWhateverIsLeftOfTheDeadline | a publish within the bound but for its header, from a sender at its limit, its deadline live: status = 429, want 413 naming the server's max payload | tooLargeUnder stops counting the Nats-Msg-Id header, so the header band reaches the sender limit's 429 |
| claim-forward-check-after-subscribe-unended | internal/bus/nats.go:4724 | 08e7cafe995a / 2f3c16a42c6e / 41d800609a89 | TestAForwardPastThePhysicalLimitIsRefusedWhateverItsWindow | the forwards' connection holds | startStoredForward checks the size after SubscribeSync and returns without ending the inbox |
| claim-probe-all-three-steps-removed | relay_socket.go:718 | 1b765faa43d8 / 5d685f77ae75 / 814463a661db | TestAProbeOfASocketIsNeitherForwardedNorAnswered | the connection probe: the socket sent | forward keeps none of the probe header's filter, the stray reply filter and the edge's rule; the same plant is the live control of TestAProbeOfASocketSessionReadsConnected on the hosted route |
| claim-probe-header-filter-removed | relay_socket.go:718 | 1b765faa43d8 / 90e38c49f7a4 / 814463a661db | TestAProbeOfASocketIsNeitherForwardedNorAnswered | a message carrying the probe's header under a relay receipt: the socket sent | forward drops the probe header's filter, so a probe-header message under a relay receipt is forwarded |
| claim-reply-forgery-any-session | cmd/listener/session_relay.go:3364 | 8f218116c41c / 2c2a9b2644ef / 988bc642fe62 | TestAnotherSessionsDoneMovesNoFrameAndTheSessionIsStillDeliveredIt | s1's done on | child: onReply moves a frame whatever session the reply names; ENVOY_TEST_GO_OVERLAY must carry the overlay into the envoy-listener build |
| claim-reply-grant-admits-inboxes | cmd/listener/session_relay_reply_session_test.go:60 | 988bc642fe62 / e28a9086ee9d / 988bc642fe62 | same | s1's done on s2's reply subject | test side: s1's rendered grant also publishes _INBOX.>, so its done on s2's reply subject reaches the relay |
| claim-request-check-after-subscribe-unended | internal/bus/async.go:533 | 9513a75a80cd / f06e654b0a0e / d84a3ec184d8 | TestAWindowRequestPastThePhysicalLimitIsRefusedBeforeItsHandshakeWait | the connection holds | window.request checks the size after ChanSubscribe and returns without ending the inbox |
| claim-send-deadline-read-after-write | internal/bus/async.go:250 | 9513a75a80cd / c65ed38f72ee / d84a3ec184d8 | TestAWindowSendWhoseDeadlinePassesDuringItsSizeCheckWritesNothing | the stream holds | window.send reads its deadline after the size read only once sendJetStream has written the message |
| claim-start-wait-holds-refused-read | cmd/listener/missing_buckets.go:382 | dee950440a37 / 180d5aca0a00 / 75cdbd3a98bf | TestAStartGoesOnAtOnceOverAKnownSessionBucketTheServerRefuses | the wait took | the start's wait reads the known-session bucket and, when the read is refused, waits 10 s; the wait's 2 s bound must fail it |
| claim-w1-plant-aftersub-rebound | internal/bus/async.go:533 | 9513a75a80cd / a459053cca67 / 377610d193d8 | TestEverySendRefusesAMessagePastTheMaxPayloadBeforeItWaitsOrReadsItsContext | refused request subscribed before its size check: account num_inserts = | W1's plant-aftersub: window.request subscribes before its size verdict and ends the inbox on each refusal |

Several failure_text values are short because the first varying value comes early. Examples: "the wait took" (a duration follows), "s1's done on" (the forged subject follows), "the connection holds" (a count follows). Each prefix is printed by one message only in its test.

### M-584 texts against the working copy

The working copy's `relay_socket_test.go` keeps every wait name the four texts use: the AwaitArmed at :535, the close write at :592, the client's read at :616 and the stop at :624. The row names "a revoke" and "the listener's stop" are at :525 and :540; `t.Name` turns them into `a_revoke` and `the_listener's_stop`. On the candidate the same lines are :527, :584, :608 and :616. The formats are unchanged in the working copy:
- `testwait.go`: `"testwait: %s: gave up waiting for %s %s"`, where the trailing `%s` is "30s before the test binary's deadline", left out of the prefix.
- `clocktest.go`: `"%s (at least %d timers armed on the fake clock)"`.

Each row's anchors hold in the working copy as well; I checked all 14 against the working-copy files. All 15 patches pass `patch --dry-run --fuzz=0 -p1` there. The three `async.go` plants now land 1 to 2 lines lower, because the working copy's `async.go` comments grew. At the next head the script records the mutant from that head's own file, so the offsets show up only in its printout.

### Hazards

- **w4mut deletes these rows.** w4mut's `generateRows` writes `data/mutations.tsv` from its own generated rows alone (main.go:114-162). A later `w4mut` generation therefore drops every `claim-plant` row. Run `claim-mutations.py` after each `w4mut` generation, or change w4mut to keep rows of other kinds.
- **No runner for these rows yet.** `w4mut -run <id>` finds a mutation only among its own generated ones (run.go:160-172), so it cannot run a `claim-plant` row. Each row needs its own command: the overlay of `mutations/<id>/<basename>` over its file, then `-race -run '^<test>$'`. A `cmd/listener` row runs in a builds Job, and `claim-reply-forgery-any-session` also needs `ENVOY_TEST_GO_OVERLAY`. The script writes no `overlay.json`, since the overlay's key is the run tree's path, which only the run knows.
- **`line` can point away from the planted site.** The four M-584 rows have line 69, the `"fmt"` import each adds. The planted site comes later in the file. For `claim-reply-grant-admits-inboxes`, difflib placed the three inserted lines before the `}` at :60 rather than after it, so the row says 60.
- **The run used Python.** It ran one Python process and git and patch subprocesses. Nothing was compiled or tested.
