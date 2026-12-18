import { describe, expect, test } from "bun:test";
import { mathCreatable } from "@legion/proof-editor/creatable";

import type { BlockSchema, DisplayTree } from "../../api/types";
import { compiledBlockSchema } from "../doc/schema";
import { blockQuestionMarkdown, blockQuestionOf, blockQuestionTree } from "./block-question";

const markdown = [
  "# Cold start",
  "",
  ':::ask{#cold-start urgency="med"}',
  "Should a cold start replay the whole ledger?",
  "",
  "**Recommended: from the snapshot.** The mirror is back sooner.",
  "",
  "- Full replay: Every lease.",
  "- From the snapshot: What came after it.",
  ":::",
  "",
].join("\n");

const from = markdown.indexOf(":::ask");
const blocks = [{ from, id: "cold-start", to: markdown.lastIndexOf(":::") + 3, type: "ask" }];

/** The manifest of a build that creates math, as a staged build makes it (`compiledBlockSchema`). */
const creatingSchema: BlockSchema = {
  ...compiledBlockSchema,
  nodes: compiledBlockSchema.nodes?.map((node) =>
    node.name === "math_inline" || node.name === "math_block"
      ? { ...node, creatable_since: compiledBlockSchema.version }
      : node
  ),
};

describe("blockQuestionMarkdown", () => {
  test("is the block's question as the document holds it, its marks kept and its options left out", () => {
    expect(blockQuestionMarkdown(markdown, blocks, "cold-start")).toBe(
      "Should a cold start replay the whole ledger?\n\n**Recommended: from the snapshot.** The mirror is back sooner."
    );
  });

  test("is undefined where the document holds no such decision block", () => {
    expect(blockQuestionMarkdown(markdown, blocks, "other")).toBeUndefined();
  });

  test("where the build creates math, reads the block's range as UTF-8 bytes, so a prefix outside ASCII moves no line of it", () => {
    expect(mathCreatable(creatingSchema)).toBe(true);
    const prefix = "😀 ".repeat(64);
    const prefixed = `${prefix}\n\n${markdown}`;
    const shift = new TextEncoder().encode(`${prefix}\n\n`).length;
    const shifted = blocks.map((block) => ({
      ...block,
      from: block.from + shift,
      to: block.to + shift,
    }));
    expect(blockQuestionMarkdown(prefixed, shifted, "cold-start", creatingSchema)).toBe(
      blockQuestionMarkdown(markdown, blocks, "cold-start", creatingSchema)
    );
  });

  test("where the build creates no math, cuts the block's range as string indexes, so a prefix outside ASCII moves it", () => {
    expect(mathCreatable(compiledBlockSchema)).toBe(false);
    // Each emoji is four bytes and two string indexes, so the range is cut 40 characters past the
    // block's start: in its question's first line, which is then read as the opening line.
    const prefix = "😀".repeat(20);
    const prefixed = `${prefix}\n\n${markdown}`;
    const shift = new TextEncoder().encode(`${prefix}\n\n`).length;
    const shifted = blocks.map((block) => ({
      ...block,
      from: block.from + shift,
      to: block.to + shift,
    }));
    expect(blockQuestionMarkdown(prefixed, shifted, "cold-start")).toBe(
      "**Recommended: from the snapshot.** The mirror is back sooner."
    );
  });

  test("where the build creates math, leaves out the quote prefix of each line where the block stands in a quote", () => {
    const lines = markdown.split("\n");
    const quoted = [
      ...lines.slice(0, 2),
      ...lines.slice(2, 10).map((line) => (line === "" ? ">" : `> ${line}`)),
      ...lines.slice(10),
    ].join("\n");
    const start = quoted.indexOf(":::ask");
    const end = quoted.lastIndexOf(":::") + 3;
    expect(quoted.slice(start, end).split("\n").at(-1)).toBe("> :::");
    expect(
      blockQuestionMarkdown(
        quoted,
        [{ ...blocks[0], from: start, to: end }],
        "cold-start",
        creatingSchema
      )
    ).toBe(blockQuestionMarkdown(markdown, blocks, "cold-start", creatingSchema));
  });

  test("where the build creates math, finds the quote prefix where the closing fence is longer than three colons", () => {
    const lines = markdown.split("\n");
    const quoted = [
      ...lines.slice(0, 2),
      ...lines
        .slice(2, 10)
        .map((line) => (line === "" ? ">" : `> ${line.replace(/^:::/, "::::")}`)),
      ...lines.slice(10),
    ].join("\n");
    const start = quoted.indexOf("::::ask");
    const end = quoted.lastIndexOf("::::") + 4;
    expect(quoted.slice(start, end).split("\n").at(-1)).toBe("> ::::");
    expect(
      blockQuestionMarkdown(
        quoted,
        [{ ...blocks[0], from: start, to: end }],
        "cold-start",
        creatingSchema
      )
    ).toBe(blockQuestionMarkdown(markdown, blocks, "cold-start", creatingSchema));
  });

  test("where the build creates no math, keeps each line of a quoted block as it is cut, its quote prefix in it", () => {
    expect(mathCreatable(compiledBlockSchema)).toBe(false);
    const lines = markdown.split("\n");
    const quoted = [
      ...lines.slice(0, 2),
      ...lines.slice(2, 10).map((line) => (line === "" ? ">" : `> ${line}`)),
      ...lines.slice(10),
    ].join("\n");
    const start = quoted.indexOf(":::ask");
    const end = quoted.lastIndexOf(":::") + 3;
    // No line opens with an option's `- ` or a fence, so every line after the opening one is read.
    expect(
      blockQuestionMarkdown(quoted, [{ ...blocks[0], from: start, to: end }], "cold-start")
    ).toBe(
      [
        "> Should a cold start replay the whole ledger?",
        ">",
        "> **Recommended: from the snapshot.** The mirror is back sooner.",
        ">",
        "> - Full replay: Every lease.",
        "> - From the snapshot: What came after it.",
        "> :::",
      ].join("\n")
    );
  });
});

