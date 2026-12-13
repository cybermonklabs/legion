import { describe, expect, test } from "bun:test";

import type { DisplayTree } from "../../api/types";
import { blockQuestionMarkdown, blockQuestionTree } from "./block-question";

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

describe("blockQuestionMarkdown", () => {
  test("is the block's question as the document holds it, its marks kept and its options left out", () => {
    expect(blockQuestionMarkdown(markdown, blocks, "cold-start")).toBe(
      "Should a cold start replay the whole ledger?\n\n**Recommended: from the snapshot.** The mirror is back sooner."
    );
  });

  test("is undefined where the document holds no such decision block", () => {
    expect(blockQuestionMarkdown(markdown, blocks, "other")).toBeUndefined();
  });

  test("reads the block's range as UTF-8 bytes, so a prefix outside ASCII moves no line of it", () => {
    const prefix = "😀 ".repeat(64);
    const prefixed = `${prefix}\n\n${markdown}`;
    const shift = new TextEncoder().encode(`${prefix}\n\n`).length;
    const shifted = blocks.map((block) => ({
      ...block,
      from: block.from + shift,
      to: block.to + shift,
    }));
    expect(blockQuestionMarkdown(prefixed, shifted, "cold-start")).toBe(
      blockQuestionMarkdown(markdown, blocks, "cold-start")
    );
  });

  test("leaves out the quote prefix of each line where the block stands in a quote", () => {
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
      blockQuestionMarkdown(quoted, [{ ...blocks[0], from: start, to: end }], "cold-start")
    ).toBe(blockQuestionMarkdown(markdown, blocks, "cold-start"));
  });

  test("finds the quote prefix where the closing fence is longer than three colons", () => {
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
      blockQuestionMarkdown(quoted, [{ ...blocks[0], from: start, to: end }], "cold-start")
    ).toBe(blockQuestionMarkdown(markdown, blocks, "cold-start"));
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

  test("is undefined without an ask whose blockId matches", () => {
    expect(blockQuestionTree(undefined, "cold-start")).toBeUndefined();
    for (const id of ["missing", "wrong-attribute", "not-an-ask"]) {
      expect(blockQuestionTree(tree, id)).toBeUndefined();
    }
  });
});
