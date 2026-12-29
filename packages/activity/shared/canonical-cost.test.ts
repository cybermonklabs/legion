import { expect, test } from "bun:test";
import { canonicalCost } from "./canonical-cost";

test.each([
  [0.0000005, "0.000001", 1n],
  [-0.0000005, "-0.000001", -1n],
  [-4.0000005, "-4.000001", -4_000_001n],
  [0.000001, undefined, 1n],
  [2.5, "2.5", 2_500_000n],
  [-0.00000049, "0", 0n],
  [8_589_934_591.999999, undefined, 8_589_934_591_999_999n],
] as const)("canonicalizes %s dollars in integer micro-dollars", (usd, exact, micros) => {
  expect(canonicalCost(usd, exact)).toEqual({
    micros,
    displayed: Number(micros) / 1_000_000,
    reason: null,
  });
});

test("keeps the numeric display when exact text disagrees with it", () => {
  expect(canonicalCost(4, "8")).toMatchObject({ displayed: 4, micros: null });
  expect(canonicalCost(4, "4").micros).toBe(4_000_000n);
});

test("rejects an invalid exact decimal before applying the precision limit", () => {
  const usd = 8_589_934_592;
  const limit = canonicalCost(usd, "8589934592");
  const invalid = canonicalCost(usd, "8589934592.0000001");
  expect(limit).toMatchObject({ displayed: usd, micros: null });
  expect(invalid).toMatchObject({ displayed: usd, micros: null });
  expect(invalid.reason).not.toBe(limit.reason);
  expect(canonicalCost(-usd).reason).toBe(limit.reason);
});
