const ASK_CARD = "[data-ask-card]";

const ASK_ANSWERING = "[data-ask-answering]";

const ROW_MARK = "[data-inbox-mark]";

const PANE_SCROLLER = "[data-inbox-pane-scroller]";

export function outsideAskCard(): boolean {
  if (document.activeElement?.matches(`${ROW_MARK}, ${PANE_SCROLLER}`) === true) return true;
  if (document.activeElement?.closest(ASK_ANSWERING) != null) return false;
  return document.activeElement?.closest(ASK_CARD) == null;
}
