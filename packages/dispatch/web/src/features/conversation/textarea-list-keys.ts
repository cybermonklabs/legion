import { armListTabExit, armsListTabExit, isListTabExit } from "@legion/proof-editor/list-tab-exit";
import type { KeyboardEvent as ReactKeyboardEvent } from "react";

import { inputMethodKey } from "../../hooks/inputMethodKey";
import { moveTheBox } from "../doc/readers-place";
import { diffRange } from "./block-spans";
import type { SourceEdit } from "./textarea-list-edits";
import { listNewlineEdit } from "./textarea-list-newline";
import { listSelectionTabEdit } from "./textarea-list-tab";
import { listTypingEdit } from "./textarea-list-typing";

/** Whether a box takes no typing now: disabled, read only, or inside a part marked disabled, as a
 *  held box is. */
function takesNoTyping(field: HTMLTextAreaElement): boolean {
  return field.disabled || field.readOnly || field.closest('[aria-disabled="true"]') !== null;
}

/** Whether the list keys and list typing leave an event alone: a press or an input another
 *  handler took, one of an input method's composition, and any in a box that takes no typing now
 *  (`takesNoTyping`). */
function leftAlone(
  event: KeyboardEvent | ReactKeyboardEvent<HTMLTextAreaElement> | InputEvent,
  field: HTMLTextAreaElement
): boolean {
  return (
    event.defaultPrevented ||
    ("inputType" in event ? event.isComposing : inputMethodKey(event)) ||
    takesNoTyping(field)
  );
}

/** Whether the browser would truncate the whole edit at the box's `maxLength`. */
function exceedsMaxLength(field: HTMLTextAreaElement, edit: SourceEdit): boolean {
  const maxLength = field.maxLength;
  return (
    maxLength >= 0 && field.value.length - (edit.end - edit.start) + edit.text.length > maxLength
  );
}

/** Whether the list's own native command runs now (`listCommand`). Chromium and Firefox fire only
 *  `input` for `execCommand`, but WebKit also fires a cancelable `beforeinput` for it, with the
 *  command's input type and words, which fails WPT's `input-events/input-events-exec-command.html`
 *  (https://wpt.fyi/results/input-events/input-events-exec-command.html). That input is the
 *  list's own edit, never typing to take in its place (`typeWords`), which would run the command
 *  again inside itself. */
let listCommandRuns = false;

/** Whether the list's own native command runs now, for a host that records each edit's input
 *  type from the box's `beforeinput`: in an engine that fires one for the command, the command
 *  stands in for the paste or the drop whose words it writes, and the host keeps that input's
 *  type (`listCommandRuns`). */
export function listEditRuns(): boolean {
  return listCommandRuns;
}

/** Runs the native `command` on the box's selection, `insertText` with `text` or `delete`, as one
 *  edit whose undo the browser keeps, with `listCommandRuns` set while it runs, and returns
 *  whether the browser made it. */
function listCommand(
  field: HTMLTextAreaElement,
  command: "delete" | "insertText",
  text?: string
): boolean {
  listCommandRuns = true;
  try {
    return field.ownerDocument.execCommand(command, false, text);
  } finally {
    listCommandRuns = false;
  }
}

/** A selection of the box: its two ends and the way the person made it. */
interface BoxSelection {
  readonly start: number;
  readonly end: number;
  readonly direction?: "forward" | "backward" | "none";
}

/** A list edit as the box's Undo and Redo meet it: the text it took out at `start` and the text it
 *  put in there, the length of the whole text it left, and the selection before and after it. */
interface ListStep {
  readonly start: number;
  readonly removed: string;
  readonly inserted: string;
  readonly length: number;
  readonly before: BoxSelection;
  readonly after: BoxSelection;
}

/** Each box's list edits that its Undo can still take back (`undo`) and that its Redo can make
 *  again (`redo`), the latest last. The browser keeps the edits themselves, but its Undo of a
 *  native command selects the text it put back, where the document editor's Undo puts back the
 *  person's selection, so the box keeps the selections. */
const listSteps = new WeakMap<
  HTMLTextAreaElement,
  { readonly undo: ListStep[]; readonly redo: ListStep[] }
>();

/** Makes a list edit of the box's text, `edit.text` for `edit.start`..`edit.end`, as one native
 *  command, whose undo the browser keeps, and leaves `selection`, moving the box back to where it
 *  scrolled from where `keepScroll`. An edit that changes nothing makes no command, so it adds no
 *  undo step, and leaves the selection where it was. "tooLong" is an edit that would pass the
 *  box's `maxLength`, which native insertText would cut, and "refused" one the browser refused,
 *  where the selection goes back where it was; neither changes the text. */
