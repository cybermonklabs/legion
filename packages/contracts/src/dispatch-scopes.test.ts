import { expect, test } from "bun:test";

import {
  ActorActSchema,
  DISPATCH_SCOPES,
  DISPATCH_SIGN_IN_SCOPES,
  DISPATCH_TOKEN_SCOPES,
} from "./dispatch-api";

test("scope vocabulary names force-start without widening recorded acts", () => {
  expect([...DISPATCH_SCOPES]).toEqual(["person", "approve", "p0", "issue-create", "force-start"]);
  expect([...DISPATCH_TOKEN_SCOPES]).toEqual([
    "person",
    "approve",
    "p0",
    "issue-create",
    "force-start",
    "read",
  ]);
  expect([...DISPATCH_SIGN_IN_SCOPES]).toEqual(["person", "p0", "issue-create", "force-start"]);
  expect(ActorActSchema.safeParse({ scopes: ["force-start"] }).success).toBe(false);
  expect(ActorActSchema.safeParse({ scopes: ["issue-create"] }).success).toBe(true);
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
