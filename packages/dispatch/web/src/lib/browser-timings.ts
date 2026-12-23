import { IDEMPOTENCY_REPLAYED_HEADER } from "@legion/contracts/dispatch-api-constants";
import {
  type DISPATCH_TIMING_GET_ROUTES,
  DISPATCH_TIMING_HEADER,
  DISPATCH_TIMING_ID_HEADER,
} from "@legion/contracts/dispatch-api-limits";

import {
  BrowserDraws,
  boundedDraw,
  DRAW_ATTRIBUTES,
  type Draw,
  type DrawVisibility,
  type ElementPaint,
  elementDraw,
  elementTimingSupport,
  type InboxPaintHold,
  untilBound,
  visible,
} from "./browser-timing-draws";
import {
  createLiveTimings,
  LIVE_FRONT,
  LIVE_TURN_CONTENT,
  type SendTiming,
} from "./browser-timing-live";
import { DISPATCH_TURN_PREFIX, dispatchId } from "./dispatch-turn-id";
import { waitForInboxOpen } from "./inbox-open-watch";
import { rumMark, rumTracking, setRumUser, startRumView } from "./rum";
import {
  type AnsweredRequest,
  isSavedWriteId,
  type MeasuredRequest,
  type NamedPressName,
  PRESS_LIMIT_MS,
  type PressEventTiming,
  TIMED_WRITE_ROUTES,
  TIMING_MARK,
  type WritePressName,
} from "./timing-contract";

export const FIRST_SCREEN_TARGETS = {
  inbox: "#main-content [elementtiming=inbox-content]",
  issue:
    "#main-content [elementtiming=issue-page-row], #main-content [elementtiming=issue-page-content]",
  live: `#main-content ${LIVE_FRONT} ${LIVE_TURN_CONTENT}`,
} as const;

export type InboxPressRoute =
  (typeof DISPATCH_TIMING_GET_ROUTES)[keyof typeof DISPATCH_TIMING_GET_ROUTES];

export type WritePressRoute = (typeof TIMED_WRITE_ROUTES)[WritePressName];
type PressRoute = InboxPressRoute | WritePressRoute;
const PRESS_LIMIT = 32;
const TIMING_UUID = /^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/;

export type BrowserScreen = keyof typeof FIRST_SCREEN_TARGETS;

interface RouteVisit {
  readonly path: string;
  readonly pattern: string;
  readonly issueKey: string | undefined;
  readonly screen: BrowserScreen | undefined;
  firstScreenStart: number | undefined;
}

interface EventPaint extends PerformanceEntry {
  readonly target: Node | null;
  readonly processingStart: number;
  readonly processingEnd: number;
}

let visit: RouteVisit | undefined;
let initialPath: string;
let firstVisit = true;
type RoutePress = { readonly at: number; path: string };

let navigationPress: RoutePress | undefined;
let eventObserver: PerformanceObserver | undefined;
const draws = new BrowserDraws();
const recentPresses: EventPaint[] = [];
const liveTimings = createLiveTimings(draws, (sessionId) => {
  const route = visit;
  if (
    route?.screen === "live" &&
    stillHere(route) &&
    document.querySelector(
      `#main-content ${LIVE_FRONT}[data-session-id="${CSS.escape(sessionId)}"]`
    ) !== null
  ) {
    return route;
  }
});
export const { recordSendPress, trackLiveDisplay } = liveTimings;

export function observeBrowserTimings(): void {
  initialPath = location.pathname;
  firstVisit = true;
  window.addEventListener("click", trackRoutePress, true);
  window.addEventListener("keydown", trackRoutePress, true);
  window.addEventListener("popstate", (event) => {
    if (rumTracking()) navigationPress = { at: event.timeStamp, path: location.pathname };
  });
  if (typeof PerformanceObserver === "undefined" || !PerformanceObserver.supportedEntryTypes)
    return;
  if (PerformanceObserver.supportedEntryTypes.includes("element")) draws.observe();
  if (PerformanceObserver.supportedEntryTypes.includes("event")) {
    const eventOptions = { durationThreshold: 16, type: "event" };
    eventObserver = new PerformanceObserver((list) => acceptPresses(list.getEntries()));
    eventObserver.observe(eventOptions);
  }
}

function acceptPresses(entries: PerformanceEntry[]): void {
  if (!rumTracking()) return;
  for (const entry of entries as EventPaint[]) {
    if (recentPresses.length === PRESS_LIMIT) recentPresses.shift();
    recentPresses.push(entry);
  }
}

