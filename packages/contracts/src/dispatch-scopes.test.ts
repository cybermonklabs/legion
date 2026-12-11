import { expect, test } from "bun:test";

import { ActorActSchema, DISPATCH_SCOPES, DISPATCH_TOKEN_SCOPES } from "./dispatch-api";
import { DISPATCH_SIGN_IN_SCOPES } from "./dispatch-api-constants";

// An act records the credential's whole set (`actScopes` in the Go server), so the act of a token
// holding p0 carries p0, and the schema every bus reader of an act parses must take it.
test("ActorActSchema reads an act that records p0", () => {
  expect(ActorActSchema.parse({ scopes: ["person", "approve", "p0"] })).toEqual({
    scopes: ["person", "approve", "p0"],
  });
});

test("settings is a token and sign-in scope and may be recorded on an act", () => {
  expect(DISPATCH_SCOPES).toContain("settings");
  expect(DISPATCH_TOKEN_SCOPES).toContain("settings");
  expect(DISPATCH_SIGN_IN_SCOPES).toContain("settings");
  expect(ActorActSchema.parse({ scopes: ["settings"] })).toEqual({ scopes: ["settings"] });
});

test("ActorActSchema reads an act that records issue-create without person", () => {
  expect(ActorActSchema.parse({ scopes: ["issue-create"] })).toEqual({
    scopes: ["issue-create"],
  });
});
