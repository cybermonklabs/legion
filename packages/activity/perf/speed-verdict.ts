// The summary and verdict of c-speed (perf/c-speed.ts) on its samples. It is apart from the run so
// that made-up samples can show each of its branches (perf/speed-verdict.test.ts).
import { offeredWindows } from "../web/src/offered-windows";

/** First useful content of a load. */
export const loadBoundMs = 2_000;
/** An interaction: a press on a row, or a change of window, to its result on the page. */
export const interactionBoundMs = 300;

export type PageName = "experiment" | "timeline" | "overview";

export interface Sample {
  kind: "load" | "press" | "window" | "setup-data" | "setup-healthz" | "curl";
  page?: PageName;
  hours?: number;
  size?: string;
  phase?: "cold" | "warm";
  control?: "delay" | "window";
  ms: number;
  bound?: number;
  state?: string;
  timings?: unknown;
  /** The API reads of a load, path and query, in the order the browser sent them. */
  reads?: string[];
  /** Reads the server preloaded and the page sent again: each cost the server a second read. */
  unusedPreloads?: string[];
  /**
   * A load, on the page's clock (ms from navigation start): the first frame with content, and
   * when the page first sent a read for another window than the address's, its read ahead. Null
   * when there was none.
   */
  firstContentMs?: number | null;
  readAheadStartMs?: number | null;
  /** A press: the first frame that shows the row open, and the control the press reached. */
  stateMs?: number | null;
  clicked?: string | null;
  /**
   * A window change: the first frame where the control shows the new window and the page shows
   * either its pending status (`pendingShown`) or the new window's data.
   */
  pendingMs?: number;
  pendingShown?: boolean;
  /**
   * A window change: how long after the page's first content its reads had all answered (the
   * read ahead among them), which the change waited for; null when they had not within the wait.
   */
  quietAfterMs?: number | null;
}

export interface Run {
  experiment: string;
  /** The experiment's sessions over 7 days, or null when the server does not list it. */
  sessions: number | null;
  /** Whether a restart ran before each cell (--restart). */
  restart: boolean;
  /** Whether the controls ran (no --no-control). */
  controls: boolean;
}

/** A `JSON.stringify` replacer: a sample that never reached its frame reads "timeout", not null. */
export function timeoutAsText(_key: string, item: unknown) {
  return item === Number.POSITIVE_INFINITY ? "timeout" : item;
}

const quantile = (list: number[], q: number) => {
  const sorted = [...list].sort((a, b) => a - b);
  return sorted.length ? sorted[Math.min(sorted.length - 1, Math.floor(q * sorted.length))] : null;
};

