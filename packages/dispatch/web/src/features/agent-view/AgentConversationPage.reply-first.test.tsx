import { afterEach, beforeAll, beforeEach, expect, spyOn, test } from "bun:test";
import type { AgentConversationRead } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, within } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter, Route, Routes, useParams } from "react-router-dom";

import { type FakeLiveSockets, installFakeLiveSockets } from "../../__tests__/live-socket-harness";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { answerRegistry, seedChunk } from "../../__tests__/registry-states";
import { answerAgentStates } from "../../__tests__/send-answers";
import { api } from "../../api/client";
import { useEventFeed } from "../../api/event-feed";
import { liveSocketFor } from "../../api/live-socket";
import type { Agent, Message, MessageDelivery } from "../../api/types";
import { messageDeliveryFields } from "../agents/delivery-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { AgentConversationPage } from "./AgentConversationPage";
import { liveViewsOf } from "./live-views";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

const SESSION = "01a0e090-4848-7473-acc5-fc96e6a646d3";

const agent: Agent = {
  capabilities: ["aside", "btw", "steer"],
  dir: "/workspaces/planner",
  host: "planner-host",
  held_reason: null,
  last_activity: null,
  last_seen: Date.now(),
  machine_id: "planner-host",
  open_asks: 0,
  roles: [],
  session_id: SESSION,
  state: "live",
  title: "Planner",
};

const spies: { mockRestore: () => void }[] = [];
const clients: QueryClient[] = [];
let sockets: FakeLiveSockets;

beforeEach(() => {
  sockets = installFakeLiveSockets();
});

afterEach(() => {
  cleanup();
  for (const spy of spies.splice(0)) spy.mockRestore();
  for (const client of clients.splice(0)) {
    liveViewsOf(client).signOut("sami");
    liveSocketFor(client).close();
  }
  window.sessionStorage.removeItem("dispatch.agents.open:sami");
  window.sessionStorage.removeItem("dispatch.agents.last-live:sami");
  sockets.restore();
});

function message(id: string, body: string, overrides: Partial<Message> = {}): Message {
  return {
    author: { id: "sami", kind: "user" },
    body,
    broadcast_id: null,
    created_at: "2026-09-27T21:16:15Z",
    deliveries: [],
    ...messageCorrectionFields(),
    id,
    in_reply_to: null,
    issue_key: null,
    reply_block: null,
    target: `session:${SESSION}`,
    ...overrides,
  };
}

/** Sami's Send to SESSION, accepted as a turn, with a withdrawal and optional reply or failure
 *  facts an older writer can leave beside it. */
function withdrawnSend(
  answered: boolean,
  overrides: Partial<MessageDelivery> = {}
): AgentConversationRead {
  return {
    message: message("m1", "Queued for the session", {
      deliveries: [
        {
          ...messageDeliveryFields(),
          accepted_as: "user_turn",
          accepted_at: "2026-09-27T21:16:16Z",
          attempt: 1,
          created_at: "2026-09-27T21:16:15Z",
          delivery: "steer",
          envelope_id: "envelope-m1",
          error: null,
          message_id: "m1",
          reply_id: answered ? "r1" : null,
          session_id: SESSION,
          state: "sent",
          withdrawn_at: "2026-09-27T21:16:17Z",
          ...overrides,
        },
      ],
    }),
    replies: answered
      ? [
          message("r1", "It ran green.", {
            author: { id: SESSION, kind: "session" },
            created_at: "2026-09-27T21:16:18Z",
            in_reply_to: "m1",
          }),
        ]
      : [],
  };
}

/** The page as the shell mounts it: the session the address names, in front, keyed by that
 *  session, as `AgentConversationPage.test.tsx` mounts it. */
function LiveView(): ReactNode {
  const { sessionId = "" } = useParams<{ sessionId: string }>();
  return <AgentConversationPage front key={sessionId} sessionId={sessionId} />;
}

