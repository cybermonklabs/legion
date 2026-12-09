import { afterEach, expect, jest, spyOn, test } from "bun:test";
import { focusManager, QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, cleanup, renderHook } from "@testing-library/react";
import { createElement, type ReactNode } from "react";
import { appQueryClient } from "../../__tests__/app-query-client";
import { realClock, tick } from "../../__tests__/fake-clock";
import {
  ApiError,
  api,
  createApiClient,
  type ListIssuesV2Page,
  type ListIssuesV2Query,
} from "../../api/client";
import { eventRefreshTargets } from "../../api/event-refresh";
import { routeUrl } from "../../api/paths";
import { projectsQuery } from "../../api/queries";
import { refreshQueries, trackQueryFetches } from "../../api/query-refresh";
import {
  ISSUE_LIST_PAGE_SIZE,
  issuesListQueryKey,
  type ListAddress,
  type ListParameter,
  listPageParameters,
  listParameters,
} from "./list-declaration";
import { type ListPosition, listPosition } from "./list-order";
import { issueListPageQuery, type ListPage, useIssueListPages } from "./list-pages";
import { readListCapture } from "./list-test-capture";
import { inListOrder } from "./list-test-order";

// The transport here is a held-answer test seam. Its bodies are the real capture's pages, read
// by position as `GET /api/v2/issues` reads them with `after`: the captured offset pages are one
// list in order, and each later page's answer starts with the last row of the page before it.
// total=300 in P2/P4 is explicitly a unit-test boundary, not a captured server answer.
afterEach(() => {
  jest.restoreAllMocks();
  focusManager.setFocused(undefined);
});

/** The answer `GET /api/v2/issues` gives `query` over `pages`, the whole list in order: its rows
 *  after the row at `after`, at most `limit` of them, offset 0. */
function answerByPosition(
  pages: readonly ListIssuesV2Page[],
  query: ListIssuesV2Query,
  address: ListAddress,
  total = pages[0]!.total
): ListIssuesV2Page {
  const rows = pages.flatMap((page) => page.items ?? []);
  const from =
    query.after === undefined
      ? 0
      : rows.findIndex((row) => listPosition(row, address) === query.after) + 1;
  if (from === 0 && query.after !== undefined) throw new Error(`no row stands at ${query.after}`);
  const limit = query.limit ?? ISSUE_LIST_PAGE_SIZE;
  return { ...pages[0]!, items: rows.slice(from, from + limit), limit, offset: 0, total };
}

/** The place in the chain a request reads: 0 with no position, else the page whose
 *  next-to-last row before it is the one at `after`. */
function placeOf(
  pages: readonly ListIssuesV2Page[],
  query: ListIssuesV2Query,
  address: ListAddress
): number {
  if (query.after === undefined) return 0;
  const rows = pages.flatMap((page) => page.items ?? []);
  const index = rows.findIndex((row) => listPosition(row, address) === query.after);
  return (index + 2) / ISSUE_LIST_PAGE_SIZE;
}

/** The answer for the page at `place` of the captured offset pages, as the position read gives
 *  it: page 0 as captured, a later page led by the last row of the page before it. */
function chained(
  pages: readonly ListIssuesV2Page[],
  place: number,
  total = pages[place]!.total
): ListIssuesV2Page {
  const page = pages[place]!;
  if (place === 0) return { ...page, total };
  const overlap = pages[place - 1]!.items!.at(-1)!;
  return {
    ...page,
    items: [overlap, ...(page.items ?? [])],
    limit: ISSUE_LIST_PAGE_SIZE + 1,
    offset: 0,
    total,
  };
}

/** The list over the capture `id`, its reads answered by position from its pages. `client` is a
 *  bare one with no retry unless a row hands it the page's own (`appQueryClient`). */
