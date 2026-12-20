import { jest, spyOn } from "bun:test";

import type { ElementPaint } from "../lib/browser-timing-draws";
import * as rum from "../lib/rum";
import { TIMING_MARK } from "../lib/timing-contract";
import { realClock } from "./fake-clock";

/** What the code under test reads of an Element Timing entry. */
type Paint = Pick<ElementPaint, "element" | "identifier" | "renderTime" | "paintTime">;

/** The Element Timing entry of `element`'s paint presented at `renderTime`, from a frame whose
 *  paint phase started at `paintTime` where given. Like Chromium's, it gives its element only
 *  while that element is connected. */
export function elementPaint(element: Element, renderTime: number, paintTime?: number): Paint {
  return {
    get element() {
      return element.isConnected ? element : null;
    },
    identifier: element.getAttribute("elementtiming") ?? "",
    renderTime,
    ...(paintTime === undefined ? {} : { paintTime }),
  };
}

/** `rumMark` caught rather than sent, as each mark other than a first load's record
 *  (`dispatch.first-load`), which `lib/first-load.test.ts` holds: a visit of an issue starts one,
 *  and it ends at 15 s, inside the bounds these cases wait out. Its `mockRestore` puts the real
 *  `rumMark` back. */
export function spyOnTimingMarks() {
  const mark = jest.fn<typeof rum.rumMark>();
  const sent = spyOn(rum, "rumMark").mockImplementation((name, context) => {
    if (name !== TIMING_MARK.firstLoad) mark(name, context);
  });
  // A mock's own `mockRestore` is read-only to assignment, not to a definition.
  return Object.defineProperty(mark, "mockRestore", { value: () => sent.mockRestore() });
}

/** RUM tracking on, with its marks and view starts caught rather than sent. `setRumUser` answers
 *  `user`, as `lib/rum.ts` answers the page load's first identity ("navigation") and a later one
 *  ("changed"). */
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

/** Runs `observeBrowserTimings` as `main.tsx` does before the first render, leaving live the
 *  window listeners it adds for the page's life, the press's among them, and answers what removes
 *  them. */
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

/** A stand-in for Chromium's Element Timing observer on a shown page. It keeps the page's own
 *  `document.hidden` and `PerformanceObserver` when it is made; `install` shows the page and puts
 *  the stand-in in place, `observe` installs it and runs the code under test's observer at a
 *  path, `emit` delivers entries to each observer the code under test made, `queue` holds entries
 *  the browser has made but not delivered, which only each observer's `takeRecords` hands over,
 *  and `restore` puts back what it kept. */
export function elementTimingObserver() {
  const hidden = Object.getOwnPropertyDescriptor(document, "hidden");
  const observer = Object.getOwnPropertyDescriptor(globalThis, "PerformanceObserver");

  type Notify = (list: { getEntries: () => readonly Partial<Paint>[] }) => void;
  // Each observer the page makes gets every entry, as Chromium delivers them: the first-screen
  // watcher and a first load's record (`lib/first-load.ts`) each observe Element Timing. Each also
  // holds its own entries made but not delivered, as each Chromium observer has its own buffer.
  const observers = new Set<ElementObserver>();
  class ElementObserver {
    static readonly supportedEntryTypes = ["element"];
    readonly #notify: Notify;
    #held: Partial<Paint>[] = [];
    constructor(callback: Notify) {
      this.#notify = callback;
    }
    observe() {
      observers.add(this);
    }
    disconnect() {
      observers.delete(this);
    }
    deliver(entries: readonly Partial<Paint>[]) {
      this.#notify({ getEntries: () => entries });
    }
    hold(entries: readonly Partial<Paint>[]) {
      this.#held.push(...entries);
    }
    takeRecords() {
      const records = this.#held;
      this.#held = [];
      return records;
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
    /** Installs the stand-in, moves the page to `path` and runs `observeBrowserTimings` there.
     *  The caller puts its own address back. */
    observe(path: string, observeBrowserTimings: () => void) {
      install();
      history.replaceState(null, "", path);
      // The observer is under test, not the page-lifetime navigation listeners.
      const listeners = spyOn(window, "addEventListener").mockImplementation(() => {});
      try {
        observeBrowserTimings();
      } finally {
        listeners.mockRestore();
      }
    },
    emit(entries: readonly Partial<Paint>[]) {
      for (const each of [...observers]) each.deliver(entries);
    },
    queue(entries: readonly Partial<Paint>[]) {
      for (const each of observers) each.hold(entries);
    },
    restore() {
      if (hidden === undefined) Reflect.deleteProperty(document, "hidden");
      else Object.defineProperty(document, "hidden", hidden);
      if (observer === undefined) Reflect.deleteProperty(globalThis, "PerformanceObserver");
      else Object.defineProperty(globalThis, "PerformanceObserver", observer);
    },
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
    queue(entries: readonly Paint[]) {
      elementTiming.queue(entries);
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
