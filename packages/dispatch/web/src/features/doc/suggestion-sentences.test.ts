import { expect, test } from "bun:test";
import { createDisplaySchema, type Mark, type ProseMirrorNode } from "@legion/proof-editor/display";

import acceptedSentences from "../../../../../contracts/fixtures/accepted-sentences.json";
import { suggestionSentences } from "./suggestion-sentences";

const schema = await createDisplaySchema();

const suggests = (id: string, kind = "replace") =>
  schema.marks.proofSuggestion.create({ id, kind });
const words = (text: string, ...marks: Mark[]) => schema.text(text, marks);
const paragraph = (...content: ProseMirrorNode[]) => schema.node("paragraph", undefined, content);
const documentOf = (...blocks: ProseMirrorNode[]) => schema.node("doc", undefined, blocks);
const hardBreak = (isInline = false) => schema.node("hardbreak", { isInline });
const sentencesOf = (...blocks: ProseMirrorNode[]) =>
  Object.fromEntries(suggestionSentences(documentOf(...blocks)));

test.each(["replace", "delete", "insert"])(
  "a %s suggestion has the sentence around its words",
  (kind) => {
    expect(
      sentencesOf(
        paragraph(
          words("Bo reads. Ana is on leave every "),
          words("Friday", suggests("s", kind)),
          words(" in May. Cy writes.")
        )
      )
    ).toEqual({
      s: {
        after: " in May.",
        before: "Ana is on leave every ",
        kind,
        marked: "Friday",
        quoted: "Friday",
      },
    });
  }
);

const code = (...content: ProseMirrorNode[]) => schema.node("code_block", undefined, content);
const every = words("every", suggests("s"));
const friday = words("Friday", suggests("s"));

test.each([
  ["the first words of a block", true, [paragraph(words("Ana", suggests("s")), words(" rests."))]],
  ["the last words of a block", true, [paragraph(words("Ana "), words("rests.", suggests("s")))]],
  ["a whole block", true, [paragraph(words("Ana rests.", suggests("s")))]],
  [
    "the last words of two blocks",
    true,
    [
      paragraph(words("Bo "), words("reads.", suggests("s"))),
      paragraph(words("Ana rests.", suggests("s"))),
    ],
  ],
  [
    "words from the middle of a block to the middle of the next",
    undefined,
    [
      paragraph(words("Bo "), words("reads.", suggests("s"))),
      paragraph(words("Ana", suggests("s")), words(" rests.")),
    ],
  ],
  [
    "the first words of a sentence inside a block",
    undefined,
    [paragraph(words("Bo reads. "), words("Ana", suggests("s")), words(" rests."))],
  ],
  ["the last words of a code block", true, [code(words("a = "), words("1", suggests("s")))]],
  [
    "words of a code block with line breaks alone behind them",
    true,
    [code(words("a = "), words("1", suggests("s")), words("\n\n"))],
  ],
  [
    "words of a code block with more code behind them",
    undefined,
    [code(words("a = "), words("1", suggests("s")), words("\nb"))],
  ],
  ["the first words of a code block", undefined, [code(words("a", suggests("s")), words(" = 1"))]],
  [
    "words from a code block to the end of the next block",
    true,
    [code(words("a = "), words("1", suggests("s"))), paragraph(words("Ana rests.", suggests("s")))],
  ],
  [
    "words from a code block to a line break that stays at the end of the next one",
    undefined,
    [code(words("a = "), words("1", suggests("s"))), code(words("b", suggests("s")), words("\n"))],
  ],
  [
    "words from the middle of a block to the end of a code block",
    true,
    [paragraph(words("Ana "), words("rests.", suggests("s"))), code(words("a", suggests("s")))],
  ],
] as const)("%s stand at the edge of a block: %p", (_name, edge, blocks) => {
  expect(sentencesOf(...blocks).s?.atBlockEdge).toBe(edge);
});