function trackRoutePress(event: Event): void {
  if (!rumTracking() || !event.isTrusted) return;
  if (
    event instanceof MouseEvent &&
    (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0)
  ) {
    return;
  }
  holdRoutePress({ at: event.timeStamp, path: location.pathname });
}

function holdRoutePress(press: RoutePress): void {
  navigationPress = press;
  const from = press.path;
  window.setTimeout(() => {
    if (navigationPress !== press) return;
    if (location.pathname !== from) press.path = location.pathname;
    else navigationPress = undefined;
  }, 0);
}

export function takeRoutePress(): () => void {
  const press = navigationPress;
  navigationPress = undefined;
  return () => {
    if (press === undefined) return;
    holdRoutePress({ at: press.at, path: location.pathname });
  };
}

function stillHere(route: RouteVisit, visibility: DrawVisibility = "visible"): boolean {
  return (
    visit === route &&
    rumTracking() &&
    location.pathname === route.path &&
    (visibility === "allow-hidden" || !document.hidden)
  );
}

let cancelFirstScreen: (() => void) | undefined;
interface NamedDraw {
  readonly press: NamedPress;
  readonly cancel: () => void;
  readonly leaveView: () => void;
}
const namedDraws = new Set<NamedDraw>();
const inboxPaintHolds = new Map<
  NamedInboxPress,
  { readonly held: InboxPaintHold; readonly timeout: ReturnType<typeof setTimeout> }
>();

function releaseInboxPaints(press: NamedPress): void {
  if (press.name !== TIMING_MARK.inboxOpen) return;
  const holding = inboxPaintHolds.get(press);
  if (holding === undefined) return;
  inboxPaintHolds.delete(press);
  clearTimeout(holding.timeout);
  draws.releaseInboxPaints(holding.held);
}

function makeRoomForNamedDraw(): void {
  const oldest = namedDraws.size === PRESS_LIMIT ? namedDraws.values().next().value : undefined;
  if (oldest !== undefined) dropNamedPress(oldest.press);
}

function watched(press: NamedPress): boolean {
  for (const draw of namedDraws) if (draw.press === press) return true;
  return false;
}

const pressBounds = new Set<() => void>();

function clearNamedPresses(reason: "identity" | "view"): void {
  for (const draw of namedDraws) {
    if (reason === "identity") draw.cancel();
    else draw.leaveView();
  }
  for (const cancel of pressBounds) cancel();
  for (const press of inboxPaintHolds.keys()) releaseInboxPaints(press);
  namedWrites.clear();
  recentPresses.length = 0;
}

export function identifyBrowserUser(login: string | undefined, signingOut?: string): void {
  const change = setRumUser(login, signingOut);
  if (change === undefined) return;
  if (change !== "navigation") firstVisit = false;
  cancelFirstScreen?.();
  clearNamedPresses("identity");
  visit = undefined;
  navigationPress = undefined;
  liveTimings.clearSends();
  liveTimings.cancelLiveDraws();
}

const firstScreenHolds = new Set<{ readonly screen: BrowserScreen }>();

export function holdFirstScreenWithoutContent(screen: BrowserScreen): () => void {
  const hold = { screen };
  firstScreenHolds.add(hold);
  if (visit?.screen === screen) cancelFirstScreen?.();
  return () => {
    firstScreenHolds.delete(hold);
  };
}

function firstScreenHeld(screen: BrowserScreen): boolean {
  for (const hold of firstScreenHolds) {
    if (hold.screen === screen) return true;
  }
  return false;
}

function visitStart(
  path: string,
  previous: RouteVisit | undefined,
  replaced: boolean
): number | undefined {
  if (firstVisit && initialPath === path) return 0;
  if (
    navigationPress !== undefined &&
    (navigationPress.path === path || navigationPress.path === previous?.path)
  ) {
    return navigationPress.at;
  }
  return replaced ? previous?.firstScreenStart : undefined;
}

export function startBrowserVisit(
  path: string,
  pattern: string,
  screen: BrowserScreen | undefined,
  issueKey: string | undefined,
  replaced = false
): void {
  if (!rumTracking() || visit?.path === path) return;
  const start = visitStart(path, visit, replaced);
  firstVisit = false;
  navigationPress = undefined;
  cancelFirstScreen?.();
  clearNamedPresses("view");
  liveTimings.cancelLiveDraws();
  const route: RouteVisit = { firstScreenStart: undefined, issueKey, path, pattern, screen };
  visit = route;
  startRumView(pattern);
  const main = document.getElementById("main-content");
  if (
    screen === undefined ||
    start === undefined ||
    main === null ||
    document.hidden ||
    firstScreenHeld(screen)
  ) {
    return;
  }
  route.firstScreenStart = start;
  cancelFirstScreen = draws.waitForFirstScreen(
    (visibility) => stillHere(route, visibility),
    start,
    main,
    FIRST_SCREEN_TARGETS[screen],
    (draw) =>
      rumMark(TIMING_MARK.firstScreen, {
        ...draw.context,
        duration_ms: draw.at - start,
        ...(issueKey === undefined ? {} : { issue_key: issueKey }),
      }),
    {
      allowPendingMarkdown: screen === "live",
      overBound: () =>
        rumMark(TIMING_MARK.firstScreen, {
          over_bound_ms: PRESS_LIMIT_MS,
          ...(issueKey === undefined ? {} : { issue_key: issueKey }),
        }),
      stopped: () => {
        cancelFirstScreen = undefined;
        if (location.pathname === route.path) route.firstScreenStart = undefined;
      },
    }
  );
}

