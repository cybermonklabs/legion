/** A list, a quote, a paragraph or a task edited in the Proof editor keeps its shape through a
 *  save and a reload, in the Markdown each writer stores: Go's renderer for an issue's spec, and
 *  the editor's own `getMarkdown` for a priority's description. That Markdown holds no thematic
 *  break, no code block the editor's tree does not hold and no backslash that ends a paragraph, it
 *  keeps a hard break that only a space follows, that space and a bold mark on it, a task whose
 *  words are a space alone, with its box and the code block or sublist under it, and a task whose
 *  words are deleted before a paragraph, with its box, its empty first paragraph and that
 *  paragraph, and the headless engine and Go each read it back as the tree the editor showed,
 *  each list item at its depth. Where the edit leaves a text of spaces alone, `getMarkdown` writes
 *  what the headless engine writes of the editor's tree.
 *  @stack real an issue's live spec, which Go's renderer stores, and a priority's description,
 *  which stores what the editor writes, against a local Dispatch and PostgreSQL */
import { execFileSync } from "node:child_process";
import { fileURLToPath } from "node:url";

import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import { createIssue, createPriority, createProject, getArtifactText, listPriorities } from "./api";
import { connectedDot, documentEditor, documentTexts, openSpec, placeCaretIn } from "./editor";
import type { EngineTree, ItemAtDepth, TaskBox } from "./engine-tree";
import { selectionInEditor } from "./list-items";
import { expect, type Locator, type Page, type TestInfo, test } from "./test";

/** What a reader sees of a document in the Proof editor, in the terms `EngineTree` reads stored
 *  Markdown in: its list items, each at its depth, each paragraph's words, the lines of each
 *  paragraph whose words go on past a hard break, the text of each bold, italic and strikethrough
 *  element in a paragraph, each task's words and box, how many list items stand in a quote, how
 *  many rules and code blocks it draws, and how many of those code blocks stand in a list item.
 *  No word of an item or a paragraph ends in whitespace: Markdown takes it off a paragraph's end,
 *  so a line feed typed at the end of a text is no part of what a reload shows. A paragraph's
 *  lines, a mark's text and a task's words keep theirs: a space there is part of what a reload
 *  shows where its writer writes it as a character reference. */
type Shown = Omit<EngineTree, "blocks">;

/** One step of an edit, made with the keyboard, and what the issue's stored spec holds once the
 *  server holds the step: a text that it then holds, or null where only the document's token
 *  shows the step. */
interface Step {
  readonly keys: (page: Page) => Promise<void>;
  readonly lands: string | null;
}

/** One run of this test: an edit, made on both surfaces, an issue's spec and a priority's
 *  description. */
interface Run {
  /** The row's title: the property it holds. */
  readonly property: string;
  /** The corpus document the issue's spec and the priority's description start as. */
  readonly seed: string;
  /** A word of the document the page waits for before it reads the editor. */
  readonly anchor: string;
  /** What the editor shows of the seed. */
  readonly seeded: Shown;
  /** Where the caret goes: beside `quote`, then moved by `move`'s keys, which can extend it to a
   *  selection. `at` is where the selection then stands, as `selectionInEditor`
   *  reads it, and `focus` where its focus stands where that is not at `at`. */
  readonly caret: {
    readonly edge: "before" | "after";
    readonly quote: string;
    readonly move?: readonly string[];
    readonly at: readonly [paragraph: string, offset: number];
    readonly focus?: readonly [paragraph: string, offset: number];
  };
  /** The edit, in the steps the issue's spec stores one at a time. */
  readonly steps: readonly Step[];
  /** Whether the edit changes the Markdown the editor writes of the document. The description's
   *  editor writes on blur only a text that differs from the one it took in, so an edit that
   *  changes nothing Markdown has a form for leaves it nothing to write. */
  readonly rewrites: boolean;
  /** Set where the edit leaves a text that holds only spaces, which the live editor's
   *  `getMarkdown` writes as the headless engine writes it: the description's write is then the
   *  engine's writing of the tree the editor held as it wrote. */
  readonly spacesAlone?: true;
  /** The block under a task whose words are replaced, recorded with its actual editor state, and
   *  for a code block the text it holds, which the item keeps before the save and after the
   *  reload. */
  readonly taskBlock?:
    | { readonly kind: "code"; readonly code: string }
    | { readonly kind: "sublist" };
  /** A selector for what the edit draws that no reading of Markdown holds, where there is such a
   *  thing: one element in the editor matches it once the edit is made, and none before. */
  readonly editDraws?: string;
  /** What the editor shows once the edit is made: what every reload and every reading of the
   *  stored Markdown must show too. */
  readonly edited: Shown;
  readonly readBack?: Shown;
  readonly reloadedRoom?: Shown;
  /** The types of the edited document's top-level blocks, as the headless engine reads them. */
  readonly blocks: readonly string[];
}

