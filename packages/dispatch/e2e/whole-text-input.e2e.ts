/**
 * The document editor keeps every character of words that arrive in one piece: one text the
 * browser inserts, as an input method's commit, autocorrect or dictation does, or an input
 * method's composition. Where an input rule matches the whole text, its delimiters go and its
 * words stay under the mark, as the same keys typed one by one leave them; where none does, the
 * text stays as it came. A line break in such a text is a hard break in a paragraph, a line feed in
 * a code block's text, the end of a heading with the words after it in a new paragraph, and a space
 * in a table cell, in every engine and while another person edits the document, and no input rule
 * runs on a text that holds one. Where a line break does what Enter does, in a heading and at the
 * end of a paragraph, it makes the blocks Enter makes there, and each character the words leave
 * carries the typist's authorship mark, as each key typed leaves it. A composition that ends with
 * no text, as one a person cancels, leaves none of its own words and no undo step; an Escape
 * changes nothing where no composition is in progress, or where Chromium still holds one; one
 * undo after a composition takes back the composition alone, though another person typed during
 * it, and the undo that then takes back an edit typed before it keeps every character of both
 * people. Keys typed one by one run the input rules at each key, and a paste of the words as plain
 * text is read as Markdown. The editor's input rules read a text that arrives in one piece whole
 * through the patch of `@milkdown/prose` (packages/proof-editor/docs/upstream.md), and
 * packages/proof-editor/src/whole-text-input.ts puts in a text that holds a line break.
 *
 * Most rows put their word shapes into as many copies of one place in one document, each copy
 * after a paragraph `Case <n>.`, and read the Markdown the server saves for each copy. The rows of a
 * selection across blocks put the words in over a selection of a document of two paragraphs. The
 * rows of a line break that does what Enter does also read who each character an editor draws is
 * by, which the Markdown never holds (authored-input-rules.e2e.ts), and most of them compare the
 * document with the one the same keys leave. The rows of two editors open one document in two
 * editors and compose in one while the other types, in another paragraph or among the words the
 * composition has not yet committed, which it then commits or cancels, each with no pause and
 * again at a person's pace (`COMPOSITION_PACES`); words typed among those have no settled place
 * there, and may stand where the composition began, beside the composed words. Some of them have
 * the composing editor type a word before the composition and undo that word too, and read of
 * that undo only that every character of both people stays once, alike in both editors, not
 * where the other person's words then stand. Others have the other editor delete `Bra` once the
 * composition commits, and read of the composing editor's one undo then only that it leaves the
 * one paragraph `Alpha vo` or `Alpha Bravo`, alike in both editors, not which; and two type `Zed`,
 * Enter or Shift+Enter, and `More` key by key in place of the composition before the same deletion
 * and undo, and attach what each step leaves rather than assert it. All of them read the
 * document's blocks, as the server saves them and as each editor draws them.
 *
 * @stack real the words go into the live editor of a spec, and the Go server saves its Markdown
 */

import { fromMarkdown } from "mdast-util-from-markdown";
import { gfmTableFromMarkdown } from "mdast-util-gfm-table";
import { gfmTable } from "micromark-extension-gfm-table";

import type { MarkdownNode } from "../web/src/__tests__/markdown-list-items";
import { createIssue, createProject, getArtifactText } from "./api";
import { literal } from "./dashboard-support";
import {
  authorship,
  documentEditor,
  documentTexts,
  openSpec,
  paste,
  placeCaret,
  selectTextIn,
} from "./editor";
import { settledValue } from "./settled";
import { type CDPSession, expect, type Locator, type Page, test } from "./test";

/** The word shapes, in the order of the document's copies. */
const SHAPES = [
  "Zed",
  " Zed",
  "Zed ",
  "Zed\nMore",
  "\nZed",
  "- Zed",
  "1. Zed",
  "**Zed**",
  "*Zed",
] as const;

/** Where the words go: the block each copy holds, and where its caret goes. In the outer item of
 *  `- - Bravo` the caret goes in the outer item's empty paragraph, before the inner item. */
const PLACES = {
  cell: {
    block: "| Head |\n| --- |\n| Alpha |",
    caret: "after Alpha",
    name: "at the end of a table cell's words",
  },
  code: {
    block: "```\nAlpha\n```",
    caret: "after Alpha",
    name: "at the end of a code block's text",
  },
  heading: { block: "# Alpha", caret: "after Alpha", name: "at the end of a heading" },
  middle: { block: "# AlphaBravo", caret: "before Bravo", name: "in the middle of a heading" },
  item: { block: "- Bravo", caret: "before Bravo", name: "at the start of a list item" },
  opened: {
    block: "Alpha x \\*\\*ZeBravo",
    caret: "before Bravo",
    name: "after an opened x **Ze in a paragraph",
  },
  outer: { block: "- - Bravo", caret: "outer item", name: "in the outer item of - - Bravo" },
  paragraph: {
    block: "Alpha Bravo",
    caret: "before Bravo",
    name: "inside a paragraph, after Alpha",
  },
} as const;

type Place = keyof typeof PLACES;

/** The places every shape goes into, whose seed the server saves as it is written. */
const SHAPE_PLACES = ["item", "outer", "paragraph"] as const;

type ShapePlace = (typeof SHAPE_PLACES)[number];

/** The blocks where Markdown gives a line break another form than a hard break. */
const BLOCK_PLACES = ["heading", "middle", "cell", "code"] as const;

type BlockPlace = (typeof BLOCK_PLACES)[number];

/** What the server saves for the copy of `**Zed**` once the strong rule takes it, put in whole or
 *  typed key by key: Zed under the mark. */
const STRONG: Record<ShapePlace, string> = {
  item: "- **Zed**Bravo",
  outer: "- **Zed**\n  - Bravo",
  paragraph: "Alpha **Zed**Bravo",
};

/** The Markdown the server saves for each copy after its shape goes in one piece, by an insert or
 *  a composition: every character stays, a line break is a hard break (`\` at a line's end), and
 *  only `**Zed**`, which the strong rule matches whole, loses its delimiters, as the keys typed one
 *  by one lose them (`STRONG`). */
const WHOLE: Record<ShapePlace, readonly string[]> = {
  item: [
    "- ZedBravo",
    "- &#32;ZedBravo",
    "- Zed Bravo",
    "- Zed\\\n  MoreBravo",
    "- \\\n  ZedBravo",
    "- \\- ZedBravo",
    "- 1\\. ZedBravo",
    STRONG.item,
    "- \\*ZedBravo",
  ],
  outer: [
    "- Zed\n  - Bravo",
    "- &#32;Zed\n  - Bravo",
    "- Zed&#32;\n  - Bravo",
    "- Zed\\\n  More\n  - Bravo",
    "- \\\n  Zed\n  - Bravo",
    "- \\- Zed\n  - Bravo",
    "- 1\\. Zed\n  - Bravo",
    STRONG.outer,
    "- \\*Zed\n  - Bravo",
  ],
  paragraph: [
    "Alpha ZedBravo",
    "Alpha  ZedBravo",
    "Alpha Zed Bravo",
    "Alpha Zed\\\nMoreBravo",
    "Alpha \\\nZedBravo",
    "Alpha - ZedBravo",
    "Alpha 1. ZedBravo",
    STRONG.paragraph,
    "Alpha \\*ZedBravo",
  ],
};

/** The Markdown the server saves for each copy after its shape goes in as keys typed one by one:
 *  the line break is Enter, which starts a new item or a new paragraph, and a `- `, `1. ` or `*`
 *  typed before words stays text. */
const KEYS: Record<ShapePlace, readonly string[]> = {
  item: [
    "- ZedBravo",
    "- &#32;ZedBravo",
    "- Zed Bravo",
    "- Zed\n- MoreBravo",
    "- \n- ZedBravo",
    "- \\- ZedBravo",
    "- 1\\. ZedBravo",
    STRONG.item,
    "- \\*ZedBravo",
  ],
  outer: [
    "- Zed\n  - Bravo",
    "- &#32;Zed\n  - Bravo",
    "- Zed&#32;\n  - Bravo",
    "- Zed\n- More\n  - Bravo",
    "- \n- Zed\n  - Bravo",
    "- \\- Zed\n  - Bravo",
    "- 1\\. Zed\n  - Bravo",
    STRONG.outer,
    "- \\*Zed\n  - Bravo",
  ],
  paragraph: [
    "Alpha ZedBravo",
    "Alpha  ZedBravo",
    "Alpha Zed Bravo",
    "Alpha Zed\n\nMoreBravo",
    "Alpha&#32;\n\nZedBravo",
    "Alpha - ZedBravo",
    "Alpha 1. ZedBravo",
    STRONG.paragraph,
    "Alpha \\*ZedBravo",
  ],
};

/** The Markdown the server saves for each copy after its shape is pasted as plain text, which the
 *  editor reads as Markdown: a blank at either end of the words, a leading line break and a list
 *  marker go, a line break inside the words is a hard break, and `**Zed**` is bold. */
const PASTED: Record<ShapePlace, readonly string[]> = {
  item: [
    "- ZedBravo",
    "- ZedBravo",
    "- ZedBravo",
    "- Zed\\\n  MoreBravo",
    "- ZedBravo",
    "- ZedBravo",
    "- ZedBravo",
    "- **Zed**Bravo",
    "- \\*ZedBravo",
  ],
  outer: [
    "- Zed\n  - Bravo",
    "- Zed\n  - Bravo",
    "- Zed\n  - Bravo",
    "- Zed\\\n  More\n  - Bravo",
    "- Zed\n  - Bravo",
    "- Zed\n  - Bravo",
    "- Zed\n  - Bravo",
    "- **Zed**\n  - Bravo",
    "- \\*Zed\n  - Bravo",
  ],
  paragraph: [
    "Alpha ZedBravo",
    "Alpha ZedBravo",
    "Alpha ZedBravo",
    "Alpha Zed\\\nMoreBravo",
    "Alpha ZedBravo",
    "Alpha ZedBravo",
    "Alpha ZedBravo",
    "Alpha **Zed**Bravo",
    "Alpha \\*ZedBravo",
  ],
};

/** What the server saves in each of `BLOCK_PLACES` after `Zed\nMore` goes in one piece at the
 *  end of its words, read as `blocksOf` reads it: the heading ends at the line break and `More` is a
 *  paragraph of its own, the cell holds a space for it, and the code text a line feed. */
const BLOCKS: Record<BlockPlace, readonly string[]> = {
  cell: ["cell: Head", "cell: AlphaZed More"],
  code: ["code: AlphaZed\nMore"],
  heading: ["heading 0: AlphaZed", "paragraph 0: More"],
  middle: ["heading 0: AlphaZed", "heading 0: MoreBravo"],
};

/** The Markdown lines the server saves for each heading of `BLOCK_PLACES` once `Zed\nMore` goes in
 *  one piece, as written rather than as `blocksOf` reads them (`BLOCKS`), without blank lines. */
const HEADING_MARKDOWN: Partial<Record<Place, readonly string[]>> = {
  heading: ["# AlphaZed", "More"],
  middle: ["# AlphaZed", "# MoreBravo"],
};

/** The person the `page` fixture signs in as (./test.ts), as an authorship mark names the one who
 *  types. */
const TYPIST = "human:alice";

/** A run of text and the person its authorship mark names, or null where no mark covers it, as
 *  `authorship` in ./editor.ts reads a block. */
type Run = [string, string | null];

/** The paragraphs and headings an editor draws, in order, each as its runs (`drawnAuthorship`). */
type Authorship = Run[][];

