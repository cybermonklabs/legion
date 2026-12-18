import { describe, expect, test } from "bun:test";
import { COMMIT_ID, COMMIT_ID_FORMATS, COMMIT_ID_HEX, COMMIT_ID_PREFIX_HEX } from "./commit-id";

const SHA1_ID = "4b825dc642cb6eb9a060e54bf8d69288fbee4904";
const SHA256_ID = "6ef19b41225c5369f1c104d45d8d85efa9b057b53b14b4b9b939dd74decc5321";

describe("COMMIT_ID", () => {
  test.each([
    ["a 40-digit id", SHA1_ID],
    ["a 64-digit id", SHA256_ID],
  ])("takes %s", (_, id) => {
    expect(COMMIT_ID.test(id)).toBe(true);
  });

  test.each([
    ["39 digits", "a".repeat(39)],
    ["41 digits", "a".repeat(41)],
    ["63 digits", "a".repeat(63)],
    ["65 digits", "a".repeat(65)],
    ["upper case", SHA1_ID.toUpperCase()],
    ["a g", `g${SHA1_ID.slice(1)}`],
    ["a trailing newline", `${SHA256_ID}\n`],
    ["the empty string", ""],
  ])("refuses %s", (_, id) => {
    expect(COMMIT_ID.test(id)).toBe(false);
  });

  test("takes an id of each format's length", () => {
    for (const { name, hexLength } of COMMIT_ID_FORMATS) {
      expect(COMMIT_ID.test("a".repeat(hexLength)), name).toBe(true);
    }
  });
});

describe("COMMIT_ID_HEX", () => {
  test("captures all 64 digits of a sentence that ends in one", () => {
    const sentence = new RegExp(`^head (${COMMIT_ID_HEX})\\.$`);
    expect(sentence.exec(`head ${SHA256_ID}.`)?.[1]).toBe(SHA256_ID);
  });

  test("unanchored, takes all of a 64-digit id inside a text, not its first 40 digits", () => {
    const inText = new RegExp(COMMIT_ID_HEX);
    expect(inText.exec(`Last reviewed commit: ${SHA256_ID} (merged)`)?.[0]).toBe(SHA256_ID);
    expect(inText.exec(`Last reviewed commit: ${SHA1_ID} (merged)`)?.[0]).toBe(SHA1_ID);
  });
});

describe("COMMIT_ID_PREFIX_HEX", () => {
  const prefix = new RegExp(`^${COMMIT_ID_PREFIX_HEX}$`);

  test.each([
    ["7 digits", "a".repeat(7)],
    ["64 digits", SHA256_ID],
  ])("anchored, takes %s", (_, id) => {
    expect(prefix.test(id)).toBe(true);
  });

  test.each([
    ["6 digits", "a".repeat(6)],
    ["65 digits", "a".repeat(65)],
  ])("anchored, refuses %s", (_, id) => {
    expect(prefix.test(id)).toBe(false);
  });
});
