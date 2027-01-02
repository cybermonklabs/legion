import type { IssueClaimHolderState, IssueSummary } from "@legion/contracts";
import { type QueryKey, useQueryClient } from "@tanstack/react-query";
import { useEffect, useEffectEvent, useRef } from "react";

import { refreshQueries } from "../../api/query-refresh";
import type { AgentRegistry, AgentState } from "../refs/agent-registry-data";

const HOLDER_STATES: Partial<Record<AgentState, IssueClaimHolderState>> = {
  "not-running": "gone",
  running: "live",
  unresponsive: "unresponsive",
};

export function useIssueListClaimRoster(
  listKey: QueryKey,
  rows: readonly IssueSummary[],
  registry: AgentRegistry
): void {
  const client = useQueryClient();
  const asked = useRef(new Map<string, string>());
  const readAgain = useEffectEvent((keys: readonly string[]) => {
    refreshQueries(client, [
      { queryKey: listKey, rows: { keys, roots: [] }, when: (data) => Array.isArray(data) },
    ]);
  });
  useEffect(() => {
    const moved: string[] = [];
    for (const { claim, claim_liveness: liveness, key } of rows) {
      if (claim?.actor.kind !== "session" || liveness === undefined) continue;
      const state = HOLDER_STATES[registry.state(claim.actor.id)];
      if (state === undefined) continue;
      if (state === liveness.holder_state) {
        asked.current.delete(key);
        continue;
      }
      const change = `${claim.actor.id} ${state}`;
      if (asked.current.get(key) === change) continue;
      asked.current.set(key, change);
      moved.push(key);
    }
    if (moved.length > 0) readAgain(moved);
  }, [registry, rows]);
}
