import { useSyncExternalStore } from "react";

import { FOOT_HEIGHT_PROPERTY, IDENTITY_HEIGHT_PROPERTY } from "./identity-block";
import { useSubscribeWhileShown } from "./pane-shown";
import { publishedValue } from "./published-value";

/** The node of the reader's place on the page (`current-point.ts`'s `useWatchReaderPlace`).
 *  Kept apart from the watch so a navigation reads the place without importing the page's
 *  components. Every reader shares this value; undefined while no page watches it. */
const placeNode = publishedValue<string>();

/** Publishes the row the page's watch finds at the reader's place, or clears it at teardown. */
export function publishReaderPlaceNode(node: string | undefined): void {
  placeNode.publish(node);
}

/** The published node id of the reader's place (`placeOnScreen`),
 *  for a press that reads it as it happens; undefined while no row is on the screen or no page
 *  watches. */
export function readerPlaceNode(): string | undefined {
  return placeNode.current();
}

/** Hears each change of the published place, including an observer's answer after a scroll ends. */
export function subscribeReaderPlaceNode(listener: () => void): () => void {
  return placeNode.subscribe(listener);
}

/** The Contents pane, by the test id `contents-frame.tsx` draws it with, which the heading line,
 *  the pane itself and the reader's place find it by. Defined here, in a module that imports no
 *  page component, so a navigation that reads the reader's place imports none either. */
export const CONTENTS_PANE = '[data-testid="issue-contents"]';

/** What holds rows that are no row of the content column: the Contents pane, and a heading line
 *  that names a row under the view row. */
export const OUTSIDE_READER_COLUMN = `${CONTENTS_PANE}, [data-heading-line]`;

/** Every row the place watcher reads, in the page's order, without rows of the pane or heading. */
export function readerPlaceRows(page: Element): HTMLElement[] {
  return [...page.querySelectorAll<HTMLElement>("[data-node-row]")].filter(
    (row) => row.closest(OUTSIDE_READER_COLUMN) === null
  );
}

/**
 * Which row on the screen is the reader's place, of `shown`, the node ids of the rows between
 * what stays at the top of the screen and the box at its foot, in the order the page draws them:
 * the first, the row at the top of the content column, at the page's end too, where the heading
 * line under the view row names that row's node (design parts 3.2 and 5.1, which say the same);
 * and the row the address names (`addressed`) while it is on the screen, which is the row the
 * page landed the reader on, wherever the landing placed it.
 */
export function placeOnScreen({
  addressed,
  shown,
}: {
  addressed: string | undefined;
  shown: readonly string[];
}): string | undefined {
  if (addressed !== undefined && shown.includes(addressed)) return addressed;
  return shown[0];
}

/** The place in the page's layout now, when a scroll has outpaced the observer's publication.
 *  After the reader scrolls away from the published row, the column's first visible row is
 *  their place, not the row an earlier address named. The bounds match the watch's root margin. */
export function readerPlaceNodeOnScreen(): string | undefined {
  const page = document.querySelector("[data-issue-page]");
  if (page === null) return undefined;
  const published = document.documentElement.style;
  const height = (property: string) =>
    Math.round(Number.parseFloat(published.getPropertyValue(property)) || 0);
  const edge = height(IDENTITY_HEIGHT_PROPERTY);
  const foot = window.innerHeight - height(FOOT_HEIGHT_PROPERTY);
  const shown = readerPlaceRows(page).flatMap((row) => {
    const { bottom, top } = row.getBoundingClientRect();
    return bottom > edge && top < foot ? [row.dataset.nodeId ?? ""] : [];
  });
  return placeOnScreen({ addressed: undefined, shown });
}

/** The Contents entry the reader's place stands on, for the pane's and the sheet's current
 *  mark: the entry `nearest` maps the place's node to (`current-point.ts`'s `entriesAtOrBefore`).
 *  The caller draws again only when that entry changes, and not at each row that reaches the
 *  column's top. In a Contents pane hidden under a view that draws none it hears no move of the
 *  place, and reads it again as the pane shows (`useSubscribeWhileShown`). */
export function useReaderPlaceEntry(
  nearest: ReadonlyMap<string, string | undefined>
): string | undefined {
  return useSyncExternalStore(
    useSubscribeWhileShown(placeNode.subscribe),
    () => {
      const node = placeNode.current();
      return node === undefined ? undefined : nearest.get(node);
    },
    () => undefined
  );
}
