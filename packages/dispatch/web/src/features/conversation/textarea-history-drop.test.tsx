import { expect, test } from "bun:test";
// biome-ignore lint/style/noRestrictedImports: a drag and drop and WebKit's events for a native edit have no user-event form, so the row dispatches the events the browser sends for them.
import { fireEvent, render } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { replaceInTextarea } from "./textarea-edit";
import { announce, box, browserWrite, Page, report, selection } from "./textarea-history-fixture";

const UNDO = "{Control>}z{/Control}";
const REDO = "{Control>}{Shift>}z{/Shift}{/Control}";

/** WebKit's `insertText` command, which happy-dom lacks: unlike Chromium's and Firefox's, it sends
 *  a `beforeinput` before it edits the box that holds the focus, then writes past React's record
 *  of the value, puts the caret after its text and sends `input`. */
function webKitInsertText(_command: string, _ui: boolean, text = ""): boolean {
  const field = document.activeElement;
  if (!(field instanceof HTMLTextAreaElement)) return false;
  announce(field, "insertText");
  const { selectionEnd, selectionStart, value } = field;
  const caret = selectionStart + text.length;
  browserWrite(field, value.slice(0, selectionStart) + text + value.slice(selectionEnd), caret);
  report(field, "insertText");
  return true;
}

// An edit of the app's own made once a drop has settled ends the drop's step, as list typing's
// edit of dropped words does in the drop's own `input`. WebKit sends that edit's `beforeinput` after
// the edit selected the stretch it writes, which is not where the drop settled: the drop's redo
// still puts back the selection the drop settled at.
test("in WebKit, a drop that an edit of the app's own follows redoes to the selection the drop settled at", async () => {
  Object.defineProperty(document, "execCommand", { configurable: true, value: webKitInsertText });
  try {
    const user = userEvent.setup();
    render(<Page />);
    const field = box();
    await user.click(field);
    await user.keyboard("abcd");
    field.setSelectionRange(0, 0);
    fireEvent.drop(field);
    field.setSelectionRange(4, 4);
    announce(field, "insertFromDrop");
    browserWrite(field, "abcd XY", 5, 7);
    report(field, "insertFromDrop");
    field.setSelectionRange(7, 7);
    expect(replaceInTextarea(field, 0, 0, "> ")).toBe("made");
    expect(field.value).toBe("> abcd XY");

    await user.keyboard(UNDO);
    expect([field.value, ...selection(field)]).toEqual(["abcd XY", 7, 7]);
    await user.keyboard(UNDO);
    expect([field.value, ...selection(field)]).toEqual(["abcd", 0, 0]);
    await user.keyboard(REDO);
    expect([field.value, ...selection(field)]).toEqual(["abcd XY", 7, 7]);
  } finally {
    Reflect.deleteProperty(document, "execCommand");
  }
});
