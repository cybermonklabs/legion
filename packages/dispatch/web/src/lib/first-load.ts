import type { IssueTab } from "../features/refs/page-routes";
import { observedSince, readsInFlight } from "./read-observation";
import { rumMark } from "./rum";
import { type FirstLoadRecord, TIMING_MARK } from "./timing-contract";

/** A first load ends once no read has been in flight for this long, and its first screen is
 *  drawn. */
export const FIRST_LOAD_QUIET_MS = 1_500;
/** A first load ends here, from its start, whatever is still in flight. */
export const FIRST_LOAD_CAP_MS = 15_000;
const CHECK_MS = 100;

export type FirstLoadView =
  | { kind: "issue"; tab: IssueTab; issueKey: string }
  | { kind: "board"; lanes: boolean; project: string };

export type FirstLoadTrigger = { kind: "navigation" } | { kind: "press"; timeStamp: number };

/** The `timeStamp` of the page's latest trusted press or history move. */
let latestPress: number | undefined;
let observingPresses = false;

/** Keeps the page's latest trusted press and history move for `firstLoadTrigger`, whether or not
 *  RUM is configured: `main.tsx` calls it before it reads RUM's config. A second call does
 *  nothing. */
export function observeFirstLoadPresses(): void {
  if (observingPresses) return;
  observingPresses = true;
  const take = (event: Event) => {
    if (event.isTrusted) latestPress = event.timeStamp;
  };
  window.addEventListener("click", take, true);
  window.addEventListener("keydown", take, true);
  window.addEventListener("popstate", (event) => {
    latestPress = event.timeStamp;
  });
}

/** Where a view's first load starts: the page's latest press or history move, else, before any,
 *  its navigation. */
export function firstLoadTrigger(): FirstLoadTrigger {
  return latestPress === undefined
    ? { kind: "navigation" }
    : { kind: "press", timeStamp: latestPress };
}

const HEADER = "issue-page-content";
const PANEL_MARKS: readonly string[] = [
  "issue-panel-content",
  "issue-panel-empty",
  "issue-page-content",
  "issue-page-row",
];
const BOARD_MARKS: readonly string[] = ["board-card", "board-empty"];

interface Paint extends PerformanceEntry {
  readonly element: Element | null;
  readonly identifier: string;
  readonly renderTime: number;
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
 * Starts the record of one view's first load, and answers what stops it unsent. The load starts
 * at the navigation, or at the `timeStamp` of the press that opened a tab, and ends once no read
 * has been in flight for `FIRST_LOAD_QUIET_MS` and the first screen is drawn, or at
 * `FIRST_LOAD_CAP_MS`. Its first screen is the later of the header's paint and the first paint
 * inside the active tab panel (on the Board, its first card's or its empty state's), read from
 * Element Timing; the page's largest contentful paint, which names the largest element anywhere
 * and stops at the first input, is kept apart as `lcp_ms`. The record is written as a
 * `performance.mark` always, and sent to RUM where RUM tracks.
 */
export function startFirstLoad(view: FirstLoadView, trigger: FirstLoadTrigger): () => void {
  const start = trigger.kind === "press" ? trigger.timeStamp : 0;
  const begun = performance.now();
  let header: number | undefined;
  let panel: number | undefined;
  let largest: number | undefined;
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
      if (view.kind === "board") {
        if (BOARD_MARKS.includes(identifier) && at >= start) panel ??= at;
      } else if (inActivePanel(element)) {
        if (PANEL_MARKS.includes(identifier) && at >= start) panel ??= at;
      } else if (identifier === HEADER) {
        header ??= at;
      }
    }
  });
  observe("largest-contentful-paint", (entries) => {
    for (const entry of entries) largest = paintTime(entry);
  });

  let timer: ReturnType<typeof setTimeout> | undefined;
  const stop = () => {
    clearTimeout(timer);
    for (const observer of observers) observer.disconnect();
    observers.length = 0;
  };
  const finish = (now: number) => {
    stop();
    const { liveBytes, reads } = observedSince(start);
    const answered = new Set<string>();
    let json = 0;
    let refetch = 0;
    for (const read of reads) {
      json += read.bytes;
      if (answered.has(read.path)) refetch += read.bytes;
      answered.add(read.path);
    }
    const drawn = panel === undefined ? undefined : Math.max(panel, header ?? panel);
    const record: FirstLoadRecord = {
      view: view.kind,
      ...(view.kind === "issue"
        ? { issue_key: view.issueKey, tab: view.tab }
        : { lanes: view.lanes }),
      trigger: trigger.kind,
      total_bytes: json + liveBytes,
      json_bytes: json,
      socket_bytes: liveBytes,
      refetch_bytes: refetch,
      reads: reads.length,
      first_screen_ms: drawn === undefined ? null : Math.round(drawn - start),
      first_screen_missing: drawn === undefined,
      lcp_ms: largest === undefined || largest < start ? null : Math.round(largest - start),
      settled_ms: Math.round(now - start),
    };
    performance.mark(TIMING_MARK.firstLoad, { detail: record });
    rumMark(TIMING_MARK.firstLoad, record);
  };
  const check = () => {
    const now = performance.now();
    if (now - start >= FIRST_LOAD_CAP_MS) {
      finish(now);
      return;
    }
    const drawn = panel !== undefined && (view.kind === "board" || header !== undefined);
    let lastEnded = begun;
    for (const read of observedSince(start).reads) lastEnded = Math.max(lastEnded, read.at);
    if (drawn && readsInFlight() === 0 && now - lastEnded >= FIRST_LOAD_QUIET_MS) {
      finish(now);
      return;
    }
    timer = setTimeout(check, CHECK_MS);
  };
  timer = setTimeout(check, CHECK_MS);
  return stop;
}
