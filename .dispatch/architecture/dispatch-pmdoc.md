---
title: Proof document schema (pmdoc)
parent: dispatch-server
depends_on: [contracts, dispatch-model, dispatch-text]
paths: [packages/envoy/internal/dispatch/pmdoc]
---
Parse, render and search over the Proof document tree: the typed-block schema (`schema/blocks.json`), block-id minting and repair, and the fixtures generated from the fork's headless engine (`gen`). The package `pmdoc` imports three other packages of the server: `model`, `text` and the small byte-bounded cache `bytelru`. It also imports `internal/contracts`, the Go package of the `contracts` component, for the size limit of a markdown document (`MaxDocumentBytes`).

Core nodes and marks use typed attribute fields (`attrs.go`).
A node's `Attrs{BlockID, Core, Block, carried}` holds its id, its core fields or typed block values, and any carried attributes.
A mark's `MarkAttrs` holds its core fields and any unrecognized attributes.
An `Attr[T]` distinguishes an absent field, an explicit null and a held value.
The tree stores each core number as a `float64`, including each width in a table cell's `colwidth`.
When writing Yjs, `yjsAttributeValue` follows lib0's integer rule: a whole number with magnitude at most 2³¹−1 uses tag 125, except negative zero.
Other core numbers go to the encoder as `float64` values.

The private `carried` map preserves attributes that this build does not declare and values that do not match their fields.
It keeps those values in the form Yjs supplied so the encoders can write them back without converting them.
When a transform replaces a typed field, it removes any carried value with the same name.
Typed blocks keep their values in `BlockValues` instead, so validation can still refuse an attribute the installed manifest does not declare.
A malformed non-string `blockId` stays in `carried` on both core and typed blocks; on a typed block, validation refuses it as outside the schema.
Each core field's declaration gives its JSON name, the editor default, whether display JSON omits that default, and any live Yjs value for none.

A heading's `level` is typed only for an integer from 1 to 6.
An ordered list's `order` is typed only for an integer from 0 to 999,999,999.
When later list items reach the largest marker, the renderer repeats it: CommonMark sets the start from the first marker alone.
The decoder keeps other values unchanged in `carried`, and readers use the default of 1 for either field.
`Read` does not refuse those malformed numbers: one collaborator's write must not make a document unreadable.
Table spans remain typed numbers: the renderer already caps `colspan` at 1,000 and `rowspan` at the remaining rows, within a shared budget of 100,000 added cells.
`IntOr` uses the caller's default for NaN, +Inf and -Inf, and saturates a finite value outside the Go `int` range.
The server preserves `colwidth` but does not use the entries to size a table.

`genviews` reads the `ask` and `check` entries in `schema/blocks.json` and writes `AskView` and `CheckView` to `block_views_generated.go`.
The views read and write the `BlockValues` of a node, an opener or a patch without filling in defaults.
From `packages/envoy`, run `go generate ./internal/dispatch/pmdoc/` after changing those entries.

The schema is at version 13. A manifest element can name `since`, the version from which a build reads it, and `creatable_since`, the version from which a build creates it. Where the manifest names neither, as for each node, each mark, the `callout` and `ask` blocks and most attributes, the compiled manifest sets both to 1 (`normalizeVersions`, `manifest.go`). A build at or above `since` and below `creatable_since` reads the element but refuses a write that adds it to a document that does not hold it (`refuseUncreatable`), unless a test process is told to create it (`DISPATCH_TEST_CREATE_STAGED`, which `dispatch-server` describes).

`compileManifest` is the only function that interprets `waits_on_person`.
`TypeWaitsOnPerson` tests membership in the installed manifest's set of waiting types, and `WaitingTypes` lists them in manifest order.
The embedded manifest marks exactly one type, `ask`, as waiting; the process refuses to start if the file marks none or more than one.
A waiting type must use the content rule `paragraph+ bullet_list?`.
It must declare each attribute that the embedded waiting type reads from version 1, with the same kind, `server` flag, effective `markdown` flag (true when omitted), `since` version and, for an enum, each choice that this build reads as of the store's schema version, in order.
A choice counts only as of the lower of the store's version and this build's, so a choice that only a newer release reads, which a store that release migrated holds, does not refuse the store.
`shaped` is not required because it is read from version 12.
This server rule does not change the schema version.

