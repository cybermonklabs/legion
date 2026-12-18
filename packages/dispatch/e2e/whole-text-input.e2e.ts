/**
 * The document editor keeps every character of words that arrive in one piece: one text the
 * browser inserts, as an input method's commit, autocorrect or dictation does, or an input
 * method's composition whose text holds no line break. Where an input rule matches the whole text,
 * its delimiters go and its words stay under the mark, as the same keys typed one by one leave
 * them; where none does, the text stays as it came. A line break in one inserted text is a hard
 * break in a paragraph, a line feed in a code block's text, the end of a heading with the words
 * after it in a new paragraph, and a space in a table cell. No input rule runs on a text that
 * holds one. Where a line break does what Enter does, in a heading and at the end of a paragraph,
 * it makes the blocks Enter makes there, and each character the words leave carries the typist's
 * authorship mark, as each key typed leaves it. Keys typed one by one run the input rules at each
 * key, and a paste of the words as plain text is read as Markdown. The editor's
 * input rules read a text that arrives in one piece whole through the patch of `@milkdown/prose`
 * (packages/proof-editor/docs/upstream.md), and packages/proof-editor/src/whole-text-input.ts puts
 * in an inserted text that holds a line break.
 *
 * Most rows put their word shapes into as many copies of one place in one document, each copy
 * after a paragraph `Case <n>.`, and read the Markdown the server saves for each copy. The rows of a
 * selection across blocks put the words in, or compose `Zed`, over a selection of a document of two
 * paragraphs; the composing ones also read where the editor's selection stands before and after,
 * and who each character is by. The rows that compose over a selection and read each update also
 * open the spec in a second page, which only watches, and read who each character of both
 * editors' documents is by after each update. The rows of a line break that does what Enter does
 * also read who each character an editor draws is by, which the Markdown never holds
 * (authored-input-rules.e2e.ts), and most of them compare the document with the one the same keys
 * leave. The two-editor rows of typed keys type `Zed`, Enter or Shift+Enter, and `More` key by
 * key, then delete `Bra` in the other editor and undo once in the typing editor. They attach
 * what each step leaves rather than assert it. Both read the document's blocks, as the server
 * saves them and as each editor draws them.
 *
 * Firefox sends text with a line break through `keyboard.insertText` as one composition. These
 * rows cover compositions with no line break, so line-break inserts run only in Chromium and
 * WebKit. Firefox's inserted-text shape rows use the seven shapes with no line break.
 *
 * @stack real the words go into the live editor of a spec, and the Go server saves its Markdown
 */

import { fromMarkdown } from "mdast-util-from-markdown";
import { gfmTableFromMarkdown } from "mdast-util-gfm-table";
import { gfmTable } from "micromark-extension-gfm-table";

import type { MarkdownNode } from "../web/src/__tests__/markdown-list-items";
import type {} from "../web/src/features/doc/editor";
import { getArtifactText } from "./api";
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
import {
  type BlockSeed,
  type CDPSession,
  expect,
  type Locator,
  type Page,
  type SeededIds,
  test,
} from "./test";

/** An issue a row reads, as its seed made it: its key, its spec's id and the Markdown the server
 *  saved for the spec. */
interface SeededIssue {
  readonly title: string;
  readonly key: string;
  readonly primary_artifact_id: string;
  readonly markdown: string;
}

/** An issue a row reads: the Markdown of its spec, and its title. */
interface WantedIssue {
  readonly spec: string;
  readonly title: string;
}

/** How many of the seed's issues go in at once (`issuesSeed`). */
const SEED_LANES = 8;

/** The issues of every row of this file, each of its spec and title, in the project CORE: one
 *  seeded state, which each row reads a fresh copy of (`blockState`, e2e/test.ts). */
