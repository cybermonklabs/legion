import {
  type ReactNode,
  useCallback,
  useEffect,
  useLayoutEffect,
  useState,
  useSyncExternalStore,
} from "react";

import { keyedListeners } from "../../lib/keyed-listeners";
import { ReferenceReadsHeld } from "../refs/reference-reads-held";

/**
 * Which cards of the Conversation's list have come near the screen, so a card far from it holds
 * the reads of the references it draws (`ReferenceReadsHeld`). The largest issue's list draws a
 * thousand cards in a few seconds, and without the hold every reference of every card would read
 * its target as it is drawn, though the reader has scrolled to none of them.
 *
 * One `IntersectionObserver` watches each top-level card of the list as it is
 * drawn, which the list's own change of children says (a `MutationObserver` of the list, as
 * `use-follow-latest.ts` watches its newest card). Inbox panes observe their own scrollport,
 * since its clip would cut off a margin around the window. A card that comes near is watched no more,
 * and its references read their targets, before a scroll brings it on screen. The list's first
 * cards (`FIRST_CARDS`) are never held, so a short conversation holds nothing, and neither does a
 * page whose browser reports no intersections (`IntersectionObserver` not defined).
 */

/** How many of the list's first cards hold no read: a screenful of cards at any width, whose
 *  references read their targets as they are drawn. */
export const FIRST_CARDS = 20;

/** Keep the Conversation's viewport margin for lists that do not supply a scrollport. */
const NEAR_MARGIN = "200% 0px";

/** The cards of one list that have come near the screen (`useNearCards`). */
export interface NearCards {
  /** Whether any card can be held: the browser reports intersections. */
  readonly watches: boolean;
  /** Whether card `id` has come near the screen, or was kept near. */
  near(id: string): boolean;
  /** Counts the card `id` near for good, as one of the list's first cards. */
  keep(id: string): void;
  /** Tells `listener` when the card `id` comes near, until the function it answers is called. */
  subscribe(id: string, listener: () => void): () => void;
}

/** `NearCards`, with the watch of a list it is handed. */
interface NearCardsStore extends NearCards {
  /** Watches the cards of `list`, those drawn now and each drawn later, until the function it
   *  answers is called. */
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
  const watches = typeof IntersectionObserver === "function";
  return {
    watches,
    near: (id) => near.has(id),
    keep: comeNear,
    subscribe: listeners.subscribe,
    watch: (list, idAttribute, root) => {
      if (!watches) return () => {};
      let screen: IntersectionObserver | undefined;
      let rootMargin: string | undefined;
      const observe = (card: Node) => {
        if (!(card instanceof Element)) return;
        const id = card.getAttribute(idAttribute);
        if (id !== null && !near.has(id)) screen?.observe(card);
      };
      const watchSize = () => {
        // Percent root margins are relative to width, even on the vertical edges.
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
            if (card instanceof Element) screen?.unobserve(card);
          });
        }
      });
      drawn.observe(list, { childList: true });
      return () => {
        drawn.disconnect();
        resize?.disconnect();
        screen?.disconnect();
        screen = undefined;
      };
    },
  };
}

/** The near cards of `list`, the Conversation's list of turns, watched for as long as it is
 *  mounted; one store for the tab's life, so a card that came near stays near while the list is
 *  drawn again. */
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

/**
 * One card of the list, whose references hold their reads (`ReferenceReadsHeld`) until it has
 * come near the screen, and then never again. It reads its card's nearness alone
 * (`useSyncExternalStore`), so a card that comes near draws this again and the components that
 * read the hold, and neither the list nor the card: `children` is the element the list drew,
 * which React keeps as it is.
 */
export function HeldUntilNear({
  cards,
  children,
  first = false,
  id,
}: {
  cards: NearCards;
  /** The card, as the list drew it. */
  children: ReactNode;
  /** Whether the card should read even before it comes near (the Conversation's first cards). */
  first?: boolean;
  /** The id the list's card names. */
  id: string;
}): ReactNode {
  const subscribe = useCallback(
    (listener: () => void) => cards.subscribe(id, listener),
    [cards, id]
  );
  const near = useSyncExternalStore(subscribe, () => first || cards.near(id));
  // A first card stays near once cards drawn above it move it down the list: its reads started
  // as it was drawn, and no hold comes back.
  useLayoutEffect(() => {
    if (first) cards.keep(id);
  }, [cards, first, id]);
  return (
    <ReferenceReadsHeld.Provider value={cards.watches && !near}>
      {children}
    </ReferenceReadsHeld.Provider>
  );
}
