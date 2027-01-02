import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import {
  decodeSignInAuthority,
  decodeTokenAnswer,
  encodeTokenAnswer,
  type TokenAnswer,
  tokenAnswerContextId,
} from "./envoy-native-token";

const fixtures = path.join(import.meta.dir, "../fixtures/envoy-native");

interface Vector {
  name: string;
  answer: string;
  decoded?: TokenAnswer;
  sid?: string;
  ctx?: string;
  refused?: true;
}

const { answers, sign_in_answers } = JSON.parse(
  readFileSync(path.join(fixtures, "token-answer.json"), "utf8")
) as { answers: Vector[]; sign_in_answers: Vector[] };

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
    on_behalf_of: string;
    member?: string;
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
          row.binding_generation === answer.binding_generation &&
          row.on_behalf_of === answer.on_behalf_of &&
          row.member === answer.member
      );
      expect(context?.ctx).toBe(vector.ctx as string);
      expect(tokenAnswerContextId(answer, sid)).toBe(vector.ctx as string);
    });
  }

  test("the encoder writes one text whatever the order of the answer's members", () => {
    const answer: TokenAnswer = {
      on_behalf_of: "service:example-job",
      binding_generation: 3,
      owner: "legion-infra",
      projects: ["INFRA"],
      approve_only: false,
      read_only: false,
      scope: "named",
    };
    expect(encodeTokenAnswer(answer)).toBe(
      '{"scope":"named","read_only":false,"approve_only":false,"projects":["INFRA"],"owner":"legion-infra","binding_generation":3,"on_behalf_of":"service:example-job"}'
    );
  });

  test("the encoder refuses an answer the decoder refuses", () => {
    const answer: TokenAnswer = {
      scope: "projects",
      read_only: false,
      approve_only: false,
      projects: ["INFRA", "LEGION"],
      binding_generation: 0,
      on_behalf_of: "person:alex@example.com",
    };
    expect(() => encodeTokenAnswer({ ...answer, projects: ["LEGION", "INFRA"] })).toThrow(
      TypeError
    );
    expect(() => encodeTokenAnswer({ ...answer, projects: ["INFRA", "INFRA"] })).toThrow(TypeError);
    expect(() => encodeTokenAnswer({ ...answer, scope: "person approve" })).toThrow(TypeError);
    expect(() => encodeTokenAnswer({ ...answer, owner: "" })).toThrow(TypeError);
    expect(() => encodeTokenAnswer({ ...answer, owner: "Legion-infra" })).toThrow(TypeError);
    expect(() => encodeTokenAnswer({ ...answer, binding_generation: 2 ** 53 })).toThrow(TypeError);
    for (const member of ["", "Full", "restricted"]) {
      expect(() => encodeTokenAnswer({ ...answer, member } as TokenAnswer)).toThrow(TypeError);
    }
  });

  test("the encoder refuses an on_behalf_of outside its form by the rule alone", () => {
    const answer: TokenAnswer = {
      scope: "projects",
      read_only: false,
      approve_only: false,
      projects: [],
      binding_generation: 0,
      on_behalf_of: "person:alex@example.com",
    };
    for (const on_behalf_of of [
      "",
      "person:alex example",
      "person:al\u00e9x@example.com",
      `person:${"a".repeat(506)}`,
    ]) {
      expect(() => encodeTokenAnswer({ ...answer, on_behalf_of })).toThrow(
        new TypeError("token answer: on_behalf_of is not 1 to 512 bytes of visible ASCII")
      );
    }
  });
});

describe("decodeSignInAuthority", () => {
  for (const vector of sign_in_answers) {
    test(`${vector.name} is ${vector.refused ? "refused" : "taken"}`, () => {
      const authority = decodeSignInAuthority(vector.answer);
      if (vector.refused) {
        expect(authority).toBeUndefined();
        return;
      }
      expect(authority).toEqual(vector.decoded);
      expect(tokenAnswerContextId(authority as TokenAnswer, vector.sid as string)).toBe(
        vector.ctx as string
      );
    });
  }
});
