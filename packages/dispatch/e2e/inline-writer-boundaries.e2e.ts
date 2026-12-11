/** The live editor's writer and a priority's save, held to text and inline marks whose edges stand
 *  beside punctuation or whitespace. CommonMark's flanking rules open or close no delimiter run
 *  beside such a character, so a writer that puts a run there writes literal delimiters and loses
 *  the mark, or moves the character into or out of the run. The shapes are the inventory
 *  `packages/proof-editor/tests/fixtures/inline-unicode-boundaries.json` (a strong, emphasis or
 *  strikethrough mark whose words start or end with U+0009, U+00A0, U+3000 or U+FEFF, or are that
 *  character alone, beside letters, at the paragraph's edges, right after a hard break, or beside
 *  a symbol outside the Basic Multilingual Plane), the corpus files `astral-symbol-run-edges.md`
 *  (a strong, emphasis or strikethrough run whose edge is a symbol outside the Basic Multilingual
 *  Plane right beside a letter), `punctuation-led-strong-after-a-letter.md`,
 *  `strong-beside-words.md`, `strikethrough-on-punctuation-after-a-letter.md` and
 *  `two-spaces-before-strong.md` of `pmdoc/testdata/corpus/`, an authorship span after two
 *  spaces, which the editor makes as a person types, and a strong, emphasis or strikethrough run
 *  whose words start or end with U+000B or U+0085, characters whose numeric reference both readers
 *  decode as U+FFFD, pasted into the editor as HTML, since no Markdown spelling of such a run reads
 *  as that tree in both readers, and two touching strong or emphasis marks that a person types,
 *  each holding the marker it was typed with.
 *
 *  A priority's description is the one page that stores the live editor's `getMarkdown()`
 *  (`web/src/features/priorities/PriorityDescription.tsx`, `save`); the live editor's clipboard
 *  writes `text/plain` through the same serializer, which is how a row that saves nothing reads the
 *  live writer. Each reading is held paragraph by paragraph and softly, so a failing run names
 *  every member that lost its text or its mark, and by which reader.
 *
 *  @stack real the server stores and serves each priority's description, its reader renders the
 *  written Markdown again (`POST /api/v1/markdown/round-trip`), and an issue's document connects
 *  the editor that records who typed what
 */
import { readFileSync } from "node:fs";
import { isDeepStrictEqual } from "node:util";

import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { fixture, type PmdocFixture } from "../web/src/__tests__/pmdoc-fixtures";

import { createPriority, endPriority, listPriorities, markdownRoundTrip } from "./api";
import {
  connectedDot,
  copy,
  copyFrom,
  documentEditor,
  openIssue,
  pasteInto,
  placeCaretAtEnd,
  placeCaretIn,
  selectTextIn,
  typeAtEnd,
} from "./editor";
import { engineDocument, engineDocumentWriting, engineWriting } from "./read-back";
import { type Browser, expect, type Locator, type Page, test } from "./test";
import { withAlice } from "./users";

/** The schema's mark for each mark the inventory names. */
const SCHEMA_MARK = {
  emphasis: "emphasis",
  strikethrough: "strike_through",
  strong: "strong",
} as const;

/** A member of the shared inventory: its name, its mark, its paragraph's text, a hard break as a
 *  line feed, the mark's range [from, to) over that text in code points, and its seed, the
 *  paragraph as Markdown with every character a numeric character reference and the hard break a
 *  backslash before a line feed, which the engine reads as the member. */
interface BoundaryFixture {
  readonly name: string;
  readonly mark: keyof typeof SCHEMA_MARK;
  readonly text: string;
  readonly range: readonly [number, number];
  readonly seed: string;
}

/** The inventory's members, in its order. */
const { fixtures: BOUNDARIES }: { readonly fixtures: readonly BoundaryFixture[] } = JSON.parse(
  readFileSync(
    new URL("../../proof-editor/tests/fixtures/inline-unicode-boundaries.json", import.meta.url),
    "utf8"
  )
);

/** How many members the inventory holds: each of the three marks with each of the four
 *  characters at the marked words' start, end or both, or alone as the marked text, beside
 *  letters, at the paragraph's edges, right after a hard break, or beside a symbol outside the
 *  Basic Multilingual Plane. A row over a shorter inventory would hold fewer members and still
 *  pass. */
const MEMBERS = 192;

/** The word each description's last paragraph ends in, and the letter the person types after
 *  it. */
const WORD = "her";
const TYPED = "e";

/** A line of Markdown that ends in the typed word: a paragraph the person typed into. */
const TYPED_LINE = new RegExp(`\\b${WORD}${TYPED}$`, "gm");

/** The line a page draws under a description the server's parser does not take whole
 *  (`NOT_MARKDOWN`, `PriorityDescription.tsx`). Such a description is drawn from the server's
 *  tree and written by no keystroke, so a page that draws it reaches no `getMarkdown()`. */
const UNREADABLE = "Dispatch cannot read this description as markdown";

/** The desktop size each priority row opens the priority's page at: 1440 by 900 px. */
const WIDE = { height: 900, width: 1440 } as const;

/** A paragraph as a reader reads it: its text, and each mark's ranges [from, to) over that text
 *  in code points, the adjacent runs of one mark joined, ordered by start and then by name. A
 *  top-level block that is not a paragraph names its node type too. */
interface Reading {
  readonly block?: string;
  readonly text: string;
  readonly marks: readonly (readonly [string, number, number])[];
}

/** A paragraph a row declares: the name a failure gives it, and the reading it must have. */
interface Expected {
  readonly name: string;
  readonly reading: Reading;
}

/** A run of a paragraph's text and the names of the marks over it. */
interface Run {
  readonly text: string;
  readonly marks: readonly string[];
}

