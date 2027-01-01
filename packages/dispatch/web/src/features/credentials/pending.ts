import type { CredentialPendingResponse, CredentialPendingRow } from "@legion/contracts";
import {
  type Query,
  type QueryClient,
  queryOptions,
  type UseQueryResult,
  useQuery,
} from "@tanstack/react-query";
import { api } from "../../api/client";
import { backgroundRead, readingAs } from "../../api/read-purpose";

export const CREDENTIAL_POLL_INTERVAL_MS = 15_000;

function holdsList(query: Query<CredentialPendingResponse | null>): boolean {
  return query.state.data !== null;
}

export const credentialPendingQuery = () =>
  queryOptions({
    enabled: holdsList,
    queryKey: ["credential-pending"],
    queryFn: () => api.getCredentialPending(),
    refetchInterval: (query) => (holdsList(query) ? CREDENTIAL_POLL_INTERVAL_MS : false),
    refetchOnWindowFocus: "always",
  });

export function reaskHeldCredentialList(queryClient: QueryClient): void {
  const query = credentialPendingQuery();
  if (queryClient.getQueryData(query.queryKey) !== null) return;
  void readingAs(backgroundRead(), () => queryClient.prefetchQuery({ ...query, staleTime: 0 }));
}

export interface CredentialRequests {
  requests: readonly CredentialPendingRow[];
  status: "failed" | "listed" | "loading";
}

export function useCredentialRequests(): CredentialRequests {
  return credentialRequestsOf(useQuery(credentialPendingQuery()));
}

export function credentialRequestsOf(
  pending: Pick<
    UseQueryResult<CredentialPendingResponse | null>,
    "data" | "isLoadingError" | "isPending"
  >
): CredentialRequests {
  if (pending.isPending) return { requests: [], status: "loading" };
  if (pending.isLoadingError) return { requests: [], status: "failed" };
  return { requests: pending.data?.pending ?? [], status: "listed" };
}
