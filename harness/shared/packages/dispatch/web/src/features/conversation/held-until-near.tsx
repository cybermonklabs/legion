import type { ReactNode } from "react";

import { type NearCards, useCardNear } from "../../lib/near-cards";
import { ReferenceReadsHeld } from "../refs/reference-reads-held";

export function HeldUntilNear({
  cards,
  children,
  first = false,
  id,
}: {
  cards: NearCards;
  children: ReactNode;
  first?: boolean;
  id: string;
}): ReactNode {
  const near = useCardNear(cards, id, first);
  return <ReferenceReadsHeld.Provider value={!near}>{children}</ReferenceReadsHeld.Provider>;
}
