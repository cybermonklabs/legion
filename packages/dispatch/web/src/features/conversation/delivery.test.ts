import { expect, test } from "bun:test";
import {
  DELIVERY_DUPLICATE_WINDOW_MS,
  KEPT_FORWARD_UNCONFIRMED_CAUSE,
  RECEIPT_TIMEOUT_CAUSE,
  SENT_NOTHING_CAUSE,
  STORE_UNCONFIRMED_CAUSE,
} from "@legion/contracts/dispatch-api-constants";
import { NO_LIVE_SESSION } from "@legion/contracts/dispatch-api-limits";

import {
  broadcastDelivery,
  type DeliveryOutcome,
  deferredForRole,
  deferredForRoleParts,
  deliveryModesOf,
  deliveryOutcomeState,
  duplicateText,
  failureGuidance,
  isSafeRetry,
  noDeliveryLine,
  plainDelivery,
  queuedParts,
  resendable,
  rowAnsweredWithError,
  safeRetryGuidance,
  strandedRetryGuidance,
  withGuidance,
} from "./delivery";

const now = Date.parse("2026-09-25T12:00:00Z");

function attempt(overrides: Partial<DeliveryOutcome> = {}): DeliveryOutcome {
  return { state: "failed", createdAt: new Date(now - 60_000).toISOString(), ...overrides };
}

// LEGION-271. The promise "Retry won't deliver it twice" is only true while a repeat is still
// recognised (`DELIVERY_DUPLICATE_WINDOW_MS`). Past that window the retry is a second delivery —
// the defect this issue exists to close, reached by acting on a promise that outlived its truth.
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

// INFRA-626. The listener took a queued attempt and stored it for a session that is not running,
// so there is nothing to retry: a repeat would store a second copy for the same session to read
// when it comes back.
test("a queued attempt is never offered a retry, and reads as queued for a session whose agent is not running", () => {
  expect(isSafeRetry(attempt({ state: "queued" }), now)).toBe(false);
  expect(queuedParts({ sessionId: "s1", storedTitle: undefined })).toEqual([
    "Queued for ",
    { sessionId: "s1", storedTitle: undefined },
    ". Its agent is not running. The listener delivers the message if the agent starts within 72 hours.",
  ]);
});

// A queued attempt that names no session is the listener's 202 to Dispatch's publish for the
// Legion role it was addressed to, which no live session holds (unheldRoleTarget,
// publishForRole). The listener defers it on the role's lane for one hour, for the role's next
// holder. A queued attempt that names a session was stored for that session, a role's holder
// included, and reads the session wording.
test("a queued role attempt with no session reads as deferred for the role's next holder", () => {
  const role = "role:legion-infra-infra-204-planner";
  expect(deferredForRole(role, "")).toBe(true);
  expect(deferredForRole(role, null)).toBe(true);
  expect(deferredForRole(role, "s1")).toBe(false);
  expect(deferredForRole("session:s1", "")).toBe(false);
  expect(deferredForRole(null, "")).toBe(false);
  expect(deferredForRoleParts(role)).toEqual([
    "Queued for ",
    role,
    ". No live session is its holder. The listener defers the message for its next holder, for one hour.",
  ]);
});

// The route table carries a message attempt's state as a plain string, and the Agents card
// (`attempts.ts`), the conversation model, the Sends strip and the search bar's send read it
// through this one narrowing: a queued attempt must come through it queued, or they draw it as
// sent. A word this build does not know still reads as sent.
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

// A same-mode Retry repeats the key the stream stored the answered frame under, so a session the
// listener pushes to from the stream would never be handed it. A promise that cannot be kept is
// not made, however young the attempt.
test("an attempt the session answered with an error is not offered a same-mode retry", () => {
  expect(isSafeRetry(attempt({ answeredWithError: true }), now)).toBe(false);
  expect(isSafeRetry(attempt({ answeredWithError: false }), now)).toBe(true);
});

// Dispatch refuses every new delivery of a deleted post, 409 POST_DELETED, a Retry and a mode
// change alike, so no surface offers one once the post carries its deletion; a post nobody
// deleted - its deletion null, or absent from a payload that predates the mark - still may.
test("a deleted post is sent again in no mode, and a standing one still may be", () => {
  expect(resendable({ at: "2026-09-25T11:59:00Z", by: { id: "alice", kind: "user" } })).toBe(false);
  expect(resendable({ at: "2026-09-25T11:59:00Z", by: null })).toBe(false);
  expect(resendable(null)).toBe(true);
  expect(resendable(undefined)).toBe(true);
});

