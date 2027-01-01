import { afterEach, expect, test } from "bun:test";
import {
  InfiniteQueryObserver,
  type QueryClient,
  QueryClientProvider,
  QueryObserver,
} from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";

import { referencedByPageAt } from "../../__tests__/graph-fixture";
import { eventRefreshTargets } from "../../api/event-refresh";
import { removeReaderReads } from "../../api/query-client";
import { refreshQueries } from "../../api/query-refresh";
import {
  CITATION,
  comments,
  ISSUE,
  LIST,
  newClient,
  REFERENCE,
  type Reads,
  stubReads,
} from "./referenced-by-list-fixture";
import {
  type ReferencedBySurface,
  referencedByCountQuery,
  referencedByPagesQuery,
  referencedByRead,
  referencedByWindow,
  useReferencedByList,
} from "./referenced-by-pages";

const stops: (() => void)[] = [];

afterEach(() => {
  for (const stop of stops.splice(0).reverse()) stop();
});

function observed(surface: ReferencedBySurface, reads: Reads): QueryClient {
  const client = newClient();
  const stopPages = new InfiniteQueryObserver(
    client,
    referencedByPagesQuery(REFERENCE, surface)
  ).subscribe(() => undefined);
  const stopCount = new QueryObserver(client, referencedByCountQuery(REFERENCE, surface)).subscribe(
    () => undefined
  );
  stops.push(() => {
    stopCount();
    stopPages();
    client.clear();
    reads.restore();
  });
  return client;
}

test("the owner widens a list's window by a page when its press's read answers, not when that read fails, and to the failed press's window when its Retry answers", async () => {
  const reads = stubReads();
  const client = observed("header", reads);
  const list = referencedByRead(client, REFERENCE, "header").list(referencedByWindow());
  stops.push(list.open());
  await waitFor(() => expect(client.isFetching()).toBe(0));
  expect(list.state()).toMatchObject({ pressing: undefined, window: 20 });

  const page = reads.hold(20);
  const pressed = list.press();
  expect(list.state()).toMatchObject({ pressing: "more", window: 20 });
  page.resolve(referencedByPageAt(ISSUE, LIST, 20));
  expect(await pressed).toBe(true);
  expect(list.state()).toMatchObject({ pressing: undefined, window: 40 });

  reads.page.mockRejectedValueOnce(new Error("the pages are down"));
  expect(await list.press()).toBe(false);
  expect(list.state()).toMatchObject({ failed: { window: 60 }, pressing: undefined, window: 40 });

  expect(await list.retry()).toBe(true);
  expect(list.state()).toMatchObject({ failed: undefined, pressing: undefined, window: 60 });
  expect(reads.offsets()).toEqual([0, 20, 40, 40]);
});

test("the owner widens a list at once when its press needs no read, and the next list over the same window starts from it, while a list over a new one starts at one page", async () => {
  const reads = stubReads();
  const client = observed("details", reads);
  const read = referencedByRead(client, REFERENCE, "details");
  const kept = referencedByWindow();
  const first = read.list(kept);
  const close = first.open();
  await waitFor(() => expect(client.isFetching()).toBe(0));
  expect(await first.press()).toBe(true);
  expect(first.state().window).toBe(40);
  expect(kept.rows).toBe(40);
  close();

  const again = read.list(kept);
  stops.push(again.open());
  expect(again.state().window).toBe(40);

  const next = read.list(referencedByWindow());
  stops.push(next.open());
  expect(next.state().window).toBe(20);
  expect(await next.press()).toBe(true);
  expect(next.state().window).toBe(40);
  expect(reads.offsets()).toEqual([0, 20]);
});

