import { describe, expect, test } from "bun:test";
import { decideDelivery } from "./identity";
import {
  computeLegacyTakeover,
  decideCommand,
  identityFromCard,
  needsLegacyTakeover,
} from "./legacy-takeover";
import { projectRecords } from "./records";
import { BINDING, EFFECT, found, HOUR, PERSON, T0 } from "./records-test-fixtures";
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
      words: "exact words",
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
          words: "exact words",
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
        follows: { kind: "replace", topics: ["Y"] },
        rows: [],
        people: [
          { identity: PERSON, evidence: { kind: "take", source: "take", fingerprint: "taken" } },
        ],
        commands: [{ identity: PERSON, command: "!once", state: "started" }],
      })
    );
    const restored = found(projectRecords(BINDING, [...first, ...records]));
    expect(savedFollows(restored).state).toEqual({ topics: ["Y"] });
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
      dedupeKey: "dispatch:new-command",
      person: { ...PERSON.person, id: "new-command" },
    };
    expect(decideCommand(view, fresh, undefined).kind).toBe("result-not-known");
    expect(decideCommand(view, fresh, T0 - 1).kind).toBe("result-not-known");
    expect(decideCommand(view, fresh, T0 + 1).kind).toBe("launch");
  });
});
