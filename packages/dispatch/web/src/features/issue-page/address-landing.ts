import { type RefObject, useCallback, useEffect, useRef } from "react";

import { useDrawing } from "./drawing";
import { landOnRow } from "./IssueTree";
import { actsFollowing, useFollowing } from "./slots/following";

/**
 * A landing belongs to the following it was made for and to the drawing of the page it was made
 * in: the browser drops the focus of a hidden page's row (`drawing.tsx`), and an entry of the
 * history naming the same row is a reader arriving at it afresh.
 */
export function useLandingLifecycle({
  acts,
  drawn,
  find,
  id,
  place,
}: {
  acts: RefObject<AbortController | undefined> | undefined;
  /** One word for each row drawn now, so that a row arriving later is landed on as it arrives. */
  drawn: string;
  find: (id: string) => HTMLElement | null;
  id: string | undefined;
  place: (row: HTMLElement) => void;
}): void {
  const following = useFollowing();
  const drawing = useDrawing();
  const taken = useRef<string | undefined>(undefined);
  useEffect(() => {
    if (id === undefined) return;
    const landingKey = `${drawing}:${following}:${id}`;
    if (taken.current === landingKey) return;
    const row = find(id);
    if (row === null) return;
    taken.current = landingKey;
    if (acts?.current?.signal.aborted === true) return;
    if (row === null) place(row);
  }, [acts, drawing, drawn, find, following, id, place]);
}

/** For a view whose rows are tree items: `landOnRow` scrolls the row and holds it on screen, and
 *  the hold it keeps is answered for the caller to abort. */
export function useAddressLanding({
  acts,
  drawn,
  id,
  tree,
}: {
  acts: RefObject<AbortController | undefined> | undefined;
  drawn: string;
  id: string | undefined;
  tree: RefObject<HTMLElement | null>;
}): RefObject<AbortController | undefined> {
  const held = useRef<AbortController | undefined>(undefined);
  useEffect(() => () => held.current?.abort(), []);
  const find = useCallback((item: string) => treeItemOf(tree.current, item), [tree]);
  const place = useCallback(
    (row: HTMLElement) => {
      landOnRow(row, held, undefined, acts?.current?.signal);
    },
    [acts]
  );
  useLandingLifecycle({ acts, drawn, find, id, place });
  return held;
}

export function useAddressActed(acts: RefObject<AbortController | undefined> | undefined): {
  readonly acted: boolean;
  readonly following: string;
} {
  const following = useFollowing();
  const watched = acts?.current;
  return {
    acted: actsFollowing(watched) === following && watched?.signal.aborted === true,
    following,
  };
}

export function treeItemOf(tree: HTMLElement | null, id: string): HTMLElement | null {
  return (
    tree?.querySelector<HTMLElement>(`[data-node-id="${CSS.escape(id)}"][role="treeitem"]`) ?? null
  );
}
