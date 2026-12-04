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

- `delete` (exactly one of `find` or `block`)

  Delete one plain-text target or the block whose id `block` names.

- `insert` (`markdown`, exactly one of `after` or `before`)

  Insert a sibling block before or after a quote or heading's enclosing document block.
  Anchors also accept `heading:<exact heading text>` and `block:<id>`; `"start"` and `"end"` select document edges.
  Pipe-table row fragments at a table-cell target are the exception: they extend that table before or after the containing row.
  Use `replace` for inline continuation.

- `move` (`block`, exactly one of `after` or `before`)

  Move the block whose id `block` names beside the anchor, using the same anchor forms as `insert`.

- `retype` (`block`, `type`, optional `attributes`)

  Change the type of the block whose id `block` names.

- `delete_row` or `delete_column` (`block`, `index`)

  Delete a row or column at a zero-based index in the table whose id `block` names, keeping the table's id.
  Dispatch refuses to remove cells with open asks or unresolved comments.

Table-row fragments contain body rows only: omit the table header and delimiter row.
Short rows are padded to the table width while all operations in the edit request add at most 10,000 cells;
a larger request is rejected as `INVALID_OP` on `markdown`.
A row holding text in a cell past the table's width is rejected as `TABLE_WIDTH`; blank cells there are dropped.

