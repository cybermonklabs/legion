import { expect, test } from "bun:test";

import { ordinalEnding } from "./legion-block";

test("an ordinal ends as English ends it", () => {
  const ordinals = [1, 2, 3, 4, 11, 12, 13, 21, 22, 23, 72, 101, 111, 112].map(
    (place) => `${place}${ordinalEnding(place)}`
  );
  expect(ordinals).toEqual([
    "1st",
    "2nd",
    "3rd",
    "4th",
    "11th",
    "12th",
    "13th",
    "21st",
    "22nd",
    "23rd",
    "72nd",
    "101st",
    "111th",
    "112th",
  ]);
});
