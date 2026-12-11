---
title: Keyed writes
---
## Keyed writes

A keyed write takes an optional `Idempotency-Key` request header naming the intent behind the write, the same on every retry of it and new for every new one (the IETF `Idempotency-Key` draft; Google AIP-155).
A route declared with `NoRequestKey` bypasses the keyed layer (`keyedMethod`, `internal/dispatch/api/request_keys.go`).
The dashboard mints one per press and the `dispatch` CLI one per command's write, and both retry under it by one rule (`retriesUnderKey` in `@legion/contracts`):
a failed fetch, an attempt silent too long, a 5xx, a 408, a 429 and a `409 KEY_IN_FLIGHT`.
No route requires the header: a write without one runs as it always did, unkeyed, so a script or the Legion daemon's outbox keeps working.
On `/api/v1` a `PUT` and a `DELETE` take no key, being idempotent already;
on `/api/v2` they are keyed unless declared with `NoRequestKey`, so a repeated keyed `PUT` or `DELETE` is answered as its first was.
The legacy-shaped delivery and Legion routes (`/api/v2/delivery/…`, `/api/v2/settings/delivery`, `/api/v2/projects/{key}/legion/…`) and the test hooks keep `/api/v1`'s rule.
A `/api/v2` `PUT` whose whole body equals the object's present state and fields, sent by the caller the object records as having set them (anyone, for an object that records no setter; for a credential request, a caller the broker would let decide it, `record.MayDecide`), answers `200` with the object and writes nothing (`putChangesNothing`), and it is held first to the scopes and authorities the write it stands in for needs, so a caller the write would not let write is refused as the write refuses it;
a `/api/v2` `PUT` answers `200` with the object, the follower `PUT` included, which `/api/v1` answers `204`.
The fingerprint holds the route's pattern, so one key sent to a `/api/v1` route and then to its `/api/v2` route is two requests under one key, `422 KEY_REUSED`.
A key is 1 to 128 letters, digits, `.`, `_`, `:` and `-`, bare or double-quoted, and belongs to the caller who sent it:
a person's canonical login (from the dashboard or through a personal token), a CI job's run for its results token (`ci-run:<repository>#<check run>`, since the person its result entry names sent nothing), a service token's subject, or the shared agent token.
Dispatch keeps each key's answer for 24 hours (`request_keys`, migration `0137`); the [maintenance sweep](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/maintenance.go) deletes older rows.

A keyed write finishes on the server whatever its client does.
Its handler runs with the client's cancellation taken off, bounded at ten minutes (past which its work rolls back and the key is released, as for a 5xx) and counted in the server's background wait, so a shutdown lets it finish within its 30 s stop grace;
one still running past that dies with the process, and the lease handover below takes its key over once its lease lapses.
While it runs it renews its key's 60 s lease every 20 s, until its ten minutes are up, so a client that gave up and asks again is answered `409 KEY_IN_FLIGHT` for as long as the first run lives, then that run's stored answer;
only a run whose process died is taken over, once its lease lapses.
A write Dispatch takes longer to finish than its client waits still lands once.
A repeat while the first still runs is never spooled, so a retried upload is never written to disk while its first attempt runs:
its body is read off the connection and discarded, hashed on the way, and once it has arrived the key is read again and judged by that digest.
The first still running is `KEY_IN_FLIGHT`;
a different body is `KEY_REUSED`, whether the first has answered or not;
a first that answered meanwhile is replayed;
one that committed and lost its answer is `KEY_COMMITTED` unless the route kept a recovery point, as the upload routes and Define do;
and one that gave the key up meanwhile is `KEY_IN_FLIGHT` with `Retry-After: 1`, whose retry runs the request.
An `Expect: 100-continue` repeat is `KEY_IN_FLIGHT` at once, with nothing read.
The key is claimed, and its answer recorded, on a context the client's leaving does not end, bounded at 10 s.