function makeListEdit(
  field: HTMLTextAreaElement,
  edit: SourceEdit,
  selection: BoxSelection,
  keepScroll = false
): "made" | "tooLong" | "refused" {
  if (exceedsMaxLength(field, edit)) return "tooLong";
  if (edit.start === edit.end && edit.text === "") return "made";
  const { selectionStart, selectionEnd, selectionDirection, scrollTop, value } = field;
  // Selecting also closes preceding typing, including for a collapsed insertion.
  field.setSelectionRange(edit.start, edit.end);
  const made =
    edit.text === "" ? listCommand(field, "delete") : listCommand(field, "insertText", edit.text);
  if (!made) {
    field.setSelectionRange(selectionStart, selectionEnd, selectionDirection);
    return "refused";
  }
  // Moving the selection closes this command before the next typing step.
  field.setSelectionRange(selection.start, selection.end, selection.direction);
  if (keepScroll) moveTheBox(field, scrollTop - field.scrollTop);
  let steps = listSteps.get(field);
  if (steps === undefined) {
    steps = { redo: [], undo: [] };
    listSteps.set(field, steps);
  }
  steps.undo.push({
    after: selection,
    before: { direction: selectionDirection, end: selectionEnd, start: selectionStart },
    inserted: edit.text,
    length: field.value.length,
    removed: value.slice(edit.start, edit.end),
    start: edit.start,
  });
  steps.redo.length = 0;
  return "made";
}

/** After the engine's Undo of the box's latest list edit, puts back the selection from before it,
 *  and after its Redo, the selection the edit left. An Undo or a Redo of any other edit, the
 *  person's own typing among them, keeps the engine's selection: the box finds its own edit by the
 *  text that edit leaves in place. */
function followHistory(field: HTMLTextAreaElement, inputType: "historyRedo" | "historyUndo") {
  const steps = listSteps.get(field);
  if (steps === undefined) return;
  const undo = inputType === "historyUndo";
  const [from, to] = undo ? [steps.undo, steps.redo] : [steps.redo, steps.undo];
  const step = from.at(-1);
  if (step === undefined) return;
  const { value } = field;
  const [length, words] = undo
    ? [step.length - step.inserted.length + step.removed.length, step.removed]
    : [step.length, step.inserted];
  if (value.length !== length || !value.startsWith(words, step.start)) return;
  from.pop();
  to.push(step);
  const { direction, end, start } = undo ? step.before : step.after;
  field.setSelectionRange(start, end, direction);
}

/** Runs after reference-picker keys. Tab and Shift+Tab move the caret's list item, or every item
 *  a selection touches (`listSelectionTabEdit`). The browser owns both the edit and its undo
 *  history. The caret, and each end of a selection, stay where the person put them, moved only
 *  with the text the key changes, but for one before an item's words on its marker line, which
 *  goes where the Proof editor's caret would stand when the key moves that item
 *  (`listTabEdit`, `listSelectionTabEdit`). A key that moves nothing leaves the text and the
 *  selection as they were. */
export function textareaListKey(
  event: KeyboardEvent | ReactKeyboardEvent<HTMLTextAreaElement>,
  field: HTMLTextAreaElement
): boolean {
  const tab = event.key === "Tab" && !event.ctrlKey && !event.metaKey && !event.altKey;
  const exit = armsListTabExit(event);
  if ((!tab && !exit) || leftAlone(event, field)) return false;
  if (exit) {
    armListTabExit(field);
    event.preventDefault();
    event.stopPropagation();
    return true;
  }
  if (isListTabExit("nativeEvent" in event ? event.nativeEvent : event)) return false;
  const edit = listSelectionTabEdit(
    field.value,
    field.selectionStart,
    field.selectionEnd,
    event.shiftKey
  );
  if (edit === undefined) return false;
  const made = makeListEdit(
    field,
    { end: edit.end, start: edit.start, text: edit.replacement },
    {
      direction: field.selectionDirection,
      end: edit.map(field.selectionEnd),
      start: edit.map(field.selectionStart),
    },
    true
  );
  if (made === "refused") return false;
  event.preventDefault();
  event.stopPropagation();
  return true;
}

/** The key that adds a line in a box: Enter, or Shift+Enter where the box sends on Enter. */
export type NewlineKey = "Enter" | "Shift+Enter";

/** The box's newline key in a list (`listNewlineEdit`). The host names its newline key and calls
 *  this once its own send keys and the reference picker have passed the press. Any other Enter,
 *  Shift+Enter in a box whose newline key is Enter included, keeps its own meaning. The browser
 *  owns both the edit and its undo history: the key's whole edit is one native command, so one
 *  undo takes back the one key. The caret then goes where the edit puts it. */
