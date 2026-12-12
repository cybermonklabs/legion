/**
 * The window protocol of the tab-work measure and its accounting, over one ordered log of what
 * each tab did: its requests (start, finish, bytes), its `/ws/live` sockets and every frame each
 * sent and received, and the observer's frames (`e2e/tab-work/observer.ts`). The log also holds
 * the real time each settle of the page clock waited on the tabs (`SettleTime`), which counts as
 * no work of a tab.
 *
 * THE CLOCK. The five tabs share one browser context, and Playwright's clock is the context's:
 * `context.clock` moves every page of it at once, so the measure moves it once per step, never in
 * a loop over the pages. After the load settles, the clock stands still on a grid of `SETTLE_MS`
 * steps from the moment it was paused (`ClockGrid`), and page time moves only by the measure's own
 * steps, each followed by a wait until no request of any tab is in flight, the clock still paused:
 *
 * - a jump, `context.clock.pauseAt(<grid point>)`, which fires every timer due up to that point
 *   once, at that point (Playwright's fast-forward moves each timer's due time up to it);
 * - a window's settle, `context.clock.runFor(SETTLE_MS)`, which fires each timer at its own time
 *   (the event feed's batch, then the refresh scheduler's interval), as
 *   `e2e/question-map-load.e2e.ts` does; and each of its flush steps, the same. Each such step's
 *   wall time goes into the log of every tab the measure still reads (`logSettle`), since it moves
 *   every tab's clock.
 *
 * So the measure knows, for every request a tab starts, the grid step it started in.
 *
 * TIMER READS. Every tab reads some routes on a timer of the page clock: on main the roster
 * (`AGENT_REGISTRY_POLL_MS`) and the credential list (`CREDENTIAL_POLL_INTERVAL_MS`) every 15 s,
 * and the GitHub reads every 30 s. A window's steps could catch one, which would put a timer's
 * request into an event's line and make the marker-only calibration UNKNOWN by chance. The rule
 * that keeps every window free of the timer reads the quiet step learns, deterministically:
 *
 * 1. The quiet step (5 minutes of page time with no write, the `polls` group's) runs before the
 *    first window, in single grid steps. A read that a tab sent in two or more of those steps is a
 *    timer read of that tab (`learnTimers`): its period, in grid steps, is the spacing of its
 *    requests, which a jump makes exact, since a timer that fires in a jump re-arms at the jump's
 *    end (TanStack Query re-arms a query's interval at every update of the query, and the update
 *    lands while the clock stands paused there). A read a tab sent in one of those steps only
 *    shows no period (`LearnedTimers.seenOnce`): the measure names each such read on stderr and
 *    keeps no window clear of it, so a timer slower than half the quiet step can still fall due
 *    inside a window, where its request counts as the window's.
 * 2. A timer read is next due one period after its tab's last request of that read, whether a
 *    timer or an event started that request (`afterStep`), as TanStack's re-arm makes it; a period
 *    that passed with no request of it (a hidden tab's timer ticks and fetches nothing) puts it one
 *    period on.
 * 3. A window opens only where no timer read of any tab may fall due inside the window's whole span
 *    (`WINDOW_GUARD_STEPS`: its opening step, its settle and its most flush steps). Where one may,
 *    the measure first jumps the clock to the last grid point at which any timer read due before
 *    the shortest period has passed again may fall due, so every one of them fires there, at one
 *    point, outside any window, and re-arms there. Jumping past only the timers due inside the span
 *    re-arms each group at a point of its own, and five tabs' polls, each at a phase of its own,
 *    then keep a group due inside every span.
 *    The jump's requests count under the steps between windows (`polls` lists every request of the
 *    quiet step, which holds each timer read). Then it asks again (`nextMove`).
 * 4. A timer read whose period is no longer than a window's span can never be kept out: the run is
 *    UNKNOWN, naming it, rather than measured by chance.
 *
 * THE LIVE SOCKET'S SILENCE. The page replaces a socket that has carried no frame for
 * `LIVE_SOCKET_SILENT_MS` (45 s) of its clock (`web/src/api/live-socket.ts`), while the server's
 * heartbeat comes every 15 s of real time. A step of page time may therefore take no tab further
 * than `STEP_LIMIT_STEPS` past the grid point at which it last received a frame: where a step
 * would, the measure first waits, the clock paused, for a real heartbeat on every tab
 * (`nextMove` answers `heartbeat`), which the page stamps with the paused time, and splits a longer
 * jump into parts with a heartbeat between them. So no step of the measure replaces a socket, marks
 * a gap, or starts the reads a reconnect starts.
 *
 * SUBSCRIPTIONS. What a tab will be sent is read per open socket (`subscriptionsOf`): a subscribe
 * adds its view under its `sub`, an unsubscribe, an `ended` or an `error` for that `sub` takes it
 * out, and a socket's close takes all of its views with it, since a view dies with its socket and
 * no unsubscribe is sent for it. A tab receives the class event's frame when one of its open
 * sockets holds the events view and was sent its `events_start`. A view of a kind that
 * `packages/contracts/src/dispatch-api-live.ts` does not name is UNKNOWN for the page: the measure
 * cannot tell which events reach it.
 *
 * THE OPEN. A window holds exactly one event of its class, so no event committed before it opens
 * may reach the observer inside it: the frame of such an event still reaches the tabs inside the
 * window, and every request it starts would count as the class's. Just before a window opens, the
 * measure reads `event_head` from `GET /auth/whoami`, the id at or below which every event is
 * final, and opens the window only once the observer has received every event at or below it
 * (`windowOpen`). An event at or below the head that the observer received after the clock last
 * flushed may have reached a tab after the clock ran, and the clock stands paused, so its refreshes
 * would start inside the window: the measure first runs the flush for it, places the window again
 * and reads the head again, at most `MAX_OPEN_FLUSHES` times. The wait is bounded by the marker's
 * (`SILENCE_WAITS.marker`, `e2e/tab-work/bounds.ts`), and a bound that passes makes the window
 * UNKNOWN, naming the first event the observer did not receive, or that the head could not be read.
 * The window's events begin at the observer's first event above the head read just before the
 * open (`observedFromHead`): each such event was committed after that read, so it is in the window
 * and is judged as the window's events are, even where the observer received it before the clock
 * step that opens the window. Where the head could not be read or the wait passed its bound, the
 * window's events begin where the observer stands once that clock step is done.
 */

