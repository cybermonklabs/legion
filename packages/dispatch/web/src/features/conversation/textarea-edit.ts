import type { TextRange } from "@legion/proof-editor/textarea-history";

/** How a `replaceInTextarea` went. */
export type TextareaEdit =
  /** The browser made the edit as a native edit of its own, which fires `input`, so the box's own
   *  undo history records it as one step. */
  | "made"
  /** The box takes no typing now - disabled, read-only, or held under `aria-disabled` - so it
   *  takes this edit no more than it takes a key. */
  | "refused"
  /** The browser cannot make the edit: the field cannot take focus, `execCommand` is absent,
   *  or the command declined it; or the box takes its host's write (`HOST_WRITES_ATTRIBUTE`).
   *  The caller then makes its own state write. */
  | "unavailable";

/** Whether `field` takes no typing now: disabled, read-only, or held under `aria-disabled`. An
 *  edit the host would make in it is refused as a key is (`replaceInTextarea`). */
export function refusesTyping(field: HTMLTextAreaElement): boolean {
  return field.disabled || field.readOnly || field.closest('[aria-disabled="true"]') !== null;
}

/** The selection of `field`, held inside its text, in its direction: a value written with CR LF
 *  reads with LF alone, and a DOM that counts the CRs in the selection (happy-dom) would put it
 *  past the text's end. A selection of no text, or whose direction reads "none", has none. */
export function selectionOf(field: HTMLTextAreaElement): TextRange {
  const { length } = field.value;
  const start = Math.min(field.selectionStart, length);
  const end = Math.min(field.selectionEnd, length);
  const direction = field.selectionDirection;
  return direction !== "none" && start < end ? { direction, end, start } : { end, start };
}

/** An input of the browser's that an edit of the app's own finishes: list typing's rewrite of the
 *  words a drop or an input method's composition put in, which the box's undo history keeps in
 *  that input's one step (`textarea-history.ts`), and list typing's edit in place of a paste it
 *  cancelled, a step of its own, which a host reports as that paste (`MentionField`). */
export type FinishedInput = "drop" | "composition" | "paste";

/** One of the app's own native edits of a box (`insertTextCommand`): the selection the box held
 *  before the edit's helper moved the focus or the selection (`found`), the selection the helper
 *  sets once the edit is made (`settled`), where it sets one, and the input it finishes
 *  (`finishes`), where it finishes one. */
interface NativeEdit {
  readonly found: TextRange;
  readonly settled?: TextRange;
  readonly finishes?: FinishedInput;
}

/** The app's own native edit running now (`insertTextCommand`), with the box it edits. */
let nativeEdit: (NativeEdit & { readonly field: HTMLTextAreaElement }) | undefined;

/** The app's own native edit running now in `field`, or undefined where none runs in it: the
 *  box's undo history takes the `input` such an edit fires as a step of its own, whose undo puts
 *  back the selection the edit found and whose redo puts back the one it settles at, or the one
 *  the `input` left where the edit names none, or as a change of the input it finishes
 *  (`textarea-history.ts`). */
export function nativeEditOf(field: HTMLTextAreaElement): NativeEdit | undefined {
  return nativeEdit?.field === field ? nativeEdit : undefined;
}

/** The browser's `insertText` of `text` over the selection of `field`, which holds its document's
 *  focus, run as one of the app's own native edits (`nativeEditOf`): every such edit the app makes
 *  in a textarea goes through here. `found` is the box's selection as the helper found it, read
 *  (`selectionOf`) before the helper moved the focus or selected the stretch the edit writes, a
 *  selection a script set among them. `settled` is the selection the helper sets once the edit is
 *  made, where it sets another than the caret after `text` that the browser leaves. */
function insertTextCommand(
  field: HTMLTextAreaElement,
  found: TextRange,
  text: string,
  settled?: TextRange,
  finishes?: FinishedInput
): boolean {
  const outer = nativeEdit;
  nativeEdit = { field, finishes, found, settled };
  try {
    return field.ownerDocument.execCommand("insertText", false, text);
  } finally {
    nativeEdit = outer;
  }
}

/** One edit a box's host noted it makes of the box's text (`markHostEdit`), with the box's
 *  selection as the host noted it and its place in the order of every host's notes. */
interface HostEdit {
  readonly edit: (text: string) => string;
  readonly found: TextRange;
  readonly order: number;
}

/** The edits each box's host has noted it makes of the box's text by a write of its own that
 *  comes with no `input` (`markHostEdit`). */
