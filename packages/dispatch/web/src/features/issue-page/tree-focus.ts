import { type RefObject, useLayoutEffect, useState } from "react";

import { focusOnDocument } from "../shell/roving";
import { abortOnReaderAct } from "./reader-acts";

/**
 * What the page's trees share about where the focus is, kept apart from the stage and the
 * outline so a view's body drawn inside the stage can import it: the stage imports each view,
 * so a view that imported the stage would close a cycle of imports.
 */

/** The row of a slot's tree that holds its one tab stop (the WAI-ARIA tree pattern). */
export const TAB_STOP_ROW = '[role="tree"] [role="treeitem"][tabindex="0"]';

/** The mark of the box the stage draws its view in, the outline or a view in its place
 *  (`slots/stage.tsx`'s `StageBox`): what stands in it now goes as a press of a view control
 *  draws another view (`IssuePresets.tsx`'s `leaveTheView`). */
export const STAGE_VIEW_ATTRIBUTE = "data-stage-view";

/** The outline's row whose key is `rowKey` (`tree-keys.ts`'s `rowKeyOf`), as a selector. */
export function rowSelectorOf(rowKey: string): string {
  return `[data-node-row][data-row-key="${CSS.escape(rowKey)}"]`;
}

/** Every row of the outline that draws the node `id`, as a selector: a node has one row, or a
 *  row for each place it is drawn at. */
export function nodeRowSelectorOf(id: string): string {
  return `[data-node-row][data-node-id="${CSS.escape(id)}"]`;
}

/** Whether nothing holds the focus that the tree is to keep from it: it is on nothing, on the
 *  page itself, or on an element that holds `tree` - the app's main element, which the app
 *  focuses at each page change but the first (`app.tsx`), so a page opened by a link starts with
 *  the focus there, and no reader put it there. */
export function focusIsLoose(tree: HTMLElement | null): boolean {
  return focusOnDocument() || (tree !== null && document.activeElement?.contains(tree) === true);
}

/** The element a view's stage or chord is giving the view's opening focus to, while it gives it
 *  (`focusAsOpening`), and null at every other moment. */
let openingFocus: HTMLElement | null = null;

/** The attribute of an element that holds a focus the reader did not ask for, which draws no ring
 *  (`styles.css`): a view's opening focus while no key has been pressed (`focusAsOpening`). */
export const QUIET_FOCUS_ATTRIBUTE = "data-quiet-focus";

/** Puts a view's opening focus on `to` without scrolling to it: the view's tab-stop row or a
 *  failed read's Retry, which its stage gives it (`slots/stage.tsx`'s `ViewStage`), or the view's
 *  tree itself, which the chord that opens a view focuses where the tree draws no row yet
 *  (`useIssueKeymap.ts`'s `reachPart`). A row takes it as the opening's, and does not place
 *  itself on screen while it holds it (`useOpeningFocus`).
 *
 *  The stage gives it `quiet`: no reader asked for it, and a browser draws its ring on a focus a
 *  script gives at a load, before any key was pressed, as it does on one the keyboard moves - a
 *  2 px ring around Verification's header at every load, whose rows draw no focused look of their
 *  own. So `to` draws no ring (`QUIET_FOCUS_ATTRIBUTE`) until the reader's first key or the focus
 *  leaves it: a focus the reader moves with the keyboard from there draws it. A focus the chord
 *  gives is not quiet, and takes the mark off an element the stage had given it. */
export function focusAsOpening(to: HTMLElement, { quiet = false }: { quiet?: boolean } = {}): void {
  openingFocus = to;
  try {
    to.focus({ preventScroll: true });
  } finally {
    openingFocus = null;
  }
  if (!quiet) {
    to.removeAttribute(QUIET_FOCUS_ATTRIBUTE);
    return;
  }
  if (document.activeElement !== to || to.hasAttribute(QUIET_FOCUS_ATTRIBUTE)) return;
  to.setAttribute(QUIET_FOCUS_ATTRIBUTE, "");
  const ended = new AbortController();
  const end = () => {
    ended.abort();
    to.removeAttribute(QUIET_FOCUS_ATTRIBUTE);
  };
  window.addEventListener("keydown", end, { capture: true, signal: ended.signal });
  to.addEventListener("focusout", end, { signal: ended.signal });
}

