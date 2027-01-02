import { expect, test } from "bun:test";
import { decodeProjectRecord, encodeProjectRecord, fitted } from "../native/project-record";

const BOUND = 65_536;

function decoded(text: string) {
  const record = decodeProjectRecord(text);
  if (record === "lost") throw new Error("the record is lost");
  return record;
}

const filled = (bytes: number) => {
  const empty = '{"losses":[],"extra":""}';
  return `${empty.slice(0, -2)}${"x".repeat(bytes - empty.length)}"}`;
};

test("codec C1: project records retain unknown fields and loss extensions", () => {
  const text =
    '{"future":{"words":[1,2]},"losses":[{"project":"ACME","since":1,"until":2,"word":"kept"}]}';
  expect(JSON.parse(encodeProjectRecord(decoded(text)))).toEqual(JSON.parse(text));
});

test.each([
  "{",
  "null",
  "[]",
  "{}",
  '{"losses":{}}',
  '{"losses":[{"since":"wrong"}]}',
  '{"losses":[{"since":1,"project":2}]}',
  '{"losses":[{"since":1,"until":"2"}]}',
])("codec C2: the unreadable record %s counts as lost", (text) => {
  expect(decodeProjectRecord(text)).toBe("lost");
});

test("codec C3: a record at the byte bound is accepted and one byte over is refused", () => {
  const record = decoded(filled(BOUND));
  expect(new TextEncoder().encode(encodeProjectRecord(record))).toHaveLength(BOUND);
  expect(decodeProjectRecord(filled(BOUND + 1))).toBe("lost");
  expect(fitted({ ...record, extra: `${record["extra"]}x` })).not.toHaveProperty("extra");
});

test("codec C4: a record above the bound gives up ended losses, then names, then unknown fields", () => {
  const open = [
    { project: "ACME", since: 7 },
    { project: "OPS", since: 5 },
  ];
  const ended = Array.from({ length: 2_000 }, (_, at) => ({
    project: `P${at}`,
    since: at,
    until: at + 1,
  }));
  const many = Array.from({ length: 3_000 }, (_, at) => ({ project: `P${at}`, since: 9 + at }));
  expect(fitted({ losses: open, word: 1 })).toEqual({ losses: open, word: 1 });
  expect(fitted({ losses: [...ended, ...open], word: 1 })).toEqual({ losses: open, word: 1 });
  expect(fitted({ losses: [...many, ...open], word: 1 })).toEqual({
    losses: [{ since: 5 }],
    word: 1,
  });
  expect(fitted({ ...decoded(filled(BOUND)), losses: open })).toEqual({ losses: [{ since: 5 }] });
});

test("codec C5: a record above the bound keeps each open word, or the earliest time of one", () => {
  const closed = Array.from({ length: 3_000 }, (_, at) => ({ id: `c${at}`, closedAt: at }));
  const open = (length: number) =>
    Array.from({ length }, (_, at) => ({ id: `o${at}`, project: "ACME", since: 9 + at }));
  const losses = [{ project: "OPS", since: 50 }];
  const words = open(2);
  expect(fitted({ losses, words: [...closed, ...words] })).toEqual({
    losses: [{ since: 50 }],
    words,
  });
  expect(fitted({ losses, words: open(3_000) })).toEqual({ losses: [{ since: 9 }] });
});
