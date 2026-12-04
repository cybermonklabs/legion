---
title: API errors
---
## Input errors

Each item below names a status and code, then its meaning.

- `400 NUL_CHARACTER`

  Caller text holds a NUL character (U+0000), which PostgreSQL's text and jsonb cannot store:
  any string in a JSON body a route decodes, member names included, a multipart upload's field or markdown file, or any route's path or query parameter.
  It covers every parameter, field and member a request carries, including ones the route does not read.
  The message names where it stands (`title`, `options[1].label`, `file`, `path parameter session_id`, `query parameter label`), with a NUL in a name the caller wrote shown as `\u0000`, and the character's position, counted from 1 in UTF-16 units; nothing is written.
  A NUL a browser edit puts in a live document is written as U+FFFD, which is what CommonMark reads one as, in the document's version and every read, a block's id included, an anchor's quote and an ask block's question and options, and a quote, a `# Title` quote and a `heading:` anchor are matched against that text.

- `400 INVALID_UTF8`

  Caller text holds a byte that is not UTF-8, which PostgreSQL's text cannot store:
  a multipart upload's field, its markdown file or a binary file part's `Content-Type` (`file Content-Type`), or any route's path or query parameter (`%FF`).
  JSON cannot carry one, since decoding writes it as U+FFFD.
  The message names the field, the byte and its position, as `NUL_CHARACTER` does; nothing is written.

- `400 ARTIFACT_INPUT`

  An artifact upload's multipart body the parser cannot read, such as a part header holding a control character, named with the parser's reason.
  A body past the upload's size limit stays `413 CAP_EXCEEDED`, and a file part the server cannot spool to its temporary directory is `500 INTERNAL`, logged.
  A markdown document uploaded to an agent's conversation is refused with this code too:
  it holds files and images, and a document belongs to an issue or a project.

- `400 DUE_DATE_INPUT`

  An issue create or PATCH (`POST` / `PATCH /api/v1/issues` and `/api/v2/issues`) carries a `due_date` that is neither JSON `null` nor a calendar day `YYYY-MM-DD` from `0001-01-01` to `9999-12-31` formatting back to itself with no trimming; nothing is written and no event is appended.

- `400 INVALID_SESSION_ID`

  An agent artifact route's `session_id` is empty or holds `/`, `?`, `#`, whitespace, a control character or a character that ends a reference in text, so no reference could name what it owns; nothing is written.

- `400 QUERY_KEY_UNKNOWN`

  On `/api/v2` but the rows of the INFRA-979 tree and the test hooks (`/api/v2/_test/…`), and on the `/api/v1` path of a decoded row served in both versions: the query names a key the route does not declare, a misspelt filter among them.
  The body is `{code, error, key, declared}`, `key` the key and `declared` every key the route declares, sorted, `session` among them; nothing is read or written.

- `400 INVALID_QUERY`, `400 INVALID_LIMIT`, `400 INVALID_OFFSET`

  On `/api/v2` but the rows of the INFRA-979 tree and the test hooks, and on the `/api/v1` path of a decoded row served in both versions, a query value outside what its key takes, named with the key and what it takes: a value no `enum` lists, a boolean that is not `true` or `false`, a time that is not RFC 3339, an integer outside its bounds, a `sort` field the route does not sort by, a key given twice that takes one value;
  a `limit` outside the route's bounds (`INVALID_LIMIT`, naming the bound), or an `offset` that is no integer of 0 or more (`INVALID_OFFSET`).
  A delivery read of the INFRA-979 tree answers `400 INVALID_QUERY` at both versions only for a time its own handler cannot take: a `from`, `to` or `at` that is not RFC 3339, or a window that is empty or longer than 84 days.

- `400 POSITION_INVALID`

  `/api/v2` alone: a log's `after` past its last written position, or an `after` or `before` not written as the log's position field is, naming the parameter and the field.

- `400 STATE_INVALID`, `400 INVALID_KIND`

  On `/api/v2`, and on the `/api/v1` path of a decoded row served in both versions, a body keyed by `state` (a `PUT` to a `…/state` route) whose `state` names no state the route takes, or none, and a mark whose `kind` names no kind it takes, each naming the ones it takes.

- `404 NO_ROUTE`

  `/api/v2` alone: no route serves the method and path; the body's `hint` is `GET /api/v2 lists every route`.
  `/api/v1` answers the same case `404 NOT_FOUND`, "no route for …".

