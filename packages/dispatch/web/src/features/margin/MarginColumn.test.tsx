import { expect, test } from "bun:test";
import { act, render, renderHook } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter, type NavigateFunction, useNavigate } from "react-router-dom";

import { type MarginDrawer, MarginSlotProvider } from "../issue-page/margin-slot";
import { buildIssuePath } from "../refs/page-routes";
import type { MarginProps } from "./Margin";
import { MarginColumnFallback, useMarginNeeded } from "./MarginColumn";
import { DESKTOP_WIDTH, PHONE_WIDTH, stubViewport } from "./margin-fixture";
import { MARGIN_COLUMN_CLASS, useMarginLayout } from "./useMarginLayout";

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
      <MemoryRouter initialEntries={[path]}>
        <MarginSlotProvider drawer={drawer}>
          <MarginColumnFallback {...props} />
        </MarginSlotProvider>
      </MemoryRouter>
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

test("the fallback holds the desktop column's place at the width the margin draws it", () => {
  for (const [width, drawnWidth] of [
    [undefined, "384px"],
    [408, "408px"],
    [200, "280px"],
  ] as const) {
    const place = drawnFallback(DESKTOP_WIDTH, ISSUE_PATH, { width });
    expect(place, `a width of ${width}`).not.toBeNull();
    expect(place?.getAttribute("aria-hidden"), `a width of ${width}`).toBe("true");
    expect(place?.getAttribute("class"), `a width of ${width}`).toBe(
      `hidden ${MARGIN_COLUMN_CLASS}`
    );
    expect((place as HTMLElement | null)?.style.width, `a width of ${width}`).toBe(drawnWidth);
    expect(place?.childNodes.length, `a width of ${width}`).toBe(0);
  }
});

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
  steering.navigate = useNavigate();
  return null;
}

function marginNeeded(
  viewport: number,
  path: string,
  drawer?: MarginDrawer,
  moves: () => void = () => {}
): { first: boolean; after: boolean } {
  const restoreViewport = stubViewport(viewport);
  const wrapper = ({ children }: { children: ReactNode }) => (
    <MemoryRouter initialEntries={[path]}>
      <MarginSlotProvider drawer={drawer}>
        <Steering />
        {children}
      </MarginSlotProvider>
    </MemoryRouter>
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
