import type { CursorReturn } from "@legion/proof-editor";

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
  { returnCursor, view }: Pick<EditorHandle, "returnCursor" | "view">,
  { inView, place }: LeftCursor
): CursorReturn {
  if (place === undefined) return "gone";
  if ("text" in place) return returnCursor(place.text, { reveal: inView });
  const box = view.dom
    .querySelector(`[${QUESTION}="${CSS.escape(place.ask)}"]`)
    ?.querySelector<HTMLTextAreaElement>(ANSWER_BOX);
  if (box == null) return "later";
  box.focus({ preventScroll: !inView });
  box.setSelectionRange(place.start, place.end, place.direction);
  return "back";
}
