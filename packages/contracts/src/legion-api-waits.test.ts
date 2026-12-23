import { expect, test } from "bun:test";
import { LegionWaitRequest, LegionWaitResponse } from "./legion-api";

test("the wait codecs preserve a typed predicate and still accept an untyped request", () => {
  const wakeAt = "2026-12-23T09:00:00Z";
  const waits = {
    wait_id: "request-report",
    ends_on: [{ type: "work.obligation_opened" }],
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
  const view = { id: waits.wait_id, wakeAt, ends_on: waits.ends_on };
  expect(LegionWaitResponse.parse({ wait: view })).toEqual({ wait: view });
});
