import { expect, setSystemTime, test } from "bun:test";
import type { Node } from "@milkdown/kit/prose/model";
import { TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";

import { listTabPlugin } from "../src/list-tab";
import { checkListKeyCarets, type Item, itemsOf, LIST_KEYS, LIST_KINDS } from "./list-key-carets";
import {
  type MarksEditor,
  pressKey,
  press as pressWith,
  typeText,
  withMarksEditor,
} from "./marks-editor";
import { placeCaret } from "./paste";
import { type Room, SHARED_UNDO, withTwoEditors } from "./two-editors";

const LISTS = [
  "9. Parent\n   1. Child\n10. Target\n",
  "- Parent\n  - Child\n- Target\n",
  "- [ ] Parent\n  - [x] Child\n- [ ] Target\n",
];

for (const markdown of LISTS) {
  test(`one undo restores an imported list after each list key: ${JSON.stringify(markdown)}`, async () => {
    await withMarksEditor(
      "",
      ({ handle, press, view }) => {
        handle.setMarkdown(markdown);
        let caret = 0;
        view.state.doc.descendants((node, pos) => {
          if (node.isText && node.text?.includes("Target"))
            caret = pos + node.text.indexOf("Target") + 3;
        });
        view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, caret)));
        view.dom.focus();
        const before = view.state.doc.toJSON();
        press("Tab");
        const nested = view.state.doc.toJSON();
        expect(nested).not.toEqual(before);
        press("Shift-Tab");
        expect(view.state.doc.toJSON()).toEqual(before);
        press("Mod-z");
        expect(view.state.doc.toJSON()).toEqual(nested);
        press("Mod-z");
        expect(view.state.doc.toJSON()).toEqual(before);
      },
      { proofMarks: false }
    );
  });
}

for (const [key, offset] of [
  ["Enter", 3],
  ["Backspace", 0],
] as const) {
  for (const markdown of LISTS) {
    test(`one undo restores an imported list after ${key} as the first edit: ${JSON.stringify(markdown)}`, async () => {
      await withMarksEditor(
        "",
        ({ handle, press, view }) => {
          handle.setMarkdown(markdown);
          let caret = 0;
          view.state.doc.descendants((node, pos) => {
            if (node.isText && node.text?.includes("Target"))
              caret = pos + node.text.indexOf("Target") + offset;
          });
          view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, caret)));
          view.dom.focus();
          const before = view.state.doc.toJSON();
          press(key);
          expect(view.state.doc.toJSON()).not.toEqual(before);
          press("Mod-z");
          expect(view.state.doc.toJSON()).toEqual(before);
        },
        { proofMarks: false }
      );
    });
  }
}

function caretAtEndOfTarget(view: EditorView): void {
  let caret = 0;
  view.state.doc.descendants((node, pos) => {
    if (node.isText && node.text?.includes("Target"))
      caret = pos + node.text.indexOf("Target") + "Target".length;
  });
  view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, caret)));
  view.dom.focus();
}

for (const markdown of LISTS) {
  test(`one undo after typed words and Enter takes back the Enter and keeps the words: ${JSON.stringify(markdown)}`, async () => {
    await withMarksEditor(
      markdown,
      ({ press, view }) => {
        caretAtEndOfTarget(view);
        typeText(view, " now");
        const typed = view.state.doc.toJSON();
        press("Enter");
        expect(view.state.doc.toJSON()).not.toEqual(typed);
        press("Mod-z");
        expect(view.state.doc.toJSON()).toEqual(typed);
      },
      { proofMarks: false }
    );
  });

  test(`one undo after typed words, Enter and Backspace brings the new item back and keeps the words: ${JSON.stringify(markdown)}`, async () => {
    await withMarksEditor(
      markdown,
      ({ press, view }) => {
        caretAtEndOfTarget(view);
        typeText(view, " now");
        press("Enter");
        const split = view.state.doc.toJSON();
        press("Backspace");
        expect(view.state.doc.toJSON()).not.toEqual(split);
        press("Mod-z");
        expect(view.state.doc.toJSON()).toEqual(split);
      },
      { proofMarks: false }
    );
  });
}

