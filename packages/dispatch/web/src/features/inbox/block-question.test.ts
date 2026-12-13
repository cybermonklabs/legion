import { beforeAll, describe, expect, test } from "bun:test";

import { loadedEngine } from "../refs/engine-state";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { blockQuestionMarkdown } from "./block-question";

// The question is read by the one parser, which loads lazily; the rows run in random order, so
// the file loads it before its first row.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** The engine the page reads with, which the file loads once. */
function engine() {
  const loaded = loadedEngine();
  if (loaded === undefined) throw new Error("the Markdown engine did not load");
  return loaded;
}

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
    expect(blockQuestionMarkdown(engine(), markdown, blocks, "cold-start")).toBe(
      "Should a cold start replay the whole ledger?\n\n**Recommended: from the snapshot.** The mirror is back sooner."
    );
  });

  test("is undefined where the document holds no such decision block", () => {
    expect(blockQuestionMarkdown(engine(), markdown, blocks, "other")).toBeUndefined();
  });
});
