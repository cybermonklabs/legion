import { describe, expect, test } from "bun:test";
import type { Page, Request } from "@playwright/test";

import {
  awaitEventFeedFlush,
  awaitPreparationQuiet,
  type CompletedFlushBatch,
  describeFlushTimeout,
  type FlushWatcherSnapshot,
  installEventFeedFlushWatcher,
  preparationQuietFromClick,
  READ_MARK_DWELL_MS,
  type ReadMarkSnapshot,
  readMarkSettled,
  resolveLastAnswerAtMs,
  selectFlushedBatch,
  type WindowApiRequest,
} from "../event-feed-flush";

/** Minimal fake Playwright Request whose URL and method match what `event-feed-flush.ts` reads. */
function fakeRequest(url: string, method = "GET"): Request {
  return {
    method: () => method,
    url: () => url,
  } as unknown as Request;
}

/** Minimal fake Playwright Page that serves scripted watcher snapshots on `page.evaluate(...)`. */
function scriptedPage(
  onEvaluate: (drain: boolean, callIndex: number) => FlushWatcherSnapshot
): Page {
  let callIndex = 0;
  return {
    evaluate: async (_fn: unknown, drain?: boolean) => {
      const snapshot = onEvaluate(Boolean(drain), callIndex);
      callIndex += 1;
      return snapshot;
    },
  } as unknown as Page;
}

/** A page whose batch holding event `eventId` has flushed, sent no read and left nothing in
 *  flight, so the flush wait ends at the first look. */
function flushedPage(eventId: bigint): Page {
  const batch: CompletedFlushBatch = {
    flushDoneAt: 1_042,
    flushedAt: 1_040,
    id: 1,
    lastAnswerAt: null,
    maxEventId: eventId.toString(),
    readsStarted: 0,
    scheduledAt: 940,
  };
  return scriptedPage(() => ({
    completedBatches: [batch],
    inFlightApi: 0,
    installed: true,
    lastDeliveredEventId: eventId.toString(),
    missedEvents: [],
    pendingBatchMaxEventId: null,
  }));
}

/** Runs `installEventFeedFlushWatcher`'s init script inside a lightweight browser-like harness
 *  (synthetic `window`, `WebSocket`, `setTimeout`/`clearTimeout`, `fetch`, `performance`) so the
 *  exact browser-side interception logic can be exercised without starting a browser. */
