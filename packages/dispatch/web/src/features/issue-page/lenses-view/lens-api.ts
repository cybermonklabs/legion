import type { LensInvocationInput, LensInvoked, LensKindRead, NodeLenses } from "@legion/contracts";
import { DISPATCH_WEB_BUILD_HEADER } from "@legion/contracts/dispatch-api-limits";
import { queryOptions } from "@tanstack/react-query";

import { runningBuild } from "../../../api/build";
import {
  ApiError,
  api,
  type FetchImplementation,
  type WriteBounds,
  type WriteRequest,
} from "../../../api/client";

// Task 23 uses these same Go structs for v1 and v2. Keep their generated wire types, including
// nullable lists and optional display trees, rather than creating a second definition here.
export type {
  LensChain,
  LensFinding,
  LensFindingRead,
  LensInvocationInput,
  LensInvoked,
  LensKindRead,
  LensKindSourceRead,
  LensRead,
  LensReadKind,
  NodeLenses,
  ReasoningAuthor,
  RiskRead,
} from "@legion/contracts";

/** The sole new envelope in Task 23; an unbounded read returns the whole catalogue. */
export interface LensKindsRead {
  readonly items: LensKindRead[] | null;
  readonly total: number;
  readonly limit: number;
  readonly offset: number;
}

export interface LensApi {
  listLensKinds(signal?: AbortSignal): Promise<LensKindsRead>;
  getNodeLenses(address: string, signal?: AbortSignal): Promise<NodeLenses>;
  getLensChain(lensAddress: string, signal?: AbortSignal): Promise<NodeLenses>;
  invokeLens(
    issueKey: string,
    input: LensInvocationInput,
    bounds: WriteBounds
  ): Promise<LensInvoked>;
}

export interface LensTransport {
  read<T>(path: string, signal?: AbortSignal): Promise<T>;
  write<T>(request: WriteRequest<T>, bounds: WriteBounds): Promise<T>;
}

export function createLensTransport(
  fetchImpl: FetchImplementation = (...args) => fetch(...args)
): LensTransport {
  return {
    async read<T>(path: string, signal?: AbortSignal): Promise<T> {
      const build = runningBuild();
      const headers = new Headers({ "Dispatch-Trees": "1" });
      if (build !== "") headers.set(DISPATCH_WEB_BUILD_HEADER, build);
      const response = await fetchImpl(path, {
        credentials: "same-origin",
        headers,
        method: "GET",
        signal,
      });
      if (!response.ok) {
        const payload: { code?: string; error?: string } = await response.json();
        throw new ApiError(response.status, payload);
      }
      return response.json() as Promise<T>;
    },
    // The write store supplies the key, login, deadline and saved request to the shared sender.
    write: (request, bounds) => api.send(request, bounds),
  };
}

export const defaultLensTransport = createLensTransport();

export function lensInvocationRequest(
  issueKey: string,
  input: LensInvocationInput
): WriteRequest<LensInvoked> {
  return {
    body: input,
    method: "POST",
    path: `/api/v2/issues/${encodeURIComponent(issueKey)}/lenses`,
  };
}

export function createLensApi(transport: LensTransport = defaultLensTransport): LensApi {
  return {
    listLensKinds: (signal) => transport.read("/api/v2/lens-kinds", signal),
    getNodeLenses: (address, signal) => {
      const query = new URLSearchParams({ on: address });
      return transport.read(`/api/v2/lenses?${query}`, signal);
    },
    getLensChain: (lensAddress, signal) => {
      // Task 23 requires exactly one selector: never send `on` alongside `chain`.
      const query = new URLSearchParams({ chain: lensAddress });
      return transport.read(`/api/v2/lenses?${query}`, signal);
    },
    invokeLens: (issueKey, input, bounds) =>
      transport.write(lensInvocationRequest(issueKey, input), bounds),
  };
}

export const defaultLensApi = createLensApi();

export const lensQueryKeys = {
  kinds: () => ["lens-kinds"] as const,
  on: (address: string) => ["lenses", "on", address] as const,
  chain: (lensAddress: string) => ["lenses", "chain", lensAddress] as const,
};

/** Enabled by the menu's open state, never by the page's first paint. */
export const lensKindsQuery = (lensApi: LensApi = defaultLensApi) =>
  queryOptions({
    queryKey: lensQueryKeys.kinds(),
    queryFn: ({ signal }) => lensApi.listLensKinds(signal),
    gcTime: Infinity,
    staleTime: Infinity,
    refetchOnMount: false,
    refetchOnReconnect: false,
    refetchOnWindowFocus: false,
    retry: false,
  });

/** The host decides when its node needs this domain read. LensList itself sends no node read. */
export const nodeLensesQuery = (address: string, lensApi: LensApi = defaultLensApi) =>
  queryOptions({
    queryKey: lensQueryKeys.on(address),
    queryFn: ({ signal }) => lensApi.getNodeLenses(address, signal),
    retry: false,
  });

/** One whole-chain read per load, requested only when the reader opens that chain. */
export const lensChainQuery = (lensAddress: string, lensApi: LensApi = defaultLensApi) =>
  queryOptions({
    queryKey: lensQueryKeys.chain(lensAddress),
    queryFn: ({ signal }) => lensApi.getLensChain(lensAddress, signal),
    gcTime: Infinity,
    staleTime: Infinity,
    refetchOnMount: false,
    refetchOnReconnect: false,
    refetchOnWindowFocus: false,
    retry: false,
  });
