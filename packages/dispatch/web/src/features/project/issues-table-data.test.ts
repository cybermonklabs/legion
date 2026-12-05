import { afterEach, expect, type Mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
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

/** A page as the stand-in answers it, but for where it starts and how many rows it asks for. */
type Answer = { issues: IssueSummary[]; total: number };

/** Two pages read across a write that put CORE-4 before the edge between them: the first holds
 *  CORE-1 and CORE-2 of the three issues the listing held; the second, read after the write,
 *  holds CORE-2 again, retitled, and CORE-3, and counts the four issues the listing holds now.
 *  CORE-4 is on neither. */
const movedAcrossAnEdge = (): Answer[] => [
  { issues: [row("CORE-1"), row("CORE-2")], total: 3 },
  { issues: [{ ...row("CORE-2"), title: "Moved" }, row("CORE-3")], total: 4 },
];

/** The listing after that write, on one page, as a read of it from the first page answers. */
const afterTheWrite = (): Answer => ({
  issues: [row("CORE-1"), row("CORE-4"), { ...row("CORE-2"), title: "Moved" }, row("CORE-3")],
  total: 4,
});

/** CORE-1 leaves after page 0 is read, shifting CORE-3 before page 1's offset. The unique count
 *  still equals the final total, but CORE-3 was never read and CORE-1 is stale. */
const removedBeforeAnEdge = (): Answer[] => [
  { issues: [row("CORE-1"), row("CORE-2")], total: 4 },
  { issues: [row("CORE-4")], total: 3 },
];
const afterTheRemoval: Answer = {
  issues: [row("CORE-2"), row("CORE-3"), row("CORE-4")],
  total: 3,
};

/** Answers each page read with the next of `answers`, once that answer settles, and nothing once
 *  they run out. */
function answerPages(answers: (Answer | Promise<Answer>)[]) {
  const pages = spyOn(api, "listIssuePage").mockImplementation(async (options) => {
    const answer = (await answers.shift()) ?? { issues: [], total: 0 };
    return { ...answer, limit: options.limit, offset: options.offset };
  });
  restores.push(() => pages.mockRestore());
  return pages;
}

/** Answers every read of the listing as the two pages that miss CORE-4 (`movedAcrossAnEdge`),
 *  however often it is read again. */
function answerPagesThatAlwaysMiss() {
  const [first, second] = movedAcrossAnEdge();
  const pages = spyOn(api, "listIssuePage").mockImplementation(async (options) => ({
    ...((options.offset === 0 ? first : second) as Answer),
    limit: options.limit,
    offset: options.offset,
  }));
  restores.push(() => pages.mockRestore());
  return pages;
}

/** The rows as `everyAdvancesIssue` or a table's paged read keeps them: each key with the title
 *  its kept copy holds. */
const kept = (rows: readonly IssueSummary[] | undefined) =>
  rows?.map((issue) => `${issue.key} ${issue.title ?? "as first read"}`);

/** The offset each page read asked for, in order. */
const offsets = (pages: Mock<typeof api.listIssuePage>) =>
  pages.mock.calls.map(([options]) => options.offset);

/** A table's paged read of the open work under ship-it, in a client of its own. */
function renderPages() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const hook = renderHook(() => useIssuePages({ advances: "ship-it" }, true), {
    wrapper: ({ children }: { children: ReactNode }) =>
      createElement(QueryClientProvider, { client }, children),
  });
  restores.push(() => {
    hook.unmount();
    client.clear();
  });
  return hook.result;
}

// The pages are no snapshot: a write between two page reads that puts a row before a page's edge
// hands one row over twice and another never. Rows that fall short of the count the last page
// carries are not every issue, so the whole listing is read again from its first page.
test("pages that miss an issue are read again from the first, and the read again is every issue", async () => {
  const pages = answerPages([...movedAcrossAnEdge(), afterTheWrite()]);
  const every = await everyAdvancesIssue({ advances: "any", statuses: ["backlog"] });
  expect(kept(every)).toEqual([
    "CORE-1 as first read",
    "CORE-4 as first read",
    "CORE-2 Moved",
    "CORE-3 as first read",
  ]);
  expect(offsets(pages)).toEqual([0, 2, 0]);
});

