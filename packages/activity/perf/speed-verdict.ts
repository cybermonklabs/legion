// The summary and verdict of c-speed (perf/c-speed.ts) on its samples. It is apart from the run so
// that made-up samples can show each of its branches (perf/speed-verdict.test.ts).
import { offeredWindows } from "../web/src/offered-windows";

/** First useful content of a load, and the answer of its reads (the read ahead among them). */
export const loadBoundMs = 2_000;
/**
 * An interaction: a press on a row, or a change of window, to its result on the page; and the
 * pending status of a change whose data come later.
 */
export const interactionBoundMs = 300;

export const pageNames = ["experiment", "timeline", "overview"] as const;
export type PageName = (typeof pageNames)[number];

/** The pages, windows (hours), sizes and samples of a run. */
export interface Matrix {
  pages: readonly PageName[];
  hours: readonly number[];
  sizes: readonly string[];
  samples: number;
}

/** What the check asks: each page over 1 day and 7 days, at 1280x800 and 390x844, 3 samples. */
export const checkMatrix: Matrix = {
  pages: pageNames,
  hours: [24, 168],
  sizes: ["1280x800", "390x844"],
  samples: 3,
};

/**
 * One /api/ read a page sent, as c-speed's script in the page notes it: its path and query,
 * whether it was for another window than the address named when the page sent it (the read
 * ahead), its HTTP status (null when it had no answer), and when the page sent it and had its whole
 * answer, in ms from navigation start to a tenth. `endMs` is null while the read is on its way; a
 * read with an end and no status failed with no answer.
 */
export interface ApiRead {
  read: string;
  readAhead: boolean;
  status: number | null;
  startMs: number;
  endMs: number | null;
}

export interface Sample {
  kind: "load" | "press" | "window" | "setup-data" | "setup-healthz" | "curl";
  page?: PageName;
  hours?: number;
  size?: string;
  /** A measured load, press or change (not a control): its sample of the cell, from 0. */
  sample?: number;
  phase?: "cold" | "warm";
  control?: "delay" | "window";
  ms: number;
  /** The bound c-speed held the sample to, for a reader of its samples; the verdict keeps its own. */
  bound?: number;
  state?: string;
  timings?: unknown;
  /**
   * A load or a window change: each /api/ read its document had sent by the time the sample was
   * taken (a load's after its reads had answered or its wait ended, a change's after its data),
   * in the order the page sent them. A change keeps its load's reads, the read ahead among them,
   * so a change that waited shows the read it waited for.
   */
  apiReads?: ApiRead[];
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
   * A measured load that drew its content, or a window change: how long after the page's first
   * content its reads, the read ahead among them, had all answered (0 when they had before it).
   * c-speed waits for them up to `loadBoundMs` after a load's first content, and up to 30 s before
   * a change; null when they had not all answered by then.
   */
  quietAfterMs?: number | null;
}

export interface Run {
  experiment: string;
  /** The experiment's sessions in each window the run measured; null where it is not listed. */
  sessions: readonly { hours: number; sessions: number | null }[];
  /** Whether a restart ran before each cell (--restart). */
  restart: boolean;
  /** Whether the controls ran (no --no-control). */
  controls: boolean;
  /** What the run's arguments asked it to measure. */
  matrix: Matrix;
}

export type Status = "PASS" | "FAIL" | "UNKNOWN";

export type ReasonCode =
  | "load-over-bound"
  | "press-over-bound"
  | "window-over-bound"
  | "pending-over-bound"
  | "read-ahead-late"
  | "read-ahead-early"
  | "unused-preload"
  | "reduced-run"
  | "missing-cells"
  | "no-sessions"
  | "press-not-measured"
  | "window-not-measured"
  | "no-read-ahead"
  | "delay-control"
  | "window-control"
  | "no-restart";

/** One cause of a verdict other than PASS, with the number of samples, cells or windows it has. */
export interface Reason {
  code: ReasonCode;
  status: "FAIL" | "UNKNOWN";
  count: number;
  text: string;
}

