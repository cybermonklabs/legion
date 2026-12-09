import { hashKey, type QueryClient, type QueryKey, useQueryClient } from "@tanstack/react-query";
import { useCallback, useEffect, useState } from "react";

/** How far past the window, above it and below it, an element still counts as near the screen:
 *  about one answered ask card's height, so a card scrolled towards has its read out before it
 *  shows. The margin widens the window alone: inside an inner scroller, such as the Inbox's
 *  reading pane, an element counts once it shows in that scroller. */
const NEAR_MARGIN = "400px 0px";

type NearListener = (near: boolean) => void;

/** The one IntersectionObserver every `useQueriesOnScreen` on the page shares, and who listens for
 *  each element it watches. It is dropped once it watches nothing, so the next watch builds a new
 *  one, and one built from another `IntersectionObserver` than the current one (a unit test
 *  installs its own) is not reused. */
let shared:
  | {
      readonly listeners: Map<Element, NearListener>;
      readonly observer: IntersectionObserver;
    }
  | undefined;

/** Hands `listener` whether `element` is near the screen at each report of the shared observer,
 *  the first of which comes once the browser has laid the element out, and returns the call that
 *  stops it. An element takes one watch at a time. */
function watch(element: Element, listener: NearListener): () => void {
  if (!(shared?.observer instanceof IntersectionObserver)) {
    const listeners = new Map<Element, NearListener>();
    const observer = new IntersectionObserver(
      (entries) => {
        for (const entry of entries) listeners.get(entry.target)?.(entry.isIntersecting);
      },
      { rootMargin: NEAR_MARGIN }
    );
    shared = { listeners, observer };
  }
  const { listeners, observer } = shared;
  listeners.set(element, listener);
  observer.observe(element);
  return () => {
    observer.unobserve(element);
    listeners.delete(element);
    if (listeners.size === 0) {
      observer.disconnect();
      if (shared?.observer === observer) shared = undefined;
    }
  };
}

/** The callback ref `useQueriesOnScreen` returns: it watches the element it is given and returns
 *  the cleanup that stops the watch, which React 19 calls when the element detaches. */
export type OnScreenRef = (element: Element | null) => (() => void) | undefined;

/** Where the components that hold a query stand (`queryScreenState`). */
export type QueryScreenState = "on" | "off";

/** The reports on one query: how many mounted components report it, and how many of those stand
 *  on screen or near it. */
interface ScreenReports {
  reporters: number;
  on: number;
}

/** Per QueryClient, keyed by query hash, as the refresh scheduler keys its state
 *  (`api/query-refresh.ts`), so each client, a test's among them, holds reports of its own. A hash
 *  leaves once no mounted component reports it. */
const reportsByClient = new WeakMap<QueryClient, Map<string, ScreenReports>>();

/**
 * Where the components that hold the query `queryHash` names stand, as they report it through
 * `useQueriesOnScreen`: `"on"` while any mounted one stands on screen or near it, `"off"` while
 * every mounted one stands farther off, and `undefined` while none is mounted, which says nothing
 * of where the query is drawn. `refreshQueries` (`api/query-refresh.ts`) reads the `"on"` queries
 * first.
 */
export function queryScreenState(
  queryClient: QueryClient,
  queryHash: string
): QueryScreenState | undefined {
  const reports = reportsByClient.get(queryClient)?.get(queryHash);
  if (reports === undefined) return undefined;
  return reports.on > 0 ? "on" : "off";
}

/** Reports each of `queryKeys` for one component, as on screen or off, and returns the call that
 *  takes that report back. A key is hashed as the client hashes it (`hashKey`: the app sets no
 *  `queryKeyHashFn`). */
function report(
  queryClient: QueryClient,
  queryKeys: readonly QueryKey[],
  onScreen: boolean
): () => void {
  const reports = reportsByClient.get(queryClient) ?? new Map<string, ScreenReports>();
  reportsByClient.set(queryClient, reports);
  const hashes = queryKeys.map((queryKey) => hashKey(queryKey));
  const on = onScreen ? 1 : 0;
  for (const hash of hashes) {
    const held = reports.get(hash) ?? { on: 0, reporters: 0 };
    held.reporters += 1;
    held.on += on;
    reports.set(hash, held);
  }
  return () => {
    for (const hash of hashes) {
      const held = reports.get(hash);
      if (held === undefined) continue;
      held.reporters -= 1;
      held.on -= on;
      if (held.reporters === 0) reports.delete(hash);
    }
  };
}

/**
 * Whether the element the returned ref is on stands on screen or within `NEAR_MARGIN` of it, which
 * the component reports for each query of `queryKeys` it holds (`queryScreenState`) while it is
 * mounted, and no longer once it unmounts. It counts as near until the browser first reports
 * where it stands, and always where the browser has no `IntersectionObserver`, so a host that acts
 * on it does what it did with no watch at all until the browser says otherwise. An element the ref
 * moves to keeps the last answer until its own first report.
 */
export function useQueriesOnScreen(
  queryKeys: readonly QueryKey[]
): readonly [onScreen: boolean, ref: OnScreenRef] {
  const queryClient = useQueryClient();
  const [onScreen, setOnScreen] = useState(true);
  const ref = useCallback(
    (element: Element | null) =>
      element === null || typeof IntersectionObserver === "undefined"
        ? undefined
        : watch(element, setOnScreen),
    []
  );
  const keysHash = hashKey(queryKeys);
  useEffect(() => report(queryClient, queryKeys, onScreen), [keysHash, onScreen, queryClient]);
  return [onScreen, ref];
}
