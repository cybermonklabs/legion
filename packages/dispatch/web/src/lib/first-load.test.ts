import { afterEach, beforeEach, expect, jest, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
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
import {
  FIRST_LOAD_CAP_MS,
  firstLoadTrigger,
  observeFirstLoadPresses,
  pressNow,
  resetFirstLoads,
  startFirstLoad,
} from "./first-load";
import { beginRead, endRead, noteLiveFrame } from "./read-observation";
import * as rum from "./rum";
import type { FirstLoadRecord } from "./timing-contract";

type Paint = {
  element?: Element | null;
  identifier?: string;
  renderTime?: number;
  startTime?: number;
};

function paintObservers(supported = ["element", "largest-contentful-paint"]) {
  const kept = Object.getOwnPropertyDescriptor(globalThis, "PerformanceObserver");
  const observers = new Map<string, Set<(list: { getEntries: () => Paint[] }) => void>>();
  class StandIn {
    static readonly supportedEntryTypes = supported;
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

test("a panel painted at 2,700 ms behind a header painted at 400 ms reads 2,700, with lcp_ms apart", () => {
  const clock = heldClock(100);
  const { header, row } = issuePage();
  try {
    startFirstLoad(SPEC, { kind: "navigation" });
    paints.emit("element", [
      { element: header, identifier: "issue-page-content", renderTime: 400 },
    ]);
    paints.emit("largest-contentful-paint", [{ element: header, startTime: 400 }]);
    clock.advanceTo(2_700);
    paints.emit("element", [
      { element: row, identifier: "issue-panel-content", renderTime: 2_700 },
    ]);
    clock.advanceTo(FIRST_LOAD_CAP_MS);

    expect(marks).toHaveLength(1);
    expect(marks[0]).toMatchObject({
      ended: "settled",
      first_screen_missing: false,
      first_screen_ms: 2_700,
      first_screen_readable: true,
      issue_key: "CORE-1",
      lcp_ms: 400,
      tab: "spec",
      trigger: "navigation",
    });
  } finally {
    clock.restore();
  }
});

test("a panel that never paints by the cap reports first_screen_missing", () => {
  const clock = heldClock(100);
  const { header } = issuePage();
  try {
    startFirstLoad(SPEC, { kind: "navigation" });
    paints.emit("element", [
      { element: header, identifier: "issue-page-content", renderTime: 400 },
    ]);
    clock.advanceTo(FIRST_LOAD_CAP_MS - 100);
    expect(marks).toHaveLength(0);
    clock.advanceTo(FIRST_LOAD_CAP_MS + 100);

    expect(marks).toHaveLength(1);
    expect(marks[0]).toMatchObject({
      ended: "cap",
      first_screen_missing: true,
      first_screen_ms: null,
    });
  } finally {
    clock.restore();
  }
});

test("a panel that painted with no header paint is not drawn", () => {
  const clock = heldClock(100);
  const { row } = issuePage();
  try {
    startFirstLoad(SPEC, { kind: "navigation" });
    paints.emit("element", [{ element: row, identifier: "issue-panel-content", renderTime: 300 }]);
    clock.advanceTo(FIRST_LOAD_CAP_MS + 100);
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
    clock.advanceTo(FIRST_LOAD_CAP_MS);

    expect(marks).toHaveLength(1);
    expect(marks[0]?.first_screen_ms).toBe(320);
    expect(sent).toHaveBeenCalledWith("dispatch.first-load", marks[0]);
  } finally {
    clock.restore();
    sent.mockRestore();
    tracking.mockRestore();
  }
});

test.each([
  {
    name: "HTTP and socket bytes sum",
    reads: [1_800_000],
    socket: [200_000, 100_000],
    want: {
      json_bytes: 1_800_000,
      reads: 1,
      refetch_bytes: 0,
      socket_bytes: 300_000,
      total_bytes: 2_100_000,
    },
  },
  {
    name: "two answers of one path each count, the second as a refetch",
    reads: [1_100_000, 1_100_000],
    socket: [],
    want: {
      json_bytes: 2_200_000,
      reads: 2,
      refetch_bytes: 1_100_000,
      socket_bytes: 0,
      total_bytes: 2_200_000,
    },
  },
])("total bytes: $name", ({ reads, socket, want }) => {
  const clock = heldClock(10_000);
  const { header, row } = issuePage();
  try {
    startFirstLoad(SPEC, { kind: "press", timeStamp: 10_000 });
    let at = 10_000;
    for (const bytes of reads) {
      const read = beginRead("/api/v1/issues/CORE-1");
      at += 300;
      clock.advanceTo(at);
      endRead(read, bytes);
    }
    for (const bytes of socket) noteLiveFrame(bytes);
    paints.emit("element", [
      { element: header, identifier: "issue-page-content", renderTime: at },
      { element: row, identifier: "issue-panel-content", renderTime: at },
    ]);
    clock.advanceTo(at + 2_000);

    expect(marks).toHaveLength(1);
    expect(marks[0]).toMatchObject(want);
  } finally {
    clock.restore();
  }
});

test("the reads end where R1 ends them: an answer after 1,500 quiet ms and before the paint is not counted", () => {
  const clock = heldClock(100);
  const { header, row } = issuePage();
  try {
    startFirstLoad(SPEC, { kind: "navigation" });
    const first = beginRead("/api/v1/issues/CORE-1");
    clock.advanceTo(400);
    endRead(first, 500_000);
    clock.advanceTo(2_500);
    const late = beginRead("/api/v1/issues/CORE-1/results");
    clock.advanceTo(2_600);
    endRead(late, 900_000);
    paints.emit("element", [
      { element: header, identifier: "issue-page-content", renderTime: 500 },
      { element: row, identifier: "issue-panel-content", renderTime: 2_800 },
    ]);
    clock.advanceTo(FIRST_LOAD_CAP_MS);

    expect(marks[0]).toMatchObject({ first_screen_ms: 2_800, reads: 1, total_bytes: 500_000 });
    expect(marks[0]?.settled_ms).toBeLessThan(2_100);
  } finally {
    clock.restore();
  }
});

test("a tab opened by a press at 5,000 ms whose panel paints at 7,600 ms reads 2,600 from the press", () => {
  const clock = heldClock(5_000);
  const { header, row } = issuePage();
  try {
    startFirstLoad(SPEC, { kind: "press", timeStamp: 5_000 });
    paints.emit("element", [
      { element: header, identifier: "issue-page-content", renderTime: 400 },
    ]);
    paints.emit("largest-contentful-paint", [{ element: header, startTime: 400 }]);
    clock.advanceTo(7_600);
    paints.emit("element", [
      { element: row, identifier: "issue-panel-content", renderTime: 7_600 },
    ]);
    clock.advanceTo(10_000);

    expect(marks).toHaveLength(1);
    expect(marks[0]).toMatchObject({ first_screen_ms: 2_600, lcp_ms: null, trigger: "press" });
  } finally {
    clock.restore();
  }
});

test("with no Element Timing no first screen can be read: the load ends with its reads, neither drawn nor missing", () => {
  paints.restore();
  paints = paintObservers(["largest-contentful-paint"]);
  const clock = heldClock(100);
  issuePage();
  try {
    startFirstLoad(SPEC, { kind: "navigation" });
    clock.advanceTo(1_800);
    expect(marks).toHaveLength(1);
    expect(marks[0]).toMatchObject({
      ended: "settled",
      first_screen_missing: false,
      first_screen_ms: null,
      first_screen_readable: false,
    });
  } finally {
    clock.restore();
  }
});

test("a page hidden during the load paints nothing, so no first screen can be read", () => {
  const kept = Object.getOwnPropertyDescriptor(document, "visibilityState");
  const clock = heldClock(100);
  const { header } = issuePage();
  try {
    startFirstLoad(SPEC, { kind: "navigation" });
    paints.emit("element", [
      { element: header, identifier: "issue-page-content", renderTime: 200 },
    ]);
    Object.defineProperty(document, "visibilityState", { configurable: true, value: "hidden" });
    document.dispatchEvent(new Event("visibilitychange"));
    clock.advanceTo(1_800);
    expect(marks[0]).toMatchObject({
      first_screen_missing: false,
      first_screen_ms: null,
      first_screen_readable: false,
    });
  } finally {
    clock.restore();
    if (kept === undefined) Reflect.deleteProperty(document, "visibilityState");
    else Object.defineProperty(document, "visibilityState", kept);
  }
});

test("a load the reader leaves is sent as left, by its stop or by the page going", async () => {
  const clock = heldClock(100);
  const { header } = issuePage();
  try {
    const stop = startFirstLoad(SPEC, { kind: "navigation" });
    paints.emit("element", [
      { element: header, identifier: "issue-page-content", renderTime: 200 },
    ]);
    clock.advanceTo(3_000);
    stop();
    expect(marks).toHaveLength(0);
    await Promise.resolve();
    expect(marks).toHaveLength(1);
    expect(marks[0]).toMatchObject({ ended: "left", first_screen_missing: true });
    stop();
    await Promise.resolve();
    expect(marks).toHaveLength(1);

    startFirstLoad({ ...SPEC, tab: "plan" }, { kind: "press", timeStamp: 3_000 });
    window.dispatchEvent(new Event("pagehide"));
    expect(marks).toHaveLength(2);
    expect(marks[1]).toMatchObject({ ended: "left", tab: "plan" });
  } finally {
    clock.restore();
  }
});

test("a stop, then a start of the same view from the same start in that task, is one load", async () => {
  const clock = heldClock(100);
  const { header, row } = issuePage();
  try {
    startFirstLoad(SPEC, { kind: "navigation" })();
    const stop = startFirstLoad(SPEC, { kind: "navigation" });
    await Promise.resolve();
    expect(marks).toHaveLength(0);
    paints.emit("element", [
      { element: header, identifier: "issue-page-content", renderTime: 300 },
      { element: row, identifier: "issue-panel-content", renderTime: 320 },
    ]);
    clock.advanceTo(FIRST_LOAD_CAP_MS);
    expect(marks).toHaveLength(1);
    expect(marks[0]).toMatchObject({ ended: "settled", first_screen_ms: 320, tab: "spec" });
    stop();
    await Promise.resolve();
    expect(marks).toHaveLength(1);

    const press = { kind: "press", timeStamp: FIRST_LOAD_CAP_MS } as const;
    startFirstLoad({ ...SPEC, tab: "plan" }, press)();
    startFirstLoad({ ...SPEC, tab: "steps" }, press);
    await Promise.resolve();
    expect(marks).toHaveLength(2);
    expect(marks[1]).toMatchObject({ ended: "left", tab: "plan" });
  } finally {
    clock.restore();
  }
});

test("a Board record names its project and counts its reads of a whole project's issue list", () => {
  const clock = heldClock(100);
  const card = document.createElement("span");
  card.setAttribute("elementtiming", "board-card");
  card.textContent = "CORE-1";
  document.body.append(card);
  try {
    startFirstLoad({ kind: "board", lanes: true, project: "CORE" }, { kind: "navigation" });
    const list = beginRead("/api/v1/issues?project=CORE");
    clock.advanceTo(300);
    endRead(list, 40_000);
    paints.emit("element", [{ element: card, identifier: "board-card", renderTime: 350 }]);
    clock.advanceTo(2_200);
    expect(marks[0]).toMatchObject({
      first_screen_ms: 350,
      lanes: true,
      project: "CORE",
      project_list_reads: 1,
      view: "board",
    });
  } finally {
    clock.restore();
  }
});

function projectPageReads() {
  return [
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
}

const PROJECT_PATH = "/projects/CORE/issues";
const VIEW_KEY = "dispatch.project.issue-view:alice";

function renderProjectPage() {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    createElement(
      MemoryRouter,
      { initialEntries: [PROJECT_PATH] },
      createElement(
        QueryClientProvider,
        { client: queryClient },
        createElement(KeymapProvider, null, createElement(ProjectPage))
      )
    )
  );
}

test("a List visit starts no record and no Board first screen", async () => {
  const user = userEvent.setup();
  answerRequests(http.get("/api/v1/issues", () => Response.json([])));
  const spies = projectPageReads();
  const started = spyOn(firstLoad, "startFirstLoad");
  const trigger = spyOn(firstLoad, "firstLoadTrigger");
  const pressed = spyOn(firstLoad, "pressNow").mockReturnValue(4_321);
  const view = renderProjectPage();
  const boardFirstScreen = "[elementtiming=board-card], [elementtiming=board-empty]";
  try {
    await screen.findByRole("button", { name: "Board" });
    await waitFor(() => expect(api.listIssues).toHaveBeenCalled());
    expect(started).not.toHaveBeenCalled();
    expect(document.querySelector(boardFirstScreen)).toBeNull();

    await user.click(screen.getByRole("button", { name: "Board" }));
    await waitFor(() =>
      expect(started).toHaveBeenCalledWith(
        { kind: "board", lanes: false, project: "CORE" },
        expect.anything()
      )
    );
    expect(trigger.mock.calls).toEqual([[PROJECT_PATH, { opening: 4_321, pushed: false }]]);
    await waitFor(() => expect(document.querySelector(boardFirstScreen)).not.toBeNull());
  } finally {
    view.unmount();
    started.mockRestore();
    trigger.mockRestore();
    pressed.mockRestore();
    for (const spy of spies) spy.mockRestore();
    window.localStorage.removeItem(VIEW_KEY);
  }
});

test("a Board the page opens on reads no press on its own address", async () => {
  answerRequests(http.get("/api/v1/issues", () => Response.json([])));
  const spies = projectPageReads();
  window.localStorage.setItem(VIEW_KEY, "board");
  const trigger = spyOn(firstLoad, "firstLoadTrigger");
  const view = renderProjectPage();
  try {
    await waitFor(() => expect(trigger).toHaveBeenCalled());
    expect(trigger.mock.calls).toEqual([[PROJECT_PATH, { opening: undefined, pushed: false }]]);
  } finally {
    view.unmount();
    trigger.mockRestore();
    for (const spy of spies) spy.mockRestore();
    window.localStorage.removeItem(VIEW_KEY);
  }
});

test("a Board that another browser tab's preference opens takes no press made on this page", async () => {
  const user = userEvent.setup();
  answerRequests(http.get("/api/v1/issues", () => Response.json([])));
  const spies = projectPageReads();
  const trigger = spyOn(firstLoad, "firstLoadTrigger");
  const pressed = spyOn(firstLoad, "pressNow").mockReturnValue(4_321);
  const view = renderProjectPage();
  const fromOtherTab = (shown: "board" | "list") =>
    act(() => {
      window.localStorage.setItem(VIEW_KEY, shown);
      window.dispatchEvent(new StorageEvent("storage", { key: VIEW_KEY, newValue: shown }));
    });
  try {
    await user.click(await screen.findByRole("button", { name: "List" }));
    fromOtherTab("board");
    await waitFor(() => expect(trigger).toHaveBeenCalledTimes(1));
    expect(trigger.mock.lastCall).toEqual([PROJECT_PATH, { opening: undefined, pushed: false }]);

    fromOtherTab("list");
    await user.click(screen.getByRole("button", { name: "Board" }));
    await waitFor(() => expect(trigger).toHaveBeenCalledTimes(2));
    expect(trigger.mock.lastCall).toEqual([PROJECT_PATH, { opening: 4_321, pushed: false }]);

    await user.click(screen.getByRole("button", { name: "List" }));
    fromOtherTab("board");
    await waitFor(() => expect(trigger).toHaveBeenCalledTimes(3));
    expect(trigger.mock.lastCall).toEqual([PROJECT_PATH, { opening: undefined, pushed: false }]);
  } finally {
    view.unmount();
    trigger.mockRestore();
    pressed.mockRestore();
    for (const spy of spies) spy.mockRestore();
    window.localStorage.removeItem(VIEW_KEY);
  }
});

function press(at: number, { to, trusted = true }: { to?: string; trusted?: boolean } = {}) {
  const click = new MouseEvent("click", { bubbles: true });
  Object.defineProperty(click, "isTrusted", { value: trusted });
  Object.defineProperty(click, "timeStamp", { value: at });
  document.body.dispatchEvent(click);
  if (to !== undefined) window.history.pushState(null, "", to);
}

async function atAddress(path: string, row: () => void | Promise<void>) {
  observeFirstLoadPresses();
  const was = `${location.pathname}${location.search}${location.hash}`;
  window.history.replaceState(null, "", path);
  try {
    await row();
  } finally {
    window.history.replaceState(null, "", was);
  }
}

test("a trusted press that moved the view starts its load whether or not RUM is configured", () =>
  atAddress("/issues/CORE-1/spec", () => {
    const now = spyOn(performance, "now").mockReturnValue(1_000);
    try {
      press(500);
      expect(firstLoadTrigger("/issues/CORE-1/spec")).toEqual({ kind: "navigation" });
      now.mockReturnValue(4_000);
      press(4_321, { to: "/issues/CORE-1/plan" });
      now.mockReturnValue(4_400);
      expect(firstLoadTrigger("/issues/CORE-1/plan")).toEqual({ kind: "press", timeStamp: 4_321 });
      press(9_999, { to: "/issues/CORE-1/steps", trusted: false });
      now.mockReturnValue(10_200);
      expect(firstLoadTrigger("/issues/CORE-1/steps")).toEqual({ kind: "push", timeStamp: 10_200 });
    } finally {
      now.mockRestore();
    }
  }));

test("a press on a view that records nothing starts the load it opens, on another address or on the List's own", () =>
  atAddress(PROJECT_PATH, () => {
    const now = spyOn(performance, "now").mockReturnValue(4_000);
    try {
      press(3_210, { to: "/issues/CORE-1/spec" });
      expect(firstLoadTrigger("/issues/CORE-1/spec")).toEqual({ kind: "press", timeStamp: 3_210 });
      resetFirstLoads();
      window.history.replaceState(null, "", PROJECT_PATH);
      press(3_500);
      expect(pressNow()).toBe(3_500);
      expect(firstLoadTrigger(PROJECT_PATH, { opening: 3_500 })).toEqual({
        kind: "press",
        timeStamp: 3_500,
      });
      resetFirstLoads();
      press(3_600);
      expect(firstLoadTrigger(PROJECT_PATH)).toEqual({ kind: "navigation" });
    } finally {
      now.mockRestore();
    }
  }));

test("a press that moved the page nowhere, or to another address, starts no later load", () =>
  atAddress(PROJECT_PATH, async () => {
    const now = spyOn(performance, "now").mockReturnValue(2_000);
    try {
      press(1_000);
      const taskEnded = Promise.withResolvers<void>();
      setTimeout(taskEnded.resolve, 0);
      await taskEnded.promise;
      expect(pressNow()).toBeUndefined();
      window.history.pushState(null, "", "/issues/CORE-1/spec");
      now.mockReturnValue(20_000);
      expect(firstLoadTrigger("/issues/CORE-1/spec", { pushed: true })).toEqual({
        kind: "push",
        timeStamp: 20_000,
      });
      press(21_000, { to: "/issues/CORE-1/plan" });
      now.mockReturnValue(21_050);
      expect(firstLoadTrigger("/issues/CORE-2/spec")).toEqual({ kind: "push", timeStamp: 21_050 });
    } finally {
      now.mockRestore();
    }
  }));

test("a press within 100 ms of a start on the same address starts its own load", () =>
  atAddress("/issues/CORE-1/spec", () => {
    const now = spyOn(performance, "now").mockReturnValue(1_000);
    try {
      expect(firstLoadTrigger("/issues/CORE-1/spec")).toEqual({ kind: "navigation" });
      now.mockReturnValue(1_040);
      expect(firstLoadTrigger("/issues/CORE-1/spec")).toEqual({ kind: "navigation" });
      window.history.replaceState(null, "", "/issues/CORE-1/plan");
      press(1_060, { to: "/issues/CORE-1/spec" });
      now.mockReturnValue(1_080);
      expect(firstLoadTrigger("/issues/CORE-1/spec")).toEqual({ kind: "press", timeStamp: 1_060 });
      now.mockReturnValue(1_095);
      expect(firstLoadTrigger("/issues/CORE-1/spec", { opening: 1_090 })).toEqual({
        kind: "press",
        timeStamp: 1_090,
      });
    } finally {
      now.mockRestore();
    }
  }));

test("an address code pushes 20 s after the last press starts its load when it changed", () =>
  atAddress("/issues/CORE-1/spec", () => {
    const now = spyOn(performance, "now").mockReturnValue(1_000);
    try {
      expect(firstLoadTrigger("/issues/CORE-1/spec")).toEqual({ kind: "navigation" });
      now.mockReturnValue(2_000);
      press(2_000, { to: "/issues/CORE-1/plan" });
      now.mockReturnValue(2_100);
      expect(firstLoadTrigger("/issues/CORE-1/plan")).toEqual({ kind: "press", timeStamp: 2_000 });
      now.mockReturnValue(22_100);
      expect(firstLoadTrigger("/issues/CORE-2/spec")).toEqual({ kind: "push", timeStamp: 22_100 });
    } finally {
      now.mockRestore();
    }
  }));

test("a visit of an issue's address starts no first-load record by itself", () => {
  const started = spyOn(firstLoad, "startFirstLoad");
  try {
    startBrowserVisit("/issues/CORE-7/spec", "/issues/:key/*", "issue", "CORE-7");
    expect(started).not.toHaveBeenCalled();
  } finally {
    started.mockRestore();
  }
});
