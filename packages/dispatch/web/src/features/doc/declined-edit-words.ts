/**
 * The sentences the status corner says of an edit the document editor declined, or of edits a
 * document's connection did not send, in a module of words alone: the notice reads them
 * (`DeclinedEditNotice.tsx`), and so does a browser spec, whose Node loader then loads neither the
 * component nor its store.
 */

import type { DeclinedNotice } from "./declined-edit";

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
