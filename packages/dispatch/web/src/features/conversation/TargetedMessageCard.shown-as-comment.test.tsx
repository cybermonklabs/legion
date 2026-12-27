import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import type { Actor, MessageDelivery } from "../../api/types";
import { deliveryAttempts } from "../agents/attempts";
import { messageDeliveryFields } from "../agents/delivery-fixture";
import { duplicateText } from "./delivery";
import { TargetedMessageCard } from "./TargetedMessageCard";

const line =
  "Shown as an ordinary comment. This agent cannot answer side questions until its plugin is updated. To ask now, mention it in a new comment.";

const stored = {
  ...messageDeliveryFields(),
  attempt: 1,
  created_at: "2026-12-27T00:00:00Z",
  delivery: "btw",
  envelope_id: "envelope-1",
  error: null,
  message_id: "message-1",
  reply_id: null,
  session_id: "s1",
  state: "sent",
};

const shown = { ...stored, shown_as_comment: true };
const fromAnOlderServer = {
  ...stored,
  error_session_id: undefined,
  shown_as_comment: undefined,
};

function card(rows: readonly object[], answeredBy?: Actor) {
  return (
    <MemoryRouter future={{ v7_relativeSplatPath: true, v7_startTransition: true }}>
      <QueryClientProvider client={new QueryClient()}>
        <ul>
          <TargetedMessageCard
            answeredBy={answeredBy}
            body={<p>Is the second part ready?</p>}
            capabilities={{ judged: ["aside", "btw", "steer"] }}
            deleted={null}
            deliveries={deliveryAttempts(rows as MessageDelivery[], "planner", "session:s1")}
            header={null}
            onRetry={() => {}}
            targetName="planner"
            turnID="turn-1"
          />
        </ul>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

test.each([
  ["a sent attempt", [shown], 1],
  ["a repeat of a shown one", [shown, { ...shown, attempt: 2, duplicate: true }], 2],
  ["an earlier attempt before a Send", [shown, { ...stored, attempt: 2, delivery: "steer" }], 1],
  ["an attempt that was not shown so", [{ ...shown, shown_as_comment: false }], 0],
  ["an attempt of an older server", [fromAnOlderServer], 0],
  ["an attempt with an answer", [{ ...shown, reply_id: "reply-1" }], 0],
  ["a failed attempt", [{ ...shown, error: "project_not_held", state: "failed" }], 0],
  ["a queued attempt", [{ ...shown, state: "queued" }], 0],
])("%s has the line of a side question shown as a comment %#", (_name, rows, times) => {
  const view = render(card(rows));
  try {
    expect(screen.queryAllByText(line)).toHaveLength(times);
  } finally {
    view.unmount();
  }
});

test("an answered message has no line, and a repeat with no line keeps its words", () => {
  const answered = render(card([shown], { id: "s1", kind: "session" }));
  expect(screen.queryByText(line)).toBeNull();
  answered.unmount();

  const repeat = render(card([{ ...stored, delivery: "steer", duplicate: true }]));
  expect(screen.getByText(duplicateText)).toBeTruthy();
  repeat.unmount();
});
