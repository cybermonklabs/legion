import { expect, test } from "bun:test";
import { parse, postprocess, preprocess } from "micromark";
import { gfmAutolinkLiteral } from "micromark-extension-gfm-autolink-literal";
import { gfmStrikethrough } from "micromark-extension-gfm-strikethrough";
import { gfmTable } from "micromark-extension-gfm-table";

import {
  type Destination,
  intendedItem,
  keepsLaterBlocks,
  keepsOtherBlocks,
  keepsTypedBlocks,
  type MovedBlock,
  readsBack,
} from "./textarea-list-readback";
import { caretLineItem, readEvents, readerBlocks, type SourceEdit } from "./textarea-list-source";

type Events = ReturnType<typeof readEvents>["events"];

function eventSignatures(events: Events) {
  return events.map(([kind, token, context]) => [
    kind,
    token.type,
    { ...token.start },
    { ...token.end },
    context.sliceStream(token),
  ]);
}

test("the empty-marker read-back keeps its offset and its containing item", () => {
  const before = "- a\n  - b\n- z\n  - c";
  const original = caretLineItem(before, 4, 8);
  if (original === undefined) throw new Error("No original nested item");
  const written = "- a\n\n  - \n- z\n\n  - ";
  const blocks = readerBlocks(written);
  const at = written.indexOf("- ", 2);
  const elsewhere = written.lastIndexOf("- ");
  expect(
    intendedItem(written, blocks, at, 1, original.found, 0)?.parent?.position?.start.offset
  ).toBe(0);
  expect(intendedItem(written, blocks, at + 1, 1, original.found, 0)).toBeUndefined();
  expect(intendedItem(written, blocks, elsewhere, 1, original.found, 0)).toBeUndefined();
});

// The read-back's box reading comes from micromark's events. Observing each list item's size must
// leave those events exactly as an unobserved parse gives them, in lazy lines, quotes, tables,
// HTML, code and mixed tabs.
for (const text of [
  "- a\nlazy\n  - b\n\tc",
  "> - q\n>   > - x\n>   lazy",
  "- a\n\n  | h | i |\n  | - | - |\n  | c | d |\n- b",
  "1. a\n\n   <div>\n\tx\n   </div>\n2. b",
  "- ~~t~~ www.example.com\n-\n  -\t- x",
  "* a\n\n      code\n* ```\n  f\n  ```",
]) {
  test(`observing list sizes leaves micromark's events unchanged: ${JSON.stringify(text)}`, () => {
    const extensions = () => [gfmStrikethrough(), gfmAutolinkLiteral(), gfmTable()];
    const plain = postprocess(
      parse({ extensions: extensions() })
        .document()
        .write(preprocess()(text, undefined, true))
    );
    const observed = readEvents(text, extensions());
    expect(eventSignatures(observed.events)).toEqual(eventSignatures(plain));
    const prefixes = observed.events.filter(
      ([kind, token]) => kind === "enter" && token.type === "listItemPrefix"
    );
    expect(prefixes.length).toBeGreaterThan(0);
    for (const [, token] of prefixes) expect(observed.widths.get(token)).toBeGreaterThan(0);
  });
}

/** The edit that puts `spaces` in at `at`, as an indent before a marker. */
function indent(at: number, spaces: string): readonly SourceEdit[] {
  return [{ end: at, start: at, text: spaces }];
}

for (const [name, text, item, edits, keeps] of [
  ["outside sibling", "-  a\n  - b", 0, [{ end: 4, start: 4, text: "\n- " }], false],
  ["inside child", "- a\n  - b", 0, [{ end: 3, start: 3, text: "\n- " }], true],
  ["new empty item", "- a\n- b", 0, [{ end: 3, start: 3, text: "\n- " }], true],
  [
    "outside words",
    "- a\n- b",
    0,
    [
      { end: 3, start: 3, text: "\n- " },
      { end: 7, start: 6, text: "c" },
    ],
    false,
  ],
  [
    "outside kind",
    "- a\n- b",
    0,
    [
      { end: 3, start: 3, text: "\n- " },
      { end: 7, start: 6, text: "# b" },
    ],
    false,
  ],
  ["quoted holder chain", "> - a\n> - b", 2, [{ end: 5, start: 5, text: "\n> - " }], true],
  [
    "captured quoted sibling",
    "> - a\n> - b",
    2,
    [
      { end: 5, start: 5, text: "\n> - " },
      { end: 8, start: 8, text: "  " },
    ],
    false,
  ],
  [
    "earlier words outside the guard",
    "- old\n- a\n- b",
    6,
    [
      { end: 5, start: 2, text: "older" },
      { end: 9, start: 9, text: "\n- " },
    ],
    true,
  ],
] satisfies readonly (readonly [string, string, number, readonly SourceEdit[], boolean])[]) {
  test(`the end-split read-back checks only later outside blocks: ${name}`, () => {
    expect(keepsLaterBlocks(text, edits, item)).toBe(keeps);
  });
}

