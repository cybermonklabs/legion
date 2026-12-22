import type { ElementPaint } from "./browser-timing-draws";
import { lastReadEnd, observedBetween, readsInFlight } from "./read-observation";
import { rumMark } from "./rum";
import { type FirstLoadRecord, TIMING_MARK } from "./timing-contract";

/** A first load's reads end once none has been in flight for this long (R1). */
export const FIRST_LOAD_QUIET_MS = 1_500;
/** A first load ends here, from its start, whatever is still in flight or not yet drawn. */
export const FIRST_LOAD_CAP_MS = 15_000;
const CHECK_MS = 100;
/** Two starts of one view's load this close together are one load: React runs an effect twice in
 *  development. */
const SAME_LOAD_MS = 100;

export type FirstLoadView =
  | { kind: "issue"; tab: string; issueKey: string }
  | { kind: "board"; lanes: boolean; project: string };

/** Where a load starts: the document's navigation, a press that moved the view, or the moment an
 *  address changed with no press (code that pushes one). */
export type FirstLoadTrigger =
  | { kind: "navigation" }
  | { kind: "press" | "push"; timeStamp: number };

/** The marks a tab's first screen is read from: the header's, and those inside its panel. */
export const HEADER_MARK = "issue-page-content";
export const PANEL_MARKS: readonly string[] = [
  "issue-panel-content",
  "issue-panel-empty",
  "issue-page-content",
  "issue-page-row",
];
export const BOARD_MARKS: readonly string[] = ["board-card", "board-empty"];
/** A page that draws an error in place of the issue: its paint is the first screen by itself. */
export const PAGE_ERROR_MARK = "issue-page-error";

/** A trusted press: when, the address it was made on, and the address it moved the page to. That
 *  is unknown (`undefined`) while the press's own task runs, and `null` where the address had not
 *  moved by that task's end: React Router changes history in the press's handler, as
 *  `holdRoutePress` in `lib/browser-timings.ts` reads it. */
interface Press {
  readonly at: number;
  readonly from: string;
  to: string | null | undefined;
}

/** The page's latest press. */
let latestPress: Press | undefined;
/** The latest start a load took, and when; none before the page's first. */
let lastTaken: { at: number; path: string; trigger: FirstLoadTrigger } | undefined;
/** A load its view stopped in this task, which leaves once the task's microtasks run unless the
 *  same view starts it again first: React's StrictMode stops a mount's effect and runs it again
 *  at once, in development (`main.tsx`). */
let stopping: { key: string; resumed: boolean; stop: () => void } | undefined;
let observingPresses = false;
/** Each load still open, by what stops it without sending: `resetFirstLoads` runs them. */
const openLoads = new Set<() => void>();

/** Keeps the page's latest trusted press and history move for `firstLoadTrigger`, whether or not
 *  RUM is configured: `main.tsx` calls it before it reads RUM's config. A second call does
 *  nothing. */
export function observeFirstLoadPresses(): void {
  if (observingPresses) return;
  observingPresses = true;
  const take = (event: Event) => {
    if (!event.isTrusted) return;
    const press: Press = { at: event.timeStamp, from: location.pathname, to: undefined };
    latestPress = press;
    window.setTimeout(() => {
      press.to = location.pathname === press.from ? null : location.pathname;
    }, 0);
  };
  window.addEventListener("click", take, true);
  window.addEventListener("keydown", take, true);
  // A history move has changed the address by the time its event runs.
  window.addEventListener("popstate", (event) => {
    latestPress = { at: event.timeStamp, from: "", to: location.pathname };
  });
}

/** The address `press` moved the page to, or null where it moved none: while its task runs, the
 *  address the page is at now where that is not the one it was made on. */
function movedTo(press: Press): string | null {
  if (press.to !== undefined) return press.to;
  return location.pathname === press.from ? null : location.pathname;
}

/** The time of the press being handled now, for a view it opens without moving the address (the
 *  Board, from the List's view control); undefined outside a trusted press's own task. */
export function pressNow(): number | undefined {
  const press = latestPress;
  return press !== undefined && press.to === undefined ? press.at : undefined;
}

/** How the view at an address was reached, beside the presses `firstLoadTrigger` reads itself. */
export interface FirstLoadReach {
  /** The press that opened the view without moving the address (`pressNow`). */
  readonly opening?: number;
  /** The router pushed the address (react-router's PUSH): it is not the one the page loaded. */
  readonly pushed?: boolean;
}