/** A part of a cell sample: its cold load, a warm load, a measured press, a measured change. */
export type CellPart = "cold-load" | "warm-load" | "press" | "window-change";

/** A sample of a cell that the run's arguments asked for and that lacks a part. */
export interface MissingCell {
  page: PageName;
  hours: number;
  size: string;
  sample: number;
  lacks: CellPart[];
}

export type ControlResult = "fails as it must" | "broken" | "unknown" | "not run";

/** A `JSON.stringify` replacer: a sample that never reached its frame reads "timeout", not null. */
export function timeoutAsText(_key: string, item: unknown) {
  return item === Number.POSITIVE_INFINITY ? "timeout" : item;
}

const quantile = (list: number[], q: number) => {
  const sorted = [...list].sort((a, b) => a - b);
  return sorted.length ? sorted[Math.min(sorted.length - 1, Math.floor(q * sorted.length))] : null;
};

/**
 * A control's samples over the run's pages and sizes: the cells with no sample, and how many
 * cells did not fail as they must (no sample, or a sample that `right` rejects).
 */
function controlCells(list: Sample[], matrix: Matrix, right: (sample: Sample) => boolean) {
  const cells = matrix.pages.flatMap((page) =>
    matrix.sizes.map((size) => ({
      name: `${page} ${size}`,
      samples: list.filter((sample) => sample.page === page && sample.size === size),
    }))
  );
  const missing = cells.filter(({ samples }) => samples.length === 0).map(({ name }) => name);
  const wrong = cells.filter(({ samples }) => samples.some((sample) => !right(sample)));
  return { missing, amiss: missing.length + wrong.length };
}

