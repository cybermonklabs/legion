import { type RefetchOptions, useQuery } from "@tanstack/react-query";
import { useCallback, useMemo } from "react";

import { useReadRetries } from "../../api/read-retry";
import type { Agent } from "../../api/types";
import {
  agentsQuery,
  EMPTY_AGENTS,
  useAgentListSettled,
  useRegistryPolling,
} from "../refs/agent-registry";

/**
 * The agent registry list. `agents` keeps the rows of the last successful read through a failed
 * refresh, so a view need not unmount what it shows. Those rows are that read's word: a failed
 * read brings no list, so it neither ends a fact read from them nor starts one. A claim that an
 * agent is gone (ended, offline, not matching, missing a capability, holding a lapsed claim)
 * starts only from a `current` list - its latest read succeeded; a view may keep a fact a current
 * list gave through a failed refresh, as the live view's header and transcript line do from the
 * kept rows. `refilling` is the failed read's reason when Envoy answered that its list is
 * refilling (`isAgentListRefilling`), which a view says in place of an unreachable listener.
 * Each field says what the list's reads last settled, as the registry's do (`useAgentRegistry`):
 * `isPending` holds only until a first read settles, and a failure - `isError`, `error` and
 * `refilling` - stands through every later read until one succeeds.
 * `refreshWhileOpen` keeps the list fresh through the shell's one poller (`AgentRegistryPoller`)
 * while this caller is mounted and enabled, instead of an interval of its own. `retry` is a
 * person's read of the list, which joins a read out and promotes it (`useReadRetries`).
 */
export function useAgents(
  enabled: boolean,
  refreshWhileOpen = false
): {
  agents: readonly Agent[];
  current: boolean;
  error: string | undefined;
  isError: boolean;
  isPending: boolean;
  refetch: (options?: RefetchOptions) => Promise<unknown>;
  refilling: boolean;
  retry: () => Promise<unknown>;
} {
  useRegistryPolling(enabled && refreshWhileOpen);
  const { data, error, errorUpdateCount, refetch, status } = useQuery({
    ...agentsQuery(),
    enabled,
    // The poller refreshes what a polled caller reads; refetching it again on mount would put
    // a second request inside the poller's 15 s.
    refetchOnMount: !refreshWhileOpen,
  });
  // One function for as long as the list is observed, as `refetch` is.
  const retries = useReadRetries();
  const retry = useCallback(
    () => retries.retry(agentsQuery().queryKey, refetch),
    [refetch, retries]
  );
  const agents = data ?? EMPTY_AGENTS;
  // What the reads last settled, rather than what a read is doing now (`useAgentListSettled`): a
  // view that read a list gone back to pending as no answer yet would put its loading state in
  // place of the failure it said, and say the failure again when the read lands on it.
  const { current, failure, isError, refilling } = useAgentListSettled({
    error,
    errorUpdateCount,
    status,
  });

  return useMemo(
    () => ({
      agents,
      current,
      error: isError ? (failure instanceof Error ? failure.message : "network error") : undefined,
      isError,
      isPending: !current && !isError,
      refetch,
      refilling,
      retry,
    }),
    [agents, current, failure, isError, refetch, refilling, retry]
  );
}
