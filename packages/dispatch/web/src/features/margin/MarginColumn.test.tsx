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

/** Details as the shell hands it to the margin on each load of the new issue page: closed. */
const closedDetails: MarginDrawer = {
  closedByReader: () => false,
  open: false,
  setOpen: () => {},
  setPage: () => {},
};

/** What `MarginColumnFallback` draws on `path` in a window `viewport` px wide, with the shell's
 *  `props` and, where one is given, the new issue page's `drawer`: a copy of its element, or
 *  null where it draws none. */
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

// The margin's code arrives after the shell's first paint (`MarginColumn.tsx`). Where the margin
// will draw its desktop column, the frames before it hold the column's place at the width the
// margin will draw it, so the page beside it has its final width from the first: the default, or
// the reader's own clamped as the margin clamps it. The place is empty and read by no one.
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

// Everywhere else the margin takes no width from the page, so neither does the fallback: a
// collapsed margin is a fixed rail over the gutter the shell keeps for it, the new issue page's
// Details opens over the page, below the compact layout the margin is a sheet at the foot of the
// screen, and a route with no margin has none.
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

/** What `useMarginNeeded`, over the shell's own layout, answers on `path` in a window `viewport`
 *  px wide, under the new issue page's `drawer` where one is given: once at first, and again after
 *  `moves` sends the reader on through `steering.navigate`. */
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

// The shell mounts the margin, and so fetches its code, only once the margin draws: a desktop
// route with no margin draws none (`Margin.tsx`), so it fetches none of it
// (`MarginColumn.load.test.tsx` watches that load).
test("useMarginNeeded is false on a desktop route with no margin", () => {
  expect(marginNeeded(DESKTOP_WIDTH, "/").first).toBe(false);
});

// Once mounted, the margin stays mounted, as it was before it loaded lazily: what its composer
// holds is there when the reader comes back.
test("it turns true on an issue route and stays true after the reader leaves for Settings", () => {
  const needed = marginNeeded(DESKTOP_WIDTH, ISSUE_PATH, undefined, () => {
    void steering.navigate?.("/settings");
  });
  expect(needed).toEqual({ after: true, first: true });
});

// Below the compact width the margin is a sheet at the foot of the screen on every route.
test("it is true on any route below the compact width", () => {
  expect(marginNeeded(PHONE_WIDTH, "/").first).toBe(true);
});

// On the new issue page the margin is Details, which that page's frame hands the shell.
test("it is true where the new issue page hands a drawer", () => {
  expect(marginNeeded(DESKTOP_WIDTH, "/", closedDetails).first).toBe(true);
});
