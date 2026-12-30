import { expect, test } from "bun:test";
import { requireSpeedBaseline } from "../../issues-list-speed";
import { compareWork } from "../../issues-list-speed-page";

const reviewed = "a".repeat(40);
const baseline = {
  head: reviewed,
  control: "head",
  scratch: "",
  scenario: "tree-work",
  shape: "seed-24x22123",
  width: "390x844",
  list: "roots",
  mode: "baseline",
  counts: { projects: 24, issues: 24_723, asks: 80_000, sessions: 2_000 },
};

test("scale baseline rejects stale or swapped evidence at the right issue count", () => {
  expect(() => requireSpeedBaseline({ ...baseline, loads: [] }, baseline)).not.toThrow();
  for (const [field, wrong] of Object.entries({
    head: "b".repeat(40),
    scratch: "c".repeat(64),
    scenario: "work",
    shape: "seed-24x221230",
    width: "1440x900",
    list: "subtree",
    mode: "compare",
    counts: { ...baseline.counts, sessions: 1 },
  })) {
    expect(() => requireSpeedBaseline({ ...baseline, [field]: wrong }, baseline)).toThrow(
      `baseline ${field} does not match`
    );
  }
});

test("work comparison exposes an extra request on one of twenty visits", () => {
  const load = { requests: 5, apiRequests: 3, listReads: 2, bytes: 12_000, busyMs: 20 };
  const today = {
    loads: (["first", "later"] as const).flatMap((visit) =>
      Array.from({ length: 20 }, () => ({ ...load, visit }))
    ),
  };
  const tenTimes = {
    loads: today.loads.map((sample, index) =>
      index === 19 ? { ...sample, requests: sample.requests + 1 } : sample
    ),
  };
  const before = compareWork(today, today);
  const growth = compareWork(tenTimes, today);
  expect(before[0]?.requests).toEqual(before[0]?.requestsToday);
  expect(growth[0]?.requests).not.toEqual(growth[0]?.requestsToday);
  expect(growth[1]?.requests).toEqual(growth[1]?.requestsToday);
  expect(growth.map(({ visit, sameRequests }) => ({ visit, sameRequests }))).toEqual([
    { visit: "first", sameRequests: false },
    { visit: "later", sameRequests: true },
  ]);
});
