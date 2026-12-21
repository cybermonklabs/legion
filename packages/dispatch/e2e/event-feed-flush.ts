/**
 * Browser-side watcher and Node-side waiter for the request window on today's issue page.
 * The window runs from the click until the later of two points. The first is the end of the
 * flush wait: the event feed's 100 ms batch (`web/src/api/event-feed.ts`,
 * `BATCH_WINDOW_MS = 100`) that carries the act's last event has flushed and every `/api/` read
 * that flush sent (and any earlier `/api/` read still in flight from the click) has answered. The
 * second is the floor, `REQUEST_WINDOW_FLOOR_MS` after the click. Past the window's end the waiter
 * keeps tracing for `AFTER_WINDOW_TRACE_MS`: the record names the requests that start there, and
 * the run does not count them.
 *
 * Works identically on `main`'s untouched web bundle and the head's untouched web bundle because
 * `event-feed.ts` and `live-socket.ts`'s `addEventListener("message", ...)` listener are identical
 * on both.
 */

import { setTimeout as sleep } from "node:timers/promises";

import type { Page, Request } from "@playwright/test";

/** How long `awaitEventFeedFlush` waits for the event, its 100 ms batch flush, and the flush's
 *  reads to finish before it gives up on them (`found: false`) and ends the flush wait. */
const EVENT_FEED_FLUSH_TIMEOUT_MS = 5_000;

/** How often `awaitEventFeedFlush` polls the browser watcher while waiting for the batch flush or
 *  an in-flight read to finish. */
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

/** One drive the flush deferred (`driveAfter`): when the flush scheduled it, its delay, when it
 *  fired, and the reads it started, by path and query. The read names the query it drives: the
 *  bundle is untouched, so the scheduler's own query key is not visible. */
interface FlushDrive {
  readonly scheduledAt: number;
  readonly delay: number;
  readonly firedAt: number | null;
  readonly reads: readonly string[];
}

/** One `/ws/live` event that arrived when neither an existing batch nor a newly scheduled 100 ms
 *  flush timer held it. */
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

/** Mutable form of a completed batch stored inside the browser watcher state. */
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

/** Internal mutable state kept on `window.__dispatchEventFeedFlush` inside the page. */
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
  /** When the page last started an `/api/` fetch, by its own clock. */
  lastApiFetchAt: number | null;
  /** The read mark's dwell timers (`READ_MARK_DWELL_MS`, set outside a flush) neither fired nor
   *  cleared, and when the last of them fired. */
  dwellTimers: Set<number>;
  dwellFiredAt: number | null;
  /** When the conversation's turns list last drew, gained, lost or replaced a turn. */
  turnsChangedAt: number | null;
  /** The page's last read-mark write since it loaded. */
  readMark: ReadMarkWrite | null;
}

/** The read mark's write, `PUT /api/v1/me/issues/{key}/state` with `last_read_seq`
 *  (`web/src/features/conversation/ConversationTab.tsx`), and what it sets off, by the page's own
 *  clock. */
interface ReadMarkWrite {
  sentAt: number;
  answeredAt: number | null;
  /** When the first `/ws/live` event after the write arrived: the event the write appends. */
  eventAt: number | null;
  /** When a `GET /api/v1/me/state` sent after the write answered: the read the event's flush
   *  sends. */
  userStateAnsweredAt: number | null;
}

interface FlushWatcherWindow extends Window {
  __dispatchEventFeedFlush?: FlushWatcherState;
}

