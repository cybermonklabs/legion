import { type RefObject, useEffect } from "react";

import { compareTimestamps } from "../../lib/timestamps";
import { EVENT_FRESH } from "../refs/reference-queries";
import { useMarkThreadRead } from "../threads/useMarkThreadRead";
import { type AssembledTree, isRemoved } from "./assemble";
import { rowIdOf } from "./row-id";

export interface ThreadMark {
  readonly at: string;
  readonly threadId: string;
}

export function treeThreadMarks(tree: AssembledTree): ReadonlyMap<string, ThreadMark> {
  const threads = new Map<string, string | undefined>();
  const threadOf = (row: string): string | undefined => {
    if (threads.has(row)) return threads.get(row);
    const node = tree.rows.get(row)?.node;
    const parent = node?.parent ?? null;
    let thread: string | undefined;
    if (node?.kind === "ask") thread = node.id;
    else if (node?.kind !== "comment" && node?.kind !== "message") thread = undefined;
    else if (node.kind === "comment" && parent?.kind === "ask") thread = parent.id;
    else if (parent?.kind === node.kind) thread = threadOf(rowIdOf(parent.kind, parent.id));
    else thread = node.id;
    threads.set(row, thread);
    return thread;
  };
  const newest = new Map<string, { readonly at: string; readonly row: string }>();
  for (const id of tree.order) {
    const row = tree.rows.get(id);
    if (row === undefined || row.at === null || isRemoved(row.state)) continue;
    const answer = row.kind === "answer";
    const thread = answer ? row.node.id : threadOf(id);
    if (thread === undefined || (!answer && thread === row.node.id)) continue;
    const held = newest.get(thread);
    if (held === undefined || compareTimestamps(row.at, held.at) > 0) {
      newest.set(thread, { at: row.at, row: id });
    }
  }
  return new Map([...newest].map(([threadId, { at, row }]) => [row, { at, threadId }]));
}

export function TreeThreadRead({
  issueKey,
  mark,
  words,
}: {
  readonly issueKey: string;
  readonly mark: ThreadMark;
  readonly words: RefObject<HTMLElement | null>;
}): null {
  const { ref } = useMarkThreadRead({
    enabled: true,
    freshness: EVENT_FRESH,
    newestShownAt: mark.at,
    owner: { issue: issueKey },
    threadId: mark.threadId,
  });
  useEffect(() => {
    const element = words.current;
    return element === null ? undefined : ref(element);
  }, [ref, words]);
  return null;
}
