import type { MutationKey } from "@tanstack/react-query";
import { useState } from "react";

import { postDeletion } from "../refs/post-marks";
import { heldMarginReply, marginReplySendKey } from "./margin-context";
import type { Thread, ThreadComment } from "./useMarginItems";

interface ReplySelection {
  readonly post: ThreadComment;
  readonly focus: boolean;
  readonly mentionAgent?: boolean;
}

interface ReplyState {
  readonly scope: string;
  // Null records an explicit close for this address and expansion.
  readonly selection: ReplySelection | null | undefined;
}

export interface MarginReply {
  readonly post: ThreadComment | undefined;
  readonly mutationKey: MutationKey | undefined;
  readonly isOpen: boolean;
  readonly focus: boolean;
  readonly mentionAgent?: boolean;
  close(): void;
  open(id: string, options?: { mentionAgent: boolean }): MutationKey | undefined;
}

function postIn(thread: Thread | undefined, id: string): ThreadComment | undefined {
  if (thread?.key === id) return thread.root.comment;
  return thread?.replies.find((reply) => reply.id === id);
}

function preferredPost(
  thread: Thread | undefined,
  named: string | undefined,
  held: ReadonlySet<string>
): ThreadComment | undefined {
  if (thread === undefined) return undefined;
  if (named !== undefined) return postIn(thread, named);
  const kept = heldMarginReply(thread, held);
  return kept !== undefined && postDeletion(kept) === null ? kept : thread.root.comment;
}

export function useMarginReply(
  thread: Thread | undefined,
  {
    expanded,
    held,
    named,
  }: {
    readonly expanded: boolean;
    readonly held: ReadonlySet<string>;
    readonly named?: string;
  }
): MarginReply {
  const threadScope = `${thread?.key ?? ""}:${named ?? ""}`;
  const openScope = `${threadScope}:true`;
  const scope = expanded ? openScope : `${threadScope}:false`;
  const [saved, setSaved] = useState<ReplyState>({ scope, selection: undefined });
  let current = saved.scope === scope ? saved : { scope, selection: undefined };
  const selected = current.selection;
  const selectedPost =
    selected == null ? undefined : (postIn(thread, selected.post.id) ?? selected.post);
  const discardedDeleted =
    selectedPost !== undefined && postDeletion(selectedPost) !== null && !held.has(selectedPost.id);
  if (discardedDeleted) current = { scope, selection: undefined };
  const fallback = current.selection == null ? preferredPost(thread, named, held) : undefined;
  if (
    current.selection === undefined &&
    expanded &&
    fallback !== undefined &&
    (named === undefined || held.has(fallback.id)) &&
    postDeletion(fallback) === null
  ) {
    current = {
      scope,
      selection: {
        focus: !discardedDeleted && named === undefined && !held.has(fallback.id),
        post: fallback,
      },
    };
  }
  if (current !== saved) setSaved(current);
  const post = discardedDeleted ? fallback : (selectedPost ?? fallback);

  return {
    close: () => setSaved({ scope, selection: null }),
    focus: current.selection?.focus ?? false,
    isOpen: current.selection != null,
    mentionAgent: current.selection?.mentionAgent,
    mutationKey: post === undefined ? undefined : marginReplySendKey(post.id),
    open: (id, { mentionAgent } = { mentionAgent: false }) => {
      const chosen = postIn(thread, id);
      if (chosen === undefined || postDeletion(chosen) !== null) return undefined;
      setSaved({ scope: openScope, selection: { focus: true, mentionAgent, post: chosen } });
      return marginReplySendKey(chosen.id);
    },
    post,
  };
}