function issuesSeed(
  issues: readonly WantedIssue[]
): BlockSeed<{ readonly issues: readonly SeededIssue[] }> {
  return {
    name: "whole-text-input issues",
    params: { issues },
    run: async (api) => {
      await api.createProject({ key: "CORE", name: "Core" });
      // The issues go in side by side, `SEED_LANES` at a time: one after another they took 3.5 s of
      // the seed in each worker. A row finds its issue by its spec and title, never by its key.
      const made: SeededIssue[] = [];
      let taken = 0;
      const lane = async (): Promise<void> => {
        for (let index = taken++; index < issues.length; index = taken++) {
          const { spec, title } = issues[index];
          // Several issues share a title, which an unforced create refuses as a possible duplicate.
          const issue = await api.createIssue({ force: true, project: "CORE", spec, title });
          const { markdown } = await api.getArtifactText(issue.primary_artifact_id);
          made[index] = {
            key: issue.key,
            markdown,
            primary_artifact_id: issue.primary_artifact_id,
            title,
          };
        }
      };
      await Promise.all(Array.from({ length: SEED_LANES }, lane));
      return { issues: made };
    },
  };
}

// Every row reads issues of the file's one seed, each from a copy of it, since each row writes its
// issues' specs; the rows run in order in one worker of each project, so the state is seeded once
// in each project rather than once in each worker.
test.use({ seededByBlock: true });
test.describe.configure({ mode: "default" });

/** The running row's `blockState`, from which `seededIssues` takes the row's issues. */
let rowState: <Ids extends SeededIds>(seed: BlockSeed<Ids>) => Promise<Ids>;
test.beforeEach(({ blockState }) => {
  rowState = blockState;
});

/** The file's one seed, made once the module has defined every issue a row reads (`fileIssues`). */
let fileSeed: BlockSeed<{ readonly issues: readonly SeededIssue[] }> | undefined;

/** The running row's issues, from a copy of the file's seeded state: a row calls this once, with
 *  every issue it reads, each of which `fileIssues` must list. */
async function seededIssues(...wanted: readonly WantedIssue[]): Promise<readonly SeededIssue[]> {
  fileSeed ??= issuesSeed(fileIssues());
  const seeded = (await rowState(fileSeed)).issues;
  const all = fileSeed.params.issues as readonly WantedIssue[];
  return wanted.map((issue) => {
    const made =
      seeded[all.findIndex((each) => each.spec === issue.spec && each.title === issue.title)];
    if (made === undefined) {
      throw new Error(
        `The file's seed holds no issue titled ${JSON.stringify(issue.title)} with the spec ` +
          `${JSON.stringify(issue.spec)}: add it to fileIssues.`
      );
    }
    return made;
  });
}

/** The spec `expectSaved` reads: one copy of `place`'s block for each of `count` shapes. */
function savedSpec(place: Place, count: number): string {
  const { block } = PLACES[place];
  return Array.from({ length: count }, (_, index) => `Case ${index + 1}.\n\n${block}\n`).join("\n");
}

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

/** The Markdown the server saves for each copy after its shape goes in one piece: every character
 *  stays, a line break in inserted text is a hard break (`\` at a line's end), and only `**Zed**`,
 *  which the strong rule matches whole, loses its delimiters, as the keys typed one by one lose
 *  them (`STRONG`). */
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

/** Who each character of the paragraphs and headings of `page`'s editor's document is by, read
 *  from the ProseMirror document the editor's handle holds, in the runs that `drawnAuthorship`
 *  reads from what the editor draws: each run with the person its `proofAuthored` mark names
 *  (`by`), or null where no such mark covers it. While an input method composes, the editor
 *  draws the composing text without its authorship marks until the commit, and its document
 *  already holds them. The page sets up the registry of editor handles before it loads
 *  (`expectSelectionInput`). */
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
  const { block } = PLACES[place];
  const [issue] = await seededIssues({
    spec: savedSpec(place, shapes.length),
    title: "Words put in whole",
  });
  const saved = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
  const before = issue.markdown;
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

