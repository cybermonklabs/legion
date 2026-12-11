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
 *  between letters, or strong and emphasis together over one after a space, is pasted the same
 *  way. Strong and emphasis marks that a person types each hold the marker typed: two touching
 *  marks, and a mark held with `_` beside a letter, a literal asterisk or a mark held with `*`.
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

/** A paragraph a row pastes into the live editor as HTML, and the tree the editor holds once it is
 *  pasted: plain `before`, then `lead` under the first of `marks` alone, then `marked` under each
 *  of `marks`, each held with `*` where its mark holds a marker, then plain `after`. Both writers
 *  write `lead`, a space, outside the mark, as Milkdown's serializer moves a mark's edge spaces,
 *  so a reader reads it as plain text. */
interface Pasted {
  readonly name: string;
  readonly before: string;
  readonly lead?: string;
  readonly marks: readonly (keyof typeof MARK_FORMS)[];
  readonly marked: string;
  readonly after: string;
  readonly html: string;
}

/** The paragraph `name` of plain `before`, `lead` under the first of `marks` alone where it is
 *  given, `marked` under each of `marks` and plain `after`, pasted as its own tree in HTML with the
 *  first of `marks` outermost. */
function pasted(
  name: string,
  before: string,
  marks: Pasted["marks"],
  marked: string,
  after: string,
  lead?: string
): Pasted {
  const tags = marks.map((mark) => MARK_FORMS[mark].tag);
  const open = tags.map((tag) => `<${tag}>`).join("");
  const close = [...tags].reverse().map((tag) => `</${tag}>`);
  const leading = lead === undefined ? "" : `<${tags[0]}>${lead}</${tags[0]}>`;
  return {
    after,
    before,
    html: `${before}${leading}${open}${marked}${close.join("")}${after}`,
    ...(lead === undefined ? {} : { lead }),
    marked,
    marks,
    name,
  };
}

/** Each of `rows` as a reader must read it back: its text, with each of its marks over `marked`
 *  alone, `lead` outside them, in code points, the marks of that one range ordered by name as
 *  `readingOf` orders them. */
function pastedDeclared(rows: readonly Pasted[]): Expected[] {
  return rows.map(({ after, before, lead = "", marked, marks, name }) => {
    const from = [...(before + lead)].length;
    const to = from + [...marked].length;
    const names = marks.map((mark) => SCHEMA_MARK[mark]).sort();
    return {
      name,
      reading: {
        marks: names.map((mark) => [mark, from, to] as const),
        text: before + lead + marked + after,
      },
    };
  });
}

/** `rows` as a document's JSON: the tree the editor holds once they are pasted, which the
 *  headless writer writes too. */
function pastedDocument(rows: readonly Pasted[]): DocumentJSON {
  return {
    content: rows.map(({ after, before, lead, marked, marks }) => {
      const [first] = marks;
      return {
        content: [
          { text: before, type: "text" },
          ...(lead === undefined
            ? []
            : [{ marks: [MARK_FORMS[first].json], text: lead, type: "text" }]),
          { marks: marks.map((mark) => MARK_FORMS[mark].json), text: marked, type: "text" },
          { text: after, type: "text" },
        ],
        type: "paragraph",
      };
    }),
    type: "doc",
  };
}

/** The paragraphs of `characters that decode as U+FFFD are written raw`, each with `char`, the
 *  character it must hold once. Twelve hold plain `Alpha`, then strong, emphasis or strikethrough
 *  over a character of `REPLACED` and `text` (leading) or over the mark's word and the character
 *  (trailing), then plain `Omega`, each named by its mark, character and edge. Six hold strong
 *  over punctuation and a word, right after or right before a character of `REPLACED` or the
 *  noncharacter U+1FFFE. One holds strong over U+00A0 and `text` right after the noncharacter
 *  U+10FFFF. */