Among its attributes, the `plan_task` block declares `parent` (read from version 7, created from 8), `owner` (read from 8, created from 9), and `merges` (read from 11, created from 12). `owner` is a string that names the role of the task's sub-owner. `merges` is an enum with the values `"true"` and `"false"`. This build creates `parent`, `owner` and `merges` (`TestThisBuildCreatesTheTaskMerges`). It reads the `decision` and `reading` blocks and an ask's `shaped` from version 12 and the `plan_role` block from version 13, and creates each of them from version 14, so it does not create them, unless a test process is told to create them (`DISPATCH_TEST_CREATE_STAGED`, which `dispatch-server` describes). A release that creates a staged attribute follows a deployed release that reads it (see “Stored documents” in `packages/envoy/cmd/dispatch/README.md`).

A build at version 7 does not declare `owner`. It reads a document that holds `owner` as an element it does not know (`ErrUnknownElement`), and the document routes answer `409 DOC_NEWER_CONTENT` (`TestTheTaskOwnerIsReadAtNAndWrittenFromNPlusOne`). The store's migrations `20261128205540_graph_supertags_plan_task_owner` and `20261129030553_graph_supertags_plan_task_merges` add the two attributes in that order, `20261129151022_graph_supertags_decision_reading` gives the stored schema the `decision` and `reading` blocks and version 12, and `20261201075933_graph_supertags_plan_role` gives it the `plan_role` block and version 13 (`dispatch-store`).

The display trees a read shows beside stored text (`DisplayJSON`) are kept in one cache per process (`displayCache`, a `bytelru`), bounded at `DisplayCacheBytes`, 64 MiB. Each tree is charged what it holds: its array, its key and its entry (`displayCacheEntrySize`).

`ReadInView` reads the document's fragment as a remote apply has left it, for a check that runs inside that apply (`crdt.Doc.SetApplyCheck`) under the document's write lock: it reads each text through the apply's own view (`crdt.ApplyView.TextDelta`), which takes no lock, where `ReadForRendering`'s `ToDelta` takes that lock and would deadlock. Like `ReadForRendering`, it copies none of the document's values, so its caller renders the tree and drops it before the check returns (`TestReadInViewReadsWhatTheRemoteApplyLeavesInsideTheApplyCheck`).

Attribute numbers compare as `float64`, with two NaNs treated as equal; value types inside carried objects still matter.
Encoding the edit token, display tree or full JSON writes NaN and both infinities as `null`; encoding does not mutate the tree or its live Yjs document.
When the server writes an anchor mark with a non-finite attribute to Y.Text, its key hashes the `null` encoding instead of the empty input the base build hashed for every such mark of that type.

`testdata/attribute-encodings.json` captures the base build's attribute encodings for the regression test `TestEveryAttributeEncodingIsTheBases`.
To make the capture again, copy `attribute_encodings_test.go` and `testdata/browser-attributes.json` into their corresponding paths in a checkout of the base commit.
Run the command in the fixture's first field, `command`, from the root of that checkout.
When capturing a different base, set `PMDOC_CAPTURE_BASE` to that commit.
Copy the resulting `testdata/attribute-encodings.json` from the base checkout back into this tree.

The fixture lists its partial captures in `recapture_commands`, in the order they ran.
To capture only named in-memory rows after an approved change, run the matching command from the root of a copy of that revision with the existing fixture in place.
The command sets `PMDOC_CAPTURE_ROWS` to the comma-separated row names, `PMDOC_CAPTURE_BASE` to the recapture revision, and `PMDOC_CAPTURE_REASON` to the decision that changed the rows.
It records the revision and reason on those rows and leaves the original `command`, `base` and other rows unchanged.
It appends the command or replaces the entry with the same rows, revision and reason.

