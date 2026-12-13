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
 *  whose words start or end with U+000B or U+0085, or a strong run right beside U+000B, U+0085 or
 *  a noncharacter, characters whose numeric reference a reader decodes as U+FFFD, pasted into
 *  the editor as HTML, since no Markdown spelling of such a run reads as that tree in both
 *  readers. A strong, emphasis or strikethrough run over an emoji, a flag or a ZWJ sequence alone
 *  between letters, strong and emphasis together over one after a space, and an emphasis over
 *  such a symbol right after a strong, are pasted the same way. The other trees are built as the
 *  editor's whole document through its test handle, since typing or an HTML paste cannot build
 *  them all: strong and emphasis marks each held with the marker `_` or `*`, touching, beside a
 *  letter, a literal asterisk or a mark held with `*`, over words a `!` or U+00A0 leads, or in a
 *  list item; a tab under strong, which a paste turns into a space; inline code holding the
 *  sixteen characters `&#xD834;&#xDD1E;`, the references to both halves of a surrogate pair, with
 *  no mark, beside strong or emphasis runs, or inside a strong, which both writers must write as
 *  it is; and the trees of
 *  `packages/proof-editor/tests/fixtures/inline-touching-edges.json`: two marks of different
 *  kinds touching or one nested in the other with an edge character at the second's words, a
 *  mark whose only text is a delimiter character, and marks that differ only in their stored
 *  marker, in a paragraph, a quote or a list item. Every pasted or built paragraph is a tree of
 *  that file or of `packages/proof-editor/tests/fixtures/inline-writer-trees.json`, with the
 *  reading both readers must give back from the browser writers' Markdown, and
 *  `packages/proof-editor/tests/inline-unicode-boundaries.test.ts` and Go's pmdoc tests read both
 *  files too. A mark whose words hold a U+0020 at an edge holds it in the editor, and both
 *  browser writers write it outside the mark, as Milkdown's writer moves a mark's edge spaces, so
 *  a row holds the editor's tree to the reading its runs build and the writers' Markdown to the
 *  reading the tree declares.
 *
 *  A priority's description is the one page that stores the live editor's `getMarkdown()`
 *  (`web/src/features/priorities/PriorityDescription.tsx`, `save`); the live editor's clipboard
 *  writes `text/plain` through the same serializer, which is how a row that saves nothing and
 *  builds no document reads the live writer. A row that builds its document through the
 *  editor's test handle reads `getMarkdown()` there. Each reading is held paragraph by paragraph
 *  and softly, so a failing run names every member that lost its text or its mark, and by which
 *  reader.
 *
 *  @stack real the server stores and serves each priority's description, its reader renders the
 *  written Markdown again (`POST /api/v1/markdown/round-trip`), and an issue's document connects
 *  the editor that records who typed what
 */
import { readFileSync } from "node:fs";
import { isDeepStrictEqual } from "node:util";

import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { fixture, type PmdocFixture } from "../web/src/__tests__/pmdoc-fixtures";
import type {} from "../web/src/features/doc/editor";

import {
  baseUrl,
  createIssue,
  createNamedVersion,
  createPriority,
  createProject,
  endPriority,
  getArtifactVersion,
  listPriorities,
  markdownRoundTrip,
  userHeaders,
} from "./api";
import {
  connectedDot,
  copy,
  copyFrom,
  documentEditor,
  documentTransport,
  openIssue,
  pasteInto,
  placeCaretAtEnd,
  placeCaretIn,
  selectTextIn,
  typeAtEnd,
} from "./editor";
import { engineDocument, engineDocumentWriting, engineWriting } from "./read-back";
import { type Browser, expect, type Locator, type Page, test } from "./test";
import { asUser, withAlice } from "./users";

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

/** Each code point of `text` in `U+` notation, at least four hexadecimal digits. */
function codePoints(text = ""): string[] {
  return [...text].map(
    (char) => `U+${(char.codePointAt(0) ?? 0).toString(16).toUpperCase().padStart(4, "0")}`
  );
}

/** A mark of a run of the shared trees: its schema type, and the marker a strong or emphasis mark
 *  is held with. */
interface TreeMark {
  readonly type: "emphasis" | "inlineCode" | "strike_through" | "strong";
  readonly marker?: "_" | "*";
}

/** A run of a paragraph of the shared trees: its text, and the marks over it, the first outermost
 *  where the run is pasted as HTML. */
interface TreeRun {
  readonly text: string;
  readonly marks: readonly TreeMark[];
}

/** The block a tree's paragraph stands in where it is not the document's own: a bullet list's one
 *  list item, or a quote. */
type Block = "blockquote" | "list_item";

/** The nodes around a `Block`'s paragraph, outermost first. */
const BLOCK_PATH: Readonly<Record<Block, readonly string[]>> = {
  blockquote: ["blockquote"],
  list_item: ["bullet_list", "list_item"],
};

/** A paragraph of the shared trees: its name, the block it stands in where that is not the
 *  document, its runs as the editor holds them, in order, and the reading both readers must give
 *  back from the browser writers' Markdown. */
interface WriterTree {
  readonly name: string;
  readonly block?: Block;
  readonly runs: readonly TreeRun[];
  readonly reading: Reading;
}

