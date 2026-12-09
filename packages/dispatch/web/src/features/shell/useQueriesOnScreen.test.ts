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
