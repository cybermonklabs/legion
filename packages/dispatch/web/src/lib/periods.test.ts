import { afterEach, expect, test } from "bun:test";
import {
  definedPeriods,
  definePeriod,
  defineSchedule,
  resetPeriodsForTests,
  setPeriodForTests,
} from "./periods";

afterEach(resetPeriodsForTests);

test("a registered period reads its injected value, and its production default again after the reset", () => {
  const name = crypto.randomUUID();
  const period = definePeriod(name, 80);
  expect(period.periodName).toBe(name);
  expect(period.defaultMs).toBe(80);
  expect(period()).toBe(80);
  setPeriodForTests(period.periodName, 0);
  expect(period()).toBe(0);
  resetPeriodsForTests();
  expect(period()).toBe(80);
});

test("reached and exceeded keep their boundaries: reached answers past at exactly the value, exceeded one millisecond after it", () => {
  const period = definePeriod(crypto.randomUUID(), 80);
  setPeriodForTests(period.periodName, 10);
  expect(period.reached(9)).toBe(false);
  expect(period.reached(10)).toBe(true);
  expect(period.exceeded(10)).toBe(false);
  expect(period.exceeded(11)).toBe(true);
});

test("a registered schedule reads its injected slots and restores its defaults", () => {
  const schedule = defineSchedule(crypto.randomUUID(), [0, 30, 80]);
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
  const period = definePeriod(crypto.randomUUID(), 80);
  const schedule = defineSchedule(crypto.randomUUID(), [0, 80]);
  expect(() => setPeriodForTests("registry-test-unknown", 1)).toThrow("Unknown period");
  expect(() => setPeriodForTests(period.periodName, [1])).toThrow(TypeError);
  expect(() => setPeriodForTests(schedule.periodName, 1)).toThrow(TypeError);
  expect(() => definePeriod(period.periodName, 80)).toThrow(
    `Period already registered: ${period.periodName}`
  );
  expect(() => defineSchedule(schedule.periodName, [80])).toThrow(
    `Period already registered: ${schedule.periodName}`
  );
  expect(() => defineSchedule(period.periodName, [80])).toThrow(
    `Period already registered: ${period.periodName}`
  );
  expect(period()).toBe(80);
  expect(schedule()).toEqual([0, 80]);
});
