import { setTimeout as sleep } from "node:timers/promises";

import type { Page, Request } from "@playwright/test";

const EVENT_FEED_FLUSH_TIMEOUT_MS = 5_000;

const EVENT_FEED_FLUSH_POLL_MS = 15;

/** One completed 100 ms event-feed batch observed by the browser watcher. `pendingTimers` is how
 *  many of the refresh scheduler's deferred drives the flush owes still wait to fire: a query the
 *  flush names that fetched less than `MIN_REFETCH_INTERVAL_MS` ago is fetched at that start plus
 *  the interval (`web/src/api/query-refresh.ts`, `driveAfter`), and that later read is still one
 *  the flush sent. `deferredDrives` counts every such drive the flush scheduled. */
export interface CompletedFlushBatch {
  readonly id: number;
  readonly maxEventId: string;
  readonly scheduledAt: number;
  readonly flushedAt: number;
  readonly flushDoneAt: number;
  readonly readsStarted: number;
  readonly lastAnswerAt: number | null;
  readonly pendingTimers?: number;
  readonly deferredDrives?: number;
  readonly drives?: readonly FlushDrive[];
}

interface FlushDrive {
  readonly scheduledAt: number;
  readonly delay: number;
  readonly firedAt: number | null;
  readonly reads: readonly string[];
}

interface MissedLiveEvent {
  readonly id: string;
  readonly at: number;
}

/** Serializable snapshot read from the browser watcher on `window.__dispatchEventFeedFlush`. */
export interface FlushWatcherSnapshot {
  readonly installed: boolean;
  readonly completedBatches: readonly CompletedFlushBatch[];
  readonly missedEvents: readonly MissedLiveEvent[];
  readonly inFlightApi: number;
  readonly pendingBatchMaxEventId: string | null;
  readonly lastDeliveredEventId: string | null;
}

interface MutableCompletedBatch {
  readonly id: number;
  readonly maxEventId: string;
  readonly scheduledAt: number;
  readonly flushedAt: number;
  readonly flushDoneAt: number;
  readsStarted: number;
  lastAnswerAt: number | null;
  pendingTimers: number;
  deferredDrives: number;
  drives: { scheduledAt: number; delay: number; firedAt: number | null; reads: string[] }[];
}

interface FlushWatcherState {
  completedBatches: MutableCompletedBatch[];
  missedEvents: MissedLiveEvent[];
  inFlightApi: number;
  pendingBatch: {
    id: number;
    maxEventId: bigint;
    scheduledAt: number;
    timerId: number;
    flushedAt: number | null;
    flushDoneAt: number | null;
    readsStarted: number;
    lastAnswerAt: number | null;
    pendingTimers: Set<number>;
    deferredDrives: number;
    drives: { scheduledAt: number; delay: number; firedAt: number | null; reads: string[] }[];
  } | null;
  lastDeliveredEventId: bigint | null;
  lastApiFetchAt: number | null;
}

interface FlushWatcherWindow extends Window {
  __dispatchEventFeedFlush?: FlushWatcherState;
}

/** The `request_window` object emitted on each `c-page:awaited-save` JSON line for today's page. */
export interface RequestWindowRecord {
  readonly act_last_event_id: string;
  readonly after_requests: readonly string[];
  readonly before_event_id: string;
  readonly flush_at_ms: number | null;
  readonly flush_deferred_drives?: number;
  readonly flush_drives?: readonly {
    readonly scheduled_at_ms: number;
    readonly delay_ms: number;
    readonly fired_at_ms: number | null;
    readonly reads: readonly string[];
  }[];
  readonly flush_end_ms: number;
  readonly flush_reads: number;
  readonly found: boolean;
  readonly last_answer_at_ms: number | null;
  readonly late_requests: readonly string[];
  readonly reason?: string;
  readonly window_end_ms: number;
}

/** Outcome of inspecting a browser watcher snapshot against `actLastEventId`. */
export type BatchMatch =
  | { readonly kind: "missed"; readonly event: MissedLiveEvent }
  | { readonly kind: "flushed"; readonly batch: CompletedFlushBatch }
  | { readonly kind: "pending" };

/** One API request observed on the Playwright Node side during the request window or the trace
 *  past its end. */
