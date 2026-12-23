import { jest, spyOn } from "bun:test";

import type { ElementPaint } from "../lib/browser-timing-draws";
import * as rum from "../lib/rum";
import { TIMING_MARK } from "../lib/timing-contract";
import { realClock } from "./fake-clock";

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

export function observeWithListeners(observeBrowserTimings: () => void): () => void {
  const listeners: Parameters<typeof window.addEventListener>[] = [];
  const addListener = window.addEventListener.bind(window);
  const listen = spyOn(window, "addEventListener").mockImplementation(
    (...args: Parameters<typeof window.addEventListener>) => {
      listeners.push(args);
      addListener(...args);
    }
  );
  const remove = () => {
    for (const args of listeners) window.removeEventListener(...args);
  };
  try {
    observeBrowserTimings();
  } catch (error) {
    remove();
    throw error;
  } finally {
    listen.mockRestore();
  }
  return remove;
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

export function mockFirstScreen(
  main: HTMLElement,
  element?: Element,
  renderTime?: number,
  checkCallback?: (callback: FrameRequestCallback | undefined) => void
) {
  const rumSpies = spyOnRum("changed");
  const { mark } = rumSpies;
  const originalURL = location.href;
  const elementTiming = elementTimingObserver();
  document.body.append(main);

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
      elementTiming.emit([{ element, renderTime }]);
    },
    emit(entries: readonly Paint[]) {
      elementTiming.emit(entries);
    },
    observe: elementTiming.observe,
    restore() {
      main.remove();
      history.replaceState(null, "", originalURL);
      elementTiming.restore();
      requestFrame.mockRestore();
      cancelFrame.mockRestore();
      now.mockRestore();
      realClock();
      rumSpies.mockRestore();
    },
  };
}
