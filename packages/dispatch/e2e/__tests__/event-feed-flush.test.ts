import { describe, expect, test } from "bun:test";
import type { Page } from "@playwright/test";

import {
  awaitPreparationQuiet,
  type CompletedFlushBatch,
  type FlushWatcherSnapshot,
  installEventFeedFlushWatcher,
  preparationQuietFromClick,
  READ_MARK_DWELL_MS,
  type ReadMarkSnapshot,
  readMarkSettled,
} from "../event-feed-flush";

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
