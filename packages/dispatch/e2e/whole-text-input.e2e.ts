/**
 * The document editor keeps every character of words that arrive in one piece: one text the
 * browser inserts, as an input method's commit, autocorrect or dictation does, or an input
 * method's composition. Where an input rule matches the whole text, its delimiters go and its
 * words stay under the mark, as the same keys typed one by one leave them; where none does, the
 * text stays as it came. Keys typed one by one run the input rules at each key, and a paste of the
 * words as plain text is read as Markdown. The editor's input rules read a text that arrives in
 * one piece whole through the patch of `@milkdown/prose` (packages/proof-editor/docs/upstream.md).
 *
 * Each row puts the nine word shapes into nine copies of one place in one document, each copy
 * after a paragraph `Case <n>.`, and reads the Markdown the server saves for each copy.
 *
 * @stack real the words go into the live editor of a spec, and the Go server saves its Markdown
 */

import { createIssue, createProject, getArtifactText } from "./api";
import { documentEditor, openSpec, paste } from "./editor";
import { expect, type Page, test } from "./test";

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

/** Where the words go: the block each copy holds and where the caret goes in it. */
const PLACES = {
  item: { block: "- Bravo", name: "at the start of a list item" },
  outer: { block: "- - Bravo", name: "in the outer item of - - Bravo" },
  paragraph: { block: "Alpha Bravo", name: "inside a paragraph, after Alpha" },
} as const;

type Place = keyof typeof PLACES;

/** The Markdown the server saves for each copy before any words go in. */
const SEEDED: Record<Place, string> = {
  item: "- Bravo",
  outer: "- - Bravo",
  paragraph: "Alpha Bravo",
};

/** What the server saves for the copy of `**Zed**` once the strong rule takes it, put in whole or
 *  typed key by key: Zed under the mark. */
const STRONG: Record<Place, string> = {
  item: "- **Zed**Bravo",
  outer: "- **Zed**\n  - Bravo",
  paragraph: "Alpha **Zed**Bravo",
};

/** The Markdown the server saves for each copy after its shape goes in one piece, by an insert or
 *  a composition: every character stays, and only `**Zed**`, which the strong rule matches whole,
 *  loses its delimiters, as the keys typed one by one lose them (`STRONG`). */
const WHOLE: Record<Place, readonly string[]> = {
  item: [
    "- ZedBravo",
    "- &#32;ZedBravo",
    "- Zed Bravo",
    "- Zed\n  MoreBravo",
    "- \n  ZedBravo",
    "- \\- ZedBravo",
    "- 1\\. ZedBravo",
    STRONG.item,
    "- \\*ZedBravo",
  ],
  outer: [
    "- Zed\n  - Bravo",
    "- &#32;Zed\n  - Bravo",
    "- Zed&#32;\n  - Bravo",
    "- Zed\n  More\n  - Bravo",
    "-\n  Zed\n  - Bravo",
    "- \\- Zed\n  - Bravo",
    "- 1\\. Zed\n  - Bravo",
    STRONG.outer,
    "- \\*Zed\n  - Bravo",
  ],
  paragraph: [
    "Alpha ZedBravo",
    "Alpha  ZedBravo",
    "Alpha Zed Bravo",
    "Alpha Zed\nMoreBravo",
    "Alpha \nZedBravo",
    "Alpha - ZedBravo",
    "Alpha 1. ZedBravo",
    STRONG.paragraph,
    "Alpha \\*ZedBravo",
  ],
};

/** The Markdown the server saves for each copy after its shape goes in as keys typed one by one:
 *  the line break is Enter, which starts a new item or a new paragraph, and a `- `, `1. ` or `*`
 *  typed before words stays text. */
