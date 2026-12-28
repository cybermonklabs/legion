import { useCallback, useEffect, useRef } from "react";

const DWELL_THRESHOLD = 0.75;
export const DWELL_MS = 1_000;

const OBSERVED_SHARES = Array.from({ length: 21 }, (_, step) => step / 20);

function readableHeight(entry: IntersectionObserverEntry): number {
  const root = entry.rootBounds?.height ?? window.innerHeight;
  for (let node = entry.target.parentElement; node !== null; node = node.parentElement) {
    if (node === document.body || node === document.documentElement) break;
    const overflow = window.getComputedStyle(node).overflowY;
    if (overflow === "visible" || overflow === "clip") continue;
    return node.clientHeight > 0 ? Math.min(root, node.clientHeight) : root;
  }
  return root;
}

function readable(entry: IntersectionObserverEntry): boolean {
  if (!entry.isIntersecting) return false;
  if (entry.intersectionRect.height >= DWELL_THRESHOLD * entry.boundingClientRect.height) {
    return true;
  }
  return entry.intersectionRect.height >= DWELL_THRESHOLD * readableHeight(entry);
}

export interface DwellOptions {
  readonly enabled: boolean;
  readonly resetKey: string;
  readonly shouldDwell?: (element: Element) => boolean;
  readonly onDwell: (element: Element) => unknown;
}

export type DwellRef = (element: Element | null) => (() => void) | undefined;

type EntryListener = (entry: IntersectionObserverEntry) => void;

let shared:
  | {
      readonly listeners: Map<Element, Set<EntryListener>>;
      readonly observer: IntersectionObserver;
    }
  | undefined;

function watch(element: Element, listener: EntryListener): () => void {
  if (shared === undefined || !(shared.observer instanceof IntersectionObserver)) {
    const listeners = new Map<Element, Set<EntryListener>>();
    const observer = new IntersectionObserver(
      (entries) => {
        for (const entry of entries) {
          for (const listen of [...(listeners.get(entry.target) ?? [])]) listen(entry);
        }
      },
      { threshold: OBSERVED_SHARES }
    );
    shared = { listeners, observer };
  }
  const { listeners, observer } = shared;
  const forElement = listeners.get(element) ?? new Set<EntryListener>();
  if (forElement.size > 0) observer.unobserve(element);
  forElement.add(listener);
  listeners.set(element, forElement);
  observer.observe(element);
  return () => {
    if (!forElement.delete(listener) || forElement.size > 0) return;
    listeners.delete(element);
    observer.unobserve(element);
    if (listeners.size > 0) return;
    observer.disconnect();
    if (shared?.observer === observer) shared = undefined;
  };
}

export function useDwell({ enabled, resetKey, shouldDwell, onDwell }: DwellOptions): DwellRef {
  const elements = useRef(new Set<Element>());
  const attach = useRef<
    | { readonly start: (element: Element) => void; readonly stop: (element: Element) => void }
    | undefined
  >(undefined);
  const latest = useRef({ onDwell, shouldDwell });
  latest.current = { onDwell, shouldDwell };

  // biome-ignore lint/correctness/useExhaustiveDependencies: resetKey is a trigger the effect does not read.
  useEffect(() => {
    if (!enabled) {
      return;
    }
    const visible = new Set<Element>();
    const timers = new Map<Element, number>();
    const stops = new Map<Element, () => void>();
    let active = true;
    const cancel = (target: Element) => {
      const timer = timers.get(target);
      if (timer === undefined) return;
      window.clearTimeout(timer);
      timers.delete(target);
    };
    const schedule = (target: Element) => {
      if (!active || !visible.has(target) || timers.has(target)) return;
      if (!elements.current.has(target)) return;
      if (latest.current.shouldDwell?.(target) === false) return;
      const timer = window.setTimeout(() => {
        timers.delete(target);
        if (!active || !visible.has(target) || !elements.current.has(target)) return;
        if (latest.current.shouldDwell?.(target) === false) return;
        void Promise.resolve()
          .then(() => latest.current.onDwell(target))
          .catch(() => schedule(target));
      }, DWELL_MS);
      timers.set(target, timer);
    };
    const onEntry = (entry: IntersectionObserverEntry) => {
      if (!readable(entry)) {
        visible.delete(entry.target);
        cancel(entry.target);
        return;
      }
      visible.add(entry.target);
      schedule(entry.target);
    };
    const start = (element: Element) => {
      if (!stops.has(element)) stops.set(element, watch(element, onEntry));
    };
    const stop = (element: Element) => {
      stops.get(element)?.();
      stops.delete(element);
      visible.delete(element);
      cancel(element);
    };
    attach.current = { start, stop };
    for (const element of elements.current) {
      if (!element.isConnected) {
        elements.current.delete(element);
        continue;
      }
      start(element);
    }
    return () => {
      active = false;
      attach.current = undefined;
      for (const unwatch of stops.values()) unwatch();
      stops.clear();
      for (const timer of timers.values()) window.clearTimeout(timer);
    };
  }, [enabled, resetKey]);
  return useCallback((element: Element | null) => {
    if (element === null) return undefined;
    elements.current.add(element);
    attach.current?.start(element);
    return () => {
      elements.current.delete(element);
      attach.current?.stop(element);
    };
  }, []);
}
