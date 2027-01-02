import { expect, test } from "bun:test";
import vectors from "../fixtures/envoy-native/fanout.json";
import numbers from "../fixtures/envoy-native/fanout-numbers.json";
import * as copy from "./envoy-native-copy";
import * as fanout from "./envoy-native-fanout";
import { numberRange } from "./envoy-native-forms";

const codecs = {
  FanoutRow: [fanout.decodeFanoutRow, fanout.encodeFanoutRow],
  FanoutPlace: [fanout.decodeFanoutPlace, fanout.encodeFanoutPlace],
  FanoutOwner: [fanout.decodeFanoutOwner, fanout.encodeFanoutOwner],
  FanoutBehind: [fanout.decodeFanoutBehind, fanout.encodeFanoutBehind],
  FanoutSign: [fanout.decodeFanoutSign, fanout.encodeFanoutSign],
  FanoutLoss: [fanout.decodeFanoutLoss, fanout.encodeFanoutLoss],
  FanoutQuestion: [fanout.decodeFanoutQuestion, fanout.encodeFanoutQuestion],
  FanoutAnswer: [fanout.decodeFanoutAnswer, fanout.encodeFanoutAnswer],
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
  return (text) => copy.encodeCopyBody(kind as copy.CopyKind, copy.decodeCopyBody(kind, text));
}

test("copy bodies read and write in the form that their kind gives", () => {
  for (const { kind, text } of vectors.bodies.valid) expect(bodyCodec(kind)(text)).toBe(text);
  for (const { kind, text } of vectors.bodies.refused)
    expect(() => bodyCodec(kind)(text), `${kind} ${text}`).toThrow();
});

test("a gap entry with a reason that fan-out does not list is read, and never written", () => {
  const longest = Math.max(...vectors.unlisted_gap_reasons.map((text) => text.length));
  expect(longest).toBe(copy.FANOUT_GAP_MAX_BYTES);
  for (const text of vectors.unlisted_gap_reasons) {
    const gap = copy.decodeFanoutGap(text);
    expect(gap.reason, text).toBe(JSON.parse(text).reason);
    expect(() => copy.encodeFanoutGap(gap as never), text).toThrow();
  }
});

test("a place whose began is absent or malformed is read without it, and never written", () => {
  const { place, read } = vectors.unknown_began;
  const { began, ...rest } = fanout.decodeFanoutPlace(place);
  expect(began).toBeDefined();
  expect(read.length).toBeGreaterThan(0);
  for (const text of read) {
    const decoded = fanout.decodeFanoutPlace(text);
    expect(decoded, text).toStrictEqual(rest);
    expect(() => fanout.encodeFanoutPlace(decoded), text).toThrow("began is missing or malformed");
  }
  expect(() =>
    fanout.encodeFanoutPlace({ ...rest, began: { log_id: "bad id", log_seq: 3n } })
  ).toThrow("began is missing or malformed");
});

test("copy headers read and write the shared values", () => {
  for (const lines of vectors.headers.valid) {
    const decoded = copy.parseCopyHeader(lines as [string, string][]);
    expect(copy.copyHeaderLines(decoded as never)).toEqual(lines as [string, string][]);
  }
  for (const lines of vectors.headers.refused)
    expect(
      () => copy.parseCopyHeader(lines as [string, string][]),
      JSON.stringify(lines)
    ).toThrow();
});

test("a copy of a kind that fan-out does not list is read by its header, and never written", () => {
  expect(vectors.unlisted_header_kinds.length).toBeGreaterThan(0);
  for (const lines of vectors.unlisted_header_kinds) {
    const header = copy.parseCopyHeader(lines as [string, string][]);
    expect(lines).toContainEqual(["Envoy-Kind", header.kind]);
    expect(() => copy.copyHeaderLines(header as never), header.kind).toThrow(
      "is no word of its list"
    );
  }
});

test("the copy header's encoder refuses the shared invalid values", () => {
  for (const vector of vectors.header_values.refused) {
    const value: Record<string, bigint | string> = {};
    for (const field of copy.COPY_HEADER_FIELDS) {
      const text = (vector as Record<string, string | undefined>)[field.name];
      if (text !== undefined)
        value[field.name] = numberRange(field) === undefined ? text : BigInt(text);
    }
    expect(() => copy.copyHeaderLines(value as never), JSON.stringify(vector)).toThrow();
  }
});

type Doc = Readonly<Record<string, unknown>>;

interface Walk {
  readonly docs: readonly Doc[];
  readonly read: (doc: Doc) => unknown;
  readonly write: (value: unknown) => unknown;
}

function at(value: unknown, path: readonly string[]): unknown {
  return path.reduce<unknown>(
    (item, key) => (item !== null && typeof item === "object" ? (item as Doc)[key] : undefined),
    value
  );
}

