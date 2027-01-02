---
title: Keyed writes
---
## Keyed writes

A keyed write takes an optional `Idempotency-Key` header that names the intent behind the write, the same on every retry of it until Dispatch stores a refusal, which only a new key gets past, and new for every new one.
On `/api/v1` a `PUT` and a `DELETE` take no key, being idempotent already.
A repeat that is answered from a stored answer does not run the handler again.
A refusal that the route's caller gate gives comes before the key is claimed, so Dispatch keeps nothing for it and judges a repeat under the same key again.

A `POST` or `PATCH` route takes the key unless it is declared with `NoRequestKey`, as delivery rank is, and on `/api/v2` most `PUT` and `DELETE` routes take it too.
A write without a key runs as it always did, with no replay.
A repeat with the same key and the same request, once the first has finished, gets the first's stored status and body with the header `Idempotency-Replayed` and runs nothing again, but for the cases below.
The same key with a different request answers `422 KEY_REUSED`.
The same key while the first request still runs answers `409 KEY_IN_FLIGHT` with `Retry-After: 1`, and a client asks again after that.
A key belongs to the login that sent it (for a delegated session, a service or a CI job, to that sender), and Dispatch keeps it for 24 hours (`IdempotencyKeyTTL`).
See the IETF `Idempotency-Key` draft and Google's AIP-155.

While any project is private, a repeat gets the kept answer only if its sender still sees what the answer names.
A write whose path names an item answers as a new request does for an item that its sender doesn't see.
So does a write of marks for each item and each reply of an agent that it names and, from an agent or a personal token, for an agent that it marks.
A repeated write of marks is asked all that a first one is asked about what it names, whether its kept answer is a success or a refusal.
The one exception is a repeat of `DELETE /api/v2/artifacts/{id}`: whoever removed the document gets the `204` again, also after they lost its project.
That is the person at their own sign-in, or the agent or personal token that removed it; everybody else gets `404`, as for a document that never was.
A repeat of `POST /issues`, `POST /projects` or `POST /going-requests` answers `404` once its sender no longer sees the issue or the project that the first request made or named.
An answer that names no project, such as a question asked of every project, a message or one's own marks, goes to the person at their own sign-in, and to an agent or a personal token only if it sent the first request itself.
One's own marks must pass the rule above first, whoever repeats them.
The same holds for a stored refusal of a write whose path names no item.
Any other agent of the person gets the code `ANSWER_NOT_KEPT` with the first answer's status.
Dispatch knows the first sender by its session or by its personal token.
A repeated mark of a question answers `404` once its sender no longer sees the question.
The repeat of a stopped command run reads the run anew.
The repeat of a started command run answers `404 GOING_RUN_NOT_FOUND` once its sender may no longer read the run, as a read of it does.
The kept refusal of a broadcast that reaches nobody names sessions by their titles, so nobody gets it back while any project is private.
It answers `ANSWER_NOT_KEPT`, and the broadcast can be sent again under a new key.
Any other kept refusal of a write whose path names an item comes back whole only to a caller who sees every project.
Anyone else gets its status and its code, and in place of the reason the advice to send the request under a new key.
The kept refusal of a result or a carry, and the kept answer of each dry run of one, gives them its status with the code `ANSWER_NOT_KEPT`, because it can tell that a hidden parent has such a check.
A kept `404` keeps its words for everybody.
A kept refusal of a change of an issue leaves out the hidden issues that it lists, and its whole reason where it names one outside a list.
A limited member never sees every project, so these rules hold for them while no project is private too.
A repeat of a result answers `ANSWER_NOT_KEPT` too once its sender no longer sees the issue whose check it is, such as the parent.

