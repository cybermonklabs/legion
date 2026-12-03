import { DISPATCH_TURN_PREFIX, dispatchId } from "../features/agent-view/dispatch-marks";
import { rumMark, rumTracking, setRumUser, startRumView } from "./rum";

const FIRST_SCREEN_TARGETS = {
  inbox: "#main-content [elementtiming=inbox-content]",
  issue:
    "#main-content [elementtiming=issue-page-row], #main-content [elementtiming=issue-page-content]",
  live: "#main-content [data-front=true] [elementtiming=agent-live-content]",
} as const;
const FIRST_SCREEN_ELEMENT_WAIT_MS = 1_000;

const WRITE_PRESS_ROUTES = {
  "dispatch.agent-live.send": "/api/v1/agents/{session_id}/messages",
  "dispatch.issue.answer": "/api/v1/asks/{id}/answer",
  "dispatch.issue.comment": "/api/v1/issues/{key}/comments",
} as const;

export type InboxPressRoute =
  | "/api/v1/agents/{session_id}/messages"
  | "/api/v1/artifacts/{id}/comments"
  | "/api/v1/asks/{id}"
  | "/api/v1/issues/{key}/comments"
  | "/api/v1/issues/{key}/messages";

type WritePressName = keyof typeof WRITE_PRESS_ROUTES;
type PressName = WritePressName | "dispatch.inbox.open";
export type PressRoute = InboxPressRoute | (typeof WRITE_PRESS_ROUTES)[WritePressName];
const PRESS_LIMIT_MS = 15_000;
const PRESS_LIMIT = 32;
export const DISPATCH_TIMING = "Dispatch-Timing";
export const DISPATCH_TIMING_ID = "Dispatch-Timing-Id";
const TIMING_UUID = /^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/;

type Screen = keyof typeof FIRST_SCREEN_TARGETS;

interface RouteVisit {
  readonly path: string;
  readonly pattern: string;
  readonly liveSession: string | null;
  readonly issueKey: string | undefined;
  readonly screen: Screen | undefined;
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
  readonly context:
    | { render_source: "element" }
    | { render_source: "frame_bound"; render_bound_ms: number };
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
    "[data-live-thread], [data-testid=inbox-pane-scroller], [data-testid=margin-sheet]"
  );
  if (scrollport === null) return true;
  const clip = scrollport.getBoundingClientRect();
  return rect.bottom > clip.top && rect.top < clip.bottom;
}

function elementDraw(entry: ElementPaint): Draw {
  return { at: entry.renderTime, context: { render_source: "element" } };
}

