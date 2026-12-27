import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import {
  decodeTokenAnswer,
  encodeTokenAnswer,
  type TokenAnswer,
  tokenAnswerContextId,
} from "./envoy-native-token";

const fixtures = path.join(import.meta.dir, "../fixtures/envoy-native");

const { answers } = JSON.parse(readFileSync(path.join(fixtures, "token-answer.json"), "utf8")) as {
  answers: {
    name: string;
    answer: string;
    decoded?: TokenAnswer;
    sid?: string;
    ctx?: string;
    refused?: true;
  }[];
};

const { vectors: contexts } = JSON.parse(
  readFileSync(path.join(fixtures, "context.json"), "utf8")
) as {
  vectors: {
    sid: string;
    scope: string;
    read_only: boolean;
    projects: string[];
    owner: string;
    binding_generation: number;
    ctx: string;
  }[];
};

describe("decodeTokenAnswer", () => {
  for (const vector of answers) {
    test(`${vector.name} is ${vector.refused ? "refused" : "taken"}`, () => {
      const answer = decodeTokenAnswer(vector.answer);
      if (vector.refused) {
        expect(answer).toBeUndefined();
        return;
      }
      expect(answer).toBeDefined();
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
          JSON.stringify(row.projects) === JSON.stringify(answer.projects) &&
          row.owner === (answer.owner ?? "") &&
          row.binding_generation === answer.binding_generation
      );
      expect(context?.ctx).toBe(vector.ctx as string);
      expect(tokenAnswerContextId(answer, sid)).toBe(vector.ctx as string);
    });
  }

  test("the encoder writes one text whatever the order of the answer's members", () => {
    const answer: TokenAnswer = {
      binding_generation: 3,
      owner: "legion-infra",
      projects: ["INFRA"],
      approve_only: false,
      read_only: false,
      scope: "named",
    };
    expect(encodeTokenAnswer(answer)).toBe(
      '{"scope":"named","read_only":false,"approve_only":false,"projects":["INFRA"],"owner":"legion-infra","binding_generation":3}'
    );
  });

  test("the encoder refuses an answer the decoder refuses", () => {
    const answer: TokenAnswer = {
      scope: "projects",
      read_only: false,
      approve_only: false,
      projects: ["INFRA", "LEGION"],
      binding_generation: 0,
    };
    expect(() => encodeTokenAnswer({ ...answer, projects: ["LEGION", "INFRA"] })).toThrow(
      TypeError
    );
    expect(() => encodeTokenAnswer({ ...answer, projects: ["INFRA", "INFRA"] })).toThrow(TypeError);
    expect(() => encodeTokenAnswer({ ...answer, scope: "person approve" })).toThrow(TypeError);
    expect(() => encodeTokenAnswer({ ...answer, owner: "" })).toThrow(TypeError);
    expect(() => encodeTokenAnswer({ ...answer, owner: "Legion-infra" })).toThrow(TypeError);
    expect(() => encodeTokenAnswer({ ...answer, binding_generation: 2 ** 53 })).toThrow(TypeError);
  });
});
