import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { decodeCatchupGap } from "./envoy-native-frames";
import {
  decodeRoleReceiptAnswer,
  encodeRoleReceiptAnswer,
  roleReceiptRefusalEndsHold,
} from "./envoy-native-receipts";
import { textBytes } from "./envoy-native-text";
import { type VectorSplice, vectorBody } from "./envoy-native-vectors.test-support";

const fixture = JSON.parse(
  readFileSync(path.join(import.meta.dir, "../fixtures/envoy-native/receipts.json"), "utf8")
) as {
  answers: {
    name: string;
    answer: string;
    context?: { receipt_seq: number; project_position: number };
    decoded?: Record<string, string | number>;
    hold?: "ends" | "keeps";
    unknown_reason?: true;
    refused?: true;
    splice?: VectorSplice;
  }[];
};

test("the shared receipt fixture holds its rows", () => {
  expect(fixture.answers.length).toBeGreaterThanOrEqual(44);
});

describe("decodeRoleReceiptAnswer", () => {
  for (const vector of fixture.answers) {
    test(`${vector.name} is ${vector.refused ? "refused" : `a ${vector.decoded?.outcome}`}`, () => {
      const answer = decodeRoleReceiptAnswer(vectorBody(vector.answer, vector.splice));
      if (vector.refused) {
        expect(answer).toBeUndefined();
        return;
      }
      expect(answer).toBeDefined();
      if (answer === undefined) return;
      expect(decodeRoleReceiptAnswer(textBytes(vector.answer))).toEqual(answer);
      const decoded = Object.fromEntries(
        Object.entries(answer).map(([key, value]) => [
          key,
          typeof value === "bigint" ? Number(value) : value,
        ])
      );
      expect(decoded).toEqual(vector.decoded as Record<string, string | number>);
      if (answer.outcome === "refused") {
        expect(vector.hold).toBe(roleReceiptRefusalEndsHold(answer.reason) ? "ends" : "keeps");
      } else {
        expect(vector.hold).toBeUndefined();
      }
      if (vector.unknown_reason) return;
      expect(encodeRoleReceiptAnswer(answer)).toBe(vector.answer);
    });
  }

  test("the encoder refuses a reason it does not know", () => {
    const unknown = fixture.answers.filter((vector) => vector.unknown_reason);
    expect(unknown.length).toBeGreaterThan(0);
    for (const vector of unknown) {
      const answer = decodeRoleReceiptAnswer(vector.answer);
      expect(answer?.outcome).toBe("refused");
      if (answer === undefined) continue;
      let written: string | undefined;
      expect(() => {
        written = encodeRoleReceiptAnswer(answer);
      }).toThrow();
      expect(written).toBeUndefined();
    }
  });

  test("a success keeps the project's position, never the receipt's sequence, and a refusal names none", () => {
    for (const vector of fixture.answers) {
      if (vector.context === undefined) continue;
      const answer = decodeRoleReceiptAnswer(vector.answer);
      if (answer?.outcome === "success") {
        expect(Number(answer.position)).toBe(vector.context.project_position);
      }
      if (answer?.outcome === "refused") {
        expect(answer).not.toHaveProperty("position");
        expect(vector.context.receipt_seq).toBeLessThan(vector.context.project_position);
      }
    }
  });
});

describe("JSON nested past encoding/json's 10000 levels", () => {
  const nest = (depth: number) => `${"[".repeat(depth)}${"]".repeat(depth)}`;
  const answer = (depth: number) =>
    `{"protocol":1,"outcome":"success","receipt_seq":1,"position":1,"x":${nest(depth)}}`;
  const gap = (depth: number) => `{"kind":"lost","first_seq":1,"x":${nest(depth)}}`;
  test("an answer whose unknown member nests 9999 deep is read, and 10000 deep is refused", () => {
    expect(decodeRoleReceiptAnswer(answer(9999))).toEqual({
      outcome: "success",
      receipt_seq: 1n,
      position: 1n,
    });
    expect(decodeRoleReceiptAnswer(answer(10000))).toBeUndefined();
  });
  test("a catch-up gap whose unknown member nests 9999 deep is read, and 10000 deep is refused", () => {
    expect(decodeCatchupGap(gap(9999))).toEqual({ kind: "lost", first_seq: 1n });
    expect(decodeCatchupGap(gap(10000))).toBeUndefined();
  });
});

describe("the depth readNativeJson measures", () => {
  const answer = (x: string) =>
    `{"protocol":1,"outcome":"success","receipt_seq":1,"position":1,"x":${x}}`;
  test("an answer whose unknown member nests 100000 deep is refused", () => {
    expect(
      decodeRoleReceiptAnswer(answer(`${"[".repeat(100000)}${"]".repeat(100000)}`))
    ).toBeUndefined();
  });
  test("an answer whose string holds 10001 brackets after an escaped quote is read", () => {
    expect(decodeRoleReceiptAnswer(answer(`"\\"${"[{".repeat(10001)}\\\\"`))).toEqual({
      outcome: "success",
      receipt_seq: 1n,
      position: 1n,
    });
  });
});
