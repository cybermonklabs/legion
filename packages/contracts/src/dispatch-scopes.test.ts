import { expect, test } from "bun:test";

import {
  ActorActSchema,
  DISPATCH_ACT_SCOPES,
  DISPATCH_SCOPES,
  DISPATCH_SIGN_IN_SCOPES,
  DISPATCH_TOKEN_SCOPES,
} from "./dispatch-api";

test("scope vocabulary retains issue-create and force-start without widening recorded acts", () => {
  expect([...DISPATCH_SCOPES]).toEqual([
    "person",
    "approve",
    "p0",
    "issue-create",
    "force-start",
  ]);
  expect([...DISPATCH_TOKEN_SCOPES]).toEqual([
    "person",
    "approve",
    "p0",
    "issue-create",
    "force-start",
    "read",
  ]);
  expect([...DISPATCH_SIGN_IN_SCOPES]).toEqual(["person", "p0", "issue-create", "force-start"]);
  expect([...DISPATCH_ACT_SCOPES]).toEqual(["person", "approve", "p0", "issue-create"]);
  expect(ActorActSchema.safeParse({ scopes: ["force-start"] }).success).toBe(false);
});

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
