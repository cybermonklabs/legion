/** @stack real the words go into the live editor of a spec, and the Go server saves its Markdown
 */

import { fromMarkdown } from "mdast-util-from-markdown";
import { gfmTableFromMarkdown } from "mdast-util-gfm-table";
import { gfmTable } from "micromark-extension-gfm-table";

import type { MarkdownNode } from "../web/src/__tests__/markdown-list-items";
import type {} from "../web/src/features/doc/editor";
import { createIssue, createProject, getArtifactText } from "./api";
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

const SHAPE_PLACES = ["item", "outer", "paragraph"] as const;

type ShapePlace = (typeof SHAPE_PLACES)[number];

const BLOCK_PLACES = ["heading", "middle", "cell", "code"] as const;

type BlockPlace = (typeof BLOCK_PLACES)[number];

const STRONG: Record<ShapePlace, string> = {
  item: "- **Zed**Bravo",
  outer: "- **Zed**\n  - Bravo",
  paragraph: "Alpha **Zed**Bravo",
};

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

const BLOCKS: Record<BlockPlace, readonly string[]> = {
  cell: ["cell: Head", "cell: AlphaZed More"],
  code: ["code: AlphaZed\nMore"],
  heading: ["heading 0: AlphaZed", "paragraph 0: More"],
  middle: ["heading 0: AlphaZed", "heading 0: MoreBravo"],
};

const HEADING_MARKDOWN: Partial<Record<Place, readonly string[]>> = {
  heading: ["# AlphaZed", "More"],
  middle: ["# AlphaZed", "# MoreBravo"],
};

const TYPIST = "human:alice";

type Run = [string, string | null];

type Authorship = Run[][];

function typed(text: string): Run {
  return [text, TYPIST];
}

function unmarked(text: string): Run {
  return [text, null];
}

const BLOCK_AUTHORSHIP: Partial<Record<BlockPlace, Authorship>> = {
  heading: [[unmarked("Case 1.")], [unmarked("Alpha"), typed("Zed")], [typed("More")]],
  middle: [
    [unmarked("Case 1.")],
    [unmarked("Alpha"), typed("Zed")],
    [typed("More"), unmarked("Bravo")],
  ],
};

function copies(markdown: string): string[] {
  return markdown
    .split(/^Case \d\.\n/m)
    .slice(1)
    .map((copy) => copy.replace(/^\n+|\n+$/g, ""));
}

function wordsOf(node: MarkdownNode): string {
  if (node.type === "break") return "\n";
  if (node.value !== undefined) return node.value;
  return (node.children ?? []).map(wordsOf).join("");
}

function markedWords(markdown: string): string {
  const words = (node: MarkdownNode): string => {
    if (node.type === "break") return "\n";
    const inner = node.value ?? (node.children ?? []).map(words).join("");
    return node.type === "strong" ? `<strong>${inner}</strong>` : inner;
  };
  return words(fromMarkdown(markdown));
}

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

async function drawnAuthorship(page: Page): Promise<Authorship> {
  const blocks = await documentEditor(page).locator("p, h1, h2, h3, h4, h5, h6").all();
  return Promise.all(blocks.map((block) => authorship(block)));
}

function documentAuthorship(page: Page): Promise<Authorship> {
  return documentEditor(page).evaluate((dom) => {
    const handle = window.__dispatchEditorHandles?.get(dom);
    if (handle === undefined) throw new Error("the browser check holds no handle for the editor");
    const blocks: Authorship = [];
    handle.view.state.doc.descendants((node) => {
      if (node.type.name !== "paragraph" && node.type.name !== "heading") return true;
      const runs: Run[] = [];
      node.forEach((child) => {
        const text = child.text ?? "";
        if (text === "") return;
        const mark = child.marks.find((each) => each.type.name === "proofAuthored");
        const by = (mark?.attrs.by as string | undefined) ?? null;
        const last = runs.at(-1);
        if (last !== undefined && last[1] === by) last[0] += text;
        else runs.push([text, by]);
      });
      blocks.push(runs);
      return false;
    });
    return blocks;
  });
}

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

