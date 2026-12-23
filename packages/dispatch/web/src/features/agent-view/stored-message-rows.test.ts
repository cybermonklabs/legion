import { expect, test } from "bun:test";
import type { AgentStreamFrame } from "@legion/contracts";
import { MOVED_ACCEPTED_SEND_REPLY } from "@legion/contracts/agent-stream";
import { DELIVERY_ACCEPT_WINDOW_MS } from "@legion/contracts/dispatch-api-constants";

import { messageCorrectionFields } from "../../__tests__/message-fixture";
import type { Message, MessageDelivery } from "../../api/types";
import { messageDeliveryFields } from "../agents/delivery-fixture";
import { applyFrames, EMPTY_CONVERSATION, toThreadMessages } from "./conversation";
import { dispatchTurns } from "./dispatch-turns";
import { directTurnEnd, withShellReports } from "./stored-message-rows";

const SESSION = "planner-session";
const OPENED = "2026-09-27T21:16:16.100Z";

function attempt(overrides: Partial<MessageDelivery> = {}): MessageDelivery {
  return {
    ...messageDeliveryFields(),
    attempt: 1,
    created_at: OPENED,
    delivery: "steer",
    envelope_id: "envelope-send",
    error: null,
    message_id: "send",
    reply_id: null,
    session_id: SESSION,
    state: "sent",
    ...overrides,
  };
}

function sent(deliveries: MessageDelivery[], overrides: Partial<Message> = {}): Message {
  return {
    author: { id: "sami", kind: "user" },
    body: "Start an agent on the cache costs",
    broadcast_id: null,
    created_at: OPENED,
    deliveries,
    ...messageCorrectionFields(),
    id: "send",
    in_reply_to: null,
    issue_key: null,
    reply_block: null,
    target: `session:${SESSION}`,
    ...overrides,
  };
}

const NO_REPLIES = new Map<string, Message>();

// Dispatch refuses the accept of an attempt opened more than a minute before (`ACCEPT_STALE`).
test("an attempt no session accepted can be taken as a direct turn until Dispatch's accept window ends", () => {
  expect(directTurnEnd(sent([attempt()]), NO_REPLIES, SESSION)).toBe(
    Date.parse(OPENED) + DELIVERY_ACCEPT_WINDOW_MS
  );
});

test("an attempt the session accepted can still become its direct turn", () => {
  const accepted = attempt({ accepted_as: "user_turn", accepted_at: OPENED });
  expect(directTurnEnd(sent([accepted]), NO_REPLIES, SESSION)).toBe(false);
});

test("a message with no attempt can still become a direct turn", () => {
  expect(directTurnEnd(sent([]), NO_REPLIES, SESSION)).toBe(false);
});

test.each([
  ["a Stop withdrew the session's attempt", [attempt({ withdrawn_at: OPENED })]],
  ["the latest attempt failed", [attempt({ state: "failed" })]],
  ["the latest attempt went to another session", [attempt({ session_id: "reviewer-session" })]],
  [
    "another session accepted an attempt, though the latest went to this session",
    [
      attempt({ accepted_as: "user_turn", accepted_at: OPENED, session_id: "reviewer-session" }),
      attempt({ attempt: 2, envelope_id: "envelope-send-2" }),
    ],
  ],
] as const)("no direct turn can take a message once %s", (_, deliveries) => {
  expect(directTurnEnd(sent([...deliveries]), NO_REPLIES, SESSION)).toBe(true);
});

test("no direct turn can take a message the session answered with the moved reply", () => {
  const reply = sent([], {
    author: { id: SESSION, kind: "session" },
    body: MOVED_ACCEPTED_SEND_REPLY,
    id: "moved",
    in_reply_to: "send",
  });
  const accepted = attempt({ accepted_as: "user_turn", accepted_at: OPENED, reply_id: "moved" });
  expect(directTurnEnd(sent([accepted]), new Map([["moved", reply]]), SESSION)).toBe(true);
});

test("a person's `!command` turn keeps its row with the report across a frame that leaves it alone", () => {
  const command: AgentStreamFrame = {
    kind: "message",
    message: {
      at: 10,
      dispatchMessageId: "command-m",
      id: "command",
      parts: [
        {
          text: "!hostname\n\n```\nplanner-host\n```\n\nThe command ended with exit status 1.",
          type: "text",
        },
      ],
      role: "user",
      streaming: false,
    },
    seq: 1,
    v: 1,
  };
  const later: AgentStreamFrame = {
    kind: "message",
    message: {
      at: 20,
      id: "a20",
      parts: [{ text: "Done.", type: "text" }],
      role: "assistant",
      streaming: false,
    },
    seq: 2,
    v: 1,
  };
  const rows = (conversation: typeof EMPTY_CONVERSATION) =>
    withShellReports(toThreadMessages(conversation), dispatchTurns(conversation));
  const before = applyFrames(EMPTY_CONVERSATION, [command]);
  const [row] = rows(before);
  expect(row?.content).toEqual([
    { text: "!hostname", type: "text" },
    expect.objectContaining({ data: expect.objectContaining({ command: "hostname" }) }),
  ]);
  expect(rows(applyFrames(before, [later]))[0]).toBe(row);
});
