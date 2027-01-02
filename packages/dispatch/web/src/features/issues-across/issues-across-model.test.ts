import { expect, test } from "bun:test";
import type { IssueSummary } from "@legion/contracts";
import { issueSummary } from "../../__tests__/issue-picks";
import { listedIssues, planListMove, withListOrder } from "./issues-across-model";

const issue = (key: string): IssueSummary => ({ ...issueSummary, key });
const keys = (rows: readonly IssueSummary[]) => rows.map(({ key }) => key);
const shown = ["AA-1", "BB-1", "CC-1", "AA-2"].map((key) => issue(key));

test("a move follows a named neighbour even when its position in the cache has changed", () => {
  expect(keys(planListMove(shown, "AA-2", { before: "BB-1" }) ?? [])).toEqual([
    "AA-1",
    "AA-2",
    "BB-1",
    "CC-1",
  ]);
  expect(keys(planListMove(shown, "AA-1", { after: "CC-1" }) ?? [])).toEqual([
    "BB-1",
    "CC-1",
    "AA-1",
    "AA-2",
  ]);
});

test("optimistic placement uses after when the two neighbours have a row between them", () => {
  expect(keys(planListMove(shown, "AA-2", { after: "AA-1", before: "CC-1" }) ?? [])).toEqual([
    "AA-1",
    "AA-2",
    "BB-1",
    "CC-1",
  ]);
});

test("self placement, an unchanged position or a missing row does not change the cache", () => {
  expect(planListMove(shown, "AA-1", { before: "AA-1" })).toBeUndefined();
  expect(planListMove(shown, "AA-1", { before: "BB-1" })).toBeUndefined();
  expect(planListMove(shown, "AA-1", { after: "ZZ-1" })).toBeUndefined();
  expect(planListMove(shown, "ZZ-1", { after: "AA-1" })).toBeUndefined();
});

test("a move across pages keeps each continuation token and page length", () => {
  const data = {
    pageParams: [undefined, "page-2"],
    pages: [
      { items: [issue("AA-1"), issue("BB-1")], next: "page-2", total: 4 },
      { items: [issue("CC-1"), issue("AA-2")], next: undefined, total: 4 },
    ],
  };
  const moved = planListMove(listedIssues(data.pages), "AA-1", { after: "AA-2" });
  if (moved === undefined) throw new Error("expected a move");
  const placed = withListOrder(data, moved);
  expect(placed.pages.map((page) => [page.next, keys(page.items)])).toEqual([
    ["page-2", ["BB-1", "CC-1"]],
    [undefined, ["AA-2", "AA-1"]],
  ]);
  expect(placed.pageParams).toEqual([undefined, "page-2"]);
});