/** A run of the words put in: it carries the typist's authorship mark, as each key typed does. */
function typed(text: string): Run {
  return [text, TYPIST];
}

/** A run no authorship mark covers, such as the words the spec was written with. */
function unmarked(text: string): Run {
  return [text, null];
}

/** Who each character of the paragraphs and headings an editor draws is by once `Zed\nMore` goes
 *  in one piece in a heading of `BLOCK_PLACES`, where the line break does what Enter does: every
 *  character of the words the typist's, and the words the spec was written with no one's. A table
 *  cell and a code block take no Enter, so their rows read no authorship. */
const BLOCK_AUTHORSHIP: Partial<Record<BlockPlace, Authorship>> = {
  heading: [[unmarked("Case 1.")], [unmarked("Alpha"), typed("Zed")], [typed("More")]],
  middle: [
    [unmarked("Case 1.")],
    [unmarked("Alpha"), typed("Zed")],
    [typed("More"), unmarked("Bravo")],
  ],
};

/** The Markdown the server saves for each copy, in the order of the copies: the text after each
 *  `Case <n>.` paragraph, without the blank lines around it. */
function copies(markdown: string): string[] {
  return markdown
    .split(/^Case \d\.\n/m)
    .slice(1)
    .map((copy) => copy.replace(/^\n+|\n+$/g, ""));
}

/** The words of `node`, a hard break read as a line break. */
function wordsOf(node: MarkdownNode): string {
  if (node.type === "break") return "\n";
  if (node.value !== undefined) return node.value;
  return (node.children ?? []).map(wordsOf).join("");
}

/** The words of `markdown` as GFM reads it, with strong text between `<strong>` and `</strong>`: a
 *  delimiter the reader takes as text stays in the words however the writer escapes it, and one it
 *  takes as a mark is gone from them. */
function markedWords(markdown: string): string {
  const words = (node: MarkdownNode): string => {
    if (node.type === "break") return "\n";
    const inner = node.value ?? (node.children ?? []).map(words).join("");
    return node.type === "strong" ? `<strong>${inner}</strong>` : inner;
  };
  return words(fromMarkdown(markdown));
}

/** Each heading, paragraph, table cell and code block of `markdown` as GFM reads it, in order, as
 *  its kind and its words: a heading or paragraph with the number of list items it stands in, a
 *  cell, and a code block's text. */
function blocksOf(markdown: string): string[] {
  const blocks: string[] = [];
  const visit = (node: MarkdownNode, items: number): void => {
    if (node.type === "heading" || node.type === "paragraph") {
      blocks.push(`${node.type} ${items}: ${wordsOf(node)}`);
    } else if (node.type === "tableCell") {
      blocks.push(`cell: ${wordsOf(node)}`);
    } else if (node.type === "code") {
      blocks.push(`code: ${node.value ?? ""}`);
    } else {
      for (const child of node.children ?? []) {
        visit(child, node.type === "listItem" ? items + 1 : items);
      }
    }
  };
  visit(
    fromMarkdown(markdown, { extensions: [gfmTable()], mdastExtensions: [gfmTableFromMarkdown()] }),
    0
  );
  return blocks;
}

/** The paragraphs an editor draws, in order, read as `blocksOf` reads the Markdown: each with the
 *  number of list items it stands in and its words, a hard break read as a line break, and none of
 *  the chrome that is no text of the document, such as a collaborator's cursor label (as
 *  `documentTexts` in ./editor.ts leaves it out). */
function drawnParagraphs(editor: Locator): Promise<string[]> {
  return editor.evaluate((root) =>
    [...root.querySelectorAll("p")].map((paragraph) => {
      let items = 0;
      for (
        let item = paragraph.closest("li");
        item !== null;
        item = item.parentElement?.closest("li") ?? null
      ) {
        items += 1;
      }
      const drawn = paragraph.cloneNode(true) as Element;
      for (const chrome of drawn.querySelectorAll('[contenteditable="false"]')) chrome.remove();
      let words = "";
      for (const node of drawn.childNodes) {
        if (node.nodeName === "BR") {
          if (!(node as Element).classList.contains("ProseMirror-trailingBreak")) words += "\n";
        } else {
          words += node.textContent ?? "";
        }
      }
      return `paragraph ${items}: ${words}`;
    })
  );
}

/** Who each character of the paragraphs and headings `page`'s editor draws is by, block by block
 *  in order, each read as `authorship` in ./editor.ts reads a block: its text a caret can enter in
 *  runs, each with the person its authorship mark names. No authorship mark reaches the Markdown
 *  the server saves, so a row reads them from the editor. */
async function drawnAuthorship(page: Page): Promise<Authorship> {
  const blocks = await documentEditor(page).locator("p, h1, h2, h3, h4, h5, h6").all();
  return Promise.all(blocks.map((block) => authorship(block)));
}

/** Waits until the paragraphs and headings `page`'s editor draws carry `expected`
 *  (`drawnAuthorship`) once `label` went in, and attaches what they carried. */
async function expectAuthorship(page: Page, expected: Authorship, label: string): Promise<void> {
  let drawn: Authorship = [];
  try {
    await expect
      .poll(async () => {
        drawn = await drawnAuthorship(page);
        return drawn;
      }, `who each character is by once ${label} went in`)
      .toEqual(expected);
  } finally {
    await test.info().attach(`authorship ${label}.json`, {
      body: JSON.stringify({ drawn, expected }, null, 2),
      contentType: "application/json",
    });
  }
}

/** Puts the caret in copy `index` of `place`, the way a click there does: the page's selection,
 *  then the selectionchange ProseMirror's DOMObserver reads (as `setEditorRange` in ./editor.ts
 *  does). Copy `index` holds the document's `index`-th text that holds the word the caret stands
 *  by. */
async function caretIn(page: Page, place: Place, index: number): Promise<void> {
  const { caret } = PLACES[place];
  const editor = documentEditor(page);
  await editor.focus();
  await editor.evaluate(
    (root, { caret, index }) => {
      const word = caret === "after Alpha" ? "Alpha" : "Bravo";
      const texts: Text[] = [];
      const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
      for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
        if (node.parentElement?.isContentEditable === true && node.textContent?.includes(word)) {
          texts.push(node as Text);
        }
      }
      const text = texts[index];
      if (text === undefined) throw new Error(`the editor holds no ${word} of copy ${index + 1}`);
      const range = document.createRange();
      if (caret === "outer item") {
        const outer = text.parentElement?.closest("li")?.parentElement?.closest("li");
        const paragraph = outer?.firstElementChild;
        if (paragraph?.tagName !== "P" || paragraph.textContent !== "") {
          throw new Error(`copy ${index + 1} holds no empty outer item before its Bravo`);
        }
        range.setStart(paragraph, 0);
      } else if (caret === "after Alpha") {
        range.setStart(text, text.data.indexOf(word) + word.length);
      } else {
        range.setStart(text, text.data.indexOf(word));
      }
      const selection = window.getSelection();
      selection?.removeAllRanges();
      selection?.addRange(range);
      document.dispatchEvent(new Event("selectionchange"));
    },
    { caret, index }
  );
}

/** Opens a spec of one copy of `place` for each of `shapes`, puts each shape into its copy with
 *  `put`, the last copy first so that no copy's edit moves a later copy's text, and waits until the
 *  server saves `expected` for the copies: each copy's Markdown as `read` reads it, by default as it
 *  is, or, in one of `BLOCK_PLACES`, as `blocksOf` reads it; in a heading, its first copy's
 *  Markdown lines must then be those of `HEADING_MARKDOWN`. Attaches the Markdown the server saved
 *  before and after. Answers a read of the Markdown the server saves. */
async function expectSaved(
  page: Page,
  place: Place,
  shapes: readonly string[],
  put: (words: string) => Promise<void>,
  expected: readonly (string | readonly string[])[],
  read: (copy: string) => string | readonly string[] = (BLOCK_PLACES as readonly Place[]).includes(
    place
  )
    ? blocksOf
    : (copy) => copy
): Promise<() => Promise<string>> {
  await createProject({ key: "CORE", name: "Core" });
  const { block } = PLACES[place];
  const spec = shapes.map((_, index) => `Case ${index + 1}.\n\n${block}\n`).join("\n");
  const issue = await createIssue({ project: "CORE", spec, title: "Words put in whole" });
  const saved = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
  const before = await saved();
  // Soft, so that a seed that reads otherwise still reports what each input saved.
  expect.soft(copies(before).map(read)).toEqual(shapes.map(() => read(block)));
  await openSpec(page, issue.key, `Case ${shapes.length}.`);
  for (let index = shapes.length - 1; index >= 0; index -= 1) {
    await caretIn(page, place, index);
    await put(shapes[index]);
  }
  let after = before;
  try {
    await expect
      .poll(async () => {
        after = await saved();
        return copies(after).map(read);
      })
      .toEqual(expected);
    const heading = HEADING_MARKDOWN[place];
    if (heading !== undefined) {
      expect(
        copies(after)[0]
          .split("\n")
          .filter((line) => line !== "")
      ).toEqual(heading);
    }
  } finally {
    await test.info().attach(`markdown ${place}.json`, {
      body: JSON.stringify({ after, before, shapes }, null, 2),
      contentType: "application/json",
    });
  }
  return saved;
}

/** Sets `words` as an input method's composition, whole, as the composition's first step. */
async function compose(cdp: CDPSession, words: string): Promise<void> {
  await cdp.send("Input.imeSetComposition", {
    selectionEnd: words.length,
    selectionStart: words.length,
    text: words,
  });
}

/** Puts `words` in as an input method's composition that ends with them: the composition's text
 *  set whole, then committed. */
function composed(cdp: CDPSession): (words: string) => Promise<void> {
  return async (words) => {
    await compose(cdp, words);
    await cdp.send("Input.insertText", { text: words });
  };
}

/** The prefixes an input method sets as its words grow, skipping a prefix that ends in a line
 *  break so that a break arrives with the next letter. The whole text is always the last step,
 *  even when it ends in one or more line breaks. */
function compositionSteps(words: string): string[] {
  const steps: string[] = [];
  for (let end = 1; end < words.length; end += 1) {
    const step = words.slice(0, end);
    if (!step.endsWith("\n")) steps.push(step);
  }
  steps.push(words);
  return steps;
}

/** Puts `words` in as a composition that grows through `compositionSteps`, then commits them. */
function composedInSteps(cdp: CDPSession): (words: string) => Promise<void> {
  return async (words) => {
    for (const step of compositionSteps(words)) await compose(cdp, step);
    await cdp.send("Input.insertText", { text: words });
  };
}

/** Opens a spec of `spec`, selects with `select`, puts `words` in with `put`, and waits until the
 *  server saves `expected`. Attaches the Markdown the server saved before and after. */
async function expectSavedOver(
  page: Page,
  spec: string,
  select: () => Promise<void>,
  words: string,
  expected: string,
  put: (words: string) => Promise<void> = (text) => page.keyboard.insertText(text)
): Promise<void> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec,
    title: "Words put in over a selection",
  });
  await openSpec(page, issue.key, "Bravo");
  const before = (await getArtifactText(issue.primary_artifact_id)).markdown;
  await select();
  await put(words);
  let markdown = "";
  try {
    await expect
      .poll(async () => {
        markdown = (await getArtifactText(issue.primary_artifact_id)).markdown;
        return markdown;
      })
      .toBe(expected);
  } finally {
    await test.info().attach("markdown over a selection.json", {
      body: JSON.stringify({ before, markdown }, null, 2),
      contentType: "application/json",
    });
  }
}

