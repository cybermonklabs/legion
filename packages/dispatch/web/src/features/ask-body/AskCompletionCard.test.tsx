import { beforeAll, expect, test } from "bun:test";
import { waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { displayTree } from "../../__tests__/display-trees";
import { signedInClient } from "../../__tests__/reloaded-write";
import { answerAskAnswers } from "../../__tests__/send-answers";
import type { AskWithTrees, DisplayTree } from "../../api/types";
import { renderCard } from "../inbox/ask-card-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { AskCompletionCard } from "./AskCompletionCard";
import { ASKER, Body, bodyOf, heldReads, openAsk } from "./ask-body-fixture";

beforeAll(warmMarkdownRenderer);

test("a native option answer keeps its stored labels at current option positions after only the options change", async () => {
  const label = "Ship $x$";
  const native: DisplayTree = {
    type: "doc",
    content: [
      {
        type: "paragraph",
        content: [
          {
            type: "text",
            text: "Ship",
            marks: [
              { type: "strong" },
              { type: "link", attrs: { href: "https://release.test/original" } },
            ],
          },
          { type: "text", text: " " },
          { type: "math_inline", content: [{ type: "text", text: "x" }] },
        ],
      },
    ],
  };
  const before: AskWithTrees = {
    ...openAsk({ author: ASKER, multiple: true }),
    options: [{ label, label_tree: native }, { label: "Hold" }, { label: "Later" }],
  };
  const stored: AskWithTrees = {
    ...before,
    answer: {
      at: "2026-10-08T01:00:00Z",
      selected: ["Hold", label],
      selected_trees: [
        {
          type: "doc",
          content: [{ type: "paragraph", content: [{ type: "text", text: "Hold" }] }],
        },
        native,
      ],
      text: null,
      user: "alice",
    },
    state: "answered",
  };
  const sent = answerAskAnswers().mockResolvedValue(stored);
  const { rerender, view } = renderCard(<Body ask={before} />, heldReads(signedInClient()));
  const expectStoredAnswer = async (labels: readonly string[]) => {
    await waitFor(() => {
      const rows = [...view.container.querySelectorAll('[data-selected="true"]')];
      expect(rows).toHaveLength(2);
      expect(
        rows.map((row) => row.querySelector("a")?.textContent ?? row.textContent?.replace(/^✓/, ""))
      ).toEqual([...labels]);
      const ship = rows.find((row) => row.querySelector("a")?.textContent === "Ship");
      expect(ship?.querySelector("strong")?.textContent).toBe("Ship");
      expect(ship?.querySelector("a")?.getAttribute("href")).toBe("https://release.test/original");
      expect(ship?.querySelector('[data-math-state="ready"] .katex')).not.toBeNull();
    });
    expect(view.container.querySelectorAll('[data-selected="true"] [data-math]')).toHaveLength(1);
    expect(
      view.container.querySelector('[data-selected="true"] [data-math-source]')?.textContent
    ).toBe("x");
    const chosenLinks = view.container.querySelectorAll('[data-selected="true"] a');
    expect(chosenLinks).toHaveLength(1);
    expect(view.container.querySelectorAll('[data-selected="true"] em')).toHaveLength(0);
  };
  try {
    const user = userEvent.setup();
    const body = within(bodyOf(view.container));
    await user.click(await body.findByRole("checkbox", { name: "Hold" }));
    await user.click(body.getByRole("checkbox", { name: /^Ship/ }));
    await user.click(body.getByRole("button", { name: "Answer" }));
    await expectStoredAnswer(["Ship", "Hold"]);
    expect(sent.mock.calls[0]?.[1]).toEqual({
      expected_edited_at: null,
      selected: ["Hold", "Ship $x$"],
    });

    rerender(<AskCompletionCard artifactSlug={undefined} ask={stored} edits={[]} />);
    await expectStoredAnswer(["Ship", "Hold"]);
    rerender(
      <AskCompletionCard
        artifactSlug={undefined}
        ask={{
          ...stored,
          options: [
            { label: "Later" },
            { label: "Hold", label_tree: displayTree("*Hold*") },
            {
              label,
              label_tree: displayTree("*[Ship](https://release.test/edited)* $x$"),
            },
            {
              label,
              label_tree: displayTree("[Ship](https://release.test/duplicate) $x$"),
            },
          ],
        }}
        edits={[]}
      />
    );
    await expectStoredAnswer(["Hold", "Ship"]);
    expect(view.container.querySelector('a[href="https://release.test/edited"]')).toBeNull();
    await waitFor(() => {
      const duplicate = view.container.querySelector('a[href="https://release.test/duplicate"]');
      expect(duplicate).not.toBeNull();
      expect(duplicate?.closest("li")).toHaveAttribute("data-selected", "false");
    });
  } finally {
    view.unmount();
  }
});

test("chosen labels without snapshots keep the ask consumer's rich rendering and labels no longer offered", async () => {
  const ask: AskWithTrees = {
    ...openAsk({ author: ASKER, multiple: true }),
    answer: {
      at: "2026-10-08T01:00:00Z",
      selected: ["**Ship**", "Removed"],
      text: null,
      user: "alice",
    },
    options: [{ label: "**Ship**", label_tree: displayTree("*Ship*") }, { label: "Hold" }],
    state: "answered",
  };
  const { view } = renderCard(
    <AskCompletionCard artifactSlug={undefined} ask={ask} edits={[]} />,
    heldReads(signedInClient())
  );
  try {
    await waitFor(() => {
      const chosen = view.container.querySelectorAll('[data-selected="true"]');
      expect(chosen).toHaveLength(2);
      expect(chosen[0]?.querySelector("strong")?.textContent).toBe("Ship");
      expect(chosen[1]?.textContent).toBe("✓Removed");
      expect(
        within(view.getByRole("list", { name: "Options" }))
          .getAllByRole("listitem")
          .map((row) => row.textContent)
      ).toEqual(["✓Ship", "Hold", "✓Removed"]);
    });
    expect(view.container.querySelectorAll('[data-selected="true"] em')).toHaveLength(0);
  } finally {
    view.unmount();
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
