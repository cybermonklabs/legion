/** The readers of `e2e/load-instruments.ts`, which turn the entries Chromium's performance
 *  observers give a load - long tasks, Element Timing, Event Timing, Resource Timing, the
 *  largest contentful paint, `web-vitals`' layout shift - and the frames the page's recorder
 *  stamps into the readings the load rows and the production script hold to their bounds. Each
 *  reader takes plain arrays of those entries, as a load's capture serialises them. The first
 *  cases write the entries out by hand, at the edges each rule draws; the last read four real
 *  loads, which the capture row of `e2e/issue-page-load.e2e.ts` printed in a builds Job, from
 *  `fixtures/load-readings/`, and assert what each reader must take from them, never a bound. */
import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { errors, type Page } from "@playwright/test";

import {
  ACT_MS,
  AFTER_LOAD_ENTERS,
  AFTER_LOAD_INDENT,
  answeredQuestion,
  DOCUMENT_ROW_SELECTOR,
  EDITOR_BOX_SELECTOR,
  HEADER_SELECTORS,
  LOAD_ACTS,
  LOAD_ROW_SELECTOR,
  LOADS,
  makeSteps,
  namedRow,
  ROWS_PAGE_CONTROL,
  rowAddress,
  untilReadings,
  VIEW_ROW_SELECTOR,
} from "../issue-page-load";
import { TYPEFACE } from "../issue-page-typeface";
import {
  ANSWER_GROUP,
  actBounds,
  actReading,
  armStep,
  BOX_GROUPS,
  type BoxEntry,
  boundHolds,
  boxesMoved,
  type ElementEntry,
  FIRST_SCREEN_PUBLICATION,
  FIRST_SCREEN_PUBLICATION_MS,
  type FrameEntry,
  firstDrawing,
  firstScreenPaint,
  fourthSmallest,
  groupsUndrawn,
  instrumentPage,
  type LoadCapture,
  type LoadRecord,
  largestContentfulPaint,
  layoutShift,
  loadEnd,
  longestEvent,
  longestTaskAfter,
  longestTaskAfterViewRow,
  makeInput,
  NAMED_GROUP,
  NOT_APPLICABLE,
  namedRowAt,
  type PageConfig,
  publicationTask,
  type RequestSpan,
  type ResourceEntry,
  ROWS_GROUP,
  readingLine,
  rowPlaceSince,
  rowsMovedSince,
  watchLoadRequests,
} from "../load-instruments";

/** A frame stamped `time` by `requestAnimationFrame` and read at `at` in its callback, with the
 *  header's foot at 120 px of a 900 px viewport and no face of the typeface loaded. */
function frame(time: number, marks: Partial<FrameEntry> = {}): FrameEntry {
  return {
    at: time + 1,
    foot: 120,
    height: 900,
    rows: false,
    time,
    typeface: 0,
    viewRow: false,
    ...marks,
  };
}

/** The Element Timing entry of row `row`'s first line, painted at `renderTime`. */
function paintOf(row: number, renderTime: number): ElementEntry {
  return {
    identifier: "issue-page-row",
    label: `row ${row}`,
    loadTime: 0,
    name: "text-paint",
    renderTime,
    row,
    startTime: renderTime,
  };
}

/** A read the page sent, as Resource Timing gives it. */
function read(path: string, startTime: number, responseEnd: number): ResourceEntry {
  return {
    duration: responseEnd - startTime,
    initiatorType: "fetch",
    name: `http://127.0.0.1:8080${path}`,
    requestStart: startTime,
    responseEnd,
    responseStart: responseEnd - 1,
    startTime,
  };
}

test("the load ends one second after the last task over 50 ms, and an open WebSocket is no request in flight", () => {
  const tasks = [
    { duration: 120, startTime: 100 },
    { duration: 80, startTime: 900 },
    // A task of 50 ms is no long task: the end counts only a task longer than 50 ms.
    { duration: 50, startTime: 1500 },
  ];
  const requests: RequestSpan[] = [
    { end: 700, kind: "request", start: 50, url: "http://127.0.0.1:8080/api/v1/issues/LAY-1" },
    // The page's live socket stays open for the page's life, and holds no load open.
    { end: null, kind: "websocket", start: 600, url: "ws://127.0.0.1:8080/ws/live" },
  ];
  expect(loadEnd(tasks, requests, 1979)).toBeNull();
  expect(loadEnd(tasks, requests, 1980)).toBe(1980);
  expect(loadEnd(tasks, requests, 9000)).toBe(1980);

  // A request still in flight holds the load open whatever time has passed.
  const open: RequestSpan = { end: null, kind: "request", start: 1000, url: "/api/v1/held" };
  expect(loadEnd(tasks, [...requests, open], 9000)).toBeNull();
  // A request that ends after the last long task moves the end a second past it.
  const late: RequestSpan = { end: 1400, kind: "request", start: 1000, url: "/api/v1/late" };
  expect(loadEnd(tasks, [...requests, late], 9000)).toBe(2400);
  // With nothing at all, the load ends one second after the navigation started.
  expect(loadEnd([], [], 1000)).toBe(1000);
});

test("a request's span runs from when the page sent it to when its answer or failure reached the page, on the page's timeline, whatever a route did with it", () => {
  // The page's `performance.timeOrigin`, and the wall clock as each of Playwright's reports
  // arrives: `at` ms into the page's life.
  const origin = 1_764_150_000_000;
  let clock = origin;
  const handlers = new Map<string, ((value: unknown) => void)[]>();
  const page = {
    on: (event: string, handler: (value: unknown) => void) => {
      handlers.set(event, [...(handlers.get(event) ?? []), handler]);
    },
  };
  const report = (event: string, value: unknown, at: number) => {
    clock = origin + at;
    for (const handler of handlers.get(event) ?? []) handler(value);
  };
  // A request with the timing Playwright gives it, which the span must not read.
  const request = (url: string, timing: { startTime: number; responseEnd: number }) => ({
    timing: () => timing,
    url: () => url,
  });
  const requests = watchLoadRequests(page as unknown as Page, () => clock);

  // A route continues the issue read, fulfils the identity read and aborts a write.
  const issue = request("http://127.0.0.1:8080/api/v1/issues/LAY-1", {
    responseEnd: 108,
    startTime: origin + 897,
  });
  const whoami = request("http://127.0.0.1:8080/auth/whoami", {
    responseEnd: -1,
    startTime: origin + 900,
  });
  const write = request("http://127.0.0.1:8080/api/v1/issues/LAY-1/read", {
    responseEnd: -1,
    startTime: origin + 1200,
  });
  // A route holds the typeface's file back 3 s, then continues it. Its timing is the one
  // Playwright gave the file in `typeface-held-back.json`: the start when the route let it go,
  // the end counted from when the page sent it, which together put it at 4,517 to 7,725 ms.
  const font = request("http://127.0.0.1:8080/assets/InterVariable-subset.woff2", {
    responseEnd: 3207.5,
    startTime: origin + 4517.25,
  });
  const socket = { on: () => {}, url: () => "ws://127.0.0.1:8080/ws/live" };
  report("request", issue, 897);
  report("request", whoami, 900);
  report("requestfinished", whoami, 903);
  report("websocket", socket, 968.5);
  report("requestfinished", issue, 1005);
  report("request", write, 1200);
  report("requestfailed", write, 1201);
  report("request", font, 1314.25);

  // While the route holds the file back, it is a request in flight, and the load has not ended.
  clock = origin + 2500;
  expect(requests.spans(origin).find((span) => span.url.endsWith(".woff2"))?.end).toBeNull();
  expect(loadEnd([], requests.spans(origin), 2500)).toBeNull();

  report("requestfinished", font, 4520.25);
  expect(requests.spans(origin)).toEqual([
    { end: 1005, kind: "request", start: 897, url: "http://127.0.0.1:8080/api/v1/issues/LAY-1" },
    { end: 903, kind: "request", start: 900, url: "http://127.0.0.1:8080/auth/whoami" },
    { end: null, kind: "websocket", start: 968.5, url: "ws://127.0.0.1:8080/ws/live" },
    {
      end: 1201,
      kind: "request",
      start: 1200,
      url: "http://127.0.0.1:8080/api/v1/issues/LAY-1/read",
    },
    {
      end: 4520.25,
      kind: "request",
      start: 1314.25,
      url: "http://127.0.0.1:8080/assets/InterVariable-subset.woff2",
    },
  ]);
  // The load ends a second after the file reached the page, not a second after 7,725 ms.
  expect(loadEnd([], requests.spans(origin), 9000)).toBe(5520.25);
});

test("the fourth smallest of five readings is what a bound is held to, and a load that gave none counts as over it", () => {
  expect(fourthSmallest([5, 1, 4, 2, 3])).toBe(4);
  expect(fourthSmallest([2500, 2600, 100, 2400, 3000])).toBe(2600);
  expect(fourthSmallest([100, null, 120, 130, 140])).toBe(140);
  expect(fourthSmallest([null, null, 1, 2, 3])).toBeNull();
  expect(() => fourthSmallest([1, 2, 3, 4])).toThrow(/five readings/);
});

test("a reading line names the rate, the five readings, the limit and the fourth smallest", () => {
  const holding = {
    bound: "first-screen.conversation.paint-ms",
    limit: 2500,
    rate: 2,
    readings: [1200, 1300.25, 1250, 2700, 1100],
  };
  expect(readingLine(holding)).toBe(
    "first-screen.conversation.paint-ms rate=2 readings=1200,1300.25,1250,2700,1100 limit=2500 fourth=1300.25 pass"
  );
  expect(boundHolds(holding)).toBe(true);

  const failing = { ...holding, readings: [2600, 2700, 100, 2800, 2550] };
  expect(readingLine(failing)).toBe(
    "first-screen.conversation.paint-ms rate=2 readings=2600,2700,100,2800,2550 limit=2500 fourth=2700 fail"
  );
  expect(boundHolds(failing)).toBe(false);

  // A load that gave no reading prints `none`, and two of them leave no fourth smallest.
  const unread = { ...holding, rate: 4, readings: [null, null, 1, 2, 3] };
  expect(readingLine(unread)).toBe(
    "first-screen.conversation.paint-ms rate=4 readings=none,none,1,2,3 limit=2500 fourth=none fail"
  );
  expect(boundHolds(unread)).toBe(false);

  // The bound is one word, so a reader of the line splits it on spaces.
  expect(() => readingLine({ ...holding, bound: "first screen" })).toThrow(/one word/);
  expect(() => readingLine({ ...holding, readings: [1, 2] })).toThrow(/five readings/);
});

// The outline's first-screen build (this part's load cut 4): Row 1 prints the longest
// task of the whole tree's publication after the prefix, read from the page's measure of it, under
// `first-screen-publication`, and holds it to nothing.
test("the publication's task is the longest long task over its measure, else the measure, and n/a with none", () => {
  const measure = { duration: 42, startTime: 1000 };
  expect(FIRST_SCREEN_PUBLICATION).toBe("first-screen-publication");
  expect(publicationTask([], [{ duration: 300, startTime: 900 }])).toBe(NOT_APPLICABLE);
  expect(publicationTask([measure], [])).toBe(42);
  expect(
    publicationTask(
      [measure],
      [
        { duration: 80, startTime: 990 },
        { duration: 300, startTime: 500 },
        { duration: 400, startTime: 1100 },
      ]
    )
  ).toBe(80);
  const line = readingLine({
    bound: `${FIRST_SCREEN_PUBLICATION}.conversation.longest-task-ms`,
    limit: FIRST_SCREEN_PUBLICATION_MS,
    rate: 4,
    readings: [62, 80, 71, NOT_APPLICABLE, 95],
  });
  expect(line).toBe(
    "first-screen-publication.conversation.longest-task-ms rate=4 readings=62,80,71,n/a,95 limit=100 fourth=80 pass"
  );
});

test("the first drawings are the first frame that holds the view row's controls and the first that holds a row", () => {
  const frames = [
    frame(16),
    frame(33, { viewRow: true }),
    frame(50, { viewRow: true }),
    frame(66, { rows: true, viewRow: true }),
  ];
  const drawn = firstDrawing(frames);
  expect(drawn.viewRow?.time).toBe(33);
  expect(drawn.rows?.time).toBe(66);
  expect(firstDrawing([frame(16)])).toEqual({ rows: null, viewRow: null });
});

