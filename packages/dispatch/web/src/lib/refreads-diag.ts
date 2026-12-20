// Diagnostic only, never for merge: records how the page routes each read of an ask - inside the
// page's read of several records or alone - so a c-page harness run can print, beside its request
// log, which observer's options each ask query held at each moment and what each refresh did.
import type { QueryClient } from "@tanstack/react-query";
import { createContext } from "react";

type Entry = { readonly t: number; readonly kind: string } & Record<string, unknown>;

const LIMIT = 4000;
const entries: Entry[] = [];
const links = new WeakMap<object, object>();
const gathered = new WeakSet<object>();
const hosts = new WeakMap<object, string>();
const observerIds = new WeakMap<object, number>();
let nextObserver = 1;

/** Where an ask's card is drawn, for the thread read it makes (`useAskThreadRead`). */
export const DiagAskHost = createContext<string | undefined>(undefined);

export function diagNote(kind: string, fields: Record<string, unknown> = {}): void {
  entries.push({ kind, t: Math.round(performance.now() * 100) / 100, ...fields });
  if (entries.length > LIMIT) entries.splice(0, entries.length - LIMIT);
}

/** `wrapper` runs `inner`: what is known of `inner` is known of `wrapper`. */
export function diagLink(wrapper: unknown, inner: unknown): void {
  if (typeof wrapper === "function" && typeof inner === "function") links.set(wrapper, inner);
}

export function diagGathered(fn: unknown): void {
  if (typeof fn === "function") gathered.add(fn);
}

export function diagHost(fn: unknown, host: string): void {
  if (typeof fn === "function") hosts.set(fn, host);
}

/** Whether `fn` sends its read through the page's reads, and the host that made it. */
export function describeFn(fn: unknown): { gathered: boolean; host: string | undefined } {
  let gatheredFn = false;
  let host: string | undefined;
  let current: unknown = fn;
  for (let depth = 0; typeof current === "function" && depth < 8; depth += 1) {
    if (gathered.has(current)) gatheredFn = true;
    host ??= hosts.get(current);
    current = links.get(current);
  }
  return { gathered: gatheredFn, host };
}

function observerId(observer: object): number {
  let id = observerIds.get(observer);
  if (id === undefined) {
    id = nextObserver;
    nextObserver += 1;
    observerIds.set(observer, id);
  }
  return id;
}

interface ObserverLike {
  readonly options: { readonly queryFn?: unknown; readonly enabled?: unknown };
}

/** The ask query's observers, each by id with its options' route, host and `enabled`. */
export function diagObservers(observers: readonly object[]): unknown[] {
  return observers.map((observer) => {
    const { options } = observer as ObserverLike;
    const described = describeFn(options.queryFn);
    return [observerId(observer), described.gathered ? "G" : "own", described.host ?? "-", options.enabled === false ? "off" : "on"];
  });
}

/** Notes each change of the options an ask query holds (the last observer's to write them, which
 *  a refresh's fetch runs), each observer's coming and going, and each fetch the query starts. */
export function diagWatchAskQueries(client: QueryClient): void {
  const held = new Map<string, string>();
  client.getQueryCache().subscribe((event) => {
    const query = event.query;
    if (query.queryKey[0] !== "ask" && query.queryKey[0] !== "ask-thread") return;
    const described = describeFn(query.options.queryFn);
    const state = `${described.gathered ? "G" : "own"} ${described.host ?? "-"}`;
    if (event.type === "observerOptionsUpdated" || event.type === "observerAdded") {
      const writer = observerId(event.observer);
      const before = held.get(query.queryHash);
      if (before !== `${state} ${writer}`) {
        held.set(query.queryHash, `${state} ${writer}`);
        diagNote("options", {
          by: writer,
          event: event.type,
          gathered: described.gathered,
          hash: query.queryHash,
          host: described.host ?? null,
        });
      }
      return;
    }
    if (event.type === "observerRemoved") {
      diagNote("observer-removed", { hash: query.queryHash, observer: observerId(event.observer) });
      return;
    }
    if (event.type === "updated" && event.action.type === "fetch") {
      diagNote("fetch", {
        gathered: described.gathered,
        hash: query.queryHash,
        host: described.host ?? null,
        observers: diagObservers(query.observers),
      });
    }
  });
}

declare global {
  interface Window {
    __cpfRefReadsDiag?: { drain: () => Entry[] };
  }
}

if (typeof window !== "undefined") {
  window.__cpfRefReadsDiag = { drain: () => entries.splice(0) };
}
