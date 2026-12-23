import {
  focusManager,
  hashKey,
  type Query,
  type QueryClient,
  type QueryKey,
} from "@tanstack/react-query";

import { queryScreenState } from "../features/shell/useQueriesOnScreen";
import { ApiError } from "./client";
import { heldAfterSearchTimeout } from "./query-client";

export function isLiveQuery(query: Pick<Query, "meta">): boolean {
  return query.meta?.live === true;
}

export function isGitHubQuery(query: Pick<Query, "meta">): boolean {
  return query.meta?.github === true;
}

export function answeredNotFound(query: Pick<Query, "state">): boolean {
  return query.state.error instanceof ApiError && query.state.error.status === 404;
}

export const MIN_REFETCH_INTERVAL_MS = 1_000;

export interface RefreshTarget {
  readonly queryKey: QueryKey;
  readonly exact?: boolean;
  readonly when?: RefreshCheck;
}

export type RefreshCheck = (data: unknown, query: Query, client?: QueryClient) => boolean;

interface DeferredCheck {
  readonly requestedAt: number;
  readonly when: readonly RefreshCheck[];
}

interface SchedulerState {
  readonly started: Map<string, number>;
  readonly owed: Map<string, number>;
  readonly timers: Map<string, number>;
  readonly deferred: Map<string, DeferredCheck>;
  readonly owners: Map<string, Set<() => void>>;
  unhold: (() => void) | undefined;
}

const schedulers = new WeakMap<QueryClient, SchedulerState>();

export function owesRefresh(queryClient: QueryClient, query: Pick<Query, "queryHash">): boolean {
  const state = schedulers.get(queryClient);
  return (
    state !== undefined && (state.owed.has(query.queryHash) || state.deferred.has(query.queryHash))
  );
}

export function owedRefreshes(queryClient: QueryClient): number {
  return schedulers.get(queryClient)?.owed.size ?? 0;
}

function schedulerFor(queryClient: QueryClient): SchedulerState {
  const existing = schedulers.get(queryClient);
  if (existing !== undefined) {
    return existing;
  }
  const state: SchedulerState = {
    deferred: new Map(),
    owed: new Map(),
    owners: new Map(),
    started: new Map(),
    timers: new Map(),
    unhold: undefined,
  };
  schedulers.set(queryClient, state);
  const cache = queryClient.getQueryCache();
  cache.subscribe((change) => {
    const query = change.query;
    const hash = query.queryHash;
    if (change.type === "removed") {
      window.clearTimeout(state.timers.get(hash));
      state.timers.delete(hash);
      state.started.delete(hash);
      forgive(state, hash);
      state.deferred.delete(hash);
      return;
    }
    if (change.type !== "updated") {
      return;
    }
    const action = change.action;
    if (action.type === "fetch") {
      if (action.meta?.fetchMore === undefined) {
        state.started.set(hash, Date.now());
      }
      return;
    }
    if (action.type === "error") {
      const check = state.deferred.get(hash);
      state.deferred.delete(hash);
      const data = query.state.data;
      if (data !== undefined && check?.when.some((when) => when(data, query)) === true) {
        owe(state, query, check.requestedAt);
      }
    }
    if (action.type === "success" && action.manual !== true) {
      const check = state.deferred.get(hash);
      if (check !== undefined) {
        state.deferred.delete(hash);
        const started = state.started.get(hash);
        const composedAfter = started !== undefined && started > check.requestedAt;
        if (!composedAfter && check.when.some((when) => when(query.state.data, query))) {
          owe(state, query, check.requestedAt);
        }
      }
    }
    if (query.state.fetchStatus === "idle" && state.owed.has(hash) && !state.timers.has(hash)) {
      driveAfter(state, queryClient, hash, 0);
    }
  });
  return state;
}

export function trackQueryFetches(queryClient: QueryClient): void {
  schedulerFor(queryClient);
}

export interface QueryOwner {
  readonly read: () => void;
  readonly stop: () => void;
}

export function ownQuery(
  queryClient: QueryClient,
  queryKey: QueryKey,
  onRefresh: () => void
): QueryOwner {
  const state = schedulerFor(queryClient);
  const hash = hashKey(queryKey);
  const owners = state.owners.get(hash) ?? new Set<() => void>();
  state.owners.set(hash, owners);
  const listener = () => onRefresh();
  owners.add(listener);
  return {
    read: () => {
      const requestedAt = Date.now();
      state.owed.set(hash, Math.max(state.owed.get(hash) ?? requestedAt, requestedAt));
      drive(state, queryClient, hash);
    },
    stop: () => {
      owners.delete(listener);
      if (owners.size === 0) {
        state.owners.delete(hash);
      }
    },
  };
}