for (const place of SHAPE_PLACES) {
  const { name } = PLACES[place];

  // SLOW(>=2s): Opens a real spec, puts nine shapes in, and reads the Markdown the server saves.
  // @webkit @firefox: the edit the engine makes for a text inserted in one piece, which ProseMirror
  // reads back as one text input the editor's input rules see whole, and which turns a line break
  // into a space in Firefox and drops a leading one in WebKit unless the editor puts the text in.
  test(`words put in as one inserted text ${name} keep every character @firefox @webkit`, async ({
    page,
  }) => {
    await expectSaved(
      page,
      place,
      SHAPES,
      (words) => page.keyboard.insertText(words),
      WHOLE[place]
    );
  });

  // SLOW(>=2s): Opens a real spec, puts nine shapes in, and reads the Markdown the server saves.
  test(`words an input method composes ${name} keep every character`, async ({ page }) => {
    const cdp = await page.context().newCDPSession(page);
    await expectSaved(page, place, SHAPES, composed(cdp), WHOLE[place]);
  });

  // An input method updates its composition at each key, and the result is that of the
  // composition set once.
  // SLOW(>=2s): Opens a real spec, composes nine shapes, and reads the Markdown the server saves.
  test(`words an input method composes one character more at each step ${name} keep every character`, async ({
    page,
  }) => {
    const cdp = await page.context().newCDPSession(page);
    await expectSaved(page, place, SHAPES, composedInSteps(cdp), WHOLE[place]);
  });

  // This row and the next hold what keys typed one by one and a paste of plain text save, which
  // neither the patch of `@milkdown/prose` nor whole-text-input.ts changes, so a change that
  // alters either fails them.
  // SLOW(>=2s): Opens a real spec, puts nine shapes in, and reads the Markdown the server saves.
  test(`words typed key by key ${name} run the input rules at each key`, async ({ page }) => {
    await expectSaved(page, place, SHAPES, (words) => page.keyboard.type(words), KEYS[place]);
  });

  // SLOW(>=2s): Opens a real spec, puts nine shapes in, and reads the Markdown the server saves.
  test(`words pasted as plain text ${name} are read as Markdown`, async ({ page }) => {
    await expectSaved(
      page,
      place,
      SHAPES,
      (text) => paste(page, { html: "", text }),
      PASTED[place]
    );
  });
}

// A build that put a hard break for every line break, in every kind of block, fails these rows. In
// a heading the line break does what Enter does, so the rows of a heading also read who each
// character the editor draws is by (`BLOCK_AUTHORSHIP`), and a build that leaves a character of
// the words without the typist's authorship mark fails them.
for (const place of BLOCK_PLACES) {
  const { name } = PLACES[place];
  const authored = BLOCK_AUTHORSHIP[place];

  // SLOW(>=2s): Opens a real spec, puts the text in, and reads the Markdown the server saves.
  // @webkit @firefox: the edit the engine makes for a text inserted in one piece that holds a line
  // break, as the rows above, in a block where Markdown gives a line break another form.
  test(`words with a line break put in as one inserted text ${name} keep every word @firefox @webkit`, async ({
    page,
  }) => {
    await expectSaved(page, place, ["Zed\nMore"], (words) => page.keyboard.insertText(words), [
      BLOCKS[place],
    ]);
    if (authored !== undefined) await expectAuthorship(page, authored, "the words");
  });

  // SLOW(>=2s): Opens a real spec, composes the text, and reads the Markdown the server saves.
  test(`words with a line break an input method composes ${name} keep every word`, async ({
    page,
  }) => {
    const cdp = await page.context().newCDPSession(page);
    await expectSaved(page, place, ["Zed\nMore"], composed(cdp), [BLOCKS[place]]);
    if (authored !== undefined) await expectAuthorship(page, authored, "the words");
  });

  // SLOW(>=2s): Opens a real spec, composes the text, and reads the Markdown the server saves.
  test(`words with a line break an input method composes one character more at each step ${name} keep every word`, async ({
    page,
  }) => {
    const cdp = await page.context().newCDPSession(page);
    await expectSaved(page, place, ["Zed\nMore"], composedInSteps(cdp), [BLOCKS[place]]);
    if (authored !== undefined) await expectAuthorship(page, authored, "the words");
  });
}

// No input rule runs on a text that holds a line break, since none matches the whole of it: a
// build that ran the rules on each line would make `Zed` bold here.
// SLOW(>=2s): Opens a real spec, puts the text in, and reads the Markdown the server saves.
// @webkit @firefox: the edit the engine makes for a text inserted in one piece, as the rows above.
test("**Zed** and a line break put in as one inserted text keep the delimiters as typed text @firefox @webkit", async ({
  page,
}) => {
  await expectSaved(
    page,
    "paragraph",
    ["**Zed**\nMore"],
    (words) => page.keyboard.insertText(words),
    ["Alpha \\*\\*Zed\\*\\*\\\nMoreBravo"]
  );
});

// A rule applies to inserted text only where its match covers all of that text; the match may
// start in text already in the document. These shapes keep their delimiters: a rule matches only
// the end of `x **Zed**`, or none matches `**Zed**More`. The rows read words as GFM reads saved
// Markdown, keeping literal delimiters however the writer escapes them.
for (const shape of ["x **Zed**", "**Zed**More"]) {
  const expected = [`Alpha ${shape}Bravo`];

  // SLOW(>=2s): Opens a real spec, puts the text in, and reads the Markdown the server saves.
  // @webkit @firefox: the edit the engine makes for a text inserted in one piece, as the rows above.
  test(`${shape} put in as one inserted text keeps its delimiters as typed text @firefox @webkit`, async ({
    page,
  }) => {
    await expectSaved(
      page,
      "paragraph",
      [shape],
      (words) => page.keyboard.insertText(words),
      expected,
      markedWords
    );
  });

  // SLOW(>=2s): Opens a real spec, composes the text, and reads the Markdown the server saves.
  test(`${shape} an input method composes keeps its delimiters as typed text`, async ({ page }) => {
    const cdp = await page.context().newCDPSession(page);
    await expectSaved(page, "paragraph", [shape], composed(cdp), expected, markedWords);
  });

  // SLOW(>=2s): Opens a real spec, composes the text, and reads the Markdown the server saves.
  test(`${shape} an input method composes one character more at each step keeps its delimiters as typed text`, async ({
    page,
  }) => {
    const cdp = await page.context().newCDPSession(page);
    await expectSaved(page, "paragraph", [shape], composedInSteps(cdp), expected, markedWords);
  });
}

// SLOW(>=2s): Opens a real spec, puts the text in, and reads the Markdown the server saves.
// @webkit @firefox: the edit the engine makes for a text inserted in one piece, as the rows above.
test("d** put in as one inserted text after x **Ze makes Zed bold @firefox @webkit", async ({
  page,
}) => {
  await expectSaved(
    page,
    "opened",
    ["d**"],
    (words) => page.keyboard.insertText(words),
    ["Alpha x <strong>Zed</strong>Bravo"],
    markedWords
  );
});

// An input method updates its composition as its words grow, and Chromium edits the page at each
// update. A build whose repair holds only for a composition set whole in one step doubles words
// and splits the paragraph here.
// SLOW(>=2s): Opens a real spec, composes the text, and reads the Markdown the server saves.
test("words with a line break an input method composes in growing steps inside a paragraph keep every character", async ({
  page,
}) => {
  const cdp = await page.context().newCDPSession(page);
  const lineBreak = SHAPES.indexOf("Zed\nMore");
  await expectSaved(page, "paragraph", ["Zed\nMore"], composedInSteps(cdp), [
    WHOLE.paragraph[lineBreak],
  ]);
});

// A selection that runs from one paragraph into the next, or over the whole document, ends in
// another text block than it starts in. The text put in over it keeps its line break as a hard
// break in the one paragraph the text lands in, as at a caret: left to the browser, Chromium and
// WebKit split the paragraph at the line break, and Firefox makes it a space over the whole
// document.
// SLOW(>=2s): Opens a real spec, puts the text in, and reads the Markdown the server saves.
// @webkit @firefox: the edit the engine makes for a text inserted in one piece over a selection
// that runs across text blocks.
test("words with a line break put in as one inserted text over a selection across two paragraphs keep the line break @firefox @webkit", async ({
  page,
}) => {
  await expectSavedOver(
    page,
    "Alpha\n\nBravo\n",
    () => selectTextIn(page, documentEditor(page), "phaBra"),
    "Zed\nMore",
    "AlZed\\\nMorevo\n"
  );
});

// SLOW(>=2s): Opens a real spec, puts the text in, and reads the Markdown the server saves.
// @webkit @firefox: the edit the engine makes for a text inserted in one piece over a selection
// that runs across text blocks.
test("words with a line break put in as one inserted text over the whole document keep the line break @firefox @webkit", async ({
  page,
}) => {
  await expectSavedOver(
    page,
    "Alpha\n\nBravo\n",
    async () => {
      await placeCaret(page, "after", "Alpha");
      await page.keyboard.press("ControlOrMeta+a");
    },
    "Zed\nMore",
    "Zed\\\nMore\n"
  );
});

/** The two selections across text blocks of the rows above, each with what the server saves once
 *  `Zed\nMore` goes in over it. */
const SELECTIONS = [
  {
    name: "over a selection across two paragraphs",
    saved: "AlZed\\\nMorevo\n",
    select: (page: Page) => selectTextIn(page, documentEditor(page), "phaBra"),
  },
  {
    name: "over the whole document",
    saved: "Zed\\\nMore\n",
    select: async (page: Page) => {
      await placeCaret(page, "after", "Alpha");
      await page.keyboard.press("ControlOrMeta+a");
    },
  },
] as const;

// A composition that starts with the selection in place replaces it, as one inserted text does,
// set once or one character more at each step. A build whose composition repair leaves such a
// selection to the browser fails these rows.
for (const { name, saved, select } of SELECTIONS) {
  for (const [how, put] of [
    ["", composed],
    [" one character more at each step", composedInSteps],
  ] as const) {
    // SLOW(>=2s): Opens a real spec, composes the text, and reads the Markdown the server saves.
    test(`words with a line break an input method composes${how} ${name} keep the line break`, async ({
      page,
    }) => {
      const cdp = await page.context().newCDPSession(page);
      await expectSavedOver(
        page,
        "Alpha\n\nBravo\n",
        () => select(page),
        "Zed\nMore",
        saved,
        put(cdp)
      );
    });
  }
}

/** Puts `words` in with `put` at the end of `Alpha`, in a spec of the paragraphs `Alpha` and
 *  `Other`, types `Zed` and Enter there in another such spec, and expects each editor to draw the
 *  paragraphs `AlphaZed`, an empty one and `Other`, with `Zed` the typist's and the rest no one's,
 *  and the server to save the same Markdown for both, with no backslash after `AlphaZed`. Attaches
 *  the Markdown the server saved before and after each input. */