async function rig(
  id = "E1",
  total?: number,
  client: QueryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, gcTime: Number.POSITIVE_INFINITY } },
  })
) {
  const capture = await readListCapture();
  const fixture = capture.refresh.find((row) => row.id === id)!;
  expect(fixture).toBeDefined();
  jest.useFakeTimers();
  focusManager.setFocused(true);
  trackQueryFetches(client);
  const requests: {
    query: ListIssuesV2Query;
    place: number;
    signal: AbortSignal | null | undefined;
  }[] = [];
  const held = new Map<number, ReturnType<typeof Promise.withResolvers<ListIssuesV2Page>>>();
  let refused = false;
  let answers: readonly ListIssuesV2Page[] = fixture.pages;
  const read = spyOn(api, "listIssuesV2").mockImplementation(async (sent, init) => {
    const query = sent as ListIssuesV2Query;
    const place = placeOf(answers, query, fixture.address);
    requests.push({ query, place, signal: init?.signal });
    init?.signal?.throwIfAborted();
    if (refused) throw new ApiError(500, { error: "held list failure" });
    const pending = held.get(place);
    if (pending !== undefined) return pending.promise;
    if (!Number.isInteger(place) || place >= answers.length) {
      throw new Error(`unexpected page ${place}`);
    }
    return answerByPosition(answers, query, fixture.address, total);
  });
  const wrapper = ({ children }: { children: ReactNode }) =>
    createElement(QueryClientProvider, { client }, children);
  const hook = renderHook(({ address }: { address: ListAddress }) => useIssueListPages(address), {
    initialProps: { address: fixture.address },
    wrapper,
  });
  const loadNext = async () => {
    act(() => {
      hook.result.current.loadNext();
      hook.result.current.loadNext();
    });
    await tick(0);
  };
  const loadThree = async () => {
    await tick(0);
    await loadNext();
    await loadNext();
  };
  const finish = () => {
    act(cleanup);
    client.clear();
    read.mockRestore();
    realClock();
  };
  return {
    answers: (pages: readonly ListIssuesV2Page[]) => {
      answers = pages;
    },
    client,
    finish,
    fixture,
    held,
    hook,
    loadNext,
    loadThree,
    places: () => requests.map(({ place }) => place),
    read,
    requests,
    refuse: (value: boolean) => {
      refused = value;
    },
    wrapper,
  };
}

test("P1: opening the list reads page zero once, shared by both observers", async () => {
  const r = await rig();
  try {
    renderHook(() => useIssueListPages(r.fixture.address), { wrapper: r.wrapper });
    await tick(0);
    expect(r.places()).toEqual([0]);
    expect(r.requests[0]!.query.after).toBeUndefined();
    expect(r.requests[0]!.query.limit).toBe(ISSUE_LIST_PAGE_SIZE);
    expect(r.requests[0]!.query.offset).toBeUndefined();
    expect(r.hook.result.current.items).toEqual(r.fixture.pages[0]!.items ?? []);
    expect(r.hook.result.current.visibleProjects).toEqual(r.fixture.pages[0]!.visible_projects);
  } finally {
    r.finish();
  }
});

test("P2: near the end of two pages with total 300, page two loads once", async () => {
  const r = await rig("E1", 300);
  try {
    await r.loadThree();
    expect(r.places()).toEqual([0, 1, 2]);
    // Each later page reads one row more than a page, after the next-to-last row held before
    // it, and its first row, the last row held before it, is not joined twice.
    for (const place of [1, 2]) {
      const { query } = r.requests[place]!;
      expect(query.limit).toBe(ISSUE_LIST_PAGE_SIZE + 1);
      expect(query.offset).toBeUndefined();
      expect(query.after).toBe(
        listPosition(r.fixture.pages[place - 1]!.items!.at(-2)!, r.fixture.address)
      );
    }
    expect(r.hook.result.current.items.map((row) => row.key)).toEqual(
      r.fixture.pages.flatMap((page) => page.items ?? []).map((row) => row.key)
    );
    expect(r.hook.result.current.pages.map((page) => page?.overlap?.key ?? null)).toEqual([
      null,
      r.fixture.pages[0]!.items!.at(-1)!.key,
      r.fixture.pages[1]!.items!.at(-1)!.key,
    ]);
  } finally {
    r.finish();
  }
});

