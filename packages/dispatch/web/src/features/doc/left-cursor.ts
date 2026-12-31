import { DOCUMENT_PLACE, type LeftCursor } from "../shell/typing-hold";
import type { EditorConstruction } from "./editor";

export function cursorLeftIn({ view }: EditorConstruction, field: Element): LeftCursor {
  const document = view.dom.closest(`[${DOCUMENT_PLACE}]`);
  if (document === null || !view.dom.isConnected) return { at: undefined };
  const from = document.getBoundingClientRect();
  const { bottom, left } =
    field === view.dom
      ? view.coordsAtPos(view.state.selection.head)
      : field.getBoundingClientRect();
  return { at: { left: left - from.left, top: bottom - from.top } };
}
