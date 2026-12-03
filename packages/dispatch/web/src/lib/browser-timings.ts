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
  const scrollport = element.closest("[data-live-thread], [data-testid=inbox-pane-scroller]");
  if (scrollport === null) return true;
  const clip = scrollport.getBoundingClientRect();
  return rect.bottom > clip.top && rect.top < clip.bottom;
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
    watchScroll = false,
  }: { firstScreen?: boolean; stopped: () => void; watchScroll?: boolean }
): () => void {
  let frame = 0;
  let lower: number | undefined;
  let target: Element | undefined;
  let frameBound: Draw | undefined;
  const observe = new MutationObserver(queue);
  const finish = (): boolean => {
    if (!drawings.delete(drawn)) return false;
    observe.disconnect();
    if (firstScreen) document.removeEventListener("visibilitychange", onVisibilityChange);
    if (watchScroll) window.removeEventListener("scroll", queue, true);
    if (frame !== 0) cancelAnimationFrame(frame);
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
    output({ at: entry.renderTime, context: { render_source: "element" } });
  };
  const bound = () => {
    frame = 0;
    if (!stillHere(route)) {
      finish();
      return;
    }
    acceptDraws(elementObserver?.takeRecords() ?? []);
    if (!drawings.has(drawn)) return;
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
      queue();
      return;
    }
    if (target !== result || lower === undefined) {
      target = result;
      lower = at;
      queue();
      return;
    }
    const draw: Draw = {
      at,
      context: { render_bound_ms: at - lower, render_source: "frame_bound" },
    };
    if (!firstScreen) {
      output(draw);
      return;
    }
    frameBound = draw;
    observe.disconnect();
    clearTimeout(timeout);
    timeout = setTimeout(reportFrameBound, FIRST_SCREEN_ELEMENT_WAIT_MS);
  };
  function queue() {
    if (frame === 0 && frameBound === undefined) frame = requestAnimationFrame(bound);
  }
  let timeout = setTimeout(finish, PRESS_LIMIT_MS);
  drawings.add(drawn);
  observe.observe(root, {
    attributeFilter: ["aria-hidden", "class", "data-markdown-pending", "elementtiming", "hidden"],
    attributes: true,
    characterData: true,
    childList: true,
    subtree: true,
  });
  if (firstScreen) document.addEventListener("visibilitychange", onVisibilityChange);
  if (watchScroll) window.addEventListener("scroll", queue, { capture: true, passive: true });
  queue();
  return finish;
}

let cancelFirstScreen: (() => void) | undefined;
const namedDraws = new Set<() => void>();

function clearNamedPresses(): void {
  for (const cancel of namedDraws) cancel();
  namedWrites.clear();
  recordedAnswers = new WeakMap();
  recentPresses.length = 0;
}

