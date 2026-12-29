import { expect, test } from "bun:test";
import vectors from "../fixtures/envoy-native/fanout.json";
import * as fanout from "./envoy-native-fanout";
import * as copy from "./envoy-native-copy";

const codecs = {
  FanoutRow: [fanout.decodeFanoutRow, fanout.encodeFanoutRow],
  FanoutPlace: [fanout.decodeFanoutPlace, fanout.encodeFanoutPlace],
  FanoutOwner: [fanout.decodeFanoutOwner, fanout.encodeFanoutOwner],
  FanoutBehind: [fanout.decodeFanoutBehind, fanout.encodeFanoutBehind],
  FanoutSign: [fanout.decodeFanoutSign, fanout.encodeFanoutSign],
  FanoutLoss: [fanout.decodeFanoutLoss, fanout.encodeFanoutLoss],
  CopyBody: [copy.decodeCopyBody, copy.encodeCopyBody],
  FanoutGap: [copy.decodeFanoutGap, copy.encodeFanoutGap],
} as const;

for (const name of Object.keys(codecs) as (keyof typeof codecs)[]) {
  const [decode, encode] = codecs[name];
  for (const text of vectors.forms[name].valid) {
    test(`${name} encodes and decodes the shared text`, () => {
      expect(encode(decode(text) as never)).toBe(text);
    });
  }
  for (const text of vectors.forms[name].refused) {
    test(`${name} refuses ${text}`, () => expect(() => decode(text)).toThrow());
  }
}

test("copy headers read and write the shared values", () => {
  for (const lines of vectors.headers.valid) {
    const decoded = copy.parseCopyHeader(lines as [string, string][]);
    expect(copy.copyHeaderLines(decoded)).toEqual(lines as [string, string][]);
  }
  for (const lines of vectors.headers.refused)
    expect(() => copy.parseCopyHeader(lines as [string, string][])).toThrow();
});
