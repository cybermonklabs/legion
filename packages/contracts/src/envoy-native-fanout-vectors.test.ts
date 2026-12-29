import { expect, test } from "bun:test";
import vectors from "../fixtures/envoy-native/fanout.json";
import * as copy from "./envoy-native-copy";
import * as fanout from "./envoy-native-fanout";
import { isStoreIdentity } from "./envoy-native-frames";

const codecs = {
  FanoutRow: [fanout.decodeFanoutRow, fanout.encodeFanoutRow],
  FanoutPlace: [fanout.decodeFanoutPlace, fanout.encodeFanoutPlace],
  FanoutOwner: [fanout.decodeFanoutOwner, fanout.encodeFanoutOwner],
  FanoutBehind: [fanout.decodeFanoutBehind, fanout.encodeFanoutBehind],
  FanoutSign: [fanout.decodeFanoutSign, fanout.encodeFanoutSign],
  FanoutLoss: [fanout.decodeFanoutLoss, fanout.encodeFanoutLoss],
  FanoutGap: [copy.decodeFanoutGap, copy.encodeFanoutGap],
} as const;

for (const name of Object.keys(codecs) as (keyof typeof codecs)[]) {
  const [decode, encode] = codecs[name];
  for (const text of vectors.forms[name].valid) {
    test(`${name} encodes and decodes ${text}`, () => {
      expect(encode(decode(text) as never)).toBe(text);
    });
  }
  for (const text of vectors.forms[name].refused) {
    test(`${name} refuses ${text}`, () => expect(() => decode(text)).toThrow());
  }
}

function bodyCodec(kind: string): (text: string) => string {
  if (kind === "project_removed")
    return (text) => copy.encodeRemovalBody(copy.decodeRemovalBody(text));
  const k = kind as copy.CopyKind;
  return (text) => copy.encodeCopyBody(k, copy.decodeCopyBody(k, text));
}

test("copy bodies read and write in the form that their kind gives", () => {
  for (const { kind, text } of vectors.bodies.valid) expect(bodyCodec(kind)(text)).toBe(text);
  for (const { kind, text } of vectors.bodies.refused)
    expect(() => bodyCodec(kind)(text), `${kind} ${text}`).toThrow();
});

test("copy headers read and write the shared values", () => {
  for (const lines of vectors.headers.valid) {
    const decoded = copy.parseCopyHeader(lines as [string, string][]);
    expect(copy.copyHeaderLines(decoded)).toEqual(lines as [string, string][]);
  }
  for (const lines of vectors.headers.refused)
    expect(
      () => copy.parseCopyHeader(lines as [string, string][]),
      JSON.stringify(lines)
    ).toThrow();
});

const NUMBER_KINDS: readonly string[] = ["seq", "uint", "time"];

test("the copy header's encoder refuses the shared invalid values", () => {
  for (const vector of vectors.header_values.refused) {
    const value: Record<string, bigint | string> = {};
    for (const field of copy.COPY_HEADER_FIELDS) {
      const text = (vector as Record<string, string | undefined>)[field.name];
      if (text !== undefined)
        value[field.name] = NUMBER_KINDS.includes(field.kind) ? BigInt(text) : text;
    }
    expect(() => copy.copyHeaderLines(value as never), JSON.stringify(vector)).toThrow();
  }
});

test("mailbox and log identities hold up to 97 bytes of the store characters", () => {
  for (const id of vectors.store_identities.valid) expect(isStoreIdentity(id)).toBe(true);
  for (const id of vectors.store_identities.refused) expect(isStoreIdentity(id)).toBe(false);
});

test("a behind mark's encoder takes its list only as one JSON object", () => {
  const mark = fanout.decodeFanoutBehind(vectors.forms.FanoutBehind.valid[0] as string);
  for (const list of vectors.behind_lists.valid)
    expect(fanout.decodeFanoutBehind(fanout.encodeFanoutBehind({ ...mark, list })).list).toBe(list);
  for (const list of vectors.behind_lists.refused)
    expect(() => fanout.encodeFanoutBehind({ ...mark, list }), list).toThrow();
});

const keys = {
  row: (v: { slice: number; session?: string }) => fanout.fanoutRowKey(v.slice, v.session ?? ""),
  behind: (v: { slice: number; session?: string }) =>
    fanout.fanoutBehindKey(v.slice, v.session ?? ""),
  place: (v: { slice: number }) => fanout.fanoutPlaceKey(v.slice),
  owner: (v: { slice: number }) => fanout.fanoutOwnerKey(v.slice),
  sign: (v: { slice: number }) => fanout.fanoutSignKey(v.slice),
  loss: (v: { store?: string }) => fanout.fanoutLossKey(v.store ?? ""),
} as const;

test("fan-out's keys name the shared keys and refuse the shared wrong ones", () => {
  for (const vector of vectors.keys.valid)
    expect(keys[vector.kind as keyof typeof keys](vector as never)).toBe(vector.key);
  for (const vector of vectors.keys.refused)
    expect(
      () => keys[vector.kind as keyof typeof keys](vector as never),
      JSON.stringify(vector)
    ).toThrow();
});
