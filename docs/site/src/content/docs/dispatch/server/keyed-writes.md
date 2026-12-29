---
title: Keyed writes
---
## Keyed writes

A keyed write takes an optional `Idempotency-Key` header that names the intent behind the write, the same on every retry of it until Dispatch stores a refusal, which only a new key gets past, and new for every new one.
On `/api/v1` a `PUT` and a `DELETE` take no key, being idempotent already.
A repeat that is answered from a stored answer does not run the handler again.
A refusal that the route's caller gate gives comes before the key is claimed, so Dispatch keeps nothing for it and judges a repeat under the same key again.
What a repeat answers on most routes, and when a kept answer is not replayed, is `IDEMPOTENCY_KEY_HEADER`'s description in [`dispatch-api-constants.ts`](https://github.com/cybermonklabs/legion/blob/main/packages/contracts/src/dispatch-api-constants.ts).

The privacy acknowledgement, `PUT /api/v2/projects/{key}/privacy-state/acks/{store}`, runs unkeyed: each retry must check again whether the revision it names is still the project's open privacy preparation, and a stored answer would skip that check.
A replay of a stored success of a command run's plan review or reversal checks ownership and visibility again and answers `GOING_PLAN_NOT_FOUND` or `GOING_RUN_NOT_FOUND` where a part has become hidden, because the stored answer could show it.
A replay of a saved issue create answers `404 NOT_FOUND` where the caller can no longer read the issue it made, or an issue that its `409 POSSIBLE_DUPLICATE` lists.
Once any project is private or is being made private, a saved refusal is replayed unchanged only where every issue key in it is an issue that the caller can read now.
Otherwise the repeat keeps the status, the headers and the `code`, and its `error` says that the saved refusal cannot be shown: a hidden issue, a missing one and other text shaped like an issue key, such as `SHA-256`, all answer this way, so a repeat does not tell them apart.
It carries no other member, except that a status change still lists in `changed` each issue it had changed that the caller can read, so an empty `changed` there does not say that nothing changed.
`422 KEY_REUSED` names the path of the earlier request, but while some project is private it says "another request" where that path is not the one just called, since it can name an issue that the caller no longer sees.
A `/api/v2` `PUT` that would change nothing is still held to the scopes and authorities of the write, so that it cannot tell a caller without them what the object holds.
Results-token keys belong to the CI job rather than the person its result entry names, because that person did not send the write.

Keep recipient-negotiation metadata outside a keyed array or `204`'s public stored answer because an older server replays the public columns verbatim.
An untouched legacy row of an array or a `204` has no saved audience, so a preferred replay must report that audience as unknown rather than invent recipients.
A session's comment create keeps the thread that the write made it follow (`joined_thread`) in its recovery point, so that a replay names the thread even where the first answer was lost.

After pushing a committed checkout, build the pinned rollback input and run `TestKeyedWriteRepresentationsSurviveTwoBuildsAndRollback` on the remote-test runner, not in an issue pod:

```sh
packages/envoy/scripts/build-dispatch-build.sh --commit 6cece6d2631cdcae657df24b08c873a9acc6e08d --out "$TMPDIR/dispatch-retry-rollback"
cd packages/envoy
DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" DISPATCH_RETRY_ROLLBACK_BUILD="$TMPDIR/dispatch-retry-rollback" go test -tags twobuild ./cmd/dispatch -run '^TestKeyedWriteRepresentationsSurviveTwoBuildsAndRollback$' -count=1 -v -timeout=15m
```

The runner needs that exact old Git object and the build script's release-floor tag, the pushed checkout and its Bun dependencies, Go, Bun, and an isolated test Postgres server with Dispatch's extensions.
A shallow checkout must fetch the history joining its head to the rollback commit and release-floor tag; fetching those two objects alone does not establish their ancestry.
Set `TMPDIR` to the runner's scratch directory and `LEGION_TEST_PG_DSN` to that test server; the command passes it through Dispatch's `DISPATCH_TEST_DATABASE_URL`.
Never use the sessions database or a production database.
Expected successful verbose output includes `rollback 6cece6d2631cdcae657df24b08c873a9acc6e08d: 20 intents retained exact 204/array bytes` and the named test's `PASS`.
This test does not race migration installation or simulate an older envelope writer settling after the newer process stops.
It runs no unfixed newer build as a negative control.

