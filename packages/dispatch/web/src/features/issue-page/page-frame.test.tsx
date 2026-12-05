import { expect, test } from "bun:test";
import { act, renderHook } from "@testing-library/react";
import type { ReactNode } from "react";
import { CONTENTS_PANE_QUERY } from "./contents-frame";
import { HEADER_SCROLLS_QUERY } from "./identity-block";
import { PageFrame, useFrameQuery } from "./page-frame";

test.each([
  [1440, true, false],
  [900, false, false],
  [760, false, true],
])("frame queries use the shell's %i px estimate on the first render", (width, paned, narrow) => {
  const originalFontSize = document.documentElement.style.fontSize;
  document.documentElement.style.fontSize = "16px";
  try {
    const renders: { paned: boolean; narrow: boolean }[] = [];
    const view = renderHook(
      () => {
        renders.push({
          narrow: useFrameQuery(HEADER_SCROLLS_QUERY),
          paned: useFrameQuery(CONTENTS_PANE_QUERY),
        });
      },
      {
        wrapper: ({ children }: { children: ReactNode }) => (
          <PageFrame readInitialWidth={() => width}>{children}</PageFrame>
        ),
      }
    );
    expect(renders[0]).toEqual({ narrow, paned });
    view.unmount();
  } finally {
    document.documentElement.style.fontSize = originalFontSize;
  }
});

test("frame queries track container resizing without a window resize", () => {
  const original = globalThis.ResizeObserver;
  let resize: ((width: number) => void) | undefined;
  let observed: Element | undefined;
  let disconnected = false;
  globalThis.ResizeObserver = class {
    constructor(callback: ResizeObserverCallback) {
      resize = (width) =>
        callback(
          [{ contentRect: { width } } as ResizeObserverEntry],
          this as unknown as ResizeObserver
        );
    }
    observe(target: Element) {
      observed = target;
    }
    disconnect() {
      disconnected = true;
    }
  } as typeof ResizeObserver;
  const originalFontSize = document.documentElement.style.fontSize;
  document.documentElement.style.fontSize = "20px";
  try {
    const view = renderHook(
      () => ({
        narrow: useFrameQuery(HEADER_SCROLLS_QUERY),
        paned: useFrameQuery("(min-width: 64rem)"),
        zoomed: useFrameQuery("not all and (min-width: 64rem)"),
      }),
      {
        wrapper: ({ children }: { children: ReactNode }) => (
          <PageFrame readInitialWidth={() => 1440}>{children}</PageFrame>
        ),
      }
    );
    expect(observed).toBeDefined();
    expect(observed).toBe(document.querySelector("[data-page-frame]") ?? undefined);
    act(() => resize?.(760));
    expect(view.result.current).toEqual({ narrow: true, paned: false, zoomed: true });
    act(() => resize?.(761));
    expect(view.result.current.narrow).toBe(false);
    act(() => resize?.(1279));
    expect(view.result.current.paned).toBe(false);
    act(() => resize?.(1280));
    expect(view.result.current).toEqual({ narrow: false, paned: true, zoomed: false });
    view.unmount();
    expect(disconnected).toBe(true);
  } finally {
    document.documentElement.style.fontSize = originalFontSize;
    globalThis.ResizeObserver = original;
  }
});