/** The `request_window` object emitted on each `c-page:awaited-save` JSON line for today's page. */
export interface RequestWindowRecord {
  readonly act_last_event_id: string;
  /** Each request that started within the trace past the window's end (`AFTER_WINDOW_TRACE_MS`
   *  after `window_end_ms`), written as `late_requests` is: traced, and counted by no run. */
  readonly after_requests: readonly string[];
  readonly before_event_id: string;
  readonly flush_at_ms: number | null;
  /** The refresh scheduler's deferred drives the flush scheduled, whose reads the window waited
   *  for too. */
  readonly flush_deferred_drives?: number;
  /** Each deferred drive, in ms from the click: when the flush scheduled it, its delay, when it
   *  fired, and the reads it started. */
  readonly flush_drives?: readonly {
    readonly scheduled_at_ms: number;
    readonly delay_ms: number;
    readonly fired_at_ms: number | null;
    readonly reads: readonly string[];
  }[];
  /** When the flush wait ended, in ms from the click: the moment the flush and every
   *  read it awaited had answered, or the moment the wait for them ended (`found: false`). */
  readonly flush_end_ms: number;
  readonly flush_reads: number;
  readonly found: boolean;
  readonly last_answer_at_ms: number | null;
  /** Each request that started within the last `LATE_REQUEST_MS` up to `window_end_ms`, as the
   *  run's line writes a request (`METHOD /path?query +Nms`, in ms from the click): the run counts
   *  it, but whether a run counts it turns on where the window ends. */
  readonly late_requests: readonly string[];
  readonly reason?: string;
  /** Where the window ended, in ms from the click: the later of `flush_end_ms` and the floor
   *  (`REQUEST_WINDOW_FLOOR_MS`). The run counts the requests that start by then. */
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
  /** Browser `performance.now()` sampled right before `started`. */
  readonly clickPageNow: number;
  /** Node `performance.now()` sampled right before `prepared.save()`. */
  readonly started: number;
  /** API requests captured by `page.on("request", ...)` from the click onward. */
  readonly sent: readonly WindowApiRequest[];
  /** Currently in-flight API requests tracked via `requestfinished`/`requestfailed`. */
  readonly inFlight: ReadonlySet<Request>;
  /** Node `performance.now()` at which each finished/failed API request settled. */
  readonly finishedAt: ReadonlyMap<Request, number>;
  /** Override for tests; defaults to `EVENT_FEED_FLUSH_TIMEOUT_MS`. */
  readonly timeoutMs?: number;
  /** Override for tests; defaults to `EVENT_FEED_FLUSH_POLL_MS`. */
  readonly pollMs?: number;
  /** Override for tests; defaults to `REQUEST_WINDOW_FLOOR_MS`. */
  readonly floorMs?: number;
  /** Override for tests; defaults to `AFTER_WINDOW_TRACE_MS`. */
  readonly traceAfterMs?: number;
  /** Called once when the window ends, before the trace past its end: the caller reads there
   *  what the window counts beside its requests, such as the live socket's notices. */
  readonly onWindowEnd?: () => void;
}

/** Rounds `ms` to 0.01 ms; preserves null. */
function hundredths(ms: number): number;
function hundredths(ms: number | null): number | null;
function hundredths(ms: number | null): number | null {
  return ms === null ? null : Math.round(ms * 100) / 100;
}

/** The flush's deferred drives in ms from the click (`clickPageNow`, the page's own clock). */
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

/** The refresh scheduler's interval (`MIN_REFETCH_INTERVAL_MS` in
 *  `web/src/api/query-refresh.ts`): a flush within it of a query's last fetch defers that read. */
const SCHEDULER_INTERVAL_MS = 1_000;

/** The floor of today's request window, in ms after the click: the window ends no earlier,
 *  whenever the flush end comes. A query the act's first refresh fetched is fetched again no
 *  sooner than `SCHEDULER_INTERVAL_MS` later, on the refresh scheduler's one-second step: about
 *  1,033 to 1,104 ms after the click on both servers, a few ms either side of the flush end. The
 *  floor lies past that step, so a read the scheduler sends on it is counted in every run on both
 *  servers rather than only in the runs whose flush ended after it. */
const REQUEST_WINDOW_FLOOR_MS = 2_000;

/** How far before the window's end a request starts for the record to name it (`late_requests`):
 *  the run counts it, and a window that ended a little earlier would not. */