test("words over two sentences start at the first and end at the last", () => {
  expect(
    sentencesOf(
      paragraph(
        words("Bo reads. Ana rests "),
        words("now. Then", suggests("s")),
        words(" Cy writes. Di sings.")
      )
    ).s
  ).toMatchObject({ after: " Cy writes.", before: "Ana rests ", marked: "now. Then" });
});

test("words over two paragraphs are one stretch", () => {
  expect(
    sentencesOf(
      paragraph(words("Bo reads. Ana "), words("rests.", suggests("s"))),
      paragraph(words("Cy writes", suggests("s")), words(" a lot. Di sings."))
    ).s
  ).toMatchObject({ after: " a lot.", before: "Ana ", marked: "rests.\n\nCy writes" });
});

const listItem = (...content: ProseMirrorNode[]) =>
  schema.node("list_item", undefined, [paragraph(...content)]);

test.each([
  ["a hard break", "every Friday", [paragraph(every, hardBreak(), friday)]],
  ["a soft break", "every Friday", [paragraph(every, hardBreak(true), friday)]],
  ["the end of a paragraph", "every Friday", [paragraph(every), paragraph(friday)]],
  [
    "the end of a list item",
    "every Friday",
    [schema.node("bullet_list", undefined, [listItem(every), listItem(friday)])],
  ],
  ["a line break of code", "every\nFriday", [code(words("every\nFriday", suggests("s")))]],
  ["a CRLF and a CR", "every\nFri\nday", [paragraph(words("every\r\nFri\rday", suggests("s")))]],
  ["two spaces", "every  Friday", [paragraph(words("every  Friday", suggests("s")))]],
  [
    "a space in bold text",
    "every Friday",
    [
      paragraph(
        every,
        words(" ", suggests("s"), schema.marks.strong.create()),
        words("Friday", suggests("s"))
      ),
    ],
  ],
  [
    "two spaces, one of which lost the mark",
    " ",
    [paragraph(words("every"), words(" ", suggests("s")), words(" Friday"))],
  ],
])("marked words with %s in them read as the quote %j", (_name, quote, blocks) => {
  expect(sentencesOf(...blocks).s?.quoted).toBe(quote);
});

test("bold words in the middle are one stretch", () => {
  expect(
    sentencesOf(
      paragraph(
        words("Ana rests "),
        words("every ", suggests("s")),
        words("Friday", suggests("s"), schema.marks.strong.create()),
        words(".")
      )
    ).s
  ).toMatchObject({ after: ".", before: "Ana rests ", marked: "every Friday" });
});

test.each([
  ["other words", [words(" and ")]],
  ["a picture", [schema.node("image", { alt: "a cat", src: "https://example.com/cat.png" })]],
])("words with %s between them have no sentence", (_, between) => {
  expect(
    sentencesOf(
      paragraph(
        words("Ana rests on "),
        words("Friday", suggests("s")),
        ...between,
        words("Monday", suggests("s")),
        words(".")
      )
    )
  ).toEqual({});
});

test("one mark in two places has no sentence", () => {
  expect(
    sentencesOf(
      paragraph(words("Ana rests on "), words("Friday", suggests("s"))),
      paragraph(words("Bo reads.")),
      paragraph(words("Ana rests on "), words("Friday", suggests("s")))
    )
  ).toEqual({});
});

test("two suggestions on the same words each have their sentence", () => {
  const found = sentencesOf(
    paragraph(words("Ana rests on "), words("Friday", suggests("a"), suggests("b", "delete")))
  );
  expect(found.a).toMatchObject({ kind: "replace", marked: "Friday" });
  expect(found.b).toMatchObject({ kind: "delete", marked: "Friday" });
});

test("a hard break ends a sentence and a soft one does not", () => {
  expect(
    sentencesOf(
      paragraph(
        words("Bo reads"),
        hardBreak(),
        words("Ana rests"),
        hardBreak(true),
        words("on "),
        words("Friday", suggests("s")),
        hardBreak(),
        words("Cy writes")
      )
    ).s
  ).toMatchObject({ after: "", before: "Ana rests on ", marked: "Friday" });
});

