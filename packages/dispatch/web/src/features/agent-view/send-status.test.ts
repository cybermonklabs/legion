import { expect, test } from "bun:test";
import type { CommentDelivery } from "@legion/contracts";
import { MOVED_ACCEPTED_SEND_REPLY } from "@legion/contracts/agent-stream";
import { DELIVERY_DUPLICATE_WINDOW_MS } from "@legion/contracts/dispatch-api-constants";
import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import type { AgentComment } from "../../api/read-shapes";
import { type SendStatusContext, sendStatusMarks, sendStatusTimes } from "./send-status";

const SESSION = "planner-session";
const SENT = "2026-09-27T21:16:16.100Z";
const NOW = Date.parse(SENT) + 5_000;
const BODY = "Start an agent on the cache costs";

const QUEUED =
  "Queued for this session. Its agent is not running. The listener delivers the message if the agent starts within 72 hours.";
const DEFERRED =
  "Queued for role:reviewer. No live session is its holder. The listener defers the message for its next holder, for one hour.";
const DEFERRED_AT_SERVICE =
  "Queued for role:reviewer. No live session is its holder. The role service defers the message for its next holder, for 72 hours.";
const DEFERRED_UNRECORDED =
  "Queued for role:reviewer. No live session is its holder. The listener defers the message for its next holder.";
