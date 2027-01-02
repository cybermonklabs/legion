const ASK_CARD = "[data-ask-card]";

const ASK_ANSWERING = "[data-ask-answering]";

const ROW_MARK = "[data-inbox-mark]";

const PANE_SCROLLER = "[data-inbox-pane-scroller]";

const BESIDE_THE_QUESTION = "[data-ask-card-head], [data-done-act-line], [data-done-record]";

export const APPROVAL_CONTENT_ATTRIBUTE = "data-inbox-approval-content";

export const APPROVAL_TEXT_LANDED = "landed";

export function approvalTextDrawn(view: Element | null): boolean {
  const content = view?.querySelector(`[${APPROVAL_CONTENT_ATTRIBUTE}]`) ?? null;
  if (content === null) return true;
  return (
    content.getAttribute(APPROVAL_CONTENT_ATTRIBUTE) === APPROVAL_TEXT_LANDED &&
    content.querySelector('[aria-busy="true"]') === null
  );
}

export function outsideAskCard(): boolean {
  if (document.activeElement?.matches(`${ROW_MARK}, ${PANE_SCROLLER}`) === true) return true;
  if (document.activeElement?.closest(ASK_ANSWERING) != null) return false;
  if (document.activeElement?.closest(BESIDE_THE_QUESTION) != null) return true;
  return document.activeElement?.closest(ASK_CARD) == null;
}

export function sendsFromFocus(card: Element | null, focus: Element | null): boolean {
  if (card === null || focus === null || !card.contains(focus)) return false;
  if (focus.matches(PANE_SCROLLER)) return false;
  const outside = focus.closest("[data-ask-documents], [data-ask-card-head]");
  return outside === null || !card.contains(outside);
}