async function expectWhatEnterGives(
  page: Page,
  words: string,
  put: (words: string) => Promise<void>
): Promise<void> {
  await createProject({ key: "CORE", name: "Core" });
  const drawn = ["paragraph 0: AlphaZed", "paragraph 0: ", "paragraph 0: Other"];
  const authored: Authorship = [[unmarked("Alpha"), typed("Zed")], [], [unmarked("Other")]];
  const before: Record<string, string> = {};
  const saved = async (title: string, act: () => Promise<void>) => {
    const issue = await createIssue({ project: "CORE", spec: "Alpha\n\nOther\n", title });
    before[title] = (await getArtifactText(issue.primary_artifact_id)).markdown;
    await openSpec(page, issue.key, "Other");
    await placeCaret(page, "after", "Alpha");
    await act();
    await expect.poll(() => drawnParagraphs(documentEditor(page))).toEqual(drawn);
    await expectAuthorship(page, authored, title);
    return settledValue(
      `the Markdown saved for ${title}`,
      async () => (await getArtifactText(issue.primary_artifact_id)).markdown
    );
  };
  const enter = await saved("Zed and Enter", async () => {
    await page.keyboard.type("Zed");
    await page.keyboard.press("Enter");
  });
  const whole = await saved("Words put in whole", () => put(words));
  await test.info().attach("markdown paragraph end.json", {
    body: JSON.stringify({ before, enter, whole }, null, 2),
    contentType: "application/json",
  });
  expect(whole).toBe(enter);
  expect(whole).not.toContain("AlphaZed\\");
}

// A line break with nothing of its paragraph after it does what Enter does there, since CommonMark
// reads a hard break at the end of a paragraph as no break. A build that puts a hard break there
// saves `AlphaZed\` and fails these rows.
// SLOW(>=2s): Opens two real specs, puts the text in and types the keys, and reads what the server
// saves for each.
// @webkit @firefox: the edit the engine makes for a text inserted in one piece that ends in a line
// break, which Chromium splits the paragraph for unless the editor puts the text in.
test("words that end in a line break put in as one inserted text at the end of a paragraph give what Zed and Enter give @firefox @webkit", async ({
  page,
}) => {
  await expectWhatEnterGives(page, "Zed\n", (words) => page.keyboard.insertText(words));
});

for (const [how, put] of [
  ["", composed],
  [" one character more at each step", composedInSteps],
] as const) {
  // SLOW(>=2s): Opens two real specs, composes the text and types the keys, and reads what the
  // server saves for each.
  test(`words that end in a line break an input method composes${how} at the end of a paragraph give what Zed and Enter give`, async ({
    page,
  }) => {
    const cdp = await page.context().newCDPSession(page);
    await expectWhatEnterGives(page, "Zed\n", put(cdp));
  });
}

/** Puts `**Zed**` and a line break in with `put` at the end of `Alpha`, in a spec of the paragraphs
 *  `Alpha` and `Other`, and expects the editor to draw `Alpha**Zed**`, its delimiters typed text,
 *  then the empty paragraph Enter makes there (as in `expectWhatEnterGives`) and `Other`, with each
 *  character of `**Zed**` the typist's and the rest no one's, and the server to save the paragraphs
 *  `Alpha**Zed**` and `Other` with no hard break. Attaches the Markdown the server saved before and
 *  after. */
async function expectDelimitersBeforeEnter(
  page: Page,
  put: (words: string) => Promise<void>
): Promise<void> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "Alpha\n\nOther\n",
    title: "Delimiters before a line break",
  });
  const saved = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
  const seed = ["paragraph 0: Alpha", "paragraph 0: Other"];
  const drawn = ["paragraph 0: Alpha**Zed**", "paragraph 0: ", "paragraph 0: Other"];
  const authored: Authorship = [[unmarked("Alpha"), typed("**Zed**")], [], [unmarked("Other")]];
  const blocks = ["paragraph 0: Alpha**Zed**", "paragraph 0: Other"];
  const before = await saved();
  let after = before;
  try {
    expect(blocksOf(before), "the Markdown the server saves for the seed").toEqual(seed);
    await openSpec(page, issue.key, "Other");
    await placeCaret(page, "after", "Alpha");
    await put("**Zed**\n");
    await expect.poll(() => drawnParagraphs(documentEditor(page))).toEqual(drawn);
    await expectAuthorship(page, authored, "the words");
    await expect
      .poll(async () => {
        after = await saved();
        return { blocks: blocksOf(after), hardBreaks: hardBreaksIn(after) };
      })
      .toEqual({ blocks, hardBreaks: 0 });
  } finally {
    await test.info().attach("markdown delimiters before a line break.json", {
      body: JSON.stringify({ after, before }, null, 2),
      contentType: "application/json",
    });
  }
}

// The line break at the end of `**Zed**` does what Enter does there, and still no input rule runs
// on the text that holds it: `Alpha**Zed**` keeps its delimiters as typed text, each the typist's,
// before the empty paragraph Enter makes. A build that runs the typed keys' input rules where a
// line break does what Enter does makes `Zed` bold here, and one that leaves a character of the
// words without the typist's authorship mark fails these rows too.
// SLOW(>=2s): Opens a real spec, puts the text in, and reads what the page draws and the server
// saves.
// @webkit @firefox: the edit the engine makes for a text inserted in one piece that ends in a line
// break, which Chromium splits the paragraph for unless the editor puts the text in.
test("**Zed** and a line break put in as one inserted text at the end of a paragraph keep the delimiters as typed text before the block Enter makes @firefox @webkit", async ({
  page,
}) => {
  await expectDelimitersBeforeEnter(page, (words) => page.keyboard.insertText(words));
});

for (const [how, put] of [
  ["", composed],
  [" one character more at each step", composedInSteps],
] as const) {
  // SLOW(>=2s): Opens a real spec, composes the text, and reads what the page draws and the server
  // saves.
  test(`**Zed** and a line break an input method composes${how} at the end of a paragraph keep the delimiters as typed text before the block Enter makes`, async ({
    page,
  }) => {
    const cdp = await page.context().newCDPSession(page);
    await expectDelimitersBeforeEnter(page, put(cdp));
  });
}

/** Puts `words` in with `put` in a spec of `spec`, where `caret` puts the caret, by default at the
 *  end of `Alpha`, presses `keys` there in another such spec, and expects both editors to draw the
 *  same paragraphs, each character in them by the same person, and the server to save the same
 *  Markdown for both. The keys leave the typist's authorship mark on each character they type and
 *  on no other. Attaches the Markdown the server saved before and after each input. */
async function expectWhatTheKeysGive(
  page: Page,
  spec: string,
  words: string,
  put: (words: string) => Promise<void>,
  keys: readonly string[],
  caret: () => Promise<void> = () => placeCaret(page, "after", "Alpha")
): Promise<void> {
  await createProject({ key: "CORE", name: "Core" });
  const before: Record<string, string> = {};
  const open = async (title: string) => {
    const issue = await createIssue({ project: "CORE", spec, title });
    before[title] = (await getArtifactText(issue.primary_artifact_id)).markdown;
    await openSpec(page, issue.key, "Other");
    await caret();
    return async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
  };
  const keysSaved = await open("The keys");
  for (const key of keys) {
    if (key === "Enter") await page.keyboard.press(key);
    else await page.keyboard.type(key);
  }
  const drawn = await settledValue("the paragraphs the keys leave", () =>
    drawnParagraphs(documentEditor(page))
  );
  const keysAuthorship = await settledValue("who each character the keys leave is by", () =>
    drawnAuthorship(page)
  );
  const enter = await settledValue("the Markdown saved for the keys", keysSaved);
  const wholeSaved = await open("Words put in whole");
  await put(words);
  let whole = "";
  let wholeAuthorship: Authorship = [];
  try {
    await expect.poll(() => drawnParagraphs(documentEditor(page))).toEqual(drawn);
    await expect
      .poll(async () => {
        wholeAuthorship = await drawnAuthorship(page);
        return wholeAuthorship;
      }, "who each character the words leave is by, as the keys leave it")
      .toEqual(keysAuthorship);
    whole = await settledValue("the Markdown saved for the words put in whole", wholeSaved);
  } finally {
    if (!whole) whole = await wholeSaved();
    await test.info().attach("markdown keys and words.json", {
      body: JSON.stringify(
        { before, drawn, enter, keysAuthorship, whole, wholeAuthorship },
        null,
        2
      ),
      contentType: "application/json",
    });
  }
  expect(whole).toBe(enter);
  expect(
    keysAuthorship.flat().filter(([, by]) => by !== null),
    "the authorship marks the keys leave: the typist's on the characters typed, and no other"
  ).toEqual([typed(keys.filter((key) => key !== "Enter").join(""))]);
}

/** Blocks whose empty last line Enter ends: the list of a list item, or a quote. */
const BLOCK_ENDS = [
  { name: "at the end of a list item", spec: "- Alpha\n\nOther\n" },
  { name: "at the end of a quote", spec: "> Alpha\n\nOther\n" },
] as const;

// Each line break with nothing of its paragraph after it does what Enter does there, the second one
// too: on the empty line the first one leaves in a list item or a quote, Enter ends the list or the
// quote. A build that splits the block for every such line break leaves an empty item or an empty
// paragraph of the quote there, and in a list item one that holds a space. Each character the
// words leave is the typist's, as the keys leave it (`expectWhatTheKeysGive`).
for (const { name, spec } of BLOCK_ENDS) {
  // SLOW(>=2s): Opens two real specs, puts the text in and types the keys, and reads what the
  // server saves for each.
  // @webkit @firefox: the edit the engine makes for a text inserted in one piece that ends in line
  // breaks, which Chromium splits the block for unless the editor puts the text in.
  test(`words that end in two line breaks put in as one inserted text ${name} give what Zed, Enter and Enter give @firefox @webkit`, async ({
    page,
  }) => {
    await expectWhatTheKeysGive(page, spec, "Zed\n\n", (words) => page.keyboard.insertText(words), [
      "Zed",
      "Enter",
      "Enter",
    ]);
  });

  // SLOW(>=2s): Opens two real specs, composes the text and types the keys, and reads what the
  // server saves for each.
  test(`words that end in two line breaks an input method composes ${name} give what Zed, Enter and Enter give`, async ({
    page,
  }) => {
    const cdp = await page.context().newCDPSession(page);
    await expectWhatTheKeysGive(page, spec, "Zed\n\n", composed(cdp), ["Zed", "Enter", "Enter"]);
  });

  // SLOW(>=2s): Opens two real specs, composes the text and types the keys, and reads what the
  // server saves for each.
  test(`words that end in two line breaks an input method composes one character more at each step ${name} give what Zed, Enter and Enter give`, async ({
    page,
  }) => {
    const cdp = await page.context().newCDPSession(page);
    await expectWhatTheKeysGive(page, spec, "Zed\n\n", composedInSteps(cdp), [
      "Zed",
      "Enter",
      "Enter",
    ]);
  });
}

// A line break with nothing of its paragraph after it does what Enter does in the empty outer item
// of `- - Bravo` too, though the inner item follows it there, and `Zed` is the typist's, as the
// keys leave it. A build that puts a hard break there, or one that leaves a character of the words
// without the typist's authorship mark, fails these rows.
// SLOW(>=2s): Opens two real specs, puts the text in and types the keys, and reads what the server
// saves for each.
// @webkit @firefox: the edit the engine makes for a text inserted in one piece that ends in a line
// break, which Chromium splits the block for unless the editor puts the text in.
test(`words that end in a line break put in as one inserted text ${PLACES.outer.name} give what Zed and Enter give @firefox @webkit`, async ({
  page,
}) => {
  await expectWhatTheKeysGive(
    page,
    "- - Bravo\n\nOther\n",
    "Zed\n",
    (words) => page.keyboard.insertText(words),
    ["Zed", "Enter"],
    () => caretIn(page, "outer", 0)
  );
});