function EventFeed(): null {
  useEventFeed();
  return null;
}

/** SESSION's live view, signed in as sami, reading `read` as its stored conversation and `agents`
 *  as the listener's sessions, with the page's event feed where `events`. */
function openLiveView(
  read: AgentConversationRead,
  agents: Agent[] | (() => Agent[]) = [agent],
  events = false
): QueryClient {
  const registry = answerRegistry(agents);
  spies.push(
    spyOn(api, "whoAmI").mockResolvedValue({ event_head: "0", kind: "user", login: "sami" }),
    registry.listAgents,
    registry.listAgentStates,
    spyOn(api, "listAgentMessages").mockResolvedValue([read]),
    spyOn(api, "getMyAgentState").mockResolvedValue({}),
    spyOn(api, "getInbox").mockResolvedValue([]),
    spyOn(api, "listIssues").mockResolvedValue([]),
    spyOn(api, "listProjects").mockResolvedValue([])
  );
  // The reply the page shows is read as it is shown, and that read mark is the page's one write.
  answerAgentStates().mockImplementation(async (_session, input) => ({
    cleared_before: input.cleared_before ?? undefined,
    read_through: input.read_through ?? undefined,
    unread_replies: 0,
  }));
  const client = new QueryClient({
    defaultOptions: { queries: { gcTime: 0, retry: false, staleTime: 0 } },
  });
  clients.push(client);
  render(
    <MemoryRouter initialEntries={[`/agents/${SESSION}/live`]}>
      <QueryClientProvider client={client}>
        <Routes>
          <Route element={<LiveView />} path="/agents/:sessionId/live" />
        </Routes>
        {events ? <EventFeed /> : null}
      </QueryClientProvider>
    </MemoryRouter>
  );
  return client;
}

// A reply means the Send reached the session, so a withdrawal beside it is no Stop's withdrawal of
// that Send: its turn is not marked Not run and offers no Send again.
test("a Send the session answered reads as run in the live transcript, though its attempt holds a withdrawal", async () => {
  openLiveView(withdrawnSend(true));
  const thread = await screen.findByTestId("agent-thread");
  await within(thread).findByText("Queued for the session");
  await within(thread).findAllByTestId("agent-dispatch-reply");
  expect(screen.queryByText("Not run")).not.toBeInTheDocument();
  expect(screen.queryByRole("button", { name: "Send again" })).not.toBeInTheDocument();
});

test("a Send a Stop withdrew before any reply still reads Not run with Send again", async () => {
  openLiveView(withdrawnSend(false));
  expect(await screen.findByText("Not run")).toBeInTheDocument();
  expect(screen.getByRole("button", { name: "Send again" })).toBeInTheDocument();
});