<<<<<<< base
Drain an early answer's unread body within the route's body limit because browsers such as WebKit and Firefox can send the whole upload before reading the answer and otherwise see a connection reset.
The drain does not wrap the outer service-token refusal.
A client that sends `Expect: 100-continue` can wait for permission before sending its body, so an early answer must leave a body unread that no layer has begun to read.
||||||| f6f9f244
A keyed handler runs independently of its client's cancellation and is counted in the server's background wait.
The request-key layer's deadlines, leases and takeover rules are defined in [`request_keys.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/request_keys.go).
A repeat is judged by the key's lease and the route's replay or recovery rules rather than assuming nothing was written.
A repeat while the first still runs is never spooled, so a retried upload is never written to disk while its first attempt runs:
its body is read off the connection and discarded, hashed on the way, and once it has arrived the key is read again and judged by that digest.
The first still running is `KEY_IN_FLIGHT`;
a different body is `KEY_REUSED`, whether the first has answered or not;
a first that answered meanwhile is judged by the route's replay and recovery rules;
one that committed and lost its answer is `KEY_COMMITTED` unless the route kept a recovery point, as the upload routes and Define do;
and one that gave the key up meanwhile is `KEY_IN_FLIGHT` with `Retry-After: 1`, whose retry runs the request.
An `Expect: 100-continue` repeat is `KEY_IN_FLIGHT` at once, with nothing read.
The key is claimed, and its answer recorded, on a context the client's leaving does not end, bounded at 10 s.

Command plan review and reversal require the person's own sign-in before Dispatch looks up a key.
Once admitted, review, reversal and replay recheck the current cookie session and membership without renewing or ending either.
Reversal also refuses any request body at that point, including JSON `null`.
These pre-key refusals do not echo the key.

A v1 agent upload whose complete body cannot establish its actor keeps ordinary keyed parser failures: a fresh parser `400` or `413` echoes the key and is stored, an identical retry replays it, and corrected bytes under that key receive `422 KEY_REUSED`.
Ordinary and discarded inspection apply the same complete request Content-Type, ordinary multipart byte and count eligibility, typed JSON and text-validity checks before establishing the actor.
An established wrong actor is refused before the key is claimed.
Without an established actor, a request cannot release a saved or recovered success or execute an upload.
A matching active request still receives `409 KEY_IN_FLIGHT`; a multipart temporary-file `5xx` releases its key so the same request can be tried again.

Every other answer Dispatch gives before it has read a request's body - `KEY_INVALID`, the closed-issue upload refusal, `LOGIN_CHANGED`, a refused path parameter, a refusal before decoding - is written only once the rest of the body has been read and discarded, never spooled, up to the route's limit listed below.
A browser that sends a whole upload before it reads the answer (WebKit, Firefox) otherwise met the connection's close as a reset and never saw the answer.
A body past the limit replaces that answer with `413 CAP_EXCEEDED` on v1 uploads, the v1 handoff write and both v1 round trips, or `413 REQUEST_TOO_LARGE` on other routes, and the connection closes;
a `401` is the one early answer that stands, since a caller nobody resolves is refused before any limit is judged.
The repeat-body read and early-answer drain enforce bounded waits; see [`request_keys.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/request_keys.go) and [`body_drain.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/body_drain.go) for their deadlines and connection-close behavior.
An `Expect: 100-continue` request answered early is never asked for its body: Dispatch sends no `100 Continue`, sends the answer and closes the connection.

Each item below names a status and code, then its meaning.

- The first answer, with `Idempotency-Replayed: ?1`

  When a repeat is answered by replaying a stored answer (with the same run named in `Dispatch-Going-Run` or none, method, route, path values, query, media type and body), the layer returns the stored status, headers and body without running the handler again.
  The stored headers leave out those of the first answer's connection (RFC 9110 section 7.6.1, [`hopheader`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/hopheader/hopheader.go)): `Connection`, each header it names, `Keep-Alive` and the other hop-by-hop headers, so the `Connection: close` of a first answer on a connection past its age (`maxConnAge`) does not close the connection that asks again, and a row that holds them is replayed without them.
  They leave out `Dispatch-Token-Expires` too: a key is its person's whichever of their credentials sends it, so a repeat's answer names the expiry of the personal token that sent the repeat, and none where the repeat presents no personal token.
  A repeat of an array or bodiless answer that sends the recipients preference gets the object described above instead, its audience read again from the stored event ids (`replayedWriteRecipients`, `deliverWriteAnswer`).
  Before replaying a saved issue create, Dispatch checks that the caller can still read the issue it made, or every issue a `409 POSSIBLE_DUPLICATE` lists, and otherwise answers `404 NOT_FOUND`.
  Once any project is private or is being made private, a saved refusal is replayed unchanged only where every issue key in it is an issue the caller can read now.
  Otherwise the repeat keeps the status, the headers and the `code`, and says in `error` that the saved refusal cannot be shown.
  It carries no other member, except that a status change still lists in `changed` each issue it had changed that the caller can read.
  An empty `changed` there does not say that nothing changed: an issue it leaves out may be hidden or could not be checked.
  A hidden issue, a missing one and other text shaped like an issue key, such as `SHA-256`, all answer this way, so a repeat does not tell them apart.
  The same request under a new key is judged again and says why it is refused.
  The issue lists of `PARENT_STATUS_CONFLICT` and `FOREIGN_CHILD_OPEN` first leave out each hidden issue.
  Before replaying a successful command plan review, Dispatch checks that the signed-in person still owns the run and can see every part of the saved plan, including the issue relationships it shows.
  If any part has become hidden, Dispatch answers `404 GOING_PLAN_NOT_FOUND` instead of sending the saved response.
  The first reversal receipt includes only rows whose issue and changed parent or blocker links the signed-in owner can see.
  Omitting a row from the receipt does not change how reversal runs.
  Before replaying a successful reversal, Dispatch checks that the person still owns the run and can see those targets for each row in the saved receipt.
  If all rows still pass, Dispatch replays the receipt unchanged, including an empty receipt.
  If a saved row cannot be verified against the recorded reversal or any of its targets is hidden, Dispatch answers `404 GOING_RUN_NOT_FOUND` without sending the saved receipt or its replay header.
  The replay checks leave the key and the original write unchanged.
  What a repeat answers on each route, and when a kept answer is not replayed, is `IDEMPOTENCY_KEY_HEADER`'s description in [`dispatch-api-constants.ts`](https://github.com/cybermonklabs/legion/blob/main/packages/contracts/src/dispatch-api-constants.ts).