export function textareaListNewline(
  event: KeyboardEvent | ReactKeyboardEvent<HTMLTextAreaElement>,
  field: HTMLTextAreaElement,
  newlineKey: NewlineKey
): boolean {
  if (event.key !== "Enter" || event.ctrlKey || event.metaKey || event.altKey) return false;
  if (event.shiftKey !== (newlineKey === "Shift+Enter")) return false;
  const { selectionStart, selectionEnd } = field;
  if (leftAlone(event, field) || selectionStart !== selectionEnd) return false;
  const edit = listNewlineEdit(field.value, selectionStart);
  if (edit === undefined) return false;
  // Native insertText can truncate the new item at maxLength. The browser's own newline then
  // adds what still fits, as it does outside a list.
  if (makeListEdit(field, edit, { end: edit.caret, start: edit.caret }) !== "made") return false;
  event.preventDefault();
  event.stopPropagation();
  return true;
}

/** The inputs that put given words in place of a collapsed selection, as typing does: a typed
 *  character or word, a paste and a yank. Each can be cancelled, so the box makes the list's edit
 *  in its place. A replacement (`insertReplacementText`) puts its words in place of other words
 *  than the selection, and an input method's inputs cannot be cancelled, so neither is here: a
 *  composition's words are read once it ends. Nor is a drop: where the selection stands at a
 *  drop's `beforeinput` differs between engines, so its words are read once the browser has
 *  dropped them (`droppedAt`). */
const WORDS_INPUTS: ReadonlySet<string> = new Set([
  "insertText",
  "insertFromPaste",
  "insertFromPasteAsQuotation",
  "insertFromYank",
]);

/** The words an input puts in: its `data`, as the Input Events spec gives a textarea's paste and
 *  drop, or, as a fallback for an engine that gives none, the plain text of its `dataTransfer`. */
function inputWords(event: InputEvent): string | undefined {
  return event.data || event.dataTransfer?.getData("text/plain");
}

/** Words a cancelable input puts in at the caret (`WORDS_INPUTS`): where `listTypingEdit` has an
 *  edit for them there, the box makes it (`makeListEdit`) in place of the browser's own input. An
 *  edit that adds nothing, as for blanks alone, makes no command, so it adds no undo step, and
 *  the input is cancelled with the text and the caret as they were. So is an edit past the box's
 *  `maxLength`, as Tab past it is, since the browser's own input would leave the words on the
 *  outer item's line, which Markdown reads as one item. Any other input is the browser's: an
 *  input of another kind, of a composition or over a selection, the input of the list's own
 *  command (`listCommandRuns`), and any input in a box that takes no typing now. */
function typeWords(event: InputEvent, field: HTMLTextAreaElement): void {
  if (listCommandRuns || !WORDS_INPUTS.has(event.inputType)) return;
  const { selectionStart, selectionEnd } = field;
  if (selectionStart !== selectionEnd || leftAlone(event, field)) return;
  const data = inputWords(event);
  if (data === undefined) return;
  const edit = listTypingEdit(field.value, selectionStart, data);
  if (edit === undefined) return;
  if (makeListEdit(field, edit, { end: edit.caret, start: edit.caret }) === "refused") return;
  event.preventDefault();
  event.stopPropagation();
}

/** The edit that turns `from` into `to`: `to`'s text for the one range of `from` in which they
 *  differ (`diffRange`). */
function differingRange(from: string, to: string): SourceEdit {
  const { end, start } = diffRange(from, to);
  return { end, start, text: to.slice(start, end + to.length - from.length) };
}

/** The part of the words `data` that the browser wrote into the box, whose text was `before`: all
 *  of them, or the start of them that it kept where it cut them at the box's `maxLength`, which
 *  the box then stands at. */
function writtenPart(field: HTMLTextAreaElement, before: string, data: string): string {
  const { maxLength, value } = field;
  const kept = value.length - before.length;
  return value.length === maxLength && kept > 0 && kept < data.length ? data.slice(0, kept) : data;
}

/** Where the browser put the dropped words `data` into `before`, the box's text as the drop found
 *  it: the place at which the box now holds `before` with `data` put in there. The text alone
 *  decides where it allows one such place. Where it allows more, as beside words like the dropped
 *  ones, the selection the browser left over the dropped words, or a caret right after them,
 *  decides among them. Undefined where neither finds a place, as where the browser changed the
 *  words. */
function droppedAt(field: HTMLTextAreaElement, before: string, data: string): number | undefined {
  const { selectionEnd, selectionStart, value } = field;
  if (value.length !== before.length + data.length) return undefined;
  // A place keeps the text before it and after it: it is no later than the start both texts
  // share, and no earlier than the end they share.
  const { start } = diffRange(before, value);
  let shared = 0;
  while (shared < before.length && before.at(-1 - shared) === value.at(-1 - shared)) shared++;
  const places: number[] = [];
  for (let at = before.length - shared; at <= start; at++) {
    if (value.startsWith(data, at)) places.push(at);
  }
  if (places.length === 1) return places[0];
  const selected =
    selectionEnd - selectionStart === data.length
      ? selectionStart
      : selectionStart === selectionEnd
        ? selectionEnd - data.length
        : undefined;
  return selected !== undefined && places.includes(selected) ? selected : undefined;
}

