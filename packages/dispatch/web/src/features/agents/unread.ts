import type { AgentConversationRead } from "@legion/contracts";
import { type QueryClient, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";

import { agentStateRequest } from "../../api/client";
import { userAgentStateQuery } from "../../api/queries";
import { replaceQueryData } from "../../api/query-client";
import type {
  Message,
  MessageRead,
  UserAgentState,
  UserAgentStateInput,
  UserAgentStates,
} from "../../api/types";
import { compareTimestamps } from "../../lib/timestamps";
import { useSendMarkOnce } from "../writes/useSendMarkOnce";

export function unreadRepliesLabel(count: number): string {
  return count === 1 ? "New reply 1" : `New replies ${count}`;
}

export function totalUnreadReplies(states: UserAgentStates | undefined): number {
  return Object.values(states ?? {}).reduce(
    (total, state) => total + (state.unread_replies ?? 0),
    0
  );
}

function newestSessionReply(
  exchanges: readonly MessageRead[],
  sessionId: string
): string | undefined {
  let newest: string | undefined;
  for (const read of exchanges) {
    for (const reply of read.replies ?? []) {
      if (reply.author.id !== sessionId) continue;
      if (newest === undefined || compareTimestamps(reply.created_at, newest) > 0) {
        newest = reply.created_at;
      }
    }
  }
  return newest;
}

export function useUnreadAtOpen(
  exchanges: readonly AgentConversationRead[] | undefined,
  open: boolean
): ReadonlySet<string> | undefined {
  const [frozen, setFrozen] = useState<{
    readonly open: boolean;
    readonly unread: ReadonlySet<string> | undefined;
  }>({ open, unread: undefined });
  let next = frozen;
  if (next.open !== open) next = { open, unread: open ? undefined : next.unread };
  if (next.unread === undefined && exchanges !== undefined && open) {
    next = {
      open,
      unread: new Set(
        exchanges.filter((read) => read.unread === true).map((read) => read.message.id)
      ),
    };
  }
  if (next !== frozen) setFrozen(next);
  return next.unread;
}

export function storeAgentState(
  queryClient: QueryClient,
  sessionId: string,
  next: UserAgentState
): void {
  replaceQueryData<UserAgentStates>(queryClient, userAgentStateQuery().queryKey, (current) => ({
    ...current,
    [sessionId]: next,
  }));
}

function useSendReadMark<V>(
  sessionId: string,
  value: V | undefined,
  dedupeKey: (value: V) => string,
  input: (value: V) => UserAgentStateInput
): void {
  const queryClient = useQueryClient();
  const unread = useQuery(userAgentStateQuery()).data?.[sessionId]?.unread_replies ?? 0;
  useSendMarkOnce({
    mark: value === undefined ? undefined : { key: dedupeKey(value), value: input(value) },
    onSuccess: (next) => storeAgentState(queryClient, sessionId, next),
    request: (body: UserAgentStateInput) => agentStateRequest(sessionId, body),
    shouldSend: unread !== 0,
    target: `read:agent:${sessionId}`,
    wake: unread,
  });
}

const ownString = (value: string): string => value;

const readThrough = (newest: string): UserAgentStateInput => ({ read_through: newest });

const joinedIds = (ids: readonly string[]): string => ids.join(" ");

const readReplies = (ids: readonly string[]): UserAgentStateInput => ({ read_replies: [...ids] });

export function useMarkRepliesRead(
  sessionId: string,
  exchanges: readonly MessageRead[] | undefined
): void {
  useSendReadMark(
    sessionId,
    newestSessionReply(exchanges ?? [], sessionId),
    ownString,
    readThrough
  );
}

export function useMarkShownRepliesRead(sessionId: string, replies: readonly Message[]): void {
  const shown = replies
    .filter((reply) => reply.author.kind === "session" && reply.author.id === sessionId)
    .map((reply) => reply.id);
  useSendReadMark(sessionId, shown.length === 0 ? undefined : shown, joinedIds, readReplies);
}
