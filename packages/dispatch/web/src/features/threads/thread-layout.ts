import type { MyReplyRow } from "@legion/contracts";
import { inboxThreadRow } from "@legion/contracts/dispatch-api-constants";
import { useState } from "react";
import { compareTimestamps } from "../../lib/timestamps";
import type { ThreadOrder } from "./thread-order";

const KEPT_REPLIES = 2;

export function earlierRepliesLabel(count: number): string {
  return `Show ${count} earlier ${count === 1 ? "reply" : "replies"}`;
}

export function composerFirst(order: ThreadOrder): boolean {
  return order === "newest";
}

export interface ThreadLayoutOptions<Reply> {
  readonly collapse: boolean;
  readonly keepFrom?: string | undefined;
  readonly open?: string | undefined;
  readonly order: ThreadOrder;
  readonly replies: readonly Reply[];
  readonly unread?: ReadonlySet<string>;
}

export interface ThreadLayout<Reply> {
  readonly folded: readonly Reply[];
  readonly shown: readonly Reply[];
  readonly composerFirst: boolean;
}

const NOTHING: readonly never[] = [];

export function threadLayout<Reply extends { readonly id: string }>({
  collapse,
  keepFrom,
  open,
  order,
  replies,
  unread,
}: ThreadLayoutOptions<Reply>): ThreadLayout<Reply> {
  const foldable = collapse ? replies.length - KEPT_REPLIES : 0;
  let foldedCount = 0;
  while (
    foldedCount < foldable &&
    unread?.has(replies[foldedCount].id) !== true &&
    replies[foldedCount].id !== keepFrom &&
    replies[foldedCount].id !== open
  ) {
    foldedCount += 1;
  }
  const folded = foldedCount === 0 ? NOTHING : replies.slice(0, foldedCount);
  const shown = foldedCount === 0 ? replies : replies.slice(foldedCount);
  const newestFirst = composerFirst(order);
  return {
    composerFirst: newestFirst,
    folded: newestFirst ? [...folded].reverse() : folded,
    shown: newestFirst ? [...shown].reverse() : shown,
  };
}

export function useSteadyThreadLayout<Reply extends { readonly id: string }>(
  steady: boolean,
  threadId: string,
  options: ThreadLayoutOptions<Reply>
): ThreadLayout<Reply> {
  const [kept, setKept] = useState<{ readonly from: string; readonly threadId: string } | null>(
    null
  );
  const keepFrom = steady && kept?.threadId === threadId ? kept.from : undefined;
  const layout = threadLayout({ ...options, keepFrom });
  const from = options.replies[layout.folded.length]?.id;
  if (steady && from !== undefined && kept?.threadId !== threadId) setKept({ from, threadId });
  return layout;
}

const NOTHING_UNREAD: ReadonlySet<string> = new Set();

export function unreadWrites<Turn extends { readonly id: string; readonly created_at: string }>(
  row: MyReplyRow | undefined,
  turns: readonly Turn[] | undefined
): ReadonlySet<string> {
  if (row === undefined || !row.unread) return NOTHING_UNREAD;
  const thread = inboxThreadRow(row);
  if (thread.kind === "agent") return new Set(thread.unread_reply_ids);
  if (turns === undefined) return NOTHING_UNREAD;
  const mark = thread.read_through;
  const unread = new Set<string>();
  for (const turn of turns) {
    if (compareTimestamps(turn.created_at, mark) > 0) unread.add(turn.id);
  }
  return unread;
}