for (const receipt of ["pending", "legacy"] as const) {
  test(`the live transcript shows an error reply over withdrawal with ${receipt} receipt metadata`, async () => {
    const error = "The host refused the /hooks step.";
    openLiveView(
      withdrawnSend(false, {
        error,
        state: "failed",
        write_receipt: receipt === "legacy" ? undefined : receipt,
      })
    );
    await screen.findByText("Queued for the session");
    expect(screen.getByText(`Failed: ${error}`)).toBeInTheDocument();
    expect(screen.queryByText("Not run")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Send again" })).not.toBeInTheDocument();
  });
}

test("the live transcript keeps withdrawal above Dispatch's own expiry", async () => {
  openLiveView(
    withdrawnSend(false, {
      error: "The session ended without confirming a transcript write.",
      state: "failed",
      write_receipt: "unconfirmed",
      write_receipt_expired_at: "2026-09-27T21:16:17Z",
    })
  );
  expect(await screen.findByText("Not run")).toBeInTheDocument();
  expect(screen.getByRole("button", { name: "Send again" })).toBeInTheDocument();
  expect(screen.queryByText(/^Failed:/)).not.toBeInTheDocument();
});

for (const reason of ["record_unsaved", "behind_undecided"] as const) {
  test(`the live view replays and clears an attempt held for ${reason}`, async () => {
    const read = withdrawnSend(false, {
      withdrawn_at: undefined,
      write_receipt: "pending",
      held_reason: reason,
      held_at: "2026-09-27T21:16:17Z",
    });
    const explanation =
      reason === "record_unsaved"
        ? "Held: the session's record of this message cannot be saved yet"
        : "Held: waiting behind an earlier message the session has not confirmed";
    try {
      openLiveView(read);
      expect(await screen.findByText(explanation)).toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
      cleanup();
      const reloaded = openLiveView(structuredClone(read));
      expect(await screen.findByText(explanation)).toBeInTheDocument();
      const cleared = structuredClone(read);
      const clearedDelivery = cleared.message.deliveries?.[0];
      if (clearedDelivery === undefined) throw new Error("expected delivery");
      Object.assign(clearedDelivery, { held_reason: null, held_at: null });
      await act(async () => {
        reloaded.setQueryData(["agents", SESSION, "messages"], [cleared]);
      });
      expect(
        await screen.findByText(
          "Waiting for the session to confirm a transcript write or store a reply."
        )
      ).toBeInTheDocument();
      expect(screen.queryByText(explanation)).not.toBeInTheDocument();
    } finally {
      cleanup();
    }
  });
}

const NOT_YET_KNOWN =
  "Claude Code cannot tell whether this message reached the session. It may already have arrived, so it was not sent again. If you send it again, it may run twice.";
const UNDECIDED_INPUT =
  "Held: the session has not confirmed whether this message arrived. Sending it again may run it twice.";
const WAITING = "Waiting for the session to confirm a transcript write or store a reply.";

// The live undecided input shows one line, its held line in the waiting line's place, on the
// first read and after a reload.
test("the live view shows the undecided input as its held line alone, and replays it", async () => {
  const read = withdrawnSend(false, {
    withdrawn_at: undefined,
    write_receipt: "pending",
    held_reason: "undecided_input",
    held_at: "2026-09-27T21:16:17Z",
  });
  try {
    for (const pass of ["first read", "reload"]) {
      openLiveView(structuredClone(read));
      expect(await screen.findByText(UNDECIDED_INPUT), pass).toBeInTheDocument();
      expect(screen.queryByText(NOT_YET_KNOWN), pass).not.toBeInTheDocument();
      expect(screen.queryByText(WAITING), pass).not.toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "Retry" }), pass).not.toBeInTheDocument();
      cleanup();
    }
  } finally {
    cleanup();
  }
});

/** How a Send's session stands for its live row: listed, as it left the live list while the view
 *  was open, off the list when the view opened (a session that stopped, was suspended or is only
 *  unlisted), or listed while Dispatch's gone deadline expired the attempt. */
const WHEN = {
  live: "while its session lives",
  left: "once its session leaves the live list",
  unlisted: "in a view opened with its session off the live list",
  expired: "once Dispatch's expiry passes",
} as const;

const ENDED = ["left", "unlisted", "expired"] as const;

/** SESSION's live view of Sami's accepted Send, whose attempt carries `overrides`, as `when` says,
 *  where `live` is the line the row shows while the session is listed. It resolves once the view
 *  shows the session off the live list, or otherwise the Send. */
async function openSend(
  when: keyof typeof WHEN,
  live: string,
  overrides: Partial<MessageDelivery>
): Promise<void> {
  const expired = when === "expired";
  const read = withdrawnSend(false, {
    withdrawn_at: undefined,
    write_receipt: expired ? "unconfirmed" : "pending",
    write_receipt_expired_at: expired ? "2026-09-27T22:16:16Z" : undefined,
    state: expired ? "failed" : "sent",
    error: expired ? "The session ended without confirming a transcript write." : null,
    held_at: "2026-09-27T21:16:17Z",
    ...overrides,
  });
  const client = openLiveView(read, when === "unlisted" ? [] : [agent]);
  await screen.findByText("Queued for the session");
  if (when === "left") {
    expect(await screen.findByText(live)).toBeInTheDocument();
    await act(async () => {
      seedChunk(client, [`session:${SESSION}`], []);
    });
  }
  if (when === "left" || when === "unlisted") await screen.findByTestId("agent-not-listed");
}

