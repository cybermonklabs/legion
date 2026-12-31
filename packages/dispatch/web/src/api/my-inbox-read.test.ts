import { expect, test } from "bun:test";
import { DISPATCH_AS_OF_HEADER } from "@legion/contracts/dispatch-api-limits";

import { createApiClient } from "./client";

const ANSWER = {
  counts: { asks_waiting: 0, by_type: {}, needs_you: 0, threads_unread: 0 },
  items: [],
  total: 0,
};

test("the one Inbox read takes its time from the Dispatch-As-Of header, and an answer without it fails the read", async () => {
  const at = "2026-12-20T08:00:00Z";
  const timed = createApiClient(async () =>
    Response.json(ANSWER, { headers: { [DISPATCH_AS_OF_HEADER]: at } })
  );
  expect((await timed.getMyInbox()).asOf).toBe(at);
  const untimed = createApiClient(async () => Response.json(ANSWER));
  await expect(untimed.getMyInbox()).rejects.toThrow(DISPATCH_AS_OF_HEADER);
});
