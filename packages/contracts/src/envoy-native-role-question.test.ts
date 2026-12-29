import { describe, expect, test } from "bun:test";
import vectors from "../fixtures/envoy-native/role-question.json";
import { ROLE_AUTHORITY_HEADER, roleReadSubject } from "./envoy-native-role-question";

describe("the question who holds a role, from a service", () => {
  test("its authority goes in the shared header", () => {
    expect(ROLE_AUTHORITY_HEADER).toBe(vectors.authority_header);
  });
  for (const { kind, identity, subject } of vectors.subjects) {
    test(`${kind} ${JSON.stringify(identity)}`, () => {
      if (subject === undefined) expect(() => roleReadSubject(kind, identity)).toThrow();
      else expect(roleReadSubject(kind, identity)).toBe(subject);
    });
  }
});