- `410 API_V1_ENDED`

  `/api/v1` alone, once the instant `DISPATCH_API_V1_END` names has passed (see the [configuration reference](https://cybermonklabs.github.io/legion/dispatch/reference/configuration/)); the body's `hint` is `GET /api/v2`.

- `409 ID_AMBIGUOUS`

  The id in a route's path is written short
  — 8 or more characters of the hex digits and hyphens an id starts with, read without case — and two items or more carry it.
  The body carries `candidates`, each with its `kind`, its whole `id`, its `ref` (the whole `dispatch://` reference), the issue key or project document that owns it, and its `first_line`, which is left out for a direct conversation the caller is not in.
  Write more of the id.
  An id written short that names one item is resolved before the route's handler runs, so the handler, the project-scope check and the response all read the whole id;
  one that names none answers the 404 that route answers for a whole id that names none, and a value that is no short id at all
  — fewer than 8 characters, or not hex — gets the answer it has always had.
  The ids this covers are an ask's, a comment's, a message's, a document's and a document block's;
  an id in a request body (`reply_to`, `ask_id`, `in_reply_to`) and the `artifact=` filters are read whole, since the programs that write them hold the whole id.

## Document errors

Each item below names a status and code, then its meaning.

- `404 TARGET_NOT_FOUND`

  The quote requested by an anchor or document edit is absent, or the block id a block read (`GET /api/v1/artifacts/{id}/blocks/{block_id}`) names is not in the live document.
  It also answers a reply's `quote` that the block it names does not hold, or an `occurrence` past that quote's last match, on each route that takes `reply_to_block` or `in_reply_to_block`.

- `409 TARGET_AMBIGUOUS`

  A quote matches more than once without an `occurrence`; the response includes candidate ranges and context.
  It also answers a reply's `quote` that its block holds more than once, sent without an `occurrence`, on the same routes, with no candidate ranges: a position inside one block means nothing to the reply's writer.

- `400 TARGET_SPANS_BLOCKS`

  A document edit quote crosses textblock boundaries.

- `400 REPLACE_FIELDS`

  A `replace` names no `with` (a JSON `null` is none), or carries a member besides `op`, `find`, `with` and `occurrence`, whatever that member holds (`markdown`, `markdown: ""`, `text`, `replacement`); nothing in the batch is written.
  Such a replace was read as an empty `with`, which deleted the text its `find` matched, or applied beside a member it never read; `with: ""` still deletes the match on purpose.
  The message names the operation and each such member: `operation 1: replace names no with, which would delete the text find matches, and carries markdown, which replace does not take; …`.

- `400 TABLE_WIDTH`

  A table-row fragment holds text in a cell past its target table's width; blank cells there are dropped.

- `409 ANCHOR_MISSING`

  A browser submitted a `mark_id` that the server did not observe in the live tree, in the second it waits for the document's next update and in one last read of the document when that wait ends.
  A mark no ask or comment row records is swept from the document a minute after a settlement first saw it.
  A mark whose `by` names a user with a browser on the room is kept instead, so a composer left open sends, and a mark a closed or offline tab left behind goes a minute after that user's last browser left the room.

- `409 ANCHOR_ORPHANED`

  An operation needs a mark whose anchored text has been deleted.

- `400 INVALID_ANCHOR`

  An anchor must provide exactly one of a nonempty `quote` or nonempty `mark_id`, with its document artifact.

- `400 INVALID_MARKDOWN`

  Uploaded document content cannot be represented by the Proof schema, such as a table row holding text in a cell past its delimiter row's width, which a pipe inside code or a link that is not backslash-escaped makes.
  A Markdown document nests at most 100 blocks (quotes, lists and their items, typed blocks, and footnote definitions), of them at most 32 typed blocks inside one another whatever other blocks stand between them, and one textblock's inline markdown at most 100 marks (emphasis, strong, strikethrough, links, images, and code);
  deeper content is refused naming the line.
  An accepted suggestion whose blocks nest within those bounds but land deep enough that the document would nest past one is `INVALID_OP` on `replace_with`, naming how many blocks, or typed blocks, the result nests.
  Malformed edit replacements report `INVALID_OP`.
  A typed block's `block[]` value that is not canonical block references joined by exactly one space is refused naming the attribute and the value, as any attribute value the schema refuses is.
  A write introducing a `block[]` pointer to an existing block whose type the attribute's `targets` do not allow is refused naming the typed block, the attribute, the reference, the target's type and the allowed types, on every route but `POST /edits`, which answers it `INVALID_OP` on `attributes`;
  a browser's edit is never refused for a pointer.
  An upload that moves an open anchor's quote where that anchor cannot stand - an ask's quote into a code block, or any open ask's, comment's or suggestion's quote into the front matter - and leaves no copy where it can is refused naming the anchor, its quote and where the text landed:
  move the text out, or resolve the anchor first.
  A copy there beside the original is taken, and the anchor stays on the original.

- `400 INVALID_CI_CHECK`

  A document write leaves a check block carrying `ci_check` that breaks one of the four rules of a check CI proves (`docs.CICheckRuleIn`), and the message names the block, its `ci_check` and the rule: `check <id> (ci_check "<name>"): <rule>`.
  The rules, in the order they are read: `a check proved by CI carries no run`; `ci_check takes when of before_merge`; `a check proved by CI names its negative control`;
  and, read in the write's transaction, `this check already holds a recorded result, so it does not become CI's; write a new check block under a new id and delete this one`.
  Every route that writes a document refuses it - an issue's create, an upload of a document or a version, `POST /edits` and its attribute operations (never wrapped into `INVALID_OP`), and a rebuild from supplied markdown - for each check block the write adds and each one whose `ci_check`, `run`, `when` or `negative_control` it changes, compared by block id with the document before the write;
  an edit elsewhere in a document never meets another writer's block.
  A blank `ci_check` names no run.
  A browser's edit is never refused: settlement removes such a block's `ci_check` and posts one `block.invalid` naming the block, the rule as `reason` and `block_type: "check"`.

- `403 DOCUMENT_WRITER_NOT_ARCHITECT`

  On an issue Legion runs, a version of the issue's spec (its primary document) or of its Verification document is written only by a person, by an architect of the issue, or by an architect of an issue above it (`internal/dispatch/api/spec_writer.go`).
  A person is a request whose credential holds the `person` scope, a person at a browser among them, or Dispatch's own system writer.
  An architect is the session of an `architect` row of the role holders on the issue's parent chain (`PUT /api/v1/issues/{key}/role-holders`).
  The chain climbs only to a parent of the issue's own project, so it ends at the first ancestor of another project, as at a root.
  Legion runs an issue when it or an issue of its own project above it carries the label `legion`, in any case.
  Each route that writes such a version refuses every other writer with this code, before it stores anything or appends an event, and the server logs one line for each refusal:
  an upload, an edit or a named version of the document, a file uploaded to the issue under the name `verification.md` among them;
  the reword, the retraction or the resolution of a block ask in it;
  a create under a parent, which writes the new issue's spec;
  and a close and a reopen, which write the asks in the spec, a move under a parent, which changes who can write it, and a `labels` or `parent` write that takes the issue out of Legion, after which any session can write it (`PATCH /api/v1/issues/{key}`, `POST /api/v1/issues/{key}/status-change`).
  A create and a move are judged on the issue as the write leaves it, with the architects of the new parent's chain.
  Under a parent of another project, the issue is judged as a root, which the check does not judge.
  Every move under a parent is also judged, wherever the new parent is, as it stands, on the chain of each issue of the moved subtree that Legion runs before the move: the issue's own chain when Legion runs it, and else the chain of each issue under it that carries the label `legion` and that it reaches through parents of its own project.
  So when the moved subtree holds such an issue, only a person, or an architect at or above each of those issues that is also at or above the new parent when the new parent's check judges the move, can make it, and the refusal names the first issue whose chain refuses the writer.
  An architect that took the label off its own tree, or moved its own issue out to the root, cannot then move another tree's issue under it to get the right to write it.
  The session of the project's Legion daemon, `legion-daemon:<project>`, passes a close, a reopen and a write that takes an issue out of Legion too, but it passes neither check of a move.
  While the project's `proven_sessions` is on (`PUT` and `DELETE` for [`/api/v1/projects/{key}/proven-sessions`](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/)), an architect's session and the daemon's pass only on a credential that proves that session, a broker token of it.
  The message names the session, the write and the issue, who can make the write, the role the session holds on the issue and each architect session Dispatch records on the chain, and it ends:

  - The refusal of a move under a parent, and of a write that takes the issue out of Legion (an unlink by `unlink_children` among them), ends ``A suggestion or a comment cannot carry this write: ask one of the writers this message names, a person by `dispatch ask`.``

  - The refusal of a document write, a create, a close or a reopen ends `Propose the change with a suggestion or a comment.`

  A refusal for proof names the project instead, says that the request's credential does not prove the session, and ends with neither sentence.
  The check holds the issues of a project only once Dispatch has taken a role-holder publication for an issue of that project, which marks it (`project_role_holder_marks`), so nothing changes for a project until its daemon publishes its first role holders.
  A create under no parent is not checked, nor is an anchored comment, ask or suggestion: such a write adds only its writer's mark around words others wrote, and a comment or a suggestion is how a worker proposes a change to the architect.

- `409 DOC_SCHEMA`

  A stored tree is outside the Proof schema, such as one holding a node more than 1,000 levels below the document, a node attribute value nesting more than 100 arrays and objects, or a mark attribute value nesting more than 99;
  settlement writes no version of such a tree.
  Every route that starts from that tree answers it alike, with one message - reading its text or blocks (`/text`, `/blocks`), editing it (`POST /edits`) and naming a version (`POST /versions`) - and a schema refusal of a tree the request itself produced is a `500`.
  The message names the repair, a replacement from markdown, says that it discards every part of the document's current content that the markdown leaves out, and says that a person decides whether to replace the document.
  The replacement is an upload of markdown under the same document name;
  an upload preserves every open ask block, and is refused `400 INVALID_ASK_BLOCK` for an ask block that breaks the ask content rule, as a new document is.
  The document websocket admits no connection to such a room:
  it completes the upgrade and closes with code `4409` (reason `DOC_SCHEMA`, `DOCUMENT_SCHEMA_CLOSE_CODE` and `DOCUMENT_SCHEMA_CLOSE_REASON` in `packages/contracts`, generated into Go) before any sync, so a browser editor never receives a tree it would normalize and write back.

- `409 DOC_NEWER_CONTENT`

  A stored tree holds an element this Dispatch process's build does not know:
  a node, mark or typed block its schema manifest does not name, an attribute a typed block does not declare, or a value an enum attribute does not list.
  Two builds serve one database during a release, so a newer build can have written it;
  a tree that also holds a known element in a broken shape is this code, not `DOC_SCHEMA`.
  Every route that starts from that tree answers it alike, with one message that names the element, says to try again in one minute, and says that a replacement deletes the element.
  No route repairs it: an upload or replacement over it is refused with this code and leaves the document unchanged, and settlement writes no version of it.
  The document websocket admits no connection to such a room:
  it completes the upgrade and closes with code `4425` (reason `DOC_NEWER_CONTENT`, `DOCUMENT_NEWER_CONTENT_CLOSE_CODE` and `DOCUMENT_NEWER_CONTENT_CLOSE_REASON` in `packages/contracts`, generated into Go) before any sync.
  The Hocuspocus provider reconnects on that code with its backoff, so a later connection can reach a build that reads the document.

- `409 DOCUMENT_UNLOADABLE`

  A document's stored history does not decode, so nothing can read or open it.
  A rebuild from its latest saved version (`POST /api/v1/artifacts/{id}/rebuild`) discards every edit made after that version, and a person decides whether to do it;
  the dashboard offers that rebuild for this code alone.
  A room or store that could not serve the document stays `503 DOC_SERVICE_UNAVAILABLE`, which is retried, not rebuilt.

- `409 DOCUMENT_LIVE`

  A rebuild found the document resident in this server or in another Dispatch process on the database (it asks every member, and waits 500 ms at most for the answers):
  open in an editor, or left by its last editor less than 90 seconds ago (a room stays resident a minute after its last peer leaves, and the sweep that evicts it runs every 30 seconds).
  Nothing was deleted.
  The message says whether this process or another one holds the document, names the latest saved version N a rebuild from it would discard every later edit back to, and tells the caller to stop and ask a person whether to rebuild the document after two minutes;
  it offers no other repair.
  A rebuild also answers this code when the document's head moved while it ran, because of another rebuild or an edit;
  that message names the same saved version and says that another rebuild may already have repaired the document, so the caller reads it again and asks a person only if it still does not load.
  One `DOCUMENT_LIVE` names no version and no discard: `document <id> is already being rebuilt`, while a rebuild of it runs in this process, which says only that and offers no repair.
  One builder makes every other one (`liveRebuildRefusal`, `docs/rebuild.go`).

- `409 DOCUMENT_LOADS`

  A rebuild found that the document's durable history loads.
  Nothing was deleted.
  The message names the latest saved version, says that Dispatch rebuilds only a document whose stored history cannot load, and tells the caller to stop and ask a person what to do with the document;
  it offers no repair.

## Comment errors

Each item below names a status and code, then its meaning.

- `400 INVALID_COMMENT`

  A reply must target a thread-root comment.
  A reply's `quote` and `occurrence` are refused with it too, the message naming the field: an `occurrence` without `quote`, a `quote` without `reply_to_block`, an empty `quote`, and an `occurrence` below 0.

- `403 NOT_AUTHOR`

  Only a comment's author may edit it.

