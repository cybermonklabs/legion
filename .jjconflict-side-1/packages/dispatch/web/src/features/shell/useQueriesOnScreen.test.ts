import { expect, test } from "bun:test";
import { hashKey, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook } from "@testing-library/react";
import { createElement, type ReactNode } from "react";
import { installIntersectionObserver } from "../../__tests__/intersection-observer";
import { queryScreenState, useQueriesOnScreen } from "./useQueriesOnScreen";

// Two cards can hold one ask's thread: the query is on screen while either stands on screen or
// near it, off screen while both stand farther off, and reported by nobody once neither is
// mounted, whatever the last report said.
test("a query two components report is on while either is on, off while both are off, and unreported once neither is mounted", () => {
  const screen = installIntersectionObserver();
  const queryClient = new QueryClient();
  const key = ["ask-thread", "ask-1"];
  const state = () => queryScreenState(queryClient, hashKey(key));
  const wrapper = ({ children }: { children: ReactNode }) =>
    createElement(QueryClientProvider, { client: queryClient }, children);
  const cards = [0, 1].map(() => {
    const hook = renderHook(() => useQueriesOnScreen([key]), { wrapper });
    const element = document.createElement("div");
    return { element, hook, unwatch: hook.result.current[1](element) };
  });
  const [first, second] = cards;
  try {
    // Each counts as on screen until the browser first says where it stands.
    expect(state()).toBe("on");
    act(() => screen.hide(first.element));
    expect(first.hook.result.current[0]).toBe(false);
    expect(state()).toBe("on");
    act(() => screen.hide(second.element));
    expect(state()).toBe("off");
    act(() => screen.show(first.element));
    expect(state()).toBe("on");

    // The one that stood on screen goes, and the one left stands off it.
    first.hook.unmount();
    expect(state()).toBe("off");
    second.hook.unmount();
    expect(state()).toBeUndefined();
  } finally {
    for (const card of cards) card.unwatch?.();
    screen.restore();
  }
});

// One component can draw its query in two parts, such as a settled ask's record and the thread
// under it: it stands near while either part does, so a report that one part stands off never
// hides the other, and a part that detaches stops its own watch alone and takes its report with it.
test("one component whose ref is on two elements is on while either is near, and a detached element's report leaves with it", () => {
  const screen = installIntersectionObserver();
  const queryClient = new QueryClient();
  const key = ["ask-thread", "ask-1"];
  const state = () => queryScreenState(queryClient, hashKey(key));
  const card = renderHook(() => useQueriesOnScreen([key]), {
    wrapper: ({ children }: { children: ReactNode }) =>
      createElement(QueryClientProvider, { client: queryClient }, children),
  });
  const record = document.createElement("div");
  const thread = document.createElement("div");
  let unwatchRecord = card.result.current[1](record);
  const unwatchThread = card.result.current[1](thread);
  try {
    expect(card.result.current[0]).toBe(true);
    act(() => screen.hide(record));
    act(() => screen.show(thread));
    expect(card.result.current[0]).toBe(true);
    expect(state()).toBe("on");
    // A later report that the record stands off leaves the thread's standing.
    act(() => screen.hide(record));
    expect(state()).toBe("on");
    act(() => screen.hide(thread));
    expect(card.result.current[0]).toBe(false);
    expect(state()).toBe("off");
    act(() => screen.show(record));
    expect(state()).toBe("on");

    // The record stood near and detaches: the card stands where its thread stands, off, and the
    // record's watch has stopped while the thread's goes on.
    act(() => unwatchRecord?.());
    unwatchRecord = undefined;
    expect(card.result.current[0]).toBe(false);
    expect(state()).toBe("off");
    expect(screen.observed().includes(record)).toBe(false);
    act(() => screen.show(record));
    expect(state()).toBe("off");
    act(() => screen.show(thread));
    expect(state()).toBe("on");
  } finally {
    card.unmount();
    unwatchRecord?.();
    unwatchThread?.();
    screen.restore();
  }
  expect(state()).toBeUndefined();
});

// A page in a background tab is not laid out, and the browser reports no intersection until the
// page is shown again. A card drawn there stands off screen until its first report, so the refresh
// the shown page owes reads only the cards the browser then reports near, not every card the page
// holds.
test("a component mounted while the page is hidden stands off screen until the browser first reports it", () => {
  const screen = installIntersectionObserver();
  const queryClient = new QueryClient();
  const key = ["ask-thread", "ask-1"];
  const state = () => queryScreenState(queryClient, hashKey(key));
  Object.defineProperty(document, "visibilityState", { configurable: true, value: "hidden" });
  const card = renderHook(() => useQueriesOnScreen([key]), {
    wrapper: ({ children }: { children: ReactNode }) =>
      createElement(QueryClientProvider, { client: queryClient }, children),
  });
  const element = document.createElement("div");
  const unwatch = card.result.current[1](element);
  try {
    expect(card.result.current[0]).toBe(false);
    expect(state()).toBe("off");
    Reflect.deleteProperty(document, "visibilityState");
    act(() => screen.show(element));
    expect(card.result.current[0]).toBe(true);
    expect(state()).toBe("on");
  } finally {
    Reflect.deleteProperty(document, "visibilityState");
    card.unmount();
    unwatch?.();
    screen.restore();
  }
});
