import { describe, expect, test } from "bun:test";

import {
  comparableLines,
  isPendingPictureAddress,
  isPictureAddress,
  isSessionId,
  MAX_REFERENCE_TARGET_BYTES,
  PENDING_PICTURE_PREFIX,
  pendingPictureAddress,
  pictureCaptionText,
  referenceTargetFits,
  SESSION_ID_PATTERN,
  trimmedLines,
  utf8Bytes,
} from "./dispatch-text-rules";

describe("isSessionId", () => {
  test("accepts what the server's text.IsSessionID accepts", () => {
    for (const value of [
      "01a1058e-f14f-7684-87eb-3dc885955551",
      "abc",
      "a.b_c~d",
      "émile",
      "日本",
    ]) {
      expect(isSessionId(value)).toBe(true);
    }
  });

  // The maintainability gate on #1800 found a third reader accepting `abc[1]` and `` abc`x ``,
  // which the server and the dashboard refuse: one rule, so no reader can be looser again.
  test("refuses the characters that structure or end a reference, every separator and a control", () => {
    for (const value of [
      "",
      "abc[1]",
      "abc`x",
      "a/b",
      "a?b",
      "a#b",
      "a b",
      "a\tb",
      "a\u00a0b",
      "a\ufeffb",
      "a\u0000b",
      "a<b",
      "a>b",
      'a"b',
      "a'b",
      "a]b",
      "a|b",
    ]) {
      expect(isSessionId(value)).toBe(false);
    }
  });

  test("embeds in a larger pattern under the u flag", () => {
    const reference = new RegExp(`^agent/(${SESSION_ID_PATTERN})/artifact/([a-z0-9-]+)$`, "u");
    expect(reference.exec("agent/01a1-abc/artifact/shot-png")?.[1]).toBe("01a1-abc");
    expect(reference.test("agent/01a1[abc]/artifact/shot-png")).toBe(false);
  });
});

// A string's UTF-8 bytes as Go's `len` counts them: a multi-byte character in its bytes wherever
// it stands, a Latin-1 one ending a run past 1024 characters too (Bun 1.3's TextEncoder writes that
// one as a single NUL byte), and a lone surrogate as the three of the U+FFFD encoding writes.
test.each([
  ["", 0],
  ["ship-it", 7],
  ["é", 2],
  ["日", 3],
  ["📊", 4],
  [`${"a".repeat(2000)}é`, 2002],
  ["é".repeat(1500), 3000],
  [`${"a".repeat(1024)}é${"b".repeat(10)}`, 1036],
  ["\ud800", 3],
  ["x\udc00y", 5],
] as const)("counts the UTF-8 bytes of %p", (value, bytes) => {
  expect(utf8Bytes(value)).toBe(bytes);
});

test.each([
  ["CORE-1/", (room: number) => "é".repeat(Math.floor(room / 2)) + "x".repeat(room % 2)],
  ["CORE/", (room: number) => "日".repeat(Math.floor(room / 3)) + "x".repeat(room % 3)],
  ["CORE-1/spec#", (room: number) => `${"x".repeat(room - 2)}é`],
  ["CORE/handbook-md#", (room: number) => `${"x".repeat(room - 4)}📊`],
] as const)("bounds a target id starting %s", (prefix, runOf) => {
  const target = prefix + runOf(MAX_REFERENCE_TARGET_BYTES - prefix.length);
  expect(referenceTargetFits(target)).toBe(true);
  expect(referenceTargetFits(`${target}x`)).toBe(false);
});

describe("pictureCaptionText", () => {
  test("reads every run of whitespace as a space and keeps every other character", () => {
    expect(pictureCaptionText("shot [v2] `final`\\draft.png")).toBe("shot [v2] `final`\\draft.png");
    expect(pictureCaptionText("two\twords\r\nmore  here.png")).toBe("two words more here.png");
  });
});

