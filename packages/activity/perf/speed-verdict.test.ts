import { expect, test } from "bun:test";
import { type Matrix, type PageName, type Run, type Sample, speedVerdict } from "./speed-verdict";

// The matrix the check states: each page, over 1 day and 7 days, at both sizes, three samples.
const matrix: Matrix = {
  pages: ["experiment", "timeline", "overview"],
  hours: [24, 168],
  sizes: ["1280x800", "390x844"],
  samples: 3,
};
const run: Run = {
  experiment: "exp-a",
  sessions: [
    { hours: 24, sessions: 4 },
    { hours: 168, sessions: 12 },
  ],
  restart: true,
  controls: true,
  matrix,
};
/** The first measured cell: the Overview over 1 day at 1280x800, first sample. */
const first = { page: "overview", hours: 24, size: "1280x800", sample: 0 } as const;

/**
 * A load that drew its content in 900 ms, read the other window ahead 30 ms after, and whose
 * reads had all answered 600 ms after its content.
 */
const load = (sample: Partial<Sample> = {}): Sample => ({
  kind: "load",
  ...first,
  phase: "cold",
  ms: 900,
  state: "content",
  unusedPreloads: [],
  firstContentMs: 900.4,
  readAheadStartMs: 930.1,
  quietAfterMs: 600,
  ...sample,
});
/** A press whose row showed open in 20 ms and its content in 40 ms. */
const press = (sample: Partial<Sample> = {}): Sample => ({
  kind: "press",
  ...first,
  phase: "cold",
  ms: 40,
  stateMs: 20,
  ...sample,
});
/** A change of window answered from the cache: its data in the first frame, with no pending status. */
const change = (sample: Partial<Sample> = {}): Sample => ({
  kind: "window",
  ...first,
  phase: "warm",
  ms: 16,
  pendingMs: 16,
  pendingShown: false,
  state: "content",
  quietAfterMs: 600,
  ...sample,
});
/** The window control's change: its pending status at once, its data 500 ms on. */
const held = (sample: Partial<Sample> = {}): Sample =>
  change({
    control: "window",
    phase: "cold",
    sample: undefined,
    ms: 540,
    pendingMs: 15,
    pendingShown: true,
    ...sample,
  });

/**
 * The samples of a run over `of`, as c-speed takes them: for each cell and sample a cold load and
 * two warm loads, each with a press, then a change of window; and for each page and size, the
 * delay control's load (content after 3,400 ms) and the window control's load and change.
 */
function fullRun(of: Matrix = matrix): Sample[] {
  const list: Sample[] = [];
  for (const size of of.sizes) {
    for (const page of of.pages) {
      for (const hours of of.hours) {
        for (let sample = 0; sample < of.samples; sample++) {
          const where = { page, hours, size, sample };
          for (const phase of ["cold", "warm", "warm"] as const) {
            list.push(load({ ...where, phase }), press({ ...where, phase }));
          }
          list.push(change(where));
        }
      }
      const control = { page, hours: of.hours[0], size, sample: undefined };
      list.push(
        load({
          ...control,
          control: "delay",
          ms: 3_400,
          firstContentMs: 3_400,
          readAheadStartMs: 3_420,
        }),
        load({ ...control, control: "window" }),
        held(control)
      );
    }
  }
  return list;
}

/** The verdict's status and its reasons as [code, count]. */
function verdictOf(
  list: Sample[],
  of: Run = run
): { status: string; reasons: readonly (readonly [string, number])[] } {
  const { status, reasons } = speedVerdict(list, of);
  return { status, reasons: reasons.map(({ code, count }) => [code, count] as const) };
}

const isMeasured = (sample: Sample) => sample.control === undefined;
const inFirstCell = (sample: Sample) =>
  sample.page === first.page &&
  sample.hours === first.hours &&
  sample.size === first.size &&
  sample.sample === first.sample;

test("a run over the whole matrix that keeps every bound, with both controls failing as they must, passes", () => {
  const { status, reasons, summary } = speedVerdict(fullRun(), run);
  expect({ status, reasons }).toEqual({ status: "PASS", reasons: [] });
  // 3 pages x 2 windows x 2 sizes x 3 samples: 36 changes of window, each after 3 loads with a press.
  expect(summary).toMatchObject({
    loads: 108,
    presses: 108,
    windowChanges: 36,
    windowPendingMaxMs: 16,
    windowMaxMs: 16,
    missingCells: [],
    reduced: null,
  });
  expect(summary.delayControl.result).toBe("fails as it must");
  expect(summary.windowControl.result).toBe("fails as it must");
});