for (const [how, put] of [
  ["", composed],
  [" one character more at each step", composedInSteps],
] as const) {
  // SLOW(>=2s): Opens two real specs, composes the text and types the keys, and reads what the
  // server saves for each.
  test(`words that end in a line break an input method composes${how} ${PLACES.outer.name} give what Zed and Enter give`, async ({
    page,
  }) => {
    const cdp = await page.context().newCDPSession(page);
    await expectWhatTheKeysGive(
      page,
      "- - Bravo\n\nOther\n",
      "Zed\n",
      put(cdp),
      ["Zed", "Enter"],
      () => caretIn(page, "outer", 0)
    );
  });
}

/** The two timings of shared Undo: all composition writes inside one capture window, or a pause
 *  past the 500 ms window before every step and its commit or cancel. */
const COMPOSITION_PACES = [
  { name: "with no pause", paused: false },
  { name: "at a person's pace", paused: true },
] as const;

type CompositionPace = (typeof COMPOSITION_PACES)[number];

/** Installs before the page loads because lib0 binds `Date.now` at module load. Both editors of a
 *  two-editor row share this context's clock. A paced run crosses Yjs's capture window before each
 *  step; a no-pause run fixes Date before any typing through the Undo, so even a server read
 *  cannot separate `Kilo` from the composition. Timers and animation frames keep running in both
 *  runs: neither the repair, saving nor the collab socket waits on a stopped clock. */
async function prepareCompositionPace(page: Page, pace: CompositionPace): Promise<void> {
  await page.clock.install();
  if (!pace.paused) await page.clock.setFixedTime(Date.now());
}

/** Spends a pause longer than Yjs's 500 ms capture window only in a paced Undo or cancel row. */
async function compositionPause(page: Page, pace: CompositionPace): Promise<void> {
  if (pace.paused) await page.clock.fastForward(600);
}

/** Sets each of `steps`, with the row's pause before the first step and between later steps. */
async function composeStepsAtPace(
  page: Page,
  cdp: CDPSession,
  steps: readonly string[],
  pace: CompositionPace
): Promise<void> {
  for (const step of steps) {
    await compositionPause(page, pace);
    await compose(cdp, step);
  }
}

/** Sets a composition's steps at the row's pace, then pauses at that pace before its commit. */
function composedAtPace(
  page: Page,
  cdp: CDPSession,
  steps: (words: string) => readonly string[],
  pace: CompositionPace
): (words: string) => Promise<void> {
  return async (words) => {
    await composeStepsAtPace(page, cdp, steps(words), pace);
    await compositionPause(page, pace);
    await cdp.send("Input.insertText", { text: words });
  };
}

// One undo takes back the composition alone at both paces: a repair must not leave the browser's
// reads as undo steps, and a composition must not take back `Kilo` typed just before it, even
// inside the same capture window. The composition with no line break checks that boundary without
// the line-break repair.
for (const pace of COMPOSITION_PACES) {
  for (const [how, steps] of [
    ["", (words: string) => [words]],
    [" and grows one character more at each step", compositionSteps],
  ] as const) {
    // SLOW(>=2s): Opens a real spec, composes the text, undoes it, and reads the saved Markdown.
    test(`one undo after a composition that holds a line break${how} gives back the document from before it ${pace.name}`, async ({
      page,
    }) => {
      await prepareCompositionPace(page, pace);
      const cdp = await page.context().newCDPSession(page);
      const lineBreak = SHAPES.indexOf("Zed\nMore");
      const saved = await expectSaved(
        page,
        "paragraph",
        ["Zed\nMore"],
        composedAtPace(page, cdp, steps, pace),
        [WHOLE.paragraph[lineBreak]]
      );
      await page.keyboard.press("ControlOrMeta+z");
      await expect.poll(async () => copies(await saved())).toEqual([PLACES.paragraph.block]);
    });

    for (const { name, words } of [
      { name: "that holds a line break", words: "Zed\nMore" },
      { name: "that holds no line break", words: "Zed" },
    ] as const) {
      // SLOW(>=2s): Opens a real spec, types Kilo, composes, undoes once, and reads saved Markdown.
      test(`one undo after a composition ${name}${how} keeps Kilo typed before it ${pace.name}`, async ({
        page,
      }) => {
        await prepareCompositionPace(page, pace);
        const cdp = await page.context().newCDPSession(page);
        const put = composedAtPace(page, cdp, steps, pace);
        const saved = await expectSaved(
          page,
          "paragraph",
          [words],
          async (text) => {
            await placeCaret(page, "after", "Bravo");
            await page.keyboard.type("Kilo");
            await expect(documentEditor(page)).toContainText("Alpha BravoKilo");
            await placeCaret(page, "before", "Bravo");
            await put(text);
          },
          [`${WHOLE.paragraph[SHAPES.indexOf(words)]}Kilo`]
        );
        await page.keyboard.press("ControlOrMeta+z");
        await expect.poll(async () => copies(await saved())).toEqual(["Alpha BravoKilo"]);
      });
    }
  }
}

/** The steps of the composition the cancel rows set before they end it with no text: `Zed`, then
 *  `Zed`, a line break and `M`. The rows that commit the same composition after `Kilo` set them
 *  too, then commit `Zed\nMore`. */
const CANCELLED_STEPS = ["Zed", "Zed\nM"] as const;

/** Each compositionstart, compositionupdate and compositionend a page dispatched, in order, as its
 *  type and its data: the composed text for an update, and for an end the text it committed. */
type CompositionLog = [type: string, data: string][];

/** Records each compositionstart, compositionupdate and compositionend `page`'s document
 *  dispatches from now on, and answers a read of them in order, so a row sees a CDP call or a key
 *  start, change or end a composition rather than assume it did. The record goes with the document,
 *  so it starts after the page opens its spec. */
async function compositionEvents(page: Page): Promise<() => Promise<CompositionLog>> {
  const events = await page.evaluateHandle(() => {
    const seen: [string, string][] = [];
    const record = (event: CompositionEvent) => {
      seen.push([event.type, event.data]);
    };
    document.addEventListener("compositionstart", record, true);
    document.addEventListener("compositionupdate", record, true);
    document.addEventListener("compositionend", record, true);
    return seen;
  });
  return () => events.jsonValue();
}

/** Ends the input method's composition in `page` with no text, as a person who cancels it does:
 *  through `cdp`, the session that composed it, the composition set to no text and then committed
 *  empty, and then the real Escape key. `events` (`compositionEvents`) must show the composition
 *  live before the cancel, and then the one compositionend with no text a cancel ends in, so keys
 *  and CDP calls that end no composition fail here rather than pass as a cancel. */
async function cancelComposition(
  page: Page,
  cdp: CDPSession,
  events: () => Promise<CompositionLog>
): Promise<void> {
  // Its starts and ends: an update changes the composed text, not whether a composition is live.
  const bounds = async () => (await events()).filter(([type]) => type !== "compositionupdate");
  const before = await bounds();
  expect(before.at(-1)?.[0], "a composition is live before the cancel").toBe("compositionstart");
  await compose(cdp, "");
  await cdp.send("Input.insertText", { text: "" });
  await page.keyboard.press("Escape");
  await expect
    .poll(async () => (await bounds()).slice(before.length), "the composition ends with no text")
    .toEqual([["compositionend", ""]]);
}

// A composition that ends with no text, as one a person cancels, leaves none of its own words and
// changes nothing else, though Chromium edited the page at each of its steps and the editor read
// those edits into the document; nor does it leave an undo step, so one undo then takes back
// `Kilo`, typed before it. A build without the editor's route for that Escape, or whose repair
// drops a cancelled composition's recording, leaves `Alpha Zed` and a paragraph `MBravo` here, and
// one whose cancel records an undo step of its own brings back `Zed` or `M` on the undo, or keeps
// `Kilo`.
/** Cancels the grown composition at `pace`, then undoes once: only the earlier `Kilo` goes. */
async function expectCancelledComposition(page: Page, pace: CompositionPace): Promise<void> {
  await prepareCompositionPace(page, pace);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "Alpha Bravo\n",
    title: "A composition cancelled",
  });
  const saved = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
  const seed = ["paragraph 0: Alpha Bravo"];
  // `Kilo`, typed key by key at the paragraph's end before the composition: the undo step the one
  // undo after the cancel takes back.
  const withKilo = ["paragraph 0: Alpha BravoKilo"];
  const before = await saved();
  let kept = before;
  const uncommitted = { drawn: "", saved: before };
  let after = before;
  let drawn: string[] = [];
  const undone = { drawn: [] as string[], markdown: "" };
  let events: () => Promise<CompositionLog> = async () => [];
  try {
    expect(blocksOf(before), "the Markdown the server saves for the seed").toEqual(seed);
    await openSpec(page, issue.key, "Bravo");
    await expect.poll(() => drawnParagraphs(documentEditor(page))).toEqual(seed);
    await placeCaret(page, "after", "Bravo");
    await page.keyboard.type("Kilo");
    await expect
      .poll(async () => {
        kept = await saved();
        return blocksOf(kept);
      }, "the server saves Kilo")
      .toEqual(withKilo);
    events = await compositionEvents(page);
    const cdp = await page.context().newCDPSession(page);
    await placeCaret(page, "before", "Bravo");
    await composeStepsAtPace(page, cdp, CANCELLED_STEPS, pace);
    // The editor reads the composed words into the document and the server saves them, so the
    // cancel has words of its own to take back.
    await expect
      .poll(async () => {
        uncommitted.drawn = await editableText(page);
        return uncommitted.drawn;
      }, "the editor draws the composed words")
      .toMatch(/Zed[\s\S]*M/);
    await expect
      .poll(async () => {
        uncommitted.saved = await saved();
        return uncommitted.saved;
      }, "the server saves the composed words")
      .toMatch(/Zed[\s\S]*M/);
    await compositionPause(page, pace);
    await cancelComposition(page, cdp, events);
    await expect
      .poll(async () => {
        after = await saved();
        return after;
      }, "the Markdown the server saves once the composition is cancelled")
      .toBe(kept);
    await expect
      .poll(async () => {
        drawn = await drawnParagraphs(documentEditor(page));
        return drawn;
      }, "what the editor draws once the composition is cancelled")
      .toEqual(withKilo);
    expect(await saved(), "the Markdown the server saves once the editor draws it").toBe(kept);
    // One undo takes back `Kilo`, the last undo step, as the cancel left none of its own.
    await page.keyboard.press("ControlOrMeta+z");
    await expect
      .poll(async () => {
        undone.markdown = await saved();
        return undone.markdown;
      }, "the Markdown the server saves after one undo")
      .toBe(before);
    await expect
      .poll(async () => {
        undone.drawn = await drawnParagraphs(documentEditor(page));
        return undone.drawn;
      }, "what the editor draws after one undo")
      .toEqual(seed);
  } finally {
    await test.info().attach("markdown a composition cancelled.json", {
      body: JSON.stringify(
        {
          after,
          before,
          composition: { events: await events().catch(String), steps: CANCELLED_STEPS },
          drawn,
          kept,
          uncommitted,
          undone,
        },
        null,
        2
      ),
      contentType: "application/json",
    });
  }
}

for (const pace of COMPOSITION_PACES) {
  // SLOW(>=2s): Opens a spec, types Kilo, composes and cancels, undoes once, and reads saved text.
  test(`words with a line break an input method composes inside a paragraph and then cancels leave the paragraph as it was, and one undo takes back the word typed before them ${pace.name}`, async ({
    page,
  }) => {
    await expectCancelledComposition(page, pace);
  });
}

