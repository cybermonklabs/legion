import { expect, test } from "bun:test";

import { listTabEdit, textareaListKey } from "./textarea-list-tab";

for (const [before, after, outdent] of [
  ["- Parent\n  - Child\n- Target", "- Parent\n  - Child\n  - Target", false],
  ["9. Parent\n   1. Child\n10. Target", "9. Parent\n   1. Child\n   10. Target", false],
  ["10. Parent\n    1. Child\n11. Target", "10. Parent\n    1. Child\n    11. Target", false],
  [" - Parent\n- Target", " - Parent\n   - Target", false],
  ["-  Parent\n- Target", "-  Parent\n   - Target", false],
  ["10.  Parent\n11. Target", "10.  Parent\n     11. Target", false],
  [
    "- [ ] Parent\n  - [x] Child\n- [ ] Target",
    "- [ ] Parent\n  - [x] Child\n  - [ ] Target",
    false,
  ],
  [
    "- Parent\n- Target\n  continuation\n\n  - Descendant\n- Tail",
    "- Parent\n  - Target\n    continuation\n\n    - Descendant\n- Tail",
    false,
  ],
  [
    "10. Parent\n    - Target\n      - Descendant\n11. Tail",
    "10. Parent\n- Target\n  - Descendant\n11. Tail",
    true,
  ],
  [
    "- Parent\n  - Before\n  - Target\n    more\n- Tail",
    "- Parent\n  - Before\n- Target\n  more\n- Tail",
    true,
  ],
] as const) {
  test(`moves only the item subtree: ${JSON.stringify(before)}`, () => {
    const caret = before.indexOf("Target") + 3;
    const edit = listTabEdit(before, caret, outdent);
    expect(edit).toBeDefined();
    if (edit === undefined) throw new Error("No list edit");
    expect(before.slice(0, edit.start) + edit.replacement + before.slice(edit.end)).toBe(after);
    expect(edit.map(caret)).toBe(after.indexOf("Target") + 3);
  });
}

test("indent preserves the selected text through a following sibling", () => {
  const before = "- Before\n- Target\n- Tail";
  const edit = listTabEdit(before, 14, false);
  expect(edit).toBeDefined();
  if (edit === undefined) throw new Error("No list edit");
  const after = before.slice(0, edit.start) + edit.replacement + before.slice(edit.end);
  const selection = [edit.map(14), edit.map(22)] as const;
  expect(after).toBe("- Before\n  - Target\n- Tail");
  expect(selection).toEqual([16, 24]);
  expect(after.slice(...selection)).toBe("get\n- Ta");
});

for (const continuation of ["continuation", " continuation"]) {
  test(`outdent keeps continuation text: ${JSON.stringify(continuation)}`, () => {
    const before = `- Parent\n  - Target\n${continuation}\n- Tail`;
    const caret = before.indexOf("Target") + 3;
    const edit = listTabEdit(before, caret, true);
    expect(edit).toBeDefined();
    if (edit === undefined) throw new Error("No list edit");
    const after = before.slice(0, edit.start) + edit.replacement + before.slice(edit.end);
    const continuationStart = before.indexOf("continuation");
    const selection = [
      edit.map(continuationStart + 3),
      edit.map(before.indexOf("Tail") + 2),
    ] as const;
    expect(after).toBe("- Parent\n- Target\ncontinuation\n- Tail");
    expect(edit.map(caret)).toBe(14);
    expect(edit.map(continuationStart)).toBe(18);
    expect(selection).toEqual([21, 35]);
    expect(after.slice(...selection)).toBe("tinuation\n- Ta");
  });
}

for (const text of [
  "```md\n- Before\n- Target\n```",
  "    - Before\n    - Target",
  "Before\n\nTarget\n---",
  "Plain Target line",
]) {
  test(`keeps native Tab outside a list: ${JSON.stringify(text)}`, () => {
    expect(listTabEdit(text, text.indexOf("Target") + 3, false)).toBeUndefined();
  });
}

test("top-level outdent leaves the list marker intact", () => {
  expect(listTabEdit("- Before\n- Target", 14, true)?.replacement).toBe("");
});

for (const text of [
  "- Target\n- Next",
  "- Parent\n  - Target\n- Next",
  "- Before\n\nA paragraph\n\n- Target",
]) {
  test(`consumes Tab on a first sibling without an edit: ${JSON.stringify(text)}`, () => {
    const edit = listTabEdit(text, text.indexOf("Target") + 3, false);
    expect(edit?.replacement).toBe("");
    expect(edit?.map(3)).toBe(3);
  });
}

for (const state of ["readOnly", "disabled", "held", "composing", "keyCode229"] as const) {
  test(`leaves ${state} input alone`, () => {
    const field = document.createElement("textarea");
    field.value = "- Before\n- Target";
    field.setSelectionRange(field.value.length, field.value.length);
    field.readOnly = state === "readOnly";
    field.disabled = state === "disabled";
    if (state === "held") {
      const group = document.createElement("fieldset");
      group.setAttribute("aria-disabled", "true");
      group.append(field);
    }
    const event = new KeyboardEvent("keydown", {
      cancelable: true,
      isComposing: state === "composing",
      key: "Tab",
      keyCode: state === "keyCode229" ? 229 : 9,
    });
    expect(textareaListKey(event, field)).toBe(false);
    expect(event.defaultPrevented).toBe(false);
    expect(field.value).toBe("- Before\n- Target");
  });
}