// Every failure Dispatch records itself leaves the envelope id null; only the session's own error
// reply fails a row whose send the listener accepted.
test("a row reads as answered with an error only when a send that reached the listener failed", () => {
  expect(rowAnsweredWithError({ state: "failed", envelope_id: "envelope-1" })).toBe(true);
  expect(rowAnsweredWithError({ state: "failed", envelope_id: null })).toBe(false);
  expect(rowAnsweredWithError({ state: "sent", envelope_id: "envelope-1" })).toBe(false);
});

// The browser's clock is not the server's. `createdAt` is Postgres-stamped and `now` defaults to
// Date.now(), so a client running behind the server sees a NEGATIVE age on an attempt that just
// failed. Since this predicate gates whether the same-mode Retry renders at all, treating that
// as "outside the window" hides the safe action on the primary case - and leaves the
// mode-change buttons, which are a genuine second delivery, as the only thing on offer.
test("a client whose clock trails the server still gets the safe retry", () => {
  const stamped = new Date(now).toISOString();
  for (const skew of [2_000, 30_000, 300_000]) {
    expect(isSafeRetry(attempt({ createdAt: stamped }), now - skew)).toBe(true);
  }
});

test("a createdAt after now is the youngest attempt there is, so it is safest", () => {
  const future = attempt({ createdAt: new Date(now + 1000).toISOString() });
  expect(isSafeRetry(future, now)).toBe(true);
});

test("an unparseable timestamp is not promised anything", () => {
  expect(isSafeRetry(attempt({ createdAt: "not a date" }), now)).toBe(false);
});

// Only the receipt-timeout cause ends in a sentence, so joining with a bare space ran every
// other cause into the guidance: "Failed: no live session Retry won't deliver it twice."
test("the guidance is separated from a cause that has no trailing punctuation", () => {
  expect(withGuidance(`Failed: ${NO_LIVE_SESSION}`, "Retry won't deliver it twice.")).toBe(
    `Failed: ${NO_LIVE_SESSION}. Retry won't deliver it twice.`
  );
  expect(withGuidance(`Failed: ${RECEIPT_TIMEOUT_CAUSE}`, "Retry won't deliver it twice.")).toBe(
    `Failed: ${RECEIPT_TIMEOUT_CAUSE} Retry won't deliver it twice.`
  );
});

// "Sending in a different mode delivers it again" is only true of a send that may already have
// reached the recipient. For a failure that never got there, nothing was delivered to deliver
// "again"; and the mention surface has no mode-change button to name at all.
test("the mode-change clause is offered only for a send that may have landed, and never on a mention", () => {
  const modeChange = "sending in a different mode delivers it again";
  const forwardUnconfirmed = `The listener deferred the message, and its forward to the holder of role:legion-acme-acme-1-reviewer was not confirmed. ${KEPT_FORWARD_UNCONFIRMED_CAUSE}`;
  const earlierReleaseForwardUnconfirmed =
    "The Envoy listener kept this message for the role, and a forward to its holder was not confirmed before the listener dropped it; the message may already have been delivered.";
  const hourEnded =
    "The listener deferred the message for one hour, and no live session was the holder of role:legion-acme-acme-1-reviewer in that time.";
  expect(safeRetryGuidance("card", RECEIPT_TIMEOUT_CAUSE)).toContain(modeChange);
  expect(safeRetryGuidance("card", STORE_UNCONFIRMED_CAUSE)).toContain(modeChange);
  expect(safeRetryGuidance("card", forwardUnconfirmed)).toContain(modeChange);
  expect(safeRetryGuidance("card", earlierReleaseForwardUnconfirmed)).toContain(modeChange);
  expect(safeRetryGuidance("card", hourEnded)).not.toContain(modeChange);
  expect(safeRetryGuidance("card", `${NO_LIVE_SESSION} s1`)).not.toContain(modeChange);
  expect(safeRetryGuidance("card", null)).not.toContain(modeChange);
  expect(safeRetryGuidance("mention", RECEIPT_TIMEOUT_CAUSE)).not.toContain(modeChange);
  expect(safeRetryGuidance("mention", STORE_UNCONFIRMED_CAUSE)).not.toContain(modeChange);
  expect(safeRetryGuidance("mention", forwardUnconfirmed)).not.toContain(modeChange);
  expect(safeRetryGuidance("mention", earlierReleaseForwardUnconfirmed)).not.toContain(modeChange);
  expect(safeRetryGuidance("mention", hourEnded)).not.toContain(modeChange);
});

