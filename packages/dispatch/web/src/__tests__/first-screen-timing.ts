import { jest, spyOn } from "bun:test";

import type { ElementPaint } from "../lib/browser-timing-draws";
import * as rum from "../lib/rum";
import { realClock } from "./fake-clock";

/** What the code under test reads of an Element Timing entry. */
type Paint = Pick<ElementPaint, "element" | "identifier" | "renderTime">;

/** The Element Timing entry of `element`'s paint at `renderTime`. Like Chromium's, it gives its
 *  element only while that element is connected. */
export function elementPaint(element: Element, renderTime: number): Paint {
  return {
    get element() {
      return element.isConnected ? element : null;
    },
    identifier: element.getAttribute("elementtiming") ?? "",
    renderTime,
  };
}

/** `emitPaint` delivers the paint of `element` at `renderTime`, so a caller that gives no
 *  `element` delivers its entries with `emit`. */
export function mockFirstScreen(
  main: HTMLElement,
  element?: Element,
  renderTime?: number,
  checkCallback?: (callback: FrameRequestCallback | undefined) => void
) {
  const tracking = spyOn(rum, "rumTracking").mockReturnValue(true);
  const mark = spyOn(rum, "rumMark").mockImplementation(() => {});
  const reset = spyOn(rum, "setRumUser").mockReturnValue("changed");
  const startView = spyOn(rum, "startRumView").mockImplementation(() => {});
  const originalURL = location.href;
  const hidden = Object.getOwnPropertyDescriptor(document, "hidden");
  const observer = Object.getOwnPropertyDescriptor(globalThis, "PerformanceObserver");
  document.body.append(main);

  type Notify = (list: { getEntries: () => readonly Partial<Paint>[] }) => void;
  let notify: Notify | undefined;
  class ElementObserver {
    static readonly supportedEntryTypes = ["element"];
    constructor(callback: Notify) {
      notify = callback;
    }
    observe() {}
    takeRecords() {
      return [];
    }
  }

  jest.useFakeTimers();
  const now = spyOn(performance, "now").mockReturnValue(0);
  let pendingFrame: FrameRequestCallback | undefined;
  const requestFrame = spyOn(globalThis, "requestAnimationFrame").mockImplementation((callback) => {
    pendingFrame = callback;
    return 1;
  });
  const cancelFrame = spyOn(globalThis, "cancelAnimationFrame").mockImplementation(() => {
    pendingFrame = undefined;
  });

  return {
    mark,
    now,
    get pendingFrame() {
      return pendingFrame;
    },
    runFrame(at: number) {
      now.mockReturnValue(at);
      const callback = pendingFrame;
      pendingFrame = undefined;
      checkCallback?.(callback);
      callback?.(at);
    },
    emitPaint() {
      notify?.({ getEntries: () => [{ element, renderTime }] });
    },
    emit(entries: readonly Paint[]) {
      notify?.({ getEntries: () => entries });
    },
    observe(path: string, observeBrowserTimings: () => void) {
      Object.defineProperty(document, "hidden", { configurable: true, value: false });
      Object.defineProperty(globalThis, "PerformanceObserver", {
        configurable: true,
        value: ElementObserver,
      });
      history.replaceState(null, "", path);
      // The observer is under test, not the page-lifetime navigation listeners.
      const listeners = spyOn(window, "addEventListener").mockImplementation(() => {});
      try {
        observeBrowserTimings();
      } finally {
        listeners.mockRestore();
      }
    },
    restore() {
      main.remove();
      history.replaceState(null, "", originalURL);
      if (hidden === undefined) Reflect.deleteProperty(document, "hidden");
      else Object.defineProperty(document, "hidden", hidden);
      if (observer === undefined) Reflect.deleteProperty(globalThis, "PerformanceObserver");
      else Object.defineProperty(globalThis, "PerformanceObserver", observer);
      requestFrame.mockRestore();
      cancelFrame.mockRestore();
      now.mockRestore();
      realClock();
      startView.mockRestore();
      reset.mockRestore();
      mark.mockRestore();
      tracking.mockRestore();
    },
  };
}