A 5xx other than `503 CHECK_STATES_UNSETTLED`, a 401, a 408, a 429, a `403 ISSUE_CREATE_SCOPE_REQUIRED`, or a 409 with the code `STALE_EPOCH`, `PARENT_CONTENDED`, `KEY_IN_FLIGHT` or `ANCHOR_MISSING` is not stored, and nor is the `403 THREAD_FORBIDDEN` described below, so the next attempt runs the request again.
Nor is a 4xx of the graph writes: `POST /api/v2/issues/{key}/lenses`, under `/api/v1/issues/{key}` the `POST`s of `risks`, `constraints`, `nodes/{id}/findings`, `nodes/{id}/pointers`, `nodes/{id}/state`, `nodes/{id}/settle` and `artifacts/{slug}/premortem-convert`, and under `/api/v2/issues/{key}` the `POST`s of `risks`, `constraints`, `nodes/{id}/findings` and `nodes/{id}/pointers` and the `PUT` of `nodes/{id}/state`.
A repeat of such a refusal runs again as its own caller and gets what a fresh request gets, and its answer still names the key.
A 4xx that an earlier build stored under the key of one of these writes, for a request to the same method and path that committed nothing and holds no recovery point, is dropped when a repeat next finds it, so that repeat answers as for a key that holds nothing: it runs again, or, where its body arrived while the first request still ran, it is asked to send the request again.
A 4xx stored under the key for another method or path stays, and the repeat answers `422 KEY_REUSED`.
Where the first attempt's write committed, and Dispatch has neither its answer nor a record to answer from, a repeat answers `409 KEY_COMMITTED` instead.
That is so where the answer held a secret, as a new agent token's does, where it was one of those not stored, where a write of several commits stopped before its last one and its route keeps no recovery point, and where the write ran on an earlier build, which stored an answer only after the commit.
A repeat of a failed sync of a project's architecture sources whose answer is not stored, or of an unfinished undo of a Going run, runs again and never answers `409 KEY_COMMITTED`.
A sync that names a source the project does not have keeps its `404 SOURCE_NOT_FOUND`, as any other write keeps a 4xx.
One 5xx answer is stored all the same: `503 CHECK_STATES_UNSETTLED`, a `test` handoff's verdict that its wait ran out, from a release whose `test` handoff waits for its issue's check states.
A repeat under that key receives the refusal again and never writes the handoff after a later settle.

The answer of a keyed write is stored by the transaction that makes the write, so a repeat gets it even where the server stopped right after the commit.
Some writes have a step after their commit that gives a part of the answer.
Their transaction stores the answer with that part as not known, and the full answer takes its place after the step.
A repeat during the step gets `409 KEY_IN_FLIGHT`.
Where the server stopped in the step, a repeat is answered once the key's lease has ended, which is at most `IdempotencyLease` after the server last renewed it.
It takes the step itself where a later result still answers the first request, and otherwise says that the part is not known.
It writes nothing and sends nothing, except for a failed result of a check that runs after the merge, where it sends the notice that is still owed:

|Write|The step gives|The repeat where the server stopped in the step|
|---|---|---|
|A new issue or a new question|The related items in `advice`|Says that the related items are not known|
|An edit of a document|`lost_ops`, and the related items in `advice`|Gives `lost_ops` null, and says that the related items are not known|
|An accept of a suggestion|`lost`|Gives `lost` null|
|A new message to a session|How its delivery went|Reads the message and its attempts again|
|A message or a mention sent again|How the delivery went|Reads the attempt again|
|A failed result of a check that runs after the merge|In `write_recipients`, the architect of the issue, who gets a notice of the defect|Sends the notice where no request has sent it yet, and names the architect. Where the first answer was over 1 MiB, it still sends the notice, and answers `ANSWER_NOT_KEPT`|
|The switch of a project to private|Whether Envoy's list of private projects holds the project|Waits for the list again, and answers `200`, or `409 PRIVATE_LIST_BEHIND` where the list still does not hold it|

These routes answer a repeat from the record they made rather than the stored body, and `/api/v2` adds others:

- `POST /api/v1/agents/{session_id}/messages`

- `POST /api/v2/agents/{session_id}/comments`