- The first status with `ANSWER_NOT_KEPT`

  A repeat whose first answer Dispatch gives no copy of: one larger than the 1 MiB a key keeps, or one that holds a comment or a message that was deleted or a document version name a delete replaced.
  What a caller does with it - what a request that wrote made is read back, and a call that wrote nothing may be sent again under a new key - is `IDEMPOTENCY_ANSWER_NOT_KEPT`'s description in `packages/contracts/src/dispatch-api-constants.ts`.

- `409 KEY_IN_FLIGHT`, `Retry-After: 1`

  A repeat while the key's first request still runs (its lease renewed every 20 s while it does); nothing ran, and the caller asks again under the same key.
  A repeat once the lease has lapsed, 60 s after the last renewal, takes over a key whose holder died before it committed anything, and runs the request.

- `409 KEY_COMMITTED`, no `Retry-After`

  A repeat whose first request committed a write but whose answer was lost:
  its lease lapsed in flight, or it ended in a 5xx or a panic after committing (every transaction a keyed request commits that wrote a row marks the key's `committed_at` in that same transaction;
  a lock-only `SELECT … FOR UPDATE` marks nothing, and a COMMIT refused after the mark leaves none).
  The write landed and is not run again; there is no answer to replay, so the caller reads what it wrote.
  Also a repeat of a keyed `POST /api/v1/me/agent-tokens` or `POST /api/v2/me/agent-tokens` that minted, once that first request has finished, answer lost or not:
  the mint's answer carries the plaintext token, so it is never kept under the key, never replayed, and no second token is minted (a mint refused with a 4xx commits nothing, so its key is released and a repeat runs it again).

- `422 KEY_REUSED`

  The key was already used for a different request, and this request did not run.
  The message names that request's method and path.
  While some project is private, it says "another request" to every caller where the path is not the one just called, since the earlier path can name an issue that the caller no longer sees.
  A changed request needs a new key.

- `400 KEY_INVALID`

  The header is not 1 to 128 of those characters, or was sent twice.

- `409 LOGIN_CHANGED`

  The write names its presser in `Dispatch-Login` (every write the page makes does, `POST`, `PATCH`, `PUT` and `DELETE` alike) and its caller is someone else, or a credential no page presents.
  Only the browser's sign-in and a person's own token, acting for the person it names, press a write.
  A broker-issued token, the shared agent token and a service token are answered `409` (`refuseChangedLogin`, `pressesOnAPage`):
  nothing ran and the key was not read, so it is untouched.
  A caller that resolves to nobody (a lapsed cookie) gets the `401` of the route's caller gate instead, which answers it before this check, and a write without the header is not checked.
  The page drops every write that login pressed.

