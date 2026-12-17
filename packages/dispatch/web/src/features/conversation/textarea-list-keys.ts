import { armListTabExit, armsListTabExit, isListTabExit } from "@legion/proof-editor/list-tab-exit";
import type { TextRange } from "@legion/proof-editor/textarea-history";
import type { KeyboardEvent as ReactKeyboardEvent } from "react";

import { inputMethodKey } from "../../hooks/inputMethodKey";
import { moveTheBox } from "../doc/readers-place";
import { type LineEdit, listLineNewline, listLineTab } from "./list-line-keys";
import { refusesTyping, replaceNatively, selectionOf } from "./textarea-edit";

/** Whether the list keys leave a press alone: one another handler took, one of an input method's
 *  composition, and any in a box that takes no typing now (`refusesTyping`). */
function leftAlone(
  event: KeyboardEvent | ReactKeyboardEvent<HTMLTextAreaElement>,
  field: HTMLTextAreaElement
): boolean {
  return event.defaultPrevented || inputMethodKey(event) || refusesTyping(field);
}

/** Whether the edit would take the box's text past its `maxLength`. The native edit lifts that
 *  bound while it runs (`replaceNatively`), so the list refuses such an edit itself. */
function exceedsMaxLength(field: HTMLTextAreaElement, edit: LineEdit): boolean {
  const maxLength = field.maxLength;
  return (
    maxLength >= 0 && field.value.length - (edit.end - edit.start) + edit.text.length > maxLength
  );
}

/** Makes a list edit of the box's text, `edit.text` for `edit.start`..`edit.end`, as one native
 *  edit (`replaceNatively`), which the box's undo history records as one step of its own: its undo
 *  puts back the selection the box held before the edit, and its redo `selection`, which the edit
 *  leaves. The box moves back to where it scrolled from where `keepScroll`. An edit that changes
 *  nothing makes no edit, so it adds no undo step, and leaves the selection where it was.
 *  "tooLong" is an edit that would pass the box's `maxLength` (`exceedsMaxLength`), and "refused"
 *  one the browser could not make, where the selection goes back where it was; neither changes the
 *  text. */
function makeListEdit(
  field: HTMLTextAreaElement,
  edit: LineEdit,
  selection: TextRange,
  keepScroll = false
): "made" | "tooLong" | "refused" {
  if (exceedsMaxLength(field, edit)) return "tooLong";
  if (edit.start === edit.end && edit.text === "") return "made";
  const { scrollTop } = field;
  if (replaceNatively(field, edit.start, edit.end, edit.text, selection) !== "made") {
    return "refused";
  }
  if (keepScroll) moveTheBox(field, scrollTop - field.scrollTop);
  return "made";
}

/** Runs after reference-picker keys. Tab and Shift+Tab move the caret's list item line, or each
 *  list item line a selection touches (`listLineTab`), as one step of the box's undo history
 *  (`makeListEdit`). The caret, and each end of a selection, stay on the characters they stood
 *  at. A key on a list item line that moves nothing is taken with the text and the selection as
 *  they were, so the focus stays in the box; on any other line the key is the browser's. */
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
  const edit = listLineTab(field.value, field.selectionStart, field.selectionEnd, event.shiftKey);
  if (edit === undefined) return false;
  const at = selectionOf(field);
  const selection = { ...at, end: edit.map(at.end), start: edit.map(at.start) };
  if (makeListEdit(field, edit, selection, true) === "refused") return false;
  event.preventDefault();
  event.stopPropagation();
  return true;
}

/** The key that adds a line in a box: Enter, or Shift+Enter where the box sends on Enter. */
export type NewlineKey = "Enter" | "Shift+Enter";

/** The box's newline key on a list item line (`listLineNewline`). The host names its newline key
 *  and calls this once its own send keys and the reference picker have passed the press. Any
 *  other Enter, Shift+Enter in a box whose newline key is Enter included, keeps its own meaning.
 *  The key's edit is one step of the box's undo history (`makeListEdit`), so one undo takes back
 *  the one key. The caret then goes where the edit puts it. */
export function textareaListNewline(
  event: KeyboardEvent | ReactKeyboardEvent<HTMLTextAreaElement>,
  field: HTMLTextAreaElement,
  newlineKey: NewlineKey
): boolean {
  if (event.key !== "Enter" || event.ctrlKey || event.metaKey || event.altKey) return false;
  if (event.shiftKey !== (newlineKey === "Shift+Enter")) return false;
  if (leftAlone(event, field)) return false;
  const edit = listLineNewline(field.value, field.selectionStart, field.selectionEnd);
  if (edit === undefined) return false;
  // An edit past the box's maxLength is refused. The browser's own newline then adds what still
  // fits, as it does outside a list.
  if (makeListEdit(field, edit, { end: edit.caret, start: edit.caret }) !== "made") return false;
  event.preventDefault();
  event.stopPropagation();
  return true;
}