const KEYS: Record<Place, readonly string[]> = {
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
const PASTED: Record<Place, readonly string[]> = {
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

/** The Markdown the server saves for each copy, in the order of the copies: the text after each
 *  `Case <n>.` paragraph, without the blank lines around it. */
function copies(markdown: string): string[] {
  return markdown
    .split(/^Case \d\.\n/m)
    .slice(1)
    .map((copy) => copy.replace(/^\n+|\n+$/g, ""));
}

/** Puts the caret in copy `index` of `place`, the way a click there does: the page's selection,
 *  then the selectionchange ProseMirror's DOMObserver reads (as `setEditorRange` in ./editor.ts
 *  does). Copy `index` holds the document's `index`-th `Bravo`. In the outer item of `- - Bravo`
 *  the caret goes in the outer item's empty paragraph, before the inner item. */
async function caretIn(page: Page, place: Place, index: number): Promise<void> {
  const editor = documentEditor(page);
  await editor.focus();
  await editor.evaluate(
    (root, { index, place }) => {
      const bravos: Text[] = [];
      const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
      for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
        if (node.parentElement?.isContentEditable === true && node.textContent?.includes("Bravo")) {
          bravos.push(node as Text);
        }
      }
      const bravo = bravos[index];
      if (bravo === undefined) throw new Error(`the editor holds no Bravo of copy ${index + 1}`);
      const range = document.createRange();
      if (place === "outer") {
        const outer = bravo.parentElement?.closest("li")?.parentElement?.closest("li");
        const paragraph = outer?.firstElementChild;
        if (paragraph?.tagName !== "P" || paragraph.textContent !== "") {
          throw new Error(`copy ${index + 1} holds no empty outer item before its Bravo`);
        }
        range.setStart(paragraph, 0);
      } else {
        range.setStart(bravo, bravo.data.indexOf("Bravo"));
      }
      const selection = window.getSelection();
      selection?.removeAllRanges();
      selection?.addRange(range);
      document.dispatchEvent(new Event("selectionchange"));
    },
    { index, place }
  );
}

/** Opens a spec of nine copies of `place`, puts each shape into its copy with `put`, the last copy
 *  first so that no copy's edit moves a later copy's Bravo, and waits until the server saves
 *  `expected` for the copies. Attaches the Markdown the server saved before and after. */
async function expectSaved(
  page: Page,
  place: Place,
  put: (words: string) => Promise<void>,
  expected: readonly string[]
): Promise<void> {
  await createProject({ key: "CORE", name: "Core" });
  const spec = SHAPES.map((_, index) => `Case ${index + 1}.\n\n${PLACES[place].block}\n`).join(
    "\n"
  );
  const issue = await createIssue({ project: "CORE", spec, title: "Words put in whole" });
  const saved = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
  const before = await saved();
  // Soft, so that a seed that reads otherwise still reports what each input saved.
  expect.soft(copies(before)).toEqual(SHAPES.map(() => SEEDED[place]));
  await openSpec(page, issue.key, `Case ${SHAPES.length}.`);
  for (let index = SHAPES.length - 1; index >= 0; index -= 1) {
    await caretIn(page, place, index);
    await put(SHAPES[index]);
  }
  let after = before;
  try {
    await expect
      .poll(async () => {
        after = await saved();
        return copies(after);
      })
      .toEqual(expected);
  } finally {
    await test.info().attach(`markdown ${place}.json`, {
      body: JSON.stringify({ after, before, shapes: SHAPES }, null, 2),
      contentType: "application/json",
    });
  }
}

for (const place of Object.keys(PLACES) as Place[]) {
  const { name } = PLACES[place];

  // SLOW(>=2s): Opens a real spec, puts nine shapes in, and reads the Markdown the server saves.
  // @webkit @firefox: the edit the engine makes for a text inserted in one piece, which ProseMirror
  // reads back as one text input the editor's input rules see whole.
  test(`words put in as one inserted text ${name} keep every character @firefox @webkit`, async ({
    page,
  }) => {
    await expectSaved(page, place, (words) => page.keyboard.insertText(words), WHOLE[place]);
  });

  // SLOW(>=2s): Opens a real spec, puts nine shapes in, and reads the Markdown the server saves.
  test(`words an input method composes ${name} keep every character`, async ({ page }) => {
    const cdp = await page.context().newCDPSession(page);
    await expectSaved(
      page,
      place,
      async (words) => {
        await cdp.send("Input.imeSetComposition", {
          selectionEnd: words.length,
          selectionStart: words.length,
          text: words,
        });
        await cdp.send("Input.insertText", { text: words });
      },
      WHOLE[place]
    );
  });

  // This row and the next hold what keys typed one by one and a paste of plain text save, which
  // the patch leaves alone, so a change that alters either fails them.
  // SLOW(>=2s): Opens a real spec, puts nine shapes in, and reads the Markdown the server saves.
  test(`words typed key by key ${name} run the input rules at each key`, async ({ page }) => {
    await expectSaved(page, place, (words) => page.keyboard.type(words), KEYS[place]);
  });

  // SLOW(>=2s): Opens a real spec, puts nine shapes in, and reads the Markdown the server saves.
  test(`words pasted as plain text ${name} are read as Markdown`, async ({ page }) => {
    await expectSaved(page, place, (text) => paste(page, { html: "", text }), PASTED[place]);
  });
}