/** Where the caret stands in `page`'s document editor: the editor's text before the page's
 *  selection, whether the selection is a caret, and whether the editor holds the focus. */
function caretPlace(page: Page): Promise<{ before: string; caret: boolean; focused: boolean }> {
  return documentEditor(page).evaluate((root) => {
    const selection = window.getSelection();
    const before = document.createRange();
    before.setStart(root, 0);
    if (selection?.focusNode) before.setEnd(selection.focusNode, selection.focusOffset);
    return {
      before: selection?.focusNode ? before.toString() : "",
      caret: selection?.isCollapsed === true,
      focused: root.contains(document.activeElement),
    };
  });
}

// An Escape with no composition in progress is left as `main` leaves it: ProseMirror takes the key
// in the editor (prosemirror-view's `captureKeyDown`), so the page's keys pass over it
// (`shell/keymap.ts`), and the document, the focus and the caret stay as they were. A build whose
// route for the Escape that ends a cancelled composition also acts on an ordinary Escape fails
// here.
// SLOW(>=2s): Opens a real spec, presses Escape, and reads what the server saves and the page
// draws.
// @webkit @firefox: the keydown the engine dispatches for Escape in the editor with no composition
// in progress, which the editor's route for a cancelled composition leaves alone.
test("Escape with no composition in progress leaves the paragraph, the focus and the caret as they were @firefox @webkit", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "Alpha Bravo\n",
    title: "Escape with no composition",
  });
  const saved = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
  const seed = ["paragraph 0: Alpha Bravo"];
  // The caret `placeCaret` puts before `Bravo`, in the focused editor.
  const placed = { before: "Alpha ", caret: true, focused: true };
  const before = await saved();
  expect(blocksOf(before), "the Markdown the server saves for the seed").toEqual(seed);
  await openSpec(page, issue.key, "Bravo");
  await placeCaret(page, "before", "Bravo");
  expect(await caretPlace(page), "where the caret stands before Escape").toEqual(placed);
  await page.keyboard.press("Escape");
  const after = {
    caret: await settledValue("where the caret stands after Escape", () => caretPlace(page)),
    drawn: await settledValue("what the editor draws after Escape", () =>
      drawnParagraphs(documentEditor(page))
    ),
    markdown: await settledValue("the Markdown the server saves after Escape", saved),
  };
  await test.info().attach("markdown escape with no composition.json", {
    body: JSON.stringify({ after, before }, null, 2),
    contentType: "application/json",
  });
  expect(after).toEqual({ caret: placed, drawn: seed, markdown: before });
});

// In a code block, which holds a line break as text, Chromium still holds the composition of
// `Zed\nMore` as it composes: one more step fires one composition update, and its last letters
// reach the page. An Escape before the commit is then the input method's, as at `main`:
// ProseMirror passes over a key during a composition (prosemirror-view's `inOrNearComposition`),
// and so do the page's keys (`inputMethodKey`, `shell/keymap.ts`), so the key leaves the
// composition, the document, the focus and the caret as they were. A build whose Escape route
// omits the guard for a composition the browser dropped, and so cancels this one, fails here.
// SLOW(>=2s): Opens a real spec, composes in a code block, presses Escape, and reads what the
// server saves and the page draws before and after the key.
test("Escape during a composition of words with a line break that Chromium still holds in a code block leaves the composition, the document, the focus and the caret as they were", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "```\nAlpha\n```\n",
    title: "Escape during a composition in a code block",
  });
  const saved = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
  const seed = ["code: Alpha"];
  const before = await saved();
  const readings: Record<"after" | "before", unknown> = { after: null, before: null };
  let events: () => Promise<CompositionLog> = async () => [];
  // What the page and the server hold: the composition's events, the blocks the page draws, its
  // caret, and the Markdown the server saves.
  const read = async () => ({
    caret: await caretPlace(page),
    drawn: await drawnBlocks(page),
    events: await events(),
    markdown: await saved(),
  });
  try {
    expect(blocksOf(before), "the Markdown the server saves for the seed").toEqual(seed);
    await openSpec(page, issue.key, "Alpha");
    await expect.poll(() => drawnBlocks(page)).toEqual(seed);
    events = await compositionEvents(page);
    const cdp = await page.context().newCDPSession(page);
    await placeCaret(page, "after", "Alpha");
    for (const step of ["Zed", "Zed\nMore"]) await compose(cdp, step);
    // Chromium still holds the composition: one more step fires one composition update, and its
    // last letters reach the code block the page draws. How the page draws the uncommitted words is
    // the browser's own; the server saves the blocks as the page draws them.
    const steps = (await events()).length;
    await compose(cdp, "Zed\nMores");
    await expect
      .poll(async () => (await events()).slice(steps), "the composition takes one more step")
      .toEqual([["compositionupdate", "Zed\nMores"]]);
    await expect
      .poll(() => drawnBlocks(page), "the composition's last step reaches the page")
      .toEqual([expect.stringMatching(/^code: Alpha[\s\S]*Mores$/)]);
    const composing = await settledValue("the blocks the page draws as it composes", () =>
      drawnBlocks(page)
    );
    await expect
      .poll(async () => blocksOf(await saved()), "the server saves the blocks the page draws")
      .toEqual(composing);
    readings.before = await settledValue("what the page and server hold before Escape", read);
    await page.keyboard.press("Escape");
    readings.after = await settledValue("what the page and server hold after Escape", read);
    expect(readings.after).toEqual(readings.before);
  } finally {
    await test.info().attach("markdown escape during a composition in a code block.json", {
      body: JSON.stringify({ before, readings }, null, 2),
      contentType: "application/json",
    });
  }
});

/** What the server saves and each page draws at one point of a two-editor row below: the
 *  Markdown, and the blocks each page draws, the composing (or typing) editor's and the other
 *  editor's. */
interface Reading {
  drawn: Record<"composer" | "peer", string[]>;
  markdown: string;
}

// A build whose repair skips a composition during which another editor's change arrived fails
// here, and so does one that keeps the words but makes the line break a space or moves `More` out
// of the outer item's paragraph. One undo in the composing editor then takes back the composition
// alone, in both editors: a build whose undo also takes back the other editor's `Peer`, or leaves
// a composed word, fails here too.
/** Commits in an outer list item at `pace` while `peer` types in another paragraph, then undoes. */
async function expectPeerBesideComposed(
  page: Page,
  peer: Page,
  pace: CompositionPace
): Promise<void> {
  await prepareCompositionPace(page, pace);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "- - Bravo\n\nOther\n",
    title: "A composition beside another editor",
  });
  const before = (await getArtifactText(issue.primary_artifact_id)).markdown;
  await Promise.all([openSpec(page, issue.key, "Other"), openSpec(peer, issue.key, "Other")]);
  const cdp = await page.context().newCDPSession(page);
  await caretIn(page, "outer", 0);
  await compositionPause(page, pace);
  await compose(cdp, "Zed\nMore");
  await placeCaret(peer, "after", "Other");
  await peer.keyboard.type("Peer");
  // The peer's words reach the composing editor before its composition ends.
  await expect(documentEditor(page)).toContainText("OtherPeer");
  await compositionPause(page, pace);
  await cdp.send("Input.insertText", { text: "Zed\nMore" });
  const expected = ["paragraph 1: Zed\nMore", "paragraph 2: Bravo", "paragraph 0: OtherPeer"];
  let markdown = "";
  try {
    await expect
      .poll(async () => {
        markdown = (await getArtifactText(issue.primary_artifact_id)).markdown;
        return blocksOf(markdown);
      })
      .toEqual(expected);
  } finally {
    await test.info().attach("markdown two editors.json", {
      body: JSON.stringify({ before, markdown }, null, 2),
      contentType: "application/json",
    });
  }
  await Promise.all(
    [page, peer].map((editor) =>
      expect.poll(() => drawnParagraphs(documentEditor(editor))).toEqual(expected)
    )
  );
  // Without the composition, the outer item's paragraph is empty again, which its Markdown does not
  // write, and `Peer` stays.
  const restored = ["paragraph 2: Bravo", "paragraph 0: OtherPeer"];
  const editors = { composer: page, peer };
  const undone: Reading = { drawn: { composer: [], peer: [] }, markdown };
  try {
    await page.keyboard.press("ControlOrMeta+z");
    await expect
      .poll(async () => {
        undone.markdown = (await getArtifactText(issue.primary_artifact_id)).markdown;
        return blocksOf(undone.markdown);
      }, "the Markdown the server saves after one undo")
      .toEqual(restored);
    await Promise.all(
      (["composer", "peer"] as const).map((editor) =>
        expect
          .poll(async () => {
            undone.drawn[editor] = await drawnParagraphs(documentEditor(editors[editor]));
            return undone.drawn[editor];
          }, `what the ${editor}'s editor draws after one undo`)
          .toEqual(["paragraph 1: ", ...restored])
      )
    );
    expect(
      blocksOf((await getArtifactText(issue.primary_artifact_id)).markdown),
      "the Markdown the server saves once both editors draw it"
    ).toEqual(restored);
  } finally {
    await test.info().attach("markdown two editors after one undo.json", {
      body: JSON.stringify({ undone }, null, 2),
      contentType: "application/json",
    });
  }
}

for (const pace of COMPOSITION_PACES) {
  // SLOW(>=2s): Opens a spec in two pages, composes while the peer types, undoes, and reads saves.
  test(`a composition that holds a line break keeps every word while another editor types ${pace.name}`, async ({
    context,
    page,
  }) => {
    await expectPeerBesideComposed(page, await context.newPage(), pace);
  });
}

/** The text `page`'s document editor draws, without the chrome that is no text of the document,
 *  such as a collaborator's cursor label (`documentTexts` in ./editor.ts). */
async function editableText(page: Page): Promise<string> {
  return (await documentTexts(documentEditor(page))).join("");
}

/** The blocks `page`'s document editor draws, read as `blocksOf` reads the Markdown, for a document
 *  of one paragraph or one code block: its paragraphs as `drawnParagraphs` reads them, then the
 *  text of each code block, the `code` inside `pre.proof-code-block-pre` that the block's node view
 *  draws its text in (packages/proof-editor/src/mermaid-code-block-view.ts), without noneditable
 *  chrome (`documentTexts`). */
async function drawnBlocks(page: Page): Promise<string[]> {
  const editor = documentEditor(page);
  const code = await documentTexts(editor.locator("pre.proof-code-block-pre > code"));
  return [...(await drawnParagraphs(editor)), ...code.map((text) => `code: ${text}`)];
}

/** How many hard breaks `markdown` holds as GFM reads it. `blocksOf` reads a hard break as a line
 *  break, as it reads a line feed in a block's text, so a row that asks for a hard break counts
 *  them. */
function hardBreaksIn(markdown: string): number {
  let breaks = 0;
  const visit = (node: MarkdownNode): void => {
    if (node.type === "break") breaks += 1;
    for (const child of node.children ?? []) visit(child);
  };
  visit(fromMarkdown(markdown));
  return breaks;
}

/** `markdown` as GFM reads it, its order left out: the characters of its blocks' words (`blocksOf`)
 *  in sorted order, so that each counts as often as it stands and not where, and how many times
 *  each of `words` stands whole in one block's words, so that a word split across two blocks counts
 *  for none. */
function inAnyOrder(
  markdown: string,
  words: readonly string[]
): { characters: string; words: Record<string, number> } {
  const texts = blocksOf(markdown).map((block) => block.slice(block.indexOf(": ") + 2));
  // A line between two blocks, which no counted word holds, keeps a word from running across them.
  const lines = texts.join("\n");
  return {
    characters: [...texts.join("")].sort().join(""),
    words: Object.fromEntries(words.map((word) => [word, lines.split(word).length - 1])),
  };
}

