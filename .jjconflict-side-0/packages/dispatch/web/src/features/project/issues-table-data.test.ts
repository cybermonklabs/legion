import { afterEach, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";

import { api } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import type { IssueSummary } from "../../api/types";
import { issuePageOf } from "./issue-page-fixture";
import { answeredWhole, readsInPages, useListingRead } from "./issues-table-data";

const restores: (() => void)[] = [];
afterEach(() => {
  for (const restore of restores.splice(0)) restore();
});

test("only a listing of named open statuses is answered whole by its open read", () => {
  expect(
    answeredWhole({
      advances: "none",
      statuses: ["in_progress", "testing", "needs_review", "retro"],
    })
  ).toBe(true);
  expect(answeredWhole({ advances: "any", statuses: ["backlog", "icebox"], moved: true })).toBe(
    true
  );
  expect(answeredWhole({ advances: "any", statuses: ["done"] })).toBe(false);
  expect(answeredWhole({ advances: "any", statuses: ["backlog", "done"] })).toBe(false);
  expect(answeredWhole({ advances: "ship-it" })).toBe(false);
  expect(answeredWhole({ project: "CORE" })).toBe(false);
});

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

const rows = Array.from(
  { length: 450 },
  (_, index) => ({ key: `CORE-${index + 1}` }) as IssueSummary
);
const keys = (issues: readonly IssueSummary[] | undefined) => issues?.map((issue) => issue.key);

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

const refused = () => Promise.reject(new Error("refused"));

function renderPages(
  client: QueryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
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

test("a whole read that fails is read no more often than the client retries it, says so over the first page, and Retry reads it again", async () => {
  const { reads } = answerReads([refused, async () => rows]);
  const { result } = renderPages();
  await waitFor(() => {
    expect(result.current.isError).toBe(true);
    expect(result.current.data?.length).toBe(200);
  });
  expect(reads).toHaveBeenCalledTimes(1);
  expect(result.current.allIn).toBe(false);
  await act(async () => result.current.refetch());
  await waitFor(() => expect(result.current.allIn).toBe(true));
  expect(result.current.isError).toBe(false);
  expect(reads).toHaveBeenCalledTimes(2);
  expect(keys(result.current.data)).toEqual(keys(rows));
});

test("a refresh while the whole read is in flight reads it again after it lands, and never the first page once it is in", async () => {
  const first = Promise.withResolvers<IssueSummary[]>();
  const { pages, reads } = answerReads([() => first.promise, async () => rows, async () => rows]);
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const { result } = renderPages(client);
  await waitFor(() => expect(result.current.data?.length).toBe(200));
  expect(reads).toHaveBeenCalledTimes(1);
  const refreshed = client.invalidateQueries({ queryKey: ["issues", "advances", "ship-it"] });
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
