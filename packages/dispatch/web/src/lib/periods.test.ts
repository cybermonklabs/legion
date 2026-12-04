import { afterEach, expect, spyOn, test } from "bun:test";
import {
  definedPeriods,
  definePeriod,
  defineSchedule,
  resetPeriodsForTests,
  setPeriodForTests,
} from "./periods";

afterEach(resetPeriodsForTests);

test("a registered period reads its injected value, and its production default again after the reset", () => {
  const period = definePeriod("registry-test-override", 80);
  expect(period.periodName).toBe("registry-test-override");
  expect(period.defaultMs).toBe(80);
  expect(period()).toBe(80);
  setPeriodForTests(period.periodName, 0);
  expect(period()).toBe(0);
  resetPeriodsForTests();
  expect(period()).toBe(80);
});

test("reached and exceeded keep their boundaries: reached answers past at exactly the value, exceeded one millisecond after it", () => {
  const period = definePeriod("registry-test-boundary", 80);
  setPeriodForTests(period.periodName, 10);
  expect(period.reached(9, 100)).toBe(false);
  expect(period.reached(10, 100)).toBe(true);
  expect(period.exceeded(10, 100)).toBe(false);
  expect(period.exceeded(11, 100)).toBe(true);
});

test("a caller's performance.now elapsed time is compared as its own clock reads it", () => {
  const period = definePeriod("registry-test-performance", 80);
  const now = spyOn(performance, "now").mockReturnValue(100.5);
  try {
    const reference = performance.now();
    now.mockReturnValue(180);
    expect(period.reached(performance.now() - reference, reference)).toBe(false);
    now.mockReturnValue(180.5);
    expect(period.reached(performance.now() - reference, reference)).toBe(true);
    expect(period.exceeded(performance.now() - reference, reference)).toBe(false);
  } finally {
    now.mockRestore();
  }
});

test("a registered schedule reads its injected slots and restores its defaults", () => {
  const schedule = defineSchedule("registry-test-schedule", [0, 30, 80]);
  expect(schedule.defaults).toEqual([0, 30, 80]);
  setPeriodForTests(schedule.periodName, [0, 1]);
  expect(schedule()).toEqual([0, 1]);
  expect(definedPeriods()).toContainEqual({
    name: schedule.periodName,
    kind: "schedule",
    defaultValue: [0, 30, 80],
  });
  resetPeriodsForTests();
  expect(schedule()).toEqual([0, 30, 80]);
});

test("unknown names, mismatched overrides and duplicate registrations are refused", () => {
  const period = definePeriod("registry-test-numeric", 80);
  const schedule = defineSchedule("registry-test-delays", [0, 80]);
  expect(() => setPeriodForTests("registry-test-unknown", 1)).toThrow("Unknown period");
  expect(() => setPeriodForTests(period.periodName, [1])).toThrow(TypeError);
  expect(() => setPeriodForTests(schedule.periodName, 1)).toThrow(TypeError);
  expect(() => definePeriod(period.periodName, 80)).toThrow("already registered");
  expect(() => defineSchedule(period.periodName, [80])).toThrow("already registered");
  expect(period()).toBe(80);
  expect(schedule()).toEqual([0, 80]);
});
