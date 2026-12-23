---
title: Document edit operations
---
## Document edit operations

`POST /api/v1/artifacts/{id}/edits` and `POST /api/v2/artifacts/{id}/edits` accept an `ops` array.
Quote targets resolve against the document's plain text rather than Markdown source:
inline-code and link text match without their syntax, and a table-cell target is its cell text.
A quote holding a table with a row shorter than its delimiter row, the header included, is matched as the text it is.

Each item below names an operation and its required fields, then its behavior.

- `replace` (`find`, `with`)

  Replace one plain-text target.
  Every `replace` names `with`, and `with: ""` deletes the target on purpose: a `replace` takes `op`, `find`, `with` and `occurrence` alone, and one with no `with`, or carrying any other member whatever it holds (`markdown`, `markdown: ""`, `text`, `replacement`), is `400 REPLACE_FIELDS` naming the operation and the member, with nothing written, where it was read as an empty `with` and deleted the target, or applied beside a member it never read.
  Each route reads the request body a second time for each operation's member names (`api.replaceFieldsRefusal`), since a decoded operation's `with` is empty both for no `with` and for `with: ""`, and a member the operation type does not declare decodes to nothing.
  `dispatch doc-edit` refuses both shapes before it sends anything, exit 2 naming `ops[<index>]` and the field.

  - Text that stays in the matched block keeps every bold, italic, strikethrough, link or code span the target lies wholly inside (replacing `said` in `**Sami said bold**` gives `**Sami answered bold**`), and a `find` that spells a span's own markup over all of the span's text it covers lets `with` decide that span's formatting over that text, whether the `find` covers the whole span (`**Sami bold**`) or runs past its edge (`**old** now` over `**Sami said bold** now`, `wrote [one](https://example.com/Sami)` over `wrote [one two](https://example.com/Sami)`), where the rest of the span keeps its mark, a link its URL and title - unless the part of a bold or italic span it keeps would end or start on a space beside written text the span's mark does not cover, or covers under other marks written outside it than the part's, which markdown cannot write (`**bold** now` there leaves `Sami said ` beside `X`), and that `find` is `400 FIND_CROSSES_SPAN`; one that spells it over part of that text (`a **b** c` over `**a b c**`) keeps the span.
    A `find` inside the span that spells its markup does the same, the span cut where the `find` starts and where it ends (`**ai**` over `See **Sami said bold** now.` gives `See **Sami s**X**d bold** now.` for `X`), and is `400 FIND_CROSSES_SPAN` where the part before it or the part after it would end or start on a space beside written text the span's mark does not cover, or covers under other marks written outside it than the part's (`**said**`, `**bold**` or `**Sami**` there, for `X`).
    A `with` whose text carries the span's own mark on the character beside such a part, under the same marks written outside it as the part, joins that part to it, so the span stays whole there and the edit is taken (`**said**` with `**X**` gives `See **Sami X bold** now.`, `**said**` with `***X***` gives `See **Sami *X* bold** now.`, and `**bold** now` with `**X** later` gives `See **Sami said X** later.`), and an empty `with` writes no text for a part to meet (`**said**` with `""` gives `See **Sami  bold** now.`).
    Dispatch writes a link's markup outside bold and italic markup, and bold outside italic, so a character beside the part under such a mark that the part does not carry, or without such a mark that the part carries, closes the span at that space as a character without the span's mark does, and the `find` is refused (`**said**` with `[**X**](https://x.example/1)` or `**[X](https://x.example/1)**`, `*this*` with `***that***` in `Say *keep this text* now.`, and `**[said](https://u.example/1)**` with `**X**` in `See **[Sami said bold](https://u.example/1)** now.`, where `[**X**](https://u.example/1)` gives `See [**Sami X bold**](https://u.example/1) now.`).
    A `with` of blocks meets no part: its blocks split the paragraph where the `find` stood and drop the spaces beside it, so the parts end and start off a space and the edit is taken (`**said**` with two paragraphs, `X` and `Y`, gives `See **Sami**`, the two paragraphs, and `**bold** now.`), in a paragraph that has no block id yet as in one that has.
    A `find` matched as the text is written spells no markup: `2*3*4` inside `*a 2\*3\*4 b*` is the span's own text, so the replacement stays in the italic.

  - A `find` that crosses a span's edge, covering text inside it and text outside it without spelling the span's markup over all of the span's text it covers (`wrote this`, where only `this` is a link), is `400 FIND_CROSSES_SPAN` with nothing written; the refusal names the `find` that spells that markup over the same text (`wrote [this](https://example.com/Sami)`) where it is taken, and otherwise gives the advice of the span that stops every such `find` (`docs.ErrFindCrossesSpan` in `internal/dispatch/docs/edits.go`).
    A link the `replace` removes whole must be spelled as it is wherever the `find` spells it, since the edit would remove a link another writer may have changed, its URL and title with it: a `find` that spells it with another URL or title is refused naming the link where it covers the link's whole text (`[this](https://wrong.example/9)`, `[one](https://wrong.example/9) two` over `[one two](https://example.com/Sami)`), or part of it whose rest is whitespace beside the `find`, which a `with` of blocks drops.
    A `replace` that removes only part of a link (`[one](https://wrong.example/9)` or `wrote [one](https://wrong.example/9)` over `wrote [one two](https://example.com/Sami)`) changes only the text its `find` names, and the rest of the link keeps the document's URL and title.
    The refusal names the `find` over the very text the refused `find` named, the link under its own URL and title, with the `occurrence` at which it matches that text and only where it is taken there.
    That `find` leaves unspelled a bold or italic span that holds all of that text and whose markup the refused `find` does not spell, so `with` lands inside that span as it would have (`*it* b` for `it b` over `**a *it* b**`).
    A link written as its own text - a bare URL, an autolink, a `www.` link or an email address - is its own markup, so a `find` that covers the whole of it spells it, however the finder reads it (`docs at https://example.com/x`, or `https://example.com/x` alone), and `with` decides the link: an address in `with` is a link to that address, and words that are no address are written with no link, never under a link to the old address; a `find` that spells it as a link to another URL (`[https://example.com/x](https://wrong.example/9)`) is refused as any other link's is.
    A `find` that covers part of a link written as its own text - a bare URL, an autolink, a `www.` link or an email address - is `400 FIND_CROSSES_SPAN` with nothing written, whatever it spells and whatever other span it crosses, since the link would show one address and go to another (`docs/2` over `docs/1` in `https://a.example/docs/1`): the refusal names the whole link text as the `find` to send, the whole of both links where the `find` cuts two, with the text outside the link the `find` covered, and that `find` with the whole new address in `with` writes the new link.
    Where that `find` would cross another span, such as an italic span over the link or a bold span before it, the `find` the refusal names spells that span's markup, which then replaces the markup too (`*https://a.example/docs/1* now` for `docs/1 now` over `See *https://a.example/docs/1* now.`).
    A bold or italic span that holds all of that text, and whose markup the `find` does not spell, stays unspelled, so `with` lands inside it (`**https://a.example/docs/1** b` for `docs/1 b` over `See *a **https://a.example/docs/1** b* now.`).
    Where the `find` also spells another link with another URL or title, which the `replace` removes whole, the refusal says that too and names the `find` that writes that link as it is (`[one](https://a.example/x) and https://b.example/docs/1` for `[one](https://wrong.example/9) and https://b.example/docs` over `See [one](https://a.example/x) and https://b.example/docs/1 now.`), never the text alone, which would remove a link the caller took for another.
    No `find` spells strikethrough's markup: replace the text outside a struck span in an operation of its own.
    A `with` that parses to blocks keeps none of the spans the match lies inside.
    Each span is weighed alone: `wrote [this](https://a.example/1) and that`, where `that` is a second link, spells the first link and crosses the second's edge, so it is refused naming `that`.