/** The paragraphs of the shared trees
 *  `packages/proof-editor/tests/fixtures/inline-writer-trees.json`, each with its reading.
 *
 *  `REPLACED_EDGES` are the paragraphs of `characters that decode as U+FFFD are written raw`, each
 *  with `character`, the character it must hold once. Twelve hold plain `Alpha`, then strong,
 *  emphasis or strikethrough over U+000B or U+0085 and `text` (leading) or over the mark's word
 *  and the character (trailing), then plain `Omega`, each named by its mark, character and edge.
 *  Six hold strong over punctuation and a word, right after or right before U+000B, U+0085 or the
 *  noncharacter U+1FFFE. One holds strong over U+00A0 and `text` right after the noncharacter
 *  U+10FFFF. Two hold U+1D11E or U+1F600 alone between a strong over `a!` and one over `!b`.
 *
 *  `LITERAL_TREES` are the paragraphs of the same row that hold the sixteen characters
 *  `&#xD834;&#xDD1E;`, the references to both halves of U+1D11E, as literal text, built as the
 *  editor's document: inline code holding them between plain `x ` and ` y` with no mark, right
 *  after a strong over `Zed`, between a strong over `Zed` and one over `More`, or inside a strong
 *  over `Zed`, the code and `More`; and inline code `A&#xD834;&#xDD1E;b` between an emphasis over
 *  `Zed` and one over `More`. Each is named by its code and the marks around it.
 *
 *  `TOUCHING_TREES` are the paragraphs of `touching underscore marks keep both marks`: the word
 *  `Zed` under a first mark, strong or emphasis held with `_` or `*`, directly followed by `More`
 *  under a second, two marks of one kind reading as one range over `ZedMore`; `b` alone under
 *  strong or emphasis held with `_`, between the letters `a` and `c`; a mark held with `_` beside
 *  a literal asterisk, a letter or a mark held with `*`, each named by where its `_` stands; a
 *  mark held with `_` over `!More` or U+00A0 and `More` after `Zed` under a mark of the other
 *  kind; and two list items, each a bullet list's one, holding marks held with `_` beside marks
 *  held with `*` over delimiter characters and spaces, a U+0020 at a mark's edge among them.
 *
 *  `ASTRAL_PASTED` are the eighteen pasted paragraphs of `astral symbol run edges keep their
 *  marks`. Five are for each of an emoji outside the Basic Multilingual Plane, a flag of two
 *  regional indicators, and a ZWJ sequence of two such emoji joined by U+200D: plain `A`, strong,
 *  emphasis or strikethrough over the symbol alone, then plain `x`; plain `A`, strong over a
 *  space, strong and emphasis together over `Mid` and the symbol, then plain `x`, whose space the
 *  editor holds under strong and both writers write outside the mark, as Milkdown's serializer
 *  moves a mark's edge spaces, so a reader reads it as plain text; and plain `A `, strong and
 *  emphasis together over the symbol alone, then plain `x`. Three hold an emphasis right after a
 *  strong: over U+1F600 or U+1D11E alone after strong `Zed`, or over U+1F600 and `Zed` after
 *  strong `a`. Each is named by its marks, its symbol's code points and its shape.
 *
 *  `UNICODE_TREES` is the paragraph `inline Unicode boundary fixtures preserve live text and
 *  marks` builds after the inventory's members: plain `Zed`, then strong over a tab and `Mid`,
 *  with emphasis over `Mid` alone. */
const {
  astral: ASTRAL_PASTED,
  literal: LITERAL_TREES,
  replaced: REPLACED_EDGES,
  touching: TOUCHING_TREES,
  unicode: UNICODE_TREES,
}: {
  readonly astral: readonly WriterTree[];
  readonly literal: readonly WriterTree[];
  readonly replaced: readonly (WriterTree & { readonly character: string })[];
  readonly touching: readonly WriterTree[];
  readonly unicode: readonly WriterTree[];
} = JSON.parse(
  readFileSync(
    new URL("../../proof-editor/tests/fixtures/inline-writer-trees.json", import.meta.url),
    "utf8"
  )
);

/** The paragraphs of `touching and nested marks keep their marks at any junction`, the trees of
 *  `packages/proof-editor/tests/fixtures/inline-touching-edges.json`, each with its reading: two
 *  marks of different kinds from strong and emphasis held with `*` or `_` and strikethrough,
 *  touching in either order or one nested in the other, with no edge character or `!`, U+00A0, a
 *  tab, U+1F600 or U+3000 at the start or end of the second mark's words; a mark whose only text
 *  is `*`, `_`, `~`, `**`, a backslash or a backtick, touching another mark, alone between
 *  letters, or a list item's only text; and marks that differ only in their stored marker, with a
 *  space or a tab in a mark that also holds words, each in a paragraph, a quote and a list item. */
const TOUCHING_EDGES: readonly WriterTree[] = JSON.parse(
  readFileSync(
    new URL("../../proof-editor/tests/fixtures/inline-touching-edges.json", import.meta.url),
    "utf8"
  )
);

/** How many trees `TOUCHING_EDGES` holds: 640 touching and nested marks, 330 marks whose only
 *  text is a delimiter character, 28 of marks that differ only in their stored marker, 800
 *  of chains of three or four touching marks, a backslash at a junction or before a run, a mark
 *  nested at a junction, U+FEFF at a junction, a symbol outside the BMP alone between two runs,
 *  and five touching marks whose first strong closes before U+0085; 64 two-mark trees with
 *  U+0085 beyond a one-character mark's other run; and literal `$x$` under strong touching
 *  emphasis held with `_`. A row over fewer trees would hold fewer and still pass. */
const TOUCHING_EDGE_TREES = 1863;

/** The tag each mark stands as in HTML. */
const MARK_TAGS = {
  emphasis: "em",
  inlineCode: "code",
  strike_through: "del",
  strong: "strong",
} as const;

/** `runs` as the HTML a row pastes: each run's text inside its marks' tags, the first mark
 *  outermost. */
function pastedHtml(runs: readonly TreeRun[]): string {
  return runs
    .map(({ marks, text }) => {
      const tags = marks.map(({ type }) => MARK_TAGS[type]);
      const close = [...tags].reverse().map((tag) => `</${tag}>`);
      return `${tags.map((tag) => `<${tag}>`).join("")}${text}${close.join("")}`;
    })
    .join("");
}

/** `runs` as a paragraph's JSON: each run a text node under its marks, a strong or emphasis mark
 *  held with its marker. */
function paragraphOf(runs: readonly TreeRun[]): DocumentJSON {
  return {
    content: runs.map(({ marks, text }) =>
      marks.length === 0
        ? { text, type: "text" }
        : {
            marks: marks.map(({ marker, type }) =>
              marker === undefined ? { type } : { attrs: { marker }, type }
            ),
            text,
            type: "text",
          }
    ),
    type: "paragraph",
  };
}