// A send to a Legion role whose agent the daemon suspended at a person's or at the controller's
// request fails with a cause that ends in `SENT_NOTHING_CAUSE`: the server published nothing, so
// no copy of the message is anywhere. Its retry row says nothing about a second delivery, on a
// card or a mention, and the attempt keeps its Retry, which delivers once the daemon resumes the
// agent. The control is the same attempt with a cause that does not end in it.
test("a failure the server sent nothing for gets no guidance and keeps its Retry", () => {
  const causes = [
    `The daemon suspended the agent of role:legion-acme-acme-1-reviewer at a person's request, and resumes it only at a person's request. ${SENT_NOTHING_CAUSE}`,
    `The daemon suspended the agent of role:legion-acme-acme-1-reviewer at the controller's request, and resumes it only at the request of the controller or of a person. ${SENT_NOTHING_CAUSE}`,
  ];
  for (const error of causes) {
    const sentNothing = { ...attempt(), error };
    expect(isSafeRetry(sentNothing, now)).toBe(true);
    expect(failureGuidance(sentNothing, "card", now)).toBeUndefined();
    expect(failureGuidance(sentNothing, "mention", now)).toBeUndefined();
  }
  const control = { ...attempt(), error: `${NO_LIVE_SESSION} s1` };
  expect(failureGuidance(control, "card", now)).toBe(safeRetryGuidance("card", control.error));
  expect(failureGuidance(control, "mention", now)).toBe(
    safeRetryGuidance("mention", control.error)
  );
});

// A host holds the keys it was handed in memory, so a session that restarted after the first
// send (`claude --resume`, a resumed pod) is handed the repeat again. No sentence that promises a
// single delivery may leave that case out (`DELIVERY_DUPLICATE_WINDOW_MS`).
test("every single-delivery promise names the restart it does not survive", () => {
  const inWindow = new Date(now - 60_000).toISOString();
  for (const promise of [
    safeRetryGuidance("card", RECEIPT_TIMEOUT_CAUSE),
    safeRetryGuidance("mention", null),
    duplicateText,
    strandedRetryGuidance("aside", inWindow, now),
    strandedRetryGuidance("aside", undefined, now),
  ]) {
    expect(promise).toContain("unless the session restarted since it was sent");
  }
});

test("a plain message is a Send unless every addressed session takes Aside and one refuses Send", () => {
  const omp = ["aside", "btw", "steer"];
  const claude = ["aside"];
  expect(plainDelivery([])).toBe("steer");
  expect(plainDelivery([omp])).toBe("steer");
  expect(plainDelivery([claude])).toBe("aside");
  expect(plainDelivery([omp, claude])).toBe("aside");
  // BTW is never picked for the reader, and a session with no mode takes none, so it decides
  // nothing for the rest; alone, it leaves Send to be warned about.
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
  // A session with no mode decides nothing for the rest; one that takes neither leaves BTW, which
  // the composer names as leaving it out.
  expect(broadcastDelivery([claude, []])).toBe("aside");
  expect(broadcastDelivery([[]])).toBe("btw");
  expect(broadcastDelivery([claude, ["steer"]])).toBe("btw");
});

// A list can hold capabilities that are no delivery mode this Dispatch knows, so an empty list is
// not the only one that takes no message: every surface asks which of its capabilities are modes.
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

// The line is said of a session that takes no message, so a list holding a mode, beside unknown
// capabilities or not, gives none rather than a sentence that is false of it.
test("a list that holds a delivery mode gives no no-delivery-mode line", () => {
  expect(noDeliveryLine(["aside"])).toBeUndefined();
  expect(noDeliveryLine(["future-capability", "steer"])).toBeUndefined();
});

// A session listing only capabilities that are no mode takes none, as one listing nothing does, so
// it decides neither a plain message's mode nor a broadcast's for the rest.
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