/** A pattern that matches each of `texts` whole, and nothing else. */
function oneOf(texts: readonly string[]): RegExp {
  return new RegExp(`^(?:${texts.map(literal).join("|")})$`);
}

/** Where `Peer`, which the other editor types right after the composed `Zed` before the composition
 *  ends, may stand among `Zed\nMore` once it ends: where it was typed, or where the composition
 *  began, before or after the composed words. Words typed among words a composition has not yet
 *  committed have no settled place among them. */
const PEER_PLACES = ["PeerZed\nMore", "ZedPeer\nMore", "Zed\nMorePeer"] as const;

/** The blocks the rows below compose in, each holding `Alpha Bravo`: its Markdown, the kind
 *  `blocksOf` reads it as, and the hard breaks the Markdown holds once `Zed\nMore` is in it. The
 *  line break is a hard break in the paragraph and a line feed of the code block's text, which
 *  `blocksOf` reads alike. */
const AMONG = [
  { block: "Alpha Bravo", hardBreaks: 1, kind: "paragraph 0", name: "inside a paragraph" },
  { block: "```\nAlpha Bravo\n```", hardBreaks: 0, kind: "code", name: "inside a code block" },
] as const;

/** Waits until the server saves what `read` reads as `expected` (`saved` reads the Markdown), by
 *  default the document's blocks as `blocksOf` reads them and its hard breaks, then until both of
 *  `editors` draw what the server saves, and keeps what each read in `reading`. */
async function expectBothEditorsShow(
  editors: Record<"composer" | "peer", Page>,
  saved: () => Promise<string>,
  reading: Reading,
  expected: unknown,
  read: (markdown: string) => unknown = (markdown) => ({
    blocks: blocksOf(markdown),
    hardBreaks: hardBreaksIn(markdown),
  })
): Promise<void> {
  await expect
    .poll(async () => {
      reading.markdown = await saved();
      return read(reading.markdown);
    })
    .toEqual(expected);
  const blocks = blocksOf(reading.markdown);
  await Promise.all(
    (["composer", "peer"] as const).map((editor) =>
      expect
        .poll(async () => {
          reading.drawn[editor] = await drawnBlocks(editors[editor]);
          return reading.drawn[editor];
        }, `what the ${editor}'s editor draws`)
        .toEqual(blocks)
    )
  );
  expect(
    blocksOf(await saved()),
    "the Markdown the server saves once both editors draw it"
  ).toEqual(blocks);
}

/** Opens a spec of `block` in `page` and in `peer`, where `page` first types `typedBefore`, if it
 *  is given, key by key at the end of the block, an undo step of its own that the server saves and
 *  both pages draw before the composition. Then it composes before `Bravo` in `page`, the
 *  composition set to each of `steps` in turn. Once its last step reaches `peer`, `peer` types
 *  `Peer` right after the composed `Zed`, and once `Peer` reaches `page`, the composition ends as
 *  `ending` says. Committed as `Zed\nMore`, the server saves the block with each word once, `Peer`
 *  in one of `PEER_PLACES` and `hardBreaks` hard breaks, and both pages draw what it saves; then
 *  one undo in `page` takes back the composition alone. Undone or cancelled, the block holds
 *  `Alpha `, then `Peer`, where the composition began, and `Bravo`, with `typedBefore` after it,
 *  in the Markdown the server saves and on both pages. Where `typedBefore` is given, one more undo
 *  in `page` then takes it back: the server saves each character of the seed's words and of `Peer`
 *  once, in whatever order, and none of `typedBefore` or the composition, and both pages draw what
 *  it saves. Attaches the Markdown the server saved before, once `typedBefore` went in, once the
 *  composition ended and after each undo, what went in, and what each page drew then. */
async function expectPeerAmongComposed(
  page: Page,
  peer: Page,
  { block, hardBreaks, kind }: (typeof AMONG)[number],
  steps: readonly string[],
  pace: CompositionPace,
  ending: "cancelled" | "committed" = "committed",
  typedBefore = ""
): Promise<void> {
  await prepareCompositionPace(page, pace);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: `${block}\n`,
    title: "A composition another editor types into",
  });
  const saved = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
  const seed = [`${kind}: Alpha Bravo`];
  const endings = oneOf(PEER_PLACES.map((words) => `${kind}: Alpha ${words}Bravo${typedBefore}`));
  // With none of the composed words left, `Peer` stands where the composition began.
  const alone = { blocks: [`${kind}: Alpha PeerBravo${typedBefore}`], hardBreaks: 0 };
  const committed = ending === "committed" ? "Zed\nMore" : "";
  // The composition's last step as the other editor reads it: each of its lines in order, whatever
  // the page puts between them.
  const lastStep = new RegExp((steps.at(-1) ?? "").split("\n").map(literal).join("[\\s\\S]*"));
  const before = await saved();
  const editors = { composer: page, peer };
  const uncommitted = { composer: "", peer: "" };
  const ended: Reading = { drawn: { composer: [], peer: [] }, markdown: before };
  const undone: Reading = { drawn: { composer: [], peer: [] }, markdown: "" };
  // What the server saves and both pages draw once `typedBefore` went in, and after the undo that
  // takes it back.
  const typedReadings: Record<"in" | "undone", Reading> = {
    in: { drawn: { composer: [], peer: [] }, markdown: "" },
    undone: { drawn: { composer: [], peer: [] }, markdown: "" },
  };
  let events: () => Promise<CompositionLog> = async () => [];
  try {
    expect(blocksOf(before), "the Markdown the server saves for the seed").toEqual(seed);
    await Promise.all([openSpec(page, issue.key, "Bravo"), openSpec(peer, issue.key, "Bravo")]);
    // Each page draws the seed, so a reading of a page that misses its block fails here.
    await Promise.all(
      [page, peer].map((editor) => expect.poll(() => drawnBlocks(editor)).toEqual(seed))
    );
    if (typedBefore !== "") {
      // `page` types `typedBefore` key by key at the end of the block, an undo step of its own
      // below the composition's, and the server saves it and both pages draw it first.
      await placeCaret(page, "after", "Bravo");
      await page.keyboard.type(typedBefore);
      await expectBothEditorsShow(editors, saved, typedReadings.in, {
        blocks: [`${kind}: Alpha Bravo${typedBefore}`],
        hardBreaks: 0,
      });
    }
    events = await compositionEvents(page);
    const cdp = await page.context().newCDPSession(page);
    await placeCaret(page, "before", "Bravo");
    await composeStepsAtPace(page, cdp, steps, pace);
    // The composed words reach the other editor, which types `Peer` among them, right after the
    // composed `Zed`, and `Peer` reaches the composing editor, all before the composition ends.
    await expect
      .poll(() => editableText(peer), "the composed words reach the other editor")
      .toMatch(lastStep);
    await placeCaret(peer, "after", "Zed");
    await peer.keyboard.type("Peer");
    await expect
      .poll(async () => {
        uncommitted.peer = await editableText(peer);
        return uncommitted.peer;
      }, "the other editor types Peer right after the composed Zed")
      .toContain("ZedPeer");
    await expect
      .poll(async () => {
        uncommitted.composer = await editableText(page);
        return uncommitted.composer;
      }, "Peer reaches the composing editor before its composition ends")
      .toContain("Peer");
    await compositionPause(page, pace);
    if (ending === "cancelled") {
      await cancelComposition(page, cdp, events);
      await expectBothEditorsShow(editors, saved, ended, alone);
    } else {
      await cdp.send("Input.insertText", { text: committed });
      await expectBothEditorsShow(editors, saved, ended, {
        blocks: [expect.stringMatching(endings)],
        hardBreaks,
      });
      // One undo in the composing editor takes back the composition alone, in both editors.
      await page.keyboard.press("ControlOrMeta+z");
      await expectBothEditorsShow(editors, saved, undone, alone);
    }
    if (typedBefore !== "") {
      // One more undo in the composing editor takes back `typedBefore`. Each character of the
      // seed's words and of `Peer` stays once, alike in what the server saves and on both pages,
      // with none of `typedBefore` or the composition's, wherever `Peer` then stands.
      const everyCharacterOnce = {
        characters: [..."Alpha Bravo", ..."Peer"].sort().join(""),
        words: { [typedBefore]: 0, Alpha: 1, Bravo: 1, M: 0, Peer: 1, Zed: 0 },
      };
      await page.keyboard.press("ControlOrMeta+z");
      await expectBothEditorsShow(
        editors,
        saved,
        typedReadings.undone,
        everyCharacterOnce,
        (markdown) => inAnyOrder(markdown, Object.keys(everyCharacterOnce.words))
      );
    }
  } finally {
    await test.info().attach("markdown two editors among the composed words.json", {
      body: JSON.stringify(
        {
          after: ended.markdown,
          before,
          composition: { committed, events: await events().catch(String), steps },
          drawn: ended.drawn,
          peer: { after: "Zed", typed: "Peer" },
          typed: typedBefore === "" ? undefined : { ...typedReadings, word: typedBefore },
          uncommitted,
          undone: ending === "committed" ? undone : undefined,
        },
        null,
        2
      ),
      contentType: "application/json",
    });
  }
}

// Another person types among the words of a composition that has not yet committed: `Peer`, right
// after the composed `Zed`. Every character of both stays, the line break is a hard break in the
// paragraph and a line feed in the code block, and both editors draw what the server saves; `Peer`
// may stand where the composition began rather than where it was typed (`PEER_PLACES`). A build
// whose repair takes the composition back as one deletion that runs over the other person's words
// loses `Peer`, in the code block at least, and fails these rows, and so does one that keeps the
// words but doubles one, moves one out of its block or turns the line break into a space. One undo
// in the composing editor then takes back the composition alone, in both editors, and leaves
// `Peer` where the composition began: a build whose undo also takes back `Peer`, or leaves a
// composed word, fails these rows too.
for (const pace of COMPOSITION_PACES) {
  for (const among of AMONG) {
    for (const [how, steps] of [
      ["", ["Zed\nMore"]],
      [" one character more at each step", compositionSteps("Zed\nMore")],
    ] as const) {
      // SLOW(>=2s): Opens a spec in two pages, composes while the peer types among the words,
      // undoes once, and reads what the server saves and both pages draw after each.
      test(`words with a line break an input method composes${how} ${among.name} keep every word once while another editor types among them ${pace.name}`, async ({
        context,
        page,
      }) => {
        await expectPeerAmongComposed(page, await context.newPage(), among, steps, pace);
      });
    }
  }
}

// The same composition, cancelled instead: set to no text, then committed empty. It leaves none of
// its own words, and `Peer` stays once, where the composition began, with `Alpha ` and `Bravo` as
// they were. A repair that puts back the range as it stood before the composition loses `Peer`
// here, and one that drops a cancelled composition's recording leaves `Zed` and `M`.
for (const pace of COMPOSITION_PACES) {
  // SLOW(>=2s): Opens a spec in two pages, composes while the peer types among the words,
  // cancels, and reads what the server saves and both pages draw.
  test(`words with a line break an input method composes inside a paragraph and then cancels leave none of their own and keep the words another editor types among them ${pace.name}`, async ({
    context,
    page,
  }) => {
    await expectPeerAmongComposed(
      page,
      await context.newPage(),
      AMONG[0],
      CANCELLED_STEPS,
      pace,
      "cancelled"
    );
  });
}

