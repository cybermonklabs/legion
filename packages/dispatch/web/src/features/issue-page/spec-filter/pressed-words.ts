import { FOCUSABLE } from "../RowText";

/** The box of one decision's line under a statement, with what its focus draws under it
 *  (`SpecFilterBody`'s `DecisionLine`): an item of its own inside the statement's row. */
export const DECISION_BOX = "[data-spec-decision]";

/** The item containing the focus, if it belongs to this tree: a decision's line, or else the
 *  statement or the other row it stands in. */
export function focusedTreeItem(tree: HTMLElement): HTMLElement | null {
  const item =
    document.activeElement?.closest<HTMLElement>(`${DECISION_BOX}, [role="treeitem"]`) ?? null;
  return tree.contains(item) ? item : null;
}

/** Which statement's words a press hit, excluding their links, controls and chips, and a
 *  decision's words drawn under them. */
export function statementWordsAt(target: EventTarget): HTMLElement | null {
  if (!(target instanceof Element) || target.closest(DECISION_BOX) !== null) return null;
  const words = target.closest<HTMLElement>("[data-spec-statement] [data-node-words]");
  const control = target.closest(
    `${FOCUSABLE}, summary, [role="button"], [role="link"], [data-node-trail]`
  );
  return words !== null && !words.contains(control) ? words : null;
}