interface PressState {
  readonly started: number;
  readonly eventType: string;
  readonly target: EventTarget | null;
  readonly visit: RouteVisit;
  attempted: boolean;
  attempts: number;
  marked?: true;
  result?: NamedWriteResult;
  requestStartedAt?: number;
  requestOut?: PressRoute;
  request?: PressAnswer;
  cancelBound?: () => void;
}

interface PressAnswer {
  readonly attempts: number;
  readonly fields: AnsweredRequest;
}

export type NamedInboxPress = PressState & {
  readonly name: typeof TIMING_MARK.inboxOpen;
  answeredRequestStart?: number;
  markOverBound?: () => void;
};

type NamedWritePress = PressState &
  (
    | { readonly name: typeof TIMING_MARK.liveSend }
    | { readonly name: typeof TIMING_MARK.issueComment }
    | {
        readonly name: typeof TIMING_MARK.askAnswer;
        readonly answerId: string;
        readonly previousAnswerAt: string | undefined;
      }
  );
export type NamedPress = NamedInboxPress | NamedWritePress;

const CONVERSATION_PANEL = "#issue-conversation-panel";

export function beginNamedPress(
  name: NamedPressName,
  event: Pick<Event, "isTrusted" | "target" | "timeStamp" | "type"> | undefined,
  issueKey?: string | null
): NamedPress | undefined {
  const route = visit;
  if (event?.isTrusted !== true || route === undefined || !stillHere(route)) return;
  if (name === TIMING_MARK.inboxOpen) {
    if (route.screen !== "inbox") return;
  } else if (name === TIMING_MARK.liveSend) {
    if (route.screen !== "live") return;
  } else if (route.issueKey === undefined || route.issueKey !== issueKey) {
    return;
  }
  const press: PressState = {
    attempted: false,
    attempts: 0,
    eventType: event.type,
    started: event.timeStamp,
    target: event.target,
    visit: route,
  };
  if (name !== TIMING_MARK.askAnswer) return { ...press, name };

  const form =
    event.target instanceof Element
      ? event.target.closest(`#main-content ${CONVERSATION_PANEL} [data-ask-answer-form]`)
      : null;
  const answerId = form?.getAttribute("data-ask-answer-form");
  if (!isSavedWriteId(answerId)) return;
  const previousAnswerAt = form?.getAttribute("data-ask-answer-at") ?? undefined;
  return { ...press, answerId, name, previousAnswerAt };
}

function pressInTime(press: NamedPress, at = performance.now()): boolean {
  const elapsed = at - press.started;
  return elapsed >= 0 && elapsed < PRESS_LIMIT_MS;
}

function recent(press: NamedPress): boolean {
  return pressInTime(press) && stillHere(press.visit);
}

function armBound(press: NamedPress, reached: () => void): () => void {
  if (press.cancelBound !== undefined) return press.cancelBound;
  if (pressBounds.size === PRESS_LIMIT) pressBounds.values().next().value?.();
  const end = (): boolean => {
    if (!pressBounds.delete(end)) return false;
    clearTimeout(timeout);
    document.removeEventListener("visibilitychange", onVisibilityChange);
    return true;
  };
  const onVisibilityChange = () => {
    if (document.hidden) end();
  };
  let timeout: ReturnType<typeof setTimeout>;
  const wait = () => {
    timeout = setTimeout(() => {
      if (untilBound(press.started) > 0) wait();
      else if (end()) reached();
    }, untilBound(press.started));
  };
  wait();
  document.addEventListener("visibilitychange", onVisibilityChange);
  pressBounds.add(end);
  press.cancelBound = end;
  return end;
}