async function createBrowserWatcherHarness() {
  let capturedInitScript: (() => void) | null = null;
  const initPage = {
    addInitScript: async <A>(fn: (arg: A) => void, arg: A) => {
      capturedInitScript = () => fn(arg);
    },
  } as unknown as Page;
  await installEventFeedFlushWatcher(initPage);
  if (capturedInitScript === null) {
    throw new Error("installEventFeedFlushWatcher did not register an init script");
  }

  let now = 1_000;
  let nextTimerId = 1;
  interface ScheduledTimer {
    readonly id: number;
    readonly delay: number;
    readonly fn: (...args: unknown[]) => void;
    readonly args: unknown[];
    cleared: boolean;
    fired: boolean;
  }
  const timers: ScheduledTimer[] = [];

  class FakeWebSocket {
    readonly url: string;
    readonly listeners = new Map<string, Set<EventListenerOrEventListenerObject>>();
    constructor(url: string) {
      this.url = url;
    }
    addEventListener(type: string, listener: EventListenerOrEventListenerObject | null): void {
      if (listener === null) return;
      let set = this.listeners.get(type);
      if (set === undefined) {
        set = new Set();
        this.listeners.set(type, set);
      }
      set.add(listener);
    }
    removeEventListener(type: string, listener: EventListenerOrEventListenerObject | null): void {
      if (listener === null) return;
      this.listeners.get(type)?.delete(listener);
    }
    emitMessage(data: unknown): void {
      const event = { data } as MessageEvent;
      for (const listener of [...(this.listeners.get("message") ?? [])]) {
        if (typeof listener === "function") {
          listener.call(this as unknown as WebSocket, event);
        } else {
          listener.handleEvent(event);
        }
      }
    }
  }

  interface PendingFetch {
    readonly input: RequestInfo | URL;
    readonly resolve: (value: Response) => void;
    readonly reject: (reason?: unknown) => void;
  }
  const pendingFetches: PendingFetch[] = [];

  const fakeWindow: Record<string, unknown> = {
    clearTimeout: (id?: number) => {
      const entry = timers.find((t) => t.id === id);
      if (entry !== undefined) entry.cleared = true;
    },
    fetch: (input: RequestInfo | URL) => {
      const { promise, reject, resolve } = Promise.withResolvers<Response>();
      pendingFetches.push({ input, reject, resolve });
      return promise;
    },
    location: { href: "http://dispatch.test/issues/SHAPEA-1/conversation" },
    setTimeout: (handler: TimerHandler, delay = 0, ...args: unknown[]) => {
      const id = nextTimerId++;
      if (typeof handler === "function") {
        timers.push({
          args,
          cleared: false,
          delay,
          fired: false,
          fn: (...cbArgs: unknown[]) => handler(...cbArgs),
          id,
        });
      }
      return id;
    },
  };
  // Run the exact init script with globals temporarily bound to the synthetic browser environment.
  const prevWindow = (globalThis as Record<string, unknown>).window;
  const prevWebSocket = (globalThis as Record<string, unknown>).WebSocket;
  const prevPerformance = globalThis.performance;
  (globalThis as Record<string, unknown>).window = fakeWindow;
  (globalThis as Record<string, unknown>).WebSocket = FakeWebSocket;
  Object.defineProperty(globalThis, "performance", {
    configurable: true,
    value: { now: () => now },
  });
  try {
    (capturedInitScript as () => void)();
  } finally {
    if (prevWindow === undefined) {
      delete (globalThis as Record<string, unknown>).window;
    } else {
      (globalThis as Record<string, unknown>).window = prevWindow;
    }
    if (prevWebSocket === undefined) {
      delete (globalThis as Record<string, unknown>).WebSocket;
    } else {
      (globalThis as Record<string, unknown>).WebSocket = prevWebSocket;
    }
    Object.defineProperty(globalThis, "performance", {
      configurable: true,
      value: prevPerformance,
    });
  }

  const withGlobals = <T>(fn: () => T): T => {
    const savedWindow = (globalThis as Record<string, unknown>).window;
    const savedWebSocket = (globalThis as Record<string, unknown>).WebSocket;
    const savedPerformance = globalThis.performance;
    (globalThis as Record<string, unknown>).window = fakeWindow;
    (globalThis as Record<string, unknown>).WebSocket = FakeWebSocket;
    Object.defineProperty(globalThis, "performance", {
      configurable: true,
      value: { now: () => now },
    });
    try {
      return fn();
    } finally {
      if (savedWindow === undefined) {
        delete (globalThis as Record<string, unknown>).window;
      } else {
        (globalThis as Record<string, unknown>).window = savedWindow;
      }
      if (savedWebSocket === undefined) {
        delete (globalThis as Record<string, unknown>).WebSocket;
      } else {
        (globalThis as Record<string, unknown>).WebSocket = savedWebSocket;
      }
      Object.defineProperty(globalThis, "performance", {
        configurable: true,
        value: savedPerformance,
      });
    }
  };

  const wrappedSetTimeout = fakeWindow.setTimeout as (
    fn: TimerHandler,
    delay?: number,
    ...args: unknown[]
  ) => number;
  const wrappedClearTimeout = fakeWindow.clearTimeout as (id?: number) => void;
  const wrappedFetch = fakeWindow.fetch as (
    input: RequestInfo | URL,
    init?: RequestInit
  ) => Promise<Response>;

  const snapshot = (): FlushWatcherSnapshot => {
    const state = fakeWindow.__dispatchEventFeedFlush as
      | {
          completedBatches: CompletedFlushBatch[];
          missedEvents: { id: string; at: number }[];
          inFlightApi: number;
          pendingBatch: { maxEventId: bigint } | null;
          lastDeliveredEventId: bigint | null;
        }
      | undefined;
    if (state === undefined) {
      return {
        completedBatches: [],
        inFlightApi: 0,
        installed: false,
        lastDeliveredEventId: null,
        missedEvents: [],
        pendingBatchMaxEventId: null,
      };
    }
    return {
      completedBatches: state.completedBatches.map((b) => ({ ...b })),
      inFlightApi: state.inFlightApi,
      installed: true,
      lastDeliveredEventId:
        state.lastDeliveredEventId === null ? null : state.lastDeliveredEventId.toString(),
      missedEvents: state.missedEvents.map((m) => ({ ...m })),
      pendingBatchMaxEventId:
        state.pendingBatch === null ? null : state.pendingBatch.maxEventId.toString(),
    };
  };

  const withGlobalsAsync = async <T>(fn: () => Promise<T>): Promise<T> => {
    const savedWindow = (globalThis as Record<string, unknown>).window;
    const savedWebSocket = (globalThis as Record<string, unknown>).WebSocket;
    const savedPerformance = globalThis.performance;
    (globalThis as Record<string, unknown>).window = fakeWindow;
    (globalThis as Record<string, unknown>).WebSocket = FakeWebSocket;
    Object.defineProperty(globalThis, "performance", {
      configurable: true,
      value: { now: () => now },
    });
    try {
      return await fn();
    } finally {
      if (savedWindow === undefined) {
        delete (globalThis as Record<string, unknown>).window;
      } else {
        (globalThis as Record<string, unknown>).window = savedWindow;
      }
      if (savedWebSocket === undefined) {
        delete (globalThis as Record<string, unknown>).WebSocket;
      } else {
        (globalThis as Record<string, unknown>).WebSocket = savedWebSocket;
      }
      Object.defineProperty(globalThis, "performance", {
        configurable: true,
        value: savedPerformance,
      });
    }
  };

  return {
    FakeWebSocket,
    advanceNow: (ms: number) => {
      now += ms;
    },
    clearTimeout: (id: number) => withGlobals(() => wrappedClearTimeout(id)),
    fetch: (input: RequestInfo | URL, init?: RequestInit) =>
      withGlobals(() => wrappedFetch(input, init)),
    fireTimer: async (id: number) => {
      const entry = timers.find((t) => t.id === id);
      if (entry === undefined) throw new Error(`no timer ${id}`);
      if (entry.cleared || entry.fired) return;
      entry.fired = true;
      await withGlobalsAsync(async () => {
        entry.fn(...entry.args);
        await Promise.resolve();
      });
    },
    now: () => now,
    pendingFetches,
    /** The watcher's read-mark state as `awaitPreparationQuiet` reads it, at the harness's now. */
    readMark: (): ReadMarkSnapshot => {
      const state = fakeWindow.__dispatchEventFeedFlush as {
        dwellFiredAt: number | null;
        dwellTimers: Set<number>;
        readMark: ReadMarkSnapshot["mark"];
        turnsChangedAt: number | null;
      };
      return {
        dwellFiredAt: state.dwellFiredAt,
        dwellsPending: state.dwellTimers.size,
        mark: state.readMark === null ? null : { ...state.readMark },
        now,
        turnsChangedAt: state.turnsChangedAt,
      };
    },
    setTimeout: (fn: TimerHandler, delay?: number, ...args: unknown[]) =>
      withGlobals(() => wrappedSetTimeout(fn, delay, ...args)),
    settleFetch: async (index: number, ok = true) => {
      const entry = pendingFetches[index];
      if (entry === undefined) throw new Error(`no pending fetch at ${index}`);
      await withGlobalsAsync(async () => {
        if (ok) {
          entry.resolve(new Response("{}"));
        } else {
          entry.reject(new Error("network failed"));
        }
        await Promise.resolve();
        await Promise.resolve();
      });
    },
    snapshot,
    timers,
    withGlobals,
  };
}