export interface WindowApiRequest {
  readonly at: number;
  readonly request: Request;
}

/** Options handed to `awaitEventFeedFlush` once the save has drawn and its write access lines have
 *  committed. */
export interface AwaitEventFeedFlushOptions {
  readonly page: Page;
  readonly beforeEventId: bigint;
  readonly actLastEventId: bigint;
  readonly clickPageNow: number;
  readonly started: number;
  readonly sent: readonly WindowApiRequest[];
  readonly inFlight: ReadonlySet<Request>;
  readonly finishedAt: ReadonlyMap<Request, number>;
  readonly timeoutMs?: number;
  readonly pollMs?: number;
  readonly floorMs?: number;
  readonly traceAfterMs?: number;
  readonly onWindowEnd?: () => void;
}

function hundredths(ms: number): number;
function hundredths(ms: number | null): number | null;
function hundredths(ms: number | null): number | null {
  return ms === null ? null : Math.round(ms * 100) / 100;
}

function flushDrives(
  batch: Pick<CompletedFlushBatch, "drives">,
  clickPageNow: number
): NonNullable<RequestWindowRecord["flush_drives"]> {
  return (batch.drives ?? []).map((drive) => ({
    delay_ms: hundredths(drive.delay),
    fired_at_ms: drive.firedAt === null ? null : hundredths(drive.firedAt - clickPageNow),
    reads: drive.reads,
    scheduled_at_ms: hundredths(drive.scheduledAt - clickPageNow),
  }));
}

const SCHEDULER_INTERVAL_MS = 1_000;

/** The request window's floor in milliseconds, which `DISPATCH_E2E_REQUEST_WINDOW_MS` can set. The
 *  default lies past the refresh scheduler's interval and past the dwell that marks the issue read
 *  (`DWELL_MS`), so a request sent on either is counted in every run. */
export function requestWindowFloorMs(value: string | undefined): number {
  if (value === undefined) return 2_500;
  const floorMs = Number(value);
  if (!/^[1-9]\d*$/.test(value) || !Number.isSafeInteger(floorMs)) {
    throw new Error(
      `DISPATCH_E2E_REQUEST_WINDOW_MS is ${JSON.stringify(value)}, not a whole number of milliseconds above 0`
    );
  }
  return floorMs;
}

/** When the click came, on this process's `performance.now()`. `started` is that clock once the page's
 *  watch stood, and the page's own clock says how long after the watch (`installedAt`) the click was
 *  (`inputAt`): Playwright first waits until it can click. */
export function clickOnTestClock(started: number, installedAt: number, inputAt: number): number {
  return started + Math.max(0, inputAt - installedAt);
}

const REQUEST_WINDOW_FLOOR_MS = requestWindowFloorMs(process.env.DISPATCH_E2E_REQUEST_WINDOW_MS);

const LATE_REQUEST_MS = 100;

const AFTER_WINDOW_TRACE_MS = 150;

const PREPARATION_QUIET_TIMEOUT_MS = 10_000;

/** The preparation's last fetch before the click, as each run's line records it. */
export interface PreparationQuiet {
  readonly last_fetch_to_click_ms: number | null;
  readonly reached: boolean;
}

/**
 * Waits until at least the scheduler's interval has passed since the page's last `/api/` fetch,
 * with none in flight, so that both servers' pages reach the click in the same state of the
 * refresh scheduler: no query the act's flush drives was fetched within a second before it. Never
 * throws: past `timeoutMs` it returns `reached: false` with the gap it measured.
 */
export async function awaitPreparationQuiet(
  page: Page,
  minMs = SCHEDULER_INTERVAL_MS,
  timeoutMs = PREPARATION_QUIET_TIMEOUT_MS
): Promise<PreparationQuiet> {
  const deadline = performance.now() + timeoutMs;
  for (;;) {
    const read = await page.evaluate(() => {
      const state = (window as FlushWatcherWindow).__dispatchEventFeedFlush;
      return {
        inFlight: state?.inFlightApi ?? 0,
        last: state?.lastApiFetchAt ?? null,
        now: performance.now(),
      };
    });
    const gap = read.last === null ? null : read.now - read.last;
    if (read.inFlight === 0 && (gap === null || gap >= minMs)) {
      return { last_fetch_to_click_ms: gap === null ? null : hundredths(gap), reached: true };
    }
    if (performance.now() >= deadline) {
      return { last_fetch_to_click_ms: gap === null ? null : hundredths(gap), reached: false };
    }
    await sleep(
      gap === null || read.inFlight > 0
        ? EVENT_FEED_FLUSH_POLL_MS
        : Math.max(EVENT_FEED_FLUSH_POLL_MS, minMs - gap)
    );
  }
}

