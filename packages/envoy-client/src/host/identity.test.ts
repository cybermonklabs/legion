import { describe, expect, test } from "bun:test";
import { decideDelivery, type HandledIdentity, identitiesMatch } from "./identity";
import { projectRecords } from "./records";
import { BINDING, completion, EFFECT, found, HOUR, PERSON, T0 } from "./records-test-fixtures";

describe("source-bound handled identities", () => {
  test("keeps source sender words and unrelated content-grouping events distinct", () => {
    const session: HandledIdentity = {
      sessionId: "recipient-a",
      source: "agent",
      eventId: "session-event",
      sender: "sender-a",
      words: "Please review the exact words.\nKeep this line.",
    };
    const cases: readonly [HandledIdentity, HandledIdentity, boolean][] = [
      [session, { ...session }, true],
      [session, { ...session, sessionId: "recipient-b" }, false],
      [session, { ...session, source: "dispatch" }, false],
      [session, { ...session, sender: "sender-b" }, false],
      [session, { ...session, words: "Please review the exact words. Keep this line." }, false],
      [session, { ...session, sender: undefined }, false],
      [{ ...session, sender: undefined }, { ...session, sender: undefined }, false],
      [
        { sessionId: "recipient-a", source: "github", eventId: "external-a" },
        { sessionId: "recipient-a", source: "github", eventId: "external-a" },
        true,
      ],
      [
        { ...session, source: "custom", sessionMail: true },
        { ...session, source: "custom", sessionMail: true, words: "other words" },
        false,
      ],
      [
        { ...session, eventId: "event-content-a", dedupeKey: "same-content-hash" },
        { ...session, eventId: "event-content-b", dedupeKey: "same-content-hash" },
        false,
      ],
      [PERSON, { ...PERSON, eventId: "new-transport-event" }, true],
      [PERSON, { ...PERSON, publicationDigest: "supplied-publication-a" }, true],
      [
        { ...PERSON, eventId: undefined, dedupeKey: undefined, publicationDigest: "supplied-a" },
        {
          ...PERSON,
          eventId: undefined,
          dedupeKey: undefined,
          publicationDigest: "supplied-b",
          person: undefined,
        },
        false,
      ],
    ];
    for (const [left, right, expected] of cases) {
      expect(identitiesMatch(left, right)).toBe(expected);
      expect(identitiesMatch(right, left)).toBe(expected);
    }
  });

  test("uses the exact comment target mode attempt tuple and confirmed display time", () => {
    const shown = found(
      projectRecords(BINDING, [
        completion(PERSON, {
          kind: "conversation",
          shown: true,
          effect: EFFECT,
        }),
      ])
    );
    const attemptTwo: HandledIdentity = {
      ...PERSON,
      eventId: "attempt-two-event",
      person: { ...PERSON.person, attempt: 2 },
    };
    const later: HandledIdentity[] = [
      attemptTwo,
      {
        ...PERSON,
        eventId: "target-b-event",
        person: { ...PERSON.person, target: "role:reviewer" },
      },
      {
        ...PERSON,
        eventId: "mode-btw-event",
        person: { ...PERSON.person, mode: "btw" },
      },
    ];
    for (const next of later) {
      expect(identitiesMatch(PERSON, next)).toBe(false);
      expect(decideDelivery(shown, next, undefined, T0 + 71 * HOUR).kind).toBe("handled");
      expect(decideDelivery(shown, next, undefined, T0 + 73 * HOUR).kind).toBe("unseen");
    }
    expect(
      decideDelivery(
        shown,
        { ...PERSON, eventId: "same-attempt-new-event" },
        undefined,
        T0 + 73 * HOUR
      ).kind
    ).toBe("handled");

    const noAttempt: HandledIdentity = {
      sessionId: "recipient-a",
      source: "dispatch",
      eventId: "event-no-attempt",
      dedupeKey: "dispatch:notice:no-attempt",
    };
    const permanent = found(
      projectRecords(BINDING, [
        completion(noAttempt, {
          kind: "conversation",
          shown: true,
          effect: EFFECT,
        }),
      ])
    );
    expect(decideDelivery(permanent, noAttempt, undefined, T0 + 73 * HOUR).kind).toBe("handled");

    const passedOver = found(
      projectRecords(BINDING, [
        completion(PERSON, {
          kind: "passed-over",
          shown: false,
          reason: "late side question",
        }),
      ])
    );
    expect(decideDelivery(passedOver, PERSON, undefined, T0 + 73 * HOUR).kind).toBe("handled");
    expect(decideDelivery(passedOver, attemptTwo, undefined, T0 + HOUR).kind).toBe("unseen");
    expect(passedOver.completions[0]?.outcome.shown).toBe(false);

    const started = found(
      projectRecords(BINDING, [
        {
          format: 1,
          required: true,
          sessionId: "recipient-a",
          journalId: "journal-a",
          id: "command-started-a",
          kind: "command-state",
          recordedAt: T0,
          payload: { identity: PERSON, state: "started", command: "!run-once" },
        },
      ])
    );
    expect(decideDelivery(started, attemptTwo, undefined, T0 + 73 * HOUR).kind).toBe("handled");
  });
});
