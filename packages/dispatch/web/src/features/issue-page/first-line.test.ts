import { expect, test } from "bun:test";

import { firstLineOf } from "./first-line";

/**
 * A text's first line (`firstLineOf`) depends on the text and the word it opens with alone, so it
 * is worked out once for each pair. A place that cuts a line to its width asks it for the same
 * words again to cut them, the Contents list asks it of each entry's words twice and again each
 * time its box or its names change, and a chip asks it of the same target's line in every row
 * that cites that target.
 */

const TEXT = "Every node is whole. The rest of the words follow it.";

test("a text's first line is worked out once however many places ask it, and a word it opens with is part of the question", () => {
  const first = firstLineOf(TEXT);
  expect(first).toEqual({ cut: true, line: "Every node is whole.", sentence: true });
  expect(firstLineOf(TEXT), "a second ask worked the line out again").toBe(first);
  // The same words as another string, as a place that builds them afresh asks.
  expect(firstLineOf(`${TEXT.slice(0, 10)}${TEXT.slice(10)}`)).toBe(first);

  const opened = firstLineOf(TEXT, "CORE-1");
  expect(opened, "the answer for a text with no opening word was given for one with it").not.toBe(
    first
  );
  expect(opened.line).toBe("CORE-1 Every node is whole.");
  expect(firstLineOf(TEXT, "CORE-1")).toBe(opened);
});

// The answers are kept to a bound, so a page that asks for more forgets them all and reads again:
// the answer is the same, only worked out anew.
test("a line asked again after the page has asked for more than it keeps is the same line", () => {
  const first = firstLineOf("Kept.");
  for (let at = 0; at < 9_000; at += 1) firstLineOf(`A text to push the first out, number ${at}.`);
  expect(firstLineOf("Kept.")).toEqual(first);
});
