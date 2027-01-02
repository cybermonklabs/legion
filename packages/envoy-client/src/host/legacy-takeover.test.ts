import { describe, expect, test } from "bun:test";
import {
  decideDelivery,
  digestOfWords,
  type HandledIdentity,
  type PersonIdentity,
} from "./identity";
import {
  computeLegacyTakeover,
  decideCommand,
  identityFromCard,
  type LegacyTakeoverInput,
  legacyCardIdentity,
  needsLegacyTakeover,
  queuedCommand,
} from "./legacy-takeover";
import { type CommandPayload, type HostRecord, projectRecords, type RecordView } from "./records";
import { ANSWER, BINDING, EFFECT, found, HOUR, PERSON, T0 } from "./records-test-fixtures";
import { savedFollows } from "./saved-follows";

const initialSource = { source: "replay", incarnation: "old-a", fingerprint: "bytes-a" };
const sources = [initialSource];
const empty = () => found(projectRecords(BINDING, []));

describe("legacy takeover computation", () => {
  test("imports every confirmed printed card including unmarked rows and ignores references and quotations", () => {
    const text =
      "envoy:\n  from: sender-a\n  id: printed-a\n  re: reference-only\n  supersedes: old-only\n  message: exact words";
    expect(identityFromCard(BINDING, text)).toMatchObject({
      sessionId: "recipient-a",
      source: "agent",
      sessionMail: true,
      eventId: "printed-a",
      sender: "sender-a",
      wordsDigest: digestOfWords(JSON.stringify([null, "exact words"])),
    });
    expect(identityFromCard(BINDING, `someone said:\n${text}`)).toBeUndefined();
    const result = computeLegacyTakeover({
      binding: BINDING,
      view: empty(),
      now: T0,
      checkpoint: { sources },
      follows: { kind: "replace", topics: ["X"] },
      rows: [{ content: text, effect: EFFECT }],
      people: [],
      commands: [],
    });
    const view = found(projectRecords(BINDING, found(result)));
    expect(
      decideDelivery(
        view,
        {
          sessionId: BINDING.sessionId,
          source: "agent",
          sessionMail: true,
          eventId: "printed-a",
          sender: "sender-a",
          wordsDigest: digestOfWords(JSON.stringify([null, "exact words"])),
        },
        undefined,
        T0
      ).kind
    ).toBe("handled");
    expect(
      decideDelivery(
        view,
        { sessionId: BINDING.sessionId, source: "dispatch", eventId: "reference-only" },
        undefined,
        T0
      ).kind
    ).toBe("unseen");
    expect(savedFollows(view).state).toEqual({ topics: ["X"] });
  });

  test.each(["github", "slack"])(
    "a pre-read %s identity retains its event key after takeover",
    (source) => {
      const identity = legacyCardIdentity(
        { sessionId: BINDING.sessionId, source, eventId: "first-envelope" },
        `${source}.source-event`
      );
      const result = found(
        computeLegacyTakeover({
          binding: BINDING,
          view: empty(),
          now: T0,
          checkpoint: { sources },
          follows: { kind: "retain" },
          rows: [{ identity, effect: EFFECT }],
          people: [],
          commands: [],
        })
      );
      const view = found(projectRecords(BINDING, result));
      expect(
        decideDelivery(
          view,
          { ...identity, eventId: "second-envelope", sourceEventId: "source-event" },
          undefined,
          T0
        ).kind
      ).toBe("handled");
      expect(
        decideDelivery(
          view,
          {
            ...identity,
            eventId: "unrelated-envelope",
            sourceEventId: "another-event",
            dedupeKey: `${source}.another-event`,
          },
          undefined,
          T0
        ).kind
      ).toBe("unseen");
    }
  );

  test("imports exact attributed person evidence but never promotes acceptance alone", () => {
    const result = found(
      computeLegacyTakeover({
        binding: BINDING,
        view: empty(),
        now: T0,
        checkpoint: { sources },
        follows: { kind: "retain" },
        rows: [],
        people: [
          { identity: PERSON, evidence: { kind: "take", source: "take", fingerprint: "uuid-a" } },
          {
            identity: {
              ...PERSON,
              eventId: "attempt-only",
              person: { ...PERSON.person, attempt: 2 },
            },
          },
        ],
        commands: [],
      })
    );
    const view = found(projectRecords(BINDING, result));
    expect(decideDelivery(view, PERSON, undefined, T0).kind).toBe("handled");
    expect(
      decideDelivery(
        view,
        { ...PERSON, eventId: "attempt-only", person: { ...PERSON.person, attempt: 2 } },
        undefined,
        T0
      ).kind
    ).toBe("unseen");
  });

  test("reimports changed rollback state and replaces follows atomically while retaining command evidence", () => {
    const first = found(
      computeLegacyTakeover({
        binding: BINDING,
        view: empty(),
        now: T0,
        checkpoint: { sources },
        follows: { kind: "replace", topics: ["X"] },
        rows: [],
        people: [],
        commands: [],
      })
    );
    const upgraded = found(
      projectRecords(BINDING, [
        ...first,
        {
          format: 1,
          required: true,
          ...BINDING,
          id: "new-follow",
          recordedAt: T0 + 1,
          kind: "follow-change",
          payload: { operation: "change", added: { topics: ["Z"] }, removed: {} },
        },
      ])
    );
    expect(needsLegacyTakeover(upgraded, { sources })).toBe(false);
    expect(needsLegacyTakeover(upgraded, { sources: [] })).toBe(false);
    expect(
      found(
        computeLegacyTakeover({
          binding: BINDING,
          view: upgraded,
          now: T0 + HOUR,
          checkpoint: { sources },
          follows: { kind: "replace", topics: ["X"] },
          rows: [],
          people: [],
          commands: [],
        })
      )
    ).toEqual([]);
    const changed = { sources: [{ ...initialSource, fingerprint: "bytes-b" }] };
    const records = found(
      computeLegacyTakeover({
        binding: BINDING,
        view: upgraded,
        now: T0 + HOUR,
        checkpoint: changed,
        follows: {
          kind: "replace",
          topics: ["Y"],
          asked: ["Y"],
          unfollowed: ["Z"],
          unreleasedShortKeys: ["a1"],
        },
        rows: [],
        people: [
          { identity: PERSON, evidence: { kind: "take", source: "take", fingerprint: "taken" } },
        ],
        commands: [{ identity: PERSON, command: "!once", state: "started" }],
      })
    );
    const restored = found(projectRecords(BINDING, [...first, ...records]));
    expect(savedFollows(restored).state).toEqual({
      topics: ["Y"],
      asked: ["Y"],
      unfollowed: ["Z"],
      unreleasedShortKeys: ["a1"],
    });
    expect(restored.initialization?.firstUpgradedAt).toBe(T0 + HOUR);
    expect(decideCommand(restored, PERSON, T0 + 2 * HOUR).kind).toBe("result-not-known");
    expect(decideDelivery(restored, PERSON, undefined, T0 + 100 * HOUR).kind).toBe("handled");
    expect(
      found(
        computeLegacyTakeover({
          binding: BINDING,
          view: restored,
          now: T0 + 2 * HOUR,
          checkpoint: changed,
          follows: { kind: "replace", topics: ["Y"] },
          rows: [],
          people: [],
          commands: [],
        })
      )
    ).toEqual([]);
  });

  test("holds unfenced takeover on unavailable listener and retains follows when its session is absent", () => {
    const prior = found(
      projectRecords(BINDING, [
        {
          format: 1,
          required: true,
          ...BINDING,
          id: "old-follow",
          recordedAt: T0,
          kind: "follow-change",
          payload: { operation: "replace", topics: ["record-only"] },
        },
      ])
    );
    const input = {
      binding: BINDING,
      view: prior,
      now: T0 + HOUR,
      checkpoint: { sources: [], unfencedWrite: "rollback-1" },
      rows: [],
      people: [],
      commands: [],
    };
    expect(
      computeLegacyTakeover({ ...input, follows: { kind: "unavailable", reason: "listener down" } })
        .kind
    ).toBe("unavailable");
    const batch = found(computeLegacyTakeover({ ...input, follows: { kind: "retain" } }));
    const retained = found(
      projectRecords(BINDING, [...prior.records.map((record) => record.raw), ...batch])
    );
    expect(savedFollows(retained).state).toEqual({ topics: ["record-only"] });
  });

  test("old queued only and missing creation times never launch while only new after latest boundary launches", () => {
    const batch = found(
      computeLegacyTakeover({
        binding: BINDING,
        view: empty(),
        now: T0,
        checkpoint: { sources },
        follows: { kind: "retain" },
        rows: [],
        people: [],
        commands: [{ identity: PERSON, command: "!queued", state: "queued" }],
      })
    );
    const view = found(projectRecords(BINDING, batch));
    expect(decideCommand(view, PERSON, T0 + 1).kind).toBe("result-not-known");
    const fresh = {
      ...PERSON,
      eventId: "event-new-command",
      dedupeKey: "dispatch:new-command",
      person: { ...PERSON.person, id: "new-command" },
    };
    expect(decideCommand(view, fresh, undefined).kind).toBe("result-not-known");
    expect(decideCommand(view, fresh, T0 - 1).kind).toBe("result-not-known");
    expect(decideCommand(view, fresh, T0 + 1).kind).toBe("launch");
  });

  const inMode = (mode: "aside" | "steer", attempt: number): HandledIdentity => ({
    sessionId: BINDING.sessionId,
    source: "dispatch",
    eventId: attempt === 1 ? undefined : `retry-${mode}`,
    dedupeKey: `agent.${BINDING.sessionId}.${PERSON.person.id}:${mode}`,
    person: { ...PERSON.person, mode, attempt },
  });
  const takenOver = (input: Pick<LegacyTakeoverInput, "commands" | "people">) =>
    found(
      projectRecords(
        BINDING,
        found(
          computeLegacyTakeover({
            binding: BINDING,
            view: empty(),
            now: T0,
            checkpoint: { sources },
            follows: { kind: "retain" },
            rows: [],
            ...input,
          })
        )
      )
    );

  test("a message that today's release took hides its Retry in either mode for 72 hours", () => {
    const evidence = { kind: "take", source: "take", fingerprint: "uuid-a", takenAt: T0 } as const;
    const people = (["aside", "steer"] as const).map((mode) => ({
      identity: inMode(mode, 1),
      evidence,
    }));
    const view = takenOver({ people, commands: [] });
    for (const mode of ["aside", "steer"] as const) {
      const again = inMode(mode, 2);
      expect(decideDelivery(view, again, undefined, T0 + 71 * HOUR).kind).toBe("handled");
      expect(decideDelivery(view, again, undefined, T0 + 73 * HOUR).kind).toBe("unseen");
    }
  });

  test.each([
    ["started", "result-not-known"],
    ["answered", "answered"],
  ] as const)(
    "a command that today's release %s does not launch for a Retry in either mode",
    (state, decision) => {
      const commands = (["aside", "steer"] as const).map((mode): CommandPayload => {
        const command = { identity: inMode(mode, 1), command: "!once" };
        return state === "answered" ? { ...command, state, answer: ANSWER } : { ...command, state };
      });
      const view = takenOver({ people: [], commands });
      for (const mode of ["aside", "steer"] as const)
        expect(decideCommand(view, inMode(mode, 2), T0 + 1).kind).toBe(decision);
    }
  );
});