import type { EventType, LiveView } from "@legion/contracts";

import {
  BATCH_WINDOW_MS,
  LIVE_SOCKET_SILENT_MS,
  MIN_REFETCH_INTERVAL_MS,
} from "../../web/src/api/timing";
import { isLiveSocketUrl } from "../live-socket-watch";
import { isTabWorkPage, type TabWorkPage } from "./pages";
import { plainObject, type RequestKind, readKey, requestKind } from "./reads";

/** The page time after a class event's frame by which every refresh it asks for has started: the
 *  feed's batch window, the refresh scheduler's interval between two fetches of one query, and 1.
 *  It is one grid step of the clock. */
export const SETTLE_MS = BATCH_WINDOW_MS + MIN_REFETCH_INTERVAL_MS + 1;

/** The most flush steps a window takes after its settle before it is UNKNOWN for not settling: a
 *  flush step starts a read that another read's answer asked for, and a chain of reads longer than
 *  this is no refresh of one event. A page that writes its own read state answers the event with a
 *  write of its own, whose `user_state.updated` frame reaches it in real time and asks for a refetch
 *  at the next step: the issue page does it twice, so one round of that chain can take two flush
 *  steps of its own. The bound leaves room for both rounds and stays under every poll's period. */
export const MAX_FLUSH_STEPS = 6;

/** The grid steps a window's span may cover from the point it opens at: the opening step, the
 *  settle, and every flush step it may take. */
export const WINDOW_GUARD_STEPS = 2 + MAX_FLUSH_STEPS;

/** The page time a step keeps clear of the silence bound. The measure waits for a real heartbeat
 *  before any step that would pass the bound, so a step only has to stay under it by the time a
 *  frame takes to reach the page and be stamped with its paused clock; 10 s is two thirds of the
 *  server's heartbeat interval. */
export const SILENCE_MARGIN_MS = 10_000;

/** The most grid steps a tab's clock may stand past the point at which it last received a frame. */
export const STEP_LIMIT_STEPS = Math.floor((LIVE_SOCKET_SILENT_MS - SILENCE_MARGIN_MS) / SETTLE_MS);

/** The quiet step's span in grid steps: 5 minutes of page time. */
export const QUIET_STEPS = Math.ceil((5 * 60_000) / SETTLE_MS);

/** The grid the paused clock stands on: the page time it was paused at after the load, and the
 *  page time of each later step's end. */
export interface ClockGrid {
  /** The page time, in ms since the epoch, at grid point 0. */
  readonly originMs: number;
}

/** The page time of grid point `index`: what `pauseAt` takes to stand the clock there. */
export function gridTime(grid: ClockGrid, index: number): number {
  return grid.originMs + index * SETTLE_MS;
}

/** A read one tab sends on a timer of the page clock, as the quiet step showed it. */
export interface TimerRead {
  readonly page: TabWorkPage;
  /** The read's key (`readKey`). */
  readonly key: string;
  /** The fewest and the most grid steps between two of its requests in the quiet step. */
  readonly minSteps: number;
  readonly maxSteps: number;
  /** The first and the last grid point at which it may next fall due. */
  readonly dueFrom: number;
  readonly dueTo: number;
}

/** One request a tab started in a step of the clock, by its read's key. */
export interface StepRequest {
  readonly page: TabWorkPage;
  readonly key: string;
}

/** One request of the quiet step: the grid point of the step it started in. */
export interface QuietRequest extends StepRequest {
  readonly index: number;
}

/** What the quiet step shows of the timers: each read sent in two or more of its steps, as a
 *  timer read, and each sent in one step only, whose period is longer than half the step and
 *  which no window can be kept clear of by its schedule. */
export interface LearnedTimers {
  readonly timers: readonly TimerRead[];
  readonly seenOnce: readonly QuietRequest[];
}

/** The timer reads of the quiet step's requests `requests`, each of which started in the grid
 *  step that ends at its `index`; the quiet step ended at grid point `endIndex`, past which each
 *  timer read's next due span is put. */