/** The prefixes an input method sets as its words grow. The whole text is the last step. */
function compositionSteps(words: string): string[] {
  const steps: string[] = [];
  for (let end = 1; end < words.length; end += 1) steps.push(words.slice(0, end));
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

/** Opens a spec of `spec`, selects with `select`, puts `words` in, and waits until the server
 *  saves `expected`. Attaches the Markdown the server saved before and after. */
async function expectSavedOver(
  page: Page,
  spec: string,
  select: () => Promise<void>,
  words: string,
  expected: string
): Promise<void> {
  const [issue] = await seededIssues({ spec, title: "Words put in over a selection" });
  await openSpec(page, issue.key, "Bravo");
  const before = issue.markdown;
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
  // The seven shapes that hold no line break, and what the server saves for each put in whole.
  const oneLineShapes = SHAPES.filter((shape) => !shape.includes("\n"));
  const oneLineExpected = WHOLE[place].filter((_, index) => !SHAPES[index].includes("\n"));

  // SLOW(>=2s): Opens a real spec, puts each shape in, and reads the Markdown the server saves.
  // @webkit @firefox: the edit the engine makes for one inserted text, which ProseMirror's input
  // rules read whole. WebKit drops a leading line break unless the editor puts the text in.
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

  // An input method updates its composition at each key, and the result is that of the
  // composition set once.
  // SLOW(>=2s): Opens a real spec, composes seven shapes, and reads the Markdown the server saves.
  test(`words with no line break an input method composes one character more at each step ${name} keep every character`, async ({
    page,
  }) => {
    const cdp = await page.context().newCDPSession(page);
    await expectSaved(page, place, oneLineShapes, composedInSteps(cdp), oneLineExpected);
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
  // @webkit: the edit the engine makes for a text inserted in one piece that holds a line
  // break, as the rows above, in a block where Markdown gives a line break another form.
  test(`words with a line break put in as one inserted text ${name} keep every word @webkit`, async ({
    page,
  }) => {
    await expectSaved(page, place, ["Zed\nMore"], (words) => page.keyboard.insertText(words), [
      BLOCKS[place],
    ]);
    if (authored !== undefined) await expectAuthorship(page, authored, "the words");
  });
}

// A text that holds a line break goes in with no input rule run, even where a rule's pattern could
// cover the whole of it: a build that ran the rules on each line would make `Zed` bold here.
// SLOW(>=2s): Opens a real spec, puts the text in, and reads the Markdown the server saves.
// @webkit: the edit the engine makes for a text inserted in one piece, as the rows above.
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

for (const suffix of ["", "y"]) {
  const selected = `x Old${suffix}`;
  const words = `x **Zed**${suffix}`;
  const paragraph = `Alpha ${words}Bravo`;
  // SLOW(>=2s): Opens a real spec, replaces selected text, and reads live and saved documents.
  // @firefox @webkit: each engine's native one-piece replacement of shared selected text.
  test(`a whole input with a shared selected prefix${suffix ? " and suffix" : ""} keeps literal delimiters @firefox @webkit`, async ({
    page,
  }) => {
    const [issue] = await seededIssues({
      spec: `Alpha ${selected}Bravo\n`,
      title: `Whole input over a shared prefix${suffix ? " and suffix" : ""}`,
    });
    const saved = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
    const before = issue.markdown;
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

// A selection that runs from one paragraph into the next, or over the whole document, ends in
// another text block than it starts in. The text put in over it keeps its line break as a hard
// break in the one paragraph the text lands in, as at a caret: left to the browser, Chromium and
// WebKit split the paragraph at the line break.
// SLOW(>=2s): Opens a real spec, puts the text in, and reads the Markdown the server saves.
// @webkit: the edit the engine makes for a text inserted in one piece over a selection
// that runs across text blocks.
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
// @webkit: the edit the engine makes for a text inserted in one piece over a selection
// that runs across text blocks.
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

/** Where the editor's selection stands: the text a caret can enter, its text nodes read as one
 *  text, as `setEditorRange` in ./editor.ts reads them, and the page selection's anchor and head as
 *  offsets into that text, or null for an end outside the editor. */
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
    // An end inside a text node counts the characters before it there; an end at an element
    // counts every text node that ends at or before it.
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

/** A selection that runs across text blocks of a spec of the paragraphs `Alpha` and `Bravo`: how a
 *  row makes it, its bounds in the editor's text `AlphaBravo` (`selectionBounds`), the one
 *  paragraph `Zed` composed over it leaves, and who each character of that paragraph is by. */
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

/** Starts recording each composition event the page's document receives, in order, with its
 *  `data`, and answers a read of the record. A navigation drops the record. */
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

/**
 * Opens a spec of the paragraphs `Alpha` and `Bravo`, makes `selection`, sets `Zed` as one native
 * composition through `steps`, each a Chrome DevTools `Input.imeSetComposition`, commits it with
 * one `Input.insertText`, and expects the editor to draw the one paragraph the selection leaves
 * with `Zed` in its place, the caret right after `Zed`, every character of `Zed` the typist's and
 * no other character anyone's, and the server to save that paragraph. The selection is read before
 * the composition, and the page's composition events after it: one `compositionstart`, the first;
 * `compositionupdate`s carrying `steps` in order; and the last a `compositionend` carrying `Zed`.
 * Attaches every read.
 */
async function expectComposedOver(
  page: Page,
  selection: ComposedSelection,
  steps: readonly string[]
): Promise<void> {
  const [issue] = await seededIssues({
    spec: "Alpha\n\nBravo\n",
    title: "Zed composed over a selection",
  });
  const saved = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
  const editor = documentEditor(page);
  const caret = selection.paragraph.indexOf("Zed") + "Zed".length;
  const before = issue.markdown;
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
    // Chromium sends one more update as the commit lands, carrying the committed text again, so an
    // update that repeats the one before it is set aside.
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

// A composition started over a selection that runs across text blocks replaces the selection, as
// one inserted text does, whether the input method sets its text once or one character more at
// each step: the blocks the selection ran across become one paragraph that holds `Zed` where the
// selection was, with the caret after it. The text outside the selection stays as it was, under
// no new authorship mark, and each composed character stands once, the typist's. A build that
// puts `Zed` beside the selection, deletes outside it, repeats an update or leaves a composed
// character without the typist's authorship mark fails these rows.
for (const selection of COMPOSED_SELECTIONS) {
  for (const [how, steps] of [
    ["", ["Zed"]],
    [" one character more at each step", compositionSteps("Zed")],
  ] as const) {
    // SLOW(>=2s): Opens a real spec, composes over a selection, and reads what the page draws and
    // the server saves.
    test(`Zed an input method composes${how} ${selection.name} leaves one paragraph ${selection.paragraph}, each composed character typed`, async ({
      page,
    }) => {
      await expectComposedOver(page, selection, steps);
    });
  }
}

/** Puts `Zed` and a line break in as one inserted text at the end of `Alpha`, in a spec of the
 *  paragraphs `Alpha` and `Other`, types `Zed` and Enter there in another such spec, and expects
 *  each editor to draw the paragraphs `AlphaZed`, an empty one and `Other`, with `Zed` the typist's
 *  and the rest no one's, and the server to save the same Markdown for both, with no backslash
 *  after `AlphaZed`. Attaches the Markdown the server saved before and after each input. */
async function expectWhatEnterGives(page: Page): Promise<void> {
  const words = "Zed\n";
  const spec = "Alpha\n\nOther\n";
  const issues = await seededIssues(
    { spec, title: "Zed and Enter" },
    { spec, title: "Words put in whole" }
  );
  const drawn = ["paragraph 0: AlphaZed", "paragraph 0: ", "paragraph 0: Other"];
  const authored: Authorship = [[unmarked("Alpha"), typed("Zed")], [], [unmarked("Other")]];
  const before: Record<string, string> = {};
  const saved = async (title: string, act: () => Promise<void>) => {
    const issue = issues.find((each) => each.title === title);
    if (issue === undefined) throw new Error(`The row seeded no issue titled ${title}`);
    before[title] = issue.markdown;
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

// A line break with nothing of its paragraph after it does what Enter does there, since CommonMark
// reads a hard break at the end of a paragraph as no break. A build that puts a hard break there
// saves `AlphaZed\` and fails this row.
// SLOW(>=2s): Opens two real specs, puts the text in and types the keys, and reads what the server
// saves for each.
// @webkit: the edit the engine makes for a text inserted in one piece that ends in a line
// break, which Chromium splits the paragraph for unless the editor puts the text in.
test("words that end in a line break put in as one inserted text at the end of a paragraph give what Zed and Enter give @webkit", async ({
  page,
}) => {
  await expectWhatEnterGives(page);
});

/** Puts `**Zed**` and a line break in as one inserted text at the end of `Alpha`, in a spec of the
 *  paragraphs `Alpha` and `Other`, and expects the editor to draw `Alpha**Zed**`, its delimiters
 *  typed text, then the empty paragraph Enter makes there (as in `expectWhatEnterGives`) and
 *  `Other`, with each character of `**Zed**` the typist's and the rest no one's, and the server to
 *  save the paragraphs `Alpha**Zed**` and `Other` with no hard break. Attaches the Markdown the
 *  server saved before and after. */
async function expectDelimitersBeforeEnter(page: Page): Promise<void> {
  const [issue] = await seededIssues({
    spec: "Alpha\n\nOther\n",
    title: "Delimiters before a line break",
  });
  const saved = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
  const seed = ["paragraph 0: Alpha", "paragraph 0: Other"];
  const drawn = ["paragraph 0: Alpha**Zed**", "paragraph 0: ", "paragraph 0: Other"];
  const authored: Authorship = [[unmarked("Alpha"), typed("**Zed**")], [], [unmarked("Other")]];
  const blocks = ["paragraph 0: Alpha**Zed**", "paragraph 0: Other"];
  const before = issue.markdown;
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

// The line break at the end of `**Zed**` does what Enter does there, and still no input rule runs
// on the text that holds it: `Alpha**Zed**` keeps its delimiters as typed text, each the typist's,
// before the empty paragraph Enter makes. A build that runs the typed keys' input rules where a
// line break does what Enter does makes `Zed` bold here, and one that leaves a character of the
// words without the typist's authorship mark fails this row too.
// SLOW(>=2s): Opens a real spec, puts the text in, and reads what the page draws and the server
// saves.
// @webkit: the edit the engine makes for a text inserted in one piece that ends in a line
// break, which Chromium splits the paragraph for unless the editor puts the text in.
test("**Zed** and a line break put in as one inserted text at the end of a paragraph keep the delimiters as typed text before the block Enter makes @webkit", async ({
  page,
}) => {
  await expectDelimitersBeforeEnter(page);
});

/** Puts `words` in as one inserted text in a spec of `spec`, where `caret` puts the caret, by
 *  default at the end of `Alpha`, presses `keys` there in another such spec, and expects both
 *  editors to draw the same paragraphs, each character in them by the same person, and the server
 *  to save the same Markdown for both. The keys leave the typist's authorship mark on each
 *  character they type and on no other. Attaches the Markdown the server saved before and after
 *  each input. */
async function expectWhatTheKeysGive(
  page: Page,
  spec: string,
  words: string,
  keys: readonly string[],
  caret: () => Promise<void> = () => placeCaret(page, "after", "Alpha")
): Promise<void> {
  const issues = await seededIssues(
    { spec, title: "The keys" },
    { spec, title: "Words put in whole" }
  );
  const before: Record<string, string> = {};
  const open = async (title: string) => {
    const issue = issues.find((each) => each.title === title);
    if (issue === undefined) throw new Error(`The row seeded no issue titled ${title}`);
    before[title] = issue.markdown;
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
  // @webkit: the edit the engine makes for a text inserted in one piece that ends in line
  // breaks, which Chromium splits the block for unless the editor puts the text in.
  test(`words that end in two line breaks put in as one inserted text ${name} give what Zed, Enter and Enter give @webkit`, async ({
    page,
  }) => {
    await expectWhatTheKeysGive(page, spec, "Zed\n\n", ["Zed", "Enter", "Enter"]);
  });
}

// A line break with nothing of its paragraph after it does what Enter does in the empty outer item
// of `- - Bravo` too, though the inner item follows it there, and `Zed` is the typist's, as the
// keys leave it. A build that puts a hard break there, or one that leaves a character of the words
// without the typist's authorship mark, fails this row.
// SLOW(>=2s): Opens two real specs, puts the text in and types the keys, and reads what the server
// saves for each.
// @webkit: the edit the engine makes for a text inserted in one piece that ends in a line
// break, which Chromium splits the block for unless the editor puts the text in.
test(`words that end in a line break put in as one inserted text ${PLACES.outer.name} give what Zed and Enter give @webkit`, async ({
  page,
}) => {
  await expectWhatTheKeysGive(page, "- - Bravo\n\nOther\n", "Zed\n", ["Zed", "Enter"], () =>
    caretIn(page, "outer", 0)
  );
});

/** What the server saves and each page draws at one point of a two-editor row below: the
 *  Markdown, and the blocks each page draws, the typing editor's and the other editor's. */
interface Reading {
  drawn: Record<"composer" | "peer", string[]>;
  markdown: string;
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

/** Waits until the server saves `expected` (`saved` reads the Markdown), then until both of
 *  `editors` draw what the server saves, and keeps what each read in `reading`. */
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
 *  that holds `key`. Date stays fixed from before the page loads, so the typed keys fall in one
 *  capture window of Yjs's on every run and every build. Timers and animation frames keep running. */
async function expectKeysThenDeletionAndUndo(
  page: Page,
  peer: Page,
  key: (typeof TYPED_BREAKS)[number]
): Promise<void> {
  // lib0 binds Date.now at module load, so both editors share this clock before either loads.
  await page.clock.install();
  await page.clock.setFixedTime(Date.now());
  const [issue] = await seededIssues({
    spec: "Alpha Bravo\n",
    title: "Keys typed, then another editor's deletion",
  });
  const saved = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
  const seed = ["paragraph 0: Alpha Bravo"];
  const keys = ["Zed", key, "More"];
  const before = issue.markdown;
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
    await expectBothEditorsShow(editors, saved, reading, markdown);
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

// `Zed`, then Enter or the hard break Shift+Enter makes (`TYPED_BREAKS`), then `More`, before
// `Bravo`; then the other editor's deletion of `Bra`, then one undo. What keys typed one by one
// leave is no part of what the patch of `@milkdown/prose` or whole-text-input.ts changes, so these
// rows assert none of it, only that each step reaches the server and both pages and that both pages
// draw what the server saves. Each attaches what every step leaves, under a name that holds its
// key, for a comparison with the same rows on a build without either.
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

/** A selection of the paragraphs `Alpha` and `Bravo`, or inside `Alpha` alone. The text before
 *  and after it is `left` and `right`; a text inserted or composed there must leave both alone. */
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

/** A live read of a text put in over a selection, including the caret, live bold marks and who
 *  each character is by. Saved Markdown alone cannot say who wrote a character. */
interface SelectionInputRead {
  /** Who each character the typing editor draws is by (`drawnAuthorship`). */
  authored: Authorship;
  bounds: SelectionBounds;
  /** In a composition row, who each character of each editor's document is by
   *  (`documentAuthorship`). */
  documents?: Record<"composer" | "peer", Authorship>;
  drawn: string[];
  /** In a composition row, who each character the second editor draws is by. */
  peerAuthored?: Authorship;
  strong: string[];
}

/** The issue `expectSelectionInput` reads `how` over `place` in. */
function selectionIssue(
  place: SelectedInputPlace,
  how: "insert" | "keys" | readonly string[]
): { readonly spec: string; readonly title: string } {
  return {
    spec: place.seed,
    title: how === "keys" ? "Typed reference" : "Text put in over a selection",
  };
}

/**
 * Puts `words` over `place`'s selection, as one inserted text, keys typed one by one, or a native
 * composition set through the updates `how` then committed. Reads and attaches the live text,
 * blocks, bold marks, authorship and caret after each update and after the commit, and the saved
 * Markdown. One Undo after an inserted text must restore the original document and its marks.
 *
 * A composition row also opens the spec in a second page signed in as the typist, which only
 * watches, and reads both editors' documents through their handles (`documentAuthorship`). After
 * each update, both documents must hold every composed character as the typist's. The typing
 * editor draws the composing text without its authorship marks until the commit, so the row
 * attaches what each editor draws of authorship then and does not compare it. After the commit,
 * both documents and what both editors draw must hold the marks.
 */
async function expectSelectionInput(
  page: Page,
  issue: SeededIssue,
  place: SelectedInputPlace,
  words: string,
  how: "insert" | "keys" | readonly string[]
): Promise<void> {
  const saved = async () => (await getArtifactText(issue.primary_artifact_id)).markdown;
  const before = issue.markdown;
  const editor = documentEditor(page);
  // The seed's paragraphs, none of them under an authorship mark.
  const seedAuthorship = place.seed
    .trim()
    .split("\n\n")
    .map((paragraph) => [unmarked(paragraph)]);
  const peer = typeof how === "string" ? undefined : await page.context().newPage();
  const reads: { label: string; live: SelectionInputRead }[] = [];
  let markdown = before;
  let events: [string, string][] = [];
  // Waits until the editors hold `text` put in over the selection, and keeps the last reading.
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
          const reading: SelectionInputRead = {
            authored: await drawnAuthorship(page),
            bounds: await selectionBounds(editor),
            drawn: await drawnParagraphs(editor),
            strong: await documentTexts(editor.locator("strong")),
          };
          if (peer !== undefined) {
            reading.documents = {
              composer: await documentAuthorship(page),
              peer: await documentAuthorship(peer),
            };
            reading.peerAuthored = await drawnAuthorship(peer);
          }
          live = reading;
          // While the input method composes, the typing editor draws the composing text without
          // its authorship marks, so the reading compares the marks of both documents and keeps
          // what each editor draws of them for the attachment only.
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
      // ../web/src/features/doc/editor.ts files each editor's handle, through which
      // `documentAuthorship` reads its document, only where a browser check sets the registry up
      // before the page loads. The editor shows its text before it binds and files its handle.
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
      // The second editor draws the seed, and both documents hold it with no authorship mark, so
      // a reading of an editor or a document that misses its blocks fails here.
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

// A one-line insert across blocks must reach the input rules and the authorship tracker, with the
// selection's exact range, not the smaller range a DOM diff could read. `**Zed**` after `Al` stays
// literal, as typed keys leave it; over the whole document the strong rule makes `Zed` bold.
for (const place of INSERTED_PLACES) {
  for (const words of ["Zed", "**Zed**"]) {
    // SLOW(>=2s): Opens a real spec, inserts over a selection, reads live and saved marks, then undoes.
    // @webkit @firefox: each engine's native one-piece text insertion over a cross-block selection.
    test(`${words} inserted ${place.name} keeps every character and its marks, then one Undo restores the document @firefox @webkit`, async ({
      page,
    }) => {
      const [inserted, typedIn] = await seededIssues(
        selectionIssue(place, "insert"),
        ...(place.left === "" ? [] : [selectionIssue(place, "keys")])
      );
      await expectSelectionInput(page, inserted, place, words, "insert");
      // The first key over the whole document has its own unmarked path, which this insert must
      // not copy. Across paragraphs, the same keys typed one by one must leave the live document
      // and saved Markdown this insert left, which each call holds to the same expectation.
      if (typedIn !== undefined) await expectSelectionInput(page, typedIn, place, words, "keys");
    });
  }
}

// Shared letters belong to the input even where the browser's diff keeps them from the old text.
// The native Chromium rows also cover A/Al/Alo, which the editor's deletion of the whole document
// at compositionstart starts at a caret, and phZ over a selection that ProseMirror's own deletion
// makes a caret there.
for (const [place, words] of [
  ...INSERTED_PLACES.map((place) => [place, place.left === "" ? "Alo" : "phZ"] as const),
  [INSIDE_ALPHA, "pa"],
] as const) {
  // SLOW(>=2s): Opens a real spec, inserts over a selection, reads live and saved marks, then undoes.
  // @webkit @firefox: each engine's native one-piece insertion where old and new text share letters.
  test(`${words} inserted ${place.name} leaves every inserted character the typist's @firefox @webkit`, async ({
    page,
  }) => {
    const [issue] = await seededIssues(selectionIssue(place, "insert"));
    await expectSelectionInput(page, issue, place, words, "insert");
  });

  for (const [name, updates] of [
    ["in one update", [words]],
    ["one character more at each update", compositionSteps(words)],
  ] as const) {
    // A second page opens the spec and only watches. After each update both editors' documents
    // hold every composed character as the typist's, while the typing editor draws the composing
    // text without the mark; after the commit both editors draw it (`expectSelectionInput`).
    // SLOW(>=2s): Opens a real spec in two pages, composes natively in one, reads both documents
    // at each update, then both editors and the saved Markdown after the commit.
    test(`${words} composed ${name} ${place.name} leaves every composed character the typist's`, async ({
      page,
    }) => {
      const [issue] = await seededIssues(selectionIssue(place, updates));
      await expectSelectionInput(page, issue, place, words, updates);
    });
  }
}

// The browser still puts typed keys into one text block; each key's surviving character keeps the
// authorship it had before, also where the first key shares a letter with the selection.
// SLOW(>=2s): Opens a real spec, types two keys over a selection, and reads live and saved marks.
// @webkit @firefox: each engine's native typed-key replacement inside one text block.
test("pa typed key by key over pha inside Alpha leaves both characters the typist's, as before @firefox @webkit", async ({
  page,
}) => {
  const [issue] = await seededIssues(selectionIssue(INSIDE_ALPHA, "keys"));
  await expectSelectionInput(page, issue, INSIDE_ALPHA, "pa", "keys");
});

/** Every issue a row of this file reads (`seededIssues`), which the file's one seed makes: the
 *  issue each helper names, for every place and selection its rows put words in. A row whose issue
 *  is missing here fails, naming it. */
function fileIssues(): readonly WantedIssue[] {
  const shapeCounts = [1, SHAPES.filter((shape) => !shape.includes("\n")).length, SHAPES.length];
  const both = (spec: string, title: string): WantedIssue[] => [
    { spec, title },
    { spec, title: "Words put in whole" },
  ];
  const issues: WantedIssue[] = [
    // expectSaved, at each place and each count of shapes its rows put in.
    ...(Object.keys(PLACES) as Place[]).flatMap((place) =>
      shapeCounts.map((count) => ({ spec: savedSpec(place, count), title: "Words put in whole" }))
    ),
    // expectSavedOver, and the whole inputs over a shared selected prefix and suffix.
    { spec: "Alpha\n\nBravo\n", title: "Words put in over a selection" },
    { spec: "Alpha x OldBravo\n", title: "Whole input over a shared prefix" },
    { spec: "Alpha x OldyBravo\n", title: "Whole input over a shared prefix and suffix" },
    // expectComposedOver, expectWhatEnterGives, expectDelimitersBeforeEnter.
    { spec: "Alpha\n\nBravo\n", title: "Zed composed over a selection" },
    ...both("Alpha\n\nOther\n", "Zed and Enter"),
    { spec: "Alpha\n\nOther\n", title: "Delimiters before a line break" },
    // expectWhatTheKeysGive, at each block end and in the outer item.
    ...[...BLOCK_ENDS.map(({ spec }) => spec), "- - Bravo\n\nOther\n"].flatMap((spec) =>
      both(spec, "The keys")
    ),
    // expectKeysThenDeletionAndUndo.
    { spec: "Alpha Bravo\n", title: "Keys typed, then another editor's deletion" },
    // expectSelectionInput, inserted and typed, at each place of a selection.
    ...[...INSERTED_PLACES, INSIDE_ALPHA].flatMap((place) =>
      (["insert", "keys"] as const).map((how) => selectionIssue(place, how))
    ),
  ];
  const keys = new Set<string>();
  return issues.filter((issue) => {
    const key = JSON.stringify([issue.spec, issue.title]);
    if (keys.has(key)) return false;
    keys.add(key);
    return true;
  });
}
