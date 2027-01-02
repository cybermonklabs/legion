import { expect, test } from "bun:test";
import {
  DELIVERY_CAPABILITIES,
  DELIVERY_DUPLICATE_WINDOW_MS,
  HIDDEN_DELIVERY_CAUSE,
  KEPT_FORWARD_UNCONFIRMED_CAUSE,
  RECEIPT_TIMEOUT_CAUSE,
  STORE_UNCONFIRMED_CAUSE,
} from "@legion/contracts/dispatch-api-constants";
import { NO_LIVE_SESSION } from "@legion/contracts/dispatch-api-limits";

import deliveryModes from "../../../../../contracts/fixtures/session-delivery-modes.json";

import {
  acceptedAttemptFailure,
  broadcastDelivery,
  capabilitiesForTarget,
  type DeliveryOutcome,
  deferredForRole,
  deferredForRoleParts,
  deliveryCapabilities,
  deliveryModesOf,
  deliveryOutcomeState,
  failedMentions,
  failureGuidance,
  isSafeRetry,
  noDeliveryLine,
  plainDelivery,
  queuedParts,
  resendable,
  rowAnsweredWithError,
  safeRetryGuidance,
  takenLater,
  withAnswer,
  withGuidance,
} from "./delivery";

const now = Date.parse("2026-09-25T12:00:00Z");

function attempt(overrides: Partial<DeliveryOutcome> = {}): DeliveryOutcome {
  return { state: "failed", createdAt: new Date(now - 60_000).toISOString(), ...overrides };
}

test("a fresh failed attempt can still be promised a safe retry", () => {
  expect(isSafeRetry(attempt(), now)).toBe(true);
});

test("a failed attempt older than the duplicate window cannot", () => {
  const stale = attempt({
    createdAt: new Date(now - DELIVERY_DUPLICATE_WINDOW_MS - 1000).toISOString(),
  });
  expect(isSafeRetry(stale, now)).toBe(false);
});

test("the boundary itself is outside the promise", () => {
  const exactly = attempt({
    createdAt: new Date(now - DELIVERY_DUPLICATE_WINDOW_MS).toISOString(),
  });
  expect(isSafeRetry(exactly, now)).toBe(false);
  const justInside = attempt({
    createdAt: new Date(now - DELIVERY_DUPLICATE_WINDOW_MS + 1000).toISOString(),
  });
  expect(isSafeRetry(justInside, now)).toBe(true);
});

test("a delivered attempt has no failure to retry", () => {
  expect(isSafeRetry(attempt({ state: "sent" }), now)).toBe(false);
  expect(isSafeRetry(attempt({ state: "pending" }), now)).toBe(false);
});

test("a queued attempt is never offered a retry, and reads as queued for a session whose agent is not running", () => {
  expect(isSafeRetry(attempt({ state: "queued" }), now)).toBe(false);
  expect(queuedParts({ sessionId: "s1", storedTitle: undefined })).toEqual([
    "Queued for ",
    { sessionId: "s1", storedTitle: undefined },
    ". Its agent is not running. The listener delivers the message if the agent starts within 72 hours.",
  ]);
});

test("a queued role attempt with no session reads as deferred for the role's next holder", () => {
  const role = "role:legion-infra-infra-204-planner";
  expect(deferredForRole(role, "")).toBe(true);
  expect(deferredForRole(role, null)).toBe(true);
  expect(deferredForRole(role, "s1")).toBe(false);
  expect(deferredForRole("session:s1", "")).toBe(false);
  expect(deferredForRole(null, "")).toBe(false);
  expect(deferredForRoleParts(role, "listener")).toEqual([
    "Queued for ",
    role,
    ". No live session is its holder. The listener defers the message for its next holder, for one hour.",
  ]);
  expect(deferredForRoleParts(role, "role_service")).toEqual([
    "Queued for ",
    role,
    ". No live session is its holder. The role service defers the message for its next holder, for 72 hours.",
  ]);
  expect(deferredForRoleParts(role, undefined)).toEqual([
    "Queued for ",
    role,
    ". No live session is its holder. The listener defers the message for its next holder.",
  ]);
  expect(deferredForRoleParts(role, null)).toEqual(deferredForRoleParts(role, undefined));
});

