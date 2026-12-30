import { expect, test } from "bun:test";
import {
  ceilMs,
  emod,
  endNs,
  exactWindow,
  floorDiv,
  floorMs,
  msOfNs,
  msText,
  nsOfMs,
  OPEN,
  parseInstant,
  startNs,
} from "./time-ns";

test("formats nanoseconds exactly and projects milliseconds for display", () => {
  const epochNs = 1_700_000_000_123_456_789n;
  expect(msText(epochNs)).toBe("1700000000123.456789");
  expect(String(msOfNs(epochNs))).not.toBe("1700000000123.456789");
  expect(String(msOfNs(86_400_000_000_123n))).toBe("86400000.000123");
  expect(msText(999_750_000n)).toBe("999.75");
  expect(msText(5_000_000n)).toBe("5");
  expect(msText(-1n)).toBe("-0.000001");
});

test("parses offsets and rejects precision or instants outside the exact range", () => {
  expect(parseInstant("1970-01-01T00:00:00.999750Z")).toBe(999_750_000n);
  expect(parseInstant("1970-01-01T01:00:00.999750+01:00")).toBe(999_750_000n);
  expect(parseInstant("1969-12-31T19:00:00.000000001-05:00")).toBe(1n);
  expect(parseInstant("1970-01-01T00:00:00.9997500001Z")).toHaveProperty("missing");
  expect(parseInstant("1970-02-30T00:00:00Z")).toHaveProperty("missing");
  expect(parseInstant("2116-02-20T23:53:38.427387903Z")).toBe(4_611_686_018_427_387_903n);
  expect(parseInstant("1823-11-12T00:06:21.572612097Z")).toBe(-4_611_686_018_427_387_903n);
  const above = "2116-02-20T23:53:38.427387904Z";
  const below = "1823-11-12T00:06:21.572612096Z";
  expect(parseInstant(above)).toEqual({
    missing: `instant ${above} is outside the supported range`,
  });
  expect(parseInstant(below)).toEqual({
    missing: `instant ${below} is outside the supported range`,
  });
  expect(exactWindow(0, above)).toHaveProperty("missing");
  expect(exactWindow(below, 0)).toHaveProperty("missing");
});

test("keeps open sentinels out of instants and explicit windows", () => {
  expect(nsOfMs(999)).toBe(999_000_000n);
  expect(() => nsOfMs(999.75)).toThrow(TypeError);
  expect(endNs(Infinity)).toBe(OPEN);
  expect(endNs(Number.MAX_SAFE_INTEGER)).toBe(OPEN);
  expect(startNs(-Infinity)).toBe(-OPEN);
  for (const sentinel of [Infinity, -Infinity, Number.MAX_SAFE_INTEGER]) {
    expect(() => nsOfMs(sentinel)).toThrow(TypeError);
    expect(exactWindow(sentinel, 0)).toHaveProperty("missing");
    expect(exactWindow(0, sentinel)).toHaveProperty("missing");
  }
  expect(() => startNs(Infinity)).toThrow(TypeError);
  expect(() => endNs(-Infinity)).toThrow(TypeError);
});

test("rounds lower and upper SQL bounds on both sides of the epoch", () => {
  expect(emod(-1n, 3n)).toBe(2n);
  expect(floorDiv(-1n, 3n)).toBe(-1n);
  expect(floorMs(-1n)).toBe(-1);
  expect(ceilMs(-1n)).toBe(0);
  expect(floorMs(999_750_000n)).toBe(999);
  expect(ceilMs(1_000_250_000n)).toBe(1001);
  expect(ceilMs(1_000_000_000n)).toBe(1000);
});

test("includes the left bound and excludes the right bound at nanosecond precision", () => {
  const window = exactWindow("1970-01-01T00:00:00.99975Z", "1970-01-01T00:00:01.00025Z");
  if ("missing" in window) throw new Error(window.missing);
  const { fromNs, toNs } = window;
  const points = [999_749_000n, 999_750_000n, 1_000_000_000n, 1_000_249_000n, 1_000_250_000n];
  expect(points.map((point) => fromNs <= point && point < toNs)).toEqual([
    false,
    true,
    true,
    true,
    false,
  ]);
  const intervals = [
    [0n, 999_750_000n],
    [999_750_000n, 1_000_250_000n],
    [1_000_250_000n, 2_000_000_000n],
  ] as const;
  expect(intervals.map(([start, end]) => start < toNs && fromNs < end)).toEqual([
    false,
    true,
    false,
  ]);
  expect(exactWindow(1000, 1000)).toHaveProperty("missing");
  const overprecise = "1970-01-01T00:00:00.0000000001Z";
  expect(exactWindow(overprecise, 1000)).toEqual({
    missing: `window bound ${overprecise} has more than nanosecond precision`,
  });
});

test("keeps a whole-millisecond point just below a fractional upper bound", () => {
  const window = exactWindow("1970-01-01T01:17:03.250000001Z", "1970-01-01T03:41:59.750000001Z");
  if ("missing" in window) throw new Error(window.missing);
  const { fromNs, toNs } = window;
  expect(floorMs(fromNs)).toBe(4_623_250);
  expect(ceilMs(toNs)).toBe(13_319_751);
  const points = [4_623_250, 4_623_251, 13_319_750, 13_319_751];
  expect(points.map(nsOfMs).map((point) => fromNs <= point && point < toNs)).toEqual([
    false,
    true,
    true,
    false,
  ]);
  expect(points.map((point) => ceilMs(fromNs) <= point && point < ceilMs(toNs))).toEqual([
    false,
    true,
    true,
    false,
  ]);
});
