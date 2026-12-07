import { afterEach, expect, jest, spyOn, test } from "bun:test";
import { focusManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, renderHook } from "@testing-library/react";
import { createElement, type ReactNode } from "react";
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
import { refreshQueries, trackQueryFetches } from "../../api/query-refresh";
import {
  issuesListQueryKey,
  type ListAddress,
  type ListParameter,
  listPageParameters,
  listParameters,
} from "./list-declaration";
import { issueListPageQuery, useIssueListPages } from "./list-pages";
import { readListCapture } from "./list-test-capture";

// The transport here is a held-answer test seam. Its bodies are the real capture's pages;
// total=300 in P2/P4 is explicitly a unit-test boundary, not a captured server answer.
afterEach(() => {
  jest.restoreAllMocks();
  focusManager.setFocused(undefined);
});

async function rig(id = "E1", total?: number) {
  const capture = await readListCapture();
  const fixture = capture.refresh.find((row) => row.id === id)!;
  expect(fixture).toBeDefined();
  jest.useFakeTimers();
  focusManager.setFocused(true);
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, gcTime: Number.POSITIVE_INFINITY } },
  });
  trackQueryFetches(client);
  const requests: { query: ListIssuesV2Query; signal: AbortSignal | null | undefined }[] = [];
  const held = new Map<number, ReturnType<typeof Promise.withResolvers<ListIssuesV2Page>>>();
  let refused = false;
  let answers = fixture.pages.map((page) => (total === undefined ? page : { ...page, total }));
  const read = spyOn(api, "listIssuesV2").mockImplementation(async (query, init) => {
    requests.push({ query, signal: init?.signal });
    init?.signal?.throwIfAborted();
    if (refused) throw new ApiError(500, { error: "held list failure" });
    const pending = held.get(query.offset ?? 0);
    if (pending !== undefined) return pending.promise;
    const page = answers.find((page) => page.offset === (query.offset ?? 0));
    if (page === undefined) throw new Error(`unexpected offset ${query.offset}`);
    return page;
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
      answers = [...pages];
    },
    client,
    finish,
    fixture,
    held,
    hook,
    loadNext,
    loadThree,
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
    expect(r.requests.map(({ query }) => query.offset)).toEqual([0]);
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
    expect(r.requests.map(({ query }) => query.offset)).toEqual([0, 100, 200]);
    expect(r.hook.result.current.items.map((row) => row.key)).toEqual(
      r.fixture.pages.flatMap((page) => page.items ?? []).map((row) => row.key)
    );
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
    r.held.set(200, answer);
    await r.loadNext();
    await r.loadNext();
    await r.loadNext();
    expect(r.requests.map(({ query }) => query.offset)).toEqual([0, 100, 200]);
    expect(r.hook.result.current.isLoadingNext).toBe(true);
    await act(async () => {
      answer.resolve({ ...r.fixture.pages[2]!, total: 300 });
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
  test(`P7: changing ${Object.keys(change)[0]} starts at zero, leaving old offsets unread`, async () => {
    const r = await rig();
    try {
      await r.loadThree();
      const address = { ...r.fixture.address, ...change };
      act(() => r.hook.rerender({ address }));
      await tick(0);
      expect(r.requests.map(({ query }) => query.offset)).toEqual([0, 100, 200, 0]);
      expect(r.hook.result.current.pages).toHaveLength(1);
      // A return observes only page zero, even though the old deeper pages are cached.
      act(() => r.hook.rerender({ address: r.fixture.address }));
      await tick(0);
      expect(r.hook.result.current.pages).toHaveLength(1);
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
    expect(r.requests.map(({ query }) => query.offset)).toEqual([0, 100, 100]);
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
    expect(r.hook.result.current.isPending).toBe(false);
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
    r.held.set(100, answer);
    await r.loadNext();
    const signal = r.requests.find(({ query }) => query.offset === 100)!.signal!;
    act(() => r.hook.rerender({ address: { ...r.fixture.address, assignee: "me" } }));
    await tick(0);
    expect(signal.aborted).toBe(true);
    await act(async () => {
      answer.resolve(r.fixture.pages[1]!);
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
    r.held.set(100, answer);
    const key = issuesListQueryKey(r.fixture.address, 100);
    let out!: Promise<void>;
    act(() => {
      out = r.client.refetchQueries({ queryKey: key, exact: true });
    });
    await tick(0);
    act(() => refreshQueries(r.client, eventRefreshTargets(r.fixture.event, r.fixture.login)));
    await tick(1_100);
    expect(r.requests.filter(({ query }) => query.offset === 100)).toHaveLength(2);
    r.held.delete(100);
    r.answers(r.fixture.after);
    await act(async () => {
      answer.resolve(r.fixture.pages[1]!);
      await out;
    });
    await tick(1_100);
    expect(r.requests.filter(({ query }) => query.offset === 100)).toHaveLength(3);
    expect(r.requests.filter(({ query }) => query.offset !== 100)).toHaveLength(2);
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
    r.held.set(200, answer);
    await r.loadNext();
    await tick(1_100);
    r.answers(r.fixture.after);
    act(() => refreshQueries(r.client, eventRefreshTargets(r.fixture.event, r.fixture.login)));
    await tick(1_100);
    expect(r.requests.filter(({ query }) => query.offset === 200)).toHaveLength(1);
    r.held.delete(200);
    await act(async () => {
      answer.resolve(r.fixture.pages[2]!);
    });
    await tick(1_100);
    for (const offset of [0, 100, 200]) {
      expect(r.requests.filter(({ query }) => query.offset === offset)).toHaveLength(2);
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
    const pageKey = issuesListQueryKey(r.fixture.address, 100);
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
    expect(r.requests.map(({ query }) => query.offset)).toEqual([0, 100, 200, 100]);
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
    expect(
      r.requests.map(({ query }) => query.offset).sort((a, b) => Number(a) - Number(b))
    ).toEqual([0, 0, 100, 100, 200, 200]);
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

test("the declaration's canonical identity and its typed request agree", async () => {
  const capture = await readListCapture();
  const read = spyOn(api, "listIssuesV2");
  try {
    for (const fixture of capture.filters) {
      const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      try {
        const query = issueListPageQuery(fixture.address, 200);
        expect<readonly ["issues-list", ListParameter[], number]>(query.queryKey).toEqual([
          "issues-list",
          listParameters(fixture.address),
          200,
        ]);
        expect(query.staleTime).toBe(Number.POSITIVE_INFINITY);
        expect(query.refetchInterval).toBe(false);
        expect(query.refetchOnWindowFocus).toBe(false);
        read.mockClear();
        read.mockResolvedValue(fixture.answer);
        await client.fetchQuery(query);
        expect(read).toHaveBeenCalledTimes(1);
        const sent = read.mock.calls[0]![0];
        const actual = new URL(routeUrl("/api/v2/issues", {}, sent), "http://localhost")
          .searchParams;
        const expected = listPageParameters(fixture.address, 200);
        expect<readonly ListParameter[]>([...actual], fixture.name).toEqual(expected);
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