/** What a document shows beside its list items and its words where it holds no line a hard break
 *  parts, no mark, no task, no quote, no rule and no code block. */
const PLAIN = {
  code: 0,
  codeInItems: 0,
  emphasized: [],
  lines: [],
  quoted: 0,
  rules: 0,
  strong: [],
  struck: [],
  tasks: [],
} as const;

function deletingTaskWords(checked: boolean): Run {
  const task: Shown = {
    ...PLAIN,
    items: [["", null, 1]],
    paragraphs: ["", "After"],
    tasks: [["", checked]],
  };
  return {
    property: `Deleting the words of ${checked ? "a checked" : "an unchecked"} task before a paragraph keeps its box, its empty first paragraph and After, in the stored Markdown and in getMarkdown's, and each reload shows them`,
    seed: checked ? "task-words-then-a-paragraph-checked" : "task-words-then-a-paragraph",
    anchor: "After",
    seeded: {
      ...PLAIN,
      items: [["Gone", null, 1]],
      paragraphs: ["Gone", "After"],
      tasks: [["Gone", checked]],
    },
    caret: {
      edge: "before",
      quote: "Gone",
      // Task paragraphs are inline, so Shift+End would also select After on the same visual line.
      move: ["Shift+ArrowRight", "Shift+ArrowRight", "Shift+ArrowRight", "Shift+ArrowRight"],
      at: ["Gone", 0],
      focus: ["Gone", 4],
    },
    steps: [{ keys: (page) => page.keyboard.press("Backspace"), lands: null }],
    rewrites: true,
    edited: task,
    readBack: task,
    reloadedRoom: task,
    blocks: ["bullet_list"],
  };
}

