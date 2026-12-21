import { describe, expect, test } from "bun:test";
import { decide, percentileDiffInterval } from "./bootstrap";

const baseline = [91, 94, 96, 99, 100, 101, 103, 107, 109, 113];
const second = [90, 95, 97, 98, 101, 102, 104, 106, 108, 112];

describe("felt-speed bootstrap", () => {
  for (const p of [0.5, 0.9]) {
    test(`p${p * 100}: two draws from the same distribution include zero`, () => {
      const interval = percentileDiffInterval(second, baseline, p, 10_000, 1152);
      expect(interval.lo).toBeLessThan(0);
      expect(interval.hi).toBeGreaterThan(0);
    });

    test(`p${p * 100}: catches a 150 ms shift`, () => {
      const delayed = second.map((duration) => duration + 150);
      expect(percentileDiffInterval(delayed, baseline, p, 10_000, 1152).lo).toBeGreaterThan(100);
    });
  }

  test("returns the first sample's percentile minus the second's", () => {
    expect(percentileDiffInterval([5], [11], 0.9, undefined, 7)).toEqual({ lo: -6, hi: -6 });
  });

  test("repeat runs with the same seed give the same interval", () => {
    expect(percentileDiffInterval(second, baseline, 0.9, 100, 42)).toEqual(
      percentileDiffInterval(second, baseline, 0.9, 100, 42)
    );
  });

  test("will not classify an empty or non-finite measurement", () => {
    expect(() => percentileDiffInterval([], baseline, 0.5, 100, 1)).toThrow();
    expect(() => percentileDiffInterval([Number.NaN], baseline, 0.5, 100, 1)).toThrow();
  });

  test("uses the upper bound for pass and strictly above the floor for failure", () => {
    expect(decide({ lo: -10, hi: 4 }, { lo: -6, hi: 4 }, 4)).toBe("passed");
    expect(decide({ lo: 5, hi: 15 }, { lo: -6, hi: 4 }, 4)).toBe("failed");
    expect(decide({ lo: 4, hi: 6 }, { lo: -6, hi: 4 }, 4)).toBe("undecided");
  });
});
