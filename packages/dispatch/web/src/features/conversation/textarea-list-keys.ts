import { armListTabExit, armsListTabExit, isListTabExit } from "@legion/proof-editor/list-tab-exit";
import type { TextRange, TextSnapshot } from "@legion/proof-editor/textarea-history";
import type { KeyboardEvent as ReactKeyboardEvent } from "react";

import { inputMethodKey } from "../../hooks/inputMethodKey";
import { moveTheBox } from "../doc/readers-place";
import { diffRange } from "./block-spans";
import {
  type FinishedInput,
  nativeEditOf,
  refusesTyping,
  replaceNatively,
  selectionOf,
} from "./textarea-edit";
import type { SourceEdit } from "./textarea-list-edits";
import { listNewlineEdit } from "./textarea-list-newline";
import { listSelectionTabEdit } from "./textarea-list-tab";
import { listTypingEdit } from "./textarea-list-typing";

/** Whether the list keys and list typing leave an event alone: a press or an input another
 *  handler took, one of an input method's composition, and any in a box that takes no typing now
 *  (`refusesTyping`). */
function leftAlone(
  event: KeyboardEvent | ReactKeyboardEvent<HTMLTextAreaElement> | InputEvent,
  field: HTMLTextAreaElement
): boolean {
  return (
    event.defaultPrevented ||
    ("inputType" in event ? event.isComposing : inputMethodKey(event)) ||
    refusesTyping(field)
  );
}

/** Whether the edit would take the box's text past its `maxLength`. The native edit lifts that
 *  bound while it runs (`replaceNatively`), so the list refuses such an edit itself. */
function exceedsMaxLength(field: HTMLTextAreaElement, edit: SourceEdit): boolean {
  const maxLength = field.maxLength;
  return (
    maxLength >= 0 && field.value.length - (edit.end - edit.start) + edit.text.length > maxLength
  );
}

/** Makes a list edit of the box's text, `edit.text` for `edit.start`..`edit.end`, as one native
 *  edit (`replaceNatively`), which the box's undo history records as one step of its own: its undo
 *  puts back the selection the box held before the edit, and its redo `selection`, which the edit
 *  leaves. An edit that `finishes` a drop or a composition joins that input's step, and one that
 *  finishes a paste is made in its place (`FinishedInput`). The box moves back to where it
 *  scrolled from where `keepScroll`. An edit that changes nothing makes no edit, so it adds no
 *  undo step, and leaves the selection where it was. "tooLong" is an edit that would pass the
 *  box's `maxLength` (`exceedsMaxLength`), and "refused" one the browser could not make, where the
 *  selection goes back where it was; neither changes the text. */
function makeListEdit(
  field: HTMLTextAreaElement,
  edit: SourceEdit,
  selection: TextRange,
  { finishes, keepScroll = false }: { finishes?: FinishedInput; keepScroll?: boolean } = {}
): "made" | "tooLong" | "refused" {
  if (exceedsMaxLength(field, edit)) return "tooLong";
  if (edit.start === edit.end && edit.text === "") return "made";
  const { scrollTop } = field;
  if (replaceNatively(field, edit.start, edit.end, edit.text, selection, finishes) !== "made") {
    return "refused";
  }
  if (keepScroll) moveTheBox(field, scrollTop - field.scrollTop);
  return "made";
}

/** Runs after reference-picker keys. Tab and Shift+Tab move the caret's list item, or every item
 *  a selection touches (`listSelectionTabEdit`), as one step of the box's undo history
 *  (`makeListEdit`). The caret, and each end of a selection, stay where the person put them, moved
 *  only with the text the key changes, but for one before an item's words on its marker line,
 *  which goes where the Proof editor's caret would stand when the key moves that item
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
  const at = selectionOf(field);
  const made = makeListEdit(
    field,
    { end: edit.end, start: edit.start, text: edit.replacement },
    { ...at, end: edit.map(at.end), start: edit.map(at.start) },
    { keepScroll: true }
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
 *  Shift+Enter in a box whose newline key is Enter included, keeps its own meaning. The key's
 *  whole edit is one step of the box's undo history (`makeListEdit`), so one undo takes back the
 *  one key. The caret then goes where the edit puts it. */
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
  // An edit past the box's maxLength is refused. The browser's own newline then adds what still
  // fits, as it does outside a list.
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
 *  edit for them there, the box makes it (`makeListEdit`) in place of the browser's own input, as
 *  one that finishes a paste where the input is one (`FinishedInput`). An edit that adds nothing,
 *  as for blanks alone, makes no edit, so it adds no undo step, and the input is cancelled with
 *  the text and the caret as they were. So is an edit past the box's `maxLength`, as Tab past it
 *  is, since the browser's own input would leave the words on the outer item's line, which
 *  Markdown reads as one item. Any other input is the browser's: an input of another kind, of a
 *  composition or over a selection, the `beforeinput` WebKit fires for an edit of the app's own
 *  (`nativeEditOf`), the list's own and an undo the box's history writes back among them, and any
 *  input in a box that takes no typing now. */
