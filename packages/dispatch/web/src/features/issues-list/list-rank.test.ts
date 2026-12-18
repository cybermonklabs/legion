import { afterEach, expect, jest, spyOn, test } from "bun:test";
import {
  focusManager,
  QueryClient,
  QueryClientProvider,
  QueryObserver,
} from "@tanstack/react-query";
import { act, cleanup, renderHook, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";

import { appQueryClient } from "../../__tests__/app-query-client";
import { onFakeClock, tick } from "../../__tests__/fake-clock";
import { ApiError, api, type ListIssuesV2Page, type ListIssuesV2Query } from "../../api/client";
import { eventRefreshTargets } from "../../api/event-refresh";
import {
  MIN_REFETCH_INTERVAL_MS,
  refreshQueries,
  trackQueryFetches,
} from "../../api/query-refresh";
import type { DispatchEvent } from "../../api/types";
import fixture from "./fixtures/list-rank.json";
import { issuesListQueryKey, issuesListRankQueryKey, type ListAddress } from "./list-declaration";
import { type ListIssue, listPosition } from "./list-order";
import { useIssueListPages } from "./list-pages";
import { type DeliveryRankAnswer, issueListRankQuery, useIssueListRanks } from "./list-rank";
import { readListCapture } from "./list-test-capture";
import { inListOrder } from "./list-test-order";

const clients: QueryClient[] = [];
afterEach(() => {
  act(cleanup);
  for (const client of clients.splice(0)) client.clear();
  jest.restoreAllMocks();
});

/** `GET /api/v2/issues` over the fixture's own `pages`, as the server pages them: with no
 *  `after`, the first page's rows; with `after` the position of the next-to-last row held before
 *  page p, the last row held before it - its overlap - then page p's rows. A position that
 *  starts no page is refused by name, so a rig that drifts fails where it drifts. */
function answerFor(
  pages: readonly ListIssuesV2Page[],
  query: ListIssuesV2Query,
  address: ListAddress
): ListIssuesV2Page {
  if (query.after === undefined) return { ...pages[0]!, offset: 0 };
  let before: ListIssue[] = [];
  for (const [place, page] of pages.entries()) {
    const next = before.at(-2);
    if (place > 0 && next !== undefined && listPosition(next, address) === query.after) {
      return { ...page, items: [before.at(-1)!, ...(page.items ?? [])], limit: 101, offset: 0 };
    }
    before = [...before, ...(page.items ?? [])];
  }
  throw new Error(`no page of the fixture starts after ${query.after}`);
}

/** The list's pages and their rank reads over the fixture's pages, each request recorded.
 *  `client` has no retry unless a row hands it the page's own defaults (`appQueryClient`). */
async function rig(
  addressChange: Partial<ListAddress> = {},
  client: QueryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
) {
  const capture = await readListCapture();
  const address = { ...capture.refresh.find((row) => row.id === "E1")!.address, ...addressChange };
  const pages: ListIssuesV2Page[] = [];
  for (const keys of fixture.page_keys) {
    const items = keys.map((key) => {
      const issue = capture.reference.find((row) => row.key === key);
      if (issue === undefined) throw new Error(`capture has no ${key}`);
      return issue;
    });
    pages.push({
      items: inListOrder(items, address, pages.flatMap((page) => page.items ?? []).length),
      limit: 100,
      offset: 0,
      total: 101,
      visible_projects: ["ALPHA", "BRAVO"],
    });
  }
  clients.push(client);
  trackQueryFetches(client);
  const list = spyOn(api, "listIssuesV2").mockImplementation(async (query) =>
    answerFor(pages, query as ListIssuesV2Query, address)
  );
  const requests: { path: string; init: RequestInit | undefined; issues: string[] }[] = [];
  let answer: unknown;
  async function rankFetch(input: RequestInfo | URL, init?: RequestInit): Promise<Response> {
    const issues = JSON.parse(String(init?.body)).issues as string[];
    requests.push({ path: String(input), init, issues });
    const at = fixture.page_keys.findIndex((keys) => issues.includes(keys[0]!));
    return Response.json(await (answer ?? fixture.answers[at]));
  }
  rankFetch.preconnect = globalThis.fetch.preconnect;
  const transport = spyOn(globalThis, "fetch").mockImplementation(rankFetch);
  const wrapper = ({ children }: { children: ReactNode }) =>
    createElement(QueryClientProvider, { client }, children);
  const hook = renderHook(
    () => {
      const pages = useIssueListPages(address);
      const ranks = useIssueListRanks(pages.pages);
      return { pages, ranks };
    },
    { wrapper }
  );
  await waitFor(() =>
    expect(hook.result.current.ranks.get(fixture.page_keys[0]![0]!)?.read.isSuccess).toBe(true)
  );
  return {
    address,
    answer: (next: unknown) => {
      answer = next;
    },
    client,
    hook,
    list,
    pages,
    requests,
    transport,
  };
}

test("rank read: one request per loaded page, unchanged keys reuse it, changed keys reread only that page", async () => {
  const r = await rig();
  expect(r.requests.map(({ issues }) => issues)).toEqual([fixture.page_keys[0]!]);
  act(() => r.hook.result.current.pages.loadNext());
  await waitFor(() =>
    expect(r.hook.result.current.ranks.get("ALPHA-6")?.read.isSuccess).toBe(true)
  );
  expect(r.requests.map(({ issues }) => issues)).toEqual(fixture.page_keys);

  r.pages[0] = {
    ...r.pages[0]!,
    items: r.pages[0]!.items!.map((issue) => ({ ...issue, title: `${issue.title} renamed` })),
  };
  await act(async () => {
    await r.client.refetchQueries({ queryKey: issuesListQueryKey(r.address, 0), exact: true });
  });
  expect(r.requests).toHaveLength(2);

  r.pages[0] = {
    ...r.pages[0]!,
    items: inListOrder([...r.pages[0]!.items!].reverse(), r.address),
  };
  await act(async () => {
    await r.client.refetchQueries({ queryKey: issuesListQueryKey(r.address, 0), exact: true });
  });
  await waitFor(() => expect(r.requests).toHaveLength(3));
  expect(r.requests[2]!.issues).toEqual([...fixture.page_keys[0]!].reverse());
  expect(r.requests.filter(({ issues }) => issues.includes("ALPHA-6"))).toHaveLength(1);
  expect(r.hook.result.current.pages.items.map((issue) => issue.key)).toEqual([
    ...[...fixture.page_keys[0]!].reverse(),
    ...fixture.page_keys[1]!,
  ]);
  expect(r.requests.every(({ path }) => path === "/api/v2/delivery-rank")).toBe(true);
  const request = r.requests[0]!.init!;
  expect(request.method).toBe("POST");
  expect(request.credentials).toBe("same-origin");
  expect(new Headers(request.headers).get("Content-Type")).toBe("application/json");
  expect(new Headers(request.headers).get("Dispatch-Trees")).toBe("1");
  expect(new Headers(request.headers).has("Idempotency-Key")).toBe(false);
  expect(request.keepalive).toBeUndefined();
  expect(request.signal).toBeInstanceOf(AbortSignal);
});

for (const completion of ["rank first", "page first", "hidden tab"] as const) {
  test(`rank coordinated refresh: ${completion} reads only the changed page's final ordered keys once`, async () => {
    const capture = await readListCapture();
    // Schema-derived move within this small page, not a rewritten captured event.
    const captured = capture.refresh.find((row) => row.id === "E2")!.event;
    const moved = {
      ...captured,
      payload: { ...captured.payload, rank: "0" },
    } as DispatchEvent;
    await onFakeClock(async () => {
      focusManager.setFocused(true);
      const r = await rig();
      const pageAnswer = Promise.withResolvers<ListIssuesV2Page>();
      const rankAnswer = Promise.withResolvers<unknown>();
      try {
        act(() => r.hook.result.current.pages.loadNext());
        await waitFor(() =>
          expect(r.hook.result.current.ranks.get("ALPHA-6")?.read.isSuccess).toBe(true)
        );
        expect(r.requests.map(({ issues }) => issues)).toEqual(fixture.page_keys);
        const changed = {
          ...r.pages[0]!,
          items: inListOrder([...r.pages[0]!.items!].reverse(), r.address),
        };
        const finalKeys = changed.items.map((issue) => issue.key);
        r.list.mockImplementation(async (query) =>
          (query as ListIssuesV2Query).after === undefined
            ? pageAnswer.promise
            : answerFor([changed, r.pages[1]!], query as ListIssuesV2Query, r.address)
        );
        r.answer(rankAnswer.promise);
        await tick(MIN_REFETCH_INTERVAL_MS);

        if (completion === "hidden tab") act(() => focusManager.setFocused(false));
        act(() => refreshQueries(r.client, eventRefreshTargets(moved, "alice")));
        if (completion === "hidden tab") {
          act(() => refreshQueries(r.client, eventRefreshTargets(moved, "alice")));
          await tick(2 * MIN_REFETCH_INTERVAL_MS);
          expect(r.list).toHaveBeenCalledTimes(2);
          expect(r.requests).toHaveLength(2);
          act(() => focusManager.setFocused(true));
        }
        await tick(0);
        expect(
          r.list.mock.calls
            .slice(2)
            .map(([query]) => ((query as ListIssuesV2Query).after === undefined ? 0 : 1))
        ).toEqual([0]);

        // Release endpoints by the chosen order, never by waiting for an old-key rank read.
        if (completion !== "page first") {
          await act(async () => rankAnswer.resolve(fixture.answers[0]));
          await tick(2 * MIN_REFETCH_INTERVAL_MS);
        }
        await act(async () => pageAnswer.resolve(changed));
        await tick(0);
        expect(r.hook.result.current.pages.items.map((issue) => issue.key)).toEqual([
          ...finalKeys,
          ...fixture.page_keys[1]!,
        ]);
        await act(async () => rankAnswer.resolve(fixture.answers[0]));
        await tick(2 * MIN_REFETCH_INTERVAL_MS);

        expect(r.requests.slice(2).map(({ issues }) => issues)).toEqual([finalKeys]);
        expect(r.hook.result.current.ranks.get(finalKeys[0]!)?.read.isSuccess).toBe(true);
        expect(r.client.isFetching()).toBe(0);
      } finally {
        pageAnswer.resolve(r.pages[0]!);
        rankAnswer.resolve(fixture.answers[0]);
        act(() => r.hook.unmount());
        r.client.clear();
        focusManager.setFocused(undefined);
      }
    });
  });
}

for (const id of ["E3", "E4"] as const) {
  test(`rank-only refresh: ${id} rereads ranks when the list page is unchanged`, async () => {
    const capture = await readListCapture();
    const event = capture.refresh.find((row) => row.id === id)!.event;
    await onFakeClock(async () => {
      const r = await rig({ sort: "-created" });
      try {
        await tick(MIN_REFETCH_INTERVAL_MS);
        act(() => refreshQueries(r.client, eventRefreshTargets(event, "alice")));
        await tick(2 * MIN_REFETCH_INTERVAL_MS);
        expect(r.list).toHaveBeenCalledTimes(1);
        expect(r.requests.map(({ issues }) => issues)).toEqual([
          fixture.page_keys[0]!,
          fixture.page_keys[0]!,
        ]);
      } finally {
        act(() => r.hook.unmount());
        r.client.clear();
      }
    });
  });
}

// A page Retry resumes the marked wave: one read of the page the event marked, whose answer's
// new keys read their rank once, and nothing for the page whose keys stayed. Under the app's
// defaults, which give a failed read two quick retries, the failed read is one request.
test("rank page Retry: a failed read of a changed page is one request, and its Retry reads that page and its new keys' rank once each", async () => {
  const capture = await readListCapture();
  const captured = capture.refresh.find((row) => row.id === "E2")!.event;
  const moved = {
    ...captured,
    payload: { ...captured.payload, rank: "0" },
  } as DispatchEvent;
  await onFakeClock(async () => {
    focusManager.setFocused(true);
    const r = await rig({}, appQueryClient());
    try {
      act(() => r.hook.result.current.pages.loadNext());
      await waitFor(() =>
        expect(r.hook.result.current.ranks.get("ALPHA-6")?.read.isSuccess).toBe(true)
      );
      expect(r.requests.map(({ issues }) => issues)).toEqual(fixture.page_keys);
      const changed = {
        ...r.pages[0]!,
        items: inListOrder([...r.pages[0]!.items!].reverse(), r.address),
      };
      const finalKeys = changed.items.map((issue) => issue.key);
      let failing = true;
      r.list.mockImplementation(async (query) => {
        const read = query as ListIssuesV2Query;
        if (read.after !== undefined) return answerFor([changed, r.pages[1]!], read, r.address);
        if (failing) throw new ApiError(500, { error: "the first page's read failed" });
        return changed;
      });
      await tick(MIN_REFETCH_INTERVAL_MS);
      const sent = r.list.mock.calls.length;
      act(() => refreshQueries(r.client, eventRefreshTargets(moved, "alice")));
      // Past both retries the app's defaults would make, and the scheduler's second.
      await tick(5_000);
      expect(r.list.mock.calls.length - sent, "the failed read is one request").toBe(1);
      expect(r.hook.result.current.pages.state).toBe("error");
      // The rows the failed read left hold the page's old keys, whose rank the event may read.
      const failedStep = r.requests.slice(2).map(({ issues }) => issues);
      expect(
        failedStep.filter((issues) => issues.join() !== fixture.page_keys[0]!.join()),
        "a rank read after the failed page read names the keys its rows still hold"
      ).toEqual([]);
      expect(failedStep.length, "the failed page's rank is read at most once").toBeLessThanOrEqual(
        1
      );
      const ranked = r.requests.length;
      failing = false;
      act(() => void r.hook.result.current.pages.refetch());
      await tick(5_000);
      expect(
        r.list.mock.calls
          .slice(sent + 1)
          .map(([query]) => ((query as ListIssuesV2Query).after === undefined ? 0 : 1)),
        "the Retry reads the marked page once"
      ).toEqual([0]);
      expect(
        r.requests.slice(ranked).map(({ issues }) => issues),
        "and its new keys' rank once"
      ).toEqual([finalKeys]);
      expect(r.hook.result.current.pages.state).toBe("ready");
      expect(r.hook.result.current.ranks.get(finalKeys[0]!)?.read.isSuccess).toBe(true);
    } finally {
      act(() => r.hook.unmount());
      r.client.clear();
      focusManager.setFocused(undefined);
    }
  });
});

test("rank retitle refresh: a page GET with unchanged keys sends no rank request", async () => {
  const capture = await readListCapture();
  const retitled = capture.refresh.find((row) => row.id === "E1")!.event;
  await onFakeClock(async () => {
    const r = await rig();
    try {
      r.pages[0] = {
        ...r.pages[0]!,
        items: r.pages[0]!.items!.map((issue) => ({ ...issue, title: `${issue.title} renamed` })),
      };
      await tick(MIN_REFETCH_INTERVAL_MS);
      act(() => refreshQueries(r.client, eventRefreshTargets(retitled, "alice")));
      await tick(2 * MIN_REFETCH_INTERVAL_MS);
      expect(r.list).toHaveBeenCalledTimes(2);
      expect(r.hook.result.current.pages.items).toEqual(r.pages[0]!.items!);
      expect(r.requests.map(({ issues }) => issues)).toEqual([fixture.page_keys[0]!]);
    } finally {
      act(() => r.hook.unmount());
      r.client.clear();
    }
  });
});

test("rank read: malformed answers become a query error instead of reaching a rank row", async () => {
  const r = await rig();
  r.answer({
    order: [{ issue: "BRAVO-61", inherits: true }],
    stack_lending: [],
    read_at: "not a timestamp",
  });
  await act(async () => {
    await r.client.refetchQueries({
      queryKey: issuesListRankQueryKey(fixture.page_keys[0]!),
      exact: true,
    });
  });
  expect(r.hook.result.current.ranks.get("BRAVO-61")?.read.isError).toBe(true);
  expect(r.hook.result.current.ranks.get("BRAVO-61")?.read.error?.message).toBe(
    "Dispatch returned an unreadable rank answer."
  );
});

test("rank read: boundary validation rejects wrong nested fields and accepts either unread code", async () => {
  const r = await rig();
  const options = issueListRankQuery(fixture.page_keys[0]!);
  for (const bad of [
    { ...fixture.answers[0], order: [{ ...fixture.answers[0]!.order[0], rank_source: null }] },
    {
      ...fixture.answers[0],
      order: [
        { ...fixture.answers[0]!.order[1], rank_chain: [{ issue: "X-1", blocked_by: "X-2" }] },
      ],
    },
    {
      ...fixture.answers[0],
      stack_lending: [{ ...fixture.answers[0]!.stack_lending[0], pass_at: "yesterday" }],
    },
    { ...fixture.answers[0], stack_lending: null },
    { ...fixture.unread, unread: { code: "OTHER", reason: "wrong code" } },
  ]) {
    r.answer(bad);
    await act(async () => {
      await expect(r.client.fetchQuery({ ...options, staleTime: 0 })).rejects.toThrow(
        "Dispatch returned an unreadable rank answer."
      );
    });
  }
  for (const code of ["RANK_BOUND", "RANK_INPUT_MISSING"] as const) {
    const answer = { ...fixture.unread, unread: { ...fixture.unread.unread, code } };
    r.answer(answer);
    await act(async () => {
      await expect(r.client.fetchQuery({ ...options, staleTime: 0 })).resolves.toMatchObject(
        answer
      );
    });
  }
});

test("rank refresh: only rank, done-boundary, link and access changes mark the affected page's rank read", async () => {
  const capture = await readListCapture();
  const event = (id: string) => capture.refresh.find((row) => row.id === id)!.event;
  const linkChange: DispatchEvent = {
    ...event("E7"),
    // Schema-derived unit transition, not a rewritten capture: a new outside issue blocks a held key.
    payload: { ...event("E7").payload, changed: ["blocked_by"], blocked_by: ["BRAVO-76"] },
  } as DispatchEvent;
  const includedRank = "included-rank";
  const included = { [event("E2").issue_key!]: includedRank };
  const rankChange = (rank: string, changed: string[] | undefined): DispatchEvent =>
    ({
      ...event("E2"),
      payload: { ...event("E2").payload, rank, changed },
    }) as DispatchEvent;
  const cases: readonly [
    string,
    DispatchEvent,
    readonly number[],
    Readonly<Record<string, string>>?,
  ][] = [
    ["retitle", event("E1"), []],
    ["held board move", event("E2"), [0]],
    ["held rank already read", rankChange(includedRank, ["rank"]), [], included],
    ["held rank differs from read", rankChange("another-rank", ["rank"]), [0], included],
    ["unknown changes with equal rank", rankChange(includedRank, undefined), [0], included],
    [
      "equal rank with blocked_by change",
      rankChange(includedRank, ["rank", "blocked_by"]),
      [0],
      included,
    ],
    [
      "equal rank with closed_at change",
      rankChange(includedRank, ["rank", "closed_at"]),
      [0],
      included,
    ],
    ["equal rank with status change", rankChange(includedRank, ["rank", "status"]), [0], included],
    ["rank input board move", event("E3"), [0]],
    ["done boundary reopen", event("E4"), [0]],
    ["held issue closed", event("E11"), [1]],
    ["new blocked_by edge", linkChange, [0]],
    [
      "outside blocked_by edge",
      {
        ...linkChange,
        payload: { ...linkChange.payload, blocked_by: ["CHARLIE-2"] },
      } as DispatchEvent,
      [],
    ],
    ["outside board move", event("E7"), []],
    ["open status transition", event("E9"), []],
    ["label", event("filter-label-exit"), []],
    ["priority", event("E38"), []],
    ["assignee", event("filter-assignee-exit"), []],
    ["claim", event("E13-claimed"), []],
    ["comment", event("E15"), []],
    ["project rename", event("E24"), []],
    ["access", event("E22"), [0, 1]],
  ];
  for (const [name, event, expected, pageRanks] of cases) {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    try {
      fixture.page_keys.forEach((keys, at) => {
        client.setQueryData(issuesListRankQueryKey(keys), {
          ...fixture.answers[at],
          ...(pageRanks === undefined ? {} : { pageRanks }),
        });
      });
      const unanswered = client
        .getQueryCache()
        .build<
          DeliveryRankAnswer,
          Error,
          DeliveryRankAnswer,
          readonly ["issues-list-rank", ...string[]]
        >(client, issueListRankQuery(["ABSENT-1"]));
      refreshQueries(client, eventRefreshTargets(event, "alice"));
      expect<readonly number[]>(
        fixture.page_keys.flatMap((keys, at) =>
          client.getQueryState(issuesListRankQueryKey(keys))?.isInvalidated ? [at] : []
        ),
        name
      ).toEqual(expected);
      expect(unanswered.state.isInvalidated, `${name}: no answer is not marked`).toBe(false);
    } finally {
      client.clear();
    }
  }
});

test("rank retry: retrying an unread continuation reads that page's ranks alone", async () => {
  const r = await rig();
  r.answer(fixture.unread);
  act(() => r.hook.result.current.pages.loadNext());
  await waitFor(() =>
    expect<unknown>(r.hook.result.current.ranks.get("ALPHA-6")?.read.data).toMatchObject(
      fixture.unread
    )
  );
  r.answer(fixture.answers[1]);
  await act(async () => {
    await r.hook.result.current.ranks.get("ALPHA-6")!.read.refetch();
  });
  expect(r.requests.map(({ issues }) => issues)).toEqual([
    fixture.page_keys[0]!,
    fixture.page_keys[1]!,
    fixture.page_keys[1]!,
  ]);
  expect(r.list).toHaveBeenCalledTimes(2);
});

test("rank scheduler: an initial in-flight answer is checked after arrival; rank debt uses the shared clock and visibility", async () => {
  const capture = await readListCapture();
  const move = capture.refresh.find((row) => row.id === "E2")!.event;
  await onFakeClock(async () => {
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, gcTime: Number.POSITIVE_INFINITY } },
    });
    trackQueryFetches(client);
    focusManager.setFocused(true);
    const first = Promise.withResolvers<DeliveryRankAnswer>();
    let reads = 0;
    const observer = new QueryObserver(client, {
      ...issueListRankQuery(fixture.page_keys[0]!),
      queryFn: async () => {
        reads += 1;
        return reads === 1 ? first.promise : fixture.answers[0]!;
      },
    });
    const unsubscribe = observer.subscribe(() => {});
    try {
      expect(observer.getCurrentResult().data).toBeUndefined();
      refreshQueries(client, eventRefreshTargets(move));
      first.resolve(fixture.answers[0]!);
      await tick(0);
      expect(reads).toBe(1);
      await tick(1_000);
      expect(reads).toBe(2);
      focusManager.setFocused(false);
      refreshQueries(client, eventRefreshTargets(move));
      refreshQueries(client, eventRefreshTargets(move));
      await tick(60_000);
      expect(reads).toBe(2);
      focusManager.setFocused(true);
      await tick(0);
      expect(reads).toBe(3);
      await tick(300_000);
      expect(reads).toBe(3);
    } finally {
      unsubscribe();
      observer.destroy();
      client.clear();
      focusManager.setFocused(undefined);
    }
  });
});