/** `trees` as a document's JSON, each tree's paragraph in the block it stands in where it names
 *  one: the tree the editor holds once they are pasted or built, which the headless writer writes
 *  too. */
function treesDocument(trees: readonly WriterTree[]): DocumentJSON {
  return {
    content: trees.map(({ block, runs }) =>
      (block === undefined ? [] : BLOCK_PATH[block]).reduceRight(
        (inner: DocumentJSON, type): DocumentJSON => ({ content: [inner], type }),
        paragraphOf(runs)
      )
    ),
    type: "doc",
  };
}

/** Each of `trees` under its name, as the editor holds it once pasted or built: the reading its
 *  runs build, their text in order and each mark's type over each span of consecutive runs that
 *  hold it, in the top-level block the tree stands in. A U+0020 at a mark's edge stands inside
 *  the mark. */
function builtReadings(trees: readonly WriterTree[]): Expected[] {
  return trees.map(({ block, name, runs }) => ({
    name,
    reading: readingOf(
      runs.map(({ marks, text }) => ({ marks: marks.map(({ type }) => type), text })),
      block === undefined ? undefined : BLOCK_PATH[block][0]
    ),
  }));
}

/** Each of `trees` under its name, as both readers must read it back from the browser writers'
 *  Markdown: the reading it declares, in the top-level block it stands in. A U+0020 at a mark's
 *  edge stands outside the mark, where both writers write it. */
function declaredReadings(trees: readonly WriterTree[]): Expected[] {
  return trees.map(({ block, name, reading }) => ({
    name,
    reading: block === undefined ? reading : { ...reading, block: BLOCK_PATH[block][0] },
  }));
}

/** Each paragraph of `REPLACED_EDGES` as it is declared. */
const REPLACED_DECLARED = declaredReadings(REPLACED_EDGES);

/** Whether `markdown` holds a numeric character reference, decimal or hexadecimal, that the
 *  engine decodes as U+FFFD: one to a C0 control but tab, line feed, form feed and carriage
 *  return, to DEL or a C1 control, a surrogate, a noncharacter, or past U+10FFFF. That is the
 *  rule of micromark-util-decode-numeric-character-reference, which does not resolve from this
 *  package; the digits are as many as CommonMark reads in a reference. */
