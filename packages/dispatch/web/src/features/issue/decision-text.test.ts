import { beforeAll, expect, test } from "bun:test";

import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { blocksBelowHeading, holdsUnsureParagraph, UNSURE_PREFIX } from "./decision-text";

// A text with no reading is read by the one engine, which loads lazily.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

// A whole stored text, such as an ask's answer, is read past the one byte order mark it starts
// with, so the `#` right after the mark opens a heading, which is no block below the card's
// heading. A piece, such as an agent's decision's own words, keeps a U+FEFF it starts with as its
// first character, so its first block is a paragraph that opens with that character.
test("the blocks of a text with no reading drop a whole text's one byte order mark before the split, and a piece keeps it", () => {
  expect(blocksBelowHeading("\ufeff# Why\n\nBody", undefined, { wholeText: true })).toEqual([
    "Body",
  ]);
  expect(blocksBelowHeading("\ufeff# Why\n\nBody", undefined, { wholeText: false })).toEqual([
    "\ufeff# Why",
    "Body",
  ]);
});

// With no reading, the tab marks a block as the decision's doubt where it starts `Unsure:`, over
// the blocks `blocksBelowHeading` gives (`markdownBlocks` in `DecisionsPanel.tsx`), and a card
// draws the doubt its node holds only where the words hold no such paragraph
// (`holdsUnsureParagraph`). Both read the same blocks, so the doubt is drawn once. A U+FEFF that
// opens a later block is a character of the text in either extent, so that block is no doubt; one
// that opens a whole text is its byte order mark, which the server drops.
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