// The undecided input keeps its held line alone once its session is gone or Dispatch's expiry
// passes: never the late-resume words, and no Retry.
for (const when of ENDED) {
  test(`the undecided input reads its held line alone in the live row ${WHEN[when]}`, async () => {
    try {
      await openSend(when, UNDECIDED_INPUT, { held_reason: "undecided_input" });
      expect(screen.getByText(UNDECIDED_INPUT)).toBeInTheDocument();
      expect(screen.queryByText(WAITING)).not.toBeInTheDocument();
      expect(
        screen.queryByText(/It may still arrive if the session resumes/)
      ).not.toBeInTheDocument();
      expect(screen.queryByText(NOT_YET_KNOWN)).not.toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    } finally {
      cleanup();
    }
  });
}

// A Send awaiting its take was handed to the session too, so once its session is gone or
// Dispatch's expiry passes it may already have arrived: it reads the undecided input's held line
// in the waiting line's place, and with a cannot-tell reply that line above the reply's words,
// never the late-resume words, and no Retry.
for (const coded of [false, true]) {
  for (const when of ENDED) {
    test(`a Send awaiting its take${coded ? " with a cannot-tell reply" : ""} reads the undecided input's held line in the live row ${WHEN[when]}`, async () => {
      try {
        await openSend(when, coded ? NOT_YET_KNOWN : WAITING, {
          held_reason: "awaiting_take",
          ...(coded ? { reply_reason: "transcript_unread" as const } : {}),
        });
        const held = screen.getByText(UNDECIDED_INPUT);
        if (coded) {
          const reply = screen.getByText(NOT_YET_KNOWN);
          expect(
            held.compareDocumentPosition(reply) & Node.DOCUMENT_POSITION_FOLLOWING
          ).toBeTruthy();
        } else {
          expect(screen.queryByText(NOT_YET_KNOWN)).not.toBeInTheDocument();
        }
        expect(screen.queryByText(WAITING)).not.toBeInTheDocument();
        expect(
          screen.queryByText(/It may still arrive if the session resumes/)
        ).not.toBeInTheDocument();
        expect(screen.queryByText(/^Failed:/)).not.toBeInTheDocument();
        expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
      } finally {
        cleanup();
      }
    });
  }
}

// A Send of a session that records its handoffs reads, once its session left the live list, by
// that record alone in the live row: handed over, the undecided input's held line; never handed
// over, as one queued behind the session's running turn is, the late-resume words. No Retry.
for (const when of ["left", "unlisted"] as const) {
  test(`a Send whose handoff is recorded reads the undecided input's held line in the live row ${WHEN[when]}`, async () => {
    try {
      await openSend(when, WAITING, {
        handoff: "recorded",
        handed_over_at: "2026-09-27T21:16:18Z",
      });
      expect(screen.getByText(UNDECIDED_INPUT)).toBeInTheDocument();
      expect(screen.queryByText(WAITING)).not.toBeInTheDocument();
      expect(
        screen.queryByText(/It may still arrive if the session resumes/)
      ).not.toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    } finally {
      cleanup();
    }
  });
  test(`a Send whose handoff was never recorded reads the late-resume words in the live row ${WHEN[when]}`, async () => {
    try {
      await openSend(when, WAITING, { handoff: "pending" });
      expect(screen.getByText(/It may still arrive if the session resumes/)).toBeInTheDocument();
      expect(screen.queryByText(UNDECIDED_INPUT)).not.toBeInTheDocument();
      expect(screen.queryByText(WAITING)).not.toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    } finally {
      cleanup();
    }
  });
}

