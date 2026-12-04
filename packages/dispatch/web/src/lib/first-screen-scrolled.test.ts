import { expect, jest, spyOn, test } from "bun:test";

import { realClock } from "../__tests__/fake-clock";
import type * as BrowserTimings from "./browser-timings";
import * as rum from "./rum";

// The issue page's Conversation tab scrolls its header, the issue's main content, above the
// viewport right after the first paint. Chromium reports the header's Element Timing entry after
// that scroll. The entry's renderTime is the exact paint of the main content, which happened while
// the header was on screen. The first-screen mark carries that renderTime, as it does on the
// Inbox and the spec tab, whether or not the frame bound was already saved.
test.each(["after the frame bound", "before the frame bound"] as const)(
  "a first screen whose main content scrolls away %s keeps its Element Timing paint",
  async (when) => {
    // A static import would share the first-visit flag and the page-lifetime observer across cases.
    const timings: typeof BrowserTimings = await import(`./browser-timings.ts?scrolled-${when}`);
    const tracking = spyOn(rum, "rumTracking").mockReturnValue(true);
    const mark = spyOn(rum, "rumMark").mockImplementation(() => {});
    const reset = spyOn(rum, "setRumUser").mockReturnValue("changed");
    const startView = spyOn(rum, "startRumView").mockImplementation(() => {});
    const originalURL = location.href;
    const hidden = Object.getOwnPropertyDescriptor(document, "hidden");
    const observer = Object.getOwnPropertyDescriptor(globalThis, "PerformanceObserver");
    const main = document.createElement("main");
    main.id = "main-content";
    const header = document.createElement("h1");
    header.setAttribute("elementtiming", "issue-page-content");
    let scrolled = false;
    // Measured in Chromium at the pull request's head: the header's top is -292 after the scroll.
    header.getBoundingClientRect = () =>
      scrolled ? new DOMRect(0, -292, 400, 30) : new DOMRect(0, 37, 400, 30);
    main.append(header);
    document.body.append(main);

    let emitPaint: (() => void) | undefined;
    class ElementObserver {
      static readonly supportedEntryTypes = ["element"];
      constructor(
        notify: (list: { getEntries: () => { element: Element; renderTime: number }[] }) => void
      ) {
        emitPaint = () => notify({ getEntries: () => [{ element: header, renderTime: 20 }] });
      }
      observe() {}
      takeRecords() {
        return [];
      }
    }

    jest.useFakeTimers();
    const now = spyOn(performance, "now").mockReturnValue(0);
    let pendingFrame: FrameRequestCallback | undefined;
    const requestFrame = spyOn(globalThis, "requestAnimationFrame").mockImplementation(
      (callback) => {
        pendingFrame = callback;
        return 1;
      }
    );
    const cancelFrame = spyOn(globalThis, "cancelAnimationFrame").mockImplementation(() => {
      pendingFrame = undefined;
    });
    const runFrame = (at: number) => {
      now.mockReturnValue(at);
      const callback = pendingFrame;
      pendingFrame = undefined;
      callback?.(at);
    };
    try {
      Object.defineProperty(document, "hidden", { configurable: true, value: false });
      Object.defineProperty(globalThis, "PerformanceObserver", {
        configurable: true,
        value: ElementObserver,
      });
      history.replaceState(null, "", "/issues/EXAMPLE-1/conversation");
      // The observer is under test, not the page-lifetime navigation listeners.
      const listeners = spyOn(window, "addEventListener").mockImplementation(() => {});
      try {
        timings.observeBrowserTimings();
      } finally {
        listeners.mockRestore();
      }
      timings.startBrowserVisit(
        "/issues/EXAMPLE-1/conversation",
        "/issues/:key/*",
        "issue",
        "EXAMPLE-1",
        null
      );
      runFrame(16);
      if (when === "after the frame bound") runFrame(32);
      scrolled = true;
      main.append(document.createElement("div"));
      await Promise.resolve();
      runFrame(48);
      jest.advanceTimersByTime(65);
      now.mockReturnValue(97);
      emitPaint?.();
      now.mockReturnValue(2_000);
      jest.advanceTimersByTime(2_000);

      expect(mark).toHaveBeenCalledTimes(1);
      expect(mark).toHaveBeenCalledWith("dispatch.first-screen", {
        duration_ms: 20,
        issue_key: "EXAMPLE-1",
        render_source: "element",
      });
    } finally {
      timings.identifyBrowserUser(undefined);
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
    }
  }
);
