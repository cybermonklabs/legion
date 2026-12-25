import { expect, test } from "bun:test";
import type { ReactElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import type { PullRow } from "../../../../server/surfaces/pulls/contract";
import type { UnitSource } from "./coverage";
import { Attention, countText, PullDecision } from "./parts";

const quiet: PullRow = {
  repo: "demo/pull-receipts",
  number: 7,
  title: "Example change",
  state: "open",
  decision: null,
  updatedAt: "2026-12-23T16:10:15.000Z",
  issues: ["DEMO-2"],
  counts: { reviews: 0, decisions: 0, attempts: 0, requests: 0, jobs: 0, unresolved: 0 },
  failedJobs: 0,
  changesRequested: 0,
};
const none: ReadonlySet<UnitSource> = new Set();

function text(element: ReactElement) {
  return renderToStaticMarkup(element).replace(/<[^>]+>/g, "");
}

test("a count with no record reads Unknown, and a known zero reads 0", () => {
  expect(countText(null)).toBe("Unknown");
  expect(countText(0)).toBe("0");
});

test.each([
  ["change requests", { changesRequested: null }],
  ["failed jobs", { failedJobs: null }],
  ["unstarted requests", { counts: { ...quiet.counts, requests: null } }],
  ["unresolved records", { counts: { ...quiet.counts, unresolved: null } }],
] as const)("a quiet pull request whose %s are unknown needs attention Unknown", (_, change) => {
  expect(text(<Attention pull={{ ...quiet, ...change }} absent={none} />)).toBe("Unknown");
});

test("a quiet pull request with every signal known needs attention None", () => {
  expect(text(<Attention pull={quiet} absent={none} />)).toBe("None");
});

test("a signal whose source has no record in the selection does not make the row Unknown", () => {
  const pull = { ...quiet, changesRequested: null };
  expect(text(<Attention pull={pull} absent={new Set(["reviews"] as const)} />)).toBe("None");
});

test.each([
  {
    when: "a dismissal is the newest decision record",
    decision: "unknown",
    changes: 1,
    words: "Decision unknown",
  },
  { when: "no review record exists", decision: null, changes: null, words: "Decision unknown" },
  {
    when: "reviews exist with no approval or change request",
    decision: null,
    changes: 0,
    words: "No decision",
  },
  {
    when: "the newest decision is an approval",
    decision: "approved",
    changes: 0,
    words: "Approved",
  },
] as const)("when $when the decision reads $words", ({ decision, changes, words }) => {
  expect(text(<PullDecision pull={{ decision, changesRequested: changes }} />)).toBe(words);
});