- `POST /api/v2/broadcasts`

- `POST /api/v1/issues/{key}/messages`

- `POST /api/v2/issues/{key}/comments` and `POST /api/v1/issues/{key}/comments`

- `POST /api/v1/artifacts/{id}/comments`

They answer `201` with `Idempotency-Replayed` and the resource read afresh in the first answer's shape (a broadcast with the first answer's `excluded`, less the title and the reason of a session that its sender no longer sees).
The outbox sends what a recipient is still owed, so a recipient can still read `pending` in that answer.
An attempt that the first answer gives as `pending` can read as settled in a later one.
A repeat after a lost answer is that replay too, and not `409 KEY_COMMITTED`.

A repeat of a `POST /api/v2/definitions` that stored its definition answers with that definition as it stands now.
A repeat of an upload answers from what the upload made where the first answer was lost, was over 1 MiB or was ended by a delete.

A status change with `include_children` or `unlink_children` keeps a recovery point too, on `PATCH /api/v2/issues/{key}` and on `POST /api/v1/issues/{key}/status-change`.
A repeat of a finished call answers its `200` from what its steps stored, each issue as its step's write answered it.
A repeat that takes the key of a call that stopped runs only the steps that the point does not hold.

Where a first answer was a comment or an issue message, these routes of `/api/v1` answer its repeat with that post read afresh, under the first answer's status: a comment's edit, resolve, reopen, accept and reject, an issue message's edit, and a session's reply to a comment or a message.
`/api/v2` has such routes too.

Any other stored success is not replayed once it holds a deleted comment or issue message (or an object whose own id is that post, such as a related-item hit with its snippet), or a document version that a delete renamed.
Such a repeat gets the first answer's status with `ANSWER_NOT_KEPT`, and so does the repeat of an answer over 1 MiB, unless the route has a record to answer from.
A route that answers from its record after such a delete keeps none of the members that only the stored answer held, such as its `advice`.
A post named only in a text (a citation) holds no part of it and ends nothing.
A stored refusal is otherwise replayed as it was.
A replayed issue or status change leaves out a parent or a priority source that the caller may not see, and a replayed parent-and-child status conflict leaves out such issues.