// One run for each list, quote, paragraph or task shape whose stored Markdown can read back as
// another document: list markers alone on a line, which can read as a rule; words and a hard break
// typed into an empty outer item in a quote; an empty sub-item under the item Enter splits off; a
// hard break at the end of a quote's paragraph, which a backslash would turn into text; a hard
// break that only a space follows at the end of a paragraph, whose space alone on its line would
// end the paragraph and turn the break's backslash into text; that space in bold, whose
// delimiters around a space written as it is would read as a rule; and a task whose words are a
// space alone, which, written as it is, would read back with no box and with the code block or
// sublist under it out of the item; and a task whose words are deleted before a paragraph, whose
// empty first paragraph, written as nothing, would read back lost with its box, leaving a plain
// item that holds only `After`.
// Each item is held at its depth, so an empty item that moves a level up or down under an empty
// parent fails the row. The four runs of a space (`spacesAlone`) also hold getMarkdown's writing
// to the headless engine's writing of the same tree.
const RUNS: readonly Run[] = [
  {
    property:
      "Enter before Bravo on a line of three list markers stores each empty item on a line of its own, and the reload shows every item",
    seed: "three-list-markers-on-one-line-after-an-item",
    anchor: "Bravo",
    seeded: {
      ...PLAIN,
      items: [
        ["Alpha", null, 1],
        ["", null, 1],
        ["", "", 2],
        ["Bravo", "", 3],
      ],
      paragraphs: ["Alpha", "", "", "Bravo"],
    },
    caret: { edge: "before", quote: "Bravo", at: ["Bravo", 0] },
    steps: [{ keys: (page) => page.keyboard.press("Enter"), lands: null }],
    rewrites: true,
    edited: {
      ...PLAIN,
      items: [
        ["Alpha", null, 1],
        ["", null, 1],
        ["", "", 2],
        ["", "", 3],
        ["Bravo", "", 3],
      ],
      paragraphs: ["Alpha", "", "", "", "Bravo"],
    },
    blocks: ["bullet_list"],
  },
  {
    property:
      "Zed and a line break typed into the empty outer item of a quoted line of two list markers keep the whole list inside the quote",
    seed: "two-list-markers-on-one-line-after-an-item-in-a-quote",
    anchor: "Bravo",
    seeded: {
      ...PLAIN,
      items: [
        ["Alpha", null, 1],
        ["", null, 1],
        ["Bravo", "", 2],
      ],
      paragraphs: ["Alpha", "", "Bravo"],
      quoted: 3,
    },
    // ArrowLeft at the start of Bravo puts the caret in the empty paragraph that opens the outer
    // item of Bravo's line.
    caret: { edge: "before", quote: "Bravo", move: ["ArrowLeft"], at: ["", 0] },
    // The line break is Shift+Enter, a hard break.
    steps: [
      { keys: (page) => page.keyboard.type("Zed"), lands: "Zed" },
      { keys: (page) => page.keyboard.press("Shift+Enter"), lands: null },
    ],
    rewrites: true,
    edited: {
      ...PLAIN,
      items: [
        ["Alpha", null, 1],
        ["Zed", null, 1],
        ["Bravo", "Zed", 2],
      ],
      paragraphs: ["Alpha", "Zed", "Bravo"],
      quoted: 3,
    },
    blocks: ["blockquote"],
  },
  {
    property:
      "Enter at the end of Zed over an empty sub-item keeps the sub-item inside the new item, in the stored Markdown and in getMarkdown's",
    seed: "item-words-then-a-blank-line-and-an-empty-sub-item",
    anchor: "Zed",
    seeded: {
      ...PLAIN,
      items: [
        ["Zed", null, 1],
        ["", "Zed", 2],
      ],
      paragraphs: ["Zed", ""],
    },
    caret: { edge: "after", quote: "Zed", at: ["Zed", 3] },
    steps: [{ keys: (page) => page.keyboard.press("Enter"), lands: null }],
    rewrites: true,
    edited: {
      ...PLAIN,
      items: [
        ["Zed", null, 1],
        ["", null, 1],
        ["", "", 2],
      ],
      paragraphs: ["Zed", "", ""],
    },
    blocks: ["bullet_list"],
  },
  {
    property:
      "Shift+Enter at the end of a quote's paragraph stores no backslash after its words, and the reload shows the paragraph in the quote",
    seed: "quote-holding-one-paragraph",
    anchor: "Zed",
    seeded: { ...PLAIN, items: [], paragraphs: ["Zed"] },
    caret: { edge: "after", quote: "Zed", at: ["Zed", 3] },
    steps: [{ keys: (page) => page.keyboard.press("Shift+Enter"), lands: null }],
    // Markdown has no form for a hard break at the end of a paragraph, so the edit changes no
    // reading of the stored Markdown and nothing the description's editor writes. The break
    // itself shows in the editor alone: ProseMirror draws a hard break as a `<br>`, and the
    // `<br>` it adds after one that ends its textblock carries this class.
    rewrites: false,
    editDraws: "blockquote br:not(.ProseMirror-trailingBreak)",
    edited: { ...PLAIN, items: [], paragraphs: ["Zed"] },
    blocks: ["blockquote"],
  },
  {
    property:
      "Shift+Enter and a space after a paragraph's words keep the break and the space in the stored Markdown, and the reload shows both",
    seed: "one-paragraph",
    anchor: "Zed",
    seeded: { ...PLAIN, items: [], paragraphs: ["Zed"] },
    caret: { edge: "after", quote: "Zed", at: ["Zed", 3] },
    // The space stands alone on the line the break opens, which would be blank were the space
    // written as it is, so each writer writes it as a character reference. Go writes the break
    // alone, a final break, as nothing, so only the document's token shows the first step; the
    // second waits on the token too, not on how Go spells the space.
    steps: [
      { keys: (page) => page.keyboard.press("Shift+Enter"), lands: null },
      { keys: (page) => page.keyboard.type(" "), lands: null },
    ],
    rewrites: true,
    spacesAlone: true,
    edited: { ...PLAIN, items: [], lines: [["Zed", " "]], paragraphs: ["Zed"] },
    blocks: ["paragraph"],
  },
  {
    property:
      "Shift+Enter, bold and a space after a paragraph's words keep the break and the bold space in the stored Markdown, and the reload shows both",
    seed: "one-paragraph",
    anchor: "Zed",
    seeded: { ...PLAIN, items: [], paragraphs: ["Zed"] },
    caret: { edge: "after", quote: "Zed", at: ["Zed", 3] },
    // Bold is the editor's own Mod-b, which changes no document until the space it marks is
    // typed, so the two are one step. Each writer keeps the space inside the mark as a character
    // reference, and the step waits on the token, as the space of the run above does.
    steps: [
      { keys: (page) => page.keyboard.press("Shift+Enter"), lands: null },
      {
        keys: async (page) => {
          await page.keyboard.press("ControlOrMeta+b");
          await page.keyboard.type(" ");
        },
        lands: null,
      },
    ],
    rewrites: true,
    spacesAlone: true,
    edited: { ...PLAIN, items: [], lines: [["Zed", " "]], paragraphs: ["Zed"], strong: [" "] },
    blocks: ["paragraph"],
  },
  {
    // @firefox: native replacement of a task paragraph must keep the code block in its item.
    // @webkit: native replacement of a task paragraph must keep the code block in its item.
    property:
      "A space typed over a task's words keeps its box and the code block under them inside the item, in the stored Markdown and in getMarkdown's, and the reload shows both @firefox @webkit",
    seed: "task-words-then-a-code-block",
    // The only word the edit leaves: the code block's.
    anchor: "c",
    seeded: {
      ...PLAIN,
      code: 1,
      codeInItems: 1,
      items: [["foo", null, 1]],
      paragraphs: ["foo"],
      tasks: [["foo", false]],
    },
    // The task's words are selected as a person selects them with the keyboard, Shift+End from
    // before them, so the selection ends where the paragraph ends.
    caret: {
      edge: "before",
      quote: "foo",
      move: ["Shift+End"],
      at: ["foo", 0],
      focus: ["foo", 3],
    },
    // The space replaces the task's words, so it is the whole text of the task's paragraph, which
    // each writer writes as a character reference after the box.
    steps: [{ keys: (page) => page.keyboard.type(" "), lands: null }],
    taskBlock: { kind: "code", code: "c" },
    rewrites: true,
    spacesAlone: true,
    edited: {
      ...PLAIN,
      code: 1,
      codeInItems: 1,
      items: [["", null, 1]],
      paragraphs: [""],
      tasks: [[" ", false]],
    },
    blocks: ["bullet_list"],
  },
  {
    // @firefox: native replacement of a task paragraph must keep the sublist in its item.
    // @webkit: native replacement of a task paragraph must keep the sublist in its item.
    property:
      "A space typed over a task's words keeps its box and the sublist under them inside the item, in the stored Markdown and in getMarkdown's, and the reload shows both @firefox @webkit",
    seed: "task-words-then-a-sublist",
    // The only word the edit leaves: the sublist item's.
    anchor: "k",
    seeded: {
      ...PLAIN,
      items: [
        ["foo", null, 1],
        ["k", "foo", 2],
      ],
      paragraphs: ["foo", "k"],
      tasks: [["foo", false]],
    },
    // Select only the task's words by the same native keyboard route as the code-block row.
    caret: {
      edge: "before",
      quote: "foo",
      move: ["Shift+End"],
      at: ["foo", 0],
      focus: ["foo", 3],
    },
    steps: [{ keys: (page) => page.keyboard.type(" "), lands: null }],
    rewrites: true,
    spacesAlone: true,
    taskBlock: { kind: "sublist" },
    edited: {
      ...PLAIN,
      items: [
        ["", null, 1],
        ["k", "", 2],
      ],
      paragraphs: ["", "k"],
      tasks: [[" ", false]],
    },
    blocks: ["bullet_list"],
  },
  deletingTaskWords(false),
  deletingTaskWords(true),
];