/** Inspects `snapshot` for `actLastEventId`: reports an early miss if any missed event is at or
 *  above `actLastEventId`, otherwise returns the first completed batch whose `maxEventId` is at or
 *  above `actLastEventId`, or `pending` while neither has happened yet. */
export function selectFlushedBatch(
  snapshot: Pick<FlushWatcherSnapshot, "completedBatches" | "missedEvents">,
  actLastEventId: bigint
): BatchMatch {
  for (const missed of snapshot.missedEvents) {
    if (BigInt(missed.id) >= actLastEventId) {
      return { event: missed, kind: "missed" };
    }
  }
  for (const batch of snapshot.completedBatches) {
    if (BigInt(batch.maxEventId) >= actLastEventId) {
      return { batch, kind: "flushed" };
    }
  }
  return { kind: "pending" };
}

/** Computes `last_answer_at_ms` relative to the click once the batch has flushed and every read has
 *  answered. Takes the latest Node-side finish among requests that answered at or after the flush
 *  (or when the flush started reads), falling back to the browser fetch settle time and then to
 *  `flushAtMs`. */
export function resolveLastAnswerAtMs(params: {
  readonly batch: Pick<CompletedFlushBatch, "flushedAt" | "readsStarted" | "lastAnswerAt">;
  readonly clickPageNow: number;
  readonly started: number;
  readonly sent: readonly Pick<WindowApiRequest, "request">[];
  readonly finishedAt: ReadonlyMap<Request, number>;
}): number {
  const flushAtMs = params.batch.flushedAt - params.clickPageNow;
  let maxFinishedAfterFlush: number | null = null;
  let maxFinishedAny: number | null = null;
  for (const { request } of params.sent) {
    const ended = params.finishedAt.get(request);
    if (ended === undefined) continue;
    const relativeMs = ended - params.started;
    if (maxFinishedAny === null || relativeMs > maxFinishedAny) {
      maxFinishedAny = relativeMs;
    }
    if (
      relativeMs >= flushAtMs &&
      (maxFinishedAfterFlush === null || relativeMs > maxFinishedAfterFlush)
    ) {
      maxFinishedAfterFlush = relativeMs;
    }
  }
  if (maxFinishedAfterFlush !== null) {
    return maxFinishedAfterFlush;
  }
  if (params.batch.readsStarted > 0) {
    if (maxFinishedAny !== null) {
      return maxFinishedAny;
    }
    if (params.batch.lastAnswerAt !== null) {
      return params.batch.lastAnswerAt - params.clickPageNow;
    }
  }
  return flushAtMs;
}

/** Builds a diagnostic timeout reason naming whether the event never arrived on `/ws/live`, the
 *  batch never flushed, or an in-flight read never answered, including pending request URLs and
 *  `lastDeliveredEventId`. */
