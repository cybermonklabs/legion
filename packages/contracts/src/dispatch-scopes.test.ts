import { expect, test } from "bun:test";

import document from "../schemas/dispatch-openapi.json";
import { ActorActSchema, DISPATCH_SCOPES, DISPATCH_TOKEN_SCOPES } from "./dispatch-api";

// Supported stored words and accepted token inputs are separate from default grants.
test("DISPATCH_SCOPES lists the scopes of B1, p0 and issue-create in order", () => {
  expect([...DISPATCH_SCOPES]).toEqual([
    "inbox",
    "asks",
    "messages",
    "people",
    "subscribers",
    "documents",
    "comments",
    "credentials",
    "claims",
    "results",
    "approve",
    "p0",
    "issue-create",
  ]);
  expect([...DISPATCH_TOKEN_SCOPES]).toEqual([
    "inbox",
    "asks",
    "messages",
    "people",
    "subscribers",
    "documents",
    "comments",
    "credentials",
    "claims",
    "results",
    "approve",
    "p0",
    "read",
  ]);
});

// An act records the credential's whole set (`actScopes` in the Go server), so the act of a token
// holding p0 carries p0, and the schema every bus reader of an act parses must take it.
test("ActorActSchema reads an act that records p0", () => {
  expect(ActorActSchema.parse({ scopes: ["person", "approve", "p0"] })).toEqual({
    scopes: ["person", "approve", "p0"],
  });
});

test("ActorActSchema reads an act that records issue-create without person", () => {
  expect(ActorActSchema.parse({ scopes: ["issue-create"] })).toEqual({
    scopes: ["issue-create"],
  });
});

const NAMES_PRIORITY_0 = /\bpriority (of )?`?0\b/i;
const NAMES_P0 = /\bp0\b/;

const SENTENCE_END = /[.!?](?:\s+|$)/;

// The document is emitted from the Go route table, so this holds the table's own sentence as every
// client of the document reads it: the descriptions of the two writes that take an issue's
// priority each say, in one sentence, that a priority of 0 needs p0.
test("the OpenAPI document says a priority of 0 needs p0 on both issue writes", () => {
  const writes = [
    ["POST /api/v1/issues", document.paths["/api/v1/issues"].post.description],
    ["PATCH /api/v1/issues/{key}", document.paths["/api/v1/issues/{key}"].patch.description],
  ] as const;

  for (const [route, description] of writes) {
    const says = description
      .split(SENTENCE_END)
      .some((sentence) => NAMES_PRIORITY_0.test(sentence) && NAMES_P0.test(sentence));
    expect(
      says,
      `the description of ${route} has no sentence that names a priority of 0 and p0: ${description}`
    ).toBe(true);
  }
});