test("P3: repeated near-end notifications while the next read is out make no request", async () => {
  const r = await rig("E1", 300);
  try {
    await tick(0);
    await r.loadNext();
    const answer = Promise.withResolvers<ListIssuesV2Page>();
    r.held.set(2, answer);
    await r.loadNext();
    await r.loadNext();
    await r.loadNext();
    expect(r.places()).toEqual([0, 1, 2]);
    expect(r.hook.result.current.isLoadingNext).toBe(true);
    await act(async () => {
      answer.resolve(chained(r.fixture.pages, 2, 300));
    });
    await tick(0);
    expect(r.hook.result.current.hasMore).toBe(false);
  } finally {
    r.finish();
  }
});

test("P4: after total is reached near-end notifications make no request", async () => {
  const r = await rig("E1", 300);
  try {
    await r.loadThree();
    await r.loadNext();
    await r.loadNext();
    expect(r.requests).toHaveLength(3);
    expect(r.hook.result.current.hasMore).toBe(false);
  } finally {
    r.finish();
  }
});

test("P5: five event-free minutes make no request", async () => {
  const r = await rig();
  try {
    await tick(0);
    await tick(300_000, 10_000);
    expect(r.requests).toHaveLength(1);
  } finally {
    r.finish();
  }
});

test("P6: hiding and showing without an event makes no request", async () => {
  const r = await rig();
  try {
    await tick(0);
    act(() => focusManager.setFocused(false));
    await tick(5_000);
    act(() => focusManager.setFocused(true));
    await tick(5_000);
    expect(r.requests).toHaveLength(1);
  } finally {
    r.finish();
  }
});

for (const change of [
  { view: "mine" },
  { project: ["ALPHA"] },
  { status: ["triage"] },
  { priority: ["none"] },
  { label: ["lantern"] },
  { nolabel: ["lantern"] },
  { assignee: "me" },
  { group: "status" },
  { sort: "-created" },
] satisfies Partial<ListAddress>[]) {
  test(`P7: changing ${Object.keys(change)[0]} starts at its first page, leaving old pages unread`, async () => {
    const r = await rig();
    try {
      await r.loadThree();
      const address = { ...r.fixture.address, ...change };
      // The changed list's made-up rows in its own order, as its server would answer them.
      const rows = inListOrder(
        r.fixture.pages.flatMap((page) => page.items ?? []),
        address
      );
      r.answers([{ ...r.fixture.pages[0]!, items: rows }]);
      act(() => r.hook.rerender({ address }));
      await tick(0);
      expect(r.places()).toEqual([0, 1, 2, 0]);
      expect(r.requests[3]!.query.after).toBeUndefined();
      expect(r.hook.result.current.pages).toHaveLength(1);
      // The list holds its first page, with no error shown.
      expect(r.hook.result.current.state).toBe("ready");
      expect(r.hook.result.current.items).toEqual(rows.slice(0, ISSUE_LIST_PAGE_SIZE));
      // A return observes only page zero, even though the old deeper pages are cached.
      act(() => r.hook.rerender({ address: r.fixture.address }));
      await tick(0);
      expect(r.hook.result.current.pages).toHaveLength(1);
      expect(r.hook.result.current.state).toBe("ready");
      expect(r.hook.result.current.items).toEqual(r.fixture.pages[0]!.items ?? []);
      expect(r.requests).toHaveLength(4);
    } finally {
      r.finish();
    }
  });
}

