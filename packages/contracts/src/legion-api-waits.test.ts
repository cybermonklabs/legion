import { expect, test } from "bun:test";
import type { z } from "zod";
import {
  type LegionEngineWaitRequest,
  LegionWaitEnd,
  LegionWaitRequest,
  LegionWaitResponse,
} from "./legion-api";

test("the wait codecs preserve a typed predicate and still accept an untyped request", () => {
  const wakeAt = "2026-12-23T09:00:00Z";
  const waits = {
    waitId: "request-report",
    endsOn: [{ type: "work.obligation_opened" as const }],
  };
  const request = {
    claimToken: "claim",
    sessionId: "architect",
    secret: "test-secret",
    waitingOn: "a worker report",
    wakeAt,
  };
  expect(LegionWaitRequest.parse(request)).toEqual(request);
  const typedRequest = { ...request, ...waits } satisfies z.input<typeof LegionEngineWaitRequest>;
  expect(LegionWaitRequest.parse(typedRequest)).toEqual(typedRequest);
  expect(LegionWaitRequest.safeParse({ ...request, endsOn: waits.endsOn }).success).toBe(false);
  expect(LegionWaitRequest.safeParse({ ...request, waitId: waits.waitId }).success).toBe(false);
  expect(
    LegionWaitRequest.safeParse({ ...request, waitId: waits.waitId, endsOn: [] }).success
  ).toBe(false);
  const view = { id: waits.waitId, wakeAt };
  expect(LegionWaitResponse.parse({ wait: view })).toEqual({ wait: view });
});

test("a review or acceptance wait names the specific Dispatch record it follows", () => {
  const id = "00000000-0000-4000-8000-000000000022";
  for (const type of ["review.ready_changed", "evidence.standing_changed"] as const) {
    expect(LegionWaitEnd.parse({ type, id })).toEqual({ type, id });
    expect(LegionWaitEnd.safeParse({ type }).success).toBe(false);
  }
});

test("a session fact wait names an exact Dispatch request and state", () => {
  const type = "session.fact_recorded";
  const request_id = "00000000-0000-4000-8000-000000000022";
  const predicate = { type, request_id, state: "running" } as const;
  expect(LegionWaitEnd.parse(predicate)).toEqual(predicate);
  expect(LegionWaitEnd.safeParse({ type, state: "running" }).success).toBe(false);
  expect(LegionWaitEnd.safeParse({ type, request_id }).success).toBe(false);
  expect(LegionWaitEnd.safeParse({ ...predicate, request_id: "not-a-uuid" }).success).toBe(false);
  expect(LegionWaitEnd.safeParse({ ...predicate, state: "ready" }).success).toBe(false);
  const review = { type: "review.ready_changed", id: request_id, state: "running" };
  expect(LegionWaitEnd.safeParse(review).success).toBe(false);
});

test("a merger can wait on any of its issue's entries or name one, but close basis has no selector", () => {
  for (const predicate of [
    { type: "merge_queue.entry_changed" },
    { type: "merge_queue.entry_changed", id: "example:repo:9:head" },
    { type: "issue.close_basis" },
  ]) {
    expect(LegionWaitEnd.parse(predicate)).toEqual(predicate);
  }
  expect(LegionWaitEnd.safeParse({ type: "issue.close_basis", id: "unused" }).success).toBe(false);
  expect(LegionWaitEnd.safeParse({ type: "merge_queue.entry_changed", state: "running" }).success).toBe(false);
});

test("an architect wait has no legacy task, while an A1 wait keeps a named task", () => {
  const wait = {
    id: "request-report",
    issue: "RIG-1",
    generation: 0,
    kind: "",
    position: 0,
    attempt: 0,
    claim: "legion-rig-rig-1-architect",
    waitingOn: "a worker report",
    wakeAt: "2026-12-23T09:00:00Z",
    declaredAt: "2026-12-23T08:00:00Z",
    takenEntry: 0,
  };
  expect(LegionWaitResponse.parse({ wait })).toEqual({ wait });
  expect(LegionWaitResponse.safeParse({ wait: { ...wait, task: "" } }).success).toBe(false);
  const step = { ...wait, kind: "step", task: "build" };
  expect(LegionWaitResponse.parse({ wait: step })).toEqual({ wait: step });
});

test("a wait names the specific ask or child that ends it", () => {
  const answer = { type: "ask.answered", id: "00000000-0000-4000-8000-000000000012" };
  const child = { type: "issue.status_changed", id: "RIG-2" };
  expect(LegionWaitEnd.parse(answer)).toEqual(answer);
  expect(LegionWaitEnd.parse(child)).toEqual(child);
  for (const type of [answer.type, child.type]) {
    const result = LegionWaitEnd.safeParse({ type });
    if (result.success) throw new Error(`${type} accepted without an id`);
    expect(result.error.issues).toMatchObject([{ path: ["id"] }]);
  }
});
