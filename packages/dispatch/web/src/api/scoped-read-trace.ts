import type { QueryClient } from "@tanstack/react-query";

import { owesRefresh } from "./query-refresh";

declare global {
  interface Window {
    __i7396ScopedTraceEnabled?: boolean;
    __i7396ScopedTrace?: unknown[];
    __i7396ScopedRecord?: (kind: string, detail: unknown) => void;
  }
}

export function installScopedReadTrace(client: QueryClient): void {
  if (window.__i7396ScopedTraceEnabled !== true) return;
  const records: unknown[] = [];
  window.__i7396ScopedTrace = records;
  let order = 0;
  const record = (kind: string, detail: unknown) => {
    const entry = { order: ++order, at: Date.now(), perf: performance.now(), kind, detail };
    records.push(entry);
    console.info(`[i7396-scoped] ${JSON.stringify(entry)}`);
  };
  window.__i7396ScopedRecord = record;
  client.getQueryCache().subscribe((event) => {
    const query = event.query;
    if (!["asks", "decisions", "artifact", "whoami"].includes(String(query.queryKey[0])) &&
        !(event.type === "updated" && ["fetch", "invalidate"].includes(event.action.type))) return;
    record("query-cache", {
      type: event.type,
      action: event.type === "updated" ? event.action.type : undefined,
      queryKey: query.queryKey,
      queryHash: query.queryHash,
      owed: owesRefresh(client, query),
      observers: query.observers.map((observer) => ({
        enabled: typeof observer.options.enabled === "function" ? observer.options.enabled(query) : observer.options.enabled,
        staleTime: observer.options.staleTime === Infinity ? "Infinity" : observer.options.staleTime,
      })),
      state: {
        dataUpdatedAt: query.state.dataUpdatedAt,
        status: query.state.status,
        fetchStatus: query.state.fetchStatus,
        isInvalidated: query.state.isInvalidated,
        fetchFailureCount: query.state.fetchFailureCount,
        error: query.state.error === null ? null : String(query.state.error),
      },
      stack: event.type === "updated" && ["fetch", "invalidate"].includes(event.action.type) ? new Error().stack : undefined,
    });
  });
}
