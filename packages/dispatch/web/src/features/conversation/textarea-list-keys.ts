import type { KeyboardEvent as ReactKeyboardEvent } from "react";

import { inputMethodKey } from "../../hooks/inputMethodKey";
import { listLineNewline } from "./list-line-keys";
import { refusesTyping, replaceNatively } from "./textarea-edit";

/** The key that adds a line in a box: Enter, or Shift+Enter where the box sends on Enter. */
export type NewlineKey = "Enter" | "Shift+Enter";

/** The box's newline key on a list item line (`listLineNewline`). The host names its newline key
 *  and calls this once its own send keys and the reference picker have passed the press. Any
 *  other Enter, Shift+Enter in a box whose newline key is Enter included, keeps its own meaning,
 *  and so does a press another handler took, one of an input method's composition and one in a
 *  box that takes no typing now (`refusesTyping`). The key's edit is one native edit
 *  (`replaceNatively`), which the box's undo history records as one step, so one undo takes back
 *  the one key; the caret then goes where the edit puts it. */
export function textareaListNewline(
  event: KeyboardEvent | ReactKeyboardEvent<HTMLTextAreaElement>,
  field: HTMLTextAreaElement,
  newlineKey: NewlineKey
): boolean {
  if (event.key !== "Enter" || event.ctrlKey || event.metaKey || event.altKey) return false;
  if (event.shiftKey !== (newlineKey === "Shift+Enter")) return false;
  if (event.defaultPrevented || inputMethodKey(event) || refusesTyping(field)) return false;
  const edit = listLineNewline(field.value, field.selectionStart, field.selectionEnd);
  if (edit === undefined) return false;
  // The native edit lifts the box's maxLength while it runs, so an edit past it is refused here.
  // The browser's own newline then adds what still fits, as it does outside a list.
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