export function describeFlushTimeout(params: {
  readonly actLastEventId: bigint;
  readonly snapshot: FlushWatcherSnapshot;
  readonly matchedBatch: CompletedFlushBatch | null;
  readonly pendingUrls: readonly string[];
}): string {
  const lastDelivered = params.snapshot.lastDeliveredEventId ?? "none";
  const pendingSummary =
    params.pendingUrls.length > 0
      ? ` pending=[${params.pendingUrls.join(", ")}]`
      : params.snapshot.inFlightApi > 0
        ? ` browser_in_flight_api=${params.snapshot.inFlightApi}`
        : "";
  if (!params.snapshot.installed) {
    return `event-feed flush watcher is not installed on the page (lastDeliveredEventId=${lastDelivered})${pendingSummary}`;
  }
  if (params.matchedBatch !== null) {
    const pendingDrives = params.matchedBatch.pendingTimers ?? 0;
    if (pendingDrives > 0) {
      return `batch flushed but ${pendingDrives} deferred drive(s) never fired (lastDeliveredEventId=${lastDelivered})${pendingSummary}`;
    }
    return `in-flight read never answered after batch flush (lastDeliveredEventId=${lastDelivered})${pendingSummary}`;
  }
  const delivered =
    params.snapshot.lastDeliveredEventId !== null
      ? BigInt(params.snapshot.lastDeliveredEventId)
      : null;
  if (delivered === null || delivered < params.actLastEventId) {
    return `event ${params.actLastEventId.toString()} never arrived on /ws/live (lastDeliveredEventId=${lastDelivered})${pendingSummary}`;
  }
  return `batch holding event ${params.actLastEventId.toString()} never flushed (lastDeliveredEventId=${lastDelivered}, pendingBatchMaxEventId=${params.snapshot.pendingBatchMaxEventId ?? "none"})${pendingSummary}`;
}

/**
 * Installs the browser-side event-feed flush watcher on `page` via `page.addInitScript`.
 * Call once before the page loads any document so every load of `page` wraps
 * `WebSocket.prototype.addEventListener`, `window.setTimeout`/`window.clearTimeout`, and
 * `window.fetch` before the app bundle runs.
 */
