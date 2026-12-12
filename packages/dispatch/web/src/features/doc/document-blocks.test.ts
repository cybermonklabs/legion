import { beforeAll, expect, test } from "bun:test";

import { loadedEngine } from "../refs/engine-state";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { splitBlocks as splitWith } from "./document-blocks";

// The blocks are the one parser's, which loads lazily; the rows run in random order, so the file
// loads it before its first row.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** `markdown`'s blocks as the engine the page reads with splits them (`splitBlocks`). */
function splitBlocks(markdown: string) {
  const engine = loadedEngine();
  if (engine === undefined) throw new Error("the Markdown engine did not load");
  return splitWith(engine, markdown);
}

test("a fenced code block holding a decision block as an example stays one code block", () => {
  const fenced = [
    "```markdown",
    ':::ask{#example urgency="med"}',
    "Which region goes first?",
    "",
    "- West: The busy one.",
    ":::",
    "```",
  ].join("\n");
  const blocks = splitBlocks(`Before.\n\n${fenced}\n\nAfter.\n`);

  expect(blocks.map((block) => block.kind)).toEqual(["paragraph", "code", "paragraph"]);
  expect(blocks[1].source).toBe(fenced);
});

// An ask holding a callout whose content its rule refuses is no decision block to the one
// parser: the read-only parse draws it as its literal lines, as a reader is shown it, so its
// lines are the blocks they read as, no `ask`, and none of them is lost. The server refuses such
// a block, so no stored version holds one.
test("a decision block whose content its rule refuses splits as the lines it is drawn as", () => {
  const ask = [
    '::::ask{#outer urgency="med"}',
    "Which region goes first?",
    "",
    ':::callout{kind="note"}',
    "The west is the busy one.",
    ":::",
    "::::",
  ].join("\n");
  const blocks = splitBlocks(`${ask}\n\nAfter.\n`);

  expect(blocks.map((block) => block.kind)).not.toContain("ask");
  const held = (text: string) => text.split("\n").filter((line) => line !== "");
  expect(blocks.flatMap((block) => held(block.source))).toEqual(held(`${ask}\n\nAfter.`));
});

test("a table is one block, its header row with it", () => {
  const table = ["| Region | Wave |", "| --- | --- |", "| West | 1 |", "| East | 2 |"].join("\n");
  const blocks = splitBlocks(`${table}\n`);

  expect(blocks).toEqual([{ source: table, kind: "table" }]);
});

test("a list is one block, each of its items with it", () => {
  const list = ["- Announce the dates.", "- Pick the regions.", "  - The two busiest."].join("\n");
  const blocks = splitBlocks(`${list}\n`);

  expect(blocks).toEqual([{ source: list, kind: "list" }]);
});

test("a heading is one block at every depth, whatever follows it", () => {
  const blocks = splitBlocks("# Rollout plan\n\nThe plan.\n\n###### Footnote\n");

  expect(blocks).toEqual([
    { source: "# Rollout plan", kind: "heading" },
    { source: "The plan.", kind: "paragraph" },
    { source: "###### Footnote", kind: "heading" },
  ]);
});

test("every kind of block is cut out, and the blocks re-join to the document", () => {
  const document = [
    "# Rollout plan",
    "",
    "The service ships behind a flag.",
    "",
    "## Decisions",
    "",
    "- Announce the dates.",
    "- Pick the regions.",
    "",
    "| Region | Wave |",
    "| --- | --- |",
    "| West | 1 |",
    "",
    "```ts",
    "const wave = 1;",
    "```",
    "",
    ':::ask{#wave urgency="med"}',
    "Which region goes first?",
    ":::",
    "",
    "> The platform team asked for a rollback path.",
    "",
    "The last paragraph closes the plan.",
    "",
  ].join("\n");
  const blocks = splitBlocks(document);

  expect(blocks.map((block) => block.kind)).toEqual([
    "heading",
    "paragraph",
    "heading",
    "list",
    "table",
    "code",
    "ask",
    "other",
    "paragraph",
  ]);
  expect(`${blocks.map((block) => block.source).join("\n\n")}\n`).toBe(document);
});

test("a document with nothing in it has no blocks", () => {
  expect(splitBlocks("")).toEqual([]);
  expect(splitBlocks("\n\n")).toEqual([]);
});
