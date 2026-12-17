import { expect, test } from "bun:test";

import { type FirstLoadGroup, judgeGroup } from "../acceptance/page-reads-verdict";

function group(overrides: Partial<FirstLoadGroup>): FirstLoadGroup {
  return {
    first_screen_p75: 700,
    first_screen_p90: 900,
    first_screen_p99: 1_200,
    group: "issue=CORE-1",
    kind: "issue",
    not_drawn: 0,
    over: 0,
    refetch_sum: 0,
    total_max: 400_000,
    total_p50: 300_000,
    total_p90: 350_000,
    total_p99: 390_000,
    total_sum: 8_000_000,
    views: 20,
    ...overrides,
  };
}

test("a record of total 2,200,000 with refetch 1,100,000 is over", () => {
  const judged = judgeGroup(
    group({ over: 1, refetch_sum: 1_100_000, total_max: 2_200_000, total_sum: 9_800_000 }),
    20
  );
  expect(judged.verdict).toBe("FAIL");
  expect(judged.line).toContain("broken=total_max");
  expect(judged.line).toContain("refetch_share=0.1122");

  // A group short of the views asked for is no pass.
  expect(judgeGroup(group({ views: 5 }), 20)).toEqual({
    line: "UNKNOWN issue=CORE-1: 5 views",
    verdict: "UNKNOWN",
  });
});