const REPLACED_EDGES: readonly (Pasted & { readonly char: string })[] = [
  ...(["strong", "emphasis", "strikethrough"] as const).flatMap((mark) =>
    REPLACED.flatMap((point) => {
      const char = String.fromCodePoint(point);
      const edges = [
        ["leading", `${char}text`],
        ["trailing", `${MARK_FORMS[mark].word}${char}`],
      ] as const;
      return edges.map(([edge, marked]) => ({
        char,
        ...pasted(`${mark} ${codePoints(char).join("")} ${edge}`, "Alpha", [mark], marked, "Omega"),
      }));
    })
  ),
  ...REPLACED.flatMap((point) => {
    const char = String.fromCodePoint(point);
    const named = codePoints(char).join("");
    return [
      { char, ...pasted(`${named} before strong`, `x${char}`, ["strong"], "!Zed", " y") },
      { char, ...pasted(`${named} after strong`, "y ", ["strong"], "Zed!", `${char}x`) },
    ];
  }),
  { char: "\u{1FFFE}", ...pasted("U+1FFFE before strong", "a\u{1FFFE}", ["strong"], "!x", "b") },
  { char: "\u{1FFFE}", ...pasted("U+1FFFE after strong", "a", ["strong"], "x!", "\u{1FFFE}b") },
  {
    char: "\u{10FFFF}",
    ...pasted(
      "U+10FFFF before strong U+00A0 leading",
      "Alpha\u{10FFFF}",
      ["strong"],
      "\u00A0text",
      "Omega"
    ),
  },
];

/** Each paragraph of `REPLACED_EDGES` as it is declared. */
const REPLACED_DECLARED = pastedDeclared(REPLACED_EDGES);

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

/** The symbols of the pasted paragraphs of `astral symbol run edges keep their marks`: an emoji
 *  outside the Basic Multilingual Plane, a flag of two regional indicators, and a ZWJ sequence of
 *  two such emoji joined by U+200D. */
const ASTRAL_SYMBOLS = ["\u{1F600}", "\u{1F1EB}\u{1F1F7}", "\u{1F469}\u200D\u{1F4BB}"];

/** The fifteen pasted paragraphs of `astral symbol run edges keep their marks`, five for each
 *  symbol: plain `A`, strong, emphasis or strikethrough over the symbol alone, then plain `x`;
 *  plain `A`, strong over a space, strong and emphasis together over `Mid` and the symbol, then
 *  plain `x`, whose space the editor holds under strong and both writers write outside the mark,
 *  the row's input; and plain `A `, strong and emphasis together over the symbol alone, then
 *  plain `x`. Each is named by its marks, its symbol's code points and its shape. */
const ASTRAL_PASTED = ASTRAL_SYMBOLS.flatMap((symbol) => {
  const named = codePoints(symbol).join("");
  const both = ["strong", "emphasis"] as const;
  return [
    ...(["strong", "emphasis", "strikethrough"] as const).map((mark) =>
      pasted(`${mark} ${named} alone`, "A", [mark], symbol, "x")
    ),
    pasted(
      `strong and emphasis Mid ${named} after a strong space`,
      "A",
      both,
      `Mid${symbol}`,
      "x",
      " "
    ),
    pasted(`strong and emphasis ${named} alone after a space`, "A ", both, symbol, "x"),
  ];
});

/** `ASTRAL_PASTED` as a document's JSON: the tree the editor holds once they are pasted, which the
 *  headless writer writes too. */
const ASTRAL_DOCUMENT = pastedDocument(ASTRAL_PASTED);

/** Each paragraph of `ASTRAL_PASTED` as a reader must read it back, and as the editor draws it:
 *  the reading of `ASTRAL_DOCUMENT`. */
const ASTRAL_DECLARED = pastedDeclared(ASTRAL_PASTED);
const ASTRAL_DRAWN = documentReadings(ASTRAL_DOCUMENT).map(
  (reading, at): Expected => ({ name: ASTRAL_PASTED[at].name, reading })
);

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
 *  keys that then delete those spaces, so the marks touch or stand beside letters. */
interface MarkRow {
  readonly name: string;
  readonly paragraph: DocumentJSON;
  readonly reading: Reading;
  readonly typed: string;
  readonly deletes: readonly string[];
}

