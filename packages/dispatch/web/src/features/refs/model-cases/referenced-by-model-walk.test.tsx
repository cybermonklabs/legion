import { afterEach, beforeEach, expect, jest, test } from "bun:test";

import { described, SETUPS, walk } from "../referenced-by-model-fixture";
import { MOUNTED } from "../referenced-by-model-list-fixture";

const SEED = 7284;
const LENGTH = 10;
const SETUPS_PER_TEST = 16;

beforeEach(() => {
  jest.useFakeTimers();
});

afterEach(() => {
  jest.useRealTimers();
});

for (let start = 0; start < SETUPS.length; start += SETUPS_PER_TEST) {
  const setups = SETUPS.slice(start, start + SETUPS_PER_TEST);
  const seed = SEED + start;
  test(`a seeded walk through the mounted list (seed ${seed}, one walk of ${LENGTH} events from each setup from ${setups[0]?.name} to ${setups.at(-1)?.name}) holds the model's invariants after each event`, async () => {
    const walked = await walk(MOUNTED, setups, seed, setups.length, LENGTH);
    expect(described(walked.failures)).toBe("");
    expect(walked.steps).toBe(setups.length * LENGTH);
  });
}
