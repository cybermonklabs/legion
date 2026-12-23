import { beforeAll, expect, test } from "bun:test";

import { displayTree } from "../../__tests__/display-trees";
import type { DecisionEntry } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { changeAnchor } from "./change-anchor";
import { decisionRef, KEY } from "./decision-fixture";

function entry(
  blockId: string,
  body: string
): Pick<DecisionEntry, "document" | "ref" | "text" | "text_tree"> {
  const text = `:::decision{#${blockId}}\n${body}\n:::\n`;
  return {
    document: {
      artifact_id: "artifact-spec",
      block: `${KEY}/spec#${blockId}`,
      block_id: blockId,
      ref: `dispatch://${KEY}/spec`,
    },
    ref: decisionRef(blockId),
    text,
    text_tree: displayTree(text),
  };
}

const ABOVE = entry("d0", "## Keep the model pure\n\nKeep the model pure. Draw it once.");
const OWN = entry("d1", "## Draw it once\n\nDraw it once.");

function twoDecisionsText(intro: string): string {
  return `# Spec of CORE-1\n\n${intro}\n\n## Decisions\n\n${ABOVE.text}\n${OWN.text}`;
}

beforeAll(async () => {
  await warmMarkdownRenderer();
});

test("a Change names which place of the quote is its decision's own", () => {
  const document = displayTree(twoDecisionsText("The decisions this issue made."));
  expect(changeAnchor(OWN, document)).toEqual({
    occurrence: 1,
    quote: "Draw it once.",
  });
});

test("a Change counts its quote's places over its decision's document's reading", () => {
  const document = displayTree(
    twoDecisionsText("Draw it once. That is the rule of every decision below.")
  );
  expect(
    changeAnchor(OWN, document),
    "the Change's place was not counted over the reading of its decision's document"
  ).toEqual({ occurrence: 2, quote: "Draw it once." });
});

// The server sends no reading of a text whose tree it could not encode (`pmdoc.DisplayJSON`
// answers none, and the reader is left the markdown beside it), so a Change reads the decision's
// stored words (`storedReading`): it quotes the same words as from the reading, at the same place.
test("a decision the read sent no reading of is anchored by its stored words, at its own place", () => {
  const document = displayTree(twoDecisionsText("The decisions this issue made."));
  expect(changeAnchor({ ...OWN, text_tree: undefined }, document)).toEqual({
    occurrence: 1,
    quote: "Draw it once.",
  });
});
