import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";

import { mockBrowserNetwork } from "../../__tests__/browser-network-fixture";
import { displayTree } from "../../__tests__/display-trees";
import { api } from "../../api/client";
import type { DecisionEntry } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { changeAnchor, readChangeAnchor } from "./change-anchor";
import { decisionRef, KEY } from "./decision-fixture";

/**
 * The place a Change of a decision is anchored on (`changeAnchor`), as the Change of every
 * surface writes it: today's Decisions tab and comments margin through the decision card, and
 * the new issue page's `DecisionActions.tsx`. These cases came from `DecisionActions.test.tsx`
 * with the functions they test (R22); the send that reads the decision's document is each
 * caller's, and its own tests read it.
 */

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

/** Two decisions of the spec whose first blocks both hold "Draw it once.", the second's whole: a
 *  Change of the second quotes words that stand more than once in the spec. */
const ABOVE = entry("d0", "## Keep the model pure\n\nKeep the model pure. Draw it once.");
const OWN = entry("d1", "## Draw it once\n\nDraw it once.");

/** The spec that holds `ABOVE` and `OWN` in its `## Decisions` part, below its title and
 *  `intro`. */
function twoDecisionsText(intro: string): string {
  return `# Spec of CORE-1\n\n${intro}\n\n## Decisions\n\n${ABOVE.text}\n${OWN.text}`;
}

beforeAll(async () => {
  await warmMarkdownRenderer();
});

// Decision 92: two decisions can open with the same sentence, and Dispatch refuses a quote that
// matches more than one place unless the write names which. A Change names its own decision's
// place: here the quote also stands, earlier, in the decision above it, so it is the second.
test("a Change names which place of the quote is its decision's own", () => {
  const document = displayTree(twoDecisionsText("The decisions this issue made."));
  expect(changeAnchor(OWN, document)).toEqual({
    occurrence: 1,
    quote: "Draw it once.",
  });
});

// Decision 92 as amended: the server counts a quote's places over the whole document the decision's
// block stands in, so a Change counts over its reading (`markdown_tree`), never over the decisions
// read alone. Here the spec's intro, which no decision holds, quotes the decision too, so its own
// place is the third: a count over the decisions read says the second.
test("a Change counts its quote's places over its decision's document's reading", () => {
  const document = displayTree(
    twoDecisionsText("Draw it once. That is the rule of every decision below.")
  );
  expect(
    changeAnchor(OWN, document),
    "the Change's place was not counted over the reading of its decision's document"
  ).toEqual({ occurrence: 2, quote: "Draw it once." });
});

test("an offline Change takes the quote-only path without starting a document read", async () => {
  const browser = mockBrowserNetwork();
  const client = new QueryClient();
  const read = spyOn(api, "getArtifactText");
  const quote = "Draw it once.";
  try {
    await browser.set(false);
    await expect(readChangeAnchor(client, OWN, "decisions-1", quote)).resolves.toEqual({ quote });
    expect(read).not.toHaveBeenCalled();
    expect(client.getQueryState(["artifact", "decisions-1", "text"])).toBeUndefined();
  } finally {
    read.mockRestore();
    client.clear();
    await browser.restore();
  }
});