test("rank scheduler: an event during the post-move rank read compares the page ranks held when it sent", async () => {
  const capture = await readListCapture();
  const captured = capture.refresh.find((row) => row.id === "E2")!.event;
  await onFakeClock(async () => {
    const r = await rig();
    const answer = Promise.withResolvers<unknown>();
    try {
      const changed = {
        ...r.pages[0]!,
        items: inListOrder([...r.pages[0]!.items!].reverse(), r.address),
      };
      const finalKeys = changed.items.map((issue) => issue.key);
      const moved = changed.items.find((issue) => issue.key === captured.issue_key)!;
      const event = {
        ...captured,
        payload: { ...captured.payload, changed: ["rank"], rank: moved.rank },
      } as DispatchEvent;
      r.pages[0] = changed;
      r.answer(answer.promise);
      await act(async () => {
        await r.client.refetchQueries({ queryKey: issuesListQueryKey(r.address, 0), exact: true });
      });
      await tick(0);
      expect(r.requests.map(({ issues }) => issues)).toEqual([fixture.page_keys[0]!, finalKeys]);
      expect(r.hook.result.current.ranks.get(moved.key)?.read.isFetching).toBe(true);
      await tick(2 * MIN_REFETCH_INTERVAL_MS);
      act(() => refreshQueries(r.client, eventRefreshTargets(event, "alice")));
      // A later cache write must not replace the page facts this in-flight read sent with.
      act(() =>
        r.client.setQueryData(issuesListQueryKey(r.address, 0), {
          ...changed,
          items: changed.items.map((issue) =>
            issue.key === moved.key ? { ...issue, rank: `${issue.rank}newer` } : issue
          ),
        })
      );
      await act(async () => answer.resolve(fixture.answers[0]));
      await tick(2 * MIN_REFETCH_INTERVAL_MS);
      expect(r.requests).toHaveLength(2);
      expect(r.list).toHaveBeenCalledTimes(2);

      const different = {
        ...event,
        payload: { ...event.payload, rank: `${moved.rank}m` },
      } as DispatchEvent;
      const next = Promise.withResolvers<unknown>();
      r.answer(next.promise);
      act(() => {
        void r.hook.result.current.ranks.get(moved.key)!.read.refetch();
      });
      await tick(0);
      expect(r.requests).toHaveLength(3);
      act(() => refreshQueries(r.client, eventRefreshTargets(different, "alice")));
      await act(async () => next.resolve(fixture.answers[0]));
      await tick(2 * MIN_REFETCH_INTERVAL_MS);
      expect(r.requests).toHaveLength(4);
      expect(r.hook.result.current.ranks.get(moved.key)?.read.isFetching).toBe(false);
    } finally {
      answer.resolve(fixture.answers[0]);
      act(() => r.hook.unmount());
      r.client.clear();
    }
  });
});