/** The paragraph `text`, named by its text, with `marks` over it. */
function paragraph(text: string, marks: Reading["marks"]): Expected {
  return { name: text, reading: { marks, text } };
}

/** `expected` with the letter the person types after each paragraph's last word. */
function typedAfter(expected: readonly Expected[]): Expected[] {
  return expected.map(({ name, reading }) => ({
    name,
    reading: { ...reading, text: reading.text + TYPED },
  }));
}

/** Each member under its name, read as it declares: its text, with its one mark over its
 *  range. */
const DECLARED = BOUNDARIES.map(
  ({ mark, name, range: [from, to], text }): Expected => ({
    name,
    reading: { marks: [[SCHEMA_MARK[mark], from, to]], text },
  })
);

/** The plain paragraph after the members, which the save row types into. */
const LAST_PARAGRAPH = paragraph(WORD, []);

/** The description of the inventory's rows: each member's seed as a paragraph, in the inventory's
 *  order, and then the plain paragraph. */
const BOUNDARY_DESCRIPTION = `${[...BOUNDARIES.map(({ seed }) => seed), WORD].join("\n\n")}\n`;

/** The punctuation each paragraph of `punctuation-led-strong-after-a-letter` opens its strong run
 *  with, right after a letter, and the reading of each of its paragraphs. */
const PUNCTUATION_LEADS = ["!", "?", "("];
const PUNCTUATION_LED = PUNCTUATION_LEADS.map((lead) =>
  paragraph(`see a${lead}Zed ${WORD}`, [["strong", 5, 9]])
);

/** The four controls of `strong-beside-words`, which every writer already keeps: strong between
 *  spaces, strong right after a letter, the same run escaped and so no mark, and strong at the
 *  paragraph's start with a letter right after it. */
const BESIDE_WORDS = [
  paragraph(`see Zed ${WORD}`, [["strong", 4, 7]]),
  paragraph(`see aZed ${WORD}`, [["strong", 5, 8]]),
  paragraph(`see a**!Zed** ${WORD}`, []),
  paragraph(`BoldRead ${WORD}`, [["strong", 0, 4]]),
];

/** The one paragraph of `two-spaces-before-strong`: two U+0020, then strong over `Zed`. */
const SPACES_BEFORE = [paragraph(`  Zed ${WORD}`, [["strong", 2, 5]])];

/** The one paragraph of `strikethrough-on-punctuation-after-a-letter`: strikethrough over `.b`,
 *  between the letters `a` and `c`. */
const STRUCK_PUNCTUATION = [paragraph("a.bc", [["strike_through", 1, 3]])];

/** The twelve paragraphs of `astral-symbol-run-edges`: strong, emphasis and strikethrough, each
 *  with U+1F600 and with U+1D11E, symbols outside the Basic Multilingual Plane, at the run's
 *  leading edge right after a letter (plain `see a`, the mark over the symbol and `Zed`, plain
 *  ` here`) or at its trailing edge right before one (plain `see `, the mark over `Zed` and the
 *  symbol, plain `a here`). Each is named by its mark, symbol and edge. */
const ASTRAL_EDGES = (["strong", "emphasis", "strikethrough"] as const).flatMap((mark) =>
  [0x1f600, 0x1d11e].flatMap((point) => {
    const symbol = String.fromCodePoint(point);
    const edges = [
      ["leading", "see a", `${symbol}Zed`, " here"],
      ["trailing", "see ", `Zed${symbol}`, "a here"],
    ] as const;
    return edges.map(([edge, before, marked, after]): Expected => {
      const from = [...before].length;
      return {
        name: `${mark} U+${point.toString(16).toUpperCase()} ${edge}`,
        reading: {
          marks: [[SCHEMA_MARK[mark], from, from + [...marked].length]],
          text: before + marked + after,
        },
      };
    });
  })
);

/** The characters whose numeric character reference both readers decode as U+FFFD
 *  (micromark-util-decode-numeric-character-reference in the engine, and Go's reader alike): a
 *  vertical tab (U+000B) and the next-line control (U+0085). */
const REPLACED = [0xb, 0x85];

/** Each code point of `text` in `U+` notation, at least four hexadecimal digits. */
function codePoints(text = ""): string[] {
  return [...text].map(
    (char) => `U+${(char.codePointAt(0) ?? 0).toString(16).toUpperCase().padStart(4, "0")}`
  );
}

/** The schema mark of each mark, as a document's JSON holds it, its tag in HTML, and the word its
 *  trailing edge marks. */
const MARK_FORMS = {
  emphasis: { json: { attrs: { marker: "*" }, type: "emphasis" }, tag: "em", word: "em" },
  strikethrough: { json: { type: "strike_through" }, tag: "del", word: "del" },
  strong: { json: { attrs: { marker: "*" }, type: "strong" }, tag: "strong", word: "Bold" },
} as const;

/** The twelve paragraphs of `characters that decode as U+FFFD are written raw`: plain `Alpha`,
 *  then strong, emphasis or strikethrough over a character of `REPLACED` and `text` (leading) or
 *  over the mark's word and the character (trailing), then plain `Omega`. Each is named by its
 *  mark, character and edge. */
const REPLACED_EDGES = (["strong", "emphasis", "strikethrough"] as const).flatMap((mark) =>
  REPLACED.flatMap((point) => {
    const char = String.fromCodePoint(point);
    const edges = [
      ["leading", `${char}text`],
      ["trailing", `${MARK_FORMS[mark].word}${char}`],
    ] as const;
    return edges.map(([edge, marked]) => ({
      char,
      mark,
      marked,
      name: `${mark} ${codePoints(char).join("")} ${edge}`,
      point,
    }));
  })
);