async function compose(cdp: CDPSession, words: string): Promise<void> {
  await cdp.send("Input.imeSetComposition", {
    selectionEnd: words.length,
    selectionStart: words.length,
    text: words,
  });
}

function composed(cdp: CDPSession): (words: string) => Promise<void> {
  return async (words) => {
    await compose(cdp, words);
    await cdp.send("Input.insertText", { text: words });
  };
}

function compositionSteps(words: string): string[] {
  const steps: string[] = [];
  for (let end = 1; end < words.length; end += 1) steps.push(words.slice(0, end));
  steps.push(words);
  return steps;
}

function composedInSteps(cdp: CDPSession): (words: string) => Promise<void> {
  return async (words) => {
    for (const step of compositionSteps(words)) await compose(cdp, step);
    await cdp.send("Input.insertText", { text: words });
  };
}

async function expectSavedOver(
  page: Page,
  spec: string,
  select: () => Promise<void>,
  words: string,
  expected: string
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
  await page.keyboard.insertText(words);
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
  const oneLineShapes = SHAPES.filter((shape) => !shape.includes("\n"));
  const oneLineExpected = WHOLE[place].filter((_, index) => !SHAPES[index].includes("\n"));

  // SLOW(>=2s): Opens a real spec, puts each shape in, and reads the Markdown the server saves.
  test(`words put in as one inserted text ${name} keep every character @firefox @webkit`, async ({
    browserName,
    page,
  }) => {
    const firefox = browserName === "firefox";
    await expectSaved(
      page,
      place,
      firefox ? oneLineShapes : SHAPES,
      (words) => page.keyboard.insertText(words),
      firefox ? oneLineExpected : WHOLE[place]
    );
  });

  // SLOW(>=2s): Opens a real spec, composes seven shapes, and reads the Markdown the server saves.
  test(`words with no line break an input method composes ${name} keep every character`, async ({
    page,
  }) => {
    const cdp = await page.context().newCDPSession(page);
    await expectSaved(page, place, oneLineShapes, composed(cdp), oneLineExpected);
  });

  // SLOW(>=2s): Opens a real spec, composes seven shapes, and reads the Markdown the server saves.
  test(`words with no line break an input method composes one character more at each step ${name} keep every character`, async ({
    page,
  }) => {
    const cdp = await page.context().newCDPSession(page);
    await expectSaved(page, place, oneLineShapes, composedInSteps(cdp), oneLineExpected);
  });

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

for (const place of BLOCK_PLACES) {
  const { name } = PLACES[place];
  const authored = BLOCK_AUTHORSHIP[place];

  // SLOW(>=2s): Opens a real spec, puts the text in, and reads the Markdown the server saves.
  test(`words with a line break put in as one inserted text ${name} keep every word @webkit`, async ({
    page,
  }) => {
    await expectSaved(page, place, ["Zed\nMore"], (words) => page.keyboard.insertText(words), [
      BLOCKS[place],
    ]);
    if (authored !== undefined) await expectAuthorship(page, authored, "the words");
  });
}

// SLOW(>=2s): Opens a real spec, puts the text in, and reads the Markdown the server saves.
test("**Zed** and a line break put in as one inserted text keep the delimiters as typed text @webkit", async ({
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

for (const shape of ["x **Zed**", "**Zed**More"]) {
  const expected = [`Alpha ${shape}Bravo`];

  // SLOW(>=2s): Opens a real spec, puts the text in, and reads the Markdown the server saves.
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

for (const suffix of ["", "y"]) {
  const selected = `x Old${suffix}`;
  const words = `x **Zed**${suffix}`;
  const paragraph = `Alpha ${words}Bravo`;
  // SLOW(>=2s): Opens a real spec, replaces selected text, and reads live and saved documents.
  test(`a whole input with a shared selected prefix${suffix ? " and suffix" : ""} keeps literal delimiters @firefox @webkit`, async ({
    page,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({
      project: "CORE",
      spec: `Alpha ${selected}Bravo\n`,
      title: `Whole input over a shared prefix${suffix ? " and suffix" : ""}`,
    });
    const saved = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
    const before = await saved();
    await openSpec(page, issue.key, "Alpha");
    const editor = documentEditor(page);
    await selectTextIn(page, editor, selected);
    try {
      await page.keyboard.insertText(words);
      await expect
        .poll(async () => markedWords(await saved()), "the saved whole input stays literal")
        .toBe(paragraph);
      await expect(editor.locator("p")).toHaveText([paragraph]);
      await expect(editor.locator("strong")).toHaveCount(0);
    } finally {
      await test.info().attach("markdown shared-prefix input.json", {
        body: JSON.stringify(
          {
            before,
            after: await saved(),
            selected,
            words,
            drawn: await drawnParagraphs(editor),
            strong: await documentTexts(editor.locator("strong")),
          },
          null,
          2
        ),
        contentType: "application/json",
      });
    }
  });
}

// SLOW(>=2s): Opens a real spec, puts the text in, and reads the Markdown the server saves.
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

// SLOW(>=2s): Opens a real spec, puts the text in, and reads the Markdown the server saves.
test("words with a line break put in as one inserted text over a selection across two paragraphs keep the line break @webkit", async ({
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
test("words with a line break put in as one inserted text over the whole document keep the line break @webkit", async ({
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

interface SelectionBounds {
  anchor: number | null;
  head: number | null;
  text: string;
}

function selectionBounds(editor: Locator): Promise<SelectionBounds> {
  return editor.evaluate((root) => {
    const nodes: Text[] = [];
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      if (node.parentElement?.isContentEditable === true) nodes.push(node as Text);
    }
    const offsetOf = (node: Node | null, offset: number): number | null => {
      if (node === null || !root.contains(node)) return null;
      const point = document.createRange();
      point.setStart(node, offset);
      let at = 0;
      for (const text of nodes) {
        if (text === node) return at + offset;
        if (point.comparePoint(text, text.length) <= 0) at += text.length;
      }
      return at;
    };
    const selection = window.getSelection();
    return {
      anchor: offsetOf(selection?.anchorNode ?? null, selection?.anchorOffset ?? 0),
      head: offsetOf(selection?.focusNode ?? null, selection?.focusOffset ?? 0),
      text: nodes.map((text) => text.data).join(""),
    };
  });
}

interface ComposedSelection {
  authored: Run[];
  name: string;
  paragraph: string;
  select: (page: Page) => Promise<void>;
  selected: { anchor: number; head: number };
}

const COMPOSED_SELECTIONS: ComposedSelection[] = [
  {
    authored: [unmarked("Al"), typed("Zed"), unmarked("vo")],
    name: "over a selection from Al|pha to Bra|vo",
    paragraph: "AlZedvo",
    select: (page) => selectTextIn(page, documentEditor(page), "phaBra"),
    selected: { anchor: 2, head: 8 },
  },
  {
    authored: [typed("Zed")],
    name: "over the whole document",
    paragraph: "Zed",
    select: async (page) => {
      await placeCaret(page, "after", "Alpha");
      await page.keyboard.press("ControlOrMeta+a");
    },
    selected: { anchor: 0, head: 10 },
  },
];

async function recordCompositions(page: Page): Promise<() => Promise<[string, string][]>> {
  const log = await page.evaluateHandle(() => {
    const events: [string, string][] = [];
    for (const type of ["compositionstart", "compositionupdate", "compositionend"]) {
      document.addEventListener(
        type,
        (event) => events.push([type, event instanceof CompositionEvent ? event.data : ""]),
        true
      );
    }
    return events;
  });
  return () => log.jsonValue();
}

async function expectComposedOver(
  page: Page,
  selection: ComposedSelection,
  steps: readonly string[]
): Promise<void> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "Alpha\n\nBravo\n",
    title: "Zed composed over a selection",
  });
  const saved = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
  const editor = documentEditor(page);
  const caret = selection.paragraph.indexOf("Zed") + "Zed".length;
  const before = await saved();
  const sent: [string, string][] = [];
  let selected: SelectionBounds | undefined;
  let drawn: string[] = [];
  let bounds: SelectionBounds | undefined;
  let authored: Authorship = [];
  let markdown = before;
  let events: [string, string][] = [];
  try {
    expect(blocksOf(before), "the Markdown the server saves for the seed").toEqual([
      "paragraph 0: Alpha",
      "paragraph 0: Bravo",
    ]);
    await openSpec(page, issue.key, "Bravo");
    await selection.select(page);
    await expect
      .poll(async () => {
        selected = await selectionBounds(editor);
        return selected;
      }, "the selection the composition replaces")
      .toEqual({ text: "AlphaBravo", ...selection.selected });
    const compositions = await recordCompositions(page);
    const cdp = await page.context().newCDPSession(page);
    for (const step of steps) {
      await compose(cdp, step);
      sent.push(["Input.imeSetComposition", step]);
    }
    await cdp.send("Input.insertText", { text: "Zed" });
    sent.push(["Input.insertText", "Zed"]);
    await expect
      .poll(async () => {
        drawn = await drawnParagraphs(editor);
        return drawn;
      }, "the blocks the editor draws")
      .toEqual([`paragraph 0: ${selection.paragraph}`]);
    await expect
      .poll(async () => {
        bounds = await selectionBounds(editor);
        return bounds;
      }, "the caret after Zed")
      .toEqual({ anchor: caret, head: caret, text: selection.paragraph });
    await expect
      .poll(async () => {
        authored = await drawnAuthorship(page);
        return authored;
      }, "who each character is by")
      .toEqual([selection.authored]);
    await expect
      .poll(async () => {
        markdown = await saved();
        return markdown;
      }, "the Markdown the server saves")
      .toBe(`${selection.paragraph}\n`);
    expect(blocksOf(markdown)).toEqual([`paragraph 0: ${selection.paragraph}`]);
    events = await compositions();
    expect(
      events.filter(([type]) => type === "compositionstart").length,
      "the page's compositionstart events"
    ).toBe(1);
    const updates = events.filter(([type]) => type === "compositionupdate").map(([, data]) => data);
    expect(
      updates.filter((data, index) => data !== updates[index - 1]),
      "the texts of the page's compositionupdate events, each repeat of the one before set aside"
    ).toEqual(steps);
    expect(events[0]?.[0], "the page's first composition event").toBe("compositionstart");
    expect(events.at(-1), "the page's last composition event").toEqual(["compositionend", "Zed"]);
  } finally {
    await test.info().attach("composition over a selection.json", {
      body: JSON.stringify(
        { authored, before, bounds, drawn, events, markdown, selected, sent, steps },
        null,
        2
      ),
      contentType: "application/json",
    });
  }
}

for (const selection of COMPOSED_SELECTIONS) {
  for (const [how, steps] of [
    ["", ["Zed"]],
    [" one character more at each step", compositionSteps("Zed")],
  ] as const) {
    // SLOW(>=2s): Opens a real spec, composes over a selection, and reads what the page draws and
    test(`Zed an input method composes${how} ${selection.name} leaves one paragraph ${selection.paragraph}, each composed character typed`, async ({
      page,
    }) => {
      await expectComposedOver(page, selection, steps);
    });
  }
}

async function expectWhatEnterGives(page: Page): Promise<void> {
  const words = "Zed\n";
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
  const whole = await saved("Words put in whole", () => page.keyboard.insertText(words));
  await test.info().attach("markdown paragraph end.json", {
    body: JSON.stringify({ before, enter, whole }, null, 2),
    contentType: "application/json",
  });
  expect(whole).toBe(enter);
  expect(whole).not.toContain("AlphaZed\\");
}

// SLOW(>=2s): Opens two real specs, puts the text in and types the keys, and reads what the server
test("words that end in a line break put in as one inserted text at the end of a paragraph give what Zed and Enter give @webkit", async ({
  page,
}) => {
  await expectWhatEnterGives(page);
});

async function expectDelimitersBeforeEnter(page: Page): Promise<void> {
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
    await page.keyboard.insertText("**Zed**\n");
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

// SLOW(>=2s): Opens a real spec, puts the text in, and reads what the page draws and the server
test("**Zed** and a line break put in as one inserted text at the end of a paragraph keep the delimiters as typed text before the block Enter makes @webkit", async ({
  page,
}) => {
  await expectDelimitersBeforeEnter(page);
});

async function expectWhatTheKeysGive(
  page: Page,
  spec: string,
  words: string,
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
  await page.keyboard.insertText(words);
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

const BLOCK_ENDS = [
  { name: "at the end of a list item", spec: "- Alpha\n\nOther\n" },
  { name: "at the end of a quote", spec: "> Alpha\n\nOther\n" },
] as const;

for (const { name, spec } of BLOCK_ENDS) {
  // SLOW(>=2s): Opens two real specs, puts the text in and types the keys, and reads what the
  test(`words that end in two line breaks put in as one inserted text ${name} give what Zed, Enter and Enter give @webkit`, async ({
    page,
  }) => {
    await expectWhatTheKeysGive(page, spec, "Zed\n\n", ["Zed", "Enter", "Enter"]);
  });
}

// SLOW(>=2s): Opens two real specs, puts the text in and types the keys, and reads what the server
test(`words that end in a line break put in as one inserted text ${PLACES.outer.name} give what Zed and Enter give @webkit`, async ({
  page,
}) => {
  await expectWhatTheKeysGive(page, "- - Bravo\n\nOther\n", "Zed\n", ["Zed", "Enter"], () =>
    caretIn(page, "outer", 0)
  );
});

interface Reading {
  drawn: Record<"composer" | "peer", string[]>;
  markdown: string;
}

async function drawnBlocks(page: Page): Promise<string[]> {
  const editor = documentEditor(page);
  const code = await documentTexts(editor.locator("pre.proof-code-block-pre > code"));
  return [...(await drawnParagraphs(editor)), ...code.map((text) => `code: ${text}`)];
}

function hardBreaksIn(markdown: string): number {
  let breaks = 0;
  const visit = (node: MarkdownNode): void => {
    if (node.type === "break") breaks += 1;
    for (const child of node.children ?? []) visit(child);
  };
  visit(fromMarkdown(markdown));
  return breaks;
}

async function expectBothEditorsShow(
  editors: Record<"composer" | "peer", Page>,
  saved: () => Promise<string>,
  reading: Reading,
  expected: string
): Promise<void> {
  await expect
    .poll(async () => {
      reading.markdown = await saved();
      return reading.markdown;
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

const TYPED_BREAKS = ["Enter", "Shift+Enter"] as const;

async function expectKeysThenDeletionAndUndo(
  page: Page,
  peer: Page,
  key: (typeof TYPED_BREAKS)[number]
): Promise<void> {
  await page.clock.install();
  await page.clock.setFixedTime(Date.now());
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
  const expectStep = async (
    reading: Reading,
    step: string,
    shows: (markdown: string) => boolean
  ): Promise<void> => {
    await expect.poll(async () => shows(await saved()), `the server saves ${step}`).toBe(true);
    const markdown = await settledValue(`the Markdown the server saves once ${step}`, saved);
    await expectBothEditorsShow(editors, saved, reading, markdown);
  };
  try {
    expect(blocksOf(before), "the Markdown the server saves for the seed").toEqual(seed);
    await Promise.all([openSpec(page, issue.key, "Bravo"), openSpec(peer, issue.key, "Bravo")]);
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

for (const key of TYPED_BREAKS) {
  // SLOW(>=2s): Opens a spec in two pages, types the keys, deletes in the other page, undoes once,
  test(`Zed, ${key} and More typed key by key inside a paragraph, then Bra deleted in another editor, then one undo, read in both editors after each step`, async ({
    context,
    page,
  }) => {
    await expectKeysThenDeletionAndUndo(page, await context.newPage(), key);
  });
}

interface SelectedInputPlace {
  left: string;
  name: string;
  right: string;
  seed: string;
  select: (page: Page) => Promise<void>;
  selected: { anchor: number; head: number };
}

const INSERTED_PLACES: SelectedInputPlace[] = COMPOSED_SELECTIONS.map((selection) => {
  const [left, right] = selection.paragraph.split("Zed");
  return { ...selection, left, right, seed: "Alpha\n\nBravo\n" };
});

const INSIDE_ALPHA: SelectedInputPlace = {
  left: "Al",
  name: "over pha inside Alpha",
  right: "",
  seed: "Alpha\n",
  select: (page) => selectTextIn(page, documentEditor(page), "pha"),
  selected: { anchor: 2, head: 5 },
};

interface SelectionInputRead {
  authored: Authorship;
  bounds: SelectionBounds;
  documents?: Record<"composer" | "peer", Authorship>;
  drawn: string[];
  peerAuthored?: Authorship;
  strong: string[];
}

async function expectSelectionInput(
  page: Page,
  place: SelectedInputPlace,
  words: string,
  how: "insert" | "keys" | readonly string[]
): Promise<void> {
  const issue = await createIssue({
    project: "CORE",
    spec: place.seed,
    title: how === "keys" ? "Typed reference" : "Text put in over a selection",
  });
  const saved = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
  const before = await saved();
  const editor = documentEditor(page);
  const seedAuthorship = place.seed
    .trim()
    .split("\n\n")
    .map((paragraph) => [unmarked(paragraph)]);
  const peer = typeof how === "string" ? undefined : await page.context().newPage();
  // PROBE (scratch only): which of close and crash ends the second page, and when, so a failing
  // read of it says whether the page was closed cleanly or the renderer died.
  const startedAt = Date.now();
  const since = (): string => `${((Date.now() - startedAt) / 1000).toFixed(1)}s`;
  if (peer !== undefined) {
    peer.on("close", () => {
      // eslint-disable-next-line no-console
      console.log(`PROBE-PEER close at ${since()}`);
    });
    peer.on("crash", () => {
      // eslint-disable-next-line no-console
      console.log(`PROBE-PEER crash at ${since()}`);
    });
    page.on("close", () => {
      // eslint-disable-next-line no-console
      console.log(`PROBE-PAGE close at ${since()}`);
    });
    page.on("crash", () => {
      // eslint-disable-next-line no-console
      console.log(`PROBE-PAGE crash at ${since()}`);
    });
  }
  const reads: { label: string; live: SelectionInputRead }[] = [];
  let markdown = before;
  let events: [string, string][] = [];
  const read = async (
    label: string,
    text: string,
    { bold = false, composing = false } = {}
  ): Promise<void> => {
    const paragraph = place.left + text + place.right;
    const at = place.left.length + text.length;
    const authored: Authorship = [
      [
        ...(place.left ? [unmarked(place.left)] : []),
        typed(text),
        ...(place.right ? [unmarked(place.right)] : []),
      ],
    ];
    const expected: Partial<SelectionInputRead> = {
      bounds: { anchor: at, head: at, text: paragraph },
      drawn: [`paragraph 0: ${paragraph}`],
      strong: bold ? [text] : [],
    };
    if (!composing) expected.authored = authored;
    if (peer !== undefined) {
      expected.documents = { composer: authored, peer: authored };
      if (!composing) expected.peerAuthored = authored;
    }
    let live: SelectionInputRead | undefined;
    try {
      await expect
        .poll(async () => {
          // PROBE (scratch only): name the read that throws, so a poll that never produces a
          // value says which of its reads failed instead of timing out silently.
          const step = async <T>(name: string, read: () => Promise<T>): Promise<T> => {
            try {
              return await read();
            } catch (error) {
              // eslint-disable-next-line no-console
              console.log(
                `PROBE-ERR ${label} :: ${name} :: at ${since()} :: peerClosed=${peer === undefined ? "n/a" : peer.isClosed()} pageClosed=${page.isClosed()} :: ${error instanceof Error ? error.message.split("\n")[0] : String(error)}`
              );
              throw error;
            }
          };
          const reading: SelectionInputRead = {
            authored: await step("drawnAuthorship(page)", () => drawnAuthorship(page)),
            bounds: await step("selectionBounds", () => selectionBounds(editor)),
            drawn: await step("drawnParagraphs", () => drawnParagraphs(editor)),
            strong: await step("strong", () => documentTexts(editor.locator("strong"))),
          };
          if (peer !== undefined) {
            reading.documents = {
              composer: await step("documentAuthorship(page)", () => documentAuthorship(page)),
              peer: await step("documentAuthorship(peer)", () => documentAuthorship(peer)),
            };
            reading.peerAuthored = await step("drawnAuthorship(peer)", () => drawnAuthorship(peer));
          }
          live = reading;
          // PROBE (scratch only, LINUX-3408/W14): log each field and whether it matches, every
          // attempt, so a timeout names the stuck field and its value instead of hiding it in a
          // combined toEqual.
          {
            const fields = composing
              ? (["bounds", "documents", "drawn", "strong"] as const)
              : (["authored", "bounds", "documents", "drawn", "strong", "peerAuthored"] as const);
            const diff: Record<string, { ok: boolean; got: unknown; want: unknown }> = {};
            for (const field of fields) {
              const got = (reading as Record<string, unknown>)[field];
              const want = (expected as Record<string, unknown>)[field];
              if (want === undefined && got === undefined) continue;
              diff[field] = { ok: JSON.stringify(got) === JSON.stringify(want), got, want };
            }
            // eslint-disable-next-line no-console
            console.log(`PROBE ${label} :: ${JSON.stringify(diff)}`);
          }
          if (!composing) return reading;
          const { bounds, documents, drawn, strong } = reading;
          return { bounds, documents, drawn, strong };
        }, label)
        .toEqual(expected);
    } finally {
      if (live !== undefined) reads.push({ label, live });
    }
  };
  try {
    expect(before, "the saved seed").toBe(place.seed);
    const seedText = place.seed.includes("Bravo") ? "Bravo" : "Alpha";
    if (peer === undefined) await openSpec(page, issue.key, seedText);
    else {
      for (const each of [page, peer]) {
        await each.addInitScript(() => {
          window.__dispatchEditorHandles = new WeakMap();
        });
      }
      await Promise.all([openSpec(page, issue.key, seedText), openSpec(peer, issue.key, seedText)]);
      for (const each of [page, peer]) {
        await expect
          .poll(
            () =>
              documentEditor(each).evaluate(
                (dom) => window.__dispatchEditorHandles?.has(dom) === true
              ),
            "the document editor's handle"
          )
          .toBe(true);
      }
      await expect
        .poll(() => drawnParagraphs(documentEditor(peer)), "the blocks the second editor draws")
        .toEqual(blocksOf(before));
      await expect
        .poll(
          async () => ({
            composer: await documentAuthorship(page),
            peer: await documentAuthorship(peer),
          }),
          "who each character of each editor's document is by before the input"
        )
        .toEqual({ composer: seedAuthorship, peer: seedAuthorship });
    }
    await expect.poll(() => drawnParagraphs(editor)).toEqual(blocksOf(before));
    await place.select(page);
    await expect
      .poll(() => selectionBounds(editor), "the range the input replaces")
      .toEqual({
        ...place.selected,
        text: place.seed.replace(/\n/g, ""),
      });
    const bold = place.left === "" && words === "**Zed**";
    const text = bold ? "Zed" : words;
    if (how === "insert") await page.keyboard.insertText(words);
    else if (how === "keys") await page.keyboard.type(words);
    else {
      const compositions = await recordCompositions(page);
      const cdp = await page.context().newCDPSession(page);
      for (const step of how) {
        await compose(cdp, step);
        await read(`after composition update ${JSON.stringify(step)}`, step, { composing: true });
      }
      await cdp.send("Input.insertText", { text: words });
      events = await compositions();
    }
    await read("after the input commits", text, { bold });
    const paragraph = place.left + text + place.right;
    const expected = bold ? "**Zed**\n" : `${paragraph.replace(/\*/g, "\\*")}\n`;
    await expect
      .poll(async () => {
        markdown = await saved();
        return markdown;
      }, "the saved Markdown")
      .toBe(expected);
    if (how === "insert") {
      await page.keyboard.press("ControlOrMeta+z");
      await expect
        .poll(() => drawnParagraphs(editor), "one Undo restores the blocks")
        .toEqual(blocksOf(before));
      await expectAuthorship(page, seedAuthorship, "after one Undo");
      await expect.poll(() => documentTexts(editor.locator("strong"))).toEqual([]);
      await expect.poll(saved, "one Undo restores the saved document").toBe(before);
    }
  } finally {
    try {
      await test.info().attach("selection input.json", {
        body: JSON.stringify({ before, events, how, markdown, reads, words }, null, 2),
        contentType: "application/json",
      });
    } finally {
      await peer?.close();
    }
  }
}

for (const place of INSERTED_PLACES) {
  for (const words of ["Zed", "**Zed**"]) {
    // SLOW(>=2s): Opens a real spec, inserts over a selection, reads live and saved marks, then undoes.
    test(`${words} inserted ${place.name} keeps every character and its marks, then one Undo restores the document @firefox @webkit`, async ({
      page,
    }) => {
      await createProject({ key: "CORE", name: "Core" });
      await expectSelectionInput(page, place, words, "insert");
      if (place.left !== "") await expectSelectionInput(page, place, words, "keys");
    });
  }
}

for (const [place, words] of [
  ...INSERTED_PLACES.map((place) => [place, place.left === "" ? "Alo" : "phZ"] as const),
  [INSIDE_ALPHA, "pa"],
] as const) {
  // SLOW(>=2s): Opens a real spec, inserts over a selection, reads live and saved marks, then undoes.
  test(`${words} inserted ${place.name} leaves every inserted character the typist's @firefox @webkit`, async ({
    page,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    await expectSelectionInput(page, place, words, "insert");
  });

  for (const [name, updates] of [
    ["in one update", [words]],
    ["one character more at each update", compositionSteps(words)],
  ] as const) {
    // PROBE (scratch only): the stepwise rows are the ones that fail about one run in four, so
    // each runs several times in one Job to catch the failure with the per-read log.
    const copies = name === "one character more at each update" ? 6 : 1;
    for (let copy = 1; copy <= copies; copy += 1) {
      const suffix = copies === 1 ? "" : ` (copy ${copy})`;
      // SLOW(>=2s): Opens a real spec in two pages, composes natively in one, reads both documents
      test(`${words} composed ${name} ${place.name} leaves every composed character the typist's${suffix}`, async ({
        page,
      }) => {
        await createProject({ key: "CORE", name: "Core" });
        await expectSelectionInput(page, place, words, updates);
      });
    }
  }
}

// SLOW(>=2s): Opens a real spec, types two keys over a selection, and reads live and saved marks.
test("pa typed key by key over pha inside Alpha leaves both characters the typist's, as before @firefox @webkit", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  await expectSelectionInput(page, INSIDE_ALPHA, "pa", "keys");
});