export function learnTimers(requests: readonly QuietRequest[], endIndex: number): LearnedTimers {
  const byRead = new Map<string, QuietRequest[]>();
  for (const request of requests) {
    const id = `${request.page} ${request.key}`;
    byRead.set(id, [...(byRead.get(id) ?? []), request]);
  }
  const timers: TimerRead[] = [];
  const seenOnce: QuietRequest[] = [];
  for (const sent of byRead.values()) {
    const indices = [...new Set(sent.map((request) => request.index))].sort((a, b) => a - b);
    const [first] = sent;
    const last = indices.at(-1);
    if (first === undefined || last === undefined) continue;
    if (indices.length < 2) {
      seenOnce.push(first);
      continue;
    }
    const spacings = indices.slice(1).map((index, at) => index - (indices[at] ?? index));
    // A fixed period of real time falls between two grid steps, so its spacings differ by at most
    // one step; a longer spacing is a tick the timer skipped (its query was fetching already), and
    // read as the period it would widen every due span the rule rolls on until no window fits.
    const minSteps = Math.min(...spacings);
    const maxSteps = Math.min(Math.max(...spacings), minSteps + 1);
    timers.push({
      dueFrom: last + minSteps,
      dueTo: last + maxSteps,
      key: first.key,
      maxSteps,
      minSteps,
      page: first.page,
    });
  }
  return {
    seenOnce,
    timers: afterStep(timers, { fromIndex: endIndex, jump: true, requests: [], toIndex: endIndex }),
  };
}

/** One step of the clock, as the measure took it: the grid points it went from and to, whether
 *  it was a jump (`pauseAt`, which fires each due timer at its end) or a window's steps, and every
 *  request a tab started in it. */
export interface ClockStep {
  readonly fromIndex: number;
  readonly toIndex: number;
  readonly jump: boolean;
  readonly requests: readonly StepRequest[];
}

/** Each timer read after `step` (rule 2): one that a tab requested in the step is due one period
 *  after the step's request, which re-armed it, and one whose whole due span the step passed with
 *  no request of it is due one period on. */
export function afterStep(timers: readonly TimerRead[], step: ClockStep): TimerRead[] {
  return timers.map((timer) => {
    const requested = step.requests.some(
      (request) => request.page === timer.page && request.key === timer.key
    );
    if (requested) {
      // A jump's requests start and finish at its end, the clock paused; a window's anywhere in it.
      const from = step.jump ? step.toIndex : step.fromIndex;
      return { ...timer, dueFrom: from + timer.minSteps, dueTo: step.toIndex + timer.maxSteps };
    }
    let { dueFrom, dueTo } = timer;
    while (dueTo <= step.toIndex) {
      dueFrom += timer.minSteps;
      dueTo += timer.maxSteps;
    }
    return { ...timer, dueFrom: Math.max(dueFrom, step.toIndex + 1), dueTo };
  });
}

/** Where the clock stands and when each tab last received a frame, by grid point. */
export interface ClockState {
  readonly index: number;
  readonly lastFrameIndex: Readonly<Record<string, number>>;
}

/** What the measure does next before it opens a window (rules 3 and 4, and the silence bound). */
export type ClockMove =
  /** Open the window at the point the clock stands on. */
  | { readonly move: "open" }
  /** `pauseAt` grid point `toIndex`, then wait until no request is in flight. */
  | { readonly move: "jump"; readonly toIndex: number }
  /** Wait, the clock paused, until every tab has received a heartbeat. */
  | { readonly move: "heartbeat" }
  /** No window can be kept clear of `timer`: the run is UNKNOWN. */
  | { readonly move: "refuse"; readonly timer: TimerRead };

/** The next move before a window, from `clock` and the timer reads `timers`. */
export function nextMove(clock: ClockState, timers: readonly TimerRead[]): ClockMove {
  const frames = Object.values(clock.lastFrameIndex);
  const lastFrame = frames.length === 0 ? clock.index : Math.min(...frames);
  const due = timers.filter((timer) => timer.dueFrom <= clock.index + WINDOW_GUARD_STEPS);
  const unkept = due.find((timer) => timer.minSteps <= WINDOW_GUARD_STEPS);
  if (unkept !== undefined) return { move: "refuse", timer: unkept };
  const horizon = clock.index + WINDOW_GUARD_STEPS + Math.min(...timers.map((t) => t.minSteps));
  const target =
    due.length === 0
      ? undefined
      : Math.max(...timers.filter((timer) => timer.dueFrom <= horizon).map((t) => t.dueTo));
  const reach = target ?? clock.index + WINDOW_GUARD_STEPS;
  if (reach - lastFrame <= STEP_LIMIT_STEPS) {
    return target === undefined ? { move: "open" } : { move: "jump", toIndex: target };
  }
  if (lastFrame < clock.index) return { move: "heartbeat" };
  // A heartbeat at this point already: the jump goes as far as the bound lets it, in parts.
  return { move: "jump", toIndex: lastFrame + STEP_LIMIT_STEPS };
}

/** The next move of a span of single grid steps with no window (the quiet step): one step on, or
 *  first a heartbeat where that step would pass the silence bound. */
export function nextQuietMove(clock: ClockState): ClockMove {
  const frames = Object.values(clock.lastFrameIndex);
  const lastFrame = frames.length === 0 ? clock.index : Math.min(...frames);
  return clock.index + 1 - lastFrame > STEP_LIMIT_STEPS
    ? { move: "heartbeat" }
    : { move: "jump", toIndex: clock.index + 1 };
}

// ---------------------------------------------------------------------------------------------
// Frames

/** An event as a frame carries it, by the fields the measure reads. */
export interface EventReading {
  readonly eventId: string;
  readonly eventType: string;
  readonly issueKey: string | null;
  readonly projectKey: string | null;
  readonly artifactId: string | null;
  readonly payload: unknown;
  /** The actor's id (a login for a person, a session id for an agent), where the frame names one. */
  readonly actorId?: string | null;
}