function holdsReplacedReference(markdown: string): boolean {
  return [...markdown.matchAll(/&#(?:[xX]([0-9a-fA-F]{1,6})|([0-9]{1,7}));/g)].some(
    ([, hex, decimal]) => {
      const code = hex === undefined ? Number(decimal) : Number.parseInt(hex, 16);
      return (
        code < 0x9 ||
        code === 0xb ||
        (code > 0xd && code < 0x20) ||
        (code > 0x7e && code < 0xa0) ||
        (code > 0xd7ff && code < 0xe000) ||
        (code > 0xfdcf && code < 0xfdf0) ||
        (code & 0xffff) === 0xffff ||
        (code & 0xffff) === 0xfffe ||
        code > 0x10ffff
      );
    }
  );
}

/** `ASTRAL_PASTED` as a document's JSON: the tree the editor holds once they are pasted, which the
 *  headless writer writes too. */
const ASTRAL_DOCUMENT = treesDocument(ASTRAL_PASTED);

/** Each paragraph of `ASTRAL_PASTED` as a reader must read it back, its reading, and as the editor
 *  draws it: the reading its runs build (`builtReadings`). */
const ASTRAL_DECLARED = declaredReadings(ASTRAL_PASTED);
const ASTRAL_DRAWN = builtReadings(ASTRAL_PASTED);

/** What the person types into a new paragraph of an issue's document: two U+0020 and a word. */
const SPACED_WORD = "  Zed";

/** The six marks of the shared span fixture, each with the attributes its row sets. */
const {
  marks: RAW_MARKS,
}: {
  readonly marks: readonly {
    readonly mark: string;
    readonly attrs: Readonly<Record<string, string>>;
  }[];
} = JSON.parse(
  readFileSync(
    new URL("../../envoy/internal/dispatch/pmdoc/testdata/span-escape.json", import.meta.url),
    "utf8"
  )
);

/** Where the last paragraph of a tree holds one mark: that paragraph's text, the code-point range
 *  [from, to) of each run of the mark, adjacent runs of equal attributes joined, and each run's
 *  attributes. */
interface MarkSpan {
  readonly text: string;
  readonly ranges: [number, number][];
  readonly attrs: unknown[];
}

function markSpan(doc: DocumentJSON | undefined, mark: string): MarkSpan {
  const paragraphs: DocumentJSON[] = [];
  const visit = (node: DocumentJSON): void => {
    if (node.type === "paragraph") paragraphs.push(node);
    else for (const child of node.content ?? []) visit(child);
  };
  if (doc !== undefined) visit(doc);
  let text = "";
  const ranges: [number, number][] = [];
  const attrs: unknown[] = [];
  for (const child of paragraphs.at(-1)?.content ?? []) {
    const from = [...text].length;
    text += child.text ?? "";
    const held = child.marks?.find(({ type }) => type === mark);
    if (held === undefined) continue;
    const to = [...text].length;
    const previous = ranges.at(-1);
    if (previous?.[1] === from && isDeepStrictEqual(attrs.at(-1), held.attrs ?? {})) {
      previous[1] = to;
    } else {
      ranges.push([from, to]);
      attrs.push(held.attrs ?? {});
    }
  }
  return { attrs, ranges, text };
}

/** `pmdoc.Parse`'s tree of `markdown`, before any upload policy, from the server's parse test
 *  hook. */
async function pmdocParse(markdown: string): Promise<DocumentJSON> {
  const response = await fetch(new URL("/api/v1/markdown/_test/parse", baseUrl), {
    body: JSON.stringify({ markdown }),
    headers: { ...(await userHeaders()), "Content-Type": "application/json" },
    method: "POST",
  });
  if (!response.ok)
    throw new Error(`pmdoc.Parse hook ${response.status}: ${await response.text()}`);
  return ((await response.json()) as { doc: DocumentJSON }).doc;
}

/** `doc` as the live editor's schema builds it (`Schema.nodeFromJSON`). pmdoc keeps a record
 *  mark with the attributes its Markdown wrote, so it leaves out a null default the editor's
 *  tree holds; the schema fills that default, so both readings are compared as the same mark. */
async function schemaTree(page: Page, doc: DocumentJSON): Promise<DocumentJSON> {
  return documentEditor(page).evaluate((dom, json) => {
    const handle = window.__dispatchEditorHandles?.get(dom);
    if (handle === undefined) throw new Error("the document editor has no test handle");
    return handle.view.state.schema.nodeFromJSON(json).toJSON() as DocumentJSON;
  }, doc);
}

/** The document's tree as the server rebuilds it from stored collaborative updates, the
 *  connections this process holds to its room at that read, and whether a room is resident. */
interface DurableTree {
  readonly tree: DocumentJSON;
  readonly connections: number;
  readonly resident: boolean;
  readonly source: string;
}

async function durableTree(artifactId: string): Promise<DurableTree> {
  const response = await fetch(
    new URL(`/api/v1/artifacts/${artifactId}/_test/durable-tree`, baseUrl),
    { headers: await userHeaders() }
  );
  if (!response.ok)
    throw new Error(`durable-tree hook ${response.status}: ${await response.text()}`);
  return (await response.json()) as DurableTree;
}

/** The tree the page's document editor holds, from its test handle. */
function editorTree(page: Page): Promise<DocumentJSON | undefined> {
  return documentEditor(page).evaluate(
    (dom) => window.__dispatchEditorHandles?.get(dom)?.view.state.doc.toJSON() as DocumentJSON
  );
}

/** A new context of alice's on the issue's document, its editor's test handle registered, once
 *  the editor shows `text` and the document is connected. */
async function openDocument(browser: Browser, issueKey: string, text: string) {
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  await page.addInitScript(() => {
    window.__dispatchEditorHandles = new WeakMap();
  });
  const transport = await documentTransport(page);
  await page.goto(`/issues/${issueKey}`);
  await expect(documentEditor(page)).toContainText(text);
  await expect(connectedDot(page)).toHaveText("connected");
  return { context, page, transport };
}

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

/** Attaches `body` to the row's report as `name`: text as it is, anything else as JSON. */
async function attach(name: string, body: unknown): Promise<void> {
  await test
    .info()
    .attach(
      name,
      typeof body === "string"
        ? { body, contentType: "text/plain" }
        : { body: JSON.stringify(body, null, 2), contentType: "application/json" }
    );
}

/** The live writer's Markdown of the whole document `editor` holds. The clipboard's text/plain
 *  is the live serializer's output for the selection, which here is the whole document: what
 *  `getMarkdown()` writes. */
async function liveWriting(page: Page, editor: Locator): Promise<string> {
  await editor.focus();
  await page.keyboard.press("ControlOrMeta+a");
  return (await copyFrom(editor)).text;
}

/** Pastes `rows` as HTML (`pastedHtml`) over the whole document `editor` holds, and waits until the
 *  editor draws them as `declared`: the live writer's input trees, which a row holds to their
 *  declaration before either writer runs. A character stands in the HTML as it is: HTML reads a
 *  reference to U+0085 as U+2026, by its table of windows-1252 references, and ProseMirror's
 *  parser collapses no character of a row as it collapses a space. */
async function pasteRows(
  page: Page,
  editor: Locator,
  rows: readonly WriterTree[],
  declared: readonly Expected[]
): Promise<void> {
  await editor.focus();
  await page.keyboard.press("ControlOrMeta+a");
  const html = rows.map(({ runs }) => `<p>${pastedHtml(runs)}</p>`).join("");
  await pasteInto(editor, { html, text: "" });
  await expectDrawn(editor.locator("p"), declared, "as pasted");
}

/** Builds `document`, which is `trees` as a document's JSON (`treesDocument`), as the whole
 *  document `editor` holds, through the editor's test handle (`window.__dispatchEditorHandles`,
 *  `web/src/features/doc/editor.ts`, which `withPriority` registers), where typing or an HTML paste
 *  cannot build the tree: a mark held with `_` over words U+00A0 leads, a tab, a list item. Reads
 *  the tree the editor then holds and the live writer's Markdown of it (`getMarkdown()`) in the
 *  task that builds it, so nothing the page does after the edit, such as the save it schedules,
 *  comes between. Holds that tree to the reading each tree's runs build (`builtReadings`) before it
 *  answers both, so a row judges no writer by a tree the editor does not hold. */
async function buildTrees(
  editor: Locator,
  trees: readonly WriterTree[],
  document: DocumentJSON
): Promise<{ readonly held: DocumentJSON; readonly live: string }> {
  const built = await editor.evaluate((dom, tree) => {
    const handle = window.__dispatchEditorHandles?.get(dom);
    if (handle === undefined) throw new Error("the priority's editor has no test handle");
    handle.setDocumentJSON(tree);
    const held: DocumentJSON = handle.view.state.doc.toJSON();
    return { held, live: handle.getMarkdown() };
  }, document);
  expect(
    documentReadings(built.held).map(
      (reading, at): Expected => ({ name: trees[at]?.name ?? `block ${at + 1}`, reading })
    ),
    "the tree the editor holds as built"
  ).toEqual(builtReadings(trees));
  return built;
}

/** Go's rendering of `written` (`POST /api/v1/markdown/round-trip`), and the engine's reading of
 *  `written` and of that rendering. */
async function readingsOf(
  written: string
): Promise<{ readonly rendered: string; readonly engine: Reading[]; readonly go: Reading[] }> {
  const rendered = (await markdownRoundTrip({ markdown: written })).markdown;
  return {
    engine: documentReadings(engineDocument(written)),
    go: documentReadings(engineDocument(rendered)),
    rendered,
  };
}

/** A writer's Markdown of a row's paragraphs, Go's rendering of it, and each reader's reading of
 *  it, as `readingsOf` answers them. */
interface WriterRecord {
  readonly writer: "headless" | "live";
  readonly written: string;
  readonly rendered: string;
  readonly engine: readonly Reading[];
  readonly go: readonly Reading[];
}

/** Holds the headless writer's Markdown `headless` and the live writer's `live` to `expected`,
 *  softly, as the engine and Go each read them, and answers each writer's Markdown, Go's rendering
 *  of it and both readings, for the row's report. */
async function expectBothWriters(
  headless: string,
  live: string,
  expected: readonly Expected[]
): Promise<WriterRecord[]> {
  const records: WriterRecord[] = [];
  for (const [writer, written] of [
    ["headless", headless],
    ["live", live],
  ] as const) {
    const { engine, go, rendered } = await readingsOf(written);
    records.push({ engine, go, rendered, writer, written });
    expectReadings(engine, expected, `the engine's reading of the ${writer} writing`);
    expectReadings(go, expected, `Go's reading of the ${writer} writing`);
  }
  return records;
}

/** Builds `trees` as the whole document `editor` holds (`buildTrees`), holds both writers'
 *  Markdown of it to the readings the trees declare (`expectBothWriters`), and attaches the tree
 *  the editor holds and each writer's Markdown and readings to the row's report, named for `set`
 *  where a row builds more than one. */
async function expectBuiltTreesWritten(
  editor: Locator,
  trees: readonly WriterTree[],
  set?: string
): Promise<void> {
  const document = treesDocument(trees);
  const { held, live } = await buildTrees(editor, trees, document);
  const from = set === undefined ? "" : ` from ${set}`;
  const of = set === undefined ? "" : ` of ${set}`;
  await attach(`the tree the editor holds as built${from}`, held);
  await attach(
    `each writer's Markdown and readings${of}`,
    await expectBothWriters(engineDocumentWriting(document), live, declaredReadings(trees))
  );
}

/** For each writer of `records` and each reader, how many paragraphs of `expected` the reader
 *  reads otherwise, and each of them by name, with the writer's Markdown of it and Go's rendering
 *  of that (`markdownBlocks`), and the reading. */
function misreadRows(records: readonly WriterRecord[], expected: readonly Expected[]): unknown[] {
  return records.map(({ engine, go, rendered, writer, written }) => {
    const markdown = markdownBlocks(written);
    const rendering = markdownBlocks(rendered);
    const misread = (readings: readonly Reading[]) => {
      const rows = expected.flatMap(({ name, reading }, at) =>
        isDeepStrictEqual(readings[at], reading)
          ? []
          : [{ markdown: markdown[at], name, reading: readings[at], rendered: rendering[at] }]
      );
      return { count: rows.length, rows };
    };
    return { engine: misread(engine), go: misread(go), writer };
  });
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
 *  her at the desktop size, with the editor's test handle registered (`buildTrees`), waits until
 *  the editor draws `drawn`, drawn from the description's markdown, and runs `check` with the
 *  editor and a read of the stored description. The priority is retired after, pass or fail. */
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
      await page.addInitScript(() => {
        window.__dispatchEditorHandles = new WeakMap();
      });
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
  await attach("stored description", written);
  return written;
}

/** Holds the stored text, and Go's rendering of it, to `expected` as the engine reads each, and
 *  answers Go's rendering, which goes on the row's report too. */
async function expectStored(stored: string, expected: readonly Expected[]): Promise<string> {
  const { engine, go, rendered } = await readingsOf(stored);
  expectReadings(engine, expected, "the engine's reading of the stored text");
  await attach("Go's rendering of the stored text", rendered);
  expectReadings(go, expected, "the engine's reading of Go's rendering of the stored text");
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
// read it back as declared, and the report holds each member's Markdown and both readings. Then
// the shared trees' `unicode` paragraph, plain `Zed`, strong over a tab and `Mid`, and emphasis
// over `Mid` alone, built over the members as the editor's whole document, since a paste turns a
// tab into a space, keeps the tab inside the strong and both marks in both browser writers, the
// headless engine's and the live editor's, as the engine and Go each read them; the report holds
// the tree the editor holds, each writer's Markdown, Go's rendering of it and both readings.
// SLOW(>=2s): a priority of 193 paragraphs written and drawn, a paragraph built over them, three Go
// renderings and seven bun runs.
test("inline Unicode boundary fixtures preserve live text and marks", async ({ browser }) => {
  expect(BOUNDARIES, "the shared inventory's members").toHaveLength(MEMBERS);
  expect(UNICODE_TREES, "the shared trees' unicode set").toHaveLength(1);
  const paragraphs = [...DECLARED, LAST_PARAGRAPH];
  await withPriority(
    browser,
    "Inline boundaries written live",
    BOUNDARY_DESCRIPTION,
    paragraphs,
    async (page, editor) => {
      const written = await liveWriting(page, editor);
      await attach("live writer's Markdown", written);
      const { engine, go, rendered } = await readingsOf(written);
      await attach("Go's rendering of the live writer's Markdown", rendered);

      const blocks = markdownBlocks(written);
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
      await attach("each member's live Markdown and readings", records);

      expect.soft(blocks, "the live writer's paragraphs").toHaveLength(paragraphs.length);
      expectReadings(engine, paragraphs, "the engine's reading of the live writer's Markdown");
      expectReadings(go, paragraphs, "Go's reading of the live writer's Markdown");

      await expectBuiltTreesWritten(editor, UNICODE_TREES, "the unicode set");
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
      const live = await liveWriting(page, editor);
      const records = await expectBothWriters(
        engineWriting(entry.markdown),
        live,
        STRUCK_PUNCTUATION
      );
      await attach("each writer's Markdown and readings", records);
    }
  );
});

// A strong, emphasis or strikethrough run whose edge is a symbol outside the Basic Multilingual
// Plane right beside a letter, or that holds an emoji, a flag or a ZWJ sequence alone between
// letters, strong and emphasis together over such a symbol, alone or after `Mid`, after a space,
// and an emphasis over such a symbol alone or before `Zed`, right after a strong, keep their text
// and marks in both browser writers, the headless engine's and the live editor's, as the engine
// and Go each read them. The corpus file's paragraphs are drawn from its Markdown; the eighteen
// others are pasted over them as HTML and held to the tree the editor holds before either writer
// runs, which the headless writer writes too. The report holds each writer's Markdown and both
// readings of each set.
// SLOW(>=2s): a priority of 12 paragraphs written and drawn, 18 pasted over them and drawn, two
// copies, four Go renderings and ten bun runs.
test("astral symbol run edges keep their marks", async ({ browser }) => {
  const entry = corpusEntry("astral-symbol-run-edges", ASTRAL_EDGES);
  await withPriority(
    browser,
    "Astral symbol run edges written",
    entry.markdown,
    ASTRAL_EDGES,
    async (page, editor) => {
      const live = await liveWriting(page, editor);
      const records = await expectBothWriters(engineWriting(entry.markdown), live, ASTRAL_EDGES);
      await attach("each writer's Markdown and readings", records);

      await pasteRows(page, editor, ASTRAL_PASTED, ASTRAL_DRAWN);
      const pastedLive = await liveWriting(page, editor);
      await attach(
        "each writer's Markdown and readings of the pasted paragraphs",
        await expectBothWriters(engineDocumentWriting(ASTRAL_DOCUMENT), pastedLive, ASTRAL_DECLARED)
      );
    }
  );
});

// A strong, emphasis or strikethrough run whose words start or end with U+000B or U+0085, and a
// strong run right beside U+000B, U+0085 or a noncharacter, keep the character itself in both
// browser writers, the headless engine's and the live editor's: no writer spells a numeric
// character reference that the engine decodes as U+FFFD, so the engine and Go each read the
// character once and no U+FFFD. The mark over the character may be lost; a character outside every
// mark keeps each mark's exact range in both readings, since an empty link stands between it and a
// run that forms only beside whitespace or punctuation.
// Then the paragraphs that hold `&#xD834;&#xDD1E;` as literal text, inline code with no mark,
// beside strong or emphasis runs or inside a strong, built as the editor's whole document, keep
// those sixteen characters and every mark through both writers, as the engine and Go each read
// them: a writer joins into one character only a pair it wrote one half of as a reference.
// The report holds each writer's Markdown, Go's rendering of it, and each paragraph's code points
// as each reader reads it, and for the literal text the tree the editor holds, each writer's
// Markdown, Go's rendering of it and both readings.
// SLOW(>=2s): a priority written, pasted into and drawn, a copy, five paragraphs built, four Go
// renderings and ten bun runs.
test("characters that decode as U+FFFD are written raw", async ({ browser }) => {
  const document = treesDocument(REPLACED_EDGES);
  expect(documentReadings(document), "the headless writer's input trees").toEqual(
    REPLACED_DECLARED.map(({ reading }) => reading)
  );
  await withPriority(
    browser,
    "Characters that decode as U+FFFD written",
    `${WORD}\n`,
    [LAST_PARAGRAPH],
    async (page, editor) => {
      await pasteRows(page, editor, REPLACED_EDGES, REPLACED_DECLARED);
      const live = await liveWriting(page, editor);
      const records = [];
      for (const [writer, written] of [
        ["headless", engineDocumentWriting(document)],
        ["live", live],
      ] as const) {
        const { engine, go, rendered } = await readingsOf(written);
        const blocks = markdownBlocks(written);
        const soft = expect.configure({ soft: true });
        soft(blocks, `the ${writer} writing's paragraphs`).toHaveLength(REPLACED_EDGES.length);
        soft(engine, `the engine's reading of the ${writer} writing`).toHaveLength(
          REPLACED_EDGES.length
        );
        soft(go, `Go's reading of the ${writer} writing`).toHaveLength(REPLACED_EDGES.length);
        const rows = REPLACED_EDGES.map(({ character, name }, at) => {
          const held = (reading?: Reading) => ({
            character: [...(reading?.text ?? "")].filter((one) => one === character).length,
            replacement: reading?.text.includes("\uFFFD") ?? false,
          });
          soft(
            {
              engine: held(engine[at]),
              go: held(go[at]),
              reference: holdsReplacedReference(blocks[at] ?? ""),
            },
            `${name}: the ${writer} writing and each reader's paragraph`
          ).toEqual({
            engine: { character: 1, replacement: false },
            go: { character: 1, replacement: false },
            reference: false,
          });
          const declared = REPLACED_DECLARED[at]?.reading;
          const place = [...(declared?.text ?? "")].indexOf(character);
          if (
            declared !== undefined &&
            !declared.marks.some(([, from, to]) => from <= place && place < to)
          ) {
            const exact = { text: declared.text, marks: declared.marks };
            for (const [reader, reading] of [
              ["engine", engine[at]],
              ["Go", go[at]],
            ] as const) {
              soft(
                { text: reading?.text, marks: reading?.marks },
                `${name}: ${reader}'s reading of the ${writer} writing, the character outside every mark`
              ).toEqual(exact);
            }
          }
          return {
            engine: { codePoints: codePoints(engine[at]?.text), marks: engine[at]?.marks },
            go: { codePoints: codePoints(go[at]?.text), marks: go[at]?.marks },
            markdown: blocks[at],
            name,
          };
        });
        records.push({ rendered, rows, writer, written });
      }
      await attach("each writer's Markdown and each reader's code points", records);

      await expectBuiltTreesWritten(editor, LITERAL_TREES, "the literal set");
    }
  );
});

// Strong and emphasis marks each held with the marker `_` or `*`, as a person's edits leave them,
// keep their marks through both browser writers, the headless engine's and the live editor's, as
// the engine and Go each read them: two touching marks held with `_` are not written
// `__Zed___More_`, whose joined `___` neither opens nor closes; two of one kind held with
// different markers are not written `**Zed****More**`; `b` alone under `_` between two letters is
// not written `a_b_c`; a mark held with `_` beside a letter, a literal asterisk or a mark held
// with `*` keeps its range, the asterisk staying text; a mark held with `_` over words a `!` or
// U+00A0 leads keeps its range after a mark of the other kind; and in each of two list items,
// marks held with `_` beside marks held with `*` over delimiter characters and spaces keep
// theirs, a U+0020 at a mark's edge read back outside the mark. No typing builds a mark held with
// `_` over words U+00A0 leads, or a list item's tree, so the row builds every tree as the editor's
// whole document and holds the tree the editor holds to the reading its runs build before either
// writer runs. The report holds that tree, each writer's Markdown, Go's rendering of it, and both
// readings.
// SLOW(>=2s): a priority written and drawn, 24 paragraphs built as its document, two Go renderings
// and five bun runs.
test("touching underscore marks keep both marks", async ({ browser }) => {
  await withPriority(
    browser,
    "Touching underscore marks written",
    `${WORD}\n`,
    [LAST_PARAGRAPH],
    async (_page, editor) => {
      await expectBuiltTreesWritten(editor, TOUCHING_TREES);
    }
  );
});

// Each tree of `inline-touching-edges.json`, built with the others as the editor's whole document,
// keeps its text and marks through both browser writers, the headless engine's and the live
// editor's, as the engine and Go each read them: two marks of different kinds touching or one
// nested in the other, with an edge character at the second's words, where two runs of `*` that
// touch are joined by the readers, so the joined run must close the first mark and open the
// second; a mark whose only text is a delimiter character; and marks that differ only in their
// stored marker, in a paragraph, a quote and a list item. The tree the editor holds is held to the
// reading each tree's runs build before either writer runs, and each writer's Markdown to the
// reading each tree declares, in which a U+0020 at a mark's edge stands outside the mark. The
// report holds each writer's Markdown, Go's rendering of it and both readings, and for each writer
// and reader how many trees read back otherwise, and which.
// SLOW(>=2s): a priority written and drawn, 1,863 paragraphs built as its document, two Go
// renderings and five bun runs.
test("touching and nested marks keep their marks at any junction", async ({ browser }) => {
  expect(TOUCHING_EDGES, "the touching and nested trees").toHaveLength(TOUCHING_EDGE_TREES);
  const document = treesDocument(TOUCHING_EDGES);
  const declared = declaredReadings(TOUCHING_EDGES);
  await withPriority(
    browser,
    "Touching and nested marks written",
    `${WORD}\n`,
    [LAST_PARAGRAPH],
    async (_page, editor) => {
      const { live } = await buildTrees(editor, TOUCHING_EDGES, document);
      const records = await expectBothWriters(engineDocumentWriting(document), live, declared);
      await attach("each writer's Markdown and readings", records);
      await attach(
        "the trees each reader reads otherwise, by writer",
        misreadRows(records, declared)
      );
    }
  );
});

// The authorship span a person's typing makes over two spaces and a word keeps its exact range,
// the two edge spaces included: the editor holds the span over the spaces and the word, the live
// writer writes the span around both with nothing before it, and the engine and pmdoc.Parse each
// read those exact bytes, before any upload policy, as the two spaces and the word under the span.
// SLOW(>=2s): an issue written, its document connected, a bun parse and the server's parse hook.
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
    await attach("live writer's Markdown", written);
    const typedLine = markdownBlocks(written).at(-1) ?? "";
    const span = /^<span data-proof="authored" data-by="[^"]*">(.*)<\/span>$/.exec(typedLine);
    soft(span, "the typed line: the authorship span and nothing beside it").not.toBeNull();
    // The writer may spell a space as a numeric character reference, which reads as the space.
    const inside = (span?.[1] ?? "").replace(
      /&#(?:x([0-9a-f]+)|(\d+));/gi,
      (_, hex?: string, decimal?: string) =>
        String.fromCodePoint(hex === undefined ? Number(decimal) : Number.parseInt(hex, 16))
    );
    soft(inside, "the authorship span's words, its references read").toBe(SPACED_WORD);

    const spaced: readonly Expected[] = [
      paragraph("Alpha", []),
      {
        name: "the typed paragraph",
        reading: { marks: [["proofAuthored", 0, 5]], text: SPACED_WORD },
      },
    ];
    expectReadings(
      documentReadings(engineDocument(written)),
      spaced,
      "the engine's reading of the live writer's Markdown"
    );
    const parsed = await pmdocParse(written);
    await attach("pmdoc.Parse's tree of the live writer's Markdown", parsed);
    expectReadings(
      documentReadings(parsed),
      spaced,
      "pmdoc.Parse's reading of the live writer's Markdown"
    );
  } finally {
    await alice.close();
  }
});

