import { type RefObject, useEffect, useRef } from "react";

import { landOnRow } from "../IssueTree";
import { actsFollowing, useFollowing } from "../slots/following";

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
  const following = useFollowing();
  const taken = useRef<string | undefined>(undefined);
  useEffect(() => {
    if (id === undefined || drawn === "") return;
    const landingKey = `${following}:${id}`;
    if (taken.current === landingKey) return;
    const item = treeItemOf(tree.current, id);
    if (item === null) return;
    taken.current = landingKey;
    if (acts?.current?.signal.aborted === true) return;
    landOnRow(item, held, undefined, acts?.current?.signal);
  }, [acts, drawn, following, id, tree]);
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
