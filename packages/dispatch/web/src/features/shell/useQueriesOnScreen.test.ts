import { expect, test } from "bun:test";
import { hashKey, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, renderHook } from "@testing-library/react";
import { createElement, type ReactNode, useEffect } from "react";
import { installIntersectionObserver } from "../../__tests__/intersection-observer";
import { queryScreenState, useQueriesOnScreen } from "./useQueriesOnScreen";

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
    expect(state()).toBe("on");
    act(() => screen.hide(first.element));
    expect(first.hook.result.current[0]).toBe(false);
    expect(state()).toBe("on");
    act(() => screen.hide(second.element));
    expect(state()).toBe("off");
    act(() => screen.show(first.element));
    expect(state()).toBe("on");

    first.hook.unmount();
    expect(state()).toBe("off");
    second.hook.unmount();
    expect(state()).toBeUndefined();
  } finally {
    for (const card of cards) card.unwatch?.();
    screen.restore();
  }
});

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
    act(() => screen.hide(record));
    expect(state()).toBe("on");
    act(() => screen.hide(thread));
    expect(card.result.current[0]).toBe(false);
    expect(state()).toBe("off");
    act(() => screen.show(record));
    expect(state()).toBe("on");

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

test("a report moves with the query keys it names, and stays in place across a render that builds the same keys anew", () => {
  const queryClient = new QueryClient();
  const first = ["ask-thread", "ask-1"];
  const second = ["ask-thread", "ask-2"];
  const seen: (string | undefined)[] = [];
  function Reader(): null {
    useEffect(() => {
      seen.push(queryScreenState(queryClient, hashKey(first)));
    });
    return null;
  }
  function Card({ id }: { id: string }): null {
    useQueriesOnScreen([["ask-thread", id]]);
    return null;
  }
  const page = (id: string) =>
    createElement(
      QueryClientProvider,
      { client: queryClient },
      createElement(Reader),
      createElement(Card, { id })
    );
  const view = render(page("ask-1"));
  try {
    view.rerender(page("ask-1"));
    expect(seen).toEqual([undefined, "on"]);
    view.rerender(page("ask-2"));
    expect(seen).toEqual([undefined, "on", undefined]);
    expect(queryScreenState(queryClient, hashKey(second))).toBe("on");
  } finally {
    view.unmount();
  }
  expect(queryScreenState(queryClient, hashKey(second))).toBeUndefined();
});
