import {
  ASK_BLOCK_FORM,
  CHECK_WRITE_RULES,
  type DispatchToolSpec,
  DOC_EDIT_ANCHOR_PLACEMENT_RULE,
  DOC_EDIT_OPS,
  deleteCountArgument,
  documentEditValidation,
  ISSUE_REFERENCE,
  PLAN_TASK_WRITE_RULES,
  preconditionArgument,
  SPEC_WRITING_POINTER,
  WRITE_RECIPIENTS_RULE,
  WRITE_REFUSAL_RETRY,
} from "./shared";

export function dispatch_doc_edit() {
  return {
    name: "dispatch_doc_edit",
    order: 2500,
    example: {
      issue: "DSP-1",
      artifact: "spec",
      ops: [{ op: "delete_column", block: "table-123", index: 1 }],
      precondition: { blocks: [{ id: "table-123", token: "sha256:current-table-token" }] },
    },
    description:
      "Edit a live document in one ordered batch. Use --ref, --issue with optional --artifact, or --project with --artifact. " +
      "Use dispatch comment or dispatch suggest for feedback. Use dispatch doc-read for the text.\n\n" +
      "Use replace or delete with quoted text. Use insert with an anchor. Use move or delete with a block ID. " +
      "Use retype to change a paragraph or typed block to a supported typed block. " +
      "Use delete_row or delete_column with a table ID and zero-based index from dispatch doc-read --blocks. " +
      "The table keeps its ID. Dispatch refuses removal of cells with open asks or unresolved comments. Resolve them first. " +
      "Dispatch refuses removal or retyping of open ask blocks. For an answered block, a credential without the person scope gets ANSWERED_ASK_KEPT: keep the block in the document. " +
      "A credential with the person scope removes or retypes an answered block, and Dispatch records the removal under that person.\n\n" +
      `${ASK_BLOCK_FORM}\n\n` +
      "Each operation sees the previous operations' changes. A block delete removes its original descendants but keeps blocks inserted or moved there earlier in the batch. " +
      "If the block field names a block deleted earlier by ID, INVALID_OP identifies that delete. Reorder only if that still makes the intended edit. " +
      "Other missing targets get TARGET_NOT_FOUND, including anchors or text removed earlier in the batch. Nothing was written. Fix the batch before retrying.\n\n" +
      `${DOC_EDIT_ANCHOR_PLACEMENT_RULE}\n\n` +
      "An edit that removes text that it does not quote needs a token in `precondition`. These edits do that:\n" +
      "- a delete with a block ID, a delete_row or a delete_column\n" +
      "- a retype of a typed block\n" +
      "- a delete that matches a list item by its marker\n" +
      "- a replace that rewrites the typed block around its quote\n\n" +
      "Without a token, Dispatch refuses the batch with HTTP status 428 and writes nothing. " +
      "Read the text with dispatch doc-read, check what the edit removes, and send the `Document token:` of that read. " +
      "To send block tokens instead, run dispatch doc-read --blocks first and dispatch doc-read after it. A list item has no token of its own.\n\n" +
      "Use a document token for insert or move, which depend on document order. Prefer block tokens for independent edits. " +
      "Include each named or matched block in a block guard. Include the block a move relocates. " +
      "A guarded removal can delete descendants of a guarded parent. Otherwise removing an unguarded block gives PRECONDITION_FAILED. " +
      "Dispatch can remove a list or quote when the deletion empties it of guarded blocks. " +
      "A replacement that rewrites a typed block in place can succeed without that block's token. " +
      "The result's `unguarded_blocks` lists those blocks with their previous tokens. Guard them too if a change to them must refuse the batch. " +
      "A comment can change a token even if the text stays the same.\n\n" +
      "On PRECONDITION_FAILED with `unguarded_blocks`, compare the current tokens to your last block read. " +
      "If all match, add those blocks using the tokens you read and retry. " +
      "If a token differs or is missing from your read, read again before deciding what to remove. " +
      "On other PRECONDITION_FAILED responses, read again. " +
      `${WRITE_REFUSAL_RETRY} ` +
      CHECK_WRITE_RULES +
      PLAN_TASK_WRITE_RULES +
      "The result shows `Document token:` only if this edit carried the document token. Use that token as the next edit's `precondition`. " +
      "If the result shows no token, read the document again before an edit that needs one. " +
      "If the result shows `Delete count:`, give it as the next edit's `delete_count`. " +
      "The edit preview has at most 2,000 characters, including block notes. " +
      "Moved, empty or removed blocks can have a note instead of Markdown. If the result says text is not shown, use dispatch doc-read. " +
      "A no-op batch creates no version and lists the operations that did nothing. " +
      "On EDIT_LOST_TO_CONCURRENT_CHANGE, nothing was written. Read the live document and decide again. " +
      "On success, a `lost_ops` list names edits a concurrent change removed after the version was written. Read the live document again. " +
      "If the result cannot confirm the edit survived, read again before relying on it. " +
      "Read `Ask block <id>:` for matches, no matches or why the check did not run. " +
      "The first five new asks share up to five seconds for related-item checks. Later asks report no check, not no matches. " +
      "If a search by meaning runs out of time, the dispatch command runs those checks once more, for up to five seconds together and writing nothing, and shows each list that was searched by meaning. " +
      "Use {#id} block IDs of at most 256 bytes. Dispatch stores longer IDs but cannot resolve references to them. " +
      `Put requirements, design and decisions in the spec. Record progress separately and put work in the plan, an issue or an ask. ${SPEC_WRITING_POINTER}`,
    arguments: (z) => ({
      issue: z.string().describe(ISSUE_REFERENCE).optional(),
      project: z.string().describe("Project key owning the document.").optional(),
      artifact: z
        .string()
        .describe("Document ID, slug or filename. Omit on an issue to edit its primary document.")
        .optional(),
      ref: z
        .string()
        .describe("A dispatch:// issue or live document reference without a version pin.")
        .optional(),
      ops: z
        .array(
          z.object(
            {
              op: z.enum(DOC_EDIT_OPS).describe("Edit operation."),
              find: z
                .string()
                .describe(
                  "Quote text as rendered for replace or delete. Use balanced inline Markdown to name formatting. After '# ', quote the whole heading at any level. " +
                    "If a quote starting with a list marker like '- ' or '5. ' finds no literal match, match the start of an item of that list kind. " +
                    "The item number does not matter. A checkbox must match the task's state. Quote within one block or cell. Edit multiple cells with one operation per cell. " +
                    "Use block to delete a whole block. Deleting a cell's full text leaves the cell. " +
                    "Deleting a list item's full text can keep its nested items. Match the list marker to delete the item and its nested items. " +
                    "Dispatch removes a list when no items remain."
                )
                .optional(),
              with: z
                .string()
                .describe(
                  'Give each replace op, find and with, plus optional occurrence. On REPLACE_FIELDS, supply with and remove extra keys. Use "" to delete the match. A nonempty value that renders no text is refused. An emptied paragraph stays if it is the only child of a list item, quote, typed block or footnote.\n\n' +
                    "In a code block, give literal code. A read omits trailing line breaks. Elsewhere give Markdown. Carriage returns and CRLF become line feeds. One paragraph replaces just the match in its block. Other Markdown replaces the match with blocks and keeps none of the matching text's inline formatting. Use one replace for multiple paragraphs or a list.\n\n" +
                    "Use one line of replacement text in a heading or table cell. These blocks cannot hold other blocks or hard line breaks. In a cell's replacement text, write | unescaped, including in code. Code with an odd number of backslashes immediately before | is refused. If a typed block cannot hold the replacement blocks, edit its text alone. Insert the blocks beside its own block:<id>.\n\n" +
                    "Escape prose that starts like a Markdown block, for example '4\\. Design'. A marker that repeats the target block's kind is refused, except in a heading rename or list-marker match. For a heading rename, include a heading marker in find. To change the level, name its actual level instead of using the generic '# ' selector. For a list-marker match, you can repeat the marker and supply new text. A marker alone is refused. To set a task checkbox, match from the start of the item text and begin with '[x] ' or '[ ] '. In other text those prefixes stay literal.\n\n" +
                    "A literal match inside a block takes priority over Markdown. The occurrence field does not switch to markup matches. " +
                    "A literal find of '2*3*4' replaces the text without removing surrounding italics. " +
                    "When find matches by markup instead, with controls the matched span's formatting. " +
                    "On FIND_CROSSES_SPAN, use the span's markup over the part your quote covers. If your quote names a link removed by the edit, use the exact URL and title. If part of the link survives, it keeps the URL and title. For a bare URL, autolink, www link or email address, match its full text. Give a complete new address or use other text to remove the link. Adjust the range if a split would leave a space at the edge of bold or italic text. You cannot match strikethrough markup. Edit the text outside it separately."
                )
                .optional(),
              occurrence: z
                .number({ int: true, min: 0 })
                .describe("Optional zero-based match occurrence.")
                .optional(),
              markdown: z
                .string()
                .describe(
                  "Markdown to insert. Carriage returns and CRLF become line feeds. Use one insert per anchor to keep the blocks in order."
                )
                .optional(),
              after: z
                .string()
                .describe(
                  'Insert or move after a quote of rendered text from one block or cell, "start", "end", "heading:<exact heading text>" or "block:<id>".'
                )
                .optional(),
              before: z
                .string()
                .describe(
                  'Insert or move before a quote of rendered text from one block or cell, "start", "end", "heading:<exact heading text>" or "block:<id>".'
                )
                .optional(),
              into: z
                .string()
                .describe(
                  'Use "block:<id>" to insert after the last child and apply that block\'s content rules. An insert takes exactly one of after, before and into. For example, add a reading inside an answered ask: {"op":"insert","into":"block:a1","markdown":":::reading{#r1}\\nThe agent reads the answer as REST for every service.\\n:::"}. If an older server refuses into with INVALID_OP and asks for after or before, it wrote nothing.'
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
          `Give an array of edits in the order to apply them. Use only the keys the operation takes. ${WRITE_RECIPIENTS_RULE}`
        ),
      precondition: preconditionArgument(z),
      delete_count: deleteCountArgument(z),
      summary: z.string().describe("Optional named-version summary.").optional(),
    }),
    validation: documentEditValidation,
  } as const satisfies DispatchToolSpec;
}