function boundedDraw(lower: number, at: number): Draw {
  return { at, context: { render_bound_ms: at - lower, render_source: "frame_bound" } };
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

// A frame-only target returns undefined while pending and null if its surface is gone.
type DrawTarget = string | Element | (() => Element | null | undefined);

/** Prefer an Element Timing paint. Otherwise report the measured two-frame upper bound, not
 * an exact paint. Only first screens hold that bound for a delayed Element Timing entry. */
function waitForDraw(
  route: RouteVisit,
  since: number,
  root: ParentNode & Node,
  targetOf: DrawTarget,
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
      typeof targetOf === "function" ||
      !stillHere(route) ||
      !Number.isFinite(entry.renderTime) ||
      entry.renderTime <= since ||
      entry.element === null ||
      !root.contains(entry.element) ||
      (typeof targetOf === "string"
        ? !entry.element.matches(targetOf)
        : entry.element !== targetOf) ||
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
    if (typeof targetOf === "function") {
      const found = targetOf();
      if (found === null) {
        finish();
        return;
      }
      result = found;
    } else if (typeof targetOf === "string") {
      for (const found of root.querySelectorAll(targetOf)) {
        if (!visible(found)) continue;
        result = found;
        break;
      }
    } else if (root.contains(targetOf) && visible(targetOf)) {
      result = targetOf;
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
const namedDraws = new Map<() => void, () => void>();

function clearNamedPresses(reason: "identity" | "view"): void {
  for (const end of reason === "identity" ? namedDraws.keys() : namedDraws.values()) end();
  namedWrites.clear();
  pendingAnswerRemovals = new WeakMap();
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
  for (const cancel of liveDraws.values()) cancel();
}

export function startBrowserVisit(
  path: string,
  pattern: string,
  screen: Screen | undefined,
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
  for (const cancel of liveDraws.values()) cancel();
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
      rumMark("dispatch.first-screen", {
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
  readonly name: PressName;
  readonly started: number;
  readonly eventType: string;
  readonly target: EventTarget | null;
  readonly visit: RouteVisit;
  attempted: boolean;
  answerTarget?: NamedAnswerTarget;
  result?: NamedWriteResult;
  requestStartedAt?: number;
  request?: { id: string; route: PressRoute; at: number; ms: number };
}

export function beginNamedPress(
  name: PressName,
  event: Pick<Event, "isTrusted" | "target" | "timeStamp" | "type"> | undefined,
  issueKey?: string | null
): NamedPress | undefined {
  const route = visit;
  if (event?.isTrusted !== true || route === undefined || !stillHere(route)) return;
  if (name === "dispatch.inbox.open") {
    if (route.screen !== "inbox") return;
  } else if (name === "dispatch.agent-live.send") {
    if (route.screen !== "live" || route.liveSession === null) return;
  } else if (route.issueKey === undefined || route.issueKey !== issueKey) {
    return;
  }
  return {
    attempted: false,
    eventType: event.type,
    name,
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

export function takeNamedWrite(key: string, route: string): NamedPress | undefined {
  const press = namedWrites.get(key);
  if (
    press === undefined ||
    press.name === "dispatch.inbox.open" ||
    WRITE_PRESS_ROUTES[press.name] !== route
  ) {
    return;
  }
  namedWrites.delete(key);
  return press;
}

/** A form may submit synchronously by click or from its key handler. A later submit is not that press. */
export function rememberTrustedPress(slot: { current: Event | undefined }, event: Event): void {
  if (!event.isTrusted || !rumTracking()) return;
  slot.current = event;
  setTimeout(() => {
    if (slot.current === event) slot.current = undefined;
  }, 0);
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

function namedResultRoot(press: NamedPress, target: string | Element): Element | null {
  const main = document.getElementById("main-content");
  if (main === null) return null;
  const margin =
    press.name === "dispatch.issue.answer" && typeof target !== "string"
      ? target.closest("[data-testid=desktop-margin-shell]")
      : null;
  return margin !== null && margin.parentElement === main.parentElement ? margin : main;
}

/** Redisplay from a different cache entry, route, or already painted row is not this result. */
export function drawNamedResult(
  press: NamedPress,
  target: string | Element,
  isCurrent?: () => boolean
): (() => void) | undefined {
  const root = namedResultRoot(press, target);
  if (root !== null) return waitForNamedResult(press, root, target, isCurrent);
}

function waitForNamedResult(
  press: NamedPress,
  root: Element,
  target: DrawTarget,
  isCurrent?: () => boolean
): (() => void) | undefined {
  const request = press.request;
  if (request === undefined || !recent(press)) return;
  if (namedDraws.size === PRESS_LIMIT) namedDraws.keys().next().value?.();
  const route = press.visit;
  const cancel = waitForDraw(
    route,
    request.at,
    root,
    target,
    (draw) => {
      if (press.request === request && recent(press) && isCurrent?.() !== false) {
        emitNamedResult(press, draw);
      }
    },
    {
      stopped: () => namedDraws.delete(cancel),
      timeoutMs: PRESS_LIMIT_MS - (performance.now() - press.started),
      watchScroll: true,
    }
  );
  namedDraws.set(cancel, cancel);
  return cancel;
}

function emitNamedResult(press: NamedPress, draw: Draw, viewTiming?: NamedPressEventParts): void {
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

interface NamedPressEventParts {
  readonly event_duration_ms: number;
  readonly input_delay_ms: number;
  readonly presentation_ms: number;
  readonly processing_ms: number;
}

function namedPressEventTiming(press: NamedPress): NamedPressEventParts | undefined {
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

let pendingAnswerRemovals = new WeakMap<object, NamedPress>();

export interface NamedAnswerDraw {
  readonly id: string;
  readonly at: string;
  readonly element: Element;
}

interface NamedAnswerTarget {
  readonly id: string;
  readonly previousAt: string | undefined;
  readonly root: Element | null;
  readonly surface: { current: NamedAnswerDraw | undefined };
  // A null removal means the pressed row could not be identified. Never fall back to a card.
  readonly removal: { row: Element; region: Element } | null | undefined;
}

/** The form survives replacement of its open body with the saved answer's body. */
export function captureNamedAnswer(
  press: NamedPress,
  id: string,
  previousAt: string | undefined,
  surface: NamedAnswerTarget["surface"],
  removesRow: boolean
): void {
  if (!(press.target instanceof Element)) return;
  const root = namedResultRoot(press, press.target);
  const row = removesRow ? press.target.closest(OPEN_MARGIN_ASK) : null;
  const region = row?.closest("[data-margin-review]");
  const removal =
    row?.getAttribute("data-margin-item") === id && region != null ? { region, row } : null;
  press.answerTarget = { id, previousAt, removal: removesRow ? removal : undefined, root, surface };
}

const OPEN_MARGIN_ASK = "[data-margin-item][data-margin-section=needs-you]";

/** Only the form handling this exact response can observe its deferred Inbox removal. */
export function watchNamedAnswerRemoval(answer: object): void {
  const press = pendingAnswerRemovals.get(answer);
  if (press === undefined) return;
  pendingAnswerRemovals.delete(answer);
  const target = press.answerTarget;
  if (target === undefined || target.root === null || target.removal == null || !recent(press))
    return;
  const { root, removal } = target;
  const { region, row } = removal;
  const regionIsVisible = () => root.isConnected && root.contains(region) && visible(region);
  if (
    !region.contains(row) ||
    !row.matches(OPEN_MARGIN_ASK) ||
    row.getAttribute("data-margin-item") !== target.id ||
    !regionIsVisible() ||
    !visible(row)
  ) {
    return;
  }
  waitForNamedResult(press, root, () => {
    if (!regionIsVisible()) return null;
    return row.isConnected ? undefined : region;
  });
}

const COMMENT_ROW = "[data-issue-comment-result]";
const SAVED_TURN = `[data-message-id^="${DISPATCH_TURN_PREFIX}"]`;
const USER_TURN = "[data-testid=agent-message-user]";
const SEND_ROW = `${USER_TURN}${SAVED_TURN}`;
const TURN_CONTENT = "[elementtiming=agent-live-content]";
const SEND_RESULT = `${SEND_ROW} ${TURN_CONTENT}`;
const NAMED_DRAW_ATTRIBUTES = [...DRAW_ATTRIBUTES, "data-issue-comment-result", "data-message-id"];

interface NamedDrawTargets {
  readonly root: Element;
  readonly scan: (found: (element: Element) => void) => void;
  readonly keyOf: (element: Element) => string | undefined;
  readonly narrow?: (key: string) => void;
  readonly current?: () => boolean;
  readonly excluded?: ReadonlySet<string>;
}

function answerTargets(answer: NamedAnswerTarget): NamedDrawTargets | undefined {
  const { root, removal, surface } = answer;
  if (root === null || removal !== undefined) return;
  const atRequest = surface.current?.at;
  return {
    keyOf: (element) => {
      const result = surface.current;
      if (
        result?.element === element &&
        result.id === answer.id &&
        result.at !== answer.previousAt &&
        result.at !== atRequest
      ) {
        return result.at;
      }
    },
    root,
    scan: (found) => {
      if (surface.current !== undefined) found(surface.current.element);
    },
  };
}

function savedRowTargets(press: NamedPress): NamedDrawTargets | undefined {
  const main = document.getElementById("main-content");
  if (main === null) return;
  const live = press.name === "dispatch.agent-live.send";
  const root = live ? main.querySelector("[data-front=true]") : main;
  if (root === null) return;
  const session = root.getAttribute("data-session-id");
  if (live && session !== null && session !== press.visit.liveSession) return;
  const rowKey = (row: Element) => {
    const id = live
      ? row.getAttribute("data-message-id")?.slice(DISPATCH_TURN_PREFIX.length)
      : row.getAttribute("data-issue-comment-result");
    return id && UUID.test(id) ? id : undefined;
  };
  // Exclude identities, not DOM nodes: a pre-existing saved row can be remounted or revealed.
  const excluded = new Set<string>();
  for (const row of main.querySelectorAll(live ? SAVED_TURN : COMMENT_ROW)) {
    const id = rowKey(row);
    if (id !== undefined) excluded.add(id);
  }
  const selector = live ? SEND_RESULT : COMMENT_ROW;
  let scanSelector = selector;
  return {
    current: () => !live || root.matches("[data-front=true]"),
    excluded,
    keyOf: (element) => {
      if (!element.matches(selector)) return;
      const row = live ? element.closest(SEND_ROW) : element;
      if (row !== null && root.contains(row)) return rowKey(row);
    },
    narrow: (id) => {
      // The response ID has already passed UUID validation.
      scanSelector = live
        ? `${USER_TURN}[data-message-id="${dispatchId(id)}"] ${TURN_CONTENT}`
        : `[data-issue-comment-result="${id}"]`;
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
  if (press.name === "dispatch.inbox.open") return;
  const targets =
    press.name === "dispatch.issue.answer"
      ? press.answerTarget && answerTargets(press.answerTarget)
      : savedRowTargets(press);
  if (targets === undefined || !targets.root.isConnected) return;
  if (namedDraws.size === PRESS_LIMIT) namedDraws.keys().next().value?.();

  const { root } = targets;
  const candidates = new Map<string, CandidateDraw>();
  let confirmed: string | undefined;
  let viewTiming: NamedPressEventParts | undefined;
  let frame = 0;
  const cancel = () => {
    if (!namedDraws.delete(cancel)) return;
    watch.stop();
    document.removeEventListener("visibilitychange", onVisibilityChange);
    clearTimeout(timeout);
    delete press.result;
    candidates.clear();
  };
  const freeze = () => {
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
    if (document.hidden) freeze();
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
    if (!namedDraws.has(cancel) || !root.contains(element)) return;
    const key = targets.keyOf(element);
    if (
      key !== undefined &&
      (confirmed === undefined || key === confirmed) &&
      !targets.excluded?.has(key)
    ) {
      return key;
    }
  };
  const surfaceIsCurrent = () => root.isConnected && targets.current?.() !== false;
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
    if (!stillHere(press.visit) || !surfaceIsCurrent()) return freeze();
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
  namedDraws.set(cancel, () => {
    freeze();
    if (visit === press.visit && candidates.size !== 0) viewTiming = namedPressEventTiming(press);
  });
  press.result = {
    cancel,
    confirm: (key) => {
      if (targets.excluded?.has(key)) return cancel();
      if (!stillHere(press.visit) || !surfaceIsCurrent()) freeze();
      confirmed = key;
      targets.narrow?.(key);
      for (const candidate of candidates.keys()) {
        if (candidate !== key) candidates.delete(candidate);
      }
      if (drawings.has(drawn) && recent(press)) acceptDraws(elementObserver?.takeRecords() ?? []);
      emit();
      if (!drawings.has(drawn)) cancel();
    },
  };
}

export function cancelNamedWriteResult(press: NamedPress): void {
  press.result?.cancel();
}

export function recordNamedWriteAnswer(press: NamedPress, answer: unknown): void {
  if (press.request === undefined || typeof answer !== "object" || answer === null) {
    cancelNamedWriteResult(press);
    return;
  }
  if (press.name === "dispatch.issue.answer") {
    const target = press.answerTarget;
    if (
      target !== undefined &&
      "id" in answer &&
      answer.id === target.id &&
      "state" in answer &&
      answer.state === "answered" &&
      "answer" in answer &&
      typeof answer.answer === "object" &&
      answer.answer !== null &&
      "at" in answer.answer &&
      typeof answer.answer.at === "string" &&
      answer.answer.at !== "" &&
      answer.answer.at !== target.previousAt
    ) {
      if (target.removal === undefined) press.result?.confirm(answer.answer.at);
      else if (target.removal !== null) pendingAnswerRemovals.set(answer, press);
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

export function recordSendRequest(key: string): void {
  const send = sends.get(key);
  if (send === undefined) return;
  if (++send.attempts === 1) send.durationMs = performance.now() - send.pressedAt;
}

export function recordSendAnswer(key: string, answer: unknown, replayed: boolean): void {
  const send = sends.get(key);
  if (send === undefined || send.attempts === 0) return;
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
  rumMark("dispatch.send", {
    message_id: answer.id,
    request_attempts: attempts,
    send_view: send.view,
    ...(attempts === 1 && send.durationMs !== undefined && send.durationMs > 0
      ? { duration_ms: send.durationMs }
      : {}),
  });
}

interface LiveOutput {
  readonly receivedAt: number;
  readonly publishedAt?: number | undefined;
  readonly relayedAt?: number | undefined;
  readonly roundTripMs?: number | undefined;
}

const liveDraws = new Map<string, () => void>();

type DisplayTiming =
  | { reason: "missing_publish" | "missing_relay" | "missing_rtt" | "invalid_timing" }
  | {
      arrival_to_draw_ms: number;
      duration_ms: number;
      published_at_ms: number;
      relayed_at_ms: number;
      round_trip_ms: number;
    };

export function displayTiming(output: LiveOutput, drawAt: number): DisplayTiming {
  const { publishedAt, relayedAt, roundTripMs } = output;
  if (publishedAt === undefined) return { reason: "missing_publish" };
  if (relayedAt === undefined) return { reason: "missing_relay" };
  if (roundTripMs === undefined) return { reason: "missing_rtt" };
  const relayMs = relayedAt - publishedAt;
  const arrivalToDraw = drawAt - output.receivedAt;
  const duration = relayMs + roundTripMs / 2 + arrivalToDraw;
  if (
    !Number.isSafeInteger(publishedAt) ||
    !Number.isSafeInteger(relayedAt) ||
    !Number.isFinite(duration) ||
    publishedAt <= 0 ||
    relayMs < 0 ||
    roundTripMs <= 0 ||
    arrivalToDraw <= 0
  ) {
    return { reason: "invalid_timing" };
  }
  return {
    arrival_to_draw_ms: arrivalToDraw,
    duration_ms: duration,
    published_at_ms: publishedAt,
    relayed_at_ms: relayedAt,
    round_trip_ms: roundTripMs,
  };
}

export function recordLiveOutput(sessionId: string, id: string, output: LiveOutput): void {
  const route = visit;
  if (route?.liveSession !== sessionId || !stillHere(route) || liveDraws.has(id)) return;
  const main = document.getElementById("main-content");
  if (main === null) return;
  // If someone is reading earlier turns, don't accumulate observers for unseen new output.
  if (liveDraws.size === 16) liveDraws.values().next().value?.();
  const selector = `[data-front=true] [data-testid=agent-message-assistant][data-message-id="${CSS.escape(id)}"] [elementtiming=agent-live-content]`;
  const cancel = waitForDraw(
    route,
    output.receivedAt,
    main,
    selector,
    (draw) => {
      const timing = displayTiming(output, draw.at);
      if ("reason" in timing)
        rumMark("dispatch.display-missing", { count: 1, reason: timing.reason });
      else rumMark("dispatch.display", { ...timing, ...draw.context });
    },
    { stopped: () => liveDraws.delete(id) }
  );
  liveDraws.set(id, cancel);
}
