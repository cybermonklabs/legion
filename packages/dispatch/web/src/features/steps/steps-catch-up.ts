import { focusManager, type QueryClient, useQueryClient } from "@tanstack/react-query";
import { useEffect, useSyncExternalStore } from "react";

import { issueStepsQuery } from "../../api/queries";
import { ownQuery, type QueryOwner } from "../../api/query-refresh";

const CATCH_UP_READS_MS = [2_000, 5_000, 15_000, 45_000, 120_000, 300_000] as const;

export type StepsCatchUpStart = "catch-up" | "once-if-unread";

interface SharedCatchUp {
  readonly catchUp: () => void;
  readonly owner: QueryOwner;
  readers: number;
  readonly stop: () => void;
}

const shared = new WeakMap<QueryClient, Map<string, SharedCatchUp>>();

function joinCatchUp(queryClient: QueryClient, issueKey: string): SharedCatchUp {
  let byIssue = shared.get(queryClient);
  if (byIssue === undefined) {
    byIssue = new Map();
    shared.set(queryClient, byIssue);
  }
  const held = byIssue.get(issueKey);
  if (held !== undefined) {
    held.readers += 1;
    return held;
  }
  let timers: number[] = [];
  const stop = () => {
    for (const timer of timers) {
      window.clearTimeout(timer);
    }
    timers = [];
  };
  const catchUp = () => {
    stop();
    owner.read();
    timers = CATCH_UP_READS_MS.map((ms) => window.setTimeout(owner.read, ms));
  };
  const owner = ownQuery(queryClient, issueStepsQuery(issueKey).queryKey, catchUp);
  const made: SharedCatchUp = { catchUp, owner, readers: 1, stop };
  byIssue.set(issueKey, made);
  return made;
}

function leaveCatchUp(queryClient: QueryClient, issueKey: string, held: SharedCatchUp): void {
  held.readers -= 1;
  if (held.readers > 0) {
    return;
  }
  held.owner.stop();
  held.stop();
  shared.get(queryClient)?.delete(issueKey);
}

export function useStepsCatchUp(
  issueKey: string,
  shown: boolean,
  onStart: StepsCatchUpStart
): void {
  const queryClient = useQueryClient();
  const visible = useSyncExternalStore(focusManager.subscribe, () => focusManager.isFocused());
  useEffect(() => {
    if (!shown || !visible) {
      return;
    }
    const held = joinCatchUp(queryClient, issueKey);
    if (onStart === "catch-up") {
      held.catchUp();
    } else if (held.readers === 1) {
      const answered = queryClient.getQueryState(issueStepsQuery(issueKey).queryKey);
      if (answered?.data === undefined || answered.isInvalidated) held.owner.read();
    }
    return () => leaveCatchUp(queryClient, issueKey, held);
  }, [issueKey, onStart, queryClient, shown, visible]);
}