test("a failed first page exposes retry; a failed continuation keeps earlier rows", async () => {
  const r = await rig();
  try {
    await tick(0);
    r.refuse(true);
    await r.loadNext();
    expect(r.hook.result.current.state).toBe("error");
    expect(r.hook.result.current.items).toEqual(r.fixture.pages[0]!.items ?? []);
    r.refuse(false);
    await act(async () => {
      await r.hook.result.current.refetch();
    });
    await tick(0);
    expect(r.hook.result.current.state).toBe("ready");
    expect(r.places()).toEqual([0, 1, 1]);
    r.refuse(true);
    act(() => r.hook.rerender({ address: { ...r.fixture.address, assignee: "none" } }));
    await tick(0);
    expect(r.hook.result.current.state).toBe("error");
    expect(r.hook.result.current.items).toEqual([]);
    r.refuse(false);
    await act(async () => {
      await r.hook.result.current.refetch();
    });
    await tick(0);
    expect(r.hook.result.current.state).toBe("ready");
  } finally {
    r.finish();
  }
});

// The app's defaults give a failed read two quick retries, 500 ms apart (`queryRetry`). The
// list's page reads take none: the reader's Retry asks again, one read a press.
test("under the app's defaults a failed page read is one request and shows the error state, each Retry press one more, while another query of the app still retries", async () => {
  const r = await rig("E1", undefined, appQueryClient());
  const projects = spyOn(api, "listProjects").mockRejectedValue(
    new ApiError(500, { error: "the projects read failed" })
  );
  try {
    await tick(0);
    r.refuse(true);
    await r.loadNext();
    // Past both retries the app's defaults would make.
    await tick(5_000);
    expect(r.places()).toEqual([0, 1]);
    expect(r.hook.result.current.state).toBe("error");
    expect(r.hook.result.current.items).toEqual(r.fixture.pages[0]!.items ?? []);
    act(() => void r.hook.result.current.refetch());
    await tick(5_000);
    expect(r.places()).toEqual([0, 1, 1]);
    expect(r.hook.result.current.state).toBe("error");
    r.refuse(false);
    act(() => void r.hook.result.current.refetch());
    await tick(0);
    expect(r.places()).toEqual([0, 1, 1, 1]);
    expect(r.hook.result.current.state).toBe("ready");
    // The scope: the shell's projects read keeps the app's two retries.
    renderHook(() => useQuery(projectsQuery()), { wrapper: r.wrapper });
    await tick(5_000);
    expect(projects).toHaveBeenCalledTimes(3);
  } finally {
    r.finish();
  }
});

// A failed read ends its wave, and every read waiting on the failed page ends with it, so no
// wave reads a marked page again on its own: not after the wait, and not when the hidden tab is
// shown again. The reader's Retry resumes the marked wave.
test("a failed page 0 under an event that marks three held pages reads nothing more until Retry, which reads each marked page once, in chain order", async () => {
  const r = await rig("E3", undefined, appQueryClient());
  try {
    await r.loadThree();
    await tick(1_100);
    expect(r.places()).toEqual([0, 1, 2]);
    const held = r.hook.result.current.items;
    const failure = Promise.withResolvers<ListIssuesV2Page>();
    r.held.set(0, failure);
    r.answers(r.fixture.after);
    act(() => refreshQueries(r.client, eventRefreshTargets(r.fixture.event, r.fixture.login)));
    await tick(1_100);
    expect(r.places()).toEqual([0, 1, 2, 0]);
    r.held.delete(0);
    await act(async () => failure.reject(new ApiError(500, { error: "page 0 failed" })));
    // Past both retries the app's defaults would make, and the scheduler's second between reads.
    await tick(5_000);
    expect(r.places()).toEqual([0, 1, 2, 0]);
    expect(r.hook.result.current.state).toBe("error");
    expect(r.hook.result.current.items).toEqual(held);
    act(() => focusManager.setFocused(false));
    await tick(5_000);
    act(() => focusManager.setFocused(true));
    await tick(5_000);
    expect(r.places()).toEqual([0, 1, 2, 0]);
    expect(r.hook.result.current.items).toEqual(held);
    act(() => void r.hook.result.current.refetch());
    await tick(1_100);
    expect(r.places()).toEqual([0, 1, 2, 0, 0, 1, 2]);
    expect(r.hook.result.current.state).toBe("ready");
    expect(r.hook.result.current.items).toEqual(
      r.fixture.after.flatMap((page) => page.items ?? [])
    );
  } finally {
    r.finish();
  }
});

