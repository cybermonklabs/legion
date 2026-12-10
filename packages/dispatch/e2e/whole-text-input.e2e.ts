/**
 * The document editor keeps every character of words that arrive in one piece: one text the
 * browser inserts, as an input method's commit, autocorrect or dictation does, or an input
 * method's composition. Where an input rule matches the whole text, its delimiters go and its
 * words stay under the mark, as the same keys typed one by one leave them; where none does, the
 * text stays as it came. A line break in such a text is a hard break in a paragraph, a line feed in
 * a code block's text, the end of a heading with the words after it in a new paragraph, and a space
 * in a table cell, in every engine and while another person edits the document, and no input rule
 * runs on a text that holds one. Keys typed one by one run the input rules at each key, and a
 * paste of the words as plain text is read as Markdown. The editor's input rules read a text that
 * arrives in one piece whole through the patch of `@milkdown/prose`
 * (packages/proof-editor/docs/upstream.md), and packages/proof-editor/src/whole-text-input.ts puts
 * in a text that holds a line break.
 *
 * Most rows put their word shapes into as many copies of one place in one document, each copy
 * after a paragraph `Case <n>.`, and read the Markdown the server saves for each copy. The rows of a
 * selection across blocks put the words in over a selection of a document of two paragraphs. The
 * last five open one document in two editors and compose in one while the other types, in another
 * paragraph or among the words the composition has not yet committed; words typed among those have
 * no settled place there, and may stand where the composition began, beside the composed words.
 * These rows read the document's blocks, as the server saves them and as each editor draws them.
 *
 * @stack real the words go into the live editor of a spec, and the Go server saves its Markdown
 */

import { fromMarkdown } from "mdast-util-from-markdown";
import { gfmTableFromMarkdown } from "mdast-util-gfm-table";
import { gfmTable } from "micromark-extension-gfm-table";

import type { MarkdownNode } from "../web/src/__tests__/markdown-list-items";
import { createIssue, createProject, getArtifactText } from "./api";
import { documentEditor, documentTexts, openSpec, paste, placeCaret, selectTextIn } from "./editor";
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
 *  is, or, in one of `BLOCK_PLACES`, as `blocksOf` reads it. Attaches the Markdown the server saved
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

/** Puts `words` in as an input method's composition that grows as an input method updates it at
 *  each key, one character more at each step, then commits them. */
function composedInSteps(cdp: CDPSession): (words: string) => Promise<void> {
  return async (words) => {
    for (let end = 1; end <= words.length; end += 1) await compose(cdp, words.slice(0, end));
    await cdp.send("Input.insertText", { text: words });
  };
}

/** Opens a spec of `spec`, selects with `select`, puts `words` in with `put`, and waits until the
 *  server saves `expected`. Attaches the Markdown the server saved. */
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
      body: JSON.stringify({ markdown }, null, 2),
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