for (const markdown of LISTS) {
  test(`shared undo takes back one list key at a time: ${JSON.stringify(markdown)}`, async () => {
    await withMarksEditor(
      markdown,
      ({ press, view }) => {
        let caret = 0;
        view.state.doc.descendants((node, pos) => {
          if (node.isText && node.text?.includes("Target"))
            caret = pos + node.text.indexOf("Target") + 3;
        });
        view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, caret)));
        view.dom.focus();
        const before = view.state.doc.toJSON();
        press("Tab");
        const nested = view.state.doc.toJSON();
        expect(nested).not.toEqual(before);
        press("Mod-z");
        expect(view.state.doc.toJSON()).toEqual(before);
        press("Tab");
        press("Shift-Tab");
        expect(view.state.doc.toJSON()).toEqual(before);
        press("Mod-z");
        expect(view.state.doc.toJSON()).toEqual(nested);
        expect(view.state.selection.$anchor.parent.textContent).toBe("Target");
        expect(view.state.selection.$anchor.parentOffset).toBe(3);
        press("Shift-Tab");
        expect(view.state.doc.toJSON()).toEqual(before);
      },
      { proofMarks: false, undo: "shared" }
    );
  });
}

test("Shift+Tab restarts an adopted ordered list and one undo restores the document", async () => {
  const markdown = "- First item\n\n  7. Before\n  8. Lift me\n  9. Stay nested\n\n- Last item\n";
  await withMarksEditor(
    "",
    ({ handle, press, view }) => {
      handle.setMarkdown(markdown);
      let caret = 0;
      view.state.doc.descendants((node, pos) => {
        if (node.isText && node.text?.includes("Lift me"))
          caret = pos + node.text.indexOf("Lift me") + 3;
      });
      view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, caret)));
      view.dom.focus();
      const before = view.state.doc.toJSON();
      press("Shift-Tab");

      const list = view.state.doc.firstChild;
      expect(list?.type.name).toBe("bullet_list");
      expect(list?.childCount).toBe(3);
      expect(list?.firstChild?.firstChild?.textContent).toBe("First item");
      const original = list?.firstChild?.lastChild;
      expect(original?.type.name).toBe("ordered_list");
      expect(original?.attrs.order).toBe(7);
      expect(original?.textContent).toBe("Before");
      const lifted = list?.child(1);
      expect(lifted?.firstChild?.textContent).toBe("Lift me");
      const adopted = lifted?.lastChild;
      expect(adopted?.type.name).toBe("ordered_list");
      expect(adopted?.attrs.order).toBe(1);
      expect(adopted?.textContent).toBe("Stay nested");
      expect(list?.lastChild?.textContent).toBe("Last item");
      expect(view.state.selection.$anchor.parent.textContent).toBe("Lift me");
      expect(view.state.selection.$anchor.parentOffset).toBe(3);
      expect(view.state.selection.empty).toBe(true);

      press("Mod-z");
      expect(view.state.doc.toJSON()).toEqual(before);
      expect(view.state.selection.from).toBe(caret);
      expect(view.state.selection.empty).toBe(true);
    },
    { proofMarks: false }
  );
});

function placeAfter(view: EditorView, word: string): void {
  let caret = -1;
  view.state.doc.descendants((node, pos) => {
    if (node.isText && node.text === word) caret = pos + word.length;
  });
  view.dom.focus();
  placeCaret(view, caret);
}

function undoTo(
  { alice, bob, sync }: Room,
  expected: Item[],
  caret: [words: string, offset: number]
): void {
  expect(pressKey(alice, "Mod-z").defaultPrevented).toBe(true);
  sync();
  for (const view of [alice, bob]) expect(itemsOf(view.state.doc)).toEqual(expected);
  const { $anchor } = alice.state.selection;
  expect([$anchor.parent.textContent, $anchor.parentOffset]).toEqual(caret);
}