test("an actual captured empty answer gives the empty state without a continuation", async () => {
  const r = await rig();
  try {
    await tick(0);
    const capture = await readListCapture();
    const empty = capture.filters.find((row) => row.answer.total === 0 && row.answer.offset === 0)!;
    expect(empty).toBeDefined();
    r.answers([empty.answer]);
    act(() => r.hook.rerender({ address: empty.address }));
    await tick(0);
    expect(r.hook.result.current.state).toBe("empty");
    expect(r.hook.result.current.items).toEqual([]);
    expect(r.hook.result.current.hasMore).toBe(false);
    await r.loadNext();
    expect(r.requests).toHaveLength(2);
  } finally {
    r.finish();
  }
});

test("leaving a view aborts its outstanding transport read and discards its late answer", async () => {
  const r = await rig();
  try {
    await tick(0);
    const answer = Promise.withResolvers<ListIssuesV2Page>();
    r.held.set(1, answer);
    await r.loadNext();
    const signal = r.requests.find(({ place }) => place === 1)!.signal!;
    act(() => r.hook.rerender({ address: { ...r.fixture.address, assignee: "me" } }));
    await tick(0);
    expect(signal.aborted).toBe(true);
    await act(async () => {
      answer.resolve(chained(r.fixture.pages, 1));
    });
    await tick(0);
    expect(r.hook.result.current.pages).toHaveLength(1);
    expect(r.hook.result.current.items).toEqual(r.fixture.pages[0]!.items ?? []);
  } finally {
    r.finish();
  }
});

test("E26: an event during page one's read owes one more read after it settles", async () => {
  const r = await rig();
  try {
    await r.loadThree();
    await tick(1_100);
    const answer = Promise.withResolvers<ListIssuesV2Page>();
    r.held.set(1, answer);
    const key = issuesListQueryKey(r.fixture.address, 1);
    let out!: Promise<void>;
    act(() => {
      out = r.client.refetchQueries({ queryKey: key, exact: true });
    });
    await tick(0);
    act(() => refreshQueries(r.client, eventRefreshTargets(r.fixture.event, r.fixture.login)));
    await tick(1_100);
    expect(r.requests.filter(({ place }) => place === 1)).toHaveLength(2);
    r.held.delete(1);
    r.answers(r.fixture.after);
    await act(async () => {
      answer.resolve(chained(r.fixture.pages, 1));
      await out;
    });
    await tick(1_100);
    expect(r.requests.filter(({ place }) => place === 1)).toHaveLength(3);
    expect(r.requests.filter(({ place }) => place !== 1)).toHaveLength(2);
    expect(r.hook.result.current.items).toEqual(
      r.fixture.after.flatMap((page) => page.items ?? [])
    );
  } finally {
    r.finish();
  }
});

test("E26: an in-flight continuation with no earlier answer still owes its shifted page", async () => {
  const r = await rig("E3");
  try {
    await tick(0);
    await r.loadNext();
    const answer = Promise.withResolvers<ListIssuesV2Page>();
    r.held.set(2, answer);
    await r.loadNext();
    await tick(1_100);
    r.answers(r.fixture.after);
    act(() => refreshQueries(r.client, eventRefreshTargets(r.fixture.event, r.fixture.login)));
    await tick(1_100);
    expect(r.requests.filter(({ place }) => place === 2)).toHaveLength(1);
    r.held.delete(2);
    await act(async () => {
      answer.resolve(chained(r.fixture.pages, 2));
    });
    await tick(1_100);
    for (const place of [0, 1, 2]) {
      expect(r.requests.filter((request) => request.place === place)).toHaveLength(2);
    }
    expect(r.hook.result.current.items).toEqual(
      r.fixture.after.flatMap((page) => page.items ?? [])
    );
  } finally {
    r.finish();
  }
});

