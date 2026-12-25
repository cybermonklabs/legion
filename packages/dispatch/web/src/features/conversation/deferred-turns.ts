import { useLayoutEffect, useState } from "react";
import { flushSync } from "react-dom";

import { keyedListeners } from "../../lib/keyed-listeners";
import { moveTheBox, whatScrolls } from "../doc/readers-place";

export const DEFERRED_TURN = "data-turn-deferred";

const MOUNT_BUDGET_MS = 8;

const PRESS_WINDOW_MS = 500;

const PRESSES = ["pointerdown", "keydown"] as const;

export interface DeferredTurns {
  readonly defers: boolean;
  drawn(id: string): boolean;
  soon(id: string): void;
  subscribe(id: string, listener: () => void): () => void;
}

export const NO_DEFERRED_TURNS: DeferredTurns = {
  defers: false,
  drawn: () => true,
  soon: () => {},
  subscribe: () => () => {},
};

interface DeferredTurnsStore extends DeferredTurns {
  watch(list: HTMLElement, attribute: string): () => void;
}

function deferredTurnsStore(): DeferredTurnsStore {
  const drawn = new Set<string>();
  const listeners = keyedListeners();
  const draw = (id: string) => {
    if (drawn.has(id)) return;
    drawn.add(id);
    listeners.tell(id);
  };
  const queued: string[] = [];
  let wake: (() => void) | null = null;
  const defers = typeof IntersectionObserver === "function";
  return {
    defers,
    drawn: (id) => drawn.has(id),
    soon: (id) => {
      if (drawn.has(id) || queued.includes(id)) return;
      queued.push(id);
      wake?.();
    },
    subscribe: listeners.subscribe,
    watch: (list, attribute) => {
      if (!defers) return () => {};
      const view = list.ownerDocument.defaultView ?? window;
      let lastPress = Number.NEGATIVE_INFINITY;
      const heard = () => {
        lastPress = performance.now();
      };
      for (const type of PRESSES)
        view.addEventListener(type, heard, { capture: true, passive: true });
      const pressedJustNow = () =>
        view.event instanceof view.UIEvent || performance.now() - lastPress < PRESS_WINDOW_MS;
      const standIns = new Map<string, Element>();
      const pending = new Map<Element, string>();
      let viewport: IntersectionObserver | null = null;
      let frame: number | null = null;
      let foundTurn: string | undefined;
      const turn = (id: string) => list.querySelector(`[${attribute}="${CSS.escape(id)}"]`);
      const findAnchor = () => {
        const selection = window.getSelection();
        const node = selection?.isCollapsed === false ? selection.anchorNode : null;
        const selected = (node instanceof Element ? node : node?.parentElement)?.closest(
          `[${DEFERRED_TURN}]`
        );
        if (selected?.parentElement === list)
          foundTurn = selected.getAttribute(attribute) ?? undefined;
        if (foundTurn === undefined) return;
        const scroller = whatScrolls(list);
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
      const schedule = () => {
        if (frame !== null || (pending.size === 0 && queued.length === 0)) return;
        frame = requestAnimationFrame(() => {
          frame = null;
          const anchor = findAnchor();
          const stopAt = performance.now() + MOUNT_BUDGET_MS;
          let mounted = 0;
          const mount = (id: string) => {
            flushSync(() => draw(id));
            mounted += 1;
          };
          if (anchor !== undefined) {
            const selected = standIns.get(anchor.id);
            if (selected !== undefined && pending.delete(selected)) mount(anchor.id);
          }
          for (const [element, id] of pending) {
            if (mounted > 0 && performance.now() >= stopAt) break;
            pending.delete(element);
            if (element.parentElement !== list || drawn.has(id)) continue;
            mount(id);
          }
          while (queued.length > 0 && (mounted === 0 || performance.now() < stopAt)) {
            const id = queued.shift();
            if (id !== undefined && !drawn.has(id) && standIns.has(id)) mount(id);
          }
          if (anchor !== undefined) {
            const after = turn(anchor.id)?.getBoundingClientRect();
            if (after !== undefined) moveTheBox(anchor.scroller, after.top - anchor.top);
          }
          schedule();
        });
      };
      const onScreen = (card: Element) => {
        const box = card.getBoundingClientRect();
        const frame = whatScrolls(list)?.getBoundingClientRect();
        const top = Math.max(0, frame?.top ?? 0);
        const bottom = Math.min(window.innerHeight, frame?.bottom ?? window.innerHeight);
        return box.bottom > top && box.top < bottom;
      };
      const drawSeen = (cards: Iterable<Node>, drawNow: (ids: string[]) => void) => {
        if (pressedJustNow()) return;
        const seen: string[] = [];
        for (const card of cards) {
          if (!(card instanceof Element)) continue;
          const id = card.getAttribute(attribute);
          if (id === null || standIns.get(id) !== card || drawn.has(id) || !onScreen(card))
            continue;
          seen.push(id);
        }
        if (seen.length > 0) drawNow(seen);
      };
      const observe = (card: Node) => {
        if (!(card instanceof Element) || !card.hasAttribute(DEFERRED_TURN)) return;
        const id = card.getAttribute(attribute);
        if (id === null || drawn.has(id)) return;
        standIns.set(id, card);
        viewport ??= new IntersectionObserver((entries, observer) => {
          if (observer !== viewport) return;
          for (const { isIntersecting, target } of entries) {
            const targetId = target.getAttribute(attribute);
            if (isIntersecting && targetId !== null) pending.set(target, targetId);
            else pending.delete(target);
          }
          schedule();
        });
        viewport.observe(card);
      };
      for (const card of list.children) observe(card);
      drawSeen(list.children, (ids) => {
        for (const id of ids) draw(id);
      });
      const mutations = new MutationObserver((records) => {
        const added: Node[] = [];
        for (const record of records) {
          record.addedNodes.forEach((card) => {
            observe(card);
            added.push(card);
          });
          record.removedNodes.forEach((card) => {
            if (!(card instanceof Element)) return;
            const id = card.getAttribute(attribute);
            if (id !== null && standIns.get(id) === card) standIns.delete(id);
            pending.delete(card);
            viewport?.unobserve(card);
          });
        }
        drawSeen(added, (ids) => {
          flushSync(() => {
            for (const id of ids) draw(id);
          });
        });
      });
      mutations.observe(list, { childList: true });
      wake = schedule;
      schedule();
      return () => {
        for (const type of PRESSES) view.removeEventListener(type, heard, { capture: true });
        if (wake === schedule) wake = null;
        if (frame !== null) cancelAnimationFrame(frame);
        frame = null;
        pending.clear();
        standIns.clear();
        mutations.disconnect();
        viewport?.disconnect();
        viewport = null;
      };
    },
  };
}

export function useDeferredTurns(list: HTMLElement | null, attribute: string): DeferredTurns {
  const [store] = useState(deferredTurnsStore);
  useLayoutEffect(
    () => (list === null ? undefined : store.watch(list, attribute)),
    [attribute, list, store]
  );
  return store;
}