Every other answer Dispatch gives before it has read a request's body - `KEY_INVALID`, the closed-issue upload refusal, `LOGIN_CHANGED`, a refused path parameter, a refusal before decoding - is written only once the rest of the body has been read and discarded, never spooled, up to the route's limit listed below.
A browser that sends a whole upload before it reads the answer (WebKit, Firefox) otherwise met the connection's close as a reset and never saw the answer.
A body past the limit replaces that answer with `413 CAP_EXCEEDED` on v1 uploads, the v1 handoff write and both v1 round trips, or `413 REQUEST_TOO_LARGE` on other routes, and the connection closes;
a `401` is the one early answer that stands, since a caller nobody resolves is refused before any limit is judged.
Both reads wait at most a minute for a body: one that stops arriving is given its answer with `Connection: close`.
An `Expect: 100-continue` request answered early is never asked for its body: Dispatch sends no `100 Continue`, sends the answer and closes the connection.

Each item below names a status and code, then its meaning.

- The first answer, with `Idempotency-Replayed: ?1`

  A repeat under a key whose first request finished, with the same run named in `Dispatch-Going-Run` (or none), method, route, path values, query, media type and body:
  the stored status, every header the first answer set and its body, and nothing runs again.
  What a repeat answers on each route, and when a kept answer is not replayed, is `IDEMPOTENCY_KEY_HEADER`'s description in `packages/contracts/src/dispatch-api-constants.ts`.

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

  The write names its presser in `Dispatch-Login` (every write the page makes does, `POST`, `PATCH`, `PUT` and `DELETE` alike) and its caller is someone else, or no person at all (any bearer):
  nothing ran and the key was not read, so it is untouched.
  A caller that resolves to nobody (a lapsed cookie) gets the `401` written further in instead, the keyed layer's for a keyed write and the handler's for any other, and a write without the header is not checked.
  The page drops every write that login pressed.

- `400 REQUEST_BODY_UNREADABLE`

  The client did not finish sending the body the layer reads before the handler; nothing ran and the key was not claimed, so the same key may be sent again.

A 5xx, a 401, a 408 and a 429 are not stored:
the key is released and the next attempt runs the request again, unless the request had already committed a write.
Define is the one exception, for a 5xx it answers once it has called its model: that 5xx is stored as its key's answer and replayed, so a repeat does not call the model again ([Define completion and recovery](/legion/dispatch/server/rewrite-and-define/#define-completion-and-recovery)).
A repeat of a write that committed can answer from its recovery point; if the key holds neither a recovery point nor an answer, the repeat answers `409 KEY_COMMITTED`.
Four kinds of write that deliver to sessions keep their own recovery point beside the key, so a repeat of `POST /api/v1/agents/{session_id}/messages`, `POST /api/v1/broadcasts`, `POST /api/v1/issues/{key}/messages`, or a comment (`POST /api/v1/issues/{key}/comments`, `POST /api/v1/artifacts/{id}/comments`), and of the same paths under `/api/v2`, answers what it made as it stands now, under the first's `201`, however the first request ended, and puts on its way whatever delivery a dead process left owed;
a broadcast's repeat answers at once and sends what it owes behind the answer.
A comment's or an issue message's replay reads every member fresh and keeps from the first answer only its `advice` and `ask_waiting_on`, and only when that answer was a 2xx.
Neither send route takes a body `idempotency_key` any more.

The issue, project and agent upload routes (`POST /api/v1/issues/{key}/artifacts`, `/projects/{key}/artifacts` and `/agents/{session_id}/artifacts`, and the same paths under `/api/v2`) keep the artifact id and version number in their recovery point.
A repeat answers `201` with `Idempotency-Replayed: ?1` and the kept body byte for byte, or reads the stored artifact and version without write advice if the answer is unavailable.
A key committed before these routes kept recovery points still answers `409 KEY_COMMITTED` if its answer was lost and the key is within its 24-hour window.

Define (`POST /api/v1/definitions`, and the same path under `/api/v2`) keeps the definition's id in its recovery point, in the transaction that commits the definition ([Rewrite and Define](/legion/dispatch/server/rewrite-and-define/)).
A repeat answers `201` with `Idempotency-Replayed: ?1` and the kept body byte for byte, or reads the definition if the answer was lost, with no second model call and no second definition.

