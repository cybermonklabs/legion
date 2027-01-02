import { afterEach, expect, spyOn, test } from "bun:test";
import {
  infiniteQueryOptions,
  notifyManager,
  QueryClient,
  QueryClientProvider,
  useInfiniteQuery,
} from "@tanstack/react-query";
import { act, render, renderHook, screen } from "@testing-library/react";
import { type ReactNode, useLayoutEffect } from "react";

import { afterFrameAndTasks } from "../__tests__/frames";
import { DispatchQueryClient } from "../api/query-client";
import { backgroundRead, readContext, readingAs } from "../api/read-purpose";
import { WINDOW_OVERSCAN } from "./list/overscan";
import {
  type Continuation,
  RowWindow,
  type RowWindowProps,
  useRowWindow,
  useWindowRow,
} from "./RowWindow";
import type { PagingQuery } from "./row-paging";
import { ONE_POPULATION, queryContinuation } from "./row-paging";

function fixed(
  cursor: string | undefined,
  query: PagingQuery,
  load: (cursor: string) => void
): Continuation {
  return {
    cursor,
    hurry: () => undefined,
    live: {
      key: "fixed",
      read: () => ({ cursor, loaded: 1, of: "fixed", query }),
      subscribe: () => () => undefined,
    },
    load: async (asked: string) => {
      load(asked);
      return "landed";
    },
    population: "fixed",
    query,
  };
}

const ROW_PX = 20;

const restores: (() => void)[] = [];

afterEach(() => {
  for (const restore of restores.splice(0)) restore();
});

function layOutRows(height: number): void {
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const rowHeight = this.hasAttribute("data-window-row") ? height : 0;
    return {
      bottom: rowHeight,
      height: rowHeight,
      left: 0,
      right: 100,
      toJSON: () => ({}),
      top: 0,
      width: 100,
      x: 0,
      y: 0,
    } as DOMRect;
  });
  const offsetHeight = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "offsetHeight");
  Object.defineProperty(HTMLElement.prototype, "offsetHeight", {
    configurable: true,
    get(this: HTMLElement) {
      return this.getBoundingClientRect().height;
    },
  });
  restores.push(() => {
    rect.mockRestore();
    if (offsetHeight === undefined) Reflect.deleteProperty(HTMLElement.prototype, "offsetHeight");
    else Object.defineProperty(HTMLElement.prototype, "offsetHeight", offsetHeight);
  });
}

