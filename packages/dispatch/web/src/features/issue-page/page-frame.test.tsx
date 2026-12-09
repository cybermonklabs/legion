import { expect, spyOn, test } from "bun:test";
import { act, renderHook } from "@testing-library/react";
import { type ReactNode, useContext, useSyncExternalStore } from "react";
import { CONTENTS_PANE_QUERY } from "./contents-frame";
import { HEADER_SCROLLS_QUERY } from "./identity-block";
import {
  BodyFrame,
  BodyFrameSizeContext,
  BodyFrameSizeProvider,
  PageFrame,
  useFrameQuery,
} from "./page-frame";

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

/** A `ResizeObserver` the row drives: `resize` tells each live observer of `target` that its
 *  box is `width` wide, as a browser reports a box it laid out. */
function observeBoxes() {
  const original = globalThis.ResizeObserver;
  const live = new Set<Observer>();
  class Observer {
    readonly targets: Element[] = [];
    readonly callback: ResizeObserverCallback;
    constructor(callback: ResizeObserverCallback) {
      this.callback = callback;
      live.add(this);
    }
    observe(target: Element): void {
      this.targets.push(target);
    }
    unobserve(): void {}
    disconnect(): void {
      live.delete(this);
    }
  }
  globalThis.ResizeObserver = Observer as unknown as typeof ResizeObserver;
  return {
    live: () => live.size,
    resize(target: Element | null, width: number) {
      const watching = [...live].filter(
        (observer) => target !== null && observer.targets.includes(target)
      );
      expect(watching.length, "no observer watches that box").toBeGreaterThan(0);
      act(() => {
        for (const observer of watching) {
          observer.callback(
            [{ contentRect: { width }, target } as unknown as ResizeObserverEntry],
            observer as unknown as ResizeObserver
          );
        }
      });
    },
    restore() {
      globalThis.ResizeObserver = original;
    },
  };
}

test("the body frame measures B beside the sidebar, and P, B and its rail resize apart", () => {
  const boxes = observeBoxes();
  // The laid-out boxes before the first paint: a 1440 px page frame, and the body frame the
  // sidebar's column leaves beside it, which is not P less a fixed 22rem.
  const laidOut = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    const width = this.hasAttribute("data-page-frame")
      ? 1440
      : this.hasAttribute("data-body-frame")
        ? 1000
        : 0;
    return { bottom: 0, height: 0, left: 0, right: width, top: 0, width, x: 0, y: 0 } as DOMRect;
  });
  const originalFontSize = document.documentElement.style.fontSize;
  document.documentElement.style.fontSize = "16px";
  try {
    const firstRender: { body?: number; page?: number }[] = [];
    const view = renderHook(
      () => {
        const sizes = useContext(BodyFrameSizeContext);
        if (firstRender.length === 0) {
          firstRender.push({ body: sizes?.body.read().width, page: sizes?.page.read().width });
        }
        const rail = useSyncExternalStore(
          sizes?.rail.subscribe ?? (() => () => {}),
          () => sizes?.rail.read().width
        );
        return {
          // The nearest frame inside the body frame is B; P is read from its own source.
          body: useFrameQuery(CONTENTS_PANE_QUERY),
          page: useFrameQuery(CONTENTS_PANE_QUERY, sizes?.page),
          rail,
          sizes,
        };
      },
      {
        wrapper: ({ children }: { children: ReactNode }) => (
          <PageFrame readInitialWidth={() => 1440}>
            <BodyFrameSizeProvider sidebarRem={22}>
              <BodyFrame>{children}</BodyFrame>
            </BodyFrameSizeProvider>
          </PageFrame>
        ),
      }
    );
    // The first render reads B as P less the sidebar's declared 22rem, and P as the shell gave it.
    expect(firstRender[0]).toEqual({ body: 1440 - 22 * 16, page: 1440 });
    // Before the first paint both are the laid-out boxes: B below 64rem, P above it.
    const sizes = view.result.current.sizes;
    expect(view.result.current).toMatchObject({ body: false, page: true, rail: 0 });
    const frame = document.querySelector("[data-page-frame]");
    const body = document.querySelector("[data-body-frame]");
    const row = document.querySelector<HTMLElement>("[data-body-frame] > div");
    // B alone crosses 64rem: P's answer stays.
    boxes.resize(body, 1088);
    expect(view.result.current).toMatchObject({ body: true, page: true });
    // P alone narrows across it: B's answer stays.
    boxes.resize(frame, 1000);
    expect(view.result.current).toMatchObject({ body: true, page: false });
    // The rail's room alone changes: B's box is as it was, its row's content box is narrower.
    const measured = sizes?.body.read();
    if (row === null) throw new Error("the body frame draws no row");
    row.style.paddingLeft = "56px";
    boxes.resize(row, 1088 - 56);
    expect(view.result.current.rail).toBe(56);
    expect(sizes?.body.read()).toBe(measured);
    expect(view.result.current.sizes).toBe(sizes);
    view.unmount();
    expect(boxes.live()).toBe(0);
  } finally {
    document.documentElement.style.fontSize = originalFontSize;
    laidOut.mockRestore();
    boxes.restore();
  }
});