describe("selectFlushedBatch", () => {
  test("returns the first completed batch whose maxEventId covers actLastEventId", () => {
    const batch1: CompletedFlushBatch = {
      flushDoneAt: 112,
      flushedAt: 110,
      id: 1,
      lastAnswerAt: null,
      maxEventId: "99",
      readsStarted: 0,
      scheduledAt: 10,
    };
    const batch2: CompletedFlushBatch = {
      flushDoneAt: 225,
      flushedAt: 220,
      id: 2,
      lastAnswerAt: 245,
      maxEventId: "105",
      readsStarted: 2,
      scheduledAt: 120,
    };
    const batch3: CompletedFlushBatch = {
      flushDoneAt: 350,
      flushedAt: 340,
      id: 3,
      lastAnswerAt: 360,
      maxEventId: "110",
      readsStarted: 1,
      scheduledAt: 240,
    };
    const match = selectFlushedBatch(
      { completedBatches: [batch1, batch2, batch3], missedEvents: [] },
      102n
    );
    expect(match).toEqual({ batch: batch2, kind: "flushed" });
  });

  test("handles 64-bit event ids accurately using BigInt comparison", () => {
    const match = selectFlushedBatch(
      {
        completedBatches: [
          {
            flushDoneAt: 101,
            flushedAt: 100,
            id: 1,
            lastAnswerAt: null,
            maxEventId: "9007199254740993",
            readsStarted: 0,
            scheduledAt: 0,
          },
        ],
        missedEvents: [],
      },
      9007199254740994n
    );
    expect(match).toEqual({ kind: "pending" });
  });

  test("reports missed event at or above actLastEventId immediately", () => {
    const match = selectFlushedBatch(
      {
        completedBatches: [],
        missedEvents: [
          { at: 10, id: "40" },
          { at: 50, id: "55" },
        ],
      },
      52n
    );
    expect(match).toEqual({ event: { at: 50, id: "55" }, kind: "missed" });
  });
});

describe("resolveLastAnswerAtMs", () => {
  test("returns flushAtMs when flush started 0 reads and no request finished after flush", () => {
    const req = fakeRequest("http://dispatch.test/api/v1/issues/A-1/comments", "POST");
    const result = resolveLastAnswerAtMs({
      batch: { flushedAt: 1_120, lastAnswerAt: null, readsStarted: 0 },
      clickPageNow: 1_000,
      finishedAt: new Map([[req, 5_040]]),
      sent: [{ request: req }],
      started: 5_000,
    });
    expect(result).toBe(120);
  });

  test("returns max Node-side finish time among requests answering at or after flush", () => {
    const write = fakeRequest("http://dispatch.test/api/v2/comments/comment-1/body", "PUT");
    const read1 = fakeRequest("http://dispatch.test/api/v1/issues/A-1");
    const read2 = fakeRequest("http://dispatch.test/api/v1/issues/A-1/comments");
    const result = resolveLastAnswerAtMs({
      batch: { flushedAt: 1_110, lastAnswerAt: 1_140, readsStarted: 2 },
      clickPageNow: 1_000,
      finishedAt: new Map([
        [write, 5_030],
        [read1, 5_145],
        [read2, 5_162],
      ]),
      sent: [{ request: write }, { request: read1 }, { request: read2 }],
      started: 5_000,
    });
    expect(result).toBe(162);
  });

  test("includes an earlier in-flight read that settled after the flush even if flush started 0 reads", () => {
    const earlierRead = fakeRequest("http://dispatch.test/api/v1/issues/A-1");
    const result = resolveLastAnswerAtMs({
      batch: { flushedAt: 1_110, lastAnswerAt: null, readsStarted: 0 },
      clickPageNow: 1_000,
      finishedAt: new Map([[earlierRead, 5_180]]),
      sent: [{ request: earlierRead }],
      started: 5_000,
    });
    expect(result).toBe(180);
  });

  test("falls back to browser batch.lastAnswerAt when flush started reads not in Node sent", () => {
    const result = resolveLastAnswerAtMs({
      batch: { flushedAt: 1_110, lastAnswerAt: 1_155, readsStarted: 1 },
      clickPageNow: 1_000,
      finishedAt: new Map(),
      sent: [],
      started: 5_000,
    });
    expect(result).toBe(155);
  });
});

