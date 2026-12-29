---
title: Answering a question
---
## Answering a question

<<<<<<< base
The [keyed-write layer](/legion/dispatch/server/keyed-writes/) buffers the response of a create that carries an `Idempotency-Key`, so the answer stream uses a separate request.
The requests may reach different pods, so frames must be stored outside the answering process.
A credential that names nobody cannot own a readable run, so the create request refuses it.
Stored actors omit credentials, so an answer's searches retain the asking request's credential to recheck access.

Markdown escapes do not prevent automatic links: a renderer can decode them before linking text.
The answer filter therefore removes link-like words rather than only escaping their punctuation.
A time link (`dispatch-time:`) names no place to go, so only such a link can keep its markup in a text frame.
Ordinary answer text escapes punctuation to keep the punctuation of model prose from becoming Markdown constructs.

To stop your answer, send `PUT /api/v2/going-requests/{id}/cancellation`, omitting `reason` or setting it to `stopped`.
Use `reason: superseded` when another question replaces it.
Send the cancellation even when another server runs the answer.

An answer's prose can name an item the model was given before citing it, or without citing it at all.
Withdrawing an answer after its reader loses access, from its stream and from the reference graph, therefore covers every item given to the model, not only its citations, and withholds both prose and links ([source-access check](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/refs/short_card_sources.go)).
Of an answer that a build from before migration `20261224032541` ran, only its citations and posts are checked.

The room's own settlement of a document (`settleRoomWithin`) carries no run, even when a run's close of the issue triggers it, because it saves what the room's writers left and must not credit their work to that run.
The block-index tick, which indexes the versions of more than 2,000 blocks that an upload or a settlement leaves to it, names no run either.
The answer worker, readers and maintenance can finish one run concurrently, so its stored terminal frame must be unique.
Read run-attribution code and API references from the same build, since a deployed page can describe a different build from the checkout.
||||||| f6f9f244
The model the server answers with is the command bar's model group, the `DISPATCH_COMMAND_BAR_MODEL_*` settings (see the [configuration reference](https://cybermonklabs.github.io/legion/dispatch/reference/configuration/)): an Anthropic Messages service, asked for no reasoning, whose calls carry cache marks.
`GET /api/v1/going/capability` answers `{"model_configured": <bool>, "answer": {"configured": <bool>, "model": <id>}}`, naming the group's model so an operator compares deployments, and `GET /api/v2/settings/text-model` answers `{"model_configured": <bool>}` alone; neither names an endpoint or a credential.

`POST /api/v2/going-requests` takes a question and the project to ask it of, records the run and answers `201` with it.
The answer arrives on `GET /api/v2/going-requests/{id}/stream` as server-sent events.
Each frame carries `id:` its sequence, `event:` its name (`text`, `item`, `cut`, `changed`, `none`, `replace`, `wait`, `end`, `error`), and `data:` that frame's own JSON.
The server and the web app share the vocabulary in `packages/contracts/src/going.ts`.
The two are separate requests because the server wraps this keyed `POST` in its [idempotency layer](/legion/dispatch/server/keyed-writes/) and that layer holds a whole answer rather than streaming it, and because a deployment of more than one pod spreads two requests across pods:
the run's frames are rows of `going_events`, so any pod serves any reader, and a reader that drops resumes with `Last-Event-ID` after the last sequence it saw.
A repeat of the `POST` under one `Idempotency-Key` answers the first run's id, and its stream replays the same stored frames.
A run belongs to the credential that asked it, which the stream compares its reader with, so the `POST` refuses a credential that names nobody
— the deployment's shared token, which resolves as `{}` — with `403 GOING_ASKER_NAMES_NOBODY` and records nothing:
no reader of such a run could ever be served it.