/** The lines of each paragraph of `paragraphs` whose words go on past a hard break, as
 *  `EngineTree` reads them: the text before each `<br>` the editor draws for a hard break and after
 *  the last, whitespace kept, without the non-editable chrome `documentTexts` leaves out. The
 *  `<br>` ProseMirror adds after a break that ends its textblock, which carries
 *  `ProseMirror-trailingBreak`, draws no break, and the empty lines a final run of breaks parts off
 *  are left out, as a reload holds none. */
function paragraphLines(paragraphs: Locator): Promise<string[][]> {
  return paragraphs.evaluateAll((elements) =>
    elements
      .map((paragraph) => {
        const lines = [""];
        const visit = (node: Node): void => {
          if (node instanceof HTMLBRElement) {
            if (!node.classList.contains("ProseMirror-trailingBreak")) lines.push("");
            return;
          }
          if (node instanceof Element && node.getAttribute("contenteditable") === "false") return;
          if (node instanceof Text) lines[lines.length - 1] += node.data;
          for (const child of node.childNodes) visit(child);
        };
        for (const child of paragraph.childNodes) visit(child);
        while (lines.length > 1 && lines.at(-1) === "") lines.pop();
        return lines;
      })
      .filter((lines) => lines.length > 1)
  );
}

/** Every list item `editor` draws, in document order, as `ItemAtDepth` reads an `<li>`: its
 *  words and its parent's as `listItems` (list-items.ts) reads them, with no whitespace at their
 *  end, and its depth, one more than the `<li>` elements of the editor it stands in. */
