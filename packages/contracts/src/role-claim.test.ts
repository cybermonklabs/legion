import { describe, expect, test } from "bun:test";
import type { z } from "zod";
import vectors from "../fixtures/role-claim.json";
import { RoleClaimAnswerSchema, RoleClaimRequestSchema } from "./role-claim";

type Vector = {
  readonly name: string;
  readonly json: string;
  readonly decoded?: unknown;
  readonly refused?: boolean;
};

const shapes: readonly [string, readonly Vector[], z.ZodType][] = [
  ["request", vectors.requests, RoleClaimRequestSchema],
  ["answer", vectors.answers, RoleClaimAnswerSchema],
];

for (const [kind, rows, schema] of shapes) {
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
        const read = schema.safeParse(JSON.parse(row.json));
        if (row.refused === true) {
          expect(read.success).toBe(false);
          return;
        }
        expect(read.error).toBeUndefined();
        expect(read.data).toStrictEqual(row.decoded);
      });
    }
  });
}
