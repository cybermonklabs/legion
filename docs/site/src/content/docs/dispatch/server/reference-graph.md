---
title: Reference graph
---
## Reference graph

Mentions (`dispatch://` references, and dashboard URLs at an address of the server's: `DISPATCH_SERVER_URL`, a served address or a former address) in document versions, ask questions, comment bodies, and issue messages are indexed into `refs` on every write;
migration `0032_refs_provenance` gives each edge a `kind`, `created_at`, and `source_seq` (the mention's publication position in `events.id`), and creates the `graph_edges` view, which unions those mentions with the structural relations already stored on the node tables (`child_of`, `attached_to`, `anchored_to`, `owned_by`, `replies_to`, `followed_by`).
A tab of an issue that is a view of the issue, as the dashboard's pages file (`packages/contracts/src/dashboard-pages.json`, which the server embeds as the copy `internal/dispatch/text/dashboard-pages.json`) names them, is a mention of the issue: its page (`/issues/<KEY>/activity`) and its reference (`dispatch://<KEY>/activity`, and `dispatch://<KEY>/log` for the Conversation tab) are each an edge to the issue, and a document's page by the singular `/issues/<KEY>/artifact/<slug>` names the document as the plural does.
The name of a typed block's `block[]` attribute is an edge kind too:
each block the attribute points at is an edge of that kind from the typed block ([migration `20261101144855`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/migrations/20261101144855_block_pointer_links.up.sql)).
`GET /api/v1/references?to=<ref>` lists everything that points at a node and `?from=<ref>` everything it points to, cross-project, among the nodes the caller can read, and answers no restricted member (`403 RESTRICTED_MEMBER`).
A node the caller cannot read, whatever its kind, is answered just as a missing node is, by that read and `GET /api/v2/references`, by `GET /api/v1/issues/{key}/references` and `GET /api/v2/issues/{key}/references`, and by every other read that resolves nodes through `refs` (each kind's `declareNodeKind` declaration names its access rule):
the `404` of a missing node as the node read, no edge or row as an edge's other end and no place in a total or a page, and, where a node the caller can read names it, no `issue_key` and no `parent`, but for a comment's or an ask's, which is then its own issue.
A row whose other end is a node kind the running build does not know (a newer build's, read during a rolling deploy) is left out of every list and every count that build serves (per-kind `declareNodeKind` declarations in `refs` name the kinds it knows; `refs/visibility.go` holds final initialization and lookup).
The [provenance migration header](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/migrations/0032_refs_provenance.up.sql) owns its anchor precondition.

`GET /api/v1/reference-rows?to=<issue>&surface=&kind=&node_kind=&limit=&offset=` (served at `/api/v2/reference-rows` too, by one row, `internal/dispatch/api/route_api_v2_reference-rows+get.go`) reads an issue's Referenced by list one page at a time, as one surface of the dashboard draws it.
The list is the edges `GET /api/v1/references?to=<the issue>` answers that the surface draws, grouped by source (the citing node's document, else the ask, comment or message a block of one belongs to, else the node), each source in the place of its newest edge and its edges in that read's order, so a page holds the 20 rows the dashboard draws at a time, where the whole read answers every link of the issue.
`to` names the issue (`400 INVALID_REFERENCE` for any other target);
`surface` is `header` (today's issue page) or `details` (the new page's Details, which also leaves out each edge whose citing item is an ask, a comment or a message of the issue itself);
`kind` and `node_kind`, each a comma list and each required (`400 INVALID_QUERY`), name the edge kinds and the citing node kinds the page draws, and an edge of any other kind is no row.
The answer is `{items, total, limit, offset}`, `total` null and `limit` 1 to 200 (default 20), each item the edge as the whole read answers it, with each excerpt's `text_tree` for a caller that sends `Dispatch-Trees: 1`, carrying the footnotes of the same 16 documents the whole read gives footnotes to (`footnoteDocumentsMax`);
beside it `node`, the issue as `GET /api/v2/references` answers it, `sources`, `{key, nodes}` for each source the page holds rows of, `nodes` the distinct citing nodes among all of the source's rows, and `more`, whether the list holds a row after the page.
`GET /api/v1/reference-row-count?to=<issue>&surface=&kind=&node_kind=` (and `/api/v2/reference-row-count`) answers `{count}`, the rows the pages with the same parameters hold joined, in one statement that counts them from each link's ids with every check the whole read makes and no read of a node (`refs.ReferencedByCount`).
Both leave out each edge whose source the caller may not read by the source's rule (`refs.sourceReadable`; `refs.ReferencedByQuery.Viewer`): its project or conversation, or access's own clause of a person, a session or a role (`access.PersonClause`, `SessionClause` and `RoleClause`), a page held to the clause of the role or session it names, and the reservation of what owns it, a block of a document held to its document's and a block of an ask, a comment or a message to its item's, which holds for every caller.
Both answer `404 NOT_FOUND` for an issue that does not exist, that the caller may not see, or whose project the caller may not read; the page route answers that 404 before it reads any link.
No node of a page names a node the caller may not read by the same rule or by its own reservation: a node's `parent` of any kind, with its `parent_version`, or the `issue_key` of the issue a node belongs to, is left out where the whole read names it; the node's own `ref` stays.
A block the caller may not read decides nothing of another row: a block of a document that moved is answered, on a page and in the count, as the whole read would answer it if that block cited nothing.
A page and a count each read the caller's grants and their rows in one repeatable-read, read-only transaction with JIT off, as the whole read runs with JIT off (`inReferencesListRead`), so a grant revoked during a read lets no row of its project through; a page past the first checks the rows before its offset again.
The count, in that transaction, is sent as one pipeline that plans it once for each connection (`force_generic_plan`, under pgx's cached statements), so a server whose `DATABASE_URL` sets `default_query_exec_mode` to another mode than `cache_statement` plans it again on every request.
`GET /api/v1/reference-targets` and `GET /api/v2/reference-targets` return `gone: true`, `ref`, and `kind` for a target in a project the caller cannot read, just as they do for a missing target.
This applies to every target kind, including issues, asks, comments, messages, documents, and their blocks.

Each block of a document is a node of the graph too (migration `0121`).
Its reference is the document's with `#b-` and the block's id, percent-encoded as `encodeBlockId` (`@legion/contracts`) writes it:
`dispatch://KEY/spec#b-<id>`, `dispatch://KEY/artifact/<slug>#b-<id>` or `dispatch://PROJECT/artifact/<slug>#b-<id>`.
Text cites a block only while its id holds at most 256 bytes decoded (`text.MaxBlockIDBytes`), and any node only while its target id, the id its edge is stored under (`text.TargetID`:
an issue's key, a document's `<KEY or PROJECT>/<slug>`, or `agent/<session id>/<slug>` for an agent's conversation's file, a document block's `<KEY or PROJECT>/<slug>#<id>`, a comment's or message's block's, an ask's part's or a lens's finding's `<item kind>/<item id>#<id>` (`ask/<ask uuid>#<part id>`, `lens/<lens uuid>#<id>`), a component's `<PROJECT>/<id>`, an ask's, a comment's or a message's id, and an interaction's, a lens's, a risk's, a constraint's or a result's uuid or a lens kind's slug), holds at most 2048 bytes (`text.MaxTargetBytes`), since `refs` and `block_refs` hold it in B-tree keys and neither a slug nor an item id has a bound of its own:
text citing past either is written with no edge.
The bounds decide only what the graph indexes.
Every write is taken whatever the length of a block id it names (a seeded spec, an upload, an `insert`, a rebuild, an accepted suggestion, a browser's edit);
a block carrying an id past 256 bytes is no node, and the server logs a warning naming the document, the longest id's length and the bound, and writes the version.
A route reads the reference it is given whatever its length (`text.ParseRef`):
`?to=`, `?from=` and `GET /api/v1/block-links` read a node of any name, and a block whose id is past 256 bytes is `404 NOT_FOUND`, no node.
An ask block and an anchor in a block are written under an id of any length ([migration `0127`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/migrations/0127_asks_block_id_key.up.sql) and [migration `0128`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/migrations/0128_comments_anchor_block_id_key.up.sql)).
A mention written inside a block starts at the innermost block holding it, so `?to=` a cited node names that block, whose `document` is the citing document;
a document's own read also lists the links at its blocks, each edge naming its block as `block`, and `?kind=part_of` on a document lists each of its current blocks, none while its delete marks it, until its restore (`loadBlockNodes`).
When the document's text may be read, a block reference pinned to a version of its document, `#b-<id>@v<N>` with N at most 9223372036854775807, reads the block as that version held it:
the node's `pin` carries the block's text at `N` and says whether the block is `unchanged`, `changed` or `removed` since.
`GET /api/v1/block-links?from=<document>&to=<document>` lists the links from the blocks of one document to the blocks of another.
A typed block's `block[]` attribute holds canonical block references joined by one space, and its `targets` limit the types of the blocks it points at:
an agent's or API write introducing a pointer to an existing block of another type is refused, a browser's write never is, and every block-aware read lists a pointer's edge only while its target has an allowed type, so retyping the target hides or shows it.
Block schema 21 reads and keeps a plan task's `needs` that names a task of another issue, such as `dispatch://ACME-2/artifact/plan-md#b-build`.
Structured document writes cannot introduce such a need before schema 22.
When a writer can introduce one, its target must be a visible `plan_task` block of an issue in the same parent tree.
An unreadable target is refused as missing.
Within one issue, `needs` still points only at the document holding it.
Saving a need does not select or run a plan.
Text stored before the release, and text an earlier build writes during the roll, is indexed by the server's block-index reconciliation (lease `block-index`), with no command run.
A late block index publishes every mention no earlier read could have listed at the `references.published` event its own transaction appends.
Already published mentions keep their positions, including a document's mention moved onto its blocks; creation and excerpt provenance stay unchanged, and graph tuples keep the indexed version's event as their cause, or the sentinel where no event recorded it.
A pass that publishes no mention appends no event.
The event's payload names the document (`artifact_id`), its indexed `version` and that version's `version_event_id`, null where no event recorded it.
The event has no owner, is quiet and wakes nobody, and enters no owner's history or NATS topic.

A comment and a message are blocks too (migrations `0142`-`0144`).
The server splits a body into its top-level blocks as the document parser reads them, each block the text as its author wrote it (a body the parser refuses, such as one holding block HTML, splits at blank lines into blocks of type `text`;
a body of only whitespace has none), and names them `b1`, `b2`, …, never minting a number twice in one item.
A block's reference is its item's with `#b-` and the id:
`dispatch://KEY/comment/<id>#b-<id>`, `dispatch://PROJECT/artifact/<slug>/comment/<id>#b-<id>` or `dispatch://KEY/message/<id>#b-<id>`, and a comment's or message's dashboard page with a `#b-` fragment names it too.
Its graph node is kind `block`, id `comment/<uuid>#<id>` or `message/<uuid>#<id>`, whose `parent` is the comment or message;
`graph_edges` stores it under the kinds `comment_block` and `message_block`, which a build without item blocks skips as unknown kinds.
A mention in a comment or issue message starts at the block holding it, so `?to=` a cited node names that block and counts each citing block once;
a comment's or message's own read lists the links at its blocks, each naming its block as `block`.
A direct message writes no mention.
An edit of a comment keeps each block's id:
with the ids the dashboard editor carried (`blocks` on `PUT /api/v2/comments/{id}/body`, at the revision its `If-Match` names, or `blocks` and `base_revision` on `PATCH /api/v1/comments/{id}`), a block keeps the id whose span starts in it, so a moved, reworded, split (the part holding the start), joined (the first) or restored block keeps it, and a link to it stays on it;
without them, or on a `PATCH` against a revision another save replaced, ids follow the text.
Each indexed edit of a comment is a revision, and a comment block reference pinned to revision N, `#b-<id>@v<N>`, reads the block as N held it, with `pin` saying `unchanged`, `changed` or `removed` since;
a message numbers no revisions, so nothing holds its blocks as an earlier reading left them and a message block takes no pin (`400 INVALID_REFERENCE` on a route, no reference in text).
A reply names the block it answers with `reply_to_block` (a comment) or `in_reply_to_block` (a message), a `replies_to` edge to that block, and every comment and message a route or event returns carries `reply_block`, `null` when it names none.
`GET /api/v1/comments/{id}/blocks` and `GET /api/v1/messages/{id}/blocks` list an item's current blocks.
A comment or message an earlier build writes during the roll, or after a rollback, is owed its blocks (`owed_at`, set by the triggers of `0143` and `0144`), which the same block-index reconciliation indexes, at most 200 a tick, with no command run.

An ask's parts are blocks too (migrations `20261101143211` and `20261101143212`):
its question, each of its options and its current answer, in that order (`refs.AskParts`), each a text of its own rather than a span of one body, since an ask has no body
— the question as the row holds it, an option as `<label> — <description>` or its label alone, and the answer as the one line an `ask.answered` summary renders it.
What identifies a part is its type and its text, and for the answer part its answerer, so the same answer from another person is a part of its own (`askAnswerPart`).
Parts are named `b1`, `b2`, … as an item's blocks are, and an edit keeps each id the same way, except that an answer is replaced rather than reworded:
`itemblocks.Align` takes the types a new block replaces instead of rewording as an argument of its own, which every caller fills, and the ask's index passes the answer part's (`refs.AskAnswerPart`), where a comment's and a message's pass none.
A later answer is a new part, so a reference to the answer it replaced reads `removed` where one to a reworded option reads `changed`.
A part's reference is the ask's with `#b-` and the id:
`dispatch://KEY/ask/<id>#b-<part>` or `dispatch://PROJECT/artifact/<slug>/ask/<id>#b-<part>`, and an ask's dashboard page with a `#b-` fragment names it too;
pinned, `#b-<part>@v<N>` names a revision of the ask's parts, as a comment's block pins a revision of the comment, and reads the part as that revision held it.
Its graph node is kind `block`, id `ask/<ask uuid>#<part id>`, whose `parent` is the ask;
`graph_edges` stores it under the kind `ask_block`, which a build without ask parts skips as an unknown kind.
An ask's detail read, its owner's ask list, the Inbox and the ask payloads the events route serves carry the part id of each option and of the answer, with the ask's `revision`, the number a pin names (`applyAskPartIDs`);
a write's own response carries neither, nor does an ask the index has not reached, whose revision reads 0.
An ask's own read lists the edges at its parts, each naming its part as `block`, and leaves out both its `replies_to` edges, its clarification thread, and its parts' `part_of` edges unless `?kind=` names them (`refs.AskBacklinkExclusions`).
A reply names a part of an ask only when its request names the ask, `ask_id` with `reply_to_block`:
a reply to a comment names a block of that comment, whether or not the comment's thread hangs under an ask, and so does the delivery callback `POST /api/v1/comments/{id}/reply`.
A reference to a part no current revision of the ask holds is `404 NOT_FOUND` `no part "<part>" in ask <id>`.
An ask any build writes is owed a part index (`20261101143212`'s trigger on `asks`), which the same block-index reconciliation drains.

A node the node and tuple store addresses by its own id carries no issue key in its reference, since its location is a `part_of` tuple, so a move changes no address, or, for a recorded result, is recorded in `check_results` instead:
`dispatch://interaction/<uuid>`, `dispatch://lens/<uuid>`, `dispatch://risk/<uuid>`, `dispatch://constraint/<uuid>` and `dispatch://result/<uuid>`, the uuid in lowercase as the store writes it, `dispatch://lens_kind/<slug>`, and a lens's finding, `dispatch://lens/<uuid>#b-<id>`, which takes no pin, since a lens records no revision of its findings (`text.ParseRef`, and the dashboard's reader, both held to `DISPATCH_TEXT_REFERENCES`).
The dashboard has no page for any of them, so no renderer links one, and a read answers a node of such a kind only once the build registers that kind in `nodeRegistry`, as for every kind (above).

```bash
DATABASE_URL=postgres://... envoy-dispatch rebuild-refs
```

reparses every source and reconciles the index with the text (surviving edges keep their provenance, edges whose source row no longer exists are removed), marks every document owed a block index and every comment, message and ask owed a block index of its own blocks, an ask's parts included, which the server's block-index reconciliation then indexes, and prints `rebuild-refs: documents=N asks=N comments=N messages=N orphans=N edges=N blocks_owed=N items_owed=N`, `blocks_owed` being the documents it marked and `items_owed` the comments, messages and asks.
It leaves a retired document's references as they are, reading the retirement under each document's owner lock, the lock a retirement takes, and lists no retired document, so `documents` counts none of them.
It reads `DISPATCH_SERVER_URL`, or `dispatch.serverUrl` in `envoy.json`, the same way the server does and refuses an empty value:
dashboard-URL mentions are recognised only against it and the addresses beside it, so an empty URL would drop them all.
It reads `DISPATCH_SERVED_ORIGINS` and `DISPATCH_FORMER_ORIGINS` too, and refuses before it opens the database what the server refuses at its start (`rebuildRefsOrigins`), so a link at a served or a former address keeps its edge.

A picture in a message, comment, reply, ask question, answer or resolution reason is CommonMark's image syntax whose address is the picture's own Dispatch reference, versioned:
`![<file name>](dispatch://<owner>/artifact/<slug>@v<N>)`, where the owner is an issue key, a project key, or `agent/<session id>` for an agent's conversation.
The reference inside is indexed as any mention is.
An agent's conversation's file is `dispatch://agent/<session id>/artifact/<slug>[@vN]`, the session id as written, and its dashboard page `/agents/<session id>/artifacts/<slug>[?v=N]` names the same artifact;
a session id holding a `/`, `?`, `#` or whitespace names nothing.
`graph_edges` has no structural edge for such a file (no `attached_to`, since it belongs to no issue):
it appears in the graph through the mentions that cite it.

Every node the graph reads carries eight facts, whatever its kind:
`made_by` and `made_at` (who made it and when), `changed_by` and `changed_at` (who last changed its own text or fields and when, its maker while nothing has changed it since), `parent` (`{kind, id, ref?}`, the node it belongs to, `id` that node's own id), `parent_version` (the version of that parent it belongs to:
for a document's block its changed version, for a comment's block its changed revision;
for an ask or comment written on a document the version its anchor names, for a block ask the version that first held its block, for an approval request the version it named when it opened, else the version current when it was written),
and `state` and `visibility`, the node's state (`live`, `gone`, `proposed`, `settled` or `overtaken`) and who reads it (`project`, or `author` for a node reserved for its author, which its author alone reads), as the node and tuple store holds them, and `live` and `project` for a node the store holds no row of.
A reply that names a block is part of that block.
A fact Dispatch never recorded is `[]` for an actor list and `null` for a time, a parent or a version, and `state` and `visibility` always hold a value:
a component's makers are never recorded and its times only from this release on, a document block's maker, and a block ask's version, are known only when the block is in the document's first version or Dispatch indexed the version before the one that first held it, and a comment block's making time is not known for a block found at the first indexing of a comment already edited by then (each kind's loader, named by its `declareNodeKind` declaration beside the loader in `refs`, reads its sources).
A session's facts are the ones its row in the node and tuple store records: its maker and its making time, with `changed_by` and `changed_at` equal to them, since the store records no later change, and no parent (`loadStoreNodes`, `refs/graph.go`).
A node's `kind` is one of the kinds a read of the graph answers, the kinds the server's read registry holds a loader for (`refs.ResolvableKinds`), and the OpenAPI document closes `GraphNode.kind` over them, so a reader that meets a kind it does not know, a newer build's, skips that node.
The registry's `supertag` and `attribute`, the block schema's nodes, have a predicate and no loader, so no answer carries a node of either kind and the enum leaves them out.
The headers of [`comments_written_version`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/migrations/0130_comments_written_version.up.sql), [`asks_written_version`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/migrations/0131_asks_written_version.up.sql) and [`component_facts`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/migrations/0132_component_facts.up.sql) own their version-recording and import rationale.
`dispatch read` prints the facts of the node it reads on a `Node:` line, before `Referenced by:`.

### The document a text resolves against

A `#id` in the text of a comment, an ask or a message names a question block of one document, which `refs.ScopeOf` selects from stored anchors, ownership and reply-chain precedence before checking the reader's access.
Every HTTP read that gives a page such a text names that document beside it, for the caller, as `question_document`: the document's id, or `null` where the text resolves against no document for the caller.
Each nested text carries its own: a reply, the block a reply answers (`reply_block.question_document`, the scope of the item that holds the block), a graph node's `parent`, a search hit, a person's node, and each candidate of an `ID_AMBIGUOUS` refusal.
The batched names read, `GET /api/v1/reference-targets` and `GET /api/v2/reference-targets`, names no document: a page draws each member's name with no text source.
A selected document that is missing, author-reserved to another reader, or denied by project or conversation access gives no document; the read never substitutes a lower-priority source.
A required intermediate comment or associated ask must also be readable, while an earlier local selection excludes unneeded later sources.
A comment's associated ask need not be readable where it is on the comment's own issue and holds no block, valid anchor or owner.
For a caller who may not read that ask, the comment resolves against the issue's spec in the ask's place, or against no document where the issue has no spec, and never against a later reply's or document's.
An associated ask that the caller may not read, through author reservation or through project or conversation access, adds nothing for that caller, unless the document it selects is reserved from that caller, which leaves the comment with no document.
The comment then resolves against its own remaining inputs: a readable replied-to comment first, then its own issue's spec.
A replied-to comment that the caller may not read only through project or conversation access, while it and the document it selects pass author reservation, adds nothing in the same way, and the comment resolves against its own issue's spec.
An entry of `GET /api/v1/issues/{key}/decisions` names it for the ask its `node` names, whose question, options and answer it holds, and an answered ask's row of that read's `decisions` member and of the `items` of `GET /api/v2/issues/{key}/decisions`, whose `text` and `heading` are the ask's question, names its entry's; a decision's entry and its row, a block of the document it stands in (`document`), name none, as no reading under the entry does.
An event of a post on `GET /api/v1/issues/{key}/events`, `GET /api/v1/artifacts/{id}/events` and their `/api/v2` forms carries the member at its top level for the post its payload's `id` names, and a comment's event that quotes the question of the ask it replies to carries `ask_question_document` for that ask, whose document may differ from the comment's;
both are read at every read, so an event stored before this member existed is named as one stored after, and neither is stored in a payload or carried by the live feed, whose frames every subscriber shares.
On these reader-specific text reads, an answer without the member is an older server's, from which a page falls back to asking the text's source.
Each read names the document in a statement it already sends (`refs.ScopeColumn`, `refs.ScopeColumnByKind`), so no read sends a statement or makes a round trip more for it.

A kept comment list (`GET /api/v1/issues/{key}/comments`, `GET /api/v1/artifacts/{id}/comments` and their `/api/v2` pages) and a kept page of an issue's events are each one caller's own:
the ETag hashes the caller's credential (`refs.VisibilityArg`) beside the list's watermark, or, for a page of events, the evidence of every input of each listed text's document, read in the validator's own statement (`refs.ScopeEvidenceByKind`): each comment of its reply chain, an intermediate reply its caller may not see included, the document it names, the ask it replies to, its issue's spec, and the newest visibility record of each of those nodes.
A comment list's watermark moves with every write of those inputs: the store's triggers mark each comment whose document the write decides (migration [`20261221224053_comment_list_scope_marks`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/migrations/20261221224053_comment_list_scope_marks.up.sql)), so the validator of a list and of each page of it reads no comment, and a `304` costs the same at any length.
So an ETag one reader was given is answered neither `304` nor the bytes kept for that reader when another sends it, and a visibility change written with no event still moves the ETag.
The rows a process keeps between builds of a comment list are no one reader's: each build reads again the comments marked since the kept list, and each kept row whose documents another reader may read otherwise (`refs.CommentScopesReaderBound`) that a build for another reader made, so a row is answered to a reader only once that reader's document for it has been read, and nothing else is read for its document.
At a past time a page reads its rows as they stood and each document's visibility as it stands now (`asof.CutReadTables`).

