import { useEffect, useLayoutEffect, useReducer, useRef, useState } from "react";

import { keyedListeners } from "./keyed-listeners";

export const FIRST_CARDS = 20;

const NEAR_MARGIN = "200% 0px";

function marginOf(margin: string, root: Element | null): string {
  const percent = /^(-?\d+(?:\.\d+)?)% 0px$/.exec(margin);
  if (root === null || percent === null || root.clientHeight <= 0) return margin;
  return `${(Number(percent[1]) / 100) * root.clientHeight}px 0px`;
}

export interface NearCards {
  readonly watches: boolean;
  near(id: string): boolean;
  released(id: string): boolean;
  keep(id: string): void;
  subscribe(id: string, listener: () => void): () => void;
}

export const NO_NEAR_CARDS: NearCards = {
  keep: () => {},
  near: () => true,
  released: () => false,
  subscribe: () => () => {},
  watches: false,
};

export interface NearCardsWatch {
  readonly attribute: string;
  readonly root: Element | null;
  readonly release?: string;
}

export interface NearCardsStore extends NearCards {
  watch(list: HTMLElement, cards: NearCardsWatch): () => void;
  cameNear(id: string): void;
  wentFar(id: string): void;
}

export function nearCardsStore(): NearCardsStore {
  const near = new Set<string>();
  const released = new Set<string>();
  const listeners = keyedListeners();
  const countNear = (id: string) => {
    if (near.has(id)) return;
    near.add(id);
    listeners.tell(id);
  };
  const cameNear = (id: string) => {
    released.delete(id);
    countNear(id);
  };
  const wentFar = (id: string) => {
    if (!near.delete(id)) return;
    released.add(id);
    listeners.tell(id);
  };
  const watches = typeof IntersectionObserver === "function";
  let keptNear: ((id: string) => void) | null = null;
  return {
    watches,
    near: (id) => near.has(id),
    released: (id) => released.has(id),
    keep: (id) => {
      if (released.has(id) || near.has(id)) return;
      countNear(id);
      keptNear?.(id);
    },
    subscribe: listeners.subscribe,
    cameNear,
    wentFar,
    watch: (list, { attribute, release, root }) => {
      if (!watches) return () => {};
      let screen: IntersectionObserver | null = null;
      let band: IntersectionObserver | null = null;
      const drawnCards = new Map<string, Element>();
      const observe = (card: Node) => {
        if (!(card instanceof Element)) return;
        const id = card.getAttribute(attribute);
        if (id === null) return;
        drawnCards.set(id, card);
        if (!near.has(id)) screen?.observe(card);
        else band?.observe(card);
      };
      let margins = "";
      const watchMargins = () => {
        const nearMargin = marginOf(NEAR_MARGIN, root);
        const releaseMargin = release === undefined ? undefined : marginOf(release, root);
        if (`${nearMargin}|${releaseMargin}` === margins) return;
        margins = `${nearMargin}|${releaseMargin}`;
        screen?.disconnect();
        band?.disconnect();
        const nearScreen = new IntersectionObserver(
          (entries) => {
            if (nearScreen !== screen) return;
            for (const entry of entries) {
              if (!entry.isIntersecting) continue;
              nearScreen.unobserve(entry.target);
              band?.observe(entry.target);
              const id = entry.target.getAttribute(attribute);
              if (id !== null) cameNear(id);
            }
          },
          { root, rootMargin: nearMargin }
        );
        const releaseBand =
          releaseMargin === undefined
            ? null
            : new IntersectionObserver(
                (entries, observer) => {
                  if (observer !== band) return;
                  for (const entry of entries) {
                    const id = entry.target.getAttribute(attribute);
                    if (entry.isIntersecting || id === null || !near.has(id)) continue;
                    observer.unobserve(entry.target);
                    nearScreen.observe(entry.target);
                    wentFar(id);
                  }
                },
                { root, rootMargin: releaseMargin }
              );
        screen = nearScreen;
        band = releaseBand;
        for (const card of drawnCards.values()) observe(card);
      };
      watchMargins();
      keptNear = (id) => {
        const card = drawnCards.get(id);
        if (card === undefined) return;
        screen?.unobserve(card);
        band?.observe(card);
      };
      for (const card of list.children) observe(card);
      const resized =
        root !== null && typeof ResizeObserver === "function"
          ? new ResizeObserver(watchMargins)
          : null;
      if (root !== null) resized?.observe(root);
      const drawn = new MutationObserver((records) => {
        for (const record of records) {
          record.addedNodes.forEach(observe);
          record.removedNodes.forEach((card) => {
            if (!(card instanceof Element)) return;
            const id = card.getAttribute(attribute);
            if (id !== null && drawnCards.get(id) === card) drawnCards.delete(id);
            screen?.unobserve(card);
            band?.unobserve(card);
          });
        }
      });
      drawn.observe(list, { childList: true });
      return () => {
        keptNear = null;
        drawn.disconnect();
        resized?.disconnect();
        screen?.disconnect();
        band?.disconnect();
        screen = null;
        band = null;
      };
    },
  };
}

export function useNearCards(list: HTMLElement | null, cards: NearCardsWatch): NearCards {
  const [store] = useState(nearCardsStore);
  const { attribute, release, root } = cards;
  useEffect(
    () => (list === null ? undefined : store.watch(list, { attribute, release, root })),
    [attribute, list, release, root, store]
  );
  return store;
}

export function useCardNear(
  cards: NearCards,
  id: string,
  kept: boolean,
  comingNear?: () => void,
  goingFar?: () => void
): boolean {
  const coming = useRef(comingNear);
  coming.current = comingNear;
  const going = useRef(goingFar);
  going.current = goingFar;
  const [, drawAgain] = useReducer((count: number) => count + 1, 0);
  const nearAtDraw = cards.near(id);
  useLayoutEffect(() => {
    const before = cards.near(id);
    if (kept) cards.keep(id);
    const changed = () => {
      if (!cards.near(id)) going.current?.();
      else coming.current?.();
      drawAgain();
    };
    if (before !== nearAtDraw) changed();
    return cards.subscribe(id, changed);
  }, [cards, id, kept, nearAtDraw]);
  return nearAtDraw || isKeptNear(cards, id, kept);
}

/** Whether the card `id` counts as near though no report says so: one of the cards where the
 *  reader starts (`kept`) that no band has let go, or any card where the browser reports no
 *  intersections. */
export function isKeptNear(cards: NearCards, id: string, kept: boolean): boolean {
  return (kept && !cards.released(id)) || !cards.watches;
}