// Each row adds one sample to the passing run at a bound or one past it: the bounds are 2,000 ms
// for a load and for the read ahead after first content, 300 ms for a press, a change of window
// and its pending status.
test.each([
  { name: "a press in 300 ms", add: press({ ms: 300 }), status: "PASS", reasons: [] },
  {
    name: "a press in 301 ms",
    add: press({ ms: 301 }),
    status: "FAIL",
    reasons: [["press-over-bound", 1]],
  },
  {
    name: "a press that never showed its row open",
    add: press({ ms: Number.POSITIVE_INFINITY, stateMs: null }),
    status: "FAIL",
    reasons: [["press-over-bound", 1]],
  },
  {
    name: "a change of window with its data in 300 ms",
    add: change({ ms: 300, pendingMs: 14, pendingShown: true }),
    status: "PASS",
    reasons: [],
  },
  {
    name: "a change of window with its data in 301 ms",
    add: change({ ms: 301, pendingMs: 14, pendingShown: true }),
    status: "FAIL",
    reasons: [["window-over-bound", 1]],
  },
  {
    name: "a load with its first content in 2,000 ms",
    add: load({ ms: 2_000, firstContentMs: 2_000, readAheadStartMs: 2_010 }),
    status: "PASS",
    reasons: [],
  },
  {
    name: "a load with its first content in 2,001 ms",
    add: load({ ms: 2_001, firstContentMs: 2_001, readAheadStartMs: 2_010 }),
    status: "FAIL",
    reasons: [["load-over-bound", 1]],
  },
  {
    name: "a slow change of window that showed its pending status in 300 ms",
    add: change({ ms: 420, pendingMs: 300, pendingShown: true }),
    status: "FAIL",
    reasons: [["window-over-bound", 1]],
  },
  {
    name: "a slow change of window that showed its pending status in 301 ms",
    add: change({ ms: 420, pendingMs: 301, pendingShown: true }),
    status: "FAIL",
    reasons: [
      ["window-over-bound", 1],
      ["pending-over-bound", 1],
    ],
  },
  {
    name: "a slow change of window that showed no pending status",
    add: change({ ms: 420, pendingMs: 420, pendingShown: false }),
    status: "FAIL",
    reasons: [
      ["window-over-bound", 1],
      ["pending-over-bound", 1],
    ],
  },
  {
    name: "a load whose reads had all answered 2,000 ms after its first content",
    add: load({ quietAfterMs: 2_000 }),
    status: "PASS",
    reasons: [],
  },
  {
    name: "a load whose reads had all answered 2,001 ms after its first content",
    add: load({ quietAfterMs: 2_001 }),
    status: "FAIL",
    reasons: [["read-ahead-late", 1]],
  },
  {
    name: "a load whose read ahead answered 25 s after its first content",
    add: load({ phase: "warm", quietAfterMs: 25_000 }),
    status: "FAIL",
    reasons: [["read-ahead-late", 1]],
  },
  {
    name: "a load whose reads had not all answered by the end of the wait",
    add: load({ quietAfterMs: null }),
    status: "FAIL",
    reasons: [["read-ahead-late", 1]],
  },
  {
    name: "a window control change that showed its pending status in 300 ms",
    add: held({ pendingMs: 300 }),
    status: "PASS",
    reasons: [],
  },
  {
    name: "a window control change that showed its pending status in 301 ms",
    add: held({ pendingMs: 301 }),
    status: "UNKNOWN",
    reasons: [["window-control", 1]],
  },
])("$name: $status", ({ add, status, reasons }) => {
  expect(verdictOf([...fullRun(), add])).toEqual({ status, reasons });
});

// Each row drops samples from the passing run: a run that measured part of the matrix its
// arguments asked for is not a pass. 12 cells x 3 samples: 36 cell samples.
test.each([
  {
    name: "only the Overview over 1 day at 1280x800",
    keep: (sample: Sample) =>
      !isMeasured(sample) ||
      (sample.page === "overview" && sample.hours === 24 && sample.size === "1280x800"),
    missing: 33,
  },
  {
    name: "only 390x844",
    keep: (sample: Sample) => !isMeasured(sample) || sample.size === "390x844",
    missing: 18,
  },
  {
    name: "only the 7-day window",
    keep: (sample: Sample) => !isMeasured(sample) || sample.hours === 168,
    missing: 18,
  },
  {
    name: "no press",
    keep: (sample: Sample) => sample.kind !== "press",
    missing: 36,
  },
  {
    name: "no change of window",
    keep: (sample: Sample) => !isMeasured(sample) || sample.kind !== "window",
    missing: 36,
  },
  {
    name: "one cold load and both controls",
    keep: (sample: Sample) =>
      !isMeasured(sample) ||
      (inFirstCell(sample) && sample.kind === "load" && sample.phase === "cold"),
    missing: 36,
  },
])("a run with $name is UNKNOWN", ({ keep, missing }) => {
  expect(verdictOf(fullRun().filter(keep))).toEqual({
    status: "UNKNOWN",
    reasons: [["missing-cells", missing]],
  });
});