function itemsAtDepth(editor: Locator): Promise<ItemAtDepth[]> {
  return editor.evaluate((root) => {
    const words = (item: Element) =>
      (item.querySelector(":scope > p")?.textContent ?? "").trimEnd();
    /** The `<li>` of the editor that `element` stands in, or null. */
    const itemAround = (element: Element | null | undefined): Element | null => {
      const item = element?.closest("li");
      return item && root.contains(item) ? item : null;
    };
    return Array.from(root.querySelectorAll("li"), (item): ItemAtDepth => {
      const list = item.parentElement;
      const parent = itemAround(list);
      let depth = 1;
      for (let above = parent; above !== null; above = itemAround(above.parentElement)) depth++;
      const row: ItemAtDepth = [words(item), parent === null ? null : words(parent), depth];
      if (list instanceof HTMLOListElement) {
        row.push(list.start + Array.from(list.children).indexOf(item));
      }
      return row;
    });
  });
}

/** Every task item `editor` draws, in document order, as a `TaskBox`: the schema draws a task's
 *  `<li>` with `data-item-type="task"`, and whether its box is checked in `data-checked`. */
function taskBoxes(editor: Locator): Promise<TaskBox[]> {
  return editor
    .locator('li[data-item-type="task"]')
    .evaluateAll((items) =>
      items.map(
        (item): TaskBox => [
          item.querySelector(":scope > p")?.textContent ?? "",
          item.getAttribute("data-checked") === "true",
        ]
      )
    );
}

/** What `editor` shows, in the terms `Shown` names. */
async function shown(editor: Locator): Promise<Shown> {
  return {
    code: await editor.locator("pre").count(),
    codeInItems: await editor.locator("li pre").count(),
    emphasized: await editor.locator("p em").allTextContents(),
    items: await itemsAtDepth(editor),
    lines: await paragraphLines(editor.locator("p")),
    paragraphs: (await documentTexts(editor.locator("p"))).map((text) => text.trimEnd()),
    quoted: await editor.locator("blockquote li").count(),
    rules: await editor.locator("hr").count(),
    strong: await editor.locator("p strong").allTextContents(),
    struck: await editor.locator("p del").allTextContents(),
    tasks: await taskBoxes(editor),
  };
}

function expectShown(editor: Locator, want: Shown, what: string): Promise<void> {
  return expect.poll(() => shown(editor), what).toEqual(want);
}

/** The document `editor` holds, as `ProseMirrorNode.toJSON()` writes it. ProseMirror keeps on the
 *  root element it draws into (`pmViewDesc`) its description of the document it draws, whose node
 *  is the editor's document once the editor has drawn it. */
function editorDocument(editor: Locator): Promise<DocumentJSON> {
  return editor.evaluate((root) => {
    const drawn = (root as Element & { pmViewDesc?: { node?: { toJSON(): DocumentJSON } } })
      .pmViewDesc?.node;
    if (drawn === undefined) throw new Error("the editor's root draws no ProseMirror document");
    return drawn.toJSON();
  });
}

