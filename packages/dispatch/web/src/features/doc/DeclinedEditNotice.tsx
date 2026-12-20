import type { ReactNode } from "react";

import {
  calloutWarningBg,
  calloutWarningBorder,
  calloutWarningText,
} from "../../theme/shell-classes";
import { type DeclinedNotice, useDeclinedEdit } from "./declined-edit";

const HELD = "a list or other content that this version of Dispatch can show but not create";

/** What the status corner says for `notice`: why the editor declined an edit, naming the block's
 *  type, or that the page's edits were not sent. */
export function declinedEditWords(notice: DeclinedNotice): string {
  if (notice.kind === "unsent") {
    return `Your last edits were not sent: they would delete a block with ${HELD}.`;
  }
  const block = notice.node.replaceAll("_", " ");
  switch (notice.kind) {
    case "deletion":
      return `This ${block} has ${HELD}. A deletion here could not be undone. To delete it, use the API or replace the document's Markdown.`;
    case "move":
      return `This section holds a ${block} with ${HELD}, so this version cannot move the section. To move it, use the API or replace the document's Markdown.`;
    case "undo":
      return `This ${block} has ${HELD}, and Undo would delete it, so nothing was undone.`;
    case "redo":
      return `This ${block} has ${HELD}, and Redo would delete it, so nothing was redone.`;
  }
}

/** The shell's word on an edit the document editor declined, or on edits a document's
 *  connection did not send (`./declined-edit.ts`), in its status corner, which stays in view
 *  wherever the person has scrolled. Always mounted, and empty while there is nothing to say, so a
 *  screen reader hears the reason as it appears; empty, it takes no room. */
export function DeclinedEditNotice(): ReactNode {
  const edit = useDeclinedEdit();
  return (
    <p
      className={`rounded-lg border px-3 py-2 text-xs font-medium shadow-lg empty:sr-only ${calloutWarningBorder} ${calloutWarningBg} ${calloutWarningText}`}
      data-testid="declined-edit"
      role="status"
    >
      {edit === undefined ? null : declinedEditWords(edit)}
    </p>
  );
}
