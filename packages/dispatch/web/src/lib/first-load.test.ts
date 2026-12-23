import { afterEach, beforeEach, expect, jest, spyOn, test } from "bun:test";

import { realClock } from "../__tests__/fake-clock";
import { startFirstLoad } from "./first-load";
import { beginRead, endRead, noteLiveFrame } from "./read-observation";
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
