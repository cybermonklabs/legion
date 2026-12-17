import { expect, test } from "bun:test";
// biome-ignore lint/style/noRestrictedImports: a drag and drop and the browser's events for a native edit have no user-event form, so the rows dispatch the events the browser sends for them.
import { fireEvent, render } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { replaceInTextarea, replaceNatively } from "./textarea-edit";
import { announce, box, browserWrite, Page, report, selection } from "./textarea-history-fixture";

const UNDO = "{Control>}z{/Control}";
const REDO = "{Control>}{Shift>}z{/Shift}{/Control}";

/** The engines whose events for the browser's `insertText` command the rows send. */
const ENGINES = ["Chromium", "WebKit"] as const;

/** The browser's `insertText` command, which happy-dom lacks: in WebKit, unlike Chromium and
 *  Firefox, it sends a `beforeinput` before it edits the box that holds the focus; then it writes
 *  past React's record of the value, puts the caret after its text and sends `input`. */
function insertTextOf(engine: (typeof ENGINES)[number]) {
  return (_command: string, _ui: boolean, text = ""): boolean => {
    const field = document.activeElement;
    if (!(field instanceof HTMLTextAreaElement)) return false;
    if (engine === "WebKit") announce(field, "insertText");
    const { selectionEnd, selectionStart, value } = field;
    const caret = selectionStart + text.length;
    browserWrite(field, value.slice(0, selectionStart) + text + value.slice(selectionEnd), caret);
    report(field, "insertText");
    return true;
  };
}

/** Runs `row` in a box of its own holding the typed `abcd`, with the page given `engine`'s
 *  `insertText` command. */
async function withBox(
  engine: (typeof ENGINES)[number],
  row: (field: HTMLTextAreaElement, user: ReturnType<typeof userEvent.setup>) => Promise<void>
): Promise<void> {
  Object.defineProperty(document, "execCommand", {
    configurable: true,
    value: insertTextOf(engine),
  });
  try {
    const user = userEvent.setup();
    render(<Page />);
    const field = box();
    await user.click(field);
    await row(field, user);
  } finally {
    Reflect.deleteProperty(document, "execCommand");
  }
}

/** Drops ` XY`, from elsewhere on the page, at the end of `abcd` while the caret stands at its
 *  start; the selection settles after the dropped text. */
function dropAtEnd(field: HTMLTextAreaElement): void {
  field.setSelectionRange(0, 0);
  fireEvent.drop(field);
  field.setSelectionRange(4, 4);
  announce(field, "insertFromDrop");
  browserWrite(field, "abcd XY", 5, 7);
  report(field, "insertFromDrop");
  field.setSelectionRange(7, 7);
}

for (const engine of ENGINES) {
  // An edit of the app's own made once a drop has settled ends the drop's step. WebKit sends that
  // edit's `beforeinput` after the edit selected the stretch it writes, which is not where the
  // drop settled: the drop's redo still puts back the selection the drop settled at.
  test(`in ${engine}, a drop that an edit of the app's own follows redoes to the selection the drop settled at`, async () => {
    await withBox(engine, async (field, user) => {
      await user.keyboard("abcd");
      dropAtEnd(field);
      expect(replaceInTextarea(field, 0, 0, "> ")).toBe("made");
      expect(field.value).toBe("> abcd XY");

      await user.keyboard(UNDO);
      expect([field.value, ...selection(field)]).toEqual(["abcd XY", 7, 7]);
      await user.keyboard(UNDO);
      expect([field.value, ...selection(field)]).toEqual(["abcd", 0, 0]);
      await user.keyboard(REDO);
      expect([field.value, ...selection(field)]).toEqual(["abcd XY", 7, 7]);
    });
  });

  // An edit that finishes the drop, as list typing's rewrite of dropped words, is a change of the
  // drop's: one undo takes back the drop with it, to the selection the box held before the drop,
  // and one redo makes both again.
  test(`in ${engine}, an edit that finishes a drop is part of the drop's one undo step`, async () => {
    await withBox(engine, async (field, user) => {
      await user.keyboard("abcd");
      dropAtEnd(field);
      expect(replaceNatively(field, 5, 7, "Z", { end: 6, start: 6 }, true)).toBe("made");
      expect(field.value).toBe("abcd Z");

      await user.keyboard(UNDO);
      expect([field.value, ...selection(field)]).toEqual(["abcd", 0, 0]);
      await user.keyboard(REDO);
      expect([field.value, ...selection(field)]).toEqual(["abcd Z", 6, 6]);
      await user.keyboard(UNDO);
      await user.keyboard(UNDO);
      expect(field.value).toBe("");
    });
  });

  // Text moved inside the box, in an engine that inserts it before it deletes it where it was,
  // with an edit that finishes the drop between the two: the move and the edit are one undo step.
  test(`in ${engine}, a move whose insertion an edit of the drop's follows before the deletion is one undo step`, async () => {
    await withBox(engine, async (field, user) => {
      await user.keyboard("abc XYZ");
      field.setSelectionRange(4, 7);
      fireEvent.drop(field);
      field.setSelectionRange(0, 0);
      announce(field, "insertFromDrop");
      browserWrite(field, "XYZabc XYZ", 0, 3);
      report(field, "insertFromDrop");
      expect(replaceNatively(field, 0, 3, "Q", { end: 1, start: 1 }, true)).toBe("made");
      field.setSelectionRange(5, 8);
      announce(field, "deleteByDrag");
      browserWrite(field, "Qabc ", 1);
      report(field, "deleteByDrag");
      expect(field.value).toBe("Qabc ");

      await user.keyboard(UNDO);
      expect([field.value, ...selection(field)]).toEqual(["abc XYZ", 4, 7]);
      await user.keyboard(REDO);
      expect(field.value).toBe("Qabc ");
      await user.keyboard(UNDO);
      await user.keyboard(UNDO);
      expect(field.value).toBe("");
    });
  });
}
