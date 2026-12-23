import { expect, test } from "bun:test";
import { LegionWaitEnd, LegionWaitRequest, LegionWaitResponse } from "./legion-api";

test("the wait codecs preserve a typed predicate and still accept an untyped request", () => {
  const wakeAt = "2026-12-23T09:00:00Z";
  const waits = {
    waitId: "request-report",
    endsOn: [{ type: "work.obligation_opened" }],
  };
  const request = {
    claimToken: "claim",
    sessionId: "architect",
    secret: "test-secret",
    waitingOn: "a worker report",
    wakeAt,
  };
  expect(LegionWaitRequest.parse(request)).toEqual(request);
  expect(LegionWaitRequest.parse({ ...request, ...waits })).toEqual({ ...request, ...waits });
  expect(LegionWaitRequest.safeParse({ ...request, endsOn: waits.endsOn }).success).toBe(false);
  expect(LegionWaitRequest.safeParse({ ...request, waitId: waits.waitId }).success).toBe(false);
  expect(LegionWaitRequest.parse({ ...request, waitId: waits.waitId, endsOn: [] })).toEqual({
    ...request,
    waitId: waits.waitId,
    endsOn: [],
  });
  const view = { id: waits.waitId, wakeAt };
  expect(LegionWaitResponse.parse({ wait: view })).toEqual({ wait: view });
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
  for (const [type, field] of [
    [answer.type, "ask ID"],
    [child.type, "child issue key"],
  ] as const) {
    const result = LegionWaitEnd.safeParse({ type });
    if (result.success) throw new Error(`${type} accepted without an id`);
    expect(result.error.issues).toMatchObject([
      { path: ["id"], message: expect.stringContaining(field) },
    ]);
  }
});
