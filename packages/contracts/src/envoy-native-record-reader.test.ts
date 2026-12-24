import { expect, test } from "bun:test";
import { RecordReader } from "./envoy-native-record-reader";
import { textBytes } from "./envoy-native-text";
import { refusalOf } from "./envoy-native-vectors.test-support";

test("a body's bytes read as its text", () => {
  const text = '{"title":"café — 😀"}';
  expect(RecordReader.parse("record", textBytes(text)).text("title", 32)).toBe("café — 😀");
  expect(RecordReader.parse("record", text).text("title", 32)).toBe("café — 😀");
});

test("bytes that are not UTF-8, and a string holding a lone surrogate, are refused as not UTF-8", () => {
  for (const body of [
    Uint8Array.of(0x7b, 0x22, 0x61, 0x22, 0x3a, 0x22, 0xff, 0x22, 0x7d),
    Uint8Array.of(0x7b, 0x22, 0x61, 0x22, 0x3a, 0x22, 0xed, 0xa0, 0x80, 0x22, 0x7d),
    '{"a":"\ud800"}',
    "\udc00{}",
  ]) {
    expect(refusalOf(() => RecordReader.parse("record", body))).toBe("record: not UTF-8");
  }
});

test("a body's bound counts its UTF-8 bytes", () => {
  const text = '{"a":"é"}';
  for (const body of [text, textBytes(text)]) {
    expect(RecordReader.parse("record", body, 10).text("a", 2)).toBe("é");
    expect(refusalOf(() => RecordReader.parse("record", body, 9))).toBe(
      "record: an encoding longer than 9 bytes"
    );
  }
});
