import { expect, test } from "bun:test";
import type { CommentDelivery } from "@legion/contracts";
import { DELIVERY_ACCEPT_WINDOW_MS } from "@legion/contracts/dispatch-api-constants";
import type { AgentComment } from "../../api/read-shapes";

import { acceptWindowEnd } from "./send-window";

const SENT = "2026-09-27T21:16:16.100Z";

function attempt(overrides: Partial<CommentDelivery> = {}): CommentDelivery {
  return {
    attempt: 1,
    comment_id: "send",
    created_at: SENT,
    delivery: "steer",
    duplicate: false,
    envelope_id: "envelope-send",
    error: null,
    reply_id: null,
    resolve_error: null,
    session_id: "planner-session",
    state: "sent",
    target: "session:planner-session",
    ...overrides,
  };
}

function send(deliveries: CommentDelivery[]): Pick<AgentComment, "created_at" | "deliveries"> {
  return { created_at: SENT, deliveries };
}

test.each([
  ["no attempt yet", []],
  ["a posted attempt that names no session yet", [attempt({ session_id: "", state: "pending" })]],
  ["a queued attempt", [attempt({ state: "queued" })]],
  ["this session's accept", [attempt({ accepted_as: "user_turn", accepted_at: SENT })]],
  [
    "an accept the session then refused",
    [attempt({ accepted_as: "user_turn", accepted_at: SENT, state: "failed" })],
  ],
  ["a Stop's withdrawal", [attempt({ withdrawn_at: SENT })]],
] as const)("a Send with %s has its window end one accept window after it was sent", (_, tried) => {
  expect(acceptWindowEnd(send([...tried]))).toBe(Date.parse(SENT) + DELIVERY_ACCEPT_WINDOW_MS);
});

test("a retry opens the accept window again", () => {
  const retried = "2026-09-27T21:20:00Z";
  const attempts = [attempt({ attempt: 2, created_at: retried }), attempt({ state: "failed" })];
  expect(acceptWindowEnd(send(attempts))).toBe(Date.parse(retried) + DELIVERY_ACCEPT_WINDOW_MS);
});

test("a Send whose times do not parse has no window end", () => {
  expect(acceptWindowEnd({ created_at: "not a time", deliveries: [] })).toBeUndefined();
});