/**
 * Where the first load of the view at `path` starts, by the rule the page's visit timings follow
 * (`visitStart` in `lib/browser-timings.ts`): from the press that moved the page to `path`, or that
 * opened the view on it (`reach.opening`), where no load has taken a start since that press; the
 * page's first load otherwise from the navigation, unless the router pushed its address; any
 * other, from now. A press that moved the page nowhere, or somewhere else, starts no load, however
 * long the page waits for its next one. Each call takes a start, so a press starts one load at
 * most: an address that changed with neither the tab nor the issue spends its press, and a later
 * tab change on it starts from then. React runs an effect twice in development: a call for the
 * same address within `SAME_LOAD_MS` takes the start the first took, unless a press since moved
 * the page there or opened the view.
 */
export function firstLoadTrigger(path: string, reach: FirstLoadReach = {}): FirstLoadTrigger {
  const now = performance.now();
  const previous = lastTaken;
  const press = latestPress;
  const pressAt =
    reach.opening ?? (press !== undefined && movedTo(press) === path ? press.at : undefined);
  const pressed =
    pressAt !== undefined && (previous === undefined || pressAt > previous.at)
      ? pressAt
      : undefined;
  if (pressed === undefined && previous?.path === path && now - previous.at < SAME_LOAD_MS) {
    return previous.trigger;
  }
  const trigger: FirstLoadTrigger =
    pressed !== undefined
      ? { kind: "press", timeStamp: pressed }
      : previous === undefined && reach.pushed !== true
        ? { kind: "navigation" }
        : { kind: "push", timeStamp: now };
  lastTaken = { at: now, path, trigger };
  return trigger;
}

/** Forgets the page's presses and starts and stops every open load unsent, for a test's next
 *  row. */
export function resetFirstLoads(): void {
  for (const abort of [...openLoads]) abort();
  latestPress = undefined;
  lastTaken = undefined;
  stopping = undefined;
}

interface Paint extends ElementPaint {
  readonly loadTime: number;
}

/** When an entry's element or contentful paint was drawn: an image from another origin gives no
 *  render time, only its load time. */
function paintTime(entry: Partial<Paint>): number {
  return entry.renderTime || entry.loadTime || entry.startTime || 0;
}

function inActivePanel(element: Element): boolean {
  const panel = element.closest<HTMLElement>('[role="tabpanel"]');
  return panel !== null && !panel.hidden;
}

/**
 * Starts the record of one view's first load, and answers what ends it as left. The load starts
 * at its trigger. Its reads end as R1 ends them, once none has been in flight for
 * `FIRST_LOAD_QUIET_MS`, or at `FIRST_LOAD_CAP_MS`: `total_bytes` and `reads` are taken there.
 * Its first screen is the later of the header's paint and the first paint inside the active tab
 * panel (on the Board, the first paint of a card or an empty column), read from Element Timing;
 * the record waits for it until the cap. Where the browser has no Element Timing, or the page was
 * hidden during the load and so painted nothing, no first screen can be read: the record ends with
 * its reads and says so (`first_screen_readable: false`). A load the reader leaves, by the answer
 * or by leaving the page, is sent as `ended: "left"`: by the answer once the task's microtasks
 * have run, since a start of the same view from the same start in that task is StrictMode's
 * second run of the effect, and goes on with the load. The record is written as a
 * `performance.mark` always, and sent to RUM where RUM tracks.
 */