describe("pending picture addresses", () => {
  test("builds and recognizes a pending address with a lowercase UUID", () => {
    const id = "01234567-89ab-4cde-8fab-0123456789ab";
    const address = pendingPictureAddress(id);
    expect(PENDING_PICTURE_PREFIX).toBe("pending-upload:");
    expect(address).toBe(`pending-upload:${id}`);
    expect(isPendingPictureAddress(address)).toBe(true);
  });

  test.each([
    "pending-upload:01234567-89Ab-4cde-8fab-0123456789ab",
    "pending-upload:01234567-89ab-4cde-0123456789ab",
    "pending-upload:01234567-89ab-4cde-8fab-0123456789ab@v1",
    "pending-upload:01234567-89ab-4cde-8fab-0123456789ab\n",
    "dispatch://LEGION-1/artifact/shot-png@v1",
    "https://example.test/shot.png",
  ])("refuses %p as a pending picture address", (address) => {
    expect(isPendingPictureAddress(address)).toBe(false);
  });
});

// The address bound, which the target id's bound and a version's digits set: an address that
// fills it is a picture's, and one past it, or one that pins no version, is none.
describe("isPictureAddress", () => {
  test("takes a Dispatch address that pins a version, up to the bounds", () => {
    expect(isPictureAddress("dispatch://LEGION-1/artifact/shot-png@v1")).toBe(true);
    expect(isPictureAddress(`dispatch://${"x".repeat(2048)}@v${"9".repeat(19)}`)).toBe(true);
  });

  test.each([
    `dispatch://${"x".repeat(2049)}@v1`,
    `dispatch://x@v${"9".repeat(20)}`,
    "dispatch://LEGION-1/artifact/shot-png",
    "dispatch://LEGION-1/artifact/shot-png@v0",
    "dispatch://LEGION-1/artifact/a b@v1",
    "pending-upload:01234567-89ab-4cde-8fab-0123456789ab",
    "https://example.test/shot.png",
  ])("refuses %p", (address) => {
    expect(isPictureAddress(address)).toBe(false);
  });
});

// The one rule the Claude Code plugin tags a streamed row by and the Agents page reads a stored
// body by, so a person's message shows once (INFRA-1026). Where the pictures stand is the
// caller's fact, which it reads off the one Markdown engine's syntax tree.
describe("comparableLines", () => {
  const picture = "![blue](dispatch://agent/s1/artifact/i3-blue96-png@v1)";

  test("takes out the pictures, trims each line and drops the empty ones", () => {
    const text = `  Look at this ${picture}  \n\n  and this  \n`;
    const start = text.indexOf(picture);
    expect(comparableLines(text, [{ start, end: start + picture.length }])).toEqual([
      "Look at this",
      "and this",
    ]);
  });

  test("leaves a line that is a bracketed word of the person's own", () => {
    const text = `[ack]\n\n${picture}`;
    expect(comparableLines(text, [{ start: 7, end: text.length }])).toEqual(["[ack]"]);
  });

  test("leaves text where no picture stands", () => {
    expect(comparableLines("![shot.png](https://example.test/shot.png)", [])).toEqual([
      "![shot.png](https://example.test/shot.png)",
    ]);
  });

  test("is the exported line step applied to the text its pictures are out of", () => {
    const text = `  Look at this ${picture}  \n\n  and this  \n`;
    const start = text.indexOf(picture);
    expect(comparableLines(text, [{ start, end: start + picture.length }])).toEqual(
      trimmedLines(text.replace(picture, ""))
    );
  });
});

// The line step both sides of the Agents page's comparison share: the body's through
// `comparableLines`, the streamed row's through `rowLines`, which strips the row's pictures its
// own way first (INFRA-1026).
describe("trimmedLines", () => {
  const address = "dispatch://agent/s1/artifact/i3-blue96-png@v1";

  test("trims each line and drops the empty ones, whatever the line endings", () => {
    expect(trimmedLines("  Look at this  \r\n\r\n\tand this\n")).toEqual([
      "Look at this",
      "and this",
    ]);
  });

  test("takes no picture out: that step is `comparableLines`'s own", () => {
    expect(trimmedLines(`Look at this ![blue](${address})`)).toEqual([
      `Look at this ![blue](${address})`,
    ]);
  });
});
