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
  const list = referencedByRead(client, REFERENCE, "header").list(20);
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

test("the owner widens a list at once when its press needs no read, and hands each window it sets to that list's keeper, from which the next list starts", async () => {
  const reads = stubReads();
  const client = observed("details", reads);
  const read = referencedByRead(client, REFERENCE, "details");
  const kept: number[] = [];
  const first = read.list(20, (window) => kept.push(window));
  const close = first.open();
  await waitFor(() => expect(client.isFetching()).toBe(0));
  expect(await first.press()).toBe(true);
  expect(first.state().window).toBe(40);
  expect(kept).toEqual([40]);
  close();

  const again = read.list(kept.at(-1) ?? 20);
  stops.push(again.open());
  expect(again.state().window).toBe(40);

  const reset: number[] = [];
  const next = read.list(20, (window) => reset.push(window));
  stops.push(next.open());
  expect(await next.press()).toBe(true);
  expect(next.state().window).toBe(40);
  expect(reset).toEqual([40]);
  expect(reads.offsets()).toEqual([0, 20]);
});

test("the owner takes a page read that fails while the Retry of a refresh's failure over held pages waits on it as that Retry's failure, with a later refresh waiting on the same read", async () => {
  const reads = stubReads(comments(1, 45));
  reads.page.mockRejectedValueOnce(new Error("the pages are down"));
  const client = observed("header", reads);
  const list = referencedByRead(client, REFERENCE, "header").list(20);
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

test("a list that Details opens again with the same keeper while its press is out draws the window that press widens", async () => {
  const reads = stubReads();
  const client = observed("details", reads);
  const kept: number[] = [];
  const reveal = (window: number) => {
    kept.push(window);
  };
  const wrapper = ({ children }: { children: ReactNode }) =>
    createElement(QueryClientProvider, { client }, children);
  const mount = () =>
    renderHook(() => useReferencedByList(REFERENCE, "details", { drawn: 20, reveal }), {
      wrapper,
    });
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
  expect(kept).toEqual([40]);
  expect(reads.offsets()).toEqual([0, 20]);
});