const hostEdits = new WeakMap<HTMLTextAreaElement, HostEdit[]>();

/** The place of the newest note in the order of every host's notes. */
let hostEditOrder = 0;

/**
 * Notes that the host of `field` is making `edit` of the box's text by a write of its own, with no
 * `input`: an edit the box makes where the browser makes no native edit of it, such as an
 * attachment's reference that lands while the box does not hold the focus (`appendUploadText`), a
 * pick, or a Quote reply. Where the box then holds what the noted edits make of its text, the
 * box's undo history takes each of them as an undo step of the box's own, in the order the hosts
 * noted them, and every other write of the host's as one that replaces the whole draft, which
 * starts the history afresh (`textarea-history.ts`). The box's selection is read with the note,
 * just before the write: the first step's undo puts it back, as a native edit's puts back the one
 * it found, however it was set. A host notes only a write it makes: a write its owner declines
 * leaves no note. A box the host does not draw (`null`) keeps no history.
 */
export function markHostEdit(
  field: HTMLTextAreaElement | null,
  edit: (text: string) => string
): void {
  if (field === null) return;
  const note = { edit, found: selectionOf(field), order: ++hostEditOrder };
  const edits = hostEdits.get(field);
  if (edits === undefined) hostEdits.set(field, [note]);
  else edits.push(note);
}

/** Forgets edits superseded by a whole-draft replacement, without running their writers. */
export function forgetHostEdits(fields: Iterable<HTMLTextAreaElement>): void {
  for (const field of fields) hostEdits.delete(field);
}

/** The edits noted for some of a draft's boxes (`takeHostEdits`): what each makes of the text in
 *  turn, the last what they all make, and the selection of the box the first was noted on, as it
 *  was noted. */
export interface TakenHostEdits {
  readonly found: TextRange;
  readonly texts: readonly string[];
}

/** What each edit noted for any of `fields` (`markHostEdit`) makes of `text` in turn, in the
 *  order the hosts noted them across the fields, and the notes go; none where none is noted. */
export function takeHostEdits(
  fields: Iterable<HTMLTextAreaElement>,
  text: string
): TakenHostEdits | undefined {
  const notes: HostEdit[] = [];
  for (const field of fields) {
    const edits = hostEdits.get(field);
    if (edits === undefined) continue;
    hostEdits.delete(field);
    notes.push(...edits);
  }
  notes.sort((left, right) => left.order - right.order);
  const [first] = notes;
  if (first === undefined) return undefined;
  const texts: string[] = [];
  let edited = text;
  for (const { edit } of notes) {
    edited = edit(edited);
    texts.push(edited);
  }
  return { found: first.found, texts };
}

/**
 * The mark of an element whose page answers each move of the page's selection inside it: a
 * row's document editor, which puts its caret back in the row's block (`issue-page/node-caret.ts`,
 * `StagedDocument.tsx`). WebKit reports a box's own native edit as such a move, and the answer
 * takes the focus from a box drawn there, so a box inside the mark takes its host's write instead
 * (`replaceInTextarea`). A list key's edit stays the browser's own there (`replaceNatively`).
 */
export const HOST_WRITES_ATTRIBUTE = "data-host-writes";

/**
 * Replaces `[start, end)` of `field`'s text with `text` as a native edit of the browser's
 * (`replaceNatively`), except in a box inside `HOST_WRITES_ATTRIBUTE`, which takes no native edit
 * from here: its caller makes its host's write.
 */
export function replaceInTextarea(
  field: HTMLTextAreaElement,
  start: number,
  end: number,
  text: string,
  settled?: TextRange
): TextareaEdit {
  if (field.closest(`[${HOST_WRITES_ATTRIBUTE}]`) !== null) {
    return refusesTyping(field) ? "refused" : "unavailable";
  }
  return replaceNatively(field, start, end, text, settled);
}

/**
 * Replaces `[start, end)` of `field`'s text with `text` as a native edit of the browser's
 * (`insertText`), as the browser makes a paste: it fires `input`, and the box's own undo history
 * records it as one step, apart from the typing before it and after it (`textarea-history.ts`).
 * The caret lands after `text`, or the edit settles at `settled`, in its direction, where the
 * caller names that selection: the history records it as the one the edit's redo puts back
 * (`nativeEditOf`). An edit that `finishes` a drop or a composition the box is taking stays in
 * that input's one step; one that finishes a paste, made in its place, is a step of its own, as
 * the paste would be. WebKit also fires `beforeinput`; Chromium and Firefox do not fire it for
 * this command.
 *
 * `insertText` holds what it writes to the box's `maxLength` and cuts the rest, where the host's
 * own write is held to no bound: a pick can take a decline note past it, and the dialog refuses
 * the note then (`DeclineControl.test.tsx`). So the bound is lifted for the one command and put
 * back, and the edit writes what the host's write did.
 */
