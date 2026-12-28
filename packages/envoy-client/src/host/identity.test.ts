import { describe, expect, test } from "bun:test";
import { decideDelivery, type HandledIdentity, heldAs, repeats } from "./identity";
import { projectRecords } from "./records";
import {
  ANSWER,
  BINDING,
  completion,
  EFFECT,
  found,
  HOUR,
  PERSON,
  T0,
} from "./records-test-fixtures";
import { REPEAT_CASES } from "./repeat-cases";

const repeatsForGood = (held: HandledIdentity, next: HandledIdentity): boolean =>
  repeats(heldAs(held, T0), next, T0 + 73 * HOUR);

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
      expect(repeatsForGood(left, right)).toBe(expected);
      expect(repeatsForGood(right, left)).toBe(expected);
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
      expect(repeatsForGood(PERSON, next)).toBe(false);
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

const seen = { kind: "conversation", shown: true, effect: EFFECT } as const;
const seenAt = (at: number) => ({ ...seen, effect: { ...EFFECT, confirmedAt: at } });

describe("a second copy of a message on record", () => {
  for (const { name, held, next, hours, repeats } of REPEAT_CASES) {
    test(`${name}, ${hours} hours after the agent saw it, is ${repeats ? "a repeat" : "new"}`, () => {
      const view = found(projectRecords(BINDING, [completion(held, seen)]));
      expect(decideDelivery(view, next, undefined, T0 + hours * HOUR).kind).toBe(
        repeats ? "handled" : "unseen"
      );
    });
  }

  const attempt = (number: number): HandledIdentity => ({
    ...PERSON,
    eventId: `event-${number}`,
    person: { ...PERSON.person, attempt: number },
  });

  test("counts the 72 hours from the last time the agent saw an attempt of it", () => {
    const view = found(
      projectRecords(BINDING, [
        completion(attempt(1), seenAt(T0), "first"),
        completion(attempt(2), seenAt(T0 + 73 * HOUR), "second"),
      ])
    );
    expect(decideDelivery(view, attempt(3), undefined, T0 + 75 * HOUR).kind).toBe("handled");
    expect(decideDelivery(view, attempt(3), undefined, T0 + 146 * HOUR).kind).toBe("unseen");
  });

  test("does not count them from a later attempt that was hidden", () => {
    const view = found(
      projectRecords(BINDING, [
        completion(attempt(1), seenAt(T0), "first"),
        completion(
          attempt(2),
          { kind: "passed-over", shown: false, reason: "the agent saw an earlier attempt" },
          "second"
        ),
      ])
    );
    expect(decideDelivery(view, attempt(2), undefined, T0 + 100 * HOUR).kind).toBe("handled");
    expect(decideDelivery(view, attempt(3), undefined, T0 + 71 * HOUR).kind).toBe("handled");
    expect(decideDelivery(view, attempt(3), undefined, T0 + 73 * HOUR).kind).toBe("unseen");
  });

  test("knows the plain copy of a command's event once the command was answered", () => {
    const view = found(
      projectRecords(BINDING, [
        completion(PERSON, { kind: "answered-command", shown: false, answer: ANSWER }),
      ])
    );
    const plain = { ...PERSON, person: undefined, dedupeKey: "dispatch:issue:command" };
    expect(decideDelivery(view, plain, undefined, T0 + 100 * HOUR).kind).toBe("handled");
  });

  test.each([
    ["queued", "unseen"],
    ["started", "handled"],
    ["result-not-known", "handled"],
  ] as const)("a %s command leaves its Retry %s", (state, decision) => {
    const view = found(
      projectRecords(BINDING, [
        {
          format: 1,
          required: true,
          ...BINDING,
          id: "command",
          kind: "command-state",
          recordedAt: T0,
          payload: { identity: attempt(1), state, command: "!run-once" },
        },
      ])
    );
    expect(decideDelivery(view, attempt(2), undefined, T0 + 100 * HOUR).kind).toBe(decision);
  });

  test("a copy that shows to nobody hides only a copy that would show to nobody too", () => {
    const quiet = { sessionId: BINDING.sessionId, source: "dispatch", eventId: "event-quiet" };
    const silent: HandledIdentity = { ...quiet, silent: true };
    const hidden = { kind: "passed-over", shown: false, reason: "shows to nobody" } as const;
    const first = found(projectRecords(BINDING, [completion(silent, hidden)]));
    expect(decideDelivery(first, silent, undefined, T0).kind).toBe("handled");
    expect(decideDelivery(first, quiet, undefined, T0).kind).toBe("unseen");
    const both = found(
      projectRecords(BINDING, [completion(silent, hidden, "first"), completion(quiet, seen)])
    );
    expect(decideDelivery(both, silent, undefined, T0).kind).toBe("handled");
    expect(decideDelivery(both, quiet, undefined, T0).kind).toBe("handled");
  });
});
