import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useCallback, useMemo } from "react";

import { ApiError, apiFetch } from "../../../api/client";
import {
  decodeOutlineResponse,
  failedOutlineRead,
  invalidateOutline,
  type OutlineHost,
  type OutlinePageReason,
  type OutlinePageRequest,
  type OutlineReadFailure,
  type OutlineReadResult,
  type OutlineReadState,
  type OutlineSource,
  openOutline,
  receiveOutlinePage,
  requestOutlinePage,
} from "./outline-source";

export interface CanonicalOutlineOptions {
  readonly cursor?: string;
  readonly depth?: number;
  readonly node?: string;
  readonly enabled?: boolean;
}

export interface CanonicalOutline {
  readonly state: OutlineReadState | undefined;
  readonly source: OutlineSource | undefined;
  readonly failure: OutlineReadFailure | undefined;
  readonly fetching: boolean;
  readonly requestPage: (reason?: OutlinePageReason, focusedNodeId?: string) => void;
  readonly rememberFocus: (nodeId: string) => void;
  readonly retry: () => void;
  readonly invalidate: () => Promise<void>;
}

/** The issue prefix reaches every view and request scope without naming cached page cursors. */
export function canonicalOutlineKey(
  issueKey: string,
  view?: OutlineHost,
  options: CanonicalOutlineOptions = {}
) {
  const prefix = ["issue", issueKey, "tree"] as const;
  return view === undefined
    ? prefix
    : ([
        ...prefix,
        view,
        {
          cursor: options.cursor ?? null,
          depth: options.depth ?? null,
          node: options.node ?? null,
        },
      ] as const);
}

export function canonicalOutlinePath(
  request: OutlinePageRequest,
  options: CanonicalOutlineOptions = {}
): string {
  const query = new URLSearchParams({ view: request.view, frame: "1" });
  if (request.cursor !== null) query.set("cursor", request.cursor);
  if (request.commentsBefore !== null) query.set("comments_before", request.commentsBefore);
  if (options.depth !== undefined) query.set("depth", String(options.depth));
  if (options.node !== undefined) query.set("node", options.node);
  return `/api/v2/issues/${encodeURIComponent(request.issue)}/tree?${query}`;
}

function firstRead(
  issueKey: string,
  view: OutlineHost,
  options: CanonicalOutlineOptions
): OutlineReadState | undefined {
  const state = openOutline(issueKey, view);
  if (
    state === undefined ||
    state.request === undefined ||
    (options.node === undefined && options.cursor === undefined)
  ) {
    return state;
  }
  return {
    ...state,
    focusedNodeId: options.node,
    seekingNodeId: options.node,
    request:
      options.cursor === undefined ? state.request : { ...state.request, cursor: options.cursor },
  };
}

/** One query owns the complete held walk. Refetch starts a new generation and restores its
 * extent before replacing drawn rows; only a reader action or a named node reads beyond it.
 * A refused or unchecked scoped response is a failure, never a legacy-tree request. */
export function useCanonicalOutline(
  issueKey: string,
  view: OutlineHost,
  options: CanonicalOutlineOptions = {}
): CanonicalOutline {
  const client = useQueryClient();
  const { cursor, depth, enabled = true, node } = options;
  const scope = useMemo(() => ({ cursor, depth, node }), [cursor, depth, node]);
  const queryKey = useMemo(
    () => canonicalOutlineKey(issueKey, view, scope),
    [issueKey, scope, view]
  );
  const initial = useMemo(() => firstRead(issueKey, view, scope), [issueKey, scope, view]);
  const requestPage = useCallback(
    (reason: OutlinePageReason = "press", focusedNodeId?: string) => {
      const status = client.getQueryState(queryKey)?.fetchStatus;
      if (status === "fetching" || status === "paused") return;
      const held = client.getQueryData<OutlineReadState>(queryKey);
      if (held === undefined) return;
      const next = requestOutlinePage(held, reason, focusedNodeId);
      if (next.request === undefined || (next === held && reason !== "retry")) return;
      client.setQueryData(queryKey, { ...next, failure: held.failure });
      void client.refetchQueries({ exact: true, queryKey, type: "active" });
    },
    [client, queryKey]
  );
  const retry = useCallback(() => requestPage("retry"), [requestPage]);
  const rememberFocus = useCallback(
    (nodeId: string) =>
      client.setQueryData<OutlineReadState>(queryKey, (held) =>
        held === undefined || held.focusedNodeId === nodeId
          ? held
          : { ...held, focusedNodeId: nodeId }
      ),
    [client, queryKey]
  );
  const query = useQuery({
    enabled: enabled && initial !== undefined,
    queryKey,
    queryFn: async ({ signal }): Promise<OutlineReadState> => {
      const held = client.getQueryData<OutlineReadState>(queryKey);
      const invalidated = client.getQueryState(queryKey)?.isInvalidated === true;
      let state =
        held === undefined
          ? initial
          : invalidated || held.request === undefined
            ? invalidateOutline(held)
            : held;
      if (state === undefined) throw new Error("This view has no outline read.");
      // receiveOutlinePage schedules only restoration or an explicit unloaded-node seek.
      while (state.request !== undefined) {
        const request = state.request;
        const context = {
          issue: issueKey,
          view: request.view,
          retry,
          failure: (state.failure?.failure ?? 0) + 1,
        };
        let result: OutlineReadResult;
        try {
          const body = await apiFetch(canonicalOutlinePath(request, scope), signal);
          result = decodeOutlineResponse(body, context);
        } catch (error) {
          if (signal.aborted) throw error;
          result = failedOutlineRead(
            context,
            error,
            error instanceof ApiError ? error.status : undefined
          );
        }
        state = receiveOutlinePage(state, request, result);
        // An invalid cursor may schedule a restart, but its failure still requires Retry.
        if (result.kind === "failed") break;
      }
      const focusedNodeId = client.getQueryData<OutlineReadState>(queryKey)?.focusedNodeId;
      return focusedNodeId === undefined || focusedNodeId === state.focusedNodeId
        ? state
        : { ...state, focusedNodeId };
    },
    retry: false,
    staleTime: Infinity,
    structuralSharing: false,
  });
  const state = query.data;
  const failure = state?.failure;
  const invalidate = useCallback(
    () => client.invalidateQueries({ queryKey: canonicalOutlineKey(issueKey) }),
    [client, issueKey]
  );
  return {
    state,
    source: state?.source,
    failure: failure === undefined ? undefined : { ...failure, retrying: query.isFetching },
    fetching: query.isFetching,
    requestPage,
    rememberFocus,
    retry,
    invalidate,
  };
}
