---
title: Keyed writes
---
## Keyed writes

A keyed write takes an optional `Idempotency-Key` request header naming the intent behind the write, the same on every retry of it and new for every new one (the IETF `Idempotency-Key` draft; Google AIP-155).
A route declared with `NoRequestKey` bypasses the keyed layer (`keyedMethod`, `internal/dispatch/api/request_keys.go`).
The dashboard mints one per press and the `dispatch` CLI one per command's write, and each keeps its key on its retries.
Their retry rules are defined in [`keyed-write.ts`](https://github.com/cybermonklabs/legion/blob/main/packages/dispatch/web/src/features/writes/keyed-write.ts) and [`dispatch-http.ts`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy-client/src/dispatch-http.ts), using the helpers in [`dispatch-api-constants.ts`](https://github.com/cybermonklabs/legion/blob/main/packages/contracts/src/dispatch-api-constants.ts) and [`dispatch-api-limits.ts`](https://github.com/cybermonklabs/legion/blob/main/packages/contracts/src/dispatch-api-limits.ts).
No route requires the header: a write without one runs as it always did, unkeyed; Legion's outbox sends a key on comment posts.
On `/api/v1` a `PUT` and a `DELETE` take no key, being idempotent already;
on `/api/v2` they are keyed unless declared with `NoRequestKey`, so a repeated keyed `PUT` or `DELETE` is answered as its first was.
The legacy-shaped delivery and Legion routes (`/api/v2/settings/delivery`, `/api/v2/projects/{key}/legion/…`) and the test hooks keep `/api/v1`'s rule.
The privacy acknowledgement also runs unkeyed: a retry must check whether the project still has that open revision.
A `/api/v2` `PUT` whose whole body equals the object's present state and fields, sent by the caller the object records as having set them (anyone, for an object that records no setter; for a credential request, a caller the broker would let decide it, `record.MayDecide`), answers `200` with the object and writes nothing (`putChangesNothing`), and it is held first to the scopes and authorities the write it stands in for needs, so a caller the write would not let write is refused as the write refuses it;
a `/api/v2` `PUT` answers `200` with the object, the follower `PUT` included, which `/api/v1` answers `204`.
The fingerprint holds the route's pattern, so one key sent to a `/api/v1` route and then to its `/api/v2` route is two requests under one key, `422 KEY_REUSED`.
A key is 1 to 128 letters, digits, `.`, `_`, `:` and `-`.
On `/api/v2` it is a bare token or an RFC 9651 String in double quotes; escapes, lists, parameters and duplicate values are `400 KEY_INVALID`.
Quoted and bare spellings address the same key, but each keyed answer echoes the spelling of its current request.
`/api/v1` keeps its existing quote and whitespace normalization.
The key belongs to the caller who sent it, in the owner `requestKeyLogin` ([`request_keys.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/request_keys.go)) names for that caller:
for example a person's canonical login, from the dashboard or through a personal token, or a results token's CI job run (`ci-run:<repository>#<check run>`, since the person its result entry names sent nothing).
Dispatch keeps each plain key's answer for 24 hours (`request_keys`); the [maintenance sweep](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/maintenance.go) deletes older rows.

For an array or bodiless success, `Prefer: return=representation; include="dispatch-recipients"` asks this build for an object whose `value` is the original answer and whose `write_recipients` names its audience.
A negotiated `204` becomes `200` with `value: null`.
Without that preference, the status and body are unchanged, including an array's final newline.
Object answers keep their existing optional `write_recipients` member without requiring the preference.
For a limited member, a person's name appears in `write_recipients` only if the member can already see that person on a readable item in the write's project.
An inbox subscription alone does not count.
When the write records events, the limited member's snapshot reports that its audience is
not complete (`known: false`), even if no recipient was removed.
Changing `Prefer` on a retry neither changes the fingerprint nor runs the handler again.
This build merges `Prefer` into `Vary` once without replacing existing members, and never answers `Dispatch-Canonical-Write-Value`.

For keyed arrays and `204`s, the public stored answer is always the unnegotiated one, whichever preference the first caller sent.
The audience is kept separately in the existing private header metadata namespace and re-resolved from its stored event ids for a preferred replay.
An older build ignores the preference and that metadata and replays the compatible public columns.
This build also accepts untouched legacy rows: an unpreferred retry keeps their exact bytes, while a preferred retry of an array or `204` reports an unknown audience because those rows recorded none.
[Migration `20261212234329`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/migrations/20261212234329_request_key_wire_answers.up.sql) repairs already-written recipient envelopes and concurrent writers of that format.

`TestKeyedWriteRepresentationsSurviveTwoBuildsAndRollback` extends the existing `twobuild` process harness with the fixed rollback reader.
It seeds legacy and already-enveloped keys before this build migrates and exercises both replay directions on one database.
While both builds are live, it simulates a post-migration envelope-format settlement through SQL, then stops this build and checks old-only replay and new writes.
It does not race the migration's installation or simulate an envelope settlement after the fixed process stops.
The `204` route removes an ask follower; the array route imports an architecture source through the shared GitHub fake server.
The test compares exact response bytes, status, content type, preference, key and replay headers, successor links and `Vary`, and counts each write's side effect once.
It runs no unfixed newer build, so it holds no negative control of its own.
After pushing a committed checkout, build the pinned rollback input and run the named proof on the remote-test runner, not in an issue pod:

```sh
packages/envoy/scripts/build-dispatch-build.sh --commit 6cece6d2631cdcae657df24b08c873a9acc6e08d --out "$TMPDIR/dispatch-retry-rollback"
cd packages/envoy
DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" DISPATCH_RETRY_ROLLBACK_BUILD="$TMPDIR/dispatch-retry-rollback" go test -tags twobuild ./cmd/dispatch -run '^TestKeyedWriteRepresentationsSurviveTwoBuildsAndRollback$' -count=1 -v -timeout=15m
```

The runner needs that exact old Git object and the build script's release-floor tag, the pushed repair checkout and its Bun dependencies, Go, Bun, NATS, and an isolated test Postgres server with Dispatch's extensions.
A shallow checkout must fetch the history joining its head to the rollback commit and release-floor tag; fetching those two objects alone does not establish their ancestry.
Set `TMPDIR` to the runner's scratch directory and `LEGION_TEST_PG_DSN` to that test server; the command passes it through Dispatch's `DISPATCH_TEST_DATABASE_URL`.
Never use the sessions database or a production database.
The build script accepts an already-complete build of the same commit.
The test skips when `DISPATCH_RETRY_ROLLBACK_BUILD` is unset and refuses a different commit.
`//packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test` holds that pinned build (`DISPATCH_RETRY_ROLLBACK_BUILD`) as a Bazel output, `//packages/envoy/scripts:dispatch_retry_rollback_release`, so the test runs wherever that target runs.
Expected successful verbose output includes `rollback 6cece6d2631cdcae657df24b08c873a9acc6e08d: 20 intents retained exact 204/array bytes` and the named test's `PASS`.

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

  The key was already used for a different request; the message names its method and path, and this request did not run.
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

`PUT /api/v2/issues/{key}/state` takes a `state` arm for each issue status, an optional `reason`, and the existing `expected_sequence`, `include_children`, `unlink_children`, `include_parent`, `dry_run` and `actor` options.
A `reason` over 32,000 UTF-16 units, the most that an event carries whole, is refused with `400 CAP_EXCEEDED`.
It is not cut, as a message's body is in its event: a reader can fetch a whole message by its id, but the event's `reason` names no message to fetch.
It commits the complete status plan, the caller's untargeted reason message, pending decision-block work and its completed recovery point together.
A refusal leaves all of them unchanged.
Its answer is `{issue, changed}`, with no reason-message body.
A replay returns that completed answer and resumes only owed postcommit work; it never posts another reason.
A PUT of the current state by its latest status setter writes nothing, including its reason, unless the options change another issue.
Reasoned status events carry `reason`; a reasoned close retains `issue.closed` and adds an `issue.updated` snapshot with `changed: []`, not another status move.
Beside a reason, the event of another issue that the write moves also carries `cause`, `{"kind": "status", "issue": "<the issue the request named>"}`; a reader who may not see that issue gets the event without `cause` and `reason`.
The legacy status-change route and status-bearing PATCH retain their existing transaction and recovery behavior.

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

- 1,399,128 bytes for the file round trip (`POST /api/v1/markdown/file-round-trip`): the 1 MiB document cap encoded as base64 plus 1 KiB.

- 1 MiB for every other keyed route.

A body past it is answered its route's `413` by the layer itself, and the handler does not run.
A first attempt whose body cannot be read is answered `400 REQUEST_BODY_UNREADABLE` before the handler runs; [`request_keys.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/request_keys.go) gives that answer, and [`apicode.RequestBodyUnreadable`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/apicode/codes.go) defines its status and code.
A repeat whose body cannot be read while its key's first request is still running is answered `409 KEY_IN_FLIGHT`.
A body Dispatch cannot spool to its temporary directory is Dispatch's own failure, a 5xx with the key echoed, which the client asks again.

Every answer the layer judged echoes the key back (`Idempotency-Key: <key>`) - not the `400 KEY_INVALID` or the `413` of a body past its route's limit, each of which it answers before it judges the key, nor, on any route, the `400 REQUEST_BODY_UNREADABLE` it answers itself for a body it could not read; none of these three runs the handler - and `/healthz` answers `idempotency_keys: true` on every build that judges the header - a fact of the binary, so it is true whatever the database or NATS answer, on a `503` too.
A refusal the router's caller gate gives in front of this layer, in the handler's place - the route's caller rule refusing a caller for its credential or for the writer its body names - is made before the key is claimed: it names no key, and Dispatch keeps nothing under the key for it, so a repeat under the same key is judged again ([Credentials and scopes](/legion/dispatch/server/credentials-and-scopes/)).
A check tells a Dispatch that runs this layer from one that ignores the header, and would run a retried write a second time, by one or the other: the deploy check reads `/healthz` (`scripts/e2e/lib/dispatch-keyed-comment.ts`).
The agents' client reads no `/healthz`: every Dispatch at or above the rollback floor (`91be99d7ce57`, [Running more than one process](/legion/dispatch/server/processes/)) runs this layer on keyed routes, so it sends a failed keyed write again under its key and asks nothing first, whatever the echo says.
[`answerEvent`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy-client/src/dispatch-http.ts) decides which refusals are final, and each needs the exact key echo.
An echoed 401 is not final, 408 and 429 are retried, and `409 KEY_IN_FLIGHT` leaves the outcome unsettled.
Dropping or changing the echo turns an otherwise final refusal back into an unsettled write.
It also reads the echo to judge a 2xx: a 2xx without exactly the write's key is something in Dispatch's place, so a change that drops the echo from a 2xx turns every write's success into an unsettled write.

## Named invocations

A keyed `/api/v2` write with `Dispatch-Invocation-Id` and `Dispatch-Invocation-Digest` names one step of an invocation.
Its `Idempotency-Key` is a logical step key, separate from the owner's plain keys.
Both invocation headers must be present exactly once together with a valid step key.
The invocation id uses the key alphabet above and is opaque and case-sensitive, even when it looks like a UUID.
The digest is exactly 64 ASCII hexadecimal characters, preserved and compared byte-for-byte, including case.
The first step binds the id to that digest; a different digest is `422 KEY_REUSED` and runs nothing.
Every step uses the ordinary keyed layer's replay, refusal, lease, commit-mark and recovery rules.

The invocation and all its steps have one logical deadline, 24 hours after the first binding.
Reusing an expired id creates a new generation that cannot reach an earlier generation's keys.
Physical key rows retain their own creation times so a late admitted handler and its owed delivery can finish after logical expiry.
The existing maintenance pass removes expired metadata without deleting those physically fresh rows.
Clients never send or receive the physical storage address.

`GET /api/v2/me/invocations/{id}` reads only the authenticated key owner's invocation and writes nothing.
It returns `{id, digest, steps}`; an absent or expired invocation has `digest: null`.
Each step is `{key, state, status}`, where `state` is `none`, `in_flight`, `answered`, `committed` or `recovered`, and `status` is the stored HTTP status or null.
There is no command member, response body or stored header in this projection.
Repeated `step_key` query values add unsent keys as `none` to the sorted, deduplicated union with all stored steps.
At most 200 query values may be requested; this bound never truncates stored steps.
A later invocation refusal includes earlier durable steps in `steps`, including a step that committed before it stored a refusal.

The static `/api/v2` OpenAPI document declares `x-dispatch-invocations: false`.
`DISPATCH_INVOCATIONS=on` changes the served whole-document declaration to true; unset, empty or `off` leaves it false, and another value refuses startup.
The setting changes advertising only: this build handles invocation headers while it is off.
Enable it only after every replica handles invocations.
A client chooses plain or invocation mode before its first write and keeps that mode for the entire call, including retries across builds.
Once clients use invocation mode, the deployment's rollback floor must exclude builds that ignore the invocation headers.
