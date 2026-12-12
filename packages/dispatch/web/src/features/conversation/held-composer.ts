import { inputMethodKey } from "@legion/design/hooks/inputMethodKey";
import type { KeyboardEvent } from "react";

/** The keys that only move the focus or the caret, which a send's hold on the composer lets
 *  through: the reader can still move about the draft, and leave the composer by keyboard. */
export const MOVING_KEYS: Readonly<Record<string, true>> = {
  ArrowDown: true,
  ArrowLeft: true,
  ArrowRight: true,
  ArrowUp: true,
  End: true,
  Home: true,
  PageDown: true,
  PageUp: true,
  Tab: true,
};

/** Whether a key the send's hold stops (`stopHeldComposerKey`) is one the hold keeps from the
 *  browser too, as one the composer acts on or one that would type: Enter, with a modifier or
 *  none; Escape; Ctrl/Cmd+K; and, held with no Ctrl or Cmd, a character, Backspace or Delete.
 *  Every other Ctrl/Cmd chord and every function key stay the browser's, so find, copy, select
 *  all, reload, print and zoom still work while the send is out. */
export function heldFromBrowser(event: KeyboardEvent): boolean {
  const { key } = event;
  if (key === "Enter" || key === "Escape") return true;
  if (event.ctrlKey || event.metaKey) return key.toLowerCase() === "k";
  return key.length === 1 || key === "Backspace" || key === "Delete";
}

/** Enter on the line of the issue page's box sends, as the prototype's does, and Shift+Enter
 *  breaks the line (`OutlineLook`). Enter while an input method composes is the method's
 *  (`inputMethodKey`). With the reference picker open, Ctrl/Cmd+Enter sends too, and a plain
 *  Enter that reaches here is one the picker left - it takes the keys it acts on on the field's
 *  own listener (`MentionField`) - so it is the field's own newline, as in every box. */
export function sendOnEnter(
  event: KeyboardEvent<HTMLTextAreaElement>,
  pickerOpen: boolean,
  send: () => void
): void {
  if (inputMethodKey(event)) return;
  if (event.key !== "Enter" || event.shiftKey) return;
  if (pickerOpen && !event.ctrlKey && !event.metaKey) return;
  event.preventDefault();
  send();
}