export function replaceNatively(
  field: HTMLTextAreaElement,
  start: number,
  end: number,
  text: string,
  settled?: TextRange,
  finishes?: FinishedInput
): TextareaEdit {
  if (refusesTyping(field)) return "refused";
  const owner = field.ownerDocument;
  if (!field.isConnected || typeof owner.execCommand !== "function") return "unavailable";
  // The selection the edit finds, read before the focus or the stretch it writes moves it: what
  // the edit's undo puts back.
  const found = selectionOf(field);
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
    made = insertTextCommand(field, found, text, settled, finishes);
  } finally {
    if (bound !== null) field.setAttribute("maxlength", bound);
  }
  if (!made) {
    field.setSelectionRange(selectionStart, selectionEnd, selectionDirection);
    return "unavailable";
  }
  if (settled !== undefined) {
    field.setSelectionRange(settled.start, settled.end, settled.direction ?? "none");
  }
  return "made";
}

/** `text` with `[start, end)` replaced by `insert`: what a box holds once `replaceInTextarea`
 *  has made that edit, and so what a host writes where the browser makes no such edit. */
export function spliceText(text: string, start: number, end: number, insert: string): string {
  return text.slice(0, start) + insert + text.slice(end);
}

/** A caller's way of making `replaceInTextarea`'s edit, under its own rule of when the edit may
 *  move the focus into the box. */
export type TextareaEditor = (
  field: HTMLTextAreaElement,
  start: number,
  end: number,
  text: string,
  settled?: TextRange
) => TextareaEdit;

/**
 * Replaces `[start, end)` of `field`'s text with `text` as a native edit through `edit`
 * (`replaceInTextarea` where the caller hands none), settling at `settled`. Where the browser
 * makes no such edit, or no box is drawn, this answers "unavailable" and notes the same splice
 * (`spliceText`) as an edit of the box's own (`markHostEdit`): the caller then writes that splice
 * itself, and the box's undo history takes the write as one step only while it is exactly the
 * noted splice (`textarea-history.ts`). A refused edit and a made one leave no note: the box
 * takes no typing, or the edit's own `input` reached the history.
 */
export function replaceInTextareaOrNote(
  field: HTMLTextAreaElement | null,
  start: number,
  end: number,
  text: string,
  settled?: TextRange,
  edit: TextareaEditor = replaceInTextarea
): TextareaEdit {
  const made = field === null ? "unavailable" : edit(field, start, end, text, settled);
  if (made === "unavailable") {
    markHostEdit(field, (current) => spliceText(current, start, end, text));
  }
  return made;
}

/**
 * Replaces `[start, end)` of `field`'s text with `text` as a native edit of the browser's
 * (`replaceInTextarea`) whose text the box's owner records through `commit`, as it records a
 * write of its own, rather than through the box's own handlers, which take it for the reader's
 * typing: a host's write - a file's reference, a Quote reply - must not dismiss a prompt that
 * typing dismisses, or move the followed blocks as a typed edit moves them. The box then holds
 * what the owner recorded, so the owner's next render writes nothing into it, and the box's own
 * undo history keeps the edit as the one step its `input` made.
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
    // can miss an undo back to the value it still tracks. A write of the same value leaves the
    // box's text and selection as they are.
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
 * `false` means the box was left alone (`takesFocusedAppend`), and the caller makes its own state
 * write.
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

/** `text` added to the end of a draft, a space apart from what is already there. */
export function appendToDraft(draft: string, text: string): string {
  return `${draft}${draft.length === 0 || /\s$/.test(draft) ? "" : " "}${text}`;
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
 * would make. The edit then goes as typing goes, and the box's own undo history records it as one
 * step. assistant-ui's composer input needs this: it commits each change to its own store before
 * React renders, and a second store written beside the edit would reach React first, so React
 * would write the old text back and then the new. The caller checks the draft's identity first.
 *
 * `false` means the box was left alone (`takesFocusedAppend`), and the caller makes its own state
 * write.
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