describe("browser watcher init script", () => {
  test("tracks batch opened before click, multi-event save joining it, and reads started during flush", async () => {
    const h = await createBrowserWatcherHarness();
    let flushTimer: number | undefined;

    const socket = h.withGlobals(() => new h.FakeWebSocket("ws://dispatch.test/ws/live?build=1"));
    h.withGlobals(() => {
      socket.addEventListener("message", () => {
        if (flushTimer === undefined) {
          flushTimer = h.setTimeout(() => {
            flushTimer = undefined;
            void h.fetch("/api/v1/issues/SHAPEA-1?referenced_by_count=stored_or_live");
            void h.fetch("/api/v2/comments/comment-1/body");
            void h.fetch("/assets/ignored.js");
          }, 100);
        }
      });
    });

    // Event 100 opens a 100 ms batch BEFORE the click.
    h.withGlobals(() => socket.emitMessage(JSON.stringify({ id: "100", type: "event" })));
    expect(h.snapshot().pendingBatchMaxEventId).toBe("100");
    expect(h.snapshot().missedEvents).toEqual([]);

    // Click happens at t+20; save produces two events (101, 102) that join the already-open batch.
    h.advanceNow(20);
    h.withGlobals(() => socket.emitMessage(JSON.stringify({ id: "101", type: "event" })));
    h.withGlobals(() => socket.emitMessage(JSON.stringify({ id: "102", type: "event" })));
    expect(h.snapshot().pendingBatchMaxEventId).toBe("102");
    expect(h.snapshot().missedEvents).toEqual([]);

    // Batch flushes at t+100 (80 ms after click), starting 2 /api/ reads and 1 non-/api/ asset fetch.
    h.advanceNow(80);
    if (flushTimer === undefined) throw new Error("expected flushTimer to be armed");
    await h.fireTimer(flushTimer);

    const mid = h.snapshot();
    expect(mid.pendingBatchMaxEventId).toBeNull();
    expect(mid.inFlightApi).toBe(2);
    expect(mid.completedBatches).toHaveLength(1);
    expect(mid.completedBatches[0]?.maxEventId).toBe("102");
    expect(mid.completedBatches[0]?.readsStarted).toBe(2);
    expect(mid.completedBatches[0]?.lastAnswerAt).toBeNull();

    // First API read finishes at +15 ms, second at +35 ms.
    h.advanceNow(15);
    await h.settleFetch(0);
    expect(h.snapshot().inFlightApi).toBe(1);
    h.advanceNow(20);
    await h.settleFetch(1);
    expect(h.snapshot().inFlightApi).toBe(0);
    expect(h.snapshot().completedBatches[0]?.lastAnswerAt).toBe(h.now());
  });

  test("records flush with 0 reads and clears pendingBatch on clearTimeout", async () => {
    const h = await createBrowserWatcherHarness();
    let timerId = 0;

    const socket = h.withGlobals(() => new h.FakeWebSocket("ws://dispatch.test/ws/live"));
    h.withGlobals(() => {
      socket.addEventListener("message", () => {
        timerId = h.setTimeout(() => {
          // Flush that sends no /api/ requests.
        }, 100);
      });
    });

    // Event 200 arms a 100 ms batch; clearTimeout cancels it (e.g. unmount).
    h.withGlobals(() => socket.emitMessage(JSON.stringify({ id: "200", type: "event" })));
    expect(h.snapshot().pendingBatchMaxEventId).toBe("200");
    h.clearTimeout(timerId);
    expect(h.snapshot().pendingBatchMaxEventId).toBeNull();

    // Event 201 arms a new 100 ms batch and flushes with 0 reads.
    h.withGlobals(() => socket.emitMessage(JSON.stringify({ id: "201", type: "event" })));
    h.advanceNow(100);
    await h.fireTimer(timerId);
    const snap = h.snapshot();
    expect(snap.completedBatches).toHaveLength(1);
    expect(snap.completedBatches[0]?.maxEventId).toBe("201");
    expect(snap.completedBatches[0]?.readsStarted).toBe(0);
    expect(snap.completedBatches[0]?.lastAnswerAt).toBeNull();
  });

  test("holds a drive the flush defers by the scheduler's interval, and counts the read it starts", async () => {
    const h = await createBrowserWatcherHarness();
    let flushTimer = 0;
    let driveTimer = 0;
    const socket = h.withGlobals(() => new h.FakeWebSocket("ws://dispatch.test/ws/live"));
    h.withGlobals(() => {
      socket.addEventListener("message", () => {
        flushTimer = h.setTimeout(() => {
          // A query that fetched less than a second ago: the scheduler drives it later.
          driveTimer = h.setTimeout(() => {
            void h.fetch("/api/v1/issues/SHAPEA-3/comments");
          }, 600);
          // A timer longer than the scheduler's interval is no drive of the flush.
          h.setTimeout(() => undefined, 30_000);
        }, 100);
      });
    });

    h.withGlobals(() => socket.emitMessage(JSON.stringify({ id: "400", type: "event" })));
    h.advanceNow(100);
    await h.fireTimer(flushTimer);
    const flushed = h.snapshot().completedBatches[0];
    expect(flushed?.pendingTimers).toBe(1);
    expect(flushed?.deferredDrives).toBe(1);
    expect(flushed?.readsStarted).toBe(0);

    h.advanceNow(600);
    await h.fireTimer(driveTimer);
    const driven = h.snapshot();
    expect(driven.completedBatches[0]?.pendingTimers).toBe(0);
    expect(driven.completedBatches[0]?.readsStarted).toBe(1);
    expect(driven.completedBatches[0]?.drives).toEqual([
      {
        delay: 600,
        firedAt: h.now(),
        reads: ["/api/v1/issues/SHAPEA-3/comments"],
        scheduledAt: h.now() - 600,
      },
    ]);
    expect(driven.inFlightApi).toBe(1);

    h.advanceNow(5);
    await h.settleFetch(0);
    expect(h.snapshot().completedBatches[0]?.lastAnswerAt).toBe(h.now());
  });

  test("records missedEvent when a /ws/live event arrives without scheduling a 100 ms timer", async () => {
    const h = await createBrowserWatcherHarness();
    const socket = h.withGlobals(() => new h.FakeWebSocket("ws://dispatch.test/ws/live"));
    h.withGlobals(() => {
      socket.addEventListener("message", () => {
        // Deliberately does not call setTimeout(..., 100).
      });
    });

    h.withGlobals(() => socket.emitMessage(JSON.stringify({ id: "305", type: "event" })));
    const snap = h.snapshot();
    expect(snap.lastDeliveredEventId).toBe("305");
    expect(snap.missedEvents).toEqual([{ at: h.now(), id: "305" }]);
  });

  test("ignores non-/ws/live sockets and non-event frames", async () => {
    const h = await createBrowserWatcherHarness();
    const otherSocket = h.withGlobals(() => new h.FakeWebSocket("ws://dispatch.test/ws/collab"));
    const liveSocket = h.withGlobals(() => new h.FakeWebSocket("ws://dispatch.test/ws/live"));
    h.withGlobals(() => {
      otherSocket.addEventListener("message", () => {});
      liveSocket.addEventListener("message", () => {});
    });

    h.withGlobals(() => otherSocket.emitMessage(JSON.stringify({ id: "400", type: "event" })));
    h.withGlobals(() => liveSocket.emitMessage(JSON.stringify({ type: "heartbeat" })));
    h.withGlobals(() =>
      liveSocket.emitMessage(JSON.stringify({ id: "not-a-number", type: "event" }))
    );

    const snap = h.snapshot();
    expect(snap.lastDeliveredEventId).toBeNull();
    expect(snap.missedEvents).toEqual([]);
    expect(snap.completedBatches).toEqual([]);
  });
});

