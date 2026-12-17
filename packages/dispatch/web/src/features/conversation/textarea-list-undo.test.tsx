import { expect, test } from "bun:test";
// biome-ignore lint/style/noRestrictedImports: an input method's composition has no user-event form, so its row dispatches the events the browser sends for it.
import { fireEvent, render } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import {
  box,
  browserWrite,
  directedSelection,
  ListDraft,
  withInsertText,
} from "./textarea-history-fixture";
import { markedSelection } from "./textarea-list-fixture";

const UNDO = "{Control>}z{/Control}";
const REDO = "{Control>}{Shift>}z{/Shift}{/Control}";

const KEYS = { Enter: "{Enter}", "Shift+Tab": "{Shift>}{Tab}{/Shift}", Tab: "{Tab}" } as const;

/** A comment's box holding `marked` without its `|` marks, with the selection they put, in
 *  `direction`, focused, with the page given the browser's `insertText` command. */
async function withListBox(
  marked: string,
  row: (field: HTMLTextAreaElement, user: ReturnType<typeof userEvent.setup>) => Promise<void>,
  direction: "forward" | "backward" = "forward"
): Promise<void> {
  await withInsertText(async () => {
    const user = userEvent.setup();
    render(<ListDraft initial={marked.replaceAll("|", "")} />);
    const field = box();
    await user.click(field);
    const [start, end] = markedSelection(marked);
    field.setSelectionRange(start, end, direction);
    await row(field, user);
  });
}

/** `field`'s text with `|` at each end of its selection, as the rows mark it. */
function marked(field: HTMLTextAreaElement): string {
  const { selectionEnd, selectionStart, value } = field;
  const ends = selectionStart === selectionEnd ? [selectionStart] : [selectionStart, selectionEnd];
  return ends.reduceRight((text, at) => `${text.slice(0, at)}|${text.slice(at)}`, value);
}

// One Undo of a list key puts back the text and the selection from before the key, as the
// document editor's Undo puts back its selection, and Redo puts back the selection the key left.
// `|` marks the selection before the key, and after it.
for (const [key, before, after] of [
  ["Tab", "- One\n- Two\n- Thr|ee", "- One\n- Two\n  - Thr|ee"],
  ["Shift+Tab", "- One\n  - T|wo\n  - Thr|ee", "- One\n- T|wo\n- Thr|ee"],
  ["Enter", "- Alpha Br|avo", "- Alpha Br\n- |avo"],
] as const) {
  test(`one Undo of ${key} puts back its selection, and Redo the key's: ${JSON.stringify(before)}`, async () => {
    await withListBox(before, async (field, user) => {
      await user.keyboard(KEYS[key]);
      expect(marked(field)).toBe(after);
      await user.keyboard(UNDO);
      expect(marked(field)).toBe(before);
      await user.keyboard(REDO);
      expect(marked(field)).toBe(after);
    });
  });
}

test("Undo of Shift+Tab over a selection made backward puts back its direction", async () => {
  await withListBox(
    "- One\n  - T|wo\n  - Thr|ee",
    async (field, user) => {
      await user.keyboard(KEYS["Shift+Tab"]);
      await user.keyboard(UNDO);
      expect(directedSelection(field)).toEqual([
        ...markedSelection("- One\n  - T|wo\n  - Thr|ee"),
        "backward",
      ]);
    },
    "backward"
  );
});

// Two list keys, then two Undos: each Undo puts back the text and selection before its own key.
test("each Undo of two list keys puts back the selection before its own key", async () => {
  await withListBox("- One|", async (field, user) => {
    await user.keyboard(KEYS.Enter);
    await user.keyboard(KEYS.Tab);
    expect(marked(field)).toBe("- One\n  - |");
    await user.keyboard(UNDO);
    expect(marked(field)).toBe("- One\n- |");
    await user.keyboard(UNDO);
    expect(marked(field)).toBe("- One|");
  });
});

// Words typed after a list key are a step of their own: their Undo leaves the key's edit and its
// caret, and the next Undo, of the key, puts back the selection from before the key.
test("Undo of words typed after a list key leaves the key's edit, and the next Undo takes back the key", async () => {
  await withListBox("- One\n- Tw|o", async (field, user) => {
    await user.keyboard(KEYS.Tab);
    await user.keyboard("x");
    expect(marked(field)).toBe("- One\n  - Twx|o");
    await user.keyboard(UNDO);
    expect(marked(field)).toBe("- One\n  - Tw|o");
    await user.keyboard(UNDO);
    expect(marked(field)).toBe("- One\n- Tw|o");
  });
});

// Words an input method composes at the start of a line of two markers go on the outer item's
// line as typed words do, by list typing's rewrite once the composition ends, which is part of
// the composition's one undo step: one Undo gives back the text and the caret before the words.
test("one Undo takes back words composed at a line of two markers with list typing's rewrite of them", async () => {
  await withListBox("- Alpha\n- |- Bravo", async (field, user) => {
    // An input method's composition, which user-event has no form for.
    fireEvent.compositionStart(field);
    const composing = { data: "Zed", inputType: "insertCompositionText", isComposing: true };
    fireEvent(
      field,
      new InputEvent("beforeinput", { bubbles: true, cancelable: true, ...composing })
    );
    browserWrite(field, "- Alpha\n- Zed- Bravo", 13);
    // The composition's own input, which user-event has no form for.
    fireEvent(field, new InputEvent("input", { bubbles: true, ...composing }));
    // happy-dom's CompositionEvent is a plain Event, so the words it carries are set on it.
    fireEvent(
      field,
      Object.assign(new Event("compositionend", { bubbles: true }), { data: "Zed" })
    );
    expect(marked(field)).toBe("- Alpha\n- Zed|\n  - Bravo");

    await user.keyboard(UNDO);
    expect(marked(field)).toBe("- Alpha\n- |- Bravo");
    await user.keyboard(REDO);
    expect(marked(field)).toBe("- Alpha\n- Zed|\n  - Bravo");
  });
});