/** Each paragraph of `REPLACED_EDGES` as it is declared: its text, with its one mark over the
 *  marked words. */
const REPLACED_DECLARED = REPLACED_EDGES.map(
  ({ mark, marked, name }): Expected => ({
    name,
    reading: {
      marks: [[SCHEMA_MARK[mark], 5, 5 + [...marked].length]],
      text: `Alpha${marked}Omega`,
    },
  })
);

/** `REPLACED_EDGES` as a document's JSON, the tree the headless writer writes. */
const REPLACED_DOCUMENT: DocumentJSON = {
  content: REPLACED_EDGES.map(({ mark, marked }) => ({
    content: [
      { text: "Alpha", type: "text" },
      { marks: [MARK_FORMS[mark].json], text: marked, type: "text" },
      { text: "Omega", type: "text" },
    ],
    type: "paragraph",
  })),
  type: "doc",
};

/** `REPLACED_EDGES` as the HTML a paste into the live editor carries. The characters stand in it
 *  as they are: HTML reads a reference to U+0085 as U+2026, by its table of windows-1252
 *  references, and ProseMirror's parser collapses neither character as it collapses a space. */
const REPLACED_HTML = REPLACED_EDGES.map(({ mark, marked }) => {
  const { tag } = MARK_FORMS[mark];
  return `<p>Alpha<${tag}>${marked}</${tag}>Omega</p>`;
}).join("");

/** Two touching marks of `touching underscore marks keep both marks`: the word `Zed` under a first
 *  mark, by kind and marker, directly followed by `More` under a second. */
type Touching = readonly [
  first: "strong" | "emphasis",
  firstMarker: "_" | "*",
  second: "strong" | "emphasis",
  secondMarker: "_" | "*",
];

/** The touching marks held with `_` alone: strong then emphasis, emphasis then strong, and two
 *  marks of one kind, which the editor holds as one mark over `ZedMore`. */
const UNDERSCORED: readonly Touching[] = [
  ["strong", "_", "emphasis", "_"],
  ["emphasis", "_", "strong", "_"],
  ["strong", "_", "strong", "_"],
  ["emphasis", "_", "emphasis", "_"],
];

/** The touching marks of one kind held with different markers, which the editor holds as two
 *  marks. */
const MIXED: readonly Touching[] = [
  ["strong", "_", "strong", "*"],
  ["strong", "*", "strong", "_"],
  ["emphasis", "_", "emphasis", "*"],
  ["emphasis", "*", "emphasis", "_"],
];

/** A row of `touching underscore marks keep both marks`: its name; its paragraph as a document's
 *  JSON; its reading, in which two marks of one kind are one range, as `readingOf` joins adjacent
 *  runs of one mark; what a person types for it, the marked words with a space beside each run,
 *  which the editor's input rules hold with the markers typed (`__Zed__` is strong held with `_`,
 *  `*More*` emphasis held with `*`), where its parse of Markdown holds every mark with `*`; and the
 *  keys that then delete those spaces, so the marks touch or stand between letters. */
interface MarkRow {
  readonly name: string;
  readonly paragraph: DocumentJSON;
  readonly reading: Reading;
  readonly typed: string;
  readonly deletes: readonly string[];
}

/** A mark's delimiter run as a person types it: strong's marker twice, emphasis's once. */
function typedRun(kind: "strong" | "emphasis", marker: "_" | "*"): string {
  return kind === "strong" ? marker.repeat(2) : marker;
}

/** `text` under the mark `type` held with `marker`, as a document's JSON. */
function markedText(text: string, type: "strong" | "emphasis", marker: "_" | "*"): DocumentJSON {
  return { marks: [{ attrs: { marker }, type }], text, type: "text" };
}

/** The rows: the touching marks, then `b` alone under strong or emphasis held with `_`, between
 *  the letters `a` and `c`. */
const TOUCHING: readonly MarkRow[] = [
  ...[...UNDERSCORED, ...MIXED].map(([first, firstMarker, second, secondMarker]): MarkRow => {
    const firstRun = typedRun(first, firstMarker);
    const secondRun = typedRun(second, secondMarker);
    return {
      // Back over `More` to the space, which goes.
      deletes: ["ArrowLeft", "ArrowLeft", "ArrowLeft", "ArrowLeft", "Backspace"],
      name: `${first} ${firstMarker} then ${second} ${secondMarker}`,
      paragraph: {
        content: [markedText("Zed", first, firstMarker), markedText("More", second, secondMarker)],
        type: "paragraph",
      },
      reading: {
        marks:
          first === second
            ? [[SCHEMA_MARK[first], 0, 7]]
            : [
                [SCHEMA_MARK[first], 0, 3],
                [SCHEMA_MARK[second], 3, 7],
              ],
        text: "ZedMore",
      },
      typed: `${firstRun}Zed${firstRun} ${secondRun}More${secondRun}`,
    };
  }),
  ...(["strong", "emphasis"] as const).map((kind): MarkRow => {
    const run = typedRun(kind, "_");
    return {
      // Back over `c` to the space after the run, which goes, then over `b` to the one before it.
      deletes: ["ArrowLeft", "Backspace", "ArrowLeft", "Backspace"],
      name: `${kind} _ alone`,
      paragraph: {
        content: [
          { text: "a", type: "text" },
          markedText("b", kind, "_"),
          { text: "c", type: "text" },
        ],
        type: "paragraph",
      },
      reading: { marks: [[SCHEMA_MARK[kind], 1, 2]], text: "abc" },
      typed: `a ${run}b${run} c`,
    };
  }),
];

/** The placeholder word each row is typed over, one paragraph each. */
const SLOTS = TOUCHING.map((_, at) => `slot${at + 1}`);

