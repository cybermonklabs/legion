import type { MarkUpdatesV2 } from "@legion/contracts/dispatch-api-v2";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useCallback, useMemo } from "react";

import { agentStateRequest, apiErrorCodeIn } from "../../api/client";
import { userAgentStateQuery } from "../../api/queries";
import { replaceQueryData } from "../../api/query-client";
import type { UserAgentState, UserAgentStates } from "../../api/types";
import { agentStateWritten } from "../../api/write-events";
import { compareTimestamps, isTimestamp } from "../../lib/timestamps";
import { registryTitlesNow } from "../refs/agent-registry";
import { resolveAgent } from "../refs/SessionName";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { defineWriteKind, plainWrite } from "../writes/write-store";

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
  const { pinned_at: _was, ...rest } = state ?? {};
  return pinned ? { ...rest, pinned_at: at } : rest;
}

const PIN_FAULTS: ReadonlySet<string> = new Set(["INVALID_INPUT", "INVALID_STATE"]);

/**
 * These codes name a fault and not the member that holds it. The request of a pin is one item whose kind and `pinned`
 * the page fixes, so the fault can only be in the session's id.
 */
function cannotBeMarked(refusal: unknown): boolean {
  return apiErrorCodeIn(refusal, PIN_FAULTS);
}

const unaskedPinWrite = defineWriteKind<null>({
  kept: (_value): _value is null => false,
  name: "unasked-pin",
});

/**
 * Nobody pressed for an unasked pin, and the browser's old key holds it until its write ends. So the refusal of an id
 * that cannot be marked is not shown, and a reload does not take the write up again beside the old key's own.
 */
export interface AgentPinWriteOptions {
  readonly unasked?: boolean;
}

/** The write answers whether it is done with the pin: Dispatch stored it, or refused its id as one that cannot be marked. */
export function useAgentPinWrite({
  unasked = false,
}: AgentPinWriteOptions = {}): (sessionId: string, pinned: boolean) => Promise<boolean> {
  const queryClient = useQueryClient();
  const reread = useCallback(() => {
    void queryClient.invalidateQueries({ queryKey: userAgentStateQuery().queryKey });
  }, [queryClient]);
  const { mutateAsync } = useKeyedWrite<MarkUpdatesV2, PinPress>({
    detail: () => null,
    holds: ({ sessionId }) => ({
      endsOn: agentStateWritten(sessionId),
      keys: [userAgentStateQuery().queryKey],
    }),
    inline: (_press, refusal) => unasked && cannotBeMarked(refusal),
    kind: unasked ? unaskedPinWrite : plainWrite,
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
    request: ({ pinned, sessionId }) => agentStateRequest(sessionId, { pinned }),
    target: ({ sessionId }) => `pin:agent:${sessionId}`,
  });
  return useCallback(
    (sessionId: string, pinned: boolean) =>
      mutateAsync({ pinned, sessionId }).then(() => true, cannotBeMarked),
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