describe("awaitEventFeedFlush", () => {
  test("returns found: false immediately when no event was appended by the save", async () => {
    const page = scriptedPage(() => {
      throw new Error("should not evaluate page when actLastEventId <= beforeEventId");
    });
    const record = await awaitEventFeedFlush({
      actLastEventId: 50n,
      beforeEventId: 50n,
      clickPageNow: 1_000,
      finishedAt: new Map(),
      floorMs: 0,
      inFlight: new Set(),
      page,
      sent: [],
      started: performance.now(),
      traceAfterMs: 0,
    });
    expect(record.found).toBe(false);
    expect(record.reason).toBe("no event appended by the save");
    expect(record.flush_at_ms).toBeNull();
    expect(record.last_answer_at_ms).toBeNull();
    expect(record.flush_reads).toBe(0);
  });

  test("stops early when missedEvents holds an id >= actLastEventId", async () => {
    const page = scriptedPage(() => ({
      completedBatches: [],
      inFlightApi: 0,
      installed: true,
      lastDeliveredEventId: "55",
      missedEvents: [{ at: 1_040, id: "55" }],
      pendingBatchMaxEventId: null,
    }));
    const record = await awaitEventFeedFlush({
      actLastEventId: 55n,
      beforeEventId: 50n,
      clickPageNow: 1_000,
      finishedAt: new Map(),
      floorMs: 0,
      inFlight: new Set(),
      page,
      pollMs: 1,
      sent: [],
      started: performance.now(),
      timeoutMs: 200,
      traceAfterMs: 0,
    });
    expect(record.found).toBe(false);
    expect(record.reason).toBe("event arrived without a batch flush timer");
  });

  test("repeats macrotask drain when a follow-up request starts during the drain", async () => {
    const followUp = fakeRequest("http://dispatch.test/api/v1/issues/SHAPEA-1");
    const started = performance.now() - 100;
    const sent: WindowApiRequest[] = [];
    const inFlight = new Set<Request>();
    const finishedAt = new Map<Request, number>();
    let drainCalls = 0;

    const batch: CompletedFlushBatch = {
      flushDoneAt: 1_115,
      flushedAt: 1_110,
      id: 7,
      lastAnswerAt: 1_140,
      maxEventId: "88",
      readsStarted: 1,
      scheduledAt: 1_010,
    };

    const page = scriptedPage((drain) => {
      if (!drain) {
        return {
          completedBatches: [batch],
          inFlightApi: 0,
          installed: true,
          lastDeliveredEventId: "88",
          missedEvents: [],
          pendingBatchMaxEventId: null,
        };
      }
      drainCalls += 1;
      if (drainCalls === 1) {
        // Simulate a `driveAfter(..., 0)` follow-up request starting during the first drain.
        sent.push({ at: started + 125, request: followUp });
        inFlight.add(followUp);
        return {
          completedBatches: [batch],
          inFlightApi: 1,
          installed: true,
          lastDeliveredEventId: "88",
          missedEvents: [],
          pendingBatchMaxEventId: null,
        };
      }
      // Second drain: follow-up has settled.
      inFlight.delete(followUp);
      finishedAt.set(followUp, started + 160);
      return {
        completedBatches: [batch],
        inFlightApi: 0,
        installed: true,
        lastDeliveredEventId: "88",
        missedEvents: [],
        pendingBatchMaxEventId: null,
      };
    });

    const record = await awaitEventFeedFlush({
      actLastEventId: 88n,
      beforeEventId: 85n,
      clickPageNow: 1_000,
      finishedAt,
      floorMs: 0,
      inFlight,
      page,
      pollMs: 1,
      sent,
      started,
      timeoutMs: 500,
      traceAfterMs: 0,
    });

    expect(drainCalls).toBe(2);
    expect(record.found).toBe(true);
    expect(record.flush_at_ms).toBe(110);
    expect(record.flush_reads).toBe(1);
    expect(record.last_answer_at_ms).toBe(160);
  });

  test("returns diagnostic timeout reason when an in-flight read never answers", async () => {
    const stuck = fakeRequest(
      "http://dispatch.test/api/v1/issues/SHAPEA-1?referenced_by_count=stored_or_live"
    );
    const inFlight = new Set<Request>([stuck]);
    const batch: CompletedFlushBatch = {
      flushDoneAt: 1_108,
      flushedAt: 1_105,
      id: 3,
      lastAnswerAt: null,
      maxEventId: "90",
      readsStarted: 1,
      scheduledAt: 1_005,
    };
    const page = scriptedPage(() => ({
      completedBatches: [batch],
      inFlightApi: 1,
      installed: true,
      lastDeliveredEventId: "90",
      missedEvents: [],
      pendingBatchMaxEventId: null,
    }));

    const record = await awaitEventFeedFlush({
      actLastEventId: 90n,
      beforeEventId: 89n,
      clickPageNow: 1_000,
      finishedAt: new Map(),
      floorMs: 0,
      inFlight,
      page,
      pollMs: 1,
      sent: [{ at: performance.now(), request: stuck }],
      started: performance.now(),
      timeoutMs: 15,
      traceAfterMs: 0,
    });

    expect(record.found).toBe(false);
    expect(record.flush_at_ms).toBe(105);
    expect(record.flush_reads).toBe(1);
    expect(record.last_answer_at_ms).toBeNull();
    expect(record.reason).toContain("in-flight read never answered");
    expect(record.reason).toContain(
      "GET /api/v1/issues/SHAPEA-1?referenced_by_count=stored_or_live"
    );
    expect(record.reason).toContain("lastDeliveredEventId=90");
  });

  test("distinguishes event never arrived vs batch never flushed in timeout diagnostics", () => {
    const neverArrived = describeFlushTimeout({
      actLastEventId: 100n,
      matchedBatch: null,
      pendingUrls: [],
      snapshot: {
        completedBatches: [],
        inFlightApi: 0,
        installed: true,
        lastDeliveredEventId: "98",
        missedEvents: [],
        pendingBatchMaxEventId: null,
      },
    });
    expect(neverArrived).toContain("never arrived on /ws/live");
    expect(neverArrived).toContain("lastDeliveredEventId=98");

    const neverFlushed = describeFlushTimeout({
      actLastEventId: 100n,
      matchedBatch: null,
      pendingUrls: [],
      snapshot: {
        completedBatches: [],
        inFlightApi: 0,
        installed: true,
        lastDeliveredEventId: "100",
        missedEvents: [],
        pendingBatchMaxEventId: "100",
      },
    });
    expect(neverFlushed).toContain("never flushed");
    expect(neverFlushed).toContain("pendingBatchMaxEventId=100");
  });

  // The rows below spend their floors and traces in real time: `awaitEventFeedFlush` takes no
  // clock of its own, it reads `performance.now()` and sleeps on `node:timers/promises`, so each
  // span is kept small (100 to 250 ms).
  test("a flush that ends before the floor holds the window open to the floor", async () => {
    const started = performance.now();
    const record = await awaitEventFeedFlush({
      actLastEventId: 41n,
      beforeEventId: 40n,
      clickPageNow: 1_000,
      finishedAt: new Map(),
      floorMs: 150,
      inFlight: new Set(),
      page: flushedPage(41n),
      pollMs: 1,
      sent: [],
      started,
      timeoutMs: 500,
      traceAfterMs: 0,
    });
    const returnedMs = performance.now() - started;

    expect(record.found).toBe(true);
    expect(record.flush_end_ms).toBeLessThan(150);
    expect(record.window_end_ms).toBeGreaterThanOrEqual(150);
    expect(returnedMs).toBeGreaterThanOrEqual(150);
  });

  test("an early return holds the window open to the floor too", async () => {
    const started = performance.now();
    const record = await awaitEventFeedFlush({
      actLastEventId: 50n,
      beforeEventId: 50n,
      clickPageNow: 1_000,
      finishedAt: new Map(),
      floorMs: 100,
      inFlight: new Set(),
      page: scriptedPage(() => {
        throw new Error("should not evaluate page when actLastEventId <= beforeEventId");
      }),
      sent: [],
      started,
      traceAfterMs: 0,
    });
    const returnedMs = performance.now() - started;

    expect(record.reason).toBe("no event appended by the save");
    expect(record.flush_end_ms).toBeLessThan(100);
    expect(record.window_end_ms).toBe(100);
    expect(returnedMs).toBeGreaterThanOrEqual(100);
  });

  test("a flush that ends after the floor ends the window there and waits no longer", async () => {
    const started = performance.now() - 200;
    const called = performance.now();
    const record = await awaitEventFeedFlush({
      actLastEventId: 41n,
      beforeEventId: 40n,
      clickPageNow: 1_000,
      finishedAt: new Map(),
      floorMs: 150,
      inFlight: new Set(),
      page: flushedPage(41n),
      pollMs: 1,
      sent: [],
      started,
      timeoutMs: 500,
      traceAfterMs: 0,
    });
    const tookMs = performance.now() - called;

    expect(record.found).toBe(true);
    expect(record.flush_end_ms).toBeGreaterThanOrEqual(200);
    expect(record.window_end_ms).toBe(record.flush_end_ms as number);
    expect(tookMs).toBeLessThan(150);
  });

  test("a request that starts within the last 100 ms before the window's end is named in late_requests", async () => {
    const started = performance.now();
    const sent: WindowApiRequest[] = [];
    const record = awaitEventFeedFlush({
      actLastEventId: 41n,
      beforeEventId: 40n,
      clickPageNow: 1_000,
      finishedAt: new Map(),
      floorMs: 150,
      inFlight: new Set(),
      page: flushedPage(41n),
      pollMs: 1,
      sent,
      started,
      timeoutMs: 500,
      traceAfterMs: 0,
    });
    // Recorded after the call began, as the page's request watcher records them while the window
    // is held open to its floor.
    sent.push(
      { at: started + 40, request: fakeRequest("http://dispatch.test/api/v1/issues/SHAPEA-1") },
      {
        at: started + 60,
        request: fakeRequest("http://dispatch.test/api/v1/issues/SHAPEA-1/comments?limit=50"),
      },
      {
        at: started + 120,
        request: fakeRequest("http://dispatch.test/api/v1/issues/SHAPEA-1/read-marks", "PUT"),
      }
    );
    const { late_requests, window_end_ms } = await record;

    expect(window_end_ms).toBe(150);
    expect(late_requests).toEqual([
      "GET /api/v1/issues/SHAPEA-1/comments?limit=50 +60ms",
      "PUT /api/v1/issues/SHAPEA-1/read-marks +120ms",
    ]);
  });

  test("a request that starts within 150 ms after the window's end is named in after_requests alone", async () => {
    const started = performance.now();
    const sent: WindowApiRequest[] = [];
    let windowEndedMs: number | undefined;
    const record = awaitEventFeedFlush({
      actLastEventId: 41n,
      beforeEventId: 40n,
      clickPageNow: 1_000,
      finishedAt: new Map(),
      floorMs: 100,
      inFlight: new Set(),
      onWindowEnd: () => {
        windowEndedMs = performance.now() - started;
      },
      page: flushedPage(41n),
      pollMs: 1,
      sent,
      started,
      timeoutMs: 500,
      traceAfterMs: 150,
    });
    // Recorded after the call began, as the page's request watcher records them while the window
    // is held open and then traced.
    sent.push(
      {
        at: started + 90,
        request: fakeRequest("http://dispatch.test/api/v1/issues/SHAPEA-1/comments?limit=50"),
      },
      { at: started + 180, request: fakeRequest("http://dispatch.test/api/v1/issues/SHAPEA-1") },
      { at: started + 260, request: fakeRequest("http://dispatch.test/api/v1/inbox") }
    );
    const { after_requests, late_requests, window_end_ms } = await record;
    const returnedMs = performance.now() - started;

    expect(window_end_ms).toBe(100);
    expect(late_requests).toEqual(["GET /api/v1/issues/SHAPEA-1/comments?limit=50 +90ms"]);
    expect(after_requests).toEqual(["GET /api/v1/issues/SHAPEA-1 +180ms"]);
    // The window's own count (its notices) is read at its end, before the trace past it.
    expect(windowEndedMs).toBeGreaterThanOrEqual(100);
    expect(windowEndedMs).toBeLessThan(250);
    expect(returnedMs).toBeGreaterThanOrEqual(250);
  });
});

