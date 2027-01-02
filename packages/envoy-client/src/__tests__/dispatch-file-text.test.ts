import { describe, expect, test } from "bun:test";
import { NotUtf8Error, readFileText, unstorableBytes } from "../dispatch-file-text";
import { byteRefusal, refusedBytes } from "./byte-refusal";

const bytesOf = (...parts: (string | number)[]): Uint8Array =>
  Buffer.concat(
    parts.map((part) => (typeof part === "string" ? Buffer.from(part) : Buffer.of(part)))
  );

const nul = (character: number) => refusedBytes("NUL_CHARACTER", "content", 0, character, 0);
const notUtf8 = (byte: number, character: number) =>
  refusedBytes("INVALID_UTF8", "content", byte, character, 0);

describe("unstorableBytes", () => {
  // If this test fails because it is brittle, delete it.
  test.each([
    ["a NUL before a byte that is not UTF-8", bytesOf("A", 0x00, "B", 0xff), nul(2)],
    ["a byte that is not UTF-8 before a NUL", bytesOf("A", 0xff, "B", 0x00), notUtf8(0xff, 2)],
    [
      "a byte order mark and a four-byte character before a NUL",
      bytesOf("\uFEFF😀", 0x00, 0xff),
      nul(4),
    ],
    [
      "a byte order mark and a four-byte character before a byte that is not UTF-8",
      bytesOf("\uFEFF😀", 0xfe, 0x00),
      notUtf8(0xfe, 4),
    ],
    ["a NUL that cuts a sequence short", bytesOf("A", 0xe2, 0x82, 0x00), notUtf8(0xe2, 2)],
  ])("refuses %s at the first of them", (_name, bytes, refusal) => {
    expect(byteRefusal(unstorableBytes("content", bytes)?.message ?? "", "content")).toEqual(
      refusal
    );
  });

  test("refuses nothing in UTF-8 without a NUL, a byte order mark and U+FFFD among it", () => {
    expect(unstorableBytes("content", bytesOf("\uFEFFCafé 😀 \uFFFD\n"))).toBeUndefined();
    expect(unstorableBytes("content", bytesOf())).toBeUndefined();
  });
});

describe("readFileText", () => {
  test("throws NotUtf8Error with every byte it read for bytes that are not UTF-8, and decodes UTF-8 with a NUL", () => {
    const bytes = bytesOf("A", 0x00, "B", 0xff);
    let thrown: unknown;
    try {
      readFileText("-", 1_048_576, () => bytes);
    } catch (error) {
      thrown = error;
    }
    expect(thrown).toBeInstanceOf(NotUtf8Error);
    expect((thrown as NotUtf8Error).bytes).toEqual(bytes);
    expect(readFileText("-", 1_048_576, () => bytesOf("\uFEFFA", 0x00, "B"))).toBe(
      "\uFEFFA\u0000B"
    );
  });
});