/** What the person types into a new paragraph of an issue's document: two U+0020 and a word. */
const SPACED_WORD = "  Zed";

/** The reading of `runs`, in order, counted in code points (`[...text].length`), as the
 *  inventory's ranges count them. */
function readingOf(runs: readonly Run[], block = "paragraph"): Reading {
  let text = "";
  const marks: [string, number, number][] = [];
  for (const run of runs) {
    if (run.text === "") continue;
    const from = [...text].length;
    const to = from + [...run.text].length;
    for (const name of run.marks) {
      const open = marks.find(([mark, , end]) => mark === name && end === from);
      if (open === undefined) marks.push([name, from, to]);
      else open[2] = to;
    }
    text += run.text;
  }
  marks.sort(([one, from], [other, start]) => from - start || one.localeCompare(other));
  return block === "paragraph" ? { marks, text } : { block, marks, text };
}

/** The reading of each top-level block of `doc`, a ProseMirror document as JSON: its text nodes in
 *  order, each under its marks' types, with an inline HTML node's value as text, which is what the
 *  editor draws for one, and a hard break as one line feed. */
function documentReadings(doc: DocumentJSON): Reading[] {
  return (doc.content ?? []).map((block) => {
    const runs: Run[] = [];
    const visit = (node: DocumentJSON): void => {
      const text =
        node.type === "html"
          ? String(node.attrs?.value ?? "")
          : node.type === "hardbreak"
            ? "\n"
            : node.text;
      if (text !== undefined) {
        runs.push({ marks: (node.marks ?? []).map(({ type }) => type), text });
      }
      for (const child of node.content ?? []) visit(child);
    };
    visit(block);
    return readingOf(runs, block.type);
  });
}

/** `markdown`'s paragraphs, less its trailing line endings. No paragraph's Markdown holds a blank
 *  line, so the blank lines split the text by paragraph. */
function markdownBlocks(markdown: string): string[] {
  return markdown.replace(/\n+$/, "").split(/\n\n+/);
}

/** The reading of each element `paragraphs` matches, as the editor draws it: its text nodes in
 *  order, and each hard break as one line feed, each under the marks its elements up to the
 *  paragraph draw, `strong`, `em`, `del` and the authorship span (`[data-proof="authored"]`). The
 *  commonmark preset's `hardbreakSchema` draws a hard break as `br[data-type="hardbreak"]`;
 *  ProseMirror's own `ProseMirror-trailingBreak`, a `br` of no type, and `ProseMirror-separator`,
 *  an `img`, stand for nothing in the document, so the walk passes them. Text in
 *  `contenteditable="false"` chrome, such as a collaborator's cursor label, is not the document's.
 *  A span with no `data-proof` is a decoration's, not a mark; any other element is named by its
 *  tag, so a mark no row expects shows in the reading. */
async function paragraphReadings(paragraphs: Locator): Promise<Reading[]> {
  const drawn = await paragraphs.evaluateAll((elements) =>
    elements.map((element) => {
      const tags: Record<string, string | undefined> = {
        DEL: "strike_through",
        EM: "emphasis",
        STRONG: "strong",
      };
      const runs: { marks: string[]; text: string }[] = [];
      const walker = document.createTreeWalker(
        element,
        NodeFilter.SHOW_TEXT | NodeFilter.SHOW_ELEMENT
      );
      for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
        const hardBreak = node instanceof HTMLBRElement && node.dataset.type === "hardbreak";
        if (node.nodeType !== Node.TEXT_NODE && !hardBreak) continue;
        const marks: string[] = [];
        let chrome = false;
        for (let at = node.parentElement; at !== null && at !== element; at = at.parentElement) {
          const proof = at.getAttribute("data-proof");
          if (at.getAttribute("contenteditable") === "false") chrome = true;
          else if (proof !== null) {
            marks.push(proof === "authored" ? "proofAuthored" : `data-proof=${proof}`);
          } else if (at.tagName !== "SPAN") {
            marks.push(tags[at.tagName] ?? at.tagName.toLowerCase());
          }
        }
        if (!chrome) runs.push({ marks, text: hardBreak ? "\n" : (node.textContent ?? "") });
      }
      return runs;
    })
  );
  return drawn.map((runs) => readingOf(runs));
}

/** Waits until the elements `paragraphs` matches read, in order, as `expected` declares; a
 *  failure names each paragraph. */
async function expectDrawn(
  paragraphs: Locator,
  expected: readonly Expected[],
  when: string
): Promise<void> {
  await expect
    .poll(
      async () =>
        (await paragraphReadings(paragraphs)).map((reading, at) => ({
          name: expected[at]?.name ?? `paragraph ${at + 1}`,
          reading,
        })),
      { message: `the paragraphs the editor draws ${when}` }
    )
    .toEqual(expected);
}

/** Holds `readings` to `expected` softly, paragraph by paragraph, so a failing run names every
 *  paragraph `reader` reads otherwise. */
function expectReadings(
  readings: readonly Reading[],
  expected: readonly Expected[],
  reader: string
): void {
  const soft = expect.configure({ soft: true });
  soft(readings, `the paragraphs of ${reader}`).toHaveLength(expected.length);
  for (const [at, { name, reading }] of expected.entries()) {
    soft(readings[at], `${name}: ${reader}`).toEqual(reading);
  }
}

/** The corpus entry `name`, once its parse reads as `expected`: a corpus file edited away from the
 *  shape a row holds the page to fails here, not as a writer's fault. */
function corpusEntry(name: string, expected: readonly Expected[]): PmdocFixture {
  const entry = fixture(name);
  expect(documentReadings(entry.pm_json), `the parse of the corpus file ${name}`).toEqual(
    expected.map(({ reading }) => reading)
  );
  return entry;
}