function reportHeights(): (height: number) => void {
  const observed = new Map<Element, ResizeObserverCallback>();
  const original = window.ResizeObserver;
  window.ResizeObserver = class implements ResizeObserver {
    readonly #callback: ResizeObserverCallback;
    constructor(callback: ResizeObserverCallback) {
      this.#callback = callback;
    }
    disconnect(): void {
      for (const [row, callback] of observed) if (callback === this.#callback) observed.delete(row);
    }
    observe(row: Element): void {
      observed.set(row, this.#callback);
    }
    unobserve(row: Element): void {
      observed.delete(row);
    }
  };
  restores.push(() => {
    window.ResizeObserver = original;
  });
  return (height) =>
    act(() => {
      for (const [target, callback] of [...observed]) {
        const size = [{ blockSize: height, inlineSize: 100 }];
        const entry = {
          borderBoxSize: size,
          contentBoxSize: size,
          contentRect: new DOMRect(0, 0, 100, height),
          devicePixelContentBoxSize: size,
          target,
        };
        callback([entry], new ResizeObserver(() => undefined));
      }
    });
}

function Row({ name }: { name: string }): ReactNode {
  return <li {...useWindowRow()}>{name}</li>;
}

function List({
  rows,
  ...options
}: Pick<
  RowWindowProps<string>,
  "after" | "aside" | "gap" | "kept" | "mounts" | "reads" | "rows" | "sharedScroll"
>): ReactNode {
  return (
    <RowWindow {...options} estimate={() => ROW_PX} label="Rows" rowKey={(row) => row} rows={rows}>
      {(row) => <Row name={row} />}
    </RowWindow>
  );
}

const rowsOf = (from: number, to: number) =>
  Array.from({ length: to - from }, (_, index) => `row ${from + index}`);

test("RowWindow requests a page once per cursor, and rows added above it ask for nothing", async () => {
  layOutRows(ROW_PX);
  const load: string[] = [];
  const continuation = (cursor: string): Continuation =>
    fixed(cursor, "idle", (asked) => load.push(asked));
  const view = render(<List after={continuation("c1")} rows={rowsOf(0, 10)} />);
  try {
    await afterFrameAndTasks();
    expect(load).toEqual(["c1"]);

    view.rerender(<List after={continuation("c1")} rows={rowsOf(-1, 10)} />);
    await afterFrameAndTasks();
    view.rerender(<List after={continuation("c1")} rows={rowsOf(-2, 10)} />);
    await afterFrameAndTasks();
    expect(load, "rows added above the list asked for the same page again").toEqual(["c1"]);

    view.rerender(<List after={continuation("c2")} rows={rowsOf(-2, 20)} />);
    await afterFrameAndTasks();
    expect(load).toEqual(["c1", "c2"]);
  } finally {
    view.unmount();
  }
});

test("RowWindow requests no page while its rows have no layout", async () => {
  layOutRows(0);
  const load: string[] = [];
  const view = render(
    <List after={fixed("c1", "idle", (asked) => load.push(asked))} rows={rowsOf(0, 10)} />
  );
  try {
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    expect(load, "a list with no layout requested a page").toEqual([]);
  } finally {
    view.unmount();
  }
});

test("RowWindow keeps its window and the height of its rows while they have no layout", async () => {
  layOutRows(2 * ROW_PX);
  const report = reportHeights();
  const view = render(<List after={fixed("c1", "idle", () => undefined)} rows={rowsOf(0, 200)} />);
  try {
    await afterFrameAndTasks();
    const list = screen.getByRole("list", { name: "Rows" });
    const drawn = () => ({
      below: list.style.paddingBottom,
      rows: [...list.children].map((row) => row.textContent),
    });
    const shown = drawn();
    expect(shown.rows.length).toBeLessThan(200);
    report(0);
    await afterFrameAndTasks();
    expect(drawn()).toEqual(shown);
    report(3 * ROW_PX);
    await afterFrameAndTasks();
    expect(drawn()).not.toEqual(shown);
  } finally {
    view.unmount();
  }
});

test("a row that RowWindow first mounts without layout counts at its estimate", async () => {
  layOutRows(0);
  const view = render(<List after={fixed("c1", "idle", () => undefined)} rows={rowsOf(0, 200)} />);
  try {
    await afterFrameAndTasks();
    const list = screen.getByRole("list", { name: "Rows" });
    expect(list.children.length).toBeLessThan(200);
    expect(Number.parseFloat(list.style.paddingBottom)).toBe((200 - list.children.length) * ROW_PX);
  } finally {
    view.unmount();
  }
});

test("RowWindow asks for no next page when the page that landed moved the end off the screen", async () => {
  layOutRows(ROW_PX);
  const load: string[] = [];
  const continuation = (cursor: string): Continuation =>
    fixed(cursor, "idle", (asked) => load.push(asked));
  const view = render(<List after={continuation("c1")} rows={rowsOf(0, 10)} />);
  try {
    await afterFrameAndTasks();
    expect(load).toEqual(["c1"]);

    view.rerender(<List after={continuation("c2")} rows={rowsOf(0, 200)} />);
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    expect(load, "the window asked for the next page with its end off the screen").toEqual(["c1"]);
  } finally {
    view.unmount();
  }
});

test("RowWindow loads nothing from a commit that draws the end while the query has paused", async () => {
  layOutRows(ROW_PX);
  const load: string[] = [];
  const continuation = (query: "idle" | "paused"): Continuation =>
    fixed("a", query, (asked) => load.push(asked));
  const view = render(<List after={continuation("idle")} rows={rowsOf(0, 200)} />);
  try {
    await afterFrameAndTasks();
    expect(load).toEqual([]);

    view.rerender(<List after={continuation("paused")} rows={rowsOf(0, 10)} />);
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    expect(load, "the window loaded while its query was paused").toEqual([]);

    view.rerender(<List after={continuation("idle")} rows={rowsOf(0, 10)} />);
    await afterFrameAndTasks();
    expect(load).toEqual(["a"]);
  } finally {
    view.unmount();
  }
});

test("RowWindow loads the new cursor once from a commit that draws the end while the cursor moves", async () => {
  layOutRows(ROW_PX);
  const load: string[] = [];
  const continuation = (cursor: string): Continuation =>
    fixed(cursor, "idle", (asked) => load.push(asked));
  const view = render(<List after={continuation("a")} rows={rowsOf(0, 200)} />);
  try {
    await afterFrameAndTasks();
    expect(load).toEqual([]);

    view.rerender(<List after={continuation("b")} rows={rowsOf(0, 10)} />);
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    view.rerender(<List after={continuation("b")} rows={rowsOf(0, 10)} />);
    await afterFrameAndTasks();
    expect(load, "the window loaded a cursor it never drew, or the new one twice").toEqual(["b"]);
  } finally {
    view.unmount();
  }
});

test("the review's case: a trim that keeps the first page leaves Load more working", async () => {
  const asked: string[] = [];
  const pageAt = (offset: number, rows: number) => ({
    items: Array.from({ length: rows }, (_, index) => ({ id: `row-${offset + index + 1}` })),
    total: 60,
  });
  const client = new QueryClient({
    defaultOptions: {
      queries: {
        gcTime: Number.POSITIVE_INFINITY,
        retry: false,
        staleTime: Number.POSITIVE_INFINITY,
      },
    },
  });
  const query = infiniteQueryOptions({
    getNextPageParam: (last: { items: { id: string }[]; total: number }, pages) =>
      pages.flatMap((page) => page.items).length < last.total
        ? String(pages.flatMap((page) => page.items).length)
        : undefined,
    initialPageParam: "0",
    queryFn: ({ pageParam }) => {
      asked.push(pageParam);
      return Promise.resolve(pageAt(Number(pageParam), pageParam === "0" ? 50 : 10));
    },
    queryKey: ["rows", "trim"] as const,
  });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  await client.fetchInfiniteQuery(query);
  const hook = renderHook(
    () => {
      const data = useInfiniteQuery(query);
      const after = queryContinuation(client, query, String, data, ONE_POPULATION);
      return useRowWindow({ after, estimate: () => ROW_PX, keys: ["row-1"] });
    },
    { wrapper }
  );

  try {
    await act(async () => {
      hook.result.current.paging.press();
      await afterFrameAndTasks();
    });
    expect(asked).toEqual(["0", "50"]);
    await act(async () => {
      client.setQueryData(query.queryKey, (held) =>
        held === undefined
          ? held
          : { pageParams: held.pageParams.slice(0, 1), pages: held.pages.slice(0, 1) }
      );
      await afterFrameAndTasks();
    });
    await act(async () => {
      hook.result.current.paging.press();
      await afterFrameAndTasks();
    });
    expect(asked, "the trimmed list asked for no page again").toEqual(["0", "50", "50"]);
  } finally {
    hook.unmount();
    client.clear();
  }
});

test("the review's case: a live event prepended to the drawn page sends no older page again", async () => {
  layOutRows(ROW_PX);
  const asked: (number | null)[] = [];
  const key = "CORE-1";
  const first = Array.from({ length: 200 }, (_, index) => ({ issue_key: key, seq: 200 - index }));
  const query = infiniteQueryOptions({
    getNextPageParam: (page: { issue_key: string; seq: number }[]) =>
      page.length >= 200 ? page.at(-1)?.seq : undefined,
    initialPageParam: null as number | null,
    queryFn: ({ pageParam }) => {
      asked.push(pageParam);
      if (pageParam !== null) throw new Error("the older page is unavailable");
      return Promise.resolve(first);
    },
    queryKey: ["events", key] as const,
  });
  const client = new QueryClient({
    defaultOptions: {
      queries: {
        gcTime: Number.POSITIVE_INFINITY,
        retry: false,
        staleTime: Number.POSITIVE_INFINITY,
      },
    },
  });
  function Fixture(): ReactNode {
    const read = useInfiniteQuery(query);
    const after = queryContinuation(client, query, String, read, ONE_POPULATION);
    const rows = read.data?.pages[0]?.slice(-5) ?? [];
    return (
      <RowWindow
        after={after}
        estimate={() => ROW_PX}
        label="Issue activity"
        rowKey={(row) => String(row.seq)}
        rows={rows}
        words={{
          loading: "Loading older",
          more: "Load older",
          refused: "Could not load older activity.",
          retry: "Retry",
        }}
      >
        {(row) => <Row name={String(row.seq)} />}
      </RowWindow>
    );
  }
  await client.fetchInfiniteQuery(query);
  const view = render(
    <QueryClientProvider client={client}>
      <Fixture />
    </QueryClientProvider>
  );

  try {
    await afterFrameAndTasks();
    expect(asked).toEqual([null, 1]);
    await act(async () => {
      client.setQueryData(query.queryKey, (held) =>
        held === undefined
          ? held
          : {
              pageParams: held.pageParams,
              pages: [
                [{ issue_key: key, seq: 201 }, ...(held.pages[0] ?? [])],
                ...held.pages.slice(1),
              ],
            }
      );
      await afterFrameAndTasks();
    });
    expect(asked, "a live event sent the refused older page again").toEqual([null, 1]);
  } finally {
    view.unmount();
    client.clear();
  }
});

test("the page under a drawn end keeps the purpose of the refresh that added it, and is the person's once the person draws another list", async () => {
  layOutRows(ROW_PX);
  const reads: [list: string, page: string, purpose: string][] = [];
  let more = true;
  const listOf = (name: string) =>
    infiniteQueryOptions({
      getNextPageParam: (page: { next?: string; row: string }) => page.next,
      initialPageParam: "0",
      queryFn: async ({ pageParam }) => {
        reads.push([name, pageParam, readContext().purpose]);
        return { next: more && pageParam === "0" ? "1" : undefined, row: `${name} ${pageParam}` };
      },
      queryKey: ["rows", "purpose", name] as const,
    });
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  function Fixture({ name }: { readonly name: string }): ReactNode {
    const query = listOf(name);
    const read = useInfiniteQuery(query);
    return (
      <RowWindow
        after={queryContinuation(client, query, String, read, ONE_POPULATION)}
        estimate={() => ROW_PX}
        label="Rows"
        rowKey={String}
        rows={read.data?.pages.map(({ row }) => row) ?? []}
      >
        {(row) => <Row name={row} />}
      </RowWindow>
    );
  }
  const list = (name: string) => (
    <QueryClientProvider client={client}>
      <Fixture name={name} />
    </QueryClientProvider>
  );
  await readingAs(backgroundRead(), () => client.fetchInfiniteQuery(listOf("other")));
  more = false;
  await client.fetchInfiniteQuery(listOf("drawn"));
  const view = render(list("drawn"));

  try {
    await act(afterFrameAndTasks);
    reads.splice(0);
    more = true;
    await act(async () => {
      await readingAs(backgroundRead(), () =>
        client.refetchQueries({ queryKey: listOf("drawn").queryKey })
      );
      await afterFrameAndTasks();
    });
    expect(reads.splice(0)).toEqual([
      ["drawn", "0", "background"],
      ["drawn", "1", "background"],
    ]);

    view.rerender(list("other"));
    await act(afterFrameAndTasks);
    expect(reads).toEqual([["other", "1", "interactive"]]);
  } finally {
    view.unmount();
    client.clear();
  }
});

test("a list that holds another population under one query key reads as another list", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const query = infiniteQueryOptions({
    getNextPageParam: () => "50",
    initialPageParam: "0",
    queryFn: ({ pageParam }) => Promise.resolve({ fallback: pageParam !== "0", items: [] }),
    queryKey: ["cell", "todo"] as const,
  });
  await client.fetchInfiniteQuery(query);
  const continuationOf = (population: string) =>
    queryContinuation(
      client,
      query,
      String,
      {
        data: client.getQueryData(query.queryKey),
        fetchStatus: "idle",
      },
      () => population
    );

  expect(continuationOf("claimed").live.read().of).not.toBe(
    continuationOf("unclaimed").live.read().of
  );
  expect(continuationOf("claimed").population).toBe(continuationOf("claimed").live.read().of);
  client.clear();
});

test("the review's case: a press from the committed list cannot page a population it has not seen", async () => {
  const asked: string[] = [];
  const query = infiniteQueryOptions({
    getNextPageParam: () => "50",
    initialPageParam: "0",
    queryFn: ({ pageParam }) => {
      asked.push(`takeable:${pageParam}`);
      return Promise.resolve({ population: "takeable" });
    },
    queryKey: ["cell", "retro"] as const,
  });
  const client = new QueryClient({
    defaultOptions: {
      queries: {
        gcTime: Number.POSITIVE_INFINITY,
        retry: false,
        staleTime: Number.POSITIVE_INFINITY,
      },
    },
  });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  await client.fetchInfiniteQuery(query);
  const hook = renderHook(
    () => {
      const data = useInfiniteQuery(query);
      const after = queryContinuation(
        client,
        query,
        String,
        data,
        (page) => page?.population ?? ""
      );
      return { ...useRowWindow({ after, estimate: () => ROW_PX, keys: ["row-1"] }), after };
    },
    { wrapper }
  );
  const scheduled: (() => void)[] = [];
  notifyManager.setScheduler((work) => scheduled.push(work));

  try {
    expect(hook.result.current.after.population.endsWith("|takeable")).toBe(true);
    await act(async () => {
      client.setQueryData(query.queryKey, (held) =>
        held === undefined ? held : { ...held, pages: [{ population: "unclaimed" }] }
      );
      await afterFrameAndTasks();
    });
    const before = [...asked];
    await act(async () => {
      hook.result.current.paging.press();
      await afterFrameAndTasks();
    });
    expect(asked, "a press from the drawn list paged a population it never saw").toEqual(before);
    await act(async () => {
      for (const work of scheduled.splice(0)) work();
      await afterFrameAndTasks();
    });
    expect(hook.result.current.after.population.endsWith("|unclaimed")).toBe(true);
  } finally {
    notifyManager.setScheduler((work) => work());
    hook.unmount();
    client.clear();
  }
});

test("a child window that draws a new query pages only the new query", async () => {
  layOutRows(ROW_PX);
  const requested: string[] = [];
  const options = (id: string) =>
    infiniteQueryOptions({
      getNextPageParam: (page: { next?: string }) => page.next,
      initialPageParam: "0",
      queryFn: async ({ pageParam }) => {
        requested.push(`${id}/${pageParam}`);
        return {};
      },
      queryKey: ["rows", id] as const,
      staleTime: Number.POSITIVE_INFINITY,
    });
  const client = new QueryClient();
  for (const id of ["A", "B"]) {
    client.setQueryData(options(id).queryKey, { pageParams: ["0"], pages: [{ next: "50" }] });
  }
  function QueryWindow({ id, count }: { id: string; count: number }): ReactNode {
    const query = options(id);
    const data = useInfiniteQuery(query);
    const after = queryContinuation(client, query, String, data, ONE_POPULATION);
    return <List after={after} rows={rowsOf(0, count).map((row) => `${id}/${row}`)} />;
  }
  const tree = (id: string, count: number) => (
    <QueryClientProvider client={client}>
      <QueryWindow count={count} id={id} />
    </QueryClientProvider>
  );
  const view = render(tree("A", 200));
  try {
    await afterFrameAndTasks();
    expect(requested).toEqual([]);
    view.rerender(tree("B", 10));
    await afterFrameAndTasks();
    expect(requested).toEqual(["B/50"]);
  } finally {
    view.unmount();
    client.clear();
  }
});

test("a page in flight cannot replace a newer population in the same cache entry", async () => {
  const pending = Promise.withResolvers<{ population: string; next?: string }>();
  const requested: string[] = [];
  const query = infiniteQueryOptions({
    getNextPageParam: (page: { next?: string }) => page.next,
    initialPageParam: "0",
    queryFn: ({ pageParam }) => {
      requested.push(pageParam);
      return pending.promise;
    },
    queryKey: ["rows", "changing population"] as const,
    staleTime: Number.POSITIVE_INFINITY,
  });
  const client = new QueryClient();
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  client.setQueryData(query.queryKey, {
    pageParams: ["0"],
    pages: [{ next: "50", population: "A" }],
  });
  const view = renderHook(
    () =>
      queryContinuation(
        client,
        query,
        String,
        useInfiniteQuery(query),
        (page) => page?.population ?? ""
      ),
    { wrapper }
  );
  try {
    await act(async () => {
      const after = view.result.current;
      const load = after.load("50", after.population);
      expect(requested).toEqual(["50"]);
      const replacement = { pageParams: ["0"], pages: [{ next: "50", population: "B" }] };
      client.setQueryData(query.queryKey, replacement);
      pending.resolve({ population: "A" });
      expect(await load).toBe("skipped");
      const cached = client.getQueryData(query.queryKey);
      expect(cached?.pages.map((page) => page.population) ?? []).toEqual(["B"]);
      expect(cached?.pageParams ?? []).toEqual(["0"]);
      expect(client.getQueryState(query.queryKey)?.fetchStatus).toBe("idle");
    });
  } finally {
    view.unmount();
    client.clear();
  }
});

test("keys that share a TanStack cache entry use one paging identity", () => {
  const client = new QueryClient();
  const options = (queryKey: readonly ["rows", { first: number; second: number }]) =>
    infiniteQueryOptions({
      getNextPageParam: (page: { next?: string }) => page.next,
      initialPageParam: "0",
      queryFn: async () => ({}),
      queryKey,
    });
  const a = options(["rows", { first: 1, second: 2 }]);
  const b = options(["rows", { second: 2, first: 1 }]);
  const data = { pageParams: ["0"], pages: [{ next: "50" }] };
  const rendered = {
    data,
    fetchStatus: "idle" as const,
  };
  try {
    client.setQueryData(a.queryKey, data);
    expect(client.getQueryData(b.queryKey) === data).toBe(true);
    const first = queryContinuation(client, a, String, rendered, ONE_POPULATION);
    const second = queryContinuation(client, b, String, rendered, ONE_POPULATION);
    expect(second.population).toBe(first.population);
    expect(second.live.read()).toEqual(first.live.read());
  } finally {
    client.clear();
  }
});

test("a live prepend stays in the cache while a pressed older page is retried", async () => {
  type Page = { rows: string[]; next?: string };
  const pending = Promise.withResolvers<Page>();
  const requested: string[] = [];
  const query = infiniteQueryOptions({
    getNextPageParam: (page: Page) => page.next,
    initialPageParam: "0",
    queryFn: ({ pageParam }): Promise<Page> => {
      requested.push(pageParam);
      return requested.length === 1 ? pending.promise : Promise.resolve({ rows: ["older"] });
    },
    queryKey: ["rows", "live updates"] as const,
    staleTime: Number.POSITIVE_INFINITY,
  });
  const client = new QueryClient();
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  client.setQueryData(query.queryKey, {
    pageParams: ["0"],
    pages: [{ next: "50", rows: ["existing"] }],
  });
  const view = renderHook(
    () => {
      const result = useInfiniteQuery(query);
      const after = queryContinuation(client, query, String, result, ONE_POPULATION);
      return useRowWindow({ after, estimate: () => ROW_PX, keys: ["existing"] });
    },
    { wrapper }
  );
  try {
    await act(async () => {
      view.result.current.paging.press();
      expect(requested).toEqual(["50"]);
      client.setQueryData(query.queryKey, {
        pageParams: ["0"],
        pages: [{ next: "50", rows: ["live", "existing"] }],
      });
      pending.resolve({ rows: ["obsolete"] });
      await afterFrameAndTasks();
    });
    await act(afterFrameAndTasks);
    expect(requested).toEqual(["50", "50"]);
    const cached = client.getQueryData(query.queryKey);
    expect(cached?.pages.flatMap((page) => page.rows) ?? []).toEqual(["live", "existing", "older"]);
    expect(cached?.pageParams ?? []).toEqual(["0", "50"]);
  } finally {
    view.unmount();
    client.clear();
  }
});

function drawnList() {
  const list = screen.getByRole("list", { name: "Rows" });
  const px = (length: string) => Number.parseFloat(length) || 0;
  const rows = [...list.querySelectorAll<HTMLElement>(":scope > li")];
  return {
    names: rows.map((row) => row.textContent),
    padding: px(list.style.paddingTop) + px(list.style.paddingBottom),
    space: rows.map((row) => px(row.style.marginTop) + px(row.style.marginBottom)),
  };
}

test("RowWindow mounts a kept row outside its window at that row's own place", async () => {
  layOutRows(ROW_PX);
  const view = render(<List gap={4} kept={["row 150", "gone"]} rows={rowsOf(0, 200)} />);
  try {
    await afterFrameAndTasks();
    const { names, padding, space } = drawnList();
    const windowed = names.slice(0, -1);
    expect(windowed).toEqual(rowsOf(0, windowed.length));
    expect(names.at(-1)).toBe("row 150");
    expect(windowed.length).toBeLessThan(100);
    expect(space.at(-1)).toBe((150 - windowed.length) * (ROW_PX + 4));
    expect(padding).toBe(49 * (ROW_PX + 4));
  } finally {
    view.unmount();
  }
});

test("RowWindow keeps the element of a row that it sets aside, and gives it no place in the list", async () => {
  layOutRows(ROW_PX);
  const view = render(<List kept={["row 3"]} rows={rowsOf(0, 10)} />);
  try {
    await afterFrameAndTasks();
    const row = screen.getByText("row 3");
    expect(row).toHaveAttribute("aria-posinset", "4");
    const others = rowsOf(0, 10).filter((name) => name !== "row 3");
    view.rerender(<List aside={["row 3"]} kept={["row 3"]} rows={others} />);
    await afterFrameAndTasks();
    expect(screen.getByText("row 3")).toBe(row);
    expect(row).not.toHaveAttribute("aria-posinset");
    expect(row).not.toBeVisible();
    expect(drawnList().names).toEqual([...others, "row 3"]);
    view.rerender(<List kept={["row 3"]} rows={rowsOf(0, 10)} />);
    await afterFrameAndTasks();
    expect(screen.getByText("row 3")).toBe(row);
    expect(row).toBeVisible();
    expect(drawnList().names).toEqual(rowsOf(0, 10));
  } finally {
    view.unmount();
  }
});

test("RowWindow mounts nothing and has no height while it has no rows", async () => {
  layOutRows(ROW_PX);
  const view = render(<List rows={[]} />);
  try {
    await afterFrameAndTasks();
    expect(drawnList()).toEqual({ names: [], padding: 0, space: [] });
  } finally {
    view.unmount();
  }
});

test("RowWindow mounts no more rows than usual below a row that fills the screen", async () => {
  layOutPage((row) => (row === "row 1" ? SCREEN_PX : ROW_PX));
  const view = render(<List rows={rowsOf(0, 200)} />);
  try {
    await afterFrameAndTasks();
    expect([...rowsOnScreen().keys()]).toEqual(["row 0", "row 1"]);
    expect(drawnList().names).toEqual(rowsOf(0, 2 + WINDOW_OVERSCAN));
  } finally {
    view.unmount();
  }
});

test("RowWindow that mounts no window keeps its kept row and its height, and requests no page", async () => {
  layOutRows(ROW_PX);
  const load: string[] = [];
  const after = fixed("c1", "idle", (asked) => load.push(asked));
  const view = render(<List after={after} mounts={false} rows={rowsOf(0, 10)} />);
  try {
    await afterFrameAndTasks();
    expect(drawnList()).toEqual({ names: [], padding: 10 * ROW_PX, space: [] });
    view.rerender(<List after={after} kept={["row 9"]} mounts={false} rows={rowsOf(0, 10)} />);
    await afterFrameAndTasks();
    expect(drawnList()).toEqual({ names: ["row 9"], padding: 9 * ROW_PX, space: [0] });
    expect(load).toEqual([]);
    view.rerender(<List after={after} rows={rowsOf(0, 10)} />);
    await afterFrameAndTasks();
    expect(load).toEqual(["c1"]);
  } finally {
    view.unmount();
  }
});

test("RowWindow that may not read mounts its rows and requests no page until it may", async () => {
  layOutRows(ROW_PX);
  const load: string[] = [];
  const after = fixed("c1", "idle", (asked) => load.push(asked));
  const view = render(<List after={after} reads={false} rows={rowsOf(0, 10)} />);
  try {
    await afterFrameAndTasks();
    expect(drawnList().names).toEqual(rowsOf(0, 10));
    expect(load).toEqual([]);
    view.rerender(<List after={after} rows={rowsOf(0, 10)} />);
    await afterFrameAndTasks();
    expect(load).toEqual(["c1"]);
  } finally {
    view.unmount();
  }
});

const LIST_TOP_PX = 200;
const SCREEN_PX = 600;

const scrollPageTo = (top: number) => {
  Object.defineProperty(window, "scrollY", { configurable: true, value: top, writable: true });
  act(() => {
    window.dispatchEvent(new Event("scroll"));
  });
};

function layOutPage(heightOf: (row: string) => number): void {
  const { innerHeight } = window;
  window.innerHeight = SCREEN_PX;
  const px = (length: string) => Number.parseFloat(length) || 0;
  const rect = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const list = this.closest<HTMLElement>("ul");
    if (list === null) return new DOMRect();
    let top = LIST_TOP_PX - window.scrollY;
    if (this === list) return new DOMRect(0, top, 100, SCREEN_PX);
    top += px(list.style.paddingTop);
    for (const row of list.querySelectorAll<HTMLElement>(":scope > li")) {
      const height = heightOf(row.textContent);
      top += px(row.style.marginTop);
      if (row === this) return new DOMRect(0, top, 100, height);
      top += height + px(row.style.marginBottom) + px(list.style.rowGap);
    }
    return new DOMRect();
  });
  const offsetHeight = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "offsetHeight");
  Object.defineProperty(HTMLElement.prototype, "offsetHeight", {
    configurable: true,
    get(this: HTMLElement) {
      return this.getBoundingClientRect().height;
    },
  });
  restores.push(() => {
    rect.mockRestore();
    window.innerHeight = innerHeight;
    Object.defineProperty(window, "scrollY", { configurable: true, value: 0, writable: true });
    if (offsetHeight === undefined) Reflect.deleteProperty(HTMLElement.prototype, "offsetHeight");
    else Object.defineProperty(HTMLElement.prototype, "offsetHeight", offsetHeight);
  });
}