test("the first screen is painted at the latest paint of its rows, and a row with no paint is named", () => {
  expect(
    firstScreenPaint([
      { id: 1, label: "comment c-1", paint: 900 },
      { id: 2, label: "comment c-2", paint: 1400 },
      { id: 3, label: "child LAY-2", paint: 1100 },
    ])
  ).toEqual({ reading: 1400, unpainted: [] });
  expect(
    firstScreenPaint([
      { id: 1, label: "comment c-1", paint: 900 },
      { id: 2, label: "ask a-1", paint: null },
    ])
  ).toEqual({ reading: 900, unpainted: ["ask a-1"] });
  expect(firstScreenPaint([])).toEqual({ reading: null, unpainted: [] });
});

test("a change of a box in the frame whose callback first counts a face of the typeface loaded, in the frame after it, or in a frame next to a loadingdone, is the swap; any other change is a move naming the element and its box before and after", () => {
  // A face of the typeface turned loaded before frame 2's callback.
  const frames = [16, 33, 50, 66, 83, 100, 116, 133].map((time, index) =>
    frame(time, { typeface: index >= 2 ? 1 : 0 })
  );
  const spec = { group: "view row's controls", id: 1, label: "Spec" };
  const row = { group: "rows in the viewport", id: 2, label: "comment c-1" };
  const box = (y: number) => ({ height: 20, width: 80, x: 10, y });
  const boxes: BoxEntry[] = [
    { ...spec, box: box(100), frame: 0 },
    { ...row, box: box(300), frame: 1 },
    // Frame 2 counts the face loaded, with no loadingdone near it: its change, and frame 3's,
    // where the page laid the text out in the face only at its next layout, are the swap.
    { ...spec, box: box(101), frame: 2 },
    { ...row, box: box(320), frame: 3 },
    // Frame 4 is neither: both of its changes are moves, each named with the read that answered
    // since frame 3.
    { ...row, box: box(340), frame: 4 },
    { ...spec, box: box(130), frame: 4 },
    // A loadingdone came at 110, after frame 5's callback and by frame 6's: a relayout in frame 6,
    // the frame after the event, is the swap too.
    { ...row, box: box(341), frame: 6 },
    // After the load has ended a box may move: the reader reads up to the end it is given.
    { ...spec, box: box(150), frame: 7 },
  ];
  const resource = [read("/api/v1/issues/LAY-1/tree?view=spec", 60, 70)];
  const moves = boxesMoved({ boxes, fontsDone: [110], frames, resource }, 120);
  expect(moves).toEqual([
    {
      after: box(340),
      at: 84,
      before: box(320),
      frame: 4,
      group: "rows in the viewport",
      label: "comment c-1",
      reads: ["/api/v1/issues/LAY-1/tree?view=spec"],
    },
    {
      after: box(130),
      at: 84,
      before: box(101),
      frame: 4,
      group: "view row's controls",
      label: "Spec",
      reads: ["/api/v1/issues/LAY-1/tree?view=spec"],
    },
  ]);
  const unloaded = frames.map((each) => ({ ...each, typeface: 0 }));
  const movedFrames = (record: Pick<LoadRecord, "fontsDone" | "frames">) =>
    boxesMoved({ ...record, boxes, resource }, 120).map((move) => move.frame);
  // Each mark alone: the face count holds frames 2 and 3, the loadingdone frame 6.
  expect(movedFrames({ fontsDone: [], frames })).toEqual([4, 4, 6]);
  expect(movedFrames({ fontsDone: [110], frames: unloaded })).toEqual([2, 3, 4, 4]);
  // With neither, every change up to the end is a move.
  expect(movedFrames({ fontsDone: [], frames: unloaded })).toEqual([2, 3, 4, 4, 6]);
});

test("Row 7 reads each row in the viewport that changed its place after the fold's first frame, up to the load's end, and the folded row's place, and no row first drawn after it, one whose size alone changed, one out of view or the typeface's swap", () => {
  const frames = [16, 33, 50, 66, 83, 100, 116].map((time) => frame(time));
  const row = (id: number, label: string, y: number, frameAt: number, height = 100): BoxEntry => ({
    box: { height, width: 376, x: 4, y },
    frame: frameAt,
    group: ROWS_GROUP,
    id,
    label,
  });
  const boxes: BoxEntry[] = [
    // Frame 1 is the fold's first frame: the folded ask, a comment above it, and one out of view.
    row(1, "comment c-1", 200, 0),
    row(2, "ask a-1", 400, 0),
    row(3, "comment c-9", 1_400, 0),
    // Frame 2: the next slice draws an ask under the folded one, the folded ask's size alone
    // changes, and the row out of view moves there.
    row(4, "ask a-2", 536, 2, 341),
    row(2, "ask a-1", 400, 2, 140),
    row(3, "comment c-9", 1_741, 2),
    // Frame 3: every row in view moves up by the fold's shrink, the comment out of view.
    row(1, "comment c-1", 39, 3),
    row(2, "ask a-1", 239, 3, 140),
    // Frame 4 is the typeface's swap.
    row(1, "comment c-1", 41, 4),
    // Frame 6 is after the load's end, at 110.
    row(4, "ask a-2", 300, 6, 341),
  ];
  const record = {
    boxes,
    fontsDone: [],
    frames: frames.map((each, at) => ({ ...each, typeface: at >= 4 ? 1 : 0 })),
    resource: [],
  };
  expect(
    rowsMovedSince(record, 1, 110).map((move) => [move.label, move.before.y, move.after.y])
  ).toEqual([
    ["comment c-1", 200, 39],
    ["ask a-1", 400, 239],
  ]);
  expect(rowPlaceSince(record, "ask a-1", 1, 110)).toEqual({
    at: { height: 100, width: 376, x: 4, y: 400 },
    inView: true,
    moved: [{ height: 140, width: 376, x: 4, y: 239 }],
  });
  expect(rowPlaceSince(record, "comment c-9", 1, 110).inView, "a row out of view").toBe(false);
  expect(rowPlaceSince(record, "ask a-2", 1, 110), "a row first drawn after the fold").toEqual({
    at: null,
    inView: false,
    moved: [],
  });
  // From the frame that moved them on, nothing moved.
  expect(rowsMovedSince(record, 3, 110)).toEqual([]);
});

// `untilReadings`, the rule by which Row 7 reads its loads: a load that gives no reading is made
// again, up to `LOADS` more loads in all, and the row fails unless `LOADS` loads give a reading.
// Each case makes its loads with a fake load maker, which hands out the loads of a list in order
// and throws on a load past its end.

/** A fake load: its place among the loads made, from 1, and whether it gives a reading. */
interface FakeLoad {
  readonly n: number;
  readonly reading: boolean;
}

/** A load maker whose nth load gives a reading where `readings[n - 1]` is true, and the count of
 *  the loads it made. */
function fakeLoads(readings: readonly boolean[]): {
  readonly load: () => Promise<FakeLoad>;
  readonly made: () => number;
} {
  let made = 0;
  return {
    load: async () => {
      const reading = readings[made];
      if (reading === undefined) {
        throw new Error(`load ${made + 1} was made, past the ${readings.length} the case holds`);
      }
      made += 1;
      return { n: made, reading };
    },
    made: () => made,
  };
}

/** The test of a reading that each case of `untilReadings` hands it. */
function readingOf(load: FakeLoad): boolean {
  return load.reading;
}

const READING = true;
const NO_READING = false;

test("five loads that each give a reading are the five readings, and no other load is made", async () => {
  const fake = fakeLoads([READING, READING, READING, READING, READING, READING, READING]);
  const { failure, loads, readings } = await untilReadings(fake.load, readingOf);
  expect(fake.made()).toBe(LOADS);
  expect(loads.map(({ load, reading }) => [load.n, reading])).toEqual([
    [1, READING],
    [2, READING],
    [3, READING],
    [4, READING],
    [5, READING],
  ]);
  expect(readings.map((load) => load.n)).toEqual([1, 2, 3, 4, 5]);
  expect(failure).toBeNull();
});

test("each load that gives no reading makes one more load, and the readings handed back are the readings alone, in order", async () => {
  const fake = fakeLoads([
    READING,
    NO_READING,
    READING,
    NO_READING,
    NO_READING,
    READING,
    READING,
    READING,
    READING,
    READING,
  ]);
  const { failure, loads, readings } = await untilReadings(fake.load, readingOf);
  expect(fake.made()).toBe(LOADS + 3);
  expect(loads.map(({ load, reading }) => [load.n, reading])).toEqual([
    [1, READING],
    [2, NO_READING],
    [3, READING],
    [4, NO_READING],
    [5, NO_READING],
    [6, READING],
    [7, READING],
    [8, READING],
  ]);
  expect(readings.map((load) => load.n)).toEqual([1, 3, 6, 7, 8]);
  expect(failure).toBeNull();
});

test("five loads with no reading in ten leave five readings at the tenth load, and the row reads them", async () => {
  const fake = fakeLoads([
    NO_READING,
    READING,
    NO_READING,
    READING,
    NO_READING,
    READING,
    NO_READING,
    READING,
    NO_READING,
    READING,
    READING,
  ]);
  const { failure, loads, readings } = await untilReadings(fake.load, readingOf);
  expect(fake.made()).toBe(2 * LOADS);
  expect(loads.filter(({ reading }) => !reading).map(({ load }) => load.n)).toEqual([
    1, 3, 5, 7, 9,
  ]);
  expect(readings.map((load) => load.n)).toEqual([2, 4, 6, 8, 10]);
  expect(failure).toBeNull();
});

test("six loads with no reading in ten end the loads at the tenth with four readings, and the row fails", async () => {
  const fake = fakeLoads([
    READING,
    NO_READING,
    NO_READING,
    READING,
    NO_READING,
    NO_READING,
    READING,
    NO_READING,
    NO_READING,
    READING,
    READING,
    READING,
  ]);
  const { failure, loads, readings } = await untilReadings(fake.load, readingOf);
  expect(fake.made()).toBe(2 * LOADS);
  expect(loads.map(({ load, reading }) => [load.n, reading])).toEqual([
    [1, READING],
    [2, NO_READING],
    [3, NO_READING],
    [4, READING],
    [5, NO_READING],
    [6, NO_READING],
    [7, READING],
    [8, NO_READING],
    [9, NO_READING],
    [10, READING],
  ]);
  expect(readings.map((load) => load.n)).toEqual([1, 4, 7, 10]);
  expect(failure).toBe(`4 of 10 loads gave a reading, and the row needs ${LOADS}`);
});

// Builds Job `e2e-rows-44zms` traced ten loads of the press on Spec at 390 px with the frame's
// stamp posted from its callback as a `user-blocking` task: Chromium ran one to three later
// frames before that task in every load, so the stamp read 9 to 64 ms after the loading frame's
// paint. The reading runs to the frame's callback, or to the rows' own paint, and no task posted
// after the frame is part of it.
test("an act whose result draws no rows reads from its event's timeStamp to the callback of the first frame whose document holds the result, whatever task runs after that frame", () => {
  // The press is handled inside the frame that starts at 990, before that frame's callbacks, so
  // its result is in the document when the callback at 1004 looks.
  const frames = [frame(970), frame(990, { at: 1004 }), frame(1040)];
  const acts = [
    {
      event: { timeStamp: 1000, type: "keydown" },
      loading: 1,
      measured: true,
      name: "j",
      result: 1,
      rows: null,
    },
  ];
  expect(actReading({ acts, element: [], frames, resource: [] }, 0)).toEqual({
    act: "j",
    loading: 4,
    read: null,
    shown: 4,
  });

  // An act whose result no frame showed gives no reading.
  const unshown = [{ ...acts[0], loading: null, result: null }];
  expect(actReading({ acts: unshown, element: [], frames, resource: [] }, 0)).toEqual({
    act: "j",
    loading: null,
    read: null,
    shown: null,
  });
  // An act the page never received gives none either.
  const unpressed = [{ ...acts[0], event: null, loading: null, result: null }];
  expect(actReading({ acts: unpressed, element: [], frames, resource: [] }, 0).shown).toBeNull();
});

