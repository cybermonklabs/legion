import type { AgentStreamFrame } from "@legion/contracts";
import { IDEMPOTENCY_REPLAYED_HEADER } from "@legion/contracts/dispatch-api-constants";
import {
  type DISPATCH_TIMING_GET_ROUTES,
  DISPATCH_TIMING_HEADER,
  DISPATCH_TIMING_ID_HEADER,
  DISPATCH_TIMING_POST_ROUTES,
} from "@legion/contracts/dispatch-api-limits";

import { DISPATCH_TURN_PREFIX, dispatchId } from "./dispatch-turn-id";
import { rumMark, rumTracking, setRumUser, startRumView } from "./rum";
import {
  displayTiming,
  type LiveOutput,
  type NamedPressName,
  PRESS_LIMIT_MS,
  type PressEventTiming,
  RENDER_SOURCE,
  type RenderTiming,
  TIMED_WRITE_ROUTE_KEY,
  TIMING_MARK,
} from "./timing-contract";

const FIRST_SCREEN_TARGETS = {
  inbox: "#main-content [elementtiming=inbox-content]",
  issue:
    "#main-content [elementtiming=issue-page-row], #main-content [elementtiming=issue-page-content]",
  live: "#main-content [data-front=true] [elementtiming=agent-live-content]",
} as const;
const FIRST_SCREEN_ELEMENT_WAIT_MS = 1_000;

export type InboxPressRoute =
  (typeof DISPATCH_TIMING_GET_ROUTES)[keyof typeof DISPATCH_TIMING_GET_ROUTES];

export type WritePressRoute =
  (typeof DISPATCH_TIMING_POST_ROUTES)[keyof typeof DISPATCH_TIMING_POST_ROUTES];
type PressRoute = InboxPressRoute | WritePressRoute;
const PRESS_LIMIT = 32;
const TIMING_UUID = /^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/;

export type BrowserScreen = keyof typeof FIRST_SCREEN_TARGETS;

interface RouteVisit {
  readonly path: string;
  readonly pattern: string;
  readonly liveSession: string | null;
  readonly issueKey: string | undefined;
  readonly screen: BrowserScreen | undefined;
}

interface ElementPaint extends PerformanceEntry {
  readonly element: Element | null;
  readonly renderTime: number;
}

interface EventPaint extends PerformanceEntry {
  readonly target: Node | null;
  readonly processingStart: number;
  readonly processingEnd: number;
}

interface Draw {
  readonly at: number;
  readonly context: RenderTiming;
}

let visit: RouteVisit | undefined;
let initialPath: string;
let firstVisit = true;
let navigationPress: { readonly at: number; path: string } | undefined;
let elementObserver: PerformanceObserver | undefined;
let eventObserver: PerformanceObserver | undefined;
const drawings = new Set<(entry: ElementPaint) => void>();
const recentPresses: EventPaint[] = [];

export function observeBrowserTimings(): void {
  initialPath = location.pathname;
  window.addEventListener("click", trackRoutePress, true);
  window.addEventListener("keydown", trackRoutePress, true);
  window.addEventListener("popstate", (event) => {
    if (rumTracking()) navigationPress = { at: event.timeStamp, path: location.pathname };
  });
  if (typeof PerformanceObserver === "undefined" || !PerformanceObserver.supportedEntryTypes)
    return;
  if (PerformanceObserver.supportedEntryTypes.includes("element")) {
    elementObserver = new PerformanceObserver((list) => acceptDraws(list.getEntries()));
    elementObserver.observe({ buffered: true, type: "element" });
  }
  if (PerformanceObserver.supportedEntryTypes.includes("event")) {
    const eventOptions = { durationThreshold: 16, type: "event" };
    eventObserver = new PerformanceObserver((list) => acceptPresses(list.getEntries()));
    eventObserver.observe(eventOptions);
  }
}