test("a line of code is a sentence", () => {
  expect(
    sentencesOf(
      schema.node("code_block", undefined, [
        words('a := 1\nlog("Hi. '),
        words("You", suggests("s")),
        words('")\nb := 2'),
      ])
    ).s
  ).toMatchObject({ after: '")', before: 'log("Hi. ', inCodeBlock: true, marked: "You" });
});

test("inline code is no code block", () => {
  const inline = schema.marks.inlineCode.create();
  expect(
    sentencesOf(paragraph(words("Run "), words("init", inline, suggests("s")), words(" first."))).s
  ).toEqual({ after: " first.", before: "Run ", kind: "replace", marked: "init", quoted: "init" });
});

function sentenceOf(
  [front = "", marked = "", rest = ""]: readonly string[],
  inCode = false,
  kind = "replace"
) {
  const content = [
    ...(front === "" ? [] : [words(front)]),
    words(marked, suggests("s", kind)),
    ...(rest === "" ? [] : [words(rest)]),
  ];
  return sentencesOf(inCode ? code(...content) : paragraph(...content)).s;
}

test.each(acceptedSentences.map((row) => [row.name, row] as const))(
  "the card of the shared case: %s",
  (_, { card, code: inCode, inserted, text }) => {
    expect(sentenceOf(text, inCode, inserted ? "insert" : "replace")).toMatchObject({
      after: card[1],
      before: card[0],
      marked: text[1],
    });
  }
);

const sentenceSpans = (text: string, inCode: boolean) =>
  [...text.matchAll(inCode ? /[^\n]+/g : /[^\s.!?][^.!?]*[.!?]?/g)].map(({ 0: words, index }) => ({
    from: index,
    to: index + words.trimEnd().length,
  }));

test.each([
  ["Alpha.  Beta.", false],
  ["One. Removed. Three.", false],
  ["Ana rests   now! Bo goes. Cy", false],
  ["safe\n// note\nrun()", true],
  ["if late\n      work()\n\nend", true],
])("every mark in %j has on its card each sentence that its accept changes", (text, inCode) => {
  const missing: string[] = [];
  for (let from = 0; from < text.length; from += 1) {
    for (let to = from + 1; to <= text.length; to += 1) {
      const parts = [text.slice(0, from), text.slice(from, to), text.slice(to)];
      const { after, before } = sentenceOf(parts, inCode) ?? { after: "", before: "" };
      for (const comes of ["", " ", "x", "New."]) {
        const now = parts[0] + comes + parts[2];
        const grown = now.length - text.length;
        const stands = new Set(sentenceSpans(now, inCode).map((each) => `${each.from}:${each.to}`));
        const touch = (at: number) => /^\S\S$/.test(now.slice(at - 1, at + 1));
        for (const old of sentenceSpans(text, inCode)) {
          const outside = old.to <= from || old.from >= to;
          const moved = old.from >= to ? grown : 0;
          const joined = touch(old.from >= to ? old.from + grown : old.to);
          const stood = outside && stands.has(`${old.from + moved}:${old.to + moved}`);
          const byStopAlone = outside && !inCode && !joined;
          const shown = from - before.length <= old.from && old.to <= to + after.length;
          if (stood || byStopAlone || shown) continue;
          const words = text.slice(old.from, old.to);
          missing.push(`${parts[0]}[${parts[1]}]${parts[2]} with "${comes}" has no "${words}"`);
        }
      }
    }
  }
  expect(missing).toEqual([]);
});

test.each([
  ["spaces between two sentences", "Alpha.", " ", "Beta."],
  ["spaces inside a sentence", "Alpha", " ", "beta."],
  ["full-width stops with a comma behind them", "", "\u3002", "\uff0cbeta."],
])("a long run of %s is read once", (_, front, sign, rest) => {
  const run = sign.repeat(100_000);
  const startedAt = performance.now();
  const found = sentencesOf(
    paragraph(
      words(`${front}${run}`),
      words(sign, suggests("first")),
      words(sign, suggests("last")),
      words(`${run}${rest}`)
    )
  );
  const took = performance.now() - startedAt;
  expect([found.first?.before, found.last?.after]).toEqual([`${front}${run}`, `${run}${rest}`]);
  expect(took).toBeLessThan(2_000);
});

