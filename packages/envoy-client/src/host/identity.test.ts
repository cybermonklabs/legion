import { describe, expect, test } from "bun:test";
import { renderInbound } from "../delivery";
import { frameIdentity } from "./frame-identity";
import {
  decideDelivery,
  digestOfWords,
  findRepeat,
  type HandledIdentity,
  HandledIdentitySchema,
  heldAs,
  joins,
  MAY_BE_A_REPEAT,
  mayRepeat,
  namesOf,
  type PersonIdentity,
  repeats,
  sayingRepeat,
} from "./identity";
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

test("an identity takes no field under a wrong name, and a record keeps the fields of a later build", () => {
  // @ts-expect-error Code that builds an identity gives only the fields that it names.
  const mail: HandledIdentity = { sessionId: "recipient-a", source: "agent", words: "plain" };
  // @ts-expect-error Code that builds a person's identity gives only the fields that it names.
  const person: PersonIdentity = { ...PERSON.person, editedAt: "2026-12-27T12:01:00Z" };
  expect(HandledIdentitySchema.parse({ ...mail, person })).toEqual({ ...mail, person });
});

test("a text says once that it may be a repeat, also one that an earlier release saved with its own line", () => {
  const saved =
    "Ship it.\nThis may be a repeat: the session ended before it could tell whether you had this message.";
  expect(sayingRepeat(saved)).toBe(saved);
  expect(sayingRepeat(sayingRepeat("Ship it."))).toBe(`Ship it.\n${MAY_BE_A_REPEAT}`);
});

