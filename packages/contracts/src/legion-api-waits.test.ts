import { expect, test } from "bun:test";
import type { z } from "zod";
import { type LegionEngineWaitRequest, LegionWaitRequest, LegionWaitResponse } from "./legion-api";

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
