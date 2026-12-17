import { afterEach, beforeEach, expect, jest, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { createElement } from "react";
import { MemoryRouter } from "react-router-dom";

import { realClock } from "../__tests__/fake-clock";
import { answerRequests } from "../__tests__/network";
import { api } from "../api/client";
import { ProjectPage } from "../features/project/ProjectPage";
import { KeymapProvider } from "../features/shell/KeymapProvider";
import { startBrowserVisit } from "./browser-timings";
import * as firstLoad from "./first-load";
import { firstLoadTrigger, observeFirstLoadPresses, startFirstLoad } from "./first-load";
import { beginRead, endRead, noteLiveFrame } from "./read-observation";
import * as rum from "./rum";
import {
  FIRST_LOAD_BYTES_BOUND,
  FIRST_SCREEN_BOUND_MS,
  type FirstLoadRecord,
} from "./timing-contract";

type Paint = {
  element?: Element | null;
  identifier?: string;
  renderTime?: number;
  loadTime?: number;
  startTime?: number;
};

/** A stand-in for Chromium's `element` and `largest-contentful-paint` observers: `emit` delivers
 *  entries of one type to every observer of that type the code under test made. */
function paintObservers() {
  const kept = Object.getOwnPropertyDescriptor(globalThis, "PerformanceObserver");
  const observers = new Map<string, Set<(list: { getEntries: () => Paint[] }) => void>>();
  class StandIn {
    static readonly supportedEntryTypes = ["element", "largest-contentful-paint"];
    readonly #types = new Set<string>();
    constructor(private readonly callback: (list: { getEntries: () => Paint[] }) => void) {}
    observe({ type }: { type: string }) {
      this.#types.add(type);
      const of = observers.get(type) ?? new Set();
      of.add(this.callback);
      observers.set(type, of);
    }
    disconnect() {
      for (const type of this.#types) observers.get(type)?.delete(this.callback);
    }
    takeRecords() {
      return [];
    }
  }
  Object.defineProperty(globalThis, "PerformanceObserver", { configurable: true, value: StandIn });
  return {
    emit(type: "element" | "largest-contentful-paint", entries: Paint[]) {
      for (const callback of observers.get(type) ?? []) callback({ getEntries: () => entries });
    },
    restore() {
      if (kept === undefined) Reflect.deleteProperty(globalThis, "PerformanceObserver");
      else Object.defineProperty(globalThis, "PerformanceObserver", kept);
    },
  };
}

/** `performance.now()` held at `at`, which `advanceTo` moves in steps of 50 ms, running each timer
 *  due on the way. */
function heldClock(at: number) {
  jest.useFakeTimers();
  let now = at;
  const spy = spyOn(performance, "now").mockImplementation(() => now);
  return {
    advanceTo(to: number) {
      while (now < to) {
        const step = Math.min(50, to - now);
        now += step;
        jest.advanceTimersByTime(step);
      }
    },
    restore() {
      spy.mockRestore();
      realClock();
    },
  };
}

let paints: ReturnType<typeof paintObservers>;
let marks: FirstLoadRecord[];
let markSpy: ReturnType<typeof spyOn>;

beforeEach(() => {
  paints = paintObservers();
  marks = [];
  markSpy = spyOn(performance, "mark").mockImplementation(((
    name: string,
    options?: PerformanceMarkOptions
  ) => {
    if (name === "dispatch.first-load") marks.push(options?.detail as FirstLoadRecord);
  }) as typeof performance.mark);
});

afterEach(() => {
  markSpy.mockRestore();
  paints.restore();
  document.body.replaceChildren();
});

/** An issue page's header and its active tab's panel, each holding one marked element. */
function issuePage() {
  const header = document.createElement("h1");
  header.setAttribute("elementtiming", "issue-page-content");
  header.textContent = "Review the spec";
  const panel = document.createElement("div");
  panel.setAttribute("role", "tabpanel");
  const row = document.createElement("p");
  row.setAttribute("elementtiming", "issue-panel-content");
  row.textContent = "First row";
  panel.append(row);
  document.body.append(header, panel);
  return { header, row };
}

const SPEC = { issueKey: "CORE-1", kind: "issue", tab: "spec" } as const;

// The page keeps its reads from its start, in one module for every case: a case read from the
// navigation sees the reads of the cases before it and asserts no bytes, and a case that counts
// bytes starts later than every read another case made, whatever order the cases run in.
let latest = 1_000_000;
function laterThanEveryCase(): number {
  latest += 1_000_000;
  return latest;
}

test("a panel painted at 2,700 ms behind a header painted at 400 ms reads 2,700 and is over", () => {
  const clock = heldClock(100);
  const { header, row } = issuePage();
  try {
    startFirstLoad(SPEC, { kind: "navigation" });
    paints.emit("element", [
      { element: header, identifier: "issue-page-content", renderTime: 400 },
    ]);
    // The header is the larger element, so the largest contentful paint names it.
    paints.emit("largest-contentful-paint", [{ element: header, startTime: 400 }]);
    clock.advanceTo(2_700);
    paints.emit("element", [
      { element: row, identifier: "issue-panel-content", renderTime: 2_700 },
    ]);
    clock.advanceTo(15_000);

    expect(marks).toHaveLength(1);
    const [record] = marks;
    expect(record?.first_screen_ms).toBe(2_700);
    expect(record?.first_screen_missing).toBe(false);
    expect(record?.lcp_ms).toBe(400);
    expect(record?.first_screen_ms).toBeGreaterThan(FIRST_SCREEN_BOUND_MS);
    expect(record).toMatchObject({ issue_key: "CORE-1", tab: "spec", trigger: "navigation" });
  } finally {
    clock.restore();
  }
});

test("a panel that never paints reports first_screen_missing", () => {
  const clock = heldClock(100);
  const { header } = issuePage();
  try {
    startFirstLoad(SPEC, { kind: "navigation" });
    paints.emit("element", [
      { element: header, identifier: "issue-page-content", renderTime: 400 },
    ]);
    clock.advanceTo(14_900);
    expect(marks).toHaveLength(0);
    clock.advanceTo(15_100);

    expect(marks).toHaveLength(1);
    expect(marks[0]).toMatchObject({ first_screen_missing: true, first_screen_ms: null });
  } finally {
    clock.restore();
  }
});

test("the mark is written with RUM off", () => {
  const tracking = spyOn(rum, "rumTracking").mockReturnValue(false);
  const sent = spyOn(rum, "rumMark");
  const clock = heldClock(100);
  const { header, row } = issuePage();
  try {
    startFirstLoad(SPEC, { kind: "navigation" });
    paints.emit("element", [
      { element: header, identifier: "issue-page-content", renderTime: 300 },
      { element: row, identifier: "issue-panel-content", renderTime: 320 },
    ]);
    clock.advanceTo(15_000);

    expect(marks).toHaveLength(1);
    expect(marks[0]?.first_screen_ms).toBe(320);
    // `rumMark` sends nothing where RUM does not track (`lib/rum.ts`).
    expect(sent).toHaveBeenCalledWith("dispatch.first-load", marks[0]);
  } finally {
    clock.restore();
    sent.mockRestore();
    tracking.mockRestore();
  }
});

test("total bytes sum HTTP and socket bytes", () => {
  const at = laterThanEveryCase();
  const clock = heldClock(at);
  const { header, row } = issuePage();
  try {
    startFirstLoad(SPEC, { kind: "press", timeStamp: at });
    const read = beginRead("/api/v1/issues/CORE-1");
    clock.advanceTo(at + 400);
    endRead(read, 1_800_000);
    noteLiveFrame(200_000);
    noteLiveFrame(100_000);
    paints.emit("element", [
      { element: header, identifier: "issue-page-content", renderTime: at + 450 },
      { element: row, identifier: "issue-panel-content", renderTime: at + 450 },
    ]);
    clock.advanceTo(at + 2_100);

    expect(marks).toHaveLength(1);
    expect(marks[0]).toMatchObject({
      json_bytes: 1_800_000,
      reads: 1,
      refetch_bytes: 0,
      socket_bytes: 300_000,
      total_bytes: 2_100_000,
    });
    expect(marks[0]?.total_bytes).toBeGreaterThan(FIRST_LOAD_BYTES_BOUND);
  } finally {
    clock.restore();
  }
});

test("two answers of one path, 1,100,000 bytes each, total 2,200,000 with refetch 1,100,000 and are over", () => {
  const at = laterThanEveryCase();
  const clock = heldClock(at);
  const { header, row } = issuePage();
  try {
    startFirstLoad(SPEC, { kind: "press", timeStamp: at });
    const first = beginRead("/api/v1/issues/CORE-1");
    clock.advanceTo(at + 300);
    endRead(first, 1_100_000);
    const second = beginRead("/api/v1/issues/CORE-1");
    clock.advanceTo(at + 600);
    endRead(second, 1_100_000);
    paints.emit("element", [
      { element: header, identifier: "issue-page-content", renderTime: at + 350 },
      { element: row, identifier: "issue-panel-content", renderTime: at + 650 },
    ]);
    clock.advanceTo(at + 2_200);

    expect(marks).toHaveLength(1);
    expect(marks[0]).toMatchObject({
      json_bytes: 2_200_000,
      reads: 2,
      refetch_bytes: 1_100_000,
      total_bytes: 2_200_000,
    });
    expect(marks[0]?.total_bytes).toBeGreaterThan(FIRST_LOAD_BYTES_BOUND);
  } finally {
    clock.restore();
  }
});

test("a tab opened by a press at 5,000 ms whose panel paints at 7,600 ms reads 2,600 from the press and is over", () => {
  const press = laterThanEveryCase() + 5_000;
  const clock = heldClock(press);
  const { header, row } = issuePage();
  try {
    // The header and the largest contentful paint both came before the press: the page drew them
    // on its load, and no largest-contentful-paint entry follows an input.
    paints.emit("element", [
      { element: header, identifier: "issue-page-content", renderTime: 400 },
    ]);
    startFirstLoad(SPEC, { kind: "press", timeStamp: press });
    paints.emit("element", [
      { element: header, identifier: "issue-page-content", renderTime: 400 },
    ]);
    paints.emit("largest-contentful-paint", [{ element: header, startTime: 400 }]);
    clock.advanceTo(press + 2_600);
    paints.emit("element", [
      { element: row, identifier: "issue-panel-content", renderTime: press + 2_600 },
    ]);
    clock.advanceTo(press + 5_000);

    expect(marks).toHaveLength(1);
    expect(marks[0]).toMatchObject({ first_screen_ms: 2_600, lcp_ms: null, trigger: "press" });
    expect(marks[0]?.first_screen_ms).toBeGreaterThan(FIRST_SCREEN_BOUND_MS);
  } finally {
    clock.restore();
  }
});

test("a List visit starts no record and no Board first screen", async () => {
  const user = userEvent.setup();
  answerRequests(http.get("/api/v1/issues", () => Response.json([])));
  const spies = [
    spyOn(api, "whoAmI").mockResolvedValue({ event_head: "0", kind: "user", login: "alice" }),
    spyOn(api, "listProjects").mockResolvedValue([
      {
        created_at: "2026-09-10T00:00:00Z",
        gated_steps: [],
        key: "CORE",
        name: "Core",
        open_asks: 0,
        proven_sessions: false,
      },
    ]),
    spyOn(api, "listIssues").mockResolvedValue([]),
    spyOn(api, "getMyState").mockResolvedValue({}),
    spyOn(api, "getProjectAsksWaitingCount").mockResolvedValue({ count: 0 }),
    spyOn(api, "listProjectArchitectureSources").mockResolvedValue([]),
  ];
  const started = spyOn(firstLoad, "startFirstLoad");
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    createElement(
      MemoryRouter,
      { initialEntries: ["/projects/CORE/issues"] },
      createElement(
        QueryClientProvider,
        { client: queryClient },
        createElement(KeymapProvider, null, createElement(ProjectPage))
      )
    )
  );
  const boardFirstScreen = "[elementtiming=board-card], [elementtiming=board-empty]";
  try {
    await screen.findByRole("button", { name: "Board" });
    await waitFor(() => expect(api.listIssues).toHaveBeenCalled());
    expect(started).not.toHaveBeenCalled();
    expect(document.querySelector(boardFirstScreen)).toBeNull();

    // The Board's own mount starts its record, and draws its first screen's mark.
    await user.click(screen.getByRole("button", { name: "Board" }));
    await waitFor(() =>
      expect(started).toHaveBeenCalledWith(
        { kind: "board", lanes: false, project: "CORE" },
        expect.anything()
      )
    );
    await waitFor(() => expect(document.querySelector(boardFirstScreen)).not.toBeNull());
  } finally {
    view.unmount();
    started.mockRestore();
    for (const spy of spies) spy.mockRestore();
    window.localStorage.removeItem("dispatch.project.issue-view:alice");
  }
});

// A page with no RUM configured (a lab stack, `bun run dev`, a deployment without
// `DISPATCH_RUM_*`) never runs `observeBrowserTimings`, and its tab presses are still where their
// loads start.
test("a trusted press starts a first load whether or not RUM is configured, and an untrusted one does not", () => {
  observeFirstLoadPresses();
  const press = (trusted: boolean, at: number) => {
    const click = new MouseEvent("click", { bubbles: true });
    Object.defineProperty(click, "isTrusted", { value: trusted });
    Object.defineProperty(click, "timeStamp", { value: at });
    document.body.dispatchEvent(click);
  };
  press(true, 4_321);
  expect(firstLoadTrigger()).toEqual({ kind: "press", timeStamp: 4_321 });
  press(false, 9_999);
  expect(firstLoadTrigger()).toEqual({ kind: "press", timeStamp: 4_321 });
});

// The new outline page has no tab panel, so a record started there could never draw its first
// screen: only today's page starts an issue's record (`IssueDetail`), never the visit itself.
test("a visit of an issue's address starts no first-load record by itself", () => {
  const started = spyOn(firstLoad, "startFirstLoad");
  try {
    startBrowserVisit("/issues/CORE-7/spec", "/issues/:key/*", "issue", "CORE-7");
    expect(started).not.toHaveBeenCalled();
  } finally {
    started.mockRestore();
  }
});