export function speedVerdict(results: readonly Sample[], run: Run) {
  const measured = results.filter((r) => r.bound !== undefined && !r.control);
  // A press that found no row, or a window change on a page that never drew its content, has no
  // time (NaN): it is unknown, not over its bound.
  const unknown = measured.filter((r) => Number.isNaN(r.ms));
  const unknownPresses = unknown.filter((r) => r.kind === "press");
  const unknownChanges = unknown.filter((r) => r.kind === "window");
  const over = measured.filter(
    (r) =>
      !Number.isNaN(r.ms) &&
      (!(r.ms <= (r.bound ?? 0)) ||
        ((r.kind === "load" || r.kind === "window") && r.state !== "content"))
  );
  // The delay control fails as it must only by drawing its content after the bound: a delayed
  // load that ends on an error, or never draws, says nothing about the check.
  const delayed = results.filter((r) => r.control === "delay");
  const delayFailedRight = delayed.filter((r) => r.state === "content" && r.ms > loadBoundMs);
  const delayPassed = delayed.filter((r) => r.state === "content" && r.ms <= loadBoundMs);
  // The window control fails as it must only by showing its pending status first and its data
  // after the bound: a change whose data come in time, or with no pending status before them,
  // shows the check cannot tell a slow change from a fast one.
  const held = results.filter((r) => r.control === "window" && r.kind === "window");
  const heldContent = held.filter((r) => r.state === "content");
  const heldInTime = heldContent.filter((r) => r.ms <= interactionBoundMs);
  const heldUnmarked = heldContent.filter(
    (r) => r.ms > interactionBoundMs && !(r.pendingShown === true && (r.pendingMs ?? r.ms) < r.ms)
  );
  const heldFailedRight = heldContent.length - heldInTime.length - heldUnmarked.length;
  const loads = measured.filter((r) => r.kind === "load");
  const presses = measured.filter((r) => r.kind === "press" && !Number.isNaN(r.ms));
  const changes = measured.filter((r) => r.kind === "window" && !Number.isNaN(r.ms));
  // The read ahead must wait for the page's first content, and a page reads ahead each offered
  // window other than its own.
  const offered = new Set<number>(offeredWindows.map(({ hours }) => hours));
  const readAheadEarly = loads.filter(
    (r) =>
      r.readAheadStartMs != null &&
      (r.firstContentMs == null || r.readAheadStartMs < r.firstContentMs)
  );
  const noReadAhead = loads.filter(
    (r) => r.readAheadStartMs == null && r.hours !== undefined && offered.has(r.hours)
  );
  const summary = {
    loads: loads.length,
    loadsOver: loads.filter((r) => over.includes(r)).length,
    coldMedianMs: quantile(
      loads.filter((r) => r.phase === "cold").map((r) => r.ms),
      0.5
    ),
    coldMaxMs: quantile(
      loads.filter((r) => r.phase === "cold").map((r) => r.ms),
      1
    ),
    warmMaxMs: quantile(
      loads.filter((r) => r.phase === "warm").map((r) => r.ms),
      1
    ),
    presses: presses.length,
    pressesOver: presses.filter((r) => over.includes(r)).length,
    pressMaxMs: quantile(
      presses.map((r) => r.ms),
      1
    ),
    pressesWithoutTarget: unknownPresses.length,
    windowChangesNotMeasured: unknownChanges.length,
    // A load that sent a read twice, or left a read the HTML started untaken: the server read twice.
    loadsWithUnusedPreload: loads.filter(({ unusedPreloads = [] }) => unusedPreloads.length > 0)
      .length,
    loadsWithReadAheadBeforeContent: readAheadEarly.length,
    loadsWithoutReadAhead: noReadAhead.length,
    windowChanges: changes.length,
    windowChangesOver: changes.filter((r) => over.includes(r)).length,
    windowPendingMedianMs: quantile(
      changes.map((r) => r.pendingMs ?? Number.POSITIVE_INFINITY),
      0.5
    ),
    windowPendingMaxMs: quantile(
      changes.map((r) => r.pendingMs ?? Number.POSITIVE_INFINITY),
      1
    ),
    windowMedianMs: quantile(
      changes.map((r) => r.ms),
      0.5
    ),
    windowMaxMs: quantile(
      changes.map((r) => r.ms),
      1
    ),
    // How long after first content the page's reads, the read ahead among them, had answered: a
    // reader who picks the other window before then can see its pending status.
    windowReadAheadReadyMaxMs: quantile(
      changes.map((r) => r.quietAfterMs ?? Number.POSITIVE_INFINITY),
      1
    ),
    restart: run.restart ? "before each cell" : "none: cold loads are new browser contexts only",
    experimentSessions: run.sessions,
    delayControl: !run.controls
      ? "not run"
      : delayed.length === 0
        ? "UNKNOWN: no control sample"
        : delayFailedRight.length === delayed.length
          ? `fails as it must: ${delayed.length} of ${delayed.length} drew content after ${loadBoundMs} ms`
          : delayPassed.length > 0
            ? `BROKEN: ${delayPassed.length} of ${delayed.length} delayed loads within the bound`
            : `UNKNOWN: ${delayed.length - delayFailedRight.length} of ${delayed.length} delayed loads drew no content`,
    windowControl: !run.controls
      ? "not run"
      : held.length === 0
        ? "UNKNOWN: no control sample"
        : heldFailedRight === held.length
          ? `fails as it must: ${held.length} of ${held.length} changes showed a pending status first and their data after ${interactionBoundMs} ms`
          : heldInTime.length > 0
            ? `BROKEN: ${heldInTime.length} of ${held.length} held changes showed their data within the bound`
            : `UNKNOWN: ${[
                heldUnmarked.length > 0 &&
                  `${heldUnmarked.length} of ${held.length} held changes showed no pending status before their data`,
                heldContent.length < held.length &&
                  `${held.length - heldContent.length} of ${held.length} held changes showed no data`,
              ]
                .filter(Boolean)
                .join(", ")}`,
  };
  const failures = [
    ...(over.length > 0 ? [`${over.length} samples over their bound`] : []),
    ...(summary.loadsWithUnusedPreload > 0
      ? [`${summary.loadsWithUnusedPreload} loads read the same data twice`]
      : []),
    ...(readAheadEarly.length > 0
      ? [`read ahead started before first content on ${readAheadEarly.length} loads`]
      : []),
  ];
  const unknowns = [
    ...(loads.length === 0 ? ["no load was measured"] : []),
    ...(run.sessions === null || run.sessions === 0
      ? [`the experiment ${run.experiment} has no sessions in the last 7 days`]
      : []),
    ...(unknownPresses.length > 0
      ? [`${unknownPresses.length} presses found no row to press, or no click reached the page`]
      : []),
    ...(unknownChanges.length > 0
      ? [
          `${unknownChanges.length} window changes not measured: the page never drew content to change from`,
        ]
      : []),
    ...(noReadAhead.length > 0 ? [`no read ahead seen on ${noReadAhead.length} loads`] : []),
    ...(summary.delayControl.startsWith("fails as it must")
      ? []
      : [`the delay control: ${summary.delayControl}`]),
    ...(summary.windowControl.startsWith("fails as it must")
      ? []
      : [`the window control: ${summary.windowControl}`]),
    ...(run.restart ? [] : ["no --restart, so no load was cold after a restart"]),
  ];
  const verdict =
    failures.length > 0
      ? `FAIL: ${failures.join("; ")}`
      : unknowns.length > 0
        ? `UNKNOWN: ${unknowns.join("; ")}`
        : "PASS";
  return { summary, verdict };
}