test("an upgrade after a rollback takes the same follows and commands over again", () => {
  const upgrade = (view: RecordView, now: number, fingerprint: string) =>
    found(
      computeLegacyTakeover({
        binding: BINDING,
        view,
        now,
        checkpoint: { sources: [{ ...initialSource, fingerprint }] },
        follows: { kind: "replace", topics: ["X"] },
        rows: [],
        people: [],
        commands: [{ identity: PERSON, command: "!once", state: "started" }],
      })
    );
  const upgraded: HostRecord[] = [
    ...upgrade(empty(), T0, "before the upgrade"),
    {
      format: 1,
      required: true,
      ...BINDING,
      id: "unfollow",
      recordedAt: T0 + 1,
      kind: "follow-change",
      payload: { operation: "change", added: {}, removed: { topics: ["X"] } },
    },
  ];
  const view = found(projectRecords(BINDING, upgraded));
  expect(savedFollows(view).state).toEqual({ topics: [] });

  const again = upgrade(view, T0 + HOUR, "after the rollback");
  const restored = found(projectRecords(BINDING, [...upgraded, ...again]));
  expect(savedFollows(restored).state).toEqual({ topics: ["X"] });
  expect(restored.initialization?.firstUpgradedAt).toBe(T0 + HOUR);
  expect(decideCommand(restored, PERSON, T0 + 2 * HOUR).kind).toBe("result-not-known");
});

