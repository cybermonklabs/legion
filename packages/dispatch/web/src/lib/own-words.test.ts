import { expect, test } from "bun:test";
import { ownWords } from "./own-words";

test("the reader's own words are the lines that are not a quote's", () => {
  const box = "Flip. One thing I can't read here:\n\n> go with B per the train?\n>\n> Keep\n\n";
  expect(ownWords(box).trim()).toBe("Flip. One thing I can't read here:");
  expect(ownWords("> Should it ship?\n\n").trim()).toBe("");
  expect(ownWords("   > quoted\n    > typed").trim()).toBe("> typed");
  expect(ownWords("5 > 3, so yes").trim()).toBe("5 > 3, so yes");
});