// An attempt never accepted as a turn never waited on a transcript write, so a cannot-tell reply
// to it reads alone in the live row, with no waiting line, while its session lives and once it is
// gone.
for (const when of ["live", "left", "unlisted"] as const) {
  test(`a cannot-tell reply to a never-accepted attempt reads alone in the live row ${WHEN[when]}`, async () => {
    try {
      await openSend(when, NOT_YET_KNOWN, {
        accepted_as: null,
        accepted_at: null,
        write_receipt: undefined,
        held_at: null,
        reply_reason: "transcript_unread",
      });
      expect(screen.getByText(NOT_YET_KNOWN)).toBeInTheDocument();
      expect(screen.queryByText(WAITING)).not.toBeInTheDocument();
      expect(screen.queryByText(/^Held:|^Failed:/)).not.toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    } finally {
      cleanup();
    }
  });
}

// The session's reply that whether the Send arrived cannot be told keeps the not-yet-known text
// and its held line after the session leaves the live list.
test("a cannot-tell reply keeps the live row not yet known with its held line, also once the session is gone", async () => {
  const read = withdrawnSend(false, {
    withdrawn_at: undefined,
    write_receipt: "pending",
    held_reason: "undecided_input",
    held_at: "2026-09-27T21:16:17Z",
    reply_reason: "transcript_unread",
  });
  try {
    const client = openLiveView(read);
    expect(await screen.findByText(NOT_YET_KNOWN)).toBeInTheDocument();
    expect(screen.getByText(UNDECIDED_INPUT)).toBeInTheDocument();
    expect(screen.queryByText(WAITING)).not.toBeInTheDocument();
    await act(async () => {
      seedChunk(client, [`session:${SESSION}`], []);
    });
    expect(await screen.findByText(NOT_YET_KNOWN)).toBeInTheDocument();
    expect(screen.getByText(UNDECIDED_INPUT)).toBeInTheDocument();
    expect(
      screen.queryByText(/It may still arrive if the session resumes/)
    ).not.toBeInTheDocument();
    expect(screen.queryByText(/^Failed:/)).not.toBeInTheDocument();
  } finally {
    cleanup();
  }
});

// A cannot-tell reply with no hold reads not yet known from its code alone; the same error stored
// failed with no code, as an older Dispatch stores it, reads as the failure.
for (const coded of [true, false]) {
  test(`a cannot-tell reply with no hold reads ${coded ? "not yet known from its code" : "Failed: without its code"} in the live row`, async () => {
    const read = withdrawnSend(false, {
      withdrawn_at: undefined,
      write_receipt: "pending",
      ...(coded
        ? { reply_reason: "transcript_unread" as const }
        : { state: "failed" as const, error: NOT_YET_KNOWN }),
    });
    try {
      openLiveView(read);
      if (coded) {
        expect(await screen.findByText(NOT_YET_KNOWN)).toBeInTheDocument();
        expect(screen.getByText(WAITING)).toBeInTheDocument();
        expect(screen.queryByText(/^Failed:/)).not.toBeInTheDocument();
        expect(screen.queryByText(/^Held:/)).not.toBeInTheDocument();
      } else {
        expect(await screen.findByText(`Failed: ${NOT_YET_KNOWN}`)).toBeInTheDocument();
      }
    } finally {
      cleanup();
    }
  });
}