export async function installEventFeedFlushWatcher(page: Page): Promise<void> {
  await page.addInitScript(() => {
    const w = window as FlushWatcherWindow;
    if (w.__dispatchEventFeedFlush !== undefined) return;

    type MutableBatch = NonNullable<FlushWatcherState["pendingBatch"]>;

    const state: FlushWatcherState = {
      completedBatches: [],
      inFlightApi: 0,
      lastDeliveredEventId: null,
      missedEvents: [],
      lastApiFetchAt: null,
      pendingBatch: null,
    };
    w.__dispatchEventFeedFlush = state;

    let seq = 0;
    let inLiveEventDispatch: bigint | null = null;
    let activeFlushBatch: MutableBatch | null = null;
    let inFlushSync: MutableBatch | null = null;
    let activeDrive: MutableBatch["drives"][number] | null = null;
    const ownedTimers = new Map<number, MutableBatch>();
    const FLUSH_DRIVE_MAX_DELAY_MS = 1_000;

    const syncCompleted = (batch: MutableBatch): void => {
      const completed = state.completedBatches.find((entry) => entry.id === batch.id);
      if (completed === undefined) return;
      completed.readsStarted = batch.readsStarted;
      completed.lastAnswerAt = batch.lastAnswerAt;
      completed.pendingTimers = batch.pendingTimers.size;
      completed.deferredDrives = batch.deferredDrives;
      completed.drives = batch.drives.map((drive) => ({ ...drive, reads: [...drive.reads] }));
    };

    const DECIMAL = /^\d+$/;

    const isLiveSocketUrl = (rawUrl: string): boolean => {
      try {
        return new URL(rawUrl, window.location.href).pathname === "/ws/live";
      } catch {
        return false;
      }
    };

    const parseLiveEventId = (data: unknown): bigint | null => {
      if (typeof data !== "string") return null;
      let parsed: unknown;
      try {
        parsed = JSON.parse(data);
      } catch {
        return null;
      }
      if (typeof parsed !== "object" || parsed === null) return null;
      const frame = parsed as { type?: unknown; id?: unknown };
      if (frame.type !== "event" || typeof frame.id !== "string" || !DECIMAL.test(frame.id)) {
        return null;
      }
      return BigInt(frame.id);
    };

    const rawAddEventListener = WebSocket.prototype.addEventListener;
    const rawRemoveEventListener = WebSocket.prototype.removeEventListener;
    const wrappedListeners = new WeakMap<
      WebSocket,
      WeakMap<EventListenerOrEventListenerObject, EventListener>
    >();

    WebSocket.prototype.addEventListener = function addEventListener(
      this: WebSocket,
      type: string,
      listener: EventListenerOrEventListenerObject | null,
      options?: boolean | AddEventListenerOptions
    ): void {
      if (listener === null) {
        return;
      }
      if (type !== "message" || !isLiveSocketUrl(this.url)) {
        rawAddEventListener.call(this, type, listener, options);
        return;
      }
      let perSocket = wrappedListeners.get(this);
      if (perSocket === undefined) {
        perSocket = new WeakMap();
        wrappedListeners.set(this, perSocket);
      }
      let wrapped = perSocket.get(listener);
      if (wrapped === undefined) {
        wrapped = function onLiveMessage(this: WebSocket, event: Event): void {
          const message = event as MessageEvent;
          const id = parseLiveEventId(message.data);
          if (id === null) {
            if (typeof listener === "function") {
              listener.call(this, event);
            } else {
              listener.handleEvent(event);
            }
            return;
          }
          if (state.lastDeliveredEventId === null || id > state.lastDeliveredEventId) {
            state.lastDeliveredEventId = id;
          }
          if (state.pendingBatch !== null && id > state.pendingBatch.maxEventId) {
            state.pendingBatch.maxEventId = id;
          }
          const prevDispatch = inLiveEventDispatch;
          inLiveEventDispatch = id;
          try {
            if (typeof listener === "function") {
              listener.call(this, event);
            } else {
              listener.handleEvent(event);
            }
          } finally {
            inLiveEventDispatch = prevDispatch;
          }
          if (state.pendingBatch === null) {
            state.missedEvents.push({ at: performance.now(), id: id.toString() });
          }
        };
        perSocket.set(listener, wrapped);
      }
      rawAddEventListener.call(this, type, wrapped, options);
    };

    WebSocket.prototype.removeEventListener = function removeEventListener(
      this: WebSocket,
      type: string,
      listener: EventListenerOrEventListenerObject | null,
      options?: boolean | EventListenerOptions
    ): void {
      if (listener === null) {
        return;
      }
      if (type === "message") {
        const wrapped = wrappedListeners.get(this)?.get(listener);
        if (wrapped !== undefined) {
          rawRemoveEventListener.call(this, type, wrapped, options);
          return;
        }
      }
      rawRemoveEventListener.call(this, type, listener, options);
    };

    const rawSetTimeout = window.setTimeout.bind(window);
    const rawClearTimeout = window.clearTimeout.bind(window);

    window.setTimeout = ((handler: TimerHandler, delay?: number, ...args: unknown[]): number => {
      if (
        inLiveEventDispatch !== null &&
        state.pendingBatch === null &&
        Number(delay) === 100 &&
        typeof handler === "function"
      ) {
        const batch: MutableBatch = {
          deferredDrives: 0,
          drives: [],
          flushDoneAt: null,
          flushedAt: null,
          id: ++seq,
          lastAnswerAt: null,
          maxEventId: inLiveEventDispatch,
          pendingTimers: new Set(),
          readsStarted: 0,
          scheduledAt: performance.now(),
          timerId: 0,
        };
        state.pendingBatch = batch;
        const wrappedHandler = (...cbArgs: unknown[]) => {
          if (state.pendingBatch === batch) {
            state.pendingBatch = null;
          }
          batch.flushedAt = performance.now();
          const prevActive = activeFlushBatch;
          const prevSync = inFlushSync;
          activeFlushBatch = batch;
          inFlushSync = batch;
          try {
            handler(...cbArgs);
          } finally {
            inFlushSync = prevSync;
            batch.flushDoneAt = performance.now();
            void Promise.resolve().then(() => {
              if (activeFlushBatch === batch) {
                activeFlushBatch = prevActive;
              }
              state.completedBatches.push({
                deferredDrives: batch.deferredDrives,
                drives: batch.drives.map((drive) => ({ ...drive, reads: [...drive.reads] })),
                flushDoneAt: batch.flushDoneAt ?? performance.now(),
                flushedAt: batch.flushedAt ?? performance.now(),
                id: batch.id,
                lastAnswerAt: batch.lastAnswerAt,
                maxEventId: batch.maxEventId.toString(),
                pendingTimers: batch.pendingTimers.size,
                readsStarted: batch.readsStarted,
                scheduledAt: batch.scheduledAt,
              });
            });
          }
        };
        const timerId = rawSetTimeout(wrappedHandler, delay, ...args);
        batch.timerId = Number(timerId);
        return batch.timerId;
      }
      const owner = inFlushSync;
      const wait = Number(delay ?? 0);
      if (
        owner !== null &&
        typeof handler === "function" &&
        wait > 0 &&
        wait <= FLUSH_DRIVE_MAX_DELAY_MS
      ) {
        let ownedId = 0;
        const record = {
          delay: wait,
          firedAt: null as number | null,
          reads: [] as string[],
          scheduledAt: performance.now(),
        };
        owner.drives.push(record);
        const drive = (...cbArgs: unknown[]) => {
          owner.pendingTimers.delete(ownedId);
          ownedTimers.delete(ownedId);
          record.firedAt = performance.now();
          const prevActive = activeFlushBatch;
          const prevSync = inFlushSync;
          const prevDrive = activeDrive;
          activeFlushBatch = owner;
          inFlushSync = owner;
          activeDrive = record;
          try {
            handler(...cbArgs);
          } finally {
            inFlushSync = prevSync;
            syncCompleted(owner);
            void Promise.resolve().then(() => {
              if (activeFlushBatch === owner) {
                activeFlushBatch = prevActive;
              }
              if (activeDrive === record) {
                activeDrive = prevDrive;
              }
              syncCompleted(owner);
            });
          }
        };
        ownedId = Number(rawSetTimeout(drive, delay, ...args));
        owner.pendingTimers.add(ownedId);
        owner.deferredDrives += 1;
        ownedTimers.set(ownedId, owner);
        syncCompleted(owner);
        return ownedId;
      }
      return Number(rawSetTimeout(handler, delay, ...args));
    }) as typeof window.setTimeout;

    window.clearTimeout = ((id?: number): void => {
      if (id !== undefined && state.pendingBatch?.timerId === Number(id)) {
        state.pendingBatch = null;
      }
      const owner = id === undefined ? undefined : ownedTimers.get(Number(id));
      if (owner !== undefined) {
        owner.pendingTimers.delete(Number(id));
        ownedTimers.delete(Number(id));
        syncCompleted(owner);
      }
      rawClearTimeout(id);
    }) as typeof window.clearTimeout;

    const rawFetch = window.fetch.bind(window);

    const fetchPathname = (input: RequestInfo | URL): string | null => {
      try {
        const rawUrl =
          typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
        return new URL(rawUrl, window.location.href).pathname;
      } catch {
        return null;
      }
    };

    window.fetch = ((input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
      const pathname = fetchPathname(input);
      if (pathname === null || !pathname.startsWith("/api/")) {
        return rawFetch(input, init);
      }
      state.inFlightApi += 1;
      state.lastApiFetchAt = performance.now();
      if (activeDrive !== null) {
        try {
          const url = new URL(
            typeof input === "string" ? input : input instanceof URL ? input.href : input.url,
            window.location.href
          );
          activeDrive.reads.push(`${url.pathname}${url.search}`);
        } catch {
          activeDrive.reads.push(pathname);
        }
      }
      const owner = activeFlushBatch;
      if (owner !== null) {
        owner.readsStarted += 1;
        syncCompleted(owner);
      }
      const settle = () => {
        state.inFlightApi = Math.max(0, state.inFlightApi - 1);
        if (owner !== null) {
          owner.lastAnswerAt = performance.now();
          syncCompleted(owner);
        }
      };
      try {
        const promise = rawFetch(input, init);
        return promise.then(
          (response) => {
            settle();
            return response;
          },
          (error) => {
            settle();
            throw error;
          }
        );
      } catch (error) {
        settle();
        throw error;
      }
    }) as typeof window.fetch;
  });
}