- `400 REQUEST_BODY_UNREADABLE`

  The keyed layer could not read the whole body, so the handler did not run and no key was claimed, and the same key may be sent again.
  [`request_keys.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/request_keys.go) (`readKeyedBody` and `keyedWrites`) defines which read failures use this refusal.

A 5xx but `503 CHECK_STATES_UNSETTLED`, a 401, a `403 ISSUE_CREATE_SCOPE_REQUIRED`, a 408 and a 429 are not stored:
the key is released and the next attempt runs the request again, unless the request had already committed a write.
A `403 ISSUE_CREATE_SCOPE_REQUIRED` wrote nothing, and the grant it lacked can be turned on while the key is kept, so a repeat under the same key creates the issue once the credential or the project's outage grant allows it.
Define is another exception, for a 5xx it answers once it has called its model: that 5xx is stored as its key's answer and replayed, so a repeat does not call the model again ([Define completion and recovery](/legion/dispatch/server/rewrite-and-define/#define-completion-and-recovery)).
A repeat of a write that committed can answer from its recovery point; if the key holds neither a recovery point nor an answer, the repeat answers `409 KEY_COMMITTED`.
`503 CHECK_STATES_UNSETTLED` is also stored by the layer (`storedAnswer` in `api/request_keys.go`): a `test` handoff whose wait for its issue's check states ran out, which recorded nothing (`POST /api/v1/issues/{key}/handoffs/{phase}` in the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/)), is Dispatch's verdict rather than an outage, so a repeat under the key, such as the one a client sends after its attempt fell silent, is answered that refusal again and never writes the handoff once the states settle later; the caller writes the handoff again under a new key.
`dispatch handoff-write` reports `CHECK_STATES_UNSETTLED` and exits 1 rather than retrying into a later settle.
This build's `test` handoff waits for nothing (the check states settler); the layer keeps the rule for a release whose handoff waits.
Four kinds of write that deliver to sessions keep their own recovery point beside the key, so a repeat of `POST /api/v1/agents/{session_id}/messages`, `POST /api/v1/broadcasts`, `POST /api/v1/issues/{key}/messages`, or a comment (`POST /api/v1/issues/{key}/comments`, `POST /api/v1/artifacts/{id}/comments`), and of the same paths under `/api/v2`, answers what it made as it stands now, under the first's `201`, however the first request ended, and puts on its way whatever delivery a dead process left owed;
a broadcast's repeat answers at once and sends what it owes behind the answer.
A comment's or an issue message's replay reads every member fresh and keeps from the first answer only its `advice`, `ask_waiting_on` and `people`, and only when that answer was a 2xx.
A session's comment keeps `joined_thread`, the thread the write made it follow, in its recovery point, so its replay names that thread even where the first answer was lost.
Neither send route takes a body `idempotency_key` any more.

The issue, project and agent upload routes (`POST /api/v1/issues/{key}/artifacts`, `/projects/{key}/artifacts` and `/agents/{session_id}/artifacts`, and the same paths under `/api/v2`) keep the artifact id and version number in their recovery point.
A repeat answers `201` with `Idempotency-Replayed: ?1` and the kept body byte for byte, or reads the stored artifact and version without write advice if the answer is unavailable.
A key committed before these routes kept recovery points still answers `409 KEY_COMMITTED` if its answer was lost and the key is within its 24-hour window.

Define (`POST /api/v1/definitions`, and the same path under `/api/v2`) keeps the definition's id in its recovery point, in the transaction that commits the definition ([Rewrite and Define](/legion/dispatch/server/rewrite-and-define/)).
A repeat answers `201` with `Idempotency-Replayed: ?1` and the current definition.
It starts no new definition or use, but can resume an unfinished model call if its process stopped.

A status change (`POST /api/v1/issues/{key}/status-change`) keeps a recovery point beside its key as well (see the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/)).
The recovery point and [`status_change.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/status_change.go) determine what a repeat writes and returns.

