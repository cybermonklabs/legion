import { expect, test } from "bun:test";

import { judgeFirstLoads, type RumFirstLoad } from "../acceptance/page-reads-verdict";

function record(overrides: Partial<RumFirstLoad>): RumFirstLoad {
  return {
    first_screen_missing: false,
    first_screen_ms: 900,
    issue_key: "CORE-1",
    refetch_bytes: 0,
    tab: "spec",
    total_bytes: 400_000,
    view: "issue",
    ...overrides,
  };
}

test("a record of total 2,200,000 with refetch 1,100,000 is over", () => {
  const records = [
    ...Array.from({ length: 19 }, () => record({})),
    record({ refetch_bytes: 1_100_000, total_bytes: 2_200_000 }),
  ];
  const [spec] = judgeFirstLoads(records, { minViews: 20 });
  expect(spec?.verdict).toBe("FAIL");
  expect(spec?.line).toContain("total_max=2200000");
  expect(spec?.line).toContain("refetch_share=");

  // A group short of the views asked for is no pass, and neither is an issue with none.
  const [short, missing] = judgeFirstLoads(records.slice(0, 5), {
    issues: ["CORE-2"],
    minViews: 20,
  });
  expect(short?.verdict).toBe("UNKNOWN");
  expect(missing).toMatchObject({ group: "issue=CORE-2", verdict: "UNKNOWN", views: 0 });
});
