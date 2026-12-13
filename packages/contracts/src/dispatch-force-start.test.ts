import { expect, test } from "bun:test";
import type { z } from "zod";

import {
  ActorActSchema,
  DISPATCH_EVENT_TYPES,
  DispatchEventSchema,
  FORCE_START_REQUEST_WINDOW_MS,
  ForceStartGrantSchema,
  ForceStartRequestSchema,
  ForceStartRequestStateSchema,
  ForceStartResponseSchema,
  ForceStartResultSchema,
  ForceStartStateInputSchema,
} from "./dispatch-api";

const request = {
  request_id: "2d4b54a3-cd9d-433f-87fa-325b5e4623e7",
  project: "CORE",
  issue: "CORE-1",
  last_seq: 8,
  labels: ["legion"],
  actor: { kind: "user" as const, id: "owner@example.com", proven: true as const },
  credential_kind: "cookie" as const,
  scopes: ["force-start" as const],
  created_at: "2026-12-08T00:00:00Z",
  deadline: "2026-12-08T00:01:00Z",
};

const identity = { request_id: request.request_id, issue: request.issue };

test("Force start wire distinguishes authorization, pending and terminal request states", () => {
  expect(ForceStartRequestSchema.parse(request)).toEqual(request);
  expect(ForceStartRequestStateSchema.parse({ request, result: null }).result).toBeNull();
  expect(ForceStartResultSchema.parse({ ...identity, state: "started", generation: 3 })).toEqual({
    ...identity,
    state: "started",
    generation: 3,
  });
  expect(
    ForceStartResultSchema.parse({
      ...identity,
      state: "refused",
      code: "DESIGN_GATE_CLOSED",
      message: "design approval is required",
    })
  ).toMatchObject({ state: "refused", code: "DESIGN_GATE_CLOSED" });
  expect(ForceStartResultSchema.safeParse({ ...identity, state: "refused" }).success).toBe(false);
  const pending = { ...identity, state: "pending" as const };
  expect(ForceStartResponseSchema.parse(pending)).toEqual(pending);
  expect(ForceStartResponseSchema.parse(pending)).not.toHaveProperty("outcome");
  expect(ForceStartResultSchema.safeParse(pending).success).toBe(false);
  expect(ForceStartResponseSchema.safeParse({ ...identity, state: "acknowledged" }).success).toBe(
    false
  );
  expect(
    ForceStartResponseSchema.safeParse({ ...identity, state: "refused", outcome: "started" })
      .success
  ).toBe(false);
  expect(Date.parse(request.deadline) - Date.parse(request.created_at)).toBe(
    FORCE_START_REQUEST_WINDOW_MS
  );
});

// A newer Dispatch may add a member to an answer. The reader keeps the state Dispatch gave and
// strips the member, so no added word turns a pending or refused answer into a start.
test("a Force start answer with a member a newer Dispatch adds keeps its state and drops the member", () => {
  const pending = { ...identity, state: "pending" as const };
  const refused = {
    ...identity,
    state: "refused" as const,
    code: "DESIGN_GATE_CLOSED",
    message: "design approval is required",
  };
  const started = { ...identity, state: "started" as const, generation: 3 };
  const added = { outcome: "started", generation: 4, started_at: "2026-12-08T00:00:30Z" };
  expect(ForceStartResponseSchema.parse({ ...pending, ...added })).toEqual(pending);
  expect(ForceStartResponseSchema.parse({ ...pending, code: "X", message: "Y" })).toEqual(pending);
  expect(ForceStartResponseSchema.parse({ ...refused, outcome: "started" })).toEqual(refused);
  expect(ForceStartResultSchema.parse({ ...started, outcome: "refused" })).toEqual(started);
  expect(
    ForceStartRequestStateSchema.parse({ request, result: { ...refused, outcome: "started" } })
      .result
  ).toEqual(refused);
});

test("Force start attribution keeps its grant outside historical act scopes", () => {
  const act = { token_id: request.request_id, token_name: "agent", session: "named-session" };
  expect(ActorActSchema.parse(act)).toEqual(act);
  expect(ActorActSchema.safeParse({ ...act, scopes: ["force-start"] }).success).toBe(false);
  expect(
    ForceStartRequestSchema.parse({
      ...request,
      credential_kind: "personal_token",
      actor: { ...request.actor, act },
    }).actor
  ).toMatchObject({ act });
});

test("Force start authorization retains issue-create while the historical act excludes the grant", () => {
  const act = { token_id: request.request_id, scopes: ["issue-create"] } satisfies z.input<
    typeof ActorActSchema
  >;
  const authorized = {
    ...request,
    scopes: ["issue-create", "force-start"],
    credential_kind: "personal_token",
    actor: { ...request.actor, act },
  } satisfies z.input<typeof ForceStartRequestSchema>;
  expect(ForceStartRequestSchema.parse(authorized)).toEqual(authorized);
  expect(
    ForceStartRequestSchema.safeParse({
      ...authorized,
      actor: { ...authorized.actor, act: { ...act, scopes: ["issue-create", "force-start"] } },
    }).success
  ).toBe(false);
});

test("Force start events are registered and older tolerant frame readers accept them", () => {
  for (const type of ["issue.force_start_requested", "issue.force_start_decided"] as const) {
    expect(DISPATCH_EVENT_TYPES).toContain(type);
    expect(
      DispatchEventSchema.safeParse({
        issue_key: request.issue,
        type,
        actor: request.actor,
        payload:
          type === "issue.force_start_requested" ? request : { ...identity, state: "started" },
        quiet: true,
      }).success
    ).toBe(true);
  }
});

test("the Force start grant contract contains only the holder, giver and time", () => {
  for (const holder of [
    { person: "owner@example.com" },
    { token: { owner: "owner@example.com", id: request.request_id } },
  ]) {
    const grant = {
      holder,
      granted_by: "deployment-configuration",
      granted_at: request.created_at,
    };
    expect(ForceStartGrantSchema.parse(grant)).toEqual(grant);
    expect(
      ForceStartGrantSchema.safeParse({ ...grant, token_hash: "not-a-wire-field" }).success
    ).toBe(false);
  }
});

test("the Force start daemon transition is a union of terminal states", () => {
  expect(ForceStartStateInputSchema.parse({ state: "started", generation: 3 })).toEqual({
    state: "started",
    generation: 3,
  });
  expect(ForceStartStateInputSchema.safeParse({ state: "pending" }).success).toBe(false);
  expect(ForceStartStateInputSchema.safeParse({ state: "refused" }).success).toBe(false);
  expect(
    ForceStartStateInputSchema.parse({
      state: "refused",
      code: "PAUSED",
      message: "the project is paused",
    })
  ).toMatchObject({ state: "refused", code: "PAUSED" });
});