/** Records a task row's actual editor tree and reading after the assertion settles, including
 *  its failure path, with the engine the page runs in. These one-instant reads are evidence only:
 *  they choose no test action. A read failure is attached as an error so it cannot replace the
 *  assertion's own failure. */
async function attachTaskState(
  editor: Locator,
  run: Run,
  surface: "spec" | "description",
  stage: "after-typing" | "after-reload",
  testInfo: TestInfo
): Promise<void> {
  if (run.taskBlock === undefined) return;
  const [tree, reading] = await Promise.allSettled([editorDocument(editor), shown(editor)]);
  const browser = editor.page().context().browser();
  await testInfo.attach(`task-${run.taskBlock.kind}-${surface}-${stage}.json`, {
    body: JSON.stringify(
      {
        engine:
          browser === null
            ? { error: "the page's context belongs to no browser" }
            : browser.browserType().name(),
        project: testInfo.project.name,
        taskBlock: run.taskBlock.kind,
        surface,
        stage,
        tree: tree.status === "fulfilled" ? tree.value : { error: String(tree.reason) },
        shown: reading.status === "fulfilled" ? reading.value : { error: String(reading.reason) },
      },
      null,
      2
    ),
    contentType: "application/json",
  });
}

/** Asserts a task row's code block holds its text inside the task's item: the raw text of the
 *  `<code>` the schema draws in each `li pre`, which no chrome of the editor holds, compared with
 *  no whitespace normalization and with exactly one such element. `Shown` holds the block's place
 *  (`code`, `codeInItems`); this holds what it keeps. `what` names the surface and the moment. */
async function expectTaskCode(editor: Locator, run: Run, what: string): Promise<void> {
  const block = run.taskBlock;
  if (block?.kind !== "code") return;
  await expect
    .poll(
      () => editor.locator("li pre code").allTextContents(),
      `the task's code block holds other text in ${what}`
    )
    .toEqual([block.code]);
}

/** engine-tree.ts, which runs the headless engine under bun as read-back.ts runs
 *  engine-reading.ts. */
const ENGINE_TREE = fileURLToPath(new URL("./engine-tree.ts", import.meta.url));

/** The headless engine's tree of stored Markdown, from engine-tree.ts. */
function engineTree(markdown: string): EngineTree {
  return JSON.parse(execFileSync("bun", [ENGINE_TREE], { encoding: "utf8", input: markdown }));
}

/** The Markdown the headless engine writes of `doc`, a document's JSON, from engine-tree.ts run
 *  with the argument `write`. */
function engineWriting(doc: DocumentJSON): string {
  return execFileSync("bun", [ENGINE_TREE, "write"], {
    encoding: "utf8",
    input: JSON.stringify(doc),
  });
}

/** Go's reading of stored Markdown, taken as `goReadBack` (read-back.ts) takes it - written as a
 *  new issue's spec, which Go parses and renders again - with that issue's key, so a row can open
 *  the tree Go read in the editor. A row reads two Markdowns back, and the server refuses a second
 *  issue whose title is a near copy of one it holds (409 POSSIBLE_DUPLICATE), so the issue is
 *  created with `force`. */
async function goReading(markdown: string): Promise<{ key: string; markdown: string }> {
  const issue = await createIssue({
    force: true,
    project: "CORE",
    spec: markdown,
    title: "Read back",
  });
  return { key: issue.key, markdown: (await getArtifactText(issue.primary_artifact_id)).markdown };
}

/** The lines of `markdown` that CommonMark reads as a thematic break wherever they stand: three
 *  or more of one of `-`, `*` and `_`, with nothing but spaces, tabs, quote markers and the other
 *  two characters among them, so `- - - ` and `* - - -` both count. */
function thematicBreaks(markdown: string): string[] {
  return markdown
    .split("\n")
    .filter((line) => /^[-*_ \t>]*$/.test(line) && /([-*_])(?:.*\1){2}/.test(line));
}

/** Asserts `editor` shows `run`'s seed, then puts the caret where `run` says, or selects what it
 *  says, and asserts the selection stands there. */