export function speedVerdict(results: readonly Sample[], run: Run) {
  // The bounds are the verdict's own, by kind: a sample's `bound` is only for its reader.
  const measured = results.filter(
    (r) => (r.kind === "load" || r.kind === "press" || r.kind === "window") && !r.control
  );
  const loads = measured.filter((r) => r.kind === "load");
  // A press that found no row, or a window change on a page that never drew its content, has no
  // time (NaN): it is unknown, not over its bound.
  const presses = measured.filter((r) => r.kind === "press" && !Number.isNaN(r.ms));
  const changes = measured.filter((r) => r.kind === "window" && !Number.isNaN(r.ms));
  const pressesNotMeasured = measured.filter((r) => r.kind === "press").length - presses.length;
  const changesNotMeasured = measured.filter((r) => r.kind === "window").length - changes.length;
  const loadsOver = loads.filter((r) => !(r.ms <= loadBoundMs) || r.state !== "content");
  const pressesOver = presses.filter((r) => !(r.ms <= interactionBoundMs));
  const changesOver = changes.filter((r) => !(r.ms <= interactionBoundMs) || r.state !== "content");
  // A change shows its pending status at once: a change whose data come after the bound and that
  // showed no pending status within it fails twice. A change with its data in time showed them by
  // then, which counts as its feedback.
  const pendingOver = changes.filter(
    (r) => !((r.pendingMs ?? Number.POSITIVE_INFINITY) <= interactionBoundMs)
  );

  // The read ahead must wait for the page's first content, a page reads ahead each offered window
  // other than its own, and its reads, the read ahead among them, have all answered within
  // `loadBoundMs` of first content: a load whose read ahead takes longer leaves a reader who picks
  // the other window waiting for it. A load that drew no content is over its own bound already.
  const offered = new Set<number>(offeredWindows.map(({ hours }) => hours));
  const onOffered = loads.filter((r) => r.hours !== undefined && offered.has(r.hours));
  const readAheadEarly = loads.filter(
    (r) =>
      r.readAheadStartMs != null &&
      (r.firstContentMs == null || r.readAheadStartMs < r.firstContentMs)
  );
  const noReadAhead = onOffered.filter((r) => r.readAheadStartMs == null);
  const drawnOnOffered = onOffered.filter((r) => r.state === "content");
  const readAheadLate = drawnOnOffered.filter(
    (r) => !((r.quietAfterMs ?? Number.POSITIVE_INFINITY) <= loadBoundMs)
  );

  // Each sample of each cell the arguments asked for has a cold load, a warm load, a measured
  // press and a measured change of window; listed in the order c-speed runs them.
  const missingCells: MissingCell[] = [];
  for (let sample = 0; sample < run.matrix.samples; sample++) {
    for (const size of run.matrix.sizes) {
      for (const page of run.matrix.pages) {
        for (const hours of run.matrix.hours) {
          const cell = measured.filter(
            (r) => r.page === page && r.hours === hours && r.size === size && r.sample === sample
          );
          const parts: [CellPart, boolean][] = [
            ["cold-load", cell.some((r) => r.kind === "load" && r.phase === "cold")],
            ["warm-load", cell.some((r) => r.kind === "load" && r.phase === "warm")],
            ["press", cell.some((r) => r.kind === "press" && !Number.isNaN(r.ms))],
            ["window-change", cell.some((r) => r.kind === "window" && !Number.isNaN(r.ms))],
          ];
          const lacks = parts.filter(([, found]) => !found).map(([part]) => part);
          if (lacks.length > 0) missingCells.push({ page, hours, size, sample, lacks });
        }
      }
    }
  }
  // A run whose arguments ask for less than the check is never a pass.
  const lacking = {
    pages: checkMatrix.pages.filter((page) => !run.matrix.pages.includes(page)),
    hours: checkMatrix.hours.filter((hours) => !run.matrix.hours.includes(hours)),
    sizes: checkMatrix.sizes.filter((size) => !run.matrix.sizes.includes(size)),
    samples: run.matrix.samples < checkMatrix.samples ? run.matrix.samples : null,
  };
  const reducedBy =
    lacking.pages.length +
    lacking.hours.length +
    lacking.sizes.length +
    (lacking.samples === null ? 0 : 1);
  // An experiment with no sessions in a window draws an empty page quickly, which proves nothing.
  const noSessions = run.matrix.hours.filter(
    (hours) => !run.sessions.some((entry) => entry.hours === hours && (entry.sessions ?? 0) > 0)
  );

  // The delay control fails as it must only by drawing its content after the bound: a delayed
  // load that ends on an error, or never draws, says nothing about the check.
  const delayed = results.filter((r) => r.control === "delay" && r.kind === "load");
  const delayedInTime = delayed.filter((r) => r.state === "content" && r.ms <= loadBoundMs);
  const delayedBlank = delayed.filter((r) => r.state !== "content");
  const delayCells = controlCells(
    delayed,
    run.matrix,
    (r) => r.state === "content" && r.ms > loadBoundMs
  );
  const delayResult: ControlResult = !run.controls
    ? "not run"
    : delayedInTime.length > 0
      ? "broken"
      : delayCells.amiss > 0 || delayed.length === 0
        ? "unknown"
        : "fails as it must";
  const delayControl = {
    result: delayResult,
    samples: delayed.length,
    withinBound: delayedInTime.length,
    noContent: delayedBlank.length,
    missing: delayCells.missing,
    text: {
      "not run": "not run",
      broken: `BROKEN: ${delayedInTime.length} of ${delayed.length} delayed loads drew their content within ${loadBoundMs} ms`,
      unknown: `UNKNOWN: ${[
        delayedBlank.length > 0 &&
          `${delayedBlank.length} of ${delayed.length} delayed loads drew no content`,
        delayCells.missing.length > 0
          ? `no sample for ${delayCells.missing.join(", ")}`
          : delayed.length === 0 && "no control sample",
      ]
        .filter(Boolean)
        .join(", ")}`,
      "fails as it must": `fails as it must: ${delayed.length} of ${delayed.length} delayed loads drew their content after ${loadBoundMs} ms`,
    }[delayResult],
  };
  // The window control fails as it must only by showing its pending status within the bound and
  // its data after it: a change whose data come in time, or whose pending status is late or
  // missing, shows the check cannot tell a slow change from a fast one.
  const held = results.filter((r) => r.control === "window" && r.kind === "window");
  const pendingInTime = (r: Sample) =>
    r.pendingShown === true && (r.pendingMs ?? Number.POSITIVE_INFINITY) <= interactionBoundMs;
  const heldInTime = held.filter((r) => r.state === "content" && r.ms <= interactionBoundMs);
  const heldUnmarked = held.filter(
    (r) => r.state === "content" && r.ms > interactionBoundMs && !pendingInTime(r)
  );
  const heldBlank = held.filter((r) => r.state !== "content");
  const heldCells = controlCells(
    held,
    run.matrix,
    (r) => r.state === "content" && r.ms > interactionBoundMs && pendingInTime(r)
  );
  const windowResult: ControlResult = !run.controls
    ? "not run"
    : heldInTime.length > 0
      ? "broken"
      : heldCells.amiss > 0 || held.length === 0
        ? "unknown"
        : "fails as it must";
  const windowControl = {
    result: windowResult,
    samples: held.length,
    inTime: heldInTime.length,
    unmarked: heldUnmarked.length,
    noData: heldBlank.length,
    missing: heldCells.missing,
    text: {
      "not run": "not run",
      broken: `BROKEN: ${heldInTime.length} of ${held.length} held changes showed their data within ${interactionBoundMs} ms`,
      unknown: `UNKNOWN: ${[
        heldUnmarked.length > 0 &&
          `${heldUnmarked.length} of ${held.length} held changes showed no pending status within ${interactionBoundMs} ms`,
        heldBlank.length > 0 && `${heldBlank.length} of ${held.length} held changes showed no data`,
        heldCells.missing.length > 0
          ? `no sample for ${heldCells.missing.join(", ")}`
          : held.length === 0 && "no control sample",
      ]
        .filter(Boolean)
        .join(", ")}`,
      "fails as it must": `fails as it must: ${held.length} of ${held.length} changes showed a pending status within ${interactionBoundMs} ms and their data after it`,
    }[windowResult],
  };
  const controlCellCount = run.matrix.pages.length * run.matrix.sizes.length;

  const reasons: Reason[] = [];
  const add = (status: Reason["status"], code: ReasonCode, count: number, text: string) => {
    if (count > 0) reasons.push({ code, status, count, text });
  };
  add(
    "FAIL",
    "load-over-bound",
    loadsOver.length,
    `${loadsOver.length} loads without their content within ${loadBoundMs} ms`
  );
  add(
    "FAIL",
    "press-over-bound",
    pressesOver.length,
    `${pressesOver.length} presses over ${interactionBoundMs} ms`
  );
  add(
    "FAIL",
    "window-over-bound",
    changesOver.length,
    `${changesOver.length} window changes without the new window's data within ${interactionBoundMs} ms`
  );
  add(
    "FAIL",
    "pending-over-bound",
    pendingOver.length,
    `${pendingOver.length} window changes showed no pending status within ${interactionBoundMs} ms`
  );
  add(
    "FAIL",
    "read-ahead-late",
    readAheadLate.length,
    `read ahead not ready within ${loadBoundMs} ms of first content on ${readAheadLate.length} loads`
  );
  add(
    "FAIL",
    "read-ahead-early",
    readAheadEarly.length,
    `read ahead started before first content on ${readAheadEarly.length} loads`
  );
  const unusedPreload = loads.filter(({ unusedPreloads = [] }) => unusedPreloads.length > 0);
  add(
    "FAIL",
    "unused-preload",
    unusedPreload.length,
    `${unusedPreload.length} loads read the same data twice`
  );
  add(
    "UNKNOWN",
    "reduced-run",
    reducedBy,
    `reduced run: the check asks for more than it measured (${[
      ...lacking.pages.map((page) => `no ${page} page`),
      ...lacking.hours.map((hours) => `no ${hours} h window`),
      ...lacking.sizes.map((size) => `no ${size} size`),
      ...(lacking.samples === null ? [] : [`${lacking.samples} of ${checkMatrix.samples} samples`]),
    ].join(", ")})`
  );
  add(
    "UNKNOWN",
    "missing-cells",
    missingCells.length,
    `${missingCells.length} cell samples not measured: ${missingCells
      .map(
        ({ page, hours, size, sample, lacks }) =>
          `${page} ${hours} h ${size} sample ${sample + 1} (no ${lacks.join(", no ")})`
      )
      .join("; ")}`
  );
  add(
    "UNKNOWN",
    "no-sessions",
    noSessions.length,
    `the experiment ${run.experiment} has no sessions in the ${noSessions.join(" h and ")} h window`
  );
  add(
    "UNKNOWN",
    "press-not-measured",
    pressesNotMeasured,
    `${pressesNotMeasured} presses found no row to press, or no click reached the page`
  );
  add(
    "UNKNOWN",
    "window-not-measured",
    changesNotMeasured,
    `${changesNotMeasured} window changes not measured: the page never drew content to change from`
  );
  add(
    "UNKNOWN",
    "no-read-ahead",
    noReadAhead.length,
    `no read ahead seen on ${noReadAhead.length} loads`
  );
  add(
    "UNKNOWN",
    "delay-control",
    delayResult === "fails as it must"
      ? 0
      : run.controls
        ? Math.max(delayCells.amiss, 1)
        : controlCellCount,
    `the delay control: ${delayControl.text}`
  );
  add(
    "UNKNOWN",
    "window-control",
    windowResult === "fails as it must"
      ? 0
      : run.controls
        ? Math.max(heldCells.amiss, 1)
        : controlCellCount,
    `the window control: ${windowControl.text}`
  );
  add(
    "UNKNOWN",
    "no-restart",
    run.restart ? 0 : 1,
    "no --restart, so no load was cold after a restart"
  );

  const status: Status = reasons.some((r) => r.status === "FAIL")
    ? "FAIL"
    : reasons.length > 0
      ? "UNKNOWN"
      : "PASS";
  const texts = (of: Reason["status"]) =>
    reasons
      .filter((r) => r.status === of)
      .map((r) => r.text)
      .join("; ");
  const verdict =
    status === "PASS"
      ? "PASS"
      : status === "UNKNOWN"
        ? `UNKNOWN: ${texts("UNKNOWN")}`
        : `FAIL: ${texts("FAIL")}${reasons.some((r) => r.status === "UNKNOWN") ? `; UNKNOWN as well: ${texts("UNKNOWN")}` : ""}`;

  const summary = {
    matrix: run.matrix,
    /** What the check asks for that the run's arguments left out; null when they left out nothing. */
    reduced: reducedBy > 0 ? lacking : null,
    missingCells,
    loads: loads.length,
    loadsOver: loadsOver.length,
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
    pressesOver: pressesOver.length,
    pressMaxMs: quantile(
      presses.map((r) => r.ms),
      1
    ),
    pressesWithoutTarget: pressesNotMeasured,
    windowChangesNotMeasured: changesNotMeasured,
    // A load that sent a read twice, or left a read the HTML started untaken: the server read twice.
    loadsWithUnusedPreload: unusedPreload.length,
    loadsWithReadAheadBeforeContent: readAheadEarly.length,
    loadsWithoutReadAhead: noReadAhead.length,
    loadsWithReadAheadLate: readAheadLate.length,
    // How long after first content a load's reads, the read ahead among them, had all answered.
    readAheadReadyMaxMs: quantile(
      drawnOnOffered.map((r) => r.quietAfterMs ?? Number.POSITIVE_INFINITY),
      1
    ),
    windowChanges: changes.length,
    windowChangesOver: changesOver.length,
    windowPendingOver: pendingOver.length,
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
    // How long after first content the page's reads had answered before each change, which the
    // change waited for: a reader who picks the window before then can see its pending status.
    windowReadAheadReadyMaxMs: quantile(
      changes.map((r) => r.quietAfterMs ?? Number.POSITIVE_INFINITY),
      1
    ),
    restart: run.restart ? "before each cell" : "none: cold loads are new browser contexts only",
    experimentSessions: run.sessions,
    delayControl,
    windowControl,
  };
  return { status, reasons, summary, verdict };
}
