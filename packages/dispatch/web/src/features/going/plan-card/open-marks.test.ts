import { expect, test } from "bun:test";

import { closeOpenMarks } from "./open-marks";

test.each([
  ["about **how the column order is", "about **how the column order is**"],
  ["a *word", "a *word*"],
  ["the `go test", "the `go test`"],
  ["it was ~~gone", "it was ~~gone~~"],
  ["**bold and *both", "**bold and *both***"],
  ["about **", "about "],
  ["done **twice** and *once*", "done **twice** and *once*"],
  ["snake_case_name stays", "snake_case_name stays"],
  ["* a bullet\n* another", "* a bullet\n* another"],
  ["a `code with ** inside", "a `code with ** inside`"],
  ["2 * 3 is six", "2 * 3 is six"],
  ["2*3 is six", "2*3 is six"],
  ["```\nfence with **", "```\nfence with **"],
  ["first **open\n\nsecond", "first **open\n\nsecond"],
])("%j reads %j", (words, shown) => {
  expect(closeOpenMarks(words)).toBe(shown);
});