/** A frame Dispatch sent on `/ws/live`, by what the measure reads of it. */
export type ServerFrameReading =
  | {
      readonly type: "events_start";
      readonly sub: string;
      readonly since: string;
      readonly replayComplete: boolean;
    }
  | { readonly type: "event"; readonly sub: string; readonly event: EventReading }
  | { readonly type: "agent"; readonly sub: string; readonly agentEvent: string }
  | { readonly type: "ended"; readonly sub: string; readonly reason: string }
  | { readonly type: "error"; readonly sub: string | null; readonly code: string }
  | { readonly type: "snapshot" | "delta"; readonly sub: string }
  | { readonly type: "freshness" }
  | { readonly type: "heartbeat" }
  | { readonly type: "unreadable"; readonly frameText: string };

/** A frame a page sent on `/ws/live`. */
export type ClientFrameReading =
  | { readonly type: "subscribe"; readonly sub: string; readonly viewKind: string }
  | { readonly type: "unsubscribe"; readonly sub: string }
  | { readonly type: "unreadable"; readonly frameText: string };

function parsed(text: string): Readonly<Record<string, unknown>> | undefined {
  try {
    return plainObject(JSON.parse(text));
  } catch {
    return undefined;
  }
}

const textOf = (value: unknown): string | undefined =>
  typeof value === "string" ? value : undefined;
const idOf = (value: unknown): string | undefined =>
  typeof value === "string" ? value : typeof value === "number" ? String(value) : undefined;

/** The event a frame or the observer carries, or undefined for a value that is none. */
export function eventReading(value: unknown): EventReading | undefined {
  const event = plainObject(value);
  const eventId = idOf(event?.id);
  const eventType = textOf(event?.type);
  if (event === undefined || eventId === undefined || eventType === undefined) return undefined;
  return {
    actorId: textOf(plainObject(event.actor)?.id) ?? null,
    artifactId: textOf(event.artifact_id) ?? null,
    eventId,
    eventType,
    issueKey: textOf(event.issue_key) ?? null,
    payload: event.payload,
    projectKey: textOf(event.project) ?? null,
  };
}

/** What a frame Dispatch sent reads as: `unreadable` for one that is no frame of the contract's
 *  `LiveServerFrame`. */
export function serverFrame(text: string): ServerFrameReading {
  const frame = parsed(text);
  const sub = textOf(frame?.sub);
  const unreadable = { frameText: text, type: "unreadable" } as const;
  switch (frame?.type) {
    case "events_start": {
      const since = textOf(frame.since);
      if (sub === undefined || since === undefined) return unreadable;
      return { replayComplete: frame.replay_complete === true, since, sub, type: "events_start" };
    }
    case "event": {
      const event = eventReading(frame.event);
      return sub === undefined || event === undefined ? unreadable : { event, sub, type: "event" };
    }
    case "agent": {
      const agentEvent = textOf(frame.event);
      return sub === undefined || agentEvent === undefined
        ? unreadable
        : { agentEvent, sub, type: "agent" };
    }
    case "ended":
      return sub === undefined
        ? unreadable
        : { reason: textOf(frame.reason) ?? "", sub, type: "ended" };
    case "error": {
      const code = textOf(frame.code);
      return code === undefined ? unreadable : { code, sub: sub ?? null, type: "error" };
    }
    case "snapshot":
    case "delta":
      return sub === undefined ? unreadable : { sub, type: frame.type };
    case "freshness":
      return { type: "freshness" };
    case "heartbeat":
      return { type: "heartbeat" };
    default:
      return unreadable;
  }
}

/** What a frame a page sent reads as: `unreadable` for one that is no `LiveClientFrame`. */
export function clientFrame(text: string): ClientFrameReading {
  const frame = parsed(text);
  const sub = textOf(frame?.sub);
  const view = plainObject(frame?.view);
  const viewKind = textOf(view?.kind);
  if (frame?.type === "subscribe" && sub !== undefined && viewKind !== undefined) {
    return { sub, type: "subscribe", viewKind };
  }
  if (frame?.type === "unsubscribe" && sub !== undefined) return { sub, type: "unsubscribe" };
  return { frameText: text, type: "unreadable" };
}

/** Every view kind `packages/contracts/src/dispatch-api-live.ts` names: a kind added there and
 *  not here fails the type check. */
const VIEW_KINDS: { readonly [K in LiveView["kind"]]: true } = {
  agent: true,
  events: true,
  legion: true,
  legion_issue: true,
  measures: true,
  pipeline: true,
  timeline: true,
};

/** Whether the measure can place a view of `kind`: a kind the contract names. */
export function isPlaceableView(kind: string): boolean {
  return Object.hasOwn(VIEW_KINDS, kind);
}

/** Whether a tab sent a write to Dispatch in the window that opened at log position `openedSeq`:
 *  a write the log holds, or a write of a tab that went silent, which the log keeps out and
 *  `silentWrites` holds by the log position it fell at. A tab that is busy can go silent and still
 *  write its read state after, so its write counts here. */
export function tabWroteSince(
  log: readonly TabLogEntry[],
  silentWrites: readonly number[],
  openedSeq: number,
  origin: string
): boolean {
  return (
    silentWrites.some((seq) => seq >= openedSeq) ||
    log
      .slice(openedSeq)
      .some(
        (entry) =>
          entry.entry === "request" &&
          entry.method !== "GET" &&
          requestKind(new URL(entry.url), origin) === "dispatch"
      )
  );
}

/** The events between the write and the marker that are no tab's own work: the first event of the
 *  class, and every event that the reader is not the actor of or that no tab's write in the window
 *  can explain. A measured tab can write its own read state as the class event's frame reaches
 *  it, before the marker, and that write's event is the tab's work, not a second event. */
