import { expect, test } from "bun:test";

import { ActorActSchema, DISPATCH_SCOPES, DISPATCH_TOKEN_SCOPES } from "./dispatch-api";

// The scope `p0` is what a priority of 0 needs: only a credential that holds it may make an
// issue's own priority P0, a person at a browser holds it, and a personal token holds it only
// where its maker gave it. The contract's lists name it beside the scopes a credential already
// holds, and an act that a credential holding it made records it.

test("DISPATCH_SCOPES lists the scopes of B1 and then p0", () => {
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
