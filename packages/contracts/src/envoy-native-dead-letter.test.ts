import { describe, expect, test } from "bun:test";
import vectors from "../fixtures/envoy-native/dead-letter.json";
import {
  type DeadLetter,
  deadLetterIdentity,
  decodeDeadLetter,
  encodeDeadLetter,
} from "./envoy-native-dead-letter";
import { textBytes } from "./envoy-native-text";
import { refusalOf, type VectorSplice, vectorBody } from "./envoy-native-vectors.test-support";

for (const row of vectors.records) {
  test(`dead letter: ${row.name}`, () => {
    const got = decodeDeadLetter(row.json);
    expect<unknown>(got).toEqual(row.record);
    expect<unknown>(decodeDeadLetter(textBytes(row.json))).toEqual(row.record);
    expect(encodeDeadLetter(got)).toBe(row.json);
    expect(deadLetterIdentity(got)).toBe(row.identity);
    const hostValue = { ...got, payload: "not retained" };
    expect(encodeDeadLetter(hostValue)).toBe(row.json);
  });
}
for (const row of vectors.invalid as {
  name: string;
  json: string;
  splice?: VectorSplice;
  reason?: string;
}[]) {
  test(`dead letter refuses ${row.name}`, () => {
    const body = vectorBody(row.json, row.splice);
    expect(refusalOf(() => decodeDeadLetter(body))).toEndWith(row.reason ?? "");
  });
}
test("inherited identities distinguish predecessor mailboxes and retain repeat identity", () => {
  const records = vectors.records.map((row) => decodeDeadLetter(row.json));
  const [first, other, repeat] = records.slice(2);
  if (first === undefined || other === undefined || repeat === undefined) {
    throw new Error("inherited dead-letter vectors are missing");
  }
  expect(deadLetterIdentity(first)).not.toBe(deadLetterIdentity(other));
  expect(deadLetterIdentity(first)).toBe(deadLetterIdentity(repeat));
});

test("a refusal without a sender is a record in each of the three forms", () => {
  const rows = vectors.records.filter((row) => !("sender_routing" in row.record));
  expect(new Set(rows.map((row) => row.record.form))).toEqual(
    new Set(["session", "role", "inherited"])
  );
  for (const row of rows) {
    const got = decodeDeadLetter(row.json);
    expect("sender_routing" in got).toBe(false);
    expect(encodeDeadLetter(got)).toBe(row.json);
  }
});

for (const form of ["session", "role", "inherited"]) {
  const base = vectors.records.find((row) => row.record.form === form)?.record;
  for (const row of vectors.reasons as {
    name: string;
    reason: DeadLetter["reason"];
    refused?: string;
  }[]) {
    test(`the ${form} form ${row.refused === undefined ? "keeps" : "refuses"} ${row.name}`, () => {
      const letter = { ...base, reason: row.reason } as DeadLetter;
      const body = JSON.stringify(letter);
      if (row.refused === undefined) {
        expect(decodeDeadLetter(body).reason).toEqual(row.reason);
        expect(decodeDeadLetter(encodeDeadLetter(letter)).reason).toEqual(row.reason);
        return;
      }
      expect(refusalOf(() => decodeDeadLetter(body))).toEndWith(row.refused);
      expect(refusalOf(() => encodeDeadLetter(letter))).toEndWith(row.refused);
    });
  }
}

const HOLDER_KEYS = ["holder", "holder_epoch"];

function vectorNamed(name: string): { record: Record<string, unknown>; identity: string } {
  const row = vectors.records.find((candidate) => candidate.name === name);
  if (row === undefined) throw new Error(`no dead-letter vector is named ${name}`);
  return { record: row.record, identity: deadLetterIdentity(decodeDeadLetter(row.json)) };
}

function without(record: Record<string, unknown> | undefined, keys: readonly string[]) {
  return Object.fromEntries(Object.entries(record ?? {}).filter(([key]) => !keys.includes(key)));
}

describe("TestRoleDeadLetterVectors", () => {
  const role = vectors.role as {
    one_copy: [string, string];
    two_copies: [string, string];
    invalid: { name: string; json: string; reason: string }[];
    recipients: { name: string; json: string; reason: string }[];
  };

  test("each role-form record carries its holder and the holder's epoch, which its identity leaves out", () => {
    const roles = vectors.records.filter((row) => row.record.form === "role");
    expect(roles.length).toBeGreaterThanOrEqual(3);
    for (const row of roles) {
      const got = decodeDeadLetter(row.json);
      if (got.form !== "role") throw new Error(`${row.name} decodes as the ${got.form} form`);
      const record: Record<string, unknown> = row.record;
      expect<unknown>({ name: row.name, holder: [got.holder, got.holder_epoch] }).toEqual({
        name: row.name,
        holder: HOLDER_KEYS.map((key) => record[key]),
      });
      expect(HOLDER_KEYS.every((key) => record[key] !== undefined)).toBe(true);
      expect(Object.keys(JSON.parse(deadLetterIdentity(got)))).toEqual([
        "mailbox_stream_id",
        "mailbox_subject",
        "mailbox_seq",
      ]);
    }
  });

  test("two records of one copy that differ only in the holder and its epoch have one identity", () => {
    const [first, second] = role.one_copy.map(vectorNamed);
    expect(without(first?.record, HOLDER_KEYS)).toEqual(without(second?.record, HOLDER_KEYS));
    expect(HOLDER_KEYS.map((key) => first?.record[key])).not.toEqual(
      HOLDER_KEYS.map((key) => second?.record[key])
    );
    expect(first?.identity).toBe(second?.identity ?? "");
  });

  test("two records at one mailbox subject and sequence under two stream identities have two identities", () => {
    const [first, second] = role.two_copies.map(vectorNamed);
    expect(without(first?.record, ["mailbox_stream_id"])).toEqual(
      without(second?.record, ["mailbox_stream_id"])
    );
    expect(first?.record.mailbox_stream_id).not.toBe(second?.record.mailbox_stream_id);
    expect(first?.identity).not.toBe(second?.identity ?? "");
  });

  for (const row of role.invalid) {
    test(`refuses ${row.name}`, () => {
      expect(refusalOf(() => decodeDeadLetter(row.json))).toEndWith(row.reason);
    });
  }

  for (const row of role.recipients) {
    test(`the decoder and the encoder refuse ${row.name}`, () => {
      expect(refusalOf(() => decodeDeadLetter(row.json))).toEndWith(row.reason);
      expect(refusalOf(() => encodeDeadLetter(JSON.parse(row.json) as DeadLetter))).toEndWith(
        row.reason
      );
    });
  }
});