function readWatcherSnapshot(page: Page, drainMacrotask = false): Promise<FlushWatcherSnapshot> {
  return page.evaluate((drain): Promise<FlushWatcherSnapshot> | FlushWatcherSnapshot => {
    const takeSnapshot = (): FlushWatcherSnapshot => {
      const state = (window as FlushWatcherWindow).__dispatchEventFeedFlush;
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
        completedBatches: state.completedBatches.map((batch) => ({ ...batch })),
        inFlightApi: state.inFlightApi,
        installed: true,
        lastDeliveredEventId:
          state.lastDeliveredEventId === null ? null : state.lastDeliveredEventId.toString(),
        missedEvents: state.missedEvents.map((missed) => ({ ...missed })),
        pendingBatchMaxEventId:
          state.pendingBatch === null ? null : state.pendingBatch.maxEventId.toString(),
      };
    };
    if (!drain) return takeSnapshot();
    const { promise, resolve } = Promise.withResolvers<FlushWatcherSnapshot>();
    setTimeout(() => resolve(takeSnapshot()), 0);
    return promise;
  }, drainMacrotask);
}

function pendingRequestUrls(inFlight: ReadonlySet<Request>): string[] {
  return [...inFlight].map((request) => {
    const url = new URL(request.url());
    return `${request.method()} ${url.pathname}${url.search}`;
  });
}

