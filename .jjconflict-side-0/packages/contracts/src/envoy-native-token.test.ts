import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import {
  decodeTokenAnswer,
  encodeTokenAnswer,
  PROJECT_SCOPES,
  PROJECT_VISIBILITIES,
  type ProjectVisibility,
  scopePermits,
  type TokenAnswer,
  tokenAnswerContextId,
  tokenAnswerScopePermits,
} from "./envoy-native-token";

// fixtures/envoy-native/token-answer.json and scope-permits.json, which the Go twin runs too
// (packages/envoy/listenerwire/native/token_answer_vectors_test.go and
// scope_permits_vectors_test.go), so the two codecs of a token answer and the two scope predicates
// cannot drift apart. A token answer vector with `sid` names the context id the answer gives that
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
      approve_only: boolean;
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

const { copies } = JSON.parse(readFileSync(path.join(fixtures, "scope-permits.json"), "utf8")) as {
  copies: {
    name: string;
    scope: string;
    read_only: boolean;
    approve_only: boolean;
    projects: string[];
    origin_project: string;
    origin_subject: string;
    origin_visibility: ProjectVisibility;
    permitted: boolean;
  }[];
};

test("the shared token answer vectors hold their rows", () => {
  expect(answers.length).toBeGreaterThanOrEqual(46);
  expect(answers.filter((vector) => vector.sid !== undefined).length).toBeGreaterThanOrEqual(5);
});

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
      approve_only: false,
      projects: ["INFRA", "LEGION"],
    };
    expect(() => encodeTokenAnswer({ ...answer, projects: ["LEGION", "INFRA"] })).toThrow(
      TypeError
    );
    expect(() => encodeTokenAnswer({ ...answer, projects: ["INFRA", "INFRA"] })).toThrow(TypeError);
    expect(() => encodeTokenAnswer({ ...answer, scope: "person approve" })).toThrow(TypeError);
  });
});

test("the shared scope predicate vectors hold their rows, every project scope word among them", () => {
  expect(copies.length).toBeGreaterThanOrEqual(79);
  for (const scope of PROJECT_SCOPES) {
    expect(copies.filter((copy) => copy.scope === scope).length).toBeGreaterThanOrEqual(6);
  }
});

// Each copy is permitted exactly when its vector says, by scopePermits and by
// tokenAnswerScopePermits of an answer holding the same scope, read_only, approve_only and
// projects.
describe("scopePermits", () => {
  const visibilities: readonly string[] = [...PROJECT_VISIBILITIES, "unknown"];
  for (const copy of copies) {
    test(`${copy.name} is ${copy.permitted ? "permitted" : "not permitted"}`, () => {
      expect(visibilities).toContain(copy.origin_visibility);
      const origin = [copy.origin_project, copy.origin_subject, copy.origin_visibility] as const;
      expect(
        scopePermits(copy.scope, copy.read_only, copy.approve_only, copy.projects, ...origin)
      ).toBe(copy.permitted);
      const answer: TokenAnswer = {
        admission_profile: "native",
        admission_profile_version: "1",
        scope: copy.scope,
        read_only: copy.read_only,
        approve_only: copy.approve_only,
        projects: copy.projects,
      };
      expect(tokenAnswerScopePermits(answer, ...origin)).toBe(copy.permitted);
    });
  }
});
