import { expect, test } from "bun:test";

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
