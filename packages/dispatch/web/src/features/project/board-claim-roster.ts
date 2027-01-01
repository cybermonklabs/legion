import { ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS } from "@legion/contracts/dispatch-api-constants";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useMemo, useRef } from "react";

import { type BoardFilters, boardProjectKey, boardReadIsFallback } from "../../api/board-reads";
import { refreshQueries } from "../../api/query-refresh";
import { useAgentRows } from "../refs/agent-registry";
import { agentsQuery } from "../refs/agent-registry-data";

export function useBoardClaimRoster(project: string, enabled: boolean) {
  const client = useQueryClient();
  const roster = useAgentRows(enabled);
  const { dataUpdatedAt } = useQuery({ ...agentsQuery(), enabled: false, subscribed: enabled });
  const previous = useRef<{ project: string; signature: string } | undefined>(undefined);
  const signature = useMemo(() => {
    if (!enabled || roster.isPending) return undefined;
    if (roster.isError) return roster.refilling ? "refilling" : "unreachable";
    if (roster.absenceUnknown === undefined) return undefined;
    const blocked: string[] = [];
    const now = Date.now();
    for (const agent of roster.agents) {
      if (agent.state === "gone") continue;
      if (
        agent.state === "unresponsive" &&
        agent.last_seen > 0 &&
        now - agent.last_seen > ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS
      )
        continue;
      blocked.push(agent.session_id);
    }
    return JSON.stringify([roster.absenceUnknown, blocked.sort()]);
  }, [
    enabled,
    roster.absenceUnknown,
    roster.agents,
    roster.isError,
    roster.isPending,
    roster.refilling,
  ]);
  // biome-ignore lint/correctness/useExhaustiveDependencies: `dataUpdatedAt` is the trigger: each answer of the roster reads the takeable board again where it fell back, also when the signature stays
  useEffect(() => {
    if (!enabled || signature === undefined) {
      previous.current = undefined;
      return;
    }
    const last = previous.current;
    previous.current = { project, signature };
    const changed = last?.project === project && last.signature !== signature;
    if (!changed && roster.isError) return;
    refreshQueries(client, [
      {
        queryKey: boardProjectKey(project),
        when: (data, query) =>
          (query.queryKey[3] as BoardFilters).claim === "takeable" &&
          (changed || boardReadIsFallback(data)),
      },
    ]);
  }, [client, dataUpdatedAt, enabled, project, roster.isError, signature]);
}
