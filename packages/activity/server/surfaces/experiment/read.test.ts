import { describe, expect, test } from "bun:test";
import { perProofOf } from "./read";

const hour = 3_600_000;

describe("the agents' work and model cost for each delivered proof", () => {
  test("they divide the totals by the delivered proofs", () => {
    expect(perProofOf(4, 10 * hour, 50, true)).toEqual({ workMs: 2.5 * hour, usd: 12.5 });
  });

  test("while the delivered proofs are unknown, neither is shown", () => {
    expect(perProofOf(null, 10 * hour, 50, true)).toEqual({ workMs: null, usd: null });
  });

  test("with no delivered proof, neither is shown", () => {
    expect(perProofOf(0, 10 * hour, 50, true)).toEqual({ workMs: null, usd: null });
  });

  test("an unknown model cost leaves the cost for each proof unknown, and the work shown", () => {
    expect(perProofOf(4, 10 * hour, null, true)).toEqual({ workMs: 2.5 * hour, usd: null });
  });

  test("the cost is not shown while tool time and cost cover only part of the window", () => {
    expect(perProofOf(4, 10 * hour, 50, false)).toEqual({ workMs: 2.5 * hour, usd: null });
  });

  test("unknown agent work leaves the work for each proof unknown", () => {
    expect(perProofOf(4, null, 50, true)).toEqual({ workMs: null, usd: 12.5 });
  });

  test("the work for each proof is whole milliseconds", () => {
    expect(perProofOf(3, 10, 3, true)).toEqual({ workMs: 3, usd: 1 });
  });
});
