import type { ReactNode } from "react";

import { type NearCards, useCardNear } from "../../lib/near-cards";
import { ReferenceReadsHeld } from "../refs/reference-reads-held";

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