test("rank coordinated refresh: an unanswered rank read settles after the page has changed keys", async () => {
  const capture = await readListCapture();
  const captured = capture.refresh.find((row) => row.id === "E2")!.event;
  // Schema-derived move within the small fixture page, not a rewritten capture.
  const moved = { ...captured, payload: { ...captured.payload, rank: "0" } } as DispatchEvent;
  await onFakeClock(async () => {
    const r = await rig();
    const firstRank = Promise.withResolvers<unknown>();
    const pageAnswer = Promise.withResolvers<ListIssuesV2Page>();
    let initial!: Promise<void>;
    try {
      r.answer(firstRank.promise);
      act(() => {
        initial = r.client.resetQueries({
          exact: true,
          queryKey: issuesListRankQueryKey(fixture.page_keys[0]!),
        });
      });
      await tick(0);
      expect(r.hook.result.current.ranks.get("BRAVO-61")?.read.data).toBeUndefined();
      const before = r.requests.length;
      const changed = {
        ...r.pages[0]!,
        items: inListOrder([...r.pages[0]!.items!].reverse(), r.address),
      };
      const finalKeys = changed.items.map((issue) => issue.key);
      r.answer(fixture.answers[0]);
      r.list.mockImplementation(async () => pageAnswer.promise);
      await tick(MIN_REFETCH_INTERVAL_MS);
      act(() => refreshQueries(r.client, eventRefreshTargets(moved, "alice")));
      await tick(0);
      await act(async () => {
        pageAnswer.resolve(changed);
        firstRank.resolve(fixture.answers[0]);
        await initial;
      });
      await tick(2 * MIN_REFETCH_INTERVAL_MS);
      expect(r.requests.slice(before).map(({ issues }) => issues)).toEqual([finalKeys]);
      expect(r.hook.result.current.pages.items.map((issue) => issue.key)).toEqual(finalKeys);
      expect(r.hook.result.current.ranks.get(finalKeys[0]!)?.read.isSuccess).toBe(true);
      expect(r.client.isFetching()).toBe(0);
    } finally {
      firstRank.resolve(fixture.answers[0]);
      pageAnswer.resolve(r.pages[0]!);
      act(() => r.hook.unmount());
      r.client.clear();
    }
  });
});
