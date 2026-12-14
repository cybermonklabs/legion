import { expect, jest, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { onFakeClock } from "../../__tests__/fake-clock";
import { createApiClient } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import { openInteractiveScope, READ_SCOPE_QUIET_MS } from "../../api/read-purpose";
import { type MarginDrawer, MarginSlotProvider } from "../issue-page/margin-slot";
import { buildIssuePath } from "../refs/page-routes";
import type { MarginProps } from "./Margin";
import { MarginColumn, MarginColumnFallback } from "./MarginColumn";
import { MarginProvider } from "./margin-context";
import { DESKTOP_WIDTH, PHONE_WIDTH, stubViewport } from "./margin-fixture";
import { MARGIN_COLUMN_CLASS } from "./useMarginLayout";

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
        <QueryClientProvider client={new DispatchQueryClient()}>
          <MarginSlotProvider drawer={drawer}>
            <MarginColumnFallback {...props} />
          </MarginSlotProvider>
        </QueryClientProvider>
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

// The margin's code can take longer than a scope's quiet wait to arrive. The margin's reads are
// the reads of the press that brought the page all the same: the fallback holds the scope open
// (`useReadScopeHold`). No other row of this file draws the margin itself, so this row is the
// first to wait for its code on a cold run. Warm reruns keep the resolved lazy margin and can
// draw and read within the press's scope.
test("the margin's first read, once its code lands after the quiet wait, is the press's", async () => {
  // Each read the page sends, as `<purpose> <path>`, with no answer: the row reads only what
  // each named itself.
  const sent: string[] = [];
  const client = new DispatchQueryClient({
    api: createApiClient((input, init) => {
      sent.push(`${new Headers(init?.headers).get("Dispatch-Web-Read")} ${String(input)}`);
      const { promise, reject } = Promise.withResolvers<Response>();
      const signal = init?.signal;
      signal?.addEventListener("abort", () => reject(signal.reason), { once: true });
      return promise;
    }),
    defaultOptions: { queries: { retry: false } },
  });
  const restoreViewport = stubViewport(DESKTOP_WIDTH);
  let view: RenderResult | undefined;
  try {
    await onFakeClock(async () => {
      // The press that brings the page opens a scope, as the page's watch of presses does.
      openInteractiveScope(client);
      view = render(
        <MemoryRouter initialEntries={[ISSUE_PATH]}>
          <QueryClientProvider client={client}>
            <MarginProvider>
              <MarginColumn />
            </MarginProvider>
          </QueryClientProvider>
        </MemoryRouter>
      );
      // When the margin is still undrawn, no other read may hold the scope open. A warm rerun
      // can already have drawn it and started its reads inside the press's scope.
      if (screen.queryByTestId("desktop-margin-shell") === null) {
        expect(client.isFetching()).toBe(0);
      }
      // On a cold run, the quiet wait runs out before the code lands.
      act(() => {
        jest.advanceTimersByTime(READ_SCOPE_QUIET_MS * 2);
      });
    });
    await waitFor(() => expect(sent.length).toBeGreaterThan(0));
    expect(sent[0]).toStartWith("interactive ");
  } finally {
    view?.unmount();
    client.clear();
    restoreViewport();
  }
});
