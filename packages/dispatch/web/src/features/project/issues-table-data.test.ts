import { afterEach, expect, spyOn, test } from "bun:test";

import { api } from "../../api/client";
import { everyAdvancesIssue } from "../../api/queries";
import type { IssueSummary } from "../../api/types";
import { answeredWhole, readsInPages } from "./issues-table-data";

const restores: (() => void)[] = [];
afterEach(() => {
  for (const restore of restores.splice(0)) restore();
});

// A table reads one flag, and the rule is this one: a listing's open read is every row it holds
// only when the listing names its statuses and every one of them is open.
test("only a listing of named open statuses is answered whole by its open read", () => {
  // The two fault lists of the priorities page.
  expect(
    answeredWhole({
      advances: "none",
      statuses: ["in_progress", "testing", "needs_review", "retro"],
    })
  ).toBe(true);
  expect(answeredWhole({ advances: "any", statuses: ["backlog", "icebox"], moved: true })).toBe(
    true
  );
  // A listing that names `done` holds closed issues the open read leaves out.
  expect(answeredWhole({ advances: "any", statuses: ["done"] })).toBe(false);
  expect(answeredWhole({ advances: "any", statuses: ["backlog", "done"] })).toBe(false);
  // A listing that names no status, and a project's, hold every closed issue they have.
  expect(answeredWhole({ advances: "ship-it" })).toBe(false);
  expect(answeredWhole({ project: "CORE" })).toBe(false);
});

// The work under one priority and the work in flight under no priority are read a page at a time;
// a project's listing and the parked fault list are read whole.
test("only the work under one priority and the work in flight under none are read in pages", () => {
  expect(readsInPages({ advances: "ship-it" })).toBe(true);
  expect(
    readsInPages({
      advances: "none",
      statuses: ["in_progress", "testing", "needs_review", "retro"],
    })
  ).toBe(true);
  expect(readsInPages({ project: "CORE" })).toBe(false);
  expect(
    readsInPages({ advances: "any", own: true, statuses: ["backlog", "icebox"], moved: true })
  ).toBe(false);
});

/** An issue row of the listing, with only what the pages are read by. */
const row = (key: string) => ({ key }) as IssueSummary;

// What an issues table action checks itself against (`listAll`) is the whole listing, closed
// issues included, read 200 rows at a time until the count the pages carry is reached: the same
// rows, in the same order, as the listing read whole.
test("a whole advances listing is read a page of 200 at a time, every issue once", async () => {
  const rows = Array.from({ length: 450 }, (_, index) => row(`CORE-${index + 1}`));
  const pages = spyOn(api, "listIssuePage").mockImplementation(async (options) => ({
    issues: rows.slice(options.offset, options.offset + options.limit),
    total: rows.length,
    limit: options.limit,
    offset: options.offset,
  }));
  restores.push(() => pages.mockRestore());
  const every = await everyAdvancesIssue({ advances: "ship-it" });
  expect(every.map((issue) => issue.key)).toEqual(rows.map((issue) => issue.key));
  expect(pages.mock.calls.map(([options]) => options)).toEqual([
    { advances: ["ship-it"], limit: 200, offset: 0 },
    { advances: ["ship-it"], limit: 200, offset: 200 },
    { advances: ["ship-it"], limit: 200, offset: 400 },
  ]);
});

// A write between two page reads that moves a row across a page's edge hands it over twice; it is
// kept once, at its first place, holding what the later page read.
test("a row two pages both hold is kept once, as the later page read it", async () => {
  const answers = [
    { issues: [row("CORE-1"), row("CORE-2")], total: 3 },
    { issues: [{ ...row("CORE-2"), title: "Moved" }, row("CORE-3")], total: 4 },
  ];
  const pages = spyOn(api, "listIssuePage").mockImplementation(async (options) => {
    const answer = answers.shift() ?? { issues: [], total: 0 };
    return { ...answer, limit: options.limit, offset: options.offset };
  });
  restores.push(() => pages.mockRestore());
  const every = await everyAdvancesIssue({ advances: "any", statuses: ["backlog"] });
  expect(every.map((issue) => `${issue.key} ${issue.title ?? "as first read"}`)).toEqual([
    "CORE-1 as first read",
    "CORE-2 Moved",
    "CORE-3 as first read",
  ]);
  expect(pages.mock.calls.map(([options]) => options.offset)).toEqual([0, 2]);
});