export function armInboxOpenBound(
  press: NamedInboxPress,
  isCurrent: () => boolean,
  readOut: () => InboxPressRoute | undefined
): () => void {
  if (!inboxPaintHolds.has(press)) {
    const oldest =
      inboxPaintHolds.size === PRESS_LIMIT ? inboxPaintHolds.keys().next().value : undefined;
    if (oldest !== undefined) releaseInboxPaints(oldest);
    const held = draws.holdInboxPaints(document.getElementById("main-content") ?? document);
    inboxPaintHolds.set(press, {
      held,
      timeout: setTimeout(() => {
        if (!watched(press)) releaseInboxPaints(press);
      }, untilBound(press.started)),
    });
  }
  press.markOverBound = () => {
    const left = untilBound(press.started);
    if (left > 0) {
      setTimeout(() => press.markOverBound?.(), left);
      return;
    }
    releaseInboxPaints(press);
    if (press.marked || !isCurrent() || !stillHere(press.visit)) return;
    press.marked = true;
    const { request } = press;
    const out = request === undefined ? (press.requestOut ?? readOut()) : undefined;
    rumMark(press.name, {
      over_bound_ms: PRESS_LIMIT_MS,
      ...namedPressContext(press),
      ...(press.answeredRequestStart === undefined
        ? {}
        : { request_start_ms: press.answeredRequestStart - press.started }),
      ...(request !== undefined
        ? request.fields
        : out === undefined
          ? {}
          : { request_pending: true as const, request_route: out }),
    });
  };
  armBound(press, press.markOverBound);
  return () => {
    releaseInboxPaints(press);
    press.cancelBound?.();
  };
}

function markWriteOverBound(press: NamedWritePress): void {
  endRun(press);
  press.result?.cancel();
  if (!stillHere(press.visit)) return;
  const { request } = press;
  rumMark(press.name, {
    over_bound_ms: PRESS_LIMIT_MS,
    ...namedPressContext(press),
    ...(request === undefined
      ? { request_pending: true as const, request_route: TIMED_WRITE_ROUTES[press.name] }
      : request.fields),
  });
}

export function dropNamedPress(press: NamedPress): void {
  if (press.name === TIMING_MARK.inboxOpen) {
    for (const draw of namedDraws) if (draw.press === press) draw.cancel();
  }
  endRun(press);
  press.result?.cancel();
  press.cancelBound?.();
}

function endRun(press: NamedPress): void {
  press.marked = true;
  releaseInboxPaints(press);
  if (press.name !== TIMING_MARK.inboxOpen) forgetNamedWrite(press);
}

const namedWrites = new Map<string, NamedWritePress>();

function forgetNamedWrite(press: NamedWritePress): void {
  for (const [key, held] of namedWrites) {
    if (held === press) namedWrites.delete(key);
  }
}

export function endNamedWrite(key: string): void {
  const press = namedWrites.get(key);
  if (press !== undefined) dropNamedPress(press);
}

export function registerNamedWrite(key: string, press: NamedPress | undefined): void {
  if (
    press === undefined ||
    press.name === TIMING_MARK.inboxOpen ||
    press.attempted ||
    !recent(press)
  ) {
    return;
  }
  if (namedWrites.size === PRESS_LIMIT) {
    const oldest = namedWrites.values().next().value;
    if (oldest !== undefined) dropNamedPress(oldest);
  }
  namedWrites.set(key, press);
  armBound(press, () => markWriteOverBound(press));
}

function namedWriteFor(key: string, route: WritePressRoute): NamedWritePress | undefined {
  const press = namedWrites.get(key);
  if (press === undefined || TIMED_WRITE_ROUTES[press.name] !== route) return;
  if (recent(press)) return press;
  dropNamedPress(press);
}

function finishNamedRequest(
  press: NamedPress,
  route: PressRoute,
  startedAt: number,
  id: string | null,
  replayed: boolean
): void {
  const at = performance.now();
  const current =
    pressInTime(press, at) && (press.result !== undefined ? rumTracking() : stillHere(press.visit));
  const fields = current ? answeredFields(press, route, at - startedAt, id, replayed) : undefined;
  if (current && press.name === TIMING_MARK.inboxOpen) press.answeredRequestStart = startedAt;
  if (fields !== undefined) press.request = { attempts: press.attempts, fields };
  else if (press.name !== TIMING_MARK.inboxOpen) dropNamedPress(press);
}

function answeredFields(
  press: NamedPress,
  route: PressRoute,
  ms: number,
  id: string | null,
  replayed: boolean
): AnsweredRequest | undefined {
  if (ms > 0 && id !== null && TIMING_UUID.test(id)) {
    return {
      request_id: id,
      request_ms: ms,
      request_route: route,
      ...(replayed ? { request_replayed: true as const } : {}),
    };
  }
  if (ms > 0 && replayed) return { request_ms: ms, request_replayed: true, request_route: route };
  if (press.attempts > 1 && !replayed) return { request_route: route };
}

