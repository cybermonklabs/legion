import { expect, test } from "bun:test";

import afterCtrlWheel from "./__fixtures__/datazoom-after-ctrl-wheel.json";
import afterDispatchAction from "./__fixtures__/datazoom-after-dispatch-action.json";
import afterSliderDrag from "./__fixtures__/datazoom-after-slider-drag.json";
import beforePaint from "./__fixtures__/datazoom-before-paint.json";
import initial from "./__fixtures__/datazoom-initial.json";
import { shownRange, stepRange, type TimeRange, zoomHolds } from "./zoom";

// The five envelopes under `__fixtures__/` are what ECharts 6.1.0's `instance.getOption()` answered
// on the Delivery timeline over the e2e seed's day, 2024-06-01 (`e2e/delivery-seed.ts`), captured
// from a running `bun run dispatch:local` before `zoom.ts` was written. `undefined` has no JSON
// literal, so each is `{ captured, echarts, isUndefined, option }`, and a row reads the option as
// the page would have: `undefined` where `isUndefined` is true.

/** The answer `getOption()` gave when the envelope was captured. */
function answered(envelope: { isUndefined: boolean; option: unknown }): unknown {
  return envelope.isUndefined ? undefined : envelope.option;
}

const HOUR = 3_600_000;
const DAY_START = Date.parse("2024-06-01T00:00:00Z");

/** The range of the seed's day from hour `from` to hour `to`. */
function hours(from: number, to: number): TimeRange {
  return { start: DAY_START + from * HOUR, end: DAY_START + to * HOUR };
}

/** The window the timeline was handed for those fixtures: the whole day. */
const day = hours(0, 24);

test("shownRange returns bounds for datazoom-before-paint.json", () => {
  expect(beforePaint.echarts).toBe("6.1.0");
  expect(beforePaint.isUndefined).toBe(true);
  expect(shownRange(answered(beforePaint), day)).toEqual(day);
});

test("shownRange reads full day from datazoom-initial.json", () => {
  expect(shownRange(answered(initial), day)).toEqual(day);
});

test("shownRange reads narrowed window from datazoom-after-slider-drag.json", () => {
  // The end handle dragged down a quarter of the plot: the day's first 18 hours.
  expect(shownRange(answered(afterSliderDrag), day)).toEqual(hours(0, 18));
});

test("shownRange reads zoomed window from datazoom-after-ctrl-wheel.json", () => {
  // One ctrl+wheel turn at the plot's middle: the option names the times the range ended at.
  const shown = shownRange(answered(afterCtrlWheel), day);
  expect(shown).toEqual({ start: 1717205639625, end: 1717280770060 });
  expect(shown.start).toBeGreaterThan(day.start);
  expect(shown.end).toBeLessThan(day.end);
});

test("shownRange reads exact timestamps from datazoom-after-dispatch-action.json", () => {
  expect(shownRange(answered(afterDispatchAction), day)).toEqual(hours(6, 18));
});

test("shownRange returns bounds for an option ECharts has not drawn, or one with no dataZoom entry", () => {
  expect(shownRange(undefined, day)).toEqual(day);
  expect(shownRange(null, day)).toEqual(day);
  expect(shownRange({}, day)).toEqual(day);
  expect(shownRange({ dataZoom: [] }, day)).toEqual(day);
  expect(shownRange({ dataZoom: "none" }, day)).toEqual(day);
  expect(shownRange({ dataZoom: [null] }, day)).toEqual(day);
});

test("shownRange interpolates start/end percentages when startValue/endValue are omitted", () => {
  expect(shownRange({ dataZoom: [{ start: 25, end: 75 }] }, day)).toEqual(hours(6, 18));
  expect(shownRange({ dataZoom: [{ start: 25, end: 75, startValue: 3 }] }, day)).toEqual(
    hours(6, 18)
  );
  // An end that is not a number reads as the range's own end.
  expect(shownRange({ dataZoom: [{ start: 50 }] }, day)).toEqual(hours(12, 24));
  expect(shownRange({ dataZoom: [{ end: Number.NaN, start: 25 }] }, day)).toEqual(hours(6, 24));
});

const t = DAY_START + 9 * HOUR;

test("Zoom in halves the span about its midpoint", () => {
  expect(stepRange(day, day, "in")).toEqual(hours(6, 18));
  expect(stepRange(hours(6, 18), day, "in")).toEqual(hours(9, 15));
});

test("Zoom in from a 60 s range gives 30 s, below the wheel's floor", () => {
  const minute = { start: t, end: t + 60_000 };
  expect(stepRange(minute, day, "in")).toEqual({ start: t + 15_000, end: t + 45_000 });
});

test("Zoom in is live at a span of 1 ms, and one press brings the handles together", () => {
  const shown = { start: t, end: t + 1 };
  expect(zoomHolds(shown, day).in).toBe(false);
  expect(stepRange(shown, day, "in")).toEqual({ start: t, end: t });
});

test("Zoom in is held only at no span", () => {
  const met = { start: t, end: t };
  expect(stepRange(met, day, "in")).toEqual(met);
  expect(zoomHolds(met, day).in).toBe(true);
  expect(zoomHolds({ start: t, end: t + 1 }, day).in).toBe(false);
  expect(zoomHolds({ start: t, end: t + 2 }, day).in).toBe(false);
});