/** Whether `element` takes the opening focus a view's stage or chord is giving right now
 *  (`focusAsOpening`): true only in the focus events that focus raises. */
export function takesOpeningFocus(element: Element): boolean {
  return openingFocus !== null && element.contains(openingFocus);
}

/**
 * Whether `row`, a row of a view, holds the focus its view's stage gave it as the view opened
 * (`focusAsOpening`), while which it does not place itself on screen (`NodeRow.tsx`'s
 * `useRowOnScreen`, its `placesItself`), as the outline's first row the page opens on does not
 * (`IssueTree.tsx`'s `unplaced`). The page's rule put a first row lower than the screen at the
 * screen's foot, and a cold load of the Spec view at 390 px opened 232 px down, its title above
 * the screen, where a view is to open at 0 px. True from that focus until the reader's first act
 * (`abortOnReaderAct`) or the focus leaving the row, so a row the reader moves to later, or comes
 * back to, places itself as before. The focus is read as the row takes it, by a listener added as
 * the row is laid out, which is before the stage's observer of the view's drawing gives it.
 */
export function useOpeningFocus(row: RefObject<HTMLElement | null>): boolean {
  const [opening, setOpening] = useState(false);
  useLayoutEffect(() => {
    const element = row.current;
    if (element === null) return;
    let acts: AbortController | undefined;
    const taken = () => {
      if (!takesOpeningFocus(element)) return;
      acts?.abort();
      acts = abortOnReaderAct(() => setOpening(false));
      setOpening(true);
    };
    const left = (event: FocusEvent) => {
      if (event.relatedTarget instanceof Node && element.contains(event.relatedTarget)) return;
      acts?.abort();
      setOpening(false);
    };
    element.addEventListener("focusin", taken);
    element.addEventListener("focusout", left);
    return () => {
      element.removeEventListener("focusin", taken);
      element.removeEventListener("focusout", left);
      acts?.abort();
    };
  }, [row]);
  return opening;
}

/** The row of `tree` that holds the focus, on the row itself or on a control inside it; null
 *  where the focus is on no row of it. */
export function focusedRowIn(tree: HTMLElement | null): HTMLElement | null {
  const row = document.activeElement?.closest<HTMLElement>("[data-node-row]") ?? null;
  return row !== null && tree?.contains(row) === true ? row : null;
}

/** The row that holds the focus as a render of a tree is drawn: its key (`tree-keys.ts`'s
 *  `rowKeyOf`), its place among the rows' keys in the order they are drawn, and its node. The
 *  outline and the Spec view each note it at every render, so a later render that drops the row
 *  can still tell where it stood (`IssueTree.tsx`'s and `SpecFilterBody.tsx`'s `heldRow`). */
export interface FocusedRowNote {
  readonly index: number;
  readonly key: string;
  readonly node: string | undefined;
}

/** The note of the row of `tree` that holds the focus (`focusedRowIn`), placed among the rows
 *  whose keys `order` holds in the order they are drawn; undefined where the focus is on no row
 *  of it or on a row with no key. */
export function focusedRowNote(
  tree: HTMLElement | null,
  order: readonly string[]
): FocusedRowNote | undefined {
  const row = focusedRowIn(tree);
  const key = row?.dataset.rowKey;
  return key === undefined
    ? undefined
    : { index: order.indexOf(key), key, node: row?.dataset.nodeId };
}

/** The row of `tree` nearest to the place `index` among the rows whose keys `order` holds in the
 *  order they are drawn: the row now at that place, or the last where none is; null where `tree`
 *  draws neither. A tree hands the focus on to it where a drop the reader caused takes out the
 *  row that held the focus (`IssueTree.tsx`'s and `SpecFilterBody.tsx`'s `heldRow`). */
export function nearestRowIn(
  tree: HTMLElement | null,
  order: readonly string[],
  index: number
): HTMLElement | null {
  const key = order[Math.min(index, order.length - 1)];
  return key === undefined ? null : (tree?.querySelector<HTMLElement>(rowSelectorOf(key)) ?? null);
}