A delivery a dead process left owed is made whether anyone asks again or not.
Every write that delivers to sessions commits its attempt `pending` beside one delivery intent, and the outbox's relay sends that intent after the commit, on a context its client's cancellation does not reach.
An attempt a dead process left pending is sent by the relay of whichever process takes the publisher hold next, under its own attempt number and idempotency key, so the listener drops a frame that did land (see [Processes](/legion/dispatch/server/processes/)).
The delivery resume's pass (`api.RunDeliveryResume`, lease `delivery-resume`), once a minute across the processes whose roles include `worker`, sends no delivery attempt.
It clears the side questions whose wait of 60 seconds has ended without a send, hands the owed ones to its four send workers, at most 100 a pass and none after the pass's cutoff, and, while those sends run, settles `failed`, with its receipt, every owed attempt nothing can send:
a mention attempt whose comment no longer holds the mention (`not sent: the comment no longer mentions this target`) or whose document is no longer a project's (`not sent: the document is gone`), each checked again under its owner's lock so a comment that holds its mention again keeps its attempt owed.
A closed issue is not one of them: a message and a comment on a closed issue are delivered like any other, so an attempt stranded on an issue that closed under it is sent, not settled.
A document that is no longer a project's owns no receipt, so that settle fails and each pass logs one `level=ERROR msg="dispatch: settle an owed delivery nothing can send"` per such attempt, which stays pending until an operator restores its document or deletes its rows.
A pass starts no side-question send, settlement or statement once one interval has passed since it began, other than the record of a send that started, and a settlement the cutoff interrupts rolls back and leaves its attempt to a later pass.
A session send records a delivery attempt for its stored message; the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/) and [`message_delivery.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/message_delivery.go) define when it answers and how delivery continues.
A broadcast answers once its messages are committed, with its deliveries behind the answer.

The layer reads a keyed body before its handler runs, spooling at most the route's own limit:

- 26 MiB for the upload routes (`POST /api/v1/issues/{key}/artifacts`, `/projects/{key}/artifacts`, `/agents/{session_id}/artifacts`, and the same paths under `/api/v2`).

- 1,576,960 bytes for the handoff write (`POST /api/v1/issues/{key}/handoffs/{phase}`, `POST /api/v2/issues/{key}/handoffs`): six times the 256 KiB handoff body cap, plus 4 KiB.

- 6,292,480 bytes for the inline markdown round trip (`POST /api/v1/markdown/round-trip`): six times the 1 MiB document cap plus 1 KiB.
=======
A keyed handler runs independently of its client's cancellation and is counted in the server's background wait.
The request-key layer's deadlines, leases and takeover rules are defined in [`request_keys.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/request_keys.go).
A repeat is judged by the key's lease and the route's replay or recovery rules rather than assuming nothing was written.
A repeat while the first still runs is never spooled, so a retried upload is never written to disk while its first attempt runs:
its body is read off the connection and discarded, hashed on the way, and once it has arrived the key is read again and judged by that digest.
The first still running is `KEY_IN_FLIGHT`;
a different body is `KEY_REUSED`, whether the first has answered or not;
a first that answered meanwhile is judged by the route's replay and recovery rules;
one that committed and lost its answer is `KEY_COMMITTED` unless the route kept a recovery point, as the upload routes and Define do;
and one that gave the key up meanwhile is `KEY_IN_FLIGHT` with `Retry-After: 1`, whose retry runs the request.
An `Expect: 100-continue` repeat is `KEY_IN_FLIGHT` at once, with nothing read.
The key is claimed, and its answer recorded, on a context the client's leaving does not end, bounded at 10 s.

Command plan review and reversal require the person's own sign-in before Dispatch looks up a key.
Once admitted, review, reversal and replay recheck the current cookie session and membership without renewing or ending either.
Reversal also refuses any request body at that point, including JSON `null`.
These pre-key refusals do not echo the key.

A v1 agent upload whose complete body cannot establish its actor keeps ordinary keyed parser failures: a fresh parser `400` or `413` echoes the key and is stored, an identical retry replays it, and corrected bytes under that key receive `422 KEY_REUSED`.
Ordinary and discarded inspection apply the same complete request Content-Type, ordinary multipart byte and count eligibility, typed JSON and text-validity checks before establishing the actor.
An established wrong actor is refused before the key is claimed.
Without an established actor, a request cannot release a saved or recovered success or execute an upload.
A matching active request still receives `409 KEY_IN_FLIGHT`; a multipart temporary-file `5xx` releases its key so the same request can be tried again.

Every other answer Dispatch gives before it has read a request's body - `KEY_INVALID`, the closed-issue upload refusal, `LOGIN_CHANGED`, a refused path parameter, a refusal before decoding - is written only once the rest of the body has been read and discarded, never spooled, up to the route's limit listed below.
A browser that sends a whole upload before it reads the answer (WebKit, Firefox) otherwise met the connection's close as a reset and never saw the answer.
A body past the limit replaces that answer with `413 CAP_EXCEEDED` on v1 uploads, the v1 handoff write and both v1 round trips, or `413 REQUEST_TOO_LARGE` on other routes, and the connection closes;
a `401` is the one early answer that stands, since a caller nobody resolves is refused before any limit is judged.
The repeat-body read and early-answer drain enforce bounded waits; see [`request_keys.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/request_keys.go) and [`body_drain.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/body_drain.go) for their deadlines and connection-close behavior.
An `Expect: 100-continue` request answered early is never asked for its body: Dispatch sends no `100 Continue`, sends the answer and closes the connection.

Each item below names a status and code, then its meaning.

