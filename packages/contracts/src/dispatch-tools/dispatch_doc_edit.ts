import {
  CHECK_WRITE_RULES,
  type DispatchToolSpec,
  DOC_EDIT_ANCHOR_PLACEMENT_RULE,
  DOC_EDIT_OPS,
  deleteCountArgument,
  documentEditValidation,
  ISSUE_REFERENCE,
  OWNER_REFERENCE,
  PLAN_TASK_WRITE_RULES,
  preconditionArgument,
  SPEC_WRITING_POINTER,
  WRITE_RECIPIENTS_RULE,
  WRITE_REFUSAL_RETRY,
} from "./shared";

export const dispatch_doc_edit = {
  name: "dispatch_doc_edit",
  order: 2500,
  example: {
    issue: "DSP-1",
    artifact: "spec",
    ops: [{ op: "delete_column", block: "table-123", index: 1 }],
    precondition: { blocks: [{ id: "table-123", token: "sha256:current-table-token" }] },
  },
  description:
    "Apply deterministic document edits: replace or delete quoted text, insert markdown at an anchor, retype an identified paragraph or typed block into a schema-declared typed block, delete or move a whole block by its id, or delete a table row or column in place. " +
    "Do not use it for review feedback or for reading; use dispatch comment, dispatch suggest, or dispatch doc-read instead. " +
    "For replace, delete, and quote anchors, find text as rendered: inline Markdown (**bold**, `code`) is tolerated and must be balanced; a leading '# ' matches a heading at any level whose whole text is the rest. A find that opens with a list marker ('- ', '5. ', with an optional '[ ] ' or '[x] ' after it) and matches no text as written selects an item of that kind of list whose text starts with the rest, its number not matched and a box matching only a task item in that state. A find or quote anchor stays inside one block, and in a table inside one cell: ' | ' is the boundary markdown writes between two cells, not text a cell holds, so a quote that runs across cells is refused, naming the cells; change several cells with one operation per cell in the same batch, and anchor on one cell's text. replace parses with as markdown, as insert parses its markdown: a with that parses to one paragraph is the new text of the matched span, and one that parses to blocks ('---' over a paragraph, a list, a table, two paragraphs) writes those blocks where the match sits, so a marker of a different kind from the block's own opens the block it names ('4. Design' is an ordered list, which a heading cannot hold) unless you escape it ('4\\. Design'). A with that opens with a marker of the same kind as the matched block's own would write it twice and is INVALID_OP - including prose that merely looks like one ('1999. was a year' into an ordered item), which you write as text by escaping it ('1999\\. was a year'). The exceptions are an item a find's list marker selected (it matched no text as written): replace(find=\"5. Old\", with=\"5. New\") gives the item the text 'New' under its own number, and a with that is the marker alone is INVALID_OP; and a heading rename whose find carried a heading marker: replace(find=\"## Old\", with=\"## New\") gives '## New', where a different level applies only when find named the heading's actual level (find \"## Old\" with \"### New\" makes it an h3), since '# ' selects a heading without naming its level. A task item (`- [ ]` / `- [x]`) is ticked the same way: when find matches from the start of the item's text and with opens with '[x] ' or '[ ] ', the opening sets the item's box and the rest is its new text (replace(find=\"Write it\", with=\"[x] Write it\") ticks it); the same opening over a plain list item or a paragraph stays literal text. Any non-empty with that renders to no text - whitespace alone - is INVALID_OP rather than a silent deletion; pass an empty with to delete the matched text on purpose - a list item, quote, typed block or footnote definition left holding only the emptied paragraph keeps it. " +
    "The blocks a with writes are refused, with the document unchanged, where the block holding the match cannot hold them: a heading and any cell of a table, which hold one line of text, and a typed block whose content rule they break - write that block's new text alone, and insert the blocks beside it (beside a typed block, anchor the insert on the typed block's own block:<id>). A hard break in with is INVALID_OP when the matched text is in a heading or a table cell, which are written on one line. In a table cell, with is the cell's text: write a | in it bare, in code too, since code whose text has an odd run of backslashes right before a | cannot be stored in a cell and is INVALID_OP, naming the cell. " +
    "A delete whose find is a block's entire text removes the block (a list emptied of its items goes too), and one whose find's list marker selected an item removes that whole item, the items nested in it included; delete with block removes any block by id, and move with block relocates one. A delete or retype that would take an ask block out of the document while its ask is open is refused, with nothing sent; an answered ask block stays in its document (only a resolved one may be removed, and an agent's removal or retype of an answered one is refused 409 ANSWERED_ASK_KEPT). delete_row and delete_column take a table block and a zero-based index, preserving the table block id and refusing to remove cells with open asks or unresolved comments. " +
    "The ops apply in order, each reading the document as the ops before it left it, and none removes or changes a block it does not name: a delete of a block removes all it holds but the blocks an earlier insert or move wrote into it, so a list an earlier insert joined to it stays where it stood. An op whose block field names a block an earlier delete with block removed, that block or one inside it, is refused with INVALID_OP naming that delete; an after or before anchor block:<id> naming such a block, and an op naming any other block, text or heading an earlier op removed, get TARGET_NOT_FOUND, the document unchanged. " +
    'Insert and move anchors also accept "start", "end", "heading:<exact heading text>", and "block:<id>"; dispatch doc-read --blocks lists every block\'s id, type, opening words and token, and each table\'s rows and cells with the indexes delete_row and delete_column take (GET /api/v1/artifacts/{artifact UUID}/blocks serves the same list). ' +
    `${DOC_EDIT_ANCHOR_PLACEMENT_RULE} ` +
    'An insert writes inside a block instead with into, "block:<id>", after that block\'s last child: that is how a reading goes into a decision or an answered ask. ' +
    "Optionally require the state just read: precondition selects exactly one of a document token from dispatch doc-read, or block {id, token} values from dispatch doc-read --blocks. A block guard must include the block each op names or whose text it matches, and for a move the block it moves; Dispatch resolves quote targets and rejects an uncovered batch rather than applying it, naming each block it lacks. A guarded removal is refused when it takes a block that neither the guard names nor a named block contains, such as the nested lists of a list item a find's marker selects: it is refused with PRECONDITION_FAILED and nothing is written, and the refusal's unguarded_blocks, and a line of it, name each such block with the token it carries now. A list or quote a removal empties of blocks the guard covers is taken. A typed block a replace's with of blocks rewrites in place under its own id the guard need not name: the result's unguarded_blocks, and a line of the result, name each such block the guard left out with the token it carried before the edit, and naming it in the guard refuses the edit with PRECONDITION_FAILED if it changed. Use a document token for insert or move, which depend on document order. Prefer block tokens when the covered content blocks are independent sections. Tokens include inline marks, so a fresh human comment also makes a stale edit fail. A PRECONDITION_FAILED carrying unguarded_blocks is answered by comparing each block's token there with the token your own read listed for it, never by sending the token it names: where they match, add the block to precondition.blocks at the token you read and send the edit again; where they differ, or your read listed no token for it, another writer changed or added that block since your read, so read the document again before you remove it. Any other PRECONDITION_FAILED means re-read. " +
    `${WRITE_REFUSAL_RETRY} ` +
    CHECK_WRITE_RULES +
    PLAN_TASK_WRITE_RULES +
    "The result carries the document token this edit produced and the delete count it was made at, so a chain of guarded edits passes each result's token as the next edit's precondition and its delete count as that edit's delete_count, with no dispatch doc-read between them. " +
    "A batch that leaves the document exactly as it was mints no version, named or not, and the result says nothing changed and names each operation that did nothing. " +
    "A change a browser removes while the edit is in flight is never reported as applied: EDIT_LOST_TO_CONCURRENT_CHANGE means the write was refused and nothing was written, so re-read the document and decide again, as with a PRECONDITION_FAILED that carries no unguarded_blocks; lost_ops on a successful result names operations whose text the live document no longer has, because the deletion landed after the version was written. " +
    "Several paragraphs, or a list, go in one replace, since with writes the blocks its markdown names; blocks beside a block go in one insert, since two inserts at one anchor come out reversed. The result prints the markdown of each block the edit wrote, so read that rather than the document again. " +
    "Each ask block the edit adds gets the related-item check dispatch ask gets, waiting at most five seconds for all of them together: the result prints, after its first line, `Ask block <id>:` and what that check found, that it found nothing, or that it was not made and why. " +
    "A block id written as {#id} longer than 256 bytes is stored, but its block is no graph node, so no reference reaches it. " +
    `The spec holds requirements, design, and decisions - never progress, status, or timestamps. Work still to do is a task in the issue's plan, an issue, or an ask, never a separate document that lists it. ${OWNER_REFERENCE} ${SPEC_WRITING_POINTER}`,
  arguments: (z) => ({
    issue: z.string().describe(ISSUE_REFERENCE).optional(),
    project: z.string().describe("Project key owning the document.").optional(),
    artifact: z
      .string()
      .describe(
        "Optional project document artifact id, slug, or filename; primary document by default for an issue."
      )
      .optional(),
    ref: z.string().describe("Optional dispatch:// issue or document reference.").optional(),
    ops: z
      .array(
        z.object(
          {
            op: z.enum(DOC_EDIT_OPS).describe("Edit operation."),
            find: z
              .string()
              .describe(
                "Text of the target as rendered, for replace or delete; inline markdown (**bold**, `code`) is tolerated and must be balanced; a leading '# ' matches a heading at any level whose whole text is the rest. A delete of a block's entire text removes the block."
              )
              .optional(),
            with: z
              .string()
              .describe(
                "Replacement text for replace, which every replace names: an empty value deletes the match on purpose. A replace takes op, find, with and occurrence alone, and one without with, or carrying any other key whatever it holds, is refused before it is sent, and by the server with 400 REPLACE_FIELDS, the document unchanged. Inside a code block, with is the code's literal text as sent (line breaks at its end do not survive a read); elsewhere parsed as markdown, as insert's markdown is. Text that parses to one paragraph is written inside the matched block, where a backslash escape keeps prose that merely looks like a marker, a leading '[x] ' or '[ ] ' over a task item's text matched from its start sets the item's checkbox, and any non-empty value that renders to no text is refused - only an empty value deletes the match. Such text keeps every bold, italic, strikethrough, link or code span the match lies wholly inside, so replacing 'said' in '**Sami said bold**' gives '**Sami answered bold**'; a find that spells a span's own markup ('**Sami bold**') lets with decide that span's formatting, keeping it by writing it or dropping it by leaving it off. A find that matched the text as written spells no markup: '2*3*4' in '*a 2\\*3\\*4 b*' is the span's own text, so the italic stays. A find that crosses a span's edge, covering text inside it and text outside it ('wrote this' where only 'this' is a link), is refused with 400 FIND_CROSSES_SPAN, naming the span and the find that keeps the text it names, and nothing is written: spell the span's markup over the part of it find covers ('wrote [this](https://example.com/Sami)', a link with the URL and title it has), which lets with decide that part's formatting. A bold or italic span the find cuts so that its kept part would end or start on a space is refused, and no find keeps that range ('bold now' and '**bold** now' over '**Sami said bold** now'): move the space out of the span. A link the edit removes whole must be spelled as it is wherever find spells it, since the edit would remove a link another writer may have changed: a find, a replace's or a delete's, that spells it with another URL or title is refused the same way, over the link's whole text ('[this](https://wrong.example/9)') or over part of it where the edit removes the rest - a delete whose list marker selects the item holding the link, or a with of blocks, which drops the whitespace beside find - while an edit that removes only part of any other link changes only the text find names, and the rest of the link keeps the document's URL and title. A find, a replace's or a delete's, over part of a link written as its own text (a bare URL, an autolink, a www link, an email address) is refused the same way whatever it spells, since the link would show one address and go to another: find the whole link text the refusal names, with the whole new address in with. A find over the whole text of such a link spells its markup, so with decides the link: an address in with is a link to that address, and words that are no address are written with no link. No find spells strikethrough's markup, so replace the text outside a struck span in an operation of its own. Text that parses to blocks ('---' over a paragraph, a list, a table, two paragraphs) writes those blocks where the match sits, fitted as the editor fits them, and keeps none of the spans the match lies inside; it is refused, with the document unchanged, where the block holding the match cannot hold them: a heading, any cell of a table, and a typed block whose content rule they break. A leading marker of the same kind as the matched block's own is refused either way, since the block renders it already, unless it is a heading rename (where a level named by find is what lets with change it) or an item find's own marker selected. A CR LF or a lone carriage return in it is written as a line feed."
              )
              .optional(),
            occurrence: z
              .number({ int: true, min: 0 })
              .describe("Optional zero-based match occurrence.")
              .optional(),
            markdown: z
              .string()
              .describe(
                "Markdown to insert; a CR LF or a lone carriage return in it is written as a line feed."
              )
              .optional(),
            after: z
              .string()
              .describe(
                'Insert or move after this anchor: a quote of a block\'s text, or one of "start", "end", "heading:<exact heading text>", "block:<id>". ' +
                  DOC_EDIT_ANCHOR_PLACEMENT_RULE
              )
              .optional(),
            before: z
              .string()
              .describe(
                'Insert or move before this anchor: a quote of a block\'s text, or one of "start", "end", "heading:<exact heading text>", "block:<id>". ' +
                  DOC_EDIT_ANCHOR_PLACEMENT_RULE
              )
              .optional(),
            into: z
              .string()
              .describe(
                'Insert inside this block, after its last child: "block:<id>" is the one form it takes. The markdown is read as that block\'s content, so it may hold what only that block holds, such as a reading closing a decision or an answered ask: {"op":"insert","into":"block:a1","markdown":":::reading{#r1}\\nThe agent reads the answer as REST for every service.\\n:::"}. An insert names exactly one of after, before and into. A Dispatch server older than into ignores it and refuses that insert with INVALID_OP naming after or before, writing nothing.'
              )
              .optional(),
            block: z
              .string()
              .describe(
                "Block id for retype, delete, move, delete_row, or delete_column: the #id of a typed block, or an id dispatch doc-read --blocks lists."
              )
              .optional(),
            index: z
              .number({ int: true, min: 0 })
              .describe("Zero-based row or column index for delete_row or delete_column.")
              .optional(),
            type: z.string().describe("Typed block name for retype.").optional(),
            attributes: z
              .unknown()
              .describe(
                "Typed block attributes for retype; a CR LF or a lone carriage return in a string value is written as a line feed."
              )
              .optional(),
          },
          { strict: true }
        )
      )
      .describe(
        `Flat tagged edits; an operation takes only the keys below, a misspelled one is refused rather than ignored, and the server validates the fields its op requires. ${WRITE_RECIPIENTS_RULE}`
      ),
    precondition: preconditionArgument(z),
    delete_count: deleteCountArgument(z),
    summary: z.string().describe("Optional named-version summary.").optional(),
  }),
  validation: documentEditValidation,
} as const satisfies DispatchToolSpec;