/** The words `data` the browser has already written into the box at `at` of `before`, the box's
 *  text before them, as a composition's end and a drop find them. Where the box holds `before`
 *  with `data` at `at`, or with the part of them the browser kept at the box's `maxLength`
 *  (`writtenPart`), and `listTypingEdit` has an edit for `data` there, the box changes what
 *  differs between its text and that edit's text (`makeListEdit`), and the caret goes where the
 *  edit puts it: after the words, or back at `at` for blanks alone, which the change takes out
 *  again. The browser has already made its own undo step for the words, so this is a second one,
 *  after it. Where that change would pass the box's `maxLength`, the words come back out, with
 *  the caret at `at`, as typed words past it are cancelled (`typeWords`). Anything else stays as
 *  the browser wrote it: words with no edit, empty ones among them, a box that takes no typing
 *  now, and a text in another shape. */
function listWrittenWords(
  field: HTMLTextAreaElement,
  before: string,
  at: number,
  data: string
): void {
  if (takesNoTyping(field)) return;
  const edit = listTypingEdit(before, at, data);
  if (edit === undefined) return;
  const written = before.slice(0, at) + writtenPart(field, before, data) + before.slice(at);
  if (field.value !== written) return;
  const listed = before.slice(0, edit.start) + edit.text + before.slice(edit.end);
  const change = { ...differingRange(written, listed), caret: edit.caret };
  if (makeListEdit(field, change, { end: change.caret, start: change.caret }) === "tooLong") {
    makeListEdit(field, differingRange(written, before), { end: at, start: at });
  }
}

/** Puts list typing (`listTypingEdit`) on the box, for every way words go in at its caret, so
 *  that a line of two markers reads as the Proof editor holds it however they came. A cancelable
 *  input's words (`typeWords`) come from the box's native `beforeinput`, since React's
 *  `onBeforeInput` is the `textInput` event, which carries no input type. The words of a
 *  composition and of a drop are read once the browser has written them (`listWrittenWords`): a
 *  composition's at its end, against the text and collapsed caret it started from, and a drop's
 *  at its `input`, against the text its `beforeinput` found, after any deletion of a move, and the
 *  place the browser put them (`droppedAt`). A composition that starts over a selection is left
 *  to the browser, and so is a composition or a drop the box loses the focus during, or a drop
 *  another input comes between. Its Undo and Redo of a list edit put back that edit's selections
 *  (`followHistory`). Returns the step that takes the listeners off. */
export function listenListTyping(field: HTMLTextAreaElement): () => void {
  let composing: { readonly caret: number; readonly value: string } | undefined;
  let dropping: { readonly data: string; readonly value: string } | undefined;
  const listening = new AbortController();
  const { signal } = listening;
  field.addEventListener(
    "beforeinput",
    (event) => {
      dropping = undefined;
      if (event.inputType === "insertFromDrop") {
        const data = inputWords(event);
        if (data && !leftAlone(event, field)) dropping = { data, value: field.value };
      } else typeWords(event, field);
    },
    { signal }
  );
  field.addEventListener(
    "input",
    (event) => {
      const drop = dropping;
      dropping = undefined;
      if (!(event instanceof InputEvent)) return;
      if (event.inputType === "historyUndo" || event.inputType === "historyRedo") {
        followHistory(field, event.inputType);
        return;
      }
      // Any other edit but the list's own ends what the browser can redo.
      if (!listCommandRuns) listSteps.get(field)?.redo.splice(0);
      if (drop === undefined || event.inputType !== "insertFromDrop") return;
      const at = droppedAt(field, drop.value, writtenPart(field, drop.value, drop.data));
      if (at !== undefined) listWrittenWords(field, drop.value, at, drop.data);
    },
    { signal }
  );
  field.addEventListener(
    "compositionstart",
    () => {
      const { selectionEnd, selectionStart, value } = field;
      composing = selectionStart === selectionEnd ? { caret: selectionStart, value } : undefined;
    },
    { signal }
  );
  field.addEventListener(
    "compositionend",
    (event) => {
      const before = composing;
      composing = undefined;
      if (before !== undefined) listWrittenWords(field, before.value, before.caret, event.data);
    },
    { signal }
  );
  field.addEventListener(
    "blur",
    () => {
      composing = undefined;
      dropping = undefined;
    },
    { signal }
  );
  return () => {
    listening.abort();
    listSteps.delete(field);
  };
}
