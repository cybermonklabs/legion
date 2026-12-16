import { expect, test } from "bun:test";
import { fromMarkdown } from "mdast-util-from-markdown";
import { gfmFootnoteFromMarkdown } from "mdast-util-gfm-footnote";
import { gfmTaskListItemFromMarkdown } from "mdast-util-gfm-task-list-item";
import { parse, postprocess, preprocess } from "micromark";
import { gfmAutolinkLiteral } from "micromark-extension-gfm-autolink-literal";
import { gfmFootnote } from "micromark-extension-gfm-footnote";
import { gfmStrikethrough } from "micromark-extension-gfm-strikethrough";
import { gfmTable } from "micromark-extension-gfm-table";
import { gfmTaskListItem } from "micromark-extension-gfm-task-list-item";

import { gfmItems } from "../../__tests__/markdown-list-items";
import { boxBlocks, micromarkBlocks } from "./textarea-list-box-reading";
import type { SourceEdit } from "./textarea-list-edits";
import { pressedNewline } from "./textarea-list-fixture";
import {
  boxAlone,
  type Destination,
  keepsTypedBlocks,
  type MovedBlock,
  outline,
  readsBack,
  taskState,
} from "./textarea-list-readback";
import { readEvents } from "./textarea-list-reading";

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

/** The task state GFM reads for the first list item of `text`, footnote definitions included:
 *  `x` for a checked box, a space for an unchecked one, undefined for no task. */
function gfmTaskState(text: string): string | undefined {
  interface Node {
    readonly type: string;
    readonly checked?: boolean | null;
    readonly children?: readonly Node[];
  }
  const first = (nodes: readonly Node[]): Node | undefined => {
    for (const node of nodes) {
      const found = node.type === "listItem" ? node : first(node.children ?? []);
      if (found !== undefined) return found;
    }
    return undefined;
  };
  const tree: Node = fromMarkdown(text, {
    extensions: [gfmFootnote(), gfmTaskListItem()],
    mdastExtensions: [gfmFootnoteFromMarkdown(), gfmTaskListItemFromMarkdown()],
  });
  const checked = first(tree.children ?? [])?.checked;
  return checked === true ? "x" : checked === false ? " " : undefined;
}

// The checks read a task's state where GFM does: its box must open the item's first content as
// micromark's task tokenizer reads it, on the marker line, or on the next line right at the item's
// content column where nothing at all follows the marker. A blank after the marker, or an indent of
// the box's own, leaves the box words, in the box's reading and in Dispatch's alike. A box alone,
// whose state the checks do not compare until words follow it, is one only there too.
for (const [text, state, alone] of [
  ["- \n  [x] q", undefined, false],
  ["- \n  [ ] q", undefined, false],
  ["- \n  [X] q", undefined, false],
  ["> - \n>   [x] q", undefined, false],
  ["-\n   [ ] q", undefined, false],
  ["-\n\t[x] q", undefined, false],
  ["- \r\n  [x] q", undefined, false],
  ["[^1]: - \n      [x] q", undefined, false],
  ["- \n  [x]", undefined, false],
  ["-\n  [ ] q", " ", false],
  ["1.\n   [X] q", "x", false],
  ["- [x]\n  q", "x", false],
  ["- [x] q", "x", false],
  ["> -\n>   [x] q", "x", false],
  ["-\r\n  [x] q", "x", false],
  ["[^1]: -\n      [x] q", "x", false],
  ["-\n  [x]", undefined, true],
  ["- [x]", undefined, true],
] as const) {
  test(`the checks read the task state GFM reads: ${JSON.stringify(text)}`, () => {
    expect(gfmTaskState(text)).toBe(state);
    for (const blocks of [boxBlocks(text), micromarkBlocks(text)]) {
      const read = outline(text, blocks) ?? [];
      const item = read.find((block) => block.kind === "listItem");
      const first = read.find((block) => item !== undefined && block.holder === item);
      expect([taskState(text, first), boxAlone(text, first)]).toEqual([state, alone]);
    }
  });
}

// The newline key on an item whose marker line ends in a blank and whose words open on the next
// line with a box, which GFM reads as words, splits them as the editor's Enter does, the box
// escaped where it opens the new marker line: GFM reads the box's text as it reads the editor's
// stored Markdown (`editor`), both with no task, where the checks once read a task and threw.
for (const [text, carets, after, caret, editor] of [
  ["- \n  [x] q", [1, 2, 3, 4, 5], "- \n- \\[x] q", 5, "*\n* \\[x] q\n"],
  ["- \n  [x] q", [6], "- \n  [\n- x] q", 9, "* \\[\n* x] q\n"],
  ["- \n  [ ] q", [5], "- \n- \\[ ] q", 5, "*\n* \\[ ] q\n"],
  ["- \n  [X] q", [5], "- \n- \\[X] q", 5, "*\n* \\[X] q\n"],
  ["> - \n>   [x] q", [9], "> - \n> - \\[x] q", 9, "> *\n> * \\[x] q\n"],
] as const) {
  for (const at of carets) {
    test(`the newline key splits words that open with a box GFM reads as words: ${JSON.stringify(text)} at ${at}`, () => {
      expect(pressedNewline(text, at)).toEqual({ caret, text: after });
      expect(gfmItems(after)).toEqual(gfmItems(editor));
    });
  }
}
