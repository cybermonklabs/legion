---
title: Element weights
---
## Element weights

One write's markdown, and the markdown a document stores, make at most 65,536 elements (`pmdoc.MaxDocumentElements`), weighed node by node over the tree goldmark parses, front matter apart.
Every route that takes caller markdown refuses past that with `413 CAP_EXCEEDED`, and its message lists these weights, written once in `pmdoc/elements.go` (`weighed`):

| Node | Weight |
| --- | --- |
| a block (paragraph, heading, quote, list, list item, code block, rule, table, table row, footnote definition, typed block) | 3 |
| the empty block an empty container is read as holding: the paragraph of a list item, quote, footnote definition or typed block holding nothing (or of a list item opening with another block), and the row of a table with no body row | 3 more |
| a table cell | 4 |
| a hard line break, beside its line of text | 3 |
| an image | 3 |
| a piece of inline HTML, a tag or a comment | 2 |
| an autolink | 2 |
| a footnote reference | 2 |
| an escape: a backslash before punctuation, or a character reference | 1 |
| a piece of inline syntax, a mark, a line of text | 1 |

Every node the Proof tree makes other than a text is an element of the live document carrying attributes, and costs the server about what two inline nodes do;
each node class that weighed less let the heaviest document of it the limit admitted hold past the 256 MiB one request may, until it was weighed as above.
`TestEveryNodeOfTheSchemaWeighsWhatItMakes` holds every node type of the schema to at least two elements for each element its cheapest markdown makes and one for each text, and fails for a node type the schema gains until it is given that markdown and a weight.
What each node type weighs:

| Proof node | Made of | Weight | Attributes |
| --- | --- | --- | --- |
| `doc` | the document | 0, one a document | none |
| `frontmatter` | front matter | 0, one a document, apart from the count | none |
| `paragraph` | a paragraph, or a tight list item's text | 3, or 3 as an empty container's | block id |
| `heading` | a heading | 3 | block id, level, id |
| `blockquote` | a quote | 3, and 3 when empty | block id |
| `bullet_list`, `ordered_list` | a list | 3 | block id, spread, order |
| `list_item` | a list item; a task item's marker is 1 more | 3, and 3 when empty or opening with another block | block id, label, list type, checked, spread |
| `code_block` | fenced or indented code | 3 | block id, language |
| `hr` | a thematic break | 3 | block id |
| `table` | a table | 3, and 3 with no body row | block id |
| `table_header_row`, `table_row` | a row | 3 | block id |
| `table_header`, `table_cell` | a cell and its paragraph | 4 | block id, alignment, spans |
| `footnote_definition` | a footnote definition | 3, and 3 when empty | block id, label |
| `callout`, `ask`, `requirement`, `plan_task`, `plan_role`, `check` (typed blocks) | a `:::name{…}` block | 3, and 3 when empty | block id and the schema's attributes |
| `text` | a run of text; each mark a run carries is the inline syntax that opens it | 1 | none (marks) |
| `hardbreak` | a hard line break | 3, beside its line's 1 | isInline |
| `image` | an image; its alt text's nodes weigh 1 each | 3 | source, alt, title |
| `html` | a piece of inline HTML | 2 | the HTML |
| `footnote_reference` | a footnote reference | 2 | label |