test("E27: a move in any project holds the event read without replacing page snapshots", async () => {
  const r = await rig();
  try {
    await r.loadThree();
    await tick(1_100);
    const move = Promise.withResolvers<void>();
    const mutation = r.client
      .getMutationCache()
      .build(r.client, { mutationKey: ["board-move", "ANOTHER"], mutationFn: () => move.promise });
    let pending!: Promise<void>;
    act(() => {
      pending = mutation.execute(undefined);
    });
    await tick(0);
    const snapshot = r.hook.result.current.items;
    const pageKey = issuesListQueryKey(r.fixture.address, 1);
    const pageSnapshot = r.client.getQueryData<ListIssuesV2Page>(pageKey);
    act(() => refreshQueries(r.client, eventRefreshTargets(r.fixture.event, r.fixture.login)));
    await tick(2_000);
    expect(r.requests).toHaveLength(3);
    expect(r.hook.result.current.items).toEqual(snapshot);
    expect(r.client.getQueryData<ListIssuesV2Page>(pageKey)).toBe(pageSnapshot);
    r.answers(r.fixture.after);
    await act(async () => {
      move.resolve();
      await pending;
    });
    await tick(0);
    expect(r.places()).toEqual([0, 1, 2, 1]);
  } finally {
    r.finish();
  }
});

test("E28: hidden E1 then E3 read nothing until shown, then each owed page once", async () => {
  const r = await rig("E3");
  try {
    await r.loadThree();
    await tick(1_100);
    const capture = await readListCapture();
    const title = capture.refresh.find((row) => row.id === "E1")!;
    act(() => focusManager.setFocused(false));
    act(() => {
      refreshQueries(r.client, eventRefreshTargets(title.event, title.login));
      refreshQueries(r.client, eventRefreshTargets(r.fixture.event, r.fixture.login));
    });
    await tick(5_000);
    expect(r.requests).toHaveLength(3);
    r.answers(r.fixture.after);
    act(() => focusManager.setFocused(true));
    await tick(1_100);
    expect(r.places().sort((a, b) => a - b)).toEqual([0, 0, 1, 1, 2, 2]);
    expect(r.hook.result.current.items).toEqual(
      r.fixture.after.flatMap((page) => page.items ?? [])
    );
  } finally {
    r.finish();
  }
});

test("a page waiting on a move is cancelled when its view leaves, without sending a read", async () => {
  const r = await rig();
  try {
    await tick(0);
    const move = Promise.withResolvers<void>();
    const mutation = r.client
      .getMutationCache()
      .build(r.client, { mutationKey: ["board-move", "ALPHA"], mutationFn: () => move.promise });
    let pending!: Promise<void>;
    act(() => {
      pending = mutation.execute(undefined);
    });
    await tick(0);
    act(() => r.hook.rerender({ address: { ...r.fixture.address, sort: "priority" } }));
    await tick(0);
    act(() => r.hook.unmount());
    await act(async () => {
      move.resolve();
      await pending;
    });
    await tick(0);
    expect(r.requests).toHaveLength(1);
  } finally {
    r.finish();
  }
});

test("each order's position names the server's fields in its order, each time as answered", () => {
  const row: ListPosition = {
    key: "CORE-12",
    status: "in_progress",
    rank: "a0Z",
    resolved_priority: null,
    created_at: "2026-09-10T00:00:00.123456Z",
    updated_at: "2026-09-11T00:00:00.5Z",
  };
  const position = (group: ListAddress["group"], sort: ListAddress["sort"]) =>
    listPosition(row, { group, sort });
  expect(position("none", "rank")).toBe("a0Z,2026-09-10T00:00:00.123456Z,CORE-12");
  expect(position("none", "priority")).toBe("none,a0Z,2026-09-10T00:00:00.123456Z,CORE-12");
  expect(position("none", "-updated")).toBe("2026-09-11T00:00:00.5Z,CORE-12");
  expect(position("none", "-created")).toBe("2026-09-10T00:00:00.123456Z,CORE-12");
  expect(position("project", "rank")).toBe("CORE,a0Z,2026-09-10T00:00:00.123456Z,CORE-12");
  expect(position("status", "-created")).toBe("in_progress,2026-09-10T00:00:00.123456Z,CORE-12");
  // A field the order repeats is repeated: the group's priority, then the sort's.
  expect(
    listPosition({ ...row, resolved_priority: 2 }, { group: "priority", sort: "priority" })
  ).toBe("2,2,a0Z,2026-09-10T00:00:00.123456Z,CORE-12");
});