/** A read-mark write sent at `sentAt`, with whichever of its answer, event and user-state read
 *  have arrived. */
function markWrite(
  sentAt: number,
  arrived: { answeredAt?: number; eventAt?: number; userStateAnsweredAt?: number } = {}
): NonNullable<ReadMarkSnapshot["mark"]> {
  return {
    answeredAt: arrived.answeredAt ?? null,
    eventAt: arrived.eventAt ?? null,
    sentAt,
    userStateAnsweredAt: arrived.userStateAnsweredAt ?? null,
  };
}

function markSnapshot(fields: Partial<ReadMarkSnapshot> & { now: number }): ReadMarkSnapshot {
  return { dwellFiredAt: null, dwellsPending: 0, mark: null, turnsChangedAt: null, ...fields };
}

describe("readMarkSettled", () => {
  test("follows a dwell timer through its write, the write's event and the user-state read", () => {
    expect(readMarkSettled(markSnapshot({ dwellsPending: 1, now: 5_000, turnsChangedAt: 0 }))).toBe(
      null
    );
    const fired = { dwellFiredAt: 1_004, now: 1_010, turnsChangedAt: 0 };
    expect(readMarkSettled(markSnapshot(fired))).toBe(null);
    const written = { ...fired, now: 1_300 };
    expect(readMarkSettled(markSnapshot({ ...written, mark: markWrite(1_008) }))).toBe(null);
    expect(
      readMarkSettled(
        markSnapshot({ ...written, mark: markWrite(1_008, { answeredAt: 1_012, eventAt: 1_020 }) })
      )
    ).toBe(null);
    expect(
      readMarkSettled(
        markSnapshot({
          ...written,
          mark: markWrite(1_008, { answeredAt: 1_012, eventAt: 1_020, userStateAnsweredAt: 1_130 }),
        })
      )
    ).toBe("read-mark");
  });

  test("ends on the bound after the newest turn's draw when no dwell timer starts", () => {
    expect(readMarkSettled(markSnapshot({ now: 1_049, turnsChangedAt: 0 }))).toBe(null);
    expect(readMarkSettled(markSnapshot({ now: 1_050, turnsChangedAt: 0 }))).toBe("bound");
    expect(readMarkSettled(markSnapshot({ now: 0 }))).toBe("bound");
  });

  test("holds a dwell that fired without a write for the send allowance, then ends on the bound", () => {
    const fired = { dwellFiredAt: 1_004, turnsChangedAt: 0 };
    expect(readMarkSettled(markSnapshot({ ...fired, now: 1_053 }))).toBe(null);
    expect(readMarkSettled(markSnapshot({ ...fired, now: 1_054 }))).toBe("bound");
  });

  test("does not settle on a mark written before the turns last changed", () => {
    const old = markWrite(100, { answeredAt: 104, eventAt: 110, userStateAnsweredAt: 200 });
    expect(readMarkSettled(markSnapshot({ mark: old, now: 2_000, turnsChangedAt: 1_500 }))).toBe(
      null
    );
    expect(readMarkSettled(markSnapshot({ mark: old, now: 2_550, turnsChangedAt: 1_500 }))).toBe(
      "bound"
    );
  });
});