/** A run of a row's paragraph: plain text, or text under strong or emphasis held with a marker. */
type TypedRun = string | readonly [text: string, kind: "strong" | "emphasis", marker: "_" | "*"];

/** The row `name` of `runs`, declared as the text `declared` with `marks` over it. The person
 *  types the runs with a space between each two, a marked run between its delimiter runs
 *  (strong's marker twice, emphasis's once): a space before an opening run is a character each
 *  input rule takes there, where the rules of `_` and of strong refuse a letter, so the editor
 *  holds each marked run with the marker typed. Then, from the paragraph's end, the person goes
 *  back over each run after the first to the space before it, which goes. */
function typedRow(
  name: string,
  runs: readonly TypedRun[],
  declared: string,
  ...marks: (readonly [string, number, number])[]
): MarkRow {
  const parts = runs.map((run) => {
    if (typeof run === "string")
      return { json: { text: run, type: "text" }, text: run, typed: run };
    const [text, type, marker] = run;
    const delimiter = type === "strong" ? marker.repeat(2) : marker;
    const json = { marks: [{ attrs: { marker }, type }], text, type: "text" };
    return { json, text, typed: `${delimiter}${text}${delimiter}` };
  });
  return {
    deletes: parts
      .slice(1)
      .reverse()
      .flatMap(({ text }) => [...[...text].map(() => "ArrowLeft"), "Backspace"]),
    name,
    paragraph: { content: parts.map(({ json }) => json), type: "paragraph" },
    reading: { marks, text: declared },
    typed: parts.map(({ typed }) => typed).join(" "),
  };
}

/** The rows: the touching marks; `b` alone under strong or emphasis held with `_`, between the
 *  letters `a` and `c`; and a mark held with `_` beside a literal asterisk, a letter or a mark held
 *  with `*`, each named by where its `_` stands. */
