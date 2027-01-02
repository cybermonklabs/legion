import { expect, test } from "bun:test";
import type { CommentDelivery } from "@legion/contracts";
import {
  DELIVERY_CAPABILITIES,
  RECEIPT_TIMEOUT_CAUSE,
} from "@legion/contracts/dispatch-api-constants";
import { NO_LIVE_SESSION } from "@legion/contracts/dispatch-api-limits";

import deliveryModes from "../../../../../contracts/fixtures/session-delivery-modes.json";

import {
  acceptedAttemptFailure,
  attemptsToSession,
  broadcastDelivery,
  capabilitiesForTarget,
  deliveryCapabilities,
  deliveryModesOf,
  deliveryOutcomeState,
  failedMentions,
  failureGuidance,
  keptForRole,
  keptForRoleParts,
  noDeliveryLine,
  plainDelivery,
  queuedParts,
  replyDelivery,
  resendable,
  retryGuidance,
  rowAnsweredWithError,
  withAnswer,
  withGuidance,
} from "./delivery";

test("every failed attempt that was tried says that a Retry is a new request, and no other attempt does", () => {
  expect(retryGuidance).toBe(
    "A Retry is a new request: the agent may see this again, with a higher attempt number."
  );
  expect(failureGuidance({ state: "failed" })).toBe(retryGuidance);
  expect(failureGuidance({ neverTried: true, state: "failed" })).toBeUndefined();
  expect(failureGuidance({ answeredWithError: true, state: "failed" })).toBe(
    `The session answered with an error. ${retryGuidance}`
  );
  for (const state of ["pending", "sent", "queued"] as const) {
    expect(failureGuidance({ state })).toBeUndefined();
  }
});

test("a queued attempt reads as stored for a stopped session", () => {
  expect(queuedParts({ sessionId: "s1", storedTitle: undefined })).toEqual([
    "Queued: ",
    { sessionId: "s1", storedTitle: undefined },
    " is stopped; it gets the message if it runs again within 72 hours",
  ]);
});

test("a queued role attempt with no session reads as kept for the role's next session", () => {
  const role = "role:legion-infra-infra-204-planner";
  expect(keptForRole(role, "")).toBe(true);
  expect(keptForRole(role, null)).toBe(true);
  expect(keptForRole(role, "s1")).toBe(false);
  expect(keptForRole("session:s1", "")).toBe(false);
  expect(keptForRole(null, "")).toBe(false);
  expect(keptForRoleParts(role)).toEqual([
    "Kept for ",
    role,
    ": the role's next session gets it if one takes the role within one hour",
  ]);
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

test("a post kept for a role that reached no session counts in the conversation that holds it, unless its session wrote the post", () => {
  const kept: CommentDelivery = {
    attempt: 1,
    comment_id: "post",
    created_at: "2026-09-14T00:00:00Z",
    delivery: "steer",
    duplicate: false,
    envelope_id: null,
    error: null,
    reply_id: null,
    resolve_error: null,
    session_id: null,
    state: "queued",
    target: "role:reviewer",
  };
  const deliveries = [kept];
  expect(attemptsToSession({ author: { id: "alice", kind: "user" }, deliveries }, "s1")).toEqual(
    deliveries
  );
  expect(attemptsToSession({ author: { id: "s1", kind: "session" }, deliveries }, "s1")).toEqual(
    []
  );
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

test("the guidance is separated from a cause that has no trailing punctuation", () => {
  expect(withGuidance(`Failed: ${NO_LIVE_SESSION}`, "Try again.")).toBe(
    `Failed: ${NO_LIVE_SESSION}. Try again.`
  );
  expect(withGuidance(`Failed: ${RECEIPT_TIMEOUT_CAUSE}`, "Try again.")).toBe(
    `Failed: ${RECEIPT_TIMEOUT_CAUSE} Try again.`
  );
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

// If this test fails because it is brittle, delete it.
test("a reply keeps its exchange's last mode, but for a Send its session refuses", () => {
  const omp = ["aside", "btw", "steer"];
  expect(replyDelivery("btw", omp)).toBe("btw");
  expect(replyDelivery("aside", omp)).toBe("aside");
  expect(replyDelivery("steer", omp)).toBe("steer");
  expect(replyDelivery("btw", ["aside"])).toBe("btw");
  expect(replyDelivery("steer", ["aside", "btw"])).toBe("btw");
  expect(replyDelivery("steer", ["aside"])).toBe("aside");
  expect(replyDelivery("steer", [])).toBe("steer");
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
