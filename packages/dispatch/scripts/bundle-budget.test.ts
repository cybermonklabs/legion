import { expect, test } from "bun:test";

import {
  budgetBreaks,
  type Counts,
  initialBudgets,
  routeCounts,
} from "../web/scripts/bundle-budget";
import type { RouteEntry } from "../web/src/route-data";

const COUNTS: Counts = { routes: new Map([["settings", 300]]), entry: 1000, other: 50 };
const BUDGETS = initialBudgets(COUNTS);

test("the entry chunk's size is printed and fails nothing, however large it is", () => {
  const result = budgetBreaks(["settings"], { ...COUNTS, entry: 9_000_000 }, BUDGETS);
  expect(result.breaks).toEqual([]);
  expect(result.lines).toContain("route=entry bytes=9000000");
});

test.each([
  {
    id: "settings",
    counts: { ...COUNTS, routes: new Map([["settings", 20_301]]) },
    budget: 20_300,
  },
  { id: "other", counts: { ...COUNTS, other: 20_051 }, budget: 20_050 },
])("one byte over the budget of $id fails and is named", ({ id, counts, budget }) => {
  const result = budgetBreaks(["settings"], counts, BUDGETS);
  expect(result.lines).toContain(`route=${id} bytes=${budget + 1} budget=${budget}`);
  expect(result.breaks).toEqual([
    `route ${id} is over its budget: ${budget + 1} bytes, budget ${budget}`,
  ]);
});

test("a route may not be called entry, the name of the entry chunk's printed line", () => {
  const route: RouteEntry = {
    id: "entry",
    paths: ["/entry"],
    module: "EntryPage.tsx",
    component: "EntryPage",
    load: "eager",
  };
  const manifest = new Map([
    [
      "index.html",
      {
        file: "assets/index.js",
        src: "index.html",
        isEntry: true,
        isDynamicEntry: false,
        imports: [],
        dynamicImports: [],
      },
    ],
  ]);
  const { breaks } = routeCounts(
    manifest,
    [route],
    () => ["packages/dispatch/web/src/EntryPage.tsx"],
    () => 1000,
    new Map([["assets/index.js", 1000]])
  );
  expect(breaks).toEqual(["route entry: the id names a line of its own, so the route has no line"]);
});
