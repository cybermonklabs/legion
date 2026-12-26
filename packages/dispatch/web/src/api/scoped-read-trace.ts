import type { QueryClient } from "@tanstack/react-query";

import { liveSocketFor } from "./live-socket";
import { owesRefresh } from "./query-refresh";

export interface ScopedHandlerWitness {
  readonly order: number;
  readonly at: number;
  readonly perf: number;
  readonly kind: "start" | "event";
  readonly id?: string;
  readonly event?: unknown;
  readonly since?: string;
  readonly replayComplete?: boolean;
  readonly cursor: string | null;
}

export interface ScopedQueryTransition {
  readonly order: number;
  readonly at: number;
  readonly perf: number;
  readonly queryKey: readonly unknown[];
  readonly action: string;
  readonly fetchStatus: string;
  readonly status: string;
}

declare global {
  interface Window {
    __i7396ScopedTraceEnabled?: boolean;
    __i7396ScopedTrace?: unknown[];
    __i7396ScopedRecord?: (kind: string, detail: unknown) => void;
    __i7396ScopedPhasesEnabled?: boolean;
    __i7396ScopedHandled?: ScopedHandlerWitness[];
    __i7396ScopedQueryTransitions?: ScopedQueryTransition[];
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
    return entry;
  };
  window.__i7396ScopedRecord = record;
  if (window.__i7396ScopedPhasesEnabled === true) {
    const handled: ScopedHandlerWitness[] = [];
    window.__i7396ScopedHandled = handled;
    window.__i7396ScopedQueryTransitions = [];
    const socket = liveSocketFor(client);
    const subscribeEvents = socket.subscribeEvents;
    socket.subscribeEvents = (handlers) =>
      subscribeEvents.call(socket, {
        ...handlers,
        onStart(since, afterGap, replayComplete) {
          handlers.onStart(since, afterGap, replayComplete);
          const detail = {
            kind: "start" as const,
            since,
            replayComplete,
            cursor: handlers.since(),
          };
          const entry = record("event-handler-processed", detail);
          handled.push({ ...detail, order: entry.order, at: entry.at, perf: entry.perf });
        },
        onEvent(id, event) {
          handlers.onEvent(id, event);
          const detail = { kind: "event" as const, id, event, cursor: handlers.since() };
          const entry = record("event-handler-processed", detail);
          handled.push({ ...detail, order: entry.order, at: entry.at, perf: entry.perf });
        },
      });
  }
  client.getQueryCache().subscribe((event) => {
    const query = event.query;
    if (
      !["asks", "decisions", "artifact", "whoami"].includes(String(query.queryKey[0])) &&
      !(event.type === "updated" && ["fetch", "invalidate"].includes(event.action.type))
    )
      return;
    const entry = record("query-cache", {
      type: event.type,
      action: event.type === "updated" ? event.action.type : undefined,
      queryKey: query.queryKey,
      queryHash: query.queryHash,
      owed: owesRefresh(client, query),
      observers: query.observers.map((observer) => ({
        enabled:
          typeof observer.options.enabled === "function"
            ? observer.options.enabled(query)
            : observer.options.enabled,
        staleTime:
          observer.options.staleTime === Infinity ? "Infinity" : observer.options.staleTime,
      })),
      state: {
        dataUpdatedAt: query.state.dataUpdatedAt,
        status: query.state.status,
        fetchStatus: query.state.fetchStatus,
        isInvalidated: query.state.isInvalidated,
        fetchFailureCount: query.state.fetchFailureCount,
        error: query.state.error === null ? null : String(query.state.error),
      },
      stack:
        event.type === "updated" && ["fetch", "invalidate"].includes(event.action.type)
          ? new Error().stack
          : undefined,
    });
    if (event.type === "updated") {
      window.__i7396ScopedQueryTransitions?.push({
        order: entry.order,
        at: entry.at,
        perf: entry.perf,
        queryKey: query.queryKey,
        action: event.action.type,
        fetchStatus: query.state.fetchStatus,
        status: query.state.status,
      });
    }
  });
}
