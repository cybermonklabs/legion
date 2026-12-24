import {
  type ReactNode,
  useCallback,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";
import { flushSync } from "react-dom";
import { keyedListeners } from "../../lib/keyed-listeners";

import { moveTheBox, whatScrolls } from "../doc/readers-place";
import { ReferenceReadsHeld } from "../refs/reference-reads-held";

export const FIRST_CARDS = 20;

const NEAR_MARGIN = "200% 0px";
const DEFERRED_MOUNT_BUDGET_MS = 8;

export interface NearCards {
  readonly watches: boolean;
  near(id: string): boolean;
  keep(id: string): void;
  soon(id: string): void;
  subscribe(id: string, listener: () => void): () => void;
}

interface NearCardsStore extends NearCards {
  watch(list: HTMLElement, idAttribute: string, root: HTMLElement | null): () => void;
}

function nearCardsStore(): NearCardsStore {
  const near = new Set<string>();
  const listeners = keyedListeners();
  const comeNear = (id: string) => {
    if (near.has(id)) return;
    near.add(id);
    listeners.tell(id);
  };
  const soonIds: string[] = [];
  let wake: (() => void) | undefined;
  const watches = typeof IntersectionObserver === "function";
  return {
    watches,
    near: (id) => near.has(id),
    keep: comeNear,
    soon: (id) => {
      if (near.has(id) || soonIds.includes(id)) return;
      soonIds.push(id);
      wake?.();
    },
    subscribe: listeners.subscribe,
    watch: (list, idAttribute, root) => {
      if (!watches) return () => {};
      let screen: IntersectionObserver | undefined;
      let viewport: IntersectionObserver | undefined;
      const pending = new Map<Element, string>();
      let frame: number | undefined;
      let foundTurn: string | undefined;
      const turn = (id: string) => list.querySelector(`[${idAttribute}="${CSS.escape(id)}"]`);
      const findAnchor = () => {
        const selection = window.getSelection();
        const node = selection?.isCollapsed === false ? selection.anchorNode : null;
        const selected = (node instanceof Element ? node : node?.parentElement)?.closest(
          "[data-turn-deferred]"
        );
        if (selected?.parentElement === list)
          foundTurn = selected.getAttribute(idAttribute) ?? undefined;
        if (foundTurn === undefined) return;
        const scroller = root ?? whatScrolls(list);
        const box = scroller?.getBoundingClientRect();
        const viewportTop = Math.max(0, box?.top ?? 0);
        const viewportBottom = Math.min(window.innerHeight, box?.bottom ?? window.innerHeight);
        const before = turn(foundTurn)?.getBoundingClientRect();
        if (before === undefined || before.bottom <= viewportTop || before.top >= viewportBottom) {
          foundTurn = undefined;
          return;
        }
        return { id: foundTurn, scroller, top: Math.max(before.top, viewportTop) };
      };
      const clearPending = () => {
        pending.clear();
        if (frame !== undefined) cancelAnimationFrame(frame);
        frame = undefined;
      };
      const schedule = () => {
        if (frame !== undefined || (pending.size === 0 && soonIds.length === 0)) return;
        frame = requestAnimationFrame(() => {
          frame = undefined;
          const anchor = findAnchor();
          const stopAt = performance.now() + DEFERRED_MOUNT_BUDGET_MS;
          let mounted = 0;
          const mount = (element: Element, id: string) => {
            viewport?.unobserve(element);
            flushSync(() => comeNear(id));
            mounted += 1;
          };
          if (anchor !== undefined) {
            const selected = turn(anchor.id);
            if (selected !== null && pending.delete(selected)) mount(selected, anchor.id);
          }
          for (const [element, id] of pending) {
            if (mounted > 0 && performance.now() >= stopAt) break;
            pending.delete(element);
            if (element.parentElement !== list || near.has(id)) continue;
            mount(element, id);
          }
          while (soonIds.length > 0 && (mounted === 0 || performance.now() < stopAt)) {
            const id = soonIds.shift();
            const element = id === undefined || near.has(id) ? null : turn(id);
            if (id !== undefined && element !== null) mount(element, id);
          }
          if (anchor !== undefined) {
            const after = turn(anchor.id)?.getBoundingClientRect();
            if (after !== undefined) moveTheBox(anchor.scroller, after.top - anchor.top);
          }
          schedule();
        });
      };
      const observe = (card: Node) => {
        if (!(card instanceof Element)) return;
        const id = card.getAttribute(idAttribute);
        if (id === null || near.has(id)) return;
        if (card.hasAttribute("data-turn-deferred")) {
          viewport ??= new IntersectionObserver(
            (entries, observer) => {
              if (observer !== viewport) return;
              for (const { isIntersecting, target } of entries) {
                const targetId = target.getAttribute(idAttribute);
                if (isIntersecting && targetId !== null) pending.set(target, targetId);
                else pending.delete(target);
              }
              schedule();
            },
            { root }
          );
          viewport.observe(card);
        } else {
          screen?.observe(card);
        }
      };
      let rootMargin: string | undefined;
      const watchSize = () => {
        const margin = root === null ? NEAR_MARGIN : `${2 * root.clientHeight}px 0px`;
        if (margin === rootMargin) return;
        rootMargin = margin;
        screen?.disconnect();
        const observer = new IntersectionObserver(
          (entries) => {
            if (observer !== screen) return;
            for (const entry of entries) {
              if (!entry.isIntersecting) continue;
              observer.unobserve(entry.target);
              const id = entry.target.getAttribute(idAttribute);
              if (id !== null) comeNear(id);
            }
          },
          root === null ? { rootMargin } : { root, rootMargin }
        );
        screen = observer;
        for (const card of list.children) observe(card);
      };
      watchSize();
      const resize =
        root !== null && typeof ResizeObserver === "function"
          ? new ResizeObserver(() => {
              if (screen !== undefined) watchSize();
            })
          : undefined;
      if (root !== null) resize?.observe(root);
      const drawn = new MutationObserver((records) => {
        for (const record of records) {
          record.addedNodes.forEach(observe);
          record.removedNodes.forEach((card) => {
            if (card instanceof Element) {
              pending.delete(card);
              screen?.unobserve(card);
              viewport?.unobserve(card);
            }
          });
        }
      });
      drawn.observe(list, { childList: true });
      wake = schedule;
      schedule();
      return () => {
        if (wake === schedule) wake = undefined;
        clearPending();
        drawn.disconnect();
        resize?.disconnect();
        screen?.disconnect();
        viewport?.disconnect();
        viewport = undefined;
        screen = undefined;
      };
    },
  };
}

export function useNearCards(
  list: HTMLElement | null,
  idAttribute = "data-turn",
  scrollRootSelector?: string
): NearCards {
  const [cards] = useState(nearCardsStore);
  useEffect(() => {
    if (list === null) return;
    const root =
      scrollRootSelector === undefined ? null : list.closest<HTMLElement>(scrollRootSelector);
    return cards.watch(list, idAttribute, root);
  }, [cards, idAttribute, list, scrollRootSelector]);
  return cards;
}

export function HeldUntilNear({
  cards,
  children,
  first = false,
  id,
  offscreen,
  soon = false,
}: {
  cards: NearCards;
  children: ReactNode;
  first?: boolean;
  id: string;
  offscreen?: ReactNode;
  soon?: boolean;
}): ReactNode {
  const subscribe = useCallback(
    (listener: () => void) => cards.subscribe(id, listener),
    [cards, id]
  );
  const near = useSyncExternalStore(subscribe, () => first || cards.near(id));
  const painted = useRef(false);
  const draw = painted.current || offscreen === undefined || near || !cards.watches;
  useLayoutEffect(() => {
    if (draw) painted.current = true;
  }, [draw]);
  useLayoutEffect(() => {
    if (first) cards.keep(id);
  }, [cards, first, id]);
  useLayoutEffect(() => {
    if (soon && !draw) cards.soon(id);
  }, [cards, draw, id, soon]);
  if (!draw) return offscreen;
  return (
    <ReferenceReadsHeld.Provider value={cards.watches && !near}>
      {children}
    </ReferenceReadsHeld.Provider>
  );
}
