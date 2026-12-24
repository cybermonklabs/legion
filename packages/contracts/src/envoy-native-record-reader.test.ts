import { expect, test } from "bun:test";
import { RecordReader } from "./envoy-native-record-reader";
import { textBytes } from "./envoy-native-text";
import { refusalOf } from "./envoy-native-vectors.test-support";

// The reader every record decoder of src/envoy-native-*.ts shares; the shared vectors of
// fixtures/envoy-native/ hold each decoder to it, and these hold the reader's own rules on a body.

test("a body's bytes read as its text", () => {
  const text = '{"title":"café — 😀"}';
  expect(RecordReader.parse("record", textBytes(text)).text("title", 32)).toBe("café — 😀");
  expect(RecordReader.parse("record", text).text("title", 32)).toBe("café — 😀");
});

// A lenient decoder would read U+FFFD for each, a text the wire never held.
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

// `{"a":"é"}` is 9 UTF-16 units and 10 UTF-8 bytes.
test("a body's bound counts its UTF-8 bytes", () => {
  const text = '{"a":"é"}';
  for (const body of [text, textBytes(text)]) {
    expect(RecordReader.parse("record", body, 10).text("a", 2)).toBe("é");
    expect(refusalOf(() => RecordReader.parse("record", body, 9))).toBe(
      "record: an encoding longer than 9 bytes"
    );
  }
});