/** Writes a priority of alice's whose description is `description`, opens its page signed in as
 *  her at the desktop size, waits until the editor draws `drawn`, drawn from the description's
 *  markdown, and runs `check` with the editor and a read of the stored description. The priority
 *  is retired after, pass or fail. */
async function withPriority(
  browser: Browser,
  title: string,
  description: string,
  drawn: readonly Expected[],
  check: (page: Page, editor: Locator, stored: () => Promise<string>) => Promise<void>
): Promise<void> {
  const { id } = await createPriority({ description, owner: "alice", title });
  const stored = async () =>
    (await listPriorities()).priorities?.find((one) => one.id === id)?.description ?? "";
  try {
    await withAlice(browser, async (page) => {
      await page.setViewportSize(WIDE);
      await page.goto(`/priorities/${id}`);
      const editor = page.getByRole("textbox", { exact: true, name: "Description" });
      await expect(editor.locator("p")).toHaveCount(drawn.length);
      await expectDrawn(editor.locator("p"), drawn, "as the page opens");
      await expect(page.getByText(UNREADABLE)).toHaveCount(0);
      await check(page, editor, stored);
    });
  } finally {
    await endPriority(id);
  }
}

/** Types the letter with the editor's own keys after each of `quotes`, or at the end of the last
 *  text, waits until the editor draws `typed`, then leaves the editor, which writes the
 *  description at once, and answers the stored text once it holds every edit: as many paragraphs
 *  ending in the typed word as there were edits, the last of them the text's last. The text goes
 *  on the row's report too, so a failing run shows what was stored. */
async function typeAndSave(
  page: Page,
  editor: Locator,
  stored: () => Promise<string>,
  quotes: readonly string[] | "end",
  typed: readonly Expected[]
): Promise<string> {
  if (quotes === "end") {
    await placeCaretAtEnd(editor);
    await page.keyboard.type(TYPED);
  } else {
    for (const quote of quotes) {
      await placeCaretIn(editor, "after", quote);
      await page.keyboard.type(TYPED);
    }
  }
  await expectDrawn(editor.locator("p"), typed, "as typed");
  await editor.blur();
  let written = "";
  await expect
    .poll(
      async () => {
        written = await stored();
        return {
          edits: written.match(TYPED_LINE)?.length ?? 0,
          lastEdited: written.trimEnd().endsWith(`${WORD}${TYPED}`),
        };
      },
      { message: "the stored description's paragraphs that end in the typed word" }
    )
    .toEqual({ edits: quotes === "end" ? 1 : quotes.length, lastEdited: true });
  await test.info().attach("stored description", { body: written, contentType: "text/plain" });
  return written;
}

/** Holds the stored text, and Go's rendering of it, to `expected` as the engine reads each, and
 *  answers Go's rendering, which goes on the row's report too. */
async function expectStored(stored: string, expected: readonly Expected[]): Promise<string> {
  expectReadings(
    documentReadings(engineDocument(stored)),
    expected,
    "the engine's reading of the stored text"
  );
  const rendered = (await markdownRoundTrip({ markdown: stored })).markdown;
  await test.info().attach("Go's rendering of the stored text", {
    body: rendered,
    contentType: "text/plain",
  });
  expectReadings(
    documentReadings(engineDocument(rendered)),
    expected,
    "the engine's reading of Go's rendering of the stored text"
  );
  return rendered;
}

/** Reloads the page and holds what the editor draws from the stored text to `expected`, softly.
 *  The typed word in the last paragraph says the editor has drawn it. */
async function expectReloaded(
  page: Page,
  editor: Locator,
  expected: readonly Expected[]
): Promise<void> {
  await page.reload();
  await expect(editor.locator("p").last()).toContainText(`${WORD}${TYPED}`);
  expectReadings(
    await paragraphReadings(editor.locator("p")),
    expected,
    "the editor's drawing after a reload"
  );
}

// The live writer, with nothing saved, writes each member so that the browser's engine and Go each
// read it back as declared, and the report holds each member's Markdown and both readings.
// SLOW(>=2s): a priority of 193 paragraphs written and drawn, a Go rendering and two bun parses.
test("inline Unicode boundary fixtures preserve live text and marks", async ({ browser }) => {
  expect(BOUNDARIES, "the shared inventory's members").toHaveLength(MEMBERS);
  const paragraphs = [...DECLARED, LAST_PARAGRAPH];
  await withPriority(
    browser,
    "Inline boundaries written live",
    BOUNDARY_DESCRIPTION,
    paragraphs,
    async (page, editor) => {
      // The clipboard's text/plain is the live serializer's output for the selection, which here
      // is the whole document: what `getMarkdown()` writes.
      await editor.focus();
      await page.keyboard.press("ControlOrMeta+a");
      const { text: written } = await copyFrom(editor);
      await test.info().attach("live writer's Markdown", {
        body: written,
        contentType: "text/plain",
      });
      const rendered = (await markdownRoundTrip({ markdown: written })).markdown;
      await test.info().attach("Go's rendering of the live writer's Markdown", {
        body: rendered,
        contentType: "text/plain",
      });

      const blocks = markdownBlocks(written);
      const engine = documentReadings(engineDocument(written));
      const go = documentReadings(engineDocument(rendered));
      const records = DECLARED.map(({ name, reading }, at) => ({
        name,
        markdown: blocks[at],
        engine: {
          reading: engine[at],
          verdict: isDeepStrictEqual(engine[at], reading) ? "as declared" : "misread",
        },
        go: {
          reading: go[at],
          verdict: isDeepStrictEqual(go[at], reading) ? "as declared" : "misread",
        },
      }));
      await test.info().attach("each member's live Markdown and readings", {
        body: JSON.stringify(records, null, 2),
        contentType: "application/json",
      });

      expect.soft(blocks, "the live writer's paragraphs").toHaveLength(paragraphs.length);
      expectReadings(engine, paragraphs, "the engine's reading of the live writer's Markdown");
      expectReadings(go, paragraphs, "Go's reading of the live writer's Markdown");
    }
  );
});