const LATE_REQUEST_MS = 100;

/** How long `awaitEventFeedFlush` keeps tracing past the window's end (`after_requests`): the
 *  scheduler can step again at about 2,033 to 2,104 ms after the click, so the record names a
 *  request that starts within this of the window's end, which no run counts. */
const AFTER_WINDOW_TRACE_MS = 150;

/** How long `awaitPreparationQuiet` waits for the page's preparation to fall quiet. */
const PREPARATION_QUIET_TIMEOUT_MS = 10_000;

/** The read mark's dwell (`DWELL_MS`, `web/src/features/shell/useDwell.ts`): the conversation
 *  writes the issue's read mark once its newest turn has been on screen this long. */
export const READ_MARK_DWELL_MS = 1_000;

/** How long a dwell timer that fired may take to send its write: its callback sends it through a
 *  promise and a render (`useSendMarkOnce`), a few ms after the timer. */
const READ_MARK_SEND_MS = 50;

/** What the preparation's wait reads of the page's read mark, by the page's own clock. */
export interface ReadMarkSnapshot {
  readonly now: number;
  readonly turnsChangedAt: number | null;
  readonly dwellsPending: number;
  readonly dwellFiredAt: number | null;
  readonly mark: Readonly<ReadMarkWrite> | null;
}

/** What ended the wait for the read mark: the mark written and its event and user-state read
 *  answered, or no mark due (`readMarkSettled`). */
export type ReadMarkEnd = "read-mark" | "bound";

/**
 * Whether the page's read mark has settled, or null while it has not. A dwell timer still pending,
 * or one that fired within `sendMs` with no write since, holds it: the wait follows the timer to
 * the write. A write that covers the turns' last change settles once it, its event and the
 * user-state read after it have all answered. With none, it settles `dwellMs + sendMs` after the
 * turns last changed, by when any dwell the change started is pending, fired or written; a page
 * with no turns has none to start.
 */
export function readMarkSettled(
  snapshot: ReadMarkSnapshot,
  dwellMs = READ_MARK_DWELL_MS,
  sendMs = READ_MARK_SEND_MS
): ReadMarkEnd | null {
  const { dwellFiredAt, dwellsPending, mark, now, turnsChangedAt } = snapshot;
  if (dwellsPending > 0) return null;
  const writtenSinceFire = mark !== null && (dwellFiredAt === null || mark.sentAt >= dwellFiredAt);
  if (dwellFiredAt !== null && !writtenSinceFire && now - dwellFiredAt < sendMs) return null;
  if (mark !== null && (turnsChangedAt === null || mark.sentAt >= turnsChangedAt)) {
    return mark.answeredAt !== null && mark.eventAt !== null && mark.userStateAnsweredAt !== null
      ? "read-mark"
      : null;
  }
  return turnsChangedAt === null || now - turnsChangedAt >= dwellMs + sendMs ? "bound" : null;
}

/** The read mark the preparation's wait settled on, by the page's own clock. */
interface PreparationReadMark {
  readonly ended_by: ReadMarkEnd | "timeout";
  readonly turns_changed_at: number | null;
  readonly dwell_fired_at: number | null;
  readonly sent_at: number | null;
  readonly answered_at: number | null;
  readonly event_at: number | null;
  readonly user_state_answered_at: number | null;
}

/** The preparation's last fetch and read mark before the click. */
export interface PreparationQuiet {
  /** ms from the preparation's last `/api/` fetch to the moment the wait ended, or null where
   *  the page sent none since it loaded. */
  readonly last_fetch_to_click_ms: number | null;
  /** Whether the read mark settled and the scheduler's interval passed with nothing in flight
   *  within the bound. */
  readonly reached: boolean;
  readonly read_mark: PreparationReadMark;
}

/** `PreparationQuiet` as each run's line records it: the read mark's times in ms from the click
 *  (`clickPageNow`, the page's own clock), negative before it. */