test("the declaration's canonical identity and its typed request agree", async () => {
  const capture = await readListCapture();
  const read = spyOn(api, "listIssuesV2");
  try {
    for (const fixture of capture.filters) {
      const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      try {
        const sentParameters = () => {
          const url = routeUrl("/api/v2/issues", {}, read.mock.calls.at(-1)![0]);
          return [...new URL(url, "http://localhost").searchParams] as ListParameter[];
        };
        const first = issueListPageQuery(fixture.address, 0);
        expect<readonly ["issues-list", ListParameter[], number]>(first.queryKey).toEqual([
          "issues-list",
          listParameters(fixture.address),
          0,
        ]);
        expect(first.staleTime).toBe(Number.POSITIVE_INFINITY);
        expect(first.refetchInterval).toBe(false);
        expect(first.refetchOnWindowFocus).toBe(false);
        read.mockClear();
        read.mockResolvedValueOnce(fixture.answer);
        await client.fetchQuery(first);
        expect(read).toHaveBeenCalledTimes(1);
        expect<readonly ListParameter[]>(sentParameters(), fixture.name).toEqual(
          listPageParameters(fixture.address, 0)
        );
        // The next page reads from the next-to-last row of the first, and its answer starts
        // with the first page's last row.
        const rows = fixture.answer.items ?? [];
        const next = issueListPageQuery(fixture.address, 1);
        expect<readonly ["issues-list", ListParameter[], number]>(next.queryKey).toEqual([
          "issues-list",
          listParameters(fixture.address),
          1,
        ]);
        read.mockResolvedValueOnce({ ...fixture.answer, items: rows.slice(-1), limit: 101 });
        const page: ListPage = await client.fetchQuery(next);
        expect(read).toHaveBeenCalledTimes(2);
        const after = rows.at(-2);
        expect<readonly ListParameter[]>(sentParameters(), fixture.name).toEqual(
          listPageParameters(
            fixture.address,
            1,
            after === undefined ? undefined : listPosition(after, fixture.address)
          )
        );
        expect(page.items).toEqual([]);
        expect(page.overlap).toEqual(rows.at(-1) ?? null);
      } finally {
        client.clear();
      }
    }
  } finally {
    read.mockRestore();
  }
});

test("v2 reads use the common credentials, headers, abort signal and API refusals", async () => {
  const capture = await readListCapture();
  const answer = capture.orders[0]!.answer;
  const calls: { path: RequestInfo | URL; init?: RequestInit }[] = [];
  const transport = createApiClient(async (path, init) => {
    calls.push({ path, init });
    return Response.json(answer);
  });
  const controller = new AbortController();
  expect(
    await transport.listIssuesV2(
      { sort: "rank", limit: 100, offset: 0 },
      { signal: controller.signal, headers: { "If-None-Match": "held-validator" } }
    )
  ).toEqual(answer);
  expect(String(calls[0]!.path)).toBe("/api/v2/issues?sort=rank&limit=100&offset=0");
  expect(calls[0]!.init?.credentials).toBe("same-origin");
  expect(new Headers(calls[0]!.init?.headers).get("Dispatch-Trees")).toBe("1");
  expect(new Headers(calls[0]!.init?.headers).get("If-None-Match")).toBe("held-validator");
  expect(calls[0]!.init?.signal).toBeDefined();
  const refused = createApiClient(async () =>
    Response.json({ code: "INVALID_QUERY", error: "invalid list" }, { status: 400 })
  );
  await expect(refused.listIssuesV2({ limit: 100 })).rejects.toBeInstanceOf(ApiError);
});