What the model is given is what the caller may already read:
the first 15 hits of the server's own search of that project, each named to the model by a short reference number that the server maps back to the hit's link, and each hit's passage, the text search matched, at most 1,000 runes a hit and 12,000 in one run, with an issue hit's fields (its status, assignee, the open children that the asking reader may read, claim holder and pull requests, the newest 10 and how many more) apart; a hit past that budget is still named to the model with no passage and stays something the answer may cite.
An issue the question names by key, which the project holds and the asker may read, joins those hits first.
The run's searches read as the credential that asked: the record holds the asker as a row holds an actor, with no credential, so the run keeps the asking request's own credential and reads what it may read again at its search and at the join of a named issue (`goingSearch`, `goingNamed`, `access.Resolve`), and a run answers no item of a project that credential does not read, nor one its person lost while the run went on.
The model is offered no tool: the run makes that one search, and one model call, a second only where the server's check refuses the first reply (`GOING_SEARCH_MAX` 1, `GOING_MODEL_CALL_MAX` 2).
The citation rule is the server's and not the model's:
a text frame carries plain text and time links alone, every ASCII punctuation byte of its words escaped, which closes markdown's own constructs, and every word a renderer would link on its own
— a `www.` host, a scheme's `://`, a `mailto:` or `xmpp:`, an address
— dropped from the answer whole, since a renderer decodes an escape before it looks for such a link;
so an answer's links are its `item` frames and its time links, and nothing else
— of the spans the server reads as links, an inline link to something the model was given raises `item` once for that thing, every image and every other link but a time link is counted in `changed`, and no byte of a non-time target reaches the reader in a text frame, which keeps the visible text of a link that is not an autolink in `<…>` unless that text joins a word a renderer would link on its own, which is dropped whole as every such word is.
The server reads no span as a link whose words hold a backtick, escaped or not, or a line feed that no backslash escapes, nor one still undecided when 1024 bytes from its opening are held: such a span, its target included, goes out as the answer's own text, escaped and judged word by word, and counts no change as a link.
A time link, `[words](dispatch-time:<time>)` with an RFC 3339 time written with a capital `T` and either `Z` or a numeric offset, names no place to go, so the server passes it on in a text frame with its markup, its words escaped and judged as every word is, and counts no change for the link itself, but in three cases.
When a word it drops carries the link's opening or closing markup, the link loses its markup and is counted in `changed`.
A time link inside another link's words is reduced to its words and counted in `changed`, and the other link is judged as it would be on its own.
When the 120-word cut falls inside a time link's words, the link's words before the cut go out as plain text with none of its markup, and no change is counted: the cut ended the link, as it ends any link it splits.
An answer is cut at 120 words with `cut`, one the model wrote no text for at all ends `none`, and either way `end` closes the stream.

A run has at most 20 minutes from its `POST`.
Each server runs at most 32 short answers at once.
A new question supersedes the same person's earlier answer across servers.
The next model call waits until the earlier call releases its database lease.
`PUT /api/v2/going-requests/{id}/cancellation` stops the caller's answer, even if another server runs it.
Repeating it returns the first cancellation time and does not replace the ending.
On shutdown the server stops its outstanding cards with `SERVER_RESTARTED`.
If a pod dies without writing its ending, another reader or the [maintenance sweep](/legion/dispatch/server/background-loops/) ends the stream after the recorded `ends_at` with `ANSWER_DID_NOT_ARRIVE`.
Before the model's first call, Dispatch records each item it gives the model in `going_request_sources`.
An open child that an issue's count includes and that is in another project is recorded there too.
Before sending frames, the stream requires the run to still exist and checks the caller's current project and conversation access to each of those items, cited or not.
The reference graph applies the same source-access decision when reading the interaction's stored frames.
If the caller can no longer read one, both views withdraw the answer, including its prose and links.
A run is readable for one hour, by its `going_requests` row's `created_at` (`contracts.GoingRequestTTL`), as in the release before;
then the maintenance sweep states its `interaction` node `gone` and removes its `going_requests` and `going_events` rows, and the node, its `words`, its `frame` values and every tuple into it, a `changed_by_run` among them, stay in the store, read by nobody:
its address and its stream answer it as a run nobody holds, and no edge names it (`sweepGoingRequests`).
The sweep takes a run's interaction node row first and then its `going_requests` row, the order every frame takes them in, and deletes no row of `graph_nodes` or `graph_tuples`;
a run with no node yet gets its node from its row first and is stated `gone` with it, and the sweep states `gone` too the node of a run whose rows a process of the release before deleted an hour old during a roll or after a rollback, as `envoy-dispatch backfill-graph-store` does.
A frame of a run the sweep removed finds no run and stores nothing.
At that moment the running answer, a reader and the sweep may each try to end one run, so the table settles which of them does rather than whichever is first:
`going_events` carries a partial unique index over the run for a terminal frame name, every terminal write is an insert that does nothing on a conflict, and the writer that loses reads the stored frame and reports that one.
So a reader sees exactly one ending, never two and never none.

