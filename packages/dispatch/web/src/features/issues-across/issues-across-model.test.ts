import { expect, test } from "bun:test";
import type { IssueSummary } from "@legion/contracts";
import { listedIssues, nextIssuesOffset, planListMove, withListOrder } from "./issues-across-model";

const issue = (key: string, last_seq = 1) => ({ key, last_seq }) as IssueSummary;
const keys = (rows: readonly IssueSummary[]) => rows.map(({ key }) => key);
const shown = ["AA-1", "BB-1", "CC-1", "AA-2"].map((key) => issue(key));

test("a move names only the neighbour it lands next to, so issues the list does not show keep their places", () => {
  expect(planListMove(shown, "AA-2", 1)).toEqual({
    rows: [shown[0], shown[3], shown[1], shown[2]] as IssueSummary[],
    input: { rank: { before: "BB-1" } },
  });
  expect(planListMove(shown, "AA-1", 2)).toEqual({
    rows: [shown[1], shown[2], shown[0], shown[3]] as IssueSummary[],
    input: { rank: { after: "CC-1" } },
  });
  expect(planListMove(shown, "AA-1", 1)?.input).toEqual({ rank: { after: "BB-1" } });
  expect(planListMove(shown, "AA-2", 0)?.input).toEqual({ rank: { before: "AA-1" } });
});

test("a move past either end, onto its own place, or of an issue not shown writes nothing", () => {
  expect(planListMove(shown, "AA-1", -1)).toBeUndefined();
  expect(planListMove(shown, "AA-2", 4)).toBeUndefined();
  expect(planListMove(shown, "BB-1", 1)).toBeUndefined();
  expect(planListMove(shown, "ZZ-1", 0)).toBeUndefined();
});

test("placing a move keeps each page's length and shows a key twice read on two pages once", () => {
  const newer = issue("BB-1", 8);
  const data = {
    pageParams: [0, 3],
    pages: [
      { items: [issue("AA-1"), issue("BB-1"), issue("CC-1")], offset: 0, total: 5 },
      { items: [newer, issue("AA-2")], offset: 3, total: 5 },
    ],
  };
  expect(keys(listedIssues(data.pages))).toEqual(["AA-1", "BB-1", "CC-1", "AA-2"]);
  expect(listedIssues(data.pages)[1]).toBe(newer);
  const moved = planListMove(listedIssues(data.pages), "AA-1", 3);
  if (moved === undefined) throw new Error("expected a move");
  const placed = withListOrder(data, moved.rows);
  expect(keys(listedIssues(placed.pages))).toEqual(["BB-1", "CC-1", "AA-2", "AA-1"]);
  expect(placed.pages.map((page) => [page.offset, page.items.length])).toEqual([
    [0, 3],
    [3, 2],
  ]);
  expect(placed.pageParams).toEqual([0, 3]);
});

test("the next page starts after the rows read, and there is none at the total", () => {
  expect(nextIssuesOffset({ items: [issue("AA-1"), issue("AA-2")], offset: 0, total: 3 })).toBe(2);
  expect(nextIssuesOffset({ items: [issue("AA-3")], offset: 2, total: 3 })).toBeUndefined();
  expect(nextIssuesOffset({ items: [], offset: 3, total: 9 })).toBeUndefined();
});