test("an attempt's state is read as one of the four, a queued one as queued", () => {
  expect(["pending", "sent", "queued", "failed"].map(deliveryOutcomeState)).toEqual([
    "pending",
    "sent",
    "queued",
    "failed",
  ]);
  expect(deliveryOutcomeState("held")).toBe("sent");
});

test("an attempt the stream already had is not a safe retry either", () => {
  expect(isSafeRetry(attempt({ state: "sent", duplicate: true }), now)).toBe(false);
  expect(isSafeRetry(attempt({ duplicate: true }), now)).toBe(false);
});

test("an attempt the session answered with an error is not offered a same-mode retry", () => {
  expect(isSafeRetry(attempt({ answeredWithError: true }), now)).toBe(false);
  expect(isSafeRetry(attempt({ answeredWithError: false }), now)).toBe(true);
});

test("an attempt whose later attempt was taken offers no retry and promises nothing of one", () => {
  const row = (number: number, state: string, target = "session:s1") => ({
    attempt: number,
    state,
    target,
  });
  const first = row(1, "failed");
  expect(takenLater(first, [first, row(2, "sent")])).toBe(true);
  expect(takenLater(first, [first, row(2, "queued")])).toBe(true);
  expect(takenLater(first, [first, row(2, "pending"), row(3, "failed")])).toBe(false);
  expect(takenLater(first, [first, row(2, "sent", "session:s2")])).toBe(false);
  expect(takenLater(row(3, "failed"), [row(2, "sent")])).toBe(false);
  expect(isSafeRetry(attempt({ takenLater: true }), now)).toBe(false);
  expect(
    failureGuidance(attempt({ takenLater: true, answeredWithError: true }), "mention", now)
  ).toBe(undefined);
});

test("a deleted post is sent again in no mode, and a standing one still may be", () => {
  expect(resendable({ at: "2026-09-25T11:59:00Z", by: { id: "alice", kind: "user" } })).toBe(false);
  expect(resendable({ at: "2026-09-25T11:59:00Z", by: null })).toBe(false);
  expect(resendable(null)).toBe(true);
  expect(resendable(undefined)).toBe(true);
});

test("a row reads as answered with an error only when a send that reached the listener failed", () => {
  expect(rowAnsweredWithError({ state: "failed", envelope_id: "envelope-1" })).toBe(true);
  expect(rowAnsweredWithError({ state: "failed", envelope_id: null })).toBe(false);
  expect(rowAnsweredWithError({ state: "sent", envelope_id: "envelope-1" })).toBe(false);
});

test("an accepted attempt that failed reads out its stored error, whoever stored it", () => {
  const accepted = { accepted_as: "user_turn" } as const;
  expect(
    acceptedAttemptFailure({ ...accepted, envelope_id: "e1", error: "it refused", state: "failed" })
  ).toBe("The session answered: it refused");
  expect(
    acceptedAttemptFailure({ ...accepted, envelope_id: null, error: "it refused", state: "failed" })
  ).toBe("Accepted as a turn of the live conversation. The attempt failed: it refused");
  expect(
    acceptedAttemptFailure({ ...accepted, envelope_id: null, error: null, state: "failed" })
  ).toBe("Accepted as a turn of the live conversation. The attempt failed.");
  expect(
    acceptedAttemptFailure({ ...accepted, envelope_id: null, error: "it refused", state: "sent" })
  ).toBe(undefined);
  expect(
    acceptedAttemptFailure({ envelope_id: null, error: "no live session", state: "failed" })
  ).toBe(undefined);
});

test("a client whose clock trails the server still gets the safe retry", () => {
  const stamped = new Date(now).toISOString();
  for (const skew of [2_000, 30_000, 300_000]) {
    expect(isSafeRetry(attempt({ createdAt: stamped }), now - skew)).toBe(true);
  }
});

test("an unparseable timestamp is not promised anything", () => {
  expect(isSafeRetry(attempt({ createdAt: "not a date" }), now)).toBe(false);
});

