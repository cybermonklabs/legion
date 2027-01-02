import { afterEach, expect, spyOn, test } from "bun:test";
import type { IssueSummary } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";
import { jump, onFakeClock, onRealTurns, tick } from "../../__tests__/fake-clock";
import { noAnswer, refusal } from "../../__tests__/kept-page";
import { api } from "../../api/client";
import { issueListingQuery, listingFirstPageQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { refreshQueries } from "../../api/query-refresh";
import { issuePageOf, pageRequests, readsWhole } from "./issue-page-fixture";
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

const row = (number: number, rank = number) =>
  ({
    key: `CORE-${number}`,
    rank: String(rank).padStart(3, "0"),
    status: "todo",
  }) as IssueSummary;
const rows = Array.from({ length: 450 }, (_, index) => row(index + 1));
const keys = (issues: readonly IssueSummary[] | undefined) => issues?.map((issue) => issue.key);

type WholeRead = (offset: number) => Promise<readonly IssueSummary[]>;

function answerReads(wholes: WholeRead[]) {
  const unexpected: WholeRead = async () => {
    throw new Error("no more whole reads were expected");
  };
  let read = unexpected;
  const pages = spyOn(api, "listIssuePage").mockImplementation(async (options) => {
    if (!readsWhole(options)) return issuePageOf(rows, options);
    if (options.offset === 0) read = wholes.shift() ?? unexpected;
    return issuePageOf(await read(options.offset), options);
  });
  restores.push(() => pages.mockRestore());
  return () => {
    const { first, whole } = pageRequests(pages);
    return {
      first: first.map(({ offset }) => offset),
      whole: whole.map(({ offset }) => offset),
    };
  };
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
  return { result: hook.result, client, unmount: hook.unmount };
}

test("a paged read sends the first page and one whole read together, then swaps to the whole list", async () => {
  const whole = Promise.withResolvers<IssueSummary[]>();
  const asked = answerReads([() => whole.promise]);
  const { result } = renderPages();
  await waitFor(() => expect(result.current.data?.length).toBe(200));
  expect(asked()).toEqual({ first: [0], whole: [0] });
  expect(result.current.allIn).toBe(false);
  expect(result.current.total).toBe(450);
  await act(async () => whole.resolve(rows));
  await waitFor(() => expect(result.current.allIn).toBe(true));
  expect(keys(result.current.data)).toEqual(keys(rows));
  expect(result.current.total).toBe(450);
  expect(asked()).toEqual({ first: [0], whole: [0, 249] });
});

test("a whole read that fails is read no more often than the client retries it, says so over the first page, and Retry reads it again", async () => {
  const asked = answerReads([refused, async () => rows]);
  const { result } = renderPages();
  await waitFor(() => {
    expect(result.current.kind).toBe("old");
    expect(result.current.data?.length).toBe(200);
  });
  expect(asked().whole).toEqual([0]);
  expect(result.current.allIn).toBe(false);
  await act(async () => result.current.refetch());
  await waitFor(() => expect(result.current.allIn).toBe(true));
  expect(result.current.kind).toBe("current");
  expect(asked().whole).toEqual([0, 0, 249]);
  expect(keys(result.current.data)).toEqual(keys(rows));
});

test("the rows of a whole read stay when a later page of the next one gets no answer, and go when Dispatch refuses that page, until it is read again", async () => {
  const laterPage = (error: Error) => async (offset: number) => {
    if (offset > 0) throw error;
    return rows;
  };
  const asked = answerReads([
    async () => rows,
    laterPage(noAnswer()),
    laterPage(refusal()),
    laterPage(noAnswer()),
    async () => rows,
  ]);
  const { result } = renderPages(
    new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } })
  );
  await waitFor(() => expect(result.current.allIn).toBe(true));
  const seen: unknown[] = [];
  for (let read = 0; read < 4; read += 1) {
    await act(async () => result.current.refetch());
    seen.push([result.current.kind, result.current.replaced, result.current.data?.length]);
  }
  expect(seen).toEqual([
    ["old", false, 450],
    ["refused", true, 450],
    ["refused", true, 450],
    ["current", false, 450],
  ]);
  expect(asked().whole).toEqual([0, 249, 0, 249, 0, 249, 0, 249, 0, 249]);
});

test("a first page that Dispatch refuses while the whole read is out is refused, also once the whole read gets no answer, until the whole is read", async () => {
  const whole = Promise.withResolvers<IssueSummary[]>();
  answerReads([() => whole.promise, async () => rows]);
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const { result } = renderPages(client);
  await waitFor(() => expect(result.current.data?.length).toBe(200));
  const seen: unknown[] = [];
  const see = () => seen.push([result.current.kind, result.current.replaced]);
  const pages = spyOn(api, "listIssuePage");
  const answer = pages.getMockImplementation();
  pages.mockImplementation(async (options) => {
    if (answer === undefined || !readsWhole(options)) throw refusal();
    return answer(options);
  });
  await act(() =>
    client.refetchQueries({
      exact: true,
      queryKey: listingFirstPageQuery({ advances: "ship-it" }, true).queryKey,
    })
  );
  see();
  await act(async () => whole.reject(noAnswer()));
  see();
  await act(async () => result.current.refetch());
  see();
  expect(seen).toEqual([
    ["refused", true],
    ["refused", true],
    ["current", false],
  ]);
  expect(keys(result.current.data)).toEqual(keys(rows));
});