A whole-document upload keeps the ids of the blocks it leaves alone, except in the cases that the rest of this paragraph and the next paragraph name. Unless the upload is a repair (next paragraph), `parseForWrite` parses the uploaded markdown over the live tree. Then `carryBlockIDs` pairs the two trees by the same steps as `Update`'s own alignment (`updateChildren`). Where a block of the upload leaves its paired live block unchanged and the uploaded markdown names no id for it, `carryBlockIDs` gives it the id of that live block, with the exceptions below. The blocks for which the markdown names no id are every untyped block, whose id the markdown never writes, and a typed block whose markdown names none, which is what a body an agent composed rather than read back from the document looks like. A typed block whose markdown names an id keeps that id, because the markdown wrote it, except in the three cases that follow. If the upload names one id on two or more blocks, and on more blocks than the live document holds it on, `parseForWrite` refuses the upload (`RepeatedBlockID`). If the upload names one id on two or more blocks and the live document holds that id on as many blocks or more, the first of those blocks in document order keeps the id, and each later block takes a fresh id (`EnsureBlockIDs`). A block also takes a fresh id where no ask row or anchor could store its id (`EnsureBlockIDs`). For a typed pair that names no id, the comparison masks the block id and the whole of that block's server state, the answer included (`unchangedAttrs`, over `node.go`'s `attrsEqualBut`). It masks them because an upload resets a typed block's server state, and the settlement writes that state back from the ask row, the answer only where the document has room for it (`withholdAnswers`). Also, an agent composing a body cannot know the answer a person gave. An answered ask whose question text is unchanged must read as unchanged. If not, it takes a fresh id, orphans the row holding that answer and opens a second row on the same question. An untyped container that the alignment keeps, paired with a live container of its kind, takes that live container's id, also when its contents changed (`carryKept`). The untyped containers (`isUntypedContainer`) are a bullet or ordered list, a list item, a blockquote, a footnote definition, a table, and a row or a cell of a table, header ones included. Each other block that names no id takes a fresh id from `EnsureBlockIDs`, as before, where the alignment pairs it with nothing, or with a live block that it does not leave unchanged. Examples are a block whose text or an attribute that the comparison does not mask changed, a block that the upload moved, a block that a moved block passes, and a block that stands between a block that the upload deletes and a block that the upload adds. Nothing inside a changed typed block is carried where its markdown names no id or another id than the live block's, so each block in it that names no id takes a fresh id. A block that names no id also takes a fresh id where the uploaded markdown names its paired live block's id on any block, or where no ask row or anchor could store that id (`carryID`). Where the live document holds one id on two blocks and the upload carries it to both, only the first keeps it, and the second takes a fresh id (`EnsureBlockIDs`).

A repair is an upload over a live tree that is outside the Proof schema (`ErrDocOutsideSchema` in `docs/tree.go`). `ReplaceText` in `docs/mutation.go` finds this case. A repair parses the uploaded markdown over no live tree, so `carryBlockIDs` carries no id. Each block whose markdown names no id takes a fresh id from `EnsureBlockIDs`. If the markdown names one id on two or more blocks, `RepeatedBlockID` refuses the upload.

A table row is split into cells as the browser editor splits it: a `|` after an even run of backslashes, none included, ends the cell, and one after an odd run is the cell's text, so `| a \\| b |` is the cells `a \` and `b`, and `| a \| b |` is the one cell `a | b`. Inside a row, goldmark ends a cell only at a `|` with no backslash right before it, and it drops the row's last `|` whatever stands before it. So `table.go` splits its cells where the two differ (`splitAtEvenEscapedPipes`), puts back a closing `|` that an odd run of backslashes escapes (`keepEscapedClosingPipes`), and counts every row's cells by the browser's rule.

So no markdown of a cell can write code that holds a `|` after an odd run of backslashes (`\|`): in a cell a `|` is written `\|`, in code too, `\\|` ends the cell, and a backslash escapes nothing in code. A replace, a delete by quote and an accept of a replace or delete suggestion are each refused where they add such code to a cell that holds one paragraph (`refuseCodePipeInTableCell`, `docs/edits.go`). `TableCodePipes` lists each such code span of a cell of one paragraph in the document-level blocks that the write changed, before the write and after it. `refuseCodePipeInTableCell` compares the two lists by the code's text, counted, and refuses with the first span that the write added. Neither an accept of an insert suggestion nor a reject of a suggestion is checked (`docs/marks.go`). The error names the table by its block id, or as "a table" where the table has none, and it names the cell's row and column. For a cell below the header row, it also names the header above the cell where it finds one. The error says to drop the backslash or end the code before the `|`. Such code a browser edit already left is no reason to refuse a write beside it or one that rewrites it to hold no such `|`, but the same code written again beside it is refused. A version that captures a browser edit holding it stores the edit as its rendering, as it does for every browser edit. Such a version can be the settlement's, or any writer's named or snapshot version that captures the edit before the settlement runs (`docs/edit_notices.go`, `NamedVersion`, `snapshotVersion`). `render_table.go` (`codePipesOutOfCode`) writes each such `|` as text after the code, so `a\|b` in code is stored `` `a\`\|`b` ``, which both parsers read back as the same cell with every character, that `|` no longer code.
