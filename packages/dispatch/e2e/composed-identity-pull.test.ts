import { expect, test } from "bun:test";

import { assertProtectedPull, type ProtectedPull } from "./composed-identity-pull";

const pull = {
  repository: "acme/widgets",
  number: 42,
  head: "a".repeat(40),
  merge: "b".repeat(40),
  state: "merged",
  base: "main",
  protected: true,
} satisfies ProtectedPull;

const stored = {
  ...pull,
  head_repository: "acme/widgets",
  original_author: "outside-worker",
  original_branch: "legion/acme-2",
};

test("the protected pull assertion allows stored writer provenance", () => {
  assertProtectedPull([{ ...stored, number: 43 }, stored], pull);
});

test("the protected pull assertion rejects the wrong stored head", () => {
  expect(() => assertProtectedPull([{ ...pull, head: "c".repeat(40) }], pull)).toThrow();
});

test("the protected pull assertion rejects the wrong stored merge", () => {
  expect(() => assertProtectedPull([{ ...pull, merge: "c".repeat(40) }], pull)).toThrow();
});

test("the protected pull assertion rejects duplicate matching rows", () => {
  expect(() => assertProtectedPull([pull, pull], pull)).toThrow();
});