describe("blockQuestionTree", () => {
  const tree: DisplayTree = {
    content: [
      {
        attrs: { blockId: "other" },
        content: [{ content: [{ text: "Another question.", type: "text" }], type: "paragraph" }],
        type: "ask",
      },
      {
        content: [
          {
            attrs: { blockId: "cold-start" },
            content: [
              {
                content: [
                  { text: "Choose ", type: "text" },
                  { content: [{ text: "x", type: "text" }], type: "math_inline" },
                  { text: ".", type: "text" },
                ],
                type: "paragraph",
              },
              {
                content: [{ marks: [{ type: "strong" }], text: "Use the snapshot.", type: "text" }],
                type: "paragraph",
              },
              {
                content: [
                  {
                    content: [
                      {
                        content: [{ text: "Full replay", type: "text" }],
                        type: "paragraph",
                      },
                    ],
                    type: "list_item",
                  },
                ],
                type: "bullet_list",
              },
            ],
            type: "ask",
          },
        ],
        type: "blockquote",
      },
      {
        attrs: { id: "wrong-attribute" },
        content: [{ content: [{ text: "Not this question.", type: "text" }], type: "paragraph" }],
        type: "ask",
      },
      {
        attrs: { blockId: "not-an-ask" },
        content: [{ text: "Not a question.", type: "text" }],
        type: "paragraph",
      },
    ],
    type: "doc",
  };

  test("selects the ask by blockId at any depth and keeps only its question paragraphs", () => {
    expect(blockQuestionTree(tree, "cold-start")).toEqual({
      content: [
        {
          content: [
            { text: "Choose ", type: "text" },
            { content: [{ text: "x", type: "text" }], type: "math_inline" },
            { text: ".", type: "text" },
          ],
          type: "paragraph",
        },
        {
          content: [{ marks: [{ type: "strong" }], text: "Use the snapshot.", type: "text" }],
          type: "paragraph",
        },
      ],
      type: "doc",
    });
    expect(blockQuestionTree(tree, "other")).toEqual({
      content: [{ content: [{ text: "Another question.", type: "text" }], type: "paragraph" }],
      type: "doc",
    });
  });

  test("keeps every child of the ask in order, a quote and a display formula among them, but its options list and the reading it closes with", () => {
    const paragraph = (text: string): DisplayTree => ({
      content: [{ text, type: "text" }],
      type: "paragraph",
    });
    const question: DisplayTree[] = [
      paragraph("Which store keeps the lease?"),
      { content: [paragraph("Context.")], type: "blockquote" },
      { content: [{ text: "x^2", type: "text" }], type: "math_block" },
      paragraph("Pick one."),
    ];
    const ask: DisplayTree = {
      attrs: { blockId: "store" },
      content: [
        ...question,
        {
          content: [
            { content: [paragraph("Postgres")], type: "list_item" },
            { content: [paragraph("Redis")], type: "list_item" },
          ],
          type: "bullet_list",
        },
        {
          attrs: { blockId: "store-reading" },
          content: [paragraph("Postgres, for its locks.")],
          type: "reading",
        },
      ],
      type: "ask",
    };
    expect(blockQuestionTree({ content: [ask], type: "doc" }, "store")).toEqual({
      content: question,
      type: "doc",
    });
  });

  test("is undefined without an ask whose blockId matches", () => {
    expect(blockQuestionTree(undefined, "cold-start")).toBeUndefined();
    for (const id of ["missing", "wrong-attribute", "not-an-ask"]) {
      expect(blockQuestionTree(tree, id)).toBeUndefined();
    }
  });
});

