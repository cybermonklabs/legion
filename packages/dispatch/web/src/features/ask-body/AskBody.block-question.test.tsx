import { beforeAll, expect, spyOn, test } from "bun:test";
import { waitFor } from "@testing-library/react";

import { signedInClient } from "../../__tests__/reloaded-write";
import { api } from "../../api/client";
import type { AskWithTrees } from "../../api/types";
import { renderCard } from "../inbox/ask-card-fixture";
import { loadedEngine, warmMarkdownRenderer } from "../refs/markdown-engine";
import { Body, bodyOf, heldReads, openAsk } from "./ask-body-fixture";

// A decision block's ask whose question the body takes from its document (`useBlockQuestion`).
// The rows draw the question through the Markdown engine, a module loaded on first use
// (`markdown-engine.ts`), so it is loaded before they begin.
beforeAll(warmMarkdownRenderer);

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
    heldReads(signedInClient())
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

// A server that sends no stored tree with a document's text (one older than this change) gets
// main's card: the document's Markdown, parsed by the page.
test("a block ask whose document read holds no stored tree draws its document's Markdown as main does", async () => {
  const client = heldReads(signedInClient());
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
      expect(question?.textContent).toContain("Choose $x$.");
    });
    expect(question?.querySelector("[data-math-source]")).toBeNull();
    expect(question?.textContent).not.toContain("Stored");
  } finally {
    view.unmount();
  }
});

test("a block ask's formula-free card parses its document's Markdown as main does, on a page that cannot create math", async () => {
  const markdown = ":::ask{#decision-2}\nPick **one**.\n\nWhich?\n\n- Ship\n- Hold\n:::\n";
  const client = heldReads(signedInClient());
  client.setQueryData(["artifact", "artifact-design", "text-with-blocks"], {
    ...BLOCK_QUESTION_READ,
    blocks: [{ ...BLOCK_QUESTION_READ.blocks[0], id: "decision-2", to: markdown.length }],
    markdown,
    // A stored reading whose words differ from the Markdown's, so that the card's words show
    // which of the two it drew.
    markdown_tree: {
      content: [
        {
          attrs: { blockId: "decision-2" },
          content: [{ content: [{ text: "Stored words.", type: "text" }], type: "paragraph" }],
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
        block_id: "decision-2",
        question: "The ask's plain question.",
      })}
    />,
    client
  );
  try {
    const question = bodyOf(view.container).querySelector("[data-ask-question]");
    await waitFor(() => {
      expect(question?.querySelector("strong")?.textContent).toBe("one");
    });
    expect(question?.textContent).toContain("Which?");
    expect(question?.textContent).not.toContain("Stored words.");
    expect(question?.textContent).not.toContain("The ask's plain question.");
  } finally {
    view.unmount();
  }
});