// A build that put a hard break for every line break, in every kind of block, fails these rows.
for (const place of BLOCK_PLACES) {
  const { name } = PLACES[place];

  // SLOW(>=2s): Opens a real spec, puts the text in, and reads the Markdown the server saves.
  // @webkit @firefox: the edit the engine makes for a text inserted in one piece that holds a line
  // break, as the rows above, in a block where Markdown gives a line break another form.
  test(`words with a line break put in as one inserted text ${name} keep every word @firefox @webkit`, async ({
    page,
  }) => {
    await expectSaved(page, place, ["Zed\nMore"], (words) => page.keyboard.insertText(words), [
      BLOCKS[place],
    ]);
  });

  // SLOW(>=2s): Opens a real spec, composes the text, and reads the Markdown the server saves.
  test(`words with a line break an input method composes ${name} keep every word`, async ({
    page,
  }) => {
    const cdp = await page.context().newCDPSession(page);
    await expectSaved(page, place, ["Zed\nMore"], composed(cdp), [BLOCKS[place]]);
  });

  // SLOW(>=2s): Opens a real spec, composes the text, and reads the Markdown the server saves.
  test(`words with a line break an input method composes one character more at each step ${name} keep every word`, async ({
    page,
  }) => {
    const cdp = await page.context().newCDPSession(page);
    await expectSaved(page, place, ["Zed\nMore"], composedInSteps(cdp), [BLOCKS[place]]);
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

// A rule applies to an inserted text only where its match covers all of that text, as
// prosemirror-inputrules' own `run` skips a match shorter than the text; the match may start in
// text already in the document. A build that applies the strong rule where its match covers only
// the end of the inserted text makes `Zed` bold in the two rows below, and a build that asks the
// match to start where the inserted text starts leaves `Zed` plain in the third. The rows read the
// words as GFM reads the saved Markdown, so they hold the delimiters however the writer escapes
// them.
// SLOW(>=2s): Opens a real spec, puts the text in, and reads the Markdown the server saves.
// @webkit @firefox: the edit the engine makes for a text inserted in one piece, as the rows above.
test("x **Zed** put in as one inserted text keeps its delimiters as typed text @firefox @webkit", async ({
  page,
}) => {
  await expectSaved(
    page,
    "paragraph",
    ["x **Zed**"],
    (words) => page.keyboard.insertText(words),
    ["Alpha x **Zed**Bravo"],
    markedWords
  );
});

// SLOW(>=2s): Opens a real spec, composes the text, and reads the Markdown the server saves.
test("x **Zed** an input method composes keeps its delimiters as typed text", async ({ page }) => {
  const cdp = await page.context().newCDPSession(page);
  await expectSaved(
    page,
    "paragraph",
    ["x **Zed**"],
    composed(cdp),
    ["Alpha x **Zed**Bravo"],
    markedWords
  );
});

// SLOW(>=2s): Opens a real spec, composes the text, and reads the Markdown the server saves.
test("x **Zed** an input method composes one character more at each step keeps its delimiters as typed text", async ({
  page,
}) => {
  const cdp = await page.context().newCDPSession(page);
  await expectSaved(
    page,
    "paragraph",
    ["x **Zed**"],
    composedInSteps(cdp),
    ["Alpha x **Zed**Bravo"],
    markedWords
  );
});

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
  await expectSaved(
    page,
    "paragraph",
    ["Zed\nMore"],
    async (words) => {
      for (const step of ["Z", "Ze", "Zed", "Zed\nM", words]) await compose(cdp, step);
      await cdp.send("Input.insertText", { text: words });
    },
    [WHOLE.paragraph[lineBreak]]
  );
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
 *  paragraphs `AlphaZed`, an empty one and `Other`, and the server to save the same Markdown for
 *  both, with no backslash after `AlphaZed`. Attaches both. */
async function expectWhatEnterGives(
  page: Page,
  words: string,
  put: (words: string) => Promise<void>
): Promise<void> {
  await createProject({ key: "CORE", name: "Core" });
  const drawn = ["paragraph 0: AlphaZed", "paragraph 0: ", "paragraph 0: Other"];
  const saved = async (title: string, act: () => Promise<void>) => {
    const issue = await createIssue({ project: "CORE", spec: "Alpha\n\nOther\n", title });
    await openSpec(page, issue.key, "Other");
    await placeCaret(page, "after", "Alpha");
    await act();
    await expect.poll(() => drawnParagraphs(documentEditor(page))).toEqual(drawn);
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
    body: JSON.stringify({ enter, whole }, null, 2),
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

/** Puts `words` in with `put` at the end of `Alpha` in a spec of `spec`, presses `keys` there in
 *  another such spec, and expects both editors to draw the same paragraphs and the server to save
 *  the same Markdown for both. Attaches both. */
async function expectWhatTheKeysGive(
  page: Page,
  spec: string,
  words: string,
  put: (words: string) => Promise<void>,
  keys: readonly string[]
): Promise<void> {
  await createProject({ key: "CORE", name: "Core" });
  const open = async (title: string) => {
    const issue = await createIssue({ project: "CORE", spec, title });
    await openSpec(page, issue.key, "Other");
    await placeCaret(page, "after", "Alpha");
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
  const enter = await settledValue("the Markdown saved for the keys", keysSaved);
  const wholeSaved = await open("Words put in whole");
  await put(words);
  let whole = "";
  try {
    await expect.poll(() => drawnParagraphs(documentEditor(page))).toEqual(drawn);
    whole = await settledValue("the Markdown saved for the words put in whole", wholeSaved);
  } finally {
    if (!whole) whole = await wholeSaved();
    await test.info().attach("markdown keys and words.json", {
      body: JSON.stringify({ drawn, enter, whole }, null, 2),
      contentType: "application/json",
    });
  }
  expect(whole).toBe(enter);
}

/** Blocks whose empty last line Enter ends: the list of a list item, or a quote. */
const BLOCK_ENDS = [
  { name: "at the end of a list item", spec: "- Alpha\n\nOther\n" },
  { name: "at the end of a quote", spec: "> Alpha\n\nOther\n" },
] as const;

// Each line break with nothing of its paragraph after it does what Enter does there, the second one
// too: on the empty line the first one leaves in a list item or a quote, Enter ends the list or the
// quote. A build that splits the block for every such line break leaves an empty item or an empty
// paragraph of the quote there, and in a list item one that holds a space.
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
}

// SLOW(>=2s): Opens a real spec, composes the text, undoes it, and reads the Markdown the server
// saves after each.
test("one undo after a composition that holds a line break gives back the document from before it", async ({
  page,
}) => {
  const cdp = await page.context().newCDPSession(page);
  const lineBreak = SHAPES.indexOf("Zed\nMore");
  const saved = await expectSaved(page, "paragraph", ["Zed\nMore"], composed(cdp), [
    WHOLE.paragraph[lineBreak],
  ]);
  await page.keyboard.press("ControlOrMeta+z");
  await expect.poll(async () => copies(await saved())).toEqual([PLACES.paragraph.block]);
});

// A build whose repair skips a composition during which another editor's change arrived fails
// here, and so does one that keeps the words but makes the line break a space or moves `More` out
// of the outer item's paragraph.
// SLOW(>=2s): Opens one spec in two pages, composes in one while the other types, and reads what
// the server saves and each page draws.
test("a composition that holds a line break keeps every word while another editor types", async ({
  context,
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "- - Bravo\n\nOther\n",
    title: "A composition beside another editor",
  });
  const peer = await context.newPage();
  await Promise.all([openSpec(page, issue.key, "Other"), openSpec(peer, issue.key, "Other")]);
  const cdp = await page.context().newCDPSession(page);
  await caretIn(page, "outer", 0);
  await compose(cdp, "Zed\nMore");
  await placeCaret(peer, "after", "Other");
  await peer.keyboard.type("Peer");
  // The peer's words reach the composing editor before its composition ends.
  await expect(documentEditor(page)).toContainText("OtherPeer");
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
      body: JSON.stringify({ markdown }, null, 2),
      contentType: "application/json",
    });
  }
  await Promise.all(
    [page, peer].map((editor) =>
      expect.poll(() => drawnParagraphs(documentEditor(editor))).toEqual(expected)
    )
  );
});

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

/** A pattern that matches each of `texts` whole, and nothing else. */
function oneOf(texts: readonly string[]): RegExp {
  const literal = (text: string) =>
    text.replace(/[\\^$.*+?()[\]{}|]/g, "\\$&").replace(/\n/g, "\\n");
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

/** Opens a spec of `block` in `page` and in `peer`, and composes `Zed\nMore` before `Bravo` in
 *  `page`, the composition set to each of `steps` in turn. Once the composed words reach `peer`, it
 *  types `Peer` right after the composed `Zed`, and once `Peer` reaches `page`, the composition
 *  ends. Expects the server to save the block with each word once, `Peer` in one of `PEER_PLACES`
 *  and `hardBreaks` hard breaks, and both pages to draw what the server saves. Attaches the
 *  Markdown the server saved before and after, what went in, and what each page drew. */
async function expectPeerAmongComposed(
  page: Page,
  peer: Page,
  { block, hardBreaks, kind }: (typeof AMONG)[number],
  steps: readonly string[]
): Promise<void> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: `${block}\n`,
    title: "A composition another editor types into",
  });
  const saved = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
  const seed = [`${kind}: Alpha Bravo`];
  const endings = oneOf(PEER_PLACES.map((words) => `${kind}: Alpha ${words}Bravo`));
  const before = await saved();
  let after = before;
  const editors = { composer: page, peer };
  const uncommitted = { composer: "", peer: "" };
  const drawn: Record<keyof typeof editors, string[]> = { composer: [], peer: [] };
  try {
    expect(blocksOf(before), "the Markdown the server saves for the seed").toEqual(seed);
    await Promise.all([openSpec(page, issue.key, "Bravo"), openSpec(peer, issue.key, "Bravo")]);
    // Each page draws the seed, so a reading of a page that misses its block fails here.
    await Promise.all(
      [page, peer].map((editor) => expect.poll(() => drawnBlocks(editor)).toEqual(seed))
    );
    const cdp = await page.context().newCDPSession(page);
    await placeCaret(page, "before", "Bravo");
    for (const step of steps) await compose(cdp, step);
    // The composed words reach the other editor, which types `Peer` among them, right after the
    // composed `Zed`, and `Peer` reaches the composing editor, all before the composition ends.
    await expect
      .poll(() => editableText(peer), "the composed words reach the other editor")
      .toMatch(/Zed[\s\S]*More/);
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
    await cdp.send("Input.insertText", { text: "Zed\nMore" });
    await expect
      .poll(async () => {
        after = await saved();
        return { blocks: blocksOf(after), hardBreaks: hardBreaksIn(after) };
      })
      .toEqual({ blocks: [expect.stringMatching(endings)], hardBreaks });
    const blocks = blocksOf(after);
    await Promise.all(
      (["composer", "peer"] as const).map((editor) =>
        expect
          .poll(async () => {
            drawn[editor] = await drawnBlocks(editors[editor]);
            return drawn[editor];
          }, `what the ${editor}'s editor draws`)
          .toEqual(blocks)
      )
    );
    expect(
      blocksOf(await saved()),
      "the Markdown the server saves once both editors draw it"
    ).toEqual(blocks);
  } finally {
    await test.info().attach("markdown two editors among the composed words.json", {
      body: JSON.stringify(
        {
          after,
          before,
          composition: { committed: "Zed\nMore", steps },
          drawn,
          peer: { after: "Zed", typed: "Peer" },
          uncommitted,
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
// words but doubles one, moves one out of its block or turns the line break into a space.
for (const among of AMONG) {
  for (const [how, steps] of [
    ["", ["Zed\nMore"]],
    [
      " one character more at each step",
      ["Z", "Ze", "Zed", "Zed\n", "Zed\nM", "Zed\nMo", "Zed\nMor", "Zed\nMore"],
    ],
  ] as const) {
    // SLOW(>=2s): Opens one spec in two pages, composes in one while the other types among the
    // composed words, and reads what the server saves and each page draws.
    test(`words with a line break an input method composes${how} ${among.name} keep every word once while another editor types among them`, async ({
      context,
      page,
    }) => {
      await expectPeerAmongComposed(page, await context.newPage(), among, steps);
    });
  }
}