export function drawInboxOpenResult(
  press: NamedInboxPress,
  selector: string,
  isCurrent: () => boolean,
  drawnFromAnswer: () => boolean,
  identifierPrefix: string
): (() => void) | undefined {
  const root = document.getElementById("main-content");
  if (root === null || press.marked || !recent(press) || !isCurrent()) return;
  let estimated = false;
  const current = () =>
    !press.marked && stillHere(press.visit) && isCurrent() && (estimated || pressInTime(press));
  const committedAt = performance.now();
  makeRoomForNamedDraw();
  const cancel = waitForInboxOpen(
    draws,
    current,
    committedAt,
    root,
    selector,
    (draw, estimateAt, record) => {
      if (estimated ? !press.marked : current()) {
        const answered = drawnFromAnswer();
        const request = answered ? press.request : undefined;
        const requestStart = answered ? press.answeredRequestStart : undefined;
        press.marked = true;
        press.cancelBound?.();
        releaseInboxPaints(press);
        delete press.request;
        const context = {
          ...namedResultContext(press, draw),
          ...(draw.context.render_source === "element" && estimateAt !== undefined
            ? { estimate_ms: estimateAt - press.started }
            : {}),
          ...record,
          ...(requestStart === undefined ? {} : { request_start_ms: requestStart - press.started }),
        };
        rumMark(
          press.name,
          request === undefined ? context : { ...context, ...measuredFields(request) }
        );
      }
    },
    {
      inboxOpen: {
        identifierPrefix,
        held: inboxPaintHolds.get(press)?.held,
        estimated: () => {
          estimated = true;
          press.cancelBound?.();
          delete press.cancelBound;
        },
        overBound: () => press.markOverBound?.(),
        support: elementTimingSupport(),
      },
      started: press.started,
      stopped: () => {
        namedDraws.delete(watcher);
        if (untilBound(press.started) === 0 && !watched(press)) releaseInboxPaints(press);
      },
      watchScroll: true,
    }
  );
  const ends = () => {
    cancel(true);
  };
  const watcher = { cancel: ends, leaveView: ends, press };
  namedDraws.add(watcher);
  return () => {
    const { markOverBound } = press;
    if (
      !cancel() ||
      press.cancelBound !== undefined ||
      markOverBound === undefined ||
      press.marked ||
      !isCurrent() ||
      !stillHere(press.visit) ||
      watched(press)
    ) {
      return;
    }
    armBound(press, markOverBound);
  };
}

function measuredFields({ attempts, fields }: PressAnswer): MeasuredRequest {
  return attempts > 1 || fields.request_replayed === true
    ? { ...fields, request_attempts: attempts }
    : fields;
}

function emitNamedResult(press: NamedWritePress, draw: Draw, viewTiming?: PressEventTiming): void {
  const request = press.request;
  if (request === undefined || press.marked) return;
  endRun(press);
  press.cancelBound?.();
  rumMark(press.name, {
    ...namedResultContext(press, draw, viewTiming),
    ...measuredFields(request),
  });
}

function namedResultContext(press: NamedPress, draw: Draw, viewTiming?: PressEventTiming) {
  return {
    ...draw.context,
    duration_ms: draw.at - press.started,
    ...namedPressContext(press, viewTiming),
  };
}

function namedPressContext(press: NamedPress, viewTiming?: PressEventTiming) {
  const onPressView = stillHere(press.visit, "allow-hidden");
  const timing = visit === press.visit ? namedPressEventTiming(press) : viewTiming;
  const { issueKey, pattern } = press.visit;
  return {
    ...timing,
    ...(press.name === TIMING_MARK.inboxOpen ? { element_timing: elementTimingSupport() } : {}),
    ...(issueKey === undefined ? {} : { issue_key: issueKey }),
    press_to_mark_ms: performance.now() - press.started,
    ...(onPressView ? {} : { press_view: pattern }),
  };
}

function namedPressEventTiming(press: NamedPress): PressEventTiming | undefined {
  acceptPresses(eventObserver?.takeRecords() ?? []);
  let timing: EventPaint | undefined;
  for (const entry of recentPresses) {
    if (entry.name !== press.eventType || Math.abs(entry.startTime - press.started) >= 1) {
      continue;
    }
    if (
      entry.target !== press.target &&
      (entry.target !== null || entry.startTime !== press.started)
    ) {
      continue;
    }
    if (timing !== undefined) return;
    timing = entry;
  }
  if (timing === undefined) return;
  return {
    event_duration_ms: timing.duration,
    input_delay_ms: timing.processingStart - timing.startTime,
    presentation_ms: Math.max(0, timing.startTime + timing.duration - timing.processingEnd),
    processing_ms: timing.processingEnd - timing.processingStart,
  };
}