export interface PreparationQuietRecord {
  readonly last_fetch_to_click_ms: number | null;
  readonly reached: boolean;
  readonly read_mark: {
    readonly ended_by: ReadMarkEnd | "timeout";
    readonly turns_changed_ms: number | null;
    readonly dwell_fired_ms: number | null;
    readonly sent_ms: number | null;
    readonly answered_ms: number | null;
    readonly event_ms: number | null;
    readonly user_state_answered_ms: number | null;
  };
}

export function preparationQuietFromClick(
  quiet: PreparationQuiet,
  clickPageNow: number
): PreparationQuietRecord {
  const fromClick = (at: number | null) => (at === null ? null : hundredths(at - clickPageNow));
  const mark = quiet.read_mark;
  return {
    last_fetch_to_click_ms: quiet.last_fetch_to_click_ms,
    reached: quiet.reached,
    read_mark: {
      answered_ms: fromClick(mark.answered_at),
      dwell_fired_ms: fromClick(mark.dwell_fired_at),
      ended_by: mark.ended_by,
      event_ms: fromClick(mark.event_at),
      sent_ms: fromClick(mark.sent_at),
      turns_changed_ms: fromClick(mark.turns_changed_at),
      user_state_answered_ms: fromClick(mark.user_state_answered_at),
    },
  };
}

/**
 * Waits until the page's read mark has settled (`readMarkSettled`) and, at the same look, at least
 * the scheduler's interval has passed since the page's last `/api/` fetch with none in flight.
 * Both servers' pages then reach the click with the conversation's read mark and what it sets off
 * behind them, and the refresh scheduler in the same state: no query the act's flush drives was
 * fetched within a second before it. Never throws: past `timeoutMs` it returns `reached: false`
 * with the gap it measured and the read mark as it stood.
 */