test("the guidance is separated from a cause that has no trailing punctuation", () => {
  expect(withGuidance(`Failed: ${NO_LIVE_SESSION}`, "Retry won't deliver it twice.")).toBe(
    `Failed: ${NO_LIVE_SESSION}. Retry won't deliver it twice.`
  );
  expect(withGuidance(`Failed: ${RECEIPT_TIMEOUT_CAUSE}`, "Retry won't deliver it twice.")).toBe(
    `Failed: ${RECEIPT_TIMEOUT_CAUSE} Retry won't deliver it twice.`
  );
});

const forwardUnconfirmed = `The listener deferred the message, and its forward to the holder of role:legion-acme-acme-1-reviewer was not confirmed. ${KEPT_FORWARD_UNCONFIRMED_CAUSE}`;
const earlierReleaseForwardUnconfirmed =
  "The Envoy listener kept this message for the role, and a forward to its holder was not confirmed before the listener dropped it; the message may already have been delivered.";
const hourEnded =
  "The listener deferred the message for one hour, and no live session was the holder of role:legion-acme-acme-1-reviewer in that time.";

test("the mode-change clause is offered only for a send that may have landed", () => {
  const modeChange = "sending in a different mode delivers it again";
  expect(safeRetryGuidance("card", RECEIPT_TIMEOUT_CAUSE)).toContain(modeChange);
  expect(safeRetryGuidance("card", STORE_UNCONFIRMED_CAUSE)).toContain(modeChange);
  expect(safeRetryGuidance("card", forwardUnconfirmed)).toContain(modeChange);
  expect(safeRetryGuidance("card", earlierReleaseForwardUnconfirmed)).toContain(modeChange);
  expect(safeRetryGuidance("card", hourEnded)).not.toContain(modeChange);
  expect(safeRetryGuidance("card", HIDDEN_DELIVERY_CAUSE)).toContain(modeChange);
  expect(safeRetryGuidance("card", `${NO_LIVE_SESSION} s1`)).not.toContain(modeChange);
  expect(safeRetryGuidance("card", null)).not.toContain(modeChange);
  expect(safeRetryGuidance("mention", RECEIPT_TIMEOUT_CAUSE)).not.toContain(modeChange);
  expect(safeRetryGuidance("mention", STORE_UNCONFIRMED_CAUSE)).not.toContain(modeChange);
  expect(safeRetryGuidance("mention", forwardUnconfirmed)).not.toContain(modeChange);
  expect(safeRetryGuidance("mention", earlierReleaseForwardUnconfirmed)).not.toContain(modeChange);
  expect(safeRetryGuidance("mention", hourEnded)).not.toContain(modeChange);
});

test("a mention's Retry promises no single delivery, and warns of a second where one may have landed", () => {
  const second = "the session can get it twice";
  for (const cause of [
    RECEIPT_TIMEOUT_CAUSE,
    STORE_UNCONFIRMED_CAUSE,
    KEPT_FORWARD_UNCONFIRMED_CAUSE,
    forwardUnconfirmed,
    earlierReleaseForwardUnconfirmed,
    HIDDEN_DELIVERY_CAUSE,
  ]) {
    expect(safeRetryGuidance("mention", cause)).toContain(second);
  }
  for (const cause of [`${NO_LIVE_SESSION} s1`, hourEnded, null, RECEIPT_TIMEOUT_CAUSE]) {
    expect(safeRetryGuidance("mention", cause)).not.toContain("won't deliver it twice");
  }
  expect(safeRetryGuidance("mention", hourEnded)).not.toContain(second);
  expect(safeRetryGuidance("mention", null)).not.toContain(second);
});

const relayGaveUpAfterItsWrite =
  "delivery may already have been delivered; the relay could not settle it within 24 hours of its write";
const relayGaveUpAfterItsFirstTry =
  "delivery may already have been delivered; the relay could not settle it within 72 hours of its first try";
const supersededAfterATry =
  "superseded by a later attempt of this mention; it may already have been delivered";