describe("blockQuestionOf", () => {
  // The stored reading of the cold-start question's paragraph, whose words differ from the block's
  // Markdown so that a test can tell which of the two a card was given.
  const storedParagraph = (formula: boolean): DisplayTree => ({
    content: formula
      ? [
          { text: "Stored ", type: "text" },
          { content: [{ text: "x", type: "text" }], type: "math_inline" },
        ]
      : [{ text: "Stored words.", type: "text" }],
    type: "paragraph",
  });
  const storedDocument = (formula: boolean): DisplayTree => ({
    content: [
      {
        attrs: { blockId: "cold-start" },
        content: [
          storedParagraph(formula),
          {
            content: [
              {
                content: [{ content: [{ text: "Full replay", type: "text" }], type: "paragraph" }],
                type: "list_item",
              },
            ],
            type: "bullet_list",
          },
        ],
        type: "ask",
      },
    ],
    type: "doc",
  });
  const question =
    "Should a cold start replay the whole ledger?\n\n**Recommended: from the snapshot.** The mirror is back sooner.";

  test("where the build creates no math and the stored question holds no formula, is main's Markdown alone", () => {
    expect(mathCreatable(compiledBlockSchema)).toBe(false);
    const read = { blocks, markdown, markdown_tree: storedDocument(false) };
    expect(blockQuestionOf(read, "cold-start")).toEqual({ markdown: question });
  });

  test("where the build creates no math, takes the stored question that holds a formula", () => {
    const read = { blocks, markdown, markdown_tree: storedDocument(true) };
    expect(blockQuestionOf(read, "cold-start")).toEqual({
      markdown: question,
      tree: { content: [storedParagraph(true)], type: "doc" },
    });
  });

  test("where the build creates math, takes the stored question though it holds no formula", () => {
    const read = { blocks, markdown, markdown_tree: storedDocument(false) };
    expect(blockQuestionOf(read, "cold-start", creatingSchema)).toEqual({
      markdown: question,
      tree: { content: [storedParagraph(false)], type: "doc" },
    });
  });
});