function typeWords(event: InputEvent, field: HTMLTextAreaElement): void {
  if (nativeEditOf(field) !== undefined || !WORDS_INPUTS.has(event.inputType)) return;
  const { selectionStart, selectionEnd } = field;
  if (selectionStart !== selectionEnd || leftAlone(event, field)) return;
  const data = inputWords(event);
  if (data === undefined) return;
  const edit = listTypingEdit(field.value, selectionStart, data);
  if (edit === undefined) return;
  const finishes = event.inputType.startsWith("insertFromPaste") ? "paste" : undefined;
  const caret = { end: edit.caret, start: edit.caret };
  if (makeListEdit(field, edit, caret, { finishes }) === "refused") return;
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
 *  again. The change finishes the input that wrote the words (`finishes`), the drop or the
 *  composition, and the box's history keeps it in that input's one step. Where that change would
 *  pass the box's `maxLength`, the box goes back to `found`, the text and selection a move's
 *  drag found before it deleted the moved words, where it did so before the drop, or else the
 *  words come back out, with the caret at `at`, as typed words past it are cancelled
 *  (`typeWords`); either way the input leaves no undo step. Anything else stays as the browser
 *  wrote it: words with no edit, empty ones among them, a box that takes no typing now, and a text
 *  in another shape. Returns whether the box went back. */
function listWrittenWords(
  field: HTMLTextAreaElement,
  before: string,
  at: number,
  data: string,
  finishes: FinishedInput,
  found?: TextSnapshot
): boolean {
  if (refusesTyping(field)) return false;
  const edit = listTypingEdit(before, at, data);
  if (edit === undefined) return false;
  const written = before.slice(0, at) + writtenPart(field, before, data) + before.slice(at);
  if (field.value !== written) return false;
  const listed = before.slice(0, edit.start) + edit.text + before.slice(edit.end);
  const change = { ...differingRange(written, listed), caret: edit.caret };
  const caret = { end: change.caret, start: change.caret };
  if (makeListEdit(field, change, caret, { finishes }) !== "tooLong") return false;
  const back = found ?? { end: at, start: at, text: before };
  makeListEdit(field, differingRange(written, back.text), back, { finishes });
  return true;
}

/** Puts list typing (`listTypingEdit`) on the box, for every way words go in at its caret, so
 *  that a line of two markers reads as the Proof editor holds it however they came. A cancelable
 *  input's words (`typeWords`) come from the box's native `beforeinput`, since React's
 *  `onBeforeInput` is the `textInput` event, which carries no input type. The words of a
 *  composition and of a drop are read once the browser has written them (`listWrittenWords`): a
 *  composition's at its end, against the text and collapsed caret it started from, and a drop's
 *  at its `input`, against the text its `beforeinput` found, after any deletion of a move, and the
 *  place the browser put them (`droppedAt`). Where list typing takes a move's words back out at
 *  the box's `maxLength`, the box goes back to the text and selection the drag's deletion found,
 *  the moved words where they were, whether that deletion came before the drop or after it, so
 *  the move changes nothing. A composition that starts over a selection is left to the browser,
 *  and so is a composition or a drop the box loses the focus during, or a drop another input
 *  comes between. Returns the step that takes the listeners off. */
export function listenListTyping(field: HTMLTextAreaElement): () => void {
  let composing: { readonly caret: number; readonly value: string } | undefined;
  let dropping:
    | { readonly data: string; readonly dragged: TextSnapshot | undefined; readonly value: string }
    | undefined;
  // The box as the drag's deletion of a move found it, and whether list typing took the move's
  // dropped words back out before that deletion came. Each drag and each drop starts afresh, and
  // so does any input of neither, but an edit of the app's own.
  let dragged: TextSnapshot | undefined;
  let takenBack = false;
  const forgetMove = () => {
    dragged = undefined;
    takenBack = false;
  };
  const listening = new AbortController();
  const { signal } = listening;
  field.addEventListener("dragstart", forgetMove, { signal });
  field.addEventListener("drop", forgetMove, { signal });
  field.addEventListener(
    "beforeinput",
    (event) => {
      dropping = undefined;
      if (event.inputType === "insertFromDrop") {
        const data = inputWords(event);
        if (data && !leftAlone(event, field)) dropping = { data, dragged, value: field.value };
        dragged = undefined;
      } else if (event.inputType === "deleteByDrag") {
        dragged = { ...selectionOf(field), text: field.value };
      } else if (nativeEditOf(field) === undefined) {
        forgetMove();
        typeWords(event, field);
      }
    },
    { signal }
  );
  field.addEventListener(
    "input",
    (event) => {
      const drop = dropping;
      dropping = undefined;
      if (!(event instanceof InputEvent)) return;
      if (event.inputType === "deleteByDrag") {
        if (takenBack && dragged !== undefined) {
          const back = dragged;
          makeListEdit(field, differingRange(field.value, back.text), back, { finishes: "drop" });
          dragged = undefined;
        }
        takenBack = false;
        return;
      }
      if (drop === undefined || event.inputType !== "insertFromDrop") return;
      const at = droppedAt(field, drop.value, writtenPart(field, drop.value, drop.data));
      if (at === undefined) return;
      const back = listWrittenWords(field, drop.value, at, drop.data, "drop", drop.dragged);
      takenBack = back && drop.dragged === undefined;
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
      if (before !== undefined) {
        listWrittenWords(field, before.value, before.caret, event.data, "composition");
      }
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
  return () => listening.abort();
}