for (const [count, reason, line] of [
  [1, "undecided_input", "1 message held: the session has not confirmed whether it arrived"],
  [2, "undecided_input", "2 messages held: the session has not confirmed whether it arrived"],
  [
    3,
    "output_and_messages",
    "Output held: the session record cannot be saved yet. 3 messages held.",
  ],
  [
    1,
    "output_and_messages",
    "Output held: the session record cannot be saved yet. 1 message held.",
  ],
] as const) {
  test(`the session line reads ${reason} with ${count} held`, async () => {
    const read = withdrawnSend(false, { withdrawn_at: undefined });
    try {
      openLiveView(read, [{ ...agent, held_count: count, held_reason: reason }]);
      expect(await screen.findByTestId("session-held")).toHaveTextContent(line);
      expect(screen.getByTestId("session-held").textContent).toBe(line);
    } finally {
      cleanup();
    }
  });
}

// A change of the session's held count reaches the session line by its event, which refreshes the
// states the line reads; the agents list's poll runs every 15 s. Control: with no event, the page
// reads nothing again and the line stays as it was read.
for (const sent of [true, false]) {
  test(`a session's held count change ${sent ? "reaches the session line by its event" : "with no event leaves the line for the poll"}`, async () => {
    let listed: Agent = agent;
    const read = withdrawnSend(false, { withdrawn_at: undefined });
    try {
      openLiveView(read, () => [listed], true);
      await screen.findByText("Queued for the session");
      expect(screen.queryByTestId("session-held")).not.toBeInTheDocument();
      const states = api.listAgentStates as unknown as { mock: { calls: unknown[] } };
      const before = states.mock.calls.length;
      listed = { ...agent, held_count: 2, held_reason: "undecided_input" };
      const socket = sockets.latest();
      act(() => socket.open());
      const { sub } = socket.subscribed("events");
      act(() => {
        socket.receive({ type: "events_start", sub, since: "0", replay_complete: true });
        if (!sent) return;
        socket.receive({
          type: "event",
          sub,
          id: "1",
          event: {
            actor: { id: SESSION, kind: "session" },
            created_at: "2026-09-27T21:16:20Z",
            id: 1,
            issue_key: null,
            notify: false,
            payload: { held_count: 2, held_reason: "undecided_input", session_id: SESSION },
            seq: 1,
            type: "session_held.updated",
          },
        });
      });
      if (sent) {
        expect(await screen.findByTestId("session-held")).toHaveTextContent(
          "2 messages held: the session has not confirmed whether it arrived"
        );
        expect(states.mock.calls.length).toBeGreaterThan(before);
      } else {
        await act(async () => {});
        expect(states.mock.calls.length).toBe(before);
        expect(screen.queryByTestId("session-held")).not.toBeInTheDocument();
      }
    } finally {
      cleanup();
    }
  });
}

test("the live view replays and clears the session held count for a Send behind the backlog", async () => {
  const read = withdrawnSend(false, {
    accepted_as: null,
    accepted_at: null,
    withdrawn_at: undefined,
  });
  const held: Agent = { ...agent, held_count: 17, held_reason: "record_unsaved" };
  try {
    openLiveView(read, [held]);
    expect(
      await screen.findByText("17 messages held: the session's record cannot be saved")
    ).toBeInTheDocument();
    cleanup();
    const reloaded = openLiveView(structuredClone(read), [structuredClone(held)]);
    expect(
      await screen.findByText("17 messages held: the session's record cannot be saved")
    ).toBeInTheDocument();
    await act(async () => {
      seedChunk(reloaded, [`session:${SESSION}`], [{ ...agent, held_count: 0, held_reason: null }]);
    });
    await screen.findByText("Queued for the session");
    expect(screen.queryByText(/messages held:/)).not.toBeInTheDocument();
  } finally {
    cleanup();
  }
});

