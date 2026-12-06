import { expect, test } from "bun:test";
import type { MessageDelivery } from "../../api/types";
import { withdrawnFromSession } from "./attempts";
import { messageDeliveryFields } from "./delivery-fixture";

// The newest attempt that names the session decides. An attempt that names no session never does:
// a stop marks a queued one for whichever stopping session holds the role (recordWithdrawals in
// packages/envoy/internal/dispatch/api/agent_interrupts.go), so its mark can be another session's.

/** Attempt `number` of one message, to `sessionId` ("" for none), in `state`, and carrying the
 *  mark of a stop when `withdrawn`. */
function attempt(
  number: number,
  sessionId: string,
  state: MessageDelivery["state"],
  withdrawn = false
): MessageDelivery {
  return {
    ...messageDeliveryFields(),
    attempt: number,
    created_at: "2026-12-01T00:00:00Z",
    delivery: "steer",
    envelope_id: null,
    error: state === "failed" ? "no live session" : null,
    message_id: "message-1",
    reply_id: null,
    session_id: sessionId,
    state,
    ...(withdrawn ? { withdrawn_at: "2026-12-01T00:00:01Z" } : {}),
  };
}

// A mark on the newest attempt to X shows X's withdrawal, though an older attempt to X failed.
test("the newest attempt to the session decides, and a stop marked it", () => {
  const deliveries = [attempt(1, "X", "failed"), attempt(2, "X", "sent", true)];
  expect(withdrawnFromSession(deliveries, "X")).toBe(true);
});

// X's marked attempt decides; a newer unmarked attempt queued for the role names no session.
test("the session's marked attempt decides beside a newer unmarked attempt that names no session", () => {
  const deliveries = [attempt(1, "X", "sent", true), attempt(2, "", "queued")];
  expect(withdrawnFromSession(deliveries, "X")).toBe(true);
});

// Another session's stop marked the attempt that names no session: X's view shows no withdrawal.
test("a marked attempt that names no session shows no withdrawal in the session's view", () => {
  const queued = [attempt(1, "X", "sent"), attempt(2, "", "queued", true)];
  expect(withdrawnFromSession(queued, "X")).toBe(false);
  const failed = [attempt(1, "X", "sent"), attempt(2, "", "failed", true)];
  expect(withdrawnFromSession(failed, "X")).toBe(false);
});

// A Retry reached X after the stop: the newer unmarked attempt to X decides over the marked one.
test("the newest attempt to the session decides over an older marked one", () => {
  const deliveries = [attempt(1, "X", "sent", true), attempt(2, "X", "sent")];
  expect(withdrawnFromSession(deliveries, "X")).toBe(false);
});

// A mark on an attempt to Y never shows in X's view, alone or newer than X's own attempt.
test("an attempt to another session never decides", () => {
  expect(withdrawnFromSession([attempt(1, "Y", "sent", true)], "X")).toBe(false);
  const deliveries = [attempt(1, "X", "sent"), attempt(2, "Y", "sent", true)];
  expect(withdrawnFromSession(deliveries, "X")).toBe(false);
});

// A message with no delivery record, empty or absent, shows no withdrawal.
test("a message with no attempts was not withdrawn", () => {
  expect(withdrawnFromSession([], "X")).toBe(false);
  expect(withdrawnFromSession(null, "X")).toBe(false);
  expect(withdrawnFromSession(undefined, "X")).toBe(false);
});