test("an act whose result draws rows reads to the latest Element Timing paint of those rows, each row at its earliest, and gives no reading where one of them has no paint", () => {
  // The press shows Spec's place reading busy in the frame whose callback runs at 1012, and the
  // frame whose callback runs at 1040 finds the rows it drew, 7 and 8, painted at 1052 and 1056.
  // Row 8 paints another part of its first line later, and row 9, drawn before, is no part of it.
  const frames = [frame(990), frame(1010, { at: 1012 }), frame(1030, { at: 1040 })];
  const acts = [
    {
      event: { timeStamp: 1000, type: "pointerdown" },
      loading: 1,
      measured: true,
      name: "a press on Spec",
      result: 2,
      rows: [7, 8],
    },
  ];
  const element = [paintOf(9, 1020), paintOf(7, 1052), paintOf(8, 1090), paintOf(8, 1056)];
  expect(actReading({ acts, element, frames, resource: [] }, 0)).toEqual({
    act: "a press on Spec",
    loading: 12,
    read: null,
    shown: 56,
  });
  // Where the frame that found the result is the first that showed the press, it is the loading
  // frame too, and the loading reading is the rows' paint.
  const atOnce = [{ ...acts[0], loading: 2 }];
  expect(actReading({ acts: atOnce, element, frames, resource: [] }, 0).loading).toBe(56);
  // A row of the result with no paint: no reading.
  const unpainted = element.filter((entry) => entry.row !== 8);
  expect(actReading({ acts, element: unpainted, frames, resource: [] }, 0).shown).toBeNull();
});

// The plan's case of a view press that needs a read, written by hand: no capture holds such a
// press yet. The first capture's press, on Spec, drew its result from what the page held before
// its read answered (the case of `view-press-read.json` below), and the capture row now presses a
// view whose read the load did not send, so a later capture can hold one.
test("a view press that needs a read is read in three parts", () => {
  const frames = [
    frame(990),
    frame(1006),
    frame(1040, { at: 1050 }),
    frame(1200),
    frame(1400),
    frame(1500),
  ];
  const acts = [
    {
      event: { timeStamp: 1000, type: "pointerdown" },
      loading: 2,
      measured: true,
      name: "a press on Graph",
      result: 5,
      rows: [3, 4],
    },
  ];
  const element = [paintOf(3, 1508), paintOf(4, 1510)];
  // Sent with the load, before the press: it is no read of the press.
  const before = read("/api/v1/issues/LAY-1", 900, 1200);
  const graph = read("/api/v1/issues/LAY-1/tree", 1010, 1400);
  // The result's frame found the result in its callback at 1501, and its rows were painted by
  // 1510; the view's read answered at 1400, before that callback, so the result waited for it.
  expect(actReading({ acts, element, frames, resource: [before, graph] }, 0)).toEqual({
    act: "a press on Graph",
    loading: 50,
    read: { drawn: 110, sent: 10, url: "/api/v1/issues/LAY-1/tree" },
    shown: 510,
  });

  // The read answered at 1505: after the callback at 1501 that found the result in the
  // document, though before its rows were painted. It cannot have drawn what the document held,
  // so the result needed no read.
  const afterCallback = read("/api/v1/issues/LAY-1/tree", 1010, 1505);
  expect(actReading({ acts, element, frames, resource: [before, afterCallback] }, 0)).toEqual({
    act: "a press on Graph",
    loading: 50,
    read: null,
    shown: 510,
  });
  // The read answered after the rows were painted: no read is part of the result either.
  const late = read("/api/v1/issues/LAY-1/tree", 1010, 1600);
  expect(actReading({ acts, element, frames, resource: [before, late] }, 0).read).toBeNull();
  // Only a read sent before the press answered: none is the press's.
  expect(actReading({ acts, element, frames, resource: [before] }, 0).read).toBeNull();
});

test("an act's bounds read the result of a load that needed no read to its result's frame, and its two read bounds n/a there", () => {
  const needed = { drawn: 110, sent: 10, url: "/api/v1/issues/LAY-1/tree?view=spec" };
  const readings = [
    { act: "a press on Spec", loading: 50, read: needed, shown: 510 },
    { act: "a press on Spec", loading: 40, read: { ...needed, drawn: 260 }, shown: 620 },
    { act: "a press on Spec", loading: 60, read: null, shown: 90 },
    { act: "a press on Spec", loading: 70, read: null, shown: 120 },
    { act: "a press on Spec", loading: null, read: null, shown: null },
  ];
  const bounds = actBounds("during-load.a-press-on-spec", 2, 200, readings);
  expect(bounds.map(readingLine)).toEqual([
    "during-load.a-press-on-spec.result-ms rate=2 readings=50,40,90,120,none limit=200 fourth=120 pass",
    "during-load.a-press-on-spec.read-sent-ms rate=2 readings=10,10,n/a,n/a,n/a limit=200 fourth=10 pass",
    // A load that needed no read meets the read bounds, so of the two that needed one, one may
    // read over the limit, as one load in five may for any bound.
    "during-load.a-press-on-spec.read-drawn-ms rate=2 readings=110,260,n/a,n/a,n/a limit=200 fourth=110 pass",
  ]);
  const slower = readings.map((reading) =>
    reading.read === null ? reading : { ...reading, read: { ...reading.read, drawn: 310 } }
  );
  expect(actBounds("during-load.a-press-on-spec", 2, 200, slower).map(readingLine)[2]).toBe(
    "during-load.a-press-on-spec.read-drawn-ms rate=2 readings=310,310,n/a,n/a,n/a limit=200 fourth=310 fail"
  );

  // An act no load of which needed a read: its two read bounds read n/a five times, and pass.
  const held = actBounds("after-load.j", 4, 200, readings.slice(2).concat(readings.slice(2, 4)));
  expect(held.slice(1).map(readingLine)).toEqual([
    "after-load.j.read-sent-ms rate=4 readings=n/a,n/a,n/a,n/a,n/a limit=200 fourth=n/a pass",
    "after-load.j.read-drawn-ms rate=4 readings=n/a,n/a,n/a,n/a,n/a limit=200 fourth=n/a pass",
  ]);
  expect(held.every(boundHolds)).toBe(true);
});

test("a load a bound does not apply to reads n/a, which meets the bound, where a load that gave no reading is over it", () => {
  expect(fourthSmallest([NOT_APPLICABLE, 300, NOT_APPLICABLE, 100, 250])).toBe(250);
  expect(
    fourthSmallest([NOT_APPLICABLE, NOT_APPLICABLE, NOT_APPLICABLE, NOT_APPLICABLE, 900])
  ).toBe(NOT_APPLICABLE);
  expect(fourthSmallest([NOT_APPLICABLE, null, null, 1, NOT_APPLICABLE])).toBeNull();
  const bound = { bound: "after-load.k.read-drawn-ms", limit: 200, rate: 2 };
  expect(boundHolds({ ...bound, readings: [NOT_APPLICABLE, 300, NOT_APPLICABLE, 100, 150] })).toBe(
    true
  );
  expect(boundHolds({ ...bound, readings: [NOT_APPLICABLE, 300, NOT_APPLICABLE, 100, 250] })).toBe(
    false
  );
});

test("the longest task counts only tasks after the first drawing, and the longest event and paint are the load's largest", () => {
  const tasks = [
    { duration: 400, startTime: 200 },
    { duration: 120, startTime: 900 },
    { duration: 90, startTime: 1500 },
  ];
  expect(longestTaskAfter(tasks, 800)).toBe(120);
  expect(longestTaskAfter(tasks, 2000)).toBe(0);
  expect(
    longestEvent([
      {
        duration: 24,
        interactionId: 1,
        name: "pointerdown",
        processingEnd: 20,
        processingStart: 12,
        startTime: 10,
      },
      {
        duration: 96,
        interactionId: 2,
        name: "keydown",
        processingEnd: 110,
        processingStart: 34,
        startTime: 30,
      },
    ])
  ).toBe(96);
  expect(longestEvent([])).toBe(0);
  const paint = { element: "p", loadTime: 0, url: "" };
  const lcp = [
    { ...paint, renderTime: 700, size: 1000, startTime: 700 },
    { ...paint, renderTime: 1600, size: 9000, startTime: 1600 },
    { ...paint, renderTime: 4000, size: 9500, startTime: 4000 },
  ];
  expect(largestContentfulPaint(lcp, 3000)).toBe(1600);
  expect(largestContentfulPaint([], 3000)).toBeNull();
  expect(
    layoutShift([
      { delta: 0, shifts: [], value: 0 },
      {
        delta: 0.04,
        shifts: [{ hadRecentInput: false, sources: [], startTime: 1200, value: 0.04 }],
        value: 0.04,
      },
    ])
  ).toBe(0.04);
  expect(layoutShift([])).toBeNull();
});

// ---------------------------------------------------------------------------------------------
// The init script's readers, against stand-ins of the browser's observers.
// ---------------------------------------------------------------------------------------------

/** A stand-in of `PerformanceObserver` that hands its entries to its callback only when told
 *  (`deliver`), as the browser hands them in a task of their own some time after it queued them,
 *  and answers those not yet handed over from `takeRecords`. */
class QueuedObserver {
  static readonly supportedEntryTypes = [
    "element",
    "event",
    "largest-contentful-paint",
    "longtask",
    "resource",
  ];
  /** The observer of each entry type the init script observes, newest last. */
  static readonly observing = new Map<string, QueuedObserver>();
  private queued: PerformanceEntry[] = [];

  constructor(private readonly callback: (list: { getEntries(): PerformanceEntry[] }) => void) {}

  observe(options: { readonly type: string }): void {
    QueuedObserver.observing.set(options.type, this);
  }

  /** Queues `entry`, which the callback has not been handed yet. */
  queue(entry: object): void {
    this.queued.push(entry as PerformanceEntry);
  }

  /** Hands every queued entry to the callback. */
  deliver(): void {
    const entries = this.takeRecords();
    this.callback({ getEntries: () => entries });
  }

  takeRecords(): PerformanceEntry[] {
    const entries = this.queued;
    this.queued = [];
    return entries;
  }
}

/** The init script's config, as `installInstruments` gives it from the load rows' selectors. */
const PAGE_CONFIG: PageConfig = {
  answerGroup: ANSWER_GROUP,
  boxes: "none",
  groups: BOX_GROUPS,
  header: HEADER_SELECTORS,
  named: null,
  namedGroup: NAMED_GROUP,
  rows: LOAD_ROW_SELECTOR,
  rowsGroup: ROWS_GROUP,
  typeface: TYPEFACE,
  viewRow: BOX_GROUPS["view row's controls"].join(", "),
  viewRows: VIEW_ROW_SELECTOR,
};

/** Runs the init script (`instrumentPage`) with `config` (`PAGE_CONFIG` unless given) against
 *  stand-ins of the page's globals: `QueuedObserver` and the `window` and `document` given, and a
 *  frame loop that never runs unless given too. Hands `body` what the script put on the window,
 *  and puts the globals back after. */
async function withStandIns(
  page: {
    readonly document: object;
    readonly requestAnimationFrame?: unknown;
    readonly window: Record<string, unknown>;
  },
  body: (instruments: NonNullable<Window["__loadInstruments"]>) => Promise<void> | void,
  config: PageConfig = PAGE_CONFIG
): Promise<void> {
  page.window.top = page.window;
  const standIns: Record<string, unknown> = {
    PerformanceObserver: QueuedObserver,
    requestAnimationFrame: () => 0,
    ...page,
  };
  const saved = Object.keys(standIns).map(
    (name) => [name, Object.getOwnPropertyDescriptor(globalThis, name)] as const
  );
  try {
    Object.assign(globalThis, standIns);
    QueuedObserver.observing.clear();
    instrumentPage(config);
    const instruments = (page.window as unknown as Window).__loadInstruments;
    if (instruments === undefined) throw new Error("the init script put nothing on the window");
    await body(instruments);
  } finally {
    for (const [name, descriptor] of saved) {
      if (descriptor === undefined) Reflect.deleteProperty(globalThis, name);
      else Object.defineProperty(globalThis, name, descriptor);
    }
  }
}

