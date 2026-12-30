---
title: Keyed writes
---
## Keyed writes

A keyed write takes an optional `Idempotency-Key` header that names the intent behind the write, the same on every retry of it until Dispatch stores a refusal, which only a new key gets past, and new for every new one.
On `/api/v1` a `PUT` and a `DELETE` take no key, being idempotent already, except the `DELETE` of a subscriber: each call of it stores an unsubscribe request of its own, so a caller that repeats one uses `/api/v2` and a key.
A repeat that is answered from a stored answer does not run the handler again.
A refusal that the route's caller gate gives comes before the key is claimed, so Dispatch keeps nothing for it and judges a repeat under the same key again.
What a repeat answers on most routes, and when a kept answer is not replayed, is `IDEMPOTENCY_KEY_HEADER`'s description in [`dispatch-api-constants.ts`](https://github.com/cybermonklabs/legion/blob/main/packages/contracts/src/dispatch-api-constants.ts).

The privacy acknowledgement, `PUT /api/v2/projects/{key}/privacy-state/acks/{store}`, runs unkeyed: each retry must check again whether the revision it names is still the project's open privacy preparation, and a stored answer would skip that check.
A replay of a stored success of a command run's plan review or reversal checks ownership and visibility again and answers `GOING_PLAN_NOT_FOUND` or `GOING_RUN_NOT_FOUND` where a part has become hidden, because the stored answer could show it.
A replay leaves out each related item and near copy that the caller may no longer read before it asks whether a delete ended the answer, so the delete of such an item ends nothing.
A repeat of a write whose route declares `HidesRow`, each one a change of a comment, a message, an ask or a check result, asks again whether its credential may read the row, and answers as for an id that no row has where it may not, because the stored answer could show the row.
A refusal stored before that check ran replays as it is, because it tells nothing about the row.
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

A keyed write marks its key in the transaction that wrote.
A repeat that took over the key makes the old holder's writing transaction roll back.

When two writes meet in Postgres and it ends one of them, Dispatch runs that one again by itself, at most three times in all, with a key or without.
It does so only while the write has stored nothing, has started no work that goes on without it and has sent no part of its answer.
Where the third run meets another write too, the answer is `503 WRITE_CONFLICT` with `Retry-After: 1`: nothing was stored, and the same request can be sent again under the same key.
The same answer comes earlier where the time for the request has ended, the caller has left, a document that the write changed does not come back in time, or Dispatch could not keep the request's body for another run.
Such a request leaves nothing of its own under its key; a recovery point or a commit mark that an earlier holder of the key left there stays.
A write that had already stored a part answers as its route does, such as a status change with the changes it made.
A repeat under the same key goes on from there only on a route that keeps a recovery point or finishes what is left; on the others it answers the resource as stored now, or `409 KEY_COMMITTED`.
The reversal of a command (`PUT /api/v2/going-runs/{id}/reversal`) reverses one row at a time and also answers `503 WRITE_CONFLICT` when a later row meets another write: the rows before it stay reversed, and the same request finishes the rest.
The dashboard and the `dispatch` command send a keyed write that got this answer again under the same key: the dashboard after its backoff, the command after its own pause or `Retry-After`, whichever is longer (`retriesUnderKey`).

A document that is no longer a project's owns no receipt, so the settle of an owed delivery attempt on it fails and logs an ERROR line: the attempt stays pending, and is never sent, until an operator deletes its rows or restores its document in time (`model.DeliveryIntent.RetryDeadline` for an attempt with a delivery intent).

Do not remove the `Idempotency-Key` echo from a judged answer: the agents' client needs the exact key to settle an uncertain write's success or final refusal.
The `403 THREAD_FORBIDDEN` of a comment with no issue and no document names no key and is not stored, so that the client does not take it as final: a later build can still run the write under the same key.

