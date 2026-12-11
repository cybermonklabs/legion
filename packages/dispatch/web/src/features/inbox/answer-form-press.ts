import { handOffPlace } from "./useAnswerFormFocus";

/** Captures the form holding the focus at the press, including its own hand-off's landing. A
 *  pointer press in WebKit focuses no button, so a press with the focus outside any form keeps
 *  no form as its place: every later focus move is the reader's. */
export function formPlaceAtPress(): (node: Node) => boolean {
  const form = document.activeElement?.closest("form") ?? null;
  return (node) => form !== null && (form.contains(node) || node === handOffPlace(form));
}
