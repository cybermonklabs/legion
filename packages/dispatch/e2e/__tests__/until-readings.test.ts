/** `untilReadings` of `e2e/issue-page-load.ts`, the rule by which Row 7 of
 *  `e2e/issue-page-load.e2e.ts` reads its loads: a load that gives no reading is made again, up to
 *  `LOADS` more loads in all, and the row fails unless `LOADS` loads give a reading. Each case makes
 *  its loads with a fake load maker, which hands out the loads of a list in order and throws on a
 *  load past its end. */
import { expect, test } from "bun:test";

import { LOADS, untilReadings } from "../issue-page-load";

/** A fake load: its place among the loads made, from 1, and whether it gives a reading. */
interface FakeLoad {
  readonly n: number;
  readonly reading: boolean;
}

/** A load maker whose nth load gives a reading where `readings[n - 1]` is true, and the count of
 *  the loads it made. */
function fakeLoads(readings: readonly boolean[]): {
  readonly load: () => Promise<FakeLoad>;
  readonly made: () => number;
} {
  let made = 0;
  return {
    load: async () => {
      const reading = readings[made];
      if (reading === undefined) {
        throw new Error(`load ${made + 1} was made, past the ${readings.length} the case holds`);
      }
      made += 1;
      return { n: made, reading };
    },
    made: () => made,
  };
}

/** The test of a reading that each case hands `untilReadings`. */
function reads(load: FakeLoad): boolean {
  return load.reading;
}

const R = true;
const NONE = false;

test("five loads that each give a reading are the five readings, and no other load is made", async () => {
  const fake = fakeLoads([R, R, R, R, R, R, R]);
  const { failure, loads, readings } = await untilReadings(fake.load, reads);
  expect(fake.made()).toBe(LOADS);
  expect(loads.map(({ load, reading }) => [load.n, reading])).toEqual([
    [1, R],
    [2, R],
    [3, R],
    [4, R],
    [5, R],
  ]);
  expect(readings.map((load) => load.n)).toEqual([1, 2, 3, 4, 5]);
  expect(failure).toBeNull();
});

test("each load that gives no reading makes one more load, and the readings handed back are the readings alone, in order", async () => {
  const fake = fakeLoads([R, NONE, R, NONE, NONE, R, R, R, R, R]);
  const { failure, loads, readings } = await untilReadings(fake.load, reads);
  expect(fake.made()).toBe(LOADS + 3);
  expect(loads.map(({ load, reading }) => [load.n, reading])).toEqual([
    [1, R],
    [2, NONE],
    [3, R],
    [4, NONE],
    [5, NONE],
    [6, R],
    [7, R],
    [8, R],
  ]);
  expect(readings.map((load) => load.n)).toEqual([1, 3, 6, 7, 8]);
  expect(failure).toBeNull();
});

test("five loads with no reading in ten leave five readings at the tenth load, and the row reads them", async () => {
  const fake = fakeLoads([NONE, R, NONE, R, NONE, R, NONE, R, NONE, R, R]);
  const { failure, loads, readings } = await untilReadings(fake.load, reads);
  expect(fake.made()).toBe(2 * LOADS);
  expect(loads.filter(({ reading }) => !reading).map(({ load }) => load.n)).toEqual([
    1, 3, 5, 7, 9,
  ]);
  expect(readings.map((load) => load.n)).toEqual([2, 4, 6, 8, 10]);
  expect(failure).toBeNull();
});

test("six loads with no reading in ten end the loads at the tenth with four readings, and the row fails", async () => {
  const fake = fakeLoads([R, NONE, NONE, R, NONE, NONE, R, NONE, NONE, R, R, R]);
  const { failure, loads, readings } = await untilReadings(fake.load, reads);
  expect(fake.made()).toBe(2 * LOADS);
  expect(loads.map(({ load, reading }) => [load.n, reading])).toEqual([
    [1, R],
    [2, NONE],
    [3, NONE],
    [4, R],
    [5, NONE],
    [6, NONE],
    [7, R],
    [8, NONE],
    [9, NONE],
    [10, R],
  ]);
  expect(readings.map((load) => load.n)).toEqual([1, 4, 7, 10]);
  expect(failure).toBe(`4 of 10 loads gave a reading, and the row needs ${LOADS}`);
});
