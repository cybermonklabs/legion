import { appendToDraft } from "../artifacts/ArtifactUpload";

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

/** How many of the app's own native edits are running now (`insertTextCommand`). */
let nativeEdits = 0;

/** Whether one of the app's own native edits is running now: a write the edit's `input` makes
 *  is part of that command, and no other command may start inside it, which Chromium refuses
 *  with a warning (`shared-draft-guard.ts`). */
export function nativeEditInProgress(): boolean {
  return nativeEdits > 0;
}

/** The browser's `insertText` of `text` over the selection of the box that holds `owner`'s
 *  focus, run as one of the app's own native edits (`nativeEditInProgress`): every such edit
 *  the app makes in a textarea goes through here. */
export function insertTextCommand(owner: Document, text: string): boolean {
  nativeEdits++;
  try {
    return owner.execCommand("insertText", false, text);
  } finally {
    nativeEdits--;
  }
}

/** The edits each box's host has noted it makes of the box's text by a write of its own that
 *  comes with no `input`, in the order it made them (`markHostEdit`). */
const hostEdits = new WeakMap<HTMLTextAreaElement, ((text: string) => string)[]>();

/**
 * Notes that the host of `field` is making `edit` of the box's text by a write of its own, with no
 * `input`: an edit the box makes where the browser makes no native edit of it, such as an
 * attachment's reference that lands while the box does not hold the focus (`appendUploadText`), a
 * pick, or a Quote reply. The box's undo history takes such a write as one undo step of the box's
 * own where the box then holds what the noted edits make of its text, and every other write of the
 * host's as one that replaces the whole draft, which starts the history afresh
 * (`textarea-history.ts`). A box the host does not draw (`null`) keeps no history.
 */
export function markHostEdit(
  field: HTMLTextAreaElement | null,
  edit: (text: string) => string
): void {
  if (field === null) return;
  const edits = hostEdits.get(field);
  if (edits === undefined) hostEdits.set(field, [edit]);
  else edits.push(edit);
}

/** What the edits noted for `field` (`markHostEdit`) make of `text`, in the order they were
 *  made, and the notes go; undefined where none is noted. */
