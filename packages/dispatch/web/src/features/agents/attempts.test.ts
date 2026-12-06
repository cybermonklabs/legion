import { expect, test } from "bun:test";
import type { MessageDelivery } from "../../api/types";
import { withdrawnFromSession } from "./attempts";
import { messageDeliveryFields } from "./delivery-fixture";

// A stop marks the message's newest attempt that names the session
// or, when the message's target is a role the session holds, that is queued and names no session
// (`recordWithdrawals` in packages/envoy/internal/dispatch/api/agent_interrupts.go). The view reads
// the same attempt, taking a role target as one the session holds, since it cannot know which
// roles the session holds.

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

test("the newest attempt to the session decides, and a stop marked it", () => {
  const deliveries = [attempt(1, "X", "failed"), attempt(2, "X", "sent", true)];
  expect(withdrawnFromSession(deliveries, "X", "session:X")).toBe(true);
});

// Message M to role:R reached X, then a newer attempt was queued for the role and names no
// session. X holds R and withdraws M: the server marks attempt 2, so the view reads attempt 2.
test("a newer attempt queued for the message's role that names no session decides for its holder", () => {
  const deliveries = [attempt(1, "X", "sent"), attempt(2, "", "queued", true)];
  expect(withdrawnFromSession(deliveries, "X", "role:R")).toBe(true);
});

// The same rows to a session: no role stands behind the attempt that names no session, so the
// newest attempt that names X decides, and no stop marked it.
test("an attempt that names no session does not decide when the target is a session", () => {
  const deliveries = [attempt(1, "X", "sent"), attempt(2, "", "queued", true)];
  expect(withdrawnFromSession(deliveries, "X", "session:X")).toBe(false);
});

// Message M to role:R reached X, then a newer attempt was queued for the role and names no
// session. X does not hold R when it stops, or the read of its roles fails, so the server marks
// attempt 1. Attempt 2 carries no mark and does not decide: attempt 1 to X does.
test("an unmarked attempt that names no session leaves the decision to the marked attempt to the session", () => {
  const deliveries = [attempt(1, "X", "sent", true), attempt(2, "", "queued")];
  expect(withdrawnFromSession(deliveries, "X", "role:R")).toBe(true);
});

// The same rows with no mark on either attempt: attempt 2 does not decide, and attempt 1 to X
// does, which no stop marked.
test("an unmarked attempt queued for the role beside an unmarked attempt to the session was not withdrawn", () => {
  const deliveries = [attempt(1, "X", "sent"), attempt(2, "", "queued")];
  expect(withdrawnFromSession(deliveries, "X", "role:R")).toBe(false);
});

// A stop marks an attempt that names no session only while it is queued, so a failed one with no
// mark is one no stop marked, and it does not decide: attempt 1 to X does, and no stop marked it.
test("an attempt that names no session, is no longer queued and carries no withdrawal does not decide", () => {
  const deliveries = [attempt(1, "X", "sent"), attempt(2, "", "failed")];
  expect(withdrawnFromSession(deliveries, "X", "role:R")).toBe(false);
});

// A stop marked attempt 2 while it was queued, and it failed afterwards, still naming no session
// (the settle of a kept copy whose forward was not confirmed, settleKeptDelivery in
// packages/envoy/internal/dispatch/outbox/role_expiry_notices.go). It keeps the mark, so it
// decides for the role's holder.
test("an attempt that names no session and carries a withdrawal decides after it failed", () => {
  const deliveries = [attempt(1, "X", "sent"), attempt(2, "", "failed", true)];
  expect(withdrawnFromSession(deliveries, "X", "role:R")).toBe(true);
});

test("an attempt to another session never decides", () => {
  expect(withdrawnFromSession([attempt(1, "Y", "sent", true)], "X", "role:R")).toBe(false);
  const deliveries = [attempt(1, "X", "sent"), attempt(2, "Y", "sent", true)];
  expect(withdrawnFromSession(deliveries, "X", "role:R")).toBe(false);
});

test("a message with no attempts was not withdrawn", () => {
  expect(withdrawnFromSession([], "X", "role:R")).toBe(false);
  expect(withdrawnFromSession(null, "X", "role:R")).toBe(false);
  expect(withdrawnFromSession(undefined, "X", null)).toBe(false);
});