test("the init script's readers take the entries an observer has queued and not yet handed over, so a load's end counts a long task whose callback has not run", async () => {
  const quiet = {
    document: {
      fonts: { addEventListener: () => {} },
      querySelector: () => null,
      querySelectorAll: () => [],
    },
    window: { addEventListener: () => {}, innerHeight: 900 },
  };
  await withStandIns(quiet, (instruments) => {
    const tasks = QueuedObserver.observing.get("longtask");
    const resource = QueuedObserver.observing.get("resource");
    if (tasks === undefined || resource === undefined) {
      throw new Error("the init script observes no long tasks or no resources");
    }
    // The long tasks of `conversation-390.json`'s last second: the first handed over, the second
    // ended and queued, its callback not yet run, when the probe of that capture answered.
    tasks.queue({ duration: 302, entryType: "longtask", name: "self", startTime: 5194.1 });
    tasks.deliver();
    tasks.queue({ duration: 184, entryType: "longtask", name: "self", startTime: 6422.1 });
    const probed = instruments.probe();
    expect(probed.tasks).toEqual([
      { duration: 302, name: "self", startTime: 5194.1 },
      { duration: 184, name: "self", startTime: 6422.1 },
    ]);
    // So the load had not ended a second after the first: it ends a second after the second.
    expect(loadEnd(probed.tasks, [], 6496.1)).toBeNull();
    expect(loadEnd(probed.tasks, [], 8000) ?? Number.NaN).toBeCloseTo(7606.1, 6);
    // A queued entry taken is handed over once: the callback that runs later finds nothing more.
    tasks.deliver();
    expect(instruments.probe().tasks).toHaveLength(2);

    // The record flushes every observer, so a read that answered just before it was taken is in it.
    resource.queue({
      duration: 10,
      initiatorType: "fetch",
      name: "http://127.0.0.1:8080/api/v1/issues/LAY-1/tree",
      requestStart: 5501,
      responseEnd: 5510,
      responseStart: 5509,
      startTime: 5500,
    });
    expect(instruments.record().resource.map((entry) => entry.name)).toEqual([
      "http://127.0.0.1:8080/api/v1/issues/LAY-1/tree",
    ]);
  });
});

/** A box as `getBoundingClientRect` answers it, of a stand-in page. */
interface StandInBox {
  readonly bottom: number;
  readonly height: number;
  readonly left: number;
  readonly right: number;
  readonly top: number;
  readonly width: number;
  readonly x: number;
  readonly y: number;
}

/** The box at `x`, `y` of `width` by `height`. */
function boxAt(x: number, y: number, width: number, height: number): StandInBox {
  return { bottom: y + height, height, left: x, right: x + width, top: y, width, x, y };
}

/** An element of a stand-in page, with as much of an element as the init script reads of one. */
interface StandInElement {
  readonly attributes: Record<string, string>;
  readonly name: string;
  closest(selector: string): StandInElement | null;
  contains(other: unknown): boolean;
  getAttribute(name: string): string | null;
  getBoundingClientRect(): StandInBox;
  getClientRects(): StandInBox[];
  hasAttribute(name: string): boolean;
  readonly isConnected: true;
  readonly isContentEditable: boolean;
  querySelector(selector: string): StandInElement | null;
  querySelectorAll(): StandInElement[];
  scrollIntoView(): void;
  readonly tagName: string;
  readonly textContent: string;
}

/** An element named `name`, drawn at `box`: its kind (`tag`, a `DIV` unless given), its
 *  attributes, its words, whether it is an editable, the elements inside it (which every selector
 *  of `querySelectorAll` finds, and which it contains), the one `querySelector` finds in it for a
 *  selector (`find`, none unless given), the one `closest` finds around it for a selector
 *  (`around`, which may answer the same whatever the selector), and what scrolling it into view
 *  does to the page. */
function standInElement(
  name: string,
  box: () => StandInBox,
  {
    attributes = {},
    editable = false,
    find = () => null,
    inside = () => [],
    around = () => null,
    onScroll = () => {},
    tag = "DIV",
    words = "",
  }: {
    readonly attributes?: Record<string, string>;
    readonly editable?: boolean;
    readonly find?: (selector: string) => StandInElement | null;
    readonly inside?: () => StandInElement[];
    readonly around?: (selector: string) => StandInElement | null;
    readonly onScroll?: () => void;
    readonly tag?: string;
    readonly words?: string;
  } = {}
): StandInElement {
  const drawn: StandInElement = {
    attributes,
    closest: around,
    contains: (other) => other === drawn || inside().some((held) => held === other),
    getAttribute: (attribute) => attributes[attribute] ?? null,
    getBoundingClientRect: box,
    getClientRects: () => {
      const drawnBox = box();
      return drawnBox.width === 0 && drawnBox.height === 0 ? [] : [drawnBox];
    },
    hasAttribute: (attribute) => attribute in attributes,
    isConnected: true,
    isContentEditable: editable,
    name,
    querySelector: find,
    querySelectorAll: inside,
    scrollIntoView: onScroll,
    tagName: tag,
    textContent: words,
  };
  return drawn;
}

/** A selection of a stand-in page, with as much of one as the init script reads. */
interface StandInSelection {
  readonly anchorNode: StandInElement | null;
  readonly isCollapsed: boolean;
  readonly rangeCount: number;
}

/**
 * A stand-in of a browser that draws `drawn` (topmost first) in a viewport `height` px tall,
 * answers each selector of `selected` with its elements, and does `press` with what a press at
 * its point reaches, the page hearing its pointerdown whatever it reached, and `key` with each
 * key pressed, the page hearing its keydown first. The element holding the focus is `active`'s
 * and the selection `selection`'s, none unless given. Its font set holds `faces`, none unless
 * given, and `loadingDone` dispatches its `loadingdone`. The page's frames run each time the
 * stand-in of Playwright waits on the page. Its mutation observer, which the init script starts
 * at an act's event (`watchRowsSince`), reports as put in the document each element a selector of
 * `selected` or `drawn` finds that none found when it last reported, and as taken out each one
 * none finds now. Answers the globals the init script runs against (`withStandIns`), the
 * stand-in of Playwright's page and the name of what each press reached.
 */
function standInBrowser(world: {
  readonly active?: () => StandInElement | null;
  readonly drawn: () => readonly StandInElement[];
  readonly faces?: () => readonly { readonly family: string; readonly status: string }[];
  readonly height: number;
  readonly key?: (key: string) => void;
  readonly press: (hit: StandInElement | null) => void;
  readonly selected: Record<string, () => readonly StandInElement[]>;
  readonly selection?: () => StandInSelection | null;
}) {
  const elementFromPoint = (x: number, y: number) =>
    y < 0 || y >= world.height
      ? null
      : (world.drawn().find((drawn) => {
          const box = drawn.getBoundingClientRect();
          return x >= box.left && x < box.right && y >= box.top && y < box.bottom;
        }) ?? null);
  const callbacks: ((time: number) => void)[] = [];
  const frame = () => {
    for (const callback of callbacks.splice(0)) callback(performance.now());
  };
  const listeners = new Map<string, ((event: unknown) => void)[]>();
  const fontListeners: (() => void)[] = [];
  const pressed: string[] = [];
  const playwright = {
    evaluate: async (read: () => unknown) => read(),
    keyboard: {
      press: async (key: string) => {
        const target = world.active?.() ?? null;
        for (const listener of listeners.get("keydown") ?? []) {
          listener({ isTrusted: true, target, timeStamp: performance.now(), type: "keydown" });
        }
        world.key?.(key);
      },
    },
    mouse: {
      click: async (x: number, y: number) => {
        const hit = elementFromPoint(x, y);
        pressed.push(hit?.name ?? "nothing");
        for (const listener of listeners.get("pointerdown") ?? []) {
          listener({
            isTrusted: true,
            target: hit,
            timeStamp: performance.now(),
            type: "pointerdown",
          });
        }
        world.press(hit);
      },
    },
    waitForFunction: async (answers: (argument: unknown) => unknown, argument: unknown) => {
      for (let frames = 0; frames < 10; frames += 1) {
        frame();
        const answer = answers(argument);
        if (answer) return { jsonValue: async () => answer };
      }
      throw new errors.TimeoutError("no frame of the stand-in page answered");
    },
  };
  const inDocument = () =>
    new Set([...world.drawn(), ...Object.values(world.selected).flatMap((select) => select())]);
  // The elements put in come in one record, under one stand-in node that holds them: what each
  // selector finds among them is what its `querySelectorAll` answers. Records are handed over
  // only when taken (`takeRecords`): the stand-in runs no microtask that would hand them over.
  class StandInMutationObserver {
    private held = new Set<StandInElement>();
    observe(): void {
      this.held = inDocument();
    }
    disconnect(): void {}
    takeRecords() {
      const now = inDocument();
      const put = [...now].filter((drawn) => !this.held.has(drawn));
      const removedNodes = [...this.held].filter((drawn) => !now.has(drawn));
      this.held = now;
      if (put.length === 0 && removedNodes.length === 0) return [];
      const holder = {
        matches: () => false,
        nodeType: 1,
        parentNode: null,
        querySelectorAll: (selector: string) =>
          (world.selected[selector]?.() ?? []).filter((found) => put.includes(found)),
      };
      return [{ addedNodes: [holder], removedNodes, target: { parentNode: null } }];
    }
  }
  const globals = {
    document: {
      get activeElement() {
        return world.active?.() ?? null;
      },
      elementFromPoint,
      getSelection: () => world.selection?.() ?? null,
      fonts: {
        addEventListener: (type: string, listener: () => void) => {
          if (type === "loadingdone") fontListeners.push(listener);
        },
        forEach: (each: (face: { readonly family: string; readonly status: string }) => void) => {
          for (const face of world.faces?.() ?? []) each(face);
        },
      },
      querySelector: (selector: string) => world.selected[selector]?.()[0] ?? null,
      querySelectorAll: (selector: string) => world.selected[selector]?.() ?? [],
    },
    MutationObserver: StandInMutationObserver,
    requestAnimationFrame: (callback: (time: number) => void) => callbacks.push(callback),
    window: {
      addEventListener: (type: string, listener: (event: unknown) => void) => {
        listeners.set(type, [...(listeners.get(type) ?? []), listener]);
      },
      innerHeight: world.height,
      // The width of the projects the acts of 1440 px run in, which a press outside a row's
      // words reads its row across (`wordsPoint`).
      innerWidth: 1440,
    },
  };
  const loadingDone = () => {
    for (const listener of fontListeners) listener();
  };
  return { elementFromPoint, globals, loadingDone, page: playwright as unknown as Page, pressed };
}

// Row 5 of builds Job `e2e-rows-7pffd`, at 1440 px, made a fold, an unfold, `j` and `k`, and then
// read no result of Keys or of any view press. Its first outline row stood at 714 px and the
// check under it ran to 985 px, below the 900 px viewport, so `j` scrolled the page about 93 px to
// bring that check on screen. From 761 px up the band of the issue's key and title stays at the
// top and the view row scrolls with the page, so the view row was then under the band, and a
// press at Keys' centre as the page stood landed on the band. The stand-in page is that page: the
// band of 63 px, and the view row at 97 px on a page at its top, scrolled 93 px.
test("an act after the load presses its control where a reader can, scrolling it back from under the band an earlier act scrolled it to", async () => {
  const keys = LOAD_ACTS[1440].find((act) => act.kind === "keys");
  const step = keys?.steps[0];
  if (
    keys === undefined ||
    step?.input.kind !== "press" ||
    step.input.target.kind !== "control" ||
    step.result.kind !== "present"
  ) {
    throw new Error("the acts at 1440 px hold no press on Keys that opens a list");
  }
  let scrolled = 93;
  let scrolls = 0;
  let open = false;
  const band = standInElement("the band", () => boxAt(56, 0, 1384, 63), { words: "LAY›LAY-1" });
  const viewRow = standInElement("the view row", () => boxAt(56, 97 - scrolled, 1384, 34));
  // Scrolled into view, Keys would come to the middle of the viewport, as far as the page's top
  // lets it: back to the page's top.
  const keysButton = standInElement("Keys", () => boxAt(1340, 98 - scrolled, 56, 32), {
    onScroll: () => {
      scrolls += 1;
      scrolled = Math.max(0, 98 + 16 - 450);
    },
    words: "Keys",
  });
  const list = standInElement("the list of keys", () => boxAt(420, 200, 600, 400));
  const browser = standInBrowser({
    drawn: () => [...(open ? [list] : []), band, keysButton, viewRow],
    height: 900,
    press: (hit) => {
      if (hit === keysButton) open = true;
    },
    selected: {
      "[data-filter-row]": () => [viewRow],
      "[data-identity-block]": () => [band],
      [step.input.target.selector]: () => [keysButton],
      [step.result.selector]: () => (open ? [list] : []),
    },
  });
  await withStandIns(browser.globals, async (instruments) => {
    // As the page stands, a press at Keys' centre lands on the band.
    expect(browser.elementFromPoint(1340 + 28, 98 - scrolled + 16)?.name).toBe("the band");
    const made = await makeSteps(browser.page, 0, keys.steps, "now");
    expect(scrolls, "Keys was not scrolled back into view once").toBe(1);
    expect(browser.pressed, "the press did not reach Keys").toEqual(["Keys"]);
    const reading = actReading(instruments.record(), made.last);
    expect(reading.act).toBe("a press on Keys");
    expect(reading.read).toBeNull();
    expect(reading.shown, "the press on Keys read no result").not.toBeNull();
  });
});