for (const spaced of [false, true]) {
  test(`shared Undo reverses Tab and Shift-Tab one key at a time, pressed ${spaced ? "further apart than Yjs's capture time" : "at once"}`, async () => {
    const before: Item[] = [
      ["A", null],
      ["B", "A"],
      ["C", null],
      ["D", null],
    ];
    const nested: Item[] = [
      ["A", null],
      ["B", "A"],
      ["C", null],
      ["D", "C"],
    ];
    await withTwoEditors(
      "- A\n  - B\n- C\n- D\n",
      (room) => {
        const { alice } = room;
        placeAfter(alice, "D");
        expect(pressKey(alice, "Tab").defaultPrevented).toBe(true);
        expect(itemsOf(alice.state.doc)).toEqual(nested);
        if (spaced) setSystemTime(Date.now() + 1000);
        try {
          expect(pressKey(alice, "Shift-Tab").defaultPrevented).toBe(true);
          expect(itemsOf(alice.state.doc)).toEqual(before);
          undoTo(room, nested, ["D", 1]);
          undoTo(room, before, ["D", 1]);
        } finally {
          setSystemTime();
        }
      },
      SHARED_UNDO
    );
  });
}

test("shared Undo reverses Tab pressed right after typing and keeps the typing", async () => {
  await withTwoEditors(
    "- A\n- B\n",
    (room) => {
      const { alice } = room;
      placeAfter(alice, "B");
      typeText(alice, "x");
      expect(pressKey(alice, "Tab").defaultPrevented).toBe(true);
      expect(itemsOf(alice.state.doc)).toEqual([
        ["A", null],
        ["Bx", "A"],
      ]);
      undoTo(
        room,
        [
          ["A", null],
          ["Bx", null],
        ],
        ["Bx", 2]
      );
      undoTo(
        room,
        [
          ["A", null],
          ["B", null],
        ],
        ["B", 1]
      );
    },
    SHARED_UNDO
  );
});

test("shared Undo reverses typing right after Tab before the Tab", async () => {
  await withTwoEditors(
    "- A\n- B\n",
    (room) => {
      const { alice } = room;
      placeAfter(alice, "B");
      expect(pressKey(alice, "Tab").defaultPrevented).toBe(true);
      typeText(alice, "x");
      expect(itemsOf(alice.state.doc)).toEqual([
        ["A", null],
        ["Bx", "A"],
      ]);
      undoTo(
        room,
        [
          ["A", null],
          ["B", "A"],
        ],
        ["B", 1]
      );
      undoTo(
        room,
        [
          ["A", null],
          ["B", null],
        ],
        ["B", 1]
      );
    },
    SHARED_UNDO
  );
});

for (const kind of LIST_KINDS) {
  for (const row of LIST_KEYS) {
    test(`local Undo and Redo of ${row.name} in a ${kind} list put the caret where the key found and left it`, async () => {
      await withMarksEditor(
        row.lists[kind],
        ({ press, view }) => checkListKeyCarets(view, press, row),
        { proofMarks: false }
      );
    });
  }
}

test("Enter and Backspace in a list item are left to the keymaps where the editor does not take the key", async () => {
  await withMarksEditor(
    "- Parent\n- Target\n",
    ({ handle, press, view }) => {
      const plugin = listTabPlugin.plugin();
      const takes = (init: KeyboardEventInit) =>
        plugin.props.handleKeyDown?.call(
          plugin,
          view,
          new window.KeyboardEvent("keydown", { bubbles: true, cancelable: true, ...init })
        );
      const internals = view as unknown as { input: { composing: boolean } };
      const { input } = internals;
      const before = view.state.doc;
      const place = (words: string, offset: number) => {
        let start = 0;
        view.state.doc.descendants((node, pos) => {
          if (node.isTextblock && node.textContent === words) start = pos + 1;
        });
        view.dispatch(
          view.state.tr.setSelection(TextSelection.create(view.state.doc, start + offset))
        );
      };
      for (const [offset, key, keyCode] of [
        [3, "Enter", 13],
        [0, "Backspace", 8],
      ] as const) {
        place("Target", offset);
        view.dom.focus();
        expect(takes({ key, keyCode, isComposing: true })).toBe(false);
        expect(takes({ key, keyCode: 229 })).toBe(false);
        input.composing = true;
        expect(takes({ key, keyCode })).toBe(false);
        input.composing = false;
        handle.setAccess("read");
        expect(takes({ key, keyCode })).toBe(false);
        handle.setAccess("edit");
        view.dom.blur();
        expect(view.hasFocus()).toBe(false);
        expect(takes({ key, keyCode })).toBe(false);
        expect(view.state.doc.eq(before)).toBe(true);
      }
      place("Target", 3);
      press("Enter");
      expect(view.state.doc.firstChild?.content.content.map((item) => item.textContent)).toEqual([
        "Parent",
        "Tar",
        "get",
      ]);
      place("get", 1);
      view.dom.focus();
      expect(takes({ key: "Enter", keyCode: 13 })).toBe(true);
      expect(view.state.doc.firstChild?.content.content.map((item) => item.textContent)).toEqual([
        "Parent",
        "Tar",
        "g",
        "et",
      ]);
    },
    { proofMarks: false }
  );
});