const COMMENT_ROW = "[data-issue-comment-result]";

function savedTurns(id?: string, content?: string) {
  const value = id === undefined ? `^="${DISPATCH_TURN_PREFIX}"` : `="${dispatchId(id)}"`;
  const inner = content === undefined ? "" : ` ${content}`;
  const message = `[data-message-id${value}]`;
  const named = `[data-dispatch-turn${value}]`;
  const user = "[data-agent-turn=user]";
  const stored = `${user}${message}${inner}`;
  return {
    any: `${message}${inner}, ${named}${inner}`,
    sends: `${stored}, ${user}${named}:not([data-send-held])${inner}`,
    stored,
  };
}

const SAVED_TURNS = savedTurns();
const SAVED_TURN_CONTENT = savedTurns(undefined, LIVE_TURN_CONTENT);
const NAMED_DRAW_ATTRIBUTES = [
  ...DRAW_ATTRIBUTES,
  "data-agent-turn",
  "data-ask-answer-at",
  "data-ask-answer-result",
  "data-dispatch-turn",
  "data-issue-comment-result",
  "data-message-id",
  "data-send-held",
];

interface NamedDrawTargets {
  readonly root: Element;
  readonly scan: (found: (element: Element) => void) => void;
  readonly keyOf: (element: Element, painted: boolean) => string | undefined;
  readonly narrow: (key: string) => void;
  readonly current: (() => boolean) | undefined;
  readonly excluded: ReadonlySet<string>;
}

interface SavedRowTarget {
  readonly root: Element;
  readonly rows: string;
  readonly rowKey: (row: Element) => string | undefined;
  readonly results: string;
  readonly paintedResults?: string;
  readonly narrowedResults?: (key: string) => string;
  readonly exclude?: { readonly root: Element; readonly rows: string };
  readonly previousKey?: string | undefined;
  readonly current?: () => boolean;
}

function describeSavedRow(press: NamedWritePress, main: Element): SavedRowTarget | undefined {
  switch (press.name) {
    case TIMING_MARK.liveSend: {
      const root =
        press.target instanceof Element
          ? press.target.closest(`${LIVE_FRONT}[data-session-id]`)
          : null;
      if (root === null || !main.contains(root)) return;
      return {
        current: () => root.matches(LIVE_FRONT),
        exclude: { root: main, rows: SAVED_TURNS.any },
        narrowedResults: (key) => savedTurns(key, LIVE_TURN_CONTENT).sends,
        paintedResults: SAVED_TURN_CONTENT.stored,
        results: SAVED_TURN_CONTENT.sends,
        root,
        rowKey: (row) => {
          const turn =
            row.getAttribute("data-dispatch-turn") ?? row.getAttribute("data-message-id");
          const id = turn?.startsWith(DISPATCH_TURN_PREFIX)
            ? turn.slice(DISPATCH_TURN_PREFIX.length)
            : undefined;
          return isSavedWriteId(id) ? id : undefined;
        },
        rows: SAVED_TURNS.sends,
      };
    }
    case TIMING_MARK.askAnswer: {
      const root = main.querySelector(CONVERSATION_PANEL);
      if (root === null) return;
      const rows = `[data-ask-answer-result="${press.answerId}"]`;
      return {
        previousKey: press.previousAnswerAt,
        results: rows,
        root,
        rowKey: (row) => row.getAttribute("data-ask-answer-at") || undefined,
        rows,
      };
    }
    case TIMING_MARK.issueComment: {
      const margin =
        press.target instanceof Element ? press.target.closest("[data-margin-sheet]") : null;
      return {
        narrowedResults: (key) => `[data-issue-comment-result="${key}"]`,
        results: COMMENT_ROW,
        root: margin ?? main,
        rowKey: (row) => {
          const id = row.getAttribute("data-issue-comment-result");
          return isSavedWriteId(id) ? id : undefined;
        },
        rows: COMMENT_ROW,
      };
    }
  }
}