// Row 4 of builds Job `e2e-rows-7pffd`, at 390 px, could make no fold and no unfold: the first
// screen there is the children's section, and no row of the outline that holds children stood in
// the viewport at the first drawing of the rows. At 390 px the fold's row is the first in the
// document that holds children, scrolled into view first. The stand-in page is 664 px tall, its
// view row of 56 px at the top, and that row 1,200 px down.
test("at 390 px a fold acts on the first row in the document that holds children, scrolled into view before the fold's first moment, and at 1440 px on the first in the viewport", async () => {
  const fold = LOAD_ACTS[390].find((act) => act.kind === "fold");
  const step = fold?.steps[0];
  if (fold === undefined || step?.input.kind !== "press" || step.input.target.kind !== "fold") {
    throw new Error("the acts at 390 px hold no fold of a row");
  }
  expect(step.input.target.within).toBe("document");
  const wide = LOAD_ACTS[1440].find((act) => act.kind === "fold")?.steps[0]?.input;
  expect(wide?.kind === "press" && wide.target.kind === "fold" ? wide.target.within : null).toBe(
    "viewport"
  );
  let scrolled = 0;
  let scrolls = 0;
  const attributes: Record<string, string> = {
    "aria-expanded": "true",
    "data-node-id": "spec#b-r3",
    "data-node-type": "requirement",
    "data-row-key": "LAY-1>spec#b-r3",
  };
  const viewRow = standInElement("the view row", () => boxAt(0, 0, 390, 56));
  const children = standInElement("the children's section", () => boxAt(0, 56, 390, 1100));
  const bullet: StandInElement = standInElement(
    "the fold control",
    () => boxAt(14, 1204 - scrolled, 16, 16),
    {
      around: () => row,
      onScroll: () => {
        scrolls += 1;
        scrolled = 1204 + 8 - 332;
      },
    }
  );
  const row: StandInElement = standInElement("the row", () => boxAt(0, 1200 - scrolled, 390, 96), {
    attributes,
    inside: () => [bullet],
  });
  const browser = standInBrowser({
    drawn: () => [viewRow, bullet, row, children],
    height: 664,
    press: (hit) => {
      if (hit === bullet) attributes["aria-expanded"] = "false";
    },
    selected: {
      "[data-filter-row]": () => [viewRow],
      [step.input.target.row]: () => (attributes["aria-expanded"] === "true" ? [row] : []),
      [VIEW_ROW_SELECTOR]: () => [row],
    },
  });
  await withStandIns(browser.globals, async (instruments) => {
    const made = await makeSteps(browser.page, 0, fold.steps, fold.when);
    expect(scrolls, "the fold's row was not scrolled into view once").toBe(1);
    expect(browser.pressed, "the press did not reach the fold control").toEqual([
      "the fold control",
    ]);
    expect(attributes["aria-expanded"]).toBe("false");
    const reading = actReading(instruments.record(), made.last);
    expect(reading.act).toBe("a fold");
    expect(reading.shown, "the fold read no result").not.toBeNull();
  });
});

test("a fold after the load scrolls to the first foldable row if none is in the viewport", async () => {
  const fold = LOAD_ACTS[1440].find((act) => act.kind === "fold");
  const aim = fold?.steps[0]?.input;
  if (fold === undefined || aim?.kind !== "press" || aim.target.kind !== "fold") {
    throw new Error("the acts at 1440 px hold no fold of a row");
  }
  let top = 1_200;
  let scrolls = 0;
  const attributes = { "aria-expanded": "true", "data-node-id": "spec#b-r1" };
  const bullet = standInElement("Fold", () => boxAt(14, top, 16, 16), {
    around: () => row,
    onScroll: () => {
      scrolls += 1;
      top = 450;
    },
  });
  const row: StandInElement = standInElement("branch", () => boxAt(0, top, 900, 96), {
    attributes,
    inside: () => [bullet],
  });
  const browser = standInBrowser({
    drawn: () => [bullet, row],
    height: 900,
    press: (hit) => {
      if (hit === bullet) attributes["aria-expanded"] = "false";
    },
    selected: { [aim.target.row]: () => [row], [VIEW_ROW_SELECTOR]: () => [row] },
  });
  await withStandIns(browser.globals, async (instruments) => {
    const made = await makeSteps(browser.page, 0, fold.steps, "now");
    expect(scrolls).toBe(1);
    expect(browser.pressed).toEqual(["Fold"]);
    expect(actReading(instruments.record(), made.last).shown).not.toBeNull();
  });
});

test("a view's preliminary rows while its tree still reads busy are not the press result", async () => {
  const step = LOAD_ACTS[1440].find((act) => act.view === "spec")?.steps[0];
  if (
    step?.input.kind !== "press" ||
    step.input.target.kind !== "control" ||
    step.result.kind !== "view"
  ) {
    throw new Error("the acts at 1440 px hold no press on Spec");
  }
  let pressed = false;
  let busy = true;
  const label = standInElement("Spec", () => boxAt(0, 0, 0, 0), { words: "Spec" });
  const spec = standInElement("Spec", () => boxAt(120, 100, 60, 32), {
    find: () => label,
    tag: "BUTTON",
  });
  const tree = standInElement("Spec tree", () => boxAt(100, 200, 900, 100));
  const statement = standInElement("A statement", () => boxAt(100, 200, 900, 96), {
    around: (selector) => (busy && selector === '[aria-busy="true"]' ? tree : null),
  });
  const browser = standInBrowser({
    drawn: () => [spec, ...(pressed ? [statement] : [])],
    height: 900,
    press: (hit) => {
      if (hit === spec) pressed = true;
    },
    selected: {
      [step.input.target.selector]: () => [spec],
      [step.result.current.selector]: () => (pressed ? [spec] : []),
      [step.result.busy]: () => (pressed && busy ? [tree] : []),
      [VIEW_ROW_SELECTOR]: () => (pressed ? [statement] : []),
    },
  });
  await withStandIns(browser.globals, async (instruments) => {
    await armStep(browser.page, 0, step, "now");
    await makeInput(browser.page, step);
    await browser.page.waitForFunction(() => true);
    expect(instruments.record().acts[0]?.loading).not.toBeNull();
    expect(instruments.record().acts[0]?.result).toBeNull();
    busy = false;
    await browser.page.waitForFunction(() => true);
    expect(instruments.record().acts[0]?.result).not.toBeNull();
  });
});

test("Row 2 names the last row Conversation draws by its own address, a child issue's at ?node= of its key, and else the last row before it that an address names", () => {
  const rows = [
    { id: "LAY-10", type: "child_issue" },
    { id: "spec#b-r3", type: "requirement" },
    { id: "spec#b-q2", type: "ask" },
    { id: "c-1", type: "comment" },
    { id: "LAY-6", type: "child_issue" },
  ];
  expect(rows.map((row) => rowAddress("LAY-1", row))).toEqual([
    "/issues/LAY-1?node=LAY-10",
    "/issues/LAY-1#b-r3",
    // An ask indexed from a block is drawn by that block, which its fragment names.
    "/issues/LAY-1#b-q2",
    "/issues/LAY-1/comments/c-1",
    "/issues/LAY-1?node=LAY-6",
  ]);
  expect(namedRow("LAY-1", rows)).toEqual({
    address: "/issues/LAY-1?node=LAY-6",
    last: true,
    row: { id: "LAY-6", type: "child_issue" },
  });
  // A row drawn by an id the tree read need not give its node - a block of another issue, drawn
  // by its block id - is one no address is sure to name: the row named is the last before it.
  const foreign = { id: "c29", type: "check" };
  expect(rowAddress("LAY-1", foreign)).toBeUndefined();
  expect(namedRow("LAY-1", [...rows, foreign])).toEqual({
    address: "/issues/LAY-1?node=LAY-6",
    last: false,
    row: { id: "LAY-6", type: "child_issue" },
  });
  expect(() => namedRow("LAY-1", [foreign])).toThrow(/no address names any of the 1 rows/);
});

test("Row 2's third load names the first answered question of the seed's spec by its block, whatever document the asks read names, by its own address, with its row and its answer", () => {
  const ask = (
    id: string,
    block: string | null,
    state: string,
    artifact: string | null = null
  ) => ({
    artifact_id: artifact,
    block_id: block,
    id,
    state,
  });
  const asks = [
    // An answered ask of no block, an answered ask of a block that is none of the spec's
    // questions, questions resolved or open, and a block past the seed's 11 are none of them.
    ask("ask-post", null, "answered"),
    ask("ask-statement", "r3", "answered", "artifact-spec"),
    ask("ask-q1", "q1", "resolved"),
    ask("ask-q2", "q2", "open"),
    ask("ask-q12", "q12", "answered"),
    // The seed's question, which the asks read names by no document.
    ask("ask-q4", "q4", "answered"),
    ask("ask-q5", "q5", "answered", "artifact-spec"),
  ];
  const row = '[data-issue-body] [data-node-row][data-node-type="ask"][data-node-id$="#b-q4"]';
  expect(answeredQuestion("LAY-1", asks)).toEqual({
    address: "/issues/LAY-1/asks/ask-q4",
    answer: `${row} [data-node-answer]`,
    named: "question ask-q4 (block q4)",
    question: row,
  });
  // A seed with no answered question in its spec gives none, and the row fails saying so.
  expect(answeredQuestion("LAY-1", asks.slice(0, 5))).toBeNull();
});

test("a load that names an answered question records its row and its answer, and a change of the place or the size of either is a move", async () => {
  let choices = false;
  let folded = false;
  // The question's row, and its answer drawn inside it: the answer's chosen options drawn a
  // moment late lengthen both, and the fold N's base made a second on (control 11 of
  // `c-load-1440`) draws the question one line high and its answer not at all, as a removed
  // element's box reads.
  const question = standInElement(
    "the question",
    () => boxAt(0, 300, 1000, folded ? 24 : choices ? 200 : 180),
    { attributes: { "data-node-id": "spec#b-q3", "data-node-type": "ask" } }
  );
  const answer = standInElement(
    "its answer",
    () => (folded ? boxAt(0, 0, 0, 0) : boxAt(0, 380, 1000, choices ? 110 : 90)),
    { around: () => question }
  );
  const browser = standInBrowser({
    drawn: () => [answer, question],
    height: 900,
    press: () => {},
    selected: {
      "[data-ask]": () => [question],
      "[data-ask] [data-node-answer]": () => (folded ? [] : [answer]),
    },
  });
  const config: PageConfig = {
    ...PAGE_CONFIG,
    answer: { selector: "[data-ask] [data-node-answer]", text: null },
    boxes: "named",
    named: { selector: "[data-ask]", text: null },
  };
  const frames = (count: number) =>
    browser.page.waitForFunction(
      (at) => (window.__loadInstruments?.record().frames.length ?? 0) >= at,
      count
    );
  await withStandIns(
    browser.globals,
    async (instruments) => {
      await frames(3);
      choices = true;
      await frames(6);
      folded = true;
      await frames(9);
      const record = instruments.record();
      // The answer is part of the question's row, and named by it.
      expect(record.boxes.map((entry) => [entry.group, entry.label])).toEqual([
        [NAMED_GROUP, "ask spec#b-q3"],
        [ANSWER_GROUP, "ask spec#b-q3"],
        [NAMED_GROUP, "ask spec#b-q3"],
        [ANSWER_GROUP, "ask spec#b-q3"],
        [NAMED_GROUP, "ask spec#b-q3"],
      ]);
      expect(namedRowAt(record, 0, ANSWER_GROUP)).toEqual({
        height: 90,
        width: 1000,
        x: 0,
        y: 380,
      });
      expect(
        boxesMoved(record, Number.POSITIVE_INFINITY).map((move) => [
          move.group,
          move.before,
          move.after,
        ])
      ).toEqual([
        [
          NAMED_GROUP,
          { height: 180, width: 1000, x: 0, y: 300 },
          { height: 200, width: 1000, x: 0, y: 300 },
        ],
        [
          ANSWER_GROUP,
          { height: 90, width: 1000, x: 0, y: 380 },
          { height: 110, width: 1000, x: 0, y: 380 },
        ],
        // The fold: Row 2's third load fails on the question's box.
        [
          NAMED_GROUP,
          { height: 200, width: 1000, x: 0, y: 300 },
          { height: 24, width: 1000, x: 0, y: 300 },
        ],
      ]);
    },
    config
  );
});

