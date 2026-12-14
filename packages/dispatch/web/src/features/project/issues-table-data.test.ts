import { afterEach, expect, spyOn, test } from "bun:test";
import { type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";

import { api } from "../../__tests__/shared-api";
import { DispatchQueryClient } from "../../api/query-client";
import type { IssueSummary } from "../../api/types";
import { issuePageOf } from "./issue-page-fixture";
import { answeredWhole, readsInPages, useListingRead } from "./issues-table-data";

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

// The work under one priority and the work in flight under no priority are read in pages;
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

/** The listing under ship-it, 450 issues. */
const rows = Array.from(
  { length: 450 },
  (_, index) => ({ key: `CORE-${index + 1}` }) as IssueSummary
);
const keys = (issues: readonly IssueSummary[] | undefined) => issues?.map((issue) => issue.key);

/** Answers the first page at once, from `rows`, and each whole read with the next of `wholes`
 *  once it settles. */
function answerReads(wholes: (() => Promise<IssueSummary[]>)[]) {
  const pages = spyOn(api, "listIssuePage").mockImplementation(async (options) =>
    issuePageOf(rows, options)
  );
  const reads = spyOn(api, "listIssues").mockImplementation(async () => {
    const next = wholes.shift();
    if (next === undefined) throw new Error("no more whole reads were expected");
    return next();
  });
  restores.push(() => {
    pages.mockRestore();
    reads.mockRestore();
  });
  return { pages, reads };
}

/** A whole read that fails, as a refusing server answers it. */
const refused = () => Promise.reject(new Error("refused"));

/** Renders the open work under ship-it, a listing read in pages, in `client`. */
function renderPages(
  client: QueryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } })
) {
  const wrapper = ({ children }: { children: ReactNode }) =>
    createElement(QueryClientProvider, { client }, children);
  const hook = renderHook(() => useListingRead({ advances: "ship-it" }, true), { wrapper });
  restores.push(() => {
    hook.unmount();
    client.clear();
  });
  return { result: hook.result, client };
}

// At load the page sends the first page and one whole read together. The table draws the first
// page as soon as it answers and swaps to the whole list when the whole read answers; until then
// it is not every issue, so no filter, sort, queue place or Start next applies.
test("a paged read sends the first page and one whole read together, then swaps to the whole list", async () => {
  const whole = Promise.withResolvers<IssueSummary[]>();
  const { pages, reads } = answerReads([() => whole.promise]);
  const { result } = renderPages();
  await waitFor(() => expect(result.current.data?.length).toBe(200));
  expect(pages.mock.calls.map(([options]) => [options.limit, options.offset])).toEqual([[200, 0]]);
  expect(reads).toHaveBeenCalledTimes(1);
  expect(result.current.allIn).toBe(false);
  expect(result.current.total).toBe(450);
  await act(async () => whole.resolve(rows));
  await waitFor(() => expect(result.current.allIn).toBe(true));
  expect(keys(result.current.data)).toEqual(keys(rows));
  expect(result.current.total).toBe(450);
  expect(pages).toHaveBeenCalledTimes(1);
});

// The whole read is retried by the client's own retries alone (`queryRetry`; none in this
// client): a whole read that fails says so at once, while the table still draws the first page,
// and is not read again until Retry reads it and, answered, swaps to the whole list.
test("a whole read that fails is read no more often than the client retries it, says so over the first page, and Retry reads it again", async () => {
  const { reads } = answerReads([refused, async () => rows]);
  const { result } = renderPages();
  await waitFor(() => {
    expect(result.current.isError).toBe(true);
    expect(result.current.data?.length).toBe(200);
  });
  expect(reads).toHaveBeenCalledTimes(1);
  expect(result.current.allIn).toBe(false);
  await act(async () => result.current.retry());
  await waitFor(() => expect(result.current.allIn).toBe(true));
  expect(result.current.isError).toBe(false);
  expect(reads).toHaveBeenCalledTimes(2);
  expect(keys(result.current.data)).toEqual(keys(rows));
});

// A refresh that arrives while the whole read is out does not cancel it: the whole read is read
// once more after it lands. Once the whole list is in, a refresh reads the whole read alone and
// never the first page again.
test("a refresh while the whole read is in flight reads it again after it lands, and never the first page once it is in", async () => {
  const first = Promise.withResolvers<IssueSummary[]>();
  const { pages, reads } = answerReads([() => first.promise, async () => rows, async () => rows]);
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const { result } = renderPages(client);
  await waitFor(() => expect(result.current.data?.length).toBe(200));
  expect(reads).toHaveBeenCalledTimes(1);
  const refreshed = client.invalidateQueries({ queryKey: ["issues", "advances", "ship-it"] });
  // The whole read in flight is not cancelled, and nothing is drawn as the whole list yet.
  expect(reads).toHaveBeenCalledTimes(1);
  expect(result.current.allIn).toBe(false);
  await act(async () => first.resolve(rows.slice(0, 449)));
  await act(async () => refreshed);
  await waitFor(() => expect(reads).toHaveBeenCalledTimes(2));
  await waitFor(() => expect(result.current.data?.length).toBe(450));
  const pagesBefore = pages.mock.calls.length;
  await act(async () => client.invalidateQueries({ queryKey: ["issues", "advances", "ship-it"] }));
  await waitFor(() => expect(reads).toHaveBeenCalledTimes(3));
  expect(pages.mock.calls.length).toBe(pagesBefore);
});
