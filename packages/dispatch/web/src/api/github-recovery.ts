import type { Query, QueryClient, QueryKey, UseQueryResult } from "@tanstack/react-query";
import { useEffect, useRef } from "react";
import { isFinalGitHubProxyError } from "./client";

const FIRST_WAIT_MS = 30_000;
const MAX_WAIT_MS = 300_000;
const MAX_REREADS = 6;
export const RECENT_HEAD_MS = 180_000;

interface PullExpectation {
  readonly head?: string;
  readonly state?: string;
}

interface ExpectedPull {
  readonly pending: PullExpectation;
  readonly namedHead: { sha: string; at: number } | undefined;
  readonly expires: number;
}

const pullExpectations = new WeakMap<Query, ExpectedPull>();

export function expectGitHubPull(query: Query, next: PullExpectation): void {
  const current = expectedGitHubPull(query);
  const now = Date.now();
  pullExpectations.set(query, {
    pending: { ...current?.pending, ...next },
    namedHead: next.head === undefined ? current?.namedHead : { sha: next.head, at: now },
    expires: now + MAX_WAIT_MS * MAX_REREADS,
  });
}

function expectedGitHubPull(query: Query | undefined): ExpectedPull | undefined {
  const expectation = query === undefined ? undefined : pullExpectations.get(query);
  return expectation !== undefined && expectation.expires > Date.now() ? expectation : undefined;
}

export function acceptGitHubPull(client: QueryClient, key: QueryKey, observed: PullExpectation): void {
  const query = client.getQueryCache().find({ queryKey: key, exact: true });
  const expected = expectedGitHubPull(query);
  if (query === undefined || expected === undefined) return;
  const pending = { ...expected.pending };
  if (pending.head === observed.head) delete pending.head;
  if (pending.state === observed.state) delete pending.state;
  pullExpectations.set(query, { ...expected, pending });
}

export function expectedGitHubPullFor(
  client: QueryClient,
  queryKey: QueryKey
): ExpectedPull | undefined {
  return expectedGitHubPull(client.getQueryCache().find({ queryKey, exact: true }));
}

type RecoveryQuery = Pick<
  UseQueryResult,
  "dataUpdatedAt" | "error" | "errorUpdatedAt" | "fetchStatus" | "isError" | "refetch"
>;

export function useGitHubRecovery(
  identity: string,
  enabled: boolean,
  query: RecoveryQuery,
  unsettled: boolean
): void {
  const { dataUpdatedAt, error, errorUpdatedAt, fetchStatus, isError, refetch } = query;
  const chain = useRef({ identity, rereads: 0, retrying: false });
  useEffect(() => {
    if (chain.current.identity !== identity) {
      chain.current = { identity, rereads: 0, retrying: false };
    }
    const current = chain.current;
    if (fetchStatus !== "idle") {
      if (!current.retrying) current.rereads = 0;
      return;
    }
    current.retrying = false;
    if (!unsettled && !isError) current.rereads = 0;
    if (
      (dataUpdatedAt === 0 && errorUpdatedAt === 0) ||
      !enabled ||
      (!unsettled && !isError) ||
      isFinalGitHubProxyError(error) ||
      current.rereads >= MAX_REREADS
    ) {
      return;
    }
    const wait = Math.min(FIRST_WAIT_MS * 2 ** current.rereads, MAX_WAIT_MS);
    const timer = window.setTimeout(() => {
      current.rereads += 1;
      current.retrying = true;
      void refetch({ cancelRefetch: false });
    }, wait);
    return () => window.clearTimeout(timer);
  }, [identity, enabled, fetchStatus, error, isError, unsettled, dataUpdatedAt, errorUpdatedAt, refetch]);
}
