---
title: Keyed writes
---
## Keyed writes

A keyed write takes an optional `Idempotency-Key` header that names the intent behind the write, the same on every retry of it until Dispatch stores a refusal, which only a new key gets past, and new for every new one.
On `/api/v1` a `PUT` and a `DELETE` take no key, being idempotent already.
A repeat that is answered from a stored answer does not run the handler again.
A refusal that the route's caller gate gives comes before the key is claimed, so Dispatch keeps nothing for it and judges a repeat under the same key again.

Every `POST` and `PATCH` route takes the key, and a write without one runs as it always did, with no replay.
A repeat with the same key and the same request, once the first has finished, gets the first's stored status and body with the header `Idempotency-Replayed`, and runs nothing again.
The same key with a different request answers `422 KEY_REUSED`.
The same key while the first request still runs (within its lease of 60 seconds) answers `409 KEY_IN_FLIGHT` with `Retry-After: 1`, and a client asks again after that.
Keys belong to the signed-in login that sent them, and Dispatch keeps them for 24 hours.
They follow the IETF `Idempotency-Key` draft and Google's AIP-155.

A 5xx, a 401, a 408, a 429, a `403 ISSUE_CREATE_SCOPE_REQUIRED` or a `409 STALE_EPOCH` is not stored, so the next attempt runs the request again.
Where the first attempt's write committed before its answer was lost, a repeat answers `409 KEY_COMMITTED` instead.
These 5xx answers are stored all the same:

- A `POST /api/v1/definitions` that fails while it stores the definition keeps its 5xx answer, so a repeat receives that answer or the definition it committed.

- `503 CHECK_STATES_UNSETTLED` is a `test` handoff's verdict that its wait ran out, from a release whose `test` handoff waits for its issue's check states.
  A repeat under that key receives the refusal again and never writes the handoff after a later settle.

Five routes answer a repeat from the record they made rather than the stored body:

- `POST /api/v1/agents/{session_id}/messages`

- `POST /api/v1/broadcasts`

- `POST /api/v1/issues/{key}/messages`

- `POST /api/v1/issues/{key}/comments`

- `POST /api/v1/artifacts/{id}/comments`

They resume any delivery still owed and answer `201` with `Idempotency-Replayed` and the resource read afresh in the first answer's shape (a broadcast with the first answer's `excluded`).
A recipient whose attempt a live sender holds can therefore still read `pending`.
A repeat after a lost answer is that replay too, never `409 KEY_COMMITTED`.

`POST /api/v1/issues/{key}/status-change` keeps a recovery point too.
A repeat of a finished call answers its `200` from what its steps stored, each issue as its step's write answered it.
A repeat that takes the key of a call that stopped runs only the steps that the point does not hold.

Where a first answer was a comment or an issue message, eight routes answer its repeat with that post read afresh, under the first answer's status: a comment's edit, resolve, reopen, accept and reject, an issue message's edit, and a session's reply to a comment or a message.

Any other stored success is not replayed once it holds a deleted comment or issue message (or an object whose own id is that post, such as a related-item hit with its snippet), or a document version that a delete renamed.
Such a repeat gets the first answer's status with `ANSWER_NOT_KEPT`.
Where one of the five routes above answers a repeat of an answer that a delete ended in this way, from what it made, that replay keeps none of the first answer's other members, such as its `advice`.
A post named only in a text (a citation) holds no part of it and ends nothing.
A stored refusal is replayed as it was.

The privacy acknowledgement, `PUT /api/v2/projects/{key}/privacy-state/acks/{store}`, runs unkeyed: each retry must check again whether the revision it names is still the project's open privacy preparation, and a stored answer would skip that check.
A replay of a stored success of a command run's plan review or reversal checks ownership and visibility again and answers `GOING_PLAN_NOT_FOUND` or `GOING_RUN_NOT_FOUND` where a part has become hidden, because the stored answer could show it.
A `/api/v2` `PUT` that would change nothing is still held to the scopes and authorities of the write, so that it cannot tell a caller without them what the object holds.
Results-token keys belong to the CI job rather than the person its result entry names, because that person did not send the write.

Keep recipient-negotiation metadata outside a keyed array or `204`'s public stored answer because an older server replays the public columns verbatim.
An untouched legacy row of an array or a `204` has no saved audience, so a preferred replay must report that audience as unknown rather than invent recipients.
A session's comment create keeps the thread that the write made it follow (`joined_thread`) in its recovery point, so that a replay names the thread even where the first answer was lost.

Drain an early answer's unread body within the route's body limit because browsers such as WebKit and Firefox can send the whole upload before reading the answer and otherwise see a connection reset.
The drain does not wrap the outer service-token refusal.
A client that sends `Expect: 100-continue` can wait for permission before sending its body, so an early answer must leave a body unread that no layer has begun to read.

`403 ISSUE_CREATE_SCOPE_REQUIRED` is not stored because it writes nothing and the missing issue-create grant can change while the key is retained.
Keep `Dispatch-Token-Expires` out of a stored answer: a repeat can come from another of the person's credentials, and its answer must name the expiry of the personal token that sent it.

To retry a stored `503 CHECK_STATES_UNSETTLED` verdict during the key's retention window (`IdempotencyKeyTTL`), use a new key: replaying the verdict must not write the handoff after its check states settle.

A document that is no longer a project's owns no receipt, so the settle of an owed delivery attempt on it fails and logs an ERROR line: the attempt stays pending, and is never sent, until an operator deletes its rows or restores its document in time (`model.IntentMaxRetryAge` for an attempt with a delivery intent).

Do not remove the `Idempotency-Key` echo from a judged answer: the agents' client needs the exact key to settle an uncertain write's success or final refusal.
The `403 THREAD_FORBIDDEN` of a comment with no issue and no document names no key and is not stored, so that the client does not take it as final: a later build can still run the write under the same key.

