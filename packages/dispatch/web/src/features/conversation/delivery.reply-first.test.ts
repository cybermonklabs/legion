import { expect, test } from "bun:test";

import type { MessageDelivery } from "../../api/types";
import { messageDeliveryFields } from "../agents/delivery-fixture";
import { attemptOutcome, deliveryOutcome } from "./attempt-outcome";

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

test("a withdrawal alone still wins over a written receipt and Dispatch's own expiry", () => {
  const rows: Partial<MessageDelivery>[] = [
    { withdrawn_at: withdrawnAt },
    { withdrawn_at: withdrawnAt, write_receipt: "written" },
    { state: "failed", withdrawn_at: withdrawnAt },
    {
      error: "The session ended without confirming a transcript write.",
      state: "failed",
      withdrawn_at: withdrawnAt,
      write_receipt: "unconfirmed",
      write_receipt_expired_at: withdrawnAt,
    },
  ];
  for (const overrides of rows) {
    expect(attemptOutcome(deliveryOutcome(row(overrides)))).toBe("withdrawn");
  }
});

for (const receipt of ["pending", "legacy"] as const) {
  test(`a stored non-expiry error reply wins over withdrawal with ${receipt} receipt metadata`, () => {
    const failed = row({
      error: "The host refused this input.",
      state: "failed",
      withdrawn_at: withdrawnAt,
      ...(receipt === "legacy" ? {} : { write_receipt: receipt }),
    });
    expect(attemptOutcome(deliveryOutcome(failed))).toBe("refused");
  });

  test(`a stored non-expiry error reply is not hidden by ${receipt} acceptance`, () => {
    const failed = row({
      error: "The host refused this input.",
      state: "failed",
      ...(receipt === "legacy" ? {} : { write_receipt: receipt }),
    });
    expect(attemptOutcome(deliveryOutcome(failed))).toBe("refused");
  });
}

test("a receipt-less acceptance survives a listener failure without an envelope", () => {
  const failed = deliveryOutcome(
    row({
      envelope_id: null,
      error: "The host refused this input.",
      state: "failed",
    })
  );
  expect(failed.answeredWithError).toBe(false);
  expect(attemptOutcome(failed)).toBe("legacy-accepted");
  expect(attemptOutcome({ ...failed, withdrawnAt })).toBe("withdrawn");
});

// An older plugin's acceptance carries no write receipt. The session's reply that it cannot tell
// whether it has the message ranks above that acceptance, live and once the session is gone,
// held as the undecided input or not, so it never reads delivered. Control: without the reply the
// acceptance reads accepted, or held while the undecided input's hold stands.
test("a cannot-tell reply ranks above an older plugin's acceptance", () => {
  const undecided = { held_at: "2026-10-12T01:00:06Z", held_reason: "undecided_input" } as const;
  for (const sessionGone of [false, true]) {
    for (const [held, without] of [
      [{}, "legacy-accepted"],
      [undecided, "pending"],
    ] as const) {
      const accepted = row(held);
      expect(accepted.write_receipt).toBeUndefined();
      expect(attemptOutcome({ ...deliveryOutcome(accepted), sessionGone })).toBe(without);
      const coded = row({ ...held, reply_reason: "transcript_unread" });
      expect(attemptOutcome({ ...deliveryOutcome(coded), sessionGone })).toBe("not-yet-known");
    }
  }
});

test("receipt-aware non-expiry failures keep precedence without a legacy error reply", () => {
  for (const write_receipt of ["pending", "unconfirmed"] as const) {
    const failed = deliveryOutcome(
      row({
        envelope_id: null,
        error: "The host refused this input.",
        state: "failed",
        write_receipt,
      })
    );
    expect(failed.answeredWithError).toBe(false);
    expect(attemptOutcome(failed)).toBe("refused");
    expect(attemptOutcome({ ...failed, withdrawnAt })).toBe("refused");
  }
});

test("a positive native receipt still wins over an ordinary failed row", () => {
  expect(
    attemptOutcome(
      deliveryOutcome(
        row({ error: "The host refused this input.", state: "failed", write_receipt: "written" })
      )
    )
  ).toBe("written");
});

test("Dispatch's expiry remains unconfirmed without a withdrawal", () => {
  expect(
    attemptOutcome(
      deliveryOutcome(
        row({
          error: "The host refused this input.",
          state: "failed",
          write_receipt: "unconfirmed",
          write_receipt_expired_at: withdrawnAt,
        })
      )
    )
  ).toBe("unconfirmed");
});