const rowsOnScreen = () =>
  new Map(
    [...document.querySelectorAll("ul > li")].flatMap((row) => {
      const { bottom, top } = row.getBoundingClientRect();
      return bottom > 0 && top < SCREEN_PX ? [[row.textContent, top] as const] : [];
    })
  );

const mixedHeight = (row: string) => {
  const [list, index] = row.split(" ");
  return list === "tall" ? 31 + (Number(index) % 5) * 23 : 9 + (Number(index) % 3);
};

const named = (list: string) => Array.from({ length: 200 }, (_, index) => `${list} ${index}`);

for (const nearLate of [false, true]) {
  const arrival = nearLate ? "comes near only after the page scrolled" : "the reader jumped down";
  test(`RowWindows that share a scroll move their rows on the screen with the page alone, scrolling up where one ${arrival}`, async () => {
    layOutPage(mixedHeight);
    const heights = new Map<string, number>();
    const lists = (near: boolean) => (
      <>
        <List gap={4} mounts={near} rows={named("tall")} sharedScroll={heights} />
        <List gap={4} rows={named("short")} sharedScroll={heights} />
      </>
    );
    const view = render(lists(!nearLate));
    try {
      await afterFrameAndTasks();
      const from = 1_500;
      scrollPageTo(from);
      view.rerender(lists(true));
      await afterFrameAndTasks();
      let before = rowsOnScreen();
      const columns = new Set([...before.keys()].map((row) => row.split(" ")[0]));
      expect([...columns]).toEqual(["tall", "short"]);
      expect(document.querySelectorAll("ul > li").length).toBeLessThan(150);
      for (let top = from - 60; top >= 0; top -= 60) {
        scrollPageTo(top);
        const after = rowsOnScreen();
        for (const [row, was] of before) {
          const is = after.get(row);
          if (is !== undefined) expect(`${row} at ${is}`).toBe(`${row} at ${was + 60}`);
        }
        before = after;
      }
      expect(before.get("tall 0")).toBe(LIST_TOP_PX);
      expect(before.get("short 0")).toBe(LIST_TOP_PX);
    } finally {
      view.unmount();
    }
  });
}

