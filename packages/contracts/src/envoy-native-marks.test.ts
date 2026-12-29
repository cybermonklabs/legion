import { describe, expect, test } from "bun:test";
import vectors from "../fixtures/envoy-native/marks.json";
import { utf8Bytes } from "./dispatch-text-rules";
import {
  ANSWER_MAX_BYTES,
  type Answer,
  COMPLETE_MAX_BYTES,
  type Complete,
  completeKey,
  decodeAnswer,
  decodeComplete,
  decodeMark,
  decodeProjects,
  encodeAnswer,
  encodeComplete,
  encodeMark,
  encodeProjects,
  MARK_MAX_BYTES,
  type Mark,
  mailKey,
  markKey,
  PROJECTS_MAX_BYTES,
  type Projects,
  parseMarkKey,
  projectsKey,
  rolesKey,
} from "./envoy-native-marks";
import { refusalOf } from "./envoy-native-vectors.test-support";

interface Codec {
  readonly max: number;
  readonly decode: (body: string) => unknown;
  readonly encode: (value: never) => string;
}

const CODECS: Record<keyof typeof vectors.types, Codec> = {
  Mark: { max: MARK_MAX_BYTES, decode: decodeMark, encode: (value: Mark) => encodeMark(value) },
  Complete: {
    max: COMPLETE_MAX_BYTES,
    decode: decodeComplete,
    encode: (value: Complete) => encodeComplete(value),
  },
  Answer: {
    max: ANSWER_MAX_BYTES,
    decode: decodeAnswer,
    encode: (value: Answer) => encodeAnswer(value),
  },
  Projects: {
    max: PROJECTS_MAX_BYTES,
    decode: decodeProjects,
    encode: (value: Projects) => encodeProjects(value),
  },
};

describe.each(Object.entries(CODECS))("%s", (type, codec) => {
  const { valid, refused } = vectors.types[type as keyof typeof vectors.types];

  test.each(valid.map((row) => [row.name, row] as const))("%s", (_, row) => {
    expect(codec.decode(row.encoded)).toEqual(row.decoded);
    expect(codec.encode(row.decoded as never)).toBe(row.encoded);
    expect(utf8Bytes(row.encoded)).toBeLessThanOrEqual(codec.max);
  });

  test("its largest value is as long as its bound", () => {
    const largest = valid.filter((row) => "bytes" in row);
    expect(largest.map((row) => utf8Bytes(row.encoded))).toEqual([codec.max]);
    expect(largest.map((row) => (row as { bytes?: number }).bytes)).toEqual([codec.max]);
  });

  test.each(refused.map((row) => [row.name, row] as const))("refuses %s", (_, row) => {
    expect(refusalOf(() => codec.decode(row.encoded))).toContain(row.names);
  });
});

describe("the keys", () => {
  const BUILD = { mark: markKey, mail: mailKey, projects: projectsKey, roles: rolesKey };

  test.each(vectors.keys.valid.map((row) => [row.key, row] as const))("%s", (key, row) => {
    const { key: _, ...parts } = row;
    expect(parseMarkKey(key)).toEqual(parts as ReturnType<typeof parseMarkKey>);
    const built =
      row.session === undefined
        ? completeKey(row.owner)
        : BUILD[row.kind as keyof typeof BUILD](row.owner, row.session);
    expect(built).toBe(key);
  });

  test.each(vectors.keys.refused)("%p is no key", (key) => {
    expect(parseMarkKey(key)).toBeUndefined();
  });

  test("a builder refuses an owner or a session that would name another key", () => {
    expect(() => markKey("a.b", "ses_a")).toThrow(TypeError);
    expect(() => mailKey("owner", "ses_a.ses_b")).toThrow(TypeError);
    expect(() => completeKey("owner.ses_a")).toThrow(TypeError);
  });
});
