import { useSyncExternalStore } from "react";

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

/** The node id of the row the reader's place is on now (`current-point.ts`'s `placeOnScreen`),
 *  for a press that reads it as it happens; undefined while no row is on the screen or no page
 *  watches. */
export function readerPlaceNode(): string | undefined {
  return placeNode.current();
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
