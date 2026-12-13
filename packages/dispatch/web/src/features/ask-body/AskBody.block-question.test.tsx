import { beforeAll, expect, spyOn, test } from "bun:test";
import { waitFor } from "@testing-library/react";

import { signedInClient } from "../../__tests__/reloaded-write";
import { api } from "../../api/client";
import type { AskWithTrees } from "../../api/types";
import { renderCard } from "../inbox/ask-card-fixture";
import { loadedEngine, warmMarkdownRenderer } from "../refs/markdown-engine";
import { Body, bodyOf, openAsk } from "./ask-body-fixture";

// A decision block's ask whose question the body takes from its document (`useBlockQuestion`).
// The rows draw the question through the Markdown engine, a module loaded on first use
// (`markdown-engine.ts`), so it is loaded before they begin.
beforeAll(warmMarkdownRenderer);

/** A client signed in as alice whose cache stays fresh, so a row reads nothing it seeded. */
function heldClient() {
  const client = signedInClient();
  client.setDefaultOptions({
    mutations: { retry: false },
    queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
  });
  return client;
}

const BLOCK_QUESTION_MARKDOWN = ":::ask{#decision-1}\nChoose $x$.\n\n- Ship\n- Hold\n:::\n";
const BLOCK_QUESTION_READ = {
  blocks: [
    {
      from: 0,
      id: "decision-1",
      references: { asks: 0, comments: 0 },
      to: BLOCK_QUESTION_MARKDOWN.length,
      token: "block-token",
      type: "ask",
    },
  ],
  markdown: BLOCK_QUESTION_MARKDOWN,
  token: "document-token",
  unsettled: false,
  version: 1,
};

test("a block ask's card draws the document's stored math on a page that cannot create math", async () => {
  expect(loadedEngine()?.parse("Choose $x$.")?.textContent).toBe("Choose $x$.");
  const documentRead = spyOn(api, "getArtifactTextWithBlocks").mockResolvedValue({
    ...BLOCK_QUESTION_READ,
    markdown_tree: {
      content: [
        {
          attrs: { blockId: "decision-1" },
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
              content: [
                {
                  content: [{ content: [{ text: "Ship", type: "text" }], type: "paragraph" }],
                  type: "list_item",
                },
                {
                  content: [{ content: [{ text: "Hold", type: "text" }], type: "paragraph" }],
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
    },
  });
  const { view } = renderCard(
    <Body
      ask={openAsk({
        block_artifact: { id: "artifact-design", primary: false, slug: "design-notes" },
        block_id: "decision-1",
        question: "The ask's plain question.",
      })}
    />,
    heldClient()
  );
  try {
    const question = bodyOf(view.container).querySelector("[data-ask-question]");
    // happy-dom gives KaTeX no standards-mode document, so the drawn node, not KaTeX's output, is
    // what tells a stored formula from text the page parsed again.
    await waitFor(() => {
      expect(question?.querySelectorAll('[data-math="inline"] [data-math-source]')).toHaveLength(1);
    });
    expect(question?.querySelector("[data-math-source]")?.textContent).toBe("x");
    expect(question?.textContent).toContain("Choose ");
    expect(question?.textContent).not.toContain("$x$");
    expect(question?.textContent).not.toContain("The ask's plain question.");
    expect(question?.querySelector("ul")).toBeNull();
  } finally {
    view.unmount();
    documentRead.mockRestore();
  }
});

test("a block ask without a document tree keeps its own question and question tree", async () => {
  const client = heldClient();
  client.setQueryData(["artifact", "artifact-design", "text-with-blocks"], BLOCK_QUESTION_READ);
  const ask: AskWithTrees = {
    ...openAsk({
      block_artifact: { id: "artifact-design", primary: false, slug: "design-notes" },
      block_id: "decision-1",
      question: "Stored $y$.",
    }),
    question_tree: {
      content: [
        {
          content: [
            { text: "Stored ", type: "text" },
            { content: [{ text: "y", type: "text" }], type: "math_inline" },
            { text: ".", type: "text" },
          ],
          type: "paragraph",
        },
      ],
      type: "doc",
    },
  };
  const { view } = renderCard(<Body ask={ask} />, client);
  try {
    const question = bodyOf(view.container).querySelector("[data-ask-question]");
    await waitFor(() => {
      expect(question?.querySelectorAll('[data-math="inline"] [data-math-source]')).toHaveLength(1);
    });
    expect(question?.querySelector("[data-math-source]")?.textContent).toBe("y");
    expect(question?.textContent).toContain("Stored ");
    expect(question?.textContent).not.toContain("$y$");
    expect(question?.textContent).not.toContain("Choose");
  } finally {
    view.unmount();
  }
});