// A person's save of the same description, one letter typed in its last paragraph, keeps every
// member's text and mark as the engine reads the stored text and Go's rendering of it, as Go reads
// its own rendering again, and as the page draws it after a reload.
// SLOW(>=2s): 193 paragraphs drawn twice, a write awaited, three Go renderings and two bun parses.
test("priority descriptions save inline Unicode boundary fixtures", async ({ browser }) => {
  expect(BOUNDARIES, "the shared inventory's members").toHaveLength(MEMBERS);
  const typed = [...DECLARED, ...typedAfter([LAST_PARAGRAPH])];
  await withPriority(
    browser,
    "Inline boundaries saved",
    BOUNDARY_DESCRIPTION,
    [...DECLARED, LAST_PARAGRAPH],
    async (page, editor, stored) => {
      const written = await typeAndSave(page, editor, stored, "end", typed);
      const rendered = await expectStored(written, typed);
      const again = (await markdownRoundTrip({ markdown: rendered })).markdown;
      expect.soft(again, "Go's reading of its own rendering, rendered again").toBe(rendered);
      await expectReloaded(page, editor, typed);
    }
  );
});

// A strong run that opens on punctuation right after a letter keeps exactly the punctuation and
// the word through a save, as the engine reads the stored text and Go's rendering of it and as the
// page draws it after a reload.
// SLOW(>=2s): a priority written, saved and reloaded, a Go rendering and two bun parses.
test("punctuation-led strong survives priority save", async ({ browser }) => {
  const entry = corpusEntry("punctuation-led-strong-after-a-letter", PUNCTUATION_LED);
  const typed = typedAfter(PUNCTUATION_LED);
  await withPriority(
    browser,
    "Punctuation-led strong saved",
    entry.markdown,
    PUNCTUATION_LED,
    async (page, editor, stored) => {
      // The priority's editor writes no Proof mark, so no authorship span stands beside the run.
      await expect(editor.locator("[data-proof]")).toHaveCount(0);
      const quotes = PUNCTUATION_LEADS.map((lead) => `${lead}Zed ${WORD}`);
      const written = await typeAndSave(page, editor, stored, quotes, typed);
      await expectStored(written, typed);
      expect.soft(written, "the stored text's spans").not.toContain("<span");
      await expectReloaded(page, editor, typed);
    }
  );
});

// Strong beside spaces, right after a letter, escaped, and at a paragraph's start, which every
// writer already keeps, keeps its text and marks through a save, and the stored text is the
// headless writer's Markdown of the same edited paragraphs.
// SLOW(>=2s): a priority written, saved and reloaded, a Go rendering and two bun parses.
test("successful inline controls retain text and marks", async ({ browser }) => {
  const entry = corpusEntry("strong-beside-words", BESIDE_WORDS);
  const typed = typedAfter(BESIDE_WORDS);
  await withPriority(
    browser,
    "Inline controls saved",
    entry.markdown,
    BESIDE_WORDS,
    async (page, editor, stored) => {
      const quotes = [
        `see Zed ${WORD}`,
        `see aZed ${WORD}`,
        `**!Zed** ${WORD}`,
        `BoldRead ${WORD}`,
      ];
      const written = await typeAndSave(page, editor, stored, quotes, typed);
      await expectStored(written, typed);
      const soft = expect.configure({ soft: true });
      soft(written, "the stored text's spans").not.toContain("<span");
      soft(written, "the stored text against the headless writer's Markdown").toBe(
        entry.rendered_by_milkdown.replace(new RegExp(`\\b${WORD}$`, "gm"), `${WORD}${TYPED}`)
      );
      await expectReloaded(page, editor, typed);
    }
  );
});

// A strikethrough that opens on punctuation right after a letter keeps its mark in both browser
// writers, the headless engine's and the live editor's, as the engine and Go each read them, and
// the report holds each writer's Markdown and both readings.
// SLOW(>=2s): a priority written and drawn, a copy, two Go renderings and five bun runs.
test("strikethrough opening on punctuation after a letter keeps its mark in both writers", async ({
  browser,
}) => {
  const entry = corpusEntry("strikethrough-on-punctuation-after-a-letter", STRUCK_PUNCTUATION);
  await withPriority(
    browser,
    "Strikethrough on punctuation written",
    entry.markdown,
    STRUCK_PUNCTUATION,
    async (page, editor) => {
      // The clipboard's text/plain is the live serializer's output for the whole document.
      await editor.focus();
      await page.keyboard.press("ControlOrMeta+a");
      const { text: live } = await copyFrom(editor);
      const records = [];
      for (const [writer, written] of [
        ["headless", engineWriting(entry.markdown)],
        ["live", live],
      ] as const) {
        const rendered = (await markdownRoundTrip({ markdown: written })).markdown;
        const engine = documentReadings(engineDocument(written));
        const go = documentReadings(engineDocument(rendered));
        records.push({ engine, go, rendered, writer, written });
        expectReadings(engine, STRUCK_PUNCTUATION, `the engine's reading of the ${writer} writing`);
        expectReadings(go, STRUCK_PUNCTUATION, `Go's reading of the ${writer} writing`);
      }
      await test.info().attach("each writer's Markdown and readings", {
        body: JSON.stringify(records, null, 2),
        contentType: "application/json",
      });
    }
  );
});

