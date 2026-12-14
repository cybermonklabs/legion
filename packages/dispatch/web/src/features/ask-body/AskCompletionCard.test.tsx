import { beforeAll, expect, test } from "bun:test";
import { waitFor, within } from "@testing-library/react";

import { signedInClient } from "../../__tests__/reloaded-write";
import type { AskOptionWithTrees, AskWithTrees, DisplayTree } from "../../api/types";
import { renderCard } from "../inbox/ask-card-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { AskCompletionCard } from "./AskCompletionCard";
import { AskOptionList, recordOptionRows } from "./AskOptionList";
import { ASKER, heldReads, openAsk } from "./ask-body-fixture";

beforeAll(warmMarkdownRenderer);

function formulaTree(href: string, source: string): DisplayTree {
  return {
    type: "doc",
    content: [
      {
        type: "paragraph",
        content: [
          { type: "text", text: "Same", marks: [{ type: "link", attrs: { href } }] },
          { type: "text", text: " " },
          { type: "math_inline", content: [{ type: "text", text: source }] },
        ],
      },
    ],
  };
}

function plainTree(text: string): DisplayTree {
  return { type: "doc", content: [{ type: "paragraph", content: [{ type: "text", text }] }] };
}

/** What each row of an option list draws, apart from whether it is ticked. */
function rowDrawings(list: HTMLElement) {
  return within(list)
    .getAllByRole("listitem")
    .map((row) => ({
      links: [...row.querySelectorAll("a")].map((link) => link.getAttribute("href")),
      math: [...row.querySelectorAll("[data-math-source]")].map((math) => math.textContent),
      text: row.textContent?.replace(/^✓/, ""),
    }));
}

test("an answered ask's rows draw as its open rows do, each from its own current option, ticked wherever the answer names its label", async () => {
  const answer = {
    at: "2026-10-08T01:00:00Z",
    selected: ["Same x", "Removed"],
    selected_trees: [formulaTree("https://release.test/answered", "x"), plainTree("Removed")],
    text: null,
    user: "alice",
  };
  const cases: AskOptionWithTrees[][] = [
    [
      {
        description: "first reason",
        label: "Same x",
        label_tree: formulaTree("https://release.test/first", "x"),
      },
      { description: "second reason", label: "Same x", label_tree: plainTree("Same x") },
      { label: "Other choice" },
    ],
    // The formula option's line changed after the answer, and the lines traded places.
    [
      { label: "Other choice" },
      { description: "second reason", label: "Same x", label_tree: plainTree("Same x") },
      {
        description: "first reason",
        label: "Same x",
        label_tree: formulaTree("https://release.test/edited", "y"),
      },
    ],
  ];
  for (const options of cases) {
    const ask: AskWithTrees = {
      ...openAsk({ author: ASKER, multiple: true }),
      answer,
      options,
      state: "answered",
    };
    const { view: open } = renderCard(
      <AskOptionList rows={recordOptionRows(options)} />,
      heldReads(signedInClient())
    );
    const { view } = renderCard(
      <AskCompletionCard artifactSlug={undefined} ask={ask} edits={[]} />,
      heldReads(signedInClient())
    );
    try {
      await waitFor(() => {
        expect(open.container.querySelectorAll('[data-math-state="ready"]')).toHaveLength(1);
        expect(view.container.querySelector('[data-math-state="ready"]')).not.toBeNull();
      });
      const answered = within(view.container).getByRole("list", { name: "Options" });
      expect(rowDrawings(answered)).toEqual(
        rowDrawings(within(open.container).getByRole("list", { name: "Options" }))
      );
      expect(
        within(answered)
          .getAllByRole("listitem")
          .map((row) => row.getAttribute("data-selected"))
      ).toEqual(options.map((option) => String(option.label === "Same x")));
    } finally {
      view.unmount();
      open.unmount();
    }
  }
});

test.each([
  [
    "Ship",
    ["✓ShipRelease after review", "Hold", "Later"],
    ["Later", "Hold", "✓ShipRelease after review"],
  ],
  [
    "Hold",
    ["ShipRelease after review", "✓Hold", "Later"],
    ["Later", "✓Hold", "ShipRelease after review"],
  ],
] as const)(
  "ordinary option rows keep their current order when %s is chosen",
  async (label, before, after) => {
    const ship = {
      description: "Release after review",
      description_tree: {
        type: "doc",
        content: [
          {
            type: "paragraph",
            content: [
              { type: "text", text: "Release after " },
              { type: "text", text: "review", marks: [{ type: "strong" }] },
            ],
          },
        ],
      },
      label: "Ship",
    };
    const ask: AskWithTrees = {
      ...openAsk({ author: ASKER }),
      answer: {
        at: "2026-10-08T01:00:00Z",
        selected: [label],
        selected_trees: [
          {
            type: "doc",
            content: [{ type: "paragraph", content: [{ type: "text", text: label }] }],
          },
        ],
        text: null,
        user: "alice",
      },
      options: [ship, { label: "Hold" }, { label: "Later" }],
      state: "answered",
    };
    const { rerender, view } = renderCard(
      <AskCompletionCard artifactSlug={undefined} ask={ask} edits={[]} />,
      heldReads(signedInClient())
    );
    try {
      await waitFor(() =>
        expect(
          within(view.getByRole("list", { name: "Options" }))
            .getAllByRole("listitem")
            .map((row) => row.textContent)
        ).toEqual([...before])
      );
      expect(
        within(view.getByRole("list", { name: "Options" })).getByText("review", {
          selector: "strong",
        })
      ).toBeTruthy();
      rerender(
        <AskCompletionCard
          artifactSlug={undefined}
          ask={{
            ...ask,
            options: [{ label: "Later" }, { label: "Hold" }, ship],
          }}
          edits={[]}
        />
      );
      await waitFor(() =>
        expect(
          within(view.getByRole("list", { name: "Options" }))
            .getAllByRole("listitem")
            .map((row) => row.textContent)
        ).toEqual([...after])
      );
    } finally {
      view.unmount();
    }
  }
);