test.each([
  ["the first page, the whole list without an answer", noAnswer, refusal],
  ["the whole list, the first page then without an answer", refusal, noAnswer],
])(
  "a reader who comes back once the whole list has expired and the first page has not still sees that Dispatch refused %s, until the first page is read",
  async (_, wholeEnd, firstEnd) => {
    answerReads([() => Promise.reject(noAnswer())]);
    const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    const listing = { advances: "ship-it" };
    const whole = () => client.getQueryState(issueListingQuery(listing, true).queryKey);
    const first = () => client.getQueryState(listingFirstPageQuery(listing, true).queryKey);
    await onFakeClock(async () => {
      const { result, unmount } = renderPages(client);
      await onRealTurns(
        () => result.current.kind === "old",
        "the first page without the whole list"
      );
      const late = Promise.withResolvers<never>();
      const pages = spyOn(api, "listIssuePage").mockImplementation((options) =>
        readsWhole(options) ? Promise.reject(wholeEnd()) : late.promise
      );
      act(() => void client.refetchQueries({ queryKey: ["issues", "advances", "ship-it"] }));
      await onRealTurns(() => whole()?.errorUpdateCount === 2, "the whole list's second failure");
      unmount();
      await tick(10_000);
      late.reject(firstEnd());
      await onRealTurns(() => first()?.status === "error", "the end of the first page's read");
      await jump(295_000);
      expect(whole()).toBeUndefined();
      expect(first()?.data).toBeDefined();

      const again = Promise.withResolvers<void>();
      const wholeAgain = Promise.withResolvers<never>();
      restores.push(() => wholeAgain.reject(noAnswer()));
      pages.mockImplementation(async (options) => {
        await (readsWhole(options) ? wholeAgain.promise : again.promise);
        return issuePageOf(rows, options);
      });
      const { result: back } = renderPages(client);
      expect([back.current.kind, back.current.replaced]).toEqual(["refused", true]);
      await act(async () => again.resolve());
      await onRealTurns(() => back.current.kind === "current", "the first page, read again");
      expect(keys(back.current.data)).toEqual(keys(rows.slice(0, 200)));
    });
  }
);

test("a refresh while the whole read is in flight reads it again after it lands, and never the first page once it is in", async () => {
  const first = Promise.withResolvers<IssueSummary[]>();
  const asked = answerReads([() => first.promise, async () => rows, async () => rows]);
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const { result } = renderPages(client);
  await waitFor(() => expect(result.current.data?.length).toBe(200));
  expect(asked().whole).toEqual([0]);
  let refreshed = Promise.resolve();
  act(() => {
    refreshed = client.invalidateQueries({ queryKey: ["issues", "advances", "ship-it"] });
  });
  expect(asked().whole).toEqual([0]);
  expect(result.current.allIn).toBe(false);
  await act(async () => first.resolve(rows.slice(0, 449)));
  await act(async () => refreshed);
  await waitFor(() => expect(asked().whole).toEqual([0, 249, 0, 249]));
  await waitFor(() => expect(result.current.data?.length).toBe(450));
  const firstPages = asked().first;
  await act(async () => client.invalidateQueries({ queryKey: ["issues", "advances", "ship-it"] }));
  await waitFor(() => expect(asked().whole).toEqual([0, 249, 0, 249, 0, 249]));
  expect(asked().first).toEqual(firstPages);
});

test("several events while a page of the whole read is out lead to one more whole read, and the rows of the one before stay until its last page is in", async () => {
  const before = Promise.withResolvers<void>();
  const after = Promise.withResolvers<void>();
  const changed = [row(451, 0), ...rows.filter(({ key }) => key !== "CORE-7")];
  const asked = answerReads([
    async (offset) => {
      if (offset > 0) await before.promise;
      return rows;
    },
    async (offset) => {
      if (offset > 0) await after.promise;
      return changed;
    },
  ]);
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  await onFakeClock(async () => {
    const { result } = renderPages(client);
    await onRealTurns(() => asked().whole.length === 2, "the whole read's second page");
    for (let event = 0; event < 3; event += 1) {
      act(() => refreshQueries(client, [{ queryKey: ["issues", "advances"] }]));
      await tick(400);
    }
    expect(asked().whole).toEqual([0, 249]);
    expect(keys(result.current.data)).toEqual(keys(rows.slice(0, 200)));
    expect(result.current.allIn).toBe(false);

    await act(async () => before.resolve());
    await onRealTurns(() => result.current.allIn, "every row of the whole read");
    await tick(1_000);
    await onRealTurns(() => asked().whole.length === 4, "the next whole read's second page");
    expect(asked().whole).toEqual([0, 249, 0, 249]);
    expect(keys(result.current.data)).toEqual(keys(rows));
    expect(result.current.allIn).toBe(true);
    expect(result.current.total).toBe(450);

    await act(async () => after.resolve());
    await onRealTurns(
      () => result.current.data?.[0]?.key === "CORE-451",
      "the rows of the next whole read"
    );
    expect(keys(result.current.data)).toEqual(keys(changed));
    await tick(5_000);
    expect(asked().whole).toEqual([0, 249, 0, 249]);
  });
});
