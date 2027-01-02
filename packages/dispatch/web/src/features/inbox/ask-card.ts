const ASK_CARD = "[data-ask-card]";

const ASK_ANSWERING = "[data-ask-answering]";

const ROW_MARK = "[data-inbox-mark]";

const PANE_SCROLLER = "[data-inbox-pane-scroller]";

const BESIDE_THE_QUESTION = "[data-ask-card-head], [data-done-act-line], [data-done-record]";

const ownerOfPart = new WeakMap<Element, Element>();

const partOfCard = new WeakMap<Element, Element>();

/** Keeps `part`, drawn outside `card`, as a place of the card's own, as the tree's row draws a
 *  question's Reply and Answer (AnswerActionsSlot): focus in the part is focus in the card, for
 *  the card's keys and against the page's. */
export function registerAskCardPart(card: Element, part: Element): () => void {
  ownerOfPart.set(part, card);
  partOfCard.set(card, part);
  return () => {
    if (ownerOfPart.get(part) === card) ownerOfPart.delete(part);
    if (partOfCard.get(card) === part) partOfCard.delete(card);
  };
}

function partOwner(node: Element): Element | undefined {
  for (let at: Element | null = node; at !== null; at = at.parentElement) {
    const card = ownerOfPart.get(at);
    if (card !== undefined) return card;
  }
  return undefined;
}

export function askCardHolds(card: Element, node: Node): boolean {
  return card.contains(node) || partOfCard.get(card)?.contains(node) === true;
}

/** The card `focus` is in: the nearest card around it, or the card whose part holds it. */
export function nearestAskCard(focus: Element): Element | null {
  return partOwner(focus) ?? focus.closest(ASK_CARD);
}

export function outsideAskCard(): boolean {
  const focus = document.activeElement;
  if (focus?.matches(`${ROW_MARK}, ${PANE_SCROLLER}`) === true) return true;
  if (focus != null && partOwner(focus) !== undefined) return false;
  if (focus?.closest(ASK_ANSWERING) != null) return false;
  if (focus?.closest(BESIDE_THE_QUESTION) != null) return true;
  return focus?.closest(ASK_CARD) == null;
}

export function sendsFromFocus(card: Element | null, focus: Element | null): boolean {
  if (card === null || focus === null || !askCardHolds(card, focus)) return false;
  if (focus.matches(PANE_SCROLLER)) return false;
  const outside = focus.closest("[data-ask-documents], [data-ask-card-head]");
  return outside === null || !card.contains(outside);
}
