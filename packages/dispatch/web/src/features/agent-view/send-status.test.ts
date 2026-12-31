import { expect, test } from "bun:test";
import { MOVED_ACCEPTED_SEND_REPLY } from "@legion/contracts/agent-stream";
import { DELIVERY_DUPLICATE_WINDOW_MS } from "@legion/contracts/dispatch-api-constants";

import { messageCorrectionFields } from "../../__tests__/message-fixture";
import type { Message, MessageDelivery } from "../../api/types";
import { messageDeliveryFields } from "../agents/delivery-fixture";
import { queuedLineEnd, type SendStatusContext, sendStatusMarks } from "./send-status";

const SESSION = "planner-session";
const SENT = "2026-09-27T21:16:16.100Z";
const NOW = Date.parse(SENT) + 5_000;
const BODY = "Start an agent on the cache costs";

const QUEUED =
  "Queued: this session is stopped; it gets the message if it runs again within 72 hours";
const KEPT =
  "Kept for role:reviewer: the role's next session gets it if one takes the role within one hour";
const ACCEPTED = "Accepted by this session (Send), not yet confirmed in its conversation";
const RUNS_TWICE = "Sending it again may run it twice.";
const UNKNOWN_ONLY = "Dispatch does not know whether the agent read this message.";
const UNKNOWN = `${UNKNOWN_ONLY} ${RUNS_TWICE}`;
const CLOSED = `The session reported that it closed before the agent saw this message. ${RUNS_TWICE}`;
const REFUSED = "The session answered: The session refused the turn";
const FAILED_AFTER_ACCEPT =
  "Accepted as a turn of the live conversation. The attempt failed: The session refused the turn";

const accepted = { accepted_as: "user_turn", accepted_at: SENT } as const;
const HOUR = 3_600_000;
const ROWS_FROM_START = Number.NEGATIVE_INFINITY;
const ROWS_FROM_A_MINUTE_BEFORE = Date.parse(SENT) - 60_000;
const ROWS_FROM_JUST_BEFORE = Date.parse(SENT) - 59_000;