test("the verdict names each cell that lacks a part, and what it lacks", () => {
  const last = { page: "timeline", hours: 168, size: "390x844", sample: 2 } as const;
  const list = fullRun().filter(
    (sample) =>
      !(
        sample.page === last.page &&
        sample.hours === last.hours &&
        sample.size === last.size &&
        sample.sample === last.sample &&
        (sample.kind === "window" || sample.phase === "warm")
      ) && !(inFirstCell(sample) && sample.kind === "press")
  );
  const { status, summary } = speedVerdict(list, run);
  expect(status).toBe("UNKNOWN");
  expect(summary.missingCells).toEqual([
    { ...first, lacks: ["press"] },
    { ...last, lacks: ["warm-load", "window-change"] },
  ]);
});

test("a press or a change that has no time is not measured", () => {
  const list = fullRun().map((sample) =>
    inFirstCell(sample) && sample.kind !== "load" ? { ...sample, ms: Number.NaN } : sample
  );
  expect(verdictOf(list)).toEqual({
    status: "UNKNOWN",
    reasons: [
      ["missing-cells", 1],
      ["press-not-measured", 3],
      ["window-not-measured", 1],
    ],
  });
});

// Each row runs with fewer pages, windows, sizes or samples than the check asks, and measures
// all of what it asked for: it says what it left out and is not a pass.
test.each([
  {
    name: "one page",
    of: { ...matrix, pages: ["experiment"] },
    reduced: { pages: ["timeline", "overview"], hours: [], sizes: [], samples: null },
    count: 2,
  },
  {
    name: "the 7-day window only",
    of: { ...matrix, hours: [168] },
    reduced: { pages: [], hours: [24], sizes: [], samples: null },
    count: 1,
  },
  {
    name: "one size",
    of: { ...matrix, sizes: ["390x844"] },
    reduced: { pages: [], hours: [], sizes: ["1280x800"], samples: null },
    count: 1,
  },
  {
    name: "one sample",
    of: { ...matrix, samples: 1 },
    reduced: { pages: [], hours: [], sizes: [], samples: 1 },
    count: 1,
  },
] satisfies {
  name: string;
  of: Matrix;
  reduced: { pages: PageName[]; hours: number[]; sizes: string[]; samples: number | null };
  count: number;
}[])("a run of $name is reduced", ({ of, reduced, count }) => {
  const ofRun = { ...run, matrix: of };
  expect(verdictOf(fullRun(of), ofRun)).toEqual({
    status: "UNKNOWN",
    reasons: [["reduced-run", count]],
  });
  expect(speedVerdict(fullRun(of), ofRun).summary.reduced).toEqual(reduced);
});

test("a run of more samples than the check asks is not reduced", () => {
  const of = { ...matrix, samples: 4 };
  expect(verdictOf(fullRun(of), { ...run, matrix: of })).toEqual({ status: "PASS", reasons: [] });
});

// The experiment must have sessions in each window the run measured, or its pages are empty.
test.each([
  {
    name: "no sessions over 1 day",
    sessions: [
      { hours: 24, sessions: 0 },
      { hours: 168, sessions: 12 },
    ],
    count: 1,
  },
  {
    name: "not listed over 1 day",
    sessions: [
      { hours: 24, sessions: null },
      { hours: 168, sessions: 12 },
    ],
    count: 1,
  },
  { name: "no count for 1 day", sessions: [{ hours: 168, sessions: 12 }], count: 1 },
  {
    name: "not listed in either window",
    sessions: [
      { hours: 24, sessions: null },
      { hours: 168, sessions: null },
    ],
    count: 2,
  },
])("an experiment with $name is UNKNOWN", ({ sessions, count }) => {
  expect(verdictOf(fullRun(), { ...run, sessions })).toEqual({
    status: "UNKNOWN",
    reasons: [["no-sessions", count]],
  });
});

