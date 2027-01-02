import { expect, test } from "bun:test";

import { blockWords } from "./block-words";

test("a block is named by its first 480 characters, and never by half of a reference", () => {
  const reference = "dispatch://CORE-1/spec#b-store";
  const whole = "😀".repeat(480);
  expect(blockWords(whole)).toBe(whole);
  expect(blockWords(`${whole}😀`)).toBe(whole);
  const fits = `${"x".repeat(479 - reference.length)} ${reference}`;
  expect(blockWords(`${fits} and more`)).toBe(fits);
  const words = "x".repeat(470);
  expect(blockWords(`${words} ${reference} and more`)).toBe(words);
  expect(blockWords(`${words} [the store of the notices](${reference})`)).toBe(words);
  expect(blockWords(`${"x".repeat(473)} CORE-12345 and more`)).toBe("x".repeat(473));
  expect(blockWords(`${words} \`${reference}\` and more`)).toBe(words);
});