/** One look of `awaitPreparationQuiet` at the page: the read mark, the page's last `/api/` fetch
 *  and the reads in flight. */
type PreparationRead = ReadMarkSnapshot & { inFlight: number; last: number | null };

function preparationRead(
  fields: Partial<ReadMarkSnapshot> & { inFlight: number; last: number | null; now: number }
): PreparationRead {
  return { ...markSnapshot(fields), inFlight: fields.inFlight, last: fields.last };
}

/** A page whose watcher answers each of `awaitPreparationQuiet`'s looks with the next of `reads`,
 *  repeating the last; `looks()` counts the looks taken. */
function readMarkPage(reads: readonly PreparationRead[]): Page & { looks: () => number } {
  let index = 0;
  return {
    evaluate: async () => {
      const read = reads[Math.min(index, reads.length - 1)];
      index += 1;
      return read;
    },
    looks: () => index,
  } as unknown as Page & { looks: () => number };
}

describe("awaitPreparationQuiet", () => {
  test("a read or frame inside the dwell does not end the wait before the mark settles", async () => {
    // The count's notice frame refetches the issue 100 ms into the dwell; a second later the page
    // is quiet while the dwell is still pending, and only then does the mark write go out.
    const write = markWrite(1_104);
    const page = readMarkPage([
      preparationRead({ dwellsPending: 1, inFlight: 0, last: 100, now: 1_101, turnsChangedAt: 0 }),
      preparationRead({ dwellFiredAt: 1_104, inFlight: 1, last: 1_104, mark: write, now: 1_106 }),
      preparationRead({
        dwellFiredAt: 1_104,
        inFlight: 0,
        last: 1_104,
        mark: { ...write, answeredAt: 1_110, eventAt: 1_115 },
        now: 1_120,
      }),
      preparationRead({
        dwellFiredAt: 1_104,
        inFlight: 0,
        last: 1_200,
        mark: { ...write, answeredAt: 1_110, eventAt: 1_115, userStateAnsweredAt: 1_230 },
        now: 2_230,
        turnsChangedAt: 0,
      }),
    ]);
    const quiet = await awaitPreparationQuiet(page);
    expect(page.looks()).toBe(4);
    expect(quiet.reached).toBe(true);
    expect(quiet.last_fetch_to_click_ms).toBe(1_030);
    expect(quiet.read_mark).toEqual({
      answered_at: 1_110,
      dwell_fired_at: 1_104,
      ended_by: "read-mark",
      event_at: 1_115,
      sent_at: 1_104,
      turns_changed_at: 0,
      user_state_answered_at: 1_230,
    });
  });

  test("with no dwell timer, the bound after the newest turn's draw ends the wait", async () => {
    const page = readMarkPage([
      preparationRead({ inFlight: 0, last: -2_000, now: 500, turnsChangedAt: 0 }),
      preparationRead({ inFlight: 0, last: -2_000, now: 1_049, turnsChangedAt: 0 }),
      preparationRead({ inFlight: 0, last: -2_000, now: 1_050, turnsChangedAt: 0 }),
    ]);
    const quiet = await awaitPreparationQuiet(page);
    expect(page.looks()).toBe(3);
    expect(quiet.reached).toBe(true);
    expect(quiet.read_mark.ended_by).toBe("bound");
  });

  test("past the timeout it returns with the read mark as it stood", async () => {
    const page = readMarkPage([
      preparationRead({
        dwellsPending: 1,
        inFlight: 0,
        last: 0,
        now: 5_000,
        turnsChangedAt: 4_000,
      }),
    ]);
    const quiet = await awaitPreparationQuiet(page, 1_000, 40);
    expect(quiet.reached).toBe(false);
    expect(quiet.read_mark.ended_by).toBe("timeout");
    expect(quiet.read_mark.turns_changed_at).toBe(4_000);
  });

  test("records the read mark's times from the click", () => {
    const record = preparationQuietFromClick(
      {
        last_fetch_to_click_ms: 1_030,
        reached: true,
        read_mark: {
          answered_at: 1_110,
          dwell_fired_at: 1_104,
          ended_by: "read-mark",
          event_at: 1_115,
          sent_at: 1_104,
          turns_changed_at: null,
          user_state_answered_at: 1_230.456,
        },
      },
      2_300
    );
    expect(record.read_mark).toEqual({
      answered_ms: -1_190,
      dwell_fired_ms: -1_196,
      ended_by: "read-mark",
      event_ms: -1_185,
      sent_ms: -1_196,
      turns_changed_ms: null,
      user_state_answered_ms: -1_069.54,
    });
  });
});