describe("source-bound handled identities", () => {
  test("keeps source sender words and unrelated content-grouping events distinct", () => {
    const session: HandledIdentity = {
      sessionId: "recipient-a",
      source: "agent",
      eventId: "session-event",
      sender: "sender-a",
      wordsDigest: digestOfWords("Please review the exact words.\nKeep this line."),
    };
    const cases: readonly [HandledIdentity, HandledIdentity, boolean][] = [
      [session, { ...session }, true],
      [session, { ...session, sessionId: "recipient-b" }, false],
      [session, { ...session, source: "dispatch" }, false],
      [session, { ...session, sender: "sender-b" }, false],
      [
        session,
        {
          ...session,
          wordsDigest: digestOfWords("Please review the exact words. Keep this line."),
        },
        false,
      ],
      [session, { ...session, sender: undefined }, false],
      [{ ...session, sender: undefined }, { ...session, sender: undefined }, false],
      [
        { sessionId: "recipient-a", source: "github", eventId: "external-a" },
        { sessionId: "recipient-a", source: "github", eventId: "external-a" },
        true,
      ],
      [
        { ...session, source: "custom", sessionMail: true },
        {
          ...session,
          source: "custom",
          sessionMail: true,
          wordsDigest: digestOfWords("other words"),
        },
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
      [
        { sessionId: "recipient-a", source: "github" },
        { sessionId: "recipient-a", source: "github" },
        false,
      ],
    ];
    for (const [left, right, expected] of cases) {
      expect(repeatsForGood(left, right)).toBe(expected);
      expect(repeatsForGood(right, left)).toBe(expected);
    }
  });

  test("knows an attempt by its recipient and its number, and counts from the confirmed display time", () => {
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
    ];
    for (const next of later) {
      expect(repeatsForGood(PERSON, next)).toBe(false);
      expect(decideDelivery(shown, next, undefined, T0 + 71 * HOUR).kind).toBe("handled");
      expect(decideDelivery(shown, next, undefined, T0 + 73 * HOUR).kind).toBe("unseen");
    }
    for (const again of [
      { ...PERSON, eventId: "same-attempt-new-event" },
      { ...PERSON, eventId: "mode-btw-event", person: { ...PERSON.person, mode: "btw" as const } },
    ])
      expect(decideDelivery(shown, again, undefined, T0 + 73 * HOUR).kind).toBe("handled");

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

  const editedAt = "2026-12-30T01:00:00Z";
  test.each([
    { what: "the same attempt", change: {}, expected: true },
    { what: "an earlier attempt", change: { attempt: 1 }, expected: true },
    { what: "a Retry in another mode", change: { attempt: 3, mode: "aside" }, expected: true },
    { what: "another message", change: { attempt: 3, id: "another" }, expected: false },
    { what: "corrected words", change: { attempt: 3, edited_at: editedAt }, expected: false },
  ] as const)("$what may repeat an attempt: $expected", ({ change, expected }) => {
    const { dedupeKey: _key, ...held } = attempt(2);
    const person = { ...PERSON.person, attempt: 2, ...change };
    expect(mayRepeat(held, { ...held, eventId: "another-event", person })).toBe(expected);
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

  test.each([
    ["passed over", "unseen", { kind: "passed-over", shown: false, reason: "late" }],
    ["withdrawn", "handled", { kind: "withdrawn", shown: false, reason: "a Stop took it back" }],
    ["not known after a Stop", "handled", { kind: "stop-not-known", shown: false, answer: ANSWER }],
    ["refused", "handled", { kind: "refused", shown: false, reason: "the queue is full" }],
    ["a failure", "handled", { kind: "failed", shown: false, reason: "no answer" }],
    ["an answered command", "handled", { kind: "answered-command", shown: false, answer: ANSWER }],
    ["seen", "handled", seen],
  ] as const)(
    "an attempt that was %s hides a copy in its own mode, and one in another mode is %s",
    (_, decision, outcome) => {
      const view = found(projectRecords(BINDING, [completion(PERSON, outcome)]));
      const again = (mode: PersonIdentity["mode"]) => {
        const copy = { ...PERSON, eventId: `event-${mode}`, dedupeKey: `dispatch:comment:${mode}` };
        const next = { ...copy, person: { ...PERSON.person, mode } };
        return decideDelivery(view, next, undefined, T0 + HOUR).kind;
      };
      expect({ own: again(PERSON.person.mode), other: again("steer") }).toEqual({
        own: "handled",
        other: decision,
      });
    }
  );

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

  test("a copy that another session had hides no copy that this session would show", () => {
    const post = { sessionId: BINDING.sessionId, source: "dispatch", eventId: "event-post" };
    const passed = { kind: "passed-over", shown: false, reason: "another session had it" } as const;
    const after = (heldElsewhere: true | undefined) =>
      found(projectRecords(BINDING, [completion(post, { ...passed, heldElsewhere })]));
    expect(decideDelivery(after(undefined), post, undefined, T0).kind).toBe("handled");
    expect(decideDelivery(after(true), post, undefined, T0).kind).toBe("unseen");
    expect(decideDelivery(after(true), { ...post, silent: true }, undefined, T0).kind).toBe(
      "handled"
    );
  });
});

describe("two stored copies of one CI-failure notice", () => {
  const ONCE = "legion.ci-failure/LEG-1/task-a/org/repo/abc123/build";
  const copy = (
    eventId: string,
    dedupeKey: string,
    once: string | null = ONCE,
    sender: Record<string, string> = { source: "agent", source_session: "ses_daemon" }
  ): HandledIdentity =>
    frameIdentity(
      BINDING.sessionId,
      renderInbound(
        JSON.stringify({
          event_id: eventId,
          ...sender,
          source_event_id: `source-${eventId}`,
          topic: `notifications.agent.${BINDING.sessionId}`,
          dedupe_key: dedupeKey,
          issued_at: T0,
          payload_summary: "CI failed on LEG-1.",
          trace_id: `trace-${eventId}`,
          payload: JSON.stringify(
            once === null ? { body: "CI failed." } : { body: "CI failed.", once, check: "build" }
          ),
        }),
        BINDING.sessionId
      )
    );
  const old = copy("evt-old", "takeover.ses_old.evt-old");
  const resent = copy("evt-new", "agent.ses_new.0123456789abcdef");
  const after = (first: HandledIdentity, outcome: Parameters<typeof completion>[1]) =>
    found(projectRecords(BINDING, [completion(first, outcome)]));
  const live = (first: HandledIdentity) => [
    { identity: first, work: { admitted: Promise.resolve(), effect: Promise.resolve(seen) } },
  ];

  test("a later copy is handled for good once the first copy was given", () => {
    expect(decideDelivery(after(old, seen), resent, undefined, T0 + 100 * HOUR).kind).toBe(
      "handled"
    );
  });

  test("the daemon's copy given first hides the takeover copy that comes later, for good", () => {
    expect(decideDelivery(after(resent, seen), old, undefined, T0 + 100 * HOUR).kind).toBe(
      "handled"
    );
  });

  test("a copy's own row is found by its own names alone, and a repeat's by the once name, its own row first", () => {
    const byOnce = heldAs(old, T0);
    const own = heldAs(resent, T0);
    expect(findRepeat([byOnce], (row) => row, resent, Infinity)).toBeUndefined();
    expect(findRepeat([byOnce], (row) => row, resent, T0 + 100 * HOUR)).toBe(byOnce);
    expect(findRepeat([byOnce, own], (row) => row, resent, T0 + HOUR)).toBe(own);
  });

  test.each([
    ["refused", { kind: "failed", shown: false, reason: "the session refused it" }],
    ["passed over", { kind: "passed-over", shown: false, reason: "never shown" }],
    ["withdrawn", { kind: "withdrawn", shown: false, reason: "a Stop" }],
  ] as const)("a later copy shows when the first copy was %s", (_, outcome) => {
    expect(decideDelivery(after(old, outcome), resent, undefined, T0 + HOUR).kind).toBe("unseen");
  });

  test.each([
    ["another check", copy("evt-new", "agent.ses_new.1", ONCE.replace("/build", "/lint"))],
    ["another head", copy("evt-new", "agent.ses_new.1", ONCE.replace("abc123", "def456"))],
    ["another task", copy("evt-new", "agent.ses_new.1", ONCE.replace("task-a", "task-b"))],
    ["no once", copy("evt-new", "agent.ses_new.1", null)],
    [
      "another sender",
      copy("evt-new", "agent.ses_new.1", ONCE, { source: "agent", source_session: "ses_other" }),
    ],
  ] as const)("a copy with %s is its own message", (_, other) => {
    expect(decideDelivery(after(old, seen), other, undefined, T0 + HOUR).kind).toBe("unseen");
    expect(decideDelivery(found(projectRecords(BINDING, [])), other, live(old), T0).kind).toBe(
      "unseen"
    );
  });

  test("a message without once keeps its identity of today", () => {
    const plain = copy("evt-plain", "agent.ses_new.2", null);
    expect(plain.once).toBeUndefined();
    expect(namesOf(plain).map(({ rule }) => rule)).toEqual(["event"]);
  });

  test("a later copy waits for the first copy in flight without sharing its outcome", () => {
    const decision = decideDelivery(found(projectRecords(BINDING, [])), resent, live(old), T0);
    expect(decision.kind).toBe("pending");
    expect(joins(old, resent)).toBe(false);
  });
});