// The same composition after `Kilo`, which the composing editor types key by key at the end of the
// paragraph before it, an undo step of its own below the composition's: cancelled, then undone
// once, or committed as `Zed\nMore`, then undone twice. The cancel, the commit and the commit's
// first undo leave the paragraph as in the rows above, with `Kilo` after `Bravo`; the undo that
// then takes back `Kilo` keeps each character of the seed's words and of `Peer` once and none of
// `Kilo` or the composition, alike in what the server saves and on both pages. A build whose undo
// of `Kilo` loses `Peer`, keeps `Kilo`, brings back a composed word or leaves the two editors
// apart fails these rows. They leave open where `Peer` stands after that undo: keeping another
// person's words where they were typed on each undo past a composition is no part of what they
// hold.
for (const pace of COMPOSITION_PACES) {
  // SLOW(>=2s): Opens a spec in two pages, types Kilo, composes while the peer types among the
  // words, cancels, undoes once, and reads what the server saves and both pages draw after each.
  test(`one undo after Kilo and a cancelled composition another editor typed among takes back Kilo and keeps every other word once in both editors ${pace.name}`, async ({
    context,
    page,
  }) => {
    await expectPeerAmongComposed(
      page,
      await context.newPage(),
      AMONG[0],
      CANCELLED_STEPS,
      pace,
      "cancelled",
      "Kilo"
    );
  });

  // SLOW(>=2s): Opens a spec in two pages, types Kilo, composes while the peer types among the
  // words, commits, undoes twice, and reads what the server saves and both pages draw after each.
  test(`two undos after Kilo and a committed composition another editor typed among take back the composition and then Kilo and keep every other word once in both editors ${pace.name}`, async ({
    context,
    page,
  }) => {
    await expectPeerAmongComposed(
      page,
      await context.newPage(),
      AMONG[0],
      CANCELLED_STEPS,
      pace,
      "committed",
      "Kilo"
    );
  });
}

/** Opens a spec of the one paragraph `Alpha Bravo` in `page` and in `peer`, and commits a
 *  composition of `Zed\nMore` before `Bravo` in `page`, its steps (`steps`) and its commit at
 *  `pace` (`composedAtPace`). Once the server saves the commit and both pages draw it, `peer`
 *  selects `Bra` and deletes it with Backspace, and once the server saves `vo` and both pages draw
 *  it, `page` undoes once. The server then saves exactly the one paragraph `Alpha vo` or the one
 *  paragraph `Alpha Bravo`, and both pages draw what it saves. Attaches the Markdown the server
 *  saved before, after the commit, after the deletion and after the undo, what each page drew
 *  then, and which of the two paragraphs the undo gave. */
async function expectUndoAfterLaterDeletion(
  page: Page,
  peer: Page,
  steps: (words: string) => readonly string[],
  pace: CompositionPace
): Promise<void> {
  await prepareCompositionPace(page, pace);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "Alpha Bravo\n",
    title: "A composition, then another editor's deletion",
  });
  const saved = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
  const seed = ["paragraph 0: Alpha Bravo"];
  const words = "Zed\nMore";
  const before = await saved();
  // The Markdown of each paragraph the undo may give: `Alpha vo` keeps the deletion, and the seed,
  // `Alpha Bravo`, takes it back with the composition. The rows hold neither over the other.
  const undoGives = {
    "Alpha Bravo": before,
    "Alpha vo": before.replace("Alpha Bravo", "Alpha vo"),
  };
  const editors = { composer: page, peer };
  const committed: Reading = { drawn: { composer: [], peer: [] }, markdown: before };
  const deleted: Reading = { drawn: { composer: [], peer: [] }, markdown: "" };
  const undone: Reading = { drawn: { composer: [], peer: [] }, markdown: "" };
  try {
    expect(blocksOf(before), "the Markdown the server saves for the seed").toEqual(seed);
    await Promise.all([openSpec(page, issue.key, "Bravo"), openSpec(peer, issue.key, "Bravo")]);
    // Each page draws the seed, so a reading of a page that misses its block fails here.
    await Promise.all(
      [page, peer].map((editor) => expect.poll(() => drawnBlocks(editor)).toEqual(seed))
    );
    const cdp = await page.context().newCDPSession(page);
    await placeCaret(page, "before", "Bravo");
    await composedAtPace(page, cdp, steps, pace)(words);
    await expectBothEditorsShow(editors, saved, committed, {
      blocks: ["paragraph 0: Alpha Zed\nMoreBravo"],
      hardBreaks: 1,
    });
    // The other editor deletes `Bra`, the start of the text after the composition's line break.
    await selectTextIn(peer, documentEditor(peer), "Bra");
    await peer.keyboard.press("Backspace");
    await expectBothEditorsShow(editors, saved, deleted, {
      blocks: ["paragraph 0: Alpha Zed\nMorevo"],
      hardBreaks: 1,
    });
    await page.keyboard.press("ControlOrMeta+z");
    await expectBothEditorsShow(
      editors,
      saved,
      undone,
      expect.stringMatching(oneOf(Object.values(undoGives))),
      (markdown) => markdown
    );
  } finally {
    const gave = Object.entries(undoGives).find(([, markdown]) => markdown === undone.markdown);
    await test
      .info()
      .attach("markdown two editors a deletion after the composition and one undo.json", {
        body: JSON.stringify(
          {
            before,
            committed,
            composition: { steps: steps(words), words },
            deleted,
            undoGave: gave?.[0] ?? null,
            undone,
          },
          null,
          2
        ),
        contentType: "application/json",
      });
  }
}

// Another person deletes `Bra` once the composition commits: the start of the text after its line
// break, which y-prosemirror writes as new characters as the line break goes in, as it does for a
// hard break or Enter typed key by key (the rows below). The composing editor's one undo then takes
// back the composed words, and may take that deletion back with them. A build whose undo leaves
// `Zed` or `More`, loses `Alpha` or `vo`, splits the paragraph or leaves the two editors apart
// fails these rows; they leave open whether the deletion stays.
for (const pace of COMPOSITION_PACES) {
  for (const [how, steps] of [
    ["", (words: string) => [words]],
    [" one character more at each step", compositionSteps],
  ] as const) {
    // SLOW(>=2s): Opens a spec in two pages, composes, deletes in the other page, undoes once, and
    // reads what the server saves and both pages draw after each.
    test(`one undo after words with a line break an input method composes${how} inside a paragraph, and then a deletion of Bra in another editor, leaves none of the composed words and both editors alike ${pace.name}`, async ({
      context,
      page,
    }) => {
      await expectUndoAfterLaterDeletion(page, await context.newPage(), steps, pace);
    });
  }
}

/** The keys the rows below press between `Zed` and `More`: Enter, which splits the paragraph, and
 *  Shift+Enter, which makes a hard break (`hardbreakKeymap` in
 *  @milkdown/preset-commonmark's src/node/hardbreak.ts, which the editor's commonmark preset
 *  keeps). */
const TYPED_BREAKS = ["Enter", "Shift+Enter"] as const;

/** Opens a spec of the one paragraph `Alpha Bravo` in `page` and in `peer`, where `page` types
 *  `Zed`, presses `key` and types `More` key by key before `Bravo`; then `peer` selects `Bra` and
 *  deletes it with Backspace; then `page` undoes once. After each step it waits until the server
 *  saves the step, read by a mark of it, and two reads of what the server saves agree, then until
 *  both pages draw what it saves. It asserts nothing else of what a step leaves, and attaches the
 *  Markdown the server saved before and after each step and what each page drew then, under a name
 *  that holds `key`. Date stays fixed from before the page loads (`prepareCompositionPace` with no
 *  pause), so the typed keys fall in one capture window of Yjs's on every run and every build. */
async function expectKeysThenDeletionAndUndo(
  page: Page,
  peer: Page,
  key: (typeof TYPED_BREAKS)[number]
): Promise<void> {
  await prepareCompositionPace(page, COMPOSITION_PACES[0]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "Alpha Bravo\n",
    title: "Keys typed, then another editor's deletion",
  });
  const saved = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
  const seed = ["paragraph 0: Alpha Bravo"];
  const keys = ["Zed", key, "More"];
  const before = await saved();
  const editors = { composer: page, peer };
  const readings: Record<"deleted" | "typed" | "undone", Reading> = {
    deleted: { drawn: { composer: [], peer: [] }, markdown: "" },
    typed: { drawn: { composer: [], peer: [] }, markdown: "" },
    undone: { drawn: { composer: [], peer: [] }, markdown: "" },
  };
  // Waits until the server saves `step`, as `shows` reads it, and two reads of what it saves agree,
  // then until both pages draw what it saves (`expectBothEditorsShow`), and keeps each read in
  // `reading`.
  const expectStep = async (
    reading: Reading,
    step: string,
    shows: (markdown: string) => boolean
  ): Promise<void> => {
    await expect.poll(async () => shows(await saved()), `the server saves ${step}`).toBe(true);
    const markdown = await settledValue(`the Markdown the server saves once ${step}`, saved);
    await expectBothEditorsShow(editors, saved, reading, markdown, (read) => read);
  };
  try {
    expect(blocksOf(before), "the Markdown the server saves for the seed").toEqual(seed);
    await Promise.all([openSpec(page, issue.key, "Bravo"), openSpec(peer, issue.key, "Bravo")]);
    // Each page draws the seed, so a reading of a page that misses its block fails here.
    await Promise.all(
      [page, peer].map((editor) => expect.poll(() => drawnBlocks(editor)).toEqual(seed))
    );
    await placeCaret(page, "before", "Bravo");
    await page.keyboard.type("Zed");
    await page.keyboard.press(key);
    await page.keyboard.type("More");
    await expectStep(
      readings.typed,
      "the typed keys",
      (markdown) => markdown.includes("Zed") && markdown.includes("More")
    );
    await selectTextIn(peer, documentEditor(peer), "Bra");
    await peer.keyboard.press("Backspace");
    await expectStep(
      readings.deleted,
      "the deletion of Bra",
      (markdown) => !markdown.includes("Bra")
    );
    await page.keyboard.press("ControlOrMeta+z");
    await expectStep(
      readings.undone,
      "the undo",
      (markdown) => markdown !== readings.deleted.markdown
    );
  } finally {
    await test
      .info()
      .attach(`markdown keys typed with ${key}, a deletion in another editor and one undo.json`, {
        body: JSON.stringify({ before, keys, ...readings }, null, 2),
        contentType: "application/json",
      });
  }
}

// The same steps with keys typed one by one in place of the composition: `Zed`, then Enter or the
// hard break Shift+Enter makes (`TYPED_BREAKS`), then `More`, before `Bravo`; then the other
// editor's deletion of `Bra`, then one undo. What keys typed one by one leave is no part of what
// the patch of `@milkdown/prose` or whole-text-input.ts changes, so these rows assert none of it,
// only that each step reaches the server and both pages and that both pages draw what the server
// saves. Each attaches what every step leaves, under a name that holds its key, for a comparison
// with the same rows on a build without either.
for (const key of TYPED_BREAKS) {
  // SLOW(>=2s): Opens a spec in two pages, types the keys, deletes in the other page, undoes once,
  // and reads what the server saves and both pages draw after each.
  test(`Zed, ${key} and More typed key by key inside a paragraph, then Bra deleted in another editor, then one undo, read in both editors after each step`, async ({
    context,
    page,
  }) => {
    await expectKeysThenDeletionAndUndo(page, await context.newPage(), key);
  });
}
