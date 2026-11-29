import { expect, jest, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";

import { evalsAnswer, openLiveSocket, queryOf } from "../../__tests__/evals-fixture";
import { jump, realClock } from "../../__tests__/fake-clock";
import { nextFrame } from "../../__tests__/frames";
import {
  type FakeLiveSocket,
  installFakeLiveSockets,
  snapshotFrame,
} from "../../__tests__/live-socket-harness";
import { laterShellWorkHeld } from "../shell/boot-work";
import type { EvalsUrlState } from "./evals-url";
import { bootWorkMayRun, firstScreenDrawn, holdBootWorkForTab } from "./firstPaint";
import { useEvalsScope, useTabScopes } from "./useEvalsScope";
import { type EvalsScope, useEvalsViews } from "./useEvalsViews";

const PRESET: EvalsUrlState = {
  brush: null,
  compare: { kind: "previous" },
  repos: [],
  window: { kind: "preset", preset: "28d" },
};

test("a tab left open past a UTC midnight moves its default compare range with the window, and its timer goes with it", async () => {
  jest.useFakeTimers();
  try {
    jest.setSystemTime(new Date("2026-11-23T23:59:00Z"));
    const { result, unmount } = renderHook(() => useEvalsScope("ACME", PRESET));
    // The 28 days to now touch 29 whole UTC days, from 2026-10-26; the range before is as long.
    const before = { from: "2026-09-27T00:00:00.000Z", to: "2026-10-26T00:00:00.000Z" };
    expect(result.current.compare).toEqual(before);
    const scope = result.current;

    // A second before midnight: the same days, and the same scope, so nothing subscribes again.
    await jump(59_000);
    expect(result.current).toBe(scope);

    // Past midnight the server's window starts a day later, and so does the range before it.
    await jump(1_000);
    expect(result.current.compare).toEqual({
      from: "2026-09-28T00:00:00.000Z",
      to: "2026-10-27T00:00:00.000Z",
    });
    expect(result.current.window).toEqual({ preset: 28 });

    // The tab holds one timer, to the next midnight, and drops it when it goes.
    const held = jest.getTimerCount();
    unmount();
    expect(jest.getTimerCount()).toBe(held - 1);
  } finally {
    realClock();
  }
});

test("a custom compare range and compare off do not move at midnight", async () => {
  jest.useFakeTimers();
  try {
    jest.setSystemTime(new Date("2026-11-23T23:59:00Z"));
    const custom: EvalsUrlState = {
      ...PRESET,
      compare: { from: "2026-10-01T00:00:00Z", kind: "custom", to: "2026-10-08T00:00:00Z" },
    };
    const off: EvalsUrlState = { ...PRESET, compare: { kind: "off" } };
    const { result } = renderHook(() => [
      useEvalsScope("ACME", custom),
      useEvalsScope("ACME", off),
    ]);
    await jump(120_000);
    expect(result.current[0]?.compare).toEqual({
      from: "2026-10-01T00:00:00Z",
      to: "2026-10-08T00:00:00Z",
    });
    expect(result.current[1]?.compare).toBeNull();
  } finally {
    realClock();
  }
});

/** Holds the page's boot work for the tab, as the page does on the tab's address (`main.tsx`),
 *  with the timer that would end the hold BOOT_WORK_HOLD_MS on never run: only the tab's first
 *  screen ends the wait the row reads, however slowly the row runs. */
function holdForTab(): void {
  const timers = spyOn(window, "setTimeout").mockImplementation(
    (() => 0) as unknown as typeof window.setTimeout
  );
  try {
    holdBootWorkForTab();
  } finally {
    timers.mockRestore();
  }
}

/** The tab's scope over `narrowing`, the facets set, with the delivery view its sections draw
 *  from it (`useEvalsViews`), which keeps the view of the narrowing the tab holds subscribed. */
function useTab(narrowing: string): EvalsScope {
  const { scope } = useTabScopes("ACME", PRESET, narrowing);
  useEvalsViews(scope, ["delivery"]);
  return scope;
}

/** The delivery views `socket` holds now, each with the narrowing its query carries: the query
 *  but the parameters that are the scope's own. */
function deliveryViews(socket: FakeLiveSocket): { narrowing: string; sub: string }[] {
  const dropped = new Set(socket.unsubscribes().map((frame) => frame.sub));
  return socket
    .subscribes()
    .filter((frame) => queryOf(frame).get("kind") === "delivery" && !dropped.has(frame.sub))
    .map((frame) => {
      const narrowing = queryOf(frame);
      for (const key of ["compare_from", "compare_to", "kind", "limit", "offset", "repo"]) {
        narrowing.delete(key);
      }
      return { narrowing: narrowing.toString(), sub: frame.sub };
    });
}

// Plan D25: the tab's first paint is not narrowed, and no narrowed read runs beside it. A page
// opened on the tab's address holds the shell's later work until the tab's first screen has
// painted (`main.tsx`), and the tab subscribes the narrowing its address sets only then.
test("a tab opened with a facet set subscribes no narrowed delivery view until its first screen has painted, though the unnarrowed one has answered; a facet set after that subscribes at once", async () => {
  const sockets = installFakeLiveSockets();
  holdForTab();
  try {
    expect(laterShellWorkHeld()).toBe(true);
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { rerender, result } = renderHook(({ narrowing }) => useTab(narrowing), {
      initialProps: { narrowing: "author=alice" },
      wrapper: ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    });
    const socket = await openLiveSocket(sockets);
    const plain = await waitFor(() => {
      const views = deliveryViews(socket);
      expect(views.map((view) => view.narrowing)).toEqual([""]);
      return views[0];
    });
    act(() => socket.receive(snapshotFrame(plain?.sub ?? "", evalsAnswer([]))));
    // The unnarrowed view has answered and the first screen has not painted: the tab wants the
    // facets set, and subscribes no view of them.
    expect(result.current).toMatchObject({ held: "", narrowing: "", wanted: "author=alice" });
    expect(deliveryViews(socket).map((view) => view.narrowing)).toEqual([""]);

    // The first screen is drawn, and painted two frames on: the narrowed view is subscribed, the
    // unnarrowed one still held until it answers.
    await act(async () => {
      firstScreenDrawn();
      await nextFrame();
      await nextFrame();
    });
    expect(result.current).toMatchObject({ held: "", narrowing: "author=alice" });
    const narrowed = await waitFor(() => {
      const views = deliveryViews(socket);
      expect(views.map((view) => view.narrowing)).toEqual(["", "author=alice"]);
      return views[1];
    });
    act(() => socket.receive(snapshotFrame(narrowed?.sub ?? "", evalsAnswer([]))));
    await waitFor(() =>
      expect(deliveryViews(socket).map((view) => view.narrowing)).toEqual(["author=alice"])
    );
    expect(result.current.held).toBe("author=alice");

    // A facet set once the first screen has painted, the page's boot work still held for the
    // tab, is subscribed in the render that sets it: the view the tab holds has landed.
    rerender({ narrowing: "author=alice&q=fix" });
    expect(result.current).toMatchObject({
      held: "author=alice",
      narrowing: "author=alice&q=fix",
    });
    await waitFor(() =>
      expect(deliveryViews(socket).map((view) => view.narrowing)).toEqual([
        "author=alice",
        "author=alice&q=fix",
      ])
    );
  } finally {
    cleanup();
    bootWorkMayRun();
    sockets.restore();
  }
});