// The blank line the newline key puts before an empty marker's line may change no block outside
// the split item, before it as after it: a blank line before `- b` keeps the paragraph above it,
// and a plan that changes the words of an earlier item does not pass, where the end-split guard
// above lets it.
for (const [name, text, item, edits, keeps] of [
  [
    "a blank line after a paragraph",
    "Para\n- b",
    5,
    [
      { end: 5, start: 5, text: "\n" },
      { end: 7, start: 7, text: "\n- " },
    ],
    true,
  ],
  [
    "earlier words",
    "- old\n- a\n- b",
    6,
    [
      { end: 5, start: 2, text: "older" },
      { end: 9, start: 9, text: "\n- " },
    ],
    false,
  ],
] satisfies readonly (readonly [string, string, number, readonly SourceEdit[], boolean])[]) {
  test(`the blank-line read-back checks every outside block: ${name}`, () => {
    expect(keepsOtherBlocks(text, edits, item)).toBe(keeps);
  });
}

for (const [name, text, at, keeps] of [
  ["inside existing words", "- a b", 4, false],
  ["after an earlier paragraph line", "- a\n  b", 6, false],
  ["at the start of strong words", "- **b**", 4, true],
  ["at the start of linked words", "- [b](https://example.com)", 3, true],
] as const) {
  test(`typed words may join only a paragraph they begin: ${name}`, () => {
    expect(keepsTypedBlocks(text, { end: at, start: at, text: "Zed" })).toBe(keeps);
  });
}

// The read-back passes a plan only where every block of the text it writes reads as the plan
// means it to, and a plan names each block it moves with where it then stands. Driven here with
// plans written by hand, outside any key: Tab's plan for `b` in `- a\n- b`, which puts two spaces
// before its marker and names `b` as going into `a`, passes, and so does Shift+Tab's plan for `b`
// in `- a\n  - b`, which takes the two spaces out and names `b` as going beside `a`.
for (const [text, edits, to] of [
  ["- a\n- b", indent(4, "  "), { item: 0, kind: "into" }],
  ["- a\n  - b", [{ end: 6, start: 4, text: "" }], { item: 0, kind: "beside" }],
] satisfies readonly (readonly [string, readonly SourceEdit[], Destination])[]) {
  test(`the read-back passes a plan whose moved item reads at its new place: ${JSON.stringify(text)}`, () => {
    const at = text.indexOf("- b");
    expect(readsBack(text, edits, [{ at, to }])).toBe(true);
  });
}

// An HTML block's opening indent past its item's content column reads by its columns, and the rest
// of the block by its bytes: Tab's plan for `b` in `- a\n- b\n  \t<pre>\n  \tx\n  </pre>`, which
// writes that line's tab as spaces at its new place, as wide as before, passes; the same plan
// refuses where it also writes the later line's tab as spaces, or puts an attribute in the tag.
for (const [name, later, tag, reads] of [
  ["keeps the HTML", { end: 19, start: 17, text: "    " }, [], true],
  ["writes a later line's tab as spaces", { end: 20, start: 17, text: "      " }, [], false],
  [
    "changes the tag",
    { end: 19, start: 17, text: "    " },
    [{ end: 15, start: 15, text: " id=x" }],
    false,
  ],
] satisfies readonly (readonly [string, SourceEdit, readonly SourceEdit[], boolean])[]) {
  test(`the read-back reads an HTML block's opening indent by its columns: ${name}`, () => {
    const edits = [
      { end: 4, start: 4, text: "  " },
      { end: 11, start: 8, text: "      " },
      ...tag,
      later,
      { end: 24, start: 22, text: "    " },
    ];
    const moved: readonly MovedBlock[] = [{ at: 4, to: { item: 0, kind: "into" } }];
    expect(readsBack("- a\n- b\n  \t<pre>\n  \tx\n  </pre>", edits, moved)).toBe(reads);
  });
}

