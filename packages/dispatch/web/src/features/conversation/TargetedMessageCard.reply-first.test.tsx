import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";

import type { MessageDelivery } from "../../api/types";
import { deliveryAttempts } from "../agents/attempts";
import { messageDeliveryFields } from "../agents/delivery-fixture";
import type { TargetedMessageAttempt } from "./DeliveryStatus";
import { TargetedMessageCard } from "./TargetedMessageCard";

function card(attempts: readonly TargetedMessageAttempt[]) {
  return (
    <ul>
      <TargetedMessageCard
        body={<p>Ship it.</p>}
        capabilities={{ judged: ["aside", "btw", "steer"] }}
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

function acceptedRow(overrides: Partial<MessageDelivery> = {}): MessageDelivery {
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

function row(overrides: Partial<MessageDelivery> = {}): MessageDelivery {
  return acceptedRow({ withdrawn_at: "2026-10-12T01:00:06Z", ...overrides });
}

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
          ...(receipt === "legacy" ? {} : { write_receipt: receipt }),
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
  const held = acceptedRow({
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
    const held = acceptedRow({
      handoff: "pending",
      write_receipt: end === "expired" ? "unconfirmed" : "pending",
      ...(end === "expired" ? { write_receipt_expired_at: "2026-10-12T01:00:06Z" } : {}),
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
  const held = acceptedRow({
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
  "Claude Code cannot tell whether this message reached the session. It may already have arrived, so it was not sent again. If you send it again, it may run twice.";
const UNDECIDED_INPUT =
  "Held: the session has not confirmed whether this message arrived. Sending it again may run it twice.";
const WAITING = "Waiting for the session to confirm a transcript write or store a reply.";

for (const receipt of ["pending", "legacy"] as const) {
  test(`a live ${receipt} attempt held as the undecided input reads its held line alone in place of the waiting line, with no Retry`, () => {
    const held = acceptedRow({
      ...(receipt === "legacy" ? {} : { write_receipt: receipt }),
      held_reason: "undecided_input",
    });
    const view = render(card(deliveryAttempts([held], "planner", "session:planner")));
    try {
      expect(screen.getByText(UNDECIDED_INPUT)).toBeInTheDocument();
      expect(screen.queryByText(NOT_YET_KNOWN)).not.toBeInTheDocument();
      expect(screen.queryByText(WAITING)).not.toBeInTheDocument();
      expect(screen.queryByText(/Delivered to/)).not.toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
      if (receipt === "pending") {
        view.rerender(
          card(deliveryAttempts([{ ...held, held_reason: null }], "planner", "session:planner"))
        );
        expect(screen.getByText(WAITING)).toBeInTheDocument();
        expect(screen.queryByText(/^Held:/)).not.toBeInTheDocument();
      }
    } finally {
      view.unmount();
    }
  });
}

test("an attempt awaiting its take reads the waiting line alone; behind the undecided input it adds its held line", () => {
  const awaiting = acceptedRow({
    write_receipt: "pending",
    held_reason: "awaiting_take",
  });
  const view = render(card(deliveryAttempts([awaiting], "planner", "session:planner")));
  try {
    expect(screen.getByText(WAITING)).toBeInTheDocument();
    expect(screen.queryByText(/^Held:/)).not.toBeInTheDocument();
    expect(screen.queryByText(/Delivered to/)).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    view.rerender(
      card(
        deliveryAttempts(
          [{ ...awaiting, held_reason: "behind_undecided" }],
          "planner",
          "session:planner"
        )
      )
    );
    expect(screen.getByText(WAITING)).toBeInTheDocument();
    expect(
      screen.getByText("Held: waiting behind an earlier message the session has not confirmed")
    ).toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

function endedCard(end: "gone" | "expired", overrides: Partial<MessageDelivery>, receipt = true) {
  const attempt = acceptedRow({
    ...(receipt ? { write_receipt: end === "expired" ? "unconfirmed" : "pending" } : {}),
    ...(end === "expired" ? { write_receipt_expired_at: "2026-10-12T02:00:00Z" } : {}),
    state: end === "expired" ? "failed" : "sent",
    error: end === "expired" ? "The session ended without confirming a transcript write." : null,
    ...overrides,
  });
  return card(
    end === "gone"
      ? deliveryAttempts([attempt], "planner", "session:planner", [{ session_id: "reviewer" }])
      : deliveryAttempts([attempt], "planner", "session:planner")
  );
}

for (const end of ["gone", "expired"] as const) {
  test(`a ${end} session's undecided input reads its held line alone, not the late-resume words`, () => {
    const view = render(endedCard(end, { held_reason: "undecided_input" }));
    try {
      expect(screen.getByText(UNDECIDED_INPUT)).toBeInTheDocument();
      expect(
        screen.queryByText(/It may still arrive if the session resumes/)
      ).not.toBeInTheDocument();
      expect(screen.queryByText(WAITING)).not.toBeInTheDocument();
      expect(screen.queryByText(/^Failed:/)).not.toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
      view.rerender(endedCard(end, { handoff: "pending", held_reason: "behind_undecided" }));
      expect(screen.getByText(/It may still arrive if the session resumes/)).toBeInTheDocument();
      expect(
        screen.getByText("Held: waiting behind an earlier message the session has not confirmed")
      ).toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    } finally {
      view.unmount();
    }
  });
}

for (const end of ["gone", "expired"] as const) {
  test(`a ${end} session's Send awaiting its take reads the undecided input's held line, not the waiting line`, () => {
    const view = render(endedCard(end, { held_reason: "awaiting_take" }));
    try {
      expect(screen.getByText(UNDECIDED_INPUT)).toBeInTheDocument();
      expect(screen.queryByText(WAITING)).not.toBeInTheDocument();
      expect(
        screen.queryByText(/It may still arrive if the session resumes/)
      ).not.toBeInTheDocument();
      expect(screen.queryByText(/^Failed:/)).not.toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
      view.rerender(
        endedCard(end, { held_reason: "awaiting_take", reply_reason: "transcript_unread" })
      );
      const held = screen.getByText(UNDECIDED_INPUT);
      const reply = screen.getByText(NOT_YET_KNOWN);
      expect(held.compareDocumentPosition(reply) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
      expect(screen.queryByText(WAITING)).not.toBeInTheDocument();
      expect(
        screen.queryByText(/It may still arrive if the session resumes/)
      ).not.toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    } finally {
      view.unmount();
    }
  });
}

function codedReply(overrides: Partial<MessageDelivery> = {}): MessageDelivery {
  return acceptedRow({
    write_receipt: "pending",
    held_reason: "undecided_input",
    held_at: "2026-10-12T01:00:30Z",
    reply_reason: "transcript_unread",
    ...overrides,
  });
}

test("a cannot-tell reply on the undecided input reads not yet known with its held line, no Failed: and no Retry", () => {
  const view = render(card(deliveryAttempts([codedReply()], "planner", "session:planner")));
  try {
    expect(screen.getByText(NOT_YET_KNOWN)).toBeInTheDocument();
    expect(screen.getByText(UNDECIDED_INPUT)).toBeInTheDocument();
    expect(screen.queryByText(WAITING)).not.toBeInTheDocument();
    expect(screen.queryByText(/^Failed:/)).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("a cannot-tell reply with no hold reads not yet known from its code alone; without the code it reads Failed:", () => {
  const unheld = codedReply({ held_reason: null, held_at: null });
  const view = render(card(deliveryAttempts([unheld], "planner", "session:planner")));
  try {
    expect(screen.getByText(NOT_YET_KNOWN)).toBeInTheDocument();
    expect(screen.getByText(WAITING)).toBeInTheDocument();
    expect(screen.queryByText(/^Held:/)).not.toBeInTheDocument();
    expect(screen.queryByText(/^Failed:/)).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    const failed = acceptedRow({
      write_receipt: "pending",
      state: "failed",
      error: NOT_YET_KNOWN,
    });
    view.rerender(card(deliveryAttempts([failed], "planner", "session:planner")));
    expect(screen.getByText(`Failed: ${NOT_YET_KNOWN}`)).toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

for (const end of ["live", "gone"] as const) {
  test(`a ${end} session's cannot-tell reply to a never-accepted attempt heads its card, with no waiting line`, () => {
    const unaccepted = acceptedRow({
      accepted_as: null,
      accepted_at: null,
      held_reason: null,
      held_at: null,
      reply_reason: "transcript_unread",
    });
    const listed = end === "live" ? "planner" : "reviewer";
    const view = render(
      card(deliveryAttempts([unaccepted], "planner", "session:planner", [{ session_id: listed }]))
    );
    try {
      expect(screen.getByText(NOT_YET_KNOWN)).toHaveClass("font-semibold");
      expect(screen.queryByText(WAITING)).not.toBeInTheDocument();
      expect(screen.queryByText(/^Held:|^Failed:|^Sent to/)).not.toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Use BTW instead" })).toBeInTheDocument();
    } finally {
      view.unmount();
    }
  });
}

for (const end of ["live", "gone"] as const) {
  for (const held of [false, true]) {
    test(`a ${end} session's cannot-tell reply to an older plugin's acceptance${held ? " held as the undecided input" : ""} reads not yet known, never Delivered`, () => {
      const accepted = acceptedRow({
        ...(held
          ? { held_at: "2026-10-12T01:00:30Z", held_reason: "undecided_input" as const }
          : {}),
      });
      const listed = end === "live" ? "planner" : "reviewer";
      const drawn = (attempt: MessageDelivery) =>
        card(deliveryAttempts([attempt], "planner", "session:planner", [{ session_id: listed }]));
      const view = render(drawn(accepted));
      try {
        if (held || end === "gone") {
          expect(screen.getByText(UNDECIDED_INPUT)).toBeInTheDocument();
          expect(screen.queryByText(/Delivered to/)).not.toBeInTheDocument();
        } else {
          expect(screen.getByText(/Delivered to/)).toBeInTheDocument();
        }
        expect(screen.queryByText(NOT_YET_KNOWN)).not.toBeInTheDocument();
        view.rerender(drawn({ ...accepted, reply_reason: "transcript_unread" }));
        expect(screen.getByText(NOT_YET_KNOWN)).toBeInTheDocument();
        expect(screen.getByText(held ? UNDECIDED_INPUT : WAITING)).toBeInTheDocument();
        expect(screen.queryByText(/Delivered to/)).not.toBeInTheDocument();
        expect(screen.queryByText(/^Failed:/)).not.toBeInTheDocument();
        expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
      } finally {
        view.unmount();
      }
    });
  }
}

test("a cannot-tell reply ranks above Dispatch's own expiry and a gone session; without it the expiry shows", () => {
  const expired = codedReply({
    handoff: "pending",
    write_receipt: "unconfirmed",
    write_receipt_expired_at: "2026-10-12T02:00:00Z",
    state: "failed",
    error:
      "Not delivered: the session ended without confirming a transcript write or storing a reply. It may still receive this message if it resumes.",
  });
  const { reply_reason: _replyReason, ...uncoded } = expired;
  const view = render(card(deliveryAttempts([expired], "planner", "session:planner", [])));
  try {
    expect(screen.getByText(NOT_YET_KNOWN)).toBeInTheDocument();
    expect(screen.getByText(UNDECIDED_INPUT)).toBeInTheDocument();
    expect(
      screen.queryByText(/It may still arrive if the session resumes/)
    ).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    view.rerender(
      card(
        deliveryAttempts(
          [{ ...uncoded, held_reason: null, held_at: null }],
          "planner",
          "session:planner",
          []
        )
      )
    );
    expect(screen.getByText(/It may still arrive if the session resumes/)).toBeInTheDocument();
    expect(screen.queryByText(NOT_YET_KNOWN)).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("a written receipt or a reply after a cannot-tell reply reads decided, not not yet known", () => {
  const view = render(card(deliveryAttempts([codedReply()], "planner", "session:planner")));
  try {
    expect(screen.getByText(NOT_YET_KNOWN)).toBeInTheDocument();
    const written = codedReply({
      write_receipt: "written",
      written_at: "2026-10-12T01:01:00Z",
      held_reason: null,
      held_at: null,
    });
    view.rerender(card(deliveryAttempts([written], "planner", "session:planner")));
    expect(screen.getByText(/Delivered to/)).toBeInTheDocument();
    expect(screen.queryByText(NOT_YET_KNOWN)).not.toBeInTheDocument();
    const answered = codedReply({ reply_id: "reply-1", held_reason: null, held_at: null });
    view.rerender(card(deliveryAttempts([answered], "planner", "session:planner")));
    expect(screen.getByText("Answered")).toBeInTheDocument();
    expect(screen.queryByText(NOT_YET_KNOWN)).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

const NOT_DELIVERED = /^Not delivered: the session ended without confirming a transcript write/;

for (const receipt of [true, false]) {
  test(`losing the owner without a handoff gate or take stays undecided (receipt=${receipt})`, () => {
    const view = render(endedCard("gone", { held_reason: null }, receipt));
    try {
      expect(screen.getByText(UNDECIDED_INPUT)).toBeInTheDocument();
      expect(screen.queryByText(/^Delivered to|^Not delivered|^Failed:/)).not.toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
      view.rerender(endedCard("gone", { write_receipt: "written" }));
      expect(screen.getByText(/Delivered to/)).toBeInTheDocument();
      expect(screen.queryByText(UNDECIDED_INPUT)).not.toBeInTheDocument();
    } finally {
      view.unmount();
    }
  });
}

test("a gone session's Send queued behind its running turn, its handoff never recorded, reads not delivered", () => {
  const view = render(endedCard("gone", { handoff: "pending", held_reason: null }));
  try {
    expect(screen.getByText(NOT_DELIVERED)).toBeInTheDocument();
    expect(screen.queryByText(WAITING)).not.toBeInTheDocument();
    expect(screen.queryByText(UNDECIDED_INPUT)).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

for (const hold of [null, "awaiting_take"] as const) {
  test(`a gone session's Send handed over${hold === null ? "" : " and awaiting its take"}, its handoff recorded, reads the undecided input's held line`, () => {
    const view = render(
      endedCard("gone", {
        handoff: "recorded",
        handed_over_at: "2026-10-12T01:00:06Z",
        held_reason: hold,
      })
    );
    try {
      expect(screen.getByText(UNDECIDED_INPUT)).toBeInTheDocument();
      expect(screen.queryByText(NOT_DELIVERED)).not.toBeInTheDocument();
      expect(screen.queryByText(WAITING)).not.toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    } finally {
      view.unmount();
    }
  });
}

test("a gone session's Send of a plugin that records no handoff, queued and awaiting its take, reads the undecided input's held line", () => {
  const view = render(endedCard("gone", { held_reason: "awaiting_take" }, false));
  try {
    expect(screen.getByText(UNDECIDED_INPUT)).toBeInTheDocument();
    expect(screen.queryByText(NOT_DELIVERED)).not.toBeInTheDocument();
    expect(screen.queryByText(/^Delivered to/)).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

for (const [name, taken, words] of [
  [
    "a row not saved yet",
    { reason: "row_unsaved" },
    "Taken by the session; its transcript record is not saved yet. It was not sent again.",
  ],
  [
    "its turn incomplete with the tools it recorded",
    {
      reason: "turn_incomplete",
      tool_record: "named",
      tools: ["Bash", "Read"],
      history_lost: true,
    },
    "Taken by the session; the session stopped before this turn finished. It may have started these tools: Bash, Read. The restarted session's history does not hold this message.",
  ],
  [
    "its turn incomplete with no tool use recorded",
    { reason: "turn_incomplete", tool_record: "none" },
    "Taken by the session; the session stopped before this turn finished. It recorded no tool use.",
  ],
  [
    "its turn incomplete with tools it could not record",
    { reason: "turn_incomplete", tool_record: "unknown", history_lost: true },
    "Taken by the session; the session stopped before this turn finished. The session may have started tools that Legion could not record. The restarted session's history does not hold this message.",
  ],
  [
    "its turn ended with its record not saved",
    { reason: "turn_incomplete", tool_record: "named", tools: ["Bash"], turn_ended: true },
    "Taken by the session; its transcript record was not saved. It may have started these tools: Bash.",
  ],
] satisfies [string, NonNullable<MessageDelivery["taken"]>, string][]) {
  test(`a take with ${name} reads the session's report of it, with no Retry`, () => {
    const taken_ = { write_receipt: "taken", taken } as const;
    const view = render(
      card(deliveryAttempts([acceptedRow(taken_)], "planner", "session:planner"))
    );
    try {
      expect(screen.getByText(words)).toBeInTheDocument();
      expect(screen.queryByText(/^Delivered to/)).not.toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
      view.rerender(endedCard("gone", { ...taken_, reply_reason: "transcript_unread" }));
      expect(screen.getByText(words)).toBeInTheDocument();
      expect(screen.queryByText(NOT_YET_KNOWN)).not.toBeInTheDocument();
      expect(screen.queryByText(NOT_DELIVERED)).not.toBeInTheDocument();
    } finally {
      view.unmount();
    }
  });
}
