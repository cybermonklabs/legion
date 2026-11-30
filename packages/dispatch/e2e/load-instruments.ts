import { existsSync, readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { errors, expect, type Page, type Request } from "@playwright/test";
import type * as WebVitals from "web-vitals";
import { PRESET_NAMES, PRESET_ORDER, type Preset } from "../web/src/features/issue-page/page-words";
import { TYPEFACE } from "./issue-page-typeface";

/**
 * The instruments of a load of the new issue page, shared by the load rows
 * (`e2e/issue-page-load.e2e.ts`) and the production script, so both read each bound with the same
 * code: the page's init script, which collects, and the readers, which reduce.
 *
 * **What the init script collects**, installed before the page's own scripts
 * (`installInstruments`): Chromium's `PerformanceObserver` entries of `element` (Element Timing),
 * `largest-contentful-paint`, `longtask`, `event` (Event Timing, `durationThreshold: 16`) and
 * `resource`; `web-vitals`' `onCLS` with `reportAllChanges: true`, loaded from the installed
 * package's IIFE build; each `loadingdone` of `document.fonts`; and a `requestAnimationFrame` loop
 * that stamps each frame, with the time `requestAnimationFrame` gives it, with the time of its
 * callback (`FrameEntry.at`) and with how many faces of the typeface the app ships the document's
 * font set holds loaded (`FrameEntry.typeface`), and, where the load asks for it, records the
 * boxes of the view row's controls, the header's controls and band, the rows in the viewport and
 * the row the load names (`BOX_GROUPS`). A box is recorded at the frame it is first drawn in and
 * at each frame it differs, rounded to whole pixels. The same loop watches the act a row armed
 * (`armStep`): the event's `timeStamp` comes from a capturing listener of the first trusted
 * `pointerdown` or `keydown` after the arming, the act's result is looked for in each frame's
 * callback after it, and the act is read to the Element Timing paint of the rows its result drew,
 * or, for a result that draws no rows, to the callback of the first frame that holds it
 * (`actReading`). A result of rows is looked for only among the rows of a view the page put in
 * the document since the event, which a mutation observer started at the event names
 * (`watchRowsSince`), and the ring's only from the row the focus was on at the event to the next
 * row drawn: no event and no frame of such an act reads every row of the view, which would be the
 * instruments' own work inside the window the row reads. Only a row the act acts on that the page
 * replaced since the act took it is looked for again among every row, by its key (`resolve`).
 *
 * **What the readers take**: plain arrays of those entries, in the shapes the observers give
 * them, serialised (`LoadRecord`), so a load's capture (`LoadCapture`) can be read back from a
 * fixture and every rule tested without a browser. Time is the page's own performance time,
 * which starts at the navigation's start.
 */

// ---------------------------------------------------------------------------------------------
// The entries, as a load's record serialises them.
// ---------------------------------------------------------------------------------------------

/** A task the Long Tasks API reported. */
export interface TaskEntry {
  readonly duration: number;
  readonly name?: string;
  readonly startTime: number;
}

/** An Element Timing entry, tied to the row whose first line its element is: by the row's
 *  identity in this load (`row`) and its words for a failure (`label`), or null for an element
 *  that stands in no row, or that was gone from the document by the time the entry was read. */
export interface ElementEntry {
  readonly identifier: string;
  readonly label: string | null;
  readonly loadTime: number;
  readonly name: string;
  readonly renderTime: number;
  readonly row: number | null;
  readonly startTime: number;
}

/** A candidate of the largest contentful paint. */
export interface LcpEntry {
  readonly element: string | null;
  readonly loadTime: number;
  readonly renderTime: number;
  readonly size: number;
  readonly startTime: number;
  readonly url: string;
}

/** An Event Timing entry, one of at least 16 ms. */
export interface EventEntry {
  readonly duration: number;
  readonly interactionId: number;
  readonly name: string;
  readonly processingEnd: number;
  readonly processingStart: number;
  readonly startTime: number;
}

/** A Resource Timing entry: a request the page made, once its answer has ended. */
export interface ResourceEntry {
  readonly duration: number;
  readonly initiatorType: string;
  /** The request's whole address. */
  readonly name: string;
  readonly requestStart: number;
  readonly responseEnd: number;
  readonly responseStart: number;
  readonly startTime: number;
}

/** One report of `web-vitals`' `onCLS`: the layout shift of the load so far, its largest session
 *  window, and the shifts of that window. */
export interface ClsReport {
  readonly delta: number;
  readonly shifts: readonly {
    readonly hadRecentInput: boolean;
    /** Each element the shift moved: its tag and `data-testid`, its first words, and its box
     *  before and after (`width x height @ x,y`), so a row that fails on a shift names what moved
     *  in the run that failed it. */
    readonly sources: readonly string[];
    readonly startTime: number;
    readonly value: number;
  }[];
  readonly value: number;
}

/** One frame of the page's `requestAnimationFrame` loop. */
export interface FrameEntry {
  /** `performance.now()` in the frame's callback, which is inside the task that renders the
   *  frame: a task that starts after it is a task after the frame. An act whose result draws no
   *  rows is read to it (`actReading`). */
  readonly at: number;
  /** The foot of the header, in px from the viewport's top: what a row stands under. */
  readonly foot: number;
  /** The viewport's height, in px. */
  readonly height: number;
  /** Whether the document holds a row of a view. */
  readonly rows: boolean;
  /** The time `requestAnimationFrame` gives the frame, which is the frame's start: an input the
   *  frame handles before its callbacks has a `timeStamp` after it. It is kept for the first
   *  drawings (`firstDrawing`), which are frames, not acts. */
  readonly time: number;
  /** How many faces of the typeface the app ships (`TYPEFACE`) the document's font set held
   *  loaded at the frame's callback: the frame in which it grows and the frame after it are the
   *  typeface's swap (`boxesMoved`). */
  readonly typeface: number;
  /** Whether the document holds the view row's controls. */
  readonly viewRow: boolean;
}

/** A box, in px from the viewport's top left, rounded to whole pixels. */
export interface Box {
  readonly height: number;
  readonly width: number;
  readonly x: number;
  readonly y: number;
}

/** One element's box at one frame: the frame it was first drawn in, or one where it differed. */
export interface BoxEntry {
  readonly box: Box;
  /** The frame's index in the record's `frames`. */
  readonly frame: number;
  readonly group: string;
  /** The element's identity in this load, which the same element keeps across frames. */
  readonly id: number;
  readonly label: string;
}

/** One step of an act the page was armed for (`armStep`), by the index it was armed under. */
export interface ActRecord {
  /** The row the press aimed at, as the frame recorder names it (`BoxEntry.label`): the row whose
   *  fold control it pressed, or the row it pressed. Absent for a key and a press on a control. */
  readonly aimed?: string;
  /** The first trusted `pointerdown` or `keydown` after the arming, with what it landed on in
   *  words (`target`: the control, link, menu item or row the element it reached is in), which a
   *  record taken before the init script named it lacks; null while none came. */
  readonly event: {
    readonly target?: string;
    readonly timeStamp: number;
    readonly type: string;
  } | null;
  /** The first frame after the event in which the control reads as current and the view's place
   *  shows that it loads, or the result shows (an act that is no view press: its result's). */
  readonly loading: number | null;
  readonly measured: boolean;
  readonly name: string;
  /** The first frame after the event whose document holds the result. */
  readonly result: number | null;
  /** The rows the result drew, by their identity in this load (`ElementEntry.row`), where the
   *  result is rows (`view`, `more`): at the frame that found the result, the rows of a view the
   *  document did not hold at the event (for a view press, those outside the place it reads
   *  busy), those of them in the viewport under the header, else all of them. Null for a result
   *  that draws no rows, and while no frame has found the result. */
  readonly rows: readonly number[] | null;
}

/** A row of the first screen as the load ends: its identity, its words for a failure, and the
 *  earliest Element Timing paint of its first line, null where none came. */
export interface FirstScreenRow {
  readonly id: number;
  readonly label: string;
  readonly paint: number | null;
}

/** What the init script collected over one load. */
export interface LoadRecord {
  readonly acts: readonly ActRecord[];
  readonly boxes: readonly BoxEntry[];
  readonly cls: readonly ClsReport[];
  readonly element: readonly ElementEntry[];
  readonly event: readonly EventEntry[];
  /** `performance.now()` at each `loadingdone` of `document.fonts`. */
  readonly fontsDone: readonly number[];
  readonly frames: readonly FrameEntry[];
  readonly lcp: readonly LcpEntry[];
  readonly longtask: readonly TaskEntry[];
  readonly resource: readonly ResourceEntry[];
  /** `performance.timeOrigin`: the navigation's start, in ms since the epoch. */
  readonly timeOrigin: number;
  /** The entry types this browser has no observer of. */
  readonly unobserved: readonly string[];
  /** Whether `web-vitals` was in the page for the init script to call. */
  readonly vitals: boolean;
}

/** A request of the load from its start to its end, in the page's performance time, `end` null
 *  while it is in flight. A WebSocket is `websocket`: Playwright reports a socket apart from the
 *  requests, and the page's live socket (`GET /ws/live`) stays open for the page's life. */
export interface RequestSpan {
  readonly end: number | null;
  readonly kind: "request" | "websocket";
  readonly start: number;
  readonly url: string;
}

/** One load's raw readings, as the capture row prints them and a fixture holds them. */
export interface LoadCapture {
  readonly end: number;
  readonly firstScreen: readonly FirstScreenRow[];
  readonly rate: number;
  readonly record: LoadRecord;
  readonly requests: readonly RequestSpan[];
}

// ---------------------------------------------------------------------------------------------
// The rules.
// ---------------------------------------------------------------------------------------------

/** A task longer than this is a long task, which holds a load open (the spec's "no task longer
 *  than 50 ms"). */
export const LONG_TASK_MS = 50;

/** How long the page must have no request in flight and no long task for the load to have
 *  ended. */
export const LOAD_QUIET_MS = 1_000;

/** The boxes R3 holds after their first drawing: the view row's controls (its toggles, their
 *  counts' labels, and below 1280 px the one control), the header's controls and the header's
 *  band. A group that matches no element at a row's width fails that row (`groupsUndrawn`). */
export const BOX_GROUPS = {
  "view row's controls": [
    '[data-testid="issue-presets"] button',
    '[data-testid="issue-presets"] label',
    '[data-filter-row] button[aria-haspopup="menu"]',
  ],
  "header's controls": ["[data-identity-block] button", '[data-testid="issue-state-actions"] > *'],
  "header's band": ["[data-identity-block]"],
} as const satisfies Readonly<Record<string, readonly string[]>>;

/** Where a group of `IN_SHORT_GROUPS` stands: at every width, below the width the Contents pane
 *  stands from, or from that width up. */
export type GroupWidth = "any" | "below the pane" | "with the pane";

/** The views a group of `IN_SHORT_GROUPS` is drawn in: every view that draws In short, the views
 *  that draw the outline's In short above the stage, or the Spec view, which draws In short as its
 *  own first group below 1024 px. */
export type GroupViews = "any" | "outline" | "spec";

/** One group of `IN_SHORT_GROUPS`: its selectors, the widths and views it stands at, and whether
 *  its first element in document order alone is kept. */
export interface WidthGroup {
  readonly first?: boolean;
  readonly selectors: readonly string[];
  readonly views: GroupViews;
  readonly width: GroupWidth;
}

/** The width the Contents pane stands beside the stage from: the page's `CONTENTS_PANE_QUERY`
 *  (`web/src/features/issue-page/contents-frame.tsx`), 1024 px. */
export const PANE_QUERY = "(min-width: 64rem)";

/** In short's boxes, which R3 holds after their first drawing too (decision 628): its two rows,
 *  wherever it stands, and what stands under them: below 1024 px the children's section under In
 *  short above the stage, and the first row under the Spec view's own first group, and from
 *  1024 px the Contents heading under In short in the Contents pane. Each group is recorded at the
 *  widths it stands at (`GroupWidth`), and none fails a row it is not drawn in (`groupsUndrawn`
 *  reads `BOX_GROUPS` alone): Conversation and Spec draw every group of their width and view
 *  (`inShortUndrawn`). */
export const IN_SHORT_GROUPS = {
  "In short's rows": {
    selectors: ['[data-testid="issue-three-things"] [data-brief-row]'],
    views: "any",
    width: "any",
  },
  "the children's section": {
    selectors: ["[data-children-section]"],
    views: "outline",
    width: "below the pane",
  },
  "the first row under the Spec view's In short": {
    first: true,
    // The first statement after the wrapper of the Spec view's own In short group.
    selectors: [
      '[data-spec-body] div:has(> [data-testid="issue-three-things"]) ~ div [data-spec-statement]',
    ],
    views: "spec",
    width: "below the pane",
  },
  "the Contents heading": {
    // The pane's heading of the Contents list, which In short's own heading is not.
    selectors: ['[data-testid="issue-contents"] h2:not([data-testid="issue-three-things"] h2)'],
    views: "any",
    width: "with the pane",
  },
} as const satisfies Readonly<Record<string, WidthGroup>>;

/** The group of the rows in the viewport, which the frame recorder keeps beside `BOX_GROUPS`. */
export const ROWS_GROUP = "rows in the viewport";

/** The group of the row a load names. */
export const NAMED_GROUP = "the named row";

/** The group of the answer of the row a load names, where it names an answered question
 *  (`InstrumentConfig.answer`). */
export const ANSWER_GROUP = "the named row's answer";

/** When the load ended: one second after the later of the end of the last task longer than
 *  50 ms and the end of the last request, or null where a request is in flight or that second
 *  has not passed by `now`. A WebSocket is no request in flight. With neither, the load ends one
 *  second after the navigation started. */
export function loadEnd(
  tasks: readonly TaskEntry[],
  requests: readonly RequestSpan[],
  now: number
): number | null {
  let last = 0;
  for (const task of tasks) {
    if (task.duration > LONG_TASK_MS) last = Math.max(last, task.startTime + task.duration);
  }
  for (const request of requests) {
    if (request.kind === "websocket") continue;
    if (request.end === null) return null;
    last = Math.max(last, request.end);
  }
  const end = last + LOAD_QUIET_MS;
  return now >= end ? end : null;
}

/** What a load reads for a bound that does not apply to it: an act's read, in a load whose act
 *  needed none (`actBounds`). */
export const NOT_APPLICABLE = "n/a";

/** One load's reading of a bound: a number; null where the load gave none, which counts as
 *  larger than any; or `NOT_APPLICABLE` where the bound does not apply to the load, which meets
 *  it, since that load spent nothing on what the bound limits. */
export type Reading = number | null | typeof NOT_APPLICABLE;

/** The fourth smallest of five readings, which a bound holds when it meets: one load in five may
 *  read over it. A load the bound does not apply to sorts first, and one that gave no reading
 *  last, so two of the latter leave no fourth smallest, and a bound that applies to no load reads
 *  `NOT_APPLICABLE`. */
export function fourthSmallest(readings: readonly Reading[]): Reading {
  if (readings.length !== 5) {
    throw new Error(`a bound is read over five readings, and this one has ${readings.length}`);
  }
  const rank = (reading: Reading) =>
    reading === NOT_APPLICABLE
      ? Number.NEGATIVE_INFINITY
      : reading === null
        ? Number.POSITIVE_INFINITY
        : reading;
  return [...readings].sort((a, b) => rank(a) - rank(b) || 0)[3] ?? null;
}

/** One bound of one row: its name, a single word, the processor's slowing, the five loads'
 *  readings and its limit. */
export interface BoundReading {
  readonly bound: string;
  readonly limit: number;
  readonly rate: number;
  readonly readings: readonly Reading[];
}

/** Whether the bound holds: the fourth smallest of its five readings meets its limit, a load the
 *  bound does not apply to meeting it. */
export function boundHolds(reading: BoundReading): boolean {
  const fourth = fourthSmallest(reading.readings);
  return fourth === NOT_APPLICABLE || (fourth !== null && fourth <= reading.limit);
}

/** A reading, as a line prints it: to three decimals at most, `none` for a load that gave none,
 *  `n/a` for a load the bound does not apply to. */
function printed(value: Reading): string {
  if (value === null) return "none";
  return value === NOT_APPLICABLE ? value : String(Math.round(value * 1000) / 1000);
}

/** The line a row prints for one bound:
 *  `<bound> rate=<r> readings=<five> limit=<l> fourth=<v> <pass or fail>`. */
export function readingLine(reading: BoundReading): string {
  if (!/^\S+$/.test(reading.bound)) {
    throw new Error(
      `a bound is named in one word, so its line splits on spaces: "${reading.bound}"`
    );
  }
  const fourth = fourthSmallest(reading.readings);
  return [
    reading.bound,
    `rate=${printed(reading.rate)}`,
    `readings=${reading.readings.map(printed).join(",")}`,
    `limit=${printed(reading.limit)}`,
    `fourth=${printed(fourth)}`,
    boundHolds(reading) ? "pass" : "fail",
  ].join(" ");
}

/** The first drawing of the view row, the first frame whose document holds its controls, and the
 *  first drawing of the rows, the first frame whose document holds a row of the view. */
export function firstDrawing(frames: readonly FrameEntry[]): {
  readonly rows: FrameEntry | null;
  readonly viewRow: FrameEntry | null;
} {
  return {
    rows: frames.find((frame) => frame.rows) ?? null,
    viewRow: frames.find((frame) => frame.viewRow) ?? null,
  };
}

/** The paint of the first screen: the latest Element Timing paint among its rows, and each of its
 *  rows that has no paint, which fails the bound whatever the others read. */
export function firstScreenPaint(rows: readonly FirstScreenRow[]): {
  readonly reading: number | null;
  readonly unpainted: readonly string[];
} {
  const painted = rows.flatMap((row) => (row.paint === null ? [] : [row.paint]));
  return {
    reading: painted.length === 0 ? null : Math.max(...painted),
    unpainted: rows.flatMap((row) => (row.paint === null ? [row.label] : [])),
  };
}

/** The largest contentful paint as the load ended: the last candidate reported by then. */
export function largestContentfulPaint(lcp: readonly LcpEntry[], until: number): number | null {
  let last: number | null = null;
  for (const candidate of lcp) {
    if (candidate.startTime <= until) last = candidate.startTime;
  }
  return last;
}

/** The longest task that started after `after`, 0 where none did: the Long Tasks API reports none
 *  shorter than 50 ms. */
export function longestTaskAfter(tasks: readonly TaskEntry[], after: number): number {
  let longest = 0;
  for (const task of tasks) {
    if (task.startTime > after) longest = Math.max(longest, task.duration);
  }
  return longest;
}

/** R2's task reading of a load: its longest task after the first drawing of the view row, a task
 *  that started after the frame that drew it, which is in a task of its own; null where the load
 *  drew no view row. */
export function longestTaskAfterViewRow(
  record: Pick<LoadRecord, "frames" | "longtask">
): number | null {
  const viewRow = firstDrawing(record.frames).viewRow;
  return viewRow === null ? null : longestTaskAfter(record.longtask, viewRow.at);
}

/** The `performance.measure` the new page makes around the task that publishes the outline's
 *  whole tree after its first screen's prefix (`web/src/features/issue-page/useIssueTree.ts`, the
 *  outline's first-screen build, `outline-first-screen.ts`). */
export const FIRST_SCREEN_PUBLICATION = "first-screen-publication";

/** The limit Row 1 reads that publication's task against (`publicationTask`), beside its bounds
 *  and held to by none: a slice's, `SLICE_LIMIT_MS` of `drawn-in-slices.ts`. */
export const FIRST_SCREEN_PUBLICATION_MS = 100;

/** One `performance.measure` the page made: when it started, and how long it ran. */
export interface MeasureEntry {
  readonly duration: number;
  readonly startTime: number;
}

/** The measures `page` made under `name`, in the order it made them. */
export async function measuresOf(page: Page, name: string): Promise<MeasureEntry[]> {
  return await page.evaluate(
    (measureName) =>
      performance
        .getEntriesByName(measureName, "measure")
        .map(({ duration, startTime }) => ({ duration, startTime })),
    name
  );
}

/**
 * The longest task of a load's publication of the outline's whole tree after its first screen's
 * prefix (`FIRST_SCREEN_PUBLICATION`): for each of the load's measures of it, the longest long task
 * that runs over the measure, or the measure's own length where none reached the 50 ms the Long
 * Tasks API reports from, and the longest of those; `NOT_APPLICABLE` for a load that published no
 * prefix - a filter's address, or a tree that fits its first screen.
 */
export function publicationTask(
  measures: readonly MeasureEntry[],
  tasks: readonly TaskEntry[]
): Reading {
  if (measures.length === 0) return NOT_APPLICABLE;
  let longest = 0;
  for (const measure of measures) {
    const end = measure.startTime + measure.duration;
    longest = Math.max(longest, measure.duration);
    for (const task of tasks) {
      if (task.startTime <= end && task.startTime + task.duration >= measure.startTime) {
        longest = Math.max(longest, task.duration);
      }
    }
  }
  return longest;
}

/** The longest Event Timing entry, 0 where none reached the 16 ms the observer reads from. */
export function longestEvent(events: readonly EventEntry[]): number {
  let longest = 0;
  for (const entry of events) longest = Math.max(longest, entry.duration);
  return longest;
}

/** The cumulative layout shift `web-vitals` last reported, null where it reported none. */
export function layoutShift(cls: readonly ClsReport[]): number | null {
  return cls.at(-1)?.value ?? null;
}

/** The path and query of a request's address, which is how a failure names a read. */
function pathOf(address: string): string {
  const url = new URL(address);
  return `${url.pathname}${url.search}`;
}

/** A box that changed after its first drawing, at the frame it changed in. */
export interface BoxMove {
  readonly after: Box;
  /** The frame's `at`. */
  readonly at: number;
  readonly before: Box;
  readonly frame: number;
  readonly group: string;
  readonly label: string;
  /** The requests whose answer ended since the frame before, by path. */
  readonly reads: readonly string[];
}

/** Whether frame `index` laid out the typeface's swap. A face of the typeface turns loaded in the
 *  task that takes its file, which marks the page's text for a new layout in that face: the first
 *  frame whose callback counts more faces loaded than the frame before it (`FrameEntry.typeface`)
 *  lays the text out in it, or the frame after it where the page's next layout comes after that
 *  callback, so both frames are the swap. `loadingdone` marks no frame for certain: Chromium may
 *  dispatch it a frame or more after that layout (in `conversation-1440.json`, 140 ms after the
 *  frame that laid the face out). A frame is still the swap where a `loadingdone` came after the
 *  frame before it and by the frame after it, for a relayout in the frame just before the event
 *  or just after it. */
function swapFrame(
  frames: readonly FrameEntry[],
  fontsDone: readonly number[],
  index: number
): boolean {
  const grew = (at: number): boolean => {
    const frame = frames[at];
    const before = frames[at - 1];
    return frame !== undefined && before !== undefined && frame.typeface > before.typeface;
  };
  if (grew(index) || grew(index - 1)) return true;
  const after = frames[index - 1]?.at ?? Number.NEGATIVE_INFINITY;
  const by = frames[index + 1]?.at ?? Number.POSITIVE_INFINITY;
  return fontsDone.some((time) => time > after && time <= by);
}

/** Every box that changed after its first drawing and up to `until`, the load's end, but a change
 *  in a frame of the typeface's swap (`swapFrame`), which the row of the held typeface bounds.
 *  Each move names the element, its box before and after, and the reads that answered since the
 *  frame before. */
export function boxesMoved(
  record: Pick<LoadRecord, "boxes" | "fontsDone" | "frames" | "resource">,
  until: number
): BoxMove[] {
  const last = new Map<number, Box>();
  const moves: BoxMove[] = [];
  for (const entry of record.boxes) {
    const before = last.get(entry.id);
    last.set(entry.id, entry.box);
    const frame = record.frames[entry.frame];
    if (before === undefined || frame === undefined || frame.at > until) continue;
    if (swapFrame(record.frames, record.fontsDone, entry.frame)) continue;
    const since = record.frames[entry.frame - 1]?.at ?? Number.NEGATIVE_INFINITY;
    moves.push({
      after: entry.box,
      at: frame.at,
      before,
      frame: entry.frame,
      group: entry.group,
      label: entry.label,
      reads: record.resource
        .filter((read) => read.responseEnd > since && read.responseEnd <= frame.at)
        .map((read) => pathOf(read.name)),
    });
  }
  return moves;
}

/** A move in words, for a row's failure. */
export function moveLine(move: BoxMove): string {
  const [before, after] = [move.before, move.after].map(
    (box) => `${box.width}x${box.height} at (${box.x}, ${box.y})`
  );
  return (
    `${move.group} "${move.label}" changed its box at ${Math.round(move.at)} ms, from ` +
    `${before} to ${after}; reads answered since the frame before: ` +
    (move.reads.length === 0 ? "none" : move.reads.join(", "))
  );
}

/** Whether `box` stands in the viewport of `frame` below its header's foot: some of it is on
 *  screen there. */
function inViewOf(box: Box, frame: Pick<FrameEntry, "foot" | "height">): boolean {
  return box.height > 0 && box.y + box.height > frame.foot && box.y < frame.height;
}

/**
 * Each row in the viewport that changed its place - its `x` or its `y` - after frame `from` and up
 * to `until`, at the frame it changed in, as the frame recorder kept the rows (`ROWS_GROUP`): a
 * row that stood in the viewport in the frame before or stands there in that frame, but in a frame
 * of the typeface's swap (`swapFrame`), as `boxesMoved` reads it. A row first drawn after `from`
 * came from nowhere, and a row whose size alone changed kept its place. Each move names the reads
 * that answered since the frame before, as `boxesMoved` does.
 */
export function rowsMovedSince(
  record: Pick<LoadRecord, "boxes" | "fontsDone" | "frames" | "resource">,
  from: number,
  until: number
): BoxMove[] {
  const last = new Map<number, Box>();
  const moves: BoxMove[] = [];
  for (const entry of record.boxes) {
    if (entry.group !== ROWS_GROUP) continue;
    const before = last.get(entry.id);
    last.set(entry.id, entry.box);
    const frame = record.frames[entry.frame];
    const was = record.frames[entry.frame - 1];
    if (before === undefined || entry.frame <= from || frame === undefined || was === undefined) {
      continue;
    }
    if (frame.at > until || (before.x === entry.box.x && before.y === entry.box.y)) continue;
    if (!inViewOf(before, was) && !inViewOf(entry.box, frame)) continue;
    if (swapFrame(record.frames, record.fontsDone, entry.frame)) continue;
    moves.push({
      after: entry.box,
      at: frame.at,
      before,
      frame: entry.frame,
      group: entry.group,
      label: entry.label,
      reads: record.resource
        .filter((read) => read.responseEnd > was.at && read.responseEnd <= frame.at)
        .map((read) => pathOf(read.name)),
    });
  }
  return moves;
}

/**
 * Where the row the frame recorder names `label` (`ROWS_GROUP`) stood in frame `from`, null where
 * it was not drawn by then, whether it stood in that frame's viewport, and each box it stood at
 * after that frame and up to `until` whose place - its `x` or its `y` - differs from it. A row the
 * page drew again under the same name is the same row.
 */
export function rowPlaceSince(
  record: Pick<LoadRecord, "boxes" | "frames">,
  label: string,
  from: number,
  until: number
): { readonly at: Box | null; readonly inView: boolean; readonly moved: readonly Box[] } {
  let at: Box | null = null;
  const moved: Box[] = [];
  for (const entry of record.boxes) {
    if (entry.group !== ROWS_GROUP || entry.label !== label) continue;
    if (entry.frame <= from) {
      at = entry.box;
      continue;
    }
    const frame = record.frames[entry.frame];
    if (at === null || frame === undefined || frame.at > until) continue;
    if (entry.box.x !== at.x || entry.box.y !== at.y) moved.push(entry.box);
  }
  const shown = record.frames[from];
  return { at, inView: at !== null && shown !== undefined && inViewOf(at, shown), moved };
}

/** Each group of `BOX_GROUPS` the load drew no element of. */
export function groupsUndrawn(boxes: readonly Pick<BoxEntry, "group">[]): string[] {
  const drawn = new Set(boxes.map((entry) => entry.group));
  return Object.keys(BOX_GROUPS).filter((group) => !drawn.has(group));
}

/** Each group of `IN_SHORT_GROUPS` that stands at a width with the pane (`paned`) or without it,
 *  in the Spec view (`spec`) or a view that draws the outline, and that the load drew no element
 *  of. */
export function inShortUndrawn(
  boxes: readonly Pick<BoxEntry, "group">[],
  paned: boolean,
  spec: boolean
): string[] {
  const drawn = new Set(boxes.map((entry) => entry.group));
  return Object.entries(IN_SHORT_GROUPS)
    .filter(([, { width }]) => width === "any" || (width === "with the pane") === paned)
    .filter(([, { views }]) => views === "any" || (views === "spec") === spec)
    .map(([group]) => group)
    .filter((group) => !drawn.has(group));
}

/** The box of the named row of `group` (`NAMED_GROUP` unless given) as frame `index` was drawn,
 *  null where it was not drawn by then. */
export function namedRowAt(
  record: Pick<LoadRecord, "boxes">,
  index: number,
  group: string = NAMED_GROUP
): Box | null {
  let box: Box | null = null;
  for (const entry of record.boxes) {
    if (entry.group === group && entry.frame <= index) box = entry.box;
  }
  return box;
}

/** Whether a box stands in the viewport of `frame` under its header: its top is on screen and
 *  below the header's foot. */
export function underHeader(box: Box, frame: Pick<FrameEntry, "foot" | "height">): boolean {
  return box.height > 0 && box.y >= frame.foot - 1 && box.y < frame.height;
}

/** One act's reading. */
export interface ActReading {
  /** The step's name, null where the page was never armed for it. */
  readonly act: string | null;
  /** From the event's `timeStamp` to the callback of the first frame after it in which the
   *  control reads as current and the view's place shows that it loads; where that frame is the
   *  result's own, the time the result was shown (`shown`). */
  readonly loading: number | null;
  /** Where the result needed a read the page did not hold: a read the page's code sent after the
   *  event and whose answer came by the callback of the frame that found the result. From the
   *  event to the first such read's start (`sent`), and from the last such answer to the time the
   *  result was shown (`drawn`). Null where no such read answered by then, so the result was
   *  drawn from what the page held. */
  readonly read: {
    readonly drawn: number;
    readonly sent: number;
    readonly url: string;
  } | null;
  /** From the event's `timeStamp` to the time the result was shown: the Element Timing paint of
   *  the rows the result drew (`rowsPainted`), or, for a result that draws no rows, the callback
   *  of the first frame whose document holds it (`FrameEntry.at`). Null where no frame held the
   *  result, or a row it drew has no paint. */
  readonly shown: number | null;
}

/** When the rows `rows` (`ActRecord.rows`) were all painted: the latest of each row's earliest
 *  Element Timing paint (its render time, else its load time, else its start). Null where a row
 *  has no paint, or `rows` names none. */
function rowsPainted(element: readonly ElementEntry[], rows: readonly number[]): number | null {
  let latest: number | null = null;
  for (const row of rows) {
    const paints = element
      .filter((entry) => entry.row === row)
      .map((entry) => entry.renderTime || entry.loadTime || entry.startTime);
    if (paints.length === 0) return null;
    latest = Math.max(latest ?? Number.NEGATIVE_INFINITY, Math.min(...paints));
  }
  return latest;
}

/** The names the clock rows give these steps (`issue-page-load.ts`). A saved load record
 *  carries the step's name, so a captured act and a live act use the same read rule. */
export const UNFOLD_ACT = "an unfold";
export const PAGE_ACT = "a press on the paging control";
export function viewActName(preset: Preset): string {
  return `a press on ${PRESET_NAMES[preset]}`;
}
const VIEW_ACTS = new Map(PRESET_ORDER.map((preset) => [viewActName(preset), preset] as const));

/** Whether a request is the read the named step draws its result from. An unfold or a paging
 *  press may read a page of the tree. A view press may read that view's tree or its filter.
 *  Other reads, including reference titles and replies, do not measure the act: its result
 *  waits for none of them. */
function isActRead(address: string, view: Preset | undefined, page: boolean): boolean {
  const url = new URL(address);
  const route = url.pathname.match(/^\/api\/v1\/issues\/[^/]+\/(tree|decisions)$/)?.[1];
  if (page) return route === "tree" && url.searchParams.has("cursor");
  if (route === "decisions") return view === "decisions";
  if (route !== "tree" || url.searchParams.has("cursor")) return false;
  const filter = url.searchParams.get("view");
  if (view === "graph") return filter === null && !url.searchParams.has("kind");
  if (view === "conversation") return filter === null && url.searchParams.has("kind");
  return filter === view;
}

/** Reads the step's time from its event to its result, as Verification v42 reads an act (Rows 4
 *  and 5): to the Element Timing paint of the rows the result drew, or, for a result that draws
 *  no rows (a control that reads as current, a fold, the ring, the caret), to the callback of the
 *  first frame whose document holds it. A task posted after the frame is no part of the reading:
 *  the browser may run it after later frames, or after a timer the page set in the same frame.
 *  Where the act needs a read whose answer the page does not hold at the event - either sent
 *  after the event, or sent before it and still in flight at it (Verification v31) - each
 *  matching request answered by the callback of the frame that found the result counts toward
 *  the three read bounds, with `sent` equal to 0 where a matching read was already out at the
 *  event. Only a read answered before the event leaves the act read once, from the event to the
 *  result. Only a press on a view, an unfold and a press on a paging control draw from a read:
 *  every other act is read once, from its event to its result, whatever the page read in that
 *  window - the Indent's (`indent`) among them, which the page draws before the server answers
 *  (decision 595), so it takes one limit of 200 ms and no read's three. */
export function actReading(
  record: Pick<LoadRecord, "acts" | "element" | "frames" | "resource">,
  index: number
): ActReading {
  const act = record.acts[index];
  const event = act?.event ?? null;
  if (act === undefined || event === null) {
    return { act: act?.name ?? null, loading: null, read: null, shown: null };
  }
  const found = act.result === null ? undefined : record.frames[act.result];
  const shownAt =
    found === undefined
      ? null
      : act.rows === null
        ? found.at
        : rowsPainted(record.element, act.rows);
  const loadingAt =
    act.loading === act.result
      ? shownAt
      : act.loading === null
        ? null
        : (record.frames[act.loading]?.at ?? null);
  const view = VIEW_ACTS.get(act.name);
  const page = act.name === UNFOLD_ACT || act.name === PAGE_ACT;
  const reads =
    found === undefined || shownAt === null || (view === undefined && !page)
      ? []
      : record.resource
          .filter(
            (entry) =>
              (entry.initiatorType === "fetch" || entry.initiatorType === "xmlhttprequest") &&
              (entry.startTime >= event.timeStamp || entry.responseEnd > event.timeStamp) &&
              entry.responseEnd <= found.at &&
              isActRead(entry.name, view, page)
          )
          .sort((a, b) => a.startTime - b.startTime);
  const first = reads[0];
  return {
    act: act.name,
    loading: loadingAt === null ? null : loadingAt - event.timeStamp,
    read:
      first === undefined || shownAt === null
        ? null
        : {
            drawn: shownAt - Math.max(...reads.map((entry) => entry.responseEnd)),
            sent: Math.max(0, first.startTime - event.timeStamp),
            url: pathOf(first.name),
          },
    shown: shownAt === null ? null : shownAt - event.timeStamp,
  };
}

/** The three bounds R2 reads of an act over its five loads, each named under `prefix` and held
 *  to `limit`. `result-ms`: the event to the time the result was shown (`ActReading.shown`), or
 *  for a load whose result needed a read (`ActReading.read`), the event to the frame in which the
 *  control reads as current and the view's place shows that it loads (`ActReading.loading`).
 *  `read-sent-ms`: the event to the read's start, and `read-drawn-ms`: the read's answer to the
 *  time the result was shown, each `NOT_APPLICABLE` for a load whose result needed no read. */
export function actBounds(
  prefix: string,
  rate: number,
  limit: number,
  readings: readonly ActReading[]
): BoundReading[] {
  return [
    {
      bound: `${prefix}.result-ms`,
      limit,
      rate,
      readings: readings.map((reading) =>
        reading.read === null ? reading.shown : reading.loading
      ),
    },
    {
      bound: `${prefix}.read-sent-ms`,
      limit,
      rate,
      readings: readings.map((reading) => reading.read?.sent ?? NOT_APPLICABLE),
    },
    {
      bound: `${prefix}.read-drawn-ms`,
      limit,
      rate,
      readings: readings.map((reading) => reading.read?.drawn ?? NOT_APPLICABLE),
    },
  ];
}

// ---------------------------------------------------------------------------------------------
// Acts: what a row presses, and what shows that it was done.
// ---------------------------------------------------------------------------------------------

/** A control a step presses: the first element `selector` finds whose own words, or the words of
 *  the element `within` finds inside it, are `text`; or the first it finds where no label is
 *  given. */
export interface ControlTarget {
  readonly kind: "control";
  readonly label?: { readonly text: string; readonly within: string | null };
  readonly selector: string;
}

/** What a press presses: a control; the fold control of the first row that `row` finds (an open
 *  row holding children), among the rows in the viewport under the header (`within: "viewport"`)
 *  or in the whole document (`within: "document"`, which `reveal` scrolls into view first), or of
 *  the last of them in the viewport under the header whose children are drawn under it, once the
 *  window stands at the end of the document (`within: "end"`, which `reveal` scrolls to first);
 *  the fold control of the row the step before folded; or a row itself (`kind: "row"`): the first
 *  row `row` finds, or with `drawn: "since"` the first of them the document did not hold at the
 *  event of the step before (a row that step drew), and with `sibling` the first of them that has
 *  a sibling above it among the rows `sibling` finds (the nearest row before it at its
 *  `aria-level`, with no row of a lower level, its parent, between), pressed on the words of its
 *  first line (the element `words` finds in it) where nothing that takes a press of its own
 *  stands, which puts the focus on the row. */
export type ActTarget =
  | ControlTarget
  | {
      readonly control: string;
      readonly kind: "fold";
      readonly row: string;
      readonly within: "document" | "end" | "viewport";
    }
  | { readonly control: string; readonly kind: "folded" }
  | {
      readonly drawn: "any" | "since";
      readonly kind: "row";
      readonly row: string;
      readonly words: string;
      /** Aim at the row rather than at words that now open the block editor. */
      readonly outsideWords?: string;
      /** The rows the pressed row's sibling above is found among: a row with none is not
       *  pressed. */
      readonly sibling?: string;
    };

/** How a step is made: the mouse at its target's box, or a key. */
export type ActInput =
  | { readonly kind: "press"; readonly target: ActTarget }
  | { readonly key: string; readonly kind: "key" };

/** What shows a step was done. `view`: the control `current` finds reads as current and the
 *  document holds a new row outside the busy part of the view. A fallback row drawn while
 *  the tree still reads busy does not finish the press. `busy` finds the loading place.
 *  `expanded`: the row the step pressed the fold control of
 *  reads `aria-expanded` as `value`. `ring`: the focus is on the visible row after (1) or before
 *  (-1) the one it was on at the event, in the viewport under the header. `more`: the document
 *  holds a row of a view that was not in it at the event, one a paging control drew. `focus`: the
 *  focus is on the row itself that the step pressed, or for a key the row the focus was in at the
 *  event. `caret`: the caret is in the text of the row that held the focus at the event: the
 *  focused element is an editable inside the box `box` finds in that row, which the row's editor
 *  is drawn in, and the selection is collapsed inside it. `indent`: among the rows `rows` finds,
 *  in the order drawn, each at its `aria-level`, the node of the row that held the focus at the
 *  event is drawn as a child of the row that was its sibling above then (`step` 1, an Indent): a
 *  row of that node one level deeper than the sibling, inside the sibling's group of rows (the
 *  rows after it, each deeper than it); or as the sibling after the row that was its parent then
 *  (`step` -1, an Outdent): a row of that node at the parent's level, after the parent's group. */
export type ActResult =
  | { readonly kind: "absent"; readonly selector: string }
  | { readonly kind: "present"; readonly selector: string }
  | { readonly busy: string; readonly current: ControlTarget; readonly kind: "view" }
  | { readonly kind: "expanded"; readonly value: "false" | "true" }
  | { readonly kind: "ring"; readonly step: -1 | 1 }
  | { readonly kind: "more" }
  | { readonly kind: "focus" }
  | { readonly box: string; readonly kind: "caret" }
  | { readonly kind: "indent"; readonly rows: string; readonly step: -1 | 1 };

/** One step of an act. */
export interface ActStep {
  readonly input: ActInput;
  readonly measured: boolean;
  readonly name: string;
  readonly result: ActResult;
}

/** When a step can be made: at the first drawing of the view row, at the first drawing of the
 *  rows, or now. */
export type ArmWhen = "now" | "rows" | "view row";

// ---------------------------------------------------------------------------------------------
// The browser side.
// ---------------------------------------------------------------------------------------------

/** What a load's instruments are given. */
export interface InstrumentConfig {
  /** The boxes the frame recorder keeps: `BOX_GROUPS`, the rows in the viewport and the rows the
   *  load names; the rows the load names alone; or none. */
  readonly boxes: "all" | "named" | "none";
  /** What the viewport's top stands under: the header's band and the view row. */
  readonly header: readonly string[];
  /** The row a load names, by the selector that finds it and words it holds, where it names
   *  one. */
  readonly named: NamedTarget | null;
  /** The element that draws the answer of the row the load names, where it names an answered
   *  question: the person's decision (root R4), drawn inside the question's row. Its box is
   *  recorded with the row's (`ANSWER_GROUP`). */
  readonly answer?: NamedTarget | null;
  /** Every row whose first line Element Timing reads: each view's and the children's
   *  section's. */
  readonly rows: string;
  /** A row of a view. */
  readonly viewRows: string;
}

/** A row a load names: the selector that finds it, and words it holds where it is told apart by
 *  them. */
export interface NamedTarget {
  readonly selector: string;
  readonly text: string | null;
}

/** The config the init script reads: the caller's, with the groups it records. */
export interface PageConfig extends InstrumentConfig {
  readonly answerGroup: string;
  readonly groups: Readonly<Record<string, readonly string[]>>;
  /** The groups recorded only at the widths they stand at (`IN_SHORT_GROUPS`), with the query of
   *  the width the Contents pane stands from (`PANE_QUERY`); none where not given. */
  readonly widthGroups?: {
    readonly groups: Readonly<Record<string, WidthGroup>>;
    readonly paneQuery: string;
  };
  readonly namedGroup: string;
  readonly rowsGroup: string;
  /** The family of the typeface the app ships, whose faces each frame counts loaded. */
  readonly typeface: string;
  /** The view row's controls, whose first frame is the first drawing of the view row. */
  readonly viewRow: string;
}

/** What the init script puts on the page. */
interface LoadInstruments {
  /** Arms step `index` once `when` has come and its target is drawn. */
  arm(index: number, step: ActStep, when: ArmWhen): boolean;
  /** How many rows of a view the page put in the document below the row the step armed under
   *  `index` pressed, since that step's event, and holds now: the rows drawn after a fold, under
   *  the folded row. Null where that step is not the one armed, heard no event or pressed no row. */
  drawnBelow(index: number): number | null;
  /** The rows in the viewport under the header now, with their paints. */
  firstScreen(): FirstScreenRow[];
  /** The armed press's point in the current layout, or null if its target is no longer drawn. */
  pressPoint(): { readonly x: number; readonly y: number } | null;
  /** The time now and the long tasks so far, every task the observer has queued included, which
   *  say whether the load has ended. */
  probe(): { readonly now: number; readonly tasks: readonly TaskEntry[] };
  /** What the init script has collected. */
  record(): LoadRecord;
  /** Whether a press on `step`'s target, where it is a control, the fold control of the first row
   *  in the document that holds children, or a row, reaches it: the target is drawn, and the
   *  topmost element where the press lands is it or inside it. Where it is not, the target is
   *  scrolled to the middle of the viewport, and the answer is false until the next frame reads
   *  it again. For the fold control of the last such row at the end of the document
   *  (`within: "end"`), the window is scrolled to the end until it stands there with that row's
   *  control in reach, as the slices move the end. True for a key and for the other fold
   *  targets, which are where they are. */
  reveal(step: ActStep): boolean;
  /** Whether the step armed under `index` has shown its result. */
  shown(index: number): boolean;
}

declare global {
  interface Window {
    __loadInstruments?: LoadInstruments;
    webVitals?: typeof WebVitals;
  }
}

/** The IIFE build of the installed `web-vitals`, which defines `webVitals` on the page. */
export const WEB_VITALS_IIFE = fileURLToPath(
  new URL("../node_modules/web-vitals/dist/web-vitals.iife.js", import.meta.url)
);

/**
 * The init script. It is serialised into the page, so it reads nothing outside itself but its
 * config; it runs in the top frame alone. It is exported for `load-readings.test.ts`, which runs
 * it against stand-ins of the browser's observers to hold what its readers take from them.
 */
export function instrumentPage(config: PageConfig): void {
  if (window.top !== window) return;

  // Element Timing's entry, which no lib of this tree declares; `web-vitals`' types declare the
  // largest contentful paint's and Event Timing's `interactionId`.
  interface ElementTiming extends PerformanceEntry {
    readonly element: Element | null;
    readonly identifier: string;
    readonly loadTime: number;
    readonly renderTime: number;
  }
  interface OpenAct {
    event: { readonly target: string; readonly timeStamp: number; readonly type: string } | null;
    loading: number | null;
    readonly measured: boolean;
    readonly name: string;
    result: number | null;
    rows: number[] | null;
    aimed?: string;
  }
  // The rows of a view the page put in the document since an event (`watchRowsSince`).
  interface RowsSince {
    // Each row found so far, in the order found, a row taken out of the document since among
    // them: a reader keeps those connected.
    rows(): ReadonlySet<Element>;
    stop(): void;
  }
  interface Armed {
    readonly act: OpenAct;
    focused: { readonly label: string; readonly row: Element } | null;
    readonly index: number;
    // For an indent: the node of the row the focus was in at the event, and the row it is read
    // against there, its sibling above for an Indent and its parent for an Outdent (`rowAbove`).
    moved: { readonly label: string; readonly node: string; readonly row: Element } | null;
    // The rows the step before drew since its event, among which a row this step aims at with
    // `drawn: "since"` is; null where no step before heard its event, which leaves every row.
    readonly pressSince: RowsSince | null;
    row: { readonly label: string; readonly row: Element } | null;
    // The rows of a view the page drew since this step's event, null until it.
    since: RowsSince | null;
    readonly step: ActStep;
  }

  const acts: OpenAct[] = [];
  const boxes: BoxEntry[] = [];
  const cls: ClsReport[] = [];
  const element: ElementEntry[] = [];
  const event: EventEntry[] = [];
  const fontsDone: number[] = [];
  const frames: FrameEntry[] = [];
  const lcp: LcpEntry[] = [];
  const longtask: TaskEntry[] = [];
  const resource: ResourceEntry[] = [];
  const unobserved: string[] = [];

  const ids = new WeakMap<Element, number>();
  let lastId = 0;
  const idOf = (of: Element): number => {
    const known = ids.get(of);
    if (known !== undefined) return known;
    lastId += 1;
    ids.set(of, lastId);
    return lastId;
  };
  const words = (of: Element): string => (of.textContent ?? "").replace(/\s+/g, " ").trim();
  const rowLabel = (row: Element): string => {
    // The row's own key, read in the order of the attributes the rows of the views carry, else
    // the id this load gave the row.
    let key: string | null = null;
    for (const name of ["data-row-key", "data-node-id", "data-child-entry"]) {
      // The script reads the DOM in the page itself: an attribute is the row's own, as the page
      // wrote it when it drew the row, and no Playwright probe of a state still to come.
      const value = row.getAttribute(name);
      if (value !== null) {
        key = value;
        break;
      }
    }
    const named = key ?? String(idOf(row));
    if (row.hasAttribute("data-child-entry")) return `child ${named}`;
    return `${row.getAttribute("data-node-type") ?? "row"} ${named}`;
  };

  // The earliest paint of each row's first line, by the row: Element Timing's element is the one
  // that owns the first line's text, inside the row.
  const rowPaints = new WeakMap<Element, number>();
  // An observer's callback runs in a task of its own some time after its entries are queued, so
  // an entry can be queued and not yet taken when a reader asks: each observer answers a flush,
  // which takes its queued entries (`takeRecords`) as the callback would, and every reader of
  // the entries flushes first.
  const flushes: (() => void)[] = [];
  const observe = (
    type: string,
    options: PerformanceObserverInit,
    take: (entry: PerformanceEntry) => void
  ): (() => void) => {
    if (!PerformanceObserver.supportedEntryTypes.includes(type)) {
      unobserved.push(type);
      return () => {};
    }
    const observer = new PerformanceObserver((list) => {
      for (const entry of list.getEntries()) take(entry);
    });
    observer.observe({ ...options, buffered: true, type });
    const flush = () => {
      for (const entry of observer.takeRecords()) take(entry);
    };
    flushes.push(flush);
    return flush;
  };
  observe("element", {}, (entry) => {
    const timing = entry as ElementTiming;
    const row = timing.element?.closest(config.rows) ?? null;
    const paint = timing.renderTime || timing.loadTime || timing.startTime;
    if (row !== null && !rowPaints.has(row)) rowPaints.set(row, paint);
    element.push({
      identifier: timing.identifier,
      label: row === null ? null : rowLabel(row),
      loadTime: timing.loadTime,
      name: timing.name,
      renderTime: timing.renderTime,
      row: row === null ? null : idOf(row),
      startTime: timing.startTime,
    });
  });
  observe("largest-contentful-paint", {}, (entry) => {
    const paint = entry as LargestContentfulPaint;
    lcp.push({
      element: paint.element?.tagName.toLowerCase() ?? null,
      loadTime: paint.loadTime,
      renderTime: paint.renderTime,
      size: paint.size,
      startTime: paint.startTime,
      url: paint.url,
    });
  });
  // The end of a load is read from these (`probe`), so they are flushed before it answers.
  const flushTasks = observe("longtask", {}, (entry) => {
    longtask.push({ duration: entry.duration, name: entry.name, startTime: entry.startTime });
  });
  observe("event", { durationThreshold: 16 }, (entry) => {
    const timing = entry as PerformanceEventTiming;
    event.push({
      duration: timing.duration,
      interactionId: timing.interactionId,
      name: timing.name,
      processingEnd: timing.processingEnd,
      processingStart: timing.processingStart,
      startTime: timing.startTime,
    });
  });
  observe("resource", {}, (entry) => {
    const timing = entry as PerformanceResourceTiming;
    resource.push({
      duration: timing.duration,
      initiatorType: timing.initiatorType,
      name: timing.name,
      requestStart: timing.requestStart,
      responseEnd: timing.responseEnd,
      responseStart: timing.responseStart,
      startTime: timing.startTime,
    });
  });
  window.webVitals?.onCLS(
    (metric) => {
      cls.push({
        delta: metric.delta,
        shifts: metric.entries.map((shift) => ({
          hadRecentInput: shift.hadRecentInput,
          sources: shift.sources.map((source) => {
            const node = source.node;
            const element = node instanceof Element ? node : (node?.parentElement ?? null);
            // The test id the element held at the shift, read in the shift's own report: a name
            // for the record, and no Playwright probe of a state still to come.
            const testId = element?.getAttribute("data-testid");
            const name =
              element === null
                ? "#text"
                : `${element.tagName.toLowerCase()}${testId ? `[data-testid=${testId}]` : ""}`;
            const words = (node?.textContent ?? "").replace(/\s+/g, " ").trim().slice(0, 40);
            const box = (rect: DOMRectReadOnly) =>
              `${Math.round(rect.width)}x${Math.round(rect.height)}@${Math.round(rect.x)},${Math.round(rect.y)}`;
            return `${name} "${words}" ${box(source.previousRect)} -> ${box(source.currentRect)}`;
          }),
          startTime: shift.startTime,
          value: shift.value,
        })),
        value: metric.value,
      });
    },
    { reportAllChanges: true }
  );
  document.fonts.addEventListener("loadingdone", () => {
    fontsDone.push(performance.now());
  });

  /** The header's foot: the lowest bottom of what the viewport's top stands under. */
  const foot = (): number => {
    let bottom = 0;
    for (const selector of config.header) {
      for (const part of document.querySelectorAll(selector)) {
        const box = part.getBoundingClientRect();
        if (box.height > 0) bottom = Math.max(bottom, box.bottom);
      }
    }
    return bottom;
  };
  const inViewport = (box: DOMRect, top: number): boolean =>
    box.width > 0 && box.height > 0 && box.bottom > top && box.top < window.innerHeight;

  // The frame recorder's boxes: each element's last box, and the rows it has seen in the viewport.
  const lastBoxes = new WeakMap<Element, string>();
  const watchedRows = new WeakSet<Element>();
  // The named rows as each was found, by its group, found again once the page replaced it.
  const named = new Map<string, Element>();
  const keep = (index: number, kept: Element, group: string, label: () => string) => {
    const rect = kept.getBoundingClientRect();
    if (rect.width === 0 && rect.height === 0) return;
    const box = {
      height: Math.round(rect.height),
      width: Math.round(rect.width),
      x: Math.round(rect.x),
      y: Math.round(rect.y),
    };
    const shape = `${box.x} ${box.y} ${box.width} ${box.height}`;
    if (lastBoxes.get(kept) === shape) return;
    lastBoxes.set(kept, shape);
    boxes.push({ box, frame: index, group, id: idOf(kept), label: label() });
  };
  const findNamed = (wanted: NamedTarget | null | undefined, group: string): Element | null => {
    if (wanted === null || wanted === undefined) return null;
    const held = named.get(group);
    if (held?.isConnected === true) return held;
    const found =
      [...document.querySelectorAll(wanted.selector)].find(
        (row) => wanted.text === null || words(row).includes(wanted.text)
      ) ?? null;
    if (found !== null) named.set(group, found);
    return found;
  };
  const recordBoxes = (index: number, top: number) => {
    if (config.boxes === "all") {
      // The groups of every width, and those of this width alone (`PageConfig.widthGroups`).
      const widthGroups = config.widthGroups;
      const paned = widthGroups !== undefined && window.matchMedia(widthGroups.paneQuery).matches;
      const groups = [
        ...Object.entries(config.groups).map(
          ([group, selectors]) => [group, selectors, false] as const
        ),
        ...Object.entries(widthGroups?.groups ?? {})
          .filter(([, { width }]) => width === "any" || (width === "with the pane") === paned)
          .map(([group, { first, selectors }]) => [group, selectors, first === true] as const),
      ];
      for (const [group, selectors, first] of groups) {
        const query = selectors.join(", ");
        const found = first
          ? [document.querySelector(query)]
          : [...document.querySelectorAll(query)];
        for (const control of found) {
          if (control === null) continue;
          keep(index, control, group, () => {
            // The script reads the DOM in the page itself: the control's name is its own, as the
            // page drew it in this frame, and no Playwright probe of a state still to come.
            const label = control.getAttribute("aria-label");
            return label ?? (words(control).slice(0, 48) || control.tagName.toLowerCase());
          });
        }
      }
      for (const row of document.querySelectorAll(config.rows)) {
        if (!watchedRows.has(row)) {
          if (!inViewport(row.getBoundingClientRect(), top)) continue;
          watchedRows.add(row);
        }
        keep(index, row, config.rowsGroup, () => rowLabel(row));
      }
    }
    for (const [wanted, group] of [
      [config.named, config.namedGroup],
      [config.answer, config.answerGroup],
    ] as const) {
      const found = findNamed(wanted, group);
      if (found === null) continue;
      // An answer is part of its question's row and no row of its own: it is named by that row.
      const row = found.closest(config.rows) ?? found;
      keep(index, found, group, () => rowLabel(row));
    }
  };

  // The rows of a view the page puts in the document from now on. A mutation observer started at
  // an act's event hears of each node put in the document after it, so the rows the act draws
  // are read among those, and no reader takes every row of the view to tell them from the rows
  // the page held at the event. A node taken out of a part of the document the page held at the
  // event, and not put in since itself, was in the document at the event: put back, as React puts
  // back a keyed child it moves among its siblings, it brings no row. The records wait until a
  // reader asks for the rows (`rows`), so an act that reads none spends nothing on them.
  const watchRowsSince = (): RowsSince => {
    const put = new WeakSet<Node>();
    const held = new WeakSet<Node>();
    const rows = new Set<Element>();
    const queued: MutationRecord[] = [];
    const observer = new MutationObserver((records) => {
      for (const record of records) queued.push(record);
    });
    observer.observe(document, { childList: true, subtree: true });
    const putSince = (node: Node | null): boolean => {
      for (let at = node; at !== null; at = at.parentNode) if (put.has(at)) return true;
      return false;
    };
    const take = (records: readonly MutationRecord[]) => {
      for (const record of records) {
        if (record.removedNodes.length > 0 && !putSince(record.target)) {
          for (const node of record.removedNodes) if (!put.has(node)) held.add(node);
        }
        for (const node of record.addedNodes) {
          if (held.has(node) || node.nodeType !== 1) continue;
          put.add(node);
          const added = node as Element;
          if (added.matches(config.viewRows)) rows.add(added);
          for (const row of added.querySelectorAll(config.viewRows)) {
            if (!held.has(row)) rows.add(row);
          }
        }
      }
    };
    return {
      rows: () => {
        take(queued.splice(0));
        take(observer.takeRecords());
        return rows;
      },
      stop: () => observer.disconnect(),
    };
  };

  // The act armed, and what a step that folds leaves for the step after it.
  let armed: Armed | null = null;
  let folded: { readonly label: string; readonly row: Element } | null = null;
  const resolve = (held: { readonly label: string; readonly row: Element }): Element | null =>
    held.row.isConnected
      ? held.row
      : ([...document.querySelectorAll(config.viewRows)].find(
          (row) => rowLabel(row) === held.label
        ) ?? null);
  const control = (target: ControlTarget): Element | null => {
    for (const found of document.querySelectorAll(target.selector)) {
      const label = target.label;
      if (label === undefined) return found;
      const holder = label.within === null ? found : found.querySelector(label.within);
      if (holder !== null && words(holder) === label.text) return found;
    }
    return null;
  };
  const foldControl = (row: Element, selector: string): Element | null =>
    [...row.querySelectorAll(selector)].find((found) => found.closest(config.viewRows) === row) ??
    null;
  // What takes a press of its own inside a row, which a press that puts the focus on the row
  // lands on none of.
  const PRESSABLE =
    'a, button, input, select, textarea, summary, [role="button"], [role="link"], [contenteditable="true"]';
  type RowAim = Extract<ActTarget, { readonly kind: "row" }>;
  // A row's level in its tree, its `aria-level`: NaN where it carries none, which equals no level.
  const levelOf = (row: Element): number => Number(row.getAttribute("aria-level") ?? Number.NaN);
  // The row above `row` in `drawn`, rows in the order drawn, that an Indent or an Outdent of it is
  // read against: going up from it, the first row of a lower level is its parent (`step` -1), and
  // the first row at its level, where its parent does not come first, is its sibling above
  // (`step` 1). Null where it has none.
  const rowAbove = (row: Element, drawn: readonly Element[], step: -1 | 1): Element | null => {
    const level = levelOf(row);
    for (let at = drawn.indexOf(row) - 1; at >= 0; at -= 1) {
      const above = drawn[at];
      if (above === undefined) continue;
      const depth = levelOf(above);
      if (depth < level) return step === -1 ? above : null;
      if (step === 1 && depth === level) return above;
    }
    return null;
  };
  // With `drawn: "since"`, choose a row the preceding step's input drew since its event (for
  // example, a paging press), every row of a view where that step heard none: a row a step aims
  // at is a row of a view. Keep that baseline through arming and dispatch. With `sibling`, choose
  // a row that has a sibling above it among the rows `sibling` finds (`rowAbove`).
  const aimedRow = (aim: RowAim, since: RowsSince | null): Element | null => {
    const outline = aim.sibling === undefined ? [] : [...document.querySelectorAll(aim.sibling)];
    const drawn = aim.drawn === "since" && since !== null ? since.rows() : null;
    return (
      [...document.querySelectorAll(aim.row)].find(
        (row) =>
          row.getClientRects().length > 0 &&
          (drawn === null || drawn.has(row)) &&
          (aim.sibling === undefined || rowAbove(row, outline, 1) !== null)
      ) ?? null
    );
  };
  // Where a press on `row`'s first line lands on its words: a point of the line under the header
  // and in the viewport whose topmost element is the row's own and inside nothing in it that
  // takes a press of its own. Null where the line has no such point on screen.
  const wordsPoint = (
    row: Element,
    aim: RowAim,
    top: number
  ): { readonly x: number; readonly y: number } | null => {
    if (aim.outsideWords !== undefined) {
      const rect = row.getBoundingClientRect();
      const left = Math.max(0, rect.left);
      const right = Math.min(window.innerWidth, rect.right);
      const bottom = Math.min(window.innerHeight, rect.bottom);
      for (let y = Math.max(top, rect.top) + 1; y < bottom; y += 3) {
        for (let x = left + 1; x < right; x += 3) {
          const hit = document.elementFromPoint(x, y);
          if (hit === null || hit.closest(config.viewRows) !== row) continue;
          const taker = hit.closest(`${PRESSABLE}, ${aim.outsideWords}`);
          if (taker === null || !row.contains(taker)) return { x, y };
        }
      }
      return null;
    }
    const line = row.querySelector(aim.words) ?? row;
    for (const rect of line.getClientRects()) {
      const y = rect.top + rect.height / 2;
      if (y < top || y >= window.innerHeight) continue;
      for (let x = rect.left + 2; x < rect.right - 1; x += 12) {
        const hit = document.elementFromPoint(x, y);
        if (hit === null || hit.closest(config.viewRows) !== row) continue;
        const taker = hit.closest(PRESSABLE);
        if (taker === null || !row.contains(taker)) return { x, y };
      }
    }
    return null;
  };
  type FoldAim = Extract<ActTarget, { readonly kind: "fold" }>;
  // The last row `aim.row` finds in the viewport under the header whose children are drawn under
  // it - the row after it is one level deeper - with its fold control, whose middle stands there
  // too: the row a fold at the end of the drawn outline folds (`within: "end"`).
  const lastFoldable = (aim: FoldAim, top: number): { control: Element; row: Element } | null => {
    const rows = [...document.querySelectorAll(aim.row)];
    for (let at = rows.length - 1; at >= 0; at -= 1) {
      const row = rows[at];
      if (row === undefined || !inViewport(row.getBoundingClientRect(), top)) continue;
      const child = row.nextElementSibling;
      if (child === null || !child.matches(config.viewRows) || !(levelOf(child) > levelOf(row))) {
        continue;
      }
      const found = foldControl(row, aim.control);
      if (found === null) continue;
      const box = found.getBoundingClientRect();
      const middle = box.y + box.height / 2;
      if (middle >= top && middle < window.innerHeight) return { control: found, row };
    }
    return null;
  };
  const target = (
    aim: ActTarget,
    top: number,
    since: RowsSince | null = null
  ): {
    readonly control: Element;
    readonly point?: { readonly x: number; readonly y: number };
    readonly row: Element | null;
  } | null => {
    if (aim.kind === "control") {
      const found = control(aim);
      return found === null ? null : { control: found, row: null };
    }
    if (aim.kind === "folded") {
      const row = folded === null ? null : resolve(folded);
      const found = row === null ? null : foldControl(row, aim.control);
      return row === null || found === null ? null : { control: found, row };
    }
    if (aim.kind === "row") {
      const row = aimedRow(aim, since);
      const point = row === null ? null : wordsPoint(row, aim, top);
      return row === null || point === null ? null : { control: row, point, row };
    }
    if (aim.within === "end") return lastFoldable(aim, top);
    for (const row of document.querySelectorAll(aim.row)) {
      if (aim.within === "viewport" && !inViewport(row.getBoundingClientRect(), top)) continue;
      const found = foldControl(row, aim.control);
      if (found !== null) return { control: found, row };
    }
    return null;
  };
  const pressTarget = (aim: ActTarget, since: RowsSince | null) => {
    const found = target(aim, foot(), since);
    if (found === null) return null;
    const box = found.control.getBoundingClientRect();
    if (box.width === 0 || box.height === 0) return null;
    return {
      point: found.point ?? { x: box.x + box.width / 2, y: box.y + box.height / 2 },
      row: found.row,
    };
  };
  // The element after `from` in the document's order, its children first (`step` 1), or the one
  // before it (`step` -1): the next or the last before it of the elements `querySelectorAll`
  // lists, in its order. Null past either end.
  const elementFrom = (from: Element, step: -1 | 1): Element | null => {
    if (step === -1) {
      let before = from.previousElementSibling;
      if (before === null) return from.parentElement;
      while (before.lastElementChild !== null) before = before.lastElementChild;
      return before;
    }
    if (from.firstElementChild !== null) return from.firstElementChild;
    for (let at: Element | null = from; at !== null; at = at.parentElement) {
      if (at.nextElementSibling !== null) return at.nextElementSibling;
    }
    return null;
  };
  // Whether `row` is a row of a view the page draws, which the ring steps over where it is not.
  const drawnRow = (row: Element): boolean =>
    row.matches(config.viewRows) && row.getClientRects().length > 0;
  // Whether the focus is on the drawn row after (1) or before (-1) the one it was on at the
  // event, in the viewport under the header. That row is walked to from the row it was on, so
  // only the rows between them are read; where the focus was on no drawn row, a step forward
  // lands on the document's first drawn row and a step back on none.
  const ringHolds = (on: Armed, step: -1 | 1, top: number): boolean => {
    const now = document.activeElement?.closest(config.viewRows) ?? null;
    if (now === null) return false;
    const box = now.getBoundingClientRect();
    if (!(box.height > 0 && box.top >= top - 1 && box.top < window.innerHeight)) return false;
    const from = on.focused === null ? null : resolve(on.focused);
    // The focus still on the row it was on has made no step.
    if (now === from) return false;
    let at: Element | null;
    if (from !== null && drawnRow(from)) at = elementFrom(from, step);
    else if (step === 1) at = document.documentElement;
    else return false;
    for (; at !== null; at = elementFrom(at, step)) if (drawnRow(at)) return at === now;
    return false;
  };
  // Whether a row of a view the page drew since the step's event (`watchRowsSince`) is in the
  // document and `holds`.
  const drawnSince = (on: Armed, holds: (row: Element) => boolean): boolean => {
    for (const row of on.since?.rows() ?? []) if (row.isConnected && holds(row)) return true;
    return false;
  };
  const resultHolds = (on: Armed, top: number): boolean => {
    const result = on.step.result;
    switch (result.kind) {
      case "present":
        return document.querySelector(result.selector) !== null;
      case "absent":
        return document.querySelector(result.selector) === null;
      case "view":
        return (
          control(result.current) !== null &&
          drawnSince(on, (row) => row.closest('[aria-busy="true"]') === null)
        );
      case "expanded": {
        const row = on.row === null ? null : resolve(on.row);
        return row?.getAttribute("aria-expanded") === result.value;
      }
      case "ring":
        return ringHolds(on, result.step, top);
      case "more":
        return drawnSince(on, () => true);
      case "focus": {
        const held = on.row ?? on.focused;
        return held !== null && document.activeElement === resolve(held);
      }
      case "caret": {
        // The caret is in the row's text where the element holding the focus is an editable
        // inside the box the row's editor is drawn in, and the selection is one point in it.
        const row = on.focused === null ? null : resolve(on.focused);
        const active = document.activeElement as HTMLElement | null;
        const box = active?.closest(result.box) ?? null;
        if (row === null || active === null || box?.closest(config.viewRows) !== row) return false;
        if (!active.isContentEditable) return false;
        const selection = document.getSelection();
        return (
          selection !== null &&
          selection.rangeCount > 0 &&
          selection.isCollapsed &&
          selection.anchorNode !== null &&
          active.contains(selection.anchorNode)
        );
      }
      case "indent": {
        // The node's row among the rows in the order drawn, against the row it was read against
        // at the event: an Indent draws it one level deeper inside that sibling's group of rows,
        // and an Outdent at that parent's level, after the parent's group.
        const moved = on.moved;
        const reference = moved === null ? null : resolve(moved);
        if (moved === null || reference === null) return false;
        const rows = [...document.querySelectorAll(result.rows)];
        const from = rows.indexOf(reference);
        if (from === -1) return false;
        const depth = levelOf(reference);
        for (const row of rows.slice(from + 1)) {
          const inGroup = levelOf(row) > depth;
          // The script reads the DOM in the page itself: the node is the row's own, as the page
          // drew it in this frame, and no Playwright probe of a state still to come.
          if (row.getAttribute("data-node-id") === moved.node) {
            return result.step === 1
              ? inGroup && levelOf(row) === depth + 1
              : levelOf(row) === depth;
          }
          if (!inGroup) return false;
        }
        return false;
      }
    }
  };
  const loadsHolds = (on: Armed): boolean => {
    const result = on.step.result;
    return (
      result.kind === "view" &&
      control(result.current) !== null &&
      document.querySelector(result.busy) !== null
    );
  };
  // The rows a result of rows drew (`ActRecord.rows`), read at the frame that found it: the rows
  // of a view the page drew since the event (`watchRowsSince`), in the order found, outside the
  // place a view reads busy, those of them in the viewport under the header, else all of them;
  // null for a result of no rows.
  const drewRows = (on: Armed, top: number): number[] | null => {
    const result = on.step.result;
    if (result.kind !== "view" && result.kind !== "more") return null;
    const drawn: Element[] = [];
    for (const row of on.since?.rows() ?? []) {
      if (
        row.isConnected &&
        (result.kind === "more" || row.closest('[aria-busy="true"]') === null)
      ) {
        drawn.push(row);
      }
    }
    const seen = drawn.filter((row) => inViewport(row.getBoundingClientRect(), top));
    return (seen.length > 0 ? seen : drawn).map((row) => idOf(row));
  };
  // What an event landed on, in words: the control, link or menu item the element it reached is
  // in, else the row, else that element itself, by its kind and its name or its words.
  const landedOn = (reached: EventTarget | null): string => {
    const element = reached as Element | null;
    if (element === null || typeof element.closest !== "function") return "nothing named";
    const holder =
      element.closest('button, a, label, [role="menuitemradio"], [role="menuitem"]') ??
      element.closest(config.viewRows) ??
      element;
    // The script reads the DOM in the page itself: the name is the element's own as the page
    // drew it when the event reached it, and no Playwright probe of a state still to come.
    const named = holder.getAttribute("aria-label") ?? words(holder).slice(0, 48);
    return `${String(holder.tagName).toLowerCase()} "${named}"`;
  };
  // The rows the act armed last drew since its event, watched until the next act's event: the
  // step after it may aim at one of them (`Armed.pressSince`).
  let watching: RowsSince | null = null;
  const input = (happened: Event) => {
    if (!happened.isTrusted || armed === null || armed.act.event !== null) return;
    armed.act.event = {
      target: landedOn(happened.target),
      timeStamp: happened.timeStamp,
      type: happened.type,
    };
    watching?.stop();
    watching = watchRowsSince();
    armed.since = watching;
    const row = document.activeElement?.closest(config.viewRows) ?? null;
    armed.focused = row === null ? null : { label: rowLabel(row), row };
    const result = armed.step.result;
    if (result.kind === "indent" && row !== null) {
      const above = rowAbove(row, [...document.querySelectorAll(result.rows)], result.step);
      // The script reads the DOM in the page itself: the node is the row's own, as the page drew
      // it when the key reached it, and no Playwright probe of a state still to come.
      const node = row.getAttribute("data-node-id");
      armed.moved =
        above === null || node === null ? null : { label: rowLabel(above), node, row: above };
    }
  };
  window.addEventListener("pointerdown", input, { capture: true });
  window.addEventListener("keydown", input, { capture: true });

  // The frame loop: each frame stamped, its marks read, its boxes kept and the armed act watched.
  let drawnViewRow = false;
  let drawnRows = false;
  const tick = (time: number) => {
    requestAnimationFrame(tick);
    const at = performance.now();
    // The script reads the font set in the page itself: a face's status is the page's own as
    // this frame lays it out, and no Playwright probe of a state still to come.
    let typeface = 0;
    document.fonts.forEach((face) => {
      if (face.status === "loaded" && face.family.replace(/["']/g, "") === config.typeface) {
        typeface += 1;
      }
    });
    const index = frames.length;
    const top = foot();
    const viewRow = document.querySelector(config.viewRow) !== null;
    const rows = document.querySelector(config.viewRows) !== null;
    drawnViewRow ||= viewRow;
    drawnRows ||= rows;
    frames.push({
      at,
      foot: Math.round(top),
      height: window.innerHeight,
      rows,
      time,
      typeface,
      viewRow,
    });
    if (config.boxes !== "none") recordBoxes(index, top);
    const on = armed;
    if (on === null || on.act.event === null || on.act.result !== null) return;
    const shown = resultHolds(on, top);
    if (on.act.loading === null && (shown || loadsHolds(on))) on.act.loading = index;
    if (shown) {
      on.act.result = index;
      on.act.rows = drewRows(on, top);
    }
  };
  requestAnimationFrame(tick);

  window.__loadInstruments = {
    arm: (index, step, when) => {
      if (armed?.index === index) return true;
      if (when === "view row" && !drawnViewRow) return false;
      if (when === "rows" && !drawnRows) return false;
      const pressSince = armed?.since ?? null;
      if (step.input.kind === "press" && pressTarget(step.input.target, pressSince) === null) {
        return false;
      }
      const act: OpenAct = {
        event: null,
        loading: null,
        measured: step.measured,
        name: step.name,
        result: null,
        rows: null,
      };
      acts[index] = act;
      armed = {
        act,
        focused: null,
        index,
        moved: null,
        pressSince,
        row: null,
        since: null,
        step,
      };
      return true;
    },
    drawnBelow: (index) => {
      const on = armed;
      if (on === null || on.index !== index || on.since === null || on.row === null) return null;
      const pressed = resolve(on.row);
      if (pressed === null) return null;
      let drawn = 0;
      for (const row of on.since.rows()) {
        const below =
          pressed.compareDocumentPosition(row) & window.Node.DOCUMENT_POSITION_FOLLOWING;
        if (row.isConnected && below !== 0) drawn += 1;
      }
      return drawn;
    },
    firstScreen: () => {
      for (const flush of flushes) flush();
      const top = foot();
      return [...document.querySelectorAll(config.rows)].flatMap((row) =>
        inViewport(row.getBoundingClientRect(), top)
          ? [{ id: idOf(row), label: rowLabel(row), paint: rowPaints.get(row) ?? null }]
          : []
      );
    },
    pressPoint: () => {
      const on = armed;
      if (on === null || on.step.input.kind !== "press" || on.act.event !== null) return null;
      const found = pressTarget(on.step.input.target, on.pressSince);
      if (found === null) return null;
      on.row = found.row === null ? null : { label: rowLabel(found.row), row: found.row };
      if (on.row !== null) on.act.aimed = on.row.label;
      if (
        on.row !== null &&
        on.step.result.kind === "expanded" &&
        on.step.result.value === "false"
      ) {
        folded = on.row;
      }
      return found.point;
    },
    probe: () => {
      flushTasks();
      return { now: performance.now(), tasks: longtask };
    },
    record: () => {
      for (const flush of flushes) flush();
      return {
        acts,
        boxes,
        cls,
        element,
        event,
        fontsDone,
        frames,
        lcp,
        longtask,
        resource,
        timeOrigin: performance.timeOrigin,
        unobserved,
        vitals: window.webVitals !== undefined,
      };
    },
    reveal: (step) => {
      if (step.input.kind !== "press") return true;
      const aim = step.input.target;
      if (aim.kind === "folded") return true;
      if (aim.kind === "row") {
        const row = aimedRow(aim, armed?.since ?? null);
        if (row === null) return false;
        if (wordsPoint(row, aim, foot()) !== null) return true;
        row.scrollIntoView({ behavior: "instant", block: "center", inline: "nearest" });
        return false;
      }
      const top = foot();
      // At the end of the drawn outline (`within: "end"`), which the slices move on as they draw:
      // the window is scrolled to the end of the document again until it stands there with a
      // press in reach of the last row there whose children are drawn under it.
      const atTheEnd = aim.kind === "fold" && aim.within === "end";
      if (atTheEnd) {
        const end = document.documentElement.scrollHeight;
        if (Math.ceil(window.scrollY + window.innerHeight) < end - 1) {
          window.scrollTo({ behavior: "instant", top: end });
          return false;
        }
      }
      // During a desktop load we arm the first fold in the viewport without scrolling.
      // After the load, `makeSteps` asks to reveal it: if the first screen holds no branch,
      // scroll to the first foldable row before arming the very same viewport press.
      const found =
        aim.kind === "control"
          ? control(aim)
          : (target(aim, top)?.control ??
            (atTheEnd ? null : target({ ...aim, within: "document" }, top)?.control) ??
            null);
      if (found === null) return false;
      const box = found.getBoundingClientRect();
      const hit = document.elementFromPoint(box.x + box.width / 2, box.y + box.height / 2);
      if (hit !== null && found.contains(hit)) return true;
      if (!atTheEnd)
        found.scrollIntoView({ behavior: "instant", block: "center", inline: "nearest" });
      return false;
    },
    shown: (index) => acts[index]?.result != null,
  };
}

/** Installs the instruments on `page`, before its first navigation: `web-vitals`' IIFE build,
 *  then the init script that calls it. */
export async function installInstruments(page: Page, config: InstrumentConfig): Promise<void> {
  if (!existsSync(WEB_VITALS_IIFE)) {
    throw new Error(
      `${WEB_VITALS_IIFE} is missing: \`bun install\` at the repository's root installs ` +
        "web-vitals, a devDependency of packages/dispatch"
    );
  }
  // Playwright runs each init script inside a function of its own (`(() => { ... })();`,
  // `InitScript` in playwright-core), so the build's top-level `var webVitals` would stay local to
  // that function: the script names it on the window, where the init script below reads it.
  await page.addInitScript({
    content: `${readFileSync(WEB_VITALS_IIFE, "utf8")}\nwindow.webVitals = webVitals;`,
  });
  await page.addInitScript(instrumentPage, {
    ...config,
    groups: BOX_GROUPS,
    widthGroups: { groups: IN_SHORT_GROUPS, paneQuery: PANE_QUERY },
    answerGroup: ANSWER_GROUP,
    namedGroup: NAMED_GROUP,
    rowsGroup: ROWS_GROUP,
    typeface: TYPEFACE,
    viewRow: BOX_GROUPS["view row's controls"].join(", "),
  } satisfies PageConfig);
}

/** The requests of one load, which say whether one is in flight. */
export interface LoadRequests {
  /** Every request so far, in the performance time of the page whose time origin is `origin`. */
  spans(origin: number): RequestSpan[];
}

/** One request or socket as `watchLoadRequests` keeps it, in wall-clock ms, its end null while
 *  it is open. */
interface WatchedSpan {
  end: number | null;
  readonly kind: RequestSpan["kind"];
  readonly start: number;
  readonly url: string;
}

/**
 * Watches every request `page` makes from now on, and every WebSocket it opens, each from the
 * moment Playwright reports that the page sent it to the moment it reports that its answer, or
 * its failure, reached the page. Each moment is the wall clock (`now`) as the report arrives,
 * which `spans` puts on the page's own timeline by the page's `performance.timeOrigin`, so it is
 * late only by the report's way from the browser to this process.
 *
 * A route moves neither end. Playwright reports a request as the page sends it and before any
 * route acts on it (`requestStarted` emits the request, then hands it to the routes), and reports
 * it finished or failed once the answer reaches the page, whether the route continued it,
 * fulfilled it or aborted it (Chromium's `loadingFinished` and `loadingFailed`); a route that
 * holds a request back lengthens its span by the hold. `Request.timing()` is not read: for a
 * routed request its `startTime` is when the route let the request go, while its `responseEnd` is
 * counted from when the page sent it, so their sum put a font held back 3 s about 3.2 s after the
 * page had it (`typeface-held-back.json`, whose capture read it so). `now` is a seam for
 * `load-readings.test.ts`. Start it before the navigation.
 */
export function watchLoadRequests(page: Page, now: () => number = Date.now): LoadRequests {
  const watched: WatchedSpan[] = [];
  const open = new Map<Request, WatchedSpan>();
  page.on("request", (request) => {
    const span: WatchedSpan = { end: null, kind: "request", start: now(), url: request.url() };
    watched.push(span);
    open.set(request, span);
  });
  const settle = (request: Request) => {
    const span = open.get(request);
    if (span === undefined) return;
    open.delete(request);
    span.end = now();
  };
  page.on("requestfinished", settle);
  page.on("requestfailed", settle);
  page.on("websocket", (socket) => {
    const span: WatchedSpan = { end: null, kind: "websocket", start: now(), url: socket.url() };
    watched.push(span);
    socket.on("close", () => {
      span.end = now();
    });
  });
  return {
    spans: (origin) =>
      watched.map((span) => ({
        end: span.end === null ? null : span.end - origin,
        kind: span.kind,
        start: span.start - origin,
        url: span.url,
      })),
  };
}

/** How long a load may take to end before the row fails on it. */
const LOAD_END_MS = 90_000;

/** How often the end of a load is asked for. */
const LOAD_POLL_MS = 100;

/** The instruments `page` holds, or a failure that says they were installed too late. */
async function instrumented(page: Page): Promise<void> {
  // The init script is added before the page's first navigation and runs before any script of a
  // document, so a page that has committed holds the instruments now or never will.
  const held = await page.evaluate(() => window.__loadInstruments !== undefined);
  if (!held) {
    throw new Error(
      "the page holds no load instruments: installInstruments runs before the page's first goto"
    );
  }
}

/** Waits until the load has ended (`loadEnd`) and answers when it did, in the page's time. A load
 *  that does not end fails on what holds it open. */
export async function waitForLoadEnd(page: Page, requests: LoadRequests): Promise<number> {
  await instrumented(page);
  const origin = await page.evaluate(() => performance.timeOrigin);
  const found: { end: number | null } = { end: null };
  await expect
    .poll(
      async () => {
        const probe = await page.evaluate(
          () => window.__loadInstruments?.probe() ?? { now: 0, tasks: [] }
        );
        const spans = requests.spans(origin);
        found.end = loadEnd(probe.tasks, spans, probe.now);
        if (found.end !== null) return "ended";
        const flying = spans.filter((span) => span.kind === "request" && span.end === null);
        return flying.length > 0
          ? `in flight: ${flying.map((span) => span.url).join(", ")}`
          : `a request or a task over ${LONG_TASK_MS} ms ended less than ${LOAD_QUIET_MS} ms ago`;
      },
      {
        intervals: [LOAD_POLL_MS],
        message: `the load never had ${LOAD_QUIET_MS} ms with no request in flight and no long task`,
        timeout: LOAD_END_MS,
      }
    )
    .toBe("ended");
  if (found.end === null) throw new Error("the load's end was read and then lost");
  return found.end;
}

/** What the init script collected on `page`. A page whose `web-vitals` did not load, or whose
 *  browser observes no entry type the readers read, fails here rather than reading zeros. */
export async function recordOf(page: Page): Promise<LoadRecord> {
  await instrumented(page);
  // What the checks below read was fixed as the document started - whether `web-vitals` loaded,
  // which entry types this browser observes - so one instant's record answers them for good.
  const record = await page.evaluate(() => window.__loadInstruments?.record());
  if (record === undefined) throw new Error("the load instruments left the page");
  if (!record.vitals) {
    throw new Error(`the page had no webVitals for the init script to call: ${WEB_VITALS_IIFE}`);
  }
  if (record.unobserved.length > 0) {
    throw new Error(`this browser observes no ${record.unobserved.join(", ")} entries`);
  }
  return record;
}

/** The rows in the viewport under the header now, with their paints: the first screen, read as
 *  the load ends. */
export async function firstScreenOf(page: Page): Promise<FirstScreenRow[]> {
  await instrumented(page);
  return await page.evaluate(() => window.__loadInstruments?.firstScreen() ?? []);
}

/** How many rows of a view the page drew below the row that the step armed under `index` pressed,
 *  since that step's event, and holds now (`LoadInstruments.drawnBelow`): null where that step is
 *  no longer the one armed, heard no event or pressed no row. */
export async function drawnBelow(page: Page, index: number): Promise<number | null> {
  await instrumented(page);
  return await page.evaluate(
    (armedAt) => window.__loadInstruments?.drawnBelow(armedAt) ?? null,
    index
  );
}

/** The shape of what the page drew: the rows (`[data-node-row]`), every element of the document,
 *  and the UTF-8 bytes of the text of `[data-issue-page]`. */
export function pageShape(
  page: Page
): Promise<{ readonly bytes: number; readonly elements: number; readonly rows: number }> {
  return page.evaluate(() => ({
    bytes: new TextEncoder().encode(document.querySelector("[data-issue-page]")?.textContent ?? "")
      .length,
    elements: document.getElementsByTagName("*").length,
    rows: document.querySelectorAll("[data-node-row]").length,
  }));
}

/** How long a step's target may take to be drawn. */
const ARM_MS = 60_000;

/** Arms `page` for `step` under `index` once `when` has come and its target is drawn, polled at
 *  each frame. Arming keeps no coordinates: `makeInput` reads them before sending the press. */
export async function armStep(
  page: Page,
  index: number,
  step: ActStep,
  when: ArmWhen
): Promise<void> {
  try {
    await page.waitForFunction(
      (arming) => window.__loadInstruments?.arm(arming.index, arming.step, arming.when) === true,
      { index, step, when },
      { polling: "raf", timeout: ARM_MS }
    );
  } catch (error) {
    if (!(error instanceof errors.TimeoutError)) throw error;
    throw new Error(
      `${step.name} could not be made within ${ARM_MS} ms: ${
        step.input.kind === "press"
          ? `nothing drew its target, ${JSON.stringify(step.input.target)}`
          : `the page never drew ${when === "rows" ? "a row" : "the view row"}`
      }`
    );
  }
}

/**
 * Waits until a press on `step`'s target, where it is a control, the first row of the document
 * that holds children (`ActTarget`'s `within: "document"`) or a row pressed on its words, reaches
 * it, scrolling the target into the viewport where it is out of reach. An act made once the
 * reader has moved the page - after `j` brought a lower row on screen, at 1440 px the view row
 * scrolls under the band that stays at the top, and at 390 px the header scrolls away - is made
 * where a reader makes it, at a control they can press; and at 390 px the fold's row, which the
 * first screen does not hold, is scrolled to first. Other presses at the first drawing do not
 * wait for this (`makeSteps`).
 */
export async function revealStep(page: Page, step: ActStep): Promise<void> {
  try {
    await page.waitForFunction(
      (revealing) => window.__loadInstruments?.reveal(revealing) === true,
      step,
      { polling: "raf", timeout: ARM_MS }
    );
  } catch (error) {
    if (!(error instanceof errors.TimeoutError)) throw error;
    throw new Error(
      `${step.name} could not be made within ${ARM_MS} ms: no press at its target's centre ` +
        `reached it, scrolled into view or not: ${JSON.stringify(step.input)}`
    );
  }
}

/** Sends the key or a trusted mouse press. Read the target's current point immediately before
 *  sending the press, with no wait for stability. The native click still crosses the browser
 *  protocol; a DOM `.click()` would lose the trusted event and its Event Timing entry. */
export async function makeInput(page: Page, step: ActStep): Promise<void> {
  if (step.input.kind === "key") {
    await page.keyboard.press(step.input.key);
  } else {
    // The press uses the current layout, not a point the page reaches after settling.
    const point = await page.evaluate(() => window.__loadInstruments?.pressPoint() ?? null);
    if (point !== null) await page.mouse.click(point.x, point.y);
  }
}

/** How often a step's result is asked for. */
const SHOWN_POLL_MS = 50;

/** Whether the step armed under `index` shows its result within `timeout`. */
export async function resultShown(page: Page, index: number, timeout: number): Promise<boolean> {
  try {
    await page.waitForFunction(
      (armedAt) => window.__loadInstruments?.shown(armedAt) === true,
      index,
      {
        polling: SHOWN_POLL_MS,
        timeout,
      }
    );
    return true;
  } catch (error) {
    if (error instanceof errors.TimeoutError) return false;
    throw error;
  }
}
