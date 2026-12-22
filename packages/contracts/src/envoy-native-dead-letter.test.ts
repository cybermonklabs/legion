import { expect, test } from "bun:test";
import vectors from "../fixtures/envoy-native/dead-letter.json";
import { deadLetterIdentity, decodeDeadLetter, encodeDeadLetter } from "./envoy-native-dead-letter";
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
