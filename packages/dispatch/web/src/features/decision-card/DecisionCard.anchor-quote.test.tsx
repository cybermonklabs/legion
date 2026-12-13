import { beforeAll, expect, test } from "bun:test";
import { screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { renderWithQueries } from "../../__tests__/query-provider";
import {
  READING_MATH_CLOSED_QUOTE,
  READING_MATH_LINE,
  READING_MATH_TEXT,
  READING_MATH_TEXT_TREE,
  READING_MATH_TREE,
} from "../../__tests__/reading-math";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { anchorQuote } from "./change-anchor";
import { type CardDecision, DecisionCard } from "./DecisionCard";
import { DECISION_ACT_WORDS } from "./decision-card-words";

beforeAll(warmMarkdownRenderer);

for (const [nodeType, tree, expected] of [
  ["native-math", READING_MATH_TREE, READING_MATH_CLOSED_QUOTE],
  ["literal-text", READING_MATH_TEXT_TREE, READING_MATH_LINE],
] as const) {
  test(`anchor-quote: the decision change form shows the ${nodeType} quote as characters`, async () => {
    const quote = anchorQuote({ text: READING_MATH_TEXT, text_tree: tree });
    expect(quote).toBe(expected);
    if (quote === undefined) throw new Error("The decision produced no anchor quote.");
    const decision: CardDecision = {
      asks: [],
      changed_at: "2026-11-19T11:30:00Z",
      heading: "Compare the formulas",
      kind: "agent",
      links: [],
      replaced: false,
      text: "Compare the formulas.",
      unsure: false,
      waiting_review: true,
    };
    const view = renderWithQueries(
      <MemoryRouter>
        <DecisionCard
          authorLine={false}
          change={{ change: () => {}, error: null, pending: false, quote }}
          decision={decision}
          heading={{ node: decision.heading, words: decision.heading }}
          paths={{ ask: (id) => `/asks/${id}`, statement: () => "/issues/CORE-1/spec" }}
          renderText={({ markdown }) => <p>{markdown}</p>}
        />
      </MemoryRouter>
    );
    try {
      await userEvent
        .setup()
        .click(screen.getByRole("button", { name: DECISION_ACT_WORDS.change }));
      const shown = screen.getByTestId("decision-quote");
      expect(shown.textContent).toBe(expected);
      expect(shown.querySelector("[data-math]")).toBeNull();
    } finally {
      view.unmount();
    }
  });
}