// Each of the six raw marks the editor writes as a span, over two U+0020 and Zed with its fixture
// attributes, built in the real document editor with its socket cut, so no raw mark reaches the
// stored document. The editor holds the mark over [0,5] before getMarkdown, and the browser engine
// and pmdoc.Parse each read the exact live bytes as the same mark with the same attributes over
// the same range.
// SLOW(>=2s): an issue opened in the live editor, six trees built and written, twelve parses.
test("six raw marks keep two leading spaces and Zed inside their span through the live writer", async ({
  browser,
}) => {
  expect(RAW_MARKS.map(({ mark }) => mark)).toEqual([
    "proofAuthored",
    "proofFlagged",
    "proofApproved",
    "proofComment",
    "proofSuggestion",
    "dispatchAsk",
  ]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "Alpha",
    title: "Six raw leading-space marks",
  });
  const { context, page, transport } = await openDocument(browser, issue.key, "Alpha");
  const records: unknown[] = [];
  try {
    transport.hold();
    await transport.sever();
    const soft = expect.configure({ soft: true });
    for (const { attrs, mark } of RAW_MARKS) {
      const input: DocumentJSON = {
        content: [
          {
            content: [{ marks: [{ attrs, type: mark }], text: SPACED_WORD, type: "text" }],
            type: "paragraph",
          },
        ],
        type: "doc",
      };
      const held = await documentEditor(page).evaluate((dom, tree) => {
        const handle = window.__dispatchEditorHandles?.get(dom);
        if (handle === undefined) throw new Error("the document editor has no test handle");
        handle.setDocumentJSON(tree);
        return handle.view.state.doc.toJSON() as DocumentJSON;
      }, input);
      const editorSpan = markSpan(held, mark);
      expect(
        editorSpan.attrs[0],
        `${mark}: the editor's mark keeps the fixture attributes`
      ).toMatchObject(attrs);
      expect(
        { ranges: editorSpan.ranges, text: editorSpan.text },
        `${mark}: the editor's tree before getMarkdown`
      ).toEqual({ ranges: [[0, 5]], text: SPACED_WORD });
      const want = { attrs: editorSpan.attrs, ranges: [[0, 5]], text: SPACED_WORD };
      const live = await documentEditor(page).evaluate((dom) => {
        const handle = window.__dispatchEditorHandles?.get(dom);
        if (handle === undefined) throw new Error("the document editor has no test handle");
        return handle.getMarkdown();
      });
      const read = await documentEditor(page).evaluate((dom, markdown) => {
        const handle = window.__dispatchEditorHandles?.get(dom);
        if (handle === undefined) throw new Error("the document editor has no test handle");
        handle.setMarkdown(markdown);
        return handle.view.state.doc.toJSON() as DocumentJSON;
      }, live);
      const engine = markSpan(await schemaTree(page, read), mark);
      soft(engine, `${mark}: the browser engine's reading of the live bytes`).toEqual(want);
      let parsed: DocumentJSON | undefined;
      let refused: string | undefined;
      try {
        parsed = await pmdocParse(live);
      } catch (error) {
        refused = (error as Error).message;
      }
      soft(refused, `${mark}: pmdoc.Parse reads the live bytes`).toBeUndefined();
      const go = markSpan(parsed === undefined ? undefined : await schemaTree(page, parsed), mark);
      soft(go, `${mark}: pmdoc.Parse's reading of the live bytes`).toEqual(want);
      records.push({
        codePoints: [...editorSpan.text].map((character) => character.codePointAt(0)),
        engine,
        go,
        held,
        input,
        live,
        mark,
        parsed,
        read,
        refused,
      });
    }
  } finally {
    await attach("each raw mark: input tree, held tree, live bytes and both readings", records);
    await context.close();
  }
});