/** Loads a stand-in page whose view row control "Spec" widens as the page lays its text out in
 *  the typeface and whose row moves 30 px down a while after: the face of the typeface counts
 *  loaded from frame `loaded` on, the control is drawn wide from frame `relayout` on, a
 *  `loadingdone` is dispatched after frame `done`'s callback, and the row moves at frame 8.
 *  Answers each frame's face count and the frame of each move. */
async function swapLoad(marks: {
  readonly done: number;
  readonly loaded: number;
  readonly relayout: number;
}): Promise<{ readonly moved: number[]; readonly typeface: number[] }> {
  let frame = 0;
  const spec = standInElement("Spec", () => boxAt(208, 97, frame >= marks.relayout ? 47 : 46, 33), {
    words: "Spec",
  });
  const row = standInElement("a row", () => boxAt(378, frame >= 8 ? 840 : 810, 1000, 150), {
    attributes: { "data-node-id": "spec#b-c29", "data-node-type": "check" },
  });
  const browser = standInBrowser({
    drawn: () => [spec, row],
    // Chromium names a family as its rule wrote it, quoted or not; another family's face counts
    // for nothing.
    faces: () => [
      { family: "Other", status: "loaded" },
      { family: `"${TYPEFACE}"`, status: frame >= marks.loaded ? "loaded" : "loading" },
    ],
    height: 900,
    press: () => {},
    selected: { "[data-control]": () => [spec], "[data-row]": () => [row] },
  });
  let result: { readonly moved: number[]; readonly typeface: number[] } | null = null;
  await withStandIns(
    browser.globals,
    async (instruments) => {
      // Frame `frame` is the next the page runs: each wait runs one frame.
      for (; frame < 11; frame += 1) {
        await browser.page.waitForFunction(
          (at) => (window.__loadInstruments?.record().frames.length ?? 0) > at,
          frame
        );
        if (frame === marks.done) browser.loadingDone();
      }
      const record = instruments.record();
      result = {
        moved: boxesMoved(record, Number.POSITIVE_INFINITY).map((move) => move.frame),
        typeface: record.frames.map((each) => each.typeface),
      };
    },
    {
      ...PAGE_CONFIG,
      boxes: "all",
      groups: { "view row's controls": ["[data-control]"] },
      rows: "[data-row]",
    }
  );
  if (result === null) throw new Error("the stand-in load read no record");
  return result;
}

// CI run 45850876213 at da175e7a, `chromium-load`: in Row 1 of each view every text control of
// the view row and the header widened by a few px in one frame with no read answered since the
// frame before (`Conversation` from 104x33 to 108x33 at 1100 ms), and every control after it slid
// right: the page laying its text out in the typeface, which the box reader took for moves since
// no `loadingdone` came next to that frame.
test("the frame whose callback first counts the typeface's face loaded, and the frame after it, are its swap though loadingdone comes two frames later, and a relayout in the frame after a loadingdone is the swap too; any other change is a move", async () => {
  // The face turns loaded before frame 3's callback and frame 3 lays the text out in it; the
  // event comes after frame 5's.
  expect(await swapLoad({ done: 5, loaded: 3, relayout: 3 })).toEqual({
    moved: [8],
    typeface: [0, 0, 0, 1, 1, 1, 1, 1, 1, 1, 1],
  });
  // The face is counted loaded at frame 3 and the text is laid out in it at the next layout, in
  // frame 4, with no event near.
  expect((await swapLoad({ done: 9, loaded: 3, relayout: 4 })).moved).toEqual([8]);
  // The face is counted loaded from frame 1 on, the event comes after frame 3's callback, and the
  // text is laid out in the face one frame after the event, in frame 4.
  expect((await swapLoad({ done: 3, loaded: 1, relayout: 4 })).moved).toEqual([8]);
  // With the face counted loaded from frame 1 on and no event near frame 4, a widening there is a
  // move like any other.
  expect((await swapLoad({ done: 9, loaded: 1, relayout: 4 })).moved).toEqual([4, 8]);
});

// A typeface swap can move the right-hand view controls between arming and dispatch. Using
// Plan's first-drawn centre here would click Verification's count label.
test("a control that widens and slides right after arming is pressed at its current centre and shows its result", async () => {
  const plan = LOAD_ACTS[1440].find((act) => act.name === "a press on Plan");
  const step = plan?.steps[0];
  if (
    step?.input.kind !== "press" ||
    step.input.target.kind !== "control" ||
    step.result.kind !== "view"
  ) {
    throw new Error("the acts at 1440 px hold no press on Plan's own control");
  }
  let swapped = false;
  let planOpen = false;
  const name = standInElement("Plan's name", () => boxAt(571, 104, 26, 20), { words: "Plan" });
  const button: StandInElement = standInElement(
    "Plan's control",
    () => (swapped ? boxAt(600, 97, 43, 33) : boxAt(559, 97, 41, 33)),
    {
      around: (selector) => (selector.startsWith("button") ? button : null),
      find: (selector) => (selector === "[data-preset-name]" ? name : null),
      tag: "BUTTON",
      words: "Plan",
    }
  );
  const label: StandInElement = standInElement(
    "Verification's count label",
    () => (swapped ? boxAt(436, 97, 162, 33) : boxAt(413, 97, 144, 33)),
    {
      around: (selector) => (selector.startsWith("button") ? label : null),
      tag: "LABEL",
      words: "49",
    }
  );
  const planRow = standInElement("Plan's row", () => boxAt(100, 200, 300, 30));
  const browser = standInBrowser({
    drawn: () => [button, label],
    height: 900,
    press: (hit) => {
      if (hit === button) planOpen = true;
    },
    selected: {
      [PAGE_CONFIG.viewRow]: () => [button],
      [step.input.target.selector]: () => [button],
      [step.result.current.selector]: () => (planOpen ? [button] : []),
      [VIEW_ROW_SELECTOR]: () => (planOpen ? [planRow] : []),
    },
  });
  await withStandIns(browser.globals, async (instruments) => {
    await armStep(browser.page, 0, step, "view row");
    expect(browser.pressed).toEqual([]);
    // The swap lays the row out again before the page takes the press.
    swapped = true;
    expect(browser.elementFromPoint(579.5, 113.5)).toBe(label);
    await makeInput(browser.page, step);
    await browser.page.waitForFunction(
      (at) => (window.__loadInstruments?.record().frames.length ?? 0) >= at,
      instruments.record().frames.length + 5
    );
    // The rows the press drew are read to their Element Timing paint: Plan's row's first line,
    // which the observer hands over after the frame that found the result.
    const words = standInElement("Plan's row's words", () => boxAt(100, 205, 120, 20), {
      around: (selector) => (selector === LOAD_ROW_SELECTOR ? planRow : null),
    });
    const paintedAt = performance.now();
    QueuedObserver.observing.get("element")?.queue({
      element: words,
      identifier: "issue-page-row",
      loadTime: 0,
      name: "text-paint",
      renderTime: paintedAt,
      startTime: paintedAt,
    });
    expect(browser.pressed).toEqual(["Plan's control"]);
    expect(instruments.shown(0)).toBe(true);
    const record = instruments.record();
    expect(record.acts[0]?.event?.target).toBe('button "Plan"');
    expect(record.acts[0]?.rows).toHaveLength(1);
    expect(actReading(record, 0).shown).toBe(paintedAt - (record.acts[0]?.event?.timeStamp ?? 0));
  });
});

/** A row of a stand-in outline drawn by block `block` of the spec, with the box its editor is
 *  drawn in and that editor's editable inside it, each of which `closest` finds the row from. */
function editedRow(
  name: string,
  block: string,
  box: () => StandInBox,
  inside: () => StandInElement[] = () => []
) {
  const around = (selector: string) =>
    selector === VIEW_ROW_SELECTOR ? row : selector === EDITOR_BOX_SELECTOR ? editorBox : null;
  const row: StandInElement = standInElement(name, box, {
    around: (selector) => (selector === VIEW_ROW_SELECTOR ? row : null),
    attributes: { "data-node-id": `spec#b-${block}`, "data-node-type": "requirement" },
    inside: () => [editorBox, editable, ...inside()],
  });
  const editorBox = standInElement(`${name}'s editor box`, box, { around });
  const editable = standInElement(`${name}'s editable`, box, { around, editable: true });
  return { editable, row };
}

test("Enter after a press on a row with text shows its result at the first frame whose caret is in the focused row's text: an editable inside the row's editor box holding the focus, with one point selected in it", async () => {
  const enter = LOAD_ACTS[1440].find((act) => act.kind === "edit");
  const [onRow, enterStep] = enter?.steps ?? [];
  if (onRow === undefined || enterStep === undefined || enter?.name !== "Enter") {
    throw new Error("the acts at 1440 px hold no Enter that first presses a row with text");
  }
  let active: StandInElement | null = null;
  let selection: StandInSelection | null = null;
  const { editable, row } = editedRow("the row", "r3", () => boxAt(378, 200, 1000, 120));
  const elsewhere = standInElement("an editor elsewhere", () => boxAt(0, 600, 300, 40), {
    editable: true,
  });
  const browser = standInBrowser({
    active: () => active,
    drawn: () => [row],
    height: 900,
    key: () => {},
    // A press on the row with text, outside its words, puts the focus on it.
    press: (hit) => {
      if (hit === row) active = row;
    },
    selected: { [DOCUMENT_ROW_SELECTOR]: () => [row], [VIEW_ROW_SELECTOR]: () => [row] },
    selection: () => selection,
  });
  await withStandIns(browser.globals, async (instruments) => {
    const frames = (count: number) =>
      browser.page.waitForFunction(
        (at) => (window.__loadInstruments?.record().frames.length ?? 0) >= at,
        count
      );
    await makeSteps(browser.page, 0, [onRow], "now");
    expect(instruments.shown(0)).toBe(true);
    await armStep(browser.page, 1, enterStep, "now");
    await makeInput(browser.page, enterStep);
    const at = instruments.record().frames.length;
    // The focus goes to an editor outside the row first, then to the row's editable with words
    // selected in it, and the caret is one point in it only from frame `at + 4` on.
    active = elsewhere;
    selection = { anchorNode: elsewhere, isCollapsed: true, rangeCount: 1 };
    await frames(at + 2);
    active = editable;
    selection = { anchorNode: editable, isCollapsed: false, rangeCount: 1 };
    await frames(at + 4);
    expect(instruments.shown(1)).toBe(false);
    selection = { anchorNode: editable, isCollapsed: true, rangeCount: 1 };
    await frames(at + 6);
    const record = instruments.record();
    expect(record.acts[1]?.result).toBe(at + 4);
    const reading = actReading(record, 1);
    expect(reading.act).toBe("Enter");
    expect(reading.read).toBeNull();
    expect(reading.shown).not.toBeNull();
  });
});