export function identifyBrowserUser(login: string | undefined, signingOut?: string): void {
  const change = setRumUser(login, signingOut);
  if (change === undefined) return;
  if (change !== "navigation") firstVisit = false;
  cancelFirstScreen?.();
  clearNamedPresses();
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
  clearNamedPresses();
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
  answerRemoval?: NamedAnswerRemoval;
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

function recent(press: NamedPress): boolean {
  const elapsed = performance.now() - press.started;
  return elapsed >= 0 && elapsed < PRESS_LIMIT_MS && stillHere(press.visit);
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

/** Called immediately before the first transport attempt, not when the UI queues it. */
export function startNamedRequest(press: NamedPress): number | undefined {
  if (press.attempted) return;
  press.attempted = true;
  if (recent(press)) return performance.now();
}

export function finishNamedRequest(
  press: NamedPress,
  route: PressRoute,
  startedAt: number,
  id: string | null
): void {
  const at = performance.now();
  if (id !== null && TIMING_UUID.test(id) && recent(press) && at > startedAt) {
    press.request = { at, id, ms: at - startedAt, route };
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
  if (namedDraws.size === PRESS_LIMIT) namedDraws.values().next().value?.();
  const route = press.visit;
  const cancel = waitForDraw(
    route,
    request.at,
    root,
    target,
    (draw) => {
      if (press.request !== request || !recent(press) || isCurrent?.() === false) return;
      delete press.request;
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
        if (timing !== undefined) {
          timing = undefined;
          break;
        }
        timing = entry;
      }
      rumMark(press.name, {
        ...draw.context,
        duration_ms: draw.at - press.started,
        request_id: request.id,
        request_ms: request.ms,
        request_route: request.route,
        ...(timing === undefined
          ? {}
          : {
              event_duration_ms: timing.duration,
              input_delay_ms: timing.processingStart - timing.startTime,
              presentation_ms: Math.max(
                0,
                timing.startTime + timing.duration - timing.processingEnd
              ),
              processing_ms: timing.processingEnd - timing.processingStart,
            }),
        ...(route.issueKey === undefined ? {} : { issue_key: route.issueKey }),
      });
    },
    { stopped: () => namedDraws.delete(cancel), watchScroll: true }
  );
  namedDraws.add(cancel);
  return cancel;
}

let recordedAnswers = new WeakMap<object, NamedPress>();

/** The issue card draws the exact returned answer object, not another read of the ask. */
export function drawNamedAnswer(answer: object, element: Element): (() => void) | undefined {
  const press = recordedAnswers.get(answer);
  if (press === undefined) return;
  return drawNamedResult(press, element);
}

interface NamedAnswerRemoval {
  readonly row: Element;
  readonly region: Element;
}

/** Keep the actual row and review region at the press, not selectors that could match a remount. */
export function captureNamedAnswerRemoval(press: NamedPress, askId: string): void {
  if (!(press.target instanceof Element)) return;
  const row = press.target.closest("[data-margin-item][data-margin-section=needs-you]");
  if (row === null || row.getAttribute("data-margin-item") !== askId) return;
  const region = row.closest("[data-margin-review]");
  if (region !== null) press.answerRemoval = { region, row };
}

/** An unanchored ask has no completion card here. Its result is the row leaving this region. */
export function drawNamedAnswerRemoval(answer: object): void {
  const press = recordedAnswers.get(answer);
  if (press === undefined) return;
  // This response can produce a removal mark, never a completion mark.
  recordedAnswers.delete(answer);
  if (press.answerRemoval === undefined) return;
  const { region, row } = press.answerRemoval;
  const root = namedResultRoot(press, row);
  if (
    root === null ||
    !root.contains(region) ||
    !region.contains(row) ||
    row.getAttribute("data-margin-section") !== "needs-you" ||
    !visible(row)
  ) {
    return;
  }
  waitForNamedResult(press, root, () => {
    if (!root.isConnected || !root.contains(region) || !visible(region)) return null;
    return row.isConnected ? undefined : region;
  });
}

/** The same answer was already on the card before the write returned. */
export function ignoreNamedAnswer(answer: object): void {
  recordedAnswers.delete(answer);
}

export function recordNamedWriteAnswer(press: NamedPress, answer: unknown): void {
  if (press.request === undefined || typeof answer !== "object" || answer === null) return;
  if (press.name === "dispatch.issue.answer") {
    recordedAnswers.set(answer, press);
    return;
  }
  if (!("id" in answer) || typeof answer.id !== "string" || !UUID.test(answer.id)) return;
  const id = answer.id;
  const main = document.getElementById("main-content");
  if (main === null) return;
  const live = press.name === "dispatch.agent-live.send";
  const row = live
    ? `[data-front=true] [data-testid=agent-message-user][data-message-id="dispatch:${id}"]`
    : `[data-issue-comment-result="${id}"]`;
  // A live update may have supplied the same record without the POST response.
  if (main.querySelector(row) !== null) return;
  drawNamedResult(press, live ? `${row} [elementtiming=agent-live-content]` : row);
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
