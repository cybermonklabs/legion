import { expect, test } from "bun:test";

import { blocksBelowHeading, holdsUnsureParagraph, UNSURE_PREFIX } from "./decision-text";

test("the blocks of a text with no reading drop a whole text's one byte order mark before the split, and a piece keeps it", () => {
  expect(blocksBelowHeading("\ufeff# Why\n\nBody", undefined, { wholeText: true })).toEqual([
    "Body",
  ]);
  expect(blocksBelowHeading("\ufeff# Why\n\nBody", undefined, { wholeText: false })).toEqual([
    "\ufeff# Why",
    "Body",
  ]);
});

test("whether words with no reading hold their Unsure: paragraph agrees with the blocks the tab marks unsure", () => {
  const read = (text: string, wholeText: boolean) => ({
    holds: holdsUnsureParagraph(undefined, text, { wholeText }),
    marked: blocksBelowHeading(text, undefined, { wholeText }).some((block) =>
      block.startsWith(UNSURE_PREFIX)
    ),
  });
  expect(read("Keep it.\n\n\ufeffUnsure: maybe", false)).toEqual({ holds: false, marked: false });
  expect(read("Keep it.\n\n\ufeffUnsure: maybe", true)).toEqual({ holds: false, marked: false });
  expect(read("\ufeffUnsure: maybe", false)).toEqual({ holds: false, marked: false });
  expect(read("\ufeffUnsure: maybe", true)).toEqual({ holds: true, marked: true });
});