/** A request as each run's line writes it: its method, path and query, and when it started, as
 *  `+N` ms from `started` (the click). The run's `requests` add how long its answer took. */
export function windowRequestLine({ at, request }: WindowApiRequest, started: number): string {
  const url = new URL(request.url());
  return `${request.method()} ${url.pathname}${url.search} +${Math.round(at - started)}ms`;
}

function requestsStartedWithin(
  sent: readonly WindowApiRequest[],
  started: number,
  fromMs: number,
  toMs: number
): string[] {
  return sent
    .filter(({ at }) => at - started > fromMs && at - started <= toMs)
    .map((entry) => windowRequestLine(entry, started));
}

async function holdUntil(at: number): Promise<void> {
  for (let left = at - performance.now(); left > 0; left = at - performance.now()) {
    await sleep(left);
  }
}

type FlushRecord = Omit<
  RequestWindowRecord,
  "after_requests" | "flush_end_ms" | "late_requests" | "window_end_ms"
>;

interface WindowClose {
  readonly floorMs: number;
  readonly onWindowEnd: (() => void) | undefined;
  readonly sent: readonly WindowApiRequest[];
  readonly started: number;
  readonly traceAfterMs: number;
}

async function closeWindow(
  record: FlushRecord,
  { floorMs, onWindowEnd, sent, started, traceAfterMs }: WindowClose
): Promise<RequestWindowRecord> {
  const flushEnd = performance.now() - started;
  const windowEnd = Math.max(flushEnd, floorMs);
  await holdUntil(started + windowEnd);
  onWindowEnd?.();
  await holdUntil(started + windowEnd + traceAfterMs);
  const windowEndMs = hundredths(windowEnd);
  return {
    ...record,
    after_requests: requestsStartedWithin(sent, started, windowEndMs, windowEndMs + traceAfterMs),
    flush_end_ms: hundredths(flushEnd),
    late_requests: requestsStartedWithin(sent, started, windowEndMs - LATE_REQUEST_MS, windowEndMs),
    window_end_ms: windowEndMs,
  };
}

/**
 * Holds today's request window open from the click (`started`) until the later of the flush
 * wait's end and `floorMs` after the click (default `REQUEST_WINDOW_FLOOR_MS`),
 * then keeps tracing for `traceAfterMs` (default `AFTER_WINDOW_TRACE_MS`) before it returns.
 * The flush wait ends when the event-feed 100 ms batch carrying `actLastEventId` has flushed and
 * every `/api/` read started by the click or that flush has answered, within `timeoutMs` (default
 * 5,000 ms). Never throws on timeout: returns a `RequestWindowRecord` with `found: false` and a
 * diagnostic `reason` instead, held to the same floor, so the run still emits its full
 * measurement line.
 */
