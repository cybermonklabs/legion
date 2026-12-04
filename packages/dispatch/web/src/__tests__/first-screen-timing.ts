import { jest, spyOn } from "bun:test";

import * as rum from "../lib/rum";
import { realClock } from "./fake-clock";

export function mockFirstScreen(
  main: HTMLElement,
  element: Element,
  renderTime: number,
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

  let emitPaint: (() => void) | undefined;
  class ElementObserver {
    static readonly supportedEntryTypes = ["element"];
    constructor(
      notify: (list: { getEntries: () => { element: Element; renderTime: number }[] }) => void
    ) {
      emitPaint = () => notify({ getEntries: () => [{ element, renderTime }] });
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
      emitPaint?.();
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