The privacy acknowledgement, `PUT /api/v2/projects/{key}/privacy-state/acks/{store}`, runs unkeyed: each retry must check again whether the revision it names is still the project's open privacy preparation, and a stored answer would skip that check.
A replay of a stored success of a command run's plan review or reversal checks ownership and visibility again, because the stored answer could show a part that has become hidden.
A run that its caller may no longer read answers `GOING_RUN_NOT_FOUND`.
A plan review whose row targets an issue that has become hidden answers `GOING_PLAN_NOT_FOUND`, as a fresh read of the plan does.
Otherwise a plan review's replay answers the plan as a fresh read gives it: a parent, a priority source or a blocker that a row shows, and an issue's title, that has become hidden are left out, and a row's reason that names such an issue says "Dispatch refused this change."
A reversal answers `GOING_RUN_NOT_FOUND` where a part has become hidden.
A replay of a stored issue create asks again whether the caller still sees the issue's project, and answers 404 `NOT_FOUND` where it does not, for the same reason.
It does not ask whether the caller may still create issues there, such as where the `issue-create` scope of its credential is bound to another project.
Where `DISPATCH_ISSUE_CREATE_SCOPE` is on, a credential that holds neither the `person` nor the `issue-create` scope gets 403 `ISSUE_CREATE_SCOPE_REQUIRED` before Dispatch looks its key up.
A replay of a status change leaves out of `changed` each issue that the present caller may not see and each issue below one of those, as a first request by that caller does, because a token for fewer projects can repeat the write of its person.
A replayed refusal of a write that answers an issue keeps its code.
Where it names an issue that the present caller may not see, `PARENT_STATUS_CONFLICT` and `FOREIGN_CHILD_OPEN` list the other issues, `POSSIBLE_DUPLICATE` lists the other candidates, and each other code comes with no reason: the same request under a new key gives the reason that this caller may read.
An issue below a hidden issue of the tree under the path's issue counts as hidden there too, as in `changed`.
A refusal that says only that the parent, the fold target or the changed issue was not found keeps its text, because it tells no more than the key that the caller named.
A refusal that says that an issue of `blocked_by` or `needs` was not found comes with no reason for each caller who may not see every issue, whichever issue it names and also where that issue does not exist.
It names the first issue of a list that was not found, so its text would tell a caller for fewer projects that an issue before it exists.
Dispatch makes these cuts when it reads the stored answer, so the person's own repeat is still the first answer, but for such a refusal of `blocked_by` or `needs` to a person who may not see every issue.
A replay leaves out each related item and near copy that the caller may no longer read before it asks whether a delete ended the answer, so the delete of such an item ends nothing.
A repeat of a write whose route declares `HidesRow`, each one a change of a comment, a message, an ask or a check result, asks again whether its credential may read the row, and answers as for an id that no row has where it may not, because the stored answer could show the row.
It reads the credential's access again at that moment, so the row is also hidden when the access ended while the request ran.
A refusal stored before that check ran replays as it is, because it tells nothing about the row.
A `/api/v2` `PUT` that would change nothing is still held to the scopes and authorities of the write, so that it cannot tell a caller without them what the object holds.
Results-token keys belong to the CI job rather than the person its result entry names, because that person did not send the write.
On a session's answer to a direct post (`POST /comments/{id}/direct-replies`) and its take of one (`PUT /api/v2/comments/{id}/deliveries/{attempt}/state`), a key sent under a token that proves a session belongs to that session (`SessionOwnsKey`).
Another session of the same person that sends the same key there is answered as for its own request, and never with the first session's answer.

A keyed `/api/v2` refusal is stored as its `code`, its `error` and its other members under `application/json`, with no `type`, `title`, `status` or `detail`, because an earlier build replays the stored columns verbatim.
A replay through this build rebuilds the problem through the one writer, so, where visibility and recipients are unchanged, it answers the first problem's bytes; the 1 MiB limit and whether the answer is kept still judge the live bytes.
Beside the plain refusal, the key keeps a private header with the problem's code name and title.
That header holds no text of an error, and no answer carries it to a client.
A stored refusal whose private header or plain body is malformed is a fault of the store: its repeat answers `500 INTERNAL`, never a guess at the problem.
A refusal stored as a whole problem under `application/problem+json`, with no private header, stays readable: its repeat answers that problem as it was stored.
A plain refusal with no private header, as an earlier build stored it, is repeated on `/api/v2` as a problem.

Keep recipient-negotiation metadata outside a keyed array or `204`'s public stored answer because an older server replays the public columns verbatim.
An untouched legacy row of an array or a `204` has no saved audience, so a preferred replay must report that audience as unknown rather than invent recipients.
A session's comment create keeps the thread that the write made it follow (`joined_thread`) in its recovery point, so that a replay names the thread even where the first answer was lost.
A write through a message route makes a comment, and its recovery point names the post by `comment_id`.
A point that names the post by `message_id`, which a process of the release before kept, is answered from the comment with that id.

Drain an early answer's unread body within the route's body limit because browsers such as WebKit and Firefox can send the whole upload before reading the answer and otherwise see a connection reset.
The drain does not wrap the outer service-token refusal.
A client that sends `Expect: 100-continue` can wait for permission before sending its body, so an early answer must leave a body unread that no layer has begun to read.

`403 ISSUE_CREATE_SCOPE_REQUIRED` is not stored because it writes nothing and the missing issue-create grant can change while the key is retained.
A 4xx of the graph writes is not stored because it can name a node of the graph that another sender of the key may not read, such as a lens that one broker session of a job keeps for its author, and because each of them commits its write only with its success, so a refusal wrote nothing.
Keep `Dispatch-Token-Expires` out of a stored answer: a repeat can come from another of the person's credentials, and its answer must name the expiry of the personal token that sent it.

