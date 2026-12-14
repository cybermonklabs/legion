/** Job: no browser row checks the arithmetic of the timing rows' rule (INFRA-7716 R5), so this
 *  file holds its case table: five readings, every one taken, and the median of them held to the
 *  row's bound. Each row below is one case, with the verdict and the median that case must come
 *  to. */
import { expect, test } from "bun:test";

import {
  judgeMedian,
  judgeSameLoad,
  type Load,
  sampleLine,
  takeEvery,
} from "../agent-workspace-timing-stats";

/** The bound of the ordinary wake, which the single-bound cases are read against. */
const BOUND_MS = 500;
/** Every timed row takes five readings. */
const FIVE = 5;
/** The Agents row's two bounds, which one load is judged on together. */
const BOUNDS: Load = { longestTaskMs: 150, paintMs: 100 };

/** Five loads from their `[paintMs, longestTaskMs]` pairs, in the order they were taken. */
function loads(...pairs: [number, number][]): Load[] {
  return pairs.map(([paintMs, longestTaskMs]) => ({ longestTaskMs, paintMs }));
}

// A row that took no reading has nothing to judge, so it must never read as a pass.
test("no readings at all is UNKNOWN, never a pass", () => {
  expect(() => judgeMedian("ordinary-wake", [], FIVE, BOUND_MS)).toThrow(/^UNKNOWN/);
  expect(() => judgeSameLoad("agents-600", [], FIVE, BOUNDS)).toThrow(/^UNKNOWN/);
});

// A row that stopped short has a median of the wrong sample, which is no median of five.
test("three readings of the five a row judges is UNKNOWN", () => {
  expect(() => judgeMedian("ordinary-wake", [80, 95, 110], FIVE, BOUND_MS)).toThrow(
    /^UNKNOWN: ordinary-wake took 3 readings of the 5/
  );
  expect(() =>
    judgeSameLoad("agents-600", loads([60, 40], [60, 40], [60, 40]), FIVE, BOUNDS)
  ).toThrow(/^UNKNOWN: agents-600 took 3 readings of the 5/);
});

// The same guard on the other side: a sixth reading is a sample of six, not of the five judged.
test("six readings of the five a row judges is UNKNOWN", () => {
  expect(() => judgeMedian("ordinary-wake", [80, 95, 110, 90, 105, 99], FIVE, BOUND_MS)).toThrow(
    /^UNKNOWN: ordinary-wake took 6 readings of the 5/
  );
});

test("five fast readings pass, at a median of 95, every one kept in the order taken", () => {
  const verdict = judgeMedian("ordinary-wake", [80, 95, 110, 90, 105], FIVE, BOUND_MS);
  expect(verdict.inside).toBe(true);
  expect(verdict.median).toBe(95);
  expect(verdict.readings).toEqual([80, 95, 110, 90, 105]);
  expect(verdict.sorted).toEqual([80, 90, 95, 105, 110]);
});

// The shape c-timing-row plants: the first reading untouched, every later one slowed past the
// bound. The walk this rule replaced stopped at the first reading and passed it.
test("one fast reading among four slow ones fails, at a median of 1020", () => {
  const verdict = judgeMedian("ordinary-wake", [80, 1020, 1050, 1010, 1040], FIVE, BOUND_MS);
  expect(verdict.inside).toBe(false);
  expect(verdict.median).toBe(1020);
});

test("two slow readings of five pass, at a median of 100", () => {
  const verdict = judgeMedian("ordinary-wake", [80, 90, 100, 620, 650], FIVE, BOUND_MS);
  expect(verdict.inside).toBe(true);
  expect(verdict.median).toBe(100);
});

test("three slow readings of five fail, at a median of 510", () => {
  const verdict = judgeMedian("ordinary-wake", [80, 90, 510, 520, 530], FIVE, BOUND_MS);
  expect(verdict.inside).toBe(false);
  expect(verdict.median).toBe(510);
});

// The bound is a ceiling the median must be under, so a median that reaches it fails.
test("a median equal to the bound fails, at a median of 500", () => {
  const verdict = judgeMedian("ordinary-wake", [80, 90, 500, 510, 520], FIVE, BOUND_MS);
  expect(verdict.inside).toBe(false);
  expect(verdict.median).toBe(500);
});

