import { expect, test } from "bun:test";

import { leftOf, quietSince, stripAxis, stripMarks, stripSpans, stripTicks } from "./strip-axis";

const HOUR = 3_600_000;
const FROM = "2027-01-01T00:00:00.000Z";
const TO = "2027-01-02T00:00:00.000Z";
const axis = stripAxis({ from: FROM, to: TO }, HOUR, TO);

function bucket(index: number, subagents = 0, compactions = 0) {
  return { bucket: index, compactions, sessions: 1, subagents };
}

test("the axis ends at the observed instant when it comes before the window's end, and now sits at the left", () => {
  const early = stripAxis({ from: FROM, to: TO }, HOUR, "2027-01-01T12:00:00.000Z");
  expect(early.end).toBe(Date.parse("2027-01-01T12:00:00.000Z"));
  expect(leftOf(early, early.end)).toBe(0);
  expect(leftOf(early, early.start)).toBe(1);
  expect(leftOf(early, Date.parse(TO))).toBe(0);
});

test("consecutive buckets with the same count join into one span, and a gap or a new count starts another", () => {
  const spans = stripSpans(
    axis,
    [bucket(3, 2), bucket(0, 1), bucket(1, 1), bucket(2, 2), bucket(5, 2)],
    (one) => one.subagents
  );
  expect(spans.map(({ from, to, units }) => [from, to, units])).toEqual([
    [Date.parse(FROM), Date.parse(FROM) + 2 * HOUR, 1],
    [Date.parse(FROM) + 2 * HOUR, Date.parse(FROM) + 4 * HOUR, 2],
    [Date.parse(FROM) + 5 * HOUR, Date.parse(FROM) + 6 * HOUR, 2],
  ]);
  const newest = spans.at(-1);
  expect(newest?.left).toBeCloseTo(18 / 24);
  expect(newest?.width).toBeCloseTo(1 / 24);
});

test("a bucket with no session draws no span, and a compaction draws a mark in its bucket's middle", () => {
  const quietBucket = { bucket: 4, compactions: 2, sessions: 0, subagents: 0 };
  expect(stripSpans(axis, [quietBucket], (one) => one.subagents)).toEqual([]);
  expect(stripMarks(axis, [quietBucket])).toEqual([
    { at: Date.parse(FROM) + 4.5 * HOUR, count: 2, left: 19.5 / 24 },
  ]);
});

test("a lane is quiet from its newest step or active bucket once that is 30 minutes old", () => {
  expect(quietSince(axis, [bucket(23)])).toBeNull();
  expect(quietSince(axis, [bucket(20)])).toBe(Date.parse(FROM) + 21 * HOUR);
  expect(quietSince(axis, [bucket(20)], "2027-01-01T23:50:00.000Z")).toBeNull();
  expect(quietSince(axis, [], null)).toBe(axis.start);
});

test("ticks fall on whole local hours between the start and now, at most five of them", () => {
  const ticks = stripTicks(axis);
  expect(ticks.length).toBeGreaterThan(0);
  expect(ticks.length).toBeLessThanOrEqual(5);
  for (const tick of ticks) {
    expect(new Date(tick.at).getMinutes()).toBe(0);
    expect(tick.at).toBeGreaterThan(axis.start);
    expect(tick.at).toBeLessThan(axis.end);
    expect(tick.left).toBeCloseTo(leftOf(axis, tick.at));
  }
});