async function placeTheCaret(page: Page, editor: Locator, run: Run): Promise<void> {
  await expectShown(editor, run.seeded, "the editor draws the seed otherwise");
  if (run.editDraws !== undefined) {
    await expect(editor.locator(run.editDraws), "the seed draws the edit's mark").toHaveCount(0);
  }
  await placeCaretIn(editor, run.caret.edge, run.caret.quote);
  for (const move of run.caret.move ?? []) await page.keyboard.press(move);
  await expect
    .poll(() => selectionInEditor(editor), "the selection stands elsewhere")
    .toEqual({ anchor: run.caret.at, focus: run.caret.focus ?? run.caret.at });
}

/** Asserts `editor` shows what `run`'s edit makes, and draws what the edit draws that no Markdown
 *  holds, where there is such a thing. Task rows record the state before waiting for the spec's
 *  write or blurring the description, even if the assertion fails. */
async function expectTheEdit(
  editor: Locator,
  run: Run,
  surface: "spec" | "description",
  testInfo: TestInfo
): Promise<void> {
  try {
    await expectShown(editor, run.edited, `the edit made another document in the ${surface}`);
    if (run.editDraws !== undefined) {
      await expect(
        editor.locator(run.editDraws),
        `the edit drew nothing in the ${surface}`
      ).toHaveCount(1);
    }
    await expectTaskCode(editor, run, `the ${surface}`);
  } finally {
    await attachTaskState(editor, run, surface, "after-typing", testInfo);
  }
}

/** Makes `run`'s edit in an issue's spec, which the server stores step by step as Go renders it,
 *  reloads the page, and answers the stored Markdown once the reload shows what the editor showed
 *  before the reload. */
async function editTheSpec(page: Page, run: Run, testInfo: TestInfo): Promise<string> {
  const issue = await createIssue({
    project: "CORE",
    spec: fixture(run.seed).markdown,
    title: "Edited spec",
  });
  await openSpec(page, issue.key, run.anchor);
  const editor = documentEditor(page);
  await placeTheCaret(page, editor, run);
  for (const [index, step] of run.steps.entries()) {
    const before = await getArtifactText(issue.primary_artifact_id);
    await step.keys(page);
    if (index === run.steps.length - 1) await expectTheEdit(editor, run, "spec", testInfo);
    await expect
      .poll(
        async () => {
          const now = await getArtifactText(issue.primary_artifact_id);
          return step.lands === null
            ? now.token !== before.token
            : now.markdown.includes(step.lands);
        },
        { message: "the server never held the spec's edit", timeout: 15_000 }
      )
      .toBe(true);
  }
  await page.reload();
  try {
    await expect(editor).toContainText(run.anchor);
    await expect(connectedDot(page)).toHaveText("connected");
    await expectShown(
      editor,
      run.reloadedRoom ?? run.edited,
      "the reloaded spec shows another document"
    );
    await expectTaskCode(editor, run, "the reloaded spec");
  } finally {
    await attachTaskState(editor, run, "spec", "after-reload", testInfo);
  }
  return (await getArtifactText(issue.primary_artifact_id)).markdown;
}

/** Makes `run`'s edit in a priority's description and leaves the editor, which then writes the
 *  Markdown its `getMarkdown` gives where the edit changed it, reloads the page, and answers that
 *  Markdown, the write's own body, once the reload shows what the editor showed before the write
 *  and the server holds it. An edit that changes no Markdown leaves the editor nothing to write,
 *  and it answers the description the server holds. For a run of spaces alone (`spacesAlone`),
 *  it also asserts that the write is what the headless engine writes of the editor's tree. */