function acceptDraws(entries: PerformanceEntry[]): void {
  for (const entry of entries as ElementPaint[]) {
    for (const draw of drawings) draw(entry);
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
  const from = location.pathname;
  const candidate = { at: event.timeStamp, path: from };
  navigationPress = candidate;
  // React Router changes history in the handler, before the next task, even when React commits
  // the route later. An unrelated click/key must not time a navigation a later task initiates.
  window.setTimeout(() => {
    if (navigationPress !== candidate) return;
    if (location.pathname !== from) candidate.path = location.pathname;
    else navigationPress = undefined;
  }, 0);
}

function stillHere(route: RouteVisit, visibility: "visible" | "allow-hidden" = "visible"): boolean {
  return (
    visit === route &&
    rumTracking() &&
    location.pathname === route.path &&
    (visibility === "allow-hidden" || !document.hidden)
  );
}

function visible(element: Element): boolean {
  if (element.closest("[hidden], [aria-hidden=true], [data-markdown-pending]") !== null)
    return false;
  if (element.checkVisibility?.({ opacityProperty: true, visibilityProperty: true }) === false) {
    return false;
  }
  const rect = element.getBoundingClientRect();
  if (
    rect.width <= 0 ||
    rect.height <= 0 ||
    rect.bottom <= 0 ||
    rect.right <= 0 ||
    rect.top >= window.innerHeight ||
    rect.left >= window.innerWidth
  ) {
    return false;
  }
  const scrollport = element.closest(
    "[data-live-thread], [data-inbox-pane-scroller], [data-margin-sheet]"
  );
  if (scrollport === null) return true;
  const clip = scrollport.getBoundingClientRect();
  return rect.bottom > clip.top && rect.top < clip.bottom;
}

function elementDraw(entry: ElementPaint): Draw {
  return { at: entry.renderTime, context: { render_source: RENDER_SOURCE.element } };
}

function boundedDraw(lower: number, at: number): Draw {
  return { at, context: { render_bound_ms: at - lower, render_source: RENDER_SOURCE.frameBound } };
}

const DRAW_ATTRIBUTES = [
  "aria-hidden",
  "class",
  "data-markdown-pending",
  "elementtiming",
  "hidden",
];

/** A mutation or scroll queues a sample, not a timer that polls an unchanged page. */
function watchDrawFrames(
  root: Node,
  drawn: (entry: ElementPaint) => void,
  sample: () => void,
  watchScroll: boolean,
  attributeFilter = DRAW_ATTRIBUTES
) {
  let frame = 0;
  let watching = true;
  const observer = new MutationObserver(queue);
  function queue() {
    if (!watching || frame !== 0) return;
    frame = requestAnimationFrame(() => {
      frame = 0;
      acceptDraws(elementObserver?.takeRecords() ?? []);
      if (watching) sample();
    });
  }
  const pause = () => {
    if (!watching) return;
    watching = false;
    observer.disconnect();
    if (watchScroll) window.removeEventListener("scroll", queue, true);
    if (frame !== 0) cancelAnimationFrame(frame);
  };
  drawings.add(drawn);
  observer.observe(root, {
    attributeFilter,
    attributes: true,
    characterData: true,
    childList: true,
    subtree: true,
  });
  if (watchScroll) window.addEventListener("scroll", queue, { capture: true, passive: true });
  queue();
  return {
    pause,
    queue,
    stop: () => {
      pause();
      return drawings.delete(drawn);
    },
  };
}

/** Prefer an Element Timing paint. Otherwise report the measured two-frame upper bound, not
 * an exact paint. Only first screens hold that bound for a delayed Element Timing entry. */
function waitForDraw(
  route: RouteVisit,
  since: number,
  root: ParentNode & Node,
  selector: string,
  done: (draw: Draw) => void,
  {
    firstScreen = false,
    stopped,
    timeoutMs = PRESS_LIMIT_MS,
    watchScroll = false,
  }: { firstScreen?: boolean; stopped: () => void; timeoutMs?: number; watchScroll?: boolean }
): () => void {
  let lower: number | undefined;
  let target: Element | undefined;
  let frameBound: Draw | undefined;
  const finish = (): boolean => {
    if (!watch.stop()) return false;
    if (firstScreen) document.removeEventListener("visibilitychange", onVisibilityChange);
    clearTimeout(timeout);
    stopped();
    return true;
  };
  const output = (draw: Draw) => {
    if (finish()) done(draw);
  };
  const reportFrameBound = () => {
    if (frameBound !== undefined && stillHere(route, "allow-hidden")) output(frameBound);
    else finish();
  };
  const onVisibilityChange = () => {
    if (document.hidden) reportFrameBound();
  };
  const drawn = (entry: ElementPaint) => {
    if (
      !stillHere(route) ||
      !Number.isFinite(entry.renderTime) ||
      entry.renderTime <= since ||
      entry.element === null ||
      !root.contains(entry.element) ||
      !entry.element.matches(selector) ||
      !visible(entry.element)
    )
      return;
    if (
      frameBound !== undefined &&
      performance.now() - frameBound.at >= FIRST_SCREEN_ELEMENT_WAIT_MS
    ) {
      reportFrameBound();
      return;
    }
    output(elementDraw(entry));
  };
  const bound = () => {
    if (!stillHere(route)) {
      finish();
      return;
    }
    let result: Element | undefined;
    for (const found of root.querySelectorAll(selector)) {
      if (!visible(found)) continue;
      result = found;
      break;
    }
    if (result === undefined) {
      target = undefined;
      lower = undefined;
      return;
    }
    const at = performance.now();
    if (at <= since) {
      watch.queue();
      return;
    }
    if (target !== result || lower === undefined) {
      target = result;
      lower = at;
      watch.queue();
      return;
    }
    const draw = boundedDraw(lower, at);
    if (!firstScreen) {
      output(draw);
      return;
    }
    frameBound = draw;
    watch.pause();
    clearTimeout(timeout);
    timeout = setTimeout(reportFrameBound, FIRST_SCREEN_ELEMENT_WAIT_MS);
  };
  const watch = watchDrawFrames(root, drawn, bound, watchScroll);
  let timeout = setTimeout(finish, timeoutMs);
  if (firstScreen) document.addEventListener("visibilitychange", onVisibilityChange);
  return finish;
}

let cancelFirstScreen: (() => void) | undefined;
interface NamedDraw {
  readonly cancel: () => void;
  readonly leaveView: () => void;
}
const namedDraws = new Set<NamedDraw>();

function clearNamedPresses(reason: "identity" | "view"): void {
  for (const draw of namedDraws) {
    if (reason === "identity") draw.cancel();
    else draw.leaveView();
  }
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
  sends.clear();
  for (const cancel of liveDraws.keys()) cancel();
}

export function startBrowserVisit(
  path: string,
  pattern: string,
  screen: BrowserScreen | undefined,
  issueKey: string | undefined,
  liveSession: string | null
): void {
  if (!rumTracking() || visit?.path === path) return;
  const start =
    firstVisit && initialPath === path
      ? 0
      : navigationPress?.path === path ||
          (navigationPress?.path === visit?.path && location.pathname === path)
        ? navigationPress?.at
        : undefined;
  firstVisit = false;
  navigationPress = undefined;
  cancelFirstScreen?.();
  clearNamedPresses("view");
  for (const cancel of liveDraws.keys()) cancel();
  const route = { issueKey, liveSession, path, pattern, screen };
  visit = route;
  startRumView(pattern);
  const main = document.getElementById("main-content");
  if (screen === undefined || start === undefined || main === null || document.hidden) return;
  cancelFirstScreen = waitForDraw(
    route,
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
      firstScreen: true,
      stopped: () => {
        cancelFirstScreen = undefined;
      },
    }
  );
}

