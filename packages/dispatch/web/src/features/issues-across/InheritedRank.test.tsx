import { afterEach, expect, test } from "bun:test";
import { cleanup, render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { InheritedRank } from "./InheritedRank";
import type { RankExplanation, RankStackLoan } from "./issues-across-rank";

afterEach(cleanup);

const own: RankExplanation = {
  done_boundary: [],
  inherits: false,
  issue: "BB-1",
  rank_chain: [],
  rank_inputs: [],
};

const inherited: RankExplanation = {
  ...own,
  inherits: true,
  rank_source: "AA-1",
  rank_chain: [
    { issue: "AA-1", blocked_by: "AA-2" },
    { issue: "AA-2", blocked_by: "AA-3" },
    { issue: "AA-3", blocked_by: "BB-1" },
  ],
  rank_inputs: ["AA-1", "AA-2", "AA-3"],
};

const loan: RankStackLoan = {
  issue: "BB-1",
  lender: "CC-1",
  lender_pull_request: { repository: "org/repo", number: 19 },
  pass_at: new Date(0).toISOString(),
  pull_request: { repository: "org/repo", number: 21 },
  stack: { repository: "org/repo", number: 19, trunk: "main" },
};

test("an own rank names no lender", () => {
  render(<InheritedRank entry={own} />);
  expect(screen.getByText("Own delivery rank")).toBeVisible();
  expect(screen.queryByRole("link")).toBeNull();
});

test("an inherited rank links the source and shows the intervening blockers in order", () => {
  render(
    <MemoryRouter>
      <InheritedRank entry={inherited} />
    </MemoryRouter>
  );
  const explanation = screen.getByText(/^Ranked by/);
  expect(explanation).toHaveTextContent("Ranked by AA-1 via AA-2 → AA-3");
  expect(screen.getByRole("link", { name: "AA-1" })).toHaveAttribute("href", "/issues/AA-1");
  expect(screen.queryByText("Own delivery rank")).toBeNull();
});

test("a stack loan links its lender and shows the stack reference and pass time", () => {
  const { container } = render(
    <MemoryRouter>
      <InheritedRank loans={[loan]} />
    </MemoryRouter>
  );
  expect(screen.getByText(/^Stack rank from/)).toHaveTextContent(
    "Stack rank from CC-1 · org/repo#19 (main) ·"
  );
  expect(screen.getByRole("link", { name: "CC-1" })).toHaveAttribute("href", "/issues/CC-1");
  const passTime = container.querySelector("time");
  expect(passTime).toHaveAttribute("datetime", loan.pass_at);
  expect(passTime).not.toBeEmptyDOMElement();
  expect(screen.queryByText("Own delivery rank")).toBeNull();
});

test("a row with no rank data has no mark", () => {
  const { container } = render(<InheritedRank />);
  expect(container).toBeEmptyDOMElement();
});