function attempt(overrides: Partial<MessageDelivery> = {}): MessageDelivery {
  return {
    ...messageDeliveryFields(),
    attempt: 1,
    created_at: SENT,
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

function stored(id: string, body: string, overrides: Partial<Message> = {}): Message {
  return {
    author: { id: "reader", kind: "user" },
    body,
    broadcast_id: null,
    created_at: SENT,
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

const moved = stored("moved", MOVED_ACCEPTED_SEND_REPLY, {
  author: { id: SESSION, kind: "session" },
  in_reply_to: "send",
});
const ordinary = stored("ordinary", "Done: it is at /dash.", {
  author: { id: SESSION, kind: "session" },
  in_reply_to: "send",
});

const watchedListed: SendStatusContext = {
  listed: true,
  now: NOW,
  reportsSaved: false,
  rowsSince: undefined,
  sessionId: SESSION,
  state: undefined,
  storedById: new Map([
    [moved.id, moved],
    [ordinary.id, ordinary],
  ]),
  watched: true,
};

function line(
  deliveries: MessageDelivery[],
  context: Partial<SendStatusContext> = {},
  overrides: Partial<Message> = {}
) {
  return sendStatusMarks(stored("send", BODY, { deliveries, ...overrides }), {
    ...watchedListed,
    ...context,
  });
}

test("the launcher's word for a message goes before what Dispatch concludes, but not before a withdrawal", () => {
  const at = Date.parse(SENT);
  const waiting = { state: { at, name: "waiting" } } as const;
  const words = { sendStatus: "The agent reads this at its next turn." };
  expect(line([], waiting)).toEqual(words);
  expect(line([attempt(accepted)], { ...waiting, listed: false })).toEqual(words);
  expect(line([attempt({ withdrawn_at: SENT })], waiting)).toEqual({});
});

const notSending = { watched: false } as const;
const ended = { listed: false } as const;

test.each([
  ["no attempt", [], {}, {}],
  ["an attempt no session accepted", [attempt()], {}, {}],
  ["a queued attempt while the session is listed", [attempt({ state: "queued" })], {}, {}],
  [
    "a queued attempt once the session is not listed",
    [attempt({ state: "queued" })],
    ended,
    { sendStatus: QUEUED },
  ],
  [
    "a queued attempt while the list is not read",
    [attempt({ state: "queued" })],
    { listed: undefined, watched: false },
    {},
  ],
  [
    "a queued attempt past Dispatch's duplicate window",
    [attempt({ state: "queued" })],
    { listed: false, now: Date.parse(SENT) + DELIVERY_DUPLICATE_WINDOW_MS },
    {},
  ],
  [
    "an attempt kept for a role nobody holds",
    [attempt({ session_id: "", state: "queued" })],
    ended,
    { sendStatus: KEPT },
  ],
  [
    "an attempt kept for a role nobody holds, an hour after it opened",
    [attempt({ session_id: "", state: "queued" })],
    { listed: false, now: Date.parse(SENT) + HOUR },
    {},
  ],
  ["an accept on the page that sent it", [attempt(accepted)], {}, { sendStatus: ACCEPTED }],
  ["an accept on a page with no loaded rows", [attempt(accepted)], notSending, {}],
  [
    "an accept on a page whose rows reach back to the transcript's start",
    [attempt(accepted)],
    { ...notSending, rowsSince: ROWS_FROM_START },
    { sendStatus: ACCEPTED },
  ],
  [
    "an accept on a page whose rows reach back to a minute before it was stored",
    [attempt(accepted)],
    { ...notSending, rowsSince: ROWS_FROM_A_MINUTE_BEFORE },
    { sendStatus: ACCEPTED },
  ],
  [
    "an accept on a page whose rows start less than a minute before it was stored",
    [attempt(accepted)],
    { ...notSending, rowsSince: ROWS_FROM_JUST_BEFORE },
    {},
  ],
  [
    "an accept on the page that sent it while the list is not read",
    [attempt(accepted)],
    { listed: undefined },
    { sendStatus: ACCEPTED },
  ],
  [
    "an accept once the session is not listed, on the page that sent it",
    [attempt(accepted)],
    ended,
    { sendAgainBody: BODY, sendStatus: UNKNOWN },
  ],
  [
    "an accept once the session is not listed, on a page whose rows reach back past it",
    [attempt(accepted)],
    { ...ended, ...notSending, rowsSince: ROWS_FROM_START },
    { sendAgainBody: BODY, sendStatus: UNKNOWN },
  ],
  [
    "an accept once the session is not listed, on a page whose rows do not reach back past it",
    [attempt(accepted)],
    { ...ended, ...notSending, rowsSince: ROWS_FROM_JUST_BEFORE },
    { sendStatus: UNKNOWN_ONLY },
  ],
  [
    "an accept the session then refused",
    [attempt({ ...accepted, error: "The session refused the turn", state: "failed" })],
    { ...ended, ...notSending },
    { sendStatus: REFUSED },
  ],
  [
    "an accept the session refused before Dispatch stored the send's receipt",
    [
      attempt({
        ...accepted,
        envelope_id: null,
        error: "The session refused the turn",
        state: "failed",
      }),
    ],
    { ...ended, ...notSending },
    { sendStatus: FAILED_AFTER_ACCEPT },
  ],
  [
    "an accept the listener timed out on after the session took it",
    [attempt({ ...accepted, envelope_id: null, error: "no receipt", state: "failed" })],
    {},
    { sendStatus: "Accepted as a turn of the live conversation. The attempt failed: no receipt" },
  ],
  [
    "an accept whose attempt failed with no stored reason",
    [attempt({ ...accepted, envelope_id: null, error: null, state: "failed" })],
    { ...ended, ...notSending },
    { sendStatus: "Accepted as a turn of the live conversation. The attempt failed." },
  ],
  ["an accept the session answered", [attempt({ ...accepted, reply_id: ordinary.id })], {}, {}],
  [
    "an accept the session answered once it is not listed",
    [attempt({ ...accepted, reply_id: ordinary.id })],
    ended,
    {},
  ],
  [
    "an accept answered with the moved reply while the session is listed",
    [attempt({ ...accepted, reply_id: moved.id })],
    {},
    {},
  ],
  [
    "an accept answered with the moved reply once the session is not listed, on the page that sent it",
    [attempt({ ...accepted, reply_id: moved.id })],
    ended,
    { sendAgainBody: BODY, sendStatus: CLOSED },
  ],
  [
    "an accept answered with the moved reply once the session is not listed, on a page whose rows reach back past it",
    [attempt({ ...accepted, reply_id: moved.id })],
    { ...ended, ...notSending, rowsSince: ROWS_FROM_START },
    { sendAgainBody: BODY, sendStatus: CLOSED },
  ],
  [
    "an accept answered with the moved reply once the session is not listed, on a page with no loaded rows",
    [attempt({ ...accepted, reply_id: moved.id })],
    { ...ended, ...notSending },
    { sendAgainBody: BODY, sendStatus: CLOSED },
  ],
  ["a Stop's withdrawal", [attempt({ ...accepted, withdrawn_at: SENT })], ended, {}],
  [
    "an accept by another session",
    [attempt({ ...accepted, session_id: "reviewer-session" })],
    ended,
    {},
  ],
] as const)(
  "a Send with %s gets its line from stored state and the loaded rows alone",
  (_, deliveries, context, expected) => {
    const target = deliveries.some((tried) => tried.session_id === "")
      ? "role:reviewer"
      : `session:${SESSION}`;
    expect(line([...deliveries], context, { target })).toEqual(expected);
  }
);

const WAITS = "The agent has not read this yet. It waits until the agent can take it.";
const reports = { reportsSaved: true } as const;

test.each([
  ["on the page that sent it", [attempt()], reports, {}, { sendStatus: WAITS }],
  [
    "on another person's page whose rows reach back past it",
    [attempt()],
    { ...reports, ...notSending, rowsSince: ROWS_FROM_START },
    { author: { id: "ana", kind: "user" } },
    { sendStatus: WAITS },
  ],
  [
    "on a page whose rows do not reach back past it",
    [attempt()],
    { ...reports, ...notSending, rowsSince: ROWS_FROM_JUST_BEFORE },
    {},
    {},
  ],
  ["until it did", [attempt(accepted)], reports, {}, { sendStatus: ACCEPTED }],
  [
    "until it did, on another page: a restarted agent's row can lack the message's ID",
    [attempt(accepted)],
    { ...reports, ...notSending, rowsSince: ROWS_FROM_START },
    {},
    {},
  ],
  [
    "until it did, on another page once the agent is not listed",
    [attempt(accepted)],
    { ...ended, ...reports, ...notSending, rowsSince: ROWS_FROM_START },
    {},
    { sendStatus: UNKNOWN_ONLY },
  ],
  ["that is a side question", [attempt({ delivery: "btw" })], reports, {}, {}],
  ["that has its reply", [attempt({ reply_id: ordinary.id })], reports, {}, {}],
  ["that did not leave Dispatch", [attempt({ state: "failed" })], reports, {}, {}],
  ["from another agent", [attempt()], reports, { author: { id: "x", kind: "session" } }, {}],
  ["to several agents", [attempt()], reports, { broadcast_id: "b1" }, {}],
  ["to a role", [attempt()], reports, { target: "role:reviewer" }, {}],
  ["to an agent that does not report", [attempt()], {}, {}, {}],
] as const)(
  "a message that no agent reported as saved, %s",
  (_, deliveries, context, message, expected) => {
    expect(line([...deliveries], context, message)).toEqual(expected);
  }
);

test("a queued attempt that names no session yet, sent to this session, says this session is stopped", () => {
  expect(line([attempt({ session_id: "", state: "queued" })], ended)).toEqual({
    sendStatus: QUEUED,
  });
});

test.each([
  ["a queued attempt", [attempt({ state: "queued" })], "session:planner-session", 72 * HOUR],
  [
    "an attempt kept for a role",
    [attempt({ session_id: "", state: "queued" })],
    "role:reviewer",
    HOUR,
  ],
] as const)("the line of %s ends when its window ends", (_, deliveries, target, window) => {
  const send = stored("send", BODY, { deliveries: [...deliveries], target });
  expect(queuedLineEnd(send, SESSION)).toBe(Date.parse(SENT) + window);
});

test("an accepted Send's line has no end of its own", () => {
  expect(queuedLineEnd(stored("send", BODY, { deliveries: [attempt(accepted)] }), SESSION)).toBe(
    undefined
  );
});
