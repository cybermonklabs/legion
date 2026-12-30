import { expect, test } from "bun:test";
import { MOVED_ACCEPTED_SEND_REPLY } from "@legion/contracts/agent-stream";
import { DELIVERY_DUPLICATE_WINDOW_MS } from "@legion/contracts/dispatch-api-constants";

import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import type { AgentComment, CommentDelivery } from "../../api/types";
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
    session_id: SESSION,
    state: "sent",
    target: `session:${SESSION}`,
    ...overrides,
  };
}

function stored(id: string, body: string, overrides: Partial<AgentComment> = {}): AgentComment {
  return {
    ...commentDeliveryFields(),
    anchor: null,
    ask_id: null,
    author: { id: "reader", kind: "user" },
    body,
    created_at: SENT,
    direct_session_id: SESSION,
    edited_at: null,
    id,
    issue_key: null,
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
    ...overrides,
  };
}

const keptForReviewer = attempt({ session_id: null, state: "queued", target: "role:reviewer" });

const moved = stored("moved", MOVED_ACCEPTED_SEND_REPLY, {
  answers: "send",
  author: { id: SESSION, kind: "session" },
  reply_to: "send",
});
const ordinary = stored("ordinary", "Done: it is at /dash.", {
  answers: "send",
  author: { id: SESSION, kind: "session" },
  reply_to: "send",
});

const watchedListed: Omit<SendStatusContext, "storedById"> = {
  listed: true,
  now: NOW,
  rowsSince: undefined,
  sessionId: SESSION,
  watched: true,
};

function line(deliveries: readonly CommentDelivery[], context: Partial<SendStatusContext> = {}) {
  const replies = [moved, ordinary].filter((reply) =>
    deliveries.some((tried) => tried.reply_id === reply.id)
  );
  return sendStatusMarks(stored("send", BODY, { deliveries: [...deliveries] }), {
    ...watchedListed,
    storedById: new Map(replies.map((reply) => [reply.id, reply])),
    ...context,
  });
}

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
  ["an attempt kept for a role nobody holds", [keptForReviewer], ended, { sendStatus: KEPT }],
  [
    "an attempt kept for a role nobody holds, an hour after it opened",
    [keptForReviewer],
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
  [
    "a Retry's accept once the session answered the attempt before it and is not listed",
    [attempt({ ...accepted, reply_id: ordinary.id }), attempt({ ...accepted, attempt: 2 })],
    ended,
    {},
  ],
  [
    "a Retry's accept once the moved reply answered the attempt before it and the session is not listed",
    [attempt({ ...accepted, reply_id: moved.id }), attempt({ ...accepted, attempt: 2 })],
    ended,
    { sendAgainBody: BODY, sendStatus: UNKNOWN },
  ],
  ["a Stop's withdrawal", [attempt({ ...accepted, withdrawn_at: SENT })], ended, {}],
  [
    "an accept by another session",
    [attempt({ ...accepted, session_id: "reviewer-session", target: "role:reviewer" })],
    ended,
    {},
  ],
] as const)(
  "a Send with %s gets its line from stored state and the loaded rows alone",
  (_, deliveries, context, expected) => {
    expect(line(deliveries, context)).toEqual(expected);
  }
);

test.each([
  ["a queued attempt", [attempt({ state: "queued" })], 72 * HOUR],
  ["an attempt kept for a role", [keptForReviewer], HOUR],
] as const)("the line of %s ends when its window ends", (_, deliveries, window) => {
  const send = stored("send", BODY, { deliveries: [...deliveries] });
  expect(queuedLineEnd(send, SESSION)).toBe(Date.parse(SENT) + window);
});

test("an accepted Send's line has no end of its own", () => {
  expect(queuedLineEnd(stored("send", BODY, { deliveries: [attempt(accepted)] }), SESSION)).toBe(
    undefined
  );
});

test("a Send that also went to a role keeps this session's own line, and a later attempt at a role this session was reached by replaces it", () => {
  const toRole = attempt({ ...accepted, target: "role:reviewer" });
  const later = { ...keptForReviewer, attempt: 2 };
  expect(line([attempt(accepted), keptForReviewer], ended)).toEqual({
    sendAgainBody: BODY,
    sendStatus: UNKNOWN,
  });
  expect(line([toRole, later], ended)).toEqual({ sendStatus: KEPT });
  expect(line([attempt({ state: "queued" }), keptForReviewer], ended)).toEqual({
    sendStatus: QUEUED,
  });
});

test("the newest attempt is the last one made, whatever order Dispatch lists the recipients in", () => {
  const older = attempt({ ...accepted, created_at: "2026-09-27T21:16:10.100Z" });
  const newer = attempt({
    ...accepted,
    error: "The session refused the turn",
    state: "failed",
    target: "role:reviewer",
  });
  expect(line([newer, older], ended)).toEqual({ sendStatus: REFUSED });
});