A status change (`POST /api/v1/issues/{key}/status-change`) keeps a recovery point beside its key as well (see the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/)).
A repeat of one that finished answers its `200` from the point, with each entry's `issue`, and the answer's `issue`, as its step's write answered it.
A repeat that claims the key of one that stopped before it marked the point finished runs only the writes that the point does not hold, and its `changed` lists the point's entries first.

A delivery a dead process left owed is made whether anyone asks again or not.
Every write that delivers to sessions claims each attempt before its send and settles it after, on a context its client's cancellation does not reach.
The maintenance loop's pass, once a minute, first settles `failed`, with its receipt, every owed attempt nothing can send:
a mention attempt whose comment no longer holds the mention (`not sent: the comment no longer mentions this target`) or whose document is no longer a project's (`not sent: the document is gone`), each checked again under its owner's lock so a comment that holds its mention again keeps its attempt owed.
A closed issue is not one of them: a message and a comment on a closed issue are delivered like any other, so an attempt stranded on an issue that closed under it is sent, not settled.
A document that is no longer a project's owns no receipt, so that settle fails and each pass logs one `level=ERROR msg="dispatch: settle an owed delivery nothing can send"` per such attempt, which stays pending and out of every send batch until an operator restores its document or deletes its rows.
It then sends each attempt that is still pending under a claim that has lapsed, is its message's or mention's latest, and was opened over a minute ago and inside the 72-hour duplicate window (`DELIVERY_DUPLICATE_WINDOW_MS`), the exact attempt it found under its own attempt number, so the listener drops a frame that did land;
and the first attempt of a keyed send whose process died between committing its message and opening that attempt.
An attempt that cannot be sent never takes a place in a send batch.
A send to one session answers once its own attempt has settled, which keeps a person's sends to one session in the order they pressed them;
a broadcast answers once its messages are committed, with its deliveries behind the answer.

The layer reads a keyed body before its handler runs, spooling at most the route's own limit:

- 26 MiB for the upload routes (`POST /api/v1/issues/{key}/artifacts`, `/projects/{key}/artifacts`, `/agents/{session_id}/artifacts`, and the same paths under `/api/v2`).

- 1,576,960 bytes for the handoff write (`POST /api/v1/issues/{key}/handoffs/{phase}`, `POST /api/v2/issues/{key}/handoffs`): six times the 256 KiB handoff body cap, plus 4 KiB.

- 6,292,480 bytes for the inline markdown round trip (`POST /api/v1/markdown/round-trip`): six times the 1 MiB document cap plus 1 KiB.

- 1,399,128 bytes for the file round trip (`POST /api/v1/markdown/file-round-trip`): the 1 MiB document cap encoded as base64 plus 1 KiB.

- 1 MiB for every other keyed route.

A body past it is answered its route's `413` by the layer itself, and the handler does not run.
A body the client did not finish sending is `400 REQUEST_BODY_UNREADABLE`;
one Dispatch cannot spool to its temporary directory is Dispatch's own failure, a 5xx with the key echoed, which the client asks again.

Every answer the layer judged echoes the key back (`Idempotency-Key: <key>`) - not the `400 KEY_INVALID`, the refusal of a caller it could not resolve, or the `413` of a body past its route's limit, each of which it answers before it judges the key and none of which runs the handler - and `/healthz` answers `idempotency_keys: true` on every build that judges the header - a fact of the binary, so it is true whatever the database or NATS answer, on a `503` too.
A check tells a Dispatch that runs this layer from one that ignores the header, and would run a retried write a second time, by one or the other: the deploy check reads `/healthz` (`scripts/e2e/lib/dispatch-keyed-comment.ts`).
The agents' client reads no `/healthz`: every Dispatch that carries `b1c42d1d7d` runs this layer on keyed routes, so it sends a failed keyed write again under its key and asks nothing first, whatever the echo says.
[`answerEvent`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy-client/src/dispatch-http.ts) decides which refusals are final, and each needs the exact key echo.
An echoed 401 is not final, 408 and 429 are retried, and `409 KEY_IN_FLIGHT` leaves the outcome unsettled.
Dropping or changing the echo turns an otherwise final refusal back into an unsettled write.
It also reads the echo to judge a 2xx: a 2xx without exactly the write's key is something in Dispatch's place, so a change that drops the echo from a 2xx turns every write's success into an unsettled write.

