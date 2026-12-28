import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useCallback, useMemo } from "react";

import { ApiError, agentStateRequest } from "../../api/client";
import { userAgentStateQuery } from "../../api/queries";
import { replaceQueryData } from "../../api/query-client";
import type { UserAgentState, UserAgentStates } from "../../api/types";
import { agentStateWritten } from "../../api/write-events";
import { compareTimestamps, isTimestamp } from "../../lib/timestamps";
import { registryTitlesNow } from "../refs/agent-registry";
import { resolveAgent } from "../refs/SessionName";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { storeAgentState } from "./unread";

interface PinPress {
  readonly pinned: boolean;
  readonly sessionId: string;
}

interface Pin {
  readonly at: string;
  readonly sessionId: string;
}

function comparePins(left: Pin, right: Pin): number {
  const leftRead = isTimestamp(left.at);
  const rightRead = isTimestamp(right.at);
  if (leftRead && rightRead) {
    const order = compareTimestamps(left.at, right.at);
    if (order !== 0) return order;
  } else if (leftRead !== rightRead) {
    return leftRead ? -1 : 1;
  }
  return left.sessionId < right.sessionId ? -1 : 1;
}

export function pinnedAgentSessions(states: UserAgentStates | undefined): string[] {
  const pins: Pin[] = [];
  for (const [sessionId, state] of Object.entries(states ?? {})) {
    if (state.pinned_at !== undefined) pins.push({ at: state.pinned_at, sessionId });
  }
  return pins.sort(comparePins).map((pin) => pin.sessionId);
}

export function usePinnedAgents(): readonly string[] {
  const states = useQuery(userAgentStateQuery()).data;
  return useMemo(() => pinnedAgentSessions(states), [states]);
}

function withPin(state: UserAgentState | undefined, pinned: boolean, at: string): UserAgentState {
  const { pinned_at: _was, ...rest } = state ?? { unread_replies: 0 };
  return pinned ? { ...rest, pinned_at: at } : rest;
}

export type PinWriteEnd = "agent unseen" | "failed" | "written";

// On a write of `pinned: true` alone this code means that the person cannot mark that id.
function refusesUnseenAgent(refusal: unknown): boolean {
  return refusal instanceof ApiError && refusal.code === "INVALID_STATE";
}

export interface AgentPinWriteOptions {
  /** Nobody pressed for these pins, so the refusal of an agent that the person cannot see is not shown to them. */
  readonly unasked?: boolean;
}

export function useAgentPinWrite({
  unasked = false,
}: AgentPinWriteOptions = {}): (sessionId: string, pinned: boolean) => Promise<PinWriteEnd> {
  const queryClient = useQueryClient();
  const reread = useCallback(() => {
    void queryClient.invalidateQueries({ queryKey: userAgentStateQuery().queryKey });
  }, [queryClient]);
  const { mutateAsync } = useKeyedWrite<UserAgentState, PinPress>({
    holds: ({ sessionId }) => ({
      endsOn: agentStateWritten(sessionId),
      keys: [userAgentStateQuery().queryKey],
    }),
    inline: (_press, refusal) => unasked && refusesUnseenAgent(refusal),
    label: ({ pinned, sessionId }) =>
      `${pinned ? "Pin" : "Unpin"} ${resolveAgent({ sessionId, storedTitle: undefined }, registryTitlesNow(queryClient)).name}`,
    onError: reread,
    onMutate: ({ pinned, sessionId }) => {
      const at = new Date().toISOString();
      replaceQueryData<UserAgentStates>(queryClient, userAgentStateQuery().queryKey, (current) => ({
        ...current,
        [sessionId]: withPin(current?.[sessionId], pinned, at),
      }));
    },
    onSuccess: (next, { sessionId }) => {
      if (next === null) reread();
      else storeAgentState(queryClient, sessionId, next);
    },
    request: ({ pinned, sessionId }) => agentStateRequest(sessionId, { pinned }),
    target: ({ sessionId }) => `pin:agent:${sessionId}`,
  });
  return useCallback(
    (sessionId: string, pinned: boolean) =>
      mutateAsync({ pinned, sessionId }).then(
        () => "written",
        (refusal: unknown) => (refusesUnseenAgent(refusal) ? "agent unseen" : "failed")
      ),
    [mutateAsync]
  );
}

export function legacyPinnedIds(stored: string | null): string[] {
  if (stored === null) return [];
  try {
    const parsed: unknown = JSON.parse(stored);
    return Array.isArray(parsed) ? parsed.filter((value) => typeof value === "string") : [];
  } catch {
    return [];
  }
}
