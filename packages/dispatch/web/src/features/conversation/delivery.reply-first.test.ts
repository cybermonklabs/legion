import { expect, test } from "bun:test";

import type { MessageDelivery } from "../../api/types";
import { messageDeliveryFields } from "../agents/delivery-fixture";
import { attemptOutcome, deliveryOutcome } from "./delivery";

const withdrawnAt = "2026-10-12T01:00:06Z";

/** An accepted Send's attempt as Dispatch serves it, mapped as every surface maps it
 *  (`deliveryOutcome`). */
function row(overrides: Partial<MessageDelivery> = {}): MessageDelivery {
  return {
    ...messageDeliveryFields(),
    accepted_as: "user_turn",
    accepted_at: "2026-10-12T01:00:05Z",
    attempt: 1,
    created_at: "2026-10-12T01:00:00Z",
    delivery: "steer",
    envelope_id: "envelope-1",
    error: null,
    message_id: "message-1",
    reply_id: null,
    session_id: "planner",
    state: "sent",
    ...overrides,
  };
}

// Dispatch stores only the first of a Send's reply and a Stop's withdrawal, but a row an older
// writer left can hold both. The reply means the Send reached the session, so it wins.
test("a row holding both a stored reply and a withdrawal reads answered", () => {
  const combined = { reply_id: "reply-1", withdrawn_at: withdrawnAt };
  const rows: Partial<MessageDelivery>[] = [
    combined,
    { ...combined, write_receipt: "written" },
    { ...combined, state: "failed", write_receipt: "pending" },
  ];
  for (const overrides of rows) {
    expect(attemptOutcome(deliveryOutcome(row(overrides)))).toBe("answered");
  }
});

test("a withdrawal alone still reads withdrawn over a written receipt and over a failed state", () => {
  const rows: Partial<MessageDelivery>[] = [
    { withdrawn_at: withdrawnAt, write_receipt: "written" },
    { error: "The host refused this input.", state: "failed", withdrawn_at: withdrawnAt },
  ];
  for (const overrides of rows) {
    expect(attemptOutcome(deliveryOutcome(row(overrides)))).toBe("withdrawn");
  }
});
