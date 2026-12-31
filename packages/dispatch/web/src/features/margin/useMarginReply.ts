import type { MutationKey } from "@tanstack/react-query";
import { useEffect, useState } from "react";

import { postDeletion } from "../refs/post-marks";
import { heldMarginReply, marginReplySendKey } from "./margin-context";
import type { Thread, ThreadComment } from "./useMarginItems";

type Mentions = NonNullable<ThreadComment["mentions"]>;

interface OpenReply {
  readonly post: ThreadComment;
  readonly focus: boolean;
  readonly mentions?: Mentions;
}

interface ReplyState {
  readonly scope: string;
  readonly choice: "unset" | "closed" | OpenReply;
}

interface ReplyScope {
  readonly expanded: boolean;
  readonly held: ReadonlySet<string>;
  readonly named?: string;
}

interface OpenOptions {
  readonly mentionAgent: boolean;
}

export interface MarginReply {
  readonly post: ThreadComment | undefined;
  readonly mutationKey: MutationKey | undefined;
  readonly isOpen: boolean;
  readonly focus: boolean;
  readonly mentions?: Mentions;
  close(): void;
  open(id: string, options?: OpenOptions): MutationKey | undefined;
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

function scopeOf(thread: Thread | undefined, named: string | undefined, expanded: boolean): string {
  return `${thread?.key ?? ""}:${named ?? ""}:${expanded}`;
}

function openReplyOf({ choice }: ReplyState): OpenReply | undefined {
  return typeof choice === "string" ? undefined : choice;
}

function useReplyState(
  thread: Thread | undefined,
  { expanded, held, named }: ReplyScope
): {
  readonly openIn: (
    thread: Thread | undefined,
    id: string,
    options?: OpenOptions
  ) => MutationKey | undefined;
  readonly reply: MarginReply;
} {
  const scope = scopeOf(thread, named, expanded);
  const [saved, setSaved] = useState<ReplyState>({ choice: "unset", scope });
  let current: ReplyState = saved.scope === scope ? saved : { choice: "unset", scope };
  const chosen = openReplyOf(current)?.post;
  const chosenPost = chosen === undefined ? undefined : (postIn(thread, chosen.id) ?? chosen);
  const discardedDeleted =
    chosenPost !== undefined && postDeletion(chosenPost) !== null && !held.has(chosenPost.id);
  if (discardedDeleted) current = { choice: "unset", scope };
  const fallback =
    openReplyOf(current) === undefined ? preferredPost(thread, named, held) : undefined;
  if (
    current.choice === "unset" &&
    expanded &&
    fallback !== undefined &&
    (named === undefined || held.has(fallback.id)) &&
    postDeletion(fallback) === null
  ) {
    current = {
      choice: {
        focus: !discardedDeleted && named === undefined && !held.has(fallback.id),
        post: fallback,
      },
      scope,
    };
  }
  if (current !== saved) setSaved(current);
  const open = openReplyOf(current);
  const takesFocus = open?.focus === true;
  useEffect(() => {
    if (!takesFocus) return;
    setSaved((state) => {
      const taken = openReplyOf(state);
      return taken === undefined ? state : { ...state, choice: { ...taken, focus: false } };
    });
  }, [takesFocus]);
  const post = discardedDeleted ? fallback : (chosenPost ?? fallback);
  const openIn = (
    target: Thread | undefined,
    id: string,
    { mentionAgent }: OpenOptions = { mentionAgent: false }
  ) => {
    const answered = postIn(target, id);
    if (answered === undefined || postDeletion(answered) !== null) return undefined;
    setSaved({
      choice: {
        focus: true,
        mentions: mentionAgent ? (answered.mentions ?? []) : undefined,
        post: answered,
      },
      scope: scopeOf(target, named, true),
    });
    return marginReplySendKey(answered.id);
  };

  return {
    openIn,
    reply: {
      close: () => setSaved({ choice: "closed", scope }),
      focus: takesFocus,
      isOpen: open !== undefined,
      mentions: open?.mentions,
      mutationKey: post === undefined ? undefined : marginReplySendKey(post.id),
      open: (id, options) => openIn(thread, id, options),
      post,
    },
  };
}

export function useMarginReply(thread: Thread | undefined, scope: ReplyScope): MarginReply {
  return useReplyState(thread, scope).reply;
}

export function useListedReplies(
  expanded: Thread | undefined,
  held: ReadonlySet<string>
): (thread: Thread) => MarginReply {
  const { openIn, reply } = useReplyState(expanded, { expanded: expanded !== undefined, held });
  return (thread) => {
    if (thread.key === expanded?.key) return reply;
    const post = preferredPost(thread, undefined, held);
    return {
      close: () => {},
      focus: false,
      isOpen: false,
      mutationKey: post === undefined ? undefined : marginReplySendKey(post.id),
      open: (id, options) => openIn(thread, id, options),
      post,
    };
  };
}
