/** Job: the span reader and guard of `e2e/issue-page-n-header.e2e.ts`'s label row
 *  (`e2e/span-thread-time.ts`), which Playwright does not give: a span's CPU time is its end
 *  mark's thread clock less its start mark's, and a trace that cannot give one for each measure of
 *  the page fails the row instead of scoring it. */

import { expect, test } from "bun:test";

import {
  clockStepMs,
  MOST_CLOCK_STEP_MS,
  pairedSpans,
  type TraceEvent,
  traceEvents,
  traceReading,
} from "../span-thread-time";

const NAME = "issue-header-labels";
const main = { cat: "blink.user_timing", ph: "R", pid: 7, tid: 1 };

/** The start and end marks of one measure as Chromium traces them: instant events, each with the
 *  wall time `ts` and the thread's clock `tts`, in microseconds. */
function marks(start: { ts: number; tts?: number }, end: { ts: number; tts?: number }) {
  return [
    { ...main, name: `${NAME}:start`, ...start },
    { ...main, name: `${NAME}:end`, ...end },
  ];
}

/** Six spans of a thread clock that ticks in microseconds: each 40 ms of wall time in which the
 *  thread ran a fraction of a millisecond, as a throttled renderer's does. */
function fineTrace(): TraceEvent[] {
  return Array.from({ length: 6 }, (_, index) =>
    marks(
      { ts: 1_000_000 + index * 100_000, tts: 500_013 + index * 7_000 },
      { ts: 1_040_000 + index * 100_000, tts: 500_413 + index * 7_000 }
    )
  ).flat();
}

/** The mark the row sets in the same task as its read of the page's measures: the spans the
 *  page's list holds are those that began before it. */
function readAt(ts: number, tts: number) {
  return { ...main, name: `${NAME}:read`, ts, tts };
}

test("a span's CPU time is its end mark's thread clock less its start mark's, not its wall time", () => {
  const spans = pairedSpans(
    [
      ...marks({ ts: 1_000_000, tts: 500_000 }, { ts: 1_040_000, tts: 500_300 }),
      // Slices inside the span, nested and on another thread, change nothing: the thread's own
      // clock already counts each instruction of the main thread once.
      {
        cat: "devtools.timeline",
        dur: 39_000,
        name: "FunctionCall",
        ph: "X",
        pid: 7,
        tid: 1,
        ts: 1_000_500,
      },
      { cat: "v8", dur: 30_000, name: "MinorGC", ph: "X", pid: 7, tid: 9, ts: 1_005_000 },
      ...marks({ ts: 2_000_000, tts: 900_000 }, { ts: 2_002_000, tts: 901_500 }),
    ],
    NAME
  );
  expect(spans).toEqual([
    { cpuMs: 0.3, wallMs: 40 },
    { cpuMs: 1.5, wallMs: 2 },
  ]);
});

test("a start with no end, an end with no start, and a pair across threads make no span", () => {
  const spans = pairedSpans(
    [
      { ...main, name: `${NAME}:end`, ts: 500, tts: 50 },
      { ...main, name: `${NAME}:start`, ts: 1_000, tts: 100 },
      { ...main, name: `${NAME}:start`, ts: 2_000, tts: 200 },
      { ...main, name: `${NAME}:end`, ts: 2_500, tts: 450 },
      { ...main, name: `${NAME}:start`, ts: 3_000, tts: 500 },
      { ...main, name: `${NAME}:end`, tid: 2, ts: 3_500, tts: 900 },
    ],
    NAME
  );
  expect(spans).toEqual([{ cpuMs: 0.25, wallMs: 0.5 }]);
});

test("a span whose marks carry no thread clock reads null CPU time, never zero", () => {
  expect(pairedSpans(marks({ ts: 1_000 }, { ts: 2_000 }), NAME)).toEqual([
    { cpuMs: null, wallMs: 1 },
  ]);
});

test("the clock's step is the greatest common divisor of its readings, not the smallest gap", () => {
  expect(clockStepMs(fineTrace())).toBe(0.001);
  expect(clockStepMs(marks({ ts: 1, tts: 10_000 }, { ts: 2, tts: 30_000 }))).toBe(10);
  // A fine clock under spans of 13 ms of real work each: no gap is under a millisecond.
  const busy = [
    ...marks({ ts: 1_000, tts: 1_000_003 }, { ts: 14_000, tts: 1_013_210 }),
    ...marks({ ts: 20_000, tts: 1_019_877 }, { ts: 33_000, tts: 1_032_950 }),
  ];
  expect(clockStepMs(busy)).toBe(0.001);
  expect(traceReading([...busy, readAt(40_000, 1_040_001)], NAME, 2).refusal).toBeUndefined();
  expect(clockStepMs(marks({ ts: 1, tts: 10_000 }, { ts: 2, tts: 10_000 }))).toBeUndefined();
  expect(clockStepMs(marks({ ts: 1 }, { ts: 2 }))).toBeUndefined();
});

