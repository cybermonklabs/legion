import type { Agent } from "@legion/contracts";
import { ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS } from "@legion/contracts/dispatch-api-constants";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useMemo, useRef } from "react";

import { type BoardFilters, boardProjectKey, boardReadIsFallback } from "../../api/board-reads";
import { refreshQueries } from "../../api/query-refresh";
import { useAgentRows } from "../refs/agent-registry";
import { agentsQuery } from "../refs/agent-registry-data";

interface RosterReading {
  readonly agents: readonly Agent[];
  readonly isError: boolean;
  readonly refilling: boolean;
}

function claimSignature({ agents, isError, refilling }: RosterReading, now: number): string {
  if (isError) return refilling ? "refilling" : "unreachable";
  const blocked: string[] = [];
  for (const agent of agents) {
    if (agent.state === "gone") continue;
    if (
      agent.state === "unresponsive" &&
      agent.last_seen > 0 &&
      now - agent.last_seen > ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS
    )
      continue;
    blocked.push(agent.session_id);
  }
  return JSON.stringify(blocked.sort());
}

export function useBoardClaimRoster(project: string, enabled: boolean) {
  const client = useQueryClient();
  const roster = useAgentRows(enabled);
  const { dataUpdatedAt } = useQuery({ ...agentsQuery(), enabled: false, subscribed: enabled });
  const reading = useMemo<RosterReading | undefined>(
    () =>
      !enabled || roster.isPending
        ? undefined
        : { agents: roster.agents, isError: roster.isError, refilling: roster.refilling },
    [enabled, roster.agents, roster.isError, roster.isPending, roster.refilling]
  );
  const previous = useRef<
    { answeredAt: number; project: string; reading: RosterReading; signature: string } | undefined
  >(undefined);
  useEffect(() => {
    if (reading === undefined) {
      previous.current = undefined;
      return;
    }
    const last = previous.current;
    const signature =
      last?.reading === reading ? last.signature : claimSignature(reading, Date.now());
    previous.current = { answeredAt: dataUpdatedAt, project, reading, signature };
    const same = last?.project === project && last.signature === signature;
    if (same && last.answeredAt === dataUpdatedAt) return;
    const changed = last?.project === project && !same;
    if (!changed && reading.isError) return;
    refreshQueries(client, [
      {
        queryKey: boardProjectKey(project),
        when: (data, query) =>
          (query.queryKey[3] as BoardFilters).claim === "takeable" &&
          (changed || boardReadIsFallback(data)),
      },
    ]);
  }, [client, dataUpdatedAt, project, reading]);
}
