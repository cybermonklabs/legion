import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";

import type { MessageDelivery } from "../../api/types";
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
    withdrawn_at: "2026-10-12T01:00:06Z",
    ...overrides,
  };
}

// A row an older writer left can hold both the session's reply and a Stop's withdrawal. The
// reply means the Send reached the session, so the card reads it answered, not withdrawn.
test("a delivery holding both a stored reply and a withdrawal reads answered", () => {
  const attempts = deliveryAttempts([row({ reply_id: "reply-1" })], "planner", "session:planner");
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

for (const receipt of ["pending", "legacy"] as const) {
  test(`the card shows an error reply over withdrawal with ${receipt} receipt metadata`, () => {
    const error = "The host refused the /hooks step.";
    const attempts = deliveryAttempts(
      [
        row({
          error,
          state: "failed",
          write_receipt: receipt === "legacy" ? undefined : receipt,
        }),
      ],
      "planner",
      "session:planner"
    );
    const view = render(card(attempts));
    try {
      expect(screen.getByText(`Failed: ${error}`)).toBeInTheDocument();
      expect(screen.queryByText(/A stop withdrew/)).not.toBeInTheDocument();
      expect(screen.queryByText(/Not run/)).not.toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "Send again" })).not.toBeInTheDocument();
    } finally {
      view.unmount();
    }
  });
}

test("the card keeps withdrawal above Dispatch's own expiry", () => {
  const attempts = deliveryAttempts(
    [
      row({
        error: "The session ended without confirming a transcript write.",
        state: "failed",
        write_receipt: "unconfirmed",
        write_receipt_expired_at: "2026-10-12T01:00:06Z",
      }),
    ],
    "planner",
    "session:planner"
  );
  const view = render(card(attempts));
  try {
    expect(screen.getByText("A stop withdrew this message before it ran.")).toBeInTheDocument();
    expect(screen.queryByText(/^Failed:/)).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("the delivery card shows held reasons beside the pending receipt and removes them on clear", () => {
  const held = row({
    withdrawn_at: undefined,
    write_receipt: "pending",
    held_reason: "record_unsaved",
  });
  const view = render(card(deliveryAttempts([held], "planner", "session:planner")));
  try {
    expect(
      screen.getByText("Waiting for the session to confirm a transcript write or store a reply.")
    ).toBeInTheDocument();
    expect(
      screen.getByText("Held: the session's record of this message cannot be saved yet")
    ).toBeInTheDocument();
    view.rerender(
      card(deliveryAttempts([{ ...held, held_reason: null }], "planner", "session:planner"))
    );
    expect(screen.queryByText(/^Held:/)).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

for (const end of ["gone", "expired"] as const) {
  test(`a ${end} session's held card keeps its held explanation beside the late-resume warning without Retry`, () => {
    const held = row({
      withdrawn_at: undefined,
      write_receipt: end === "expired" ? "unconfirmed" : "pending",
      write_receipt_expired_at: end === "expired" ? "2026-10-12T01:00:06Z" : undefined,
      state: end === "expired" ? "failed" : "sent",
      error: end === "expired" ? "The session ended without confirming a transcript write." : null,
      held_reason: "record_unsaved",
    });
    const attempts =
      end === "gone"
        ? deliveryAttempts([held], "planner", "session:planner", [])
        : deliveryAttempts([held], "planner", "session:planner");
    const view = render(card(attempts));
    try {
      expect(screen.getByText(/It may still arrive if the session resumes/)).toBeInTheDocument();
      expect(
        screen.getByText("Held: the session's record of this message cannot be saved yet")
      ).toBeInTheDocument();
      expect(screen.queryByText(/Delivered to/)).not.toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    } finally {
      view.unmount();
    }
  });
}

test("a held attempt without receipt metadata explains the hold rather than claiming delivery", () => {
  const held = row({
    withdrawn_at: undefined,
    write_receipt: undefined,
    held_reason: "behind_undecided",
  });
  const view = render(card(deliveryAttempts([held], "planner", "session:planner")));
  try {
    expect(
      screen.getByText("Held: waiting behind an earlier message the session has not confirmed")
    ).toBeInTheDocument();
    expect(screen.queryByText(/Delivered to/)).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

const NOT_YET_KNOWN =
  "Claude Code cannot tell whether this message reached the session. It may already have arrived. It was not sent again.";
const UNDECIDED_INPUT = "Held: the session has not confirmed whether this message arrived";

for (const receipt of ["pending", "legacy"] as const) {
  test(`a live ${receipt} attempt held as the undecided input reads not yet known with its own held line and no Retry`, () => {
    const held = row({
      withdrawn_at: undefined,
      write_receipt: receipt === "legacy" ? undefined : receipt,
      held_reason: "undecided_input",
    });
    const view = render(card(deliveryAttempts([held], "planner", "session:planner")));
    try {
      expect(screen.getByText(NOT_YET_KNOWN)).toBeInTheDocument();
      expect(screen.getByText(UNDECIDED_INPUT)).toBeInTheDocument();
      expect(
        screen.queryByText("Waiting for the session to confirm a transcript write or store a reply.")
      ).not.toBeInTheDocument();
      expect(screen.queryByText(/Delivered to/)).not.toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    } finally {
      view.unmount();
    }
  });
}

test("a gone session's undecided input keeps today's late-resume words beside its held line", () => {
  const held = row({
    withdrawn_at: undefined,
    write_receipt: "pending",
    held_reason: "undecided_input",
  });
  const view = render(card(deliveryAttempts([held], "planner", "session:planner", [])));
  try {
    expect(screen.getByText(/It may still arrive if the session resumes/)).toBeInTheDocument();
    expect(screen.getByText(UNDECIDED_INPUT)).toBeInTheDocument();
    expect(screen.queryByText(NOT_YET_KNOWN)).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});
