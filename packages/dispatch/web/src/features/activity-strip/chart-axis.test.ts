import { expect, test } from "bun:test";

import { chartAxis, chartTicks } from "./chart-axis";

const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
const DAY = 24 * HOUR;
const NOW = Date.parse("2026-12-30T05:39:00.000Z");

function windowOf(firstHoursAgo: number, lastHoursAgo: number, amber = false) {
  return { amber, first: NOW - firstHoursAgo * HOUR, last: NOW - lastHoursAgo * HOUR, now: NOW };
}

test("a short quiet time before now folds nothing, and now sits at the left with the first step near the right", () => {
  const axis = chartAxis(windowOf(10, 1), false);
  expect(axis.fold).toBe(false);
  expect(axis.x(NOW)).toBe(0);
  expect(axis.x(NOW + HOUR)).toBe(0);
  expect(axis.x(axis.first)).toBe(1);
  expect(axis.x(NOW - 10 * HOUR)).toBeGreaterThan(0.95);
  expect(axis.x(NOW - 10 * HOUR)).toBeLessThan(1);
  expect(axis.share).toBeCloseTo(axis.gap / (NOW - axis.first));
  expect(axis.x(axis.last)).toBeCloseTo(axis.share);
});

test("a quiet time longer than 35 % of the active span and than 2 h folds into 13 % of the width, 20 % when narrow", () => {
  const wide = chartAxis(windowOf(30, 20, true), false);
  expect(wide.fold).toBe(true);
  expect(wide.amber).toBe(true);
  expect(wide.share).toBe(0.13);
  expect(wide.x(NOW)).toBe(0);
  expect(wide.x(wide.last)).toBeCloseTo(0.13);
  expect(wide.x(NOW - 10 * HOUR)).toBeCloseTo(((10 * HOUR) / wide.gap) * 0.13);
  expect(wide.x(NOW - 30 * HOUR)).toBeGreaterThan(0.95);
  const narrow = chartAxis(windowOf(30, 20), true);
  expect(narrow.share).toBe(0.2);
  expect(narrow.x(narrow.last)).toBeCloseTo(0.2);
});

test("the fold needs the quiet time to pass both 2 h and 35 % of the active span", () => {
  expect(chartAxis(windowOf(3, 2.5), false).fold).toBe(true);
  expect(chartAxis(windowOf(2.5, 1.9), false).fold).toBe(false);
  expect(chartAxis(windowOf(100, 30), false).fold).toBe(true);
  expect(chartAxis(windowOf(100, 25), false).fold).toBe(false);
});

test("a window with no span reads the 8 days before now", () => {
  const axis = chartAxis({ amber: false, first: NOW, last: NOW, now: NOW }, false);
  expect(axis.fold).toBe(false);
  expect(axis.last).toBe(NOW);
  expect(axis.first).toBeCloseTo(NOW - 8 * DAY * 1.03);
});

test("ticks keep out of the now zone and the fold, fall inside the strip, and read UTC days and clocks", () => {
  const open = chartTicks(chartAxis(windowOf(10, 0.1), false), false);
  expect(open.now).toBe("now");
  expect(open.fold).toBeNull();
  expect(open.ticks.length).toBeGreaterThan(2);
  for (const tick of open.ticks) {
    expect(tick.x).toBeGreaterThanOrEqual(0.06);
    expect(tick.x).toBeLessThanOrEqual(0.96);
    expect(tick.at % HOUR).toBe(0);
    expect(tick.label).toMatch(/^(\d{1,2} [A-Z][a-z]{2}|\d{2}:\d{2})$/);
  }
  const folded = chartAxis(windowOf(65, 55), false);
  const foldedTicks = chartTicks(folded, false);
  expect(foldedTicks.ticks.length).toBeGreaterThan(0);
  for (const tick of foldedTicks.ticks) {
    expect(tick.x).toBeGreaterThanOrEqual(folded.share + 0.04);
    expect(tick.at).toBeLessThan(folded.last);
  }
  const narrow = chartTicks(chartAxis(windowOf(10, 0.1), true), true);
  expect(narrow.ticks.length).toBeLessThanOrEqual(4);
  for (const tick of narrow.ticks) {
    expect(tick.x).toBeGreaterThanOrEqual(0.2);
    expect(tick.x).toBeLessThanOrEqual(0.9);
  }
  const narrowFold = chartAxis(windowOf(65, 55), true);
  for (const tick of chartTicks(narrowFold, true).ticks) {
    expect(tick.x).toBeGreaterThanOrEqual(narrowFold.share + 0.1);
  }
});

test("ticks over days read the UTC day, and the newest hourly tick of a long window carries its day", () => {
  const days = chartTicks(chartAxis(windowOf(8 * 24, 0.1), false), false);
  expect(days.ticks.length).toBeGreaterThan(0);
  for (const tick of days.ticks) {
    expect(tick.at % DAY).toBe(0);
    expect(tick.label).toBe(
      `${new Date(tick.at).getUTCDate()} ${new Intl.DateTimeFormat("en", { month: "short", timeZone: "UTC" }).format(tick.at)}`
    );
  }
  const hours = chartTicks(chartAxis(windowOf(30, 0.1), false), false).ticks;
  const newest = hours[0];
  expect(newest?.label).toMatch(/^\d{1,2} [A-Z][a-z]{2}( \d{2}:\d{2})?$/);
  expect(
    hours.slice(1).every((tick) => /^\d{2}:\d{2}$|^\d{1,2} [A-Z][a-z]{2}$/.test(tick.label))
  ).toBe(true);
});

test("the fold label names the quiet time in hours, without the word when narrow", () => {
  expect(chartTicks(chartAxis(windowOf(65, 55, true), false), false).fold).toBe("55 h quiet");
  expect(chartTicks(chartAxis(windowOf(65, 55, true), true), true).fold).toBe("55 h");
});

test("on a 455 px strip the fold label drops the word quiet to fit after now, and no tick reaches now or the label", () => {
  const axis = chartAxis(windowOf(7, 6, true), false);
  const strip = chartTicks(axis, false, 455);
  expect(strip.fold).toBe("6 h");
  expect(strip.ticks.length).toBeGreaterThan(1);
  const labelEnd = 26 + 8 + "6 h".length * 7;
  for (const tick of strip.ticks) {
    expect(tick.x * 455 - (tick.label.length * 7) / 2).toBeGreaterThan(labelEnd);
    expect(tick.x * 455 + (tick.label.length * 7) / 2).toBeLessThanOrEqual(455 + 4);
  }
  expect(chartTicks(axis, false, 900).fold).toBe("6 h quiet");
  expect(chartTicks(axis, false, 200).fold).toBeNull();
  expect(chartTicks(axis, false).fold).toBe("6 h quiet");
  expect(chartTicks(chartAxis(windowOf(7, 6, true), true), true, 294).fold).toBe("6 h");
});

test("on a narrow strip with no fold, ticks keep clear of now", () => {
  for (const px of [200, 300, 455]) {
    const strip = chartTicks(chartAxis(windowOf(10, 0.1), false), false, px);
    expect(strip.fold).toBeNull();
    expect(strip.ticks.length).toBeGreaterThan(0);
    for (const tick of strip.ticks) {
      expect(tick.x * px - (tick.label.length * 7) / 2).toBeGreaterThanOrEqual(34);
    }
  }
});