test.each([
  "Conversation",
  "Graph",
])("Enter on a later page in %s uses the view's paging control and focuses a row it drew", async (view) => {
  const name = `Enter in ${view} on a row of a later page`;
  const act = AFTER_LOAD_ENTERS.find((each) => each.name === name);
  if (act === undefined) throw new Error(`Row 5 makes no act named ${name}`);
  let paged = false;
  let active: StandInElement | null = null;
  let selection: StandInSelection | null = null;
  const pager = standInElement("the paging control", () => boxAt(400, 700, 120, 24));
  const first = editedRow("a row of the first page", "r3", () => boxAt(378, 300, 1000, 30));
  // The first line of the row the control drew opens with a link, which a press on the row's
  // words must not land on.
  const link: StandInElement = standInElement(
    "a link in its words",
    () => boxAt(378, 730, 40, 20),
    {
      around: (selector) =>
        selector === VIEW_ROW_SELECTOR ? drawn.row : selector.startsWith("a, ") ? link : null,
    }
  );
  const drawn = editedRow(
    "the row it drew",
    "r51",
    () => boxAt(378, 730, 1000, 30),
    () => [link]
  );
  const browser = standInBrowser({
    active: () => active,
    drawn: () => (paged ? [link, drawn.row, first.row] : [first.row, pager]),
    height: 900,
    key: (key) => {
      if (key === "Enter") {
        active = drawn.editable;
        selection = { anchorNode: drawn.editable, isCollapsed: true, rangeCount: 1 };
      }
      if (key === "Escape") {
        active = drawn.row;
        selection = null;
      }
    },
    press: (hit) => {
      if (hit === pager) paged = true;
      if (hit === first.row || hit === drawn.row) active = hit;
    },
    selected: {
      [DOCUMENT_ROW_SELECTOR]: () => (paged ? [first.row, drawn.row] : [first.row]),
      [ROWS_PAGE_CONTROL]: () => (paged ? [] : [pager]),
      [VIEW_ROW_SELECTOR]: () => (paged ? [first.row, drawn.row] : [first.row]),
    },
    selection: () => selection,
  });
  await withStandIns(browser.globals, async (instruments) => {
    const made = await makeSteps(browser.page, 0, act.steps, "now");
    await makeSteps(browser.page, made.next, act.after, "now");
    expect(browser.pressed).toEqual(["the paging control", "the row it drew"]);
    const record = instruments.record();
    expect(record.acts.map((each) => [each.name, each.result !== null])).toEqual([
      ["a press on the paging control", true],
      ["a press on the row", true],
      [name, true],
      ["Escape", true],
    ]);
    expect(actReading(record, made.last).act).toBe(name);
    expect(active).toBe(drawn.row);
  });
});

// Row 5's Indent in Graph (`AFTER_LOAD_INDENT`), on a stand-in Graph outline of rows whose nodes
// Graph indents: A at level 1; B under it at level 2, with C under B; and two more under A after
// them, D and X, at level 2. A, B and C have no sibling above them, so the press goes to D,
// whose sibling above is B. After the Tab the page draws D one level deeper but after X, under X,
// for two frames, and then after C, inside B's group of rows, which is the result. In that window
// the move's write and a read of Graph's tree answer, which a press on Graph would be read on in
// three parts; the Indent is drawn before the server answers (decision 595), so it is read once.
// Shift+Tab then draws D back at B's level after B's group, and Escape leaves D's text.
test("an Indent is read against one limit of 200 ms and no read's three", async () => {
  const [onRow, enter, tab] = AFTER_LOAD_INDENT.steps;
  const [back, leave] = AFTER_LOAD_INDENT.after;
  const target = onRow?.input.kind === "press" ? onRow.input.target : undefined;
  if (
    onRow === undefined ||
    target?.kind !== "row" ||
    target.sibling === undefined ||
    enter === undefined ||
    tab?.result.kind !== "indent" ||
    back === undefined ||
    leave === undefined
  ) {
    throw new Error(
      "Row 5's Indent presses no row with a sibling above it before its Enter, or its Tab reads " +
        "no Indent"
    );
  }
  let active: StandInElement | null = null;
  let selection: StandInSelection | null = null;
  const outlineRow = (name: string, block: string, level: number, top: number) => {
    const drawn = editedRow(name, block, () => boxAt(378, top, 1000, 40));
    drawn.row.attributes["aria-level"] = String(level);
    return drawn;
  };
  const a = outlineRow("A", "c1", 1, 100);
  const b = outlineRow("B", "r1", 2, 140);
  const c = outlineRow("C", "k1", 3, 180);
  const d = outlineRow("D", "r2", 2, 220);
  const x = outlineRow("X", "r3", 2, 260);
  let order = [a.row, b.row, c.row, d.row, x.row];
  const browser = standInBrowser({
    active: () => active,
    drawn: () => order,
    height: 900,
    // Tab and Shift+Tab draw nothing at once: the case draws D's place frame by frame below.
    key: (key) => {
      if (key === "Enter") {
        active = d.editable;
        selection = { anchorNode: d.editable, isCollapsed: true, rangeCount: 1 };
      }
      if (key === "Escape") {
        active = d.row;
        selection = null;
      }
    },
    press: (hit) => {
      if (hit !== null && order.includes(hit)) active = hit;
    },
    selected: {
      [target.row]: () => order,
      [target.sibling]: () => order,
      [tab.result.rows]: () => order,
      [VIEW_ROW_SELECTOR]: () => order,
    },
    selection: () => selection,
  });
  await withStandIns(browser.globals, async (instruments) => {
    const frames = (count: number) =>
      browser.page.waitForFunction(
        (at) => (window.__loadInstruments?.record().frames.length ?? 0) >= at,
        count
      );
    const entered = await makeSteps(browser.page, 0, [onRow, enter], "now");
    expect(browser.pressed, "the press went to another row than D").toEqual(["D"]);
    expect(instruments.shown(entered.last), "Enter put no caret in D's text").toBe(true);
    const indented = entered.next;
    await armStep(browser.page, indented, tab, "now");
    await makeInput(browser.page, tab);
    const event = instruments.record().acts[indented]?.event?.timeStamp;
    const resource = QueuedObserver.observing.get("resource");
    if (event === undefined || resource === undefined) {
      throw new Error("the page heard no Tab, or the init script observes no resources");
    }
    resource.queue(read("/api/v1/issues/LAY-1/nodes/spec%23b-r2", event, performance.now()));
    resource.queue(read("/api/v1/issues/LAY-1/tree", event, performance.now()));
    const at = instruments.record().frames.length;
    d.row.attributes["aria-level"] = "3";
    order = [a.row, b.row, c.row, x.row, d.row];
    await frames(at + 2);
    expect(instruments.shown(indented), "D drawn under X read as a child of B").toBe(false);
    order = [a.row, b.row, c.row, d.row, x.row];
    await frames(at + 4);
    const record = instruments.record();
    expect(record.acts[indented]?.result).toBe(at + 2);
    const reading = actReading(record, indented);
    expect(reading.act).toBe(tab.name);
    expect(reading.read).toBeNull();
    expect(reading.shown).not.toBeNull();
    // The same window read as a press on Graph is read on Graph's tree read, in three parts.
    const asPress = record.acts.map((act, index) =>
      index === indented ? { ...act, name: "a press on Graph" } : act
    );
    expect(actReading({ ...record, acts: asPress }, indented).read?.url).toBe(
      "/api/v1/issues/LAY-1/tree"
    );
    // The Indent's five loads are held to one limit of 200 ms, the time to its result; the two
    // bounds of a read read n/a in each.
    expect(
      actBounds("indent", 2, ACT_MS, Array(5).fill(reading)).map((bound) => [
        bound.bound,
        bound.limit,
        bound.readings,
      ])
    ).toEqual([
      ["indent.result-ms", 200, Array(5).fill(reading.shown)],
      ["indent.read-sent-ms", 200, Array(5).fill(NOT_APPLICABLE)],
      ["indent.read-drawn-ms", 200, Array(5).fill(NOT_APPLICABLE)],
    ]);

    const outdented = indented + 1;
    await armStep(browser.page, outdented, back, "now");
    await makeInput(browser.page, back);
    const since = instruments.record().frames.length;
    await frames(since + 2);
    expect(instruments.shown(outdented), "D still under B read as put back").toBe(false);
    d.row.attributes["aria-level"] = "2";
    await frames(since + 4);
    expect(instruments.record().acts[outdented]?.result).toBe(since + 2);
    await makeSteps(browser.page, outdented + 1, [leave], "now");
    expect(instruments.shown(outdented + 1), "Escape left D's text").toBe(true);
    expect(active).toBe(d.row);
  });
});

// ---------------------------------------------------------------------------------------------
// Four real loads.
// ---------------------------------------------------------------------------------------------

/** The loads the capture row printed in builds Job `e2e-rows-zmhbt` at the base: Conversation at
 *  1440 px at rate 2 and at 390 px at rate 4, Conversation at 1440 px with the typeface's file
 *  answered 3 s late, and a press on Spec once a load of Conversation at 1440 px had ended. */
const CAPTURES = [
  "conversation-1440",
  "conversation-390",
  "typeface-held-back",
  "view-press-read",
] as const;

type CaptureName = (typeof CAPTURES)[number];

const captures = Object.fromEntries(
  CAPTURES.map((name) => [
    name,
    JSON.parse(
      readFileSync(new URL(`./fixtures/load-readings/${name}.json`, import.meta.url), "utf8")
    ) as LoadCapture,
  ])
) as Record<CaptureName, LoadCapture>;

/** The loads whose frame recorder kept every box: all but the press's, which kept none. */
const BOXED: readonly CaptureName[] = [
  "conversation-1440",
  "conversation-390",
  "typeface-held-back",
];

test("on each captured load the view row is drawn before the rows, each frame is stamped from its start to its callback, and the box recorder first kept the view row's controls in the view row's first frame", () => {
  for (const name of CAPTURES) {
    const { boxes, frames } = captures[name].record;
    const drawn = firstDrawing(frames);
    const viewRow = drawn.viewRow === null ? -1 : frames.indexOf(drawn.viewRow);
    const rows = drawn.rows === null ? -1 : frames.indexOf(drawn.rows);
    expect(viewRow, `${name} drew no view row`).toBeGreaterThan(0);
    expect(rows, `${name} drew its rows before its view row, or none`).toBeGreaterThan(viewRow);
    expect(
      frames.filter((frame) => frame.at < frame.time),
      `${name}: frames whose callback ran before their start`
    ).toEqual([]);
    if (BOXED.includes(name)) {
      const first = Math.min(
        ...boxes
          .filter((entry) => entry.group === "view row's controls")
          .map((entry) => entry.frame)
      );
      expect(first, `${name}: the view row's first boxes were kept in another frame`).toBe(viewRow);
    }
  }
});

test("on each captured load each row of the first screen has the Element Timing paint of its first line, and the first screen's paint is the latest of them", () => {
  for (const name of CAPTURES) {
    const { firstScreen, record } = captures[name];
    expect(firstScreen.length, `${name} has no first screen`).toBeGreaterThan(0);
    expect(
      record.element.filter((entry) => entry.identifier !== "issue-page-row" || entry.row === null),
      `${name}: Element Timing entries that are no row's first line`
    ).toEqual([]);
    expect(
      firstScreen.map((row) => [row.label, row.paint]),
      `${name}: a first-screen row's paint is not the earliest paint of its entries`
    ).toEqual(
      firstScreen.map((row) => [
        row.label,
        Math.min(
          ...record.element
            .filter((entry) => entry.row === row.id)
            .map((entry) => entry.renderTime || entry.loadTime || entry.startTime)
        ),
      ])
    );
    expect(firstScreenPaint(firstScreen), name).toEqual({
      reading: Math.max(...firstScreen.map((row) => row.paint ?? 0)),
      unpainted: [],
    });
  }
});

