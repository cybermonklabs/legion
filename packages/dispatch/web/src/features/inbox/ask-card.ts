const ASK_CARD = "[data-ask-card]";

const ASK_ANSWERING = "[data-ask-answering]";

export function outsideAskCard(): boolean {
  if (document.activeElement?.closest(ASK_ANSWERING) != null) return false;
  return document.activeElement?.closest(ASK_CARD) == null;
}