describe("a command and the other copies of its attempt", () => {
  const under = (id: string, person: Partial<PersonIdentity>): HandledIdentity => ({
    ...PERSON,
    eventId: `event-${id}`,
    dedupeKey: `dispatch:comment:${id}`,
    person: { ...PERSON.person, ...person },
  });
  const otherMode = under("mode", { mode: "steer" });
  const corrected = under("corrected", { edited_at: "2026-12-27T12:01:00Z" });
  const retry = under("retry", { attempt: 2 });
  const elsewhere = under("elsewhere", { target: "session:recipient-b" });
  const underOneKey = (id: string, person: Partial<PersonIdentity>): HandledIdentity => ({
    ...under(id, { edited_at: "2026-12-27T12:01:00Z", ...person }),
    dedupeKey: PERSON.dedupeKey,
  });
  const correctedCopy = underOneKey("corrected-copy", {});
  const correctedRetry = underOneKey("corrected-retry", { attempt: 2 });
  const begun: HostRecord = {
    format: 1,
    required: true,
    ...BINDING,
    id: "initial",
    recordedAt: T0 - 1,
    kind: "initialization",
    payload: { firstUpgradedAt: T0 - 1, checkpoint: { sources: [] } },
  };
  const saved = (
    id: string,
    identity: HandledIdentity,
    state: "queued" | "started" | "answered"
  ): HostRecord => ({
    format: 1,
    required: true,
    ...BINDING,
    id,
    recordedAt: T0,
    kind: "command-state",
    payload:
      state === "answered"
        ? { identity, command: "!once", state, answer: ANSWER }
        : { identity, command: "!once", state },
  });

  test.each([
    ["queued", "in another mode", otherMode, "launch"],
    ["started", "in another mode", otherMode, "result-not-known"],
    ["answered", "in another mode", otherMode, "answered"],
    ["queued", "with corrected words", corrected, "launch"],
    ["started", "with corrected words", corrected, "result-not-known"],
    ["answered", "with corrected words", corrected, "result-not-known"],
    ["queued", "as a Retry under a key of its own", retry, "launch"],
    ["started", "as a Retry under a key of its own", retry, "launch"],
    ["queued", "for another recipient", elsewhere, "launch"],
    ["started", "for another recipient", elsewhere, "result-not-known"],
    ["answered", "for another recipient", elsewhere, "result-not-known"],
    ["started", "with corrected words under the same key", correctedCopy, "result-not-known"],
    ["queued", "as a Retry with corrected words", correctedRetry, "launch"],
    ["started", "as a Retry with corrected words", correctedRetry, "result-not-known"],
    ["answered", "as a Retry with corrected words", correctedRetry, "result-not-known"],
  ] as const)(
    "a command that was %s and comes again %s is decided as its attempt was",
    (state, _, next, decision) => {
      const view = found(projectRecords(BINDING, [begun, saved("first", PERSON, state)]));
      expect(decideCommand(view, next, T0 + 1).kind).toBe(decision);
    }
  );

  test.each([
    ["in another mode", otherMode],
    ["with corrected words", corrected],
  ] as const)(
    "a copy %s that is saved as queued does not hide that the command started",
    (_, copy) => {
      const view = found(
        projectRecords(BINDING, [
          begun,
          saved("first", PERSON, "started"),
          saved("second", copy, "queued"),
        ])
      );
      for (const next of [PERSON, otherMode, corrected])
        expect(decideCommand(view, next, T0 + 1).kind).toBe("result-not-known");
    }
  );

  test("the text saved for a queued command is found by the same words of the same attempt, until it starts", () => {
    const queued = saved("first", PERSON, "queued");
    const view = found(projectRecords(BINDING, [begun, queued]));
    expect(queuedCommand(view, PERSON)?.command).toBe("!once");
    expect(queuedCommand(view, otherMode)?.command).toBe("!once");
    for (const next of [corrected, retry, elsewhere])
      expect(queuedCommand(view, next)).toBeUndefined();
    const started = saved("second", PERSON, "started");
    const later = found(projectRecords(BINDING, [begun, queued, started]));
    expect(queuedCommand(later, PERSON)).toBeUndefined();
  });
});