export async function awaitEventFeedFlush({
  actLastEventId,
  beforeEventId,
  clickPageNow,
  finishedAt,
  floorMs = REQUEST_WINDOW_FLOOR_MS,
  inFlight,
  onWindowEnd,
  page,
  pollMs = EVENT_FEED_FLUSH_POLL_MS,
  sent,
  started,
  timeoutMs = EVENT_FEED_FLUSH_TIMEOUT_MS,
  traceAfterMs = AFTER_WINDOW_TRACE_MS,
}: AwaitEventFeedFlushOptions): Promise<RequestWindowRecord> {
  const close: WindowClose = { floorMs, onWindowEnd, sent, started, traceAfterMs };
  if (actLastEventId <= beforeEventId) {
    return closeWindow(
      {
        act_last_event_id: actLastEventId.toString(),
        before_event_id: beforeEventId.toString(),
        flush_at_ms: null,
        flush_reads: 0,
        found: false,
        last_answer_at_ms: null,
        reason: "no event appended by the save",
      },
      close
    );
  }

  const deadline = performance.now() + timeoutMs;
  let matchedBatch: CompletedFlushBatch | null = null;
  let lastSnapshot: FlushWatcherSnapshot = {
    completedBatches: [],
    inFlightApi: 0,
    installed: true,
    lastDeliveredEventId: null,
    missedEvents: [],
    pendingBatchMaxEventId: null,
  };

  while (matchedBatch === null) {
    lastSnapshot = await readWatcherSnapshot(page);
    const match = selectFlushedBatch(lastSnapshot, actLastEventId);
    if (match.kind === "missed") {
      return closeWindow(
        {
          act_last_event_id: actLastEventId.toString(),
          before_event_id: beforeEventId.toString(),
          flush_at_ms: null,
          flush_reads: 0,
          found: false,
          last_answer_at_ms: null,
          reason: "event arrived without a batch flush timer",
        },
        close
      );
    }
    if (match.kind === "flushed") {
      matchedBatch = match.batch;
      break;
    }
    if (performance.now() >= deadline) {
      return closeWindow(
        {
          act_last_event_id: actLastEventId.toString(),
          before_event_id: beforeEventId.toString(),
          flush_at_ms: null,
          flush_reads: 0,
          found: false,
          last_answer_at_ms: null,
          reason: describeFlushTimeout({
            actLastEventId,
            matchedBatch: null,
            pendingUrls: pendingRequestUrls(inFlight),
            snapshot: lastSnapshot,
          }),
        },
        close
      );
    }
    await sleep(pollMs);
  }

  let currentBatch: CompletedFlushBatch = matchedBatch;
  const matchedId = currentBatch.id;
  let drainedQuiet = false;
  for (;;) {
    const sentBeforeDrain = sent.length;
    lastSnapshot = await readWatcherSnapshot(page, true);
    currentBatch =
      lastSnapshot.completedBatches.find((entry) => entry.id === matchedId) ?? currentBatch;
    const newRequestStarted = sent.length > sentBeforeDrain;
    const drivesPending = (currentBatch.pendingTimers ?? 0) > 0;
    if (
      !newRequestStarted &&
      !drivesPending &&
      lastSnapshot.inFlightApi === 0 &&
      inFlight.size === 0
    ) {
      drainedQuiet = true;
      break;
    }
    if (performance.now() >= deadline) {
      break;
    }
    if (drivesPending || lastSnapshot.inFlightApi > 0 || inFlight.size > 0) {
      await sleep(pollMs);
    }
  }

  const flushAtMs = hundredths(currentBatch.flushedAt - clickPageNow);
  if (!drainedQuiet) {
    return closeWindow(
      {
        act_last_event_id: actLastEventId.toString(),
        before_event_id: beforeEventId.toString(),
        flush_at_ms: flushAtMs,
        flush_deferred_drives: currentBatch.deferredDrives ?? 0,
        flush_drives: flushDrives(currentBatch, clickPageNow),
        flush_reads: currentBatch.readsStarted,
        found: false,
        last_answer_at_ms: null,
        reason: describeFlushTimeout({
          actLastEventId,
          matchedBatch: currentBatch,
          pendingUrls: pendingRequestUrls(inFlight),
          snapshot: lastSnapshot,
        }),
      },
      close
    );
  }

  const lastAnswerAtMs = resolveLastAnswerAtMs({
    batch: currentBatch,
    clickPageNow,
    finishedAt,
    sent,
    started,
  });

  return closeWindow(
    {
      act_last_event_id: actLastEventId.toString(),
      before_event_id: beforeEventId.toString(),
      flush_at_ms: flushAtMs,
      flush_deferred_drives: currentBatch.deferredDrives ?? 0,
      flush_drives: flushDrives(currentBatch, clickPageNow),
      flush_reads: currentBatch.readsStarted,
      found: true,
      last_answer_at_ms: hundredths(lastAnswerAtMs),
    },
    close
  );
}