test("retiring a session's held count leaves its unresolved legacy attempt held", async () => {
  const read = withdrawnSend(false, {
    withdrawn_at: undefined,
    write_receipt: undefined,
    held_reason: "record_unsaved",
    held_at: "2026-09-27T21:16:17Z",
  });
  const explanation = "Held: the session's record of this message cannot be saved yet";
  try {
    const client = openLiveView(read, [{ ...agent, held_count: 1, held_reason: "record_unsaved" }]);
    await screen.findByText(explanation);
    await act(async () => {
      seedChunk(client, [`session:${SESSION}`], [{ ...agent, held_count: 0, held_reason: null }]);
    });
    expect(screen.getByText(explanation)).toBeInTheDocument();
    expect(screen.queryByText(/^Delivered to/)).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    cleanup();
    openLiveView(structuredClone(read), [{ ...agent, held_count: 0, held_reason: null }]);
    expect(await screen.findByText(explanation)).toBeInTheDocument();
    expect(screen.queryByText(/^Delivered to/)).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
  } finally {
    cleanup();
  }
});

test("an output-only hold replays separately from a confirmed delivery and clears with the session report", async () => {
  const read = withdrawnSend(false, {
    withdrawn_at: undefined,
    write_receipt: "written",
    written_at: "2026-09-27T21:16:17Z",
  });
  const held: Agent = { ...agent, held_count: 1, held_reason: "output_unsaved" };
  const notice = "Output held: the session record cannot be saved yet";
  try {
    openLiveView(read, [held]);
    expect(await screen.findByText(notice)).toBeInTheDocument();
    expect(await screen.findByText("Delivered to the session's conversation.")).toBeInTheDocument();
    expect(screen.queryByText(/^Held:/)).not.toBeInTheDocument();
    cleanup();
    const client = openLiveView(structuredClone(read), [structuredClone(held)]);
    expect(await screen.findByText(notice)).toBeInTheDocument();
    await act(async () => {
      seedChunk(client, [`session:${SESSION}`], [{ ...held, held_count: 0 }]);
    });
    expect(screen.queryByText(notice)).not.toBeInTheDocument();
    expect(screen.getByText("Delivered to the session's conversation.")).toBeInTheDocument();
  } finally {
    cleanup();
  }
});

for (const reason of ["record_unsaved", "behind_undecided"] as const) {
  test(`output draining preserves a legacy attempt held for ${reason} across reload and session clear`, async () => {
    const read = withdrawnSend(false, {
      withdrawn_at: undefined,
      write_receipt: undefined,
      held_reason: reason,
      held_at: "2026-09-27T21:16:17Z",
    });
    const held: Agent = { ...agent, held_count: 2, held_reason: "output_unsaved" };
    const notice = "Output held: the session record cannot be saved yet";
    const explanation =
      reason === "record_unsaved"
        ? "Held: the session's record of this message cannot be saved yet"
        : "Held: waiting behind an earlier message the session has not confirmed";
    const remaining =
      reason === "record_unsaved"
        ? "1 message held: the session's record cannot be saved"
        : "2 messages held, starting with one the session has not confirmed";
    try {
      openLiveView(read, [held]);
      expect(await screen.findByText(notice)).toBeInTheDocument();
      expect(await screen.findByText(explanation)).toBeInTheDocument();
      expect(screen.queryByText(/^Delivered to/)).not.toBeInTheDocument();
      cleanup();
      const client = openLiveView(structuredClone(read), [structuredClone(held)]);
      expect(await screen.findByText(notice)).toBeInTheDocument();
      expect(await screen.findByText(explanation)).toBeInTheDocument();
      await act(async () => {
        seedChunk(
          client,
          [`session:${SESSION}`],
          [{ ...agent, held_count: reason === "record_unsaved" ? 1 : 2, held_reason: reason }]
        );
      });
      expect(await screen.findByText(remaining)).toBeInTheDocument();
      expect(screen.queryByText(notice)).not.toBeInTheDocument();
      expect(screen.getByText(explanation)).toBeInTheDocument();
      await act(async () => {
        seedChunk(client, [`session:${SESSION}`], [{ ...agent, held_count: 0, held_reason: null }]);
      });
      expect(screen.queryByTestId("session-held")).not.toBeInTheDocument();
      expect(screen.getByText(explanation)).toBeInTheDocument();
      expect(screen.queryByText(/^Delivered to/)).not.toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
      cleanup();
      openLiveView(structuredClone(read), [{ ...agent, held_count: 0, held_reason: null }]);
      expect(await screen.findByText(explanation)).toBeInTheDocument();
      expect(screen.queryByText(notice)).not.toBeInTheDocument();
      expect(screen.queryByText(/^Delivered to/)).not.toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    } finally {
      cleanup();
    }
  });
}