test("on each captured load the largest contentful paint is the later of its two candidates, the larger, reported by the load's end", () => {
  for (const name of CAPTURES) {
    const { end, record } = captures[name];
    expect(record.lcp.map((candidate) => candidate.element)).toEqual([
      name === "conversation-390" ? "span" : "aside",
      "li",
    ]);
    const [smaller, larger] = record.lcp;
    expect((larger?.size ?? 0) > (smaller?.size ?? 0), name).toBe(true);
    expect(largestContentfulPaint(record.lcp, end), name).toBe(larger?.startTime ?? null);
  }
});

test("on each captured load the longest task after the first drawing of the view row leaves out the tasks that started before that frame's callback", () => {
  for (const name of CAPTURES) {
    const { record } = captures[name];
    const viewRow = firstDrawing(record.frames).viewRow;
    if (viewRow === null) throw new Error(`${name} drew no view row`);
    const after = record.longtask.filter((task) => task.startTime > viewRow.at);
    expect(after.length, `${name}: no long task ran before the view row was drawn`).toBeLessThan(
      record.longtask.length
    );
    expect(longestTaskAfterViewRow(record), name).toBe(
      Math.max(...after.map((task) => task.duration))
    );
  }
});

test("on each captured load the layout shift is onCLS's last report, which its reports' deltas sum to, and no shift it counted followed an input", () => {
  for (const name of CAPTURES) {
    const { cls } = captures[name].record;
    expect(cls.length, `${name}: onCLS reported no shift`).toBeGreaterThan(1);
    const shift = layoutShift(cls);
    expect(shift, name).toBe(cls.at(-1)?.value ?? null);
    expect(
      cls.reduce((sum, report) => sum + report.delta, 0),
      name
    ).toBeCloseTo(shift ?? Number.NaN, 12);
    expect(
      cls.flatMap((report) => report.shifts).filter((entry) => entry.hadRecentInput),
      name
    ).toEqual([]);
  }
});

test("on each captured load the end is a second after its last long task or request, with its live socket open throughout, and the 390 px capture's end came before a long task it holds", () => {
  for (const name of CAPTURES) {
    const { end, record, requests } = captures[name];
    expect(
      requests
        .filter((request) => request.kind === "websocket")
        .map((socket) => [new URL(socket.url).pathname, socket.end]),
      `${name}: the live socket`
    ).toEqual([["/ws/live", null]]);
    expect(
      requests.filter((request) => request.kind === "request" && request.end === null),
      `${name}: requests in flight at the end`
    ).toEqual([]);
    const last = Math.max(
      ...record.longtask
        .filter((task) => task.duration > 50)
        .map((task) => task.startTime + task.duration),
      ...requests.flatMap((request) =>
        request.kind === "request" && request.end !== null ? [request.end] : []
      )
    );
    const ended = loadEnd(record.longtask, requests, Number.POSITIVE_INFINITY);
    expect(ended, name).toBe(last + 1000);
    if (name === "conversation-390") {
      // This capture took its end, 6,496.1 ms, before the long-task observer had handed over the
      // task from 6,422.1 to 6,606.1 ms that the record holds: from every task the load holds, it
      // had not ended then. The probe now flushes that observer before it answers (the case of
      // the init script's readers above), so a capture taken since takes the later end.
      expect(loadEnd(record.longtask, requests, end)).toBeNull();
    } else {
      // The spans are the capture's own. The held typeface's capture read its font's span from
      // `Request.timing()`, 4,517.4 to 7,724.9 ms, where the page's Resource Timing has the file
      // from 1,314.2 to 4,520.2 ms, so its end is a second after a misplaced end; the spans are
      // now read from Playwright's reports (the case of a request's span above).
      expect(end, name).toBeCloseTo(ended ?? Number.NaN, 6);
    }
  }
});

test("on each captured load the box recorder drew every group and kept a box only where it changed, and a move is each change outside the frames of the typeface's swap, named with its box before and after", () => {
  for (const name of BOXED) {
    const { end, record } = captures[name];
    expect(groupsUndrawn(record.boxes), name).toEqual([]);
    // Each entry after an element's first, with the box it changed from.
    const last = new Map<number, BoxEntry>();
    const changes: { readonly before: BoxEntry["box"]; readonly entry: BoxEntry }[] = [];
    for (const entry of record.boxes) {
      const before = last.get(entry.id);
      last.set(entry.id, entry);
      if (before === undefined) continue;
      expect(entry.box, `${name}: ${entry.label} kept again at frame ${entry.frame}`).not.toEqual(
        before.box
      );
      changes.push({ before: before.box, entry });
    }
    // A frame of the swap: a `loadingdone` came after the frame before it and by the frame after.
    // These captures count no faces of the typeface loaded (below), so that is their one mark.
    const swap = (frame: number) =>
      record.fontsDone.some(
        (done) =>
          (record.frames[frame - 1]?.at ?? Number.NEGATIVE_INFINITY) < done &&
          done <= (record.frames[frame + 1]?.at ?? Number.POSITIVE_INFINITY)
      );
    expect(
      boxesMoved(record, end).map((move) => [move.frame, move.label, move.before, move.after]),
      name
    ).toEqual(
      changes
        .filter((change) => !swap(change.entry.frame))
        .map((change) => [change.entry.frame, change.entry.label, change.before, change.entry.box])
    );
    // With no `loadingdone`, every change is a move.
    expect(boxesMoved({ ...record, fontsDone: [] }, end), name).toHaveLength(changes.length);
  }
  // The held typeface swapped during its load, and boxes changed in the frames of that swap.
  const held = captures["typeface-held-back"];
  expect(
    boxesMoved({ ...held.record, fontsDone: [] }, held.end).length -
      boxesMoved(held.record, held.end).length
  ).toBeGreaterThan(0);
  // The captures were taken before each frame counted the typeface's faces loaded
  // (`FrameEntry.typeface`). In `conversation-1440.json` that misses the swap: frame 36, at
  // 1,886 ms, laid every text control out wider in the face, 107 ms after its file answered and
  // 140 ms before the `loadingdone`, which came after frame 37's callback, so those changes read
  // as moves, as in CI run 45850876213. Counted as the init script counts it now, the face turned
  // loaded by frame 35's callback or by frame 36's, and either way frame 36's changes are the swap.
  const wide = captures["conversation-1440"];
  expect(wide.record.frames.some((frame) => "typeface" in frame)).toBe(false);
  const movedAt36 = (loaded: number) =>
    boxesMoved(
      {
        ...wide.record,
        frames: wide.record.frames.map((frame, index) => ({
          ...frame,
          typeface: index >= loaded ? 1 : 0,
        })),
      },
      wide.end
    )
      .filter((move) => move.frame === 36)
      .map((move) => move.label);
  expect(movedAt36(Number.POSITIVE_INFINITY)).toContain("Conversation");
  expect(movedAt36(35)).toEqual([]);
  expect(movedAt36(36)).toEqual([]);
});

/** The press on Spec of `view-press-read.json`, with the rows its result drew, and when they were
 *  painted. The capture was taken before a record held a result's rows (`ActRecord.rows`): the
 *  rows the frame that found the result drew are those of the first Element Timing paint after
 *  that frame's callback, its own paint. */
function pressCapture(): {
  readonly event: number;
  readonly frame: FrameEntry;
  readonly painted: number;
  readonly record: LoadRecord;
} {
  const { record } = captures["view-press-read"];
  const [act] = record.acts;
  const frame = act?.result == null ? undefined : record.frames[act.result];
  if (act?.event == null || frame === undefined) {
    throw new Error("the capture holds no press with the frame of its result");
  }
  const after = record.element.filter((entry) => entry.row !== null && entry.renderTime > frame.at);
  const painted = Math.min(...after.map((entry) => entry.renderTime));
  const rows = after.flatMap((entry) =>
    entry.row === null || entry.renderTime !== painted ? [] : [entry.row]
  );
  expect(rows.length, "the capture's result frame painted no row").toBeGreaterThan(0);
  return {
    event: act.event.timeStamp,
    frame,
    painted,
    record: { ...record, acts: [{ ...act, rows: [...new Set(rows)] }] },
  };
}

test("the press on Spec of the first capture drew its result from what the page held: its view read answered after the callback of the frame that found the result", () => {
  const { rate } = captures["view-press-read"];
  const { event, frame, painted, record } = pressCapture();
  expect(record.acts.map((act) => act.name)).toEqual(["a press on Spec"]);
  // The one read the page's code sent after the press is Spec's view read.
  const sent = record.resource.filter((entry) => entry.startTime >= event);
  expect(
    sent.map((entry) => [
      new URL(entry.name).pathname + new URL(entry.name).search,
      entry.initiatorType,
    ])
  ).toEqual([["/api/v1/issues/LAY-1/tree?view=spec", "fetch"]]);
  // It answered after the callback that found the result in the document, before the rows were
  // painted: the rows were there before its answer was, so the result needed no read.
  const [spec] = sent;
  expect((spec?.responseEnd ?? 0) > frame.at && (spec?.responseEnd ?? 0) < painted).toBe(true);
  const reading = actReading(record, 0);
  expect(reading).toEqual({
    act: "a press on Spec",
    loading: painted - event,
    read: null,
    shown: painted - event,
  });
  // So its bounds read the event to the result's frame, and its two read bounds n/a.
  expect(
    actBounds("after-load.a-press-on-spec", rate, 200, [
      reading,
      reading,
      reading,
      reading,
      reading,
    ])
      .slice(1)
      .map((bound) => bound.readings)
  ).toEqual([Array(5).fill(NOT_APPLICABLE), Array(5).fill(NOT_APPLICABLE)]);
});

test("the act's read is the request its result draws from, and another read in the window is not", () => {
  const { event, frame, painted, record } = pressCapture();
  const spec = record.resource.find(
    ({ name, startTime }) => name.endsWith("/tree?view=spec") && startTime >= event
  );
  if (spec === undefined) throw new Error("the capture holds no Spec read after the press");
  const replies = read("/api/v1/me/replies?issue=LAY-1&limit=200", event + 5, event + 25);
  const withReplies = { ...record, resource: [...record.resource, replies] };
  // The recorded frame found the result before Spec's read answered. Replies did answer,
  // but the result did not draw from them.
  expect(actReading(withReplies, 0).read).toBeNull();
  // With the same response and a frame that finds the result after it, count Spec's start
  // and answer, not the earlier replies read.
  const afterSpec = withReplies.frames.map((one) =>
    one === frame ? { ...one, at: spec.responseEnd + 1 } : one
  );
  expect(actReading({ ...withReplies, frames: afterSpec }, 0).read).toEqual({
    drawn: painted - spec.responseEnd,
    sent: spec.startTime - event,
    url: "/api/v1/issues/LAY-1/tree?view=spec",
  });
});

test("a read in flight at the event is read in three parts, and only a read answered before it once", () => {
  const { event, frame, painted, record } = pressCapture();
  const spec = record.resource.find(
    ({ name, startTime }) => name.endsWith("/tree?view=spec") && startTime >= event
  );
  if (spec === undefined) throw new Error("the capture holds no Spec read after the press");
  const answerAfterEvent = event + 40;
  const inFlight: ResourceEntry = {
    ...spec,
    duration: answerAfterEvent - (event - 80),
    requestStart: event - 80,
    responseEnd: answerAfterEvent,
    responseStart: answerAfterEvent - 1,
    startTime: event - 80,
  };
  // The capture's result frame callback (`frame.at`) is before Spec's answer; move Spec's
  // answer after the press and before `frame.at` so the result waited on the in-flight read.
  const frames = record.frames.map((one) =>
    one === frame ? { ...one, at: Math.max(one.at, answerAfterEvent + 1) } : one
  );
  const withoutSpec = record.resource.filter((entry) => entry !== spec);
  expect(actReading({ ...record, frames, resource: [...withoutSpec, inFlight] }, 0).read).toEqual({
    drawn: painted - answerAfterEvent,
    sent: 0,
    url: "/api/v1/issues/LAY-1/tree?view=spec",
  });
  // Answered before the press: the page already held the answer, so the act is read once.
  const answeredBefore: ResourceEntry = {
    ...spec,
    duration: 40,
    requestStart: event - 80,
    responseEnd: event - 40,
    responseStart: event - 41,
    startTime: event - 80,
  };
  expect(
    actReading({ ...record, frames, resource: [...withoutSpec, answeredBefore] }, 0).read
  ).toBeNull();
});