export function withoutOwnWrites(
  between: readonly EventReading[],
  classType: string | null,
  reader: string,
  tabWrote: boolean
): EventReading[] {
  const firstOfClass = between.find((event) => event.eventType === classType);
  return between.filter((event) => event === firstOfClass || event.actorId !== reader || !tabWrote);
}

// ---------------------------------------------------------------------------------------------
// The log

/** How one settle of the page clock waited on the tabs: its clock call `what`, how the wait ended,
 *  and `waitedMs`, the real time it waited, read on the clock and from the start that the call's
 *  bound reads (`boundedTabCall`, `e2e/tab-work/orchestration.ts`). A call that answered, with its
 *  value (`returned`) or with its failure (`failed`), waited until its answer, past a bound at
 *  which a tab that answered no probe was lost included. A call whose bound passed with every open
 *  tab answering a probe is waited on no more (`unanswered`): it waited until that bound. */
export interface SettleTime {
  readonly what: string;
  readonly ended: "returned" | "failed" | "unanswered";
  readonly waitedMs: number;
}

/** One thing a tab did, or a settle of the page clock that waited on it, in the order the measure
 *  saw it (`seq`). */
export type TabLogEntry =
  | {
      readonly seq: number;
      readonly page: TabWorkPage;
      readonly entry: "request";
      readonly requestId: number;
      readonly method: string;
      readonly url: string;
      /** The request's headers, which the server read of a shown read sends two of again. */
      readonly requestHeaders: Readonly<Record<string, string>>;
    }
  | {
      readonly seq: number;
      readonly page: TabWorkPage;
      readonly entry: "finished";
      readonly requestId: number;
      /** `(await request.sizes()).responseBodySize`, of a failed request as of any other; null
       *  where the size could not be read, which leaves the request's bytes UNKNOWN
       *  (`accountSpan`). */
      readonly responseBytes: number | null;
      readonly failed: boolean;
    }
  | {
      readonly seq: number;
      readonly page: TabWorkPage;
      readonly entry: "socket-opened" | "socket-closed";
      readonly socket: number;
      readonly url: string;
    }
  | {
      readonly seq: number;
      readonly page: TabWorkPage;
      readonly entry: "frame-sent" | "frame-received";
      readonly socket: number;
      readonly frameText: string;
    }
  | ({
      readonly seq: number;
      readonly page: TabWorkPage;
      readonly entry: "settle";
    } & SettleTime);

/** Writes `settle` into the log of each of `pages`, the tabs the measure still reads, each entry at
 *  its own place: one settle moves the clock of every tab of the context. */
export function logSettle(
  log: TabLogEntry[],
  pages: readonly TabWorkPage[],
  settle: SettleTime
): void {
  for (const page of pages) log.push({ ...settle, entry: "settle", page, seq: log.length });
}

/** Whether a socket's address is a tab's one live socket (`e2e/live-socket-watch.ts`). */
export function isLiveSocketAddress(url: string): boolean {
  return isLiveSocketUrl(new URL(url));
}

/** Whether a socket's address is a document socket. */
export function isDocSocketAddress(url: string): boolean {
  return new URL(url).pathname === "/ws/doc";
}

/** One view a socket holds, and whether its events view was sent its `events_start`. */
export interface HeldView {
  readonly viewKind: string;
  readonly started: boolean;
}

/** What one tab's open live sockets hold after the entries of `log` before `toSeq` (exclusive, as
 *  `accountSpan`'s end is), by socket and by `sub`. */
export function subscriptionsOf(
  log: readonly TabLogEntry[],
  page: TabWorkPage,
  toSeq = Number.POSITIVE_INFINITY
): Map<number, Map<string, HeldView>> {
  const sockets = new Map<number, Map<string, HeldView>>();
  for (const entry of log) {
    // The log is in `seq` order: nothing after the first entry past the span is in it.
    if (entry.seq >= toSeq) break;
    if (entry.page !== page) continue;
    if (entry.entry === "request" || entry.entry === "finished" || entry.entry === "settle")
      continue;
    if (entry.entry === "socket-opened") {
      if (isLiveSocketAddress(entry.url)) sockets.set(entry.socket, new Map());
      continue;
    }
    const held = sockets.get(entry.socket);
    if (held === undefined) continue;
    if (entry.entry === "socket-closed") {
      // A view dies with its socket, and no unsubscribe is sent for it.
      sockets.delete(entry.socket);
    } else if (entry.entry === "frame-sent") {
      const frame = clientFrame(entry.frameText);
      if (frame.type === "subscribe")
        held.set(frame.sub, { started: false, viewKind: frame.viewKind });
      else if (frame.type === "unsubscribe") held.delete(frame.sub);
    } else if (entry.entry === "frame-received") {
      const frame = serverFrame(entry.frameText);
      if (frame.type === "events_start") {
        const view = held.get(frame.sub);
        if (view !== undefined) held.set(frame.sub, { ...view, started: true });
      } else if (frame.type === "ended") {
        held.delete(frame.sub);
      } else if (frame.type === "error" && frame.sub !== null) {
        held.delete(frame.sub);
      }
    }
  }
  return sockets;
}

/** Whether the tab will be sent the next event: an open socket of it holds the events view and was
 *  sent that view's `events_start`. */
export function receivesEvents(held: ReadonlyMap<number, ReadonlyMap<string, HeldView>>): boolean {
  return [...held.values()].some((views) =>
    [...views.values()].some((view) => view.viewKind === "events" && view.started)
  );
}