To retry a stored `503 CHECK_STATES_UNSETTLED` verdict during the key's retention window (`IdempotencyKeyTTL`), use a new key: replaying the verdict must not write the handoff after its check states settle.

A keyed write marks its key, and stores its answer there, in the transaction that wrote.
A repeat that took over the key makes the old holder's writing transaction roll back.

When two writes meet in Postgres and it ends one of them, Dispatch runs that one again by itself, at most three times in all, with a key or without.
It does so only while the write has stored nothing, has started no work that goes on without it and has sent no part of its answer.
Where the third run meets another write too, the answer is `503 WRITE_CONFLICT` with `Retry-After: 1`: nothing was stored, and the same request can be sent again under the same key.
The same answer comes earlier where the time for the request has ended, the caller has left, a document that the write changed does not come back in time, or Dispatch could not keep the request's body for another run.
A write that changes or reads parents or dependencies also gets this answer from the run in which the issues that it must lock changed in each of three rounds, or in which an issue was created that it had looked for and not found: Dispatch does not run it again, and it stored nothing.
Such a request leaves nothing of its own under its key; a recovery point or a commit mark that an earlier holder of the key left there stays.
A write that had already stored a part does not run again, and it answers as its route does.
A status change with `include_children` answers `503 WRITE_CONFLICT` with the changes that stand when a later issue meets another write, and the same request goes on after them.
A create gets the same code where the record of its near-copy refusal may be stored: no issue was created, and the same request can be sent again.
A repeat under the same key goes on from there only on a route that keeps a recovery point or finishes what is left; on the others it answers the resource as stored now, or `409 KEY_COMMITTED`.
The reversal of a command (`PUT /api/v2/going-runs/{id}/reversal`) reverses one row at a time and also answers `503 WRITE_CONFLICT` when a later row meets another write: the rows before it stay reversed, and the same request finishes the rest.
The dashboard and the `dispatch` command send a keyed write that got this answer again under the same key: the dashboard after its backoff, the command after its own pause or `Retry-After`, whichever is longer (`retriesUnderKey`).

A document that is no longer a project's owns no receipt, so the settle of an owed delivery attempt on it fails and logs an ERROR line: the attempt stays pending, and is never sent, until an operator deletes its rows or restores its document in time (`model.DeliveryIntent.RetryDeadline` for an attempt with a delivery intent).

Do not remove the `Idempotency-Key` echo from a judged answer: the agents' client needs the exact key to settle an uncertain write's success or final refusal.
The `410` and the `404` of an address that no route serves name no key either: nothing looked the key up, and an earlier attempt may have reached a build that still had the route.

`PUT /api/v2/issues/{key}/state` refuses a `reason` longer than an event carries whole instead of cutting it, as a message's body is cut in its event: a reader can fetch a whole message by its id, but the event's `reason` names no message to fetch.
Where the write moves another issue too, that issue's event names in `cause` the issue that the reason was given on, and a reader who may not see that issue gets neither.

The check-in part of `PATCH /api/v2/issues/{key}`, `check_in`, declares no `HidesRow`, but it asks the same question.
A repeat first asks what a new request asks of its caller, so a session's own credential gets `403 OAUTH_SCOPE_REQUIRED`.
A repeat whose caller may no longer read the issue then gets `404 ISSUE_NOT_FOUND`.
The kept `check_in` gives `session_title` only to a caller who may still see the session, as a new read does; another caller gets it empty.

## Named invocations

A command that makes several writes can name them as one invocation, so that a rerun finds what the first run did.
The [HTTP API reference](/legion/dispatch/reference/api/) describes the invocation headers and the read, `GET /api/v2/me/invocations/{id}`.