export interface NamedPress {
  readonly name: NamedPressName;
  readonly started: number;
  readonly eventType: string;
  readonly target: EventTarget | null;
  readonly visit: RouteVisit;
  attempted: boolean;
  readonly answerId: string | undefined;
  readonly previousAnswerAt: string | undefined;
  result?: NamedWriteResult;
  requestStartedAt?: number;
  request?: { id: string; route: PressRoute; at: number; ms: number };
}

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
    if (route.screen !== "live" || route.liveSession === null) return;
  } else if (route.issueKey === undefined || route.issueKey !== issueKey) {
    return;
  }
  let answerId: string | undefined;
  let previousAnswerAt: string | undefined;
  if (name === TIMING_MARK.askAnswer) {
    // An issue visit covers every tab and the margin. Only the Conversation panel owns this mark.
    const form =
      event.target instanceof Element
        ? event.target.closest(`#main-content ${CONVERSATION_PANEL} [data-ask-answer-form]`)
        : null;
    answerId = form?.getAttribute("data-ask-answer-form") ?? undefined;
    if (answerId === undefined || !UUID.test(answerId)) return;
    // Changing an answer hides the completion while the form is open.
    previousAnswerAt = form?.getAttribute("data-ask-answer-at") ?? undefined;
  }
  return {
    answerId,
    attempted: false,
    eventType: event.type,
    name,
    previousAnswerAt,
    started: event.timeStamp,
    target: event.target,
    visit: route,
  };
}

