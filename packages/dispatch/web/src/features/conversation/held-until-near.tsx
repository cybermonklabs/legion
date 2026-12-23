import type { ReactNode } from "react";

import { type NearCards, type NearCardsWatch, useCardNear } from "../../lib/near-cards";
import { ReferenceReadsHeld } from "../refs/reference-reads-held";

/** The Conversation's cards, named by `data-turn`, near the page's screen: near for good. */
export const CONVERSATION_CARDS: NearCardsWatch = { attribute: "data-turn", root: null };

/**
 * One card of a list whose references hold their reads (`ReferenceReadsHeld`) until it has come
 * near the screen, and then never again: the Conversation's turns, and the earlier replies of a
 * long Inbox thread. `children` is the element the list drew, which React keeps as it is: a card
 * that comes near draws this again and the components that read the hold, and neither the list
 * nor the card.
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
  /** Whether the card reads even before it comes near (the Conversation's first cards). */
  first?: boolean;
  /** The id the list's card names. */
  id: string;
}): ReactNode {
  const near = useCardNear(cards, id, first);
  return <ReferenceReadsHeld.Provider value={!near}>{children}</ReferenceReadsHeld.Provider>;
}
