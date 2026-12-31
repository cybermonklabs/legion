import type { CursorPlace } from "@legion/proof-editor";

import { DOCUMENT_PLACE, type LeftCursor, QUESTION } from "../shell/typing-hold";
import type { EditorConstruction, EditorHandle } from "./editor";

const ANSWER_BOX = "[data-ask-answer]";

type KeptPlace =
  | { readonly ask: string; readonly end: number; readonly start: number }
  | { readonly text: CursorPlace };

interface KeptCursor {
  readonly inView: boolean;
  readonly place: KeptPlace | undefined;
}

function placeOf(construction: EditorConstruction, field: Element): KeptPlace | undefined {
  if (field instanceof HTMLTextAreaElement) {
    const ask = field.closest(`[${QUESTION}]`)?.getAttribute(QUESTION) ?? undefined;
    return ask === undefined
      ? undefined
      : { ask, end: field.selectionEnd, start: field.selectionStart };
  }
  const text = construction.cursorPlace();
  return text === undefined ? undefined : { text };
}

export function cursorLeftIn(construction: EditorConstruction, field: Element): LeftCursor {
  const { view } = construction;
  const place = placeOf(construction, field);
  const document = view.dom.closest(`[${DOCUMENT_PLACE}]`);
  if (document === null || !view.dom.isConnected) {
    return { at: undefined, kept: { inView: true, place } satisfies KeptCursor };
  }
  const from = document.getBoundingClientRect();
  const { bottom, left, top } =
    field === view.dom
      ? view.coordsAtPos(view.state.selection.head)
      : field.getBoundingClientRect();
  const inView = bottom >= 0 && top <= window.innerHeight;
  return {
    at: { left: left - from.left, top: bottom - from.top },
    kept: { inView, place } satisfies KeptCursor,
  };
}

export function returnToTheCursor(handle: EditorHandle, cursor: LeftCursor): void {
  const { inView, place: kept } = cursor.kept as KeptCursor;
  if (kept === undefined) return;
  if ("text" in kept) {
    handle.returnCursor(kept.text, { reveal: inView });
    return;
  }
  const box = handle.view.dom
    .querySelector(`[${QUESTION}="${CSS.escape(kept.ask)}"]`)
    ?.querySelector<HTMLTextAreaElement>(ANSWER_BOX);
  if (box == null) return;
  box.focus({ preventScroll: !inView });
  box.setSelectionRange(kept.start, kept.end);
}
