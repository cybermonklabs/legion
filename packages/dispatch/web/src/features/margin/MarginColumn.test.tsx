import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, renderHook } from "@testing-library/react";
import { type ReactNode, useLayoutEffect } from "react";
import { MemoryRouter, type NavigateFunction, useNavigate } from "react-router-dom";

import { type MarginDrawer, MarginSlotProvider } from "../issue-page/margin-slot";
import { buildIssuePath } from "../refs/page-routes";
import type { MarginProps } from "./Margin";
import { MarginColumnFallback, useMarginNeeded } from "./MarginColumn";
import { DESKTOP_WIDTH, PHONE_WIDTH, stubViewport } from "./margin-fixture";
import { useMarginLayout } from "./useMarginLayout";

const ISSUE_PATH = buildIssuePath({ key: "CORE-1", kind: "issue" });

const closedDetails: MarginDrawer = {
  closedByReader: () => false,
  open: false,
  setOpen: () => {},
  setPage: () => {},
};

function drawnFallback(
  viewport: number,
  path: string,
  props: MarginProps = {},
  drawer?: MarginDrawer
): Element | null {
  const restoreViewport = stubViewport(viewport);
  const innerWidth = Object.getOwnPropertyDescriptor(window, "innerWidth");
  Object.defineProperty(window, "innerWidth", { configurable: true, value: viewport });
  try {
    const view = render(
      <QueryClientProvider client={new QueryClient()}>
        <MemoryRouter initialEntries={[path]}>
          <MarginSlotProvider drawer={drawer}>
            <MarginColumnFallback {...props} />
          </MarginSlotProvider>
        </MemoryRouter>
      </QueryClientProvider>
    );
    const drawn = view.container.firstElementChild?.cloneNode(true) ?? null;
    view.unmount();
    return drawn as Element | null;
  } finally {
    restoreViewport();
    if (innerWidth === undefined) {
      Reflect.deleteProperty(window, "innerWidth");
    } else {
      Object.defineProperty(window, "innerWidth", innerWidth);
    }
  }
}

test("the fallback draws nothing where the margin draws no desktop column", () => {
  for (const [where, drawn] of [
    ["collapsed to its rail", drawnFallback(DESKTOP_WIDTH, ISSUE_PATH, { collapsed: true })],
    ["below the compact layout", drawnFallback(PHONE_WIDTH, ISSUE_PATH)],
    ["as Details", drawnFallback(DESKTOP_WIDTH, ISSUE_PATH, {}, closedDetails)],
    ["on a route with no margin", drawnFallback(DESKTOP_WIDTH, "/")],
  ] as const) {
    expect(drawn, where).toBeNull();
  }
});

const steering: { navigate?: NavigateFunction } = {};

function Steering(): null {
  const navigate = useNavigate();
  useLayoutEffect(() => {
    steering.navigate = navigate;
  }, [navigate]);
  return null;
}

function marginNeeded(
  viewport: number,
  path: string,
  drawer?: MarginDrawer,
  moves: () => void = () => {}
): { first: boolean; after: boolean } {
  const restoreViewport = stubViewport(viewport);
  const client = new QueryClient();
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path]}>
        <MarginSlotProvider drawer={drawer}>
          <Steering />
          {children}
        </MarginSlotProvider>
      </MemoryRouter>
    </QueryClientProvider>
  );
  const hook = renderHook(() => useMarginNeeded(useMarginLayout({})), { wrapper });
  try {
    const first = hook.result.current;
    act(moves);
    return { after: hook.result.current, first };
  } finally {
    hook.unmount();
    restoreViewport();
  }
}

test("useMarginNeeded is false on a desktop route with no margin", () => {
  expect(marginNeeded(DESKTOP_WIDTH, "/").first).toBe(false);
});

test("it turns true on an issue route and stays true after the reader leaves for Settings", () => {
  const needed = marginNeeded(DESKTOP_WIDTH, ISSUE_PATH, undefined, () => {
    void steering.navigate?.("/settings");
  });
  expect(needed).toEqual({ after: true, first: true });
});

test("it is true on any route below the compact width", () => {
  expect(marginNeeded(PHONE_WIDTH, "/").first).toBe(true);
});

test("it is true where the new issue page hands a drawer", () => {
  expect(marginNeeded(DESKTOP_WIDTH, "/", closedDetails).first).toBe(true);
});