// A listing whose pages miss an issue every time it is read, as one that moves under every read
// or a server whose rows never reach its count, is read again twice, and then the action fails
// rather than checking itself against part of the listing or reading it without end.
test("pages that miss an issue each time they are read fail the whole read on the third read", async () => {
  const pages = answerPagesThatAlwaysMiss();
  const error = await everyAdvancesIssue({ advances: "ship-it" }).catch((thrown) => thrown);
  expect(error).toBeInstanceOf(Error);
  expect((error as Error).message).toBe(
    "Could not read every issue of the listing: it changed while its pages were read, 3 times in a row. Try again."
  );
  expect(offsets(pages)).toEqual([0, 2, 0, 2, 0, 2]);
});

// A table's paged read keeps each issue once while it holds the pages that missed one, so the
// table, which names each row by its issue's key, draws no row twice; it does not say every issue
// is in until the listing read again from its first page is.
test("a table's paged read whose pages miss an issue is not every issue until it is read again", async () => {
  const again = Promise.withResolvers<Answer>();
  const pages = answerPages([...movedAcrossAnEdge(), again.promise]);
  const result = renderPages();
  await waitFor(() => expect(offsets(pages)).toEqual([0, 2, 0]));
  expect(result.current.allIn).toBe(false);
  expect(result.current.total).toBe(4);
  expect(kept(result.current.data)).toEqual([
    "CORE-1 as first read",
    "CORE-2 Moved",
    "CORE-3 as first read",
  ]);
  again.resolve(afterTheWrite());
  await waitFor(() => expect(result.current.allIn).toBe(true));
  expect(kept(result.current.data)).toEqual([
    "CORE-1 as first read",
    "CORE-4 as first read",
    "CORE-2 Moved",
    "CORE-3 as first read",
  ]);
  expect(result.current.isError).toBe(false);
  expect(offsets(pages)).toEqual([0, 2, 0]);
});

// A table's paged read whose pages miss an issue each time is read again twice and then says it
// failed, which the table draws with its Retry; Retry reads it once more.
test("a table's paged read whose pages miss an issue each time fails after two reads again, and Retry reads it again", async () => {
  const pages = answerPagesThatAlwaysMiss();
  const result = renderPages();
  await waitFor(() => expect(result.current.isError).toBe(true));
  expect(result.current.allIn).toBe(false);
  expect(offsets(pages)).toEqual([0, 2, 0, 2, 0, 2]);
  await act(() => result.current.refetch());
  await waitFor(() => expect(offsets(pages)).toEqual([0, 2, 0, 2, 0, 2, 0, 2]));
  expect(result.current.isError).toBe(true);
  expect(result.current.allIn).toBe(false);
});

test("the whole read retries when a row is removed before a page edge despite matching the final total", async () => {
  const pages = answerPages([...removedBeforeAnEdge(), afterTheRemoval]);
  const every = await everyAdvancesIssue({ advances: "ship-it" });
  expect(every.map((issue) => issue.key)).toEqual(["CORE-2", "CORE-3", "CORE-4"]);
  expect(offsets(pages)).toEqual([0, 2, 0]);
});

test("the table read stays incomplete when a row is removed before a page edge despite matching the final total", async () => {
  const again = Promise.withResolvers<Answer>();
  const pages = answerPages([...removedBeforeAnEdge(), again.promise]);
  const result = renderPages();
  try {
    await waitFor(() => expect(result.current.total).toBe(3));
    expect(result.current.data?.map((issue) => issue.key)).toEqual(["CORE-1", "CORE-2", "CORE-4"]);
    expect(result.current.allIn).toBe(false);
    await waitFor(() => expect(offsets(pages)).toEqual([0, 2, 0]));
    await act(async () => again.resolve(afterTheRemoval));
    await waitFor(() => expect(result.current.allIn).toBe(true));
    expect(result.current.data?.map((issue) => issue.key)).toEqual(["CORE-2", "CORE-3", "CORE-4"]);
    expect(result.current.isError).toBe(false);
  } finally {
    await act(async () => again.resolve(afterTheRemoval));
  }
});
