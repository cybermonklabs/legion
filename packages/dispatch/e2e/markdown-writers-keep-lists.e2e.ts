/** A list, a quote or a paragraph edited in the Proof editor keeps its shape through a save and a
 *  reload, in the Markdown each writer stores: Go's renderer for an issue's spec, and the editor's
 *  own `getMarkdown` for a priority's description. That Markdown holds no thematic break, no code
 *  block and no backslash that ends a paragraph, it keeps a hard break that only a space follows
 *  and that space, and the headless engine and Go each read it back as the tree the editor
 *  showed.
 *  @stack real an issue's live spec, which Go's renderer stores, and a priority's description,
 *  which stores what the editor writes, against a local Dispatch and PostgreSQL */
import { execFileSync } from "node:child_process";
import { fileURLToPath } from "node:url";

import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import { createIssue, createPriority, createProject, getArtifactText, listPriorities } from "./api";
import { connectedDot, documentEditor, documentTexts, openSpec, placeCaretIn } from "./editor";
import type { EngineTree } from "./engine-tree";
import { type Item, listItems, selectionInEditor } from "./list-items";
import { expect, type Locator, type Page, test } from "./test";

/** What a reader sees of a document in the Proof editor, in the terms `EngineTree` reads stored
 *  Markdown in: its list items as `listItems` reads them, each paragraph's words, the lines of
 *  each paragraph whose words go on past a hard break, how many list items stand in a quote, and
 *  how many rules and code blocks it draws. No word ends in whitespace: Markdown takes it off a
 *  paragraph's end, so a line feed typed at the end of a text is no part of what a reload shows.
 *  A paragraph's lines keep theirs: a space after a hard break is part of what a reload shows
 *  where its writer writes it as a character reference. */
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
  /** Where the caret goes: beside `quote`, then moved by the key `move`, where there is one. `at`
   *  is where the selection then stands, as `selectionInEditor` reads it. */
  readonly caret: {
    readonly edge: "before" | "after";
    readonly quote: string;
    readonly move?: string;
    readonly at: readonly [paragraph: string, offset: number];
  };
  /** The edit, in the steps the issue's spec stores one at a time. */
  readonly steps: readonly Step[];
  /** Whether the edit changes the Markdown the editor writes of the document. The description's
   *  editor writes on blur only a text that differs from the one it took in, so an edit that
   *  changes nothing Markdown has a form for leaves it nothing to write. */
  readonly rewrites: boolean;
  /** A selector for what the edit draws that no reading of Markdown holds, where there is such a
   *  thing: one element in the editor matches it once the edit is made, and none before. */
  readonly editDraws?: string;
  /** What the editor shows once the edit is made: what every reload and every reading of the
   *  stored Markdown must show too. */
  readonly edited: Shown;
  /** The types of the edited document's top-level blocks, as the headless engine reads them. */
  readonly blocks: readonly string[];
}

const NO_BLOCK = { code: 0, quoted: 0, rules: 0 } as const;

