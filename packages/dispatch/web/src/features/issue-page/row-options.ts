/**
 * Where an open question's own keys begin on the outline's rows.
 *
 * A question's row draws each of its options as a control while the page's writer can answer it
 * (`NodeRow.tsx`'s `NodeOptions`), and a press on one picks it in the answer the writer holds,
 * which the card Answer opens then sends (`outline-writer.tsx`, `AskRowCard.tsx`). The digits
 * `1`–`9` pick those options, as they pick the options of the ask the Inbox's list has in hand
 * (`inbox/Inbox.tsx`'s `option`), so a reader standing on a question picks by the number beside
 * it wherever that question is drawn.
 *
 * The issue's priority takes `0`–`3` on the same page, so one fact says whose the digit is: the
 * options of the row the reader stands on. The question's own control wins while they stand on
 * it, and the priority has the digits everywhere else - the rule `inbox/ask-card.ts` already
 * states for the controls inside an open card.
 */

import { outsideAskCard } from "../inbox/ask-card";

/** One option of a question, as its row draws it (`NodeRow.tsx`'s `NodeOptions`). */
const ROW_OPTION = "[data-pick-option]";

/** A row of the outline, which holds the focus while the reader stands on it or on one of its
 *  controls (`useTreeKeymap.ts`). */
const NODE_ROW = "[data-node-row]";

/**
 * The controls that pick the options of the question the reader stands on, in the order its row
 * draws them, and none where they stand on no row, on a row that offers none, or inside an ask
 * card, whose own controls hold the page's keys off (`outsideAskCard`): the one fact the key
 * that picks an option reads (`useTreeKeymap.ts`) and the one the issue's priority stands off by
 * (`useHeaderKeys.ts`).
 */
export function focusedRowOptions(): readonly HTMLButtonElement[] {
  const active = document.activeElement;
  if (active === null || !outsideAskCard()) return [];
  const row = active.closest(NODE_ROW);
  return row === null ? [] : [...row.querySelectorAll<HTMLButtonElement>(ROW_OPTION)];
}