/** What a tab holds of the live socket: its view subscriptions and, among them, its agent streams. */
export function heldCounts(held: ReadonlyMap<number, ReadonlyMap<string, HeldView>>): {
  readonly views: number;
  readonly agentStreams: number;
} {
  const views = [...held.values()].flatMap((byView) => [...byView.values()]);
  return {
    agentStreams: views.filter((view) => view.viewKind === "agent").length,
    views: views.length,
  };
}

/** One read a tab sent in a span of the log: its key, its kind, how many requests, their bytes. */
export interface SpanRead {
  readonly key: string;
  readonly kind: RequestKind;
  readonly pathWithQuery: string;
  readonly requests: number;
  /** The bytes of the requests whose response size the log holds. */
  readonly bytes: number;
  /** How many of the requests have no response size in the log, whose bytes are UNKNOWN rather
   *  than 0: absent where every request has one. */
  readonly unknownSizes?: number;
  /** The headers of the read's first request in the span. */
  readonly requestHeaders: Readonly<Record<string, string>>;
}

/** What one tab did in a span of the log: each read it requested, every frame it received, and
 *  each event among them. */
export interface SpanAccount {
  readonly page: TabWorkPage;
  readonly reads: readonly SpanRead[];
  readonly framesReceived: number;
  readonly events: readonly EventReading[];
}

/** The index of the first entry of `log`, which is in `seq` order, at `seq` or past it. */
function firstAtOrPast(log: readonly TabLogEntry[], seq: number): number {
  let low = 0;
  let high = log.length;
  while (low < high) {
    const middle = (low + high) >>> 1;
    if ((log[middle]?.seq ?? seq) < seq) low = middle + 1;
    else high = middle;
  }
  return low;
}

/** What `page` did in the log from `fromSeq` (inclusive) to `toSeq` (exclusive), the requests by
 *  the read they started, against the app's origin `origin`. A request that started in the span
 *  counts in it, wherever it finished. A request finishes after it starts, so no entry before the
 *  span counts in it, and the walk starts at `fromSeq`. A request the log holds no end of, or whose
 *  response size could not be read, adds no byte: it counts in its read's `unknownSizes`. A settle
 *  of the page clock is no work of the tab, so it counts here in nothing (`settlesOf`). */
export function accountSpan(
  log: readonly TabLogEntry[],
  page: TabWorkPage,
  fromSeq: number,
  toSeq: number,
  origin: string
): SpanAccount {
  const started = new Map<number, string>();
  const reads = new Map<string, { -readonly [K in keyof SpanRead]: SpanRead[K] }>();
  const bytes = new Map<number, number | null>();
  const events: EventReading[] = [];
  let framesReceived = 0;
  for (let at = firstAtOrPast(log, fromSeq); at < log.length; at += 1) {
    const entry = log[at];
    if (entry === undefined || entry.page !== page) continue;
    if (entry.entry === "finished") {
      bytes.set(entry.requestId, entry.responseBytes);
      continue;
    }
    if (entry.seq >= toSeq) continue;
    if (entry.entry === "request") {
      const url = new URL(entry.url);
      const kind = requestKind(url, origin);
      if (kind === "socket" || kind === "elsewhere" || kind === "page") continue;
      const key = readKey(entry.method, url);
      started.set(entry.requestId, key);
      const read = reads.get(key);
      if (read === undefined) {
        reads.set(key, {
          bytes: 0,
          key,
          kind,
          pathWithQuery: `${url.pathname}${url.search}`,
          requestHeaders: entry.requestHeaders,
          requests: 1,
        });
      } else read.requests += 1;
    } else if (entry.entry === "frame-received") {
      framesReceived += 1;
      const frame = serverFrame(entry.frameText);
      if (frame.type === "event") events.push(frame.event);
    }
  }
  for (const [requestId, key] of started) {
    const read = reads.get(key);
    if (read === undefined) continue;
    const size = bytes.get(requestId);
    if (size === undefined || size === null) read.unknownSizes = (read.unknownSizes ?? 0) + 1;
    else read.bytes += size;
  }
  return {
    events,
    framesReceived,
    page,
    reads: [...reads.values()].sort((a, b) => a.key.localeCompare(b.key)),
  };
}

/** Each settle of the page clock the log holds for `page` from `fromSeq` (inclusive) to `toSeq`
 *  (exclusive), in the order the settles ran. */
export function settlesOf(
  log: readonly TabLogEntry[],
  page: TabWorkPage,
  fromSeq: number,
  toSeq: number
): SettleTime[] {
  const settles: SettleTime[] = [];
  for (let at = firstAtOrPast(log, fromSeq); at < log.length; at += 1) {
    const entry = log[at];
    if (entry === undefined || entry.seq >= toSeq) break;
    if (entry.entry !== "settle" || entry.page !== page) continue;
    settles.push({ ended: entry.ended, waitedMs: entry.waitedMs, what: entry.what });
  }
  return settles;
}

// ---------------------------------------------------------------------------------------------
// The open

/** The most flushes the measure runs before one window opens, for events that reached the
 *  observer after the clock last flushed (`windowOpen`): a late event's refreshes can start a tab's
 *  own write, whose event can come late in turn, and the refreshes of that one start no write. The
 *  bound leaves one round past that; a window that needs more is UNKNOWN. */
export const MAX_OPEN_FLUSHES = 3;

/** What the observer holds as a window is about to open: the id its events view first started
 *  after, every event it has received since, in id order (`e2e/tab-work/observer.ts`), and how
 *  many of those it had received as the clock last flushed. */
export interface ObserverHolding {
  readonly startedAfter: bigint;
  readonly events: readonly EventReading[];
  readonly flushedThrough: number;
}

