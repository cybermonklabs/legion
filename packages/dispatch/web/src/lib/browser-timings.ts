import { rumMark, rumTracking, setRumUser, startRumView } from "./rum";

const FIRST_SCREEN_TARGETS = {
  inbox: "#main-content [elementtiming=inbox-content]",
  issue:
    "#main-content [elementtiming=issue-page-row], #main-content [elementtiming=issue-page-content]",
  live: "#main-content [data-front=true] [elementtiming=agent-live-content]",
} as const;

const PRESS_TARGETS = {
  "dispatch.agent-live.help": "[data-front=true] [elementtiming=agent-help-result]",
  "dispatch.inbox.filter": "#main-content [elementtiming=inbox-filter-result]",
  "dispatch.issue.details": "[elementtiming=issue-details-result]",
} as const;

type Screen = keyof typeof FIRST_SCREEN_TARGETS;
type PressName = keyof typeof PRESS_TARGETS;

interface RouteVisit {
  readonly path: string;
  readonly pattern: string;
  readonly liveSession: string | null;
  readonly issueKey: string | undefined;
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
const presses = new Set<(entry: EventPaint) => void>();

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
  for (const entry of entries as EventPaint[]) {
    for (const press of presses) press(entry);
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

function stillHere(route: RouteVisit): boolean {
  return visit === route && rumTracking() && location.pathname === route.path && !document.hidden;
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
  const scrollport = element.closest("[data-live-thread]");
  if (scrollport === null) return true;
  const clip = scrollport.getBoundingClientRect();
  return rect.bottom > clip.top && rect.top < clip.bottom;
}

/** Prefer an Element Timing paint. For reused elements and browsers without it, report the
 * measured upper bound between two visible animation callbacks, not an exact paint time. */
function waitForDraw(
  route: RouteVisit,
  since: number,
  root: ParentNode & Node,
  selector: string,
  done: (draw: Draw) => void,
  stopped?: () => void
): () => void {
  let frame = 0;
  let lower: number | undefined;
  let target: Element | undefined;
  const observe = new MutationObserver(queue);
  const finish = () => {
    if (!drawings.delete(drawn)) return;
    observe.disconnect();
    cancelAnimationFrame(frame);
    clearTimeout(timeout);
    stopped?.();
  };
  const output = (draw: Draw) => {
    finish();
    done(draw);
  };
  const drawn = (entry: ElementPaint) => {
    if (
      !stillHere(route) ||
      !Number.isFinite(entry.renderTime) ||
      entry.renderTime <= since ||
      entry.element === null
    )
      return;
    if (root.contains(entry.element) && entry.element.matches(selector) && visible(entry.element)) {
      output({ at: entry.renderTime, context: { render_source: "element" } });
    }
  };
  const bound = () => {
    frame = 0;
    if (!stillHere(route)) return finish();
    acceptDraws(elementObserver?.takeRecords() ?? []);
    if (!drawings.has(drawn)) return;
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
      queue();
      return;
    }
    if (target === result && lower !== undefined) {
      output({ at, context: { render_bound_ms: at - lower, render_source: "frame_bound" } });
    } else {
      target = result;
      lower = at;
      queue();
    }
  };
  function queue() {
    if (frame === 0) frame = requestAnimationFrame(bound);
  }
  const timeout = setTimeout(finish, 15_000);
  drawings.add(drawn);
  observe.observe(root, {
    attributeFilter: ["aria-hidden", "class", "data-markdown-pending", "elementtiming", "hidden"],
    attributes: true,
    characterData: true,
    childList: true,
    subtree: true,
  });
  queue();
  return finish;
}

let cancelFirstScreen: (() => void) | undefined;
let cancelPress: (() => void) | undefined;

export function identifyBrowserUser(login: string | undefined, signingOut?: string): void {
  const change = setRumUser(login, signingOut);
  if (change === undefined) return;
  if (change !== "navigation") firstVisit = false;
  cancelFirstScreen?.();
  cancelPress?.();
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
  cancelPress?.();
  for (const cancel of liveDraws.values()) cancel();
  const route = { issueKey, liveSession, path, pattern };
  visit = route;
  startRumView(pattern);
  const main = document.getElementById("main-content");
  if (screen === undefined || start === undefined || main === null) return;
  cancelFirstScreen = waitForDraw(route, start, main, FIRST_SCREEN_TARGETS[screen], (draw) =>
    rumMark("dispatch.first-screen", {
      ...draw.context,
      duration_ms: draw.at - start,
      ...(issueKey === undefined ? {} : { issue_key: issueKey }),
    })
  );
}

export function timePanelPress(name: PressName, event: MouseEvent, opening: boolean): void {
  if (!rumTracking() || !event.isTrusted) return;
  if (
    name === "dispatch.inbox.filter" &&
    !(event.target instanceof Element && event.target.closest("#main-content"))
  ) {
    return;
  }
  cancelPress?.();
  const route = visit;
  if (!opening || route === undefined || !stillHere(route)) return;
  const started = event.timeStamp;
  const target = event.target;
  let timing: EventPaint | undefined;
  const match = (entry: EventPaint) => {
    if (
      entry.name === "click" &&
      Math.abs(entry.startTime - started) < 1 &&
      (entry.target === target || entry.target === null)
    ) {
      timing = entry;
    }
  };
  const cancelDraw = waitForDraw(
    route,
    started,
    document,
    PRESS_TARGETS[name],
    (draw) => {
      // Finish at the draw so a quick navigation does not lose an already painted result.
      for (const entry of (eventObserver?.takeRecords() ?? []) as EventPaint[]) match(entry);
      rumMark(name, {
        ...draw.context,
        duration_ms: draw.at - started,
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
        ...(name !== "dispatch.issue.details" || route.issueKey === undefined
          ? {}
          : { issue_key: route.issueKey }),
      });
    },
    () => presses.delete(match)
  );
  // Each first result uses content the page already holds, so it waits for no request.
  presses.add(match);
  cancelPress = cancelDraw;
}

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
    !/^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/i.test(answer.id)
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
    () => liveDraws.delete(id)
  );
  liveDraws.set(id, cancel);
}
