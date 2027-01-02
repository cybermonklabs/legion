import type { AgentPodRow } from "@legion/contracts";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { useMemo } from "react";
import { api, isNotOfferedYet } from "../../api/client";

// Cloud Monitoring samples Kubernetes system metrics once a minute.
const AGENT_PODS_POLL_MS = 60_000;

export function useAgentPods(sessionIds: readonly string[]): {
  error: string | undefined;
  rows: ReadonlyMap<string, AgentPodRow>;
} {
  const ids = useMemo(() => [...new Set(sessionIds)].sort(), [sessionIds]);
  const pods = useQuery({
    enabled: ids.length > 0,
    placeholderData: keepPreviousData,
    queryFn: () => api.listAgentPods(ids),
    queryKey: ["agent-pods", ...ids],
    refetchInterval: AGENT_PODS_POLL_MS,
  });
  const rows = useMemo(
    () => new Map((pods.data ?? []).map((pod) => [pod.session_id, pod])),
    [pods.data]
  );
  const error =
    pods.isError && !isNotOfferedYet(pods.error)
      ? pods.error instanceof Error
        ? pods.error.message
        : "network error"
      : undefined;
  return useMemo(() => ({ error, rows }), [error, rows]);
}