const TOUCHING: readonly MarkRow[] = [
  ...[...UNDERSCORED, ...MIXED].map(([first, firstMarker, second, secondMarker]) => {
    const name = `${first} ${firstMarker} then ${second} ${secondMarker}`;
    const runs = [
      ["Zed", first, firstMarker],
      ["More", second, secondMarker],
    ] as const;
    return first === second
      ? typedRow(name, runs, "ZedMore", [SCHEMA_MARK[first], 0, 7])
      : typedRow(name, runs, "ZedMore", [SCHEMA_MARK[first], 0, 3], [SCHEMA_MARK[second], 3, 7]);
  }),
  ...(["strong", "emphasis"] as const).map((kind) =>
    typedRow(`${kind} _ alone`, ["a", ["b", kind, "_"], "c"], "abc", [SCHEMA_MARK[kind], 1, 2])
  ),
  typedRow("emphasis _ after a literal *", ["a*", ["b", "emphasis", "_"], "c"], "a*bc", [
    "emphasis",
    2,
    3,
  ]),
  typedRow(
    "emphasis _ before strong *",
    ["a", ["b", "emphasis", "_"], ["c", "strong", "*"]],
    "abc",
    ["emphasis", 1, 2],
    ["strong", 2, 3]
  ),
  typedRow(
    "emphasis _ after strong * before a letter",
    [["Zed", "strong", "*"], ["More", "emphasis", "_"], "x"],
    "ZedMorex",
    ["strong", 0, 3],
    ["emphasis", 3, 7]
  ),
  typedRow(
    "emphasis _ after a letter before strong *",
    ["x", ["Zed", "emphasis", "_"], ["More", "strong", "*"]],
    "xZedMore",
    ["emphasis", 1, 4],
    ["strong", 4, 8]
  ),
  typedRow(
    "strong _ after emphasis _ before a letter",
    [["Zed", "emphasis", "_"], ["More", "strong", "_"], "x"],
    "ZedMorex",
    ["emphasis", 0, 3],
    ["strong", 3, 7]
  ),
  typedRow(
    "emphasis _ after emphasis * before a letter",
    [["Zed", "emphasis", "*"], ["More", "emphasis", "_"], "x"],
    "ZedMorex",
    ["emphasis", 0, 7]
  ),
  typedRow(
    "strong _ after a literal * before a letter",
    ["see a*", ["Zed", "strong", "_"], "b here"],
    "see a*Zedb here",
    ["strong", 6, 9]
  ),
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

/** Pastes `rows` as HTML over the whole document `editor` holds, and waits until the editor draws
 *  them as `declared`: the live writer's input trees, which a row holds to their declaration
 *  before either writer runs. A character stands in the HTML as it is: HTML reads a reference to
 *  U+0085 as U+2026, by its table of windows-1252 references, and ProseMirror's parser collapses
 *  no character of a row as it collapses a space. */
async function pasteRows(
  page: Page,
  editor: Locator,
  rows: readonly Pasted[],
  declared: readonly Expected[]
): Promise<void> {
  await editor.focus();
  await page.keyboard.press("ControlOrMeta+a");
  await pasteInto(editor, { html: rows.map(({ html }) => `<p>${html}</p>`).join(""), text: "" });
  await expectDrawn(editor.locator("p"), declared, "as pasted");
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

/** Holds the headless writer's Markdown `headless` and the live writer's `live` to `expected`,
 *  softly, as the engine and Go each read them, and answers each writer's Markdown, Go's rendering
 *  of it and both readings, for the row's report. */
async function expectBothWriters(
  headless: string,
  live: string,
  expected: readonly Expected[]
): Promise<unknown[]> {
  const records = [];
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
// letters, and strong and emphasis together over such a symbol, alone or after `Mid`, after a
// space, keep their text and marks in both browser writers, the headless engine's and the live
// editor's, as the engine and Go each read them. The corpus file's paragraphs are drawn from its
// Markdown; the fifteen others are pasted over them as HTML and held to the tree the editor holds
// before either writer runs, which the headless writer writes too. The report holds each writer's
// Markdown and both readings of each set.
// SLOW(>=2s): a priority of 12 paragraphs written and drawn, 15 pasted over them and drawn, two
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
// character once and no U+FFFD. The mark may be lost; the row holds the character, not the mark.
// The report holds each writer's Markdown, Go's rendering of it, and each paragraph's code points
// as each reader reads it.
// SLOW(>=2s): a priority written, pasted into and drawn, a copy, two Go renderings and five bun
// runs.
test("characters that decode as U+FFFD are written raw", async ({ browser }) => {
  const document = pastedDocument(REPLACED_EDGES);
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
        const rows = REPLACED_EDGES.map(({ char, name }, at) => {
          const held = (reading?: Reading) => ({
            character: [...(reading?.text ?? "")].filter((one) => one === char).length,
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
    }
  );
});

// Strong and emphasis marks typed as a person types them, so that each holds the marker typed,
// keep their marks through both browser writers, the headless engine's and the live editor's, as
// the engine and Go each read them: two touching marks held with `_` are not written
// `__Zed___More_`, whose joined `___` neither opens nor closes; two of one kind held with
// different markers are not written `**Zed****More**`; `b` alone under `_` between two letters is
// not written `a_b_c`; and a mark held with `_` beside a letter, a literal asterisk or a mark held
// with `*` keeps its range, the asterisk staying text. The report holds each writer's Markdown,
// Go's rendering of it, and both readings.
// SLOW(>=2s): a priority of 17 paragraphs written, typed into and drawn, a copy, two Go renderings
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
      const live = await liveWriting(page, editor);
      const records = await expectBothWriters(engineDocumentWriting(document), live, declared);
      await attach("each writer's Markdown and readings", records);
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
    await attach("live writer's Markdown", written);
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
    const { engine, go, rendered } = await readingsOf(written);
    expectReadings(engine, spaced, "the engine's reading of the live writer's Markdown");
    await attach("Go's rendering of the live writer's Markdown", rendered);
    expectReadings(go, spaced, "Go's reading of the live writer's Markdown");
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