function pressInTime(press: NamedPress, at = performance.now()): boolean {
  const elapsed = at - press.started;
  return elapsed >= 0 && elapsed < PRESS_LIMIT_MS;
}

function recent(press: NamedPress): boolean {
  return pressInTime(press) && stillHere(press.visit);
}

const namedWrites = new Map<string, NamedPress>();

/** Only the write the UI started with this key can consume the press. Retries never rearm it. */
export function registerNamedWrite(key: string, press: NamedPress | undefined): void {
  if (press === undefined || press.attempted || !recent(press)) return;
  if (namedWrites.size === PRESS_LIMIT) {
    const oldest = namedWrites.keys().next().value;
    if (oldest !== undefined) namedWrites.delete(oldest);
  }
  namedWrites.set(key, press);
}

function takeNamedWrite(key: string, route: WritePressRoute): NamedPress | undefined {
  const press = namedWrites.get(key);
  if (
    press === undefined ||
    press.name === TIMING_MARK.inboxOpen ||
    DISPATCH_TIMING_POST_ROUTES[TIMED_WRITE_ROUTE_KEY[press.name]] !== route
  ) {
    return;
  }
  namedWrites.delete(key);
  if (!press.attempted && recent(press)) return press;
}

/** Install the observers before the first transport attempt, without starting its clock. */
export function prepareNamedRequest(press: NamedPress): boolean {
  if (press.attempted) return false;
  press.attempted = true;
  if (!recent(press)) return false;
  startWatchingNamedWrite(press);
  return true;
}

export function startNamedRequest(press: NamedPress): number {
  const at = performance.now();
  press.requestStartedAt = at;
  return at;
}

export function finishNamedRequest(
  press: NamedPress,
  route: PressRoute,
  startedAt: number,
  id: string | null
): void {
  const at = performance.now();
  if (
    id !== null &&
    TIMING_UUID.test(id) &&
    pressInTime(press, at) &&
    (press.result !== undefined ? rumTracking() : stillHere(press.visit)) &&
    at > startedAt
  ) {
    press.request = { at, id, ms: at - startedAt, route };
  } else {
    cancelNamedWriteResult(press);
  }
}

/** Redisplay from a different cache entry, route, or already painted row is not this result. */
export function drawNamedResult(
  press: NamedPress,
  selector: string,
  isCurrent?: () => boolean
): (() => void) | undefined {
  const root = document.getElementById("main-content");
  const request = press.request;
  if (root === null || request === undefined || !recent(press)) return;
  if (namedDraws.size === PRESS_LIMIT) namedDraws.values().next().value?.cancel();
  const route = press.visit;
  const cancel = waitForDraw(
    route,
    request.at,
    root,
    selector,
    (draw) => {
      if (press.request === request && recent(press) && isCurrent?.() !== false) {
        emitNamedResult(press, draw);
      }
    },
    {
      stopped: () => namedDraws.delete(watcher),
      timeoutMs: PRESS_LIMIT_MS - (performance.now() - press.started),
      watchScroll: true,
    }
  );
  const watcher = { cancel, leaveView: cancel };
  namedDraws.add(watcher);
  return cancel;
}

