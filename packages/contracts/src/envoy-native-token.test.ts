import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { decodeTokenAnswer, encodeTokenAnswer, tokenAnswerContextId } from "./envoy-native-token";

// fixtures/envoy-native/token-answer.json, which the Go twin runs too
// (packages/envoy/listenerwire/native/token_answer_vectors_test.go), so the two codecs of a token
// answer cannot drift apart. A vector with `sid` names the context id the answer gives that
// session, which is the id fixtures/envoy-native/context.json gives the same session, scope,
// read_only and projects.
const fixtures = path.join(import.meta.dir, "../fixtures/envoy-native");

const { answers } = JSON.parse(readFileSync(path.join(fixtures, "token-answer.json"), "utf8")) as {
  answers: {
    name: string;
    answer: string;
    decoded?: {
      admission_profile: string;
      admission_profile_version: string;
      scope: string;
      read_only: boolean;
      projects: string[];
    };
    sid?: string;
    ctx?: string;
    refused?: true;
  }[];
};

const { vectors: contexts } = JSON.parse(
  readFileSync(path.join(fixtures, "context.json"), "utf8")
) as {
  vectors: { sid: string; scope: string; read_only: boolean; projects: string[]; ctx: string }[];
};

test("the shared token answer vectors hold their rows", () => {
  expect(answers.length).toBeGreaterThanOrEqual(43);
  expect(answers.filter((vector) => vector.sid !== undefined).length).toBeGreaterThanOrEqual(4);
});

describe("decodeTokenAnswer", () => {
  for (const vector of answers) {
    test(`${vector.name} is ${vector.refused ? "refused" : "taken"}`, () => {
      const answer = decodeTokenAnswer(vector.answer);
      if (vector.refused) {
        expect(answer).toBeUndefined();
        return;
      }
      expect(answer).toEqual(vector.decoded);
      if (answer === undefined) return;
      expect(encodeTokenAnswer(answer)).toBe(vector.answer);
      if (vector.sid === undefined) return;
      const { sid } = vector;
      const context = contexts.find(
        (row) =>
          row.sid === sid &&
          row.scope === answer.scope &&
          row.read_only === answer.read_only &&
          JSON.stringify(row.projects) === JSON.stringify(answer.projects)
      );
      expect(context?.ctx).toBe(vector.ctx as string);
      expect(tokenAnswerContextId(answer, sid)).toBe(vector.ctx as string);
    });
  }

  test("the encoder refuses an answer the decoder refuses", () => {
    const answer = {
      admission_profile: "native",
      admission_profile_version: "1",
      scope: "projects",
      read_only: false,
      projects: ["INFRA", "LEGION"],
    };
    expect(() => encodeTokenAnswer({ ...answer, projects: ["LEGION", "INFRA"] })).toThrow(
      TypeError
    );
    expect(() => encodeTokenAnswer({ ...answer, projects: ["INFRA", "INFRA"] })).toThrow(TypeError);
    expect(() => encodeTokenAnswer({ ...answer, scope: "person approve" })).toThrow(TypeError);
  });
});