test("each failure Dispatch writes of a send that may already have been delivered warns of a second delivery", () => {
  const second = "the session can get it twice";
  const modeChange = "sending in a different mode delivers it again";
  for (const cause of [
    relayGaveUpAfterItsWrite,
    `${relayGaveUpAfterItsWrite}; its event was not published`,
    relayGaveUpAfterItsFirstTry,
    supersededAfterATry,
  ]) {
    expect(safeRetryGuidance("mention", cause)).toContain(second);
    expect(safeRetryGuidance("card", cause)).toContain(modeChange);
  }
  const neverSent = "not sent: the relay could not send it within 24 hours of its write";
  expect(safeRetryGuidance("mention", neverSent)).not.toContain(second);
  expect(safeRetryGuidance("card", neverSent)).not.toContain(modeChange);
});

test("a plain message is a Send unless every addressed session takes Aside and one refuses Send", () => {
  const omp = ["aside", "btw", "steer"];
  const claude = ["aside"];
  expect(plainDelivery([])).toBe("steer");
  expect(plainDelivery([omp])).toBe("steer");
  expect(plainDelivery([claude])).toBe("aside");
  expect(plainDelivery([omp, claude])).toBe("aside");
  expect(plainDelivery([["btw"]])).toBe("steer");
  expect(plainDelivery([claude, []])).toBe("aside");
  expect(plainDelivery([[]])).toBe("steer");
});

test("a broadcast is a BTW unless every selected session takes Aside and one refuses BTW", () => {
  const omp = ["aside", "btw", "steer"];
  const claude = ["aside"];
  expect(broadcastDelivery([])).toBe("btw");
  expect(broadcastDelivery([omp])).toBe("btw");
  expect(broadcastDelivery([claude])).toBe("aside");
  expect(broadcastDelivery([omp, claude])).toBe("aside");
  expect(broadcastDelivery([claude, []])).toBe("aside");
  expect(broadcastDelivery([[]])).toBe("btw");
  expect(broadcastDelivery([claude, ["steer"]])).toBe("btw");
});

const EVERY_MODE = ["aside", "btw", "steer"];

test("the shared cases of delivery modes are not empty", () => {
  expect(deliveryModes.cases.length).toBeGreaterThan(0);
});

for (const { name, session, takes } of deliveryModes.cases) {
  test(`${name}, is judged to take the modes of its shared case`, () => {
    const judged = deliveryCapabilities(session);
    expect(
      Object.fromEntries(DELIVERY_CAPABILITIES.map((mode) => [mode, judged.includes(mode)]))
    ).toEqual(takes);
  });
}

test("a listed capability that is no delivery mode is kept", () => {
  const listed = ["future-capability"];
  expect(deliveryCapabilities({ capabilities: listed, from_record: true })).toEqual(listed);
});

test("a target names the modes of its session or its role's holder, each mode for one known by its record alone", () => {
  const recorded = { capabilities: [], from_record: true, roles: ["reviewer"], session_id: "s1" };
  const listed = { capabilities: [], roles: ["planner"], session_id: "s2" };
  const judged = (target: string) => capabilitiesForTarget(target, [recorded, listed]);
  expect([...(judged("session:s1") ?? [])].sort()).toEqual(EVERY_MODE);
  expect([...(judged("role:reviewer") ?? [])].sort()).toEqual(EVERY_MODE);
  expect(judged("session:s2")).toEqual([]);
  expect(judged("role:planner")).toEqual([]);
  expect(judged("session:s3")).toBeUndefined();
});

test("a session's delivery modes are the listed capabilities that are modes, in list order, once", () => {
  expect(deliveryModesOf([])).toEqual([]);
  expect(deliveryModesOf(["future-capability"])).toEqual([]);
  expect(deliveryModesOf(["steer", "x"])).toEqual(["steer"]);
  expect(deliveryModesOf(["btw", "future-capability", "aside"])).toEqual(["btw", "aside"]);
  expect(deliveryModesOf(["aside", "steer", "aside"])).toEqual(["aside", "steer"]);
});

test("the no-delivery-mode line says why an empty list and a list of unknown capabilities take none", () => {
  expect(noDeliveryLine([])).toBe(
    "This session advertises no delivery mode, so a message sent here records a failed attempt. A session advertises none while its plugin cannot reach its conversation."
  );
  expect(noDeliveryLine(["future-capability"])).toBe(
    "This session advertises no delivery mode, so a message sent here records a failed attempt. None of the capabilities it lists is a delivery mode this Dispatch knows."
  );
});

