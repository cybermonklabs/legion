import { expect, test } from "bun:test";

import { keyedByWords } from "./word-keys";

const keysOf = (choices: readonly string[]) =>
  keyedByWords(choices, (choice) => choice).map(([key]) => key);

test("items that say the same words keep keys of their own", () => {
  expect(new Set(keysOf(["Yes", "No", "Yes"])).size).toBe(3);
});

test("an item put before the others leaves each of theirs its key", () => {
  const [, ...after] = keysOf(["Maybe", "No", "Yes"]);
  expect(after).toEqual(keysOf(["No", "Yes"]));
});
