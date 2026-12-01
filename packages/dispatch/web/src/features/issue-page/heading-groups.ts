import { useLayoutEffect, useSyncExternalStore } from "react";

/**
 * The interface by which a view hands the heading line under the view row its groups
 * (`heading-line.tsx`, design part 5): where each group starts on the page and what the line says
 * of it. It holds no React component and imports none, so a view's body can hand its groups over
 * without importing the line, which imports the frame those bodies are drawn in.
 */

/** One part at the line's right end: its words, and the colour that repeats what they say. */
export interface HeadingPart {
  readonly key: string;
  readonly tone?: string;
  readonly words: string;
}

/** What the heading line says of one group: its shape, what stands first in bold, what it names
 *  and its counts. Where its parts do not fit the one line, its counts give way first - to the
 *  filter's words where a state is on (`view-row-tools.tsx`'s `filterShown`) - and what it names
 *  is cut at a word last. */
export interface HeadingWords {
  /** At the line's right end, which gives way first: the group's counts. */
  readonly counts: readonly HeadingPart[];
  /** What stands first, in bold: a statement's number. */
  readonly lead?: string;
  /** The group's shape - its kind's, its state's - and the colour that repeats its word. */
  readonly mark?: { readonly token: string; readonly tone?: string };
  /** Whether `words` are the page's own, a part's name, rather than what an author wrote. */
  readonly pageWords?: boolean;
  /** What the line names: an author's words, as a node's first line is cut from
   *  (`lineWordsRaw`), or the page's own words for a group. */
  readonly words: string;
}

/** What a view hands the heading line: where its groups start on the page, and what the line
 *  says of each. */
export interface HeadingGroups {
  /** A selector of each group's first line on the page, in reading order: the element whose top
   *  edge passing under the view row brings the group's line. Consecutive elements of one group
   *  (the checks that serve no statement) are that group's, from the first of them. */
  readonly heads: string;
  /** The group an element of `heads` starts, by its id: the id of its entry in the view's index
   *  (a statement's node id, `no-statement`, a Decisions part), or a node's id in Conversation. */
  readonly idOf: (head: HTMLElement) => string | undefined;
  /** What the line says of each group, by its id. */
  readonly words: ReadonlyMap<string, HeadingWords>;
}

/** The groups the view drawn now offers the heading line, which every reader shares; undefined
 *  while no view offers any. */
let offered: HeadingGroups | undefined;
const offerListeners = new Set<() => void>();

function subscribeOffer(listener: () => void): () => void {
  offerListeners.add(listener);
  return () => {
    offerListeners.delete(listener);
  };
}

function publishOffer(next: HeadingGroups | undefined): void {
  if (next === offered) return;
  offered = next;
  for (const listener of offerListeners) listener();
}

/** Hands the heading line `groups`, a view's groups, for as long as the caller is mounted.
 *  `groups` is held by identity, so the caller memoises it. */
export function useOfferHeadings(groups: HeadingGroups): void {
  useLayoutEffect(() => {
    publishOffer(groups);
    return () => {
      if (offered === groups) publishOffer(undefined);
    };
  }, [groups]);
}

/** The groups the view drawn now offers the heading line (`useOfferHeadings`), or undefined. */
export function useOfferedHeadings(): HeadingGroups | undefined {
  return useSyncExternalStore(
    subscribeOffer,
    () => offered,
    () => undefined
  );
}
