import { innermostModal, POPUP_IN_MODAL, watchModals } from "@legion/design/ui";
import { focusManager } from "@tanstack/react-query";
import { useCallback, useEffect, useInsertionEffect, useRef, useState } from "react";

const DWELL_THRESHOLD = 0.75;
export const DWELL_MS = 1_000;

const OBSERVED_SHARES = Array.from({ length: 21 }, (_, step) => step / 20);

function scrollerOf(element: Element): HTMLElement | undefined {
  for (let node = element.parentElement; node !== null; node = node.parentElement) {
    if (node === document.body || node === document.documentElement) return undefined;
    const overflow = window.getComputedStyle(node).overflowY;
    if (overflow !== "visible" && overflow !== "clip") return node;
  }
  return undefined;
}

function readableHeight(entry: IntersectionObserverEntry): number {
  const root = entry.rootBounds?.height ?? window.innerHeight;
  const room = scrollerOf(entry.target)?.clientHeight ?? 0;
  return room > 0 ? Math.min(root, room) : root;
}

function readable(entry: IntersectionObserverEntry): boolean {
  if (!entry.isIntersecting) return false;
  if (entry.intersectionRect.height >= DWELL_THRESHOLD * entry.boundingClientRect.height) {
    return true;
  }
  return entry.intersectionRect.height >= DWELL_THRESHOLD * readableHeight(entry);
}

function tallShare(entry: IntersectionObserverEntry): number | undefined {
  if (!entry.isIntersecting) return undefined;
  const share = readableHeight(entry) / entry.boundingClientRect.height;
  return share < 1 ? DWELL_THRESHOLD * share : undefined;
}

function behindDialog(element: Element): boolean {
  const modal = innermostModal();
  return modal !== null && !modal.contains(element) && element.closest(POPUP_IN_MODAL) === null;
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

function watchReadable(element: Element, listener: EntryListener): () => void {
  let tall: { readonly observer: IntersectionObserver; readonly share: number } | undefined;
  const onEntry = (entry: IntersectionObserverEntry) => {
    const share = tallShare(entry);
    if (share !== tall?.share) {
      tall?.observer.disconnect();
      tall = undefined;
      if (share !== undefined) {
        const observer = new IntersectionObserver((entries) => entries.forEach(onEntry), {
          threshold: [0, share],
        });
        tall = { observer, share };
        observer.observe(element);
      }
    }
    listener(entry);
  };
  const unwatch = watch(element, onEntry);
  const sizes =
    typeof ResizeObserver === "undefined"
      ? undefined
      : new ResizeObserver(() => {
          if (shared === undefined) return;
          shared.observer.unobserve(element);
          shared.observer.observe(element);
        });
  sizes?.observe(element);
  const scroller = scrollerOf(element);
  if (scroller !== undefined) sizes?.observe(scroller);
  return () => {
    sizes?.disconnect();
    unwatch();
    tall?.observer.disconnect();
  };
}

interface DwellRound {
  readonly resetKey: string;
  readonly stops: Map<Element, () => void>;
  readonly timers: Map<Element, number>;
  readonly visible: Set<Element>;
}

function dwellRound(resetKey: string): DwellRound {
  return { resetKey, stops: new Map(), timers: new Map(), visible: new Set() };
}

export function useDwell({ enabled, resetKey, shouldDwell, onDwell }: DwellOptions): DwellRef {
  const elements = useRef(new Set<Element>());
  const attach = useRef<
    | { readonly start: (element: Element) => void; readonly stop: (element: Element) => void }
    | undefined
  >(undefined);
  const [round, setRound] = useState(() => dwellRound(resetKey));
  if (round.resetKey !== resetKey) setRound(dwellRound(resetKey));
  const latest = useRef({ onDwell, shouldDwell });
  useInsertionEffect(() => {
    latest.current = { onDwell, shouldDwell };
  });

  useEffect(() => {
    if (!enabled) {
      return;
    }
    const { stops, timers, visible } = round;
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
      if (!focusManager.isFocused() || latest.current.shouldDwell?.(target) === false) return;
      if (behindDialog(target)) return;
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
      if (!stops.has(element)) stops.set(element, watchReadable(element, onEntry));
    };
    const stop = (element: Element) => {
      stops.get(element)?.();
      stops.delete(element);
      visible.delete(element);
      cancel(element);
    };
    attach.current = { start, stop };
    const follow = (target: Element) => {
      if (focusManager.isFocused() && !behindDialog(target)) schedule(target);
      else cancel(target);
    };
    const stopFocus = focusManager.subscribe(() => visible.forEach(follow));
    const stopModals = watchModals(() => visible.forEach(follow));
    for (const element of elements.current) start(element);
    return () => {
      active = false;
      attach.current = undefined;
      stopFocus();
      stopModals();
      for (const unwatch of stops.values()) unwatch();
      stops.clear();
      for (const timer of timers.values()) window.clearTimeout(timer);
      timers.clear();
      visible.clear();
    };
  }, [enabled, round]);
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
