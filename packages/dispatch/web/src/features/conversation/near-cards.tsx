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
 * Which cards of a long list have come near the screen, so a card far from it holds work it
 * would otherwise do as it is drawn. The Conversation's list holds the reads of the references a
 * card draws (`ReferenceReadsHeld`): the largest issue's list draws a thousand cards in a few
 * seconds, and without the hold every reference of every card would read its target, though the
 * reader has scrolled to none of them. The agent live view holds the parse of each turn's
 * reasoning (`AgentThread.tsx`): it opens every part a replay holds, a hundred and more.
 *
 * One `IntersectionObserver` watches each top-level card of the list as it is drawn, which the
 * list's own change of children says (a `MutationObserver` of the list, as
 * `use-follow-latest.ts` watches its newest card), with a margin of two screens above and below
 * the screen (`NEAR_MARGIN`): the page's, or that of the scroller the list is drawn in, since an
 * observer of the page's screen sees nothing of a card its own scroller clips. A card that comes
 * inside it is near for good: it is watched no more, and its work runs before a scroll brings it
 * on screen. A screenful of cards where the reader starts (`FIRST_CARDS`) is never held, so a
 * short list holds nothing, and neither does a page whose browser reports no intersections
 * (`IntersectionObserver` not defined).
 */

/** How many cards where the reader starts hold nothing: a screenful of cards at any width,
 *  which do their work as they are drawn. */
export const FIRST_CARDS = 20;

/** How far above and below the screen a card counts as near: two screens each way. */
const NEAR_MARGIN = "200% 0px";

/** The cards of one list that have come near the screen (`useNearCards`). */
export interface NearCards {
  /** Whether any card can be held: the browser reports intersections. */
  readonly watches: boolean;
  /** Whether the card `id` has come near the screen, or was kept near. */
  near(id: string): boolean;
  /** Counts the card `id` near for good, as one of the cards where the reader starts. */
  keep(id: string): void;
  /** Tells `listener` when the card `id` comes near, until the function it answers is called. */
  subscribe(id: string, listener: () => void): () => void;
}

/** Which cards a store watches, and against which screen. */
export interface NearCardsWatch {
  /** The attribute that names a card: `data-turn` for the Conversation's list. */
  readonly attribute: string;
  /** The scroller the list is drawn in, whose screen a card comes near; the page's where null. */
  readonly root: Element | null;
}

const CONVERSATION_CARDS: NearCardsWatch = { attribute: "data-turn", root: null };

/** `NearCards`, with the watch of a list it is handed. */
interface NearCardsStore extends NearCards {
  /** Watches the cards of `list`, those drawn now and each drawn later, until the function it
   *  answers is called. */
  watch(list: HTMLElement, cards: NearCardsWatch): () => void;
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
    watch: (list, { attribute, root }) => {
      if (!watches) return () => {};
      const screen = new IntersectionObserver(
        (entries) => {
          for (const entry of entries) {
            if (!entry.isIntersecting) continue;
            screen.unobserve(entry.target);
            const id = entry.target.getAttribute(attribute);
            if (id !== null) comeNear(id);
          }
        },
        { root, rootMargin: NEAR_MARGIN }
      );
      const observe = (card: Node) => {
        if (!(card instanceof Element)) return;
        const id = card.getAttribute(attribute);
        if (id !== null && !near.has(id)) screen.observe(card);
      };
      for (const card of list.children) observe(card);
      const drawn = new MutationObserver((records) => {
        for (const record of records) {
          record.addedNodes.forEach(observe);
          record.removedNodes.forEach((card) => {
            if (card instanceof Element) screen.unobserve(card);
          });
        }
      });
      drawn.observe(list, { childList: true });
      return () => {
        drawn.disconnect();
        screen.disconnect();
      };
    },
  };
}

/** The near cards of `list`, watched for as long as it is mounted, by default the Conversation's
 *  list of turns; one store for the list's life, so a card that came near stays near while the
 *  list is drawn again. `cards` is read when `list` changes. */
export function useNearCards(
  list: HTMLElement | null,
  cards: NearCardsWatch = CONVERSATION_CARDS
): NearCards {
  const [store] = useState(nearCardsStore);
  const { attribute, root } = cards;
  useEffect(
    () => (list === null ? undefined : store.watch(list, { attribute, root })),
    [attribute, list, root, store]
  );
  return store;
}

/**
 * Whether the card `id` has come near the screen, or is one of the cards where the reader starts
 * (`kept`, `FIRST_CARDS`), which never hold; always where the browser reports no intersections.
 * It reads the card's nearness alone (`useSyncExternalStore`), so a card that comes near draws
 * again the component that reads it, and nothing else.
 */
export function useCardNear(cards: NearCards, id: string, kept: boolean): boolean {
  const subscribe = useCallback(
    (listener: () => void) => cards.subscribe(id, listener),
    [cards, id]
  );
  const near = useSyncExternalStore(subscribe, () => kept || cards.near(id));
  // A kept card stays near once cards drawn beside it move it out of the kept screenful: its
  // work ran as it was drawn, and no hold comes back.
  useLayoutEffect(() => {
    if (kept) cards.keep(id);
  }, [cards, id, kept]);
  return near || !cards.watches;
}

/**
 * One card of the Conversation's list, whose references hold their reads (`ReferenceReadsHeld`)
 * until it has come near the screen, and then never again. `children` is the element the list
 * drew, which React keeps as it is: a card that comes near draws this again and the components
 * that read the hold, and neither the list nor the card.
 */
export function HeldUntilNear({
  cards,
  children,
  first,
  id,
}: {
  cards: NearCards;
  /** The card, as the list drew it. */
  children: ReactNode;
  /** Whether the card is one of the list's first (`FIRST_CARDS`), which never holds. */
  first: boolean;
  /** The card's `data-turn`. */
  id: string;
}): ReactNode {
  const near = useCardNear(cards, id, first);
  return <ReferenceReadsHeld.Provider value={!near}>{children}</ReferenceReadsHeld.Provider>;
}
