import { expect, test } from "bun:test";
import type { Work } from "../../../../server/surfaces/overview/work/contract";
import { forecastSummary, rangeText } from "./work";

const scored = {
  method: "Earlier finishes of the same project and type",
  outcome: "First close to done",
  testFrom: "2026-12-09T21:00:24.364Z",
  testTo: "2026-12-23T21:00:24.364Z",
  training: 20,
  targetCoverage: 0.8,
  minimumCoverage: 0.7,
  minimumSample: 20,
  finished: 22,
  overdue: 2,
  sample: 24,
  covered: 18,
  coverage: 0.75,
  abstained: 0,
  censored: 0,
} satisfies NonNullable<NonNullable<Work["forecast"]>["validation"]>;
const counts = {
  total: 9,
  open: 7,
  done: 2,
  closedOther: 0,
  unknown: 0,
  blocked: 3,
  unresolved: 0,
};
const number = (value: number | string) => new RegExp(`(^|[^\\d.])${value}(?![\\d.])`);

test("the Forecast figure shows dates and the test's coverage of all counted test issues only after a passing test", () => {
  const dated = 5;
  const eligible = forecastSummary(
    { status: "available", reason: null, validation: scored, dated },
    counts
  );
  for (const value of [dated, counts.open]) expect(eligible.value).toMatch(number(value));
  for (const value of [counts.open, counts.blocked]) expect(eligible.work).toMatch(number(value));
  for (const value of [scored.covered, scored.sample])
    expect(eligible.coverage).toMatch(number(value));
  expect(eligible.coverage).toMatch(number(`${scored.coverage * 100}%`));
  expect(eligible.coverage).not.toMatch(number(scored.finished));
  const withheld = forecastSummary(
    {
      status: "unavailable",
      reason: "The test failed.",
      validation: { ...scored, covered: 12, coverage: 0.5 },
    },
    counts
  );
  expect(withheld.value).not.toMatch(/\d/);
  for (const value of [counts.open, counts.blocked]) expect(withheld.work).toMatch(number(value));
  expect(withheld.coverage).toBeNull();
});

test("an issue range shows its UTC dates", () => {
  expect(rangeText({ from: "2026-12-26T23:00:00Z", to: "2026-12-28T03:00:00Z" })).toBe(
    "26 Dec 2026 – 28 Dec 2026"
  );
  expect(rangeText({ from: "2026-12-26T01:00:00Z", to: "2026-12-26T23:00:00Z" })).toBe(
    "26 Dec 2026"
  );
});
