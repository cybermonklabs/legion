import { expect, test } from "bun:test";
import { maxBlockNesting } from "@legion/proof-editor/block-nesting";
import { fromMarkdown } from "mdast-util-from-markdown";
import { gfmTaskListItemFromMarkdown } from "mdast-util-gfm-task-list-item";
import { gfmTaskListItem } from "micromark-extension-gfm-task-list-item";

import { itemWords, type MarkdownNode } from "../../__tests__/markdown-list-items";
import {
  listNewlineEdit,
  listSelectionTabEdit,
  listTabEdit,
  textareaListKey,
  textareaListNewline,
} from "./textarea-list-tab";

for (const [before, after, outdent] of [
  ["- Parent\n  - Child\n- Target", "- Parent\n  - Child\n  - Target", false],
  ["9. Parent\n   1. Child\n10. Target", "9. Parent\n   1. Child\n   10. Target", false],
  ["10. Parent\n    1. Child\n11. Target", "10. Parent\n    1. Child\n    11. Target", false],
  [" - Parent\n- Target", " - Parent\n   - Target", false],
  ["-  Parent\n- Target", "-  Parent\n   - Target", false],
  ["10.  Parent\n11. Target", "10.  Parent\n     1. Target", false],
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

// Native insertText can cut a replacement at maxLength, so the moves of a selection that would
// pass it are refused whole: the key is taken and the text stays, though moving the first item
// alone would fit.
test("a selection's moves past maxLength are refused whole", () => {
  const text = "- One\n- Two\n- Three";
  const [from, to] = [text.indexOf("Two"), text.length];
  const edit = listSelectionTabEdit(text, from, to, false);
  expect(edit === undefined ? 0 : edit.replacement.length - (edit.end - edit.start)).toBe(4);
  const field = document.createElement("textarea");
  field.value = text;
  field.maxLength = text.length + 2;
  field.setSelectionRange(from, to);
  const event = new KeyboardEvent("keydown", { cancelable: true, key: "Tab", keyCode: 9 });
  expect(textareaListKey(event, field)).toBe(true);
  expect(event.defaultPrevented).toBe(true);
  expect(field.value).toBe(text);
  expect([field.selectionStart, field.selectionEnd]).toEqual([from, to]);
});

/** How many list items CommonMark puts around the item whose own first line reads `text`, the item
 *  itself counted; 0 when no list item reads it, as when its line is another item's paragraph. */
function itemDepth(markdown: string, text: string): number {
  let found = 0;
  const walk = (node: MarkdownNode, depth: number) => {
    const inner = node.type === "listItem" ? depth + 1 : depth;
    if (node.type === "listItem" && found === 0 && itemWords(node) === text) found = inner;
    for (const child of node.children ?? []) walk(child, inner);
  };
  walk(
    fromMarkdown(markdown, {
      extensions: [gfmTaskListItem()],
      mdastExtensions: [gfmTaskListItemFromMarkdown()],
    }),
    0
  );
  return found;
}

function applyListKey(text: string, caret: number, outdent: boolean): string | undefined {
  const edit = listTabEdit(text, caret, outdent);
  if (edit === undefined) return undefined;
  return text.slice(0, edit.start) + edit.replacement + text.slice(edit.end);
}

// Tab nests the item one level, in the Markdown CommonMark reads. An ordered list interrupts a
// paragraph only when it starts at 1, so a numbered item indented under a sibling with no sublist
// yet must open a list that can, or its line becomes more of the sibling's paragraph and the item
// is gone. A list in a quote is a list too, and a tab after a marker reaches the next tab stop.
for (const before of [
  "1. Before\n2. Target\n3. After",
  "9. Before\n10. Target\n11. After",
  "1) Before\n2) Target",
  "1. Before\n\n   more\n2. Target",
  "> - Before\n> - Target",
  "-\tBefore\n-\tTarget",
]) {
  test(`Tab nests the item under its previous sibling: ${JSON.stringify(before)}`, () => {
    expect(itemDepth(before, "Target")).toBe(1);
    const after = applyListKey(before, before.indexOf("Target") + 3, false);
    expect(after).toBeDefined();
    expect(itemDepth(after ?? "", "Target")).toBe(2);
    expect(itemDepth(after ?? "", "Before")).toBe(1);
  });
}

// Tab indents a new empty item, Shift+Tab then outdents it rather than moving the focus, and
// the text typed next lands in the item at the level the keys left it.
for (const [parent, marker] of [
  ["- Parent", "- "],
  ["1. Parent", "2. "],
] as const) {
  test(`a new empty item takes Tab and then Shift+Tab: ${JSON.stringify(marker)}`, () => {
    const empty = `${parent}\n${marker}`;
    const indented = applyListKey(empty, empty.length, false);
    expect(indented).toBeDefined();
    if (indented === undefined) return;
    expect(itemDepth(`${indented}Typed`, "Typed")).toBe(2);
    const outdented = applyListKey(indented, indented.length, true);
    expect(outdented).toBeDefined();
    expect(itemDepth(`${outdented ?? ""}Typed`, "Typed")).toBe(1);
  });
}

// A bare marker, with no space after it, nested on the line after its parent's words is no list
// item to CommonMark: `-` underlines the parent's words as a heading, and `*` or `1.` is more of
// them. Shift+Tab still finds the item, so the focus stays in the box, and outdents it. An outdent
// keeps the item's number, as it does for a marker with a space, and `1.` after `1.` is the next
// item of the same list.
for (const [before, nested, outdented] of [
  ["- Parent\n-", "- Parent\n  -", "- Parent\n-"],
  ["* Parent\n*", "* Parent\n  *", "* Parent\n*"],
  ["1. Parent\n2.", "1. Parent\n   1.", "1. Parent\n1."],
] as const) {
  test(`Tab nests a bare marker and Shift+Tab outdents it: ${JSON.stringify(before)}`, () => {
    expect(applyListKey(before, before.length, false)).toBe(nested);
    const after = applyListKey(nested, nested.length, true);
    expect(after).toBe(outdented);
    expect(itemDepth(after ?? "", "Parent")).toBe(1);
    expect(itemDepth(after ?? "", "")).toBe(1);
  });
}

// Shift+Tab outdents its own item and changes no other item's level. The item's later
// siblings stay at their level as its children, as the Proof editor's lift leaves them: a
// document stores `2. Charlie\n   1. Delta` for the first row. Left as they were, `   3. Delta`
// becomes more of Charlie's paragraph, and `  2. Charlie` follows Bravo out to the first level.
for (const [before, word, later] of [
  ["1. Alpha\n   1. Bravo\n   2. Charlie\n   3. Delta", "Charlie", "Delta"],
  ["- Alpha\n  1. Bravo\n  2. Charlie", "Bravo", "Charlie"],
] as const) {
  test(`Shift+Tab keeps a later sibling's level: ${JSON.stringify(before)}`, () => {
    expect(itemDepth(before, later)).toBe(2);
    const after = applyListKey(before, before.indexOf(word) + 3, true);
    expect(after).toBeDefined();
    expect(itemDepth(after ?? "", word)).toBe(1);
    expect(itemDepth(after ?? "", later)).toBe(2);
  });
}

/** List items in document order, each with its own words and its parent item's words, or null
 *  for an item in no other item. */
type Items = readonly (readonly [string, string | null])[];

/** The list items CommonMark reads in `markdown`, as `Items` names them. */
function itemParents(markdown: string): Items {
  const items: (readonly [string, string | null])[] = [];
  const walk = (node: MarkdownNode, parent: string | null) => {
    const words = node.type === "listItem" ? itemWords(node) : undefined;
    if (words !== undefined) items.push([words, parent]);
    for (const child of node.children ?? []) walk(child, words ?? parent);
  };
  walk(fromMarkdown(markdown), null);
  return items;
}

// Shift+Tab adopts the lifted item's later siblings. An empty first adopted item needs a blank
// line after a paragraph, or CommonMark loses it. An existing blank or a sublist already keeps
// the item separate. Both paths keep the same words selected and map offsets after the blank.
for (const [before, after, items] of [
  [
    "- Parent\n  - First\n  - \n  - Tail",
    "- Parent\n- First\n\n  - \n  - Tail",
    [
      ["Parent", null],
      ["First", null],
      ["", "First"],
      ["Tail", "First"],
    ],
  ],
  [
    "1. Parent\n   1. First\n   2. \n   3. Tail",
    "1. Parent\n1. First\n\n   1. \n   2. Tail",
    [
      ["Parent", null],
      ["First", null],
      ["", "First"],
      ["Tail", "First"],
    ],
  ],
  [
    "- Parent\n  - First\n  - [ ] \n  - Tail",
    "- Parent\n- First\n  - [ ] \n  - Tail",
    [
      ["Parent", null],
      ["First", null],
      ["[ ]", "First"],
      ["Tail", "First"],
    ],
  ],
  [
    "> - Parent\n>   - First\n>   - \n>   - Tail",
    "> - Parent\n> - First\n>\n>   - \n>   - Tail",
    [
      ["Parent", null],
      ["First", null],
      ["", "First"],
      ["Tail", "First"],
    ],
  ],
  [
    "- Parent\n  - First\n    - Own\n  - \n  - Tail",
    "- Parent\n- First\n  - Own\n  - \n  - Tail",
    [
      ["Parent", null],
      ["First", null],
      ["Own", "First"],
      ["", "First"],
      ["Tail", "First"],
    ],
  ],
  [
    "- Parent\n  - First\n  -\n  - Tail",
    "- Parent\n- First\n\n  -\n  - Tail",
    [
      ["Parent", null],
      ["First", null],
      ["", "First"],
      ["Tail", "First"],
    ],
  ],
  [
    "- Parent\n  - First\n\n  - \n  - Tail",
    "- Parent\n- First\n\n  - \n  - Tail",
    [
      ["Parent", null],
      ["First", null],
      ["", "First"],
      ["Tail", "First"],
    ],
  ],
] satisfies readonly (readonly [string, string, Items])[]) {
  for (const mode of ["caret", "selection"] as const) {
    test(`${mode} Shift+Tab keeps an adopted empty item: ${JSON.stringify(before)}`, () => {
      const from = before.indexOf("First");
      const to = from + "First".length;
      const edit =
        mode === "caret"
          ? listTabEdit(before, from + 3, true)
          : listSelectionTabEdit(before, from, to, true);
      if (edit === undefined) throw new Error("The key was not taken");
      const moved = before.slice(0, edit.start) + edit.replacement + before.slice(edit.end);
      expect(moved).toBe(after);
      expect(itemParents(moved)).toEqual(items);
      expect(moved.slice(edit.map(from), edit.map(to))).toBe("First");
      expect(edit.map(from + 3)).toBe(moved.indexOf("First") + 3);
      expect(edit.map(before.indexOf("Tail"))).toBe(moved.indexOf("Tail"));
    });
  }
}

/** A key and what the list is after it: its items as `itemParents` reads them, or `unchanged`
 *  where the selection touches items none of which can move, so the key is taken with no edit. */
type Press = readonly [outdent: boolean, after: Items | "unchanged"];

// Tab and Shift+Tab over a selection move every list item it touches, as the Proof editor moves
// the same list and selection. Tab leaves a list's first item and moves the touched items after
// it under the item before them. Shift+Tab leaves an item in no other item, and lifts touched
// nested items out to just after their parent, the parent's later items becoming children of the
// last item lifted. A moved item's children move with it. Each row selects from its first word
// to the end of its last and presses its keys in turn: each key is taken, and the same words
// stay selected.
for (const { text, first, last, presses } of [
  {
    first: "Two",
    last: "Three",
    presses: [
      [
        false,
        [
          ["One", null],
          ["Two", "One"],
          ["Three", "One"],
        ],
      ],
      [
        true,
        [
          ["One", null],
          ["Two", null],
          ["Three", null],
        ],
      ],
    ],
    text: "- One\n- Two\n- Three",
  },
  {
    first: "One",
    last: "Three",
    presses: [
      [
        false,
        [
          ["One", null],
          ["Two", "One"],
          ["Three", "One"],
        ],
      ],
      [
        true,
        [
          ["One", null],
          ["Two", null],
          ["Three", null],
        ],
      ],
    ],
    text: "- One\n- Two\n- Three",
  },
  {
    first: "One",
    last: "One",
    presses: [
      [false, "unchanged"],
      [true, "unchanged"],
    ],
    text: "- One\n- Two\n- Three",
  },
  {
    first: "Two",
    last: "Three",
    presses: [
      [
        false,
        [
          ["One", null],
          ["Two", "One"],
          ["Three", "One"],
          ["Four", "Three"],
        ],
      ],
      [
        true,
        [
          ["One", null],
          ["Two", null],
          ["Three", null],
          ["Four", "Three"],
        ],
      ],
    ],
    text: "- One\n  - Two\n- Three\n  - Four",
  },
  {
    first: "Intro",
    last: "Two",
    presses: [
      [
        false,
        [
          ["One", null],
          ["Two", "One"],
        ],
      ],
      [
        true,
        [
          ["One", null],
          ["Two", null],
        ],
      ],
    ],
    text: "Intro\n\n- One\n- Two",
  },
  {
    first: "B",
    last: "D",
    presses: [
      [
        false,
        [
          ["A", null],
          ["B", "A"],
          ["C", null],
          ["D", "C"],
        ],
      ],
      [
        true,
        [
          ["A", null],
          ["B", null],
          ["C", null],
          ["D", null],
        ],
      ],
    ],
    text: "- A\n- B\n\nText\n\n- C\n- D",
  },
  {
    first: "B",
    last: "C",
    presses: [
      [
        false,
        [
          ["A", null],
          ["B", "A"],
          ["C", "A"],
        ],
      ],
      [
        true,
        [
          ["A", null],
          ["B", null],
          ["C", null],
        ],
      ],
    ],
    text: "1. A\n2. B\n3. C",
  },
  {
    first: "B",
    last: "C",
    presses: [
      [
        true,
        [
          ["A", null],
          ["B", null],
          ["C", null],
          ["D", "C"],
        ],
      ],
    ],
    text: "- A\n  - B\n  - C\n  - D",
  },
  {
    first: "B",
    last: "C",
    presses: [
      [
        true,
        [
          ["A", null],
          ["B", null],
          ["C", null],
        ],
      ],
      [
        false,
        [
          ["A", null],
          ["B", "A"],
          ["C", "A"],
        ],
      ],
    ],
    text: "- A\n  - B\n- C",
  },
  {
    first: "B",
    last: "C",
    presses: [
      [
        false,
        [
          ["A", null],
          ["B", "A"],
          ["C", "B"],
          ["D", null],
        ],
      ],
      [
        true,
        [
          ["A", null],
          ["B", null],
          ["C", "B"],
          ["D", null],
        ],
      ],
    ],
    text: "- A\n- B\n  - C\n- D",
  },
  {
    first: "B",
    last: "C",
    presses: [
      [
        true,
        [
          ["A", null],
          ["B", null],
          ["Own", "B"],
          ["C", null],
          ["D", "C"],
          ["Tail", null],
        ],
      ],
    ],
    text: "- A\n  - B\n    - Own\n  - C\n  - D\n- Tail",
  },
  {
    first: "B",
    last: "B",
    presses: [
      [
        true,
        [
          ["A", null],
          ["B", null],
          ["Own", "B"],
          ["C", "B"],
          ["D", "B"],
          ["Tail", null],
        ],
      ],
    ],
    text: "- A\n  - B\n    - Own\n  - C\n  - D\n- Tail",
  },
  {
    first: "Alpha",
    last: "Alpha",
    presses: [
      [false, "unchanged"],
      [
        true,
        [
          ["A", null],
          ["", null],
          ["Alpha", null],
          ["Tail", null],
        ],
      ],
    ],
    text: "- A\n- - Alpha\n- Tail",
  },
  {
    first: "Beta",
    last: "Beta",
    presses: [
      [
        false,
        [
          ["", null],
          ["Alpha", ""],
          ["Beta", "Alpha"],
          ["Tail", ""],
        ],
      ],
      [
        true,
        [
          ["", null],
          ["Alpha", ""],
          ["Beta", ""],
          ["Tail", ""],
        ],
      ],
    ],
    text: "- - Alpha\n  - Beta\n  - Tail",
  },
  {
    first: "Alpha",
    last: "Bravo",
    presses: [
      [
        false,
        [
          ["", null],
          ["Alpha", ""],
          ["Bravo", "Alpha"],
          ["Charlie", ""],
          ["Delta", null],
        ],
      ],
    ],
    text: "- > - Alpha\n  > - Bravo\n  > - Charlie\n- Delta",
  },
  {
    first: "Bravo",
    last: "Charlie",
    presses: [
      [
        false,
        [
          ["", null],
          ["Alpha", ""],
          ["Bravo", "Alpha"],
          ["Charlie", "Alpha"],
          ["Delta", null],
        ],
      ],
    ],
    text: "- > - Alpha\n  > - Bravo\n  > - Charlie\n- Delta",
  },
  {
    first: "Alpha",
    last: "Bravo",
    presses: [
      [
        false,
        [
          ["", null],
          ["", ""],
          ["Alpha", ""],
          ["Bravo", "Alpha"],
          ["Charlie", ""],
          ["Delta", null],
        ],
      ],
    ],
    text: "- > - - Alpha\n  >   - Bravo\n  > - Charlie\n- Delta",
  },
  {
    first: "Alpha",
    last: "Bravo",
    presses: [
      [
        true,
        [
          ["", null],
          ["", ""],
          ["Alpha", ""],
          ["Bravo", ""],
          ["Charlie", ""],
          ["Delta", null],
        ],
      ],
    ],
    text: "- > - - Alpha\n  >   - Bravo\n  > - Charlie\n- Delta",
  },
  {
    first: "Alpha",
    last: "Bravo",
    presses: [
      [
        true,
        [
          ["", null],
          ["Alpha", null],
          ["Bravo", null],
          ["Charlie", "Bravo"],
          ["Delta", null],
        ],
      ],
    ],
    text: "> - - Alpha\n>   - Bravo\n>   - Charlie\n> - Delta",
  },
  {
    first: "Bravo",
    last: "Charlie",
    presses: [
      [
        false,
        [
          ["Alpha", null],
          ["Bravo", "Alpha"],
          ["Charlie", "Alpha"],
          ["Delta", null],
        ],
      ],
    ],
    text: "> - Alpha\n > - Bravo\n> - Charlie\n> - Delta",
  },
] satisfies readonly { first: string; last: string; presses: readonly Press[]; text: string }[]) {
  test(`selection moves as in the editor: ${JSON.stringify(text)} ${first}..${last}`, () => {
    let before: string = text;
    let from = text.indexOf(first);
    let to = text.indexOf(last, from) + last.length;
    for (const [outdent, after] of presses) {
      const edit = listSelectionTabEdit(before, from, to, outdent);
      expect(edit).toBeDefined();
      if (edit === undefined) throw new Error("The key was not taken");
      const moved = before.slice(0, edit.start) + edit.replacement + before.slice(edit.end);
      if (after === "unchanged") {
        expect([edit.start, edit.end, edit.replacement]).toEqual([from, from, ""]);
        expect(moved).toBe(before);
      } else expect(itemParents(moved)).toEqual(after);
      from = edit.map(from);
      to = edit.map(to);
      expect(moved.slice(from, to)).toStartWith(first);
      expect(moved.slice(from, to)).toEndWith(last);
      before = moved;
    }
  });
}

/** The items One to Four after a key that moves Two alone: Tab puts it under One, and Shift+Tab
 *  lifts it out of One with Three under it. CommonMark without GFM, which `itemParents` reads,
 *  takes a task's box as the first of an item's words; `box` is that box. */
function twoAlone(outdent: boolean, box: string): Items {
  const one = `${box}One`;
  const two = `${box}Two`;
  const three = `${box}Three`;
  const four = `${box}Four`;
  if (outdent) {
    return [
      [one, null],
      [two, null],
      [three, two],
      [four, null],
    ];
  }
  return [
    [one, null],
    [two, one],
    [three, null],
    [four, null],
  ];
}

// A selection touches an item only where it holds part of the item's words, as the Proof editor's
// `touchesParagraph` reads a paragraph: the item's marker, a task's box and the line break before
// the item are no words. Shift+ArrowDown from the start of Two's words ends the selection at the
// start of Three's words, where the editor moves Two alone, as it does for a selection that ends
// inside Three's marker or box or at its line's start. Each row selects from the start of Two's
// words to where each of its stops starts, and the key keeps the selection from the start of
// Two's words to as far before Three's words.
for (const { after, box, outdent, stops, text } of [
  {
    after: "- One\n  - Two\n- Three\n- Four",
    box: "",
    outdent: false,
    stops: ["Three", " Three", "- Three"],
    text: "- One\n- Two\n- Three\n- Four",
  },
  {
    after: "1. One\n   1. Two\n3. Three\n4. Four",
    box: "",
    outdent: false,
    stops: ["Three", ". Three"],
    text: "1. One\n2. Two\n3. Three\n4. Four",
  },
  {
    after: "- [ ] One\n  - [ ] Two\n- [ ] Three\n- [ ] Four",
    box: "[ ] ",
    outdent: false,
    stops: ["Three", " Three", "] Three", "[ ] Three"],
    text: "- [ ] One\n- [ ] Two\n- [ ] Three\n- [ ] Four",
  },
  {
    after: "> - One\n>   - Two\n> - Three\n> - Four",
    box: "",
    outdent: false,
    stops: ["Three", " Three", "- Three", "> - Three"],
    text: "> - One\n> - Two\n> - Three\n> - Four",
  },
  {
    after: "- One\n- Two\n  - Three\n- Four",
    box: "",
    outdent: true,
    stops: ["Three", " Three", "- Three"],
    text: "- One\n  - Two\n  - Three\n- Four",
  },
  {
    after: "1. One\n1. Two\n   1. Three\n2. Four",
    box: "",
    outdent: true,
    stops: ["Three", ". Three"],
    text: "1. One\n   1. Two\n   2. Three\n2. Four",
  },
  {
    after: "- [ ] One\n- [ ] Two\n  - [ ] Three\n- [ ] Four",
    box: "[ ] ",
    outdent: true,
    stops: ["Three", " Three", "] Three", "[ ] Three"],
    text: "- [ ] One\n  - [ ] Two\n  - [ ] Three\n- [ ] Four",
  },
  {
    after: "> - One\n> - Two\n>   - Three\n> - Four",
    box: "",
    outdent: true,
    stops: ["Three", " Three", "- Three"],
    text: "> - One\n>   - Two\n>   - Three\n> - Four",
  },
] as const) {
  for (const stop of stops) {
    test(`a selection ending where ${JSON.stringify(stop)} starts moves Two alone: ${JSON.stringify(text)}`, () => {
      const from = text.indexOf("Two");
      const to = text.indexOf(stop, from);
      const edit = listSelectionTabEdit(text, from, to, outdent);
      if (edit === undefined) throw new Error("The key was not taken");
      const moved = text.slice(0, edit.start) + edit.replacement + text.slice(edit.end);
      expect(moved).toBe(after);
      expect(itemParents(moved)).toEqual(twoAlone(outdent, box));
      expect(edit.map(from)).toBe(moved.indexOf("Two"));
      expect(moved.indexOf("Three") - edit.map(to)).toBe(text.indexOf("Three") - to);
    });
  }
}

/** A box's text whose lines are `rows`, each after `prefix`, the quotes its list stands in. */
function quotedLines(prefix: string, ...rows: string[]): string {
  return rows.map((row) => prefix + row).join("\n");
}

// A task's box can end its line, and the task's words then start on the next line.
for (const [prefix, box, words] of [
  ["", "- [ ]", "[ ]\nThree"],
  ["> ", "- [x] ", "[x]\nThree"],
] as const) {
  test(`a selection ending where a task's words start under its box moves Two alone: ${JSON.stringify(prefix + box)}`, () => {
    const text = quotedLines(prefix, "- [ ] One", "- [ ] Two", box, "  Three", "- [ ] Four");
    const from = text.indexOf("Two");
    const to = text.indexOf("Three");
    const edit = listSelectionTabEdit(text, from, to, false);
    if (edit === undefined) throw new Error("The key was not taken");
    const moved = text.slice(0, edit.start) + edit.replacement + text.slice(edit.end);
    expect(moved).toBe(
      quotedLines(prefix, "- [ ] One", "  - [ ] Two", box, "  Three", "- [ ] Four")
    );
    expect(itemParents(moved)).toEqual([
      ["[ ] One", null],
      ["[ ] Two", "[ ] One"],
      [words, null],
      ["[ ] Four", null],
    ]);
    expect(edit.map(from)).toBe(moved.indexOf("Two"));
    expect(edit.map(to)).toBe(moved.indexOf("Three"));
  });
}

// A selection that starts at the end of an item's words holds none of them, so it leaves that
// item: Tab moves Three alone, under Two.
test("a selection that starts at the end of an item's words leaves that item", () => {
  const text = "- One\n- Two\n- Three\n- Four";
  const from = text.indexOf("Two") + "Two".length;
  const to = text.indexOf("Three") + "Three".length;
  const edit = listSelectionTabEdit(text, from, to, false);
  if (edit === undefined) throw new Error("The key was not taken");
  const moved = text.slice(0, edit.start) + edit.replacement + text.slice(edit.end);
  expect(moved).toBe("- One\n- Two\n  - Three\n- Four");
  expect(itemParents(moved)).toEqual([
    ["One", null],
    ["Two", null],
    ["Three", "Two"],
    ["Four", null],
  ]);
  expect(edit.map(from)).toBe(moved.indexOf("Two") + "Two".length);
  expect(edit.map(to)).toBe(moved.indexOf("Three") + "Three".length);
});

// A selection over paragraphs alone touches no list item, so the browser keeps Tab and moves
// the focus.
test("a selection that touches no list item leaves Tab to the browser", () => {
  const text = "Intro\n\nMore\n\n- One";
  const to = text.indexOf("More") + "More".length;
  expect(listSelectionTabEdit(text, 0, to, false)).toBeUndefined();
});

// A bare marker nested on the line after its parent's words is no list item to CommonMark, but a
// selection over it moves it as the caret does (`listTabEdit`), and keeps the same text selected.
test("a selection moves a bare nested marker as the caret does", () => {
  const flat = "- Parent\n-";
  const nested = "- Parent\n  -";
  for (const [before, outdent, after] of [
    [flat, false, nested],
    [nested, true, flat],
  ] as const) {
    const edit = listSelectionTabEdit(before, before.indexOf("Parent"), before.length, outdent);
    if (edit === undefined) throw new Error("The key was not taken");
    expect(before.slice(0, edit.start) + edit.replacement + before.slice(edit.end)).toBe(after);
    expect([edit.map(before.indexOf("Parent")), edit.map(before.length)]).toEqual([
      after.indexOf("Parent"),
      after.length,
    ]);
  }
});

// Lists, items and quotes count toward the editor's shared block limit. Tab may reach the limit,
// but not cross it, including when only a descendant would cross it or no parent item exists.
for (const [levels, child, quotes, moves] of [
  [maxBlockNesting / 2 - 1, false, 0, true],
  [maxBlockNesting / 2 - 1, true, 0, false],
  [maxBlockNesting / 2, false, 0, false],
  [maxBlockNesting / 2 - 1, false, 2, false],
  [maxBlockNesting / 2 - 2, true, 2, false],
  [1, false, maxBlockNesting - 2, false],
  [1, false, maxBlockNesting - 4, true],
] as const) {
  for (const mode of ["caret", "selection"] as const) {
    test(`${mode} Tab nesting: ${levels} levels, child ${child}, ${quotes} quotes`, () => {
      const prefix = "> ".repeat(quotes);
      const lines = Array.from(
        { length: levels },
        (_, index) => `${prefix}${"  ".repeat(index)}- Level${index}`
      );
      lines.push(`${prefix}${"  ".repeat(levels - 1)}- Target`);
      if (child) lines.push(`${prefix}${"  ".repeat(levels)}- Child`);
      const before = lines.join("\n");
      const from = before.indexOf("Target");
      const to = from + "Target".length;
      const edit =
        mode === "caret"
          ? listTabEdit(before, from + 3, false)
          : listSelectionTabEdit(before, from, to, false);
      if (edit === undefined) throw new Error("The key was not taken");
      const after = before.slice(0, edit.start) + edit.replacement + before.slice(edit.end);
      expect(itemDepth(after, "Target")).toBe(levels + Number(moves));
      if (child) expect(itemDepth(after, "Child")).toBe(levels + 1);
      if (moves)
        expect(after).toBe(
          `${lines.slice(0, -1).join("\n")}\n${prefix}${"  ".repeat(levels)}- Target`
        );
      else expect(after).toBe(before);
      expect(after.slice(edit.map(from), edit.map(to))).toBe("Target");
      expect(edit.map(from + 3)).toBe(after.indexOf("Target") + 3);

      const lift =
        mode === "caret"
          ? listTabEdit(before, from + 3, true)
          : listSelectionTabEdit(before, from, to, true);
      if (lift === undefined) throw new Error("The lift key was not taken");
      const lifted = before.slice(0, lift.start) + lift.replacement + before.slice(lift.end);
      const liftedLines = lines.slice(0, levels);
      liftedLines.push(`${prefix}${"  ".repeat(Math.max(0, levels - 2))}- Target`);
      if (child) liftedLines.push(`${prefix}${"  ".repeat(levels - 1)}- Child`);
      expect(lifted).toBe(liftedLines.join("\n"));
      expect(itemDepth(lifted, "Target")).toBe(Math.max(1, levels - 1));
      if (child) expect(itemDepth(lifted, "Child")).toBe(levels);
      expect(lift.map(from + 3)).toBe(lifted.indexOf("Target") + 3);
      expect(lifted.slice(lift.map(from), lift.map(to))).toBe("Target");
    });
  }
}

// An empty item holds one place, after its marker, as an empty paragraph does in the Proof
// editor. A selection that ends at the item's line start holds only the line break before it and
// leaves the item; one that ends at that place touches it. Tab moves First alone under Zero, or
// First and the empty item.
for (const prefix of ["", "> "]) {
  test(`a selection ending at an empty item's line start leaves it, and one ending after its marker includes it: ${JSON.stringify(prefix)}`, () => {
    const before = quotedLines(prefix, "- Parent", "  - Zero", "  - First", "  - ", "  - Tail");
    const from = before.indexOf("First");
    const tab = (to: number) => {
      const edit = listSelectionTabEdit(before, from, to, false);
      if (edit === undefined) throw new Error("The key was not taken");
      const after = before.slice(0, edit.start) + edit.replacement + before.slice(edit.end);
      expect(edit.map(from)).toBe(after.indexOf("First"));
      return { after, to: edit.map(to) };
    };
    const leaves = tab(before.indexOf(`\n${prefix}  - \n`) + 1);
    expect(leaves.after).toBe(
      quotedLines(prefix, "- Parent", "  - Zero", "    - First", "  - ", "  - Tail")
    );
    expect(itemParents(leaves.after)).toEqual([
      ["Parent", null],
      ["Zero", "Parent"],
      ["First", "Zero"],
      ["", "Parent"],
      ["Tail", "Parent"],
    ]);
    expect(leaves.to).toBe(leaves.after.indexOf(`\n${prefix}  - \n`) + 1);
    const takes = tab(before.indexOf(`\n${prefix}  - Tail`));
    expect(takes.after).toBe(
      quotedLines(prefix, "- Parent", "  - Zero", "    - First", "    - ", "  - Tail")
    );
    expect(itemParents(takes.after)).toEqual([
      ["Parent", null],
      ["Zero", "Parent"],
      ["First", "Zero"],
      ["", "Zero"],
      ["Tail", "Parent"],
    ]);
    expect(takes.to).toBe(takes.after.indexOf(`\n${prefix}  - Tail`));
  });
}

/** The text after the newline key with the caret at `caret`, or undefined where the key is the
 *  browser's own newline. */
function applyNewline(text: string, caret = text.length): string | undefined {
  const edit = listNewlineEdit(text, caret);
  if (edit === undefined) return undefined;
  return text.slice(0, edit.start) + edit.text + text.slice(edit.end);
}

// The newline key at the end of a list item's line starts the next item of the same list, with
// the same indent and kind of marker: a number counts on, and a task, checked or not, is followed
// by an empty box. An item's later lines stay where they were, after the new item.
for (const [before, caret, after] of [
  ["- One", 5, "- One\n- "],
  ["* One", 5, "* One\n* "],
  ["+ One", 5, "+ One\n+ "],
  ["-   One", 7, "-   One\n-   "],
  ["1. One", 6, "1. One\n2. "],
  ["9. Nine", 7, "9. Nine\n10. "],
  ["1) One", 6, "1) One\n2) "],
  ["- [ ] One", 9, "- [ ] One\n- [ ] "],
  ["- [x] Done", 10, "- [x] Done\n- [ ] "],
  ["1. [X] Ship", 11, "1. [X] Ship\n2. [ ] "],
  ["- One\n  - Two", 13, "- One\n  - Two\n  - "],
  ["1. One\n   1. Two", 16, "1. One\n   1. Two\n   2. "],
  ["> - One", 7, "> - One\n> - "],
  ["- One\n- Two", 5, "- One\n- \n- Two"],
] as const) {
  test(`the newline key continues the list: ${JSON.stringify(before)} at ${caret}`, () => {
    expect(applyNewline(before, caret)).toBe(after);
  });
}

// On an empty item the newline key ends the list: the item's marker goes, a task's box with it,
// and no line is added. A quote stays around the line. A new empty item that Tab nested under its
// parent's words is a list item too, though CommonMark reads it as more of those words.
for (const [before, after] of [
  ["- ", ""],
  ["1. ", ""],
  ["- [x] ", ""],
  ["- One\n- ", "- One\n"],
  ["1. One\n2. ", "1. One\n"],
  ["- [ ] One\n- [ ] ", "- [ ] One\n"],
  ["- One\n  - Two\n  - ", "- One\n  - Two\n"],
  ["> - One\n> - ", "> - One\n> "],
  ["- One\n  - ", "- One\n"],
  ["1. One\n   1. ", "1. One\n"],
  ["- One\n  -", "- One\n"],
  ["> - One\n>   - ", "> - One\n> "],
] as const) {
  test(`the newline key on an empty item ends the list: ${JSON.stringify(before)}`, () => {
    const ended = applyNewline(before);
    expect(ended).toBe(after);
    expect(ended?.split("\n").length).toBe(before.split("\n").length);
  });
}

// Away from the end of a list item's own line the newline key is the browser's: in plain text, in
// code, in an item's words, on an item's later line, on a number that cannot start a list inside
// a paragraph, and on a bare marker under a paragraph.
for (const [text, caret] of [
  ["Plain text", 10],
  ["# Heading", 9],
  ["- One", 3],
  ["```md\n- One", 11],
  ["    - One", 9],
  ["- One\n  more", 12],
  ["Before\n2. Two", 13],
  ["Before\n- ", 9],
] as const) {
  test(`the newline key stays native: ${JSON.stringify(text)} at ${caret}`, () => {
    expect(listNewlineEdit(text, caret)).toBeUndefined();
  });
}

// CommonMark reads at most nine digits as a list number, so the item after 999999999 gets no
// marker: the newline key adds the browser's plain new line, and the list keeps its one item.
// The largest nine-digit number is still reached by counting on.
test("after item 999999999 the newline key adds a plain line and no marker", () => {
  const text = "999999999. One";
  expect(listNewlineEdit(text, text.length)).toBeUndefined();
  const native = `${text}\n`;
  const items: MarkdownNode[] = [];
  const walk = (node: MarkdownNode) => {
    if (node.type === "listItem") items.push(node);
    for (const child of node.children ?? []) walk(child);
  };
  walk(fromMarkdown(native));
  expect(items.map(itemWords)).toEqual(["One"]);
  expect(applyNewline("99999999. Eight")).toBe("99999999. Eight\n100000000. ");
});

// A list written with the newline key and Tab alone: the key continues each list, Tab nests the
// new item, the key continues the sublist, and the key on its empty item ends the list. CommonMark
// reads the second and third items under the first.
for (const [first, nested, next] of [
  ["- One", "- One\n  - Two\n  - Three", "  - "],
  ["1. One", "1. One\n   1. Two\n   2. Three", "   3. "],
  ["- [ ] One", "- [ ] One\n  - [ ] Two\n  - [ ] Three", "  - [ ] "],
] as const) {
  test(`the newline key and Tab write a nested list: ${JSON.stringify(first)}`, () => {
    let text = `${applyNewline(first)}Two`;
    text = applyListKey(text, text.length, false) ?? "";
    text = `${applyNewline(text)}Three`;
    expect(text).toBe(nested);
    expect(itemDepth(text, "One")).toBe(1);
    expect(itemDepth(text, "Two")).toBe(2);
    expect(itemDepth(text, "Three")).toBe(2);
    const continued = applyNewline(text);
    expect(continued).toBe(`${nested}\n${next}`);
    expect(applyNewline(continued ?? "")).toBe(`${nested}\n`);
  });
}

// The newline key leaves a box that takes no typing alone, as it does an input method's Enter,
// an Enter a host's own key took, and an Enter over a selection. Ctrl/Cmd+Enter and Alt+Enter
// stay the host's. Only the box's own newline key continues a list: Shift+Enter keeps its plain
// line where the newline key is Enter, and Enter keeps the host's send where Shift+Enter is.
for (const state of [
  "readOnly",
  "disabled",
  "held",
  "composing",
  "keyCode229",
  "prevented",
  "selection",
  "ctrlKey",
  "metaKey",
  "altKey",
  "Shift+Enter where Enter adds a line",
  "Enter where Enter sends",
] as const) {
  test(`the newline key leaves ${state} input alone`, () => {
    const field = document.createElement("textarea");
    field.value = "- Before\n- Target";
    field.setSelectionRange(state === "selection" ? 11 : 17, 17);
    field.readOnly = state === "readOnly";
    field.disabled = state === "disabled";
    if (state === "held") {
      const group = document.createElement("fieldset");
      group.setAttribute("aria-disabled", "true");
      group.append(field);
    }
    const event = new KeyboardEvent("keydown", {
      altKey: state === "altKey",
      cancelable: true,
      ctrlKey: state === "ctrlKey",
      isComposing: state === "composing",
      key: "Enter",
      keyCode: state === "keyCode229" ? 229 : 13,
      metaKey: state === "metaKey",
      shiftKey: state === "Shift+Enter where Enter adds a line",
    });
    if (state === "prevented") event.preventDefault();
    const newlineKey = state === "Enter where Enter sends" ? "Shift+Enter" : "Enter";
    expect(textareaListNewline(event, field, newlineKey)).toBe(false);
    expect(event.defaultPrevented).toBe(state === "prevented");
    expect(field.value).toBe("- Before\n- Target");
    expect([field.selectionStart, field.selectionEnd]).toEqual([
      state === "selection" ? 11 : 17,
      17,
    ]);
  });
}