test("five loads inside both bounds pass, at a median score of 0.62", () => {
  const verdict = judgeSameLoad(
    "agents-600",
    loads([62, 48], [57, 0], [70, 60], [55, 57], [90, 113]),
    FIVE,
    BOUNDS
  );
  expect(verdict.inside).toBe(true);
  expect(verdict.median).toBe(0.62);
  expect(verdict.sorted).toEqual(loads([55, 57], [57, 0], [62, 48], [70, 60], [90, 113]));
});

test("one clean load and four that paint slowly fail, at a median score of 6.2", () => {
  const verdict = judgeSameLoad(
    "agents-600",
    loads([60, 40], [610, 40], [620, 40], [630, 40], [640, 40]),
    FIVE,
    BOUNDS
  );
  expect(verdict.inside).toBe(false);
  expect(verdict.median).toBe(6.2);
});

// The trap a separate median of each bound falls into: the paints' median is 60 ms and the
// tasks' median 40 ms, both inside, yet four of the five loads are over one bound or the other
// and only one load was inside both.
test("two loads slow to paint and two that hold the thread fail together, at a median score of 1.2", () => {
  const taken = loads([120, 40], [60, 180], [60, 40], [120, 40], [60, 180]);
  const verdict = judgeSameLoad("agents-600", taken, FIVE, BOUNDS);
  expect(verdict.inside).toBe(false);
  expect(verdict.median).toBe(1.2);
  // The marginal medians the trap would have passed on, read off the same five loads.
  expect(
    judgeMedian(
      "paint",
      taken.map((load) => load.paintMs),
      FIVE,
      100
    ).inside
  ).toBe(true);
  expect(
    judgeMedian(
      "task",
      taken.map((load) => load.longestTaskMs),
      FIVE,
      150
    ).inside
  ).toBe(true);
});

test("the summary line names every reading in order and sorted, the median and the verdict", () => {
  expect(judgeMedian("worst-wake", [1101.4, 980.6, 1250, 870.2, 1190], FIVE, 1_200).summary).toBe(
    "TIMING worst-wake summary rule=p50<1200 taken=1101,981,1250,870,1190 " +
      "sorted=870,981,1101,1190,1250 p50=1101 verdict=pass"
  );
  expect(
    judgeSameLoad("agents-600", loads([62, 48], [57, 0], [70, 60], [55, 57], [190, 113]), FIVE, {
      longestTaskMs: 150,
      paintMs: 100,
    }).summary
  ).toBe(
    "TIMING agents-600 summary rule=p50(max(paintMs/100,longestTaskMs/150))<1 " +
      "taken=0.62(paintMs=62,longestTaskMs=48),0.57(paintMs=57,longestTaskMs=0)," +
      "0.70(paintMs=70,longestTaskMs=60),0.55(paintMs=55,longestTaskMs=57)," +
      "1.90(paintMs=190,longestTaskMs=113) " +
      "sorted=0.55(paintMs=55,longestTaskMs=57),0.57(paintMs=57,longestTaskMs=0)," +
      "0.62(paintMs=62,longestTaskMs=48),0.70(paintMs=70,longestTaskMs=60)," +
      "1.90(paintMs=190,longestTaskMs=113) " +
      "p50=0.62(paintMs=62,longestTaskMs=48) verdict=pass"
  );
});

test("a reading's line names its row, its place in the sample and each figure in whole ms", () => {
  expect(
    sampleLine("ordinary-wake", 1, FIVE, {
      totalMs: 92.4,
      resubscribeMs: 40,
      replayMs: null,
      renderMs: 31.6,
    })
  ).toBe("TIMING ordinary-wake sample=1/5 totalMs=92 resubscribeMs=40 replayMs=null renderMs=32");
});

// No reading ends the sample: a first reading far inside the bound is followed by the other
// four all the same, each handed its own number, in order.
test("every reading of the sample is taken, in order, however fast the first one is", async () => {
  const asked: number[] = [];
  const taken = await takeEvery(FIVE, async (sample) => {
    asked.push(sample);
    return sample === 1 ? 1 : 1_000;
  });
  expect(asked).toEqual([1, 2, 3, 4, 5]);
  expect(taken).toEqual([1, 1_000, 1_000, 1_000, 1_000]);
});
