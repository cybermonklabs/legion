import { afterEach, beforeAll, expect, test } from "bun:test";
import type { AskAnswerWithTrees } from "@legion/contracts";
import { cleanup, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { displayTree } from "../../__tests__/display-trees";
import { renderWithQueries as render } from "../../__tests__/query-provider";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { AskAnswerHistory } from "./AskCompletionCard";
import { markdownText } from "./ask-text";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(cleanup);

test("an earlier answer's chosen options are drawn from the trees of their labels", async () => {
  const answers = [
    {
      at: "2026-10-08T01:00:00Z",
      selected: ["Ship **now**", "**Gone**"],
      selected_trees: [displayTree("Ship **soon**"), displayTree("**Went**")],
      text: null,
      user: "alice",
    },
    { at: "2026-10-08T02:00:00Z", selected: ["Hold"], text: null, user: "alice" },
  ] as unknown as AskAnswerWithTrees[];
  const view = render(
    <MemoryRouter>
      <AskAnswerHistory
        answers={answers}
        ask={{ id: "ask-1", issue_key: "CORE-1", question_document: null }}
        renderText={markdownText}
      />
    </MemoryRouter>
  );
  try {
    await userEvent
      .setup()
      .click(view.getByRole("button", { expanded: false, name: "Show 1 earlier answer" }));
    await waitFor(() =>
      expect(
        [...view.container.querySelectorAll("strong")].map((bold) => bold.textContent)
      ).toEqual(["soon", "Went"])
    );
    expect(view.container.textContent).toContain("Ship soon, Went");
  } finally {
    view.unmount();
  }
});