/** What the measure does before a window opens. */
export type WindowOpen =
  /** Every event at or below the head reached the observer before the clock last flushed: open. */
  | { readonly open: "ready" }
  /** The observer has not received the event `eventId`, at or below the head: wait for it. */
  | { readonly open: "wait"; readonly eventId: string }
  /** Each event of `late` is at or below the head and reached the observer after the clock last
   *  flushed, so the tabs may not have done its work: flush, place the window again, read the head
   *  again and ask again. */
  | { readonly open: "flush"; readonly late: readonly EventReading[] };

/** Whether a window may open over `head`, the `event_head` that `GET /auth/whoami` answered just
 *  before it (every event at or below it is final), and what the observer holds (`held`). The
 *  events view sends every event in id order, so the observer has received every event at or
 *  below the head once it holds one at or above it, or where the head is at or below the id it
 *  started after; until then, the first id it has not received is the one after the newest it
 *  holds. Ids compare as integers, never as text. */
export function windowOpen(head: bigint, held: ObserverHolding): WindowOpen {
  const newest = held.events.at(-1);
  const through = newest === undefined ? held.startedAfter : BigInt(newest.eventId);
  if (through < head) return { eventId: String(through + 1n), open: "wait" };
  const late = held.events
    .slice(held.flushedThrough)
    .filter((event) => BigInt(event.eventId) <= head);
  return late.length === 0 ? { open: "ready" } : { late, open: "flush" };
}

/** Where a window that opened over `head` begins in the observer's events `events`: at its first
 *  event above the head, or at their end where it holds none. A window opens only once the
 *  observer holds every event at or below the head (`windowOpen`), and the events view sends
 *  events in id order, so every event from there on was committed after the head was read. */
export function observedFromHead(events: readonly EventReading[], head: bigint): number {
  let from = events.length;
  for (; from > 0; from -= 1) {
    const event = events[from - 1];
    if (event === undefined || BigInt(event.eventId) <= head) break;
  }
  return from;
}

// ---------------------------------------------------------------------------------------------
// The window

export type WindowPhase =
  | "settled"
  | "opened"
  | "written"
  | "marker-written"
  | "marker-seen"
  | "class-seen"
  | "flushed"
  | "judged";

/** Something a window could not count, and what it is UNKNOWN for: its class, one page's line of
 *  it, or the whole run. */
export interface WindowUnknown {
  readonly scope: "class" | "page" | "run";
  readonly page: TabWorkPage | null;
  readonly why: string;
}

/** One window's state: its class (null for the calibration, the marker alone), the project M the
 *  marker must be on, the marker's event id once written, the class event once seen, what it is
 *  UNKNOWN for, and the tabs it still waits on for the class event's frame. */
export interface WindowState {
  readonly phase: WindowPhase;
  readonly classType: EventType | null;
  readonly markerProject: string;
  readonly writeCall: string | null;
  readonly markerEventId: string | null;
  readonly classEvent: EventReading | null;
  readonly unknowns: readonly WindowUnknown[];
  readonly waitingOn: readonly TabWorkPage[];
  readonly openedSeq: number | null;
  readonly flushedSeq: number | null;
}

/** One input of the state table. */
export type WindowInput =
  /** The clock stands paused at a grid point no timer may fall due near (`nextMove` said open),
   *  the clock is moved `SETTLE_MS` on, and the log is marked at `seq`. */
  | { readonly input: "open"; readonly seq: number }
  /** The class write or hook call `call` returned. */
  | { readonly input: "write-returned"; readonly call: string }
  /** The class write `call` failed with `answer`. */
  | { readonly input: "write-failed"; readonly call: string; readonly answer: string }
  /** The marker was written, as the event `eventId`. */
  | { readonly input: "marker-written"; readonly eventId: string }
  /** The observer received the marker; `between` is every event it received after the write
   *  began and before the marker. */
  | { readonly input: "observer-saw-marker"; readonly between: readonly EventReading[] }
  /** The view kinds each tab's open sockets hold. */
  | {
      readonly input: "tab-views";
      readonly views: Readonly<Partial<Record<TabWorkPage, readonly string[]>>>;
    }
  /** The tabs that will receive the class event: those holding a started events view. */
  | { readonly input: "receivers"; readonly pages: readonly TabWorkPage[] }
  /** A tab received the frame of `event`. */
  | { readonly input: "tab-frame"; readonly page: TabWorkPage; readonly event: EventReading }
  /** The clock ran `SETTLE_MS` and `flushSteps` flush steps, and no request is in flight; the log
   *  is marked at `seq`. */
  | { readonly input: "flushed"; readonly seq: number; readonly flushSteps: number }
  /** The server reads after the window are read. */
  | { readonly input: "judged" };

/** A window of `classType` (null for the calibration) before it opens, whose marker is an event on
 *  an issue of `markerProject`, which no page shows. */
export function settledWindow(classType: EventType | null, markerProject: string): WindowState {
  return {
    classEvent: null,
    classType,
    flushedSeq: null,
    markerEventId: null,
    markerProject,
    openedSeq: null,
    phase: "settled",
    unknowns: [],
    waitingOn: [],
    writeCall: null,
  };
}

/** Whether `event` is the window's marker: the event the marker write made, on project M. A
 *  marker on any other owner is a second event of the window like any other. */
function isMarker(state: WindowState, event: EventReading): boolean {
  return event.eventId === state.markerEventId && event.projectKey === state.markerProject;
}

/** An event as a window's UNKNOWN names it: its id, its type and its owner. */
export function describeEvent(event: EventReading): string {
  const owner = event.issueKey ?? event.projectKey ?? "no owner";
  return `event ${event.eventId} (${event.eventType} on ${owner})`;
}