function savedRowTargets(press: NamedWritePress): NamedDrawTargets | undefined {
  const main = document.getElementById("main-content");
  if (main === null) return;
  const target = describeSavedRow(press, main);
  if (target === undefined) return;
  const { root } = target;
  const baseline = target.exclude ?? target;
  const excluded = new Set<string>();
  if (target.previousKey !== undefined) excluded.add(target.previousKey);
  for (const row of baseline.root.querySelectorAll(baseline.rows)) {
    const key = target.rowKey(row);
    if (key !== undefined) excluded.add(key);
  }
  let scanSelector = target.results;
  return {
    current: target.current,
    excluded,
    keyOf: (element, painted) => {
      if (!element.matches(painted ? (target.paintedResults ?? target.results) : target.results)) {
        return;
      }
      const row = element.closest(target.rows);
      if (row !== null && root.contains(row)) return target.rowKey(row);
    },
    narrow: (key) => {
      if (target.narrowedResults !== undefined) scanSelector = target.narrowedResults(key);
    },
    root,
    scan: (found) => {
      for (const element of root.querySelectorAll(scanSelector)) found(element);
    },
  };
}

interface NamedWriteResult {
  readonly cancel: () => void;
  readonly confirm: (key: string) => void;
}

type CandidateDraw = Draw | { element: Element; frame: number; lower: number };

function startWatchingNamedWrite(press: NamedWritePress): void {
  const targets = savedRowTargets(press);
  if (targets === undefined || !targets.root.isConnected) return;
  makeRoomForNamedDraw();

  const { root } = targets;
  const candidates = new Map<string, CandidateDraw>();
  let confirmed: string | undefined;
  let viewTiming: PressEventTiming | undefined;
  let frame = 0;
  const cancel = () => {
    if (!namedDraws.delete(watcher)) return;
    watch.stop();
    document.removeEventListener("visibilitychange", onVisibilityChange);
    clearTimeout(timeout);
    delete press.result;
    candidates.clear();
  };
  const leaveView = () => {
    if (!watch.stop()) return;
    document.removeEventListener("visibilitychange", onVisibilityChange);
    for (const [key, candidate] of candidates) {
      if ("lower" in candidate) candidates.delete(key);
    }
    if (candidates.size === 0) cancel();
  };
  function onVisibilityChange() {
    if (document.hidden) leaveView();
  }
  const emit = () => {
    if (confirmed === undefined) return;
    const draw = candidates.get(confirmed);
    if (draw === undefined || "lower" in draw) return;
    cancel();
    if (pressInTime(press) && rumTracking()) emitNamedResult(press, draw, viewTiming);
  };
  const keep = (key: string, candidate: CandidateDraw) => {
    if (!candidates.has(key) && candidates.size === PRESS_LIMIT) {
      dropNamedPress(press);
      return;
    }
    candidates.set(key, candidate);
  };
  const keyOf = (element: Element, painted: boolean): string | undefined => {
    if (!namedDraws.has(watcher) || !root.contains(element)) return;
    const key = targets.keyOf(element, painted);
    if (
      key !== undefined &&
      (confirmed === undefined || key === confirmed) &&
      !targets.excluded.has(key)
    ) {
      return key;
    }
  };
  const surfaceIsCurrent = () => root.isConnected && targets.current?.() !== false;
  const drawn = (entry: ElementPaint) => {
    const since = press.requestStartedAt;
    if (since === undefined || entry.element === null) return;
    const key = keyOf(entry.element, true);
    if (
      key === undefined ||
      !recent(press) ||
      !surfaceIsCurrent() ||
      !Number.isFinite(entry.renderTime) ||
      entry.renderTime <= since ||
      entry.renderTime > performance.now() ||
      !visible(entry.element)
    ) {
      return;
    }
    const prior = candidates.get(key);
    if (prior !== undefined && !("lower" in prior) && prior.at < entry.renderTime) return;
    keep(key, elementDraw(entry));
    emit();
  };
  const sample = () => {
    const at = performance.now();
    if (!pressInTime(press, at) || !rumTracking()) return cancel();
    if (!stillHere(press.visit) || !surfaceIsCurrent()) return leaveView();
    const since = press.requestStartedAt;
    if (since === undefined) return;
    if (at <= since) return watch.queue();
    frame++;
    targets.scan((element) => {
      const key = keyOf(element, false);
      if (key === undefined) return;
      const prior = candidates.get(key);
      if (prior !== undefined && (!("lower" in prior) || prior.frame === frame)) return;
      if (prior?.element === element && prior.frame === frame - 1) {
        keep(key, boundedDraw(prior.lower, at));
      } else if (visible(element)) {
        keep(key, { element, frame, lower: at });
      }
    });
    for (const [key, candidate] of candidates) {
      if (!("lower" in candidate)) continue;
      if (candidate.frame === frame) watch.queue();
      else candidates.delete(key);
    }
    emit();
  };
  const watch = draws.watchFrames({
    attributeFilter: NAMED_DRAW_ATTRIBUTES,
    drawn,
    root,
    sample,
    watchScroll: true,
  });
  const timeout = setTimeout(cancel, untilBound(press.started));
  document.addEventListener("visibilitychange", onVisibilityChange);
  const watcher = {
    cancel,
    leaveView: () => {
      leaveView();
      if (visit === press.visit && candidates.size !== 0) viewTiming = namedPressEventTiming(press);
    },
    press,
  };
  namedDraws.add(watcher);
  press.result = {
    cancel,
    confirm: (key) => {
      if (targets.excluded.has(key)) return dropNamedPress(press);
      if (!stillHere(press.visit) || !surfaceIsCurrent()) leaveView();
      confirmed = key;
      targets.narrow(key);
      for (const candidate of candidates.keys()) {
        if (candidate !== key) candidates.delete(candidate);
      }
      if (draws.isWatching(drawn) && recent(press)) draws.flush();
      emit();
      if (!draws.isWatching(drawn)) cancel();
    },
  };
}