test("a trace of a fine clock with a span for each measure gives its spans and no refusal", () => {
  const read = traceReading([...fineTrace(), readAt(2_000_000, 600_001)], NAME, 6);
  expect(read.refusal).toBeUndefined();
  expect(read.spans).toHaveLength(6);
  expect(read.spans.every(({ cpuMs }) => cpuMs === 0.4)).toBe(true);
  expect(read.clockStepMs).toBeLessThanOrEqual(MOST_CLOCK_STEP_MS);
});

test("a trace whose clock steps in 10 ms refuses, naming the step and that it is a coarse clock", () => {
  // A gVisor sandbox: every reading a multiple of 10 ms, so a span of a fraction of a millisecond
  // reads 0 or 10 ms.
  const coarse = Array.from({ length: 6 }, (_, index) =>
    marks(
      { ts: 1_000_000 + index * 100_000, tts: 20_000_000 + index * 10_000 },
      { ts: 1_040_000 + index * 100_000, tts: 20_000_000 + index * 10_000 }
    )
  ).flat();
  const read = traceReading([...coarse, readAt(2_000_000, 20_100_000)], NAME, 6);
  expect(read.clockStepMs).toBe(10);
  expect(read.refusal).toContain("steps in 10 ms");
  expect(read.refusal).toContain("coarse clock, not a slow reading");
});

test("a trace with no event, no clock reading, or no span refuses", () => {
  expect(traceReading([], NAME, 6).refusal).toContain("no event");
  expect(traceReading(marks({ ts: 1 }, { ts: 2 }), NAME, 1).refusal).toContain(
    "fewer than two different thread clock readings"
  );
  const noSpan = [
    ...fineTrace().filter(({ name }) => name !== `${NAME}:end`),
    { ...main, name: "other:end", ts: 9_000_000, tts: 500_100 },
    readAt(9_500_000, 600_001),
  ];
  expect(traceReading(noSpan, NAME, 6).refusal).toContain(
    `no ${NAME}:start mark paired with a ${NAME}:end mark`
  );
});

test("a trace with no read mark refuses, since nothing then says which spans the page's list holds", () => {
  expect(traceReading(fineTrace(), NAME, 6).refusal).toContain(`no ${NAME}:read mark`);
});

test("a trace whose paired spans before the read mark differ in number from the page's measures refuses", () => {
  const read = readAt(2_000_000, 600_001);
  expect(traceReading([...fineTrace(), read], NAME, 8).refusal).toContain(
    "6 paired issue-header-labels spans before the row read the page's 8 measures"
  );
  expect(traceReading([...fineTrace(), read], NAME, 5).refusal).toContain(
    "6 paired issue-header-labels spans before the row read the page's 5 measures"
  );
  expect(traceReading([...fineTrace().slice(0, 10), read], NAME, 6).refusal).toContain("5 paired");
});

test("a span with no thread clock on a mark refuses", () => {
  const clockless = [
    ...fineTrace().slice(0, 10),
    ...marks({ ts: 1_550_000 }, { ts: 1_551_000 }),
    readAt(2_000_000, 600_001),
  ];
  expect(traceReading(clockless, NAME, 6).refusal).toContain("carries no thread clock");
});

test("spans that begin after the read mark are not the page's list's, and are not read", () => {
  const read = traceReading(
    [
      ...fineTrace(),
      readAt(8_000_000, 600_001),
      ...marks({ ts: 9_000_000, tts: 900_000 }, { ts: 9_100_000, tts: 990_000 }),
    ],
    NAME,
    6
  );
  expect(read.refusal).toBeUndefined();
  expect(read.spans).toHaveLength(6);
  expect(read.spans.every(({ cpuMs }) => cpuMs === 0.4)).toBe(true);
});

test("traceEvents reads a bare list or a traceEvents object and refuses anything else", () => {
  const events = marks({ ts: 1, tts: 1 }, { ts: 2, tts: 2 });
  expect(traceEvents(JSON.stringify(events))).toHaveLength(2);
  expect(traceEvents(Buffer.from(JSON.stringify({ traceEvents: events })))).toHaveLength(2);
  expect(() => traceEvents("{}")).toThrow("the trace holds no list of events");
  expect(() => traceEvents("3")).toThrow("the trace holds no list of events");
});