function refused(state: WindowState, input: WindowInput): never {
  throw new Error(`a window in phase ${state.phase} takes no input ${input.input}`);
}

/** An input the window's phase does not take throws, since it is the measure's own mistake, not
 *  the product's. */
export function stepWindow(state: WindowState, input: WindowInput): WindowState {
  const unknown = (scope: WindowUnknown["scope"], page: TabWorkPage | null, why: string) => ({
    ...state,
    unknowns: [...state.unknowns, { page, scope, why }],
  });
  switch (input.input) {
    case "open":
      if (state.phase !== "settled") return refused(state, input);
      return { ...state, openedSeq: input.seq, phase: "opened" };
    case "write-returned":
      if (state.phase !== "opened") return refused(state, input);
      return { ...state, phase: "written", writeCall: input.call };
    case "write-failed":
      if (state.phase !== "opened") return refused(state, input);
      return {
        ...unknown("class", null, `the write ${input.call} failed: ${input.answer}`),
        phase: "written",
        writeCall: input.call,
      };
    case "marker-written":
      if (state.phase !== "written") return refused(state, input);
      return { ...state, markerEventId: input.eventId, phase: "marker-written" };
    case "observer-saw-marker": {
      if (state.phase !== "marker-written") return refused(state, input);
      const seen = { ...state, phase: "marker-seen" as const };
      if (state.classType === null) {
        const [other] = input.between;
        return other === undefined
          ? seen
          : {
              ...seen,
              unknowns: [
                ...seen.unknowns,
                { page: null, scope: "run", why: `the calibration holds ${describeEvent(other)}` },
              ],
            };
      }
      if (state.unknowns.some((item) => item.scope === "class")) return seen;
      const [first, second] = input.between;
      if (first === undefined) {
        return {
          ...seen,
          unknowns: [
            ...seen.unknowns,
            { page: null, scope: "class", why: `the write made no event of ${state.classType}` },
          ],
        };
      }
      const other = first.eventType !== state.classType ? first : second;
      if (other !== undefined) {
        return {
          ...seen,
          unknowns: [
            ...seen.unknowns,
            {
              page: null,
              scope: "class",
              why: `the window holds a second event: ${describeEvent(other)}`,
            },
          ],
        };
      }
      return { ...seen, classEvent: first, phase: "class-seen" };
    }
    case "tab-views": {
      if (state.phase !== "marker-seen" && state.phase !== "class-seen")
        return refused(state, input);
      let next = state;
      for (const [page, kinds] of Object.entries(input.views)) {
        const unplaced = (kinds ?? []).filter((kind) => !isPlaceableView(kind));
        if (unplaced.length === 0 || !isTabWorkPage(page)) continue;
        next = {
          ...next,
          unknowns: [
            ...next.unknowns,
            {
              page,
              scope: "page",
              why: `the page holds a view the measure cannot place: ${unplaced.join(", ")}`,
            },
          ],
        };
      }
      return next;
    }
    case "receivers":
      if (state.phase !== "class-seen") return refused(state, input);
      return { ...state, waitingOn: input.pages };
    case "tab-frame": {
      if (state.phase === "settled" || state.phase === "judged") return refused(state, input);
      const { event, page } = input;
      if (isMarker(state, event)) return state;
      if (state.classEvent !== null && event.eventId === state.classEvent.eventId) {
        return { ...state, waitingOn: state.waitingOn.filter((waiting) => waiting !== page) };
      }
      // Before the observer has named the class event, a frame of the class's type is the class
      // event's; the observer's own count says whether there was one of it or two.
      if (state.classEvent === null && event.eventType === state.classType) return state;
      return unknown(
        state.classType === null ? "run" : "class",
        page,
        `the window holds a second event: ${describeEvent(event)}`
      );
    }
    case "flushed": {
      const settles =
        (state.phase === "class-seen" && state.waitingOn.length === 0) ||
        (state.phase === "marker-seen" &&
          (state.classType === null || state.unknowns.some((item) => item.scope === "class")));
      if (!settles) return refused(state, input);
      const flushed = { ...state, flushedSeq: input.seq, phase: "flushed" as const };
      return input.flushSteps > MAX_FLUSH_STEPS
        ? {
            ...flushed,
            unknowns: [
              ...flushed.unknowns,
              {
                page: null,
                scope: state.classType === null ? "run" : "class",
                why: `the window did not settle in ${MAX_FLUSH_STEPS} flush steps`,
              },
            ],
          }
        : flushed;
    }
    case "judged":
      if (state.phase !== "flushed") return refused(state, input);
      return { ...state, phase: "judged" };
  }
}

/** The calibration's verdict (before the first window, a window with the marker alone): every
 *  request a tab made in it, and every shown read whose answer changed beyond its left-out fields,
 *  is UNKNOWN for the run ("the marker is not silent"), naming it. */
export function calibrationUnknowns(
  accounts: readonly SpanAccount[],
  changedReads: readonly { readonly page: TabWorkPage; readonly key: string }[]
): WindowUnknown[] {
  const unknowns: WindowUnknown[] = [];
  for (const account of accounts) {
    for (const read of account.reads) {
      unknowns.push({
        page: account.page,
        scope: "run",
        why: `the marker is not silent: the page requested ${read.key}`,
      });
    }
  }
  for (const read of changedReads) {
    unknowns.push({
      page: read.page,
      scope: "run",
      why: `the marker is not silent: it changed ${read.key}`,
    });
  }
  return unknowns;
}