A run is a node of the store (cybermonklabs/legion#4193), and its two tables are that node's projections.
The `POST` writes, in its one transaction, an `interaction` node at the run's own uuid, addressed `dispatch://interaction/<uuid>`, reserved for its author, made by the whole credential that asked and carrying the run's `words`, its `ends_at`, its `source`, `going_requests`, and its project, with its `authored_by` tuple and the author's own `person` or `session` node where that credential names one, and only then the `going_requests` row, whose `author` column is the node's `made_by`.
Each frame is a transaction of its own:
it takes the run's interaction node row `for no key update` first, so two frames of one run take sequences one after the other with no gap, and reads the next sequence in a statement of its own once it holds that row, one probe of the `(request_id, sequence)` key and one of the terminal index (`goingNextFrame`);
then, in one round trip, it appends one `frame` value tuple of the node holding the frame as the jsonb text `{"data": …, "name": …, "sequence": …}` (`graphstore.FrameValueSQL`) and writes its `going_events` row; a row that conflicts rolls its value back with it.
A run a pod of the release before recorded with no node gets its node from its row, with a `frame` value of every frame that pod stored, before this build writes its first frame of it (`graphstore.WriteRun`); `backfill-graph-store` writes the same of every run recorded before this release, and of every run and frame such a pod writes during a roll or after a rollback [Backfilling the node and tuple store](/legion/dispatch/server/backfills/).
That frame writes the node under the run's `going_requests` row, which `graphstore.WriteRun` takes `for no key update`, and the node it writes no other transaction can see, let alone hold, until it commits; where another write committed the node first and another transaction holds it, a frame of the run or the backfill, the frame lets its transaction go and begins again, taking the node's row first (`lockGoingRun`), so no frame waits on a node's row while it holds the run's.
The sweep, which holds a run's node row and then deletes the run's row, waits on the frame's hold of that row, so a frame that waited for the node there would wait on the sweep as the sweep waits on it; the restart is what keeps that from happening, and it costs the frame one more transaction.
A read of the graph answers an interaction to the credential that asked it and to nobody else, with its words as its excerpt, cut at 240 runes as every edge's excerpt is, and under no issue, and a run whose author is nobody to nobody; a read of the run's own address, `dispatch://interaction/<uuid>` (`GET /api/v1/references?to=` or `?from=`), answers its words whole as the node's `text`, behind the same predicate.
A read of that address answers the node's `frames` too, each `frame` value as `{sequence, name, data}` in sequence order, behind the same predicate; an edge at the run carries none of them, and no other kind of node carries the member.

A write made for a run names the run in the `Dispatch-Going-Run` request header (`contracts.GoingRunHeader`), and `api.GoingCaller` sends it on every write it makes for its `Run`.
`withinGoingRun` (`api/going_run_header.go`) reads the header once per `POST`, `PATCH`, `PUT` or `DELETE`, inside the project and session scope checks and outside the key layer: the run must be one the record holds, live (`now() < ends_at`, whatever frames it has stored) and the caller's whole credential's (`graphstore.NamesCredential` and `model.Actor.SameCredential`), and anything else, a header that is no uuid or is sent twice among it, answers `404 GOING_REQUEST_NOT_FOUND`, the stream's answer for a run nobody holds, before the write runs, so nothing is stored and no key is claimed.
A repeat for an ended run bypasses the run's refusal only when the keyed layer can answer without running its handler.
[`going_run_header.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/going_run_header.go) and [`request_keys.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/request_keys.go) define that decision; a refused run authorizes no handler execution or recovery writes.
The key's digest holds the run header [Keyed writes](/legion/dispatch/server/keyed-writes/), so a repeat that names another run, or none, is `422 KEY_REUSED`.
A run the check admits rides on the request's context (`store.WithRun`), every write batch built on that context carries it (`store.NewWriteBatch`), and `graphstore.QueueWrite` and `graphstore.QueueCaused`, which `graphstore.Write` and `graphstore.Caused` run, append one `changed_by_run` tuple from each node the write marks changed to `interaction/<uuid>`, in the write's own transaction and under its own cause, once for each node and run: the comment a comment write creates, each block whose words a version adds, changes or restores and each it drops, the issue, document, ask and message nodes their creates make, the issue's node an issue's own `PATCH /api/v1/issues/{key}` writes when it changes any field (written for a run alone, restating the issue, under the `PATCH`'s own event), the ask whose answer state `asks.Settle` writes (an answer, a resolution, a decline, an issue's close or reopen), the ask a follow or an unfollow states its `followed_by` out of, the reasoning nodes, the node a pointer goes out of and the node whose state moves, and never an author's `person` or `session` node.
An edit of an ask's words (`PATCH /api/v1/asks/{id}`) or of a comment's words (`PATCH /api/v1/comments/{id}`) writes no store node of its own, so for a run alone, and only when its words changed, it writes the ask's or the comment's node as the issue's `PATCH` writes the issue's, restating it under its own `ask.edited` or `comment.edited` event, and that node is marked; a comment whose row names no node is no node of the store, and its edit writes none.
An edit of an issue message's words (`PATCH /api/v1/messages/{id}`, only when its words changed) and the delete of a comment or an issue message (`DELETE /api/v1/comments/{id}`, `DELETE /api/v1/messages/{id}`) write the post's row alone in the same way, so for a run alone each writes the post's node too, restating it under its own `message.edited`, `comment.deleted` or `message.deleted` event, and that node is marked; the delete leaves the node live, as it leaves the row in its thread.
The delete route (`removeArtifact`) removes an untouched document of an open issue in one transaction: it states the document's node gone, retracts each `changed_by_run` tuple that node states, deletes the row, whose keys cascade, and removes each lens on the document the delete left stale, so a run that changed the document neither lists nor counts it once it is removed, as the [run-attribution tests](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/artifact_removal_run_test.go) read; the document guide's [Deleting a document](/legion/dispatch/documents/#deleting-a-document) lists the deletes it refuses.
A document an earlier build's delete marked keeps its address: an upload under its name or its slug is refused `410 ARTIFACT_DELETED`, and every restore is refused `409 RESTORE_NOT_AVAILABLE`, since this Dispatch restores no document ([artifact lifecycle implementation](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/artifact_removal.go)).
The [document guide](/legion/dispatch/documents/) describes the document page.
The [HTTP API reference](/legion/dispatch/reference/api/) and [HTTP API v1 reference](/legion/dispatch/reference/api-v1/) list the document lifecycle routes and their refusals from the source declarations in `internal/dispatch/api/route_*.go`.
Read these descriptions in the same checkout, or generate the reference pages from the same build, rather than using a deployed page from another build.
A write on a context with no run appends none, so the block-index reconciliation tick, which indexes a version of more than 2,000 blocks or one with no rendering out of its request, names no run.
A document's settlement carries no run either (`docs.Service.settleRoomWithin`), even the one an issue's close runs on the closer's context before it closes (`settleIssueBeforeClose`): it saves what the room's writers left in it, so the asks it retracts or restores and the blocks it indexes name no run.

The delete of a comment or an issue message whose text a run gave its model ends that run's stream for every reader after it, as the stream route's description in `GET /api/v1` says (`goingWithdrawal`, `internal/dispatch/api/going.go`).
A read of the run's own address answers the same as the node's `frames`: the one withdrawal frame the stream writes, `error` with `ANSWER_WITHDRAWN`, at the sequence of the run's ending, or at the sequence its ending would take where the run has stored none, and none of the frames the run stored.
The read writes nothing.
Both views use the same deleted-post test (`graphstore.RunWithdrawnSQL`) and current-source access decision (`refs.ShortCardSourcesReadable`).
The graph reads that decision and the selected frames in one statement snapshot.
=======
The model the server answers with is the command bar's model group, the `DISPATCH_COMMAND_BAR_MODEL_*` settings (see the [configuration reference](https://cybermonklabs.github.io/legion/dispatch/reference/configuration/)): an Anthropic Messages service, asked for no reasoning, whose calls carry cache marks.
`GET /api/v1/going/capability` answers `{"model_configured": <bool>, "answer": {"configured": <bool>, "model": <id>}}`, naming the group's model so an operator compares deployments, and `GET /api/v2/settings/text-model` answers `{"model_configured": <bool>}` alone; neither names an endpoint or a credential.

`POST /api/v2/going-requests` takes a question and the project to ask it of, records the run and answers `201` with it.
The answer arrives on `GET /api/v2/going-requests/{id}/stream` as server-sent events.
Each frame carries `id:` its sequence, `event:` its name (`text`, `item`, `cut`, `changed`, `none`, `replace`, `wait`, `end`, `error`), and `data:` that frame's own JSON.
The server and the web app share the vocabulary in `packages/contracts/src/going.ts`.
The two are separate requests because the server wraps this keyed `POST` in its [idempotency layer](/legion/dispatch/server/keyed-writes/) and that layer holds a whole answer rather than streaming it, and because a deployment of more than one pod spreads two requests across pods:
the run's frames are rows of `going_events`, so any pod serves any reader, and a reader that drops resumes with `Last-Event-ID` after the last sequence it saw.
A repeat of the `POST` under one `Idempotency-Key` answers the first run's id, and its stream replays the same stored frames.
A run belongs to the credential that asked it, which the stream compares its reader with, so the `POST` refuses a credential that names nobody
— the deployment's shared token, which resolves as `{}` — with `403 GOING_ASKER_NAMES_NOBODY` and records nothing:
no reader of such a run could ever be served it.

What the model is given is what the caller may already read:
the first 15 hits of the server's own search of that project, each named to the model by a short reference number that the server maps back to the hit's link, and each hit's passage, the text search matched, at most 1,000 runes a hit and 12,000 in one run, with an issue hit's fields (its status, assignee, the open children that the asking reader may read, claim holder and pull requests, the newest 10 and how many more) apart; a hit past that budget is still named to the model with no passage and stays something the answer may cite.
An issue the question names by key, which the project holds and the asker may read, joins those hits first.
The run's searches read as the credential that asked: the record holds the asker as a row holds an actor, with no credential, so the run keeps the asking request's own credential and reads what it may read again at its search and at the join of a named issue (`goingSearchForRequest`, `goingNamed`, `access.Resolve`), and a run answers no item of a project that credential does not read, nor one its person lost while the run went on.
The model is offered no tool: the run makes that one search, and one model call, a second only where the server's check refuses the first reply (`GOING_SEARCH_MAX` 1, `GOING_MODEL_CALL_MAX` 2).
The citation rule is the server's and not the model's:
a text frame carries plain text and time links alone, every ASCII punctuation byte of its words escaped, which closes markdown's own constructs, and every word a renderer would link on its own
— a `www.` host, a scheme's `://`, a `mailto:` or `xmpp:`, an address
— dropped from the answer whole, since a renderer decodes an escape before it looks for such a link;
so an answer's links are its `item` frames and its time links, and nothing else
— of the spans the server reads as links, an inline link to something the model was given raises `item` once for that thing, every image and every other link but a time link is counted in `changed`, and no byte of a non-time target reaches the reader in a text frame, which keeps the visible text of a link that is not an autolink in `<…>` unless that text joins a word a renderer would link on its own, which is dropped whole as every such word is.
The server reads no span as a link whose words hold a backtick, escaped or not, or a line feed that no backslash escapes, nor one still undecided when 1024 bytes from its opening are held: such a span, its target included, goes out as the answer's own text, escaped and judged word by word, and counts no change as a link.
A time link, `[words](dispatch-time:<time>)` with an RFC 3339 time written with a capital `T` and either `Z` or a numeric offset, names no place to go, so the server passes it on in a text frame with its markup, its words escaped and judged as every word is, and counts no change for the link itself, but in three cases.
When a word it drops carries the link's opening or closing markup, the link loses its markup and is counted in `changed`.
A time link inside another link's words is reduced to its words and counted in `changed`, and the other link is judged as it would be on its own.
When the 120-word cut falls inside a time link's words, the link's words before the cut go out as plain text with none of its markup, and no change is counted: the cut ended the link, as it ends any link it splits.
An answer is cut at 120 words with `cut`, one the model wrote no text for at all ends `none`, and either way `end` closes the stream.

A run has at most 20 minutes from its `POST`.
Each server runs at most 32 short answers at once.
A new question supersedes the same person's earlier answer across servers.
The next model call waits until the earlier call releases its database lease.
`PUT /api/v2/going-requests/{id}/cancellation` stops the caller's answer, even if another server runs it.
Repeating it returns the first cancellation time and does not replace the ending.
On shutdown the server stops its outstanding cards with `SERVER_RESTARTED`.
If a pod dies without writing its ending, another reader or the [maintenance sweep](/legion/dispatch/server/background-loops/) ends the stream after the recorded `ends_at` with `ANSWER_DID_NOT_ARRIVE`.
Before the model's first call, Dispatch records each item it gives the model in `going_request_sources`.
An open child that an issue's count includes and that is in another project is recorded there too.
Before sending frames, the stream requires the run to still exist and checks the caller's current project and conversation access to each of those items, cited or not.
The reference graph applies the same source-access decision when reading the interaction's stored frames.
If the caller can no longer read one, both views withdraw the answer, including its prose and links.
A run is readable for one hour, by its `going_requests` row's `created_at` (`contracts.GoingRequestTTL`), as in the release before;
then the maintenance sweep states its `interaction` node `gone` and removes its `going_requests` and `going_events` rows, and the node, its `words`, its `frame` values and every tuple into it, a `changed_by_run` among them, stay in the store, read by nobody:
its address and its stream answer it as a run nobody holds, and no edge names it (`sweepGoingRequests`).
The sweep takes a run's interaction node row first and then its `going_requests` row, the order every frame takes them in, and deletes no row of `graph_nodes` or `graph_tuples`;
a run with no node yet gets its node from its row first and is stated `gone` with it, and the sweep states `gone` too the node of a run whose rows a process of the release before deleted an hour old during a roll or after a rollback, as `envoy-dispatch backfill-graph-store` does.
A frame of a run the sweep removed finds no run and stores nothing.
At that moment the running answer, a reader and the sweep may each try to end one run, so the table settles which of them does rather than whichever is first:
`going_events` carries a partial unique index over the run for a terminal frame name, every terminal write is an insert that does nothing on a conflict, and the writer that loses reads the stored frame and reports that one.
So a reader sees exactly one ending, never two and never none.

A run is a node of the store (cybermonklabs/legion#4193), and its two tables are that node's projections.
The `POST` writes, in its one transaction, an `interaction` node at the run's own uuid, addressed `dispatch://interaction/<uuid>`, reserved for its author, made by the whole credential that asked and carrying the run's `words`, its `ends_at`, its `source`, `going_requests`, and its project, with its `authored_by` tuple and the author's own `person` or `session` node where that credential names one, and only then the `going_requests` row, whose `author` column is the node's `made_by`.
Each frame is a transaction of its own:
it takes the run's interaction node row `for no key update` first, so two frames of one run take sequences one after the other with no gap, and reads the next sequence in a statement of its own once it holds that row, one probe of the `(request_id, sequence)` key and one of the terminal index (`goingNextFrame`);
then, in one round trip, it appends one `frame` value tuple of the node holding the frame as the jsonb text `{"data": …, "name": …, "sequence": …}` (`graphstore.FrameValueSQL`) and writes its `going_events` row; a row that conflicts rolls its value back with it.
A run a pod of the release before recorded with no node gets its node from its row, with a `frame` value of every frame that pod stored, before this build writes its first frame of it (`graphstore.WriteRun`); `backfill-graph-store` writes the same of every run recorded before this release, and of every run and frame such a pod writes during a roll or after a rollback [Backfilling the node and tuple store](/legion/dispatch/server/backfills/).
That frame writes the node under the run's `going_requests` row, which `graphstore.WriteRun` takes `for no key update`, and the node it writes no other transaction can see, let alone hold, until it commits; where another write committed the node first and another transaction holds it, a frame of the run or the backfill, the frame lets its transaction go and begins again, taking the node's row first (`lockGoingRun`), so no frame waits on a node's row while it holds the run's.
The sweep, which holds a run's node row and then deletes the run's row, waits on the frame's hold of that row, so a frame that waited for the node there would wait on the sweep as the sweep waits on it; the restart is what keeps that from happening, and it costs the frame one more transaction.
A read of the graph answers an interaction to the credential that asked it and to nobody else, with its words as its excerpt, cut at 240 runes as every edge's excerpt is, and under no issue, and a run whose author is nobody to nobody; a read of the run's own address, `dispatch://interaction/<uuid>` (`GET /api/v1/references?to=` or `?from=`), answers its words whole as the node's `text`, behind the same predicate.
A read of that address answers the node's `frames` too, each `frame` value as `{sequence, name, data}` in sequence order, behind the same predicate; an edge at the run carries none of them, and no other kind of node carries the member.

A write made for a run names the run in the `Dispatch-Going-Run` request header (`contracts.GoingRunHeader`), and `api.GoingCaller` sends it on every write it makes for its `Run`.
`withinGoingRun` (`api/going_run_header.go`) reads the header once per `POST`, `PATCH`, `PUT` or `DELETE`, inside the project and session scope checks and outside the key layer: the run must be one the record holds, live (`now() < ends_at`, whatever frames it has stored) and the caller's whole credential's (`graphstore.NamesCredential` and `model.Actor.SameCredential`), and anything else, a header that is no uuid or is sent twice among it, answers `404 GOING_REQUEST_NOT_FOUND`, the stream's answer for a run nobody holds, before the write runs, so nothing is stored and no key is claimed.
A repeat for an ended run bypasses the run's refusal only when the keyed layer can answer without running its handler.
[`going_run_header.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/going_run_header.go) and [`request_keys.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/request_keys.go) define that decision; a refused run authorizes no handler execution or recovery writes.
The key's digest holds the run header [Keyed writes](/legion/dispatch/server/keyed-writes/), so a repeat that names another run, or none, is `422 KEY_REUSED`.
A run the check admits rides on the request's context (`store.WithRun`), every write batch built on that context carries it (`store.NewWriteBatch`), and `graphstore.QueueWrite` and `graphstore.QueueCaused`, which `graphstore.Write` and `graphstore.Caused` run, append one `changed_by_run` tuple from each node the write marks changed to `interaction/<uuid>`, in the write's own transaction and under its own cause, once for each node and run: the comment a comment write creates, each block whose words a version adds, changes or restores and each it drops, the issue, document, ask and message nodes their creates make, the issue's node an issue's own `PATCH /api/v1/issues/{key}` writes when it changes any field (written for a run alone, restating the issue, under the `PATCH`'s own event), the ask whose answer state `asks.Settle` writes (an answer, a resolution, a decline, an issue's close or reopen), the ask a follow or an unfollow states its `followed_by` out of, the reasoning nodes, the node a pointer goes out of and the node whose state moves, and never an author's `person` or `session` node.
An edit of an ask's words (`PATCH /api/v1/asks/{id}`) or of a comment's words (`PATCH /api/v1/comments/{id}`) writes no store node of its own, so for a run alone, and only when its words changed, it writes the ask's or the comment's node as the issue's `PATCH` writes the issue's, restating it under its own `ask.edited` or `comment.edited` event, and that node is marked; a comment whose row names no node is no node of the store, and its edit writes none.
An edit of an issue message's words (`PATCH /api/v1/messages/{id}`, only when its words changed) and the delete of a comment or an issue message (`DELETE /api/v1/comments/{id}`, `DELETE /api/v1/messages/{id}`) write the post's row alone in the same way, so for a run alone each writes the post's node too, restating it under its own `message.edited`, `comment.deleted` or `message.deleted` event, and that node is marked; the delete leaves the node live, as it leaves the row in its thread.
The delete route (`removeArtifact`) removes an untouched document of an open issue in one transaction: it states the document's node gone, retracts each `changed_by_run` tuple that node states, deletes the row, whose keys cascade, and removes each lens on the document the delete left stale, so a run that changed the document neither lists nor counts it once it is removed, as the [run-attribution tests](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/artifact_removal_run_test.go) read; the document guide's [Deleting a document](/legion/dispatch/documents/#deleting-a-document) lists the deletes it refuses.
A document an earlier build's delete marked keeps its address: an upload under its name or its slug is refused `410 ARTIFACT_DELETED`, and every restore is refused `409 RESTORE_NOT_AVAILABLE`, since this Dispatch restores no document ([artifact lifecycle implementation](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/artifact_removal.go)).
The [document guide](/legion/dispatch/documents/) describes the document page.
The [HTTP API reference](/legion/dispatch/reference/api/) and [HTTP API v1 reference](/legion/dispatch/reference/api-v1/) list the document lifecycle routes and their refusals from the source declarations in `internal/dispatch/api/route_*.go`.
Read these descriptions in the same checkout, or generate the reference pages from the same build, rather than using a deployed page from another build.
A write on a context with no run appends none, so the block-index reconciliation tick, which indexes a version of more than 2,000 blocks or one with no rendering out of its request, names no run.
A document's settlement carries no run either (`docs.Service.settleRoomWithin`), even the one an issue's close runs on the closer's context before it closes (`settleIssueBeforeClose`): it saves what the room's writers left in it, so the asks it retracts or restores and the blocks it indexes name no run.

The delete of a comment or an issue message whose text a run gave its model ends that run's stream for every reader after it, as the stream route's description in `GET /api/v1` says (`goingWithdrawal`, `internal/dispatch/api/going.go`).
A read of the run's own address answers the same as the node's `frames`: the one withdrawal frame the stream writes, `error` with `ANSWER_WITHDRAWN`, at the sequence of the run's ending, or at the sequence its ending would take where the run has stored none, and none of the frames the run stored.
The read writes nothing.
Both views use the same deleted-post test (`graphstore.RunWithdrawnSQL`) and current-source access decision (`refs.ShortCardSourcesReadable`).
The graph reads that decision and the selected frames in one statement snapshot.
>>>>>>> source