- The first answer, with `Idempotency-Replayed: ?1`

  When a repeat is answered by replaying a stored answer (with the same run named in `Dispatch-Going-Run` or none, method, route, path values, query, media type and body), the layer returns the stored status, headers and body without running the handler again.
  The stored headers leave out those of the first answer's connection (RFC 9110 section 7.6.1, [`hopheader`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/hopheader/hopheader.go)): `Connection`, each header it names, `Keep-Alive` and the other hop-by-hop headers, so the `Connection: close` of a first answer on a connection past its age (`maxConnAge`) does not close the connection that asks again, and a row that holds them is replayed without them.
  They leave out `Dispatch-Token-Expires` too: a key is its person's whichever of their credentials sends it, so a repeat's answer names the expiry of the personal token that sent the repeat, and none where the repeat presents no personal token.
  A repeat of an array or bodiless answer that sends the recipients preference gets the object described above instead, its audience read again from the stored event ids (`replayedWriteRecipients`, `deliverWriteAnswer`).

  What a repeat answers on each route, and when a kept answer is not replayed, is `IDEMPOTENCY_KEY_HEADER`'s description in [`dispatch-api-constants.ts`](https://github.com/cybermonklabs/legion/blob/main/packages/contracts/src/dispatch-api-constants.ts).

- The first answer, held to what the caller can read now

  Before replaying a saved issue create, Dispatch checks that the caller can still read the issue it made, or every issue a `409 POSSIBLE_DUPLICATE` lists, and otherwise answers `404 NOT_FOUND`.
  Once any project is private or is being made private, a saved refusal is replayed unchanged only where every issue key in it is an issue the caller can read now.
  Otherwise the repeat keeps the status, the headers and the `code`, and says in `error` that the saved refusal cannot be shown.
  It carries no other member, except that a status change still lists in `changed` each issue it had changed that the caller can read.
  An empty `changed` there does not say that nothing changed: an issue it leaves out may be hidden or could not be checked.
  A hidden issue, a missing one and other text shaped like an issue key, such as `SHA-256`, all answer this way, so a repeat does not tell them apart.
  The same request under a new key is judged again and says why it is refused.
  The issue lists of `PARENT_STATUS_CONFLICT` and `FOREIGN_CHILD_OPEN` first leave out each hidden issue.
  Before replaying a successful command plan review, Dispatch checks that the signed-in person still owns the run and can see every part of the saved plan, including the issue relationships it shows.
  If any part has become hidden, Dispatch answers `404 GOING_PLAN_NOT_FOUND` instead of sending the saved response.
  The reversal receipt lists only the changes whose issue, changed parent and changed blocker links the signed-in owner can see.
  Reversal does not undo the other changes, and `unavailable` counts them.
  If every change of the run is such a change, reversal is refused `409 GOING_PLAN_CHANGED`.
  Before replaying a successful reversal, Dispatch checks that the person still owns the run and can see those targets for each row in the saved receipt.
  If all rows still pass, Dispatch replays the receipt unchanged, including an empty receipt.
  If a saved row cannot be verified against the recorded reversal or any of its targets is hidden, Dispatch answers `404 GOING_RUN_NOT_FOUND` without sending the saved receipt or its replay header.
  Before replaying a successful follow of an ask, Dispatch checks that the caller could still add that session, and otherwise answers as a new follow does: `400 FOLLOWER_INPUT`, or `503` while the Envoy listener does not answer for a session that only its list could show.
  A caller who sees every project gets the stored answer without that check.
  The replay checks leave the key and the original write unchanged.
  A handler whose refusal can quote a row outside its path, such as another project's session, document or issue, records that row once with `noteRefusalItem` ([`refusal_items.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/refusal_items.go)), where it has resolved the row and the caller may see it, so that a repeat does not give the refusal's text to a caller who can no longer read the row.

  A caller who sees every row gets the stored answer by the rules above.
  For any other caller, Dispatch checks the answer against what the caller can see now:
  where the caller cannot see the row that the write made or changed, it answers `404`, as for a row that does not exist, or `403 PROJECT_SCOPE` to a credential that names one project;
  in any other answer it leaves out or replaces what the caller cannot see, and then sends no `Location`, `Link` or `ETag`;
  and a stored refusal that quotes a hidden row keeps its status, headers and `code`, with an `error` that says the saved refusal cannot be shown.
  So such a `404` or `403` does not say that the first request wrote nothing.

- The first status with `ANSWER_NOT_KEPT`

  A repeat whose first answer Dispatch gives no copy of: one larger than the 1 MiB a key keeps, or one that holds a comment or a message that was deleted or a document version name a delete replaced.
  What a caller does with it - what a request that wrote made is read back, and a call that wrote nothing may be sent again under a new key - is `IDEMPOTENCY_ANSWER_NOT_KEPT`'s description in `packages/contracts/src/dispatch-api-constants.ts`.