test("the owner takes a page read that fails while the Retry of a refresh's failure over held pages waits on it as that Retry's failure, with a later refresh waiting on the same read", async () => {
  const reads = stubReads(comments(1, 45));
  reads.page.mockRejectedValueOnce(new Error("the pages are down"));
  const client = observed("header", reads);
  const list = referencedByRead(client, REFERENCE, "header").list(referencedByWindow());
  stops.push(list.open());
  await waitFor(() => expect(client.isFetching()).toBe(0));
  expect(await list.retry()).toBe(true);

  reads.rows = reads.rows.slice(1);
  reads.page.mockRejectedValueOnce(new Error("the pages are down"));
  refreshQueries(client, eventRefreshTargets(CITATION, "alice"));
  await waitFor(() => expect(list.state().refreshFailed).toBe(true));
  await waitFor(() => expect(client.isFetching()).toBe(0));
  expect(list.state().failed).toBeUndefined();

  const own = reads.hold(0);
  const retried = list.retry();
  await waitFor(() => expect(reads.offsets()).toEqual([0, 0, 0, 0]));
  reads.rows = [...reads.rows, ...comments(46, 46)];
  refreshQueries(client, eventRefreshTargets(CITATION, "alice"));
  reads.hold(0);
  own.reject(new Error("the pages are down"));
  expect(await retried).toBe(false);
  await waitFor(() => expect(reads.offsets()).toEqual([0, 0, 0, 0, 0]));
  expect(list.state()).toMatchObject({ failed: { window: 20 }, pressing: undefined, window: 20 });
});

test("a list that closes beside another one whose page read failed sends no read, and the Retry of the list that stays open reads that page", async () => {
  const reads = stubReads();
  const page = reads.hold(20);
  const client = observed("details", reads);
  const read = referencedByRead(client, REFERENCE, "details");
  const list = read.list({ rows: 40 });
  stops.push(list.open());
  const close = read.list(referencedByWindow()).open();
  await waitFor(() => expect(reads.offsets()).toEqual([0, 20]));
  page.reject(new Error("the pages are down"));
  await waitFor(() => expect(list.state().failed).toEqual({ again: undefined, window: 40 }));
  await waitFor(() => expect(client.isFetching()).toBe(0));

  close();
  await waitFor(() => expect(client.isFetching()).toBe(0));
  expect(reads.offsets()).toEqual([0, 20]);
  expect(list.state().failed).toEqual({ again: undefined, window: 40 });

  expect(await list.retry()).toBe(true);
  expect(reads.offsets()).toEqual([0, 20, 20]);
  expect(list.state()).toMatchObject({ failed: undefined, window: 40 });
});

test("a list that Details opens again over the same window while its press is out draws the window that press widens", async () => {
  const reads = stubReads();
  const client = observed("details", reads);
  const kept = referencedByWindow();
  const wrapper = ({ children }: { children: ReactNode }) =>
    createElement(QueryClientProvider, { client }, children);
  const mount = () =>
    renderHook(() => useReferencedByList(REFERENCE, "details", kept), { wrapper });
  const first = mount();
  await waitFor(() => expect(client.isFetching()).toBe(0));

  const page = reads.hold(20);
  let pressed = Promise.resolve(false);
  act(() => {
    pressed = first.result.current.list.press();
  });
  first.unmount();
  const again = mount();
  stops.push(again.unmount);
  expect(again.result.current.state.window).toBe(20);

  await act(async () => page.resolve(referencedByPageAt(ISSUE, LIST, 20)));
  expect(await pressed).toBe(true);
  expect(again.result.current.state.window).toBe(40);
  expect(kept.rows).toBe(40);
  expect(reads.offsets()).toEqual([0, 20]);
});

test("a count read that a page's read joined, removed with the reader's reads at sign-out, starts no count read after it", async () => {
  const reads = stubReads();
  const client = observed("header", reads);
  await waitFor(() => expect(client.isFetching()).toBe(0));

  reads.holdCount();
  void client.refetchQueries(referencedByCountQuery(REFERENCE, "header")).catch(() => undefined);
  await client.refetchQueries({ queryKey: referencedByPagesQuery(REFERENCE, "header").queryKey });
  expect(reads.offsets()).toEqual([0, 0]);
  const countsOf = (reference: string) =>
    reads.count.mock.calls.filter(([query]) => query.to === reference).length;
  const counts = countsOf(REFERENCE);

  removeReaderReads(client);

  const next = "dispatch://NEXT-1";
  const count = reads.holdCount();
  void client.fetchQuery(referencedByCountQuery(next, "header"));
  await client.fetchInfiniteQuery(referencedByPagesQuery(next, "header"));
  count.resolve({ count: 0 });
  await waitFor(() => expect(countsOf(next)).toBe(2));
  expect(countsOf(REFERENCE)).toBe(counts);
});
