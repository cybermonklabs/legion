import type { ElementPaint } from "./browser-timing-draws";
import { lastReadEnd, observedBetween, readsInFlight } from "./read-observation";
import { rumMark } from "./rum";
import { type FirstLoadRecord, TIMING_MARK } from "./timing-contract";

const FIRST_LOAD_QUIET_MS = 1_500;
const FIRST_LOAD_CAP_MS = 15_000;
const CHECK_MS = 100;
const SAME_LOAD_MS = 100;

export type FirstLoadView =
  | { kind: "issue"; tab: string; issueKey: string }
  | { kind: "board"; lanes: boolean; project: string };

export type FirstLoadTrigger =
  | { kind: "navigation" }
  | { kind: "press" | "push"; timeStamp: number };

const HEADER_MARK = "issue-page-content";
const PANEL_MARKS: readonly string[] = [
  "issue-panel-content",
  "issue-panel-empty",
  "issue-page-content",
  "issue-page-row",
];
const BOARD_MARKS: readonly string[] = ["board-card", "board-empty"];
const PAGE_ERROR_MARK = "issue-page-error";

interface Press {
  readonly at: number;
  readonly from: string;
  to: string | null | undefined;
}

let latestPress: Press | undefined;
let lastTaken: { at: number; path: string; trigger: FirstLoadTrigger } | undefined;
let stopping: { key: string; resumed: boolean; stop: () => void } | undefined;
let observingPresses = false;
const openLoads = new Set<() => void>();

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
  window.addEventListener("popstate", (event) => {
    latestPress = { at: event.timeStamp, from: "", to: location.pathname };
  });
}

function movedTo(press: Press): string | null {
  if (press.to !== undefined) return press.to;
  return location.pathname === press.from ? null : location.pathname;
}

export function pressNow(): number | undefined {
  const press = latestPress;
  return press !== undefined && press.to === undefined ? press.at : undefined;
}

export interface FirstLoadReach {
  readonly opening?: number;
  readonly pushed?: boolean;
}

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

export function resetFirstLoads(): void {
  for (const abort of [...openLoads]) abort();
  latestPress = undefined;
  lastTaken = undefined;
  stopping = undefined;
}

interface Paint extends ElementPaint {
  readonly loadTime: number;
}

function paintTime(entry: Partial<Paint>): number {
  return entry.renderTime || entry.loadTime || entry.startTime || 0;
}

function inActivePanel(element: Element): boolean {
  const panel = element.closest<HTMLElement>('[role="tabpanel"]');
  return panel !== null && !panel.hidden;
}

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
      if (
        /^\/api\/v[12]\/issues\?(.*&)?project=|^\/api\/v2\/projects\/[^/?]+\/issues(?:\?|$)/.test(
          read.path
        )
      ) {
        projectLists += 1;
      }
    }
    const readable = elementTiming && !hidden;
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
