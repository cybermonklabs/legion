import { expect, test } from "bun:test";

import { ActorActSchema, DISPATCH_SCOPES, DISPATCH_TOKEN_SCOPES } from "./dispatch-api";
import { DISPATCH_SIGN_IN_SCOPES, isExplicitOnlyScope } from "./dispatch-api-constants";

test("scope vocabulary names force-start without widening recorded acts", () => {
  expect([...DISPATCH_SCOPES]).toEqual([
    "person", "approve", "p0", "settings", "issue-create", "force-start",
  ]);
  expect([...DISPATCH_TOKEN_SCOPES]).toEqual([
    "person", "approve", "p0", "settings", "issue-create", "force-start", "read",
  ]);
  expect([...DISPATCH_SIGN_IN_SCOPES]).toEqual(["person", "p0", "issue-create", "force-start"]);
  expect(ActorActSchema.safeParse({ scopes: ["force-start"] }).success).toBe(false);
  expect(ActorActSchema.safeParse({ scopes: ["issue-create"] }).success).toBe(true);
});

// Every reader accepts settings before any writer grants it at sign-in, so a sign-in does not
// offer it in the release that teaches readers the word.
test("settings is a token scope that sign-ins do not grant yet, and may be recorded on an act", () => {
  expect(DISPATCH_SCOPES).toContain("settings");
  expect(DISPATCH_TOKEN_SCOPES).toContain("settings");
  expect(DISPATCH_SIGN_IN_SCOPES).not.toContain("settings");
  expect(ActorActSchema.parse({ scopes: ["settings"] })).toEqual({ scopes: ["settings"] });
});

test("only explicitly granted scopes are classified as explicit-only", () => {
  for (const scope of ["p0", "settings", "issue-create", "force-start"])
    expect(isExplicitOnlyScope(scope)).toBe(true);
  for (const scope of ["person", "approve", "read", "unknown"])
    expect(isExplicitOnlyScope(scope)).toBe(false);
});