export function takeHostEdits(field: HTMLTextAreaElement, text: string): string | undefined {
  const edits = hostEdits.get(field);
  if (edits === undefined) return undefined;
  hostEdits.delete(field);
  return edits.reduce((edited, edit) => edit(edited), text);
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
    made = insertTextCommand(owner, text);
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

/**
 * Replaces `[start, end)` of `field`'s text with `text` as an edit of the browser's own
 * (`replaceInTextarea`) whose text the box's owner records through `commit`, as it records a
 * write of its own, rather than through the box's own handlers, which take it for the reader's
 * typing: a host's write - a file's reference, a Quote reply - must not dismiss a prompt that
 * typing dismisses, or move the followed blocks as a typed edit moves them. The box then holds
 * what the owner recorded, so the owner's next render writes nothing into it and the browser's
 * undo keeps the edit.
 *
 * Where the edit is not `"made"`, the box's text is as it was, and the caller makes its own write.
 */
export function replaceInTextareaByOwner(
  field: HTMLTextAreaElement,
  start: number,
  end: number,
  text: string,
  commit: () => void
): TextareaEdit {
  // WebKit's beforeinput must not leave a typing range waiting in MentionField either.
  const beforeInput = (event: Event) => event.stopImmediatePropagation();
  let committed = false;
  const input = (event: Event) => {
    event.stopImmediatePropagation();
    commit();
    committed = true;
  };
  field.addEventListener("beforeinput", beforeInput, true);
  field.addEventListener("input", input, true);
  try {
    const edit = replaceInTextarea(field, start, end, text);
    if (edit !== "made") return edit;
    if (!committed) commit();
    // React's public value setter must see the native value too. Otherwise its next onChange
    // can miss an undo back to the value it still tracks. A same-value write keeps native undo.
    const value = field.value;
    field.value = value;
    return "made";
  } finally {
    field.removeEventListener("beforeinput", beforeInput, true);
    field.removeEventListener("input", input, true);
  }
}

/**
 * Whether an attachment's text may be appended to `field` as a native edit now: the box holds
 * the focus of a focused, visible document, takes typing, and still holds `current`, of which
 * `next` is an extension. An unfocused, hidden or stale box is left alone, including its focus
 * and undo history, and no element is focused even briefly.
 */
function takesFocusedAppend(
  field: HTMLTextAreaElement | null,
  current: string,
  next: string
): field is HTMLTextAreaElement {
  return (
    field !== null &&
    field.isConnected &&
    field.ownerDocument.activeElement === field &&
    field.ownerDocument.hasFocus() &&
    field.ownerDocument.visibilityState !== "hidden" &&
    !refusesTyping(field) &&
    field.closest('[hidden], [inert], [aria-hidden="true"]') === null &&
    field.getClientRects().length > 0 &&
    field.ownerDocument.defaultView?.getComputedStyle(field).visibility === "visible" &&
    field.value === current.replace(/\r\n?/g, "\n") &&
    next.startsWith(current)
  );
}

/**
 * Appends `next`'s suffix to the focused box as one native edit, committing through the owner's
 * writer instead of its typing handler (`replaceInTextareaByOwner`). Uploads must not dismiss a
 * typing-only prompt or change the baseline of followed blocks. The caller checks the draft's
 * identity before calling.
 *
 * `false` means the box was left alone (`takesFocusedAppend`), and the caller uses its existing
 * state write.
 */
export function appendInFocusedTextarea(
  field: HTMLTextAreaElement | null,
  current: string,
  next: string,
  commit: () => void
): boolean {
  if (!takesFocusedAppend(field, current, next)) return false;
  const end = field.value.length;
  return replaceInTextareaByOwner(field, end, end, next.slice(current.length), commit) === "made";
}

/**
 * Adds an uploaded file's `text` to the end of an owner's draft (`appendToDraft`): as one native
 * edit of `field` where the box holds the focus and still holds `draft`, the owner's text as the
 * owner last drew it (`appendInFocusedTextarea`), committing through `write`; otherwise through
 * `write` alone, which appends `text` to the draft as it stands then, noted as an edit of the
 * box's own (`markHostEdit`). Several uploads can settle before the owner draws their writes: the
 * first one's edit leaves the box ahead of `draft`, so each after it is the owner's write alone,
 * and no text is lost. A host whose box shows another draft than the upload's hands no `field`.
 */
export function appendUploadText(
  field: HTMLTextAreaElement | null,
  draft: string,
  text: string,
  write: () => void
): void {
  if (appendInFocusedTextarea(field, draft, appendToDraft(draft, text), write)) return;
  markHostEdit(field, (current) => appendToDraft(current, text));
  write();
}

/**
 * Appends `next`'s suffix to the focused box as one native edit whose `input` reaches the box's
 * own change handler, as a typed key's does, for a box whose handler makes the write the caller
 * would make. The edit then goes as typing goes, which keeps the browser's undo of it in every
 * engine. assistant-ui's composer input needs this: it commits each change to its own store
 * before React renders, and a second store written beside the edit would reach React first, so
 * React would write the old text back and then the new, which ends the browser's undo of the edit.
 * The caller checks the draft's identity first.
 *
 * `false` means the box was left alone (`takesFocusedAppend`), and the caller uses its existing
 * state write.
 */
export function appendAsTypedInFocusedTextarea(
  field: HTMLTextAreaElement | null,
  current: string,
  next: string
): boolean {
  if (!takesFocusedAppend(field, current, next)) return false;
  const end = field.value.length;
  return replaceInTextarea(field, end, end, next.slice(current.length)) === "made";
}