export async function awaitPreparationQuiet(
  page: Page,
  minMs = SCHEDULER_INTERVAL_MS,
  timeoutMs = PREPARATION_QUIET_TIMEOUT_MS
): Promise<PreparationQuiet> {
  const deadline = performance.now() + timeoutMs;
  for (;;) {
    // Polled inside the bounded loop: the page's own clock decides whether a second has passed
    // since its last fetch and whether its read mark's dwell is done, and no settled state of the
    // page carries either.
    const read = await page.evaluate(() => {
      const state = (window as FlushWatcherWindow).__dispatchEventFeedFlush;
      return {
        dwellFiredAt: state?.dwellFiredAt ?? null,
        dwellsPending: state?.dwellTimers.size ?? 0,
        inFlight: state?.inFlightApi ?? 0,
        last: state?.lastApiFetchAt ?? null,
        mark: state?.readMark == null ? null : { ...state.readMark },
        now: performance.now(),
        turnsChangedAt: state?.turnsChangedAt ?? null,
      };
    });
    const gap = read.last === null ? null : read.now - read.last;
    const settled = readMarkSettled(read);
    const quiet = read.inFlight === 0 && (gap === null || gap >= minMs);
    const timedOut = !(settled !== null && quiet) && performance.now() >= deadline;
    if ((settled !== null && quiet) || timedOut) {
      return {
        last_fetch_to_click_ms: gap === null ? null : hundredths(gap),
        reached: !timedOut,
        read_mark: {
          answered_at: read.mark?.answeredAt ?? null,
          dwell_fired_at: read.dwellFiredAt,
          ended_by: timedOut ? "timeout" : (settled ?? "timeout"),
          event_at: read.mark?.eventAt ?? null,
          sent_at: read.mark?.sentAt ?? null,
          turns_changed_at: read.turnsChangedAt,
          user_state_answered_at: read.mark?.userStateAnsweredAt ?? null,
        },
      };
    }
    // Neither the page's last fetch nor its dwell has a Playwright event that marks its end: the
    // wait sleeps out the rest of the interval since that fetch once the read mark has settled,
    // and one poll while it has not or a read is in flight.
    await sleep(
      settled === null || gap === null || read.inFlight > 0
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
 * `window.fetch` before the app bundle runs, and watches the conversation's turns list, so the
 * preparation's wait can tell when the read mark has settled (`awaitPreparationQuiet`).
 */
export async function installEventFeedFlushWatcher(page: Page): Promise<void> {
  await page.addInitScript((dwellMs: number) => {
    const w = window as FlushWatcherWindow;
    if (w.__dispatchEventFeedFlush !== undefined) return;

    type MutableBatch = NonNullable<FlushWatcherState["pendingBatch"]>;

    const state: FlushWatcherState = {
      completedBatches: [],
      dwellFiredAt: null,
      dwellTimers: new Set(),
      inFlightApi: 0,
      lastDeliveredEventId: null,
      missedEvents: [],
      lastApiFetchAt: null,
      pendingBatch: null,
      readMark: null,
      turnsChangedAt: null,
    };
    w.__dispatchEventFeedFlush = state;

    if (typeof MutationObserver !== "undefined" && typeof document !== "undefined") {
      let seen: readonly (Element | number | null)[] = [null, 0, null, null];
      new MutationObserver(() => {
        const list = document.querySelector('[aria-label="Conversation turns"]');
        const now = [
          list,
          list?.childElementCount ?? 0,
          list?.firstElementChild ?? null,
          list?.lastElementChild ?? null,
        ];
        if (now.some((part, index) => part !== seen[index])) {
          seen = now;
          if (list !== null) state.turnsChangedAt = performance.now();
        }
      }).observe(document, { childList: true, subtree: true });
    }

    let seq = 0;
    let inLiveEventDispatch: bigint | null = null;
    let activeFlushBatch: MutableBatch | null = null;
    // The batch whose flush handler, or one of whose deferred drives, is running synchronously
    // now: a timer of at most the scheduler's interval scheduled then is a drive the flush owes.
    let inFlushSync: MutableBatch | null = null;
    // The deferred drive running now, whose reads its record names.
    let activeDrive: MutableBatch["drives"][number] | null = null;
    const ownedTimers = new Map<number, MutableBatch>();
    const FLUSH_DRIVE_MAX_DELAY_MS = 1_000;

    // Copies a batch's live counters onto its completed entry, once the flush has pushed one.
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
    // Map original listener -> wrapped listener per (socket, listener) so removeEventListener still
    // works if a caller ever removes its message handler.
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
          if (state.readMark !== null && state.readMark.eventAt === null) {
            state.readMark.eventAt = performance.now();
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
      // A drive the flush defers by the scheduler's interval (`driveAfter`): the read it starts
      // when it fires is one the flush sent, so the batch waits for it, and that read, and any
      // drive it defers again, are the batch's too.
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
      if (Number(delay) === dwellMs && typeof handler === "function") {
        let dwellId = 0;
        const dwell = (...cbArgs: unknown[]) => {
          state.dwellTimers.delete(dwellId);
          state.dwellFiredAt = performance.now();
          handler(...cbArgs);
        };
        dwellId = Number(rawSetTimeout(dwell, delay, ...args));
        state.dwellTimers.add(dwellId);
        return dwellId;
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
      if (id !== undefined) state.dwellTimers.delete(Number(id));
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
      const startedAt = performance.now();
      state.inFlightApi += 1;
      state.lastApiFetchAt = startedAt;
      const method = (
        init?.method ?? (input instanceof Request ? input.method : "GET")
      ).toUpperCase();
      const mark: ReadMarkWrite | null =
        method === "PUT" &&
        /^\/api\/v1\/me\/issues\/[^/]+\/state$/.test(pathname) &&
        typeof init?.body === "string" &&
        init.body.includes('"last_read_seq"')
          ? { answeredAt: null, eventAt: null, sentAt: startedAt, userStateAnsweredAt: null }
          : null;
      if (mark !== null) state.readMark = mark;
      const markBefore =
        method === "GET" && pathname === "/api/v1/me/state" ? state.readMark : null;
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
        if (mark !== null) mark.answeredAt = performance.now();
        if (markBefore !== null && markBefore.userStateAnsweredAt === null) {
          markBefore.userStateAnsweredAt = performance.now();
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
  }, READ_MARK_DWELL_MS);
}

/** Reads the current watcher snapshot from `page`, optionally yielding one macrotask turn
 *  (`setTimeout(..., 0)`) first so any `driveAfter(..., 0)` follow-up from a settled in-flight
 *  query runs before we read. */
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

/** Formats the URLs of requests still in flight for timeout diagnostics. */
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

/** The requests of `sent` that started after `fromMs` and at most `toMs` from `started`, as the
 *  run's line writes them. */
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

/** Holds the waiter until the Node clock reads `at`, reading it again after each sleep, since a
 *  timer may fire a fraction of a millisecond before the span it was handed. */
async function holdUntil(at: number): Promise<void> {
  for (let left = at - performance.now(); left > 0; left = at - performance.now()) {
    // This wait is the measurement and stands in for no state: the request window holds open to
    // its floor, and the trace past its end lasts its span, by definition.
    await sleep(left);
  }
}

/** What a record holds once the flush wait ends, before the window has ended. */
type FlushRecord = Omit<
  RequestWindowRecord,
  "after_requests" | "flush_end_ms" | "late_requests" | "window_end_ms"
>;

/** What `closeWindow` reads of `awaitEventFeedFlush`'s options, their defaults applied. */
interface WindowClose {
  readonly floorMs: number;
  readonly onWindowEnd: (() => void) | undefined;
  readonly sent: readonly WindowApiRequest[];
  readonly started: number;
  readonly traceAfterMs: number;
}

/** Ends the window after the flush wait, on every path that returns a record: holds it open to
 *  `floorMs` after the click where that is still ahead, calls `onWindowEnd`, keeps tracing for
 *  `traceAfterMs`, and completes `record` with both ends and the requests that started near the
 *  window's end. */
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

  // Phase 1: poll the browser watcher until the batch carrying `actLastEventId` flushes or a
  // missed event is recorded without a flush timer.
  while (matchedBatch === null) {
    // Poll the browser watcher inside a bounded loop until the batch carrying the act's last event
    // flushes or the 5 s deadline expires.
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
    // The browser event-feed batch timer flushes in the page with no Playwright event to wait on,
    // so the watcher snapshot is polled at short intervals until it completes.
    await sleep(pollMs);
  }

  // Phase 2: wait for one macrotask turn after `flushDoneAt` and for both browser-side
  // `inFlightApi === 0` and Node-side `inFlight.size === 0`, repeating the macrotask drain if a
  // new `/api/` request starts during the drain (catches `driveAfter(..., 0)` follow-ups without
  // waiting for 1,000 ms `MIN_REFETCH_INTERVAL_MS` timers).
  let currentBatch: CompletedFlushBatch = matchedBatch;
  const matchedId = currentBatch.id;
  let drainedQuiet = false;
  for (;;) {
    const sentBeforeDrain = sent.length;
    // Drain one macrotask turn in the page inside the bounded wait so a zero-delay follow-up from
    // a settled query runs before the flush wait ends.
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
    // When a follow-up request started during the drain, loop immediately if it already settled,
    // otherwise wait briefly before polling again: for in-flight reads, and for a drive the flush
    // deferred by the scheduler's interval, which fires within a second of the flush.
    if (drivesPending || lastSnapshot.inFlightApi > 0 || inFlight.size > 0) {
      // Nothing emits a single Playwright event for browser-side fetch counter and Node-side
      // in-flight set settling together, so poll at short intervals until both reach zero.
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