function emitNamedResult(press: NamedPress, draw: Draw, viewTiming?: PressEventTiming): void {
  const request = press.request;
  if (request === undefined) return;
  delete press.request;
  const onPressView = stillHere(press.visit, "allow-hidden");
  const timing = visit === press.visit ? namedPressEventTiming(press) : viewTiming;
  const { issueKey, pattern } = press.visit;
  rumMark(press.name, {
    ...draw.context,
    duration_ms: draw.at - press.started,
    request_id: request.id,
    request_ms: request.ms,
    request_route: request.route,
    ...timing,
    ...(issueKey === undefined ? {} : { issue_key: issueKey }),
    press_to_mark_ms: performance.now() - press.started,
    ...(onPressView ? {} : { press_view: pattern }),
  });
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
const SAVED_TURN = `[data-message-id^="${DISPATCH_TURN_PREFIX}"]`;
const USER_TURN = "[data-agent-turn=user]";
const SEND_ROW = `${USER_TURN}${SAVED_TURN}`;
const TURN_CONTENT = "[elementtiming=agent-live-content]";
const SEND_RESULT = `${SEND_ROW} ${TURN_CONTENT}`;
const NAMED_DRAW_ATTRIBUTES = [
  ...DRAW_ATTRIBUTES,
  "data-agent-turn",
  "data-ask-answer-at",
  "data-ask-answer-result",
  "data-issue-comment-result",
  "data-message-id",
];

interface NamedDrawTargets {
  readonly root: Element;
  readonly scan: (found: (element: Element) => void) => void;
  readonly keyOf: (element: Element) => string | undefined;
  readonly narrow: (key: string) => void;
  readonly current: () => boolean;
  readonly excluded: ReadonlySet<string>;
}

function savedRowTargets(press: NamedPress): NamedDrawTargets | undefined {
  const main = document.getElementById("main-content");
  if (main === null) return;
  const live = press.name === TIMING_MARK.liveSend;
  const answerId = press.answerId;
  const root = live
    ? main.querySelector("[data-front=true]")
    : answerId === undefined
      ? main
      : main.querySelector(CONVERSATION_PANEL);
  if (root === null) return;
  const session = root.getAttribute("data-session-id");
  if (live && session !== null && session !== press.visit.liveSession) return;
  const rowSelector =
    answerId === undefined ? COMMENT_ROW : `[data-ask-answer-result="${answerId}"]`;
  const rowKey = (row: Element) => {
    if (answerId !== undefined) return row.getAttribute("data-ask-answer-at") || undefined;
    const id = live
      ? row.getAttribute("data-message-id")?.slice(DISPATCH_TURN_PREFIX.length)
      : row.getAttribute("data-issue-comment-result");
    return id && UUID.test(id) ? id : undefined;
  };
  // Exclude identities, not DOM nodes: a pre-existing saved row can be remounted or revealed.
  const excluded = new Set<string>();
  if (press.previousAnswerAt !== undefined) excluded.add(press.previousAnswerAt);
  for (const row of (live ? main : root).querySelectorAll(live ? SAVED_TURN : rowSelector)) {
    const key = rowKey(row);
    if (key !== undefined) excluded.add(key);
  }
  const selector = live ? SEND_RESULT : rowSelector;
  let scanSelector = selector;
  return {
    current: () => !live || root.matches("[data-front=true]"),
    excluded,
    keyOf: (element) => {
      if (!element.matches(selector)) return;
      const row = live ? element.closest(SEND_ROW) : element;
      if (row !== null && root.contains(row)) return rowKey(row);
    },
    narrow: (key) => {
      if (live) scanSelector = `${USER_TURN}[data-message-id="${dispatchId(key)}"] ${TURN_CONTENT}`;
      else if (answerId === undefined) scanSelector = `[data-issue-comment-result="${key}"]`;
      // An answer's selector is already narrowed to the ask. Its key is checked verbatim.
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

function startWatchingNamedWrite(press: NamedPress): void {
  if (press.name === TIMING_MARK.inboxOpen) return;
  const targets = savedRowTargets(press);
  if (targets === undefined || !targets.root.isConnected) return;
  if (namedDraws.size === PRESS_LIMIT) namedDraws.values().next().value?.cancel();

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
    // Leave the old surface without losing a draw that the pending response can still confirm.
    // A candidate seen in only one frame has not given a draw measurement.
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
      // A later measurement could not prove it was the first for an omitted candidate.
      cancel();
      return;
    }
    candidates.set(key, candidate);
  };
  const keyOf = (element: Element): string | undefined => {
    if (!namedDraws.has(watcher) || !root.contains(element)) return;
    const key = targets.keyOf(element);
    if (
      key !== undefined &&
      (confirmed === undefined || key === confirmed) &&
      !targets.excluded.has(key)
    ) {
      return key;
    }
  };
  const surfaceIsCurrent = () => root.isConnected && targets.current();
  const drawn = (entry: ElementPaint) => {
    const since = press.requestStartedAt;
    if (since === undefined || entry.element === null) return;
    const key = keyOf(entry.element);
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
      const key = keyOf(element);
      if (key === undefined) return;
      const prior = candidates.get(key);
      if (prior !== undefined && (!("lower" in prior) || prior.frame === frame)) return;
      if (!visible(element)) return;
      if (prior?.element === element && prior.frame === frame - 1) {
        keep(key, boundedDraw(prior.lower, at));
      } else {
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
  const watch = watchDrawFrames(root, drawn, sample, true, NAMED_DRAW_ATTRIBUTES);
  const timeout = setTimeout(cancel, PRESS_LIMIT_MS - (performance.now() - press.started));
  document.addEventListener("visibilitychange", onVisibilityChange);
  const watcher = {
    cancel,
    leaveView: () => {
      leaveView();
      if (visit === press.visit && candidates.size !== 0) viewTiming = namedPressEventTiming(press);
    },
  };
  namedDraws.add(watcher);
  press.result = {
    cancel,
    confirm: (key) => {
      if (targets.excluded.has(key)) return cancel();
      if (!stillHere(press.visit) || !surfaceIsCurrent()) leaveView();
      confirmed = key;
      targets.narrow(key);
      for (const candidate of candidates.keys()) {
        if (candidate !== key) candidates.delete(candidate);
      }
      if (drawings.has(drawn) && recent(press)) acceptDraws(elementObserver?.takeRecords() ?? []);
      emit();
      if (!drawings.has(drawn)) cancel();
    },
  };
}

function cancelNamedWriteResult(press: NamedPress): void {
  press.result?.cancel();
}

export function recordNamedWriteAnswer(press: NamedPress, answer: unknown): void {
  if (press.request === undefined || typeof answer !== "object" || answer === null) {
    cancelNamedWriteResult(press);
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
  } else if ("id" in answer && typeof answer.id === "string" && UUID.test(answer.id)) {
    press.result?.confirm(answer.id);
    return;
  }
  cancelNamedWriteResult(press);
}

const UUID = /^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/i;

interface SendTiming {
  readonly pressedAt: number;
  readonly view: string;
  attempts: number;
  durationMs?: number;
}

const sends = new Map<string, SendTiming>();

export function recordSendPress(
  sessionId: string,
  key: string,
  pressedAt: number | undefined
): void {
  if (pressedAt === undefined || visit?.liveSession !== sessionId || !stillHere(visit)) return;
  // The write store owns the request, including retries; this only holds timings in memory.
  if (sends.size === 128) {
    const oldest = sends.keys().next().value;
    if (oldest !== undefined) sends.delete(oldest);
  }
  sends.set(key, { attempts: 0, pressedAt, view: visit.pattern });
}

function recordSendAnswer(key: string, send: SendTiming, answer: unknown, replayed: boolean): void {
  if (sends.get(key) !== send || send.attempts === 0) return;
  if (
    typeof answer !== "object" ||
    answer === null ||
    !("id" in answer) ||
    typeof answer.id !== "string" ||
    !UUID.test(answer.id)
  )
    return;
  sends.delete(key);
  // Datadog's view is where the answer arrived. The delivery report uses the view at the press.
  // A replayed write answer does not tell us which HTTP attempt actually made the write.
  // A replay header also proves at least two attempts if this tab did not send the first.
  const attempts = replayed ? Math.max(2, send.attempts) : send.attempts;
  rumMark(TIMING_MARK.send, {
    message_id: answer.id,
    request_attempts: attempts,
    send_view: send.view,
    ...(attempts === 1 && send.durationMs !== undefined && send.durationMs > 0
      ? { duration_ms: send.durationMs }
      : {}),
  });
}

/** The transport reports boundaries; all of the timing state belongs to this module. */
export interface BrowserRequestTiming {
  headers(): [string, string] | undefined;
  sent(): void;
  received(response: Response): void;
  answered(response: Response, value: unknown): void;
  failed(): void;
}

const TIMING_HEADER: [string, string] = [DISPATCH_TIMING_HEADER, "1"];

function timeRequest(
  route: PressRoute,
  press: NamedPress | undefined,
  key?: string,
  send?: SendTiming
): BrowserRequestTiming | undefined {
  if (press === undefined && send === undefined) return;
  let named = false;
  return {
    headers() {
      named = press !== undefined && prepareNamedRequest(press);
      return named ? TIMING_HEADER : undefined;
    },
    sent() {
      if (named && press !== undefined) startNamedRequest(press);
      if (send !== undefined && ++send.attempts === 1) {
        send.durationMs = performance.now() - send.pressedAt;
      }
    },
    received(response) {
      if (response.redirected) named = false;
    },
    answered(response, value) {
      const replayed = response.headers.has(IDEMPOTENCY_REPLAYED_HEADER);
      if (key !== undefined && send !== undefined) recordSendAnswer(key, send, value, replayed);
      if (press === undefined) return;
      if (named && !replayed && press.requestStartedAt !== undefined) {
        finishNamedRequest(
          press,
          route,
          press.requestStartedAt,
          response.headers.get(DISPATCH_TIMING_ID_HEADER)
        );
        if (key !== undefined) recordNamedWriteAnswer(press, value);
      } else {
        cancelNamedWriteResult(press);
      }
    },
    failed() {
      if (press !== undefined) cancelNamedWriteResult(press);
    },
  };
}

export function timeInboxRead(
  route: InboxPressRoute,
  press: NamedPress | undefined
): BrowserRequestTiming | undefined {
  if (press?.name === TIMING_MARK.inboxOpen && !press.attempted && recent(press)) {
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
    takeNamedWrite(key, route),
    key,
    route === DISPATCH_TIMING_POST_ROUTES.live ? sends.get(key) : undefined
  );
}

const liveDraws = new Map<() => void, ReadonlySet<string>>();

function hasReplyOutput(frame: Extract<AgentStreamFrame, { kind: "message" }>): boolean {
  return (
    frame.message.role === "assistant" &&
    frame.message.parts.some(
      (part) => (part.type === "text" || part.type === "reasoning") && part.text.trim() !== ""
    )
  );
}

/** Each subscription remembers which replies it already heard, even out of view or on replay. */
export function trackLiveDisplay(sessionId: string) {
  if (!rumTracking()) return;
  let seen: Set<string> | undefined;
  const cancelDraws = () => {
    if (seen === undefined) return;
    for (const [cancel, owner] of liveDraws) {
      if (owner === seen) cancel();
    }
  };
  return {
    cancelDraws,
    beginReplay() {
      cancelDraws();
      const previous = seen;
      seen = undefined;
      if (!rumTracking()) return;
      // Keep only replies still in the session's replay. A long-lived view does not retain old
      // message IDs through each socket rotation.
      return (frame: AgentStreamFrame) => {
        if (
          frame.kind === "message" &&
          (previous?.has(frame.message.id) || hasReplyOutput(frame))
        ) {
          seen ??= new Set<string>();
          seen.add(frame.message.id);
        }
      };
    },
    observe(frame: AgentStreamFrame, receivedAt: number, roundTripMs?: number) {
      if (frame.kind !== "message" || !rumTracking() || !hasReplyOutput(frame)) return;
      const { id } = frame.message;
      if (seen?.has(id)) return;
      seen ??= new Set<string>();
      seen.add(id);
      const route = visit;
      if (route?.liveSession !== sessionId || !stillHere(route)) return;
      const main = document.getElementById("main-content");
      if (main === null) return;
      // If someone is reading earlier turns, don't accumulate observers for unseen new output.
      if (liveDraws.size === 16) liveDraws.keys().next().value?.();
      const selector = `[data-front=true] [data-agent-turn=assistant][data-message-id="${CSS.escape(id)}"] ${TURN_CONTENT}`;
      const output: LiveOutput = {
        publishedAt: frame.publishedAt,
        receivedAt,
        relayedAt: frame.relayedAt,
        roundTripMs,
      };
      const cancel = waitForDraw(
        route,
        receivedAt,
        main,
        selector,
        (draw) => {
          const timing = displayTiming(output, draw.at);
          if ("reason" in timing)
            rumMark(TIMING_MARK.displayMissing, { count: 1, reason: timing.reason });
          else rumMark(TIMING_MARK.display, { ...timing, ...draw.context });
        },
        { stopped: () => liveDraws.delete(cancel) }
      );
      liveDraws.set(cancel, seen);
    },
  };
}