// A strong, emphasis or strikethrough run whose edge is a symbol outside the Basic Multilingual
// Plane right beside a letter keeps its text and mark in both browser writers, the headless
// engine's and the live editor's, as the engine and Go each read them, and the report holds each
// writer's Markdown and both readings.
// SLOW(>=2s): a priority of 12 paragraphs written and drawn, a copy, two Go renderings and five
// bun runs.
test("astral symbol run edges keep their marks", async ({ browser }) => {
  const entry = corpusEntry("astral-symbol-run-edges", ASTRAL_EDGES);
  await withPriority(
    browser,
    "Astral symbol run edges written",
    entry.markdown,
    ASTRAL_EDGES,
    async (page, editor) => {
      // The clipboard's text/plain is the live serializer's output for the whole document.
      await editor.focus();
      await page.keyboard.press("ControlOrMeta+a");
      const { text: live } = await copyFrom(editor);
      const records = [];
      for (const [writer, written] of [
        ["headless", engineWriting(entry.markdown)],
        ["live", live],
      ] as const) {
        const rendered = (await markdownRoundTrip({ markdown: written })).markdown;
        const engine = documentReadings(engineDocument(written));
        const go = documentReadings(engineDocument(rendered));
        records.push({ engine, go, rendered, writer, written });
        expectReadings(engine, ASTRAL_EDGES, `the engine's reading of the ${writer} writing`);
        expectReadings(go, ASTRAL_EDGES, `Go's reading of the ${writer} writing`);
      }
      await test.info().attach("each writer's Markdown and readings", {
        body: JSON.stringify(records, null, 2),
        contentType: "application/json",
      });
    }
  );
});

// A strong, emphasis or strikethrough run whose words start or end with U+000B or U+0085 keeps
// the character itself in both browser writers, the headless engine's and the live editor's: no
// writer spells it as a numeric character reference, which both readers decode as U+FFFD, so the
// engine and Go each read the character once and no U+FFFD. The mark may be lost: no run beside
// such a character opens or closes for both readers. The report holds each writer's Markdown, Go's
// rendering of it, and each paragraph's code points as each reader reads it.
// SLOW(>=2s): a priority written, pasted into and drawn, a copy, two Go renderings and five bun
// runs.
test("characters that decode as U+FFFD are written raw", async ({ browser }) => {
  expect(documentReadings(REPLACED_DOCUMENT), "the headless writer's input trees").toEqual(
    REPLACED_DECLARED.map(({ reading }) => reading)
  );
  await withPriority(
    browser,
    "Characters that decode as U+FFFD written",
    `${WORD}\n`,
    [LAST_PARAGRAPH],
    async (page, editor) => {
      await editor.focus();
      await page.keyboard.press("ControlOrMeta+a");
      await pasteInto(editor, { html: REPLACED_HTML, text: "" });
      // The live writer's input trees, which the row holds to their declaration before either
      // writer runs.
      await expectDrawn(editor.locator("p"), REPLACED_DECLARED, "as pasted");
      // The clipboard's text/plain is the live serializer's output for the whole document.
      await page.keyboard.press("ControlOrMeta+a");
      const { text: live } = await copyFrom(editor);
      const records = [];
      for (const [writer, written] of [
        ["headless", engineDocumentWriting(REPLACED_DOCUMENT)],
        ["live", live],
      ] as const) {
        const rendered = (await markdownRoundTrip({ markdown: written })).markdown;
        const blocks = markdownBlocks(written);
        const engine = documentReadings(engineDocument(written));
        const go = documentReadings(engineDocument(rendered));
        const soft = expect.configure({ soft: true });
        soft(blocks, `the ${writer} writing's paragraphs`).toHaveLength(REPLACED_EDGES.length);
        soft(engine, `the engine's reading of the ${writer} writing`).toHaveLength(
          REPLACED_EDGES.length
        );
        soft(go, `Go's reading of the ${writer} writing`).toHaveLength(REPLACED_EDGES.length);
        const rows = REPLACED_EDGES.map(({ char, name, point }, at) => {
          const reference = new RegExp(`&#(?:x0*${point.toString(16)}|0*${point});`, "i");
          const held = (reading?: Reading) => ({
            character: [...(reading?.text ?? "")].filter((one) => one === char).length,
            replacement: reading?.text.includes("\uFFFD") ?? false,
          });
          soft(
            {
              engine: held(engine[at]),
              go: held(go[at]),
              reference: reference.test(blocks[at] ?? ""),
            },
            `${name}: the ${writer} writing and each reader's paragraph`
          ).toEqual({
            engine: { character: 1, replacement: false },
            go: { character: 1, replacement: false },
            reference: false,
          });
          return {
            engine: { codePoints: codePoints(engine[at]?.text), marks: engine[at]?.marks },
            go: { codePoints: codePoints(go[at]?.text), marks: go[at]?.marks },
            markdown: blocks[at],
            name,
          };
        });
        records.push({ rendered, rows, writer, written });
      }
      await test.info().attach("each writer's Markdown and each reader's code points", {
        body: JSON.stringify(records, null, 2),
        contentType: "application/json",
      });
    }
  );
});

