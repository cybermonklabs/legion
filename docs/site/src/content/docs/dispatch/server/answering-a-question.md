---
title: Answering a question
---
## Answering a question

The [keyed-write layer](/legion/dispatch/server/keyed-writes/) buffers the response of a create that carries an `Idempotency-Key`, so the answer stream uses a separate request.
The requests may reach different pods, so frames must be stored outside the answering process.
A credential that names nobody cannot own a readable run, so the create request refuses it.
Stored actors omit credentials, so an answer's searches retain the asking request's credential to recheck access.

Markdown escapes do not prevent automatic links: a renderer can decode them before linking text.
The answer filter therefore removes link-like words rather than only escaping their punctuation.
A time link (`dispatch-time:`) names no place to go, so only such a link can keep its markup in a text frame.
Ordinary answer text escapes punctuation to keep the punctuation of model prose from becoming Markdown constructs.

A reader that asks for trees (`Dispatch-Trees: 1`) gets the display tree of the whole answer in the frame that ends it, as `text_tree`, from the stream and from a references read of the run.
The tree is built when the frame is read and stored nowhere: a stored tree would reach readers that did not ask for it, and would outlive the hour that an answer is kept.
A frame that withdraws the answer has no tree.

To stop your answer, send `PUT /api/v2/going-requests/{id}/cancellation`, omitting `reason` or setting it to `stopped`.
Use `reason: superseded` when another question replaces it.
Send the cancellation even when another server runs the answer.

An answer goes to the credential that asked for it.
Every personal token of a person counts as that credential while every project is public.
Once a project is private, only the token that asked gets the answer, and nobody does who does not see the project of the question.
A question of no project then answers `404` to an agent or a token whose list names a private project that its person does not see, even if they never were in it, because the answer can hold that project's words; a question that the person asked at their own sign-in still answers there.
An agent whose token lost a project counts here as one whose list still names it.
A question or a command run about a project that does not exist, or that its sender does not see, is refused then with `404 PROJECT_NOT_FOUND`, and one about such an issue with `404 ISSUE_NOT_FOUND`; nothing is stored.
A question that a release before stored does not say which token asked it, so no personal token gets its answer then.

An answer's prose can name an item the model was given before citing it, or without citing it at all.
Withdrawing an answer after its reader loses access, from its stream and from the reference graph, therefore covers every item given to the model, not only its citations, and withholds both prose and links ([source-access check](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/refs/short_card_sources.go)).
Of an answer that a build from before migration `20261224032541` ran, only its citations and posts are checked.

The room's own settlement of a document (`settleRoomWithin`) carries no run, even when a run's close of the issue triggers it, because it saves what the room's writers left and must not credit their work to that run.
The block-index tick, which indexes the versions of large documents that a write leaves to it, names no run either.
The answer worker, readers and maintenance can finish one run concurrently, so its stored terminal frame must be unique.
Read run-attribution code and API references from the same build, since a deployed page can describe a different build from the checkout.

When the document-delete flag allows the owning project, delete marks the document and keeps its address and run links through restore.
With the flag off for the project, removal of an untouched document deletes its row and run links.

