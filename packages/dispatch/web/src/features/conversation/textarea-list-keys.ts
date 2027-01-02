import type { KeyboardEvent as ReactKeyboardEvent } from "react";

import { inputMethodKey } from "../../hooks/inputMethodKey";
import { replaceNatively } from "../../lib/textarea-edit";
import { listLineNewline } from "./list-line-keys";

export type NewlineKey = "Enter" | "Shift+Enter";

export function textareaListNewline(
  event: KeyboardEvent | ReactKeyboardEvent<HTMLTextAreaElement>,
  field: HTMLTextAreaElement,
  newlineKey: NewlineKey
): boolean {
  if (event.key !== "Enter" || event.ctrlKey || event.metaKey || event.altKey) return false;
  if (event.shiftKey !== (newlineKey === "Shift+Enter")) return false;
  if (event.defaultPrevented || inputMethodKey(event)) return false;
  const edit = listLineNewline(field.value, field.selectionStart, field.selectionEnd);
  if (edit === undefined) return false;
  const { maxLength, value } = field;
  if (maxLength >= 0 && value.length - (edit.end - edit.start) + edit.text.length > maxLength) {
    return false;
  }
  const caret = { end: edit.caret, start: edit.caret };
  if (replaceNatively(field, edit.start, edit.end, edit.text, caret) !== "made") return false;
  event.preventDefault();
  event.stopPropagation();
  return true;
}