// Strong and emphasis marks typed as a person types them, so that each holds the marker typed,
// keep their marks through both browser writers, the headless engine's and the live editor's, as
// the engine and Go each read them: two touching marks held with `_` are not written
// `__Zed___More_`, whose joined `___` neither opens nor closes; two of one kind held with
// different markers are not written `**Zed****More**`; and `b` alone under `_` between two letters
// is not written `a_b_c`. The report holds each writer's Markdown, Go's rendering of it, and both
// readings.
// SLOW(>=2s): a priority of 10 paragraphs written, typed into and drawn, a copy, two Go renderings
// and five bun runs.
test("touching underscore marks keep both marks", async ({ browser }) => {
  const declared = TOUCHING.map(({ name, reading }): Expected => ({ name, reading }));
  const document: DocumentJSON = {
    content: TOUCHING.map(({ paragraph }) => paragraph),
    type: "doc",
  };
  expect(documentReadings(document), "the headless writer's input trees").toEqual(
    declared.map(({ reading }) => reading)
  );
  await withPriority(
    browser,
    "Touching underscore marks written",
    `${SLOTS.join("\n\n")}\n`,
    SLOTS.map((slot) => paragraph(slot, [])),
    async (page, editor) => {
      for (const [at, { deletes, typed }] of TOUCHING.entries()) {
        await placeCaretIn(editor, "after", SLOTS[at] ?? "");
        for (const _ of SLOTS[at] ?? "") await page.keyboard.press("Backspace");
        await page.keyboard.type(typed);
        for (const key of deletes) await page.keyboard.press(key);
      }
      // The live writer's input trees, which the row holds to their declaration before either
      // writer runs.
      await expectDrawn(editor.locator("p"), declared, "as typed");
      // The clipboard's text/plain is the live serializer's output for the whole document.
      await page.keyboard.press("ControlOrMeta+a");
      const { text: live } = await copyFrom(editor);
      const records = [];
      for (const [writer, written] of [
        ["headless", engineDocumentWriting(document)],
        ["live", live],
      ] as const) {
        const rendered = (await markdownRoundTrip({ markdown: written })).markdown;
        const engine = documentReadings(engineDocument(written));
        const go = documentReadings(engineDocument(rendered));
        records.push({ engine, go, rendered, writer, written });
        expectReadings(engine, declared, `the engine's reading of the ${writer} writing`);
        expectReadings(go, declared, `Go's reading of the ${writer} writing`);
      }
      await test.info().attach("each writer's Markdown and readings", {
        body: JSON.stringify(records, null, 2),
        contentType: "application/json",
      });
    }
  );
});

// The live writer puts the authorship span a person's typing makes after two spaces around the
// word alone, with the spaces before it, and the engine and Go each read the two spaces and the
// mark over the word alone.
// SLOW(>=2s): an issue written, its document connected, a Go rendering and two bun parses.
test("live span prefixes retain two spaces", async ({ browser }) => {
  const { alice, page } = await openIssue(browser, "Two spaces before an authored word", "Alpha");
  try {
    const soft = expect.configure({ soft: true });
    await expect(documentEditor(page)).toContainText("Alpha");
    await expect(connectedDot(page)).toHaveText("connected");
    await typeAtEnd(page, SPACED_WORD);
    const typed = documentEditor(page).locator("p").last();
    const drawn: readonly Expected[] = [
      {
        name: "the typed paragraph",
        reading: { marks: [["proofAuthored", 0, 5]], text: SPACED_WORD },
      },
    ];
    await expectDrawn(typed, drawn, "as typed");

    // A copy of text inside one paragraph is written as its plain text (Milkdown's clipboard
    // plugin, `isPureText`), so the selection runs from the paragraph above through the typed
    // word: a slice of two paragraphs goes through the live serializer, what `getMarkdown()`
    // writes.
    await selectTextIn(page, documentEditor(page), `Alpha${SPACED_WORD}`);
    const { text: written } = await copy(page);
    await test.info().attach("live writer's Markdown", {
      body: written,
      contentType: "text/plain",
    });
    const typedLine = markdownBlocks(written).at(-1) ?? "";
    soft(typedLine, "the authorship span around the word alone").toMatch(
      /<span data-proof="authored" data-by="[^"]*">Zed<\/span>/
    );
    // The writer may spell a space as a numeric character reference, which reads as the space.
    const span = typedLine.indexOf("<span");
    const before = (span < 0 ? typedLine : typedLine.slice(0, span)).replace(
      /&#(?:x([0-9a-f]+)|(\d+));/gi,
      (_, hex?: string, decimal?: string) =>
        String.fromCodePoint(hex === undefined ? Number(decimal) : Number.parseInt(hex, 16))
    );
    soft(before, "the text before the authorship span, its references read").toBe("  ");

    const spaced: readonly Expected[] = [
      paragraph("Alpha", []),
      {
        name: "the typed paragraph",
        reading: { marks: [["proofAuthored", 2, 5]], text: SPACED_WORD },
      },
    ];
    expectReadings(
      documentReadings(engineDocument(written)),
      spaced,
      "the engine's reading of the live writer's Markdown"
    );
    const rendered = (await markdownRoundTrip({ markdown: written })).markdown;
    await test.info().attach("Go's rendering of the live writer's Markdown", {
      body: rendered,
      contentType: "text/plain",
    });
    expectReadings(
      documentReadings(engineDocument(rendered)),
      spaced,
      "Go's reading of the live writer's Markdown"
    );
  } finally {
    await alice.close();
  }
});

// Two spaces before a strong word stay unmarked and the word stays strong through a save, as the
// engine reads the stored text and Go's rendering of it and as the page draws it after a reload.
// SLOW(>=2s): a priority written, saved and reloaded, a Go rendering and two bun parses.
test("priority descriptions retain spaces before strong", async ({ browser }) => {
  const entry = corpusEntry("two-spaces-before-strong", SPACES_BEFORE);
  const typed = typedAfter(SPACES_BEFORE);
  await withPriority(
    browser,
    "Spaces before strong saved",
    entry.markdown,
    SPACES_BEFORE,
    async (page, editor, stored) => {
      const written = await typeAndSave(page, editor, stored, "end", typed);
      await expectStored(written, typed);
      await expectReloaded(page, editor, typed);
    }
  );
});