- `409 KEY_IN_FLIGHT`, `Retry-After: 1`

  A repeat while the key's first request still runs (its lease renewed every 20 s while it does); nothing ran, and the caller asks again under the same key.
  A repeat once the lease has lapsed, 60 s after the last renewal, takes over a key whose holder died before it committed anything, and runs the request.

- `409 KEY_COMMITTED`, no `Retry-After`

  A repeat whose first request committed a write but whose answer was lost:
  its lease lapsed in flight, or it ended in a 5xx or a panic after committing (every transaction a keyed request commits that wrote a row marks the key's `committed_at` in that same transaction;
  a lock-only `SELECT … FOR UPDATE` marks nothing, and a COMMIT refused after the mark leaves none).
  The write landed and is not run again; there is no answer to replay, so the caller reads what it wrote.
  Also a repeat of a keyed `POST /api/v1/me/agent-tokens` or `POST /api/v2/me/agent-tokens` that minted, once that first request has finished, answer lost or not:
  the mint's answer carries the plaintext token, so it is never kept under the key, never replayed, and no second token is minted (a mint refused with a 4xx commits nothing, so its key is released and a repeat runs it again).

- `422 KEY_REUSED`

  The key was already used for a different request, and this request did not run.
  The message names that request's method and path.
  While some project is private, it says "another request" to every caller where the path is not the one just called, since the earlier path can name an issue that the caller no longer sees.
  A changed request needs a new key.

- `400 KEY_INVALID`

  The header is not 1 to 128 of those characters, or was sent twice.

- `409 LOGIN_CHANGED`

  The write names its presser in `Dispatch-Login` (every write the page makes does, `POST`, `PATCH`, `PUT` and `DELETE` alike) and its caller is someone else, or a credential no page presents.
  Only the browser's sign-in and a person's own token, acting for the person it names, press a write.
  A broker-issued token, the shared agent token and a service token are answered `409` (`refuseChangedLogin`, `pressesOnAPage`):
  nothing ran and the key was not read, so it is untouched.
  A caller that resolves to nobody (a lapsed cookie) gets the `401` of the route's caller gate instead, which answers it before this check, and a write without the header is not checked.
  The page drops every write that login pressed.

- `400 REQUEST_BODY_UNREADABLE`

  The keyed layer could not read the whole body, so the handler did not run and no key was claimed, and the same key may be sent again.
  [`request_keys.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/request_keys.go) (`readKeyedBody` and `keyedWrites`) defines which read failures use this refusal.

A 5xx but `503 CHECK_STATES_UNSETTLED`, a 401, a `403 ISSUE_CREATE_SCOPE_REQUIRED`, a 408 and a 429 are not stored:
the key is released and the next attempt runs the request again, unless the request had already committed a write.
A `403 ISSUE_CREATE_SCOPE_REQUIRED` wrote nothing, and the grant it lacked can be turned on while the key is kept, so a repeat under the same key creates the issue once the credential or the project's outage grant allows it.
Define is another exception, for a 5xx it answers once it has called its model: that 5xx is stored as its key's answer and replayed, so a repeat does not call the model again ([Define completion and recovery](/legion/dispatch/server/rewrite-and-define/#define-completion-and-recovery)).
A repeat of a write that committed can answer from its recovery point; if the key holds neither a recovery point nor an answer, the repeat answers `409 KEY_COMMITTED`.
`503 CHECK_STATES_UNSETTLED` is also stored by the layer (`storedAnswer` in `api/request_keys.go`): a `test` handoff whose wait for its issue's check states ran out, which recorded nothing (`POST /api/v1/issues/{key}/handoffs/{phase}` in the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/)), is Dispatch's verdict rather than an outage, so a repeat under the key, such as the one a client sends after its attempt fell silent, is answered that refusal again and never writes the handoff once the states settle later; the caller writes the handoff again under a new key.
`dispatch handoff-write` reports `CHECK_STATES_UNSETTLED` and exits 1 rather than retrying into a later settle.
This build's `test` handoff waits for nothing (the check states settler); the layer keeps the rule for a release whose handoff waits.
Four kinds of write that deliver to sessions keep their own recovery point beside the key, so a repeat of `POST /api/v1/agents/{session_id}/messages`, `POST /api/v1/broadcasts`, `POST /api/v1/issues/{key}/messages`, or a comment (`POST /api/v1/issues/{key}/comments`, `POST /api/v1/artifacts/{id}/comments`), and of the same paths under `/api/v2`, answers what it made as it stands now, under the first's `201`, however the first request ended, and puts on its way whatever delivery a dead process left owed;
a broadcast's repeat answers at once and sends what it owes behind the answer.
A comment's or an issue message's replay reads every member fresh and keeps from the first answer only its `advice`, `ask_waiting_on` and `people`, and only when that answer was a 2xx.
A session's comment keeps `joined_thread`, the thread the write made it follow, in its recovery point, so its replay names that thread even where the first answer was lost.
Neither send route takes a body `idempotency_key` any more.

The issue, project and agent upload routes (`POST /api/v1/issues/{key}/artifacts`, `/projects/{key}/artifacts` and `/agents/{session_id}/artifacts`, and the same paths under `/api/v2`) keep the artifact id and version number in their recovery point.
A repeat answers `201` with `Idempotency-Replayed: ?1` and the kept body byte for byte, or reads the stored artifact and version without write advice if the answer is unavailable.
A key committed before these routes kept recovery points still answers `409 KEY_COMMITTED` if its answer was lost and the key is within its 24-hour window.

Define (`POST /api/v1/definitions`, and the same path under `/api/v2`) keeps the definition's id in its recovery point, in the transaction that commits the definition ([Rewrite and Define](/legion/dispatch/server/rewrite-and-define/)).
A repeat answers `201` with `Idempotency-Replayed: ?1` and the current definition.
It starts no new definition or use, but can resume an unfinished model call if its process stopped.

A status change (`POST /api/v1/issues/{key}/status-change`) keeps a recovery point beside its key as well (see the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/)).
The recovery point and [`status_change.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/status_change.go) determine what a repeat writes and returns.