test("a RowWindow that shares a scroll reads no page from a jump that leaves it above the screen", async () => {
  layOutPage(() => ROW_PX);
  const load: string[] = [];
  const view = render(
    <List
      after={fixed("c1", "idle", (asked) => load.push(asked))}
      rows={rowsOf(0, 200)}
      sharedScroll={new Map()}
    />
  );
  try {
    await afterFrameAndTasks();
    scrollPageTo(20_000);
    await afterFrameAndTasks();
    expect(load, "a jump past the list read its next page").toEqual([]);
    scrollPageTo(LIST_TOP_PX + 195 * ROW_PX - SCREEN_PX);
    await afterFrameAndTasks();
    expect(load).toEqual(["c1"]);
  } finally {
    view.unmount();
  }
});

test("RowWindow in a scroll it shares holds the space of its unmounted rows in its rows, not in its own box", async () => {
  layOutRows(ROW_PX);
  const view = render(<List rows={rowsOf(0, 200)} sharedScroll={new Map()} />);
  try {
    await afterFrameAndTasks();
    const { names, padding, space } = drawnList();
    expect(names.length).toBeLessThan(200);
    expect(padding).toBe(0);
    expect(space.at(-1)).toBe((200 - names.length) * ROW_PX);
  } finally {
    view.unmount();
  }
});

