import { afterEach, expect, jest, test } from "bun:test";
import {
  definedPeriods,
  definePeriod,
  defineSchedule,
  isPeriodInert,
  resetPeriodsForTests,
  setPeriodForTests,
} from "./periods";

afterEach(resetPeriodsForTests);

test("a registered period reads its injected value, and its production default again after the reset", () => {
  jest.useFakeTimers();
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
  jest.useFakeTimers();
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
  jest.useFakeTimers();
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

test("unoverridden periods and schedule slots stay past the row's end on the real clock", () => {
  const inertMs = 100_000_000;
  const period = definePeriod(crypto.randomUUID(), 80);
  const longer = definePeriod(crypto.randomUUID(), inertMs + 1);
  const schedule = defineSchedule(crypto.randomUUID(), [0, 30, 80]);

  expect(period()).toBe(inertMs);
  expect(isPeriodInert(period)).toBe(true);
  expect(longer()).toBe(inertMs + 1);
  expect(schedule()).toEqual([inertMs, inertMs + 30, inertMs + 80]);
  expect(period.defaultMs).toBe(80);
  expect(schedule.defaults).toEqual([0, 30, 80]);
  expect(definedPeriods()).toContainEqual({
    name: period.periodName,
    kind: "period",
    defaultValue: 80,
  });
  expect(definedPeriods()).toContainEqual({
    name: schedule.periodName,
    kind: "schedule",
    defaultValue: [0, 30, 80],
  });
  expect(period.reached(80)).toBe(false);
  expect(period.reached(inertMs)).toBe(true);
  expect(period.exceeded(inertMs)).toBe(false);
  expect(period.exceeded(inertMs + 1)).toBe(true);

  setPeriodForTests(period.periodName, 0);
  setPeriodForTests(schedule.periodName, [0, 1]);
  expect(period()).toBe(0);
  expect(isPeriodInert(period)).toBe(false);
  expect(schedule()).toEqual([0, 1]);
  resetPeriodsForTests();
  expect(period()).toBe(inertMs);
  expect(schedule()).toEqual([inertMs, inertMs + 30, inertMs + 80]);

  jest.useFakeTimers();
  expect(period()).toBe(80);
  expect(isPeriodInert(period)).toBe(false);
  expect(schedule()).toBe(schedule.defaults);
  expect(period.reached(80)).toBe(true);
  expect(period.exceeded(81)).toBe(true);
});

test("a comparison-only period keeps its production threshold on the real clock", () => {
  const age = definePeriod(crypto.randomUUID(), 80, { inertOnRealClock: false });
  expect(age()).toBe(80);
  expect(isPeriodInert(age)).toBe(false);
  expect(age.reached(80)).toBe(true);
  expect(age.exceeded(80)).toBe(false);
  setPeriodForTests(age.periodName, 10);
  expect(age()).toBe(10);
  expect(age.reached(10)).toBe(true);
  expect(age.exceeded(11)).toBe(true);
});
