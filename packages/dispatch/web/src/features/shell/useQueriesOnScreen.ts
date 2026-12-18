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
 *  the cleanup that stops that element's watch, which React 19 calls when the element detaches.
 *  One component may put it on several elements at once. */
export type OnScreenRef = (element: Element | null) => (() => void) | undefined;

/** Whether any element in `near` stood near the screen at its last report. */
function anyNear(near: ReadonlyMap<Element, boolean>): boolean {
  for (const isNear of near.values()) {
    if (isNear) return true;
  }
  return false;
}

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
 * Whether the elements the returned ref is on stand on screen or within `NEAR_MARGIN` of it, which
 * the component reports for each query of `queryKeys` it holds (`queryScreenState`) while it is
 * mounted, and no longer once it unmounts. The ref may be on several elements at once, each a part
 * of the component that draws its queries, such as a settled ask's record and the thread under it:
 * the component stands near while any part the browser has reported stands near, so a part that
 * stands off never hides one that stands near. It counts as near until the browser first reports
 * where a part stands, and always where the browser has no `IntersectionObserver`, so a host that
 * acts on it does what it did with no watch at all until the browser says otherwise. A component
 * mounted while the page is hidden counts as off instead: the browser lays out no hidden page and
 * reports nothing until it is shown, and the refresh the shown page owes would otherwise read every
 * component the page drew while hidden before the first report. A part the ref moves to or adds
 * keeps the last answer until its own first report. A part that detaches stops its own watch alone
 * and takes its last report with it: the component then stands where the reported parts left
 * stand, or keeps the last answer when no reported part is left.
 */
export function useQueriesOnScreen(
  queryKeys: readonly QueryKey[]
): readonly [onScreen: boolean, ref: OnScreenRef] {
  const queryClient = useQueryClient();
  const [onScreen, setOnScreen] = useState(
    () => typeof IntersectionObserver === "undefined" || document.visibilityState !== "hidden"
  );
  // Where each part the ref is on stood at its last report; a part enters at its first report.
  const [near] = useState(() => new Map<Element, boolean>());
  const ref = useCallback(
    (element: Element | null) => {
      if (element === null || typeof IntersectionObserver === "undefined") return undefined;
      const unwatch = watch(element, (isNear) => {
        near.set(element, isNear);
        setOnScreen(anyNear(near));
      });
      return () => {
        unwatch();
        if (near.delete(element) && near.size > 0) setOnScreen(anyNear(near));
      };
    },
    [near]
  );
  const keysHash = hashKey(queryKeys);
  // biome-ignore lint/correctness/useExhaustiveDependencies: `keysHash` stands in for `queryKeys`, which a caller may build anew on every render
  useEffect(() => report(queryClient, queryKeys, onScreen), [keysHash, onScreen, queryClient]);
  return [onScreen, ref];
}