- `delete` (exactly one of `find` or `block`)

  Delete one plain-text target; a `find` that is a block's whole text removes the block, and `block` removes the block with that id and everything it holds.
  A `find` that opens with a list marker and matches no text as written selects an item of that kind of list whose text starts with the rest, and the delete removes that whole item, the items nested in it included.
  A link the delete removes whole must be spelled as it is wherever the `find` spells it, as for a `replace`, since the delete would remove a link another writer may have changed: a `find` that spells a link with another URL or title is `400 FIND_CROSSES_SPAN` with nothing deleted where it covers the link's whole text, and where its list marker selects the item holding the link, which the delete removes whole (`- [one](https://wrong.example/9)` over `- [one two](https://example.com/Sami) and more`).
  The refusal names the `find` that deletes what the refused `find` would have, the same item selected by the same marker (`- [one](https://example.com/Sami)`); a `find` with no marker over part of a link deletes only the text it names, and the rest of the link keeps the document's URL and title.
  A `find` that covers part of a link written as its own text - a bare URL, an autolink, a `www.` link or an email address - is `400 FIND_CROSSES_SPAN` with nothing deleted, as for a `replace`, whatever other span it crosses, naming the whole link text as the `find` to send, the whole of both links where the `find` cuts two; a `find` whose list marker selects the item holding such a link removes the link whole, and is taken.
  Where that `find` also spells another link with another URL or title, which the delete removes whole, the refusal says that too and names the `find` that writes that link as it is (`https://b.example/docs/1 and [one](https://a.example/x)` for `docs/1 and [one](https://wrong.example/9)` over `See https://b.example/docs/1 and [one](https://a.example/x) now.`), never the text alone, which would delete a link the caller took for another.

