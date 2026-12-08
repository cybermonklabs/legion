import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";

import { deliveryAttempts } from "../agents/attempts";
import { messageDeliveryFields } from "../agents/delivery-fixture";
import { type TargetedMessageAttempt, TargetedMessageCard } from "./TargetedMessageCard";

/** The card as `TargetedMessageCard.test.tsx` renders it, for a session that takes every mode. */
function card(attempts: readonly TargetedMessageAttempt[]) {
  return (
    <ul>
      <TargetedMessageCard
        body={<p>Ship it.</p>}
        canAside
        canBtw
        canSteer
        deleted={null}
        deliveries={attempts}
        header={null}
        onRetry={() => {}}
        targetName="planner"
        turnID="turn-1"
      />
    </ul>
  );
}

// A row an older writer left can hold both the session's reply and a Stop's withdrawal. The
// reply means the Send reached the session, so the card reads it answered, not withdrawn.
test("a delivery holding both a stored reply and a withdrawal reads answered", () => {
  const attempts = deliveryAttempts(
    [
      {
        ...messageDeliveryFields(),
        accepted_as: "user_turn",
        accepted_at: "2026-10-12T01:00:05Z",
        attempt: 1,
        created_at: "2026-10-12T01:00:00Z",
        delivery: "steer",
        envelope_id: "envelope-1",
        error: null,
        message_id: "message-1",
        reply_id: "reply-1",
        session_id: "planner",
        state: "sent",
        withdrawn_at: "2026-10-12T01:00:06Z",
      },
    ],
    "planner"
  );
  const view = render(card(attempts));
  try {
    expect(screen.getByText("Answered")).toBeInTheDocument();
    expect(
      screen.queryByText("A stop withdrew this message before it ran.")
    ).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});
