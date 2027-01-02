interface FreshnessState {
  activeInboxFetches: Set<number>;
  latestInboxFetch: number;
  pending: Map<string, number>;
  pendingIssues: Map<string, number>;
}

const stateByQueryClient = new WeakMap<object, FreshnessState>();

function stateFor(queryClient: object): FreshnessState {
  let state = stateByQueryClient.get(queryClient);
  if (state === undefined) {
    state = {
      activeInboxFetches: new Set(),
      latestInboxFetch: 0,
      pending: new Map(),
      pendingIssues: new Map(),
    };
    stateByQueryClient.set(queryClient, state);
  }
  return state;
}

function discardEmptyState(queryClient: object, state: FreshnessState): void {
  if (
    state.activeInboxFetches.size === 0 &&
    state.pending.size === 0 &&
    state.pendingIssues.size === 0
  ) {
    stateByQueryClient.delete(queryClient);
  }
}

export function beginInboxFetch(queryClient: object): number {
  const state = stateFor(queryClient);
  state.latestInboxFetch += 1;
  state.activeInboxFetches.add(state.latestInboxFetch);
  return state.latestInboxFetch;
}

export function finishInboxFetch(
  queryClient: object,
  fetch: number,
  asks: readonly { readonly id: string }[] | undefined
): void {
  const state = stateFor(queryClient);
  state.activeInboxFetches.delete(fetch);
  const listed = asks === undefined ? undefined : new Set(asks.map((ask) => ask.id));
  for (const [askID, markedDuring] of state.pending) {
    if (markedDuring <= fetch && (markedDuring < fetch || !listed?.has(askID))) {
      state.pending.delete(askID);
    }
  }
  if (asks !== undefined) {
    for (const [issueKey, markedDuring] of state.pendingIssues) {
      if (markedDuring < fetch) {
        state.pendingIssues.delete(issueKey);
      }
    }
  }
  discardEmptyState(queryClient, state);
}

export function markPendingAskThreadInvalidation(queryClient: object, askID: string): void {
  const state = stateFor(queryClient);
  state.pending.set(askID, state.latestInboxFetch);
}

export function markPendingAskThreadsOnIssue(queryClient: object, issueKey: string): void {
  const state = stateFor(queryClient);
  state.pendingIssues.set(issueKey, state.latestInboxFetch);
}

export function hasPendingAskThreadInvalidation(
  queryClient: object,
  ask: { readonly id: string; readonly issue_key: string | null }
): boolean {
  const state = stateByQueryClient.get(queryClient);
  if (state === undefined) return false;
  return (
    state.pending.has(ask.id) || (ask.issue_key !== null && state.pendingIssues.has(ask.issue_key))
  );
}

export function clearPendingAskThreadInvalidation(queryClient: object, askID: string): void {
  const state = stateByQueryClient.get(queryClient);
  if (state === undefined) return;
  state.pending.delete(askID);
  discardEmptyState(queryClient, state);
}