function recordNamedWriteAnswer(press: NamedWritePress, answer: unknown): void {
  if (press.request === undefined || typeof answer !== "object" || answer === null) {
    dropNamedPress(press);
    return;
  }
  if (press.name === TIMING_MARK.askAnswer) {
    if (
      "id" in answer &&
      answer.id === press.answerId &&
      "state" in answer &&
      answer.state === "answered" &&
      "answer" in answer &&
      typeof answer.answer === "object" &&
      answer.answer !== null &&
      "at" in answer.answer &&
      typeof answer.answer.at === "string" &&
      answer.answer.at !== ""
    ) {
      press.result?.confirm(answer.answer.at);
      return;
    }
  } else if ("id" in answer && isSavedWriteId(answer.id)) {
    press.result?.confirm(answer.id);
    return;
  }
  dropNamedPress(press);
}

export interface BrowserRequestTiming {
  attempt(): [string, string] | undefined;
  received(response: Response): void;
  answered(response: Response, value: unknown): void;
  failed(): void;
}

const TIMING_HEADER: [string, string] = [DISPATCH_TIMING_HEADER, "1"];

function timeRequest(
  route: PressRoute,
  press: NamedPress | undefined,
  send?: SendTiming
): BrowserRequestTiming | undefined {
  if (press === undefined && send === undefined) return;
  let named = false;
  let startedAt = 0;
  let timedAttempt = 0;
  return {
    attempt() {
      named = false;
      if (press !== undefined && !press.marked) {
        if (recent(press)) {
          if (!press.attempted && press.name !== TIMING_MARK.inboxOpen) {
            startWatchingNamedWrite(press);
          }
          startedAt = performance.now();
          press.requestStartedAt ??= startedAt;
          timedAttempt = ++press.attempts;
          delete press.request;
          if (press.name === TIMING_MARK.inboxOpen) delete press.answeredRequestStart;
          press.requestOut = route;
          named = true;
        }
        press.attempted = true;
      }
      if (send !== undefined) liveTimings.startSendAttempt(send);
      return named ? TIMING_HEADER : undefined;
    },
    received(response) {
      if (response.redirected) named = false;
    },
    answered(response, value) {
      const replayed = response.headers.has(IDEMPOTENCY_REPLAYED_HEADER);
      if (send !== undefined) liveTimings.recordSendAnswer(send, value, replayed);
      if (press === undefined || press.marked || press.attempts !== timedAttempt) return;
      delete press.requestOut;
      if (named) {
        if (press.name !== TIMING_MARK.inboxOpen) forgetNamedWrite(press);
        const id = response.headers.get(DISPATCH_TIMING_ID_HEADER);
        finishNamedRequest(press, route, startedAt, id, replayed);
        if (press.name !== TIMING_MARK.inboxOpen) recordNamedWriteAnswer(press, value);
      } else if (press.name !== TIMING_MARK.inboxOpen) {
        dropNamedPress(press);
      }
    },
    failed() {
      if (press === undefined || press.attempts !== timedAttempt) return;
      delete press.requestOut;
    },
  };
}

export function timeInboxRead(
  route: InboxPressRoute,
  press: NamedPress | undefined
): BrowserRequestTiming | undefined {
  if (press?.name === TIMING_MARK.inboxOpen && !press.marked && recent(press)) {
    return timeRequest(route, press);
  }
}

export function timeNamedWrite(
  key: string,
  route: WritePressRoute
): BrowserRequestTiming | undefined {
  if (!rumTracking()) return;
  return timeRequest(
    route,
    namedWriteFor(key, route),
    route === TIMED_WRITE_ROUTES[TIMING_MARK.liveSend] ? liveTimings.sendTimingFor(key) : undefined
  );
}
