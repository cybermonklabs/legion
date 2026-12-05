import { afterEach, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderHook, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";

import { api } from "../../api/client";
import { everyAdvancesIssue } from "../../api/queries";
import type { IssueSummary } from "../../api/types";
import { issuePageOf } from "./issue-page-fixture";
import { answeredWhole, readsInPages, useIssuePages } from "./issues-table-data";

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
  const pages = spyOn(api, "listIssuePage").mockImplementation(async (options) =>
    issuePageOf(rows, options)
  );
  restores.push(() => pages.mockRestore());
  const every = await everyAdvancesIssue({ advances: "ship-it" });
  expect(every.map((issue) => issue.key)).toEqual(rows.map((issue) => issue.key));
  expect(pages.mock.calls.map(([options]) => options)).toEqual([
    { advances: ["ship-it"], limit: 200, offset: 0 },
    { advances: ["ship-it"], limit: 200, offset: 200 },
    { advances: ["ship-it"], limit: 200, offset: 400 },
  ]);
});

/** Two pages a write moved CORE-2 across the edge of between their reads: the first holds it
 *  where it stood, and the second, read after the write, holds it again, retitled. */
const movedAcrossAnEdge = () => [
  { issues: [row("CORE-1"), row("CORE-2")], total: 3 },
  { issues: [{ ...row("CORE-2"), title: "Moved" }, row("CORE-3")], total: 4 },
];

/** Answers each page read with the next of `answers`, and nothing once they run out. */
function answerPages(answers: { issues: IssueSummary[]; total: number }[]) {
  const pages = spyOn(api, "listIssuePage").mockImplementation(async (options) => {
    const answer = answers.shift() ?? { issues: [], total: 0 };
    return { ...answer, limit: options.limit, offset: options.offset };
  });
  restores.push(() => pages.mockRestore());
  return pages;
}

/** The rows as `everyAdvancesIssue` or a table's paged read keeps them: each key with the title
 *  its kept copy holds. */
const kept = (rows: readonly IssueSummary[] | undefined) =>
  rows?.map((issue) => `${issue.key} ${issue.title ?? "as first read"}`);

// A write between two page reads that moves a row across a page's edge hands it over twice; it is
// kept once, at its first place, holding what the later page read.
test("a row two pages both hold is kept once, as the later page read it", async () => {
  const pages = answerPages(movedAcrossAnEdge());
  const every = await everyAdvancesIssue({ advances: "any", statuses: ["backlog"] });
  expect(kept(every)).toEqual(["CORE-1 as first read", "CORE-2 Moved", "CORE-3 as first read"]);
  expect(pages.mock.calls.map(([options]) => options.offset)).toEqual([0, 2]);
});

// The pages a table reads its listing in keep each issue once the same way, so the table, which
// names each row by its issue's key, draws no row twice.
test("a row two pages of a table's paged read both hold is one row, as the later page read it", async () => {
  const pages = answerPages(movedAcrossAnEdge());
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { result, unmount } = renderHook(() => useIssuePages({ advances: "ship-it" }, true), {
    wrapper: ({ children }: { children: ReactNode }) =>
      createElement(QueryClientProvider, { client }, children),
  });
  restores.push(() => {
    unmount();
    client.clear();
  });
  await waitFor(() => expect(result.current.allIn).toBe(true));
  expect(kept(result.current.data)).toEqual([
    "CORE-1 as first read",
    "CORE-2 Moved",
    "CORE-3 as first read",
  ]);
  expect(pages.mock.calls.map(([options]) => options.offset)).toEqual([0, 2]);
});
