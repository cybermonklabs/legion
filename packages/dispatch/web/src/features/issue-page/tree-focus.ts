import { abortOnReaderAct, focusForFollowing } from "../../components/reader-acts";

/**
 * What the page's trees share about where the focus is, kept apart from the stage and the
 * outline so a view's body drawn inside the stage can import it: the stage imports each view,
 * so a view that imported the stage would close a cycle of imports.
 */

/** The row of a slot's tree that holds its one tab stop (the WAI-ARIA tree pattern). */
export const TAB_STOP_ROW = '[role="tree"] [role="treeitem"][tabindex="0"]';

/** The Retry of a failed read's line (`slots/failed-read-line.tsx`), the one control it draws. */
export const FAILED_READ_RETRY = "[data-failed-read] button";

/** The outline's row whose key is `rowKey` (`tree-keys.ts`'s `rowKeyOf`), as a selector. */
export function rowSelectorOf(rowKey: string): string {
  return `[data-node-row][data-row-key="${CSS.escape(rowKey)}"]`;
}

/** Every row of the outline that draws the node `id`, as a selector: a node has one row, or a
 *  row for each place it is drawn at. */
export function nodeRowSelectorOf(id: string): string {
  return `[data-node-row][data-node-id="${CSS.escape(id)}"]`;
}

/** The hold of the last focus given each element unplaced (`focusUnplaced`), which lasts until
 *  its signal aborts: weak, so nothing here keeps an element taken off the page, and nothing the
 *  hold leaves listening holds the element. */
const UNPLACED = new WeakMap<Element, AbortSignal>();

/**
 * Puts the focus on `to` without scrolling, and keeps `to` from placing itself on screen while it
 * holds that focus and part of it still stands in the band the page places content in
 * (`focusIsUnplaced`, which `NodeRow.tsx`'s `useRowOnScreen` reads with its `stillInView`): a
 * `to` the focus finds wholly off the screen is still brought on it. It is the
 * stage's focus of a view's tab-stop row as the view opens on no node (`slots/stage.tsx`'s
 * `ViewStage`), held as the outline holds its first row as the page opens (`IssueTree.tsx`'s
 * `openingRow`): the row's body opens with the focus, and the page's one rule puts a row taller
 * than the screen at its top under the band, so the page opened scrolled past its header. The
 * focus is marked as `following`'s placement (`focusForFollowing`), as the stage's every other
 * take is, so the stage's own watch of the focus does not read it as the focus leaving.
 *
 * The reader's first act (`abortOnReaderAct`), the focus leaving `to`, a focus `to` did not take
 * and the caller aborting the answer each end the hold. From then `to` places itself as every row
 * does, at its next placing and not at that moment.
 */
export function focusUnplaced(to: HTMLElement, following?: AbortSignal): AbortController {
  const hold = abortOnReaderAct();
  UNPLACED.set(to, hold.signal);
  to.addEventListener("focusout", () => hold.abort(), { signal: hold.signal });
  focusForFollowing(following, to, { preventScroll: true });
  if (document.activeElement !== to) hold.abort();
  return hold;
}

/** Whether the focus is on an element given it unplaced (`focusUnplaced`) that is `element` or
 *  holds it, so `element` keeps its place while part of it stands in the band the page places
 *  content in; one wholly off the screen is still brought on it (`NodeRow.tsx`'s
 *  `useRowOnScreen`, which measures where it stands). */
export function focusIsUnplaced(element: Element): boolean {
  const active = document.activeElement;
  return active !== null && UNPLACED.get(active)?.aborted === false && active.contains(element);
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