test("a list that holds a delivery mode gives no no-delivery-mode line", () => {
  expect(noDeliveryLine(["aside"])).toBeUndefined();
  expect(noDeliveryLine(["future-capability", "steer"])).toBeUndefined();
});

test("a list with no delivery mode does not decide a plain message's or a broadcast's mode", () => {
  const omp = ["aside", "btw", "steer"];
  const claude = ["aside"];
  const unknown = ["future-capability"];
  expect(plainDelivery([claude, unknown])).toBe(plainDelivery([claude]));
  expect(plainDelivery([omp, unknown])).toBe(plainDelivery([omp]));
  expect(plainDelivery([unknown])).toBe(plainDelivery([]));
  expect(broadcastDelivery([claude, unknown])).toBe(broadcastDelivery([claude]));
  expect(broadcastDelivery([omp, unknown])).toBe(broadcastDelivery([omp]));
  expect(broadcastDelivery([unknown])).toBe(broadcastDelivery([]));
});

test("a withdrawn attempt reads out no accepted failure, whatever its stored state", () => {
  expect(
    acceptedAttemptFailure({
      accepted_as: "user_turn",
      envelope_id: null,
      error: "listener closed",
      state: "failed",
      withdrawn_at: "2026-12-29T10:00:00Z",
    })
  ).toBeUndefined();
  expect(
    acceptedAttemptFailure({
      accepted_as: "user_turn",
      envelope_id: "envelope-1",
      error: "the session refused the turn",
      state: "failed",
      withdrawn_at: "2026-12-29T10:00:00Z",
    })
  ).toBeUndefined();
});

const MARLIN = "session:marlin";
const HERON = "session:heron";

function sent(attempt: number, state: string, target = MARLIN) {
  return { attempt, state, target };
}

for (const [name, rows, failed] of [
  ["nothing was sent", [], []],
  ["the one attempt failed", [sent(1, "failed")], [sent(1, "failed")]],
  ["the one attempt is under way", [sent(1, "pending")], []],
  ["a later attempt was taken", [sent(1, "failed"), sent(2, "sent")], []],
  ["a later attempt is under way", [sent(1, "failed"), sent(2, "pending")], []],
  ["the later attempt is listed first", [sent(2, "queued"), sent(1, "failed")], []],
  ["a later attempt failed too", [sent(1, "failed"), sent(2, "failed")], [sent(2, "failed")]],
  [
    "one of two agents was reached",
    [sent(1, "failed"), sent(1, "sent", HERON)],
    [sent(1, "failed")],
  ],
] as const) {
  test(`the failed mentions of a post where ${name}`, () => {
    expect(failedMentions<ReturnType<typeof sent>>(rows)).toEqual([...failed]);
  });
}

for (const [name, rows, answer, after] of [
  [
    "a new attempt is added",
    [sent(1, "failed")],
    sent(2, "sent"),
    [sent(1, "failed"), sent(2, "sent")],
  ],
  [
    "the attempt under way takes its answer",
    [sent(1, "failed"), sent(2, "pending")],
    sent(2, "failed"),
    [sent(1, "failed"), sent(2, "failed")],
  ],
  [
    "an answer older than what is held changes nothing",
    [sent(1, "failed"), sent(3, "sent")],
    sent(2, "failed"),
    [sent(1, "failed"), sent(3, "sent")],
  ],
  [
    "an answer to an attempt that is settled changes nothing",
    [sent(2, "sent")],
    sent(2, "failed"),
    [sent(2, "sent")],
  ],
  [
    "a newer attempt to another agent does not hold it back",
    [sent(1, "failed"), sent(3, "sent", HERON)],
    sent(2, "sent"),
    [sent(1, "failed"), sent(3, "sent", HERON), sent(2, "sent")],
  ],
] as const) {
  test(`a Retry's answer beside the attempts held: ${name}`, () => {
    expect(withAnswer<ReturnType<typeof sent>>(rows, answer)).toEqual([...after]);
  });
}