function put(value: unknown, path: readonly string[], item: unknown): unknown {
  const [key, ...rest] = path;
  if (key === undefined) return item;
  const copied = (Array.isArray(value) ? [...value] : { ...(value as Doc) }) as Record<
    string,
    unknown
  >;
  copied[key] = put(copied[key], rest, item);
  return copied;
}

function jsonWalk(
  bases: readonly string[],
  decode: (text: string) => unknown,
  encode: (value: unknown) => unknown
): Walk {
  return {
    docs: bases.map((text) => JSON.parse(text) as Doc),
    read: (doc) => decode(JSON.stringify(doc)),
    write: encode,
  };
}

const walks: Readonly<Record<string, Walk>> = {
  ...Object.fromEntries(
    (Object.keys(codecs) as (keyof typeof codecs)[]).map((name) => {
      const [decode, encode] = codecs[name];
      return [name, jsonWalk(vectors.forms[name].valid, decode, (v) => encode(v as never))];
    })
  ),
  CopyBody: jsonWalk(
    vectors.bodies.valid.filter(({ kind }) => kind !== "project_removed").map(({ text }) => text),
    (text) => copy.decodeCopyBody("message", text),
    (v) => copy.encodeCopyBody("message", v as never)
  ),
  RemovalBody: jsonWalk(
    vectors.bodies.valid.filter(({ kind }) => kind === "project_removed").map(({ text }) => text),
    copy.decodeRemovalBody,
    (v) => copy.encodeRemovalBody(v as never)
  ),
  CopyHeader: {
    docs: vectors.headers.valid.map((lines) => Object.fromEntries(lines)),
    read: (doc) =>
      copy.parseCopyHeader(Object.entries(doc).map(([name, value]) => [name, String(value)])),
    write: (v) => copy.copyHeaderLines(v as never),
  },
};

const ZERO_ALLOWED = [
  "CopyHeader before",
  "CopyHeader change",
  "FanoutRow copy",
  "FanoutRow change",
  "FanoutRow steps.0",
  "FanoutPlace log_seq",
  "FanoutPlace look_seq",
  "FanoutPlace look_at",
  "FanoutSign look_seq",
  "FanoutSign look_at",
  "FanoutPlace began.log_seq",
  "FanoutPlace mailbox_seq",
  "FanoutPlace named_seq",
  "FanoutPlace empty_at",
  "FanoutAnswer log_seq",
  "FanoutAnswer slice",
  "FanoutBehind log_seq",
  "FanoutBehind list_count_from",
  "FanoutBehind change",
  "FanoutBehind new_session.counts.0.count",
  "FanoutBehind new_session.counts.0.last_seq",
  "FanoutLoss through",
];

test("the number fields that hold 0 are the ones the contract names", () => {
  expect(
    numbers.numbers
      .filter((c) => c.zero)
      .map((c) => `${c.form} ${c.path.join(".")}`)
      .sort()
  ).toEqual([...ZERO_ALLOWED].sort());
});

for (const c of numbers.numbers) {
  const docPath = c.header === undefined ? c.path : [c.header];
  const stored = (text: string) => (c.kind === "int" ? Number(text) : text);
  const held = (text: string) => (c.kind === "int" ? Number(text) : BigInt(text));
  test(`${c.form} ${c.path.join(".")} holds ${c.zero ? 0 : 1} to ${c.most} and nothing past`, () => {
    const walk = walks[c.form];
    if (walk === undefined) throw new Error(`no codec reads ${c.form}`);
    const docs = walk.docs.filter((doc) => at(doc, docPath) !== undefined);
    const decode = (doc: Doc, text: string) =>
      at(walk.read(put(doc, docPath, stored(text)) as Doc), c.path);
    const encode = (doc: Doc, text: string) => walk.write(put(walk.read(doc), c.path, held(text)));
    const holds = (doc: Doc, text: string) => {
      try {
        if (decode(doc, text) !== held(text)) return false;
        encode(doc, text);
        return true;
      } catch {
        return false;
      }
    };
    const doc = docs.find((d) => holds(d, "1"));
    if (doc === undefined) throw new Error("no valid vector holds the field with 1");
    for (const text of ["1", c.most]) {
      expect(decode(doc, text), `read ${text}`).toBe(held(text));
      expect(() => encode(doc, text), `write ${text}`).not.toThrow();
    }
    if (c.read_optional) expect(decode(doc, c.past), `read ${c.past}`).toBeUndefined();
    else expect(() => decode(doc, c.past), `read ${c.past}`).toThrow();
    expect(() => encode(doc, c.past), `write ${c.past}`).toThrow();
    if (c.zero) {
      expect(
        docs.some((d) => holds(d, "0")),
        "read and write 0"
      ).toBe(true);
      return;
    }
    for (const d of docs) {
      expect(() => decode(d, "0"), `read 0 into ${JSON.stringify(d)}`).toThrow();
      expect(() => encode(d, "0"), `write 0 from ${JSON.stringify(d)}`).toThrow();
    }
  });
}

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