// One run for each list, quote or paragraph shape whose stored Markdown can read back as another
// document: list markers alone on a line, which can read as a rule; words and a hard break typed
// into an empty outer item in a quote; an empty sub-item under the item Enter splits off; a hard
// break at the end of a quote's paragraph, which a backslash would turn into text; and a hard break
// that only a space follows at the end of a paragraph, whose space alone on its line would end the
// paragraph and turn the break's backslash into text.
const RUNS: readonly Run[] = [
  {
    property:
      "Enter before Bravo on a line of three list markers stores each empty item on a line of its own, and the reload shows every item",
    seed: "three-list-markers-on-one-line-after-an-item",
    anchor: "Bravo",
    seeded: {
      ...NO_BLOCK,
      items: [
        ["Alpha", null],
        ["", null],
        ["", ""],
        ["Bravo", ""],
      ],
      paragraphs: ["Alpha", "", "", "Bravo"],
    },
    caret: { edge: "before", quote: "Bravo", at: ["Bravo", 0] },
    steps: [{ keys: (page) => page.keyboard.press("Enter"), lands: null }],
    rewrites: true,
    edited: {
      ...NO_BLOCK,
      items: [
        ["Alpha", null],
        ["", null],
        ["", ""],
        ["", ""],
        ["Bravo", ""],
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
      ...NO_BLOCK,
      items: [
        ["Alpha", null],
        ["", null],
        ["Bravo", ""],
      ],
      paragraphs: ["Alpha", "", "Bravo"],
      quoted: 3,
    },
    // ArrowLeft at the start of Bravo puts the caret in the empty paragraph that opens the outer
    // item of Bravo's line.
    caret: { edge: "before", quote: "Bravo", move: "ArrowLeft", at: ["", 0] },
    // The line break is Shift+Enter, a hard break.
    steps: [
      { keys: (page) => page.keyboard.type("Zed"), lands: "Zed" },
      { keys: (page) => page.keyboard.press("Shift+Enter"), lands: null },
    ],
    rewrites: true,
    edited: {
      ...NO_BLOCK,
      items: [
        ["Alpha", null],
        ["Zed", null],
        ["Bravo", "Zed"],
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
      ...NO_BLOCK,
      items: [
        ["Zed", null],
        ["", "Zed"],
      ],
      paragraphs: ["Zed", ""],
    },
    caret: { edge: "after", quote: "Zed", at: ["Zed", 3] },
    steps: [{ keys: (page) => page.keyboard.press("Enter"), lands: null }],
    rewrites: true,
    edited: {
      ...NO_BLOCK,
      items: [
        ["Zed", null],
        ["", null],
        ["", ""],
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
    seeded: { ...NO_BLOCK, items: [], paragraphs: ["Zed"] },
    caret: { edge: "after", quote: "Zed", at: ["Zed", 3] },
    steps: [{ keys: (page) => page.keyboard.press("Shift+Enter"), lands: null }],
    // Markdown has no form for a hard break at the end of a paragraph, so the edit changes no
    // reading of the stored Markdown and nothing the description's editor writes. The break
    // itself shows in the editor alone: ProseMirror draws a hard break as a `<br>`, and the
    // `<br>` it adds after one that ends its textblock carries this class.
    rewrites: false,
    editDraws: "blockquote br:not(.ProseMirror-trailingBreak)",
    edited: { ...NO_BLOCK, items: [], paragraphs: ["Zed"] },
    blocks: ["blockquote"],
  },
  {
    property:
      "Shift+Enter and a space after a paragraph's words keep the break and the space in the stored Markdown, and the reload shows both",
    seed: "one-paragraph",
    anchor: "Zed",
    seeded: { ...NO_BLOCK, items: [], paragraphs: ["Zed"] },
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
    edited: { ...NO_BLOCK, items: [], lines: [["Zed", " "]], paragraphs: ["Zed"] },
    blocks: ["paragraph"],
  },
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

async function shown(editor: Locator): Promise<Shown> {
  const items = (await listItems(editor)).map(
    ([text, parent, ...number]): Item => [
      text.trimEnd(),
      parent === null ? null : parent.trimEnd(),
      ...number,
    ]
  );
  const lines = await paragraphLines(editor.locator("p"));
  return {
    code: await editor.locator("pre").count(),
    items,
    ...(lines.length > 0 ? { lines } : {}),
    paragraphs: (await documentTexts(editor.locator("p"))).map((text) => text.trimEnd()),
    quoted: await editor.locator("blockquote li").count(),
    rules: await editor.locator("hr").count(),
  };
}

function expectShown(editor: Locator, want: Shown, what: string): Promise<void> {
  return expect.poll(() => shown(editor), what).toEqual(want);
}

/** The headless engine's tree of stored Markdown, from engine-tree.ts, which runs under bun as
 *  read-back.ts runs engine-reading.ts. */
function engineTree(markdown: string): EngineTree {
  const script = fileURLToPath(new URL("./engine-tree.ts", import.meta.url));
  return JSON.parse(execFileSync("bun", [script], { encoding: "utf8", input: markdown }));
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

/** Asserts `editor` shows `run`'s seed, then puts the caret where `run` says and asserts it
 *  stands there. */
async function placeTheCaret(page: Page, editor: Locator, run: Run): Promise<void> {
  await expectShown(editor, run.seeded, "the editor draws the seed otherwise");
  if (run.editDraws !== undefined) {
    await expect(editor.locator(run.editDraws), "the seed draws the edit's mark").toHaveCount(0);
  }
  await placeCaretIn(editor, run.caret.edge, run.caret.quote);
  if (run.caret.move !== undefined) await page.keyboard.press(run.caret.move);
  await expect
    .poll(() => selectionInEditor(editor), "the caret stands elsewhere")
    .toEqual({ anchor: run.caret.at, focus: run.caret.at });
}

/** Asserts `editor` shows what `run`'s edit makes, and draws what the edit draws that no Markdown
 *  holds, where there is such a thing. `what` names the surface. */
async function expectTheEdit(editor: Locator, run: Run, what: string): Promise<void> {
  await expectShown(editor, run.edited, `the edit made another document in ${what}`);
  if (run.editDraws !== undefined) {
    await expect(editor.locator(run.editDraws), `the edit drew nothing in ${what}`).toHaveCount(1);
  }
}

/** Makes `run`'s edit in an issue's spec, which the server stores step by step as Go renders it,
 *  reloads the page, and answers the stored Markdown once the reload shows what the editor showed
 *  before the reload. */
async function editTheSpec(page: Page, run: Run): Promise<string> {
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
    if (index === run.steps.length - 1) await expectTheEdit(editor, run, "the spec");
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
  await expect(editor).toContainText(run.anchor);
  await expect(connectedDot(page)).toHaveText("connected");
  await expectShown(editor, run.edited, "the reloaded spec shows another document");
  return (await getArtifactText(issue.primary_artifact_id)).markdown;
}

/** Makes `run`'s edit in a priority's description and leaves the editor, which then writes the
 *  Markdown its `getMarkdown` gives where the edit changed it, reloads the page, and answers that
 *  Markdown, the write's own body, once the reload shows what the editor showed before the write
 *  and the server holds it. An edit that changes no Markdown leaves the editor nothing to write,
 *  and it answers the description the server holds. */
async function editTheDescription(page: Page, run: Run): Promise<string> {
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
  await expectTheEdit(editor, run, "the description");
  await editor.blur();
  let written: string | undefined;
  if (saved !== undefined) {
    const response = await saved;
    expect(response.ok(), "the description's write failed").toBe(true);
    const body: unknown = response.request().postDataJSON()?.description;
    if (typeof body !== "string") throw new Error("the description's write carried no text");
    written = body;
  }
  await page.reload();
  await expect(editor).toContainText(run.anchor);
  await expectShown(editor, run.edited, "the reloaded description shows another document");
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
 *  back as text. A code block holding a marker line shows in each reading's tree. */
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
  expect.soft(engine, `the engine reads ${what} otherwise:\n${markdown}`).toEqual(run.edited);
  const go = await goReading(markdown);
  expectNoFlaw(go.markdown, `Go's rendering of ${what}`);
  await openSpec(page, go.key, run.anchor);
  await expectShown(documentEditor(page), run.edited, `Go reads ${what} otherwise:\n${markdown}`);
}

for (const run of RUNS) {
  // SLOW(>=2s): edits a spec and a priority's description, waits for each write and reloads each
  // page, then reads each stored Markdown through the headless engine and opens Go's reading.
  test(run.property, async ({ page }) => {
    await createProject({ key: "CORE", name: "Core" });
    const spec = await editTheSpec(page, run);
    const description = await editTheDescription(page, run);
    await expectReadings(page, run, "the spec's stored Markdown", spec);
    await expectReadings(
      page,
      run,
      "the Markdown getMarkdown wrote for the description",
      description
    );
  });
}