- `insert` (`markdown`, exactly one of `after`, `before` or `into`)

  Insert blocks before or after the block an anchor names - a quote's or a heading's block, or `block:<id>` - beside it among the children of that block's own parent: the innermost typed block (a type the installed block schema declares, `pmdoc.IsTypedBlock` in `internal/dispatch/pmdoc/schema.go`), list item or blockquote holding it, or the document where none does.
  Markdown anchored on a paragraph of a requirement is that requirement's, markdown anchored on a list item's text lands in that item, after or before its text, and markdown anchored on a quote's paragraph lands in the quote; markdown anchored on a typed block's or a quote's own block lands beside that block, one anchored on a list item's own block beside its list, and one anchored in a table after the whole table, while list content anchored inside a list joins that list.
  Markdown that parent's content rule cannot hold there - a heading in a requirement, a paragraph after an ask's options, a heading before a list item's text - is `400 INSERT_DOES_NOT_FIT` with nothing written.
  Anchors also accept `heading:<exact heading text>` and `block:<id>`; `"start"` and `"end"` select document edges.
  Pipe-table row fragments at a table-cell target are the exception: they extend that table before or after the containing row.
  Use `replace` for inline continuation.
  A quote anchor names a place, not text to change, so it finds its block whatever URL or title it spells a link with and whatever span's edge it crosses, and the link stays as the document holds it; so does a `move`'s.
  `into`, in place of `after` or `before`, takes a `block:<id>` alone, and the markdown goes inside that block, after its last child, read as content of that block's type rather than as a document of its own (`docs.insertInto`, `model.EditOp.Into`).

- `move` (`block`, exactly one of `after` or `before`)

  Move the block with that id before or after the block an anchor names - a quote's or a heading's block, or `block:<id>` - where an `insert` anchored there lands: beside it among the children of that block's own parent, the innermost typed block (a type the installed block schema declares, `pmdoc.IsTypedBlock` in `internal/dispatch/pmdoc/schema.go`), list item or blockquote holding it, or the document where none does.
  A block moved beside a paragraph of a requirement or a `plan_task` lands in that block, next to the paragraph, one moved beside a list item's text lands in that item, and one moved beside a quote's paragraph lands in the quote; one moved beside a typed block's or a quote's own block lands beside that block, and one moved beside a block at the document's own level lands beside it there.
  A moved block that parent's content rule cannot hold there - a heading in a requirement, a heading before a list item's text - is `400 INSERT_DOES_NOT_FIT` with nothing written.
  A list item, named by its own id or by the paragraph that is its whole content as `dispatch doc-read --blocks` lists it, moves among the items of the innermost list holding the anchor instead, beside the item the anchor stands in; anchored outside every list, the paragraph moves as any other block does and its emptied item goes, while a move naming the item's own id is `400 INVALID_OP`.
  `"start"` and `"end"` select document edges, and an anchor inside the moved block is `400 INVALID_OP`.