test("Zoom in rounds an odd span down, in whole milliseconds", () => {
  expect(stepRange({ start: t, end: t + 5 }, day, "in")).toEqual({ start: t + 1, end: t + 3 });
  expect(stepRange({ start: t + 0.4, end: t + 10.4 }, day, "in")).toEqual({
    start: t + 2,
    end: t + 7,
  });
});

test("Zoom out doubles the span about its midpoint", () => {
  expect(stepRange(hours(9, 15), day, "out")).toEqual(hours(6, 18));
  expect(stepRange(hours(6, 18), day, "out")).toEqual(hours(0, 24));
});

test("Zoom out shifts inside the bounds and clamps to them", () => {
  expect(stepRange(hours(0, 6), day, "out")).toEqual(hours(0, 12));
  expect(stepRange(hours(18, 24), day, "out")).toEqual(hours(12, 24));
  expect(stepRange(hours(6, 24), day, "out")).toEqual(day);
});

test("Zoom out widens a span under 1 ms to 2 ms about it", () => {
  expect(stepRange({ start: t, end: t }, day, "out")).toEqual({ start: t - 1, end: t + 1 });
});

test("Earlier and Later shift both ends by half the span", () => {
  expect(stepRange(hours(6, 18), day, "earlier")).toEqual(hours(0, 12));
  expect(stepRange(hours(6, 18), day, "later")).toEqual(hours(12, 24));
  expect(stepRange(hours(9, 15), day, "earlier")).toEqual(hours(6, 12));
  expect(stepRange(hours(9, 15), day, "later")).toEqual(hours(12, 18));
});

test("Earlier and Later stop at the bounds with the span kept", () => {
  expect(stepRange(hours(2, 14), day, "earlier")).toEqual(hours(0, 12));
  expect(stepRange(hours(10, 22), day, "later")).toEqual(hours(12, 24));
});

test("Earlier and Later shift both ends by 1 ms where half the span is under 1 ms", () => {
  expect(stepRange({ start: t, end: t }, day, "earlier")).toEqual({ start: t - 1, end: t - 1 });
  expect(stepRange({ start: t, end: t }, day, "later")).toEqual({ start: t + 1, end: t + 1 });
  expect(stepRange({ start: t, end: t + 1 }, day, "earlier")).toEqual({ start: t - 1, end: t });
});

test("a step is held at each endpoint, and live everywhere it has somewhere to go", () => {
  // Earlier at the bounds' start, Later at their end, Zoom out once the whole range is shown.
  expect(zoomHolds(hours(0, 12), day)).toEqual({
    in: false,
    out: false,
    earlier: true,
    later: false,
  });
  expect(zoomHolds(hours(12, 24), day)).toEqual({
    in: false,
    out: false,
    earlier: false,
    later: true,
  });
  expect(zoomHolds(hours(0, 6), day)).toEqual({
    in: false,
    out: false,
    earlier: true,
    later: false,
  });
  expect(stepRange(hours(0, 12), day, "earlier")).toEqual(hours(0, 12));
  expect(stepRange(hours(12, 24), day, "later")).toEqual(hours(12, 24));
  expect(stepRange(day, day, "out")).toEqual(day);
});

test("T1: with the whole range shown, Zoom out, Earlier and Later are held and Zoom in is live", () => {
  expect(zoomHolds(day, day)).toEqual({ in: false, out: true, earlier: true, later: true });
});

test("T1: where the range shown is the bounds and both are one instant, every control is held", () => {
  const met = { start: t, end: t };
  expect(zoomHolds(met, met)).toEqual({ in: true, out: true, earlier: true, later: true });
});

test("T2: with the last five days of a 28-day window shown, only Later is held", () => {
  const bounds = {
    start: Date.parse("2024-05-05T00:00:00Z"),
    end: Date.parse("2024-06-02T00:00:00Z"),
  };
  const shown = { start: bounds.end - 5 * 24 * HOUR, end: bounds.end };
  expect(zoomHolds(shown, bounds)).toEqual({ in: false, out: false, earlier: false, later: true });
  expect(stepRange(shown, bounds, "earlier")).toEqual({
    start: shown.start - 60 * HOUR,
    end: shown.end - 60 * HOUR,
  });
  // Ten days, shifted in from the end the doubled range would pass.
  expect(stepRange(shown, bounds, "out")).toEqual({
    start: bounds.end - 10 * 24 * HOUR,
    end: bounds.end,
  });
});

test("T3: from [t, t + 1 ms] Zoom in brings the handles together, and Zoom out then widens them", () => {
  const shown = { start: t, end: t + 1 };
  expect(zoomHolds(shown, day).in).toBe(false);
  const met = stepRange(shown, day, "in");
  expect(met).toEqual({ start: t, end: t });
  expect(zoomHolds(met, day).in).toBe(true);
  const widened = stepRange(met, day, "out");
  expect(widened).toEqual({ start: t - 1, end: t + 1 });
  expect(widened.end - widened.start).toBeGreaterThan(met.end - met.start);
});

test("T7: with the handles met, Zoom out and both moves are live and Zoom in is held", () => {
  const met = { start: t, end: t };
  expect(zoomHolds(met, day)).toEqual({ in: true, out: false, earlier: false, later: false });
  expect(stepRange(met, day, "out")).toEqual({ start: t - 1, end: t + 1 });
  expect(stepRange(met, day, "earlier")).toEqual({ start: t - 1, end: t - 1 });
  expect(stepRange(met, day, "later")).toEqual({ start: t + 1, end: t + 1 });
});