function FirstLayoutEffect({ run }: { readonly run: () => void }): null {
  useLayoutEffect(() => {
    run();
  });
  return null;
}

test("RowWindow holds the rows on the screen while rows come, go and move above them", async () => {
  layOutPage(() => ROW_PX);
  const scrollBy = spyOn(window, "scrollBy").mockImplementation(((_left: number, by: number) => {
    Reflect.set(window, "scrollY", window.scrollY + by);
  }) as typeof window.scrollBy);
  restores.push(() => scrollBy.mockRestore());
  const list = rowsOf(0, 200);
  const anchoring: string[] = [];
  const page = (rows: readonly string[]) => (
    <>
      <FirstLayoutEffect
        run={() =>
          anchoring.push(document.documentElement.style.getPropertyValue("overflow-anchor"))
        }
      />
      <List rows={rows} />
    </>
  );
  const view = render(page(list));
  const redraw = async (rows: readonly string[]) => {
    anchoring.length = 0;
    view.rerender(page(rows));
    scrollPageTo(window.scrollY);
    await afterFrameAndTasks();
    return { anchoring: anchoring[0], top: rowsOnScreen().get("row 52") };
  };
  try {
    await afterFrameAndTasks();
    scrollPageTo(LIST_TOP_PX + 50 * ROW_PX + 5);
    await afterFrameAndTasks();
    const top = rowsOnScreen().get("row 52");
    expect(rowsOnScreen().has("row 50")).toBe(true);
    const moved = ["row 50", ...list.filter((row) => row !== "row 50")];
    const held = { anchoring: "none", top };
    expect(await redraw(moved), "a row on the screen moved to the top").toEqual(held);
    await afterFrameAndTasks();
    const more = [...rowsOf(-3, 0), ...moved];
    expect(await redraw(more), "three rows came above").toEqual({ anchoring: "", top });
    const fewer = more.filter((row) => row !== "row 49");
    expect(await redraw(fewer), "the row at the top of the screen went").toEqual(held);
  } finally {
    view.unmount();
  }
});