for (const end of ["gone", "expired"] as const) {
  test(`an output hold never turns a ${end} attempt into Delivered or Retry`, async () => {
    const read = withdrawnSend(false, {
      withdrawn_at: undefined,
      write_receipt: end === "expired" ? "unconfirmed" : "pending",
      write_receipt_expired_at: end === "expired" ? "2026-09-27T21:16:18Z" : undefined,
      state: end === "expired" ? "failed" : "sent",
      error: end === "expired" ? "The session ended without confirming a transcript write." : null,
      held_reason: "record_unsaved",
      held_at: "2026-09-27T21:16:17Z",
    });
    const held: Agent = { ...agent, held_count: 1, held_reason: "output_unsaved" };
    const notice = "Output held: the session record cannot be saved yet";
    try {
      const client = openLiveView(read, [held]);
      expect(await screen.findByText(notice)).toBeInTheDocument();
      if (end === "gone") {
        await act(async () => {
          seedChunk(client, [`session:${SESSION}`], []);
        });
        expect(screen.queryByText(notice)).not.toBeInTheDocument();
      }
      expect(
        await screen.findByText(/It may still arrive if the session resumes/)
      ).toBeInTheDocument();
      expect(
        screen.getByText("Held: the session's record of this message cannot be saved yet")
      ).toBeInTheDocument();
      expect(screen.queryByText(/^Delivered to/)).not.toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
      cleanup();
      openLiveView(structuredClone(read), end === "gone" ? [] : [structuredClone(held)]);
      expect(
        await screen.findByText(/It may still arrive if the session resumes/)
      ).toBeInTheDocument();
      expect(
        screen.getByText("Held: the session's record of this message cannot be saved yet")
      ).toBeInTheDocument();
      if (end === "gone") expect(screen.queryByText(notice)).not.toBeInTheDocument();
      else expect(screen.getByText(notice)).toBeInTheDocument();
      expect(screen.queryByText(/^Delivered to/)).not.toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    } finally {
      cleanup();
    }
  });
}

test("a gone session keeps its held attempt explanation beside the late-resume outcome", async () => {
  const read = withdrawnSend(false, {
    withdrawn_at: undefined,
    write_receipt: "pending",
    held_reason: "record_unsaved",
    held_at: "2026-09-27T21:16:17Z",
  });
  try {
    const client = openLiveView(read, [
      { ...agent, held_count: 17, held_reason: "record_unsaved" },
    ]);
    await screen.findByText("Held: the session's record of this message cannot be saved yet");
    await act(async () => {
      seedChunk(client, [`session:${SESSION}`], []);
    });
    expect(
      await screen.findByText(/It may still arrive if the session resumes/)
    ).toBeInTheDocument();
    expect(
      screen.getByText("Held: the session's record of this message cannot be saved yet")
    ).toBeInTheDocument();
    expect(screen.queryByTestId("session-held")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    spies.push(spyOn(api, "listAgentStates").mockRejectedValue(new Error("registry unavailable")));
    await act(async () => {
      await client.invalidateQueries({ queryKey: ["agent-states"] });
    });
    await screen.findByTestId("agent-list-unreachable");
    expect(screen.getByText(/It may still arrive if the session resumes/)).toBeInTheDocument();
    expect(
      screen.getByText("Held: the session's record of this message cannot be saved yet")
    ).toBeInTheDocument();
    expect(screen.queryByTestId("session-held")).not.toBeInTheDocument();
  } finally {
    cleanup();
  }
});