for (const undo of ["local", "shared"] as const) {
  test(`Enter after a task box or a code fence typed in a list item makes that block, with ${undo} Undo`, async () => {
    const enterAfter = (
      markdown: string,
      words: string,
      typed: string,
      check: (doc: Node, editor: MarksEditor) => void,
      held: KeyboardEventInit = {}
    ) =>
      withMarksEditor(
        markdown,
        (editor) => {
          const { view } = editor;
          let at = -1;
          view.state.doc.descendants((node, pos) => {
            if (node.isTextblock && node.textContent === words) at = pos + 1;
          });
          view.dom.focus();
          view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, at)));
          typeText(view, typed);
          pressWith(view, "Enter", { keyCode: 13, ...held });
          check(view.state.doc, editor);
        },
        { proofMarks: false, undo }
      );
    for (const [box, checked] of [
      ["[ ]", false],
      ["[x]", true],
    ] as const) {
      await enterAfter("- Parent\n-\n", "", box, (doc, { press, view }) => {
        const list = doc.firstChild;
        expect(list?.childCount).toBe(2);
        expect(list?.lastChild?.attrs.checked).toBe(checked);
        expect(list?.lastChild?.textContent).toBe("");
        typeText(view, "Z");
        const item = () => {
          const node = view.state.doc.firstChild?.lastChild;
          return [node?.attrs.checked, node?.textContent];
        };
        expect(item()).toEqual([checked, "Z"]);
        press("Mod-z");
        expect(item()).toEqual([checked, ""]);
        press("Mod-z");
        expect(item()).toEqual([null, box]);
        press("Mod-z");
        expect(item()).toEqual([null, ""]);
      });
      await enterAfter("- Parent\n-\n", "", box, (_doc, { press, view }) => {
        const last = () => {
          const list = view.state.doc.firstChild;
          return [list?.childCount, list?.lastChild?.attrs.checked, list?.lastChild?.textContent];
        };
        press("Enter");
        expect(view.state.doc.firstChild?.childCount).toBe(1);
        press("Mod-z");
        expect(last()).toEqual([2, checked, ""]);
        press("Mod-z");
        expect(last()).toEqual([2, null, box]);
      });
    }
    for (const held of [{ shiftKey: true }, { altKey: true }, { ctrlKey: true }]) {
      await enterAfter(
        "- Parent\n-\n",
        "",
        "[ ]",
        (doc) => {
          const list = doc.firstChild;
          expect(list?.childCount).toBe(2);
          const item = list?.lastChild;
          expect(item?.attrs.checked).toBeNull();
          expect(item?.childCount).toBe(1);
          const inline: string[] = [];
          item?.firstChild?.forEach((child) => {
            inline.push(child.isText ? (child.text ?? "") : child.type.name);
          });
          expect(inline).toEqual(held.shiftKey ? ["[ ]", "hardbreak"] : ["[ ]"]);
        },
        held
      );
    }
    await enterAfter("- Parent\n\n  Later\n", "Later", "```", (doc) => {
      const item = doc.firstChild?.firstChild;
      expect(item?.childCount).toBe(2);
      expect(item?.lastChild?.type.name).toBe("code_block");
      expect(item?.lastChild?.textContent).toBe("Later");
    });
  });
}