const UNACCEPTED = "Sent to this session (Send), not yet accepted";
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
const WAITED = { now: Date.parse(SENT) + 30_000 } as const;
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
  deliveries: readonly CommentDelivery[],
  context: Partial<SendStatusContext> = {},
  overrides: Partial<AgentComment> = {}
) {
  return sendStatusMarks(stored("send", BODY, { deliveries: [...deliveries], ...overrides }), {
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
  [
    "an attempt no session accepted within 30 seconds",
    [attempt()],
    { now: Date.parse(SENT) + 29_999 },
    {},
  ],
  [
    "an attempt no session accepted for 30 seconds",
    [attempt()],
    WAITED,
    { sendStatus: UNACCEPTED },
  ],
  [
    "an aside no session accepted for 30 seconds",
    [attempt({ delivery: "aside" })],
    WAITED,
    { sendStatus: "Sent to this session (Aside), not yet accepted" },
  ],
  [
    "an attempt no session accepted for 30 seconds while the list is not read",
    [attempt()],
    { ...WAITED, listed: undefined },
    { sendStatus: UNACCEPTED },
  ],
  [
    "an attempt no session accepted once the session is not listed",
    [attempt()],
    { ...WAITED, ...ended },
    { sendStatus: UNACCEPTED },
  ],
  [
    "an attempt no session accepted on a page with no loaded rows",
    [attempt()],
    { ...WAITED, ...notSending },
    {},
  ],
  [
    "an attempt no session accepted on a page whose rows reach back past it",
    [attempt()],
    { ...WAITED, ...notSending, rowsSince: ROWS_FROM_START },
    { sendStatus: UNACCEPTED },
  ],
  [
    "an attempt no session accepted when Envoy's window for it ends",
    [attempt()],
    { now: Date.parse(SENT) + DELIVERY_DUPLICATE_WINDOW_MS },
    {},
  ],
  [
    "an attempt still on its way to Envoy after 30 seconds",
    [attempt({ envelope_id: null, state: "pending" })],
    WAITED,
    { sendStatus: "Sending to this session (Send)" },
  ],
  ["an unaccepted attempt the session answered", [attempt({ reply_id: "ordinary" })], WAITED, {}],
  ["a repeat of an attempt Envoy already held", [attempt({ duplicate: true })], WAITED, {}],
  ["a side question, which no session accepts", [attempt({ delivery: "btw" })], WAITED, {}],
  [
    "an attempt that failed before any session accepted it",
    [attempt({ envelope_id: null, error: "no receipt", state: "failed" })],
    {},
    { sendStatus: "Failed: no receipt" },
  ],
  [
    "an unaccepted attempt the session answered with an error",
    [attempt({ error: "refused", reply_id: "ordinary", state: "failed" })],
    {},
    {},
  ],
  [
    "a failed attempt and a later one",
    [attempt({ error: "no receipt", state: "failed" }), attempt({ attempt: 2 })],
    {},
    {},
  ],
  ["a queued attempt while the session is listed", [attempt({ state: "queued" })], {}, {}],
  [
    "a queued attempt 30 seconds old while the session is listed",
    [attempt({ state: "queued" })],
    WAITED,
    { sendStatus: UNACCEPTED },
  ],
  [
    "an attempt kept for a role nobody holds while the session is listed",
    [keptForReviewer],
    WAITED,
    {},
  ],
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
    "an attempt the listener kept for a role nobody holds",
    [attempt({ ...keptForReviewer, deferred_by: "listener" })],
    ended,
    { sendStatus: DEFERRED },
  ],
  [
    "an attempt the listener kept for a role nobody holds, an hour after it opened",
    [attempt({ ...keptForReviewer, deferred_by: "listener" })],
    { listed: false, now: Date.parse(SENT) + HOUR },
    {},
  ],
  [
    "an attempt the role service kept for a role nobody holds",
    [attempt({ ...keptForReviewer, deferred_by: "role_service" })],
    ended,
    { sendStatus: DEFERRED_AT_SERVICE },
  ],
  [
    "an attempt the role service kept for a role nobody holds, an hour after it opened",
    [attempt({ ...keptForReviewer, deferred_by: "role_service" })],
    { listed: false, now: Date.parse(SENT) + HOUR },
    { sendStatus: DEFERRED_AT_SERVICE },
  ],
  [
    "an attempt the role service kept for a role nobody holds, 72 hours after it opened",
    [attempt({ ...keptForReviewer, deferred_by: "role_service" })],
    { listed: false, now: Date.parse(SENT) + 72 * HOUR },
    {},
  ],
  [
    "an attempt kept for a role nobody holds by a path that is not recorded",
    [keptForReviewer],
    ended,
    { sendStatus: DEFERRED_UNRECORDED },
  ],
  [
    "an attempt kept for a role nobody holds by a path that is not recorded, an hour after it opened",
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
    expect(line(deliveries, context)).toEqual(expected);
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
  ["until it did, on the page that sent it", [attempt(accepted)], reports, {}, {}],
  [
    "until it did, on another person's page whose rows reach back past it",
    [attempt(accepted)],
    { ...reports, ...notSending, rowsSince: ROWS_FROM_START },
    {},
    {},
  ],
  ["until it did, once it is not listed", [attempt(accepted)], { ...ended, ...reports }, {}, {}],
  ["that is a side question", [attempt({ delivery: "btw" })], reports, {}, {}],
  ["that has its reply", [attempt({ reply_id: ordinary.id })], reports, {}, {}],
  [
    "that did not leave Dispatch",
    [attempt({ envelope_id: null, error: "no receipt", state: "failed" })],
    reports,
    {},
    { sendStatus: "Failed: no receipt" },
  ],
  ["from another agent", [attempt()], reports, { author: { id: "x", kind: "session" } }, {}],
  ["to several agents", [attempt()], reports, { broadcast_id: "b1" }, {}],
  ["to a role", [attempt({ target: "role:reviewer" })], reports, {}, {}],
  ["to an agent that does not report", [attempt()], {}, {}, {}],
] as const)(
  "a message that no agent reported as saved, %s",
  (_, deliveries, context, message, expected) => {
    expect(line([...deliveries], context, message)).toEqual(expected);
  }
);

const NOT_WRITTEN = "The session reported that this message is not in its conversation.";

test.each([
  ["says it is in the conversation", "written", true, false, {}],
  ["says it is in the conversation", "written", false, false, {}],
  ["says it is in the conversation", "written", true, true, {}],
  ["says it is in the conversation", "written", false, true, {}],
  [
    "says it is not in the conversation",
    "not_written",
    true,
    false,
    { sendAgainBody: BODY, sendStatus: NOT_WRITTEN },
  ],
  [
    "says it is not in the conversation",
    "not_written",
    false,
    false,
    { sendAgainBody: BODY, sendStatus: NOT_WRITTEN },
  ],
  [
    "says it is not in the conversation",
    "not_written",
    true,
    true,
    { sendAgainBody: BODY, sendStatus: NOT_WRITTEN },
  ],
  [
    "says it is not in the conversation",
    "not_written",
    false,
    true,
    { sendAgainBody: BODY, sendStatus: NOT_WRITTEN },
  ],
  ["is still owed", "pending", true, false, { sendStatus: ACCEPTED }],
  ["is still owed", "pending", false, false, { sendAgainBody: BODY, sendStatus: UNKNOWN }],
  ["is still owed", "pending", true, true, {}],
  ["is still owed", "pending", false, true, {}],
  ["never came from a gone session", "unconfirmed", true, false, { sendStatus: ACCEPTED }],
  [
    "never came from a gone session",
    "unconfirmed",
    false,
    false,
    { sendAgainBody: BODY, sendStatus: UNKNOWN },
  ],
  ["never came from a gone session", "unconfirmed", true, true, {}],
  ["never came from a gone session", "unconfirmed", false, true, {}],
  ["was never promised", undefined, true, false, { sendStatus: ACCEPTED }],
  ["was never promised", undefined, false, false, { sendAgainBody: BODY, sendStatus: UNKNOWN }],
  ["was never promised", undefined, true, true, {}],
  ["was never promised", undefined, false, true, {}],
] as const)(
  "a taken Send whose write receipt %s (%s), listed %p, reporting saves %p",
  (_, receipt, listed, reportsSaved, expected) => {
    const taken = attempt(
      receipt === undefined ? accepted : { ...accepted, write_receipt: receipt }
    );
    expect(line([taken], { listed, reportsSaved })).toEqual(expected);
  }
);

test("a queued attempt that names no session yet, sent to this session, says this session is stopped", () => {
  expect(line([attempt({ session_id: null, state: "queued" })], ended)).toEqual({
    sendStatus: QUEUED,
  });
});

test("an attempt on its way that names no session yet, sent to this session, says so after 30 seconds", () => {
  const pending = attempt({ envelope_id: null, session_id: null, state: "pending" });
  expect(line([pending], WAITED)).toEqual({ sendStatus: "Sending to this session (Send)" });
});

test("an attempt in a mode this page does not know still says that it is queued or why it failed", () => {
  const unknown = { delivery: "later" };
  expect(line([attempt({ ...unknown, state: "queued" })], ended)).toEqual({ sendStatus: QUEUED });
  const error = "no receipt";
  const failed = attempt({ ...unknown, error, state: "failed" });
  expect(line([failed])).toEqual({ sendStatus: "Failed: no receipt" });
  expect(line([attempt(unknown)], WAITED)).toEqual({});
  expect(line([attempt({ ...accepted, ...unknown })])).toEqual({});
});

test("another agent's message, which no session accepts as a turn, gets no line", () => {
  const author = { id: "reviewer-session", kind: "session" } as const;
  expect(line([attempt()], WAITED, { author })).toEqual({});
  const failed = attempt({ error: "no receipt", state: "failed" });
  expect(line([failed], WAITED, { author })).toEqual({});
});

test("the page never says that a mention on an issue or a broadcast's copy is not yet accepted", () => {
  const mention = { direct_session_id: null, issue_key: "CORE-1" };
  const copy = { broadcast_id: "broadcast" };
  for (const overrides of [mention, copy]) {
    const post = stored("send", BODY, { deliveries: [attempt()], ...overrides });
    expect(line([attempt()], WAITED, overrides)).toEqual({});
    expect(sendStatusTimes(post, SESSION)).toEqual([]);
  }
});

test.each([
  ["a sent attempt", [attempt()], [10_000, 30_000, 72 * HOUR]],
  ["a queued attempt", [attempt({ state: "queued" })], [10_000, 30_000, 72 * HOUR]],
  [
    "an attempt the listener kept for a role",
    [attempt({ ...keptForReviewer, deferred_by: "listener" })],
    [HOUR],
  ],
  [
    "an attempt the role service kept for a role",
    [attempt({ ...keptForReviewer, deferred_by: "role_service" })],
    [72 * HOUR],
  ],
  ["an attempt kept for a role by a path that is not recorded", [keptForReviewer], [HOUR]],
  ["a side question", [attempt({ delivery: "btw" })], []],
  ["a failed attempt", [attempt({ state: "failed" })], []],
  ["an accepted attempt", [attempt(accepted)], [10_000]],
  ["an answered accept", [attempt({ ...accepted, reply_id: "r" })], []],
] as const)("the line of %s changes by itself only at these times", (_, deliveries, after) => {
  const send = stored("send", BODY, { deliveries: [...deliveries] });
  expect(sendStatusTimes(send, SESSION)).toEqual(after.map((ms) => Date.parse(SENT) + ms));
});

test("a Send that also went to a role keeps this session's own line, and a later attempt at a role this session was reached by replaces it", () => {
  const toRole = attempt({ ...accepted, target: "role:reviewer" });
  const later = { ...keptForReviewer, attempt: 2 };
  expect(line([attempt(accepted), later], ended)).toEqual({
    sendAgainBody: BODY,
    sendStatus: UNKNOWN,
  });
  expect(line([toRole, later], ended)).toEqual({ sendStatus: DEFERRED_UNRECORDED });
  expect(line([attempt({ session_id: null, state: "queued" }), later], ended)).toEqual({
    sendStatus: QUEUED,
  });
});

const after = (ms: number) => ({ now: Date.parse(SENT) + ms });
const TURN = { turnRunning: true } as const;
const BUSY_TURN = "The agent is busy in a turn";
const UNSAVED = { held: { count: 2, reason: "record_unsaved" } } as const;
const UNSAVED_LINE = "2 messages held: the session's record cannot be saved";

test.each([
  ["at 9 s in a running turn", { ...TURN, ...after(9_999) }, {}],
  [
    "at 10 s in a running turn",
    { ...TURN, ...after(10_000) },
    { sendStatus: `${UNACCEPTED}. ${BUSY_TURN}` },
  ],
  [
    "at 30 s in a running turn",
    { ...TURN, ...after(30_000) },
    { sendStatus: `${UNACCEPTED}. ${BUSY_TURN}` },
  ],
  ["at 9 s with no running turn", after(9_999), {}],
  ["at 10 s with no running turn", after(10_000), {}],
  ["at 30 s with no running turn nor held report", after(30_000), { sendStatus: UNACCEPTED }],
  [
    "at 30 s once the turn ended",
    { turnRunning: false, ...after(30_000) },
    { sendStatus: UNACCEPTED },
  ],
  [
    "at 30 s while the stream is not live",
    { turnRunning: undefined, ...after(30_000) },
    { sendStatus: UNACCEPTED },
  ],
  ["at 12 s once the turn ended", { turnRunning: false, ...after(12_000) }, {}],
  ["at 12 s while the stream is not live", { turnRunning: undefined, ...after(12_000) }, {}],
  [
    "at 5 s with an unsaved record",
    { ...UNSAVED, ...after(5_000) },
    { sendStatus: `${UNACCEPTED}. ${UNSAVED_LINE}` },
  ],
  [
    "at 10 s with an unsaved record in a running turn",
    { ...TURN, ...UNSAVED, ...after(10_000) },
    { sendStatus: `${UNACCEPTED}. ${UNSAVED_LINE}` },
  ],
] as const)("an unaccepted Send %s", (_, context, expected) => {
  expect(line([attempt()], context)).toEqual(expected);
});

test.each([
  ["at 12 s in a running turn", { ...TURN, ...after(12_000) }, {}],
  ["at 12 s with an unsaved record", { ...UNSAVED, ...after(12_000) }, {}],
  ["at 30 s in a running turn", { ...TURN, ...after(30_000) }, { sendStatus: UNACCEPTED }],
] as const)(
  "a Send that Dispatch still has queued for a listed session %s",
  (_, context, expected) => {
    expect(line([attempt({ state: "queued" })], context)).toEqual(expected);
  }
);

test.each([
  ["at 9 s in a running turn", { ...TURN, ...after(9_999) }, { sendStatus: ACCEPTED }],
  [
    "at 10 s in a running turn",
    { ...TURN, ...after(10_000) },
    { sendStatus: `${ACCEPTED}. ${BUSY_TURN}` },
  ],
  [
    "at 10 s once the turn ended",
    { turnRunning: false, ...after(10_000) },
    { sendStatus: ACCEPTED },
  ],
  [
    "at 5 s with an unsaved record",
    { ...UNSAVED, ...after(5_000) },
    { sendStatus: `${ACCEPTED}. ${UNSAVED_LINE}` },
  ],
  [
    "at 10 s with an unsaved record in a running turn",
    { ...TURN, ...UNSAVED, ...after(10_000) },
    { sendStatus: `${ACCEPTED}. ${UNSAVED_LINE}` },
  ],
] as const)("an accepted Send %s", (_, context, expected) => {
  expect(line([attempt(accepted)], context)).toEqual(expected);
});

test("an accepted and an unaccepted Send in one turn each count their own 10 s", () => {
  const later = new Date(Date.parse(SENT) + 4_000).toISOString();
  const at = { ...TURN, ...after(10_000) };
  expect(line([attempt(accepted)], at)).toEqual({ sendStatus: `${ACCEPTED}. ${BUSY_TURN}` });
  expect(line([attempt({ created_at: later })], at, { created_at: later })).toEqual({});
  expect(
    line([attempt({ created_at: later })], { ...TURN, ...after(14_000) }, { created_at: later })
  ).toEqual({
    sendStatus: `${UNACCEPTED}. ${BUSY_TURN}`,
  });
});

test.each([
  [
    "an attempt still on its way to Envoy",
    [attempt({ envelope_id: null, state: "pending" })],
    { sendStatus: "Sending to this session (Send)" },
  ],
  [
    "an attempt that failed",
    [attempt({ envelope_id: null, error: "no receipt", state: "failed" })],
    { sendStatus: "Failed: no receipt" },
  ],
  [
    "an accept the session then refused",
    [attempt({ ...accepted, error: "The session refused the turn", state: "failed" })],
    { sendStatus: REFUSED },
  ],
  ["a Stop's withdrawal", [attempt({ ...accepted, withdrawn_at: SENT })], {}],
  ["an accept the session answered", [attempt({ ...accepted, reply_id: ordinary.id })], {}],
  ["an unaccepted attempt the session answered", [attempt({ reply_id: ordinary.id })], {}],
  ["a side question", [attempt({ delivery: "btw" })], {}],
  ["a repeat of an attempt Envoy already held", [attempt({ duplicate: true })], {}],
  [
    "an attempt once the session is not listed",
    [attempt({ state: "queued" })],
    { sendStatus: QUEUED },
  ],
] as const)("in a running turn, a Send with %s claims no reason", (_, deliveries, expected) => {
  const context = {
    ...TURN,
    ...UNSAVED,
    ...after(30_000),
    ...("sendStatus" in expected && expected.sendStatus === QUEUED ? ended : {}),
  };
  expect(line([...deliveries], context)).toEqual(expected);
});