// A person's typing makes the authorship span over two U+0020 and Zed through the document's own
// collaborative save. The typing page and the server's stored state hold it over [0,5] before a
// version is named; the version's text reads as the two spaces and Zed with no Proof anchor. With
// every page of the document closed, the server's tree rebuilt from stored updates is read first,
// with no connection to its room, and then a fresh page: both hold the span as typed.
// SLOW(>=2s): a typed span saved, a version named, the room left to unload, and a fresh page.
test("a typed authorship span over two spaces and Zed survives its room's unload and a fresh page", async ({
  browser,
}) => {
  test.setTimeout(10 * 60_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "Alpha",
    title: "Durable authorship span",
  });
  const artifactId = issue.primary_artifact_id;
  const evidence: Record<string, unknown> = {};
  const soft = expect.configure({ soft: true });
  try {
    const typing = await openDocument(browser, issue.key, "Alpha");
    let want: MarkSpan;
    try {
      await typeAtEnd(typing.page, SPACED_WORD);
      await expect
        .poll(async () => markSpan(await editorTree(typing.page), "proofAuthored").ranges)
        .toEqual([[0, 5]]);
      const typed = markSpan(await editorTree(typing.page), "proofAuthored");
      evidence.typed = typed;
      want = { attrs: typed.attrs.slice(0, 1), ranges: [[0, 5]], text: SPACED_WORD };
      expect(typed, "the typing page's tree").toEqual(want);
      await expect
        .poll(async () => markSpan((await durableTree(artifactId)).tree, "proofAuthored"), {
          message: "the server's stored state holds the typed span",
          timeout: 30_000,
        })
        .toEqual(want);
      evidence.storedBeforeVersion = await durableTree(artifactId);
      const version = await createNamedVersion(artifactId, "Two spaces before an authored word", {
        login: "alice",
      });
      const stored = (await getArtifactVersion(artifactId, version.number)).markdown;
      evidence.version = { number: version.number, stored };
      const plain = { attrs: [], ranges: [], text: SPACED_WORD };
      soft(
        markSpan(engineDocument(stored), "proofAuthored"),
        "the engine's reading of the version"
      ).toEqual(plain);
      soft(
        markSpan(await pmdocParse(stored), "proofAuthored"),
        "pmdoc.Parse's reading of the version"
      ).toEqual(plain);
      soft(stored, "the version's text writes no Proof anchor").not.toContain("data-proof");
    } finally {
      await typing.context.close();
    }
    let reloaded: DurableTree | undefined;
    await expect
      .poll(
        async () => {
          reloaded = await durableTree(artifactId);
          return reloaded.resident;
        },
        { intervals: [1_000], message: "the document's room leaves the process", timeout: 150_000 }
      )
      .toBe(false);
    evidence.durable = reloaded;
    expect(reloaded?.source, "the server's read comes from stored updates").toBe("stored updates");
    expect(reloaded?.connections, "connections to the document's room at the server read").toBe(0);
    expect(
      markSpan(reloaded?.tree, "proofAuthored"),
      "the server's tree from stored updates"
    ).toEqual(want);
    const fresh = await openDocument(browser, issue.key, "Zed");
    try {
      await expect
        .poll(async () => markSpan(await editorTree(fresh.page), "proofAuthored"), {
          message: "the fresh page's tree",
        })
        .toEqual(want);
      evidence.fresh = markSpan(await editorTree(fresh.page), "proofAuthored");
    } finally {
      await fresh.context.close();
    }
  } finally {
    await attach(
      "the typed span: typing page, stored state, version, durable read and fresh page",
      evidence
    );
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
