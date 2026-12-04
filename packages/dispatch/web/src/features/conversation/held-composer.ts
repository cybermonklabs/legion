import type { KeyboardEvent, SyntheticEvent } from "react";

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

/** The fieldset is held, never disabled: capture refuses input while each field stays read-only.
 *  Disabling the fieldset would move focus from its control to the page. */
export function createHeldFieldsetProps(
  sending: boolean,
  stopHeldComposerInput: (event: SyntheticEvent) => void,
  stopHeldComposerKey: (event: KeyboardEvent) => void
) {
  return {
    "aria-disabled": sending || undefined,
    onChangeCapture: stopHeldComposerInput,
    onClickCapture: stopHeldComposerInput,
    onDropCapture: stopHeldComposerInput,
    onInputCapture: stopHeldComposerInput,
    onKeyDownCapture: stopHeldComposerKey,
    onPasteCapture: stopHeldComposerInput,
  };
}
