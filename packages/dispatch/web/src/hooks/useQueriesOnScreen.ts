import { hashKey, type QueryClient, type QueryKey, useQueryClient } from "@tanstack/react-query";
import { useCallback, useEffect, useState } from "react";

const NEAR_MARGIN = "400px 0px";

type NearListener = (near: boolean) => void;

let shared:
  | {
      readonly listeners: Map<Element, NearListener>;
      readonly observer: IntersectionObserver;
    }
  | undefined;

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

export type OnScreenRef = (element: Element | null) => (() => void) | undefined;

function anyNear(near: ReadonlyMap<Element, boolean>): boolean {
  for (const isNear of near.values()) {
    if (isNear) return true;
  }
  return false;
}

export type QueryScreenState = "on" | "off";

interface ScreenReports {
  reporters: number;
  on: number;
}

const reportsByClient = new WeakMap<QueryClient, Map<string, ScreenReports>>();

export function queryScreenState(
  queryClient: QueryClient,
  queryHash: string
): QueryScreenState | undefined {
  const reports = reportsByClient.get(queryClient)?.get(queryHash);
  if (reports === undefined) return undefined;
  return reports.on > 0 ? "on" : "off";
}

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

export function useNearScreen(): readonly [near: boolean, ref: OnScreenRef] {
  const [near, setNear] = useState(() => typeof IntersectionObserver === "undefined");
  const ref = useCallback(
    (element: Element | null) =>
      element === null || typeof IntersectionObserver === "undefined"
        ? undefined
        : watch(element, setNear),
    []
  );
  return [near, ref];
}

export function useQueriesOnScreen(
  queryKeys: readonly QueryKey[]
): readonly [onScreen: boolean, ref: OnScreenRef] {
  const queryClient = useQueryClient();
  const [onScreen, setOnScreen] = useState(
    () => typeof IntersectionObserver === "undefined" || document.visibilityState !== "hidden"
  );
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
  const [reported, setReported] = useState({ keysHash, queryKeys });
  if (reported.keysHash !== keysHash) setReported({ keysHash, queryKeys });
  useEffect(
    () => report(queryClient, reported.queryKeys, onScreen),
    [onScreen, queryClient, reported.queryKeys]
  );
  return [onScreen, ref];
}
