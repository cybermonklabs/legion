import { jest, spyOn } from "bun:test";

import type { ElementPaint } from "../lib/browser-timing-draws";
import * as rum from "../lib/rum";
import { TIMING_MARK } from "../lib/timing-contract";

type Paint = Pick<ElementPaint, "element" | "identifier" | "renderTime">;

export function elementPaint(element: Element, renderTime: number): Paint {
  return {
    get element() {
      return element.isConnected ? element : null;
    },
    identifier: element.getAttribute("elementtiming") ?? "",
    renderTime,
  };
}

export function spyOnTimingMarks() {
  const mark = jest.fn<typeof rum.rumMark>();
  const sent = spyOn(rum, "rumMark").mockImplementation((name, context) => {
    if (name !== TIMING_MARK.firstLoad) mark(name, context);
  });
  return Object.defineProperty(mark, "mockRestore", { value: () => sent.mockRestore() });
}

export function spyOnRum(user: "changed" | "navigation") {
  const tracking = spyOn(rum, "rumTracking").mockReturnValue(true);
  const mark = spyOnTimingMarks();
  const setUser = spyOn(rum, "setRumUser").mockReturnValue(user);
  const startView = spyOn(rum, "startRumView").mockImplementation(() => {});
  return {
    mark,
    startView,
    mockRestore() {
      startView.mockRestore();
      setUser.mockRestore();
      mark.mockRestore();
      tracking.mockRestore();
    },
  };
}

export function elementTimingObserver() {
  const hidden = Object.getOwnPropertyDescriptor(document, "hidden");
  const observer = Object.getOwnPropertyDescriptor(globalThis, "PerformanceObserver");

  type Notify = (list: { getEntries: () => readonly Partial<Paint>[] }) => void;
  const observers = new Set<Notify>();
  class ElementObserver {
    static readonly supportedEntryTypes = ["element"];
    readonly #notify: Notify;
    constructor(callback: Notify) {
      this.#notify = callback;
    }
    observe() {
      observers.add(this.#notify);
    }
    disconnect() {
      observers.delete(this.#notify);
    }
    takeRecords() {
      return [];
    }
  }

  function install() {
    Object.defineProperty(document, "hidden", { configurable: true, value: false });
    Object.defineProperty(globalThis, "PerformanceObserver", {
      configurable: true,
      value: ElementObserver,
    });
  }

  return {
    install,
    observe(path: string, observeBrowserTimings: () => void) {
      install();
      history.replaceState(null, "", path);
      const listeners = spyOn(window, "addEventListener").mockImplementation(() => {});
      try {
        observeBrowserTimings();
      } finally {
        listeners.mockRestore();
      }
    },
    emit(entries: readonly Partial<Paint>[]) {
      for (const notify of [...observers]) notify({ getEntries: () => entries });
    },
    restore() {
      if (hidden === undefined) Reflect.deleteProperty(document, "hidden");
      else Object.defineProperty(document, "hidden", hidden);
      if (observer === undefined) Reflect.deleteProperty(globalThis, "PerformanceObserver");
      else Object.defineProperty(globalThis, "PerformanceObserver", observer);
    },
  };
}
