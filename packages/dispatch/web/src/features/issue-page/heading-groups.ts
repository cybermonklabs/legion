import { useLayoutEffect } from "react";

import { lineWordsRaw, type TreeNode } from "./issue-tree";
import { CONTROL_LABELS, GLYPH_TOKENS, NODE_TYPE_NAMES, sentenceCase } from "./page-words";
import { publishedValue, usePublishedValue } from "./published-value";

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
 *  and its counts. On a line that says a state (`stated`), the counts stand before what it names,
 *  give way one at a time from the end and leave what it names a third of the line (the
 *  architect's rulings 2 and 3); on every other line they stand at its right end and give way
 *  first, and what it names is cut last (design part 5). No heading repeats the Filter's words
 *  (ruling 8). */
export interface HeadingWords {
  /** The group's counts, each one part. */
  readonly counts: readonly HeadingPart[];
  /** What stands first, in bold: a statement's number. */
  readonly lead?: string;
  /** The group's shape - its kind's, its state's - and the colour that repeats its word. */
  readonly mark?: { readonly token: string; readonly tone?: string };
  /** Whether `words` are the page's own, a part's name, rather than what an author wrote. */
  readonly pageWords?: boolean;
  /** Whether the line says a state before what it names: a Verification statement's group. */
  readonly stated?: boolean;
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
const offered = publishedValue<HeadingGroups>();

/** Hands the heading line `groups`, a view's groups, for as long as the caller is mounted, and
 *  nothing while `groups` is undefined. `groups` is held by identity, so the caller memoises
 *  it. */
export function useOfferHeadings(groups: HeadingGroups | undefined): void {
  useLayoutEffect(() => {
    if (groups === undefined) return;
    offered.publish(groups);
    return () => {
      if (offered.current() === groups) offered.publish(undefined);
    };
  }, [groups]);
}

/** The groups the view drawn now offers the heading line (`useOfferHeadings`), or undefined. */
export function useOfferedHeadings(): HeadingGroups | undefined {
  return usePublishedValue(offered);
}

/** The group the heading line names now, by its id (`HeadingGroups.idOf`), which every reader
 *  shares; undefined while it names none, as at a view's top, where the first group's own first
 *  line stands in its place. */
const named = publishedValue<string>();

/** Tells every reader the group the heading line names now (`useHeadingGroup`). */
export function publishHeadingGroup(id: string | undefined): void {
  named.publish(id);
}

/** The group the heading line names now: under a view with an index, the group at the top of
 *  the column, whose index line carries the reader's place (the architect's ruling 1); undefined
 *  at the view's top. */
export function useHeadingGroup(): string | undefined {
  return usePublishedValue(named);
}

/** Conversation's groups, its first-level nodes: the outline's rows of the first level. */
const CONVERSATION_HEADS = `[role="tree"][aria-label="${CONTROL_LABELS.tree}"] [data-node-row][aria-level="1"]`;

/** Conversation's groups (design part 5.1), which the outline offers (`IssueTree.tsx`): its
 *  first-level nodes, `nodes`, whatever their kind, each named by its kind's shape and its first
 *  line, or its kind's word where it has no words. */
export function conversationHeadings(nodes: readonly TreeNode[]): HeadingGroups {
  return {
    heads: CONVERSATION_HEADS,
    idOf: (head) => head.dataset.nodeId,
    words: new Map(
      nodes.map((node): [string, HeadingWords] => [
        node.id,
        { ...nodeHeadingWords(node), mark: { token: GLYPH_TOKENS.types[node.type] } },
      ])
    ),
  };
}

/** What the heading line names a node by, with no counts: its first line as its author wrote it
 *  (`lineWordsRaw`), or the page's word for its kind where it holds no words. Conversation's
 *  groups and Plan's steps (`PlanFilterBody.tsx`) are named so. */
export function nodeHeadingWords(node: TreeNode): HeadingWords {
  const words = lineWordsRaw(node);
  return words === ""
    ? { counts: [], pageWords: true, words: sentenceCase(NODE_TYPE_NAMES[node.type]) }
    : { counts: [], words };
}