- `retype` (`block`, `type`, optional `attributes`)

  Change the type of the block whose id `block` names.

- `delete_row` or `delete_column` (`block`, `index`)

  Delete a row or column at a zero-based index in the table whose id `block` names, keeping the table's id.
  Dispatch refuses to remove cells with open asks or unresolved comments.

The operations of one request apply in order, each reading the document as the operations before it left it, and none removes or changes a block it does not name.
A delete of a block removes all it holds but the blocks an earlier `insert` or `move` of the request wrote into it: list content an `insert` joined to a list it was anchored on, a paragraph it wrote into a typed block, or a list item a `move` put in a list or a block it landed in a typed block, stays where the deleted block stood, a list keeping it as a list of its own; a block an earlier `replace` wrote there goes with it.
An operation whose `block` names a block an earlier `delete` by `block` removed, that block or one inside it, is `400 INVALID_OP` naming that delete; a `block:<id>` anchor naming such a block, and an operation whose block, text or heading is gone otherwise, are `404 TARGET_NOT_FOUND`, as a target the document never held is;
either way, nothing in the request is written.
A block guard (`precondition.blocks`) must name the block each operation names or whose text it matches, and for a move the block it moves: one that leaves such a block out is `400 INVALID_PRECONDITION` naming it.
A guarded removal is refused when it takes a block that neither the guard names nor a named block contains: such a removal - the rest of what a delete or a move removes, such as the nested lists of an item a `find`'s list marker selects - is `409 PRECONDITION_FAILED` with nothing written, whose `error` names each such block and whose `unguarded_blocks` lists each as `{id, token}` at the token it carries now.
That token is one to compare, never one to send: the caller compares it with the token its own read listed for that block, and where they match it adds the block to its guard at the token it read and sends the edit again, while where they differ, or its read listed no token for the block, another writer changed or added the block since that read, so the caller reads the document again before it removes the block.
A list, a list item or a quote the removal empties of blocks the guard covers holds nothing of its own but its attributes, which no listed token covers, so it is taken; where the guard covers part of what it holds, the refusal names only the blocks the guard does not cover.
A `delete` of an item's whole text whose one nested list takes the item's place removes that text alone, so a guard on its paragraph takes it.
A typed block a `replace`'s `with` of blocks rewrites in place under its own id the guard need not name: the answer's `unguarded_blocks` lists each such block the guard did not name, `{id, token}` at the token it carried before the edit rewrote it, to compare with the token the caller read, and a guard that names one is `409 PRECONDITION_FAILED` when that block changed.
Such a block may still be covered by one the guard names that holds it, whose token covers it.
`dispatch doc-edit` prints that list on a `Block guard:` line, which names each typed block the edit rewrote in place that the guard did not name, with the token it carried before the edit, and tells the caller to compare each token with the one it read.
Under a refusal for the blocks an edit would remove, it prints, under the refusal's `error`, which says what to do with each token, a `Block guard:` line naming each block with the token it carries now and saying that a guard names a block in `precondition.blocks` (`--precondition-json`), at the token the caller's own read listed.

Table-row fragments contain body rows only: omit the table header and delimiter row.
Short rows are padded to the table width while all operations in the edit request add at most 10,000 cells;
a larger request is rejected as `INVALID_OP` on `markdown`.
A row holding text in a cell past the table's width is rejected as `TABLE_WIDTH`; blank cells there are dropped.

