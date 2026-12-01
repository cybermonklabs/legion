/**
 * The table of acts on today's issue page and the new issue page that wait for a save that
 * changes an issue's backlink count, iterated by `e2e/backlink-count-pages.e2e.ts` for
 * `AwaitedSave/<page>/<act>` and held complete by `AwaitedSaveInventory`
 * (`e2e/__tests__/awaited-saves.test.ts`).
 *
 * Kept free of Playwright and TypeScript imports so both the Playwright spec and the Bun unit
 * inventory import the same rows with no extra load.
 */

export type IssuePageKind = "today" | "new";

export interface AwaitedSaveRow {
  /** Stable identifier used to match write sites in `AwaitedSaveInventory` and to title runs. */
  readonly id: string;
  /** Human-readable act name for the browser case title `AwaitedSave/<page>/<act>`. */
  readonly act: string;
  /** Which issue pages carry this act. */
  readonly pages: readonly IssuePageKind[];
  /** What saved result the page draws once the write's answer or follow-up read lands. */
  readonly savedResult: string;
}

export interface AwaitedSaveCase {
  readonly page: IssuePageKind;
  readonly row: AwaitedSaveRow;
}

export const AWAITED_SAVE_ROWS: readonly AwaitedSaveRow[] = [
  {
    act: "Set or clear the parent",
    id: "set-or-clear-parent",
    pages: ["today", "new"],
    savedResult: "the parent link",
  },
  {
    act: "Save blocked by",
    id: "save-blocked-by",
    pages: ["new"],
    savedResult: "the blocked-by chips",
  },
  {
    act: "Status move that unlinks children",
    id: "status-move-unlinks-children",
    pages: ["today", "new"],
    savedResult: "the new status and the children list",
  },
  {
    act: "Post a comment, reply, suggestion, ask or message that cites an issue",
    id: "post-citing-item",
    pages: ["today", "new"],
    savedResult: "the item in the thread",
  },
  {
    act: "Edit a comment that adds or removes a citation",
    id: "edit-comment-citation",
    pages: ["today", "new"],
    savedResult: "the edited text",
  },
  {
    act: "New message thread that cites an issue",
    id: "new-message-thread",
    pages: ["new"],
    savedResult: "the thread",
  },
  {
    act: "Answer, decline or clarify an ask with a citation",
    id: "answer-decline-clarify-ask",
    pages: ["today", "new"],
    savedResult: "the answer",
  },
  {
    act: "Paste or drop a file into a draft",
    id: "paste-or-drop-file",
    pages: ["today", "new"],
    savedResult: "the file chip",
  },
  {
    act: "New document or upload",
    id: "new-document-or-upload",
    pages: ["today"],
    savedResult: "the artifact row",
  },
  {
    act: "Remove a document or file",
    id: "remove-document-or-file",
    pages: ["today"],
    savedResult: "the row gone, the button released",
  },
  {
    act: "New version or rebuild",
    id: "new-version-or-rebuild",
    pages: ["today"],
    savedResult: "the version",
  },
  {
    act: "Accept a suggestion",
    id: "accept-suggestion",
    pages: ["today", "new"],
    savedResult: "the accepted text",
  },
  {
    act: "Reject a suggestion whose insert cites an issue",
    id: "reject-suggestion",
    pages: ["today", "new"],
    savedResult: "the rejected suggestion drawn as rejected, its text gone",
  },
  {
    act: "Change a decision by comment",
    id: "change-decision-by-comment",
    pages: ["today", "new"],
    savedResult: "the comment",
  },
  {
    act: "Request changes on an open approval request with a reason that cites an issue",
    id: "request-changes-approval",
    pages: ["today", "new"],
    savedResult: "the saved review drawn and the dialog closed",
  },
];

export function awaitedSaveCases(
  rows: readonly AwaitedSaveRow[] = AWAITED_SAVE_ROWS
): AwaitedSaveCase[] {
  const cases: AwaitedSaveCase[] = [];
  for (const row of rows) {
    for (const page of row.pages) {
      cases.push({ page, row });
    }
  }
  return cases;
}
