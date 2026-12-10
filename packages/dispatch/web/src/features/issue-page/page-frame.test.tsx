import { expect, spyOn, test } from "bun:test";
import { act, renderHook } from "@testing-library/react";
import { type ReactNode, useContext, useSyncExternalStore } from "react";
import { HEADER_SCROLLS_QUERY } from "./identity-block";
import {
  BodyFrame,
  BodyFrameSizeContext,
  BodyFrameSizeProvider,
  createFrameSizeSource,
  PageFrame,
  useContentsPaneFit,
  useFrameQuery,
} from "./page-frame";

/** A frame query at the width of the Contents pane's 64rem gate. */
const FROM_64REM = "(min-width: 64rem)";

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
          paned: useFrameQuery(FROM_64REM),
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
        paned: useFrameQuery(FROM_64REM),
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
    expect(view.result.current).toEqual({ narrow: true, paned: false });
    act(() => resize?.(761));
    expect(view.result.current.narrow).toBe(false);
    act(() => resize?.(1279));
    expect(view.result.current.paned).toBe(false);
    act(() => resize?.(1280));
    expect(view.result.current).toEqual({ narrow: false, paned: true });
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

/** P's answer to `FROM_64REM`, drawn by a reader whose nearest frame is P: inside the page frame
 *  and beside the body frame, not in it. */
function PageAnswer(): ReactNode {
  return <output data-page-answer="">{String(useFrameQuery(FROM_64REM))}</output>;
}

/** What `PageAnswer` drew. */
function pageAnswer(): boolean {
  return document.querySelector("[data-page-answer]")?.textContent === "true";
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
          // The nearest frame inside the body frame is B; `PageAnswer` reads P beside it.
          body: useFrameQuery(FROM_64REM),
          fit: useContentsPaneFit(),
          rail,
          sizes,
        };
      },
      {
        wrapper: ({ children }: { children: ReactNode }) => (
          <PageFrame readInitialWidth={() => 1440}>
            <PageAnswer />
            <BodyFrameSizeProvider sidebarRem={22}>
              <BodyFrame>{children}</BodyFrame>
            </BodyFrameSizeProvider>
          </PageFrame>
        ),
      }
    );
    // The first render reads B as P less the sidebar's declared 22rem, and P as the shell gave it.
    expect(firstRender[0]).toEqual({ body: 1440 - 22 * 16, page: 1440 });
    // Before the first paint both are the laid-out boxes: B below 64rem, P above it. The Contents
    // pane's fit reads B, so the pane gives way and the body frame's row does not turn.
    const sizes = view.result.current.sizes;
    expect({ ...view.result.current, page: pageAnswer() }).toMatchObject({
      body: false,
      fit: { stands: false, width: 280 },
      page: true,
      rail: 0,
    });
    const frame = document.querySelector("[data-page-frame]");
    const body = document.querySelector("[data-body-frame]");
    const row = document.querySelector<HTMLElement>("[data-body-frame] > div");
    expect(row?.classList.contains("flex-col"), "the row turned with no pane beside it").toBe(true);
    // B alone crosses 64rem: P's answer stays, and the pane stands with the row turned for it.
    boxes.resize(body, 1088);
    expect({ ...view.result.current, page: pageAnswer() }).toMatchObject({
      body: true,
      fit: { stands: true, width: 280 },
      page: true,
    });
    expect(row?.classList.contains("flex-row"), "the row did not turn for the pane").toBe(true);
    // P alone narrows across it: B's answer stays.
    boxes.resize(frame, 1000);
    expect({ ...view.result.current, page: pageAnswer() }).toMatchObject({
      body: true,
      page: false,
    });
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

test("the Contents pane's fit reads B, the rail and P's inset, and redraws only where it changes", () => {
  const page = createFrameSizeSource({ rem: 16, width: 1440 });
  const body = createFrameSizeSource({ rem: 16, width: 1088 });
  const rail = createFrameSizeSource({ rem: 16, width: 56 });
  const sizes = { body, page, rail };
  let renders = 0;
  const view = renderHook(
    () => {
      renders += 1;
      return useContentsPaneFit();
    },
    {
      wrapper: ({ children }: { children: ReactNode }) => (
        <BodyFrameSizeContext.Provider value={sizes}>{children}</BodyFrameSizeContext.Provider>
      ),
    }
  );
  // A quarter of 1088 px is 272 px, held to 280; the column keeps 1088 - 56 - 2 * 24 - 280 px.
  const first = view.result.current;
  expect(first).toEqual({ stands: true, width: 280 });
  // P and the rail move and the fit does not: the same fit, with no redraw.
  const drawn = renders;
  act(() => page.update({ rem: 16, width: 1500 }));
  act(() => rail.update({ rem: 16, width: 0 }));
  expect(renders, "a change that moved no fit redrew its reader").toBe(drawn);
  expect(view.result.current).toBe(first);
  // B grows: a quarter of 1600 px.
  act(() => body.update({ rem: 16, width: 1600 }));
  expect(view.result.current).toEqual({ stands: true, width: 400 });
  // Below a B of 64rem the pane gives way, whatever room the column keeps.
  act(() => body.update({ rem: 16, width: 1023 }));
  expect(view.result.current).toEqual({ stands: false, width: 280 });
  // Only the measured rail changes while B stays at 1024: 96 px leaves exactly 600; 97 leaves 599.
  act(() => {
    body.update({ rem: 16, width: 1024 });
    rail.update({ rem: 16, width: 96 });
  });
  expect(view.result.current).toEqual({ stands: true, width: 280 });
  act(() => rail.update({ rem: 16, width: 97 }));
  expect(view.result.current).toEqual({ stands: false, width: 280 });
  // P's inherited inset follows rem as CSS does. At a 10 px root it is 15 px per side:
  // 945 - 35 - 2 * 15 - 280 = 600, which a fixed 24 px deduction would incorrectly refuse.
  act(() => {
    page.update({ rem: 10, width: 1200 });
    body.update({ rem: 10, width: 945 });
    rail.update({ rem: 10, width: 35 });
  });
  expect(view.result.current).toEqual({ stands: true, width: 280 });
  act(() => body.update({ rem: 10, width: 944 }));
  expect(view.result.current).toEqual({ stands: false, width: 280 });
  view.unmount();
  // Outside a body frame's sources there is nothing to fit.
  const outside = renderHook(() => useContentsPaneFit());
  expect(outside.result.current).toBeUndefined();
  outside.unmount();
});
