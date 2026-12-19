import { afterEach, beforeAll, test as bunTest, expect, spyOn } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { api } from "../../api/client";
import type { Agent, Message, MessageDelivery, MessageRead } from "../../api/types";
import { messageDeliveryFields } from "../agents/delivery-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { plannerAgentRow } from "../threads/replies-fixture";
import { ThreadRowCard } from "./ThreadRowCard";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** Every API mock a test installed, restored after it. */
const restores: { mockRestore: () => void }[] = [];

afterEach(() => {
  for (const mock of restores.splice(0)) {
    mock.mockRestore();
  }
  window.localStorage.clear();
});

/** A row whose body ends by unmounting the card inside act, as `ThreadBody.test.tsx`'s rows do:
 *  the card's composer holds a real timer that would otherwise fire outside act. */
const test = (name: string, body: () => Promise<void>): void =>
  bunTest(name, async () => {
    try {
      await body();
    } finally {
      cleanup();
    }
  });

function spy<K extends keyof typeof api>(name: K, value: unknown): void {
  restores.push(spyOn(api, name).mockResolvedValue(value as never));
}

const session: Agent = {
  capabilities: ["steer", "btw"],
  dir: "/work",
  held_reason: null,
  host: "box",
  last_activity: "2026-10-12T00:00:00Z",
  last_seen: Date.now(),
  machine_id: "box",
  open_asks: 0,
  roles: [],
  session_id: "planner",
  state: "live",
  title: "Planner",
};

function message(id: string, body: string, overrides: Partial<Message> = {}): Message {
  return {
    author: { id: "alice", kind: "user" },
    body,
    broadcast_id: null,
    created_at: "2026-10-12T00:00:00Z",
    deliveries: [],
    ...messageCorrectionFields(),
    id,
    in_reply_to: null,
    issue_key: null,
    reply_block: null,
    target: "session:planner",
    ...overrides,
  };
}

/** Alice's follow-up to the planner, accepted as a turn, with a withdrawal and optional reply or
 *  failure facts an older writer can leave beside it. Drawn in the Inbox's Agent row card. */
function readWithdrawnSend(answered: boolean, overrides: Partial<MessageDelivery> = {}): void {
  spy("listAgents", [session]);
  spy("listAgentMessages", [
    {
      message: message("message-1", "Have a look at the build"),
      replies: [
        message("reply-1", "Running it now.", {
          created_at: "2026-10-12T01:00:00Z",
          deliveries: [
            {
              ...messageDeliveryFields(),
              accepted_as: "user_turn",
              accepted_at: "2026-10-12T01:00:05Z",
              attempt: 1,
              created_at: "2026-10-12T01:00:01Z",
              delivery: "steer",
              envelope_id: "envelope-1",
              error: null,
              message_id: "reply-1",
              reply_id: answered ? "answer-1" : null,
              session_id: "planner",
              state: "sent",
              withdrawn_at: "2026-10-12T01:00:06Z",
              ...overrides,
            },
          ],
          in_reply_to: "message-1",
        }),
        ...(answered
          ? [
              message("answer-1", "It ran green.", {
                author: { id: "planner", kind: "session" },
                created_at: "2026-10-12T01:00:07Z",
                in_reply_to: "reply-1",
              }),
            ]
          : []),
      ],
    } satisfies MessageRead,
  ]);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <ThreadRowCard thread={plannerAgentRow({ unread_reply_ids: [] })} />
      </QueryClientProvider>
    </MemoryRouter>
  );
}

// A reply means the Send reached the session, so a withdrawal beside it is no Stop's withdrawal of
// that Send: the turn says nothing of a stop.
test("a Send the session answered draws no withdrawal, though its attempt holds one", async () => {
  readWithdrawnSend(true);
  const body = await screen.findByTestId("inbox-thread-agent");
  await waitFor(() => expect(body.textContent).toContain("It ran green."));
  expect(screen.queryByTestId("agent-reply-withdrawn")).not.toBeInTheDocument();
});

test("a Send a Stop withdrew before any reply still says the stop withdrew it", async () => {
  readWithdrawnSend(false);
  expect(await screen.findByTestId("agent-reply-withdrawn")).toHaveTextContent(
    "A stop withdrew this message before it ran."
  );
});

for (const receipt of ["pending", "legacy"] as const) {
  test(`the Inbox shows an error reply over withdrawal with ${receipt} receipt metadata`, async () => {
    const error = "The host refused the /hooks step.";
    readWithdrawnSend(false, {
      error,
      state: "failed",
      ...(receipt === "legacy" ? {} : { write_receipt: receipt }),
    });
    await screen.findByText("Running it now.");
    expect(screen.getByText(`Failed: ${error}`)).toBeInTheDocument();
    expect(screen.queryByTestId("agent-reply-withdrawn")).not.toBeInTheDocument();
    expect(screen.queryByText("Not run")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Send again" })).not.toBeInTheDocument();
  });
}

test("the Inbox keeps withdrawal above Dispatch's own expiry", async () => {
  readWithdrawnSend(false, {
    error: "The session ended without confirming a transcript write.",
    state: "failed",
    write_receipt: "unconfirmed",
    write_receipt_expired_at: "2026-10-12T01:00:06Z",
  });
  expect(await screen.findByTestId("agent-reply-withdrawn")).toBeInTheDocument();
  expect(screen.queryByText(/^Failed:/)).not.toBeInTheDocument();
});