// It refuses a plan whose moved item would not read as that item at its new place: Tab's edit of
// `b` named as staying where it stood, beside `a`, or as going nowhere; six spaces before `b`'s
// marker, where CommonMark reads the line as more of `a`'s words; the same edit with no block named
// as moved; and a block named at an offset where no block starts.
for (const [name, edits, moved] of [
  [
    "names its moved item beside its old place",
    indent(4, "  "),
    [{ at: 4, to: { item: 0, kind: "beside" } }],
  ],
  ["names its moved item gone", indent(4, "  "), [{ at: 4, to: { kind: "gone" } }]],
  [
    "puts its moved item where it reads as words",
    indent(4, "      "),
    [{ at: 4, to: { item: 0, kind: "into" } }],
  ],
  ["names no block moved", indent(4, "  "), []],
  ["names a block where none starts", indent(4, "  "), [{ at: 5, to: { item: 0, kind: "into" } }]],
] satisfies readonly (readonly [string, readonly SourceEdit[], readonly MovedBlock[]])[]) {
  test(`the read-back refuses a plan that ${name}`, () => {
    expect(readsBack("- a\n- b", edits, moved)).toBe(false);
  });
}

// It refuses a plan that would read a block outside the moved items otherwise: Tab's edit of the
// empty item in `- a\n-\n\n  - x`, named as going into `a`, would put `x`, written two spaces in
// after the blank line, in `a` too, where it was an item of the list; the same plan passes where
// `x` stands at the list's margin, out of `a`.
for (const [text, reads] of [
  ["- a\n-\n\n  - x", false],
  ["- a\n-\n\n- x", true],
] as const) {
  test(`the read-back passes a plan only where a later block keeps its place: ${JSON.stringify(text)}`, () => {
    const at = text.indexOf("-\n");
    const moved: readonly MovedBlock[] = [{ at, to: { item: 0, kind: "into" } }];
    expect(readsBack(text, indent(at, "  "), moved)).toBe(reads);
  });
}

// It refuses a plan that names a moved item's place more than one level from where it stood, even
// where the text it writes reads so: `y`, in `b` in `a`, with its indent taken out and named as
// going beside `a`, out of two items; and `b`, an item of the first level, indented under `x`, an
// item of `a`'s sublist, and named as going into `x`, which did not stand beside it.
for (const [text, edits, to] of [
  ["- a\n  - b\n    - y", [{ end: 14, start: 10, text: "" }], { item: 0, kind: "beside" }],
  ["- a\n  - x\n- b", indent(10, "    "), { item: 6, kind: "into" }],
] satisfies readonly (readonly [string, readonly SourceEdit[], Destination])[]) {
  test(`the read-back refuses a plan that moves an item two levels: ${JSON.stringify(text)}`, () => {
    expect(readsBack(text, edits, [{ at: text.lastIndexOf("- "), to }])).toBe(false);
  });
}

// It reads GFM's tables as tables: Tab's plan for `b` passes where a table after the list keeps
// its place and its rows, and a plan that moves nothing but indents a table's delimiter row four
// spaces, where CommonMark reads the rows as a paragraph with the same words, is refused.
test("the read-back passes a plan that keeps a table after the list", () => {
  const text = "- a\n- b\n\n| h |\n| - |\n| c |";
  expect(readsBack(text, indent(4, "  "), [{ at: 4, to: { item: 0, kind: "into" } }])).toBe(true);
});

test("the read-back refuses a plan that reads a table's rows as a paragraph", () => {
  expect(readsBack("| h |\n| - |\n| c |", indent(6, "    "), [])).toBe(false);
});

// A quote keeps its identity by the lines it stood on: a quoted blank line put before its first
// line, which the quote then starts with, leaves it the same quote, as where the newline key ends
// the list of an empty item that opens a quote right after a list, `- a\n> - `, which the plan
// names as gone. The read-back still refuses two quotes that would stand as one, where the blank
// line between them goes, and a quote where none stood.
test("the read-back passes a plan that puts a quoted blank line before a quote's first line", () => {
  const edits = [
    { end: 4, start: 4, text: ">\n" },
    { end: 8, start: 6, text: "" },
  ];
  expect(readsBack("- a\n> - ", edits, [{ at: 6, to: { kind: "gone" } }])).toBe(true);
});

for (const [name, text, edits] of [
  ["makes two quotes one", ">\n\n>", [{ end: 2, start: 1, text: "" }]],
  ["puts a quote where none stood", "a\n", [{ end: 2, start: 2, text: ">" }]],
] satisfies readonly (readonly [string, string, readonly SourceEdit[]])[]) {
  test(`the read-back refuses a plan that ${name}`, () => {
    expect(readsBack(text, edits, [])).toBe(false);
  });
}
