import { type AnswerPlace, DOCUMENT_PLACE, type LeftCursor, QUESTION } from "../shell/typing-hold";
import type { EditorConstruction, EditorHandle } from "./editor";

const ANSWER_BOX = "[data-ask-answer]";

function answerPlaceOf(field: Element): AnswerPlace | undefined {
  if (!(field instanceof HTMLTextAreaElement) || !field.matches(ANSWER_BOX)) return undefined;
  const ask = field.closest(`[${QUESTION}]`)?.getAttribute(QUESTION);
  if (ask == null) return undefined;
  const { selectionDirection: direction, selectionEnd: end, selectionStart: start } = field;
  return { ask, direction, end, start };
}

export function cursorLeftIn(construction: EditorConstruction, field: Element): LeftCursor {
  const { view } = construction;
  const inText = field === view.dom;
  const text = inText ? construction.cursorPlace() : undefined;
  const place = text === undefined ? answerPlaceOf(field) : { text };
  const document = view.dom.closest(`[${DOCUMENT_PLACE}]`);
  if (document === null || !view.dom.isConnected) return { at: undefined, inView: true, place };
  const from = document.getBoundingClientRect();
  const { bottom, left, top } = inText
    ? view.coordsAtPos(view.state.selection.head)
    : field.getBoundingClientRect();
  return {
    at: { left: left - from.left, top: bottom - from.top },
    inView: bottom >= 0 && top <= window.innerHeight,
    place,
  };
}

export function returnToTheCursor(
  { returnCursor, view }: EditorHandle,
  { inView, place }: LeftCursor
): void {
  if (place === undefined) return;
  if ("text" in place) {
    returnCursor(place.text, { reveal: inView });
    return;
  }
  const box = view.dom
    .querySelector(`[${QUESTION}="${CSS.escape(place.ask)}"]`)
    ?.querySelector<HTMLTextAreaElement>(ANSWER_BOX);
  if (box == null) return;
  box.focus({ preventScroll: !inView });
  box.setSelectionRange(place.start, place.end, place.direction);
}
