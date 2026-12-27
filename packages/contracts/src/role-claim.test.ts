import { describe, expect, test } from "bun:test";
import vectors from "../fixtures/role-claim.json";
import { decodeRoleClaimAnswer, decodeRoleClaimRequest } from "./role-claim";

type Vector = {
  readonly name: string;
  readonly json: string;
  readonly decoded?: unknown;
  readonly refused?: boolean;
  /** Whether `json` is the text a writer gives the value, member for member. */
  readonly written?: boolean;
  /** Bytes that no JSON file can hold, written over the text `at` of `json`. */
  readonly splice?: { readonly at: string; readonly bytes: readonly number[] };
};

function bodyOf({ json, splice }: Vector): Uint8Array {
  const encoder = new TextEncoder();
  if (splice === undefined) return encoder.encode(json);
  const [before = "", after = ""] = json.split(splice.at);
  return Uint8Array.from([...encoder.encode(before), ...splice.bytes, ...encoder.encode(after)]);
}

const shapes: readonly [string, readonly Vector[], (body: string | Uint8Array) => unknown][] = [
  ["request", vectors.requests, decodeRoleClaimRequest],
  ["answer", vectors.answers, decodeRoleClaimAnswer],
];

for (const [kind, rows, decode] of shapes) {
  describe(`each role claim ${kind} of fixtures/role-claim.json`, () => {
    test("holds rows that decode and rows that are refused, each row one or the other", () => {
      expect(rows.some((row) => row.refused === true)).toBe(true);
      expect(rows.some((row) => row.decoded !== undefined)).toBe(true);
      for (const row of rows) {
        expect([row.name, row.refused === true]).toEqual([row.name, row.decoded === undefined]);
      }
    });

    for (const row of rows) {
      test(row.refused === true ? `refuses ${row.name}` : `decodes ${row.name}`, () => {
        const body = bodyOf(row);
        if (row.refused === true) {
          expect(() => decode(body)).toThrow();
          return;
        }
        expect(decode(body)).toStrictEqual(row.decoded);
        if (row.written === true) expect(JSON.stringify(row.decoded)).toBe(row.json);
      });
    }
  });
}

test("a role claim answer that is no JSON is refused", () => {
  expect(() => decodeRoleClaimAnswer("granted")).toThrow(SyntaxError);
});