export function startFirstLoad(view: FirstLoadView, trigger: FirstLoadTrigger): () => void {
  const key = JSON.stringify([view, trigger]);
  if (stopping?.key === key) {
    stopping.resumed = true;
    const { stop } = stopping;
    stopping = undefined;
    return stop;
  }
  const start = trigger.kind === "navigation" ? 0 : trigger.timeStamp;
  const begun = performance.now();
  const elementTiming =
    typeof PerformanceObserver !== "undefined" &&
    PerformanceObserver.supportedEntryTypes?.includes("element") === true;
  let hidden = document.visibilityState === "hidden";
  let header: number | undefined;
  let panel: number | undefined;
  let pageError: number | undefined;
  let largest: number | undefined;
  let readsEnd: number | undefined;
  const observers: PerformanceObserver[] = [];
  const observe = (type: string, take: (entries: readonly Partial<Paint>[]) => void) => {
    if (
      typeof PerformanceObserver === "undefined" ||
      !PerformanceObserver.supportedEntryTypes?.includes(type)
    ) {
      return;
    }
    const observer = new PerformanceObserver((list) => take(list.getEntries()));
    observer.observe({ buffered: true, type });
    observers.push(observer);
  };
  observe("element", (entries) => {
    for (const entry of entries) {
      const element = entry.element ?? null;
      const identifier = entry.identifier ?? "";
      const at = paintTime(entry);
      if (element === null) continue;
      if (identifier === PAGE_ERROR_MARK) {
        if (at >= start) pageError ??= at;
        continue;
      }
      if (view.kind === "board") {
        if (BOARD_MARKS.includes(identifier) && at >= start) panel ??= at;
      } else if (inActivePanel(element)) {
        if (PANEL_MARKS.includes(identifier) && at >= start) panel ??= at;
      } else if (identifier === HEADER_MARK) {
        header ??= at;
      }
    }
  });
  observe("largest-contentful-paint", (entries) => {
    for (const entry of entries) largest = paintTime(entry);
  });

  let timer: ReturnType<typeof setTimeout> | undefined;
  const onVisibility = () => {
    if (document.visibilityState === "hidden") hidden = true;
  };
  const close = () => {
    clearTimeout(timer);
    for (const observer of observers) observer.disconnect();
    observers.length = 0;
    document.removeEventListener("visibilitychange", onVisibility);
    window.removeEventListener("pagehide", leave);
    openLoads.delete(close);
  };
  const finish = (now: number, ended: FirstLoadRecord["ended"]) => {
    close();
    const { liveBytes, reads } = observedBetween(start, readsEnd ?? now);
    const answered = new Set<string>();
    let json = 0;
    let refetch = 0;
    let projectLists = 0;
    for (const read of reads) {
      json += read.bytes;
      if (answered.has(read.path)) refetch += read.bytes;
      answered.add(read.path);
      if (/^\/api\/v1\/issues\?(.*&)?project=/.test(read.path)) projectLists += 1;
    }
    const readable = elementTiming && !hidden;
    // A tab's first screen needs both its header and its panel to have painted (R1); a page that
    // draws an error in place of the issue is drawn once its error is.
    const drawn =
      pageError ??
      (panel === undefined || (view.kind === "issue" && header === undefined)
        ? undefined
        : Math.max(panel, header ?? panel));
    const record: FirstLoadRecord = {
      view: view.kind,
      ...(view.kind === "issue"
        ? { issue_key: view.issueKey, tab: view.tab }
        : { lanes: view.lanes, project: view.project }),
      trigger: trigger.kind,
      ended,
      total_bytes: json + liveBytes,
      json_bytes: json,
      socket_bytes: liveBytes,
      refetch_bytes: refetch,
      reads: reads.length,
      project_list_reads: projectLists,
      first_screen_ms: readable && drawn !== undefined ? Math.round(drawn - start) : null,
      first_screen_missing: readable && drawn === undefined,
      first_screen_readable: readable,
      lcp_ms: largest === undefined || largest < start ? null : Math.round(largest - start),
      settled_ms: Math.round((readsEnd ?? now) - start),
    };
    performance.mark(TIMING_MARK.firstLoad, { detail: record });
    rumMark(TIMING_MARK.firstLoad, record);
  };
  function leave() {
    finish(performance.now(), "left");
  }
  const check = () => {
    const now = performance.now();
    if (now - start >= FIRST_LOAD_CAP_MS) {
      readsEnd ??= now;
      finish(now, "cap");
      return;
    }
    if (
      readsEnd === undefined &&
      readsInFlight() === 0 &&
      now - Math.max(begun, lastReadEnd()) >= FIRST_LOAD_QUIET_MS
    ) {
      readsEnd = now;
    }
    if (readsEnd !== undefined) {
      const drawn =
        pageError !== undefined ||
        (panel !== undefined && (view.kind === "board" || header !== undefined));
      if (drawn || !elementTiming || hidden) {
        finish(now, "settled");
        return;
      }
    }
    timer = setTimeout(check, CHECK_MS);
  };
  document.addEventListener("visibilitychange", onVisibility);
  window.addEventListener("pagehide", leave);
  openLoads.add(close);
  timer = setTimeout(check, CHECK_MS);
  const stop = () => {
    if (!openLoads.has(close)) return;
    const held = { key, resumed: false, stop };
    stopping = held;
    queueMicrotask(() => {
      if (stopping === held) stopping = undefined;
      if (!held.resumed && openLoads.has(close)) leave();
    });
  };
  return stop;
}