function owe(state: SchedulerState, query: Query, requestedAt: number): void {
  query.invalidate();
  if (
    query.isStatic() ||
    heldAfterSearchTimeout(query) ||
    (!query.isActive() && query.state.fetchStatus === "idle")
  ) {
    return;
  }
  const hash = query.queryHash;
  state.owed.set(hash, Math.max(state.owed.get(hash) ?? requestedAt, requestedAt));
}

function drive(state: SchedulerState, queryClient: QueryClient, hash: string): void {
  const requestedAt = state.owed.get(hash);
  const query = queryClient.getQueryCache().get(hash);
  if (requestedAt === undefined || query === undefined) {
    return;
  }
  const started = state.started.get(hash);
  if (started !== undefined && started > requestedAt) {
    forgive(state, hash);
    return;
  }
  if (query.state.fetchStatus !== "idle" || state.timers.has(hash)) {
    return;
  }
  if (
    (!query.isActive() && !state.owners.has(hash)) ||
    query.isStatic() ||
    heldAfterSearchTimeout(query)
  ) {
    forgive(state, hash);
    query.invalidate();
    return;
  }
  if (!focusManager.isFocused()) {
    holdUntilShown(state, queryClient);
    return;
  }
  const wait =
    started === undefined
      ? 0
      : Math.min(
          MIN_REFETCH_INTERVAL_MS,
          Math.max(0, started + MIN_REFETCH_INTERVAL_MS - Date.now())
        );
  if (wait > 0) {
    driveAfter(state, queryClient, hash, wait);
    return;
  }
  forgive(state, hash);
  void query.fetch(undefined, { cancelRefetch: false }).catch(() => undefined);
}

function holdUntilShown(state: SchedulerState, queryClient: QueryClient): void {
  if (state.unhold !== undefined) {
    return;
  }
  state.unhold = focusManager.subscribe((focused) => {
    if (!focused) {
      return;
    }
    state.unhold?.();
    state.unhold = undefined;
    for (const hash of [...state.owed.keys()]) {
      drive(state, queryClient, hash);
    }
  });
}

function forgive(state: SchedulerState, hash: string): void {
  state.owed.delete(hash);
  if (state.owed.size === 0 && state.unhold !== undefined) {
    state.unhold();
    state.unhold = undefined;
  }
}

function driveAfter(
  state: SchedulerState,
  queryClient: QueryClient,
  hash: string,
  ms: number
): void {
  state.timers.set(
    hash,
    window.setTimeout(() => {
      state.timers.delete(hash);
      drive(state, queryClient, hash);
    }, ms)
  );
}

export function refreshQueries(queryClient: QueryClient, targets?: readonly RefreshTarget[]): void {
  const state = schedulerFor(queryClient);
  const cache = queryClient.getQueryCache();
  const requestedAt = Date.now();
  const reached = new Map<Query, true | RefreshCheck[]>();
  if (targets === undefined) {
    for (const query of cache.getAll()) {
      if (isGitHubQuery(query)) {
        continue;
      }
      reached.set(query, true);
    }
  } else {
    for (const target of targets) {
      const { when } = target;
      const check: RefreshCheck | undefined =
        when === undefined ? undefined : (data, query) => when(data, query, queryClient);
      for (const query of cache.findAll({ exact: target.exact, queryKey: target.queryKey })) {
        const current = reached.get(query);
        if (current === true) {
          continue;
        }
        reached.set(query, check === undefined ? true : [...(current ?? []), check]);
      }
    }
  }
  const accepted: Query[] = [];
  for (const [query, condition] of reached) {
    if (isLiveQuery(query)) {
      continue;
    }
    if (condition !== true) {
      if (query.state.fetchStatus !== "idle") {
        const pending = state.deferred.get(query.queryHash);
        state.deferred.set(query.queryHash, {
          requestedAt: Math.max(pending?.requestedAt ?? requestedAt, requestedAt),
          when: [...(pending?.when ?? []), ...condition],
        });
        continue;
      }
      if (!condition.some((when) => when(query.state.data, query))) {
        continue;
      }
    }
    accepted.push(query);
  }
  accepted.sort(
    (first, second) =>
      Number(queryScreenState(queryClient, second.queryHash) === "on") -
      Number(queryScreenState(queryClient, first.queryHash) === "on")
  );
  for (const query of accepted) {
    owe(state, query, requestedAt);
    drive(state, queryClient, query.queryHash);
    for (const listener of [...(state.owners.get(query.queryHash) ?? [])]) {
      listener();
    }
  }
}