// Each row breaks one more thing in the passing run.
test.each([
  {
    name: "a change of window that ends on an error",
    edit: (list: Sample[]) => [...list, change({ state: "error" })],
    status: "FAIL",
    reasons: [["window-over-bound", 1]],
  },
  {
    name: "a load that read ahead before its first content",
    edit: (list: Sample[]) => [...list, load({ readAheadStartMs: 880.2 })],
    status: "FAIL",
    reasons: [["read-ahead-early", 1]],
  },
  {
    name: "a load that read ahead and never drew its content",
    edit: (list: Sample[]) => [
      ...list,
      load({
        ms: Number.POSITIVE_INFINITY,
        state: "timeout",
        firstContentMs: null,
        quietAfterMs: undefined,
      }),
    ],
    status: "FAIL",
    reasons: [
      ["load-over-bound", 1],
      ["read-ahead-early", 1],
    ],
  },
  {
    name: "a load that read the same data twice",
    edit: (list: Sample[]) => [...list, load({ unusedPreloads: ["/api/overview?hours=24"] })],
    status: "FAIL",
    reasons: [["unused-preload", 1]],
  },
  {
    name: "a load on an offered window that read nothing ahead",
    edit: (list: Sample[]) => [...list, load({ hours: 168, readAheadStartMs: null })],
    status: "UNKNOWN",
    reasons: [["no-read-ahead", 1]],
  },
  {
    name: "a fault and an unknown together",
    edit: (list: Sample[]) => [
      ...list,
      change({ ms: 420, pendingMs: 14, pendingShown: true }),
      load({ readAheadStartMs: null }),
    ],
    status: "FAIL",
    reasons: [
      ["window-over-bound", 1],
      ["no-read-ahead", 1],
    ],
  },
  {
    name: "a delayed load that drew its content within 2,000 ms",
    edit: (list: Sample[]) => [...list, load({ control: "delay", sample: undefined, ms: 1_900 })],
    status: "UNKNOWN",
    reasons: [["delay-control", 1]],
  },
  {
    name: "a delayed load that drew no content",
    edit: (list: Sample[]) => [
      ...list,
      load({ control: "delay", sample: undefined, ms: Number.POSITIVE_INFINITY, state: "timeout" }),
    ],
    status: "UNKNOWN",
    reasons: [["delay-control", 1]],
  },
  {
    name: "a window control change that showed no pending status",
    edit: (list: Sample[]) => [...list, held({ pendingMs: 540, pendingShown: false })],
    status: "UNKNOWN",
    reasons: [["window-control", 1]],
  },
  {
    name: "a window control change whose pending status came with its data",
    edit: (list: Sample[]) => [...list, held({ pendingMs: 540, pendingShown: true })],
    status: "UNKNOWN",
    reasons: [["window-control", 1]],
  },
  {
    name: "a window control change whose data came within the bound",
    edit: (list: Sample[]) => [...list, held({ ms: 120 })],
    status: "UNKNOWN",
    reasons: [["window-control", 1]],
  },
  {
    name: "a window control change that showed no data",
    edit: (list: Sample[]) => [...list, held({ ms: Number.POSITIVE_INFINITY, state: "timeout" })],
    status: "UNKNOWN",
    reasons: [["window-control", 1]],
  },
  {
    name: "no window control change for one page and size",
    edit: (list: Sample[]) =>
      list.filter(
        (sample) =>
          !(sample.control === "window" && sample.page === "timeline" && sample.size === "390x844")
      ),
    status: "UNKNOWN",
    reasons: [["window-control", 1]],
  },
  {
    name: "no window control sample",
    edit: (list: Sample[]) => list.filter((sample) => sample.control !== "window"),
    status: "UNKNOWN",
    reasons: [["window-control", 6]],
  },
])("$name: $status", ({ edit, status, reasons }) => {
  expect(verdictOf(edit(fullRun()))).toEqual({ status, reasons });
});

test("each way a control can miss is told apart", () => {
  const controls = (add: Sample) => {
    const { delayControl, windowControl } = speedVerdict([...fullRun(), add], run).summary;
    return { delay: delayControl, window: windowControl };
  };
  expect(controls(load({ control: "delay", sample: undefined, ms: 1_900 })).delay).toMatchObject({
    result: "broken",
    withinBound: 1,
  });
  expect(
    controls(
      load({ control: "delay", sample: undefined, ms: Number.POSITIVE_INFINITY, state: "timeout" })
    ).delay
  ).toMatchObject({ result: "unknown", noContent: 1 });
  expect(controls(held({ ms: 120 })).window).toMatchObject({ result: "broken", inTime: 1 });
  expect(controls(held({ pendingMs: 301 })).window).toMatchObject({
    result: "unknown",
    unmarked: 1,
  });
  expect(controls(held({ ms: Number.POSITIVE_INFINITY, state: "timeout" })).window).toMatchObject({
    result: "unknown",
    noData: 1,
  });
});

test("a run without --restart is not a pass", () => {
  expect(verdictOf(fullRun(), { ...run, restart: false })).toEqual({
    status: "UNKNOWN",
    reasons: [["no-restart", 1]],
  });
});

test("a run with --no-control says so, and is not a pass", () => {
  const { status, reasons, summary } = speedVerdict(fullRun().filter(isMeasured), {
    ...run,
    controls: false,
  });
  expect(summary.delayControl.result).toBe("not run");
  expect(summary.windowControl.result).toBe("not run");
  expect({ status, reasons: reasons.map(({ code, count }) => [code, count]) }).toEqual({
    status: "UNKNOWN",
    reasons: [
      ["delay-control", 6],
      ["window-control", 6],
    ],
  });
});