A delivery a dead process left owed is made whether anyone asks again or not.
Every write that delivers to sessions commits its attempt `pending` beside one delivery intent, and the outbox's relay sends that intent after the commit, on a context its client's cancellation does not reach.
An attempt a dead process left pending is sent by the relay of whichever process takes the publisher hold next, under its own attempt number and idempotency key, so the listener drops a frame that did land (see [Processes](/legion/dispatch/server/processes/)).
The delivery resume's pass (`api.RunDeliveryResume`, lease `delivery-resume`), once a minute across the processes whose roles include `worker`, sends no delivery attempt.
It clears the side questions whose wait of 60 seconds has ended without a send, hands the owed ones to its four send workers, at most 100 a pass and none after the pass's cutoff, and, while those sends run, settles `failed`, with its receipt, every owed attempt nothing can send:
a mention attempt whose comment no longer holds the mention (`not sent: the comment no longer mentions this target`) or whose document is no longer a project's (`not sent: the document is gone`), each checked again under its owner's lock so a comment that holds its mention again keeps its attempt owed.
A closed issue is not one of them: a message and a comment on a closed issue are delivered like any other, so an attempt stranded on an issue that closed under it is sent, not settled.
A document that is no longer a project's owns no receipt, so that settle fails and each pass logs one `level=ERROR msg="dispatch: settle an owed delivery nothing can send"` per such attempt, which stays pending until an operator restores its document or deletes its rows.
A pass starts no side-question send, settlement or statement once one interval has passed since it began, other than the record of a send that started, and a settlement the cutoff interrupts rolls back and leaves its attempt to a later pass.
A session send records a delivery attempt for its stored message; the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/) and [`message_delivery.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/message_delivery.go) define when it answers and how delivery continues.
A broadcast answers once its messages are committed, with its deliveries behind the answer.

The layer reads a keyed body before its handler runs, spooling at most the route's own limit:

- 26 MiB for the upload routes (`POST /api/v1/issues/{key}/artifacts`, `/projects/{key}/artifacts`, `/agents/{session_id}/artifacts`, and the same paths under `/api/v2`).

- 1,576,960 bytes for the handoff write (`POST /api/v1/issues/{key}/handoffs/{phase}`, `POST /api/v2/issues/{key}/handoffs`): six times the 256 KiB handoff body cap, plus 4 KiB.

- 6,292,480 bytes for the inline markdown round trip (`POST /api/v1/markdown/round-trip`): six times the 1 MiB document cap plus 1 KiB.
>>>>>>> source

`403 ISSUE_CREATE_SCOPE_REQUIRED` is not stored because it writes nothing and the missing issue-create grant can change while the key is retained.
Keep `Dispatch-Token-Expires` out of a stored answer: a repeat can come from another of the person's credentials, and its answer must name the expiry of the personal token that sent it.

To retry a stored `503 CHECK_STATES_UNSETTLED` verdict during the key's retention window (`IdempotencyKeyTTL`), use a new key: replaying the verdict must not write the handoff after its check states settle.

A document that is no longer a project's owns no receipt, so the settle of an owed delivery attempt on it fails and logs an ERROR line: the attempt stays pending, and is never sent, until an operator deletes its rows or restores its document in time (`model.IntentMaxRetryAge` for an attempt with a delivery intent).

Do not remove the `Idempotency-Key` echo from a judged answer: the agents' client needs the exact key to settle an uncertain write's success or final refusal.

