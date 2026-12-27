import { expect, test } from "bun:test";
import { queries } from "./source";

test("the changed read looks up repository names only among the deliveries since its lower bound", () => {
  const lookups = [
    ...queries.changed.matchAll(
      /SELECT DISTINCT repository FROM events\.github_deliveries_public\s+WHERE ([\s\S]*?) AND lower\(repository\) IN/g
    ),
  ].map(([, range]) => range);
  expect(lookups.length).toBeGreaterThan(0);
  for (const range of lookups) expect(range).toMatch(/\{since:Int64\}|received_at >= /);
});
