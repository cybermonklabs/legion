import { type RefObject, useCallback, useEffect, useRef } from "react";

import { useDrawing } from "./drawing";
import { landOnRow } from "./IssueTree";
import { actsFollowing, useFollowing } from "./slots/following";

/**
 * Lands the node an address names, once for each following and each drawing of the page: the
 * caller says how to find the node's row (`find`) and how to place the focus on it (`place`),
 * and this holds the lifecycle they share. A page the shell drew again (`drawing.tsx`) lands
 * again, since the browser dropped the focus of the row the hidden page held, and a new entry of
 * the history naming the same row lands again too, since it is a following of its own.
 */
export function useLandingLifecycle({
  acts,
  drawn,
  find,
  id,
  place,
}: {
  acts: RefObject<AbortController | undefined> | undefined;
  /** What the caller draws now, as one word for each row: the landing looks again as its rows
   *  arrive, and the caller's `find` answers nothing while the row it names is not among them. */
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

/** The lifecycle above for a view whose rows are tree items and which lands with `landOnRow`:
 *  the Spec view's and the Verification view's. Answers the hold that landing keeps. */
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