describe("browser watcher read mark", () => {
  test("tracks the dwell timer, its write, the write's event and the user-state read after it", async () => {
    const h = await createBrowserWatcherHarness();
    const socket = h.withGlobals(() => new h.FakeWebSocket("ws://dispatch.test/ws/live"));
    h.withGlobals(() => socket.addEventListener("message", () => {}));

    const cleared = h.setTimeout(() => {}, READ_MARK_DWELL_MS);
    expect(h.readMark().dwellsPending).toBe(1);
    h.clearTimeout(cleared);
    expect(h.readMark().dwellsPending).toBe(0);

    // A user-state read before the write is not the one its event sends.
    void h.fetch("/api/v1/me/state");
    const dwell = h.setTimeout(() => {
      void h.fetch("/api/v1/me/issues/SHAPEA-1/state", {
        body: JSON.stringify({ last_read_seq: 5 }),
        method: "PUT",
      });
    }, READ_MARK_DWELL_MS);
    expect(h.readMark().dwellsPending).toBe(1);
    h.advanceNow(READ_MARK_DWELL_MS);
    await h.fireTimer(dwell);
    expect(h.readMark()).toMatchObject({
      dwellFiredAt: 2_000,
      dwellsPending: 0,
      mark: { answeredAt: null, eventAt: null, sentAt: 2_000, userStateAnsweredAt: null },
    });
    await h.settleFetch(0);
    expect(h.readMark().mark?.userStateAnsweredAt).toBe(null);

    h.advanceNow(6);
    await h.settleFetch(1);
    h.advanceNow(4);
    h.withGlobals(() => socket.emitMessage(JSON.stringify({ id: "1489", type: "event" })));
    expect(readMarkSettled(h.readMark())).toBe(null);
    h.advanceNow(100);
    void h.fetch("/api/v1/me/state");
    h.advanceNow(3);
    await h.settleFetch(2);
    expect(h.readMark().mark).toEqual({
      answeredAt: 2_006,
      eventAt: 2_010,
      sentAt: 2_000,
      userStateAnsweredAt: 2_113,
    });
    expect(readMarkSettled(h.readMark())).toBe("read-mark");
  });
});