async function editTheDescription(page: Page, run: Run, testInfo: TestInfo): Promise<string> {
  const priority = await createPriority({
    description: fixture(run.seed).markdown,
    owner: "alice",
    title: "Edited description",
  });
  await page.goto(`/priorities/${priority.id}`);
  const editor = page.getByRole("textbox", { exact: true, name: "Description" });
  await expect(editor).toContainText(run.anchor);
  await placeTheCaret(page, editor, run);
  const saved = run.rewrites
    ? page.waitForResponse(
        (answer) =>
          answer.request().method() === "PATCH" &&
          answer.url().endsWith(`/api/v1/priorities/${priority.id}`)
      )
    : undefined;
  for (const step of run.steps) await step.keys(page);
  await expectTheEdit(editor, run, "description", testInfo);
  // The tree `getMarkdown` writes, whether the typing at rest or the blur below starts the write:
  // the editor holds it from the edit on, since the answer to its own write draws nothing over it.
  const tree = await editorDocument(editor);
  await editor.blur();
  let written: string | undefined;
  if (saved !== undefined) {
    const response = await saved;
    expect(response.ok(), "the description's write failed").toBe(true);
    const body: unknown = response.request().postDataJSON()?.description;
    if (typeof body !== "string") throw new Error("the description's write carried no text");
    written = body;
  }
  if (run.spacesAlone === true) {
    expect
      .soft(written, "getMarkdown wrote other Markdown than the headless engine writes of its tree")
      .toBe(engineWriting(tree));
  }
  await page.reload();
  try {
    await expect(editor).toContainText(run.anchor);
    await expectShown(
      editor,
      run.readBack ?? run.edited,
      "the reloaded description shows another document"
    );
    await expectTaskCode(editor, run, "the reloaded description");
  } finally {
    await attachTaskState(editor, run, "description", "after-reload", testInfo);
  }
  const stored = (await listPriorities()).priorities?.find((row) => row.id === priority.id);
  if (written !== undefined) {
    expect(stored?.description, "the server holds other text than getMarkdown wrote").toBe(written);
  }
  return written ?? stored?.description ?? "";
}

/** A backslash after `Zed` that ends its paragraph, which CommonMark then reads as text: the last
 *  character of its line but spaces and tabs, before the end of the Markdown, a blank line or a
 *  line that opens with a list marker, which the list shapes of these runs put after a paragraph,
 *  each line with whatever quote markers and indentation stand before it. Before a line that goes
 *  on with the paragraph, as one holding a space written as a character reference does, the
 *  backslash is a hard break. */
const BACKSLASH_ENDING_A_PARAGRAPH =
  /Zed\\[ \t]*(?:$|\n[ \t>]*(?:$|\n|(?:[-*+]|\d+[.)])(?:[ \t\n]|$)))/;

/** Asserts a stored Markdown, `what`, is free of the three flaws: a thematic break, and a
 *  backslash after `Zed` that ends its paragraph (`BACKSLASH_ENDING_A_PARAGRAPH`), which reads
 *  back as text. A code block the editor's tree does not hold, such as one holding a marker line
 *  or one moved out of its item, shows in each reading's tree. */
function expectNoFlaw(markdown: string, what: string): void {
  expect.soft(thematicBreaks(markdown), `${what} holds a thematic break:\n${markdown}`).toEqual([]);
  expect
    .soft(markdown, `${what} holds a backslash that ends the paragraph of Zed`)
    .not.toMatch(BACKSLASH_ENDING_A_PARAGRAPH);
}

/** Asserts each reader reads `markdown`, which a writer stored for `run`'s edit, as the editor
 *  showed the edit: the headless engine, and Go, whose reading the editor draws when it opens a
 *  new issue holding `markdown`. */
async function expectReadings(page: Page, run: Run, what: string, markdown: string): Promise<void> {
  expectNoFlaw(markdown, what);
  const { blocks, ...engine } = engineTree(markdown);
  expect
    .soft(blocks, `the engine reads ${what} into other blocks:\n${markdown}`)
    .toEqual(run.blocks);
  expect
    .soft(engine, `the engine reads ${what} otherwise:\n${markdown}`)
    .toEqual(run.readBack ?? run.edited);
  const go = await goReading(markdown);
  expectNoFlaw(go.markdown, `Go's rendering of ${what}`);
  await openSpec(page, go.key, run.anchor);
  await expectShown(
    documentEditor(page),
    run.readBack ?? run.edited,
    `Go reads ${what} otherwise:\n${markdown}`
  );
}

for (const run of RUNS) {
  // SLOW(>=2s): edits a spec and a priority's description, waits for each write and reloads each
  // page, then reads each stored Markdown through the headless engine and opens Go's reading.
  test(run.property, async ({ page }, testInfo) => {
    await createProject({ key: "CORE", name: "Core" });
    const spec = await editTheSpec(page, run, testInfo);
    const description = await editTheDescription(page, run, testInfo);
    await expectReadings(page, run, "the spec's stored Markdown", spec);
    await expectReadings(
      page,
      run,
      "the Markdown getMarkdown wrote for the description",
      description
    );
  });
}
