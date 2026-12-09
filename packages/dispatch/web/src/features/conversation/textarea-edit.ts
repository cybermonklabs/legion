/** How a `replaceInTextarea` went. */
export type TextareaEdit =
  /** The browser made the edit as one of its own, which its undo takes back in one step. */
  | "made"
  /** The box takes no typing now - disabled, read-only, or held under `aria-disabled` - so it
   *  takes this edit no more than it takes a key. */
  | "refused"
  /** The browser cannot make the edit: the field cannot take focus, `execCommand` is absent,
   *  or the command declined it. The caller retains its existing state-update path. */
  | "unavailable";

/** Whether `field` takes no typing now: disabled, read-only, or held under `aria-disabled`. An
 *  edit the host would make in it is refused as a key is (`replaceInTextarea`). */
export function refusesTyping(field: HTMLTextAreaElement): boolean {
  return field.disabled || field.readOnly || field.closest('[aria-disabled="true"]') !== null;
}

/**
 * Replaces `[start, end)` of `field`'s text with `text` as an edit of the browser's own
 * (`insertText`), so the browser's undo takes it back in one step, as it takes back a paste: a
 * host's write of `field.value` is no step of that undo, which then cannot take the text back.
 * The range is selected first, which ends the run of typing before it, so the two are two steps.
 * The caret lands after `text`, and the browser fires `input`. WebKit also fires `beforeinput`;
 * Chromium and Firefox do not fire it for this command.
 *
 * `insertText` holds what it writes to the box's `maxLength` and cuts the rest, where the host's
 * own write is held to no bound: a pick can take a decline note past it, and the dialog refuses
 * the note then (`DeclineControl.test.tsx`). So the bound is lifted for the one command and put
 * back, and the edit writes what the host's write did.
 */
export function replaceInTextarea(
  field: HTMLTextAreaElement,
  start: number,
  end: number,
  text: string
): TextareaEdit {
  if (refusesTyping(field)) return "refused";
  const owner = field.ownerDocument;
  if (!field.isConnected || typeof owner.execCommand !== "function") return "unavailable";
  const { selectionDirection, selectionEnd, selectionStart } = field;
  // The command edits the box that holds the focus.
  if (owner.activeElement !== field) field.focus({ preventScroll: true });
  // An inert or hidden field cannot take focus. Never edit whichever other field still has it.
  if (owner.activeElement !== field) return "unavailable";
  const bound = field.getAttribute("maxlength");
  if (bound !== null) field.removeAttribute("maxlength");
  let made = false;
  try {
    field.setSelectionRange(start, end);
    made = owner.execCommand("insertText", false, text);
  } finally {
    if (bound !== null) field.setAttribute("maxlength", bound);
  }
  if (made) {
    // End this command's typing group too, so subsequent typing cannot merge with the pick.
    field.setSelectionRange(field.selectionStart, field.selectionEnd, field.selectionDirection);
    return "made";
  }
  field.setSelectionRange(selectionStart, selectionEnd, selectionDirection);
  return "unavailable";
}