test("a table cell with a number alone is a sentence", () => {
  const cell = (...content: ProseMirrorNode[]) =>
    schema.node("table_cell", undefined, [paragraph(...content)]);
  const row = schema.node("table_row", undefined, [
    cell(words("Friday")),
    cell(words("300", suggests("s"))),
  ]);
  const header = schema.node("table_header_row", undefined, [
    schema.node("table_header", undefined, [paragraph(words("Day"))]),
    schema.node("table_header", undefined, [paragraph(words("Count"))]),
  ]);
  expect(sentencesOf(schema.node("table", undefined, [header, row])).s).toMatchObject({
    after: "",
    before: "",
    marked: "300",
  });
});

test("words over two table cells have no sentence", () => {
  const cell = (name: string, text: string) =>
    schema.node(name, undefined, [paragraph(words(text, suggests("s")))]);
  const header = schema.node("table_header_row", undefined, [
    cell("table_header", "Day"),
    cell("table_header", "Count"),
  ]);
  const row = schema.node("table_row", undefined, [
    schema.node("table_cell", undefined, [paragraph(words("Friday"))]),
    schema.node("table_cell", undefined, [paragraph(words("300"))]),
  ]);
  expect(sentencesOf(schema.node("table", undefined, [header, row]))).toEqual({});
});

test("a stop inside inline code ends no sentence", () => {
  expect(
    sentencesOf(
      paragraph(
        words("Bo reads. Run "),
        words("go test ./...", schema.marks.inlineCode.create()),
        words(" before "),
        words("each", suggests("s")),
        words(" merge. Cy writes.")
      )
    ).s
  ).toMatchObject({ after: " merge.", before: "Run go test ./... before " });
});

test.each([
  [
    "See https://example.com/a.b?c=d for more hints early.",
    "See https://example.com/a.b?c=d for more hints ",
  ],
  ["Bo reads. The test a != b fails early.", "The test a != b fails "],
  ["Bo reads! Use the !important flag early.", "Use the !important flag "],
  ["Is it open? Ana rests early.", "Ana rests "],
  ['He asks "why?" Ana rests early.', "Ana rests "],
  ["Bo reads.\u00a0Ana rests early.", "Ana rests "],
  ["安娜休息。博在读书！Ana rests early.", "Ana rests "],
  ["安娜说：「休息。」Ana rests early.", "Ana rests "],
])("in %p the sentence starts where a word does", (text, before) => {
  const [front = "", end] = text.split("early");
  expect(
    sentencesOf(paragraph(words(front), words("early", suggests("s")), words(end ?? ""))).s
  ).toMatchObject({ after: ".", before });
});

test("a sentence ends after a word and not at a sign inside one", () => {
  expect(
    sentencesOf(
      paragraph(
        words("It closes "),
        words("early", suggests("s")),
        words(", see https://example.com/a?b=c&d=e for more. Cy writes.")
      )
    ).s
  ).toMatchObject({ after: ", see https://example.com/a?b=c&d=e for more." });
});

const html = (value: string, ...marks: Mark[]) => schema.node("html", { value }, undefined, marks);

test("words in angle brackets stand in the sentence and end none", () => {
  expect(
    sentencesOf(
      paragraph(
        words("Bo reads. Read the "),
        html("<KEY>"),
        words(" of the issue "),
        words("early", suggests("s")),
        words(" each "),
        html('<a title="Why? Now.">'),
        words(" day. Cy writes.")
      )
    ).s
  ).toMatchObject({
    after: ' each <a title="Why? Now."> day.',
    before: "Read the <KEY> of the issue ",
    marked: "early",
  });
});

test("marked words with angle brackets between them have no sentence", () => {
  expect(
    sentencesOf(
      paragraph(
        words("Read "),
        words("the ", suggests("s")),
        html("<KEY>"),
        words(" early", suggests("s")),
        words(".")
      )
    )
  ).toEqual({});
});