An invocation and all its steps expire together, 24 hours after its first step, so a rerun finds either every step or none.
The key rows behind the steps outlive that moment, so that a handler that was admitted late, and the delivery it owes, can still finish.
An id used again after that starts a new invocation, which cannot reach the steps of the old one.

A refused step names every other step of its invocation that was answered with success, computations included, and every step that may have landed.
Each has the state that the read gives it.
The list is never cut.
The steps are in `invocation_steps` where the refusal is a problem (`application/problem+json`), and in `steps` otherwise.
Where the caller's credential ended after Dispatch admitted the request, the refusal is the one that the credential's next request gets, and it names no earlier steps.
A new sign-in or token of the same person can read them with `GET /api/v2/me/invocations/{id}`, unless the person is a limited member.
A key keeps at most 1 MiB of a refusal, its steps included, so that a repeat names the same steps as the first refusal.
Where the repeat comes without the reason, it reads the steps again, so it can name a step that has landed since.
Where the steps would take the refusal past that size, the key keeps the refusal without its steps, and a repeat reads them again: it also names a step that has landed since.
A refusal that is larger than that by itself is not kept, and its repeat with `ANSWER_NOT_KEPT` reads the steps again too: it also names its own step where that step's write committed.
Before a step changes something outside Dispatch's database, such as a revoke in the secrets broker or a stop of a session's turn, the server stores a recovery point for it.
The route asks for that point with `core.BeforeOutsideWrite`, before the outside change.
A stored success removes the point.
A stored refusal removes it only where the same attempt stored it and knows that it changed nothing outside, because the refusal of a repeat tells nothing of what an earlier attempt did.
So a refusal that says that the outcome is unknown keeps the point, and so does one that follows a decision that succeeded.
A refusal that follows a stop that succeeded keeps it too, except where the first request has dealt with the withdrawals and then finds that its caller no longer sees the session.
The statement that stores that refusal puts it in the place of the withdrawals, and each repeat gets it; where the server stops before that statement, the withdrawals stay for a repeat.
A repeat that is refused records no withdrawal.
The route calls `core.OutsideWriteMayStand` before each such refusal.
A step whose process died, or that the broker did not answer, keeps its point: it may have landed.
While nothing of it is committed in Dispatch's database, it reads as `recovered`, and the same step sent again under its key asks again and gets its answer.
Where that answer is a refusal, the step reads as `answered` with the refusal's status, and a later refusal still names it.
A sign-in's revoke that is sent again this way says `tokens_ended` 0, because the first request ended the tokens and its count is lost.
When a session answers a stop in time with the messages that it withdrew, the server tries to store that list as the step's recovery point, in the place of the first one.
Where it is stored, such a stop reads as `recovered` until its answer is stored, and the same step sent again records the withdrawals that the first request did not, asks the session nothing and gets its answer.
The server stores no list where that write fails or where the session answers too late, and the stop then keeps its first point.
A step whose write is committed and whose key holds that answer without the part of a later step reads as `recovered` too, because the same step sent again gets its answer.
Any step whose own write is committed, and whose key keeps neither its answer nor a recovery point other than that first one, reads as `committed`, and the same step sent again gets `409 KEY_COMMITTED`.

Set `DISPATCH_INVOCATIONS=on` only once every replica handles invocations, because a replica that ignores the headers runs each step as a plain key.
The setting changes only what the served OpenAPI document declares: this build handles the headers while it is off.
A client reads that declaration before its first write and keeps the mode it chose for the whole call, retries included, because a plain key and a step key with the same text are two requests.
Do not roll Dispatch back past the [rollback floor](/legion/dispatch/server/processes/#running-more-than-one-process).
It leaves out every build that ignores the headers.
It also leaves out each build that handles invocations and does not know the recovery point of a step that writes outside the database, such as `legion-envoy-v63.6.0`.
Such a build takes the point for a committed write and answers `409 KEY_COMMITTED` for a step that may not have landed.
So let clients send invocations only once every replica, and the oldest release that a rollback would bring back, knows that point.

